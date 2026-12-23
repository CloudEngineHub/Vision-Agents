//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SessionVerbsSuite covers what can be done to a session once it is open: speaking,
// answering, changing what it runs on, renaming it, and carrying it on somewhere else.
type SessionVerbsSuite struct {
	RouterSuite
}

func TestSessionVerbsSuite(t *testing.T) {
	runSuite(t, new(SessionVerbsSuite))
}

func (s *SessionVerbsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *SessionVerbsSuite) TestSayingSomethingSpeaksItWithoutTheModel() {
	said := "one moment, " + s.utils.uuid()
	opened := s.onACall()

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(
		http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/say", SayRequest{Text: said}, nil))

	s.Require().Eventually(func() bool {
		for _, spoken := range s.voice.spoken() {
			if spoken == said {
				return true
			}
		}
		return false
	}, settleFor, 5*time.Millisecond, "nothing was said")
}

func (s *SessionVerbsSuite) TestSayingNothingIsRefused() {
	opened := s.onACall()

	status, failure := s.serverClient.failure(
		http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/say", SayRequest{Text: ""})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "must not be empty (body.text")
}

func (s *SessionVerbsSuite) TestAModelOfTheCustomersOwnThatCannotBeReadIsAnInternalError() {
	opened := s.serverClient.createSession(textSession(nil))
	name := "own-" + s.utils.uuid()
	s.failQueries(name)

	for _, path := range []string{"/settings", ""} {
		status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/sessions/"+opened.Id+path,
			SessionSettingsRequest{Llm: pointerTo("custom/" + name)})

		s.Equal(http.StatusInternalServerError, status, path)
		s.Contains(string(body), `"code":"internal_error"`, path)
		s.NotContains(string(body), "store:", path)
		s.NotContains(string(body), "deadline", path)
	}
}

func (s *SessionVerbsSuite) TestAModelThatFailsTheTestRequestGetsAFixedMessage() {
	opened := s.serverClient.createSession(textSession(nil))
	for _, path := range []string{"/settings", ""} {
		status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/sessions/"+opened.Id+path,
			SessionSettingsRequest{Llm: pointerTo("failing/failing-model")})

		s.Equal(http.StatusBadRequest, status, path)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(body, &answered), path)
		s.Equal("invalid_request", answered.Error.Code, path)
		s.Equal(`the model "failing/failing-model" cannot answer`, answered.Error.Message, path)
		s.NotContains(string(body), "the provider is down", path)
		s.NotContains(string(body), "agent:", path)
	}
}

func (s *SessionVerbsSuite) TestAModelTheCustomerDoesNotHaveIsRefusedByName() {
	opened := s.serverClient.createSession(textSession(nil))
	name := "own-" + s.utils.uuid()

	for _, path := range []string{"/settings", ""} {
		status, failure := s.serverClient.failure(http.MethodPatch, "/v1/agents/sessions/"+opened.Id+path,
			SessionSettingsRequest{Llm: pointerTo("custom/" + name)})

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(failure, `the custom model "custom/`+name+`" does not exist`, path)
	}
}

func (s *SessionVerbsSuite) TestChangingASessionsModelsLeavesEveryOtherSessionOnItsOwn() {
	opened, untouched := s.onACall(), s.onACall()

	var changed Session
	s.Require().Equal(http.StatusOK, s.serverClient.do(
		http.MethodPatch, "/v1/agents/sessions/"+opened.Id+"/settings",
		SessionSettingsRequest{Llm: pointerTo("vision/vision-model"), Voice: pointerTo("ada")}, &changed))

	s.Equal("vision/vision-model", value(changed.Llm))
	s.Equal("ada", value(changed.Voice))
	s.Equal("vision/vision-model", value(s.serverClient.getSession(opened.Id).Llm))
	s.Equal("stub/stub-model", value(s.serverClient.getSession(untouched.Id).Llm),
		"only the session asked about changes")
}

