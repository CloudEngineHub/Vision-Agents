// Package policy enforces what an organization and its apps have decided about spend, data
// handling, prompt injection, which models may be used, how usage is labelled and what one
// end user may spend in a day, and what the operator has decided about an organization's
// money: whether it is suspended, its credit, and its spend hard limit.
//
// An organization's policy is a floor its apps can tighten and cannot loosen: a data policy
// is the stricter of the two, prompt injection is screened if either turns it on, only a
// model both allow may be routed to, and the organization's tags win over the app's. That is
// the only reading under which an organization's setting means anything, since an app that
// could switch it off would make it a suggestion. A daily quota per end user is the other way
// round: each number is the most specific set of a named user's own, the app's and the
// organization's, so an app may raise its organization's default and a user their app's.
//
// The customer's spend limits are rows of their own (store.Limit), one per subject, level and
// interval: on the organization, an app, a key, an end user, a usage category or a team. Work
// is refused once any subject it counts for has no room left under its limit, the most
// specific level's, so the organization's limit still refuses an app whose own has room.
//
// Admit is asked before every routed session and every LLM response, an in-process agent's
// speech included, so it answers from memory. What an app's policies say is its decision,
// read through the store's cache and refreshed in the background once older than Settings.Fresh.
// What its organization may do with money is its account, read by two loops per Enforcer, for
// every organization in use at once: its standing from the usage service every Fresh, and its
// limits every Fresh with what their subjects spent, from the usage service's counters every
// SpendEvery (or summed from Postgres with no usage service). Work recorded since those reads
// is held against it by usage id until a read that counts it has landed. The price is that an
// organization can overshoot by what it starts before its last unit of work is recorded.
package policy

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/rueidis"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tracing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

var tracer = tracing.Tracer("policy")

// joinTimeout bounds every read of an app's policies: in the background, and the one a request
// with no decision yet waits on.
const joinTimeout = 2 * time.Second

// tierTTL is how long an organization's tier is cached in memory before organizations.tier
// is read again from Postgres.
const tierTTL = 10 * time.Second

// maxTierReadAttempts bounds how many times tier retries after overlapping invalidations.
const maxTierReadAttempts = 3

// Settings are how an Enforcer reads money. Production passes Mode and Usage; the rest have
// defaults, which tests shorten.
type Settings struct {
	// Mode is how much of credit, the spend hard limit and spend limits is enforced; empty is
	// enforce.
	Mode config.LimitsMode
	// Usage is the usage service. Nil: money is read from Postgres, with no credit, no tier and
	// no spend hard limit, as a deployment that bills nobody runs.
	Usage *usage.Client
	// Counters is the Redis the usage service keeps every subject's spend in, which the
	// customer's limits are read from. Nil: with a usage service, its spend is read from the
	// service itself every Fresh.
	Counters rueidis.Client
	// Fresh is how often the standings and the customer's limits are read, and how old a
	// decision gets before it is read again in the background; 5 s.
	Fresh time.Duration
	// SpendEvery is how often the limited subjects' spend is read from Counters; 1 s.
	SpendEvery time.Duration
	// SumEvery is how often the limited subjects' spend is summed from Postgres with no usage
	// service, and the shard asked which held rows it shipped; 10 s. What this router spends is
	// held against them at once, so this is how soon another router's is counted.
	SumEvery time.Duration
	// MaxStale is how long an account answers after its last read before its tier's fail
	// mode decides, for its balance and for its limits alike; 60 s.
	MaxStale time.Duration
	// FirstRead is how long an admission waits for the first read of an account's standing, of
	// its limits, or of what a limited subject spent, before its tier's fail mode decides; 250 ms.
	FirstRead time.Duration
	// Idle is how long an unused decision or account is kept; 10 minutes.
	Idle time.Duration
	// PendingTTL is how long a hold waits for its row to reach the ledger before it is
	// dropped; 10 minutes.
	PendingTTL time.Duration
	// Holds is the Redis every router shares its holds through, so one organization spending
	// on several routers is counted on each. Nil: holds stay in this process.
	Holds rueidis.Client
	// FlushEvery is how often new and changed holds are written to Holds; 50 ms.
	FlushEvery time.Duration
	// HoldRefresh is how often the other routers' holds are read for subjects this process has
	// nothing to write for; 1 s.
	HoldRefresh time.Duration
	// FlushMaxLag is how long a change to a hold may wait to be written to Holds before
	// billable work is refused (ErrSpendCheckUnavailable); 10 s.
	FlushMaxLag time.Duration
	// Now says which UTC day and month the spend hard limit and budgets are counted in;
	// time.Now.
	Now func() time.Time
	// BalanceNotices takes the warnings that an organization's credit is running out
	// (NewBalanceNotices). Nil warns nobody, which only tests do: cmd/router sets it whenever
	// there is a store, and New refuses to run without one.
	BalanceNotices publish.Enqueuer[BalanceWarning]
	// LimitHits is told of every refusal of an organization at its credit, Stream's spend hard
	// limit or its own spend limits, and in shadow of every one that would have been, on the
	// admission's goroutine: it must not block. Nil tells nobody.
	LimitHits publish.Publisher[LimitHit]
	// UnfundedHourlyLimitMicros caps aggregate billable spend across all unfunded organizations
	// (usage.Standing.Funded == false) in a UTC hour; 0 disables the hourly cap.
	UnfundedHourlyLimitMicros int64
	// UnfundedDailyLimitMicros caps aggregate billable spend across all unfunded organizations
	// (usage.Standing.Funded == false) in a UTC day; 0 disables the daily cap.
	UnfundedDailyLimitMicros int64
	// UnfundedKeyPrefix namespaces the shared Redis keys of the unfunded spend circuit breaker.
	// Empty uses "unfunded"; tests set a unique prefix to isolate parallel suites on Redis DB 0.
	UnfundedKeyPrefix string
}

