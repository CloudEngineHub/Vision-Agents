// Package resolver is the core.Resolver the router uses: it reads a connection's row, hands
// out a cached access credential while the row still says it may, and otherwise gets one
// through the connection's scheme under the credential store's lock, with the checkpoint
// before any refresh, and moves the connection's status by what the scheme answered.
package resolver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// retrieveTimeout bounds one Retrieve, which runs detached from the caller's context so a
// call that gives up does not leave a refresh half done (architecture doc, one-way door 4).
// It covers the two token requests a refresh can make, the first and one grace retry
// (oauth2code refresh), at the router's connectorHTTPTimeout of 10 s each (cmd/router, the
// prototype's), with room for the client lookup and the checkpoint write
// (store.credentialDetachedTimeout, 2 s). Unverified, not measured.
const retrieveTimeout = 30 * time.Second

// maxAge is how long a cached access credential is handed out before the scheme is asked
// again, even when the connection's row has not moved. The row itself is read on every call,
// so this bounds only what the row does not show: a credential the scheme would now renew,
// and stored credentials under an old key that the credential store rewraps on its next use.
// Half of oauth2code's default refresh margin (1 minute, the prototype's runtime.go:78 at
// cf62af0d), so a token cached just outside that margin is renewed at most 30 s late and
// before it expires. Unverified, not measured (spike 4 measures the fast path, not this).
const maxAge = 30 * time.Second

// auditWriteTimeout bounds the write of one audit row, which runs after the change it records
// committed. The session writer's recordWriteTimeout (internal/session/records.go), so a stuck
// database holds a refresh no longer than it holds a session's records. Unverified, not
// measured.
const auditWriteTimeout = 5 * time.Second

// saveAttempts and saveFirstPause bound how often retrieve saves what a renewal left after its
// checkpoint committed (saveAgain): the first save and up to two more, the first of them
// 100 ms after it and the next 200 ms after that, 300 ms of waiting in all. Each retry takes
// the credential store's lock again: the lock belongs to the session of one pool connection
// (store.withCredentialLock), and the pg driver closes that connection on every failure but a
// Postgres ERROR (isBadConn in github.com/uptrace/bun/driver/pgdriver v1.2.18), so a dropped
// connection, the short failure this is for, ends the lock with it. The pauses give the pool time to open another
// connection. Each retry is a whole Update on the refresh's detached context: a pool
// connection (pgdriver's DialTimeout, 5 s), the lock's tries and the locked read (its
// ReadTimeout, 10 s), then the save and the unlock (store's credentialDetachedTimeout, 2 s
// each). No sum of those is the bound: retrieveTimeout (30 s), counted from the lock taken
// for the refresh, ends the context, and the pauses then end the retries (wait). The caller
// is not held for it: Resolve returns when its own ctx ends. Between two tries the lock is
// free and the row says needs_reauthorization, so a Resolve then gets ErrNotConnected; while
// the refresh runs a waiter waits on the lock instead. A choice, not measured; a database
// down for longer still loses the renewal.
const (
	saveAttempts   = 3
	saveFirstPause = 100 * time.Millisecond
)

// unsavedMost bounds the renewals a router holds in memory once their saves all failed (held),
// one a connection, each saved on its connection's next Resolve here. One past it is lost, and
// so is every one held when the process stops: its connection then needs a reconnect.
const unsavedMost = 1000