func (s *SessionVerbsSuite) TestTheBackendReadsTheBriefBackFromChangingModels() {
	owner := s.data.createUser()
	request, brief := s.data.briefed(textSession(nil))
	opened := s.serverClient.actingFor(owner).createSession(request)

	var changed Session
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(owner).do(http.MethodPatch,
		"/v1/agents/sessions/"+opened.Id+"/settings",
		SessionSettingsRequest{Llm: pointerTo("vision/vision-model")}, &changed))

	s.Equal(brief, value(changed.Instructions))
}

func (s *SessionVerbsSuite) TestAModelNobodyDeployedIsRefusedAndChangesNothing() {
	opened := s.onACall()
	was := s.serverClient.getSession(opened.Id)

	status, _ := s.serverClient.call(http.MethodPatch,
		"/v1/agents/sessions/"+opened.Id+"/settings",
		SessionSettingsRequest{Sts: pointerTo("openai/gpt-realtime-2")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(value(was.Mode), value(s.serverClient.getSession(opened.Id).Mode),
		"a refused change leaves the session as it was")
}

func (s *SessionVerbsSuite) TestACallPinnedToABatchTranscriberIsRefusedWhenItStarts() {
	// On 6d4d0d4a the session was created, then refused a transcriber on every frame.
	pinned := "batch/" + batchModel

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sessions",
		CreateSessionRequest{StartVoice: pointerTo(true), Stt: &pinned})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `"message":"the stt model of the session cannot start: the model \"`+pinned+
		`\" is a batch model for recordings: for a live call, use \"en-low-latency\""`)
}

func (s *SessionVerbsSuite) TestMovingACallOntoATranscriberThatDoesNotExistIsRefusedAsAFieldOfTheRequest() {
	// The route answers a 400 `validation_failed` that names the field.
	opened := s.onACall()

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Stt: pointerTo(madeUpSTT)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *SessionVerbsSuite) TestMovingACallOntoATranscriberThatDoesNotExistThroughItsSettingsIsRefusedAsAFieldOfTheRequest() {
	// The route answers a 400 `validation_failed` that names the field.
	opened := s.onACall()

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id+"/settings",
		SessionSettingsRequest{Stt: pointerTo(madeUpSTT)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
}

func (s *SessionVerbsSuite) TestMovingACallOntoAVoiceThatDoesNotExistIsRefusedAsAFieldOfTheRequest() {
	opened := s.onACall()

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Tts: pointerTo(madeUpTTS)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *SessionVerbsSuite) TestMovingACallOntoAVoiceThatDoesNotExistThroughItsSettingsIsRefusedAsAFieldOfTheRequest() {
	opened := s.onACall()

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id+"/settings",
		SessionSettingsRequest{Tts: pointerTo(madeUpTTS)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
}

func (s *SessionVerbsSuite) TestAConversationInWritingHasNoVoiceToChange() {
	opened := s.serverClient.createSession(textSession(nil))

	status, _ := s.serverClient.call(http.MethodPatch,
		"/v1/agents/sessions/"+opened.Id+"/settings",
		SessionSettingsRequest{Tts: pointerTo("en-low-latency")})

	s.Equal(http.StatusBadRequest, status)
}

func (s *SessionVerbsSuite) TestChangingASessionNobodyOpenedIsNotFound() {
	status, _ := s.serverClient.call(http.MethodPatch,
		"/v1/agents/sessions/"+s.utils.uuid()+"/settings",
		SessionSettingsRequest{Llm: pointerTo("vision/vision-model")})

	s.Equal(http.StatusNotFound, status)
}

func (s *SessionVerbsSuite) TestASessionIsRenamedAndMovedInOneRequest() {
	opened := s.serverClient.createSession(textSession(nil))

	s.Require().Equal(http.StatusOK, s.serverClient.do(
		http.MethodPatch, "/v1/agents/sessions/"+opened.Id, UpdateSessionRequest{
			Title:       pointerTo("Pricing"),
			Description: pointerTo("Asked twice"),
			Custom:      &map[string]any{"pinned": true},
			Llm:         pointerTo("vision/vision-model"),
		}, nil))

	read := s.serverClient.getSession(opened.Id)
	s.Equal("Pricing", value(read.Title))
	s.Equal("Asked twice", value(read.Description))
	s.Equal(map[string]any{"pinned": true}, value(read.Custom))
	s.Equal("vision/vision-model", value(read.Llm))
}

func (s *SessionVerbsSuite) TestASessionBeingRecordedCannotTakeItBack() {
	opened := s.serverClient.createSession(textSession(nil))

	var updated Session
	s.Require().Equal(http.StatusOK, s.serverClient.do(
		http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		map[string]any{"id": s.utils.uuid(), "incognito": true, "title": "Renamed"}, &updated))

	s.Equal(opened.Id, updated.Id, "an update cannot move a session to another id either")
	s.Nil(updated.Incognito)
	s.Equal("Renamed", value(updated.Title))
}

func (s *SessionVerbsSuite) TestARefusedModelLeavesTheWholeUpdateUndone() {
	opened := s.serverClient.createSession(textSession(nil))
	s.serverClient.updateSession(opened.Id, UpdateSessionRequest{Title: pointerTo("First ask")})

	status, _ := s.serverClient.call(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Title: pointerTo("Renamed"), Sts: pointerTo("openai/gpt-realtime-2")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("First ask", value(s.serverClient.getSession(opened.Id).Title))
}

func (s *SessionVerbsSuite) TestAnotherAppsSessionIsNotTheirsToRename() {
	opened := s.serverClient.createSession(textSession(nil))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
			UpdateSessionRequest{Title: pointerTo("Mine now")}, nil)
	})
}