// LimitHit is an organization refused at a money limit, or one that would have been in shadow.
type LimitHit struct {
	OrganizationID string
	AppID          string
	Tier           string
	// Kind is store.LimitNoCredit, store.LimitSpendHardLimit or store.LimitSpendLimit.
	Kind string
	// Enforced says the work was refused; false is shadow, which admitted it.
	Enforced bool
	// Message is the refusal as the caller is, or would have been, answered.
	Message string
	// NothingGranted says a refusal at no credit came while the organization's granted credit,
	// net of refunds and revocations, was nothing, such as a trial not yet claimed, rather than
	// after it spent what it had.
	NothingGranted bool
}

// Defaults of Settings.
const (
	defaultFresh       = 5 * time.Second
	defaultSpendEvery  = time.Second
	defaultSumEvery    = 10 * time.Second
	defaultMaxStale    = time.Minute
	defaultFirstRead   = 250 * time.Millisecond
	defaultIdle        = 10 * time.Minute
	defaultPendingTTL  = 10 * time.Minute
	defaultFlushEvery  = 50 * time.Millisecond
	defaultHoldRefresh = time.Second
	defaultFlushMaxLag = 10 * time.Second
)

func (s Settings) withDefaults() Settings {
	if s.Mode == "" {
		s.Mode = config.LimitsEnforce
	}
	if s.Fresh <= 0 {
		s.Fresh = defaultFresh
	}
	if s.SpendEvery <= 0 {
		s.SpendEvery = min(defaultSpendEvery, s.Fresh)
	}
	if s.SumEvery <= 0 {
		s.SumEvery = defaultSumEvery
	}
	if s.MaxStale <= 0 {
		s.MaxStale = defaultMaxStale
	}
	if s.FirstRead <= 0 {
		s.FirstRead = defaultFirstRead
	}
	if s.Idle <= 0 {
		s.Idle = defaultIdle
	}
	if s.PendingTTL <= 0 {
		s.PendingTTL = defaultPendingTTL
	}
	if s.FlushEvery <= 0 {
		s.FlushEvery = defaultFlushEvery
	}
	if s.HoldRefresh <= 0 {
		s.HoldRefresh = defaultHoldRefresh
	}
	if s.FlushMaxLag <= 0 {
		s.FlushMaxLag = defaultFlushMaxLag
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	return s
}

// Enforcer answers what a customer's policies and its organization's money allow. A nil
// Enforcer allows everything.
//
// Every read of the policies fails open, as the daily quota does: a database blip should not
// become an outage of everything the policies were protecting. Money fails as the
// organization's tier says: when its account has gone unread for MaxStale, or when its first
// read does not land within FirstRead.
type Enforcer struct {
	config   *store.Store
	logger   *slog.Logger
	settings Settings

	mu        sync.Mutex
	decisions map[string]decision
	// asked numbers each read of a decision as it is asked, so of two reads under way at once
	// the one asked later is kept, whichever lands first. forgotten counts the times Save dropped
	// decisions, so a read under way when a policy was saved keeps nothing.
	asked     uint64
	forgotten uint64
	// warming is the apps whose decision is being read in the background on their behalf.
	warming sync.Map
	// members remembers the organization each app was last seen under in this process,
	// so money and policy checks still know it during a Postgres blip.
	members sync.Map
	// tiers is each organization's tier cached from organizations.tier.
	tiersMu sync.Mutex
	tiers   map[string]tierSeen
	// tierGen counts tier drops so an in-flight Tier read discards stale results.
	tierGen uint64
	// now is the clock the tiers are kept by.
	now func() time.Time
	// userQuotaLogs throttles (quota.Throttle) the line a user's own quota that cannot be read logs, to once a minute per customer.
	userQuotaLogs quota.Throttle

	money money
	// localBookings are the bookings of a router with no shared Redis.
	localBookings localBookings
}

// tierSeen is an organization's tier, empty when none is known, and when it was last read. read
// is false until a read of the tier succeeds, so an organization with no tier and one whose tier
// is not read yet differ.
type tierSeen struct {
	tier string
	at   time.Time
	read bool
}

// decision is what an app's policies say. Read through the store's cache, so from process memory once
// read, and refreshed in the background once older than Fresh.
type decision struct {
	floor  options.DataPolicy
	models []string
	tags   routing.Tags
	screen bool
	// failClosed refuses a response the screen could not check, the same way as a flagged one.
	failClosed bool
	// ownApp is a customer that must act in a Stream app of its own.
	ownApp bool
	// toolOutput is the longest a session keeps what its tools were given and gave back.
	toolOutput options.Retention
	// resumeHistory is how the app's sessions are handed back a conversation they carry on.
	resumeHistory store.ResumeHistory
	// organization is the one the app is in, empty while it is not known.
	organization string
	// balanceWarning is the balance its organization's policy warns at, over its tier's; nil
	// where it sets none.
	balanceWarning *int64
	// appQuota and organizationQuota are the daily limits per end user the app's and the
	// organization's policies set, nil where they set none.
	appQuota          *store.Quota
	organizationQuota *store.Quota
	// unread is a decision made without the policies, which could not be read.
	unread error
	// read is when the policies were read, used when Admit last answered with it, and
	// refreshing whether a read of it is under way.
	read       time.Time
	used       time.Time
	refreshing bool
	// asked is the number of the read it was made from (Enforcer.asked).
	asked uint64
}

// New returns an Enforcer reading policies from the configuration store and money as the
// settings say, and starts its money loop, which Close stops. With Mode off no money is read.
func New(config *store.Store, settings Settings, logger *slog.Logger) (*Enforcer, error) {
	if config == nil {
		return nil, errors.New("policy: a configuration store is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	e := &Enforcer{
		config: config, logger: logger, settings: settings.withDefaults(),
		decisions: map[string]decision{}, tiers: map[string]tierSeen{}, now: time.Now,
	}
	e.money.start(e)
	return e, nil
}

// Close stops the money loop and waits for it. Admit keeps answering from what it last read.
func (e *Enforcer) Close() {
	if e == nil {
		return
	}
	e.money.stop()
}

// Admit refuses an owner whose organization is suspended, says in Admission.Spend why the
// owner's work may spend no money when it may not, and says what every one of the customer's
// requests is held to. The owner's key, user and categories are the subjects the customer's
// limits are checked for, beside its organization and app. It answers from memory: a customer
// it has no decision for has its policies read now, through the store's cache, and its first standing
// waited for, up to FirstRead.
func (e *Enforcer) Admit(ctx context.Context, owner routing.Owner) (routing.Admission, error) {
	return e.admit(ctx, owner, false)
}

// AdmitRunning is Admit for work already running, such as a sandbox, which a refusal stops: its
// Spend counts what was spent, not what is set aside, so no reservation refuses it, its own
// lease included. A suspended organization, a balance spent as a warning reads it, and a spend
// hard limit or a customer's limit whose ledger is reached still do, and what could not be
// checked is answered as Admit answers it.
func (e *Enforcer) AdmitRunning(ctx context.Context, owner routing.Owner) (routing.Admission, error) {
	return e.admit(ctx, owner, true)
}

// admit is Admit, or with spent AdmitRunning.
func (e *Enforcer) admit(ctx context.Context, owner routing.Owner, spent bool) (routing.Admission, error) {
	customerID := owner.CustomerID
	if e == nil || customerID == "" {
		return routing.Admission{}, nil
	}
	ctx, span := tracer.Start(ctx, "policy.admit")
	defer span.End()
	decided := e.decide(ctx, customerID)
	refusal, spend, grants := e.spendable(ctx, owner, decided, spent)
	limits, tier, unfunded, available := e.money.inForce(decided.organization)
	models := decided.models
	if limits != nil && len(limits.AllowedModels) > 0 {
		var policyModels *[]string
		if models != nil {
			policyModels = &models
		}
		tierModels := limits.AllowedModels
		models = allowedByBoth(&tierModels, policyModels)
	}
	return routing.Admission{
		DataPolicy: decided.floor, Models: models, Tags: decided.tags, OrganizationID: decided.organization,
		Spend: spend, Grants: grants, Limits: limits, LimitsTier: tier, Unfunded: unfunded, Available: available,
	}, stack.Wrap(refusal)
}

// Attribute says who a customer's work is billed to, that organization's tier now and the tags
// their policies lay over it, for a row written after the work. It reads no money, and keeps
// no decision: a lookup that fails is the caller's to try again, where Admit would keep
// allowing every request on the decision a failed read made.
func (e *Enforcer) Attribute(ctx context.Context, customerID string) (routing.Admission, error) {
	if e == nil || customerID == "" {
		return routing.Admission{}, nil
	}
	e.mu.Lock()
	cached, ok := e.decisions[customerID]
	e.mu.Unlock()
	if ok && cached.unread == nil && time.Since(cached.read) < 2*e.settings.Fresh {
		return routing.Admission{Tags: cached.tags, OrganizationID: cached.organization, OrganizationTier: e.tier(ctx, cached.organization)}, nil
	}
	app, organization, organizationID, err := e.policies(ctx, customerID)
	if err != nil {
		return routing.Admission{}, stack.Wrap(err)
	}
	return routing.Admission{Tags: labelled(organization, app), OrganizationID: organizationID, OrganizationTier: e.tier(ctx, organizationID)}, nil
}

// Quota returns what one of a customer's end users may spend in a day, each number the first
// set of the user's own policy, the app's, the organization's and defaults. A limit of zero
// is no cap. A policy that could not be read leaves the level below it in place; a user's own
// is then marked Unread, so a debit still counts what they spend.
//
// The app's and the organization's numbers come from the app's decision in memory. Whether
// any of the app's users has a policy of their own is read through the store's cache, not the
// decision, which another router's write does not drop: the next request after one is saved
// is held to it. Only a user of such an app is looked up.
func (e *Enforcer) Quota(ctx context.Context, customerID, userID string, defaults quota.Limits) quota.Quota {
	held := quota.Default(defaults)
	if e == nil || customerID == "" {
		return held
	}
	decided := e.decide(ctx, customerID)
	held = layered(held, decided.organizationQuota, quota.Setter{Level: quota.LevelOrganization, ID: decided.organization})
	held = layered(held, decided.appQuota, quota.Setter{Level: quota.LevelApp, ID: customerID})
	if userID == "" {
		return held
	}
	reading, cancel := context.WithTimeout(ctx, joinTimeout)
	defer cancel()
	// An app whose users cannot be told apart is taken to have some with a policy, so each is
	// looked up, and one that fails holds them to the app's quota.
	if some, err := e.config.Policies.HasUsers(reading, customerID); err == nil && !some {
		return held
	}
	own, err := e.config.Policies.Get(reading, store.ScopeUser, store.UserScopeID(customerID, userID))
	if err != nil {
		if e.userQuotaLogs.Due(customerID, time.Minute) {
			e.logger.Error("could not read a user's own quota, holding them to their app's",
				"app_id", customerID, "error", err)
		}
		held.Unread = true
		return held
	}
	return layered(held, own.Quota, quota.Setter{Level: quota.LevelUser, ID: userID})
}

// layered is held with the numbers set lays over it, each one by.
func layered(held quota.Quota, set *store.Quota, by quota.Setter) quota.Quota {
	if set == nil {
		return held
	}
	if set.MessagesPerUserPerDay != nil {
		held.Messages = quota.Limit{PerDay: *set.MessagesPerUserPerDay, By: by}
	}
	if set.TokensPerUserPerDay != nil {
		held.Tokens = quota.Limit{PerDay: *set.TokensPerUserPerDay, By: by}
	}
	return held
}

// Join starts reading an app's decision and its organization's account in the background if
// this process has neither, so by the time the caller's work is admitted both are in memory.
func (e *Enforcer) Join(ctx context.Context, appID, organizationID string) {
	if e == nil || appID == "" {
		return
	}
	e.warm(ctx, appID)
	if organizationID == "" {
		return
	}
	e.members.Store(appID, organizationID)
	e.money.want(organizationID)
}

// DropOrganization drops cached tier and decisions for an organization (and optionally an app)
// after an upsert through the management API.
func (e *Enforcer) DropOrganization(organizationID, appID string) {
	if e == nil {
		return
	}
	if organizationID != "" {
		e.tiersMu.Lock()
		delete(e.tiers, organizationID)
		e.tierGen++
		e.tiersMu.Unlock()
		e.changed(store.ScopeOrganization, organizationID)
	}
	if appID != "" {
		e.members.Delete(appID)
		e.changed(store.ScopeApp, appID)
	}
}

// DropTier clears an organization's cached tier unless a fresh entry already matches expected,
// and always invalidates in-flight tier reads so they cannot overwrite it. It wakes the balance
// loop only when the cached tier differs: each wake reads every organization's standing, and the
// proxy rechecks an unchanged tier about once a minute per organization.
func (e *Enforcer) DropTier(organizationID, expected string) {
	if e == nil || organizationID == "" {
		return
	}
	e.tiersMu.Lock()
	e.tierGen++
	cur, ok := e.tiers[organizationID]
	same := ok && expected != "" && cur.tier == expected
	if same && e.now().Sub(cur.at) < tierTTL {
		e.tiersMu.Unlock()
		return
	}
	delete(e.tiers, organizationID)
	e.tiersMu.Unlock()
	if !same {
		e.money.tierChanged(organizationID)
	}
}

// warm starts reading an app's decision in the background when this process has none. It
// lands as a decision's read does (keep), over one made meanwhile from a read asked before it.
func (e *Enforcer) warm(ctx context.Context, appID string) {
	e.mu.Lock()
	_, known := e.decisions[appID]
	e.mu.Unlock()
	if known {
		return
	}
	if _, already := e.warming.LoadOrStore(appID, struct{}{}); already {
		return
	}
	go func() {
		defer e.warming.Delete(appID)
		e.mu.Lock()
		asked, forgotten := e.ask(), e.forgotten
		e.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), joinTimeout)
		defer cancel()
		decided, err := e.configuration(ctx, appID)
		if err != nil {
			// The request that comes next reads them itself, and says so if it cannot.
			return
		}
		now := time.Now()
		decided.read, decided.used = now, now
		e.mu.Lock()
		if e.forgotten == forgotten {
			e.keep(appID, decided, asked)
		}
		e.mu.Unlock()
		e.money.want(decided.organization)
	}()
}

