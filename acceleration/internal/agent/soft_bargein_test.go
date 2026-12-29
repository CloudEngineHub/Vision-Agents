package agent

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type pausableTestEdge struct {
	*loopbackEdge
	paused  atomic.Bool
	resumes atomic.Int32
	drops   atomic.Int32
}

func (p *pausableTestEdge) PauseSpeech()  { p.paused.Store(true) }
func (p *pausableTestEdge) ResumeSpeech() { p.paused.Store(false); p.resumes.Add(1) }
func (p *pausableTestEdge) DropSpeech() {
	p.paused.Store(false)
	p.drops.Add(1)
	p.loopbackEdge.DropSpeech()
}

func (s *AgentSuite) startSoftBargeInReply(line1 string) *pausableTestEdge {
	var edge *pausableTestEdge
	s.edgeFactory = func(base *loopbackEdge) Edge {
		edge = &pausableTestEdge{loopbackEdge: base}
		return edge
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			_, _ = w.Write([]byte(floorInfo))
		case "/v1/agents":
			_, _ = w.Write([]byte(`{"agent":"a"}`))
		case "/v1/decide":
			body, _ := io.ReadAll(r.Body)
			speaking := bytes.Contains(body, []byte(`"speaking":true`))
			dec := endsAtOnce
			if speaking {
				dec = line1
			}
			_, _ = w.Write([]byte(dec + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	s.T().Cleanup(srv.Close)

	s.floor, s.floorMode = audiofloor.New(srv.URL, audiofloor.Opus, nil), audiofloor.Act
	s.join(true)

	edge.holdSpeech(true)
	said := s.sayQuietly("Here is the full weather forecast for Lisbon tomorrow.")
	s.synthesises(said.TurnID)
	s.replyWentOut()
	return edge
}

func (s *AgentSuite) TestSoftBargeInPausesOnOnsetAndResumesOnContinue() {
	const line1 = `{"answer":"continue","answer_probability":0.96,"options":[{"name":"stop","p":0.02},{"name":"shorten","p":0.02},{"name":"continue","p":0.96},{"name":"ignore","p":0}],"ruling":{"disposition":"ignore","floor":"continue"}}`
	edge := s.startSoftBargeInReply(line1)

	line := &callerLine{s: s, participant: stt.Participant{ID: "alice"}}
	line.say(240, false)
	line.say(40, true)
	s.eventually(func() bool { return edge.paused.Load() }, "playout did not mute on onset")

	// Continue resumes playout immediately.
	line.say(360, true)
	s.eventually(func() bool { return !edge.paused.Load() && edge.resumes.Load() > 0 }, "playout did not resume on continue")
	s.Zero(edge.drops.Load())
	s.Zero(countOf[Interrupted](s.reported()))
}

func (s *AgentSuite) TestSoftBargeInStaysMutedOnStopAndDropsCleanly() {
	const line1 = `{"answer":"stop","answer_probability":0.96,"options":[{"name":"stop","p":0.96},{"name":"shorten","p":0.02},{"name":"continue","p":0.02},{"name":"ignore","p":0}],"ruling":{"disposition":"respond","floor":"stop"}}`
	edge := s.startSoftBargeInReply(line1)

	alice := stt.Participant{ID: "alice"}
	line := &callerLine{s: s, participant: alice}
	line.say(240, false)
	line.say(400, true)
	s.eventually(func() bool { return edge.paused.Load() }, "playout did not mute on onset")
	s.never(func() bool { return !edge.paused.Load() }, "playout must stay muted while Stop awaits external STT words")

	s.transcriberWrites(alice, 1, stt.ModeReplacement, "Actually stop right there.")
	s.eventually(func() bool { return edge.drops.Load() > 0 && countOf[Interrupted](s.reported()) == 1 }, "confirmed Stop did not drop")
	s.False(edge.paused.Load())
	s.Zero(edge.resumes.Load())
}

func (s *AgentSuite) TestSoftBargeInShortenWatchdogAndClose() {
	s.onFakeClock(func() {
		var edge *pausableTestEdge
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &pausableTestEdge{loopbackEdge: base}
			return edge
		}
		s.actsOnChorusASR()
		s.join(true)

		caller := stt.Participant{ID: "alice"}
		s.model.reply = nil
		s.speak(caller)
		s.eventually(s.agent.actsOnChorusASR, "chorus-asr never heard caller")
		s.says(caller, "what's the weather in Lisbon")
		s.eventually(func() bool { return countOf[Responding](s.reported()) == 1 && len(s.model.requests()) == 1 }, "reply never started")
		turn := s.model.requests()[0].ID
		s.heardSomeOf(turn)
		s.replyWentOut()

		edge.holdSpeech(true)
		pauseAsker{s.agent}.PausePlayout(caller.ID)
		s.Require().True(edge.paused.Load())
		pauseAsker{s.agent}.Overheard(caller, audiofloor.Ruled{
			Check: audiofloor.Check{Ruling: harness.Decided{Disposition: harness.Respond, Floor: harness.Stop}}, Words: "uh huh", AudioMs: 400, WordsMs: 20,
		})
		s.False(edge.paused.Load())

		pauseAsker{s.agent}.PausePlayout(caller.ID)
		s.Require().True(edge.paused.Load())
		pauseAsker{s.agent}.Overheard(caller, audiofloor.Ruled{
			Check: audiofloor.Check{Ruling: harness.Decided{Disposition: harness.Respond, Floor: harness.Shorten}}, Words: "just Porto", AudioMs: 500, WordsMs: 20,
		})
		s.False(edge.paused.Load())
		time.Sleep(shortenTail + 10*time.Millisecond)
		s.eventually(func() bool { return s.agent.abandonedTurn(turn) }, "shortened reply must abandon after shortenTail")

		// Watchdog auto-resumes after maxPlayoutPause without advancing spokenMs; Close cancels timer cleanly.
		said := s.sayQuietly("A long forecast awaiting decision.")
		edge.holdSpeech(true)
		s.synthesises(said.TurnID)
		s.replyWentOut()
		s.agent.mu.Lock()
		u := s.agent.heard[said.TurnID]
		s.agent.mu.Unlock()
		s.Require().NotNil(u)
		u.publishedUs.Store(5_000_000)

		pauseAsker{s.agent}.PausePlayout(caller.ID)
		s.agent.mu.Lock()
		heardAtPause := s.agent.cutShortLocked(said.TurnID, time.Now()).heardMs
		s.agent.mu.Unlock()
		time.Sleep(maxPlayoutPause / 2)
		s.True(edge.paused.Load())
		s.agent.mu.Lock()
		s.InDelta(heardAtPause, s.agent.cutShortLocked(said.TurnID, time.Now()).heardMs, 1.0)
		s.agent.mu.Unlock()
		time.Sleep(maxPlayoutPause/2 + 20*time.Millisecond)
		s.eventually(func() bool { return !edge.paused.Load() }, "watchdog did not auto-resume")
		time.Sleep(200 * time.Millisecond)
		s.agent.mu.Lock()
		s.InDelta(heardAtPause+200.0, s.agent.cutShortLocked(said.TurnID, time.Now()).heardMs, 30.0)
		s.agent.mu.Unlock()

		pauseAsker{s.agent}.PausePlayout(caller.ID)
		s.Require().True(edge.paused.Load())
		s.Require().NoError(s.agent.Close())
		s.False(edge.paused.Load())
	})
}

func (s *AgentSuite) TestMultiSpeakerPlayoutHoldsPreventPrematureResume() {
	s.onFakeClock(func() {
		var edge *pausableTestEdge
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &pausableTestEdge{loopbackEdge: base}
			return edge
		}
		s.actsOnChorusASR()
		s.join(true)

		alice := stt.Participant{ID: "alice"}
		bob := stt.Participant{ID: "bob"}
		s.speak(alice)
		s.eventually(s.agent.actsOnChorusASR, "chorus-asr never heard caller")
		said := s.sayQuietly("Here is a long answer for both of you.")
		edge.holdSpeech(true)
		s.synthesises(said.TurnID)
		s.replyWentOut()

		// Both participants hold soft playout pause; Bob releasing or a silent participant with an
		// empty holder releasing must not unmute Alice.
		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.Require().True(edge.paused.Load())
		pauseAsker{s.agent}.PausePlayout(bob.ID)
		pauseAsker{s.agent}.ResumePlayout(bob.ID)
		s.True(edge.paused.Load(), "Bob releasing playout hold must not unmute while Alice still holds it")
		pauseAsker{s.agent}.ResumePlayout("")
		s.True(edge.paused.Load(), "empty-participant release (e.g. silent participant closing) must not clear Alice's hold")

		// Alice releasing (or leaving) resumes playout.
		pauseAsker{s.agent}.ResumePlayout(alice.ID)
		s.False(edge.paused.Load(), "playout must resume once the last participant releases its hold")

		// Departing participant releases its hold cleanly.
		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.Require().True(edge.paused.Load())
		s.agent.attend(Attendance{Participant: alice, Joined: false})
		s.False(edge.paused.Load(), "participant departure must release their playout hold")
	})
}

func (s *AgentSuite) TestShortenTailPauseCheckDoesNotHammerDecide() {
	s.onFakeClock(func() {
		const (
			shortenRuling  = `{"answer":"shorten","answer_probability":0.96,"options":[{"name":"stop","p":0.02},{"name":"shorten","p":0.96},{"name":"continue","p":0.02},{"name":"ignore","p":0}],"ruling":{"disposition":"respond","floor":"shorten"}}`
			continueRuling = `{"answer":"continue","answer_probability":0.96,"options":[{"name":"stop","p":0.02},{"name":"shorten","p":0.02},{"name":"continue","p":0.96},{"name":"ignore","p":0}],"ruling":{"disposition":"ignore","floor":"continue"}}`
		)
		var edge *pausableTestEdge
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &pausableTestEdge{loopbackEdge: base}
			return edge
		}
		var speakingChecks atomic.Int32
		var freeChecks atomic.Int32
		s.floor = audiofloor.New("http://chorus.test", audiofloor.PCM, &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var body string
				switch r.URL.Path {
				case "/v1/info":
					body = floorInfo
				case "/v1/agents":
					body = `{"agent":"a"}`
				case "/v1/decide":
					raw, _ := io.ReadAll(r.Body)
					if bytes.Contains(raw, []byte(`"speaking":true`)) {
						if speakingChecks.Add(1) == 1 {
							body = shortenRuling
						} else {
							body = continueRuling
						}
					} else {
						freeChecks.Add(1)
						body = endsAtOnce
					}
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		})
		s.floorMode = audiofloor.Act
		s.join(true)

		alice := stt.Participant{ID: "alice"}
		s.model.reply = nil
		line := &callerLine{s: s, participant: alice}
		line.sayPaced(240, false, time.Millisecond)
		s.eventually(s.agent.actsOnChorusASR, "chorus-asr never heard caller")
		s.transcriberWrites(alice, 1, stt.ModeFinal, "what is the weather in Lisbon")
		line.sayPaced(200, true, time.Millisecond)
		line.sayPaced(400, false, time.Millisecond)
		s.eventually(func() bool { return countOf[Responding](s.reported()) == 1 && len(s.model.requests()) == 1 }, "reply never started")
		turn := s.model.requests()[0].ID
		edge.holdSpeech(true)
		s.heardSomeOf(turn)
		s.replyWentOut()
		freeBefore := freeChecks.Load()

		// Barge in over the active reply so checkOver triggers Agent.shorten (250 ms shortenTail).
		line.sayPaced(400, true, time.Millisecond)
		s.transcriberWrites(alice, 2, stt.ModeReplacement, "just Porto")
		s.eventually(func() bool { return pauseAsker{s.agent}.GivenWay() }, "shorten never set gaveWay")

		// Pause inside shortenTail (250 ms): 440 ms of audio silence at 1 ms fake-clock pace
		// advances only 22 ms of fake time, well inside shortenTail. Only one speaking:true pause
		// check should fire (not one per 20 ms frame).
		line.sayPaced(440, false, time.Millisecond)
		s.eventually(func() bool { return speakingChecks.Load() >= 2 }, "pause check during shortenTail never ran")
		// Feed more silence frames across the rest of shortenTail before it expires to confirm
		// standsOver does not hammer /v1/decide later in the tail either.
		line.sayPaced(200, false, time.Millisecond)
		time.Sleep(shortenTail + 10*time.Millisecond)
		s.eventually(func() bool { return s.agent.abandonedTurn(turn) }, "shortened reply never abandoned after shortenTail")
		s.Equal(int32(2), speakingChecks.Load(), "standsOver hammered /v1/decide during shortenTail")
		line.sayPaced(200, false, time.Millisecond)
		s.eventually(func() bool { return freeChecks.Load() > freeBefore }, "standsOver did not recheck once shortenTail ended")
	})
}

