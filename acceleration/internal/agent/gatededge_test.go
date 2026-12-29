package agent_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/loopback"
	"github.com/GetStream/Vision-Agents/acceleration/internal/socketedge"
)

// GatedEdgeSuite runs a native reply on the real audio socket and loopback edges, which this
// package's own tests cannot build.
type GatedEdgeSuite struct {
	suite.Suite
}

func TestGatedEdgeSuite(t *testing.T) {
	suite.Run(t, new(GatedEdgeSuite))
}

// cuttingSocket is an audio socket on which the caller cuts in while a chunk is on its way to it.
type cuttingSocket struct {
	*socketedge.Edge
	cutIn func()
}

func (e *cuttingSocket) PublishAudioGated(pcm audio.PcmData, marks agent.PlayoutMarks, abandoned func() bool) error {
	if e.cutIn != nil {
		e.cutIn()
	}
	return e.Edge.PublishAudioGated(pcm, marks, abandoned)
}

// cuttingLoopback is a loopback on which the caller cuts in while a chunk is on its way to it.
type cuttingLoopback struct {
	*loopback.Edge
	cutIn func()
}

func (e *cuttingLoopback) PublishAudioGated(pcm audio.PcmData, marks agent.PlayoutMarks, abandoned func() bool) error {
	if e.cutIn != nil {
		e.cutIn()
	}
	return e.Edge.PublishAudioGated(pcm, marks, abandoned)
}

// The socket's gate drops the late chunk, so the dead air before the cut is not counted as speech
// and history keeps the third of the reply that was heard. Nothing of the late chunk is sent.
func (s *GatedEdgeSuite) TestALateChunkTheAudioSocketGetsAfterACutIsNotCountedAsHeard() {
	synctest.Test(s.T(), func(t *testing.T) {
		var sent atomic.Int64
		socket, err := socketedge.New(socketedge.Options{SampleRate: 16_000, Send: func(pcm []byte) error {
			sent.Add(int64(len(pcm)))
			return nil
		}})
		require.NoError(t, err)
		require.NoError(t, socket.Join(t.Context()))
		defer func() { _ = socket.Leave() }()
		edge := &cuttingSocket{Edge: socket}
		a, _ := agent.StartLateNativeReply(t, edge)
		defer a.Close()

		edge.cutIn = a.Interrupt
		agent.PublishTheLateChunkAndCut(a)

		require.Equal(t, []llm.Message{{Role: llm.Assistant, Content: agent.ThirdOfTheLateReply}}, a.History())
		// Two seconds on the fake clock is as long as the late chunk would take to go out.
		time.Sleep(2 * time.Second)
		require.Equal(t, int64(16_000*2), sent.Load(), "the socket sent more than the first second of the reply, at two bytes a sample")
	})
}

func (s *GatedEdgeSuite) TestALateChunkTheLoopbackGetsAfterACutIsNotCountedAsHeard() {
	synctest.Test(s.T(), func(t *testing.T) {
		var overheard float64
		edge := &cuttingLoopback{Edge: loopback.New(loopback.Options{Published: func(pcm audio.PcmData) { overheard += pcm.DurationMs() }})}
		a, _ := agent.StartLateNativeReply(t, edge)
		defer a.Close()

		edge.cutIn = a.Interrupt
		agent.PublishTheLateChunkAndCut(a)

		require.Equal(t, []llm.Message{{Role: llm.Assistant, Content: agent.ThirdOfTheLateReply}}, a.History())
		require.InDelta(t, 1000, overheard, 0.5, "the other end heard the late chunk after the cut")
	})
}

// fortyWords is forty three-letter words, so each is a fortieth of the reply's audio.
func fortyWords() []string {
	words := make([]string, 40)
	for i := range words {
		words[i] = fmt.Sprintf("w%02d", i+1)
	}
	return words
}

// shortFirstChunk is a first chunk short enough that its publish returns at once.
const shortFirstChunk = 400 * time.Millisecond

// cutDuringALongChunk plays a forty-word reply of 10 s whose first chunk of length first goes out
// (none when first is 0), then waits gap, then publishes the rest, whose publish waits for the
// track. The caller cuts in cutAfter into that wait (a negative cutAfter: right after the publish
// returned), and the reply is settled as cut. It returns what history keeps.
func cutDuringALongChunk(t *testing.T, edge agent.Edge, setCutIn func(func()), first, gap, cutAfter time.Duration) string {
	words := fortyWords()
	a := agent.StartNativeReply(t, edge, strings.Join(words, " "))
	defer a.Close()
	if first > 0 {
		agent.PublishReplyAudio(a, first)
	}
	time.Sleep(gap)
	if cutAfter >= 0 {
		setCutIn(func() { go func() { time.Sleep(cutAfter); a.Interrupt() }() })
	}
	agent.PublishReplyAudio(a, 10*time.Second-first)
	if cutAfter < 0 {
		a.Interrupt()
	}
	agent.SettleCutReply(a, 10_000)
	history := a.History()
	if len(history) == 0 {
		return ""
	}
	return history[0].Content
}