// tier returns an organization's tier from organizations.tier, cached in memory for tierTTL.
func (e *Enforcer) tier(ctx context.Context, organizationID string) string {
	if organizationID == "" {
		return ""
	}
	for range maxTierReadAttempts {
		now := e.now()
		e.tiersMu.Lock()
		seen, known := e.tiers[organizationID]
		if known && now.Sub(seen.at) < tierTTL {
			e.tiersMu.Unlock()
			return seen.tier
		}
		gen := e.tierGen
		e.tiersMu.Unlock()

		recorded, err := e.config.Organizations.Tier(ctx, organizationID)

		e.tiersMu.Lock()
		if e.tierGen == gen {
			current := e.tiers[organizationID]
			if err == nil {
				current.tier, current.read = recorded, true
			}
			current.at = e.now()
			e.tiers[organizationID] = current
			e.tiersMu.Unlock()
			return current.tier
		}
		e.tiersMu.Unlock()
	}
	// All attempts raced with drops, so return one last read without caching stale data.
	recorded, err := e.config.Organizations.Tier(ctx, organizationID)
	if err == nil {
		return recorded
	}
	e.tiersMu.Lock()
	seen := e.tiers[organizationID]
	e.tiersMu.Unlock()
	return seen.tier
}

// RequiresOwnStreamApp reports whether a customer must act in a Stream app of its own. It is
// the one thing here that fails closed: a policy that could not be read is taken to
// require it, since the other answer writes a customer into an app it may have been kept
// out of on purpose.
func (e *Enforcer) RequiresOwnStreamApp(ctx context.Context, customerID string) (bool, error) {
	if e == nil || customerID == "" {
		return false, nil
	}
	decided := e.decide(ctx, customerID)
	if decided.unread != nil {
		return true, decided.unread
	}
	return decided.ownApp, nil
}

