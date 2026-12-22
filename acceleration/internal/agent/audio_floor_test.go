package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// someAudio is a moment of a participant's audio.
var someAudio = harness.Audio{Type: "audio/ogg", Data: []byte("OggS"), Duration: 20 * time.Millisecond}

// floorInfo is a chorus-asr server's policy: two presets naming two measured points, the
// faster of which fails the dictation guard.
const floorInfo = `{"template":"t","end_of_turn":{"first_check_ms":200,"first_pause_logit":0.5,"interval_ms":300,"cap_ms":2500,` +
	`"default":"safe","presets":{"safe":1100,"fast":500},"frontier":[` +
	`{"max_wait_ms":500,"bars":[{"from_ms":0,"bar":0.8},{"from_ms":500,"bar":0.3}],"checks_in_a_row":1,` +
	`"measured":{"cut_ins":0.1451,"answer_ms_median":500,"answer_ms_p90":800,"dictation_pauses_cut":0.16,"slow_counts_cut":9,"slow_counts":9,"dictation_guard":false}},` +
	`{"max_wait_ms":1100,"bars":[{"from_ms":0,"bar":0.995},{"from_ms":1100,"bar":0.2}],"checks_in_a_row":1,` +
	`"measured":{"cut_ins":0.0454,"answer_ms_median":1100,"answer_ms_p90":1100,"dictation_pauses_cut":0.1257,"slow_counts_cut":0,"slow_counts":9,"dictation_guard":true}}]}}`

// floorServer answers every turn with the ruling given, after the policy it needs.
func floorServer(t *testing.T, decision string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			_, _ = w.Write([]byte(floorInfo))
		case "/v1/agents":
			_, _ = w.Write([]byte(`{"agent":"a"}`))
		default:
			_, _ = w.Write([]byte(decision))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Off, or with no server, it asks nothing and keeps nothing, and every call on it is safe.
func TestAudioFloorIsOffUnlessAModeAsksIt(t *testing.T) {
	client := audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil)
	require.Nil(t, newAudioFloor(nil, audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger()))
	v := newAudioFloor(client, "", audiofloor.EndOfTurn{}, quietLogger())
	require.Nil(t, v)
	v.heard(InboundAudio{Audio: audio.PcmData{Samples: []int16{1}, SampleRate: 16000, Channels: 1}}, 0)
	turn := harness.FlowTurn{ID: "t"}
	v.listen(&turn, "p", turn.Text, 0, false, nil)
	require.Empty(t, turn.Audio.Data)
	require.Nil(t, v.acting())
}

// Acting, the model is the flow controller's Hearer.
func TestActingIsTheFlowControllersHearer(t *testing.T) {
	client := audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil)
	require.NotNil(t, newAudioFloor(client, audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger()).acting())
}

// Acting, the flow controller waits for the model over the agent as long as the deployment
// says, and at a pause for its own share of its deadline.
func TestActingTheModelHasTheDeploymentsWaitOverTheAgent(t *testing.T) {
	client := audiofloor.Open(config.Agent{AudioFloorURL: "http://127.0.0.1:1", AudioFloorOverlapTimeout: 400 * time.Millisecond})
	hearer := newAudioFloor(client, audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger()).acting()
	require.Equal(t, 400*time.Millisecond, hearer.HearDeadline(harness.FlowTurn{Speaking: true, Unfinished: true}))
	require.Equal(t, harness.HearDeadline(harness.FlowTurn{}), hearer.HearDeadline(harness.FlowTurn{}))
}

// The router's own tools don't reach the model's prompt: listing them flips its answers.
func TestOnlyACustomersToolsReachTheModel(t *testing.T) {
	got := customerTools([]harness.Tool{
		{Name: "book_crossing"}, {Name: toolEndCall}, {Name: toolTransfer}, {Name: toolPress}, {Name: toolLookup},
		{Name: toolSearch}, {Name: confirmTool}, {Name: VideoFramesTool}, {Name: "cancel_crossing"},
	})
	names := []string{}
	for _, tool := range got {
		names = append(names, tool.Name)
	}
	require.Equal(t, []string{"book_crossing", "cancel_crossing"}, names)
}

