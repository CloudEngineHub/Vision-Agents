package floorcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/performance_benchmark/internal/rtc/audio"
	"github.com/GetStream/Vision-Agents/performance_benchmark/internal/rtc/streamrtc"
	"github.com/GetStream/Vision-Agents/performance_benchmark/internal/rtc/transport"
	"github.com/GetStream/stream-agents-go/agents"
	"github.com/GetStream/stream-agents-go/stream"
)

const (
	voiceRMSThreshold = 0.015
	agentQuietGap     = 700 * time.Millisecond
	agentTurnQuietGap = 1400 * time.Millisecond
	frameDuration     = 20 * time.Millisecond
)

// RunOptions configures a live WebRTC scenario execution.
type RunOptions struct {
	OutDir      string
	Cache       *ClipCache
	WriteMP3    bool
	STTOverride string
	LLMOverride string
	TTSOverride string
	Logger      *slog.Logger
}

// Run executes a single Scenario over real WebRTC against the router pointed to by
// STREAM_ACCELERATION_URL, saves call_stereo.wav, events.jsonl, and report.json under
// OutDir/<scenario.Name>/, and returns the evaluated ScenarioReport.
func Run(ctx context.Context, sc Scenario, opts RunOptions) (ScenarioReport, error) {
	if err := sc.Validate(); err != nil {
		return ScenarioReport{}, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}

	// Pre-resolve every audio clip (and optional simultaneous background talker clip)
	// before joining the call so TTS synthesis latency never skews conversation timing.
	clips := make(map[string][][]int16, len(sc.Steps))
	bgClips := make(map[string][]int16)
	roomClips := make(map[string][]RoomEventSamples)
	for _, step := range sc.Steps {
		if len(step.Segments) > 0 {
			segs := make([][]int16, len(step.Segments))
			for i, seg := range step.Segments {
				voice := seg.Voice
				if voice == "" {
					voice = step.Voice
				}
				samples, err := opts.Cache.Load(ctx, seg.ClipFile, voice, seg.Speak)
				if err != nil {
					return ScenarioReport{}, fmt.Errorf("step %q segment %d: %w", step.ID, i, err)
				}
				segs[i] = samples
			}
			clips[step.ID] = segs
		} else if step.Speak != "" || step.ClipFile != "" {
			samples, err := opts.Cache.Load(ctx, step.ClipFile, step.Voice, step.Speak)
			if err != nil {
				return ScenarioReport{}, fmt.Errorf("step %q: %w", step.ID, err)
			}
			clips[step.ID] = [][]int16{samples}
		}
		if step.Acoustics.BgSpeak != "" || step.Acoustics.BgClipFile != "" {
			bgVoice := firstNonEmpty(step.Acoustics.BgVoice, "bg_female")
			bgSamples, err := opts.Cache.Load(ctx, step.Acoustics.BgClipFile, bgVoice, step.Acoustics.BgSpeak)
			if err != nil {
				return ScenarioReport{}, fmt.Errorf("step %q bg: %w", step.ID, err)
			}
			bgClips[step.ID] = bgSamples
		}
		if len(step.Acoustics.RoomEvents) > 0 {
			evs := make([]RoomEventSamples, len(step.Acoustics.RoomEvents))
			for i, ev := range step.Acoustics.RoomEvents {
				evVoice := firstNonEmpty(ev.Voice, "bg_female")
				samples, err := opts.Cache.Load(ctx, ev.ClipFile, evVoice, ev.Speak)
				if err != nil {
					return ScenarioReport{}, fmt.Errorf("step %q room_event %d: %w", step.ID, i, err)
				}
				db := ev.DB
				if db == 0 {
					db = -12.0
				}
				evs[i] = RoomEventSamples{
					StartFrame: ev.AtMs / 20,
					Samples:    samples,
					Gain:       dbToLinear(db),
				}
			}
			roomClips[step.ID] = evs
		}
	}

	sttTarget := firstNonEmpty(opts.STTOverride, sc.Agent.STT, "en-high-accuracy")
	llmTarget := firstNonEmpty(opts.LLMOverride, sc.Agent.LLM, "deepseek/DeepSeek-V4.1-Flash")
	ttsTarget := firstNonEmpty(opts.TTSOverride, sc.Agent.TTS, "en-low-latency")
	instructions := firstNonEmpty(sc.Agent.Instructions, "You are a warm, natural voice assistant. Keep answers clear and conversational.")
	greeting := firstNonEmpty(sc.Agent.Greeting, "Hey! Ready whenever you are.")

	agentID := fmt.Sprintf("floorcheck-%d", time.Now().UnixNano()%1_000_000)
	ag, err := agents.New(agents.Options{
		Name:         "floorcheck",
		UserID:       agentID,
		Instructions: instructions,
		LLM: stream.Accelerated(stream.Config{
			STT:      sttTarget,
			LLM:      llmTarget,
			TTS:      ttsTarget,
			Greeting: greeting,
			Logger:   logger,
		}),
		Logger: logger,
	})
	if err != nil {
		return ScenarioReport{}, fmt.Errorf("create agent: %w", err)
	}

	t0 := time.Now()
	sess, err := ag.Join(ctx, agents.SessionOptions{Incognito: true})
	if err != nil {
		if ctx.Err() != nil {
			return ScenarioReport{}, fmt.Errorf("agent join: %w", ctx.Err())
		}
		return ScenarioReport{}, fmt.Errorf("agent join failed (check router URL and Stream credentials)")
	}
	defer sess.Close(context.WithoutCancel(ctx))

	var traceMu sync.Mutex
	var events []TraceEvent
	recordEvent := func(ev TraceEvent) {
		traceMu.Lock()
		events = append(events, ev)
		traceMu.Unlock()
	}

	eventsDone := make(chan struct{})
	go func() {
		defer close(eventsDone)
		for ev := range sess.Events() {
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			var decoded struct {
				Kind  string         `json:"Kind"`
				Text  string         `json:"Text"`
				Frame map[string]any `json:"Frame"`
			}
			if err := json.Unmarshal(raw, &decoded); err != nil {
				continue
			}
			recordEvent(TraceEvent{
				AtMs:  time.Since(t0).Milliseconds(),
				Kind:  decoded.Kind,
				Text:  decoded.Text,
				Frame: decoded.Frame,
			})
		}
	}()

	call := sess.Call()
	peer, err := streamrtc.Join(ctx, streamrtc.Options{
		CallType: call.Type,
		CallID:   call.ID,
		UserID:   "floorcheck-caller",
		Logger:   logger,
	})
	if err != nil {
		return ScenarioReport{}, fmt.Errorf("streamrtc join: %w", err)
	}
	defer peer.Close()

	p := &player{
		ctx:     ctx,
		peer:    peer,
		mixer:   NewAcousticMixer(),
		t0:      t0,
		ticker:  time.NewTicker(frameDuration),
		onEvent: recordEvent,
	}
	defer p.ticker.Stop()

	runErr := func() error {
		if !sc.SkipGreetingWait {
			// Wait for greeting to play and finish cleanly.
			if err := p.waitForAgentSpeech(10*time.Second, nil); err != nil {
				return fmt.Errorf("greeting speech: %w", err)
			}
			if err := p.waitForAgentQuiet(10 * time.Second); err != nil {
				return fmt.Errorf("greeting quiet: %w", err)
			}
			if err := p.sendSilence(500 * time.Millisecond); err != nil {
				return fmt.Errorf("post-greeting silence: %w", err)
			}
		}

		for _, step := range sc.Steps {
			if step.WaitAgentQuiet {
				if err := p.waitForAgentQuiet(durationOr(step.MaxWaitMs, 15*time.Second)); err != nil {
					return fmt.Errorf("step %s wait_agent_quiet: %w", step.ID, err)
				}
			}
			if step.AfterAgentSpeechMs > 0 {
				if !p.isSpeaking() {
					if err := p.waitForAgentSpeech(durationOr(step.MaxWaitMs, 12*time.Second), nil); err != nil {
						return fmt.Errorf("step %s after_agent_speech_ms: %w", step.ID, err)
					}
				}
				if err := p.sendSilence(time.Duration(step.AfterAgentSpeechMs) * time.Millisecond); err != nil {
					return fmt.Errorf("step %s after_agent_speech_ms delay: %w", step.ID, err)
				}
			}
			if step.DelayMs > 0 {
				if err := p.sendSilence(time.Duration(step.DelayMs) * time.Millisecond); err != nil {
					return fmt.Errorf("step %s delay: %w", step.ID, err)
				}
			}

			p.mixer.SetAcoustics(step.Acoustics)
			p.mixer.SetBackground(bgClips[step.ID], step.Acoustics.BgDB)
			p.mixer.SetRoomEvents(roomClips[step.ID])
			recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "step_start", Step: step.ID})
			agentWasSpeaking := p.isSpeaking()
			traceMu.Lock()
			speakingEventsBefore := 0
			for _, ev := range events {
				if ev.Kind == "speaking" || ev.Kind == "responded" {
					speakingEventsBefore++
				}
			}
			traceMu.Unlock()
			hasNewReply := func() bool {
				traceMu.Lock()
				defer traceMu.Unlock()
				n := 0
				for _, ev := range events {
					if ev.Kind == "speaking" || ev.Kind == "responded" {
						n++
					}
				}
				return n > speakingEventsBefore
			}

			if step.SilenceMs > 0 {
				if err := p.sendSilence(time.Duration(step.SilenceMs) * time.Millisecond); err != nil {
					return fmt.Errorf("step %s silence: %w", step.ID, err)
				}
			} else if len(step.Segments) > 0 {
				for i, seg := range step.Segments {
					recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "caller_start", Step: step.ID, Text: seg.Speak})
					if err := p.speak(clips[step.ID][i]); err != nil {
						return fmt.Errorf("step %s segment %d speak: %w", step.ID, i, err)
					}
					recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "caller_end", Step: step.ID})
					if seg.PauseAfterMs > 0 {
						if err := p.sendSilence(time.Duration(seg.PauseAfterMs) * time.Millisecond); err != nil {
							return fmt.Errorf("step %s segment %d pause: %w", step.ID, i, err)
						}
					}
				}
			} else {
				recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "caller_start", Step: step.ID, Text: step.Speak})
				if err := p.speak(clips[step.ID][0]); err != nil {
					return fmt.Errorf("step %s speak: %w", step.ID, err)
				}
				recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "caller_end", Step: step.ID})
			}

			if step.WaitResponseAfter {
				var ready func() bool
				if agentWasSpeaking {
					ready = hasNewReply
				}
				if err := p.waitForAgentSpeech(durationOr(step.MaxWaitMs, 12*time.Second), ready); err != nil {
					return fmt.Errorf("step %s wait_response_after: %w", step.ID, err)
				}
			}
			if step.WaitQuietAfter {
				if err := p.waitForAgentQuiet(durationOr(step.MaxWaitMs, 60*time.Second)); err != nil {
					return fmt.Errorf("step %s wait_quiet_after: %w", step.ID, err)
				}
				// Let the router flush the completed turn metrics (floor_checks, roundtrip_ms) before closing the step window.
				if err := p.sendSilence(350 * time.Millisecond); err != nil {
					return fmt.Errorf("step %s post-quiet flush: %w", step.ID, err)
				}
			}
			if step.ObserveAfterMs > 0 {
				if err := p.sendSilence(time.Duration(step.ObserveAfterMs) * time.Millisecond); err != nil {
					return fmt.Errorf("step %s observe_after_ms: %w", step.ID, err)
				}
			}

			recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "step_end", Step: step.ID})
		}

		// Give final turn metrics a brief beat to flush before closing.
		if err := p.sendSilence(600 * time.Millisecond); err != nil {
			return fmt.Errorf("final flush silence: %w", err)
		}
		return nil
	}()

	if p.speaking && !p.lastLoud.IsZero() {
		recordEvent(TraceEvent{AtMs: p.lastLoud.Sub(t0).Milliseconds(), Kind: "agent_audio_stop"})
		p.speaking = false
	}
	if p.droppedInbound > 0 {
		logger.Warn("dropped inbound agent frames due to queue overflow", "dropped", p.droppedInbound)
		recordEvent(TraceEvent{
			AtMs:  time.Since(t0).Milliseconds(),
			Kind:  "inbound_dropped",
			Frame: map[string]any{"dropped": p.droppedInbound},
		})
	}
	if runErr != nil {
		recordEvent(TraceEvent{AtMs: time.Since(t0).Milliseconds(), Kind: "run_error", Text: runErr.Error()})
	}

	_ = sess.Close(context.WithoutCancel(ctx))
	select {
	case <-eventsDone:
	case <-time.After(3 * time.Second):
	}

	traceMu.Lock()
	traceCopy := append([]TraceEvent(nil), events...)
	traceMu.Unlock()

	report := Evaluate(sc, call.ID, traceCopy)

	if opts.OutDir != "" {
		dir := filepath.Join(opts.OutDir, sc.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return report, errors.Join(runErr, err)
		}
		wavPath := filepath.Join(dir, "call_stereo.wav")
		if err := audio.WriteStereoWAV(wavPath, audio.Rate, p.left, p.right); err != nil {
			return report, errors.Join(runErr, fmt.Errorf("write stereo wav: %w", err))
		}
		report.AudioPath = wavPath
		if opts.WriteMP3 {
			mp3Path := filepath.Join(dir, "call_stereo.mp3")
			if err := exec.Command("ffmpeg", "-y", "-i", wavPath, "-b:a", "128k", mp3Path).Run(); err == nil {
				report.AudioPath = mp3Path
			}
		}
		if err := writeTrace(filepath.Join(dir, "events.jsonl"), traceCopy); err != nil {
			return report, errors.Join(runErr, fmt.Errorf("write trace: %w", err))
		}
		if err := writeJSON(filepath.Join(dir, "report.json"), report); err != nil {
			return report, errors.Join(runErr, fmt.Errorf("write report: %w", err))
		}
		if err := writeJSON(filepath.Join(dir, "scenario.json"), sc); err != nil {
			return report, errors.Join(runErr, fmt.Errorf("write scenario snapshot: %w", err))
		}
	}
	return report, runErr
}

