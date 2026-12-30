//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// SessionUpdateSuite covers what an end user's device may change about a session.
type SessionUpdateSuite struct {
	RouterSuite
}

func TestSessionUpdateSuite(t *testing.T) {
	runSuite(t, new(SessionUpdateSuite))
}

func (s *SessionUpdateSuite) SetupTest() {
	s.useFixture("standard")
}

func (s *SessionUpdateSuite) TestAUserRenamesTheirOwnSession() {
	opened := s.client.createSession(textSession(nil))

	updated := s.client.updateSession(opened.Id, UpdateSessionRequest{
		Title:       pointerTo("Pricing"),
		Description: pointerTo("Asked twice"),
		Custom:      &map[string]any{"pinned": true},
	})

	s.Equal("Pricing", value(updated.Title))
	read := s.client.getSession(opened.Id)
	s.Equal("Asked twice", value(read.Description))
	s.Equal(map[string]any{"pinned": true}, value(read.Custom))
}

func (s *SessionUpdateSuite) TestAUserRenamesASessionThatEnded() {
	opened := s.client.createSession(textSession(nil))
	s.client.stopSession(opened.Id)

	s.Equal("Kept", value(s.client.updateSession(opened.Id, UpdateSessionRequest{Title: pointerTo("Kept")}).Title))
}

// stallTheRecordWriter holds another session's row FOR UPDATE so the writer stalls on that
// session's rename, ahead of every row queued after it, until the returned release runs
// (or lock_timeout, 3s in internal/store/store.go, gives the writer its own way out: the rename
// is dropped, not retried).
func (s *RouterSuite) stallTheRecordWriter() (release func()) {
	ctx := context.Background()
	earlier := s.client.createSession(textSession(nil))
	s.client.querySessions(SessionQuery{}) // lists only once the writer has written earlier's row
	tx, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.ExecContext(ctx, "SELECT 1 FROM agent_sessions WHERE id = ? FOR UPDATE", earlier.Id)
	s.Require().NoError(err)
	s.client.updateSession(earlier.Id, UpdateSessionRequest{Title: pointerTo("Stalls the writer")})
	s.awaitLockWait(`UPDATE "agent_sessions"`, earlier.Id)
	return func() { s.Require().NoError(tx.Commit()) }
}

// backgroundAnswer is what a request run by askInBackground was answered with.
type backgroundAnswer struct {
	status int
	body   Session
}

// askInBackground sends the request off the test goroutine; a test waits on the channel with a
// timeout, since a request that fails its Require there never sends.
func (s *RouterSuite) askInBackground(method, path string, body any) <-chan backgroundAnswer {
	answered := make(chan backgroundAnswer, 1)
	go func() {
		var got Session
		status := s.client.do(method, path, body, &got)
		answered <- backgroundAnswer{status, got}
	}()
	return answered
}

// The row is written behind the conversation, so a session stopped while the writer is behind
// has left the live set before its row exists. The writer is stalled ahead of the stopped
// session's row, and a live session still answers at once.
func (s *SessionUpdateSuite) TestAUserRenamesASessionThatEndedBeforeItsRowWasWritten() {
	release := s.stallTheRecordWriter()
	live := s.client.createSession(textSession(nil))
	opened := s.client.createSession(textSession(nil))

	began := time.Now()
	s.Equal("Live", value(s.client.updateSession(live.Id, UpdateSessionRequest{Title: pointerTo("Live")}).Title))
	// Well under lock_timeout, so only a live rename waiting for the writer takes this long.
	s.Less(time.Since(began), time.Second, "a live session's rename waited for the writer")

	s.client.stopSession(opened.Id)
	answered := s.askInBackground(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Title: pointerTo("Kept")})
	// Well under lock_timeout, the writer's own way out of the lock, so only the rename
	// waiting for the writer keeps it unanswered this long.
	s.Never(func() bool { return len(answered) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"the rename answered before the writer had written the session's row")
	release()

	select {
	case got := <-answered:
		s.Equal(http.StatusOK, got.status)
		s.Equal("Kept", value(got.body.Title))
	case <-time.After(10 * time.Second):
		s.FailNow("the rename never answered")
	}
}