// A turn carries the participant's last 16 s, their own and nobody else's, encoded as they
// arrived.
func TestATurnHearsItsParticipant(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:1", audiofloor.PCM, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	frame := func(sample int16) InboundAudio {
		samples := make([]int16, 320)
		samples[0] = sample
		return InboundAudio{Participant: stt.Participant{ID: "p"}, Audio: audio.PcmData{Samples: samples, SampleRate: 16000, Channels: 1}}
	}
	v.heard(frame(1), 0)
	v.heard(frame(2), 0)
	other := frame(3)
	other.Participant.ID = "q"
	v.heard(other, 0)
	turn := harness.FlowTurn{ID: "t", Participant: "Alex"}
	v.listen(&turn, "p", turn.Text, 0, false, []harness.Tool{{Name: "book_crossing"}, {Name: toolEndCall}})
	require.Equal(t, 40*time.Millisecond, turn.Audio.Duration)
	require.Equal(t, append(frame(1).Audio.Bytes(), frame(2).Audio.Bytes()...), turn.Audio.Data)
	require.Len(t, turn.Tools, 1)
	require.Equal(t, "p", turn.ParticipantID, "counted by ID, however the prompt calls them")
	require.Equal(t, "Alex", turn.Participant)
}

// A participant who has left is let go of: their audio and its encoder, their floor, and any
// ruling on their words still waiting. What is kept for another participant stays. One who
// comes back is heard afresh.
func TestADepartedParticipantIsLetGoOf(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	frame := frameOf("p")
	v.heard(frame, 0)
	v.heard(frame, 0)
	v.heard(frameOf("q"), 0)
	v.mu.Lock()
	v.floors["p"], v.floors["q"] = &audiofloor.Transcriber{}, &audiofloor.Transcriber{}
	v.mu.Unlock()
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ended: true}, Words: "Bye."})
	v.keep("q", audiofloor.Ruled{Check: audiofloor.Check{Ended: true}, Words: "Hello."})
	kept := func() [3]int {
		v.mu.Lock()
		defer v.mu.Unlock()
		return [3]int{len(v.streams), len(v.floors), len(v.checked)}
	}
	require.Equal(t, [3]int{2, 2, 2}, kept(), "streams, floors and rulings")

	v.forgetChecks("p")
	v.forget("p")
	require.Equal(t, [3]int{1, 1, 1}, kept(), "p's audio, floor and ruling are gone, q's stay")
	(*audioFloor)(nil).forgetChecks("p")
	(*audioFloor)(nil).forget("p")

	v.heard(frame, v.leaves("p"))
	require.EqualValues(t, 1, streamOf(v, "p").Frames(), "heard afresh")
}

// A frame let through before its participant left is not kept after forget, since it would keep
// them until the call ends. A frame of another participant, or the next frame of one who came
// back, is kept.
func TestAFrameLetThroughBeforeALeaveIsNotKept(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	before, other := v.leaves("p"), v.leaves("q")

	v.forget("p")
	v.heard(frameOf("p"), before)
	v.heard(frameOf("q"), other)
	v.mu.Lock()
	_, kept := v.streams["p"]
	v.mu.Unlock()
	require.False(t, kept, "a participant who left is kept")
	require.EqualValues(t, 1, streamOf(v, "q").Frames(), "another participant's frame was dropped")

	v.heard(frameOf("p"), v.leaves("p"))
	require.EqualValues(t, 1, streamOf(v, "p").Frames(), "a participant who came back is not heard")
}

