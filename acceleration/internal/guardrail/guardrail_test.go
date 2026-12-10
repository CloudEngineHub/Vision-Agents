package guardrail

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

type PolicySuite struct {
	suite.Suite
}

func TestPolicySuite(t *testing.T) {
	suite.Run(t, new(PolicySuite))
}

func (s *PolicySuite) TestFrontmatterSaysHowToCheckAndTheBodyIsThePolicy() {
	policy, err := Parse(`---
type: decision_model
mode: blocking
threshold: 0.8
target: typesafe/jev-latest
refusal: I can only help with questions about Stream.
---
Only answer questions about Stream's SDKs.

Nothing else.
`)
	s.Require().NoError(err)

	s.Equal(KindDecisionModel, policy.Kind)
	s.Equal(ModeBlocking, policy.Mode)
	s.InDelta(0.8, policy.Threshold, 0.001)
	s.Equal("typesafe/jev-latest", policy.Target)
	s.Equal("I can only help with questions about Stream.", policy.Refusal)
	s.Equal("Only answer questions about Stream's SDKs.\n\nNothing else.", policy.Text)
}

func (s *PolicySuite) TestProseOnItsOwnIsAGuardrail() {
	// The shortest thing worth writing here is what the agent may be asked. Everything
	// else has a default, and the defaults are the ones that cost a caller the least.
	policy, err := Parse("Only answer questions about Stream.")
	s.Require().NoError(err)

	s.True(policy.Enabled, "a policy written down screens unless it says otherwise")
	s.Equal(KindDecisionModel, policy.Kind)
	s.Equal(ModeParallel, policy.Mode,
		"a check that adds no latency is what a voice agent needs by default")
	s.InDelta(DefaultThreshold, policy.Threshold, 0.001)
	s.Equal(DefaultRefusal, policy.Refusal)
	s.Equal("Only answer questions about Stream.", policy.Text)
}

func (s *PolicySuite) TestAPolicySwitchedOffScreensNothing() {
	// A new agent starts with its policy written and switched off, to be switched on once
	// it says what the agent is for.
	off := "---\nenabled: false\ntype: decision_model\n---\nOnly answer questions about Stream."
	policy, err := Parse(off)
	s.Require().NoError(err)

	s.False(policy.Enabled)
	s.False(Screens(off))
	s.True(Screens("---\nenabled: true\n---\nOnly answer questions about Stream."))
	s.True(Screens("Only answer questions about Stream."))
	s.False(Screens(" \n"), "an empty file is no guardrail")
}

func (s *PolicySuite) TestAPolicySwitchedOffIsStillValidated() {
	// Catches a file that is wrong while off and refused the moment it is switched on, long
	// after whoever wrote it has moved on.
	broken := "---\nenabled: false\ntreshold: 0.9\n---\nOnly Stream questions."
	_, err := Parse(broken)

	s.ErrorContains(err, "treshold")
	s.True(Screens(broken), "a file that does not parse is refused where it is read, not skipped")
}

func (s *PolicySuite) TestEnabledIsTrueOrFalse() {
	// Refused rather than read as off: "enabled: yes" meaning no guardrail is the opposite of
	// what it says.
	_, err := Parse("---\nenabled: yes\n---\nOnly Stream questions.")

	s.EqualError(err, `the value "yes" of the guardrail key "enabled" must be "true" or "false"`)
}

func (s *PolicySuite) TestADecisionGuardrailChecksWithADecisionModel() {
	// Catches the name a new agent's guardrail.md is written with refused as a way of
	// checking nobody has.
	policy, err := Parse("---\ntype: decision\n---\nOnly answer questions about Stream.")
	s.Require().NoError(err)

	s.Equal(KindDecisionModel, policy.Kind)
}

func (s *PolicySuite) TestAFileWrittenBeforeTheRenameStillChecksWithADecisionModel() {
	policy, err := Parse("---\ntype: lcm\n---\nOnly answer questions about Stream.")
	s.Require().NoError(err)

	s.Equal(KindDecisionModel, policy.Kind)
}

func (s *PolicySuite) TestAPolicyWithNothingToJudgeAgainstIsRefused() {
	_, err := Parse("---\ntype: decision_model\n---\n")

	s.ErrorContains(err, "no policy")
}

func (s *PolicySuite) TestAWayOfCheckingNobodyHasIsRefused() {
	// Refused rather than defaulted: an agent whose guardrail says "webhoook" and is
	// screened by a classifier is screened by something its own file does not name.
	_, err := Parse("---\ntype: vibes\n---\nOnly Stream questions.")

	s.ErrorContains(err, "vibes")
}

func (s *PolicySuite) TestAMisspeltSettingIsRefusedRatherThanIgnored() {
	// A threshold spelt "treshold" that is silently 0.6 is a guardrail whose settings are
	// not the ones the file says, and nothing about the running agent would show it.
	_, err := Parse("---\ntreshold: 0.9\n---\nOnly Stream questions.")

	s.ErrorContains(err, "treshold")
}

func (s *PolicySuite) TestAThresholdThatIsNotAProbabilityIsRefused() {
	_, err := Parse("---\nthreshold: 60\n---\nOnly Stream questions.")
	s.EqualError(err, `the guardrail threshold "60" must be higher than 0 and 1 or lower`)

	_, err = Parse("---\nthreshold: high\n---\nOnly Stream questions.")
	s.EqualError(err, `the value "high" of the guardrail key "threshold" must be a number`)
}

