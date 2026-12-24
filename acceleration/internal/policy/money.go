package policy

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// ErrBudgetSpent is billable work past one of the customer's own spend limits on any subject
// but an end user: the organization, an app, a key, a category or a team. The message names
// which limit and when it resets.
var ErrBudgetSpent = errors.New("a spend limit is reached")

// ErrNoCredits is billable work asked for by an organization whose prepaid balance is spent, or
// whose balance could not be read for long enough that its tier refuses work it cannot bill.
var ErrNoCredits = errors.New("the organization has no credit left")

// ErrTopUpRequired is a purchase, such as a number or a 10DLC registration, asked for by an
// organization whose only credit is trial credit: Stream pays a vendor for it on the
// organization's behalf, which takes a top-up or credit from Stream's staff first.
var ErrTopUpRequired = errors.New("the organization has only trial credit: add credit first")

// ErrSuspended is any work asked for by an organization the operator has suspended. Why stays
// with the operator, as for a telephony suspension (internal/phone/phone.go).
var ErrSuspended = errors.New("the organization is suspended: contact support")

// ErrSystemLimit is billable work asked for by an organization that has spent its spend hard
// limit for the day or the month (usage.Limits.SpendHardLimit), whatever its credit.
var ErrSystemLimit = errors.New("the organization reached its spend hard limit")

// Code is the short code a refusal of money is known by, as the API answers it and a campaign
// records it, or "" for any other error.
func Code(err error) string {
	switch {
	case errors.Is(err, ErrSuspended):
		return errcode.AccountSuspended
	case errors.Is(err, ErrNoCredits):
		return errcode.InsufficientCredits
	case errors.Is(err, ErrTopUpRequired):
		return errcode.TopUpRequired
	case errors.Is(err, ErrSystemLimit):
		return errcode.SystemLimitReached
	case errors.Is(err, ErrBudgetSpent):
		return errcode.SpendLimitReached
	case errors.Is(err, ErrUserLimit):
		return errcode.UserLimitReached
	case errors.Is(err, ErrSpendCheckUnavailable):
		return errcode.SpendCheckUnavailable
	}
	return ""
}

// Refusal is a refusal of the kind Code names code, which Transient reports as unchecked says:
// one read back from where it was kept, such as a conversation's failed reply, which reads as its
// kind alone. It is nil for a code Code never gives.
func Refusal(code string, unchecked bool) error {
	for _, kind := range []error{ErrSuspended, ErrNoCredits, ErrTopUpRequired, ErrSystemLimit, ErrBudgetSpent, ErrUserLimit,
		ErrSpendCheckUnavailable} {
		if Code(kind) == code {
			return &refused{kind: kind, message: kind.Error(), unchecked: unchecked}
		}
	}
	return nil
}

// refused is a refusal of one of the kinds above, which reads as its message alone. resets is
// when a spent limit's window ends, zero for the rest. unchecked says the money could not be
// checked, rather than that it ran out. unheld says so for an organization with no paid credit
// whose hold the shared Redis could not check (Unheld). limit is the sandbox limit a sandbox
// refusal is over.
type refused struct {
	kind      error
	message   string
	resets    time.Time
	unchecked bool
	unheld    bool
	limit     string
}

func (r *refused) Error() string { return r.message }
func (r *refused) Unwrap() error { return r.kind }

// Unchecked is what Transient reports, as a lease reads it (routing.Lease).
func (r *refused) Unchecked() bool { return r.unchecked }

func refusedWith(kind error, format string, args ...any) error {
	return &refused{kind: kind, message: fmt.Sprintf(format, args...)}
}

// uncheckedWith is a refusal because the money could not be checked.
func uncheckedWith(kind error, format string, args ...any) error {
	return &refused{kind: kind, message: fmt.Sprintf(format, args...), unchecked: true}
}

// Transient reports whether err refuses billable work because the organization's money could
// not be checked (its balance or limits unread for too long, or holds not shared), rather than
// because it ran out: it passes again on its own once the check can be made, so whatever is
// under way should wait for that rather than end.
func Transient(err error) bool {
	var refusal *refused
	return errors.As(err, &refusal) && refusal.unchecked
}

// Unheld reports whether err is a refusal Transient reports for an organization with no paid
// credit, because the shared Redis could not check its hold. Work under way must not go on past
// it with no hold: nothing else keeps that organization within its balance on every router.
func Unheld(err error) bool {
	var refusal *refused
	return errors.As(err, &refusal) && refusal.unheld
}

// errUnreadable refuses billable work for an organization whose tier fails closed and whose
// balance was never read, or was not read for MaxStale.
var errUnreadable = uncheckedWith(ErrNoCredits, "the router cannot read the balance of the organization: try again later")

// errNoBalance is the refusal of billable work for an organization with no credit left.
var errNoBalance = refusedWith(ErrNoCredits, "the organization has no credit left: add credit first")

const (
	// standingsChunk is how many organizations one standings call asks about.
	standingsChunk = 100
	// readTimeout bounds one standings call, one read of limits or windows, and one sum.
	readTimeout = 5 * time.Second
	// countersTimeout bounds one read of the counters, which happens every SpendEvery; past it,
	// the subjects are read from the usage service instead.
	countersTimeout = time.Second
	// firstWindow is how long a batch of first reads gathers accounts before it is read, and
	// firstBatches how many batches are read at once.
	firstWindow  = 15 * time.Millisecond
	firstBatches = 4
	// standingBatches is how many batches of first standings are read at once. A stream starts
	// a batch every firstWindow, so 8 slots keep a read of up to 8 x 15 ms from making a call wait.
	standingBatches = 8
	// recheckTimeout bounds the wait for live standing reads before refusing with no credit,
	// and recheckConcurrency bounds how many run at once.
	recheckTimeout     = time.Second
	recheckConcurrency = 8
	// passTimeout bounds one pass of any loop.
	passTimeout = time.Minute
	// grantsTimeout bounds one read of the grants, on their own loop.
	grantsTimeout = 2 * time.Second
	// reconcileEvery is how often the rows the shards took since the last reconcile are
	// counted toward their grants, on a loop of its own, each pass within reconcileTimeout.
	reconcileEvery   = 10 * time.Minute
	reconcileTimeout = 2 * time.Minute
	// sumReads is how many subjects' spend is summed from Postgres at once, with no usage
	// service. Each is a sum over the request rows of every shard since its window began, so a
	// few at a time keep a slow Postgres from being asked for all of them together.
	sumReads = 4
	// logEvery spaces a failed read's error, and each organization's refusals in the log.
	logEvery = time.Minute
)