// A pause check and its ruling that come in after a participant left still decide their last
// turn, as before the leave.
func TestAPauseCheckAfterALeaveStillDecidesTheLastTurn(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	v.heard(frameOf("p"), 0)
	v.forget("p")
	v.floorChecked(audiofloor.Checked{Participant: "p", Utterance: 1, Source: 1, At: time.Now()})
	ruling := harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ruling, Ended: true}, Words: "Bye.", Utterance: 1})

	turn := harness.FlowTurn{ID: "t1", Text: "Bye."}
	v.listen(&turn, "p", turn.Text, 1, true, nil)
	got, err := v.acting().Hear(context.Background(), turn)
	require.NoError(t, err)
	require.Equal(t, ruling, got, "the last turn is not decided by its pause check's ruling")
	require.Len(t, v.take("t1"), 1, "the last utterance's check did not join its turn")
}

// The pause check of a participant who stays still joins their turn when another one leaves.
func TestAPauseCheckOfSomebodyWhoStaysJoinsTheirTurnWhenAnotherLeaves(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	v.floorChecked(audiofloor.Checked{Participant: "q", Utterance: 1, Source: 1, At: time.Now()})

	v.forgetChecks("p")

	turn := harness.FlowTurn{ID: "t1", Text: "Hello."}
	v.listen(&turn, "q", turn.Text, 1, true, nil)
	require.Len(t, v.take("t1"), 1, "the check of somebody who stays was let go of when another participant left")
}

// frameOf is 20 ms of a participant's audio at the rate the model hears.
func frameOf(participant string) InboundAudio {
	return InboundAudio{Participant: stt.Participant{ID: participant}, Audio: audio.PcmData{Samples: make([]int16, 320), SampleRate: 16000, Channels: 1}}
}

// streamOf is a participant's stream, opened if they have none.
func streamOf(v *audioFloor, participant string) *audiofloor.Stream {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.streamLocked(participant)
}

// Audio of another rate is not what the model hears, and isn't kept.
func TestOnly16kMonoIsKept(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:1", audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	v.heard(InboundAudio{Participant: stt.Participant{ID: "p"}, Audio: audio.PcmData{Samples: make([]int16, 960), SampleRate: 48000, Channels: 1}}, 0)
	v.heard(InboundAudio{Participant: stt.Participant{ID: "p"}, Audio: audio.PcmData{Samples: make([]int16, 640), SampleRate: 16000, Channels: 2}}, 0)
	require.Zero(t, streamOf(v, "p").Frames())
	v.heard(frameOf("p"), 0)
	require.EqualValues(t, 1, streamOf(v, "p").Frames())
}

