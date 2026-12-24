// Package socketedge is a call carried over a websocket: the caller's PCM comes in, and the
// agent's speech goes back out at the rate it would have been heard on a call.
//
// It exists so a conversation can be held by something that is not a browser or a phone,
// such as a benchmark's simulated caller, while everything between hearing and answering
// stays the agent's own: the cadence, the flow controller, the speculation and barge-in.
// The transport is the only thing that changes.
package socketedge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// chunkDuration is how much speech goes out per frame, which is what a call carries per
// packet.
const chunkDuration = 20 * time.Millisecond

// playoutAhead is how much of the agent's speech may be queued before publishing waits.
// A voice provider streams far faster than speech is spoken, and an edge that took a whole
// reply at once would have nothing left to drop when the caller cuts in.
const playoutAhead = 400 * time.Millisecond

// MinSampleRate and MaxSampleRate bound the rate the socket carries: the rates a caller's PCM
// comes in at. 8 kHz is a phone line; 192 kHz is the highest rate a browser's AudioContext or
// a studio interface captures at, with the rates between (Opus's 8, 12, 16, 24 and 48 kHz,
// RFC 6716 section 2, CD's 44.1 kHz, Android's 11.025 kHz) below it. Every frame heard is
// resampled to 16 kHz, and the result grows with the ratio of the two rates, so a rate outside
// the range is refused rather than resampled.
const (
	MinSampleRate = 8_000
	MaxSampleRate = 192_000
)

// ErrLeft is what hearing or publishing more audio returns once the call is over. It is
// agent.ErrCallLeft, which is how the agent tells a caller hanging up from a failure.
var ErrLeft = fmt.Errorf("socketedge: %w", agent.ErrCallLeft)

// ErrNotJoined is what publishing audio returns before the call has been joined.
var ErrNotJoined = errors.New("socketedge: not joined")

type edgeState uint8

const (
	stateCreated edgeState = iota
	stateJoined
	stateClosing
	stateClosed
)

// Options configures an Edge.
type Options struct {
	// SampleRate is the rate the socket carries in both directions, from MinSampleRate to MaxSampleRate.
	// Zero means 16 kHz.
	SampleRate int
	// Caller is who the inbound audio is from.
	Caller stt.Participant
	// Send writes one frame of the agent's speech, as PCM16 mono at SampleRate. It is called
	// from a single goroutine, at the pace the speech is heard.
	Send func(pcm []byte) error
	// Cleared, when set, is told that speech already sent was thrown away, so a client
	// holding a buffer of its own can drop it too.
	Cleared func()
}

// Edge is the call.
type Edge struct {
	rate    int
	caller  stt.Participant
	send    func([]byte) error
	cleared func()
	inbound chan agent.InboundAudio

	mu sync.Mutex
	// queue is speech published and not sent yet, at the socket's rate, unread from queueAt.
	queue   []int16
	queueAt int
	// drained is closed and replaced whenever the queue shrinks, which is what a publisher
	// waiting for room waits on.
	drained chan struct{}
	paused  bool
	state   edgeState

	stop   chan struct{}
	done   chan struct{}
	closed chan struct{}
	// hearing counts the Hear calls between their check of state and their send, which teardown
	// waits out before it closes inbound.
	hearing sync.WaitGroup
}

// New returns an edge that has not been joined. It fails only for a rate outside MinSampleRate to MaxSampleRate.
func New(options Options) (*Edge, error) {
	if options.SampleRate == 0 {
		options.SampleRate = stt.SampleRate
	}
	if options.SampleRate < MinSampleRate || options.SampleRate > MaxSampleRate {
		return nil, fmt.Errorf("socketedge: sample rate %d is not from %d to %d", options.SampleRate, MinSampleRate, MaxSampleRate)
	}
	return &Edge{
		rate:    options.SampleRate,
		caller:  options.Caller,
		send:    options.Send,
		cleared: options.Cleared,
		inbound: make(chan agent.InboundAudio, 64),
		drained: make(chan struct{}),
		state:   stateCreated,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
		closed:  make(chan struct{}),
	}, nil
}

// Join starts sending the agent's speech. An edge is one call: joining it again changes
// nothing, and once left, it is not joined again.
func (e *Edge) Join(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch e.state {
	case stateClosing, stateClosed:
		return ErrLeft
	case stateJoined:
		return nil
	}
	e.state = stateJoined
	goroutine.Go(ctx, e.playout)
	return nil
}

// SampleRate is the rate the socket carries in both directions.
func (e *Edge) SampleRate() int { return e.rate }

// Left reports whether the call has been left.
func (e *Edge) Left() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state == stateClosing || e.state == stateClosed
}

func (e *Edge) Audio() <-chan agent.InboundAudio { return e.inbound }

// PublishAudio queues the agent's speech, and waits while more than playoutAhead of it is
// already waiting to be heard.
func (e *Edge) PublishAudio(pcm audio.PcmData) error { return e.PublishAudioGated(pcm, nil, nil) }

