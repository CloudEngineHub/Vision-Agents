package core

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// Scheme is one way to acquire stored credentials, get an access credential from them, apply
// it and revoke them.
//
// There is one implementation per scheme, not per provider. A provider's quirks are
// ResolvedManifest fields; a provider that needs a new Scheme is a sign the manifest is missing a field.
type Scheme interface {
	Name() string
	// Begin starts acquisition. Interactive schemes return an authorize URL and the attempt
	// state to seal. Non-interactive schemes (api_key, client_credentials) return Done.
	Begin(ctx context.Context, in BeginInput) (BeginOutput, error)
	// Complete turns a callback or a supplied value into long-lived StoredCredentials and the public
	// values the manifest asked to capture.
	Complete(ctx context.Context, in CompleteInput) (StoredCredentials, AccountInfo, error)
	// Retrieve gets a short-lived AccessCredential from StoredCredentials, refreshing over
	// the network when it must, as aws.CredentialsProvider.Retrieve does. It may rotate
	// the StoredCredentials; the resolver persists what comes back under the lock. A
	// failed renewal returns an *OutcomeError and no StoredCredentials, and, while the old
	// access credential has not expired yet, that credential beside the error, so the call
	// can still go out. opts says how long the credential must work and what to call
	// before a renewal that cannot be taken back (RetrieveOptions).
	Retrieve(ctx context.Context, stored StoredCredentials, m ResolvedManifest, opts RetrieveOptions) (AccessCredential, StoredCredentials, error)
	// Wrap applies the credential to every outbound request: a header, a signature or a TLS
	// client certificate. base is the egress transport (egress.NewClient passes it), so
	// Wrap runs first and the egress check runs on the request Wrap produced, right before
	// the dial: it sees the URL that is dialed, and since it leaves the body alone a
	// signature made in Wrap still matches the wire.
	Wrap(base http.RoundTripper, c AccessCredential) http.RoundTripper
	// Classify maps a provider response to the one outcome the core acts on.
	Classify(resp *http.Response, body []byte, err error) Outcome
	// Revoke is best effort. A nil error is not proof the provider revoked anything.
	Revoke(ctx context.Context, stored StoredCredentials, m ResolvedManifest) error
}

// Static is a Scheme whose stored credentials are a token or key the developer supplied (PUT
// /v1/agents/connections/{id}/credentials), handed out as they are and never renewed, such as
// a personal access token. Nobody consents to one, so a credential the provider rejects is
// fixed only by supplying another, never by a consent (AI-990). Revocation helpers skip
// Scheme.Revoke for Static schemes because they have no provider grant to revoke; a future
// static scheme that supports revocation should use a separate interface instead. It is
// optional: a scheme that does not implement it is not static.
type Static interface {
	// StaticCredential marks the scheme. It does nothing.
	StaticCredential()
}

// SecretValuer is a Scheme whose secret holds a name beside its secret values, such as
// api_key's header name beside its key. Exchange.RedactCredential takes out of an answer the
// values alone: an API's answer may name its own header, as its docs do, and that name is no
// secret (AI-3675 R1.1). It is optional: every string of the secret of a scheme that does not
// implement it is a secret value.
type SecretValuer interface {
	// SecretValues is each string of c's secret that is a secret value.
	SecretValues(c AccessCredential) []string
}

// IsStatic reports whether the scheme schemes names name is Static. An unknown name is not.
func IsStatic(schemes map[string]Scheme, name string) bool {
	_, ok := schemes[name].(Static)
	return ok
}

// TokenSharer is an optional Scheme interface for stored credentials whose tokens a provider
// can reuse across consents, such as a refresh token or an access token that a later consent
// adds scopes to. A scheme that does not implement it falls back to comparing stored payloads.
type TokenSharer interface {
	// SharesToken reports whether a and b hold any non-empty token in common, so revoking
	// one at the provider could invalidate the other.
	SharesToken(a, b StoredCredentials) bool
}