// What LastError says after each outcome. core.CredentialState.LastError is shown to whoever
// has to reconnect, so each says what to do. The wording follows the prototype's
// (ResolveCredentials in internal/connectors/runtime.go:98-115 at cf62af0d), without the word
// OAuth, since any scheme can end up here.
const (
	// lostRefresh is what the checkpoint commits before a refresh, and what stays when its
	// answer is lost: the provider may have rotated the refresh token, and only a reconnect is
	// sure to work (runtime.go:98). Revoke finds a checkpointed connection by this stored text,
	// so every router version in a deploy must read this text.
	lostRefresh = "the router cannot confirm that the credential was renewed: reconnect the account"
	// lostRefreshBefore is the earlier text of lostRefresh. The router reads it and never writes
	// it. Revoke finds a checkpointed connection by this text in a row that an earlier router
	// wrote.
	lostRefreshBefore = "A credential refresh did not finish durably; reconnect the account"
	// rejectedGrant is the provider refusing the grant (runtime.go:106).
	rejectedGrant = "the provider rejected the grant: reconnect the account"
	// rejectedStatic is the provider refusing a core.Static scheme's token or key. New
	// wording (AI-990): nothing renews it and nobody consents to it, so a reconnect cannot
	// help; only new credentials can.
	rejectedStatic = "the provider rejected the stored token or key: replace it with PUT /v1/agents/connections/{id}/credentials"
	// missingScope is the provider asking for access the grant does not have. New wording:
	// the prototype had no such outcome; a reconnect with the wider scopes is what helps.
	missingScope = "the grant does not have the access that the provider requires: reconnect the account"
	// temporarilyUnavailable is a refresh that failed in a way a later call may not; the
	// connection stays connected (runtime.go:115).
	temporarilyUnavailable = "the provider could not renew the credential: try again later"
)

// revokedErrors is what LastError says after Revoke, one for each signal kind. New wording,
// like missingScope: the prototype read no provider events. Each says what the provider said
// and that a reconnect is what helps.
var revokedErrors = map[core.SignalKind]string{
	core.SignalRevoked:     "the grant was revoked at the provider: reconnect the account",
	core.SignalUninstalled: "the provider removed its app from the account: reconnect the account",
	core.SignalRotated:     "the credentials of the account changed at the provider: reconnect the account",
}

// ErrNotConnected says the connection's status is not connected: it is pending a consent, it
// needs a reconnect, or it was disconnected. Or it is connected on a definition revision a
// later one marked broken (store.ConnectorBrokenRevisions.Get). Only the person who owns it can fix
// that.
var ErrNotConnected = errors.New("the connection is not connected")

// brokenRevisionError is ErrNotConnected for a connection whose connector revision was later
// marked broken. The text is for the person who reconnects, so it gives no reason from the
// manifest.
type brokenRevisionError struct {
	connector string
	revision  int
}

func (e *brokenRevisionError) Error() string {
	return fmt.Sprintf("revision %d of the connector %q is broken: reconnect the connection", e.revision, e.connector)
}

func (e *brokenRevisionError) Is(target error) bool { return target == ErrNotConnected }

// ErrTemporarilyUnavailable says the provider failed to renew an expired credential in a way
// a later call may not. The connection stays connected; the *core.OutcomeError it wraps
// carries the provider's Retry-After, if it sent one.
var ErrTemporarilyUnavailable = errors.New("the provider could not renew the credential")

// errMovedSinceCheckpoint says a retried save found the connection other than its checkpoint
// left it: a reconnect, new credentials or a delete came first, and the renewal must not
// overwrite them.
var errMovedSinceCheckpoint = errors.New("resolver: the connection changed after the refresh's checkpoint")

// Config is what a Resolver reads from.
type Config struct {
	// Store holds the connections and their definitions.
	Store *store.Store
	// Credentials is the locked, revisioned credential store, pgsealed in the router.
	Credentials core.CredentialStore
	// Schemes are the registered schemes by name, as a connection's auth_scheme names them.
	Schemes map[string]core.Scheme
	// Now is the clock the cache is judged by; nil is time.Now.
	Now func() time.Time
	// Logger gets one line for each credential event, its tokens named only by
	// core.Fingerprint; nil is slog.Default(), which cmd/router sets to its own.
	Logger *slog.Logger
}

// Resolver implements core.Resolver.
type Resolver struct {
	store       *store.Store
	credentials core.CredentialStore
	schemes     map[string]core.Scheme
	now         func() time.Time
	logger      *slog.Logger

	mu    sync.Mutex
	cache map[core.ConnectionRef]entry
	// unsaved are the renewals whose saves all failed with an error a retry may fix, for
	// the connection's next Resolve to save (saveUnsaved).
	unsaved map[core.ConnectionRef]unsavedRenewal
	// swept is when expired entries were last dropped, so connections nobody resolves any
	// more do not keep theirs.
	swept time.Time
}

var _ core.Resolver = (*Resolver)(nil)