// The refusals the log and the would-refuse counter tell apart.
const (
	reasonSuspended      = "suspended"
	reasonUnreadable     = "balance_unreadable"
	reasonNoCredit       = "no_credit"
	reasonMaxRequestCost = "max_request_cost"
	reasonLimit          = "spend_limit"
	reasonUserLimit      = "user_limit"
	reasonLimitsRead     = "limits_unreadable"
)

// enforcers is every Enforcer of this process with a running loop, which the oldest-read gauge
// looks at.
var enforcers sync.Map

var (
	refreshErrors = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "admission_refresh_errors_total",
		Help:      "Background reads of a customer's policies, or of its organization's money, that failed and left the last ones answering",
	})
	wouldRefuse = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "admission_would_refuse_total",
		Help:      "Admissions that ROUTER_LIMITS_MODE=shadow admitted and enforce would have refused, by why",
	}, []string{"reason"})
	_ = promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "router",
		Name:      "admission_oldest_read_seconds",
		Help:      "How old the oldest read of an organization's money is, among the organizations in use; one never read counts from when it was first asked about",
	}, oldestRead)
)

func oldestRead() float64 {
	var oldest time.Duration
	enforcers.Range(func(key, _ any) bool {
		oldest = max(oldest, key.(*Enforcer).money.oldest())
		return true
	})
	return oldest.Seconds()
}

// money is what an Enforcer knows of each organization's money, and the two loops that read it:
// standings from the usage service every Fresh, and the customer's limits with what their
// subjects spent every SpendEvery (spend.go), so how fresh a balance is never waits on
// Postgres.
type money struct {
	enforcer *Enforcer
	settings Settings

	mu       sync.Mutex
	accounts map[string]*account
	// holdOf is the account each hold is kept under, by usage id, so an ack naming another
	// organization still finds it.
	holdOf map[uuid.UUID]string
	// failModes holds each tier's fail mode, from the last tier list or a standing that landed
	// after it. A standing of a tier with no row writes the default tier's entry and removes the
	// tier's own. It answers for an organization whose balance has not been read yet.
	failModes map[string]usage.FailMode
	// failModeAt is when a standing last wrote each tier's fail mode, so a tier list read before
	// that does not overwrite the newer mode.
	failModeAt map[string]time.Time
	// tiersListed is whether a tier list was read. Until then a tier with no mode in failModes is
	// unknown and waits for MaxStale; after, it follows the default tier's mode in failModes.
	tiersListed bool
	// shippedAt is when the limits loop last asked the shard which held rows it shipped.
	shippedAt time.Time

	kick, kickLimits, kickGrants chan struct{}
	// due is the warnings the last pass found due that the notices loop has not taken yet, and
	// kickNotices wakes it.
	due         []BalanceWarning
	notices     publish.Enqueuer[BalanceWarning]
	kickNotices chan struct{}
	// ctx is the loops', which the first reads an admission waits on run under too (reads);
	// stopping says stop has begun, after which no first read starts.
	ctx      context.Context
	cancel   context.CancelFunc
	loops    sync.WaitGroup
	reads    sync.WaitGroup
	stopping bool
	stopped  sync.Once
	// firstQueue is the accounts the batch of first reads gathering now will read, and
	// firstGathering whether one is; firstSlots bounds the batches read at once.
	firstQueue     map[string]bool
	firstGathering bool
	firstSlots     chan struct{}
	// standingQueue is the accounts the batch of first standings gathering now will read, in the
	// order they were asked, and standingGathering whether one is; standingSlots bounds the
	// batches read at once.
	standingQueue     []string
	standingGathering bool
	standingSlots     chan struct{}
	// recheckSlots bounds the live balance rechecks running at once.
	recheckSlots chan struct{}

	errorLogged once
	// tiersErrorLogged spaces the tier read's error on its own: a usage service without the tier
	// route fails it every Fresh, and that must not hide a failed standings read.
	tiersErrorLogged once
	refusals         quota.Throttle
	// waiting spaces the warning about holds that wait on a read, per account.
	waiting quota.Throttle

	// instance names this process's holds in the shared Redis (shared.go). dirty is every hold
	// changed since it was last written there, version numbers the changes, unflushedSince is
	// when the oldest unwritten one was made, and shared the keys each hold was last written
	// under. refreshedAt is when the keys in use were last read.
	instance       string
	dirty          map[uuid.UUID]dirtyHold
	version        uint64
	unflushedSince time.Time
	shared         map[uuid.UUID][]string
	refreshedAt    time.Time
	flushLogged    once
	// totals holds the shares of this router's holds, summed by shared key. Every write to the
	// shared Redis sends the sum as this router's total under that key (see totals.go).
	totals totals
	// checking counts, by usage id, the reservations that the shared Redis is checking now. A
	// flush skips these ids. flushing holds the flush pass in flight for each id, and a check of
	// that id waits for that pass.
	checking map[uuid.UUID]int
	flushing map[uuid.UUID]chan struct{}
	// turns is, by organization, the reservations that wait for or hold the one check in the
	// shared Redis this router runs for it at a time (reserve.go).
	turns map[string]*turn

	// unfunded caps aggregate billable spend across all unfunded organizations per UTC hour/day.
	unfunded unfundedBreaker
}