// PublishAudioGated is PublishAudio that drops the chunk when abandoned reports true under the
// queue lock, so a chunk on its way here when the caller cut in is never sent.
func (e *Edge) PublishAudioGated(pcm audio.PcmData, _ agent.PlayoutMarks, abandoned func() bool) error {
	samples := audio.Resample(pcm, e.rate, 1).Samples
	ahead := e.rate * int(playoutAhead/time.Millisecond) / 1000

	e.mu.Lock()
	switch e.state {
	case stateCreated:
		e.mu.Unlock()
		return ErrNotJoined
	case stateClosing, stateClosed:
		e.mu.Unlock()
		return ErrLeft
	}
	if abandoned != nil && abandoned() {
		e.mu.Unlock()
		return nil
	}
	if e.queueAt > 0 && e.queueAt >= len(e.queue)/2 {
		e.queue = e.queue[:copy(e.queue, e.queue[e.queueAt:])]
		e.queueAt = 0
	}
	e.queue = append(e.queue, samples...)
	for len(e.queue)-e.queueAt > ahead {
		drained := e.drained
		e.mu.Unlock()
		select {
		case <-drained:
		case <-e.stop:
			return ErrLeft
		}
		e.mu.Lock()
		if e.state != stateJoined {
			e.mu.Unlock()
			return ErrLeft
		}
	}
	e.mu.Unlock()
	return nil
}

// SpeechPending reports whether speech published is still waiting to be sent.
func (e *Edge) SpeechPending() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queue) > e.queueAt
}

// DropSpeech throws away speech not sent yet, so a caller who cuts in stops the agent within
// a frame.
func (e *Edge) DropSpeech() {
	e.mu.Lock()
	dropped := len(e.queue) > e.queueAt
	e.queue = nil
	e.queueAt = 0
	e.paused = false
	e.signalLocked()
	e.mu.Unlock()
	if dropped && e.cleared != nil {
		e.cleared()
	}
}

// PauseSpeech holds queued frames so outgoing speech stops immediately while keeping unsent
// frames to resume or drop cleanly, satisfying agent.PausablePlayout.
func (e *Edge) PauseSpeech() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state == stateClosing || e.state == stateClosed {
		return
	}
	e.paused = true
}

// ResumeSpeech releases a playout pause so preserved queued speech continues playing,
// satisfying agent.PausablePlayout.
func (e *Edge) ResumeSpeech() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.paused = false
}

// Hear takes one frame of the caller's audio, PCM16 mono at the socket's rate.
func (e *Edge) Hear(raw []byte) error {
	pcm := audio.Resample(audio.FromBytes(raw, e.rate, 1), stt.SampleRate, 1)
	e.mu.Lock()
	if e.state == stateClosing || e.state == stateClosed {
		e.mu.Unlock()
		return ErrLeft
	}
	e.hearing.Add(1)
	e.mu.Unlock()
	defer e.hearing.Done()
	select {
	case e.inbound <- agent.InboundAudio{Participant: e.caller, Audio: pcm}:
		return nil
	case <-e.stop:
		return ErrLeft
	}
}

// Leave hangs up. It waits for the last frame to go out, so nothing is sent after it
// returns, and closes the audio channel, which is what tells the agent the call is over.
func (e *Edge) Leave() error {
	e.mu.Lock()
	if e.state == stateClosing || e.state == stateClosed {
		e.mu.Unlock()
		<-e.closed
		return nil
	}
	joined := e.state == stateJoined
	e.startClosingLocked()
	e.mu.Unlock()

	e.finishClose(joined)
	return nil
}

func (e *Edge) startClosingLocked() {
	e.state = stateClosing
	e.queue = nil
	e.queueAt = 0
	e.paused = false
}

func (e *Edge) finishClose(waitPlayout bool) {
	close(e.stop)
	if waitPlayout {
		<-e.done
	}
	// stop is closed, so a Hear waiting to send is released and none starts again.
	e.hearing.Wait()
	close(e.inbound)

	e.mu.Lock()
	e.state = stateClosed
	e.mu.Unlock()
	close(e.closed)
}

// playout sends a frame of queued speech every chunkDuration, which is the pace a listener
// hears it at.
func (e *Edge) playout() {
	defer close(e.done)
	ticker := time.NewTicker(chunkDuration)
	defer ticker.Stop()
	size := e.rate * int(chunkDuration/time.Millisecond) / 1000
	ahead := e.rate * int(playoutAhead/time.Millisecond) / 1000

	for {
		select {
		case <-e.stop:
			return
		case <-ticker.C:
		}
		e.mu.Lock()
		avail := len(e.queue) - e.queueAt
		if e.paused || avail == 0 {
			e.mu.Unlock()
			continue
		}
		n := min(size, avail)
		raw := audio.PcmData{Samples: e.queue[e.queueAt : e.queueAt+n], SampleRate: e.rate, Channels: 1}.Bytes()
		e.queueAt += n
		if e.queueAt == len(e.queue) {
			if cap(e.queue) > 2*ahead {
				e.queue = nil
			} else {
				e.queue = e.queue[:0]
			}
			e.queueAt = 0
		}
		e.signalLocked()
		e.mu.Unlock()

		if err := e.send(raw); err != nil {
			e.mu.Lock()
			if e.state != stateJoined {
				e.mu.Unlock()
				return
			}
			e.startClosingLocked()
			e.mu.Unlock()
			e.finishClose(false)
			return
		}
	}
}

func (e *Edge) signalLocked() {
	close(e.drained)
	e.drained = make(chan struct{})
}
