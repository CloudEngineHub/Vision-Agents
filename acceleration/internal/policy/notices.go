package policy

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// noticesTimeout bounds one run of notify: writing every warning due and queueing their
// deliveries. What it leaves unwritten is due again after the next pass.
const noticesTimeout = 5 * time.Second

// The event types a warning is sent as.
const (
	EventBalanceLow       = "account.balance_low"
	EventBalanceExhausted = "account.balance_exhausted"
)

// BalanceWarning is a warning that an organization's credit is running out (balance_low or
// balance_exhausted), which the money pass found due and NewBalanceNotices publishes.
type BalanceWarning struct {
	organization string
	tier         string
	kind         string
	granted      int64
	balance      int64
	threshold    *int64
}

// noticeDue is the warning the account's balance calls for now, under m.mu: balance_low once
// its settledBalance is at or below its threshold, balance_exhausted at or below nothing. A
// reservation counts in what the answers say, which admission refuses at, but not here: a
// warning is sent once, and one sent for an estimate the work then settled well below would
// leave nothing to send when the credit really runs out. A warning of a kind already written
// for what the organization has been granted is not due again: the next one waits for the sum
// of its credit entries to change, a refund or an adjustment as much as a top-up or a grant,
// since the standing carries only the sum. Only an organization the usage service bills, with
// a standing read, is warned, and only one that was ever granted credit: one that never had any
// has not run out of it.
func (m *money) noticeDue(key string, acct *account) (BalanceWarning, bool) {
	if !billed(key) || m.settings.Usage == nil || acct.read.IsZero() || acct.standing.GrantedMicros <= 0 {
		return BalanceWarning{}, false
	}
	threshold := acct.standing.Limits.LowBalanceMicros
	if acct.warning != nil {
		threshold = acct.warning
	}
	available := acct.settledBalance()
	granted := acct.standing.GrantedMicros
	kind := ""
	switch stateOf(available, threshold) {
	case BalanceLow:
		// An organization that has spent none of its credit has not run low on it: a trial or
		// grant whose whole amount sits at or below the tier's threshold does not warn at once.
		if available >= granted {
			return BalanceWarning{}, false
		}
		kind = store.NoticeBalanceLow
	case BalanceExhausted:
		kind = store.NoticeBalanceExhausted
	default:
		return BalanceWarning{}, false
	}
	if written, ok := acct.noticed[kind]; ok && written == granted {
		return BalanceWarning{}, false
	}
	return BalanceWarning{
		organization: key, tier: acct.standing.OrganizationTier, kind: kind,
		granted: granted, balance: available, threshold: threshold,
	}, true
}

// queueNotices hands the warnings a pass found due to the notices loop, in place of any it has
// not started on: each pass finds every one still due. It never waits.
func (m *money) queueNotices(due []BalanceWarning) {
	m.mu.Lock()
	m.due = due
	m.mu.Unlock()
	if len(due) > 0 {
		nudge(m.kickNotices)
	}
}

// appendNotices hands one organization's warnings to the notices loop without replacing what a
// full pass already queued. It never waits.
func (m *money) appendNotices(due []BalanceWarning) {
	if len(due) == 0 {
		return
	}
	m.mu.Lock()
	m.due = append(m.due, due...)
	m.mu.Unlock()
	nudge(m.kickNotices)
}

// noticesPass is the notices loop's, which runs one notify at a time, off the money pass, so
// a slow Postgres never holds up reading the balances admission answers from.
func (m *money) noticesPass(ctx context.Context) {
	m.mu.Lock()
	due := m.due
	m.due = nil
	m.mu.Unlock()
	m.notify(ctx, due)
}

