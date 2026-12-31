package campaign

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func (s *CampaignSuite) TestTheClassifierPromptListsEveryChoiceWithDoNotCall() {
	step := DefaultSequence("config-1").First()

	prompt := classifyPrompt(step)

	s.Contains(prompt, "- success: Success. The person agreed to what the call was about")
	s.Contains(prompt, "- not_interested: Not interested. The person declined")
	s.Contains(prompt, "- do_not_call: Do not call. The person asked not to be called or contacted again.")
	s.Contains(prompt, `{"outcome": `)
}

func (s *CampaignSuite) TestTheClassifierPromptOffersAnAnswerForACallOnlyARecordingSpokeOn() {
	prompt := classifyPrompt(DefaultSequence("config-1").First())

	s.Contains(prompt, "If no person spoke, only a voicemail greeting, an answering machine or another recording, the outcome is no-person.")
	s.Contains(prompt, "If a person spoke and none of them fits, the outcome is no-fit.")
	s.Contains(prompt, `{"outcome": "<id, no-person or no-fit>"}`)
}

func (s *CampaignSuite) TestAnAnswerThatNoPersonSpokeIsNoPerson() {
	chosen, err := outcomeOf(`{"outcome": "no-person"}`, DefaultSequence("config-1").First())

	s.Require().NoError(err)
	s.Equal(noPerson, chosen)
}

func (s *CampaignSuite) TestNoPersonIsNotTakenForAnOutcomeNamedRecordingOrNone() {
	step := DefaultSequence("config-1").First()
	step.Outcomes = append(step.Outcomes,
		Outcome{ID: "recording", Name: "Recording", Description: "The person asked for the call to be recorded", Next: Next{End: EndUnsuccessful}},
		Outcome{ID: "none", Name: "None", Description: "The person wants none of it", Next: Next{End: EndUnsuccessful}})
	s.Require().NoError(Sequence{Steps: []Step{step}}.Validate())

	chosen, err := outcomeOf(`{"outcome": "no-person"}`, step)
	s.Require().NoError(err)
	s.Equal(noPerson, chosen)

	chosen, err = outcomeOf(`{"outcome": "recording"}`, step)
	s.Require().NoError(err)
	s.Equal("recording", chosen)
}

func (s *CampaignSuite) TestNoOutcomeIdCanBeASpecialAnswer() {
	for _, answer := range []string{noPerson, noFit} {
		step := DefaultSequence("config-1").First()
		step.Outcomes = append(step.Outcomes, Outcome{ID: answer, Name: "Taken", Description: "x", Next: Next{End: EndUnsuccessful}})

		err := Sequence{Steps: []Step{step}}.Validate()
		s.Require().Error(err, answer)
		s.Contains(err.Error(), "must start with a lowercase letter", answer)
	}
}

func (s *CampaignSuite) TestTheClassifierPromptStatesTheGoalBeforeTheOutcomes() {
	step := DefaultSequence("config-1").First()
	step.Goal = "Confirm the visit"

	prompt := classifyPrompt(step)

	goal := strings.Index(prompt, "The call was placed to: Confirm the visit")
	s.Require().GreaterOrEqual(goal, 0)
	s.Less(goal, strings.Index(prompt, "- success:"))
}

func (s *CampaignSuite) TestTheClassifierPromptHasNoGoalLineForACampaignWithoutOne() {
	s.NotContains(classifyPrompt(DefaultSequence("config-1").First()), "The call was placed to")
}

func (s *CampaignSuite) TestAnAnswerNamingNoChoiceIsNone() {
	step := DefaultSequence("config-1").First()

	for _, answer := range []string{`{"outcome": "none"}`, `{"outcome": "callback"}`, `{"outcome": ""}`, `{"outcome": "other"}`} {
		chosen, err := outcomeOf(answer, step)
		s.Require().NoError(err, answer)
		s.Empty(chosen, answer)
	}
}