// CredentialsShareToken reports whether previous and current share a token so revoking
// previous at the provider could invalidate current. Schemes implementing TokenSharer compare
// their own fields; other schemes match only when scheme, version, and payload bytes match.
func CredentialsShareToken(schemes map[string]Scheme, previous, current StoredCredentials) bool {
	if previous.Scheme == "" || previous.Scheme != current.Scheme {
		return false
	}
	if sharer, ok := schemes[previous.Scheme].(TokenSharer); ok {
		return sharer.SharesToken(previous, current)
	}
	return previous.Version == current.Version && subtle.ConstantTimeCompare(previous.Payload, current.Payload) == 1
}

// Exporter is a Scheme whose access credential the app's backend may take and send to the
// provider itself (T45, AI-874). It is optional: a scheme that does not implement it exports
// nothing.
type Exporter interface {
	// Export is c, a credential this scheme issued, as the backend sends it. It never holds
	// what the router renews c with, such as a refresh token. A credential the scheme did not
	// issue, or one it cannot tell the client of, is an error.
	Export(c AccessCredential) (ExportedCredential, error)
}

// ExportedCredential is an access credential as the app's backend sends it.
type ExportedCredential struct {
	// Header is the HTTP field it goes in. Value is the whole field value, so a bearer token
	// is "Bearer <token>" (RFC 6750 section 2.1). Value is left out of JSON, and so out of a
	// structured log line, and redacted by String and GoString.
	Header string
	Value  string `json:"-"`
	// ExpiresAt is zero when the provider gave no expiry.
	ExpiresAt time.Time
	// Client is the registration of the OAuth client the grant was issued to. It is empty for
	// a credential no OAuth client issued, such as an API key the customer supplied.
	Client ClientRegistrationMethod
}

// String keeps Value out of any %v or %s.
func (e ExportedCredential) String() string {
	return "ExportedCredential{Header:" + e.Header + " Client:" + string(e.Client) + " Value:redacted}"
}

// GoString keeps Value out of %#v, which ignores String.
func (e ExportedCredential) GoString() string {
	return e.String()
}

// BeginInput is what a scheme needs to start acquiring a credential for one connection.
type BeginInput struct {
	Ref      ConnectionRef
	Manifest ResolvedManifest
	// RedirectURI is where an interactive scheme sends the browser back to.
	RedirectURI string
}

// BeginOutput is either an authorize URL with state to keep, or Done.
type BeginOutput struct {
	AuthorizeURL string
	// State is scheme-private (PKCE verifier, client registration). The core seals it into
	// the attempt and hands it back to Complete; the scheme never stores it itself.
	State json.RawMessage
	// Done means no interaction is needed and Complete can run at once.
	Done bool
}

// CompleteInput carries whatever arrived to finish an acquisition.
type CompleteInput struct {
	Ref      ConnectionRef
	Manifest ResolvedManifest
	// State is what Begin returned, unsealed.
	State json.RawMessage
	// Query is the full callback query, not only code and state, because capture rules
	// and the BeforeComplete hook read parameters a provider adds (realmId, hmac).
	Query url.Values
	// Supplied is what the developer gave a non-interactive scheme: an API key, a token,
	// a client secret. It is secret and goes into StoredCredentials, never into AccountInfo.
	Supplied map[string]string
}

// RetrieveOptions is what the resolver asks of one Retrieve, beside the stored credentials.
// The zero value asks for nothing: the scheme renews only inside its own margin and has no
// checkpoint to call, as when a test calls Retrieve directly.
type RetrieveOptions struct {
	// ValidUntil is when the access credential must still work: the call's
	// CredentialRequest.Deadline. A scheme that can renew renews a credential that expires
	// at or before it, as it renews one inside its own margin. Zero asks for nothing more
	// than the margin.
	ValidUntil time.Time
	// Checkpoint commits, under the credential store's lock, that the outcome is not known
	// yet (CredentialStore.Update's checkpoint). A scheme calls it right before a request it
	// cannot take back, such as spending a rotating refresh token, and sends nothing when it
	// fails, so a crash or a lost answer is never followed by the same request again. Nil
	// has nothing to commit.
	Checkpoint func() error
	// Refused says the provider refused the access credential stored holds now
	// (CredentialRequest.Refused): its expiry no longer says it works. A scheme that can
	// renew renews it, whatever that expiry, as it renews one that is due; one that cannot
	// returns it as it would otherwise. A provider's clock ahead of the router's, or a token
	// it ended early, is how a credential that has not expired gets refused.
	Refused bool
}