// Acting, the flow controller's ruling on words a pause check ruled on is that check's, for
// the participant it heard, as the agent was then; on any other words it asks the model.
func TestAPauseChecksRulingIsTheFlowControllers(t *testing.T) {
	asked := atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			_, _ = w.Write([]byte(floorInfo))
		case "/v1/agents":
			_, _ = w.Write([]byte(`{"agent":"a"}`))
		default:
			asked.Add(1)
			_, _ = w.Write([]byte(`{"answer":"wait","p_eot":0.1,"options":[],"ruling":{"disposition":"respond","floor":"continue"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	v := newAudioFloor(audiofloor.New(srv.URL, audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	require.True(t, v.asksOnPauses())
	ruling := harness.Decided{Disposition: harness.Ignore, Floor: harness.Continue}
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ruling, Ended: true}, Words: "Uh huh."})
	v.heard(frameOf("p"), 0)

	other := harness.FlowTurn{ID: "c0", Text: "Uh huh.", Speaking: true}
	v.listen(&other, "p", other.Text, 0, false, nil)
	turn := harness.FlowTurn{ID: "c1", Text: "uh huh"}
	v.listen(&turn, "q", turn.Text, 0, false, nil)
	v.listen(&turn, "p", turn.Text, 0, false, nil)
	got, err := v.acting().Hear(context.Background(), turn)
	require.NoError(t, err)
	require.Equal(t, ruling, got, "the check's, on the same words, however written")
	require.Zero(t, asked.Load())

	again, err := v.acting().Hear(context.Background(), turn)
	require.NoError(t, err)
	require.Equal(t, harness.Wait, again.Disposition, "a ruling is used once, and the model is asked after")
	require.Equal(t, int64(1), asked.Load())

	require.False(t, (*audioFloor)(nil).asksOnPauses())

}

// A caller the transcriber says is in an utterance is heard, words or none, so the silence a
// check-in fills is the line's alone: a caller counting slowly, whose words come at the end,
// was checked in on mid-count.
func TestACallerInAnUtteranceIsHeard(t *testing.T) {
	a := &Agent{}
	before := time.Now()
	pauseAsker{a}.Hearing(stt.Participant{ID: "p"})
	a.mu.Lock()
	defer a.mu.Unlock()
	require.False(t, a.lastHeardAt.Before(before), "the caller was not heard")
}

// A pause check over the agent ends the caller's turn at its pause with no bar, the floor not
// being free: its ruling stands if the agent has gone quiet before the turn is put. Asked again
// with the floor free, the model's end-of-turn bars started over on words it had ended, and
// the caller waited for them a second time: 1.3 s, a retry each interval, on a live call. A
// ruling made with the floor free is no ruling on the agent's speech, which it never heard, so
// the agent talking since has the model asked.
func TestARulingOverTheAgentStandsOnceItIsQuiet(t *testing.T) {
	asked := atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			_, _ = w.Write([]byte(floorInfo))
		case "/v1/agents":
			_, _ = w.Write([]byte(`{"agent":"a"}`))
		default:
			asked.Add(1)
			_, _ = w.Write([]byte(`{"answer":"wait","p_eot":0.1,"options":[],"ruling":{"disposition":"respond","floor":"continue"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	v := newAudioFloor(audiofloor.New(srv.URL, audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	v.heard(frameOf("p"), 0)
	over := harness.Decided{Disposition: harness.Respond, Floor: harness.Stop}
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: over, Ended: true}, Words: "No, Porto.", Speaking: true})

	quiet := harness.FlowTurn{ID: "c1", Text: "No, Porto."}
	v.listen(&quiet, "p", quiet.Text, 0, false, nil)
	got, err := v.acting().Hear(context.Background(), quiet)
	require.NoError(t, err)
	require.Equal(t, over, got, "the ruling over the agent, which has since gone quiet")
	require.Zero(t, asked.Load(), "the model was not asked again")

	free := harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: free, Ended: true}, Words: "And Porto?"})
	talking := harness.FlowTurn{ID: "c2", Text: "And Porto?", Speaking: true}
	v.listen(&talking, "p", talking.Text, 0, false, nil)
	_, err = v.acting().Hear(context.Background(), talking)
	require.NoError(t, err)
	require.Equal(t, int64(1), asked.Load(), "the agent talking since, the model is asked about its speech")
}

