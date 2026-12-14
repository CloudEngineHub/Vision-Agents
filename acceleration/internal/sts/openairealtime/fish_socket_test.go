package openairealtime

import (
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// reese is the id of a voice in Fish's Voice Library.
const reese = "2321552f1b0d4120b89e59a108bfa9d7"

func (s *RealtimeSocketSuite) TestFishIsConfiguredAsOpenAIIsWithItsOwnTranscriberAndRate() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, _ := s.connect(fake, Options{
		Vendor: Fish, Voice: reese, InputTranscript: true, TranscriptionModel: "gpt-4o-mini-transcribe",
	})
	defer func() { _ = provider.Close() }()

	s.Contains(<-fake.url, "model=realtime-1-mini")
	s.Equal("Bearer test-key", (<-fake.header).Get("Authorization"))

	opened := <-fake.setups
	s.Require().NotNil(opened.Session)
	s.Equal("realtime", opened.Session.Type)
	s.Require().NotNil(opened.Session.Audio)
	s.Equal(sts.InputSampleRate, opened.Session.Audio.Input.Format.Rate, "the caller's audio is fed as it arrives")
	s.Equal(24_000, opened.Session.Audio.Output.Format.Rate)
	s.Equal(reese, opened.Session.Audio.Output.Voice)
	s.Equal("transcribe-2-pro", opened.Session.Audio.Input.Transcription.Model, "Fish has the one transcriber")
	s.Nil(opened.Session.Audio.Input.TurnDetection, "nothing was asked for, so Fish's own detector stands")
}

func (s *RealtimeSocketSuite) TestFishIsAskedForItsSemanticDetectorWhenBargeInIsTurnedOff() {
	fake := newFakeRealtime(false)
	defer fake.close()
	stay := false
	provider, _ := s.connect(fake, Options{Vendor: Fish, InterruptResponse: &stay})
	defer func() { _ = provider.Close() }()

	turns := (<-fake.setups).Session.Audio.Input.TurnDetection
	s.Require().NotNil(turns)
	s.Equal("semantic_vad", turns.Type, "a silence timer is not something Fish has to hang it off")
	s.Require().NotNil(turns.InterruptResponse)
	s.False(*turns.InterruptResponse)
}

func (s *RealtimeSocketSuite) TestFishRefusesASilenceTimerItWouldIgnore() {
	_, err := New(Options{Vendor: Fish, APIKey: "test-key", TurnDetection: options.TurnServerVAD})
	s.ErrorContains(err, "no silence timer")

	threshold := 0.5
	_, err = New(Options{Vendor: Fish, APIKey: "test-key", Threshold: &threshold})
	s.ErrorContains(err, "no silence timer")

	_, err = New(Options{Vendor: Fish, APIKey: "test-key", TurnDetection: options.TurnSemantic})
	s.NoError(err)
}

func (s *RealtimeSocketSuite) TestFishCarriesOnAfterAToolResultWithoutBeingAsked() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Vendor: Fish})
	defer func() { _ = provider.Close() }()

	s.Require().NoError(provider.Answer("call_1", `{"forecast":"sunny"}`, nil))

	result := s.nextFrame(conn)
	s.Equal(eventItemCreate, result.Type)
	s.Equal("function_call_output", result.Item.Type)
	s.Equal("call_1", result.Item.CallID)
	s.nothingAsked(provider, conn)
}

func (s *RealtimeSocketSuite) TestFishIsAskedForAReplyOnlyOnceTheOpenOneEnds() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Vendor: Fish})
	defer func() { _ = provider.Close() }()

	s.serve(conn, serverEvent{Type: eventResponseCreated, Response: &response{ID: "r1"}})
	s.settled(provider, conn)

	s.Require().NoError(provider.SendText("Yes, go ahead.", sts.Participant{ID: "alice"}))
	typed := s.nextFrame(conn)
	s.Equal(eventItemCreate, typed.Type)
	s.nothingAsked(provider, conn)

	s.serve(conn, serverEvent{Type: eventResponseDone, Response: &response{ID: "r1", Status: "completed"}})
	asked := s.nextFrame(conn)
	s.Equal(eventResponseCreate, asked.Type, "Fish drops a request made during a reply, so it waits for the reply's end")

	s.Require().NoError(provider.SendText("And a window seat.", sts.Participant{ID: "alice"}))
	s.Equal(eventItemCreate, s.nextFrame(conn).Type)
	s.Equal(eventResponseCreate, s.nextFrame(conn).Type, "with no reply open the request goes at once")
}

