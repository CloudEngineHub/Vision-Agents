package muse

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// frames are server events in the shapes Meta sent when probed (2026-12-21), with ids and
// audio cut short. The turn, the barge-in and the one-call delegation step are recorded
// frames. The rest are built from the documented shapes: a step with two calls, a superseded
// step, a safety block, and an event type the provider does not know, which it must ignore.
//
//go:embed testdata/*.jsonl
var frames embed.FS

// MuseSuite feeds Meta's own frames to the message handler, with no socket, and checks the
// events that come out.
type MuseSuite struct {
	suite.Suite
}

func TestMuseSuite(t *testing.T) {
	suite.Run(t, new(MuseSuite))
}

func (s *MuseSuite) provider(options Options) *STS {
	options.APIKey = "test-key"
	provider, err := New(options)
	s.Require().NoError(err)
	return provider
}

// feed hands each frame of a fixture to the provider, in order, and returns what it emitted.
func (s *MuseSuite) feed(provider *STS, fixture string) []sts.Event {
	raw, err := frames.ReadFile("testdata/" + fixture)
	s.Require().NoError(err)
	lines := bufio.NewScanner(bytes.NewReader(raw))
	for lines.Scan() {
		var event envelope
		s.Require().NoError(json.Unmarshal(lines.Bytes(), &event))
		var body message
		s.Require().NoError(json.Unmarshal(event.Message, &body))
		provider.handleMessage(event, body)
	}
	var events []sts.Event
	for {
		select {
		case event := <-provider.Events():
			events = append(events, event)
		default:
			return events
		}
	}
}

func of[E sts.Event](events []sts.Event) []E {
	var found []E
	for _, event := range events {
		if typed, ok := event.(E); ok {
			found = append(found, typed)
		}
	}
	return found
}

// TestACallerTalkingOverTheReplySettlesItAsCutOffAndDropsItsLateAudio: Meta cancels a reply the
// caller talks over before it says it heard them, and audio of that reply can still follow.
func (s *MuseSuite) TestACallerTalkingOverTheReplySettlesItAsCutOffAndDropsItsLateAudio() {
	events := s.feed(s.provider(Options{}), "barge_in.jsonl")

	complete := of[sts.ResponseComplete](events)
	s.Require().Len(complete, 1)
	s.True(complete[0].Interrupted)
	s.Equal("resp-eba0219e", complete[0].ResponseID)
	s.Len(of[sts.AudioChunk](events), 1, "the audio after the reply was settled is dropped")
	s.Len(of[sts.SpeechStarted](events), 1)
}

func (s *MuseSuite) TestATurnIsHeardInPiecesThenWholeAndTheReplyIsSettledWhole() {
	events := s.feed(s.provider(Options{}), "turn.jsonl")

	heard := of[sts.InputTranscript](events)
	s.Require().Len(heard, 3)
	s.Equal(stt.ModeDelta, heard[0].Mode)
	s.Equal(" a quiet village", heard[1].Text)
	s.Equal(stt.ModeFinal, heard[2].Mode)
	s.Equal("In a quiet village.", heard[2].Text)

	stopped := of[sts.SpeechStopped](events)
	s.Require().Len(stopped, 1)
	s.EqualValues(8800, *stopped[0].AudioEndMs)

	said := of[sts.OutputTranscript](events)
	s.Require().Len(said, 2)
	s.Equal(stt.ModeDelta, said[0].Mode)
	s.Equal("And with the map, Mia set off.", said[1].Text)
	s.Equal(stt.ModeFinal, said[1].Mode)

	complete := of[sts.ResponseComplete](events)
	s.Require().Len(complete, 1)
	s.False(complete[0].Interrupted)
	s.Equal(1, complete[0].Generation)
	s.InDelta(1.0, complete[0].AudioDurationMs, 0.01, "48 bytes at 24 kHz are one millisecond")
	s.Equal(SampleRate, of[sts.AudioChunk](events)[0].Audio.SampleRate)
}

// TestEachStepOfTheBackendIsBilledAsARowOfTheMetaTextModel: Meta reports the backend's tokens
// on each step's delegation.response.done, and a delegation has as many steps as it takes, so
// each is a row of its own or the second is billed as the first again.
func (s *MuseSuite) TestEachStepOfTheBackendIsBilledAsARowOfTheMetaTextModel() {
	provider := s.provider(Options{Tools: []llm.Tool{{Name: "get_weather"}}})
	events := s.feed(provider, "delegation.jsonl")
	events = append(events, s.feed(provider, "delegation_answered.jsonl")...)

	calls := of[sts.ToolCall](events)
	s.Require().Len(calls, 2)
	s.Equal("call_22d2", calls[0].CallID)
	s.Equal(`{"city":"Paris"}`, calls[0].Arguments)
	s.Equal("resp-f5df", calls[0].ResponseID)
	s.NotEmpty(calls[0].Round)
	s.Equal(calls[0].Round, calls[1].Round, "calls of one step are one round")

	backend := of[sts.BackendUsage](events)
	s.Require().Len(backend, 2)
	s.Equal("dlg_6226/0", backend[0].ResponseID)
	s.Equal("dlg_6226/1", backend[1].ResponseID)
	s.Equal(BackendProvider, backend[0].Provider)
	s.Equal(DefaultBackend, backend[0].Model)
	s.EqualValues(781, backend[0].Usage.InputTokens)
	s.EqualValues(628, backend[0].Usage.InputTokensDetails.CachedTokens)
	s.EqualValues(119, backend[0].Usage.OutputTokens)
	s.EqualValues(55, backend[0].Usage.OutputTokensDetails.ReasoningTokens)
}

