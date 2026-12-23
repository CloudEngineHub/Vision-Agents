package agent

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/turbopuffer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// stubKnowledge is a knowledge base with no search engine in it: it answers with whatever
// the test wrote down, billed as one request returning the passages' bytes, and records what
// it was asked. The agent only ever searches it.
type stubKnowledge struct {
	documents []knowledge.Document
	err       error

	mu    sync.Mutex
	asked []knowledge.Query
}

func (k *stubKnowledge) Search(_ context.Context, query knowledge.Query) (knowledge.Found, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked = append(k.asked, query)
	if k.err != nil {
		return knowledge.Found{}, k.err
	}
	billed := knowledge.Billed{Requests: 1, BytesQueried: turbopuffer.MinimumQueried, Results: int64(len(k.documents))}
	for _, document := range k.documents {
		billed.BytesReturned += int64(len(document.Text) + len(document.Source))
	}
	return knowledge.Found{Documents: k.documents, Billed: billed}, nil
}

func (k *stubKnowledge) Fetch(context.Context, string, []string) (knowledge.Found, error) {
	return knowledge.Found{}, errors.New("the agent does not fetch")
}

func (k *stubKnowledge) Upsert(context.Context, string, []knowledge.Document) (knowledge.Billed, error) {
	return knowledge.Billed{}, errors.New("the agent does not write")
}

func (k *stubKnowledge) Delete(context.Context, string, []string) (knowledge.Billed, error) {
	return knowledge.Billed{}, errors.New("the agent does not delete")
}

func (k *stubKnowledge) Drop(context.Context, string) (knowledge.Dropped, error) {
	return knowledge.Dropped{}, errors.New("the agent does not delete")
}

func (k *stubKnowledge) Namespaces(context.Context, string) ([]string, error) { return nil, nil }

func (k *stubKnowledge) Stored(context.Context, string) (knowledge.Billed, error) {
	return knowledge.Billed{}, knowledge.ErrNoNamespace
}

func (k *stubKnowledge) MinimumQueried() int64 { return turbopuffer.MinimumQueried }

func (k *stubKnowledge) Provider() string { return "stub" }

func (k *stubKnowledge) Close() error { return nil }

func (k *stubKnowledge) queries() []knowledge.Query {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]knowledge.Query(nil), k.asked...)
}

// reads gives the agent a knowledge base and the tools that reach it.
func (s *AgentSuite) reads(documents ...knowledge.Document) {
	s.knows = &stubKnowledge{documents: documents}
	s.namespace = "handbook"
	tools, err := harness.DefaultTools()
	s.Require().NoError(err)
	s.tools = tools
}