type player struct {
	ctx            context.Context
	peer           transport.Media
	mixer          *AcousticMixer
	t0             time.Time
	ticker         *time.Ticker
	onEvent        func(TraceEvent)
	left           []int16
	right          []int16
	inboundQueue   [][]int16
	droppedInbound int
	speaking       bool
	lastLoud       time.Time
}

func (p *player) step(dryCaller []int16) (bool, error) {
	if err := p.ctx.Err(); err != nil {
		return false, err
	}
	select {
	case <-p.ctx.Done():
		return false, p.ctx.Err()
	case <-p.ticker.C:
	}
	mixed := p.mixer.Mix(dryCaller)
	if err := p.peer.Send(mixed); err != nil {
		return false, err
	}
	const maxQueuedInbound = 64
	drainDone := false
	for !drainDone {
		select {
		case af, ok := <-p.peer.Recv():
			if !ok {
				drainDone = true
				continue
			}
			frame := make([]int16, FrameSamples)
			copy(frame, af.PCM)
			if len(p.inboundQueue) < maxQueuedInbound {
				p.inboundQueue = append(p.inboundQueue, frame)
			} else {
				p.droppedInbound++
			}
		default:
			drainDone = true
		}
	}

	var agentFrame []int16
	if len(p.inboundQueue) > 0 {
		agentFrame = p.inboundQueue[0]
		p.inboundQueue = p.inboundQueue[1:]
	} else {
		agentFrame = make([]int16, FrameSamples)
	}

	loud := FrameRMS(agentFrame) > voiceRMSThreshold
	p.mixer.FeedAgent(agentFrame)
	now := time.Now()
	if loud {
		if !p.speaking && p.onEvent != nil {
			p.onEvent(TraceEvent{AtMs: now.Sub(p.t0).Milliseconds(), Kind: "agent_audio_start"})
		}
		p.speaking = true
		p.lastLoud = now
	} else if p.speaking && now.Sub(p.lastLoud) >= agentQuietGap {
		if p.onEvent != nil {
			p.onEvent(TraceEvent{AtMs: p.lastLoud.Sub(p.t0).Milliseconds(), Kind: "agent_audio_stop"})
		}
		p.speaking = false
	}
	p.left = append(p.left, mixed...)
	p.right = append(p.right, agentFrame...)
	return loud, nil
}

func (p *player) isSpeaking() bool { return p.speaking }

func (p *player) sendSilence(d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, err := p.step(nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *player) speak(samples []int16) error {
	for off := 0; off < len(samples); off += FrameSamples {
		end := min(off+FrameSamples, len(samples))
		if _, err := p.step(samples[off:end]); err != nil {
			return err
		}
	}
	return nil
}

func (p *player) waitForAgentSpeech(timeout time.Duration, ready func() bool) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		loud, err := p.step(nil)
		if err != nil {
			return err
		}
		if loud && (ready == nil || ready()) {
			return nil
		}
	}
	return fmt.Errorf("timed out waiting for agent speech after %s", timeout)
}

func (p *player) waitForAgentQuiet(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := p.step(nil); err != nil {
			return err
		}
		if !p.speaking && !p.lastLoud.IsZero() && time.Since(p.lastLoud) >= agentTurnQuietGap {
			return nil
		}
	}
	return fmt.Errorf("timed out waiting for agent quiet after %s", timeout)
}

func writeTrace(path string, events []TraceEvent) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, ev := range events {
		if err := enc.Encode(ev); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

func durationOr(ms int, fallback time.Duration) time.Duration {
	if ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return fallback
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