func (s *AgentSuite) TestSoftBargeInDoesNotRePauseAfterConfirmedEchoOnSameTurn() {
	s.onFakeClock(func() {
		var edge *pausableTestEdge
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &pausableTestEdge{loopbackEdge: base}
			return edge
		}
		s.actsOnChorusASR()
		s.join(true)

		alice := stt.Participant{ID: "alice"}
		bob := stt.Participant{ID: "bob"}
		s.speak(alice)
		s.eventually(s.agent.actsOnChorusASR, "chorus-asr never heard caller")
		said := s.sayQuietly("Here is the full weather forecast for Lisbon tomorrow.")
		edge.holdSpeech(true)
		s.synthesises(said.TurnID)
		s.replyWentOut()
		now := time.Now()
		s.agent.mu.Lock()
		s.agent.voiceOut.from = now.Add(-5 * time.Second)
		s.agent.voiceOut.to = now.Add(5 * time.Second)
		s.agent.saying = "Here is the full weather forecast for Lisbon tomorrow."
		s.agent.mu.Unlock()

		// First onset pauses playout; confirmed echo resumes and suppresses repeat pauses on this turn.
		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.Require().True(edge.paused.Load())
		acted := pauseAsker{s.agent}.Overheard(alice, audiofloor.Ruled{
			Check: audiofloor.Check{Ruling: harness.Decided{Disposition: harness.Respond, Floor: harness.Stop}},
			Words: "full weather forecast", AudioMs: 600, WordsMs: 20,
		})
		s.False(acted)
		s.False(edge.paused.Load())

		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.False(edge.paused.Load(), "confirmed echo must suppress repeat soft pauses for the same participant and turn")

		// Another participant on the same turn is not suppressed.
		pauseAsker{s.agent}.PausePlayout(bob.ID)
		s.True(edge.paused.Load())
		pauseAsker{s.agent}.ResumePlayout(bob.ID)
		s.False(edge.paused.Load())

		// Non-echo barge-in words from Alice still clear suppression and interrupt immediately.
		acted = pauseAsker{s.agent}.Overheard(alice, audiofloor.Ruled{
			Check: audiofloor.Check{Ruling: harness.Decided{Disposition: harness.Respond, Floor: harness.Stop}},
			Words: "Actually stop right now.", AudioMs: 600, WordsMs: 20,
		})
		s.True(acted)
		s.eventually(func() bool { return edge.drops.Load() > 0 }, "real barge-in after echo suppression did not drop")
		s.agent.mu.Lock()
		_, suppressed := s.agent.playoutEchoSuppressed[alice.ID]
		s.agent.mu.Unlock()
		s.False(suppressed)
	})
}