func (s *PolicySuite) TestAWebhookNeedsSomewhereToAsk() {
	_, err := Parse("---\ntype: webhook\n---\nAsk my server.")

	s.ErrorContains(err, "url")
}

func (s *PolicySuite) TestAUrlOnAPolicyThatCallsNothingIsRefused() {
	// A setting that is present and does nothing is worse than one that is absent: the
	// file says a server decides, and no server is ever asked.
	_, err := Parse("---\ntype: decision_model\nurl: https://example.test/check\n---\nOnly Stream questions.")

	s.EqualError(err, `a guardrail with the type "decision_model" must not contain the key "url"`)
}

func (s *PolicySuite) TestAWebhookUrlMustBeHTTPS() {
	// The webhook is posted only over https, so any other url would fail every check.
	for _, url := range []string{"http://example.test/check", "ftp://example.test/check", "example.test/check", "HTTP://example.test/check"} {
		_, err := Parse("---\ntype: webhook\nurl: " + url + "\n---\n")

		s.EqualError(err, fmt.Sprintf(`the guardrail url %q must start with "https://"`, url), url)
	}
}

func (s *PolicySuite) TestAWebhookNeedsNoPolicyProseBecauseTheServerHoldsThePolicy() {
	policy, err := Parse("---\ntype: webhook\nurl: https://example.test/check\n---\n")
	s.Require().NoError(err)

	s.Equal(KindWebhook, policy.Kind)
	s.Empty(policy.Text)
}

func (s *PolicySuite) TestAModeNobodyHasIsRefused() {
	_, err := Parse("---\nmode: eventually\n---\nOnly Stream questions.")

	s.ErrorContains(err, "eventually")
}

func (s *PolicySuite) TestAPolicyWithNothingToSayOnARefusalIsRefused() {
	// The refusal is the only part of this a caller ever hears, so a blank one is an agent
	// that goes silent on the turns it was configured to decline.
	_, err := Parse("---\nrefusal: \"\"\n---\nOnly Stream questions.")

	s.EqualError(err, `the guardrail key "refusal" must have a value`)
}

func (s *PolicySuite) TestADecisionModelPolicyMayRewordWhatIsAsked() {
	policy, err := Parse("---\ntype: decision_model\nquestion: Does `message` ask for medical advice that `policy` forbids?\n---\nNo medical advice.")
	s.Require().NoError(err)

	s.Equal("Does `message` ask for medical advice that `policy` forbids?", policy.Question)
}

func (s *PolicySuite) TestAQuestionOnAPolicyThatAsksNoDecisionModelIsRefused() {
	// Present and doing nothing: the file says what is asked, and nothing is ever asked it.
	_, err := Parse("---\ntype: llm\nquestion: Is `message` off topic?\n---\nOnly Stream questions.")
	s.EqualError(err, `a guardrail with the type "llm" must not contain the key "question"`)

	_, err = Parse("---\ntype: webhook\nurl: https://example.test/check\nquestion: Is `message` off topic?\n---\n")
	s.EqualError(err, `a guardrail with the type "webhook" must not contain the key "question"`)
}

func (s *PolicySuite) TestAConversationIsItsLastLinesAsWhoSaidThem() {
	// Seven things said, with a tool's call and its result between them: the first falls
	// off the front, and what no person said is no line.
	history := []llm.Message{
		{Role: llm.User, Content: "one"},
		{Role: llm.Assistant, Content: "two"},
		{Role: llm.User, Content: "three"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "lookup"}}},
		{Role: llm.ToolResult, Content: `{"dose":"5ml"}`, ToolCallID: "call-1"},
		{Role: llm.Assistant, Content: "four,\nover two lines"},
		{Role: llm.User, Content: "five"},
		{Role: llm.Assistant, Content: "six"},
		{Role: llm.User, Content: "seven"},
	}

	s.Equal("assistant: two\nuser: three\nassistant: four, over two lines\nuser: five\nassistant: six\nuser: seven",
		Conversation(history))
}

func (s *PolicySuite) TestALongConversationKeepsItsEndWithinTheBound() {
	// The end is what a follow-up points at, so that is what a long conversation keeps.
	history := []llm.Message{
		{Role: llm.User, Content: strings.Repeat("a", 2*conversationChars)},
		{Role: llm.Assistant, Content: "what dose for an adult?"},
	}

	said := "assistant: what dose for an adult?"
	kept := conversationChars - len("what dose for an adult?")

	// What is left of the long message is still the user's line, not words with no role.
	s.Equal("user: "+strings.Repeat("a", kept)+"\n"+said, Conversation(history))
}

func (s *PolicySuite) TestALongLineKeepsItsEndAndNotItsStart() {
	history := []llm.Message{{Role: llm.User, Content: strings.Repeat("a", conversationChars) + strings.Repeat("b", conversationChars)}}

	s.Equal("user: "+strings.Repeat("b", conversationChars), Conversation(history))
}

func (s *PolicySuite) TestABoundSpentByLaterLinesAddsNoEmptyEarlierOnes() {
	// The bound is spent by the last line, so the one before it is left out rather than
	// sent as a role with no words.
	history := []llm.Message{
		{Role: llm.User, Content: "older"},
		{Role: llm.Assistant, Content: strings.Repeat("b", conversationChars)},
	}

	s.Equal("assistant: "+strings.Repeat("b", conversationChars), Conversation(history))
}

func (s *PolicySuite) TestNothingSaidIsNoConversation() {
	s.Empty(Conversation(nil))
}