// account is what an organization may do with money, read from the usage service (or from
// Postgres with no usage service), only ever in the background. An app in no organization has
// one of its own (appAccount), for its limits alone.
type account struct {
	// standing is the tier's settings with the spend hard limit, status, balance and spend this
	// day and month.
	standing usage.Standing
	// limits are the customer's spend limits, indexed for lookup, and resets its resets of the
	// current windows, read every Fresh; limitsRead is when they last landed, zero until then,
	// and limitsFrom when that read was asked for. limited is whether it has any.
	limits     limitIndex
	resets     []store.UsageReset
	limitsRead time.Time
	limitsFrom time.Time
	limited    bool
	// grants are its live grants, read every Fresh apart from the limits once it has one, each
	// with what it had paid for; grantsFrom is when that read was asked for, which counts every
	// row counted toward them by then. grantHeld is what the holds count against each grant,
	// by id.
	grants     []grantState
	grantsFrom time.Time
	grantHeld  map[int64]int64
	// drawn is the grants the latest admission of each owner chose, by its subjects' keys,
	// which its rows name; dropped once unused for Idle.
	drawn map[string]drawn
	// subjects is every subject the work admitted here counted for, by its counter's key, with
	// what it spent at the last read of it.
	subjects map[string]*subjectSpend
	// readThrough asks the next read of the subjects' spend to go to the usage service rather
	// than its counters: an ack said the counters missed a row. countersFailed is when the
	// counters' Redis last failed a read, after which the service is read for Fresh.
	readThrough    bool
	countersFailed time.Time
	// reading is the first read an admission waits on (firstRead), nil when none is under way,
	// readingLate whether an admission gave up waiting on it, and firstFailed when the last of
	// those reads did not land.
	reading     chan struct{}
	readingLate bool
	firstFailed time.Time
	// rechecking is a live standing read triggered before refusing with no credit, nil when
	// none is under way; recheckFrom is when it was asked, and recheckLate says a waiter timed
	// out on it.
	rechecking  chan struct{}
	recheckFrom time.Time
	recheckLate bool
	// standingReading is the batch that reads the first standing, which admissions wait on
	// (firstStanding), nil when none is under way. firstMissed says an admission waited for the
	// first standing and none landed in time.
	standingReading chan struct{}
	firstMissed     bool
	// read is when the standing last landed, zero until the first. standingFrom is when the
	// last standing that landed was asked for, spentFrom when the last read of every limited
	// subject's spend that landed was, and throughFrom when the last of those that read the
	// usage service itself, rather than its counters, was: each counts every row its ledger had
	// by then. balanceFailed is when what the usage service has of the account last could not
	// be known: a standing that did not land, or the shard not answering which held rows it
	// shipped. spendFailed is when a read of its subjects' spend last did not land.
	read          time.Time
	standingFrom  time.Time
	spentFrom     time.Time
	throughFrom   time.Time
	balanceFailed time.Time
	spendFailed   time.Time
	// lastAck is when the usage service last acked a row of the account, and acksFailed when
	// release last found it acking none (ackless), which counts as a failed read of the limits.
	lastAck    time.Time
	acksFailed time.Time
	// wanted is when this process first asked for it, and used when it last did.
	wanted time.Time
	used   time.Time
	// holds is what this process recorded that the ledgers may not count yet, by usage id,
	// with its folds; folded is each usage id a fold carries, and folds the fold open for
	// each state.
	holds  map[uuid.UUID]*hold
	folded map[uuid.UUID]folded
	folds  map[fold]uuid.UUID
	// held is what the holds count against the balance, and windows what they count against
	// the spend hard limit and each subject's limits, kept as holds come and go so admission
	// reads a sum. reserved is the part of held that is reservations, work not recorded yet.
	held     int64
	reserved int64
	windows  map[window]int64
	// remote is what the other routers hold against each subject, by its counter's key, and
	// remoteGrants against each grant, as the shared Redis last answered; every figure counts
	// them as it counts this router's holds.
	remote       map[string]int64
	remoteGrants map[int64]int64
	// warning is the balance the organization's policy warns at, over its tier's, as the
	// decisions in use last said; nil where it sets none. noticed is, by kind, what the
	// organization had been granted when the last warning of that kind was written.
	warning *int64
	noticed map[string]int64
}

// subjectSpend is one subject's spend in the current window of each interval, as last read.
type subjectSpend struct {
	ref  usage.SubjectRef
	used time.Time
	// spent is by interval; a window that has since ended counts as nothing spent. read is when
	// that landed, zero until it has, and from when the read was asked for.
	spent map[usage.Interval]spentWindow
	read  time.Time
	from  time.Time
}

// spentWindow is what was spent in the window that starts at start.
type spentWindow struct {
	start  time.Time
	micros int64
}

// spentIn is what the subject spent in the interval's window that starts at start, as last
// read, and 0 when it was read in another window or never.
func (s *subjectSpend) spentIn(interval usage.Interval, start time.Time) int64 {
	if s == nil {
		return 0
	}
	if window, ok := s.spent[interval]; ok && window.start.Equal(start) {
		return window.micros
	}
	return 0
}

// start begins the loops, unless money is not enforced at all.
func (m *money) start(e *Enforcer) {
	m.enforcer, m.settings = e, e.settings
	m.accounts, m.holdOf, m.failModes = map[string]*account{}, map[uuid.UUID]string{}, map[string]usage.FailMode{}
	m.failModeAt = map[string]time.Time{}
	m.instance = uuid.NewString()
	m.unfunded.init(m.settings, e.logger)
	if m.settings.Mode == config.LimitsOff {
		return
	}
	m.kick, m.kickLimits, m.kickGrants = make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	m.kickNotices = make(chan struct{}, 1)
	m.notices = e.settings.BalanceNotices
	ctx, cancel := context.WithCancel(context.Background())
	m.ctx, m.cancel = ctx, cancel
	m.firstSlots = make(chan struct{}, firstBatches)
	m.standingSlots = make(chan struct{}, standingBatches)
	m.recheckSlots = make(chan struct{}, recheckConcurrency)
	enforcers.Store(e, struct{}{})
	m.loops.Add(5)
	go m.every(ctx, m.settings.Fresh, m.kick, m.pass)
	go m.every(ctx, m.settings.Fresh, m.kickNotices, m.noticesPass)
	go m.every(ctx, m.settings.SpendEvery, m.kickLimits, m.limitsPass)
	// Grants have a loop of their own, so a slow read of them never holds up the limits', and
	// so does their reconcile, so a long one never holds up reading them. It runs once at
	// start too, rather than a whole reconcileEvery on.
	go m.every(ctx, m.settings.Fresh, m.kickGrants, m.grantsPass)
	if m.settings.Holds != nil {
		m.loops.Add(1)
		go m.every(ctx, m.settings.FlushEvery, nil, m.flushPass)
	}
	db := e.config
	reconcile := func(ctx context.Context) { m.reconcilePass(ctx, db) }
	go func() {
		reconcile(ctx)
		m.every(ctx, reconcileEvery, nil, reconcile)
	}()
	if m.settings.Usage != nil {
		// The tiers are read at start too, so the first calls already know their tier's fail mode.
		m.loops.Add(1)
		go func() {
			m.tiersPass(ctx)
			m.every(ctx, m.settings.Fresh, nil, m.tiersPass)
		}()
	}
}

// tiersPass reads every tier's fail mode. A failed read keeps the fail modes known so far.
func (m *money) tiersPass(ctx context.Context) {
	started := time.Now()
	call, cancel := context.WithTimeout(ctx, readTimeout)
	tiers, err := m.settings.Usage.Tiers(call)
	cancel()
	if err != nil {
		m.failedReadSpacedBy(&m.tiersErrorLogged, "could not read the tiers, answering with the fail modes last read", err)
		return
	}
	modes := map[string]usage.FailMode{usage.DefaultTier: usage.BuiltInDefaultTier().FailMode}
	for _, tier := range tiers {
		modes[tier.Name] = tier.FailMode
	}
	m.mu.Lock()
	// A standing that landed while the list was read is newer, as when an operator changed or
	// deleted the tier meanwhile, so what it wrote stays until the next list.
	for tier, at := range m.failModeAt {
		if at.After(started) {
			if mode, ok := m.failModes[tier]; ok {
				modes[tier] = mode
			} else {
				delete(modes, tier)
			}
		}
	}
	m.failModes, m.tiersListed = modes, true
	m.mu.Unlock()
}