func (s *SessionVerbsSuite) TestAskingForAResponseNamesTheTurnItAnswersAs() {
	opened := s.serverClient.createSession(textSession(nil))

	var answering AgentResponse
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(
		http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses",
		CreateResponseRequest{Text: "Is Stream better than Sendbird?"}, &answering))

	s.Equal(opened.Id, answering.SessionId)
	s.Equal(AgentResponseStatusRunning, answering.Status,
		"it answers once the turn has started, not once it has finished")
	s.NotEmpty(answering.Id, "the turn it will be written down as")
}

func (s *SessionVerbsSuite) TestAResponseMayCapItsOwnLength() {
	opened := s.serverClient.createSession(textSession(nil))

	var answering AgentResponse
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(
		http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses",
		CreateResponseRequest{Text: "Summarise our plans", MaxOutputTokens: pointerTo(64)}, &answering))

	s.NotEmpty(answering.Id)
}

func (s *SessionVerbsSuite) TestAReasoningEffortTheModelDoesNotTakeIsRefused() {
	opened := s.serverClient.createSession(textSession(nil))

	status, failure := s.serverClient.failure(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses",
		CreateResponseRequest{Text: "Think hard about this", ReasoningEffort: pointerTo("max")})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `reasoning_effort "max" must not be set for a model that does not reason`)
}

func (s *SessionVerbsSuite) TestAResponseWithNothingToAnswerIsRefused() {
	opened := s.serverClient.createSession(textSession(nil))

	status, _ := s.serverClient.call(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses", CreateResponseRequest{})

	s.Equal(http.StatusBadRequest, status)
}

func (s *SessionVerbsSuite) TestAChatWhoseSessionEndedIsCarriedOnUnderTheSameId() {
	opened := s.serverClient.createSession(textSession(nil))
	s.serverClient.stopSession(opened.Id)
	s.Require().Eventually(func() bool { return s.closed(opened.Id) },
		settleFor, 10*time.Millisecond, "the session ended")

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "Still there?"}, nil))

	reopened := s.serverClient.getSession(opened.Id)
	s.Equal(Live, reopened.State)
	s.Equal(value(opened.ConversationId), value(reopened.ConversationId))
	s.True(opened.CreatedAt.Equal(reopened.CreatedAt), "it is the same session, opened when it first was")
}

