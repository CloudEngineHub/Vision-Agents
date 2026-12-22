package agent

import (
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

// Handles of the stub memories below, worked out apart from memory.Handle: "n" and the first
// eight hex digits of the id's SHA-256.
const (
	peanutsHandle = "nabd25dde"
	alHandle      = "n8cd50e69"
)

func forgetCall(id string, handles ...string) llm.ToolCall {
	arguments := `{"ids":[`
	for i, handle := range handles {
		if i > 0 {
			arguments += ","
		}
		arguments += `"` + handle + `"`
	}
	return llm.ToolCall{ID: id, Name: forgetMemoriesTool, Arguments: arguments + `]}`}
}

// remembersAna is a store holding two notes about ana and one about bob, under the same app.
func (s *AgentSuite) remembersAna() {
	s.remembers = &stubMemory{
		knows: []memory.Memory{
			{ID: "mem-peanuts", Text: "Is allergic to peanuts"},
			{ID: "mem-al", Text: "Prefers to be called Al"},
		},
		others: []memory.Memory{{ID: "mem-bob", Text: "Lives in Austin"}},
	}
	s.memoryUser = "ana"
}

func (s *AgentSuite) offersForgetting() bool {
	_, offered := s.agent.availableTools().Lookup(forgetMemoriesTool)
	return offered
}

func (s *AgentSuite) TestAPersonWhoAsksToForgetANoteHasItDeletedAndNotShownAgain() {
	// The agent said it had removed the note, nothing deleted it, and the next session
	// recalled it again.
	s.remembersAna()
	s.joinText()
	s.model.calls = []llm.ToolCall{forgetCall("call-1", peanutsHandle)}
	s.model.then = []string{"Done, I have forgotten that."}

	_, err := s.agent.RespondTo(s.ctx, "Please forget that I'm allergic to peanuts", nil, options.LLM{})
	s.Require().NoError(err)

	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.Contains(ran.Result, "Deleted 1 note")
	s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the result was never answered")
	asked := s.model.requests()
	s.Contains(asked[0].Instructions, "["+peanutsHandle+`] "Is allergic to peanuts"`)
	s.NotContains(asked[1].Instructions, "allergic to peanuts", "the deleted note was still in the prompt")
	s.Contains(asked[1].Instructions, "["+alHandle+`] "Prefers to be called Al"`, "a note nobody asked to forget is kept")

	mine, others := s.remembers.kept()
	s.Equal([]memory.Memory{{ID: "mem-al", Text: "Prefers to be called Al"}}, mine)
	s.Len(others, 1, "another user's notes are never touched")
	s.eventually(func() bool { return len(s.remembers.turnsForgotten()) > 0 },
		"the turn that asked was never forgotten, so the store could learn the note again from it")
	s.Equal(ran.TurnID, s.remembers.turnsForgotten()[0])

	_, err = s.agent.RespondTo(s.ctx, "What do you know about me?", nil, options.LLM{})
	s.Require().NoError(err)
	s.eventually(func() bool { return len(s.model.requests()) == 3 }, "the next turn was never answered")
	s.NotContains(s.model.requests()[2].Instructions, "allergic to peanuts", "the note came back later in the session")
}

func (s *AgentSuite) TestForgettingRefusesAnIdThatIsNotOneOfThePersonsNotes() {
	// A model, or a note written to steer one, may name any id. Only the person's own notes,
	// as the store recalled them for this session, can be deleted.
	s.remembersAna()
	s.joinText()
	s.Require().True(s.offersForgetting())

	for i, call := range []llm.ToolCall{
		forgetCall("raw", "mem-bob"),
		forgetCall("handle", memory.Handle("mem-bob")),
		forgetCall("mixed", alHandle, memory.Handle("mem-bob")),
		forgetCall("own-raw-id", "mem-peanuts"),
		forgetCall("none"),
	} {
		ran := s.runsTool(call, i+1)

		s.Error(ran.Err, call.ID)
		s.Contains(ran.Result, "nothing was deleted", call.ID)
	}
	mine, others := s.remembers.kept()
	s.Len(mine, 2, "a refused call deleted one of the person's notes")
	s.Len(others, 1, "a refused call deleted another user's note")
	s.Contains(s.agent.prompted(), "Is allergic to peanuts")
}

func (s *AgentSuite) TestANoteTheStoreCouldNotDeleteIsStillShownAndTheModelIsTold() {
	s.remembersAna()
	s.remembers.deleteErr = errors.New("mem0: 503 from 10.0.0.7")
	s.joinText()

	ran := s.runsTool(forgetCall("call-1", peanutsHandle), 1)

	s.NoError(ran.Err)
	s.Contains(ran.Result, "Nothing was deleted")
	s.NotContains(ran.Result, "10.0.0.7")
	s.Contains(s.agent.prompted(), "Is allergic to peanuts", "a note still kept is still shown")
	s.Empty(s.remembers.turnsForgotten())
}

func (s *AgentSuite) TestAnAgentWhoseMemoriesAreTheCustomersIsNotOfferedForgetting() {
	// Without a user, one conversation would delete what every conversation of the customer
	// recalls.
	s.remembersAna()
	s.memoryUser = ""
	s.joinText()

	s.False(s.offersForgetting())
	prompted := s.agent.prompted()
	s.Contains(prompted, `"Is allergic to peanuts"`)
	s.Contains(prompted, "You cannot delete these notes")
	s.NotContains(prompted, forgetMemoriesTool, "the model was told of a tool it does not have")
	s.NotContains(prompted, peanutsHandle)

	ran := s.runsTool(forgetCall("call-1", peanutsHandle), 1)
	s.Error(ran.Err)
	mine, _ := s.remembers.kept()
	s.Len(mine, 2)
}

func (s *AgentSuite) TestAnAgentWithoutMemoryIsNotOfferedForgetting() {
	s.memoryUser = "ana"
	s.joinText()

	s.False(s.offersForgetting())
}

func (s *AgentSuite) TestACallersOwnForgetMemoriesKeepsTheNameAndIsNotContradicted() {
	// The caller's tool deletes notes its own way, so the model is neither shown handles it
	// cannot use nor told it cannot delete anything.
	s.remembersAna()
	s.ownsTools("forgotten by the caller")
	s.tools.Tools = append(s.tools.Tools, harness.Tool{Name: forgetMemoriesTool, Description: "mine"})
	s.joinText()

	tools := s.agent.availableTools()
	s.NoError(tools.Validate(), "the name is offered once")
	tool, _ := tools.Lookup(forgetMemoriesTool)
	s.Equal("mine", tool.Description)
	prompted := s.agent.prompted()
	s.Contains(prompted, `- "Is allergic to peanuts"`)
	s.NotContains(prompted, peanutsHandle)
	s.NotContains(prompted, "You cannot delete these notes")

	ran := s.runsTool(forgetCall("call-1", peanutsHandle), 1)
	s.Equal("forgotten by the caller", ran.Result)
	mine, _ := s.remembers.kept()
	s.Len(mine, 2, "the router deleted nothing for a caller's own tool")
}

func (s *AgentSuite) TestAnIncognitoSessionIsNotOfferedForgettingAndSaysItCannot() {
	// An incognito session changes nothing that is kept, a deletion included.
	s.remembersAna()
	s.incognito = true
	s.join(false)

	s.False(s.offersForgetting())
	prompted := s.agent.prompted()
	s.Contains(prompted, `- "Is allergic to peanuts"`)
	s.Contains(prompted, "You cannot delete these notes")
	s.NotContains(prompted, forgetMemoriesTool)
}

func (s *AgentSuite) TestACallersDeferredForgetMemoriesKeepsTheName() {
	s.remembersAna()
	s.tools = harness.Tools{Deferred: []harness.Tool{{Name: forgetMemoriesTool, Description: "mine"}}}
	s.joinText()

	s.False(s.offersForgetting(), "the caller's tool would be offered twice once loaded")
	s.NotContains(s.agent.prompted(), peanutsHandle)
	s.NotContains(s.agent.prompted(), "You cannot delete these notes")
}

func (s *AgentSuite) TestTheNotesFollowACallersForgetMemoriesSetMidSession() {
	s.remembersAna()
	s.joinText()
	s.Require().Contains(s.agent.prompted(), peanutsHandle)

	s.Require().NoError(s.agent.SetTools(s.ctx, harness.Tools{Tools: []harness.Tool{{Name: forgetMemoriesTool, Description: "mine"}}}, func() {}))

	s.NotContains(s.agent.prompted(), peanutsHandle, "the handles were left for a tool that no longer takes them")
	s.Contains(s.agent.prompted(), `- "Is allergic to peanuts"`)

	s.Require().NoError(s.agent.SetTools(s.ctx, harness.Tools{}, func() {}))
	s.Contains(s.agent.prompted(), "["+peanutsHandle+"]", "the router's tool is offered again, with its handles")
}

func (s *AgentSuite) TestOneCallForgetsEveryNoteItNamesOnce() {
	s.remembersAna()
	s.joinText()

	ran := s.runsTool(forgetCall("call-1", peanutsHandle, alHandle, "["+peanutsHandle+"]"), 1)

	s.Require().NoError(ran.Err)
	s.Contains(ran.Result, "Deleted 2 notes")
	mine, others := s.remembers.kept()
	s.Empty(mine)
	s.Len(others, 1)
	s.Equal("be brief", s.agent.prompted(), "no note is left to show")
}

// answeredError is a store's refusal that carries its answer, as mem0's does.
type answeredError struct{ status int }

func (e answeredError) Error() string {
	return "mem0: /v1/batch/: 400 Bad Request: memory Is allergic to peanuts could not be deleted"
}
func (e answeredError) StatusCode() int { return e.status }

func (s *AgentSuite) TestAFailedDeletionIsLoggedWithoutWhatTheStoreAnswered() {
	// The store's answer can repeat the note the person asked to have forgotten.
	s.logs = &logLines{}
	s.remembersAna()
	s.remembers.deleteErr = answeredError{status: 400}
	s.join(false)

	s.runsTool(forgetCall("call-1", peanutsHandle), 1)

	logged := s.logs.records("could not delete the notes the person asked to forget")
	s.Require().Len(logged, 1)
	s.Equal(float64(400), logged[0]["status"])
	s.Equal("error", logged[0]["error_code"])
	s.logs.mu.Lock()
	all := s.logs.buf.String()
	s.logs.mu.Unlock()
	s.NotContains(all, "allergic to peanuts could not be deleted")
}
