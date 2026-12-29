package streamedge

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	webrtcaudio "github.com/GetStream/getstream-go-webrtc/audio"
	"github.com/GetStream/getstream-go-webrtc/track"
	webrtcmedia "github.com/pion/webrtc/v4/pkg/media"
	"github.com/thesyncim/gopus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/echocancel"
)

const (
	// opusSampleRate is the only rate WebRTC carries Opus at.
	opusSampleRate = 48_000
	// opusFrameDuration is the frame size every Opus encoder and decoder handles.
	opusFrameDuration = 20 * time.Millisecond
	// opusComplexity is the encoder's effort. Below 5 CELT skips its pitch prefilter, which
	// is about half of what encoding a voice costs, for a small loss on voiced speech.
	opusComplexity = 4
	// opusNegotiatedChannels is the channel count the published track has to declare. Opus
	// is always offered as two-channel in SDP, and pion refuses to bind a track whose
	// channel count does not match what was negotiated. What goes out is still mono: the
	// payload is opaque to WebRTC.
	opusNegotiatedChannels = 2
	// playoutFrames is how much speech may wait to go out, in frames, and so how far
	// behind the queue the participants can be. A voice provider streams an utterance far
	// faster than it is spoken, so without a bound the whole reply would be queued in a
	// moment and barge-in would arrive too late to stop it. 400 ms is deep enough to
	// absorb a provider's jitter and short enough that stopping still sounds immediate.
	playoutFrames = 20
	// audioLevelSilent and audioLevelSpeaking are the WebRTC audio-level scale, where 0 is
	// loudest and 127 is silence.
	audioLevelSilent   = 127
	audioLevelSpeaking = 20
	// dtxFrameBytes is the most an Opus DTX frame takes: the encoder's way of saying there is
	// nothing to hear, which is not sent.
	dtxFrameBytes = 2
	// silenceRefreshFrames is how often silence still goes out while the agent says nothing:
	// every 400 ms, as Opus's own DTX does, so the far end keeps hearing from the track.
	silenceRefreshFrames = 20
	// silenceLeadFrames is how much silence goes out before the track stops sending. The
	// first silent frame still decodes the tail of the speech before it, and a decoder fills
	// the gap that follows from the last frame it had.
	silenceLeadFrames = 2
	// echoFrameSamples is one Opus frame of the agent's voice as echo cancellation takes it.
	echoFrameSamples = echocancel.SampleRate * int(opusFrameDuration) / int(time.Second)
	// maxOpusPacketBytes is the largest packet Opus can produce.
	maxOpusPacketBytes = 4000
)

// silenceFrame is the canonical Opus silence packet. The track is published for the whole
// call, so something has to go out while the agent has nothing to say. It goes out for
// silenceLeadFrames and then every silenceRefreshFrames; in between the track sends nothing
// and only its timestamps move on, which a decoder plays as silence.
var silenceFrame = []byte{0xf8, 0xff, 0xfe}

