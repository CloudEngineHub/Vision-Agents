package limitnotice

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const (
	// anomalyEvery is how often the check runs. AWS Cost Anomaly Detection, the reference for
	// this alert, runs about three times a day
	// (https://docs.aws.amazon.com/cost-management/latest/userguide/manage-ad.html); once an hour
	// tells the operator of a runaway agent loop sooner, and costs one read of the day's
	// requests on each shard.
	anomalyEvery = time.Hour
	// anomalyFactor is how many times its median day an organization must spend today to be
	// noticed. Steady growth stays under it: 20% a day for the four days between the median day
	// and today is about 2x. A bug, abuse or a loop that keeps calling a model is many times more.
	anomalyFactor = 5
	// anomalyDays is how many days before today make an organization's baseline: one of each
	// weekday, so a quiet weekend does not lower it. Days without spend count as nothing, so an
	// organization that spent on fewer than half of them has a median of nothing and is never
	// noticed: a week of history is the least the check judges.
	anomalyDays = 7
	// anomalyMinSpendMicros is the least an organization must spend today, in millionths of a
	// dollar, to be noticed, so a tiny organization going from cents to a few times that stays
	// quiet: a jump that small is somebody trying the API, and nothing for an operator to do.
	// No document gives the figure; it is set to 20 dollars, the least a day's jump is worth an
	// operator's look, and is the one number here to move if the channel is too noisy or quiet.
	anomalyMinSpendMicros = 20_000_000
	// platformHourlyMinSpendMicros is the floor for relative platform-wide hourly burn-rate
	// alerts ($50/hr), and platformHourlyNoBaselineMicros ($100/hr) catches a spike even when
	// there is no 7-day history for that hour yet.
	platformHourlyMinSpendMicros   = 50_000_000
	platformHourlyNoBaselineMicros = 100_000_000
	// anomalyTimeout bounds one check, so a holder whose database stopped answering lets go of
	// the lock rather than keep it while nobody checks.
	anomalyTimeout = 2 * time.Minute
)

// AnomalyOptions configure Anomalies. Store is required. Without a Sender the check posts and
// notes nothing and only deletes the activity past its keep.
type AnomalyOptions struct {
	Store *store.Store
	// Sender notes and posts each anomaly, and the activity digest with Digest; only its Links'
	// Staff applies, an anomaly and a digest having no app.
	Sender *Sender
	Logger *slog.Logger
	// Every is how often the check runs; defaults to an hour.
	Every time.Duration
	// Now is the time the check runs at; defaults to time.Now.
	Now func() time.Time
	// Digest has the check also post the activity digest of the day before, once per UTC day
	// (postDigest).
	Digest bool
	// PlatformHourlyAlertMicros is an absolute hourly spend ceiling across all providers and
	// organizations that triggers a platform burn-rate alert whenever reached; 0 relies on the
	// relative 5x baseline ($50 floor) and $100 no-baseline thresholds alone.
	PlatformHourlyAlertMicros int64
}

// Anomalies tells the operator, in the money limit notices' channel, of each organization whose
// spend today is anomalyFactor times its median day of the anomalyDays before, once per
// organization and day. Every router runs one, and the one holding the deployment's cost anomaly
// lock does the check; the others try the lock again at the next tick. The holder also deletes
// the activity past its keep, once a day (prune).
type Anomalies struct {
	store                     *store.Store
	lock                      *store.ShipLock
	sender                    *Sender
	logger                    *slog.Logger
	every                     time.Duration
	now                       func() time.Time
	digest                    bool
	platformHourlyAlertMicros int64

	// mu serializes check passes so baselines and prunedDay are safe across async worker calls.
	mu sync.Mutex
	// baselines is each organization's median day before baselineDay, read once per day.
	baselines   map[string]int64
	baselineDay time.Time
	// prunedDay is the UTC day this router last deleted the activity past its keep.
	prunedDay time.Time

	stop context.CancelFunc
	done chan struct{}
}