// DataPolicy is what a customer's app and organization require of what happens to the data of all
// their work. It fails closed, as RequiresOwnStreamApp does: a policy that could not be read is
// an error, since the other answer hands health data to a vendor the customer ruled out.
func (e *Enforcer) DataPolicy(ctx context.Context, customerID string) (options.DataPolicy, error) {
	if e == nil || customerID == "" {
		return options.DataPolicy{}, nil
	}
	decided := e.decide(ctx, customerID)
	return decided.floor, decided.unread
}

// ToolOutputRetention is the longest a customer's sessions may keep what their tools were
// given and gave back: the shorter of the app's and the organization's, empty when neither
// says. It fails closed, as RequiresOwnStreamApp does: a policy that could not be read keeps
// nothing, since the other answer stores what a customer may have said must not be.
func (e *Enforcer) ToolOutputRetention(ctx context.Context, customerID string) (options.Retention, error) {
	if e == nil || customerID == "" {
		return "", nil
	}
	decided := e.decide(ctx, customerID)
	if decided.unread != nil {
		return options.RetentionNone, decided.unread
	}
	return decided.toolOutput, nil
}

// ResumeHistory is how a customer's sessions are handed back a conversation they carry on,
// as its app's and organization's policies set it; an agent config and a session may say
// otherwise. A policy that could not be read is the router's default, except that it sets
// include_tools to false. The app or organization may have turned the tool calls off, and a
// thread session would otherwise get them by default.
func (e *Enforcer) ResumeHistory(ctx context.Context, customerID string) store.ResumeHistory {
	if e == nil || customerID == "" {
		return store.ResumeHistory{}
	}
	decided := e.decide(ctx, customerID)
	if decided.unread != nil {
		return store.ResumeHistory{IncludeTools: new(false)}
	}
	return decided.resumeHistory
}

