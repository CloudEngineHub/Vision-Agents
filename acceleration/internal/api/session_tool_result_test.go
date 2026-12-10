//go:build integration

package api

import (
	"strings"

	"github.com/gorilla/websocket"
)

func (s *SessionEventsSuite) TestAToolResultMayNameItsCallByTheIDTheToolCallGaveIt() {
	opened := s.withATool()
	watching := s.watch(opened.Id)
	s.respond(opened.Id)

	asked := s.await(watching, "tool_call")
	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "id": asked["id"], "turn_id": asked["turn_id"], "output": "it ships tomorrow",
	}))

	ran := s.await(watching, "tool_ran")
	s.Equal("it ships tomorrow", ran["result"])
	s.Empty(ran["error"])
}

func (s *SessionEventsSuite) TestAToolResultsToolCallIDWinsOverItsID() {
	opened := s.withATool()
	watching := s.watch(opened.Id)
	s.respond(opened.Id)

	asked := s.await(watching, "tool_call")
	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "id": s.utils.uuid(), "output": "it ships tomorrow",
	}))

	s.Equal("it ships tomorrow", s.await(watching, "tool_ran")["result"])
}

func (s *SessionEventsSuite) TestAToolResultNamingNoCallIsAnsweredWithAnError() {
	opened := s.withATool()
	watching := s.watch(opened.Id)
	s.respond(opened.Id)
	s.await(watching, "tool_call")

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "tool_result", "output": "it ships tomorrow"}))

	failed := s.await(watching, "error")
	s.Equal("tool", failed["context"])
	s.Contains(failed["error"], "tool_call_id")
}

func (s *SessionEventsSuite) TestAToolResultNoCallWaitsForIsAnsweredWithWhyAndTheSocketStaysOpen() {
	opened := s.withATool()
	watching := s.watch(opened.Id)
	s.respond(opened.Id)
	asked := s.await(watching, "tool_call")
	unknown := s.utils.uuid()

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": unknown, "output": "it ships tomorrow",
	}))

	ignored := s.await(watching, "tool_result_ignored")
	s.Equal(unknown, ignored["tool_call_id"])
	s.NotContains(ignored, "request_id", "an id it was not sent is left out")
	s.NotEmpty(ignored["reason"])

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "it ships tomorrow",
	}))
	s.Equal("it ships tomorrow", s.await(watching, "tool_ran")["result"], "the call still takes its own result")
}

// Every command naming a call takes the name the tool_call gave it, as tool_result does.
func (s *SessionEventsSuite) TestEveryCommandNamingACallMayNameItByID() {
	for _, command := range []struct {
		name string
		// durable asks the call from a durable command, whose approval is recorded.
		durable bool
		send    map[string]any
		// then is sent after send, before wanted is awaited.
		then   map[string]any
		wanted string
	}{
		{name: "tool_hold", send: map[string]any{"type": "tool_hold"}, wanted: "tool_held"},
		{name: "tool_update", send: map[string]any{"type": "tool_update", "text": "searching 3 airlines"}, wanted: "tool_updated"},
		{
			name: "tool_approval", durable: true, send: map[string]any{"type": "tool_approval", "allowed": true},
			then: map[string]any{"type": "tool_result", "output": "it ships tomorrow"}, wanted: "tool_ran",
		},
	} {
		s.Run(command.name, func() {
			var watching *websocket.Conn
			var ids map[string]any
			if command.durable {
				watching, ids = s.commandsCallAsked()
			} else {
				opened := s.withATool()
				watching = s.watch(opened.Id)
				s.respond(opened.Id)
				asked := s.await(watching, "tool_call")
				ids = map[string]any{"tool_call_id": asked["id"]}
			}
			named := map[string]any{"id": ids["tool_call_id"], "request_id": ids["request_id"], "turn_id": ids["turn_id"]}

			s.Require().NoError(watching.WriteJSON(merged(command.send, named)))
			if command.then != nil {
				s.Require().NoError(watching.WriteJSON(merged(command.then, ids)))
			}

			answered := s.awaitWithoutError(watching, command.wanted)
			if command.wanted != "tool_ran" {
				s.Equal(ids["tool_call_id"], answered["id"])
			}
		})
	}
}

// A durable command's result naming another call is answered with every id it was sent with.
func (s *SessionEventsSuite) TestAToolResultOfACommandNamingNoCallIsAnsweredWithItsIDs() {
	watching, ids := s.commandsCallAsked()

	s.Require().NoError(watching.WriteJSON(merged(ids, map[string]any{
		"type": "tool_result", "tool_call_id": "call-nobody-made", "output": "it ships tomorrow",
	})))

	s.Equal(frame(merged(ids, map[string]any{"type": "tool_result_ignored", "tool_call_id": "call-nobody-made",
		"reason": errNoResultWaits.Error()})), frame(s.await(watching, "tool_result_ignored")))
}

// A replayed call answered twice, as replay_pending_tools allows, has its second result
// answered: the first is the one the model took.
func (s *SessionEventsSuite) TestAToolResultSentTwiceIsAnsweredTheSecondTime() {
	watching, ids := s.commandsCallAsked()
	result := merged(ids, map[string]any{"type": "tool_result", "output": "it ships tomorrow"})
	s.Require().NoError(watching.WriteJSON(result))
	s.Equal("it ships tomorrow", s.await(watching, "tool_ran")["result"])

	s.Require().NoError(watching.WriteJSON(result))

	s.Equal(frame(merged(ids, map[string]any{"type": "tool_result_ignored", "reason": errNoResultWaits.Error()})),
		frame(s.await(watching, "tool_result_ignored")))
}