// AccountInfo is what Complete learned that is public: it is stored on the connection,
// outside the sealed StoredCredentials, so it can be read and shown without the key.
type AccountInfo struct {
	// AccountID is the provider-side identity the manifest's identity rule produced. A
	// reconnect that yields a different one is a different account, not an update.
	AccountID string
	// Metadata holds the values capture rules named: instance_url, realm_id, team_id.
	Metadata map[string]string
	// Scopes are the scopes the provider says it granted.
	Scopes []string
	// Unverified names the Metadata values read from a callback query that a request with
	// the access token must confirm before they are trusted. When an identity part is
	// among them, AccountID is unverified too.
	Unverified []string
}

// StoredCredentials is scheme-private and sealed as one blob, bound to tenant, connection and
// revision. Only Scheme says what is in Payload, so a new scheme adds no column and
// re-shaping one scheme's payload never re-seals another's.
type StoredCredentials struct {
	Scheme  string          `json:"scheme"`
	Version int             `json:"version"`
	Payload json.RawMessage `json:"payload"`
}

// String keeps Payload, the long-lived secret, out of any %v or %s. JSON still carries it,
// because the marshaled bytes are what gets sealed.
func (s StoredCredentials) String() string {
	return "StoredCredentials{Scheme:" + s.Scheme + " Version:" + strconv.Itoa(s.Version) + " Payload:redacted}"
}

// GoString keeps Payload out of %#v, which ignores String.
func (s StoredCredentials) GoString() string {
	return s.String()
}

// LogValue keeps Payload out of slog, whose JSON handler would otherwise marshal it.
func (s StoredCredentials) LogValue() slog.Value {
	return slog.GroupValue(slog.String("scheme", s.Scheme), slog.Int("version", s.Version), slog.String("payload", "redacted"))
}

// AccessCredential is what one request needs. It never reaches a log or the model: the secret is
// unexported, left out of JSON, and redacted by String and GoString.
type AccessCredential struct {
	Scheme    string
	ExpiresAt time.Time
	// Revision is the CredentialState.Revision of the StoredCredentials it came from. The
	// resolver sets it, and Resolver.Invalidate reads it back; a scheme leaves it zero.
	Revision int
	secret   json.RawMessage
}

// NewAccessCredential is how a scheme in its own package builds an AccessCredential at all, since the
// secret field is unexported.
func NewAccessCredential(scheme string, expiresAt time.Time, secret json.RawMessage) AccessCredential {
	return AccessCredential{Scheme: scheme, ExpiresAt: expiresAt, secret: secret}
}

// Secret is for the scheme that issued the credential, in Wrap and Export. Nothing else reads it.
func (c AccessCredential) Secret() json.RawMessage {
	return c.secret
}

// String keeps the secret out of any %v or %s, which is how most log lines are made.
func (c AccessCredential) String() string {
	return "AccessCredential{Scheme:" + c.Scheme + " ExpiresAt:" + c.ExpiresAt.String() + " secret:redacted}"
}

// GoString keeps the secret out of %#v, which ignores String.
func (c AccessCredential) GoString() string {
	return c.String()
}

// OutcomeKind is one of the few things the core does after a provider answers. It is a
// string so the zero value is no outcome at all, not OK.
type OutcomeKind string

const (
	// OutcomeOK means the call worked.
	OutcomeOK OutcomeKind = "ok"
	// OutcomeInvalidGrant means the provider rejected the grant; only a reconnect helps.
	OutcomeInvalidGrant OutcomeKind = "invalid_grant"
	// OutcomeTransient means the provider failed in a way a later attempt may not.
	OutcomeTransient OutcomeKind = "transient"
	// OutcomeUncertain means the request may have taken effect but the answer was lost,
	// so a rotated refresh token must not be replayed.
	OutcomeUncertain OutcomeKind = "uncertain"
	// OutcomeScopeRequired means the grant lacks a scope or a claims challenge was issued.
	OutcomeScopeRequired OutcomeKind = "scope_required"
	// OutcomeRateLimited means the provider asked to slow down.
	OutcomeRateLimited OutcomeKind = "rate_limited"
)

