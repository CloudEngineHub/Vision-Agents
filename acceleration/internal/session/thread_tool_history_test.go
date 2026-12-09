//go:build integration

package session

import (
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	getstream "github.com/GetStream/getstream-go/v5"
)

// scheduled is what schedule_task answered an earlier message in these tests' threads.
const scheduled = "Scheduled: once, Sunday at 09:00. Remind the user to confirm order 1234."

// threadSessionSpec is a thread session as api.threadSession opens it for the person an SMS
// thread belongs to, under an agent config that schedules tasks and sets no resume_history, on an
// app and organization whose policies set none either. It offers schedule_task.
func (s *EpisodeReadingSuite) threadSessionSpec(thread string) Spec {
	return Spec{Origin: OriginBackend,

		CustomerID: s.customerID, ConfigID: s.configID, AgentName: "Athena",
		Text: true, PersistConversation: true, ConversationID: thread, Thread: true,
		LLMTarget: "en-low-latency", Instructions: "be brief",
		Scheduling:   store.AgentScheduling{Enabled: true},
		ThreadPerson: "sms-author", ThreadChannel: strings.TrimPrefix(thread, "agent:"),
	}
}

// remindedThread is a thread whose earlier reply scheduled a reminder: the person's message, the
// reply in Chat, and the schedule_task call that reply made in the thread's own session.
func (s *EpisodeReadingSuite) remindedThread() string {
	thread := s.thread("sms-author")
	s.record(exchange{cid: thread, user: "sms-author", agent: strings.TrimPrefix(thread, "agent:"),
		turn: "turn-1", question: "remind me on Sunday at 9", tool: "schedule_task", result: scheduled, seconds: -300})
	s.at(0)
	return thread
}

// replayed is what the model was handed of the agent's earlier replies, oldest first: its tool
// calls, their results and its text.
func replayed(params llm.ResponseParams) []llm.Message {
	var out []llm.Message
	for _, message := range harness.WithoutNotes(params.Input) {
		if message.Role == llm.Assistant || message.Role == llm.ToolResult {
			out = append(out, message)
		}
	}
	return out
}

// Defect: every message in a thread opens a new session, which got the thread's earlier replies
// back as text only. The model then read "Scheduled: ..." with no schedule_task call before it,
// and answered the next request with the same words instead of calling the tool.
func (s *EpisodeReadingSuite) TestAThreadSessionIsHandedItsEarlierToolCallsWhenNothingIsSet() {
	thread := s.remindedThread()

	params := s.threadSession(s.threadSessionSpec(thread), "and one on Monday at 10 "+uuid.NewString())

	s.Equal([]llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "call-turn-1", Name: "schedule_task", Arguments: `{}`}}},
		{Role: llm.ToolResult, ToolCallID: "call-turn-1", Content: scheduled},
		{Role: llm.Assistant, Content: "Done."},
	}, replayed(params))
}

// An agent config, app or organization that sets include_tools to false still gets a thread's
// replies back as text only.
func (s *EpisodeReadingSuite) TestAThreadSessionWithIncludeToolsFalseIsHandedTextOnly() {
	thread := s.remindedThread()
	spec := s.threadSessionSpec(thread)
	off := false
	spec.ResumeHistory = store.ResumeHistory{IncludeTools: &off}

	params := s.threadSession(spec, "and one on Monday at 10 "+uuid.NewString())

	s.Equal([]llm.Message{{Role: llm.Assistant, Content: "Done."}}, replayed(params))
}