// A result on another turn reaches nothing, and is answered naming the call by its whole id, as
// its tool_call did, so the sender can tell which of its calls it was; the call still waits.
func (s *SessionEventsSuite) TestAToolResultOnAnotherTurnNamesACallWithALongIDByItsWholeID() {
	watching, ids := s.longCallAsked()

	s.Require().NoError(watching.WriteJSON(merged(ids, map[string]any{"type": "tool_result",
		"turn_id": "turn-elsewhere", "output": "it ships tomorrow"})))

	s.Equal(frame(merged(ids, map[string]any{"type": "tool_result_ignored", "turn_id": "turn-elsewhere",
		"reason": errNoResultWaits.Error()})), frame(s.await(watching, "tool_result_ignored")))
	s.Require().NoError(watching.WriteJSON(merged(ids, map[string]any{"type": "tool_result", "output": "it ships tomorrow"})))
	s.Equal("it ships tomorrow", s.await(watching, "tool_ran")["result"])
}

// An id is repeated no longer than a request_id may be, so a watcher cannot fill the
// replay with what it sends.
func (s *SessionEventsSuite) TestAToolResultIgnoredRepeatsNoMoreThanTheStartOfALongID() {
	opened := s.withATool()
	watching := s.watch(opened.Id)
	long := strings.Repeat("x", 4*maxEchoedID)

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": long, "turn_id": long, "output": "it ships tomorrow",
	}))

	ignored := s.await(watching, "tool_result_ignored")
	s.Equal(long[:maxEchoedID], ignored["tool_call_id"])
	s.Equal(long[:maxEchoedID], ignored["turn_id"])
}

// An id that is not a string is no reason to close the socket: a command that never named a
// call by id is carried out as it was before.
func (s *SessionEventsSuite) TestACommandWithAnIDThatIsNotAStringIsStillCarriedOut() {
	answer := s.utils.uuid()
	opened := s.inWriting(CreateSessionRequest{
		Llm: pointerTo("echo/echo-model"), ConfigId: s.data.instructedAgent(answer),
	})
	watching := s.watch(opened.Id)

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "respond", "id": 7, "text": "hello"}))

	s.Contains(s.awaitWithoutError(watching, "responded")["text"], answer)
}

// A tool_result whose id is not a string names no call, and is answered as one naming none.
func (s *SessionEventsSuite) TestAToolResultWithAnIDThatIsNotAStringIsAnsweredWithAnError() {
	opened := s.withATool()
	watching := s.watch(opened.Id)
	s.respond(opened.Id)
	asked := s.await(watching, "tool_call")

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": "tool_result", "id": map[string]any{"call": 1}}))

	s.Equal("tool", s.await(watching, "error")["context"])
	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "it ships tomorrow",
	}))
	s.Equal("it ships tomorrow", s.await(watching, "tool_ran")["result"], "the socket stays open")
}

// A watcher that does not run a call is dropped only while the call waits: once it is
// answered, its result is answered as any other that reaches nothing.
func (s *SessionEventsSuite) TestAResultFromAWatcherThatDoesNotRunTheCallIsIgnoredOnceTheCallIsAnswered() {
	opened, backend, browser := s.backendsToolWatchedByItsUser("")
	s.respondFor(opened.Id)
	asked := s.await(browser, "tool_call")
	s.await(backend, "tool_call")
	s.Require().NoError(backend.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "it ships tomorrow",
	}))
	s.await(browser, "tool_ran")

	s.Require().NoError(browser.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": asked["id"], "output": "run in the browser",
	}))

	s.Equal(asked["id"], s.await(backend, "tool_result_ignored")["tool_call_id"], "every watcher is sent it")
}

// An unknown command is reported to every watcher naming its type, so it names no more of a
// long one than of a long id.
func (s *SessionEventsSuite) TestAnUnknownCommandIsReportedWithNoMoreThanTheStartOfALongType() {
	watching := s.watch(s.inWriting(CreateSessionRequest{}).Id)
	long := strings.Repeat("x", 1<<20)

	s.Require().NoError(watching.WriteJSON(map[string]any{"type": long}))

	s.Equal(`the command "`+strings.Repeat("x", 128)+`" does not exist`, s.await(watching, "error")["error"])
}

// A part of an unknown type is reported to every watcher naming its type, so it names no more
// of a long one than of a long id.
func (s *SessionEventsSuite) TestAnUnknownContentPartIsReportedWithNoMoreThanTheStartOfALongType() {
	watching := s.watch(s.inWriting(CreateSessionRequest{}).Id)

	s.Require().NoError(watching.WriteJSON(map[string]any{
		"type": "tool_result", "tool_call_id": "call-nobody-made", "output": []any{map[string]any{"type": strings.Repeat("x", 1<<20)}},
	}))

	s.Equal(`the content part type "`+strings.Repeat("x", 128)+`" is not valid: use "text" or "image_url"`, s.await(watching, "error")["error"])
}