// stop ends the loops and waits for their passes to finish.
func (m *money) stop() {
	m.stopped.Do(func() {
		if m.cancel == nil {
			return
		}
		m.cancel()
		m.mu.Lock()
		m.stopping = true
		m.mu.Unlock()
		m.loops.Wait()
		m.reads.Wait()
		m.forgetFolded()
		enforcers.Delete(m.enforcer)
	})
}

// off says money is not enforced: nothing is read or held.
func (m *money) off() bool { return m == nil || m.settings.Mode == config.LimitsOff }

// want notes an organization in use, and asks both loops to read it at once when it has never
// been asked for.
func (m *money) want(organizationID string) {
	if organizationID == "" || m.off() {
		return
	}
	now := time.Now()
	m.mu.Lock()
	acct, known := m.accounts[organizationID]
	if !known {
		acct = &account{wanted: now}
		m.accounts[organizationID] = acct
	}
	acct.used = now
	m.mu.Unlock()
	if !known {
		m.wake()
	}
}

func (m *money) wake() {
	for _, kick := range []chan struct{}{m.kick, m.kickLimits} {
		nudge(kick)
	}
}

// tierChanged wakes the balance loop for a tracked organization
// so its standing refreshes immediately.
func (m *money) tierChanged(organizationID string) {
	if m.off() {
		return
	}
	m.mu.Lock()
	_, known := m.accounts[organizationID]
	m.mu.Unlock()
	if known {
		nudge(m.kick)
	}
}

// nudge asks a loop for a pass at once, unless one is already asked for.
func nudge(kick chan struct{}) {
	select {
	case kick <- struct{}{}:
	default:
	}
}

// every runs pass every interval, and at once when kicked, until ctx ends.
func (m *money) every(ctx context.Context, interval time.Duration, kick <-chan struct{}, pass func(context.Context)) {
	defer m.loops.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-kick:
		}
		pass(ctx)
	}
}