// NewAnomalies returns a check of every organization's spend; Start starts it.
func NewAnomalies(options AnomalyOptions) *Anomalies {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	every := options.Every
	if every <= 0 {
		every = anomalyEvery
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Anomalies{
		store: options.Store, lock: options.Store.CostAnomalyLock(), sender: options.Sender,
		logger: logger, every: every, now: now, digest: options.Digest,
		platformHourlyAlertMicros: options.PlatformHourlyAlertMicros,
	}
}

// Start checks at once and then every interval until Close.
func (a *Anomalies) Start() {
	ctx, stop := context.WithCancel(context.Background())
	a.stop, a.done = stop, make(chan struct{})
	go a.run(ctx)
}

// Close stops the check, waits for one under way to end, and gives the lock back. What it had
// noted and not posted is posted by a Sender's next sweep.
func (a *Anomalies) Close() {
	if a.stop != nil {
		a.stop()
		<-a.done
		return
	}
	a.mu.Lock()
	a.lock.Release()
	a.mu.Unlock()
}

func (a *Anomalies) run(ctx context.Context) {
	defer close(a.done)
	defer a.lock.Release()
	ticker := time.NewTicker(a.every)
	defer ticker.Stop()
	for {
		a.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// CheckOnce runs one cost-anomaly check pass (invoked by the shared async worker).
func (a *Anomalies) CheckOnce(ctx context.Context) error {
	a.check(ctx)
	return nil
}

// check notes and posts today's anomalies when this router holds the lock. A holder whose note
// of the spend fails lets the lock go, so that a router that can check takes it at its next
// tick. A check that Close ends is not logged as failed.
func (a *Anomalies) check(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now().UTC()
	checking, cancel := context.WithTimeout(ctx, anomalyTimeout)
	defer cancel()
	held, err := a.lock.Hold(checking)
	if err != nil {
		if ctx.Err() == nil {
			a.logger.Error("could not take the cost anomaly lock, trying again", "in", a.every, "error", err)
		}
		return
	}
	if !held {
		return
	}
	if a.digest && a.sender != nil {
		a.postDigest(checking, now)
	}
	a.prune(checking, now)
	if a.sender == nil {
		// A router with no Slack gives the lock back after its delete, since a router with one
		// sharing the database would otherwise never get it and never post.
		a.lock.Release()
		return
	}
	if err := a.note(checking, now); err != nil {
		a.lock.Release()
		if ctx.Err() == nil {
			a.logger.Error("could not check the organizations' spend for anomalies, trying again", "in", a.every, "error", err)
		}
		return
	}
}

// prune deletes the activity and the activity digests past their keep (store.Activities.Prune,
// store.ActivityDigests.Prune) once per UTC day: the rows
// age out a day at a time, so one delete a day keeps up. One that failed is tried again at the
// next check. A router that takes the lock later the same day deletes again, and finds nothing.
func (a *Anomalies) prune(ctx context.Context, now time.Time) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if a.prunedDay.Equal(today) {
		return
	}
	pruned, err := a.store.Activities.Prune(ctx, now)
	if err == nil {
		var digests int
		digests, err = a.store.ActivityDigests.Prune(ctx, now)
		pruned += digests
	}
	if err != nil {
		if ctx.Err() == nil {
			a.logger.Error("could not delete the activity past its keep, trying again", "in", a.every, "error", err)
		}
		return
	}
	a.prunedDay = today
	if pruned > 0 {
		a.logger.Info("deleted the activity past its keep", "rows", pruned)
	}
}

// note writes the anomaly of each organization that has one on now's UTC day, and posts those
// it wrote.
func (a *Anomalies) note(ctx context.Context, now time.Time) error {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if !a.baselineDay.Equal(today) {
		baselines, err := a.baselinesBefore(ctx, today)
		if err != nil {
			return err
		}
		a.baselines, a.baselineDay = baselines, today
	}
	spent, err := a.store.Spend.Daily(ctx, today, today.AddDate(0, 0, 1))
	if err != nil {
		return err
	}
	for _, spend := range spent {
		baseline := a.baselines[spend.OrganizationID]
		if spend.CostMicros < anomalyMinSpendMicros || baseline <= 0 || spend.CostMicros < anomalyFactor*baseline {
			continue
		}
		notice, err := store.CostAnomaly{
			OrganizationID: spend.OrganizationID, Day: today, SpentMicros: spend.CostMicros, BaselineMicros: baseline,
		}.Notice()
		if err != nil {
			return err
		}
		if _, err := a.sender.Note(ctx, notice); err != nil {
			return err
		}
	}
	return a.notePlatform(ctx, now)
}

// notePlatform checks aggregate billable spend across all organizations and providers for the
// previous and current UTC hours, so a burst near the end of an hour is never missed on the
// next hourly check. Each hour is compared against the median of the same UTC hour over the
// preceding anomalyDays days and against PlatformHourlyAlertMicros when set.
func (a *Anomalies) notePlatform(ctx context.Context, now time.Time) error {
	currentHour := now.UTC().Truncate(time.Hour)
	prevHour := currentHour.Add(-time.Hour)
	rows, err := a.store.Spend.HourlyTotals(ctx, prevHour.AddDate(0, 0, -anomalyDays), currentHour.Add(time.Hour))
	if err != nil {
		return err
	}
	byHour := make(map[time.Time]store.HourSpend, len(rows))
	for _, row := range rows {
		byHour[row.Hour.UTC()] = row
	}
	for _, hour := range []time.Time{prevHour, currentHour} {
		cur, ok := byHour[hour]
		if !ok || cur.CostMicros <= 0 {
			continue
		}
		prior := make([]int64, 0, anomalyDays)
		for daysAgo := 1; daysAgo <= anomalyDays; daysAgo++ {
			if prev, ok := byHour[hour.AddDate(0, 0, -daysAgo)]; ok {
				prior = append(prior, prev.CostMicros)
			}
		}
		baseline := median(prior, anomalyDays)
		hitCeiling := a.platformHourlyAlertMicros > 0 && cur.CostMicros >= a.platformHourlyAlertMicros
		hitRelative := cur.CostMicros >= platformHourlyMinSpendMicros &&
			((baseline > 0 && cur.CostMicros >= anomalyFactor*baseline) ||
				(baseline == 0 && cur.CostMicros >= platformHourlyNoBaselineMicros))
		if !hitCeiling && !hitRelative {
			continue
		}
		var threshold int64
		if hitCeiling {
			threshold = a.platformHourlyAlertMicros
		}
		notice, err := store.PlatformCostAnomaly{
			Hour:            hour,
			SpentMicros:     cur.CostMicros,
			BaselineMicros:  baseline,
			ThresholdMicros: threshold,
			Organizations:   cur.Organizations,
		}.Notice()
		if err != nil {
			return err
		}
		if _, err := a.sender.Note(ctx, notice); err != nil {
			return err
		}
	}
	return nil
}

// baselinesBefore is each organization's median daily spend over the anomalyDays before day,
// for the organizations that spent on any of them.
func (a *Anomalies) baselinesBefore(ctx context.Context, day time.Time) (map[string]int64, error) {
	spent, err := a.store.Spend.Daily(ctx, day.AddDate(0, 0, -anomalyDays), day)
	if err != nil {
		return nil, err
	}
	days := map[string][]int64{}
	for _, spend := range spent {
		days[spend.OrganizationID] = append(days[spend.OrganizationID], spend.CostMicros)
	}
	baselines := make(map[string]int64, len(days))
	for organization, costs := range days {
		baselines[organization] = median(costs, anomalyDays)
	}
	return baselines, nil
}

// median is the middle of costs, of days days, the days missing from costs having cost nothing.
// days is odd, so the middle is one of them.
func median(costs []int64, days int) int64 {
	all := make([]int64, days)
	copy(all, costs)
	slices.Sort(all)
	return all[days/2]
}

// AnomalyMessage is the anomaly as it is posted, in Slack's mrkdwn, tagged with its environment
// as Message is.
func AnomalyMessage(environment string, links Links, anomaly store.CostAnomaly, org store.Organization) string {
	var b strings.Builder
	b.WriteString(EnvironmentTag(environment))
	fmt.Fprintf(&b, ":chart_with_upwards_trend: Organization %s spent %s on %s (UTC), %.1fx its median day of the %d before (%s).",
		named(anomaly.OrganizationID, org.Name), dollars(anomaly.SpentMicros), anomaly.Day.UTC().Format(time.DateOnly),
		float64(anomaly.SpentMicros)/float64(anomaly.BaselineMicros), anomalyDays, dollars(anomaly.BaselineMicros))
	if staff := link(links.Staff, store.LimitNotice{OrganizationID: anomaly.OrganizationID}); staff != "" {
		b.WriteString("\n<" + staff + "|Staff page>")
	}
	return b.String()
}

// PlatformAnomalyMessage is a platform-wide hourly burn-rate anomaly as it is posted, in Slack's
// mrkdwn, showing the UTC hour, aggregate spend across all providers, active organization count,
// and the baseline or threshold that triggered the alert.
func PlatformAnomalyMessage(environment string, anomaly store.PlatformCostAnomaly) string {
	var b strings.Builder
	b.WriteString(EnvironmentTag(environment))
	orgs := fmt.Sprintf("%d organizations", anomaly.Organizations)
	if anomaly.Organizations == 1 {
		orgs = "1 organization"
	}
	hour := anomaly.Hour.UTC().Format("2006-01-02 15:00") + " UTC"
	fmt.Fprintf(&b, ":rotating_light: Platform spend across all providers reached %s across %s during %s, ",
		dollars(anomaly.SpentMicros), orgs, hour)
	switch {
	case anomaly.ThresholdMicros > 0 && anomaly.BaselineMicros > 0:
		fmt.Fprintf(&b, "exceeding the %s hourly ceiling (%.1fx the %d-day median of %s for this hour).",
			dollars(anomaly.ThresholdMicros), float64(anomaly.SpentMicros)/float64(anomaly.BaselineMicros),
			anomalyDays, dollars(anomaly.BaselineMicros))
	case anomaly.ThresholdMicros > 0:
		fmt.Fprintf(&b, "exceeding the %s hourly ceiling (%d-day median for this hour: %s).",
			dollars(anomaly.ThresholdMicros), anomalyDays, dollars(anomaly.BaselineMicros))
	case anomaly.BaselineMicros > 0:
		fmt.Fprintf(&b, "%.1fx its %d-day median for this hour (%s).",
			float64(anomaly.SpentMicros)/float64(anomaly.BaselineMicros), anomalyDays, dollars(anomaly.BaselineMicros))
	default:
		fmt.Fprintf(&b, "exceeding the %s no-baseline hourly threshold (%d-day median for this hour: %s).",
			dollars(platformHourlyNoBaselineMicros), anomalyDays, dollars(0))
	}
	return b.String()
}

// dollars is an amount in millionths of a dollar, to the cent.
func dollars(micros int64) string {
	return fmt.Sprintf("$%.2f", float64(micros)/1e6)
}