// speaker is the agent's voice on the call: PCM in, 20 ms Opus frames out.
//
// track.Local paces its reads off each sample's duration, so NextSample must return
// promptly rather than wait for audio to arrive.
type speaker struct {
	track.BaseSampleProvider

	logger *slog.Logger
	// now is the clock the playout moments are read from.
	now func() time.Time

	mu sync.Mutex
	// drained wakes a writer once the queue is back under the playout bound.
	drained *sync.Cond
	// pulled is set once the track has asked for its first frame. Until it does, nothing
	// written here is going anywhere.
	pulled bool
	// frames are encoded and waiting to be sent, oldest first.
	frames [][]byte
	// head counts the frames that have left the queue, taken by the track or dropped, so a
	// frame keeps its number, head plus its place in the queue, as the ones ahead of it go.
	head uint64
	// dropped counts the frames that left the queue thrown away rather than taken, and peak is
	// the deepest the queue has been since the stats were last read.
	dropped uint64
	peak    int
	// armed are the replies waiting for the track to take the first frame of theirs that is
	// not silence, oldest first.
	armed []armedMark
	// pooled owns the borrowed gopus.Encoder and output packet scratch buffer while an
	// utterance is active, returning ~170 KB of arenas to the pool after silenceRefreshFrames
	// (400 ms) of continuous silence. resampler is created only when a provider sends a
	// non-Opus rate or switches rates mid-utterance.
	pooled       *pooledOpusEncoder
	gopusEnc     *gopus.Encoder
	encRate      int
	frameSamples int
	partial      []int16
	packet       []byte
	resampler    *webrtcaudio.StreamResampler
	// unflushed is set while the encoder may still be holding the tail of an utterance,
	// so it is only pushed out once rather than on every quiet frame.
	unflushed bool
	// quiet counts the frames handed out since the queue last had one.
	quiet    int
	speaking bool
	paused   bool
	closed   bool

	// echo is told of the agent's voice as the track takes it, the reference the call's echo
	// cancellation takes out of what callers send back; nil when the call has none.
	echo *echocancel.Call
	// voice is the speech queued, as echo takes it, from voiceAt on: one frame of it goes with
	// each frame the track takes. toEcho resamples the speech to it as it is written: a
	// band-limited stream resampler, as a reference resampled a chunk at a time, each
	// chunk's length rounded on its own, wanders against its echo by more than AEC3 follows.
	voice   []int16
	voiceAt int
	toEcho  *webrtcaudio.StreamResampler
	// keeping is whether the voice of the utterance going out is kept by resampling ahead of
	// encoding. It is decided as an utterance starts, from whether the call has a line to
	// cancel it from, or somebody who will have one: resampling costs about twice what
	// encoding does, which a call with nobody on a phone has no use for. If a phone caller
	// joins mid-reply, NextSample decodes each outgoing Opus frame into sent via fromOpus
	// for the rest of that utterance.
	keeping bool
	// sent is the voice of the frame the track took last, or silence, and fromOpus decodes an
	// outgoing Opus frame to 16 kHz when a phone caller joins mid-reply. Only the track's
	// goroutine touches either.
	sent     [echoFrameSamples]int16
	fromOpus *gopus.Decoder
}

type echoAction uint8

const (
	echoKeep echoAction = iota
	echoDecode
	echoRelease
)

// armedMark is a reply waiting on the track, with the number of the frame to report it at. The
// frame may not exist yet: the encoder holds back what does not fill a frame, so the first
// audible one can be the next to come out of it.
type armedMark struct {
	marks agent.PlayoutMarks
	seq   uint64
}

// newSpeaker returns a speaker that tells echo of the voice it sends, when echo is not nil.
func newSpeaker(logger *slog.Logger, echo *echocancel.Call) *speaker {
	if logger == nil {
		logger = slog.Default()
	}
	talker := &speaker{logger: logger, now: time.Now, echo: echo}
	if echo != nil {
		// Measure standard resampler leads here rather than under s.mu on the first utterance.
		resamplerLeads()
		talker.toEcho = webrtcaudio.NewStreamResampler(webrtcaudio.FormatS16, echocancel.SampleRate, 1, 0)
	}
	talker.drained = sync.NewCond(&talker.mu)
	return talker
}

// Write queues a chunk of the agent's speech, blocking while the queue is full so the agent
// publishes at the rate the audio is heard rather than as fast as it is synthesised.
func (s *speaker) Write(pcm audio.PcmData) error {
	return s.WriteMarked(pcm, nil)
}

// WriteMarked is Write that also tells marks when the first frame of the chunk was queued and
// when the track took the first one that was not silence. Write returns once the queue is
// back under its bound, which for a chunk longer than the queue is as the track drains all
// but the end of it, so neither moment can be read from the return.
//
// Speech dropped before the track reached it is forgotten along with the report owed for it,
// so abandoned speech is never counted as the start of the reply that follows.
func (s *speaker) WriteMarked(pcm audio.PcmData, marks agent.PlayoutMarks) error {
	return s.WriteGated(pcm, marks, nil)
}