func resumeHistoryOf(document store.PolicyDocument) store.ResumeHistory {
	if document.ResumeHistory == nil {
		return store.ResumeHistory{}
	}
	return *document.ResumeHistory
}

// Save replaces a scope's policy and drops the decisions it may have changed, so the next
// request of this process reads them again.
func (e *Enforcer) Save(ctx context.Context, scope store.PolicyScope, id string, document store.PolicyDocument) error {
	if err := e.config.Policies.Upsert(ctx, &store.Policy{Scope: scope, ScopeID: id, Document: document}); err != nil {
		return err
	}
	e.changed(scope, id)
	return nil
}

// Delete removes a scope's policy, drops the decisions it may have changed, and reports
// whether there was one.
func (e *Enforcer) Delete(ctx context.Context, scope store.PolicyScope, id string) (bool, error) {
	err := e.config.Policies.Delete(ctx, scope, id)
	if err != nil && !errors.Is(err, store.ErrNoPolicy) {
		return false, err
	}
	e.changed(scope, id)
	return err == nil, nil
}

// changed drops the decisions a write of one scope's policy may have changed: the app's, for
// the app or one of its users, and every one for an organization.
func (e *Enforcer) changed(scope store.PolicyScope, id string) {
	switch scope {
	case store.ScopeApp:
		e.forget(id)
		return
	case store.ScopeUser:
		if appID, _, ok := store.SplitUserScopeID(id); ok {
			e.forget(appID)
			return
		}
	}
	e.mu.Lock()
	clear(e.decisions)
	e.forgotten++
	e.mu.Unlock()
}