// entry is one access credential and the revision of the stored credentials it came from.
type entry struct {
	revision   int
	credential core.AccessCredential
	fetched    time.Time
	// renewed says the Retrieve that fetched it renewed the stored credentials.
	renewed bool
}

// unsavedRenewal is a renewal saveAgain could not save: the state its checkpoint committed and
// the one it left.
type unsavedRenewal struct {
	atCheckpoint, final core.CredentialState
}

// New is a Resolver over cfg.
func New(cfg Config) (*Resolver, error) {
	if cfg.Store == nil || cfg.Credentials == nil {
		return nil, stack.Wrap(errors.New("resolver: a store and a credential store are required"))
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		// The router's own logger: cmd/router sets it as the default before it builds this.
		logger = slog.Default()
	}
	return &Resolver{store: cfg.Store, credentials: cfg.Credentials, schemes: cfg.Schemes, now: now,
		logger: logger, cache: map[core.ConnectionRef]entry{}, unsaved: map[core.ConnectionRef]unsavedRenewal{}}, nil
}

// Resolve returns an access credential for ref.
//
// It reads the connection's row on every call, without the lock: a deleted connection is
// store.ErrNoConnectorConnection at once, on every router, whatever is cached. A connected
// row at the revision a cached credential came from gets that credential while it is younger
// than maxAge and outlives req.Deadline (or was renewed, see cached). Anything else runs the
// scheme's Retrieve under the credential store's lock, asking for a credential that outlives
// req.Deadline, on a context of its own: a caller whose ctx ends during a refresh gets ctx's
// error at once, and the refresh finishes and is committed without it.
func (r *Resolver) Resolve(ctx context.Context, ref core.ConnectionRef, req core.CredentialRequest) (core.AccessCredential, error) {
	connection, err := r.store.ConnectorConnections.Get(ctx, ref.CustomerID, ref.ConnectionID)
	if err != nil {
		r.drop(ref)
		return core.AccessCredential{}, err
	}
	if connection.Status == store.ConnectionNeedsReauthorization {
		if err := r.saveUnsaved(ctx, ref, connection); err != nil {
			return core.AccessCredential{}, err
		}
	}
	// A refused credential is never served again from the cache (core.CredentialRequest.Refused).
	if connection.Status == store.ConnectionConnected && req.Refused == nil {
		if credential, found := r.cached(ref, connection.Revision, req.Deadline); found {
			return credential, nil
		}
	}

	type result struct {
		credential core.AccessCredential
		err        error
	}
	done := make(chan result, 1)
	go func() {
		credential, err := r.retrieve(ctx, ref, connection, req)
		done <- result{credential, err}
	}()
	select {
	case got := <-done:
		return got.credential, got.err
	case <-ctx.Done():
		return core.AccessCredential{}, stack.Wrap(context.Cause(ctx))
	}
}

// Invalidate moves a connected connection to needs_reauthorization and drops its cached
// credential, for a provider that refused the credential on a call (why is invalid_grant) or
// asked for more access than it grants (scope_required). Any other outcome ends no grant and
// is refused. A connection that is not connected keeps its status.
//
// rejected is the credential the provider refused, as Resolve returned it. RFC 6750 section
// 3.1 answers invalid_token for a token «expired, revoked, malformed, or invalid for other
// reasons», so a refusal is not always a revoked grant. When rejected had expired, or the
// stored credentials are no longer at rejected.Revision because another router renewed them,
// only the cache entry is dropped and the next Resolve gets a credential the provider takes.
//
// A rejected or scope-refused credential of a core.Static scheme says to replace it
// (rejectedStatic), since a
// reconnect cannot help a token or key the developer supplied.
func (r *Resolver) Invalidate(ctx context.Context, ref core.ConnectionRef, rejected core.AccessCredential, why core.Outcome) error {
	var lastError string
	switch why.Kind {
	case core.OutcomeInvalidGrant:
		lastError = rejectedGrant
	case core.OutcomeScopeRequired:
		lastError = missingScope
	default:
		return stack.Wrap(fmt.Errorf("resolver: %q ends no grant; only %q and %q invalidate a connection",
			why.Kind, core.OutcomeInvalidGrant, core.OutcomeScopeRequired))
	}
	r.drop(ref)
	if !rejected.ExpiresAt.IsZero() && !r.now().Before(rejected.ExpiresAt) {
		return nil
	}
	moved, revision := false, 0
	var ended core.CredentialChange
	err := r.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		if state.Status != store.ConnectionConnected || state.Revision != rejected.Revision {
			return false, nil
		}
		state.Status, state.LastError = store.ConnectionNeedsReauthorization, lastError
		if core.IsStatic(r.schemes, state.Credentials.Scheme) {
			state.LastError = rejectedStatic
		}
		moved, revision = true, state.Revision
		ended.Current = core.FingerprintsOf(r.schemes, state.Credentials)
		return true, nil
	})
	if err != nil {
		return stack.Wrap(err)
	}
	if moved {
		r.audit(ctx, ref, nil, store.AuditGrantRevoked, string(why.Kind), revision, ended)
	}
	return nil
}