// WriteGated is WriteMarked that checks abandoned under s.mu before encoding or enqueuing,
// dropping the chunk without blocking for room when it was abandoned mid-flight.
func (s *speaker) WriteGated(pcm audio.PcmData, marks agent.PlayoutMarks, abandoned func() bool) error {
	if len(pcm.Samples) == 0 {
		return nil
	}
	if pcm.Channels != 1 {
		return fmt.Errorf("streamedge: audio must be mono, got %d channels", pcm.Channels)
	}
	if pcm.SampleRate <= 0 {
		return fmt.Errorf("streamedge: audio has no sample rate")
	}

	queuedAt, skipped, err := s.queueGated(pcm, marks, abandoned)
	if err != nil || skipped {
		return err
	}
	// Told with the lock released: the marks belong to the turn, and the track must never
	// wait on one.
	if marks != nil && !queuedAt.IsZero() {
		marks.FirstFrameQueued(queuedAt)
	}
	s.waitForRoom()
	return nil
}

// queue encodes a chunk and puts its frames in the queue. It returns when the first of them
// went in, or the zero time when the encoder held all of it back or marks is nil.
func (s *speaker) queue(pcm audio.PcmData, marks agent.PlayoutMarks) (time.Time, error) {
	queuedAt, _, err := s.queueGated(pcm, marks, nil)
	return queuedAt, err
}

// queueGated encodes a chunk and puts its frames in the queue unless abandoned reports true
// under s.mu. It returns when the first frame went in and whether the chunk was skipped.
func (s *speaker) queueGated(pcm audio.PcmData, marks agent.PlayoutMarks, abandoned func() bool) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return time.Time{}, false, fmt.Errorf("streamedge: %w", agent.ErrCallLeft)
	}
	if abandoned != nil && abandoned() {
		return time.Time{}, true, nil
	}
	if s.gopusEnc != nil && !s.paused && len(s.frames) == 0 && !s.unflushed &&
		(encoderRate(pcm.SampleRate) != s.encRate || (s.resampler != nil && pcm.SampleRate == s.encRate)) {
		// Reopen the encoder after an idle gap when the input rate changes so speech encodes natively instead of resampling.
		s.releaseEncoderLocked()
	}
	if s.gopusEnc == nil {
		if err := s.initEncoder(pcm.SampleRate); err != nil {
			return time.Time{}, false, err
		}
	}

	// Nothing queued and nothing held in the encoder: this chunk starts an utterance.
	starting := len(s.frames) == 0 && !s.unflushed

	// A chunk can open with silence, so the first frame to be heard is not always its first.
	// What comes before the first piece with speech in it is encoded on its own, which makes
	// the frame that follows the one to report. The encoder takes audio in whatever pieces it
	// is given, so this does not change what is sent.
	speech := pcm.Samples
	lead := -1
	if marks != nil {
		lead = firstAudible(pcm)
	}
	queued := len(s.frames)
	if lead > 0 {
		packets, err := s.encode(speech[:lead], pcm.SampleRate)
		if err != nil {
			return time.Time{}, false, err
		}
		s.frames = append(s.frames, packets...)
		s.unflushed = true
		speech = speech[lead:]
	}
	seq := s.head + uint64(len(s.frames))
	packets, err := s.encode(speech, pcm.SampleRate)
	if err != nil {
		return time.Time{}, false, err
	}
	s.enqueue(packets)
	s.unflushed = true
	s.queueVoice(pcm, starting)
	if lead >= 0 {
		s.armed = append(s.armed, armedMark{marks: marks, seq: seq})
	}
	if marks == nil || len(s.frames) == queued {
		return time.Time{}, false, nil
	}
	return s.now(), false, nil
}