// decide answers from the customer's decision whatever its age and starts a background
// refresh when it is older than Fresh. With no decision at all, the policies are read now,
// through the store's cache, so a data policy or a model allow-list is never skipped; the money is
// left to the loop, which admits until it lands.
func (e *Enforcer) decide(ctx context.Context, customerID string) decision {
	now := time.Now()
	e.mu.Lock()
	cached, ok := e.decisions[customerID]
	if ok {
		cached.used = now
		due := !cached.refreshing && now.Sub(cached.read) >= e.settings.Fresh
		if due {
			cached.refreshing = true
		}
		e.decisions[customerID] = cached
		e.mu.Unlock()
		if due {
			go e.refresh(context.WithoutCancel(ctx), customerID)
		}
		return cached
	}
	asked, forgotten := e.ask(), e.forgotten
	e.mu.Unlock()

	// The request waits on this read, so it is bounded on its own as the background ones are.
	reading, cancel := context.WithTimeout(ctx, joinTimeout)
	decided, err := e.configuration(reading, customerID)
	cancel()
	if err != nil {
		// This request is admitted, which is what a budget the customer set for itself can
		// afford; its money is read apart. Nothing is kept, so the next request reads again,
		// and a read in the background keeps the decision when it lands.
		e.logger.Error("could not read a customer's policies, allowing the request",
			"app_id", customerID, "error", err)
		decided.unread = err
		e.warm(ctx, customerID)
		return decided
	}
	decided.read, decided.used = now, now
	e.mu.Lock()
	// A policy saved while this was read answers this request, and the next reads it again.
	if e.forgotten == forgotten {
		e.keep(customerID, decided, asked)
	}
	e.mu.Unlock()
	e.money.want(decided.organization)
	return decided
}