// Revoke moves a connected connection to needs_reauthorization and drops its cached
// credential, because the provider said the grant ended (a verified core.Signal of kind why).
// A connection that is not connected keeps its status: pending has no grant to end, and
// needs_reauthorization and disconnected already say what a revocation would. One that a
// renewal's checkpoint left (lostRefresh) gets the signal's last_error, status unchanged, and
// its audit row: the renewal's save may be retried (saveAgain), and a retry finds the
// connection moved and leaves it, so the revocation stands.
//
// It names no credential, unlike Invalidate, and checks no revision: the provider ended the
// grant itself, so stored credentials another router renewed a moment ago end with it. It
// runs under the credential store's lock, so a refresh in flight on another router commits
// first and the status this writes is the last one. Invalidate with a zero credential is not
// the same call: its revision check would leave the status alone.
//
// endedAt is when the provider says the grant ended, zero when it does not say. A connection
// a consent connected after it holds a newer grant, such as a reconnect between Slack's first
// delivery of tokens_revoked and its retry minutes later, and keeps its status. endedAt is
// to the second, so the grant must have begun after the whole second it names.
func (r *Resolver) Revoke(ctx context.Context, ref core.ConnectionRef, why core.SignalKind, endedAt time.Time) error {
	return r.revoke(ctx, ref, why, func(state core.CredentialState) bool {
		return !endedAt.IsZero() && state.ConnectedAt.After(endedAt.Add(time.Second))
	})
}

// RevokeOfClient ends a connection's grant only when its stored credentials were issued by the
// given OAuth client registration and client ID, regardless of when the grant was connected.
func (r *Resolver) RevokeOfClient(ctx context.Context, ref core.ConnectionRef, why core.SignalKind,
	registration core.ClientRegistrationMethod, clientID string) error {
	if registration == "" || clientID == "" {
		return stack.Wrap(errors.New("resolver: client registration and id are required"))
	}
	return r.revoke(ctx, ref, why, func(state core.CredentialState) bool {
		client, ok := core.ClientOf(r.schemes, state.Credentials)
		return !ok || client.Registration != registration || client.ID != clientID
	})
}

func (r *Resolver) revoke(ctx context.Context, ref core.ConnectionRef, why core.SignalKind,
	skip func(core.CredentialState) bool) error {
	lastError, known := revokedErrors[why]
	if !known {
		return stack.Wrap(fmt.Errorf("resolver: %q is not a signal that ends a grant", why))
	}
	r.drop(ref)
	moved, revision := false, 0
	var ended core.CredentialChange
	err := r.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		checkpointed := state.Status == store.ConnectionNeedsReauthorization &&
			(state.LastError == lostRefresh || state.LastError == lostRefreshBefore)
		if state.Status != store.ConnectionConnected && !checkpointed {
			return false, nil
		}
		if skip != nil && skip(*state) {
			return false, nil
		}
		state.Status, state.LastError = store.ConnectionNeedsReauthorization, lastError
		moved, revision = true, state.Revision
		ended.Current = core.FingerprintsOf(r.schemes, state.Credentials)
		return true, nil
	})
	if err != nil {
		return stack.Wrap(err)
	}
	if moved {
		r.audit(ctx, ref, nil, store.AuditGrantRevoked, string(why), revision, ended)
	}
	return nil
}