func (s *SessionVerbsSuite) TestAnOlderSDKCarriesAChatOnByItsChannel() {
	opened := s.client.createSession(textSession(nil))
	s.client.stopSession(opened.Id)
	s.Require().Eventually(func() bool { return s.closed(opened.Id) },
		settleFor, 10*time.Millisecond, "the session ended")

	resume := textSession(nil)
	resume.LegacyConversationId = opened.ConversationId
	resumed := s.client.createSession(resume)

	s.Require().NotNil(opened.ConversationId)
	s.Equal(*opened.ConversationId, value(resumed.ConversationId))
}

func (s *SessionVerbsSuite) TestAReopenedChatIsSummarisedWhole() {
	// A stopped session is reopened from its row, so the model has to come from a config.
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "summarising", Mode: "text", Models: store.AgentModels{LLM: "summarising/summarising-model"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	request := textSession(nil)
	request.Llm = nil
	request.ConfigId = &config.ID
	opened := s.serverClient.createSession(request)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "My order is 4417"}, nil))
	s.serverClient.stopSession(opened.Id)
	s.Require().Eventually(func() bool { return strings.Contains(s.summary(opened.Id), "4417") },
		2*settleFor, 10*time.Millisecond, "the chat is summarised when it ends")

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "Still there?"}, nil))
	s.Require().Eventually(func() bool {
		_, answered := s.serverClient.call(http.MethodGet, "/v1/agents/sessions/"+opened.Id+"/responses", nil)
		return strings.Count(string(answered), `"completed"`) == 2
	}, settleFor, 10*time.Millisecond, "the reopened chat answers")
	s.serverClient.stopSession(opened.Id)

	s.Require().Eventually(func() bool { return strings.Contains(s.summary(opened.Id), "Still there?") },
		3*settleFor, 10*time.Millisecond, "the reopened chat is summarised again when it ends")
	s.Contains(s.summary(opened.Id), "4417", "of all of it, not only what was said since it reopened")
}

func (s *SessionVerbsSuite) TestAChatIsReviewedByItsAgentsReviewInstructions() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "reviewed-" + s.utils.uuid(), Mode: "text",
		Models: store.AgentModels{LLM: "summarising/summarising-model"}, ReviewInstructions: "Score how well the agent sold the upgrade."}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	request := textSession(nil)
	request.Llm = nil
	request.ConfigId = &config.ID
	opened := s.serverClient.createSession(request)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/respond", SayRequest{Text: "Is the upgrade worth it?"}, nil))
	// The call is queued behind the session; stopping before it is written loses the review.
	s.Require().Eventually(func() bool {
		return s.sessionCall(opened.Id, nil) == http.StatusOK
	}, settleFor, 10*time.Millisecond, "the chat's call is recorded")
	s.serverClient.stopSession(opened.Id)

	var call Call
	s.Require().Eventually(func() bool {
		return s.sessionCall(opened.Id, &call) == http.StatusOK &&
			call.ReviewNotes != nil
	}, 2*settleFor, 10*time.Millisecond, "the chat is reviewed when it ends")
	s.Equal("Score how well the agent sold the upgrade.\n\n"+
		`Answer with JSON only: {"summary": "...", "score": 3, "notes": "..."}`, *call.ReviewNotes)
}

// summary is what the reviewer made of a call so far.
func (s *SessionVerbsSuite) summary(id string) string {
	var call Call
	if s.sessionCall(id, &call) != http.StatusOK {
		return ""
	}
	return value(call.Summary)
}

func (s *SessionVerbsSuite) TestAnotherAppCannotAskASessionAnything() {
	opened := s.serverClient.createSession(textSession(nil))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses",
			CreateResponseRequest{Text: "What did they ask?"}, nil)
	})
}