// refresh reads a customer's decision again in the background and puts it in memory, unless the
// one there was made from a read asked after this one. A read that fails keeps the decision
// there, and tries again after Fresh.
func (e *Enforcer) refresh(ctx context.Context, customerID string) {
	e.mu.Lock()
	asked, forgotten := e.ask(), e.forgotten
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), joinTimeout)
	defer cancel()
	decided, err := e.configuration(ctx, customerID)
	now := time.Now()
	e.mu.Lock()
	current, ok := e.decisions[customerID]
	if e.forgotten != forgotten || ok && current.asked > asked {
		// A policy saved while it was read, or replaced by a read asked after this one.
		e.mu.Unlock()
		return
	}
	if err != nil && !ok {
		// Nothing to answer with: the next request reads it again.
		e.mu.Unlock()
		return
	}
	if err != nil {
		current.read, current.refreshing = now, false
		e.decisions[customerID] = current
		e.mu.Unlock()
		e.money.failedRead("could not read a customer's policies again, answering with the last ones read", err, "app_id", customerID)
		return
	}
	decided.read, decided.used = now, now
	if ok {
		decided.used = current.used
	}
	e.keep(customerID, decided, asked)
	e.mu.Unlock()
	e.money.want(decided.organization)
}

// ask numbers a read of a decision about to start, under e.mu.
func (e *Enforcer) ask() uint64 {
	e.asked++
	return e.asked
}

// keep puts a decision made from the read numbered asked in memory, under e.mu. A read asked
// before the one the decision there was made from is older, and changes nothing.
func (e *Enforcer) keep(customerID string, decided decision, asked uint64) {
	if current, ok := e.decisions[customerID]; ok && current.asked > asked {
		return
	}
	decided.asked = asked
	e.decisions[customerID] = decided
}