// notify writes each warning due and queues it for the organization's stream destinations,
// off m.mu, all within noticesTimeout. The router that writes a warning first is the one that
// sends it; the others find it written and send nothing. One that could not be written is due
// again after the next pass.
func (m *money) notify(ctx context.Context, due []BalanceWarning) {
	if len(due) == 0 || m.notices == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, noticesTimeout)
	defer cancel()
	for _, warning := range due {
		if err := m.notices.Enqueue(ctx, warning); err != nil {
			m.failedRead("could not write that an organization's credit is running out", err,
				"organization", warning.organization, "kind", warning.kind, "due", len(due))
			if ctx.Err() != nil {
				return
			}
			continue
		}
		m.mu.Lock()
		if acct := m.accounts[warning.organization]; acct != nil {
			if acct.noticed == nil {
				acct.noticed = map[string]int64{}
			}
			acct.noticed[warning.kind] = warning.granted
		}
		m.mu.Unlock()
	}
}

// NewBalanceNotices is the publisher of the warnings that an organization's credit is running
// out: it stores each one once and queues it for the organization's stream destinations, then
// calls notified (nil: the forwarder finds them at its next look).
func NewBalanceNotices(db *store.Store, notified func(), logger *slog.Logger) publish.Enqueuer[BalanceWarning] {
	return balanceNotices{db: db, notified: notified, logger: logger}
}

// balanceNotices stores a warning and queues it for the organization's stream
// destinations.
type balanceNotices struct {
	db       *store.Store
	notified func() // from NewBalanceNotices; nil leaves the forwarder to its next look
	logger   *slog.Logger
}

func (b balanceNotices) Enqueue(ctx context.Context, warning BalanceWarning) error {
	row, err := warning.row().Notice()
	if err != nil {
		return err
	}
	sent, queued, err := b.db.Notices.InsertQueued(ctx, &row, warning.delivery(), warning.body)
	if err != nil {
		return err
	}
	if !sent {
		return nil
	}
	b.logger.Info("warned an organization that its credit is running out",
		"organization", warning.organization, "kind", warning.kind, "balance_micros", warning.balance,
		"granted_micros", warning.granted, "destinations", queued)
	if queued > 0 && b.notified != nil {
		b.notified()
	}
	return nil
}

func (n BalanceWarning) row() store.BalanceNotice {
	threshold := int64(0)
	if n.threshold != nil {
		threshold = *n.threshold
	}
	return store.BalanceNotice{
		OrganizationID: n.organization, Kind: n.kind, GrantedMicros: n.granted,
		BalanceMicros: n.balance, ThresholdMicros: threshold,
	}
}

// delivery is what each destination is sent beside the body: the webhook-id names the
// organization, the kind and what it had been granted, so a receiver that gets it twice can
// tell.
func (n BalanceWarning) delivery() store.EventDelivery {
	return store.EventDelivery{
		ID:            "balance:" + n.organization + ":" + n.kind + ":" + strconv.FormatInt(n.granted, 10),
		Headers:       map[string]string{"Content-Type": "application/json"},
		NextAttemptAt: time.Now(),
	}
}

// balanceEvent is the body a warning is sent with, in the Standard Webhooks shape.
type balanceEvent struct {
	Type      string           `json:"type"`
	Timestamp time.Time        `json:"timestamp"`
	Data      balanceEventData `json:"data"`
}

type balanceEventData struct {
	OrganizationID  string `json:"organization_id"`
	AppID           string `json:"app_id"`
	BalanceMicros   int64  `json:"balance_micros"`
	ThresholdMicros *int64 `json:"threshold_micros,omitempty"`
	Tier            string `json:"tier,omitempty"`
}

// body is the event as the app's destinations are sent it.
func (n BalanceWarning) body(appID string) ([]byte, error) {
	kind := EventBalanceLow
	if n.kind == store.NoticeBalanceExhausted {
		kind = EventBalanceExhausted
	}
	return json.Marshal(balanceEvent{Type: kind, Timestamp: time.Now().UTC().Truncate(time.Second), Data: balanceEventData{
		OrganizationID: n.organization, AppID: appID, BalanceMicros: n.balance, ThresholdMicros: n.threshold, Tier: n.tier,
	}})
}