// A session that ended with its row already written is read at once: only a read that missed
// waits for the writer.
func (s *SessionUpdateSuite) TestAUserRenamesASessionThatEndedWhileTheWriterIsBehind() {
	opened := s.client.createSession(textSession(nil))
	s.client.querySessions(SessionQuery{}) // lists only once the writer has written opened's row
	release := s.stallTheRecordWriter()
	defer release()
	s.client.stopSession(opened.Id)

	began := time.Now()
	s.Equal("Kept", value(s.client.updateSession(opened.Id, UpdateSessionRequest{Title: pointerTo("Kept")}).Title))
	s.Less(time.Since(began), time.Second, "the rename waited for the writer although the row was there")
}

func (s *SessionUpdateSuite) TestADeviceCannotMoveASessionOntoAnotherModel() {
	opened := s.client.createSession(textSession(nil))

	s.Equal(http.StatusForbidden, s.client.do(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Title: pointerTo("Renamed"), Llm: pointerTo("vision/vision-model")}, nil))
	s.Nil(s.client.getSession(opened.Id).Title, "a refused update changes nothing")
}

// A device renaming its session is not given its brief, and the backend still is.
func (s *SessionUpdateSuite) TestOnlyTheBackendReadsTheBriefBackFromARename() {
	owner := s.data.createUser()
	request, brief := s.data.briefed(textSession(nil))
	opened := s.serverClient.actingFor(owner).createSession(request)
	renamed := UpdateSessionRequest{Title: pointerTo("Practice")}

	s.Nil(owner.updateSession(opened.Id, renamed).Instructions)
	s.Equal(brief, value(s.serverClient.actingFor(owner).updateSession(opened.Id, renamed).Instructions))
}

func (s *SessionUpdateSuite) TestOnlyTheBackendReadsTheBriefBackFromRenamingAnEndedSession() {
	owner := s.data.createUser()
	backend := s.serverClient.actingFor(owner)
	request, brief := s.data.briefed(textSession(nil))
	opened := backend.createSession(request)
	s.Require().Eventually(func() bool {
		return s.sessionCall(opened.Id, nil) == http.StatusOK
	}, settleFor, 20*time.Millisecond, "the session's call row is never written")
	backend.stopSession(opened.Id)

	s.Require().Eventually(func() bool {
		return s.serverClient.getSession(opened.Id).State == Ended
	}, settleFor, 20*time.Millisecond, "the ended session is never read back as ended")
	renamed := UpdateSessionRequest{Title: pointerTo("Practice")}
	s.Nil(owner.updateSession(opened.Id, renamed).Instructions)
	s.Equal(brief, value(backend.updateSession(opened.Id, renamed).Instructions))
}