// queueVoice keeps the speech just queued as echo takes it, starting an utterance when nothing
// was queued before it. The caller must hold the lock.
func (s *speaker) queueVoice(pcm audio.PcmData, starting bool) {
	if s.echo == nil {
		return
	}
	if starting {
		s.keeping = s.echo.Wanted()
		if s.keeping {
			// The resampler holds back the end of what it is given until it has seen what
			// follows. The voice starts that much late, all through the utterance, so a frame
			// taken right after its speech was written never runs short and shifts what follows.
			s.voice = append(s.voice[:0], make([]int16, resamplerLead(pcm.SampleRate))...)
			s.voiceAt = 0
		}
	}
	if !s.keeping {
		return
	}
	resampled, err := s.toEcho.Write(webrtcaudio.FromInt16(pcm.Samples, pcm.SampleRate, 1))
	if err != nil {
		// Only the echo's reference is lost: the speech itself was encoded and goes out.
		s.logger.Debug("could not resample speech for echo cancellation", "error", err)
		return
	}
	s.appendVoice(resampled)
}

// appendVoice adds resampled speech to the voice queued. Compacting only once the read
// cursor reaches half the buffer keeps each write amortized O(1) under s.mu instead of
// copying the whole unread backlog on every chunk. The caller must hold the lock.
func (s *speaker) appendVoice(resampled []webrtcaudio.PCM) {
	if s.voiceAt > 0 && s.voiceAt >= len(s.voice)/2 {
		s.voice = s.voice[:copy(s.voice, s.voice[s.voiceAt:])]
		s.voiceAt = 0
	}
	for _, pcm := range resampled {
		s.voice = append(s.voice, pcm.ToInt16().Int16()...)
	}
}

// resamplerLeads are how many 16 kHz samples a stream resampler holds back, for the rates a
// voice provider sends at. Another rate is measured each time: kept for every rate a stream
// ever came at, the map would have no bound.
var resamplerLeads = sync.OnceValue(func() map[int]int {
	leads := map[int]int{}
	for _, rate := range []int{8_000, 16_000, 22_050, 24_000, 44_100, 48_000} {
		leads[rate] = measureResamplerLead(rate)
	}
	return leads
})

// resamplerLead is how many 16 kHz samples a stream resampler from rate holds back, and one
// more for its rounding.
func resamplerLead(rate int) int {
	if lead, ok := resamplerLeads()[rate]; ok {
		return lead
	}
	return measureResamplerLead(rate)
}

// measureResamplerLead reads resamplerLead off a resampler that is given a second of silence.
func measureResamplerLead(rate int) int {
	probe := webrtcaudio.NewStreamResampler(webrtcaudio.FormatS16, echocancel.SampleRate, 1, 0)
	out, err := probe.Write(webrtcaudio.FromInt16(make([]int16, rate), rate, 1))
	if err != nil {
		return 0
	}
	produced := 0
	for _, pcm := range out {
		produced += pcm.Len()
	}
	return max(0, echocancel.SampleRate-produced) + 1
}

// takeVoice moves the voice of the frame the track is taking into sent, silence for what the
// queue holds none of. The caller must hold the lock.
func (s *speaker) takeVoice() {
	if !s.keeping {
		clear(s.sent[:])
		return
	}
	n := copy(s.sent[:], s.voice[s.voiceAt:])
	clear(s.sent[n:])
	s.voiceAt += n
}

// forgetVoice throws the voice queued away. The caller must hold the lock.
func (s *speaker) forgetVoice() {
	if !s.keeping {
		return
	}
	s.keeping = false
	s.voice, s.voiceAt = s.voice[:0], 0
	// Flushing is also what resets the resampler; its tail belongs to speech never sent.
	_, _ = s.toEcho.Flush()
}

// enqueue puts frames at the back of the queue. The caller must hold the lock.
func (s *speaker) enqueue(packets [][]byte) {
	s.frames = append(s.frames, packets...)
	s.peak = max(s.peak, len(s.frames))
}

// pooledOpusEncoder pairs a gopus.Encoder with its scratch output buffer so silent calls
// return ~170 KB of encoder arenas to the pool between utterances instead of pinning them.
type pooledOpusEncoder struct {
	enc    *gopus.Encoder
	packet []byte
}

var opusEncoderPools = map[int]*sync.Pool{
	8_000:          {},
	12_000:         {},
	16_000:         {},
	24_000:         {},
	opusSampleRate: {},
}