// Outcome is a classified provider response.
type Outcome struct {
	Kind OutcomeKind
	// Scopes is, for ScopeRequired, the union to ask for.
	Scopes []string
	// Claims is, for ScopeRequired, a claims challenge to pass back on consent.
	Claims     string
	RetryAfter time.Duration
	// Code is the error code the provider answered with, such as invalid_grant (RFC 6749
	// section 5.2), for a log line; empty when it named none. Never its body.
	Code string
	// Description is the error_description the provider answered with (RFC 6749 section 5.2),
	// for a log line, as LoggedDescription keeps it: what the request carried that it echoes
	// redacted, its URLs kept to their host, at most DescriptionBytes; empty when it gave none.
	// The classification never reads it, and no error text the caller or the model sees holds it.
	Description string
}

// OutcomeError is a failed AccessCredential or Revoke with the outcome it was classified as, so the
// resolver acts on Outcome (errors.As) without knowing the scheme. Err says what happened
// and, like every error a scheme returns, carries no secret.
type OutcomeError struct {
	Outcome Outcome
	Err     error
}

func (e *OutcomeError) Error() string {
	return string(e.Outcome.Kind) + ": " + e.Err.Error()
}

func (e *OutcomeError) Unwrap() error {
	return e.Err
}

// EndpointError is an endpoint the router refused to call. It says the same whatever refused
// it, for a caller to read: Err tells a name that does not resolve from one that resolves to a
// private address, and is for logs (LoggedError).
type EndpointError struct {
	Endpoint string
	Err      error
}

func endpointErrorMessage(endpoint string) string {
	return fmt.Sprintf("the endpoint %q must be an https URL of a public host that has a DNS record", endpoint)
}

func (e *EndpointError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return endpointErrorMessage(e.Endpoint)
}

func (e *EndpointError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// HostsLogged is an error whose text names URLs a log line keeps to their scheme and host
// (KeepHosts), since their paths can carry a token: oauth2code's DiscoveryError names a
// connector's endpoint and the well-known URLs built from its path, and a custom connector's
// URL can hold a token in its path, such as https://host/mcp/s/<token>/mcp (AI-4862). Core
// imports no adapter, so the adapter's error says it with this method.
type HostsLogged interface {
	error
	LoggedWithHostsOnly()
}

// LoggedError is err as a log line has it: with why an EndpointError was refused, when one was,
// and its endpoint kept to its scheme and host (capped at 200 bytes) or "<url>". An error with
// text written for the log (LoggedText) is logged as that text alone, since its message can quote
// what a caller or a provider sent. An error that wraps a HostsLogged is logged with every URL
// kept to its scheme and host, or "<url>".
func LoggedError(err error) string {
	if isNilValue(err) {
		return ""
	}
	loggedText, redactHosts := inspectLoggedError(err)
	if loggedText != "" {
		return loggedText
	}
	if redactHosts {
		return keepHostsInError(err)
	}
	return err.Error()
}

// isNilValue returns true for nil and typed-nil errors because typed nils bypass == nil checks and panic on dereference.
func isNilValue(err error) bool {
	if err == nil {
		return true
	}
	rv := reflect.ValueOf(err)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}

// inspectLoggedError avoids errors.As because stdlib errors.As calls Unwrap on typed-nil children and panics.
func inspectLoggedError(err error) (loggedText string, redactHosts bool) {
	var seenLoggedText bool
	walkError(err, func(node error) bool {
		if !seenLoggedText {
			if written, ok := node.(interface{ LoggedText() string }); ok {
				seenLoggedText = true
				loggedText = written.LoggedText()
				if loggedText != "" {
					return false
				}
			}
		}
		switch node.(type) {
		case HostsLogged, *EndpointError:
			redactHosts = true
		}
		return true
	})
	return loggedText, redactHosts
}

func walkError(err error, visit func(error) bool) bool {
	if isNilValue(err) {
		return true
	}
	if !visit(err) {
		return false
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			if !walkError(child, visit) {
				return false
			}
		}
	case interface{ Unwrap() error }:
		return walkError(wrapped.Unwrap(), visit)
	}
	return true
}