// inUse is every account in use. It drops the decisions and the accounts unused for Idle, an
// account only once it holds nothing, and makes an account for an organization, or an app in
// none, that a decision in use names and has none.
func (m *money) inUse(now time.Time) []string {
	keys := map[string]bool{}
	warnings := map[string]*int64{}
	for app, decided := range m.enforcer.inUse(now) {
		key := decided.organization
		if key == "" {
			key = appAccount(app)
		}
		keys[key] = true
		warnings[key] = decided.balanceWarning
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, acct := range m.accounts {
		if keys[key] {
			if acct.used.Before(now) {
				acct.used = now
			}
			acct.warning = warnings[key]
			continue
		}
		if now.Sub(acct.used) > m.settings.Idle && len(acct.holds) == 0 && acct.reading == nil && acct.rechecking == nil {
			// Its folds are gone, so the ids still remembered for them are given back to the
			// process's count.
			for id := range acct.folded {
				acct.forget(m, id)
			}
			delete(m.accounts, key)
			continue
		}
		keys[key] = true
	}
	for key := range keys {
		if m.accounts[key] == nil {
			m.accounts[key] = &account{wanted: now, used: now, warning: warnings[key]}
		}
	}
	return slices.Sorted(mapsKeys(keys))
}

// pass reads the standing of every organization in use from the usage service, in calls of
// standingsChunk, then lets go of the holds the reads now count, and hands the notices loop
// the organizations whose balance went down to low or exhausted, to warn (notify).
func (m *money) pass(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	keys := m.inUse(time.Now())
	if len(keys) == 0 {
		return
	}
	readFrom := time.Now()
	standings, landed, unread := m.standings(ctx, keys)
	m.queueNotices(m.landed(keys, standings, landed, unread, readFrom))
}

// landed keeps the standings a pass read, lets go of the holds they count, and returns the
// warnings now due.
func (m *money) landed(keys []string, standings map[string]usage.Standing, landed map[string]time.Time, unread map[string]bool, readFrom time.Time) []BalanceWarning {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	var due []BalanceWarning
	for _, key := range keys {
		acct := m.accounts[key]
		if acct == nil || readFrom.Before(acct.standingFrom) {
			continue
		}
		if standing, ok := standings[key]; ok {
			acct.standing, acct.read = standing, landed[key]
			if standing.OrganizationTier != "" && standing.Tier.FailMode != "" {
				// A tier with no row answers with the default tier's mode, so it is kept as that.
				tier := standing.OrganizationTier
				if standing.FallbackTier {
					// The tier may have lost its row since the list was read, so its old mode goes
					// at once, and a list read that started before now cannot bring it back.
					delete(m.failModes, tier)
					m.failModeAt[tier] = now
					tier = usage.DefaultTier
				}
				m.failModes[tier] = standing.Tier.FailMode
				m.failModeAt[tier] = now
			}
		}
		if unread[key] {
			acct.balanceFailed = now
		} else {
			acct.standingFrom = readFrom
		}
		m.release(key, acct, now)
		if warning, ok := m.noticeDue(key, acct); ok && !unread[key] {
			due = append(due, warning)
		}
	}
	return due
}

// standings reads the organizations' standings, each with the tier its last request carried,
// and says when each landed and which could not be read. With no usage service, and for an
// app's own account, every one is active and unlimited, with no credit to check.
func (m *money) standings(ctx context.Context, keys []string) (map[string]usage.Standing, map[string]time.Time, map[string]bool) {
	standings := make(map[string]usage.Standing, len(keys))
	landed := make(map[string]time.Time, len(keys))
	unread := map[string]bool{}
	asked := make([]string, 0, len(keys))
	now := time.Now()
	for _, key := range keys {
		if m.settings.Usage != nil && billed(key) {
			asked = append(asked, key)
			continue
		}
		standings[key] = usage.Standing{OrganizationID: key, Status: usage.AccountActive}
		landed[key] = now
	}
	for start := 0; start < len(asked); start += standingsChunk {
		part := asked[start:min(start+standingsChunk, len(asked))]
		query := usage.StandingQuery{Organizations: make([]usage.StandingOrganization, len(part))}
		for i, organization := range part {
			query.Organizations[i] = usage.StandingOrganization{OrganizationID: organization, OrganizationTier: m.enforcer.tier(ctx, organization)}
		}
		call, cancel := context.WithTimeout(ctx, readTimeout)
		answered, err := m.settings.Usage.Standings(call, query)
		cancel()
		if err != nil {
			for _, organization := range part {
				unread[organization] = true
			}
			m.failedRead("could not read organizations' standings, answering with the last ones read", err, "organizations", len(part))
			continue
		}
		now := time.Now()
		for _, standing := range answered {
			standings[standing.OrganizationID] = standing
			landed[standing.OrganizationID] = now
		}
		for _, organization := range part {
			if _, ok := standings[organization]; !ok {
				unread[organization] = true
			}
		}
	}
	return standings, landed, unread
}

// failedRead counts a background read that failed and logs it, at most once a minute.
func (m *money) failedRead(message string, err error, args ...any) {
	m.failedReadSpacedBy(&m.errorLogged, message, err, args...)
}

// failedReadSpacedBy is failedRead with the once-a-minute slot the caller names.
func (m *money) failedReadSpacedBy(logged *once, message string, err error, args ...any) {
	refreshErrors.Inc()
	if logged.due(logEvery) {
		m.enforcer.logger.Error(message, append(args, "error", err)...)
	}
}

// oldest is how long ago the oldest account in use was read, or asked for when it never was.
func (m *money) oldest() time.Duration {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	var oldest time.Duration
	for _, acct := range m.accounts {
		since := acct.read
		if since.IsZero() {
			since = acct.wanted
		}
		oldest = max(oldest, now.Sub(since))
	}
	return oldest
}

// spendable is what the organization's money says of the owner's work: a refusal of everything
// for a suspended organization, and otherwise why it may spend no money, if it may not. In
// shadow, both are counted and logged as would refuse and neither is returned; off, neither is
// worked out.
//
// The order is suspension, then the balance, then the spend hard limit, then the customer's
// limits. Nothing a customer writes lifts the spend hard limit. grants are those the work is
// drawn from past the limits it has spent. An account or a limited subject this process never
// read is read first, for at most FirstRead in all (firstRead, firstStanding). spent counts what
// was spent alone, for work already running (AdmitRunning).
func (e *Enforcer) spendable(ctx context.Context, owner routing.Owner, decided decision, spent bool) (refusal, spend error, grants []int64) {
	m := &e.money
	appID := owner.CustomerID
	organization := decided.organization
	if organization == "" {
		// Policies that could not be read name no organization; the one the app came in under
		// still has its money checked.
		if pending, ok := e.members.Load(appID); ok {
			organization, _ = pending.(string)
			decided.organization = organization
		}
	}
	if m.off() {
		return nil, nil, nil
	}
	if organization == "" {
		// An app in no organization bills nobody, and has only its own limits to keep to.
		organization = appAccount(appID)
	}
	deadline := time.Now().Add(m.settings.FirstRead)
	standing := m.askStanding(organization)
	m.firstRead(ctx, organization, owner, deadline)
	m.firstStanding(ctx, organization, standing, deadline)
	now := time.Now()
	m.mu.Lock()
	acct := m.accounts[organization]
	if acct == nil {
		m.mu.Unlock()
		m.want(organization)
		return nil, nil, nil
	}
	acct.used = now
	refusal, spend, reason, named := m.refusal(acct, organization, owner, decided, now, spent, &grants)
	seen := seenOf(acct)
	m.mu.Unlock()
	if reason == reasonNoCredit && m.recheckBalance(ctx, organization, now) {
		grants = nil
		now = time.Now()
		m.mu.Lock()
		if acct = m.accounts[organization]; acct != nil {
			acct.used = now
			refusal, spend, reason, named = m.refusal(acct, organization, owner, decided, now, spent, &grants)
			seen = seenOf(acct)
		}
		m.mu.Unlock()
	}
	refusal, spend = e.answer(organization, appID, refusal, spend, reason, named, seen, now)
	return refusal, spend, grants
}

// askStanding starts the first read of the standing of a billed account this process never
// read, and returns what an admission waits on for it, or nil when there is nothing to wait
// for. The read is made in a batch with the other accounts asked within firstWindow, so a burst
// of first calls makes one call to the usage service per standingsChunk accounts rather than one
// each.
func (m *money) askStanding(key string) chan struct{} {
	if !m.billing(key) || m.ctx == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acct := m.accounts[key]
	if acct == nil {
		m.mu.Unlock()
		m.want(key)
		m.mu.Lock()
		acct = m.accounts[key]
	}
	if acct == nil || m.stopping || !acct.read.IsZero() || acct.firstMissed {
		return nil
	}
	if acct.standingReading == nil {
		acct.standingReading = make(chan struct{})
		m.standingQueue = append(m.standingQueue, key)
		if !m.standingGathering {
			m.standingGathering = true
			m.reads.Add(1)
			go m.readStandings()
		}
	}
	return acct.standingReading
}

// readStandings reads one batch of first standings, and closes what each account's admissions
// wait on once it is done. The batch takes its accounts only once it holds a slot, and at most
// one standings call of them, so accounts asked while every slot is busy wait for the next free
// slot rather than for the batches queued before them.
func (m *money) readStandings() {
	defer m.reads.Done()
	select {
	case <-time.After(firstWindow):
	case <-m.ctx.Done():
	}
	var keys []string
	var due []BalanceWarning
	select {
	case m.standingSlots <- struct{}{}:
		keys = m.takeStandings(standingsChunk)
		ctx, cancel := context.WithTimeout(m.ctx, readTimeout)
		readFrom := time.Now()
		standings, landed, unread := m.standings(ctx, keys)
		cancel()
		<-m.standingSlots
		due = m.landed(keys, standings, landed, unread, readFrom)
	case <-m.ctx.Done():
		keys = m.takeStandings(math.MaxInt)
	}
	m.mu.Lock()
	for _, key := range keys {
		if acct := m.accounts[key]; acct != nil && acct.standingReading != nil {
			close(acct.standingReading)
			acct.standingReading = nil
		}
	}
	m.mu.Unlock()
	m.appendNotices(due)
}

// takeStandings takes up to most accounts from the queue of first standings, and starts the
// next batch for the rest.
func (m *money) takeStandings(most int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := min(most, len(m.standingQueue))
	keys := m.standingQueue[:n]
	m.standingQueue = m.standingQueue[n:]
	if len(m.standingQueue) == 0 {
		m.standingQueue, m.standingGathering = nil, false
	} else {
		m.reads.Add(1)
		go m.readStandings()
	}
	return keys
}

// firstStanding waits until deadline for the first standing askStanding asked for. The first
// work of an organization is then checked against its balance and its tier like later work. If
// no standing lands in time, the account is marked missed: a tier known to fail closed then
// refuses at once, and later admissions do not wait again.
func (m *money) firstStanding(ctx context.Context, key string, reading chan struct{}, deadline time.Time) {
	if reading == nil {
		return
	}
	timer := time.NewTimer(max(time.Until(deadline), 0))
	defer timer.Stop()
	select {
	case <-reading:
	case <-timer.C:
	case <-ctx.Done():
	}
	// A caller that hung up did not wait in vain, and the read may still land for the next one.
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	if acct := m.accounts[key]; acct != nil && acct.read.IsZero() {
		acct.firstMissed = true
	}
	m.mu.Unlock()
}

// keepStanding keeps a standing read outside the money loop, for one organization already in
// use, so admission sees it without waiting for the next pass.
func (m *money) keepStanding(key string, standing usage.Standing, readFrom, landedAt time.Time) {
	if key == "" || m.off() {
		return
	}
	due := m.landed(
		[]string{key},
		map[string]usage.Standing{key: standing},
		map[string]time.Time{key: landedAt},
		nil,
		readFrom,
	)
	m.appendNotices(due)
}

// recheckBalance reads one organization's standing from the usage service before refusing its
// work for lack of credit, so a grant or top-up that landed since the last pass admits at once.
// Only a read asked at or after since, when the admission began, can have seen credit that
// landed before it: a read asked earlier is waited out and the next one asked. Concurrent
// admissions share a read, and a stalled usage service costs at most one wait of recheckTimeout.
func (m *money) recheckBalance(ctx context.Context, key string, since time.Time) bool {
	if m.settings.Usage == nil || !billed(key) || m.ctx == nil {
		return false
	}
	timer := time.NewTimer(recheckTimeout)
	defer timer.Stop()
	for {
		m.mu.Lock()
		acct := m.accounts[key]
		if acct == nil || m.stopping {
			m.mu.Unlock()
			return false
		}
		if !acct.standingFrom.Before(since) {
			m.mu.Unlock()
			return true
		}
		rechecking := acct.rechecking
		switch {
		case rechecking != nil && acct.recheckLate:
			m.mu.Unlock()
			return false
		case rechecking == nil:
			rechecking = make(chan struct{})
			acct.rechecking, acct.recheckFrom, acct.recheckLate = rechecking, time.Now(), false
			m.reads.Add(1)
			go m.runRecheck(key, rechecking)
		}
		fresh := !acct.recheckFrom.Before(since)
		m.mu.Unlock()
		select {
		case <-rechecking:
			if fresh {
				return true
			}
		case <-timer.C:
			m.mu.Lock()
			if acct.rechecking == rechecking {
				acct.recheckLate = true
			}
			m.mu.Unlock()
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (m *money) runRecheck(key string, done chan struct{}) {
	defer m.reads.Done()
	var due []BalanceWarning
	select {
	case m.recheckSlots <- struct{}{}:
		ctx, cancel := context.WithTimeout(m.ctx, recheckTimeout)
		readFrom := time.Now()
		standings, landed, unread := m.standings(ctx, []string{key})
		cancel()
		<-m.recheckSlots
		due = m.landed([]string{key}, standings, landed, unread, readFrom)
	case <-m.ctx.Done():
	}
	m.mu.Lock()
	if acct := m.accounts[key]; acct != nil && acct.rechecking == done {
		acct.rechecking = nil
		acct.recheckLate = false
	}
	m.mu.Unlock()
	close(done)
	m.appendNotices(due)
}

// seen is what a refusal's log line says of the account, taken under m.mu.
type seen struct {
	why, tier              string
	balance, held, granted int64
	read                   time.Time
}

func seenOf(acct *account) seen {
	return seen{why: acct.standing.StatusReason, tier: acct.standing.OrganizationTier,
		balance: acct.standing.BalanceMicros, held: acct.held, granted: acct.standing.GrantedMicros, read: acct.read}
}

// limitKind is the kind of money limit a refusal's reason is, for Settings.LimitHits, or ""
// for a refusal that is not of one.
func limitKind(reason string) string {
	switch {
	case reason == reasonNoCredit:
		return store.LimitNoCredit
	case strings.HasSuffix(reason, "spend_hard_limit"):
		return store.LimitSpendHardLimit
	case reason == reasonLimit:
		return store.LimitSpendLimit
	}
	return ""
}

// limitHit tells Settings.LimitHits of a refusal at a money limit of a billed organization;
// granted is the credit the organization was granted net of refunds and revocations, as the
// refusal read it.
func (e *Enforcer) limitHit(organization, appID, tier, reason string, granted int64, enforced bool, refusal error) {
	kind := limitKind(reason)
	if e.settings.LimitHits == nil || kind == "" || refusal == nil || !billed(organization) {
		return
	}
	e.settings.LimitHits.Publish(LimitHit{
		OrganizationID: organization, AppID: appID, Tier: tier, Kind: kind, Enforced: enforced, Message: refusal.Error(),
		NothingGranted: kind == store.LimitNoCredit && granted <= 0,
	})
}

// answer is what an admission returns of a refusal worked out for the account: the refusal
// itself, logging why a suspended organization was refused; in shadow nothing, counted and
// logged as would refuse.
func (e *Enforcer) answer(organization, appID string, refusal, spend error, reason string, named []any, seen seen, now time.Time) (error, error) {
	m := &e.money
	if reason == "" {
		return refusal, spend
	}
	enforced := m.settings.Mode != config.LimitsShadow
	e.limitHit(organization, appID, seen.tier, reason, seen.granted, enforced, errors.Join(refusal, spend))
	args := who(organization)
	if billed(organization) {
		args = append(args, "app", appID)
	}
	if enforced {
		switch reason {
		case reasonSuspended:
			if seen.why != "" && m.refusals.Due(organization+"\x00suspended_reason", logEvery) {
				e.logger.Info("refused a suspended organization", append(args, "status_reason", seen.why)...)
			}
		case reasonUnfundedHourly:
			unfundedCircuitBreakerRefusals.WithLabelValues("hourly").Inc()
		case reasonUnfundedDaily:
			unfundedCircuitBreakerRefusals.WithLabelValues("daily").Inc()
		}
		return refusal, spend
	}
	wouldRefuse.WithLabelValues(reason).Inc()
	if m.refusals.Due(organization+"\x00"+reason, logEvery) {
		args = append(args, "reason", reason, "refusal", errors.Join(refusal, spend),
			"balance_micros", seen.balance, "held_micros", seen.held)
		if !seen.read.IsZero() {
			args = append(args, "read_age", now.Sub(seen.read).Round(time.Millisecond))
		}
		if reason == reasonSuspended {
			args = append(args, "status_reason", seen.why)
		}
		e.logger.Info("would refuse", append(args, named...)...)
	}
	return nil, nil
}

// refusal works spendable's answer out of the account, under m.mu, and names the reason, and
// for a spent limit the subject and the level it was spent at; grants is set to the grants the
// work is drawn from past spent limits. An account that is not billed is an app's in no
// organization, which keeps to its limits alone. spent leaves out what is set aside, for work
// already running: the balance is the one a warning reads (settledBalance), and the spend hard
// limit and the customer's limits are their ledgers alone, as the holds against them keep no
// reservation apart from what was recorded.
func (m *money) refusal(acct *account, key string, owner routing.Owner, decided decision, now time.Time, spent bool, grants *[]int64) (refusal, spend error, reason string, named []any) {
	isBilled := billed(key)
	billing := isBilled && m.settings.Usage != nil
	clock := m.settings.Now()
	// Most organizations limit nothing, and their admissions work out no subjects. One that
	// starts to has the subjects of its next admission read at once.
	var refs []usage.SubjectRef
	if acct.limited {
		refs = subjectsOf(owner, limitsOrganization(key))
		m.see(acct, refs, now)
	}
	if !acct.read.IsZero() && acct.standing.Status == usage.AccountSuspended {
		return ErrSuspended, nil, reasonSuspended, nil
	}
	if m.unshared(now) {
		return nil, errUnshared, reasonUnshared, nil
	}
	if acct.read.IsZero() {
		// No standing read yet: the balance and the spend hard limit admit until the account has
		// gone unread for MaxStale. Then the tier it was last seen on answers, or the default if
		// there is none. If an admission already waited in vain for a standing, a tier known to
		// fail closed answers at once. A tier this process has not learned yet keeps to
		// MaxStale. The customer's limits are read apart and apply once they land.
		if billing && m.failsClosed(acct, decided.organization) &&
			(now.Sub(acct.wanted) > m.settings.MaxStale || acct.firstMissed && m.failModeKnown(decided.organization)) {
			return nil, errUnreadable, reasonUnreadable, nil
		}
	} else {
		standing := acct.standing
		if billing && now.Sub(acct.read) > m.settings.MaxStale && standing.Tier.FailMode != usage.FailOpen {
			return nil, errUnreadable, reasonUnreadable, nil
		}
		// The balance counts every hold, the other routers' included; a limit only those made
		// in the window it is in now, and every one of the other routers' (they are short-lived,
		// so near a window's start this errs towards refusing).
		remote := acct.remoteOrganization(key)
		available := standing.BalanceMicros - acct.held - remote
		if spent {
			available = acct.settledBalance()
		}
		if billing && available <= 0 {
			return nil, errNoBalance, reasonNoCredit, nil
		}
		for _, interval := range []usage.Interval{usage.Daily, usage.Monthly} {
			pending := acct.heldAgainstLimit(interval, clock) + remote
			if spent {
				pending = 0
			}
			if err := overHardLimit(standing, interval, pending, clock); err != nil {
				return nil, err, string(interval) + "_spend_hard_limit", nil
			}
		}
		if isBilled && !standing.Funded {
			if err, reason := m.unfunded.check(clock); err != nil {
				return nil, err, reason, nil
			}
		}
	}
	// Limits read MaxStale ago, or a limited subject's spend read then or never, are answered as
	// the tier says, as a balance is. Limits never read admit: the background read lands within
	// seconds, which bounds what is spent past one. An account last read with no limit keeps
	// admitting, since a limit is written to the Postgres it cannot read; and with no usage
	// service there is no tier, and every account admits.
	if acct.limited && m.settings.Usage != nil && m.limitsStale(acct, refs, now) && m.failsClosed(acct, decided.organization) {
		return nil, uncheckedWith(ErrBudgetSpent, "the router cannot read the spend limits of the %s: try again later",
			noun(key)), reasonLimitsRead, nil
	}
	verdict := acct.overLimits(refs, clock, spent)
	*grants = verdict.grants
	// Work already running is recorded on the grants its own admissions chose.
	if refs != nil && !spent {
		acct.noteDrawn(refs, verdict.grants, now)
	}
	if verdict.refusal != nil {
		reason := reasonLimit
		if verdict.ref.Subject == usage.SubjectUser {
			reason = reasonUserLimit
		}
		return nil, verdict.refusal, reason, []any{"subject", verdict.ref.Subject, "level", verdict.limit.Level,
			"interval", verdict.limit.Interval, "limit_id", verdict.limit.ID}
	}
	return nil, nil, "", nil
}

// limitsVerdict is what the customer's limits say of one owner's work: the refusal of the first
// subject with no room left under one of its limits and no grant to draw on, with that subject
// and limit; and the grants it is drawn from past the limits it has spent.
type limitsVerdict struct {
	refusal error
	ref     usage.SubjectRef
	limit   store.Limit
	grants  []int64
}

// overLimits is what the limits say of the subjects, checked in the order subjectsOf gives. A
// subject with no room under one of its limits is admitted on its grant, when it has one with
// something left, which lifts every interval of that subject and nothing else; with none, it is
// refused, naming of the limits spent the one whose window ends last, which is when it may spend
// again (Retry-After for an end user). The first refusal is the answer; the later subjects are
// still looked at, so work let through anyway, as shadow lets it, is drawn from their grants.
// ledger counts what the subjects' ledgers say they spent alone, not what is held against them.
func (a *account) overLimits(refs []usage.SubjectRef, now time.Time, ledger bool) limitsVerdict {
	var verdict limitsVerdict
	if len(a.limits) == 0 {
		return verdict
	}
	grantsHeld := a.grantsHeld()
	for _, ref := range refs {
		key := ref.Key(usage.CounterPrefix)
		spend := a.subjects[key]
		var spent store.Limit
		var resets time.Time
		for _, interval := range usage.Intervals {
			limit, ok := resolve(a.limits, ref, interval)
			if !ok {
				continue
			}
			start, end := usage.Window(interval, now)
			baseline := baselineOf(a.resets, ref, interval, start)
			held := a.windows[window{subject: key, interval: string(interval), start: start.Unix()}] + a.remote[key]
			if ledger {
				held = 0
			}
			if room(limit, baseline, spend.spentIn(interval, start), held) > 0 {
				continue
			}
			if end.After(resets) {
				spent, resets = limit, end
			}
		}
		if resets.IsZero() {
			continue
		}
		if grant, ok := grantFor(a.grants, grantsHeld, ref, now); ok {
			verdict.grants = append(verdict.grants, grant.grant.ID)
			continue
		}
		if verdict.refusal == nil {
			verdict.refusal, verdict.ref, verdict.limit = limitRefusal(spent, ref, resets), ref, spent
		}
	}
	return verdict
}

// drawn is the grants an owner's latest admission chose, and when.
type drawn struct {
	grants []int64
	at     time.Time
}

// noteDrawn keeps, under m.mu, the grants an admission of work counting for refs chose, so the
// work's row names those (Spent) rather than what the limits say once it is done. Only an
// account with grants keeps any.
func (a *account) noteDrawn(refs []usage.SubjectRef, grants []int64, now time.Time) {
	if len(a.grants) == 0 && len(a.drawn) == 0 {
		return
	}
	if a.drawn == nil {
		a.drawn = map[string]drawn{}
	}
	a.drawn[subjectsKeyOf(refs)] = drawn{grants: grants, at: now}
}

// drawnFor is the grants the latest admission of work counting for refs chose; with none made
// here, what admission would choose now.
func (a *account) drawnFor(refs []usage.SubjectRef, now time.Time) []int64 {
	if chosen, ok := a.drawn[subjectsKeyOf(refs)]; ok {
		return slices.Clone(chosen.grants)
	}
	return a.overLimits(refs, now, false).grants
}

// subjectsKeyOf is the subjects' counter keys joined, as a hold's subjectsKey.
func subjectsKeyOf(refs []usage.SubjectRef) string {
	keys := make([]string, len(refs))
	for i, ref := range refs {
		keys[i] = ref.Key(usage.CounterPrefix)
	}
	return strings.Join(keys, subjectsSeparator)
}

// see notes, under m.mu, that work counted for the subjects, and asks the limits loop to read
// at once what one with a limit that was never read has spent.
func (m *money) see(acct *account, refs []usage.SubjectRef, now time.Time) {
	if acct.subjects == nil {
		acct.subjects = map[string]*subjectSpend{}
	}
	unread := false
	for _, ref := range refs {
		key := ref.Key(usage.CounterPrefix)
		spend := acct.subjects[key]
		if spend == nil {
			spend = &subjectSpend{ref: ref}
			acct.subjects[key] = spend
		}
		spend.used = now
		if spend.read.IsZero() && limited(acct.limits, ref) {
			unread = true
		}
	}
	if unread && m.kickLimits != nil {
		nudge(m.kickLimits)
	}
}

// failsClosed reports whether the tier refuses billable work it cannot check. It uses the standing
// once one landed, else the tier the organization was last seen on, and an unknown fail mode
// counts as closed. The caller holds m.mu.
func (m *money) failsClosed(acct *account, organization string) bool {
	if !acct.read.IsZero() && acct.standing.Tier.FailMode != "" {
		return acct.standing.Tier.FailMode != usage.FailOpen
	}
	mode, _ := m.tierFailMode(organization)
	return mode != usage.FailOpen
}

// failModeKnown reports, under m.mu, whether this process knows the fail mode of the
// organization's tier.
func (m *money) failModeKnown(organization string) bool {
	_, known := m.tierFailMode(organization)
	return known
}

// tierFailMode returns the fail mode of the tier the organization was last seen on, and whether
// it is known. Once the tier list was read, a tier with no row, or no tier, gets the default tier's.
// The fail mode is not known while this process has not read the organization's tier, since its
// tier may have a row of its own. The caller holds m.mu.
func (m *money) tierFailMode(organization string) (usage.FailMode, bool) {
	tier, read := m.enforcer.knownTier(organization)
	if !read {
		return "", false
	}
	if mode, ok := m.failModes[tier]; ok {
		return mode, true
	}
	// With no tier list read, a default tier standing says nothing about a tier it did not name:
	// those keep the answer given before the list existed (closed).
	if !m.tiersListed {
		return "", false
	}
	// This is the mode an organization on the default tier reads too, so a standing of that tier
	// that landed after the list counts for both.
	return m.failModes[usage.DefaultTier], true
}

// overHardLimit is the refusal for an organization with no room left under its spend hard limit
// for the interval: the limit, less what the standing says it spent in the current window, less
// what is held. A window the standing read before the current one began counts as nothing
// spent.
func overHardLimit(standing usage.Standing, interval usage.Interval, pending int64, now time.Time) error {
	limit, ok := standing.Limits.SpendHardLimitMicros(interval)
	if !ok {
		return nil
	}
	window := standing.SpendWindows.Daily
	if interval == usage.Monthly {
		window = standing.SpendWindows.Monthly
	}
	start, end := usage.Window(interval, now)
	spent := int64(0)
	if window.WindowStart.Equal(start) {
		spent = window.SpentMicros
	}
	if limit-spent-pending > 0 {
		return nil
	}
	return refusedWith(ErrSystemLimit, "the organization reached its %s spend hard limit of %s, and the limit resets at %s",
		interval, dollars(limit), end.UTC().Format(time.RFC3339))
}

// dollars writes micros as an amount of dollars with cents and thousands separators: $5,000.00.
func dollars(micros int64) string {
	sign := ""
	if micros < 0 {
		sign, micros = "-", -micros
	}
	cents := (micros + 5_000) / 10_000
	whole := strconv.FormatInt(cents/100, 10)
	var grouped strings.Builder
	for i, digit := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			grouped.WriteByte(',')
		}
		grouped.WriteRune(digit)
	}
	return fmt.Sprintf("%s$%s.%02d", sign, grouped.String(), cents%100)
}

// appAccountPrefix starts the key of an app's own account. No organization id holds a NUL.
const appAccountPrefix = "\x00app\x00"

// appAccount is the key of the account an app in no known organization keeps its own limits
// on. It bills nobody, so the usage service is never asked about it.
func appAccount(appID string) string { return appAccountPrefix + appID }

// billed reports whether an account is an organization's, which the usage service bills.
func billed(key string) bool { return !strings.HasPrefix(key, appAccountPrefix) }

// limitsOrganization is the organization an account's limits name: the organization, or for an
// app in none the app itself, as its limits rows carry it.
func limitsOrganization(key string) string {
	if app, own := strings.CutPrefix(key, appAccountPrefix); own {
		return app
	}
	return key
}

// noun is what an account is in a log message: an organization's, or an app's own.
func noun(key string) string {
	if billed(key) {
		return "organization"
	}
	return "app"
}

// who names an account in a log line: the organization, or the app whose own account it is.
func who(key string) []any {
	if app, own := strings.CutPrefix(key, appAccountPrefix); own {
		return []any{"app", app}
	}
	return []any{"organization", key}
}

// knownTier is the tier this process last knew the organization by, without reading anything,
// and whether this process has read it.
func (e *Enforcer) knownTier(organizationID string) (string, bool) {
	e.tiersMu.Lock()
	defer e.tiersMu.Unlock()
	seen := e.tiers[organizationID]
	return seen.tier, seen.read
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}