// retrieve gets an access credential that works until req.Deadline through the connection's
// scheme under the credential store's lock and commits what it learned. When req.Refused is
// the credential the stored credentials still hold, the scheme is asked to renew it whatever
// its expiry (core.RetrieveOptions.Refused); once they have moved past it, another router
// already renewed it. ctx only bounds the wait for the lock and the reads; the scheme runs
// on a detached context, and so does saveAgain, which tries a save that failed after the
// checkpoint again.
func (r *Resolver) retrieve(ctx context.Context, ref core.ConnectionRef, connection store.ConnectorConnection, req core.CredentialRequest) (core.AccessCredential, error) {
	scheme, found := r.schemes[connection.AuthScheme]
	if !found {
		return core.AccessCredential{}, stack.Wrap(fmt.Errorf("%w: %q", store.ErrUnregisteredScheme, connection.AuthScheme))
	}
	var (
		credential core.AccessCredential
		failure    error
		cache      bool
		before     core.CredentialState
		committed  *core.CredentialState
		// ended is the outcome a renewal failed with, which names why a grant ended, and code
		// the provider's own word for it.
		ended             core.OutcomeKind
		code, description string
		// atCheckpoint is the state the checkpoint committed, and final the state the final
		// save writes after it, set once fn returned without an error: the save to retry.
		atCheckpoint, final *core.CredentialState
		// detached is the context the scheme runs on, made once the lock is taken.
		detached context.Context
		cancel   = func() {}
	)
	defer func() { cancel() }()
	err := r.credentials.Update(ctx, ref, func(state *core.CredentialState, checkpoint func() error) (bool, error) {
		committed = state
		if state.Status != store.ConnectionConnected {
			failure = stack.Wrap(fmt.Errorf("%w: it is %s", ErrNotConnected, state.Status))
			return false, nil
		}
		// A connection's inputs and scheme are never rewritten, so they are read outside the
		// lock. Its metadata and definition revision change with a reconnect's grant, so the
		// manifest is read and resolved inside it.
		definition, err := r.store.ConnectorDefinitions.Get(ctx, ref.CustomerID, connection.ConnectorID, state.DefinitionRevision)
		if err != nil {
			return false, err
		}
		// A revision a later one marked broken gets no credential, as a connection that needs
		// a reconnect does: the person logs in again, and that consent runs on the latest
		// revision. Nothing is written, so the status stays what the provider last said.
		_, broken, err := r.store.ConnectorBrokenRevisions.Get(ctx, connection.ConnectorID, state.DefinitionRevision)
		if err != nil {
			return false, err
		}
		if broken {
			failure = stack.Wrap(&brokenRevisionError{connector: connection.ConnectorID, revision: state.DefinitionRevision})
			return false, nil
		}
		manifest, err := definition.Resolve(connection.AuthScheme, connection.Inputs, state.Metadata)
		if err != nil {
			return false, err
		}
		before = *state
		checkpointed := false
		detached, cancel = context.WithTimeout(context.WithoutCancel(ctx), retrieveTimeout)
		got, next, err := scheme.Retrieve(detached, state.Credentials, manifest, core.RetrieveOptions{
			ValidUntil: req.Deadline,
			Refused:    req.Refused != nil && req.Refused.Revision == state.Revision,
			Checkpoint: func() error {
				state.Status, state.LastError = store.ConnectionNeedsReauthorization, lostRefresh
				if err := checkpoint(); err != nil {
					return err
				}
				checkpointed = true
				at := *state
				atCheckpoint = &at
				return nil
			},
		})
		if _, refused := errors.AsType[*core.EndpointError](err); refused {
			// What the resolver returns is read by callers, who are not told why.
			r.logger.Warn("a connector endpoint was refused", "connection", ref.ConnectionID, "connector", connection.ConnectorID,
				"error", core.LoggedError(err))
		}
		var outcome *core.OutcomeError
		switch {
		case err == nil:
			state.Credentials = next
			state.Status, state.LastError = store.ConnectionConnected, ""
			// The credential store keeps microseconds, so the expiry is compared as stored.
			state.ExpiresAt = got.ExpiresAt.UTC().Truncate(time.Microsecond)
			credential, cache = got, true
		case errors.As(err, &outcome):
			state.Status, state.LastError, failure = statusAfter(outcome, err)
			ended, code, description = outcome.Outcome.Kind, outcome.Outcome.Code, outcome.Outcome.Description
			// A renewal that failed before the old access credential expired hands that one
			// back beside the error, for this call only (core.Scheme.Retrieve).
			if got.Scheme != "" {
				credential, failure = got, nil
			}
		default:
			// Unreadable stored credentials, a missing client or a failed checkpoint: nothing
			// the provider said. A checkpoint that committed stays.
			return false, err
		}
		if checkpointed {
			saving := *state
			final = &saving
		}
		return checkpointed || changed(before, *state), nil
	})
	if err != nil && final != nil {
		committed, err = r.saveAgain(detached, ref, *atCheckpoint, *final, err)
	}
	if err != nil {
		return core.AccessCredential{}, stack.Wrap(err)
	}
	// A renewal the provider refused, or whose answer was lost, is logged whatever it left: the
	// tokens it was asked to renew, and what the provider said.
	if ended != "" {
		held := core.FingerprintsOf(r.schemes, before.Credentials)
		r.logger.Info("connector credential event", append([]any{"event", "refresh_failed",
			"connection", ref.ConnectionID, "connector", connection.ConnectorID, "revision", committed.Revision,
			"outcome", ended, "provider_code", code, "error_description", description, "status", committed.Status},
			core.CredentialChange{Previous: held, Current: held}.LogAttrs()...)...)
	}
	// A connection that was connected when fn ran and is committed otherwise lost its grant
	// here; one at a new revision had its stored credentials renewed. A Retrieve that renewed
	// nothing, the common case, writes no row.
	switch {
	case before.Status == store.ConnectionConnected && committed.Status != store.ConnectionConnected:
		r.audit(ctx, ref, &connection, store.AuditGrantRevoked, string(ended), committed.Revision,
			core.CredentialChange{Current: core.FingerprintsOf(r.schemes, before.Credentials)})
	case before.Status == store.ConnectionConnected && committed.Revision != before.Revision:
		r.audit(ctx, ref, &connection, store.AuditGrantRefreshed, "", committed.Revision, core.CredentialChange{
			Previous: core.FingerprintsOf(r.schemes, before.Credentials),
			Current:  core.FingerprintsOf(r.schemes, committed.Credentials),
		})
	}
	if failure != nil {
		return core.AccessCredential{}, failure
	}
	// The credential store leaves state at the revision it committed (core.CredentialStore),
	// so the cache and Invalidate never number revisions themselves.
	credential.Revision = committed.Revision
	if cache {
		r.put(ref, entry{revision: committed.Revision, credential: credential, fetched: r.now(),
			renewed: committed.Revision != before.Revision})
	}
	return credential, nil
}