func acquireOpusEncoder(rate int) (*pooledOpusEncoder, error) {
	if pool := opusEncoderPools[rate]; pool != nil {
		if pooled, ok := pool.Get().(*pooledOpusEncoder); ok {
			return pooled, nil
		}
	}
	// Low delay keeps the encoder in CELT, which a voice is coded in at these rates
	// anyway, without the speech or music analysis that picks a mode.
	enc, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  rate,
		Channels:    1,
		Application: gopus.ApplicationLowDelay,
	})
	if err != nil {
		return nil, fmt.Errorf("streamedge: build opus encoder: %w", err)
	}
	if err := enc.SetComplexity(opusComplexity); err != nil {
		return nil, fmt.Errorf("streamedge: set opus complexity: %w", err)
	}
	enc.SetDTX(true)
	return &pooledOpusEncoder{
		enc:    enc,
		packet: make([]byte, maxOpusPacketBytes),
	}, nil
}

func (s *speaker) initEncoder(sampleRate int) error {
	rate := encoderRate(sampleRate)
	pooled, err := acquireOpusEncoder(rate)
	if err != nil {
		return err
	}
	s.pooled = pooled
	s.gopusEnc = pooled.enc
	s.encRate = rate
	s.frameSamples = rate * int(opusFrameDuration) / int(time.Second)
	if cap(s.partial) < s.frameSamples {
		s.partial = make([]int16, 0, s.frameSamples)
	} else {
		s.partial = s.partial[:0]
	}
	s.packet = pooled.packet
	return nil
}

// releaseEncoderLocked resets and returns the Opus encoder to the per-rate pool so idle
// calls do not pin encoder arenas in memory. The caller must hold s.mu.
func (s *speaker) releaseEncoderLocked() {
	if s.pooled == nil {
		return
	}
	s.pooled.enc.Reset()
	if pool := opusEncoderPools[s.encRate]; pool != nil {
		pool.Put(s.pooled)
	}
	s.pooled = nil
	s.gopusEnc = nil
	s.packet = nil
	s.resampler = nil
	s.partial = s.partial[:0]
}

func (s *speaker) encode(samples []int16, sampleRate int) ([][]byte, error) {
	if s.resampler == nil && sampleRate == s.encRate {
		return s.encodeDirect(samples)
	}
	return s.encodeResampled(samples, sampleRate)
}

func (s *speaker) encodeDirect(samples []int16) ([][]byte, error) {
	total := len(s.partial) + len(samples)
	if total < s.frameSamples {
		s.partial = append(s.partial, samples...)
		return nil, nil
	}
	out := make([][]byte, 0, total/s.frameSamples)
	if len(s.partial) > 0 {
		need := s.frameSamples - len(s.partial)
		s.partial = append(s.partial, samples[:need]...)
		samples = samples[need:]
		pkt, err := s.encodeFrame(s.partial)
		if err != nil {
			return nil, err
		}
		out = append(out, pkt)
		s.partial = s.partial[:0]
	}
	for len(samples) >= s.frameSamples {
		pkt, err := s.encodeFrame(samples[:s.frameSamples])
		if err != nil {
			return nil, err
		}
		out = append(out, pkt)
		samples = samples[s.frameSamples:]
	}
	if len(samples) > 0 {
		s.partial = append(s.partial[:0], samples...)
	}
	return out, nil
}

func (s *speaker) encodeResampled(samples []int16, sampleRate int) ([][]byte, error) {
	var out [][]byte
	if s.resampler == nil {
		s.resampler = webrtcaudio.NewStreamResampler(webrtcaudio.FormatS16, s.encRate, 1, s.frameSamples)
		if len(s.partial) > 0 {
			frames, err := s.resampler.Write(webrtcaudio.FromInt16(s.partial, s.encRate, 1))
			s.partial = s.partial[:0]
			if err != nil {
				return nil, fmt.Errorf("streamedge: encode speech: %w", err)
			}
			encoded, err := s.encodeResampledFrames(frames)
			if err != nil {
				return nil, err
			}
			out = append(out, encoded...)
		}
	}
	frames, err := s.resampler.Write(webrtcaudio.FromInt16(samples, sampleRate, 1))
	if err != nil {
		return nil, fmt.Errorf("streamedge: encode speech: %w", err)
	}
	encoded, err := s.encodeResampledFrames(frames)
	if err != nil {
		return nil, err
	}
	return append(out, encoded...), nil
}