// A pause check's ruling is kept on the words as the conversation will see them: with the
// agent's own voice heard back dropped from their end, as consumeSTT drops it from the final
// before the cadence settles on it. Kept whole, the ruling matched no turn and the model was
// asked again about words it had ruled on. A caller who repeats the agent once its voice
// could no longer be heard back keeps their words on both, and the ruling matches them.
func TestAPauseChecksRulingIsKeptWithoutTheAgentsEcho(t *testing.T) {
	for _, c := range []struct {
		name, said, words, left string
		echo                    int
		audioMs, wordsMs        float64
		// voiced has the agent have spoken said before the check's audio began at began.
		voiced func(a *Agent, began time.Time)
	}{
		{"its echo dropped", echoReply, "Uh huh. sunny and warm, with a high of", "Uh huh.", 7, 2000, 100, func(a *Agent, _ time.Time) {
			a.voiceOut = voiceOut{from: time.Now().Add(-3 * time.Second), to: time.Now().Add(-100 * time.Millisecond)}
		}},
		{"the caller's after it stopped", movedLine, keptAndMoved, keptAndMoved, 0, 4460, 120, func(a *Agent, began time.Time) {
			publishLine(a, began.Add(-ms(1240+8500)), spokenLine(ms(8980), ms(20), ms(8500)), ms(400))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			asked := atomic.Int64{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/info":
					_, _ = w.Write([]byte(floorInfo))
				case "/v1/agents":
					_, _ = w.Write([]byte(`{"agent":"a"}`))
				default:
					asked.Add(1)
					_, _ = w.Write([]byte(`{"answer":"wait","p_eot":0.1,"options":[],"ruling":{"disposition":"respond","floor":"stop"}}`))
				}
			}))
			t.Cleanup(srv.Close)
			v := newAudioFloor(audiofloor.New(srv.URL, audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
			a := &Agent{audioFloor: v, logger: quietLogger(), history: []llm.Message{{Role: llm.Assistant, Content: c.said}}}
			participant := stt.Participant{ID: "p"}
			ruling := harness.Decided{Disposition: harness.Ignore, Floor: harness.Continue}
			ruled := audiofloor.Ruled{Check: audiofloor.Check{Ruling: ruling, Ended: true}, Words: c.words, Speaking: true, AudioMs: c.audioMs, WordsMs: c.wordsMs}
			c.voiced(a, time.Now().Add(-ms(ruled.WordsMs+ruled.AudioMs)))
			pauseAsker{a}.Ruled(participant, ruled)

			heard := stt.Transcript{Participant: participant, Mode: stt.ModeFinal, Provider: audiofloor.ProviderName, Text: ruled.Words,
				AudioDurationMs: ruled.AudioMs, ProcessingTimeMs: ruled.WordsMs}
			left, echo := a.withoutEcho(heard)
			require.Equal(t, c.echo, echo)
			require.Equal(t, c.left, left, "what the conversation sees of the final")
			v.heard(frameOf(participant.ID), 0)
			turn := harness.FlowTurn{ID: "c1", Text: left, Speaking: true}
			v.listen(&turn, "p", turn.Text, 0, false, nil)
			got, err := v.acting().Hear(context.Background(), turn)
			require.NoError(t, err)
			require.Equal(t, ruling, got, "the check's ruling, on the words the conversation saw")
			require.Zero(t, asked.Load(), "the model was not asked again")
		})
	}
}