// saveAgain saves final, the state a Retrieve left after its checkpoint committed
// atCheckpoint, once its save failed with err: until it lands, the connection says
// needs_reauthorization and credentials the provider may have rotated are held only in memory.
// It retries while err is one a retry can fix (retryable), up to saveAttempts saves in all,
// each in an Update of its own on ctx, the refresh's detached context. An attempt writes only
// while the connection is still as the checkpoint left it, and finds a save that landed with
// its answer lost done. It returns the state it committed, or logs the last error once with the
// connection's id and returns it: the connection then keeps the checkpoint's status.
func (r *Resolver) saveAgain(ctx context.Context, ref core.ConnectionRef, atCheckpoint, final core.CredentialState, err error) (*core.CredentialState, error) {
	attempts, pause := 1, saveFirstPause
	for attempts < saveAttempts && retryable(err) && wait(ctx, pause) {
		attempts, pause = attempts+1, 2*pause
		var committed *core.CredentialState
		if committed, err = r.saveFinal(ctx, ref, atCheckpoint, final); err == nil {
			return committed, nil
		}
	}
	if retryable(err) && r.hold(ref, unsavedRenewal{atCheckpoint: atCheckpoint, final: final}) {
		r.logger.Error("could not save a connector credential refresh; this router saves it on the connection's next use, or the connection needs a reconnect",
			"connection", ref.ConnectionID, "attempts", attempts, "error", err)
		return nil, err
	}
	r.logger.Error("could not save a connector credential refresh; the connection needs a reconnect",
		"connection", ref.ConnectionID, "attempts", attempts, "error", err)
	return nil, err
}