func newGatedSocket(t *testing.T) (*cuttingSocket, func(func())) {
	socket, err := socketedge.New(socketedge.Options{SampleRate: 16_000, Send: func([]byte) error { return nil }})
	require.NoError(t, err)
	require.NoError(t, socket.Join(t.Context()))
	t.Cleanup(func() { _ = socket.Leave() })
	edge := &cuttingSocket{Edge: socket}
	return edge, func(f func()) { edge.cutIn = f }
}

// The track plays a chunk while its publish waits, but not before the cut: a cut 1 s into the
// wait of a 9.6 s chunk, after a 3 s silence, keeps the 1.4 s of the 10 s that could have been
// heard, which is 5 of 40 words. The loopback twin pins the recorded cut instant, since the
// socket's DropSpeech wakes this publish at once.
func (s *GatedEdgeSuite) TestACutDuringTheWaitOfALongChunkOnTheAudioSocketKeepsOnlyWhatCouldHavePlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		kept := cutDuringALongChunk(t, edge, setCutIn, shortFirstChunk, 3*time.Second, time.Second)
		require.Equal(t, strings.Join(fortyWords()[:5], " "), kept)
	})
}

func (s *GatedEdgeSuite) TestACutDuringTheWaitOfALongChunkOnTheLoopbackKeepsOnlyWhatCouldHavePlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := &cuttingLoopback{Edge: loopback.New(loopback.Options{})}
		kept := cutDuringALongChunk(t, edge, func(f func()) { edge.cutIn = f }, shortFirstChunk, 3*time.Second, time.Second)
		require.Equal(t, strings.Join(fortyWords()[:5], " "), kept)
	})
}

// With no silence before the long chunk, the first 1.0 s of the 10 s played: 4 of 40 words.
func (s *GatedEdgeSuite) TestACutDuringTheWaitOfALongChunkWithNoSilenceBeforeItKeepsWhatPlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		kept := cutDuringALongChunk(t, edge, setCutIn, shortFirstChunk, 0, time.Second)
		require.Equal(t, strings.Join(fortyWords()[:4], " "), kept)
	})
}

// A cut after the publish returned leaves the chunk counted in full, as before: the track had
// taken all but the last 0.4 s of it.
func (s *GatedEdgeSuite) TestACutAfterALongChunkIsPublishedKeepsTheWholeReply() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		kept := cutDuringALongChunk(t, edge, setCutIn, shortFirstChunk, 3*time.Second, -1)
		require.Equal(t, strings.Join(fortyWords(), " "), kept)
	})
}

// The socket reports no marks, so the agent counts its first chunk as heard from when it was
// queued: a cut 1 s into the wait of a 10 s first chunk keeps 4 of 40 words.
func (s *GatedEdgeSuite) TestACutDuringTheFirstChunkOnTheAudioSocketKeepsWhatPlayedBeforeIt() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		kept := cutDuringALongChunk(t, edge, setCutIn, 0, 0, time.Second)
		require.Equal(t, strings.Join(fortyWords()[:4], " "), kept)
	})
}

func (s *GatedEdgeSuite) TestACutDuringTheFirstChunkOnTheLoopbackKeepsWhatPlayedBeforeIt() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := &cuttingLoopback{Edge: loopback.New(loopback.Options{})}
		kept := cutDuringALongChunk(t, edge, func(f func()) { edge.cutIn = f }, 0, 0, time.Second)
		require.Equal(t, strings.Join(fortyWords()[:4], " "), kept)
	})
}

// The socket reports no marks, so its first chunk counts as heard from when it was queued, with
// or without a cut during the publish: a cut right after a 10 s first chunk's publish returned
// keeps the 9.6 s that played while the publish waited, which is 38 of 40 words.
func (s *GatedEdgeSuite) TestACutRightAfterALongFirstChunkIsPublishedOnTheAudioSocketKeepsWhatPlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		kept := cutDuringALongChunk(t, edge, setCutIn, 0, 0, -1)
		require.Equal(t, strings.Join(fortyWords()[:38], " "), kept)
	})
}

func (s *GatedEdgeSuite) TestACutRightAfterALongFirstChunkIsPublishedOnTheLoopbackKeepsWhatPlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := &cuttingLoopback{Edge: loopback.New(loopback.Options{})}
		kept := cutDuringALongChunk(t, edge, func(f func()) { edge.cutIn = f }, 0, 0, -1)
		require.Equal(t, strings.Join(fortyWords()[:38], " "), kept)
	})
}

