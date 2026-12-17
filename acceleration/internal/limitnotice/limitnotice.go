// Package limitnotice tells the operator, in a Slack channel, the first time each organization
// is refused at a kind of money limit, or would have been in shadow. A notices row per
// organization and kind makes it once across every router: the router that writes the row posts
// it, and a row whose post failed is posted by whichever router's Sender claims it next.
package limitnotice

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const (
	// queued is how many hits wait to be written; one past it is dropped and noticed again at
	// the organization's next refusal.
	queued = 256
	// writeTimeout bounds writing one notice and posting it.
	writeTimeout = 10 * time.Second
	// retryAfter is how long a hit that could not be written waits before the organization's
	// next refusal tries again, so a Postgres that is down is not asked at every request.
	retryAfter = time.Minute
	// sweepEvery is how often notices never posted are looked for, and stale how long one's
	// claim stands before another router takes it.
	sweepEvery = time.Minute
	stale      = 5 * time.Minute
	sweepBatch = 20
)

// Poster posts one message to the channel: *Slack.
type Poster interface {
	Post(ctx context.Context, text string) error
}

// Links are the pages a notice links to, as URL templates in which {organization} and {app}
// stand for the notice's ids. An empty template, or one naming {app} for a notice with no
// app, links nothing.
type Links struct {
	// App is the app's own page, such as https://dashboard.example/{organization}/{app}.
	App string
	// Staff is the operator's page for the organization or the app.
	Staff string
}

// Notifier is policy.Settings.LimitHits's publisher: it takes its hits and posts the first of each.
type Notifier struct {
	sender *Sender
	logger *slog.Logger

	hits chan policy.LimitHit
	// seen is the organizations and kinds this process has already taken a hit of, so a
	// refused organization's every request after the first costs a map read.
	seen sync.Map

	stop context.CancelFunc
	done chan struct{}
}

// New starts a Notifier that notes and posts through sender. Close stops it.
func New(sender *Sender, logger *slog.Logger) *Notifier {
	ctx, stop := context.WithCancel(context.Background())
	n := &Notifier{
		sender: sender, logger: logger,
		hits: make(chan policy.LimitHit, queued), stop: stop, done: make(chan struct{}),
	}
	go n.run(ctx)
	return n
}

// Publish takes one refusal, without blocking.
func (n *Notifier) Publish(hit policy.LimitHit) {
	key := hit.OrganizationID + "\x00" + hit.Kind
	if _, loaded := n.seen.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	select {
	case n.hits <- hit:
	default:
		n.seen.Delete(key)
	}
}

// Close stops the Notifier, leaving what it had not written to the next refusal and what it
// had not posted to the Sender's next sweep.
func (n *Notifier) Close() {
	n.stop()
	<-n.done
}

func (n *Notifier) run(ctx context.Context) {
	defer close(n.done)
	for {
		select {
		case <-ctx.Done():
			return
		case hit := <-n.hits:
			n.note(ctx, hit)
		}
	}
}

// note writes the hit's notice and, when this router wrote it, posts it.
func (n *Notifier) note(ctx context.Context, hit policy.LimitHit) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	notice, err := store.LimitNotice{
		OrganizationID: hit.OrganizationID, Kind: hit.Kind, AppID: hit.AppID, Tier: hit.Tier,
		Enforced: hit.Enforced, Message: hit.Message, NothingGranted: hit.NothingGranted,
	}.Notice()
	if err == nil {
		_, err = n.sender.Note(ctx, notice)
	}
	if err != nil {
		n.logger.Error("could not write that an organization reached a money limit",
			"organization", hit.OrganizationID, "kind", hit.Kind, "error", err)
		key := hit.OrganizationID + "\x00" + hit.Kind
		time.AfterFunc(retryAfter, func() { n.seen.Delete(key) })
	}
}

// limits names each kind of limit as a message says it.
var limits = map[string]string{
	store.LimitNoCredit:       "its credit (the balance is spent)",
	store.LimitSpendHardLimit: "Stream's spend hard limit",
	store.LimitSpendLimit:     "one of its own spend limits",
}

// Message is the notice as it is posted, in Slack's mrkdwn, naming its organization and its
// app by org's and app's names where they have them. A notice from anywhere but production
// starts with its environment, such as [STAGING], so the channel can tell them apart.
func Message(environment string, links Links, notice store.LimitNotice, org store.Organization, app store.App) string {
	limit := cmp.Or(limits[notice.Kind], notice.Kind)
	if notice.Kind == store.LimitNoCredit && notice.NothingGranted {
		// An organization refused with no credit granted has spent nothing, so the channel
		// reads it as one yet to claim its trial or top up rather than one that ran out.
		limit = "its credit (it has no credit granted: no trial or top-up yet, or what it had was taken back)"
	}
	var b strings.Builder
	b.WriteString(EnvironmentTag(environment))
	if notice.Enforced {
		fmt.Fprintf(&b, ":no_entry: Organization %s was refused for the first time at %s.",
			named(notice.OrganizationID, org.Name), limit)
	} else {
		fmt.Fprintf(&b, ":eyes: Organization %s reached %s for the first time; limits are in shadow, so the work was admitted.",
			named(notice.OrganizationID, org.Name), limit)
	}
	if notice.Tier != "" {
		fmt.Fprintf(&b, "\nTier: %s", notice.Tier)
	}
	if notice.AppID != "" {
		fmt.Fprintf(&b, "\nApp: %s", named(notice.AppID, app.Name))
	}
	var pages []string
	if app := link(links.App, notice); app != "" {
		pages = append(pages, "<"+app+"|App>")
	}
	if staff := link(links.Staff, notice); staff != "" {
		pages = append(pages, "<"+staff+"|Staff page>")
	}
	if len(pages) > 0 {
		b.WriteString("\n" + strings.Join(pages, " · "))
	}
	if notice.Message != "" {
		fmt.Fprintf(&b, "\n> %s", strings.ReplaceAll(notice.Message, "\n", "\n> "))
	}
	return b.String()
}

// named is an id as a message says it, followed by its name when there is one.
func named(id, name string) string {
	if name == "" {
		return "`" + id + "`"
	}
	return "`" + id + "` (" + name + ")"
}

// link fills template with the notice's ids, path-escaped so none can break out of a Slack
// <url|text> link, or is empty when the template is or names an id the notice lacks.
func link(template string, notice store.LimitNotice) string {
	template = strings.TrimSpace(template)
	if template == "" || (notice.OrganizationID == "" && strings.Contains(template, "{organization}")) ||
		(notice.AppID == "" && strings.Contains(template, "{app}")) {
		return ""
	}
	return strings.NewReplacer(
		"{organization}", url.PathEscape(notice.OrganizationID),
		"{app}", url.PathEscape(notice.AppID),
	).Replace(template)
}

// EnvironmentTag is what a message from environment starts with: nothing in production
// (prod or production), and the environment's name in capitals otherwise, such as "[STAGING] ".
func EnvironmentTag(environment string) string {
	switch environment = strings.ToLower(strings.TrimSpace(environment)); environment {
	case "prod", "production":
		return ""
	case "":
		environment = "development"
	}
	return "[" + strings.ToUpper(environment) + "] "
}