// saveFinal saves final, in an Update of its own, while the connection is still as the
// checkpoint left it (atCheckpoint). A save that landed with its answer lost is found done.
func (r *Resolver) saveFinal(ctx context.Context, ref core.ConnectionRef, atCheckpoint, final core.CredentialState) (*core.CredentialState, error) {
	var committed *core.CredentialState
	err := r.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		committed = state
		if !changed(final, *state) {
			return false, nil
		}
		if changed(atCheckpoint, *state) {
			return false, stack.Wrap(errMovedSinceCheckpoint)
		}
		state.Credentials, state.ExpiresAt = final.Credentials, final.ExpiresAt
		state.Status, state.LastError = final.Status, final.LastError
		return true, nil
	})
	return committed, err
}

// saveUnsaved saves the renewal held for ref, if there is one, before connection, which still
// says needs_reauthorization, is resolved: the renewed credentials the provider may have rotated
// to are only here. It is forgotten once saved, or once the connection moved since its
// checkpoint, a reconnect or a revocation coming first; a save that fails in a way a retry may
// fix keeps it, and fails the call.
func (r *Resolver) saveUnsaved(ctx context.Context, ref core.ConnectionRef, connection store.ConnectorConnection) error {
	r.mu.Lock()
	held, found := r.unsaved[ref]
	r.mu.Unlock()
	if !found {
		return nil
	}
	committed, err := r.saveFinal(ctx, ref, held.atCheckpoint, held.final)
	if err != nil && retryable(err) {
		return stack.Wrap(err)
	}
	r.mu.Lock()
	delete(r.unsaved, ref)
	r.mu.Unlock()
	if err == nil {
		r.audit(ctx, ref, &connection, store.AuditGrantRefreshed, "", committed.Revision, core.CredentialChange{
			Previous: core.FingerprintsOf(r.schemes, held.atCheckpoint.Credentials),
			Current:  core.FingerprintsOf(r.schemes, committed.Credentials),
		})
	}
	return nil
}

// hold keeps a renewal whose saves failed for the connection's next Resolve, and reports false
// when unsavedMost are held already.
func (r *Resolver) hold(ref core.ConnectionRef, renewal unsavedRenewal) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, found := r.unsaved[ref]; !found && len(r.unsaved) >= unsavedMost {
		return false
	}
	r.unsaved[ref] = renewal
	return true
}

// retryable says whether saving the same state again may pass: not when the connection moved
// or is gone (store.ErrConnectorConnectionChanged, store.ErrNoConnectorConnection,
// errMovedSinceCheckpoint), nor when the store or Postgres refused the row itself
// (store.Unwritable). A dropped connection, a timeout or a lock may pass.
func retryable(err error) bool {
	return !errors.Is(err, store.ErrConnectorConnectionChanged) && !errors.Is(err, store.ErrNoConnectorConnection) &&
		!errors.Is(err, errMovedSinceCheckpoint) && !store.Unwritable(err)
}