// A first chunk no longer than what the socket holds ahead is taken at once, so the instant it was
// queued is the instant its publish returned: a cut 200 ms into a 400 ms reply keeps half of it.
func (s *GatedEdgeSuite) TestACutWhileAShortFirstChunkPlaysOnTheAudioSocketKeepsWhatPlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, _ := newGatedSocket(t)
		a := agent.StartNativeReply(t, edge, strings.Join(fortyWords(), " "))
		defer a.Close()
		agent.PublishReplyAudio(a, shortFirstChunk)
		time.Sleep(shortFirstChunk / 2)
		a.Interrupt()
		agent.SettleCutReply(a, float64(shortFirstChunk/time.Millisecond))
		require.Equal(t, []llm.Message{{Role: llm.Assistant, Content: strings.Join(fortyWords()[:20], " ")}}, a.History())
	})
}

func waitForInterrupted(t *testing.T, events <-chan agent.Event) agent.Interrupted {
	t.Helper()
	for event := range events {
		if cut, ok := event.(agent.Interrupted); ok {
			return cut
		}
	}
	t.Fatal("events closed before Interrupted arrived")
	return agent.Interrupted{}
}

// On the real audio socket, cutting 300 ms into a 4 s native chunk whose publish is still
// waiting must report ~300 ms in Interrupted.HeardMs and keep history aligned.
func (s *GatedEdgeSuite) TestANativeReplyCutDuringALongChunkOnTheAudioSocketReportsWhatWasHeard() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		a := agent.StartNativeReply(t, edge, strings.Join(fortyWords(), " "))
		defer a.Close()
		events := a.Events()
		setCutIn(func() {
			go func() {
				time.Sleep(300 * time.Millisecond)
				a.Interrupt()
			}()
		})
		agent.PublishReplyAudio(a, 4*time.Second)
		agent.SettleCutReply(a, 4000)

		cut := waitForInterrupted(t, events)
		require.Equal(t, "r1", cut.SynthesisID)
		require.InDelta(t, 300, cut.HeardMs, 1)
		require.Equal(t, []llm.Message{{Role: llm.Assistant, Content: strings.Join(fortyWords()[:3], " ")}}, a.History())
	})
}

// On the real audio socket, cutting 300 ms into a 4 s cascade chunk whose publish is still
// waiting in consumeTTS must report ~300 ms in Interrupted.HeardMs.
func (s *GatedEdgeSuite) TestACascadeReplyCutDuringALongChunkOnTheAudioSocketReportsWhatWasHeard() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, setCutIn := newGatedSocket(t)
		h := agent.StartCascadeReply(t, edge, "Welcome to the clinic today.")
		events := h.Agent.Events()
		setCutIn(func() {
			go func() {
				time.Sleep(300 * time.Millisecond)
				h.Agent.Interrupt()
			}()
		})
		h.SendChunk(4 * time.Second)

		cut := waitForInterrupted(t, events)
		require.Equal(t, h.TurnID, cut.SynthesisID)
		require.InDelta(t, 300, cut.HeardMs, 1)
	})
}

// On the real audio socket (no playout marks), a 4 s first cascade chunk returns after ~3.6 s
// of playout; cutting right after must report the ~3.6 s that already played, not 0 ms.
func (s *GatedEdgeSuite) TestACascadeFirstChunkCutRightAfterPublishOnTheAudioSocketReportsWhatPlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge, _ := newGatedSocket(t)
		h := agent.StartCascadeReply(t, edge, "Welcome to the clinic today.")
		events := h.Agent.Events()
		h.SendChunk(4 * time.Second)
		for event := range events {
			if _, ok := event.(agent.Speaking); ok {
				break
			}
		}
		h.Agent.Interrupt()

		cut := waitForInterrupted(t, events)
		require.Equal(t, h.TurnID, cut.SynthesisID)
		require.InDelta(t, 3600, cut.HeardMs, 40)
	})
}

// On the real loopback edge (no playout marks), a 4 s first cascade chunk returns after ~3.6 s
// of playout; cutting right after must report the ~3.6 s that already played, not 0 ms.
func (s *GatedEdgeSuite) TestACascadeFirstChunkCutRightAfterPublishOnTheLoopbackReportsWhatPlayed() {
	synctest.Test(s.T(), func(t *testing.T) {
		edge := loopback.New(loopback.Options{PlayoutAhead: shortFirstChunk})
		h := agent.StartCascadeReply(t, edge, "Welcome to the clinic today.")
		events := h.Agent.Events()
		h.SendChunk(4 * time.Second)
		for event := range events {
			if _, ok := event.(agent.Speaking); ok {
				break
			}
		}
		h.Agent.Interrupt()

		cut := waitForInterrupted(t, events)
		require.Equal(t, h.TurnID, cut.SynthesisID)
		require.InDelta(t, 3600, cut.HeardMs, 40)
	})
}