func (s *speaker) encodeResampledFrames(frames []webrtcaudio.PCM) ([][]byte, error) {
	if len(frames) == 0 {
		return nil, nil
	}
	out := make([][]byte, 0, len(frames))
	for _, frame := range frames {
		pcm := frame.ToInt16().Int16()
		if len(pcm) < s.frameSamples {
			padded := s.partial[:s.frameSamples]
			n := copy(padded, pcm)
			clear(padded[n:])
			pcm = padded
		}
		pkt, err := s.encodeFrame(pcm)
		if err != nil {
			return nil, err
		}
		out = append(out, pkt)
	}
	return out, nil
}

func (s *speaker) encodeFrame(frame []int16) ([]byte, error) {
	n, err := s.gopusEnc.EncodeInt16(frame, s.packet)
	if err != nil {
		return nil, fmt.Errorf("streamedge: encode speech: %w", err)
	}
	pkt := make([]byte, n)
	copy(pkt, s.packet[:n])
	return pkt, nil
}

// encoderRate is the rate to encode a voice at: its own when Opus takes it, so the speech
// is not resampled first, and 48 kHz otherwise. The RTP clock is 48 kHz whatever the
// encoder ran at, and every decoder plays any of them.
func encoderRate(sampleRate int) int {
	switch sampleRate {
	case 8_000, 12_000, 16_000, 24_000, opusSampleRate:
		return sampleRate
	default:
		return opusSampleRate
	}
}

// waitForRoom blocks while the queue is over its bound.
func (s *speaker) waitForRoom() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.frames) <= playoutFrames || s.closed {
		return
	}
	// Waiting here is normal: it is what paces the agent to the speed of speech, so a chunk
	// that is seconds long is seconds spent here. Waiting much longer than the queue was deep
	// is not, and means the track has stopped taking frames, in which case this speech is
	// sitting in the queue rather than going out.
	waited := time.Now()
	queued := len(s.frames)
	for len(s.frames) > playoutFrames && !s.closed {
		s.drained.Wait()
	}
	elapsed := time.Since(waited)
	if elapsed > time.Duration(queued)*opusFrameDuration+time.Second {
		s.logger.Warn("speech waited to go out, the call was not taking audio",
			"waited", elapsed, "queued", queued, "pulled", s.pulled)
	}
}

// firstAudible is where the first 20 ms piece of speech with anything in it above the noise a
// voice leaves in its pauses begins, in samples, or -1 when there is none.
func firstAudible(pcm audio.PcmData) int {
	piece := max(pcm.SampleRate/int(time.Second/opusFrameDuration), 1)
	for start := 0; start < len(pcm.Samples); start += piece {
		if audio.Audible(pcm.Samples[start:min(start+piece, len(pcm.Samples))]) {
			return start
		}
	}
	return -1
}

// NextSample hands the track one frame, or silence when the agent has nothing to say.
//
// It runs on the track's clock, so it neither allocates nor waits on anything but the queue:
// the report of a reply's first audible frame is made once the lock is released.
func (s *speaker) NextSample(ctx context.Context) (webrtcmedia.Sample, error) {
	if err := ctx.Err(); err != nil {
		return webrtcmedia.Sample{}, err
	}

	sample, marks, at, action := s.next()
	if marks != nil {
		marks.FirstAudiblePulled(at)
	}
	if s.echo != nil {
		switch action {
		case echoDecode:
			s.decodeSent(sample.Data)
		case echoRelease:
			s.fromOpus = nil
		}
		s.echo.Played(s.sent[:])
	}
	return sample, nil
}