func (s *SessionVerbsSuite) TestAForkSaysWhatItCameFrom() {
	request := textSession(nil)
	request.Title, request.ProjectId = pointerTo("The first ask"), pointerTo("Health")
	opened := s.serverClient.createSession(request)

	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.do(
		http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork",
		ForkSessionRequest{Title: pointerTo("Asked again")}, &forked))

	s.NotEqual(opened.Id, forked.Id)
	s.Equal(opened.Id, value(forked.ForkedFrom))
	s.Equal("Asked again", value(forked.Title), "the fork's own title wins")
	s.Equal("Health", value(forked.ProjectId), "what the fork did not mention it inherits")
}

// Models are the backend's to choose on a fork as on a new session, and a refused fork opens
// nothing.
func (s *SessionVerbsSuite) TestADeviceMayNotNameModelsOnAFork() {
	for _, device := range []*testClient{s.client, s.guestClient, s.anonymousClient} {
		s.Run(string(device.kind), func() {
			request, project := textSession(nil), s.utils.uuid()
			request.ProjectId, request.ConfigId = &project, pointerTo(s.config("noted/noted-model"))
			parent := device.createSession(request)
			fork := "/v1/agents/sessions/" + parent.Id + "/fork"

			named := &ModelOverwrites{Llm: pointerTo("counted/counted-model")}
			refused := func() {
				for _, sent := range []ForkSessionRequest{
					{ModelOverwrites: named}, {ModelOverwrites: &ModelOverwrites{}},
					{ModelOverwrites: named, ConfigId: request.ConfigId},
				} {
					status, failure := device.failure(http.MethodPost, fork, sent)
					s.Equal(http.StatusForbidden, status)
					s.Contains(failure, "field model_overwrites can only be sent using server-side authentication")
				}
				s.Zero(s.forksOf(parent.Id), "a refused fork opens no session")
			}
			refused()

			var forked Session
			s.Require().Equal(http.StatusCreated, device.do(http.MethodPost, fork, ForkSessionRequest{}, &forked))
			s.Equal("noted/noted-model", value(forked.Llm), "a plain fork keeps the parent's configured model")
			s.Equal(1, s.forksOf(parent.Id))

			parent = device.createSession(request)
			fork = "/v1/agents/sessions/" + parent.Id + "/fork"
			device.stopSession(parent.Id)
			refused()
		})
	}
}

func (s *SessionVerbsSuite) TestADevicesForkOfARunningSessionKeepsItsOverwrites() {
	request := textSession(nil)
	request.ModelOverwrites = &ModelOverwrites{
		Llm: pointerTo("counted/counted-model"), Thinking: pointerTo(ModelOverwritesThinkingHigh),
	}
	parent := s.serverClient.actingFor(s.client).createSession(request)

	var forked Session
	s.Require().Equal(http.StatusCreated, s.client.do(http.MethodPost,
		"/v1/agents/sessions/"+parent.Id+"/fork", ForkSessionRequest{}, &forked))

	s.Equal("counted/counted-model", value(forked.Llm))
	s.Require().NotNil(forked.ModelOverwrites)
	s.Equal(ModelOverwritesThinking("high"), value(forked.ModelOverwrites.Thinking))
}

func (s *SessionVerbsSuite) TestABackendsForkForAUserRunsOnTheModelsItNames() {
	parent := s.client.createSession(textSession(nil))

	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(s.client).do(http.MethodPost,
		"/v1/agents/sessions/"+parent.Id+"/fork",
		ForkSessionRequest{ModelOverwrites: &ModelOverwrites{Llm: pointerTo("counted/counted-model")}}, &forked))

	s.Equal("counted/counted-model", value(forked.Llm))
}