// policies reads the app's policy, the organization it is in and the organization's policy.
func (e *Enforcer) policies(ctx context.Context, appID string) (app, organization store.PolicyDocument, organizationID string, err error) {
	read, err := e.config.Policies.OfApp(ctx, appID)
	if err != nil {
		return app, organization, "", err
	}
	app, organization, organizationID = read.App, read.Organization, read.OrganizationID
	// An app with no row in apps yet has no organization there. The organization it joined
	// under (Join) is the one whose floor applies: an app's first requests are not the ones
	// to escape it.
	if pending, ok := e.members.Load(appID); ok && organizationID == "" {
		organizationID, _ = pending.(string)
		if organizationID != "" {
			if organization, err = e.config.Policies.Get(ctx, store.ScopeOrganization, organizationID); err != nil {
				return app, organization, "", err
			}
		}
	}
	return app, organization, organizationID, nil
}

// labelled is the tags both policies lay over a request: the organization's over the app's, as
// both are over the request's.
func labelled(organization, app store.PolicyDocument) routing.Tags {
	return routing.Admission{Tags: organization.Tags}.Labelled(app.Tags)
}

// configuration reads what the app's and the organization's policies say. Spend limits are not
// policies: the limits loop reads them, with what their subjects spent.
func (e *Enforcer) configuration(ctx context.Context, appID string) (decision, error) {
	app, organization, organizationID, err := e.policies(ctx, appID)
	if err != nil {
		return decision{}, err
	}

	decided := decision{
		floor:  organization.DataPolicy.Floor().Stricter(app.DataPolicy.Floor()),
		models: allowedByBoth(organization.AllowedModels, app.AllowedModels),
		tags:   labelled(organization, app),
		screen: enabled(organization.PromptInjection) || enabled(app.PromptInjection),
		// Either scope asking for it is enough, so an app cannot loosen what its organization set.
		failClosed: enabled(organization.PromptInjectionFailClosed) || enabled(app.PromptInjectionFailClosed),
		// Either scope requiring it requires it: an app can ask for it and cannot opt out.
		ownApp:         enabled(organization.RequireOwnStreamApp) || enabled(app.RequireOwnStreamApp),
		resumeHistory:  resumeHistoryOf(app).Over(resumeHistoryOf(organization)),
		organization:   organizationID,
		balanceWarning: organization.BalanceWarningMicros,
		toolOutput:     organization.ToolOutputRetention.Shorter(app.ToolOutputRetention),
	}
	decided.appQuota, decided.organizationQuota = app.Quota, organization.Quota
	return decided, nil
}

// forget drops one customer's decision so the next request reads it again, and keeps whatever
// read of it is under way from putting back what it read.
func (e *Enforcer) forget(customerID string) {
	e.mu.Lock()
	delete(e.decisions, customerID)
	e.forgotten++
	e.mu.Unlock()
}

// inUse is the decisions used within Idle, by app, dropping the rest.
func (e *Enforcer) inUse(now time.Time) map[string]decision {
	e.mu.Lock()
	defer e.mu.Unlock()
	used := make(map[string]decision, len(e.decisions))
	for app, decided := range e.decisions {
		if now.Sub(decided.used) > e.settings.Idle {
			delete(e.decisions, app)
			continue
		}
		used[app] = decided
	}
	return used
}

// decided is the decision this process holds for an app, if any.
func (e *Enforcer) decided(appID string) (decision, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	decided, ok := e.decisions[appID]
	return decided, ok
}

func enabled(flag *bool) bool { return flag != nil && *flag }

// allowedByBoth is the models both scopes allow: nil where neither has a list, the one
// list where only one has, and what is on both where both have.
func allowedByBoth(organization, app *[]string) []string {
	switch {
	case organization == nil && app == nil:
		return nil
	case organization == nil:
		return append([]string{}, *app...)
	case app == nil:
		return append([]string{}, *organization...)
	}
	both := []string{}
	for _, model := range *app {
		if slices.Contains(*organization, model) {
			both = append(both, model)
		}
	}
	return both
}

// once is a throttle of one line, in Unix nanoseconds.
type once struct{ last atomic.Int64 }

func (o *once) due(every time.Duration) bool {
	now := time.Now().UnixNano()
	previous := o.last.Load()
	if previous != 0 && now-previous < every.Nanoseconds() {
		return false
	}
	return o.last.CompareAndSwap(previous, now)
}
