package outcome_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// StartSuite checks the phone series each process makes when it starts, before any call.
// Each test drops every phone series first, to read only what its constructor made.
type StartSuite struct{ suite.Suite }

func TestStartSuite(t *testing.T) { suite.Run(t, new(StartSuite)) }

func (s *StartSuite) SetupTest() { s.Require().NoError(outcome.DropPhoneSeries()) }

// TestANewServiceMakesOnlyTheStartSeriesOfItsVendorsAndOfOther fails if the phone service makes a SIP response
// or post-dial delay series at start. It also fails if a vendor, sip_trunk or `other` has no start series.
func (s *StartSuite) TestANewServiceMakesOnlyTheStartSeriesOfItsVendorsAndOfOther() {
	defaults, err := phone.DefaultConfig()
	s.Require().NoError(err)
	s.Require().NotEmpty(defaults.Vendors)
	want := map[string]map[string]float64{phone.SIPTrunkVendor: outcome.StartSet(), "other": outcome.StartSet()}
	for _, vendor := range defaults.Vendors {
		want[vendor.Vendor] = outcome.StartSet()
	}

	_, err = phone.NewService(phone.ServiceOptions{Registry: phone.NewRegistry(defaults), Store: &store.Store{}})

	s.Require().NoError(err)
	got := outcome.PhoneSeries(s.T())
	s.Equal(want, got)
	total := 0
	for _, series := range got {
		total += len(series)
	}
	s.Equal(208, total, "(13 outcomes + 3 short calls) for each of the 11 registry vendors, sip_trunk and other")
}

// TestANewSessionManagerMakesNoPhoneSeries catches the session manager's keeper making phone series
// in every process, although it only reads calls.
func (s *StartSuite) TestANewSessionManagerMakesNoPhoneSeries() {
	logger := slog.New(slog.DiscardHandler)
	registry := llmrouter.NewRegistry()
	const provider = "stub"
	registry.Register(provider, func(routing.Spec) (llmrouter.Provider, error) { return nil, context.Canceled })
	reasoner, err := llmrouter.New(llmrouter.Options{Config: routing.ModalityConfig{Providers: []routing.ProviderConfig{
		{Provider: provider, Model: "m", Languages: []string{"en"}}}}, Registry: registry, Logger: logger})
	s.Require().NoError(err)
	defer reasoner.Close()

	manager, err := session.NewManager(session.ManagerOptions{Store: &store.Store{}, Logger: logger,
		Permissions: permission.NewChecker(config.Permissions{Mode: config.PermissionsEnforce}, logger), LLM: reasoner,
		Edge: func(context.Context, session.Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return nil, nil
		}})

	s.Require().NoError(err)
	defer func() { s.NoError(manager.Shutdown()) }()
	s.Empty(outcome.PhoneSeries(s.T()))
}
