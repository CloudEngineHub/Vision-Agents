package main

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/limitnotice"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/publish"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// PublishersSuite covers the receivers of the router's outbound events.
type PublishersSuite struct {
	suite.Suite
}

func TestPublishersSuite(t *testing.T) {
	suite.Run(t, new(PublishersSuite))
}

// A nil pointer inside a non-nil interface would pass every nil check and panic on its first
// event. Compared with ==, as testify's Nil also passes for a typed nil.
func (s *PublishersSuite) TestADeploymentWithoutAReceiverGetsANilInterface() {
	s.True(limitHitPublisher(nil, nil) == nil, "limit hits")
	s.True(agentLogPublisher(nil) == nil, "agent log")
	s.True(balanceNoticeEnqueuer(nil, nil, nil) == nil, "balance notices")
	s.True(unhandledConnectorEvents(nil) == nil, "unhandled connector events")
}

// Catches a refusals counter that is dropped when no Slack channel is set.
func (s *PublishersSuite) TestTheRefusalsCounterIsAReceiverWithoutSlack() {
	s.NotNil(limitHitPublisher(nil, []string{"org"}))
}

// Catches a counter made for an empty list, which would be a receiver that counts nothing.
func (s *PublishersSuite) TestAnEmptyListAddsNoReceiver() {
	s.True(limitHitPublisher(nil, []string{}) == nil)
}

// Catches the Slack notifier never added, or dropped when the list is set.
func (s *PublishersSuite) TestTheSlackNoticesAreKeptWithAndWithoutTheList() {
	notices := &limitnotice.Notifier{}
	s.Equal(publish.Fanout[policy.LimitHit]{notices}, limitHitPublisher(notices, nil))
	s.Equal(publish.Fanout[policy.LimitHit]{notices, policy.NewRefusalsByApp([]string{"org"})},
		limitHitPublisher(notices, []string{"org"}))
}

// Catches one receiver dropped when both are set, and the configured list not reaching the counter.
func (s *PublishersSuite) TestAHitOfAListedOrganizationIsNoticedAndCounted() {
	const organization, app = "publishers-suite-organization", "publishers-suite-app"
	notes := &noticeStore{}
	notices := limitnotice.New(limitnotice.NewSender(limitnotice.SenderOptions{Store: notes}), slog.New(slog.DiscardHandler))
	s.T().Cleanup(notices.Close)
	settings := config.Config{Limits: config.Limits{RefusalsByAppOrganizations: []string{organization}}}
	before := s.refusalsCounted(organization, app, store.LimitNoCredit)

	limitHitPublisher(notices, settings.Limits.RefusalsByAppOrganizations).Publish(policy.LimitHit{
		OrganizationID: organization, AppID: app, Kind: store.LimitNoCredit, Enforced: true, Message: "no credit",
	})

	s.Eventually(func() bool { return len(notes.given()) == 1 }, 5*time.Second, 5*time.Millisecond, "the notice is written")
	s.Equal(before+1, s.refusalsCounted(organization, app, store.LimitNoCredit))
}

// refusalsCounted reads router_limit_refusals_by_app_total for one organization, app and kind the
// way an alert does: by the family's name and the labels' names.
func (s *PublishersSuite) refusalsCounted(organization, app, kind string) float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	for _, family := range families {
		if family.GetName() != "router_limit_refusals_by_app_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range metric.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
			}
			if labels["organization"] == organization && labels["app"] == app && labels["kind"] == kind {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// noticeStore is a limitnotice.Store that keeps each notice it is given and writes none, so
// nothing is posted.
type noticeStore struct {
	mu      sync.Mutex
	notices []store.Notice
}

func (n *noticeStore) Insert(_ context.Context, notice *store.Notice) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notices = append(n.notices, *notice)
	return false, nil
}

func (n *noticeStore) Claim(context.Context, time.Duration, int) ([]store.Notice, error) {
	return nil, nil
}

func (n *noticeStore) MarkPosted(context.Context, store.Notice) error {
	return nil
}

func (n *noticeStore) given() []store.Notice {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]store.Notice(nil), n.notices...)
}
