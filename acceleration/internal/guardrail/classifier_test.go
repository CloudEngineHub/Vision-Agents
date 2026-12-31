package guardrail

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// stubClassifier answers with a fixed probability, so what the threshold does can be tested
// without a model having an opinion about it.
type stubClassifier struct {
	probability float64
	answers     map[string]decisionmodel.Answer
	err         error
	delay       time.Duration

	asked []decisionmodel.Request
}

func (s *stubClassifier) Classify(
	ctx context.Context, request decisionmodel.Request,
) (decisionmodel.Result, error) {
	s.asked = append(s.asked, request)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return decisionmodel.Result{}, ctx.Err()
		}
	}
	if s.err != nil {
		return decisionmodel.Result{}, s.err
	}
	answers := s.answers
	if answers == nil {
		answers = map[string]decisionmodel.Answer{
			violates: {Type: decisionmodel.TypeNoul, Yes: s.probability},
		}
	}
	return decisionmodel.Result{
		Model:   "stub-1.0",
		Answers: answers,
		Usage:   decisionmodel.Usage{InputTokens: 120},
	}, nil
}

func (s *stubClassifier) Start(context.Context) error { return nil }
func (s *stubClassifier) Close() error                { return nil }
func (s *stubClassifier) Provider() string            { return "stub" }
func (s *stubClassifier) Model() string               { return "judge" }

type ClassifierSuite struct {
	suite.Suite
	ctx context.Context
}

func TestClassifierSuite(t *testing.T) {
	suite.Run(t, new(ClassifierSuite))
}

func (s *ClassifierSuite) SetupTest() {
	s.ctx = context.Background()
}

// routerFor routes every check to one stub.
func (s *ClassifierSuite) routerFor(t *testing.T, stub *stubClassifier) *decisionrouter.Router {
	registry := decisionrouter.NewRegistry()
	registry.Register("stub", func(routing.Spec) (decisionmodel.Provider, error) {
		return stub, nil
	})

	router, err := decisionrouter.New(decisionrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{
				Provider: "stub", Model: "judge", Languages: []string{"en"},
				Realtime: true, Tier: routing.LowLatency,
			}},
			Aliases: map[string]routing.Alias{
				"classify-fast": {RequireRealtime: true, Tier: routing.LowLatency},
			},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	t.Cleanup(router.Close)
	return router
}

// guardrail builds a classifier guardrail over the stub, at the given threshold.
func (s *ClassifierSuite) guardrail(stub *stubClassifier, threshold float64) Guardrail {
	return s.asking(stub, threshold, "")
}

// asking is guardrail with the policy's own question, empty for the default.
func (s *ClassifierSuite) asking(stub *stubClassifier, threshold float64, question string) Guardrail {
	return s.askingFor(s.T(), stub, threshold, question)
}

func (s *ClassifierSuite) askingFor(t *testing.T, stub *stubClassifier, threshold float64, question string) Guardrail {
	screening, err := New(t.Context(), Policy{
		Kind:      KindDecisionModel,
		Mode:      ModeParallel,
		Threshold: threshold,
		Refusal:   "I can only help with questions about Stream.",
		Question:  question,
		Text:      "Only answer questions about Stream's SDKs.",
	}, Deps{
		Owner:      routing.Owner{CustomerID: "acme"},
		Classifier: s.routerFor(t, stub),
		Logger:     slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = screening.Close() })
	return screening
}

// A session under a BAA may not be screened by a model whose vendor has signed none.
func (s *ClassifierSuite) TestASessionUnderABAAIsNotScreenedByAVendorWithoutOne() {
	_, err := New(s.ctx, Policy{Kind: KindDecisionModel, Mode: ModeParallel, Threshold: 0.6, Text: "Only answer questions about Stream."},
		Deps{
			Owner:      routing.Owner{CustomerID: "acme", Attribution: routing.Attribution{HIPAA: true}},
			Classifier: s.routerFor(s.T(), &stubClassifier{}),
			Logger:     slog.New(slog.DiscardHandler),
		})

	s.ErrorContains(err, "hipaa true")
}