// errors.As cannot find the inner *url.Error because net/http formats Location parse errors with %v.
const unparseableLocation = "failed to parse Location header"

type collapsedErrorPrefix struct {
	fixed string
	delim string
}

// malformedHTTPResponsePrefixes lists net/textproto and net/http response errors we collapse because their suffixes quote raw provider lines that can hold secrets.
var malformedHTTPResponsePrefixes = []collapsedErrorPrefix{
	{fixed: "malformed MIME header initial line", delim: ":"},
	{fixed: "malformed MIME header line", delim: ":"},
	{fixed: "malformed MIME header: missing colon", delim: ":"},
	{fixed: "unsupported transfer encoding", delim: ":"},
	{fixed: "too many transfer encodings", delim: ":"},
	{fixed: "malformed HTTP response", delim: ` "`},
	{fixed: "malformed HTTP status code", delim: ` "`},
	{fixed: "malformed HTTP version", delim: ` "`},
	{fixed: "bad Content-Length", delim: ` "`},
	{fixed: "invalid empty Content-Length", delim: ` "`},
	{fixed: "http: message cannot contain multiple Content-Length headers", delim: "; got ["},
	{fixed: "bad trailer key", delim: ` "`},
}

func collapseMalformedHTTPResponse(text string) (string, bool) {
	bestIdx := -1
	bestLen := 0
	for _, p := range malformedHTTPResponsePrefixes {
		if idx := strings.Index(text, p.fixed+p.delim); idx >= 0 && (bestIdx < 0 || idx < bestIdx) {
			bestIdx = idx
			bestLen = len(p.fixed)
		}
	}
	if bestIdx >= 0 {
		return text[:bestIdx+bestLen], true
	}
	return text, false
}

// HostOnlyURLOr reduces raw to scheme://host capped at quote.Limit, or returns fallback, because
// paths, queries, userinfo, opaque URLs, and unsafe or invalid hostnames can leak secrets.
func HostOnlyURLOr(raw, fallback string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Opaque != "" || hasUnsafeHost(parsed.Host) || hasInvalidHostname(parsed.Host, parsed.Hostname()) {
		return fallback
	}
	return quote.Value(parsed.Scheme + "://" + parsed.Host)
}

func hostOnlyURL(raw string) string {
	return HostOnlyURLOr(raw, redactedURL)
}