// decodeSent decodes one outgoing Opus frame back to 16 kHz mono PCM into sent, for a phone
// caller who joined after the current utterance started without keeping its resampled voice.
// Only the track's goroutine calls it.
func (s *speaker) decodeSent(packet []byte) {
	if s.fromOpus == nil {
		dec, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(echocancel.SampleRate, 1))
		if err != nil {
			s.logger.Debug("could not build mid-reply echo decoder", "error", err)
			return
		}
		s.fromOpus = dec
	}
	n, err := s.fromOpus.DecodeInt16(packet, s.sent[:])
	if err != nil {
		clear(s.sent[:])
		s.logger.Debug("could not decode mid-reply echo frame", "error", err)
		return
	}
	clear(s.sent[n:])
}

// next takes the frame to hand the track, and the reply to report if it is the first audible
// one of a reply whose speech was not dropped since.
func (s *speaker) next() (webrtcmedia.Sample, agent.PlayoutMarks, time.Time, echoAction) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.pulled {
		s.pulled = true
		s.logger.Debug("the call started taking the agent's audio")
	}
	if s.paused {
		return s.silenceSampleLocked(), nil, time.Time{}, echoKeep
	}
	if len(s.frames) == 0 {
		s.flush()
	}
	if len(s.frames) == 0 {
		// The encoder and the resampler are flushed, so what voice is left is no more than
		// the rounding of the frames: it went out with the last of them, and the utterance
		// is over.
		s.voice, s.voiceAt, s.keeping = s.voice[:0], 0, false
		sample := s.silenceSampleLocked()
		// Keep the encoder warm across brief mid-utterance chunk gaps, because releasing on the first empty frame forces a cold restart.
		if s.quiet >= silenceRefreshFrames {
			s.releaseEncoderLocked()
		}
		return sample, nil, time.Time{}, echoRelease
	}
	s.quiet = 0

	frame := s.frames[0]
	if len(frame) <= dtxFrameBytes {
		frame = nil
	}
	// Compact in place so popped packet references are released immediately and the backing
	// array capacity stays stable across long monologues without allocating in NextSample.
	n := copy(s.frames, s.frames[1:])
	s.frames[n] = nil
	s.frames = s.frames[:n]
	s.takeVoice()
	action := echoKeep
	switch {
	case s.keeping:
		action = echoRelease
	case s.echo != nil && !s.echo.Wanted():
		action = echoRelease
	case s.echo != nil && len(frame) > 0:
		action = echoDecode
	}
	seq := s.head
	s.head++
	s.speaking = true
	// A writer waits for the queue to be back under its bound, and waking it any earlier
	// is a wakeup a frame for as long as a long chunk is draining.
	if len(s.frames) <= playoutFrames {
		s.drained.Signal()
	}

	sample := webrtcmedia.Sample{Data: frame, Duration: opusFrameDuration}
	// A report whose frame never came, because the encoder had nothing to give for it, is
	// behind the track by now and is let go rather than left to hold up the ones after it.
	drop := 0
	for drop < len(s.armed) && s.armed[drop].seq < seq {
		drop++
	}
	var marked armedMark
	matched := drop < len(s.armed) && s.armed[drop].seq == seq
	if matched {
		marked = s.armed[drop]
		drop++
	}
	if drop > 0 {
		rem := copy(s.armed, s.armed[drop:])
		clear(s.armed[rem:])
		s.armed = s.armed[:rem]
	}
	if !matched {
		return sample, nil, time.Time{}, action
	}
	return sample, marked.marks, s.now(), action
}

// flush pushes the end of an utterance out of the encoder. The caller must hold the lock.
//
// The encoder holds on to what it cannot fill a frame with, waiting for more audio to take
// its place. That is fine mid-sentence, but at the end of a reply nothing more is coming,
// and without this the tail of every utterance stays in the encoder and the caller hears
// the agent stop short of its final word.
func (s *speaker) flush() {
	if s.gopusEnc == nil || !s.unflushed {
		return
	}
	s.unflushed = false

	var packets [][]byte
	var err error
	if s.resampler != nil {
		var frames []webrtcaudio.PCM
		frames, err = s.resampler.Flush()
		if err == nil {
			packets, err = s.encodeResampledFrames(frames)
		}
	} else if len(s.partial) > 0 {
		padded := s.partial[:s.frameSamples]
		clear(padded[len(s.partial):])
		var pkt []byte
		pkt, err = s.encodeFrame(padded)
		s.partial = s.partial[:0]
		if err == nil {
			packets = [][]byte{pkt}
		}
	}
	if s.keeping {
		if tail, err := s.toEcho.Flush(); err == nil {
			s.appendVoice(tail)
		}
	}
	if err != nil {
		s.logger.Debug("could not flush the end of an utterance", "error", err)
		return
	}
	s.enqueue(packets)
}