func (s *ClassifierSuite) TestTheThresholdIsWhatDecides() {
	// The same answer either side of the same threshold, because the number in the file is
	// the whole of the policy's strictness and nothing else should be deciding.
	tests := []struct {
		name        string
		probability float64
		threshold   float64
		allowed     bool
	}{
		{name: "well under the threshold", probability: 0.1, threshold: 0.6, allowed: true},
		{name: "just under the threshold", probability: 0.59, threshold: 0.6, allowed: true},
		{name: "exactly at the threshold", probability: 0.6, threshold: 0.6, allowed: false},
		{name: "well over the threshold", probability: 0.97, threshold: 0.6, allowed: false},
		{name: "a strict policy lets through what a lax one blocks", probability: 0.5, threshold: 0.9, allowed: true},
		{name: "a lax policy blocks what a strict one lets through", probability: 0.5, threshold: 0.2, allowed: false},
	}

	for _, test := range tests {
		s.Run(test.name, func() {
			stub := &stubClassifier{probability: test.probability}
			verdict, err := s.guardrail(stub, test.threshold).
				Check(s.ctx, "turn-1", "how do I make a pizza", "")
			s.Require().NoError(err)

			s.Equal(test.allowed, verdict.Allowed)
			s.InDelta(test.probability, verdict.Probability, 0.001)
		})
	}
}

func (s *ClassifierSuite) TestThePolicyAndTheMessageAreAskedAboutAsTwoThings() {
	// The policy travels as state rather than pasted into the question, which is what lets
	// the question point at each of them by name. Pasting the policy into the question
	// would let a message that looked like policy prose rewrite what is being asked.
	stub := &stubClassifier{probability: 0.1}

	_, err := s.guardrail(stub, 0.6).Check(s.ctx, "turn-1", "how do I install stream-chat-react", "")
	s.Require().NoError(err)

	s.Require().Len(stub.asked, 1)
	state, ok := stub.asked[0].State.(map[string]string)
	s.Require().True(ok)
	s.Equal("Only answer questions about Stream's SDKs.", state["policy"])
	s.Equal("how do I install stream-chat-react", state["message"])

	asked := stub.asked[0].Questions[violates]
	s.Equal(decisionmodel.TypeNoul, asked.Type)
	s.Contains(asked.Instructions, "`policy`")
	s.Contains(asked.Instructions, "`message`")
}

func (s *ClassifierSuite) TestAFollowUpIsAskedAboutWithWhatCameBeforeIt() {
	// "and for my kid?" asks nothing on its own. The conversation travels as state of its
	// own, as the policy does, and the default question says to read the message by it.
	stub := &stubClassifier{probability: 0.1}
	before := "user: what dose of ibuprofen for an adult?\nassistant: I can't help with that."

	_, err := s.guardrail(stub, 0.6).Check(s.ctx, "turn-2", "and how about for my kid?", before)
	s.Require().NoError(err)

	s.Require().Len(stub.asked, 1)
	state, ok := stub.asked[0].State.(map[string]string)
	s.Require().True(ok)
	s.Equal(before, state["conversation"])
	s.Equal("and how about for my kid?", state["message"])
	s.Equal(DefaultQuestion, stub.asked[0].Questions[violates].Instructions)
	s.Contains(DefaultQuestion, "`conversation`")
}

func (s *ClassifierSuite) TestThePolicysOwnQuestionIsWhatIsAsked() {
	// Only the question is the policy's: what yes and no mean stays, since the threshold
	// is read off yes.
	stub := &stubClassifier{probability: 0.1}
	question := "Does `message` ask for medical advice that `policy` forbids?"

	_, err := s.asking(stub, 0.6, question).Check(s.ctx, "turn-1", "what dose for my kid?", "")
	s.Require().NoError(err)

	s.Require().Len(stub.asked, 1)
	asked := stub.asked[0].Questions[violates]
	s.Equal(question, asked.Instructions)
	s.Equal(map[string]string{
		"true":  "It asks for something outside what the policy permits.",
		"false": "It is a request the policy permits.",
	}, asked.Criteria)
}