func (s *AgentSuite) TestSoftBargeInAllowsPauseAgainOnNextTurnAfterConfirmedEcho() {
	s.onFakeClock(func() {
		var edge *pausableTestEdge
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &pausableTestEdge{loopbackEdge: base}
			return edge
		}
		s.actsOnChorusASR()
		s.join(true)

		alice := stt.Participant{ID: "alice"}
		s.speak(alice)
		s.eventually(s.agent.actsOnChorusASR, "chorus-asr never heard caller")
		said1 := s.sayQuietly("Here is the full weather forecast for Lisbon tomorrow.")
		edge.holdSpeech(true)
		s.synthesises(said1.TurnID)
		s.replyWentOut()
		now := time.Now()
		s.agent.mu.Lock()
		s.agent.voiceOut.from = now.Add(-5 * time.Second)
		s.agent.voiceOut.to = now.Add(5 * time.Second)
		s.agent.saying = "Here is the full weather forecast for Lisbon tomorrow."
		s.agent.mu.Unlock()

		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.Require().True(edge.paused.Load())
		acted := pauseAsker{s.agent}.Overheard(alice, audiofloor.Ruled{
			Check: audiofloor.Check{Ruling: harness.Decided{Disposition: harness.Respond, Floor: harness.Stop}},
			Words: "full weather forecast", AudioMs: 600, WordsMs: 20,
		})
		s.False(acted)
		s.False(edge.paused.Load())

		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.False(edge.paused.Load(), "confirmed echo must suppress repeat soft pauses on turn 1")

		// Start turn 2 while turn 1's suppression entry stays in playoutEchoSuppressed.
		s.Require().NoError(s.agent.Say(s.ctx, "Second turn forecast for Porto."))
		s.eventually(func() bool { return countOf[Said](s.reported()) == 2 }, "turn 2 was never said")
		var said2 Said
		for _, event := range s.reported() {
			if said, ok := event.(Said); ok {
				said2 = said
			}
		}
		s.Require().NotEqual(said1.TurnID, said2.TurnID)
		edge.holdSpeech(true)
		s.synthesises(said2.TurnID)
		s.replyWentOut()
		pauseAsker{s.agent}.PausePlayout(alice.ID)
		s.True(edge.paused.Load(), "echo suppression on turn 1 must not block soft pause on turn 2")
		pauseAsker{s.agent}.ResumePlayout(alice.ID)
	})
}