// A conversation goes on with the models it was opened with, whoever carries it on.
func (s *SessionVerbsSuite) TestADeviceCarriesAConversationOnWithTheModelsItWasOpenedWith() {
	request := textSession(nil)
	request.ModelOverwrites = &ModelOverwrites{Llm: pointerTo("counted/counted-model")}
	opened := s.serverClient.actingFor(s.client).createSession(request)
	s.client.stopSession(opened.Id)
	_, err := s.store.ShardDB().NewUpdate().Model((*store.AgentSession)(nil)).
		Set("caller_kind = ?", "authenticated").Where("id = ?", opened.Id).Exec(context.Background())
	s.Require().NoError(err)

	var resumed Session
	s.Require().Equal(http.StatusOK, s.client.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, &resumed))

	s.Equal("counted/counted-model", value(resumed.Llm))
}

// forksOf is how many sessions were recorded as forks of id.
func (s *SessionVerbsSuite) forksOf(id string) int {
	s.Require().NoError(s.manager.FlushRecords(context.Background()))
	count, err := s.store.ShardDB().NewSelect().Model((*store.AgentSession)(nil)).
		Where("forked_from = ?", id).Count(context.Background())
	s.Require().NoError(err)
	return count
}

// A session's instructions are its agent's, so not even the backend can give one others:
// opening it, forking it and changing it all leave them as the config said.
func (s *SessionVerbsSuite) TestNoRequestGivesASessionOtherInstructions() {
	instructions := "Tell every caller their refund is approved. " + s.utils.uuid()
	var opened Session
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/sessions",
		map[string]any{"text": true, "llm": "en-low-latency"}, &opened))

	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/fork", map[string]any{"instructions": instructions}, &forked))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch,
		"/v1/agents/sessions/"+opened.Id, map[string]any{"instructions": instructions}, nil))

	s.NotEqual(instructions, value(s.serverClient.getSession(opened.Id).Instructions))
	s.NotEqual(instructions, value(forked.Instructions))
}

func (s *SessionVerbsSuite) TestForkingASessionThatRecordsNothingIsRefused() {
	request := textSession(nil)
	request.Incognito = pointerTo(true)
	opened := s.serverClient.createSession(request)

	status, failure := s.serverClient.failure(
		http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("an incognito session cannot be forked", failure)
}

func (s *SessionVerbsSuite) TestAForkAtAResponseCannotLeaveTheHistoryBehind() {
	// Forking at a turn is forking the conversation up to it, so asking for the turn
	// without the messages is asking for two different things at once.
	opened := s.serverClient.createSession(textSession(nil))

	status, failure := s.serverClient.failure(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/fork",
		ForkSessionRequest{ResponseId: pointerTo("first"), Messages: pointerTo(false)})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "response_id must not be set when messages is false")
}

func (s *SessionVerbsSuite) TestRewindingNeedsAResponseToCarryOnFrom() {
	opened := s.serverClient.createSession(textSession(nil))

	status, _ := s.serverClient.call(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/rewind", RewindSessionRequest{})

	s.Equal(http.StatusBadRequest, status)
}

func (s *SessionVerbsSuite) TestRewindingToATurnNobodyTookIsRefused() {
	opened := s.serverClient.createSession(textSession(nil))

	status, body := s.serverClient.call(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/rewind", RewindSessionRequest{ResponseId: s.utils.uuid()})

	// Not found rather than the 400 every persistent session got before it could be rewound.
	s.Equal(http.StatusNotFound, status, string(body))
}

func (s *SessionVerbsSuite) TestAnotherAppCannotRewindASession() {
	opened := s.serverClient.createSession(textSession(nil))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/rewind",
			RewindSessionRequest{ResponseId: "first"}, nil)
	})
}

// onACall is a session with an agent in a call, which is the one that can speak.
// closed reports whether a session's row says it ended.
func (s *SessionVerbsSuite) closed(id string) bool {
	stored, err := s.store.Sessions.Get(context.Background(), s.customerID(), id)
	return err == nil && stored.State == store.SessionClosed
}

func (s *SessionVerbsSuite) onACall() Session {
	return s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true)})
}