func TestFindRuledMatchesWholeWordsNewestFirstAndUtterance(t *testing.T) {
	v := newAudioFloor(audiofloor.New("http://127.0.0.1:0", audiofloor.Opus, nil), audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())

	// Sub-word suffix ("hey" inside "they") must not match an unconsumed earlier ruling.
	ignored := harness.Decided{Disposition: harness.Ignore, Floor: harness.Continue}
	answered := harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ignored, Ended: true}, Words: "Hey", Utterance: 1})
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: answered, Ended: true}, Words: "What did they", Utterance: 2})

	v.findRuled("What did they", "p", 2, true, false, "turn-2")
	v.mu.Lock()
	got, ok := v.settled["turn-2"]
	v.mu.Unlock()
	require.True(t, ok)
	require.Equal(t, answered, got, "sub-word suffix 'hey' must not shadow utterance 2's ruling")

	// Unconsumed whole-word ruling from utterance 3 ("Stop.") must not shadow utterance 4
	// ("Drop me at the bus stop") when scanned newest-first with utterance matching.
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ignored, Ended: true}, Words: "Stop.", Utterance: 3})
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: answered, Ended: true}, Words: "Drop me at the bus stop", Utterance: 4})

	v.findRuled("Drop me at the bus stop", "p", 4, true, false, "turn-4")
	v.mu.Lock()
	got, ok = v.settled["turn-4"]
	v.mu.Unlock()
	require.True(t, ok)
	require.Equal(t, answered, got, "stale earlier 'Stop.' ruling must not match a later utterance ending in 'stop'")

	// When a floor is registered for participant (v.floors["p"] != nil):
	// - an external-STT turn (ended == false, floor stepped aside) must not inherit a stale floor ruling;
	// - a floor-ended turn (ended == true) carries the floor's utterance numbers and must match by utterance ID.
	v.mu.Lock()
	v.floors["p"] = &audiofloor.Transcriber{}
	v.mu.Unlock()
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ignored, Ended: true}, Words: "Stop now", Utterance: 9})
	v.findRuled("Stop now", "p", 9, false, false, "turn-other-stt")
	v.findRuled("Stop now", "p", 2, true, false, "turn-wrong-utterance")
	v.findRuled("Stop now", "p", 9, true, false, "turn-floor-9")
	v.mu.Lock()
	_, otherSTTOk := v.settled["turn-other-stt"]
	_, wrongUttOk := v.settled["turn-wrong-utterance"]
	got, ok = v.settled["turn-floor-9"]
	delete(v.floors, "p")
	v.mu.Unlock()
	require.False(t, otherSTTOk, "external-STT turn while floor stepped aside must not inherit a stale floor ruling")
	require.False(t, wrongUttOk, "floor-ended turn with a different utterance ID must not inherit a stale ruling")
	require.True(t, ok, "floor-ended turn with matching utterance ID must reuse its pause-check ruling")
	require.Equal(t, ignored, got)

	// Incoming utterance 0 falls back to whole-word matching, newest first.
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ignored, Ended: true}, Words: "Check flight", Utterance: 10})
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: answered, Ended: true}, Words: "Check flight", Utterance: 11})
	v.findRuled("Check flight", "p", 0, true, false, "turn-zero-in")
	v.mu.Lock()
	got, ok = v.settled["turn-zero-in"]
	v.mu.Unlock()
	require.True(t, ok)
	require.Equal(t, answered, got, "incoming utterance 0 must still match newest whole-word ruling")

	// Stored ruling with utterance 0 also falls back to whole-word matching.
	v.keep("p", audiofloor.Ruled{Check: audiofloor.Check{Ruling: ignored, Ended: true}, Words: "Book hotel", Utterance: 0})
	v.findRuled("Book hotel", "p", 12, true, false, "turn-zero-stored")
	v.mu.Lock()
	got, ok = v.settled["turn-zero-stored"]
	v.mu.Unlock()
	require.True(t, ok)
	require.Equal(t, ignored, got, "stored utterance 0 must still match by whole words")
}

func TestAudioFloorReusesFloorStreamWithoutDoubleEncoding(t *testing.T) {
	client := audiofloor.New("http://127.0.0.1:1", audiofloor.PCM, nil)
	v := newAudioFloor(client, audiofloor.Act, audiofloor.EndOfTurn{}, quietLogger())
	floor := audiofloor.NewFloor(client, nil, nil, quietLogger())
	require.NoError(t, floor.Start(t.Context()))
	t.Cleanup(func() { _ = floor.Close() })

	v.mu.Lock()
	v.floors["alice"] = floor
	v.mu.Unlock()
	samples := make([]int16, 320)
	samples[0] = 42
	frame := InboundAudio{
		Participant: stt.Participant{ID: "alice"},
		Audio:       audio.PcmData{Samples: samples, SampleRate: 16000, Channels: 1},
	}
	v.heard(frame, 0)

	v.mu.Lock()
	_, duplicateStream := v.streams["alice"]
	v.mu.Unlock()
	require.False(t, duplicateStream, "audioFloor.heard must not allocate a duplicate encoder stream when floor owns one")

	turn := harness.FlowTurn{ID: "t-1"}
	v.listen(&turn, "alice", "hello", 1, true, nil)
	require.Equal(t, 20*time.Millisecond, turn.Audio.Duration)
	require.Equal(t, frame.Audio.Bytes(), turn.Audio.Data)

	// Guardrailed stopped turn sent with empty audio must skip hearer.Hear without error metric pollution.
	_, err := v.acting().Hear(t.Context(), harness.FlowTurn{ID: "t-no-audio", Text: "book a flight"})
	require.ErrorIs(t, err, errNoFloorAudio)
}