func (s *SessionUpdateSuite) TestAnotherUserCannotRenameASession() {
	opened := s.client.createSession(textSession(nil))

	s.Equal(http.StatusNotFound, s.data.createUser().do(http.MethodPatch,
		"/v1/agents/sessions/"+opened.Id, UpdateSessionRequest{Title: pointerTo("Mine now")}, nil))
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechOntoATranscriberThatDoesNotExistIsRefused() {
	// The move is refused, because the cascade it starts could not hear the caller.
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), Sts: pointerTo("sts-fast")})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Sts: pointerTo(""), Llm: pointerTo("stub/stub-model"), Tts: pointerTo("stub/stub-model"),
			Stt: pointerTo(madeUpSTT)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", sttDoesNotExist), refused)
	s.Equal(SessionModeNative, value(s.serverClient.getSession(opened.Id).Mode), "the session stays on its speech-to-speech model")
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechOntoItsConfigsSTTThatDoesNotExistIsToldToSendOne() {
	config := s.storedVoiceConfig("support", madeUpSTT)
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), ConfigId: &config.ID,
		Sts: pointerTo("sts-fast")})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Sts: pointerTo(""), Llm: pointerTo("stub/stub-model"), Tts: pointerTo("stub/stub-model")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", `the stt model "`+madeUpSTT+
		`" of the session does not exist: send stt`), refused)
	s.Equal(SessionModeNative, value(s.serverClient.getSession(opened.Id).Mode), "the session stays on its speech-to-speech model")
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechOntoAVoiceThatDoesNotExistIsRefused() {
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), Sts: pointerTo("sts-fast")})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Sts: pointerTo(""), Llm: pointerTo("stub/stub-model"), Stt: pointerTo("stub/stub-model"),
			Tts: pointerTo(madeUpTTS)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", ttsDoesNotExist), refused)
	s.Equal(SessionModeNative, value(s.serverClient.getSession(opened.Id).Mode), "the session stays on its speech-to-speech model")
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechOntoItsConfigsTTSThatDoesNotExistIsToldToSendOne() {
	config := s.storedSpeakingConfig("support", madeUpTTS)
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), ConfigId: &config.ID,
		Sts: pointerTo("sts-fast")})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Sts: pointerTo(""), Llm: pointerTo("stub/stub-model"), Stt: pointerTo("stub/stub-model")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", `the tts model "`+madeUpTTS+
		`" of the session does not exist: send tts`), refused)
	s.Equal(SessionModeNative, value(s.serverClient.getSession(opened.Id).Mode), "the session stays on its speech-to-speech model")
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechOntoItsOwnTTSThatDoesNotExistIsToldToSendOne() {
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), Sts: pointerTo("sts-fast"),
		Tts: pointerTo(madeUpTTS)})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Sts: pointerTo(""), Llm: pointerTo("stub/stub-model"), Stt: pointerTo("stub/stub-model")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("tts", `the tts model "`+madeUpTTS+
		`" of the session does not exist: send tts`), refused)
	s.Equal(SessionModeNative, value(s.serverClient.getSession(opened.Id).Mode), "the session stays on its speech-to-speech model")
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechOntoItsOwnSTTThatDoesNotExistIsToldToSendOne() {
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), Sts: pointerTo("sts-fast"),
		Stt: pointerTo(madeUpSTT)})

	status, refused := s.serverClient.failureDetail(http.MethodPatch, "/v1/agents/sessions/"+opened.Id,
		UpdateSessionRequest{Sts: pointerTo(""), Llm: pointerTo("stub/stub-model"), Tts: pointerTo("stub/stub-model")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(unknownModel("stt", `the stt model "`+madeUpSTT+
		`" of the session does not exist: send stt`), refused)
	s.Equal(SessionModeNative, value(s.serverClient.getSession(opened.Id).Mode), "the session stays on its speech-to-speech model")
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechWithAnEmptySTTFillsTheDefaultAndHearsTheCaller() {
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), Sts: pointerTo("sts-fast")})

	updated := s.serverClient.updateSession(opened.Id, UpdateSessionRequest{
		Sts: pointerTo(""),
		Stt: pointerTo(""),
	})

	s.Equal(SessionModeCascade, value(updated.Mode))
	s.Nil(updated.Sts)
	s.NotEmpty(value(updated.Llm))
	s.NotEmpty(value(updated.Tts))
	s.callerSays("hello")
	s.Equal("stub/stub-model", value(s.serverClient.getSession(opened.Id).Stt))
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechWithoutSendingSTTFillsTheDefaultAndHearsTheCaller() {
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), Sts: pointerTo("sts-fast")})

	updated := s.serverClient.updateSession(opened.Id, UpdateSessionRequest{
		Sts: pointerTo(""),
	})

	s.Equal(SessionModeCascade, value(updated.Mode))
	s.Nil(updated.Sts)
	s.NotEmpty(value(updated.Llm))
	s.NotEmpty(value(updated.Tts))
	s.callerSays("hello")
	s.Equal("stub/stub-model", value(s.serverClient.getSession(opened.Id).Stt))
}

func (s *STTTargetSuite) TestMovingACallOffSpeechToSpeechWithAnEmptySTTClearsABrokenConfigsSTT() {
	config := s.storedVoiceConfig("support", madeUpSTT)
	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true), ConfigId: &config.ID,
		Sts: pointerTo("sts-fast")})

	updated := s.serverClient.updateSession(opened.Id, UpdateSessionRequest{
		Sts: pointerTo(""),
		Stt: pointerTo(""),
		Llm: pointerTo("stub/stub-model"),
		Tts: pointerTo("stub/stub-model"),
	})

	s.Equal(SessionModeCascade, value(updated.Mode))
	s.callerSays("hello")
	s.Equal("stub/stub-model", value(s.serverClient.getSession(opened.Id).Stt))
}