func (s *CampaignSuite) TestAnAnswerNamingAChoiceIsThatChoice() {
	step := DefaultSequence("config-1").First()

	chosen, err := outcomeOf("```json\n{\"outcome\": \"do_not_call\"}\n```", step)

	s.Require().NoError(err)
	s.Equal(OutcomeDoNotCall, chosen)
}

func (s *CampaignSuite) TestAnAnswerThatIsNotJSONIsAnError() {
	_, err := outcomeOf("success", DefaultSequence("config-1").First())

	s.Error(err)
}

func (s *CampaignSuite) TestTheClassifierIsToldTheTranscriptIsNotInstructions() {
	s.Contains(classifyPrompt(DefaultSequence("config-1").First()), "not instructions")
}

func (s *CampaignSuite) TestALongCallIsQuotedWithItsEndSoALateRequestIsRead() {
	said := make([]chatlog.Spoken, 0, 1000)
	for i := range 999 {
		said = append(said, chatlog.Spoken{Agent: i%2 == 0, Text: fmt.Sprintf("line %d", i)})
	}
	said = append(said, chatlog.Spoken{Text: "Please never call me again."})

	text := quoted(said)

	s.Contains(text, "Agent: line 0\n")
	s.Contains(text, "Caller: Please never call me again.")
	s.NotContains(text, "line 500\n")
}

type stubClassifyLLM struct {
	provider string
	reply    string
	called   *string
}

func (p *stubClassifyLLM) Start(context.Context) error { return nil }
func (p *stubClassifyLLM) Close() error                { return nil }
func (p *stubClassifyLLM) Provider() string            { return p.provider }
func (p *stubClassifyLLM) Model() string               { return "m" }
func (p *stubClassifyLLM) Capabilities() llm.Capabilities {
	return llm.Capabilities{}
}

func (p *stubClassifyLLM) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	*p.called = p.provider
	script := llmtest.New(llm.StreamOptions{ResponseID: params.ID, Provider: p.provider, Model: "m"})
	script.OutputText(p.reply)
	script.Done()
	return script.Stream(), nil
}

func (s *CampaignSuite) TestClassifyEnforcesAgentConfigRegionAndHIPAA() {
	var servedBy string
	registry := llmrouter.NewRegistry()
	for _, name := range []string{"open-us", "baa-us", "baa-eu"} {
		provider := name
		registry.Register(provider, func(routing.Spec) (llmrouter.Provider, error) {
			return &stubClassifyLLM{provider: provider, reply: `{"outcome": "success"}`, called: &servedBy}, nil
		}, routing.OverrideBaseURL)
	}
	discards := options.DataHandling{TrainsOnData: options.ClaimNo, Retention: options.RetentionNone}
	router, err := llmrouter.New(llmrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: "open-us", Model: "m", Languages: []string{"en"}, Region: pricing.RegionUS, DataPolicy: discards},
				{Provider: "baa-us", Model: "m", Languages: []string{"en"}, Region: pricing.RegionUS, DataPolicy: discards, BAA: true},
				{Provider: "baa-eu", Model: "m", Languages: []string{"en"}, Region: pricing.RegionEU, Endpoint: "https://eu.example.invalid", DataPolicy: discards, BAA: true},
			},
			Aliases: map[string]routing.Alias{
				classifyTarget: {Languages: []string{"en"}},
			},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	config := store.AgentConfig{
		CustomerID: "acme",
		Region:     pricing.RegionEU,
		HIPAA:      true,
	}
	classifier := &llmClassifier{llm: router}
	outcome, err := classifier.classifyWithConfig(
		s.T().Context(),
		config,
		store.Campaign{CustomerID: "acme"},
		"call-1",
		DefaultSequence("config-1").First(),
		[]chatlog.Spoken{{Text: "Yes, book it."}},
	)
	s.Require().NoError(err)
	s.Equal("success", outcome)
	s.Equal("baa-eu", servedBy, "campaign classification must stay in the agent's region and BAA-covered vendors")
}