// hasUnsafeHost rejects %, ", \, spaces, and non-printable runes because parsed hosts can carry decoded IPv6 zones, quote escapes, or invisible separators.
func hasUnsafeHost(host string) bool {
	for _, r := range host {
		if r == '%' || r == '"' || r == '\\' || !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func keepHostsInError(err error) string {
	return KeepHosts(replaceURLErrors(err.Error(), err))
}

type urlReplacement struct {
	raw       string
	sanitized string
	indirect  bool
}

func replaceURLErrors(text string, err error) string {
	var replacements []urlReplacement
	collectURLErrors(err, &replacements)
	return applyURLReplacements(text, replacements)
}

type textPiece struct {
	text string
	done bool
}

func applyURLReplacements(text string, replacements []urlReplacement) string {
	replaced, _ := applyURLReplacementsTracked(text, replacements)
	return replaced
}

type indexedURLReplacement struct {
	urlReplacement
	origIdx int
}

func applyURLReplacementsTracked(text string, replacements []urlReplacement) (string, []bool) {
	if len(replacements) == 0 {
		return text, nil
	}
	sorted := make([]indexedURLReplacement, len(replacements))
	for i, r := range replacements {
		sorted[i] = indexedURLReplacement{urlReplacement: r, origIdx: i}
	}
	// Direct replacements sort before indirect EndpointError.Err ones in the same raw group
	// so hidden inner errors never take a sibling's slot.
	slices.SortStableFunc(sorted, func(a, b indexedURLReplacement) int {
		if c := cmp.Or(cmp.Compare(len(b.raw), len(a.raw)), cmp.Compare(a.raw, b.raw)); c != 0 {
			return c
		}
		if a.indirect != b.indirect {
			if !a.indirect {
				return -1
			}
			return 1
		}
		return 0
	})
	matched := make([]bool, len(replacements))
	pieces := []textPiece{{text: text}}
	for i := 0; i < len(sorted); {
		j := i + 1
		for j < len(sorted) && sorted[j].raw == sorted[i].raw {
			j++
		}
		pieces = replaceGroup(pieces, sorted[i:j], matched)
		i = j
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, p := range pieces {
		b.WriteString(p.text)
	}
	return b.String(), matched
}

// replaceGroup applies group entries in order across pieces not marked done because identical
// raw strings can wrap different inner errors.
func replaceGroup(pieces []textPiece, group []indexedURLReplacement, matched []bool) []textPiece {
	raw := group[0].raw
	out := make([]textPiece, 0, len(pieces))
	idx := 0
	for _, p := range pieces {
		if p.done {
			out = append(out, p)
			continue
		}
		rest := p.text
		for {
			pos := strings.Index(rest, raw)
			if pos < 0 {
				break
			}
			if pos > 0 {
				out = append(out, textPiece{text: rest[:pos]})
			}
			entry := group[min(idx, len(group)-1)]
			matched[entry.origIdx] = true
			out = append(out, textPiece{text: entry.sanitized, done: true})
			idx++
			rest = rest[pos+len(raw):]
		}
		if rest != "" {
			out = append(out, textPiece{text: rest})
		}
	}
	return out
}

func collectURLErrors(err error, out *[]urlReplacement) {
	if isNilValue(err) {
		return
	}
	if u, ok := err.(*url.Error); ok {
		var inner string
		if !isNilValue(u.Err) {
			inner = replaceURLErrors(u.Err.Error(), u.Err)
			if strings.HasPrefix(inner, unparseableLocation+" ") {
				inner = unparseableLocation
			}
		}
		sanitized := fmt.Sprintf("%s %q: %s", u.Op, hostOnlyURL(u.URL), inner)
		*out = append(*out, urlReplacement{raw: u.Error(), sanitized: sanitized})
		return
	}
	if e, ok := err.(*EndpointError); ok {
		sanitized := endpointErrorMessage(hostOnlyURL(e.Endpoint))
		if !isNilValue(e.Err) {
			innerStart := len(*out)
			collectURLErrors(e.Err, out)
			// EndpointError omits Err from its own Error() string, so descendant replacements
			// are marked indirect and only apply when an outer error quotes Err again.
			for i := innerStart; i < len(*out); i++ {
				(*out)[i].indirect = true
			}
			sanitized += ": " + applyURLReplacements(e.Err.Error(), (*out)[innerStart:])
		}
		*out = append(*out, urlReplacement{raw: e.Error(), sanitized: sanitized})
		return
	}
	before := len(*out)
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			collectURLErrors(child, out)
		}
	case interface{ Unwrap() error }:
		collectURLErrors(wrapped.Unwrap(), out)
	}
	// collectURLErrors applies child replacements before collapsing so already-redacted siblings in errors.Join stay intact.
	raw := err.Error()
	sanitized, matched := applyURLReplacementsTracked(raw, (*out)[before:])
	if fixed, ok := collapseMalformedHTTPResponse(sanitized); ok {
		*out = append((*out)[:before], urlReplacement{raw: raw, sanitized: fixed})
	} else {
		// We drop child replacements that matched no unconsumed piece of err.Error() because an
		// omitted child can otherwise rewrite a sibling with the same text.
		kept := (*out)[:before]
		for i, r := range (*out)[before:] {
			if matched[i] {
				kept = append(kept, r)
			}
		}
		*out = kept
	}
}