// The control: a session on a conversation that is not a thread, with nothing set, still gets
// the earlier reply as text only. The expected value is what this test answered at 202e17a78,
// before thread sessions got their tool calls by default.
func (s *EpisodeReadingSuite) TestASessionOutsideAThreadIsStillHandedTextOnlyWhenNothingIsSet() {
	id := "support-" + uuid.NewString()
	creator := s.configID
	_, err := s.chat.Client.Chat().GetOrCreateChannel(s.ctx, "agent", id, &getstream.GetOrCreateChannelRequest{
		Data: &getstream.ChannelInput{CreatedByID: &creator,
			Members: []getstream.ChannelMemberRequest{{UserID: s.configID}, {UserID: "anya"}},
			Custom: map[string]any{
				persistent.CustomerField: s.customerID, "support_agent_id": s.configID, "support_owner_id": "anya",
				persistent.TriggerField: persistent.SessionCommandTrigger,
			}},
	})
	s.Require().NoError(err)
	cid := "agent:" + id
	s.asked(cid, "anya", "turn-1", "remind me on Sunday at 9", scheduled, -300)
	s.at(0)
	created, err := s.manager.Create(s.ctx, Spec{Origin: OriginOf(routing.Caller{UserID: "anya"}.ServerSide, auth.KindAuthenticated),

		CustomerID: s.customerID, AgentID: s.configID, AgentName: "Athena", Text: true, PersistConversation: true,
		ConversationID: cid, Caller: routing.Caller{UserID: "anya"}, CallerKind: auth.KindAuthenticated, LLMTarget: "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _, _ = s.manager.Close(created.ID(), OwnerOf(created.Spec())) })
	next := "and one on Monday at 10 " + uuid.NewString()
	_, _, err = created.RespondCommand(s.ctx, uuid.NewString(), next, "", nil, options.LLM{})
	s.Require().NoError(err)

	s.Equal([]llm.Message{{Role: llm.Assistant, Content: "Done."}}, replayed(s.replyTo(next)))
}

// Defect: the thread default replays tool calls past the rule that a conversation open to its
// members replays only the reader's own. A backend may open a thread channel for one of its users
// (Manager.resolveThreadChannel); on a thread open to its members, that session gets the calls
// of that user's sessions and not another member's.
func (s *EpisodeReadingSuite) TestAThreadOpenToItsMembersIsNotHandedAnotherMembersToolCalls() {
	id := persistent.ThreadChannelPrefix + uuid.NewString()
	creator := "anya"
	_, err := s.chat.Client.Chat().GetOrCreateChannel(s.ctx, "agent", id, &getstream.GetOrCreateChannelRequest{
		Data: &getstream.ChannelInput{CreatedByID: &creator,
			Members: []getstream.ChannelMemberRequest{{UserID: "anya"}, {UserID: "ben"}},
			Custom: map[string]any{
				"agent_config_id": s.configID, persistent.CustomerField: s.customerID, "support_agent_id": id,
				"support_owner_id": "anya", "support_access": "members", persistent.TriggerField: persistent.SessionCommandTrigger,
			}},
	})
	s.Require().NoError(err)
	thread := "agent:" + id
	member := func(user string) store.SessionOwner {
		return store.SessionOwner{UserID: user, CallerKind: string(auth.KindAuthenticated)}
	}
	s.record(exchange{cid: thread, user: "anya", agent: id, owner: member("anya"),
		turn: "turn-1", question: "remind me on Sunday at 9", tool: "schedule_task", result: scheduled, seconds: -600})
	s.record(exchange{cid: thread, user: "ben", agent: id, owner: member("ben"),
		turn: "turn-2", question: "check my inbox", tool: "inbox", result: "PRIVATE-INBOX-CONTENT-OF-BEN", seconds: -300})
	s.at(0)
	spec := s.threadSessionSpec(thread)
	spec.Caller, spec.CallerKind = routing.Caller{UserID: "anya"}, auth.KindAuthenticated
	spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)

	params := s.threadSession(spec, "and one on Monday at 10 "+uuid.NewString())

	var results []string
	for _, message := range replayed(params) {
		if message.Role == llm.ToolResult {
			results = append(results, message.Content)
		}
	}
	s.Equal([]string{scheduled}, results)
}

// Defect: a thread session read back the tool results of every session on the thread. A backend
// may open a session on a thread for one of its users (Manager.resolveThreadChannel), whose tools
// run with that user's own connections; the next message's session, the router's own, was then
// handed that user's results.
func (s *EpisodeReadingSuite) TestAThreadSessionIsNotHandedToolResultsOfAnotherOwnersSession() {
	thread := s.thread("sms-author")
	agent := strings.TrimPrefix(thread, "agent:")
	s.record(exchange{cid: thread, user: "sms-author", agent: agent,
		turn: "turn-1", question: "remind me on Sunday at 9", tool: "schedule_task", result: scheduled, seconds: -600})
	s.record(exchange{cid: thread, user: "sms-author", agent: agent, owner: store.SessionOwner{UserID: "staff", CallerKind: string(auth.KindServer)},
		turn: "turn-2", question: "what is in my inbox", tool: "inbox", result: "PRIVATE-INBOX-CONTENT-OF-STAFF", seconds: -300})
	s.at(0)

	params := s.threadSession(s.threadSessionSpec(thread), "and one on Monday at 10 "+uuid.NewString())

	var results []string
	for _, message := range replayed(params) {
		if message.Role == llm.ToolResult {
			results = append(results, message.Content)
		}
	}
	s.Equal([]string{scheduled}, results)
}

// Defect: a thread session whose page did not reach the start of the thread pinned the first
// thing said in any session on it, another owner's included, which the thread was never told.
func (s *EpisodeReadingSuite) TestAThreadSessionsOpeningIsTheFirstThingSaidInItsOwnersSessions() {
	thread := s.thread("sms-author")
	agent := strings.TrimPrefix(thread, "agent:")
	s.record(exchange{cid: thread, user: "sms-author", agent: agent, owner: store.SessionOwner{UserID: "staff", CallerKind: string(auth.KindServer)},
		turn: "turn-1", question: "what is in my inbox", tool: "inbox", result: "PRIVATE-INBOX-CONTENT-OF-STAFF", seconds: -600})
	s.record(exchange{cid: thread, user: "sms-author", agent: agent,
		turn: "turn-2", question: "remind me on Sunday at 9", tool: "schedule_task", result: scheduled, seconds: -300})
	recorded := recordedConversation{store: s.store, customerID: s.customerID, logger: slog.New(slog.DiscardHandler), ownOnly: true}

	said, _ := recorded.Opening(s.ctx, thread)

	s.Equal("remind me on Sunday at 9", said)
}

// Defect: a thread session that offers no tools was handed tool calls and results anyway, in a
// request that defines no tools, which a provider may refuse.
func (s *EpisodeReadingSuite) TestAThreadSessionThatOffersNoToolsIsHandedTextOnly() {
	thread := s.remindedThread()
	spec := s.threadSessionSpec(thread)
	spec.Scheduling = store.AgentScheduling{}

	params := s.threadSession(spec, "and one on Monday at 10 "+uuid.NewString())

	s.Empty(params.Tools)
	s.Equal([]llm.Message{{Role: llm.Assistant, Content: "Done."}}, replayed(params))
}

// The control: a level that sets include_tools to true still gets the tool calls on a session that
// offers no tools, as before thread sessions got them by default.
func (s *EpisodeReadingSuite) TestAThreadSessionThatOffersNoToolsWithIncludeToolsTrueIsHandedItsToolCalls() {
	thread := s.remindedThread()
	spec := s.threadSessionSpec(thread)
	spec.Scheduling = store.AgentScheduling{}
	on := true
	spec.ResumeHistory = store.ResumeHistory{IncludeTools: &on}

	params := s.threadSession(spec, "and one on Monday at 10 "+uuid.NewString())

	s.Empty(params.Tools)
	s.Equal([]llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "call-turn-1", Name: "schedule_task", Arguments: `{}`}}},
		{Role: llm.ToolResult, ToolCallID: "call-turn-1", Content: scheduled},
		{Role: llm.Assistant, Content: "Done."},
	}, replayed(params))
}