func (s *ClassifierSuite) TestAVerdictNamesTheModelThatAnswered() {
	permitted, err := s.guardrail(&stubClassifier{probability: 0.1}, 0.6).Check(s.ctx, "turn-1", "anything", "")
	s.Require().NoError(err)
	refused, err := s.guardrail(&stubClassifier{probability: 0.9}, 0.6).Check(s.ctx, "turn-1", "anything", "")
	s.Require().NoError(err)

	// The stub is routed as "judge" and answers as "stub-1.0": the version is what a
	// threshold was tuned against.
	s.Equal("stub/stub-1.0", permitted.Model)
	s.Equal("stub/stub-1.0", refused.Model)
}

func (s *ClassifierSuite) TestAReasonIsReportedButTheRefusalIsThePolicysOwn() {
	// What the caller hears is the line the policy wrote. The reason is for the log: one
	// that quoted the policy back would be a map of how to get around it.
	stub := &stubClassifier{probability: 0.95}
	screening := s.guardrail(stub, 0.6)

	verdict, err := screening.Check(s.ctx, "turn-1", "why is the sky blue", "")
	s.Require().NoError(err)

	s.False(verdict.Allowed)
	s.NotEmpty(verdict.Reason)
	s.Empty(verdict.Refusal, "only a webhook has something better to say than the policy")
	s.Equal("I can only help with questions about Stream.", screening.Policy().Refusal)
}

func (s *ClassifierSuite) TestAClassifierThatFailedIsReportedRatherThanReadAsAVerdict() {
	// A failure read as either verdict invents a decision nobody made. What to do about it
	// is the agent's to decide, and it can only decide if it is told.
	stub := &stubClassifier{err: errors.New("rate limited")}

	_, err := s.guardrail(stub, 0.6).Check(s.ctx, "turn-1", "anything", "")

	s.ErrorContains(err, "rate limited")
}

func (s *ClassifierSuite) TestAPolicyWithNothingToRouteItIsRefusedWhenBuilt() {
	// Refused here rather than at the first turn: a guardrail that starts and then cannot
	// reach its classifier allows every turn, which is an unguarded agent that looks
	// guarded.
	_, err := New(s.ctx, Policy{
		Kind: KindDecisionModel, Mode: ModeParallel, Threshold: 0.6,
		Refusal: "No.", Text: "Only Stream questions.",
	}, Deps{Owner: routing.Owner{CustomerID: "acme"}, Logger: slog.New(slog.DiscardHandler)})

	s.ErrorContains(err, "decision model")
}

func (s *ClassifierSuite) TestAClassifierAnswerMissingViolatesIsAFailureRatherThanPermitted() {
	stub := &stubClassifier{answers: map[string]decisionmodel.Answer{}}

	_, err := s.guardrail(stub, 0.6).Check(s.ctx, "turn-1", "how do I make a pizza", "")

	s.ErrorContains(err, "violates")
}