func (s *MuseSuite) TestAStepThatDidNotCompleteNoLongerWantsItsAnswers() {
	events := s.feed(s.provider(Options{Tools: []llm.Tool{{Name: "get_weather"}}}), "delegation_superseded.jsonl")

	cancels := of[sts.ToolCancel](events)
	s.Require().Len(cancels, 1)
	s.Equal([]string{"call_44f4"}, cancels[0].CallIDs)
	s.Len(of[sts.BackendUsage](events), 1, "a superseded step still used its tokens")
}

func (s *MuseSuite) TestASafetyBlockIsReportedWithoutEndingTheSession() {
	failures := of[sts.Error](s.feed(s.provider(Options{}), "safety.jsonl"))
	s.Require().Len(failures, 1)
	s.False(failures[0].Fatal)
	s.Contains(failures[0].Error(), "prompt")
}

func (s *MuseSuite) TestWhatTheModelCannotDoIsRefused() {
	provider := s.provider(Options{})
	s.ErrorIs(provider.SendText("hello", sts.Participant{}), sts.ErrNoText)
	s.ErrorIs(provider.SendFrame(llm.ImagePart{}), sts.ErrNoImages)
	s.ErrorIs(provider.SetInstructions("Be brief."), sts.ErrInstructionsFixed)
	s.ErrorIs(provider.SetTools(nil), sts.ErrToolsFixed)
}

// TestOnlyASessionWithToolsHasABackend: a backend is what tool calls are delegated to, and a
// session given none delegates nothing, so it names no model the router would price.
func (s *MuseSuite) TestOnlyASessionWithToolsHasABackend() {
	s.Empty(s.provider(Options{Backend: "muse-ember-1.0"}).BackendModel())
	s.Equal(DefaultBackend, s.provider(Options{Tools: []llm.Tool{{Name: "get_weather"}}}).BackendModel())
	s.Equal("muse-ember-1.0", s.provider(Options{Tools: []llm.Tool{{Name: "get_weather"}}, Backend: "muse-ember-1.0"}).BackendModel())
}

// TestABackendStepWithNoUsageIsLoggedByItsStep: the usage on delegation.response.done is not
// in Meta's documentation, so a step that comes without it bills nothing, and the log names
// the step rather than dropping it in silence.
func (s *MuseSuite) TestABackendStepWithNoUsageIsLoggedByItsStep() {
	var logged bytes.Buffer
	provider := s.provider(Options{Tools: []llm.Tool{{Name: "get_weather"}}, Logger: slog.New(slog.NewTextHandler(&logged, nil))})
	var event envelope
	s.Require().NoError(json.Unmarshal([]byte(`{"type":"delegation.response.done","event_id":"e","message":`+
		`{"type":"delegation.response.done","delegation_id":"dlg_1","status":"completed"}}`), &event))
	var body message
	s.Require().NoError(json.Unmarshal(event.Message, &body))
	provider.handleMessage(event, body)

	s.Contains(logged.String(), "a backend step reported no usage")
	s.Contains(logged.String(), "step=dlg_1/0")
}

// handle hands each server frame to the provider, in order, and returns what it emitted.
func (s *MuseSuite) handle(provider *STS, raw ...string) []sts.Event {
	for _, line := range raw {
		event, body, ok := decode([]byte(line))
		s.Require().True(ok, line)
		provider.handleMessage(event, body)
	}
	var events []sts.Event
	for {
		select {
		case event := <-provider.Events():
			events = append(events, event)
		default:
			return events
		}
	}
}

// TestAReplyAfterABlockedTurnMeasuresNoTimeToFirstByte: a turn Meta's safety checks block gets
// no reply, so the stop it heard does not time the reply that comes next.
func (s *MuseSuite) TestAReplyAfterABlockedTurnMeasuresNoTimeToFirstByte() {
	provider := s.provider(Options{})
	s.handle(provider,
		`{"type":"input_audio_buffer.speech_stopped","event_id":"e1","message":{"type":"input_audio_buffer.speech_stopped","item_id":"i1"}}`)
	// A stale stop would then time the reply at 2 ms or more, where a cleared one reports 0.
	time.Sleep(2 * time.Millisecond)
	events := s.handle(provider,
		`{"type":"safety_violation","event_id":"e2","message":{"type":"safety_violation","violation_type":"PROMPT"}}`,
		`{"type":"response.created","event_id":"e3","message":{"type":"response.created","response":{"id":"r1"}}}`,
		`{"type":"response.output_audio.delta","event_id":"e4","message":{"type":"response.output_audio.delta","response_id":"r1","delta":"AAAAAA=="}}`,
		`{"type":"response.done","event_id":"e5","message":{"type":"response.done","response":{"id":"r1","status":"completed"}}}`,
	)

	complete := of[sts.ResponseComplete](events)
	s.Require().Len(complete, 1)
	s.Zero(complete[0].TimeToFirstByteMs)
}