// wait pauses for d and says whether ctx is still live after it.
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// audit records one change to a connection's grant, with the correlation ids ctx carries
// (core.CorrelationOf) and the tokens change names, and logs it as one line. It runs after the
// change committed and detached from ctx, so a caller that gave up still leaves its row;
// connection is read when nil. A row that cannot be written is logged, and the change stands:
// the credential is what the caller needs.
func (r *Resolver) audit(ctx context.Context, ref core.ConnectionRef, connection *store.ConnectorConnection, action, reason string, revision int, change core.CredentialChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
	defer cancel()
	if connection == nil {
		read, err := r.store.ConnectorConnections.Get(ctx, ref.CustomerID, ref.ConnectionID)
		if err != nil {
			r.logger.Error("could not record a connector audit row", "connection", ref.ConnectionID, "action", action, "error", err)
			return
		}
		connection = &read
	}
	r.logger.Info("connector credential event", append([]any{"event", action,
		"connection", ref.ConnectionID, "connector", connection.ConnectorID, "revision", revision, "reason", reason},
		change.LogAttrs()...)...)
	correlation := core.CorrelationOf(ctx)
	event := &store.ConnectorAuditEvent{
		CustomerID: ref.CustomerID, ConnectionID: ref.ConnectionID, ConnectorID: connection.ConnectorID,
		OwnerType: connection.OwnerType, Action: action, Reason: reason, Revision: revision,
		RequestID: correlation.RequestID, SessionID: correlation.SessionID,
	}
	if change != (core.CredentialChange{}) {
		event.Credential = store.AuditCredential(change)
	}
	err := r.store.ConnectorAuditEvents.Insert(ctx, event)
	if err != nil {
		r.logger.Error("could not record a connector audit row", "connection", ref.ConnectionID, "action", action, "error", err)
	}
}

// statusAfter is the status and LastError a failed renewal leaves, and the error a caller
// gets when no credential came back with it.
func statusAfter(outcome *core.OutcomeError, err error) (status, lastError string, failure error) {
	switch outcome.Outcome.Kind {
	case core.OutcomeInvalidGrant:
		return store.ConnectionNeedsReauthorization, rejectedGrant, stack.Wrap(fmt.Errorf("%w: %w", ErrNotConnected, err))
	case core.OutcomeScopeRequired:
		return store.ConnectionNeedsReauthorization, missingScope, stack.Wrap(fmt.Errorf("%w: %w", ErrNotConnected, err))
	case core.OutcomeUncertain:
		// The refresh may have rotated the token at the provider, so it is never sent again.
		return store.ConnectionNeedsReauthorization, lostRefresh, stack.Wrap(fmt.Errorf("%w: %w", ErrNotConnected, err))
	default:
		// Transient and RateLimited changed nothing at the provider, and neither does an
		// error that names no outcome the core acts on.
		return store.ConnectionConnected, temporarilyUnavailable, stack.Wrap(fmt.Errorf("%w: %w", ErrTemporarilyUnavailable, err))
	}
}

// cached is the credential cached for ref at revision, while it is younger than maxAge and
// does not expire before deadline (or now, when the call has none). A credential this
// router renewed within maxAge is handed out while it has not expired, even when it expires
// before deadline: it is as long as the provider issues them, so renewing again would give
// one no longer, and asking for that on every call would be a refresh per call.
func (r *Resolver) cached(ref core.ConnectionRef, revision int, deadline time.Time) (core.AccessCredential, bool) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	cached, found := r.cache[ref]
	if !found || cached.revision != revision || !now.Before(cached.fetched.Add(maxAge)) {
		return core.AccessCredential{}, false
	}
	if deadline.Before(now) {
		deadline = now
	}
	expires := cached.credential.ExpiresAt
	if expires.IsZero() || deadline.Before(expires) || (cached.renewed && now.Before(expires)) {
		return cached.credential, true
	}
	return core.AccessCredential{}, false
}

// put caches e for ref, replacing what an earlier revision left, and now and then drops
// the entries that are past maxAge.
func (r *Resolver) put(ref core.ConnectionRef, e entry) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cache[ref] = e
	if now.Sub(r.swept) < maxAge {
		return
	}
	for key, cached := range r.cache {
		if !now.Before(cached.fetched.Add(maxAge)) {
			delete(r.cache, key)
		}
	}
	r.swept = now
}

func (r *Resolver) drop(ref core.ConnectionRef) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.cache, ref)
}

// changed says whether Retrieve moved anything the credential store keeps, so a call that
// changed nothing writes nothing.
func changed(before, after core.CredentialState) bool {
	return before.Status != after.Status || before.LastError != after.LastError ||
		!before.ExpiresAt.Equal(after.ExpiresAt) || !sameCredentials(before.Credentials, after.Credentials)
}

func sameCredentials(a, b core.StoredCredentials) bool {
	return a.Scheme == b.Scheme && a.Version == b.Version && bytes.Equal(a.Payload, b.Payload)
}