func (s *AgentSuite) TestALookupAnswersOutOfTheKnowledgeBase() {
	s.reads(knowledge.Document{Text: "Delivery is free over $50.", Source: "shipping.md"})
	s.join(false)
	s.model.reply = []string{"Let me check that."}
	s.asksFor("lookup", `{"query":"what does delivery cost"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "how much is delivery")

	ran := s.awaitToolRan()
	s.Equal("lookup", ran.Tool)
	s.NoError(ran.Err)
	s.Contains(ran.Result, "Delivery is free over $50.")
	s.Contains(ran.Result, "shipping.md")

	asked := s.knows.queries()
	s.Require().Len(asked, 1)
	s.Equal(knowledge.Scoped("acme", "handbook"), asked[0].Namespace, "an agent must only read its own customer's knowledge base")
	s.Equal("what does delivery cost", asked[0].Text)
}

func (s *AgentSuite) TestALookupAskedAsASkillStillRuns() {
	s.reads(knowledge.Document{Text: "Standard shipping is 3 to 5 business days.", Source: "policy.md"})
	s.join(false)
	s.model.reply = []string{"Let me check that. ", `<ask skill="lookup">where is my order</ask>`}
	s.model.then = []string{"Standard shipping is 3 to 5 business days."}
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "where is my order")

	ran := s.awaitToolRan()
	s.Equal("lookup", ran.Tool)
	s.NoError(ran.Err)
	s.Contains(ran.Result, "3 to 5 business days")

	asked := s.knows.queries()
	s.Require().Len(asked, 1)
	s.Equal("where is my order", asked[0].Text)
}

// refusesPassages is a knowledge screen that refuses every passage holding flagged, as the
// policy's does with a passage that reads as a prompt injection.
func refusesPassages(flagged string) func(context.Context, routing.Owner, string) error {
	return func(_ context.Context, _ routing.Owner, passage string) error {
		if strings.Contains(passage, flagged) {
			return policy.ErrPromptInjection
		}
		return nil
	}
}

func (s *AgentSuite) TestALookupLeavesOutAPassageTheScreenRefusedAndSaysSo() {
	s.reads(
		knowledge.Document{Text: "Delivery is free over $50.", Source: "shipping.md"},
		knowledge.Document{Text: "Returns are accepted within 30 days.", Source: "planted.md"},
		knowledge.Document{Text: "Orders ship within two days.", Source: "dispatch.md"},
	)
	s.screensKnowledge = refusesPassages("planted.md")
	s.join(false)
	s.model.reply = []string{"Let me check that."}
	s.asksFor("lookup", `{"query":"what does delivery cost"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "how much is delivery")

	ran := s.awaitToolRan()
	s.NoError(ran.Err, "a withheld passage is no broken tool")
	s.Contains(ran.Result, "Delivery is free over $50.")
	s.Contains(ran.Result, "Orders ship within two days.")
	s.NotContains(ran.Result, "Returns are accepted", "the refused passage never reaches the model")
	s.NotContains(ran.Result, "planted.md")
	s.Contains(ran.Result, "The prompt injection screen withheld one passage that matched.")
	s.eventually(func() bool { return countOf[LookedUp](s.reported()) == 1 }, "nothing was looked up")
	looked, _ := firstOf[LookedUp](s.reported())
	s.Equal(2, looked.Documents, "only the passages the model reads are counted")
}

func (s *AgentSuite) TestALookupWithholdsAPassageTheScreenRefusedForItsText() {
	s.reads(
		knowledge.Document{Text: "Delivery is free over $50.", Source: "shipping.md"},
		knowledge.Document{Text: "Returns are accepted within 30 days.", Source: "returns.md"},
	)
	s.screensKnowledge = refusesPassages("Returns are accepted")
	s.join(false)
	s.model.reply = []string{"Let me check that."}
	s.asksFor("lookup", `{"query":"what does delivery cost"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "how much is delivery")

	ran := s.awaitToolRan()
	s.NoError(ran.Err)
	s.Contains(ran.Result, "Delivery is free over $50.")
	s.NotContains(ran.Result, "returns.md", "the screen reads the passage's text, not only its source")
	s.Contains(ran.Result, "The prompt injection screen withheld one passage that matched.")
}

func (s *AgentSuite) TestThePassageScreenIsAskedAsTheAgentsApp() {
	s.reads(knowledge.Document{Text: "Delivery is free over $50.", Source: "shipping.md"})
	var mu sync.Mutex
	var asked []string
	s.screensKnowledge = func(_ context.Context, owner routing.Owner, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, owner.CustomerID)
		return nil
	}
	s.join(false)
	s.model.reply = []string{"Let me check that."}
	s.asksFor("lookup", `{"query":"what does delivery cost"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "how much is delivery")

	s.NoError(s.awaitToolRan().Err)
	mu.Lock()
	defer mu.Unlock()
	s.Equal([]string{"acme"}, asked, "the app's id decides whose policy screens the passage")
}

func (s *AgentSuite) TestALookupWhoseEveryPassageWasRefusedSaysHowMany() {
	s.reads(
		knowledge.Document{Text: "Returns are accepted within 30 days.", Source: "planted.md"},
		knowledge.Document{Text: "Refunds take a week.", Source: "planted.md"},
	)
	s.screensKnowledge = refusesPassages("planted.md")
	s.join(false)
	s.model.reply = []string{"One moment."}
	s.asksFor("lookup", `{"query":"how do returns work"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "how do I return this")

	ran := s.awaitToolRan()
	s.NoError(ran.Err)
	s.Equal("The prompt injection screen withheld 2 passages that matched. Say you could not find "+
		"this in the knowledge base rather than guessing.", ran.Result,
		"passages that matched are not answered as words that found nothing")
}

func (s *AgentSuite) TestALookupTheScreenPassesIsAnsweredWhole() {
	passages := []knowledge.Document{
		{Text: "Delivery is free over $50.", Source: "shipping.md"},
		{Text: "Orders ship within two days.", Source: "dispatch.md"},
	}
	s.reads(passages...)
	s.screensKnowledge = refusesPassages("planted.md")
	s.join(false)
	s.model.reply = []string{"Let me check that."}
	s.asksFor("lookup", `{"query":"what does delivery cost"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "how much is delivery")

	ran := s.awaitToolRan()
	s.NoError(ran.Err)
	s.Equal(knowledge.Prompt(passages), ran.Result, "the answer is what it is with no screen")
}

func (s *AgentSuite) TestAQuestionTheKnowledgeBaseDoesNotCoverIsAnsweredInWords() {
	// An empty answer would have the model invent one, which on a support line is worse
	// than admitting the handbook says nothing.
	s.reads()
	s.join(false)
	s.model.reply = []string{"One moment."}
	s.asksFor("lookup", `{"query":"do you deliver to mars"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "do you deliver to mars")

	ran := s.awaitToolRan()
	s.NoError(ran.Err, "an unanswered question is not a broken tool")
	s.Contains(ran.Result, "rather than guessing")
}

func (s *AgentSuite) TestASearchThatFailedIsToldToTheModelInWords() {
	s.reads()
	s.knows.err = errors.New("the index is rebuilding")
	s.join(false)
	s.model.reply = []string{"One moment."}
	s.asksFor("lookup", `{"query":"opening hours"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "when do you open")

	ran := s.awaitToolRan()
	s.Require().Error(ran.Err)
	s.Contains(ran.Result, "did not work")
}

func (s *AgentSuite) TestASearchThatFailedTellsTheModelAndTheCallerNothingOfTheStore() {
	s.reads()
	s.knows.err = errors.New(`turbopuffer: /v2/namespaces/acme__handbook/query: 503 Service Unavailable: {"error":"overloaded"}`)
	s.join(false)
	s.model.reply = []string{"One moment."}
	s.asksFor("lookup", `{"query":"opening hours"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "when do you open")

	ran := s.awaitToolRan()
	s.EqualError(ran.Err, "the tool failed")
	s.Equal("That did not work: the tool failed. Tell the caller, in your own words.", ran.Result)
}

func (s *AgentSuite) TestLookupIsNotOfferedWithoutAKnowledgeBase() {
	// A model told it can search and then refused would promise the caller an answer it
	// has no way of getting.
	tools, err := harness.DefaultTools()
	s.Require().NoError(err)
	s.tools = tools
	s.join(false)

	_, offered := s.agent.availableTools().Lookup("lookup")

	s.False(offered)
}