// silenceSampleLocked returns the next comfort-silence or DTX sample with no allocations.
// The caller must hold the lock.
func (s *speaker) silenceSampleLocked() webrtcmedia.Sample {
	s.speaking = false
	clear(s.sent[:])
	sample := webrtcmedia.Sample{Duration: opusFrameDuration}
	if s.quiet < silenceLeadFrames || s.quiet%silenceRefreshFrames == 0 {
		sample.Data = silenceFrame
	}
	s.quiet++
	return sample
}

// pause mutes outgoing speech without dropping queued frames or resetting the encoder.
func (s *speaker) pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.paused = true
}

// resume lifts a pause so preserved queued frames resume playing.
func (s *speaker) resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = false
}

// drop throws away speech that has been published but not heard yet, so barge-in stops the
// agent within a frame rather than at the end of what is already queued.
//
// What the encoder is holding is discarded along with the rest: a tail left inside belongs
// to the reply being abandoned, and would otherwise be the first thing heard at the start
// of the next one.
func (s *speaker) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.releaseEncoderLocked()
	s.unflushed = false
	s.paused = false
	s.forgetFramesLocked()
	s.forgetVoice()
	s.speaking = false
	s.drained.Broadcast()
}

// forgetFramesLocked throws away the queue and the reports owed for what was in it. The
// caller holds the lock.
func (s *speaker) forgetFramesLocked() {
	s.dropped += uint64(len(s.frames))
	s.head += uint64(len(s.frames))
	if cap(s.frames) > 2*playoutFrames {
		s.frames = nil
	} else {
		clear(s.frames)
		s.frames = s.frames[:0]
	}
	clear(s.armed)
	s.armed = s.armed[:0]
}

// pending reports whether any of the speech written here is still waiting to go out,
// whether queued as frames or held inside the encoder.
//
// A voice provider streams an utterance far faster than it is spoken, so when it reports an
// utterance finished it has only sent the last of it: up to playoutFrames of the reply is
// still queued here, and closing on that word would throw the tail away.
//
// A track that has never asked for a frame has nothing draining it, so what it holds is
// reported as settled rather than leaving a caller waiting for a queue that cannot move.
func (s *speaker) pending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.pulled {
		return false
	}
	return len(s.frames) > 0 || s.unflushed
}

// stats counts what the queue has done since the speaker was made. Reading it starts the next
// peak from what is queued now.
func (s *speaker) stats() agent.PlayoutStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := agent.PlayoutStats{
		Queued:  s.head + uint64(len(s.frames)),
		Sent:    s.head - s.dropped,
		Dropped: s.dropped,
		Waiting: time.Duration(len(s.frames)) * opusFrameDuration,
		Peak:    time.Duration(s.peak) * opusFrameDuration,
	}
	s.peak = len(s.frames)
	return stats
}

// CurrentAudioLevel is what the SDK puts in the audio-level RTP header extension, which is
// how the other participants' clients know the agent is the one talking.
func (s *speaker) CurrentAudioLevel() uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.speaking {
		return audioLevelSpeaking
	}
	return audioLevelSilent
}

// Close releases the encoder and lets go of anyone waiting to publish.
func (s *speaker) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil
	}
	s.closed = true
	s.paused = false
	s.speaking = false
	s.forgetFramesLocked()
	s.forgetVoice()
	s.drained.Broadcast()
	s.releaseEncoderLocked()
	s.partial = nil
	return nil
}