func (s *RealtimeSocketSuite) TestFishIsCancelledOnInterruptAndNotTruncated() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Vendor: Fish})
	defer func() { _ = provider.Close() }()

	s.serve(conn, serverEvent{Type: eventOutputItemAdded, Item: &serverItem{ID: "item_9", Type: "message"}})
	s.replyOpen(provider, conn)

	s.Require().NoError(provider.Interrupt(40))
	s.Equal(eventResponseCancel, s.nextFrame(conn).Type)
	s.nothingAsked(provider, conn)
}

// openFor makes the session one the server opened that long ago.
func (s *RealtimeSocketSuite) openFor(provider *STS, open time.Duration) {
	provider.mu.Lock()
	provider.openedAt = time.Now().Add(-open)
	provider.mu.Unlock()
}

// secondsUntilTheEnd reads the provider's events until they end, and returns the session
// seconds reported on the way.
func (s *RealtimeSocketSuite) secondsUntilTheEnd(provider *STS) []sts.SessionUsage {
	var reports []sts.SessionUsage
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event, open := <-provider.Events():
			if !open {
				return reports
			}
			if usage, ok := event.(sts.SessionUsage); ok {
				reports = append(reports, usage)
			}
		case <-deadline:
			s.FailNow("the events never ended")
			return nil
		}
	}
}

func (s *RealtimeSocketSuite) TestFishIsBilledTheSecondsItsSessionWasOpenRoundedUpAtTheClose() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Vendor: Fish})
	s.openFor(provider, 90*time.Second+100*time.Millisecond)

	s.serve(conn, serverEvent{Type: eventResponseCreated, Response: &response{ID: "r1"}})
	s.serve(conn, serverEvent{Type: eventResponseDone, Response: &response{ID: "r1", Status: "completed"}})
	events := s.until(provider, func(event sts.Event) bool {
		_, ok := event.(sts.SessionUsage)
		return ok
	})
	s.Equal(sts.SessionUsage{Seconds: 90}, events[len(events)-1], "a reply reports the whole seconds so far")

	s.Require().NoError(provider.Close())
	s.Equal([]sts.SessionUsage{{Seconds: 91, Final: true}}, s.secondsUntilTheEnd(provider),
		"Fish bills the last second begun")
}

func (s *RealtimeSocketSuite) TestFishSessionClosedAsSoonAsItOpensIsBilledItsFirstSecond() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, _ := s.connect(fake, Options{Vendor: Fish})

	s.Require().NoError(provider.Close())
	s.Equal([]sts.SessionUsage{{Seconds: 1, Final: true}}, s.secondsUntilTheEnd(provider),
		"the seconds count from the server opening the session")
}

func (s *RealtimeSocketSuite) TestFishSessionTheServerEndsIsBilledOnceToWhereItEnded() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Vendor: Fish})
	s.openFor(provider, 30*time.Second+100*time.Millisecond)

	s.Require().NoError(conn.WriteMessage(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")))
	events := s.until(provider, func(event sts.Event) bool {
		_, ok := event.(sts.Disconnected)
		return ok
	})
	s.Contains(events, sts.SessionUsage{Seconds: 31, Final: true})

	s.Require().NoError(provider.Close())
	s.Empty(s.secondsUntilTheEnd(provider), "the seconds after the socket closed are not Fish's to bill")
}

func (s *RealtimeSocketSuite) TestAVendorBilledByItsRepliesReportsNoSessionSeconds() {
	fake := newFakeRealtime(false)
	defer fake.close()
	provider, conn := s.connect(fake, Options{Vendor: OpenAI})

	s.serve(conn, serverEvent{Type: eventResponseCreated, Response: &response{ID: "r1"}})
	s.serve(conn, serverEvent{Type: eventResponseDone, Response: &response{ID: "r1", Status: "completed"}})
	s.settled(provider, conn)

	s.Require().NoError(provider.Close())
	s.Empty(s.secondsUntilTheEnd(provider))
}
