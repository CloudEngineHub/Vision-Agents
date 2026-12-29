package agent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// The tests in agent_test drive replies through these, since only they can build the real
// edges: socketedge and loopback import this package.
var (
	StartLateNativeReply      = startLateNativeReply
	PublishTheLateChunkAndCut = publishTheLateChunkAndCut
	StartNativeReply          = startNativeReply
)

// PublishReplyAudio publishes d of silence as the reply's next audio.
func PublishReplyAudio(a *Agent, d time.Duration) { a.replyAudio(replySilence(d)) }

// SettleCutReply settles the reply as cut by the caller, with audioMs of audio in all.
func SettleCutReply(a *Agent, audioMs float64) {
	a.replyComplete(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true, AudioDurationMs: audioMs})
}

const ThirdOfTheLateReply = thirdOfTheLateReply

// CascadeHarness drives a cascade reply's consumeTTS loop on a real edge from package agent_test.
type CascadeHarness struct {
	Agent  *Agent
	TurnID string
	voice  *stubTTS
	pipe   *pipeline
}

// StartCascadeReply starts consumeTTS on edge with a silent stub voice and opens one utterance
// for line, returning a harness whose SendChunk feeds audio into consumeTTS.
func StartCascadeReply(t *testing.T, edge Edge, line string) *CascadeHarness {
	t.Helper()
	voice := newStubTTS(true)
	voice.silent = true
	registry := ttsrouter.NewRegistry()
	registry.Register("stub", func(routing.Spec) (tts.TTS, error) { return voice, nil })
	router, err := ttsrouter.New(ttsrouter.Options{
		Config:   stubConfig(),
		Registry: registry,
	})
	require.NoError(t, err)
	t.Cleanup(router.Close)

	a, err := New(Options{CustomerID: "acme", Edge: edge, LLM: &llmrouter.Router{}, STT: &sttrouter.Router{}, TTS: router, TTSTarget: "stub/stub-model"})
	require.NoError(t, err)
	a.ctx, a.cancel = context.WithCancel(t.Context())
	sess, err := router.Start(a.ctx, ttsrouter.Request{CustomerID: "acme", Target: "stub/stub-model"})
	require.NoError(t, err)
	p := newPipeline(a.ctx, false)
	a.mu.Lock()
	a.tts = sess
	a.pipe = p
	a.speakingTurn = "turn-1"
	a.saying = line
	a.utterances = 1
	a.sendingLocked("turn-1", "turn-1", line, MessageSpan{End: len(line)})
	a.mu.Unlock()
	p.running.Add(1)
	go a.consumeTTS(p, sess)
	t.Cleanup(func() {
		_ = sess.Close()
		a.Close()
		p.running.Wait()
	})
	return &CascadeHarness{Agent: a, TurnID: "turn-1", voice: voice, pipe: p}
}

// SendChunk feeds a chunk of length d into consumeTTS for this reply.
func (h *CascadeHarness) SendChunk(d time.Duration) {
	h.voice.emitter.Send(tts.AudioChunk{
		SynthesisID: h.TurnID,
		Audio:       audio.PcmData{Samples: loudFor(16_000, d), SampleRate: 16_000, Channels: 1},
	})
}