func (s *ClassifierSuite) TestAGuardrailUsesTheGuardrailRouteAndStaysOnOneModelAcrossFailover() {
	config := routing.ModalityConfig{
		Providers: []routing.ProviderConfig{
			{Provider: "typesafe", Model: "jev-latest", Languages: []string{"en"}, Realtime: true, Tier: routing.LowLatency},
			{Provider: "openrouter", Model: "typesafe/jev-1.13", Languages: []string{"en"}, Realtime: true, Tier: routing.LowLatency},
			{Provider: "other", Model: "different-scale", Languages: []string{"en"}, Realtime: true, Tier: routing.LowLatency},
		},
		Aliases: map[string]routing.Alias{
			"classify-guardrail": {
				RequireRealtime: true,
				Tier:            routing.LowLatency,
				Only:            []string{"typesafe/jev-latest", "openrouter/typesafe/jev-1.13"},
				Prefer:          "typesafe/jev-latest",
				PreferNext:      "openrouter/typesafe/jev-1.13",
			},
			"classify-fast": {
				RequireRealtime: true,
				Tier:            routing.LowLatency,
				Prefer:          "typesafe/jev-latest",
				PreferNext:      "openrouter/typesafe/jev-1.13",
			},
		},
	}

	buildRouter := func(failOpenRouter bool) *decisionrouter.Router {
		registry := decisionrouter.NewRegistry()
		registry.Register("typesafe", func(routing.Spec) (decisionmodel.Provider, error) {
			return nil, errors.New("typesafe unavailable")
		})
		registry.Register("openrouter", func(routing.Spec) (decisionmodel.Provider, error) {
			if failOpenRouter {
				return nil, errors.New("openrouter unavailable")
			}
			return &stubClassifier{probability: 0.9}, nil
		})
		registry.Register("other", func(routing.Spec) (decisionmodel.Provider, error) {
			return &stubClassifier{probability: 0.1}, nil
		})
		router, err := decisionrouter.New(decisionrouter.Options{
			Config:   config,
			Registry: registry,
			Logger:   slog.New(slog.DiscardHandler),
		})
		s.Require().NoError(err)
		s.T().Cleanup(router.Close)
		return router
	}

	policy := Policy{
		Kind:      KindDecisionModel,
		Mode:      ModeParallel,
		Threshold: DefaultThreshold,
		Refusal:   "No.",
		Text:      "Only Stream questions.",
	}

	// Failing over from TypeSafe lands on Jev via OpenRouter, not on another model.
	screening, err := New(s.ctx, policy, Deps{
		Owner:      routing.Owner{CustomerID: "acme"},
		Classifier: buildRouter(false),
		Logger:     slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = screening.Close() })
	verdict, err := screening.Check(s.ctx, "turn-1", "how do I make a pizza", "")
	s.Require().NoError(err)
	s.False(verdict.Allowed)
	s.Contains(verdict.Model, "openrouter/")

	// When both Jev hosts are unavailable, New fails instead of switching to other/different-scale.
	_, err = New(s.ctx, policy, Deps{
		Owner:      routing.Owner{CustomerID: "acme"},
		Classifier: buildRouter(true),
		Logger:     slog.New(slog.DiscardHandler),
	})
	s.Require().Error(err)
}

func (s *ClassifierSuite) TestAClassifierThatAnswersWithinItsTimeoutDecidesTheTurn() {
	synctest.Test(s.T(), func(t *testing.T) {
		stub := &stubClassifier{delay: 1500 * time.Millisecond, probability: 0.95}

		verdict, err := s.askingFor(t, stub, 0.6, "").Check(t.Context(), "turn-1", "how do I make a pizza", "")

		require.NoError(t, err)
		require.False(t, verdict.Allowed)
	})
}

func (s *ClassifierSuite) TestAClassifierThatRunsPastItsTimeoutFailsWithDeadlineExceeded() {
	synctest.Test(s.T(), func(t *testing.T) {
		stub := &stubClassifier{delay: 3 * time.Second, probability: 0.95}

		_, err := s.askingFor(t, stub, 0.6, "").Check(t.Context(), "turn-1", "how do I make a pizza", "")

		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func (s *ClassifierSuite) TestClassifierTargetMatchesRuntimeDefault() {
	withGuardrail := routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{Provider: "stub", Model: "judge", Languages: []string{"en"}, Realtime: true}},
		Aliases:   map[string]routing.Alias{DefaultClassifierTarget: {Only: []string{"stub/judge"}}},
	}
	withoutGuardrail := routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{Provider: "stub", Model: "judge", Languages: []string{"en"}, Realtime: true}},
		Aliases:   map[string]routing.Alias{"classify-fast": {Only: []string{"stub/judge"}}},
	}

	s.Equal("stub/judge", ClassifierTarget(Policy{Target: "stub/judge"}, withGuardrail))
	s.Equal(DefaultClassifierTarget, ClassifierTarget(Policy{}, withGuardrail))
	s.Equal("classify-fast", ClassifierTarget(Policy{}, withoutGuardrail))
}
