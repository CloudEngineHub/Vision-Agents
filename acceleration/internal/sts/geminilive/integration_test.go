//go:build integration

package geminilive

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/stssuite"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testaudio"
)

var caller = sts.Participant{ID: "test-user", UserID: "test-user"}

var weatherTool = llm.Tool{
	Name:        "get_weather",
	Description: "Get the current weather in a city.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"city": map[string]any{"type": "string", "description": "The city to look up."},
		},
		"required": []string{"city"},
	},
}

var lookupTool = llm.Tool{
	Name:        "lookup_code",
	Description: "Look up the confirmation code for a key.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key": map[string]any{"type": "string", "description": "The key to look up."},
		},
		"required": []string{"key"},
	},
}

// GeminiLiveIntegrationSuite inherits the shared STS contract and adds audio-driven
// proofs for capabilities that gemini-live-duplex-1 exercises without typed prompts.
type GeminiLiveIntegrationSuite struct {
	stssuite.Suite
}

func TestGeminiLiveIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiLiveIntegrationSuite{Suite: stssuite.Suite{
		New: func(ask stssuite.Ask) sts.STS {
			provider, err := New(Options{
				Voice:        "Kore",
				Instructions: ask.Instructions,
				Tools:        ask.Tools,
			})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

func (s *GeminiLiveIntegrationSuite) TestFullDuplexOverlapWhileSpeaking() {
	trigger := s.synthesize16kMono("Tell me a long story about a lighthouse keeper watching a storm approach.")
	provider := s.Started(stssuite.Ask{
		Instructions: "Keep telling a long, detailed story about a lighthouse keeper in a storm without stopping, even while the caller is speaking.",
	})
	defer s.Hangup(provider)

	// Drain events continuously while streaming the trigger so we latch onto the active
	// story turn rather than a buffered pre-story reply, then overlap the full fixture.
	triggerChunks := testaudio.Chunks(trigger, s.ChunkMs)
	chunks := testaudio.Chunks(s.Audio, s.ChunkMs)
	quiet := testaudio.Silence(s.ChunkMs)
	chunkDuration := time.Duration(s.ChunkMs) * time.Millisecond
	ticker := time.NewTicker(chunkDuration)
	defer ticker.Stop()
	timeout := time.NewTimer(s.Timeout)
	defer timeout.Stop()

	var originalID string
	originalGeneration, lastIndex := 0, -1
	originalCompleted, fixtureStarted := false, false
	var fixtureEnd time.Time
	freshTranscript, continued := false, false
	var overlapFirst, overlapLast time.Time
	overlapChunks := 0
	overlapAudioMs := 0.0
	var finalizedTranscript, pendingTranscript string
	triggerSegments := map[string]bool{}
	accuracy := 0.0

	for {
		select {
		case event, open := <-provider.Events():
			if !open {
				s.FailNow("provider closed its event stream during full-duplex proof")
			}
			at := time.Now()
			activeFixture := fixtureStarted && (fixtureEnd.IsZero() || at.Before(fixtureEnd))
			switch typed := event.(type) {
			case sts.Error:
				s.FailNowf("provider error during full-duplex proof", "fatal=%t err=%v", typed.Fatal, typed.Err)
			case sts.Disconnected:
				s.FailNowf("provider disconnected during full-duplex proof", "reason=%q", typed.Reason)
			case sts.InputTranscript:
				if !fixtureStarted {
					if typed.SegmentID != "" {
						triggerSegments[typed.SegmentID] = true
					}
					break
				}
				if triggerSegments[typed.SegmentID] {
					break
				}
				switch typed.Mode {
				case stt.ModeDelta:
					pendingTranscript += typed.Text
				case stt.ModeFinal:
					finalizedTranscript = strings.TrimSpace(finalizedTranscript + " " + typed.Text)
					pendingTranscript = ""
				}
				accuracy = testaudio.Accuracy(s.Reference, strings.TrimSpace(finalizedTranscript+" "+pendingTranscript))
				if !freshTranscript && originalGeneration != 0 && !originalCompleted && activeFixture && strings.TrimSpace(typed.Text) != "" {
					freshTranscript = true
				}
			case sts.AudioChunk:
				nonSilent := slices.ContainsFunc(typed.Audio.Samples, func(sample int16) bool { return sample != 0 })
				if len(triggerChunks) == 0 && originalGeneration == 0 && nonSilent {
					originalID, originalGeneration, lastIndex = typed.ResponseID, typed.Generation, typed.Index
				}
				if !originalCompleted && typed.ResponseID == originalID && typed.Generation == originalGeneration && typed.Index > lastIndex {
					lastIndex = typed.Index
					if nonSilent && activeFixture {
						overlapChunks++
						if overlapFirst.IsZero() {
							overlapFirst = at
						}
						overlapLast = at
						overlapAudioMs += typed.Audio.DurationMs()
						if freshTranscript {
							continued = true
						}
					}
				}
			case sts.ResponseComplete:
				if typed.Generation == originalGeneration && typed.ResponseID == originalID {
					if !fixtureStarted {
						// A short acknowledgement finished before the fixture started; wait for the story turn.
						originalID, originalGeneration, lastIndex = "", 0, -1
					} else {
						originalCompleted = true
					}
				}
			}
		case <-ticker.C:
			if len(triggerChunks) > 0 {
				var chunk stt.PcmData
				chunk, triggerChunks = triggerChunks[0], triggerChunks[1:]
				s.Require().NoError(provider.ProcessAudio(chunk, caller))
				continue
			}
			if originalGeneration == 0 {
				s.Require().NoError(provider.ProcessAudio(quiet, caller))
				continue
			}
			var chunk stt.PcmData
			sendingFixture := len(chunks) > 0
			if sendingFixture {
				chunk, chunks = chunks[0], chunks[1:]
			} else {
				if !fixtureEnd.IsZero() && time.Now().Before(fixtureEnd) {
					continue
				}
				chunk = quiet
			}
			s.Require().NoError(provider.ProcessAudio(chunk, caller))
			if sendingFixture {
				fixtureStarted = true
				if len(chunks) == 0 {
					fixtureEnd = time.Now().Add(chunkDuration)
				}
			}
		case <-timeout.C:
			s.FailNowf("timed out waiting for full-duplex evidence",
				"overlap=%s audio=%.0fms chunks=%d accuracy=%.3f continued=%t",
				overlapLast.Sub(overlapFirst), overlapAudioMs, overlapChunks, accuracy, continued)
		}

		fixtureDone := !fixtureEnd.IsZero() && !time.Now().Before(fixtureEnd)
		if !continued || !fixtureDone || accuracy < s.MinAccuracy {
			continue
		}
		s.Require().GreaterOrEqual(overlapChunks, 2)
		s.Require().GreaterOrEqual(overlapLast.Sub(overlapFirst), 500*time.Millisecond)
		s.Require().GreaterOrEqual(overlapAudioMs, 500.0)
		s.T().Logf("full-duplex proof: overlap=%s non-silent-output=%.0fms chunks=%d transcript-accuracy=%.3f",
			overlapLast.Sub(overlapFirst), overlapAudioMs, overlapChunks, accuracy)
		return
	}
}

func (s *GeminiLiveIntegrationSuite) TestToolCallTriggeredBySpeechAndAnswered() {
	prompt := s.synthesize16kMono("What is the weather in Paris right now?")
	provider := s.Started(stssuite.Ask{
		Instructions: "Answer in one short sentence. Always use the get_weather tool when asked about the weather.",
		Tools:        []llm.Tool{weatherTool},
	})
	defer s.Hangup(provider)

	var call sts.ToolCall
	s.streamAndCollect(provider, prompt, 30*time.Second, func(ev sts.Event) bool {
		if tc, ok := ev.(sts.ToolCall); ok {
			call = tc
			return true
		}
		return false
	})
	s.Require().Equal(weatherTool.Name, call.Name)
	s.Require().NotEmpty(call.CallID)

	s.Require().NoError(provider.Answer(call.CallID, `{"forecast":"sunny","temperature_c":21}`, nil))
	var said strings.Builder
	s.streamAndCollect(provider, sts.PcmData{}, 30*time.Second, func(ev sts.Event) bool {
		if tr, ok := ev.(sts.OutputTranscript); ok {
			said.WriteString(tr.Text)
		}
		text := strings.ToLower(said.String())
		return strings.Contains(text, "21") || strings.Contains(text, "twenty-one") || strings.Contains(text, "sunny")
	})
	text := strings.ToLower(said.String())
	s.True(strings.Contains(text, "21") || strings.Contains(text, "twenty-one") || strings.Contains(text, "sunny"),
		"expected model to speak the tool result, got %q", said.String())
}

func (s *GeminiLiveIntegrationSuite) TestVisionFrameSeenByModel() {
	prompt := s.synthesize16kMono("What color is filling my video frame right now?")
	provider := s.Started(stssuite.Ask{
		Instructions: "You can see the caller's video feed. Answer in one short word naming the color you see.",
	})
	defer s.Hangup(provider)

	s.Require().NoError(provider.SendFrame(llm.ImagePart{
		Data: solidRedJPEG(s.T()),
		MIME: "image/jpeg",
	}))

	var said strings.Builder
	s.streamAndCollect(provider, prompt, 30*time.Second, func(ev sts.Event) bool {
		if tr, ok := ev.(sts.OutputTranscript); ok {
			said.WriteString(tr.Text)
		}
		return strings.Contains(strings.ToLower(said.String()), "red")
	})
	s.Contains(strings.ToLower(said.String()), "red")
}

func (s *GeminiLiveIntegrationSuite) TestMidSessionSetToolsAddsCallableFunction() {
	prompt := s.synthesize16kMono("Please look up the confirmation code for alpha right now.")
	provider := s.Started(stssuite.Ask{
		Instructions: "Answer in one short sentence. Always call the lookup_code tool when asked for a confirmation code.",
	})
	defer s.Hangup(provider)

	s.Require().NoError(provider.SetTools([]llm.Tool{lookupTool}))

	var call sts.ToolCall
	s.streamAndCollect(provider, prompt, 30*time.Second, func(ev sts.Event) bool {
		if tc, ok := ev.(sts.ToolCall); ok {
			call = tc
			return true
		}
		return false
	})
	s.Require().Equal(lookupTool.Name, call.Name)
	s.Require().NotEmpty(call.CallID)

	s.Require().NoError(provider.Answer(call.CallID, `{"code":"ZEBRA-42"}`, nil))
	var said strings.Builder
	s.streamAndCollect(provider, sts.PcmData{}, 30*time.Second, func(ev sts.Event) bool {
		if tr, ok := ev.(sts.OutputTranscript); ok {
			said.WriteString(tr.Text)
		}
		text := strings.ToLower(said.String())
		return strings.Contains(text, "zebra") || strings.Contains(text, "42") || strings.Contains(text, "forty-two")
	})
	text := strings.ToLower(said.String())
	s.True(strings.Contains(text, "zebra") || strings.Contains(text, "42") || strings.Contains(text, "forty-two"),
		"expected model to speak the code returned by lookup_code, got %q", said.String())
}

// streamAndCollect streams speech followed by continuous silence so the full-duplex media
// clock keeps advancing until the predicate is satisfied.
func (s *GeminiLiveIntegrationSuite) streamAndCollect(provider sts.STS, speech sts.PcmData, wait time.Duration, until func(sts.Event) bool) {
	var chunks []stt.PcmData
	if len(speech.Samples) > 0 {
		chunks = testaudio.Chunks(speech, s.ChunkMs)
	}
	quiet := testaudio.Silence(s.ChunkMs)
	ticker := time.NewTicker(time.Duration(s.ChunkMs) * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()

	for {
		select {
		case ev, ok := <-provider.Events():
			if !ok {
				s.FailNow("provider closed event stream before predicate was satisfied")
			}
			if failure, failed := ev.(sts.Error); failed && failure.Fatal {
				s.FailNowf("provider error", "%v", failure.Err)
			}
			if until(ev) {
				return
			}
		case <-ticker.C:
			chunk := quiet
			if len(chunks) > 0 {
				chunk, chunks = chunks[0], chunks[1:]
			}
			s.Require().NoError(provider.ProcessAudio(chunk, caller))
		case <-deadline.C:
			s.FailNow("timed out waiting for model event")
		}
	}
}

// synthesize16kMono speaks a short English prompt via the host's local TTS tool and decodes
// it with ffmpeg into 16 kHz mono PCM16, skipping when no local synthesizer is installed.
func (s *GeminiLiveIntegrationSuite) synthesize16kMono(phrase string) sts.PcmData {
	s.T().Helper()
	tmp := filepath.Join(s.T().TempDir(), "prompt.aiff")
	var synth *exec.Cmd
	switch {
	case hasBinary("say"):
		synth = exec.Command("say", "-o", tmp, phrase)
	case hasBinary("espeak-ng"):
		tmp = filepath.Join(s.T().TempDir(), "prompt.wav")
		synth = exec.Command("espeak-ng", "-w", tmp, phrase)
	case hasBinary("espeak"):
		tmp = filepath.Join(s.T().TempDir(), "prompt.wav")
		synth = exec.Command("espeak", "-w", tmp, phrase)
	default:
		s.T().Skip("neither say, espeak-ng, nor espeak available to synthesize spoken prompts")
	}
	out, err := synth.CombinedOutput()
	s.Require().NoErrorf(err, "synthesize %q: %s", phrase, string(out))

	raw, err := exec.Command(
		"ffmpeg", "-loglevel", "error", "-i", tmp,
		"-f", "s16le", "-acodec", "pcm_s16le",
		"-ar", fmt.Sprint(sts.InputSampleRate), "-ac", "1", "-",
	).Output()
	s.Require().NoError(err)
	return audio.FromBytes(raw, sts.InputSampleRate, 1)
}

func hasBinary(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func solidRedJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	red := color.RGBA{R: 255, G: 0, B: 0, A: 255}
	for y := range 128 {
		for x := range 128 {
			img.SetRGBA(x, y, red)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}))
	return buf.Bytes()
}
