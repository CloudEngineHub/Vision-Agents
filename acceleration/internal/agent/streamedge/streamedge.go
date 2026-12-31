// Package streamedge puts an agent in a Stream call.
//
// It is the transport half of internal/agent: everything about credentials, tracks,
// subscriptions and codecs lives here, so the agent itself only ever sees 16 kHz mono PCM
// in and out. Inbound Opus is decoded straight to 16 kHz; outbound PCM is encoded back to
// 48 kHz Opus for the track the agent publishes. Where the call asks for it, the agent's
// voice, as the track takes it, is cancelled out of a caller's decoded audio
// (internal/echocancel) before the agent hears it.
package streamedge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/PiccoloRTC/go/piccolo"
	rtc "github.com/GetStream/getstream-go-webrtc"
	audiortc "github.com/GetStream/getstream-go-webrtc/audio/rtc"
	"github.com/GetStream/getstream-go-webrtc/coordinator"
	"github.com/GetStream/getstream-go-webrtc/coordinator/models"
	"github.com/GetStream/getstream-go-webrtc/pc"
	"github.com/GetStream/getstream-go-webrtc/track"
	getstream "github.com/GetStream/getstream-go/v5"
	sfu_events "github.com/GetStream/protocol/protobuf/video/sfu/event"
	sfu_models "github.com/GetStream/protocol/protobuf/video/sfu/models"
	"github.com/google/uuid"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/echocancel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/emit"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// defaultCallType is the call type an agent joins under.
const defaultCallType = "agent"

// audioBuffer is how many chunks of inbound speech may queue before the decoder is made to
// wait. A chunk is 20 ms, so this is a fifth of a second of slack.
const audioBuffer = 10

// attendanceBuffer is how many arrivals and departures may queue. Generous relative to what
// a call sees, because these are delivered on the signalling goroutine: a full channel there
// would hold up every other event the SFU is trying to report.
const attendanceBuffer = 32

// keysBuffer is how many keys may queue. A full queue drops the key, since the coordinator's
// event goroutine must not wait on an agent that does not read keys.
const keysBuffer = 32

// Options configures an Edge. The credentials are whoever builds the edge's to give: the
// router gives the identity of the Stream app the session is pinned to, and nothing is read
// from the environment, which would make every call the deployment's.
type Options struct {
	// CallID is the call to join.
	CallID string
	// CallType defaults to "agent".
	CallType string
	// User is the identity the agent joins as.
	User User

	// APIKey is the app's key.
	APIKey string
	// APISecret mints the agent's token, which is why a server-side agent needs no token
	// of its own.
	APISecret string
	// UserToken is a fixed token used in preference to a secret.
	UserToken string
	// BaseURL is the Stream API the app is reached at, and HTTPClient what reaches it.
	// Empty leaves both to the SDK.
	BaseURL    string
	HTTPClient *http.Client

	Logger *slog.Logger

	// EchoCancellation, when set, takes the agent's voice out of what the participants it
	// names send back, before the agent hears them. Nil cancels nobody's.
	EchoCancellation *EchoCancellation
	// Keypad has the edge listen for the keys pressed in the call. With the keypad off, the edge hears
	// no key.
	Keypad bool
	// Transport selects WebRTC, Piccolo, or auto (Piccolo with WebRTC fallback). Empty defaults to WebRTC.
	Transport Transport

	// clientOptions are the SDK's, for a test to point the client at a coordinator of its own.
	clientOptions    []rtc.Option
	piccoloConnector piccolo.Connector
}

// EchoCancellation is whose audio has the agent's voice taken out of it, and how.
type EchoCancellation struct {
	Config echocancel.Config
	// From says, by user id, whose audio comes over a line that may send the agent's voice
	// back. A browser or an app cancels its own echo, and cancelling it again only costs.
	From func(userID string) bool
}

// User is who the agent is in the call.
type User struct {
	ID   string
	Name string
}

// Edge is an agent's place in a Stream call. It satisfies agent.Edge.
type Edge struct {
	options Options
	logger  *slog.Logger

	// inbound carries every participant's speech, already decoded to what the
	// speech-to-text providers accept.
	inbound *emit.Emitter[agent.InboundAudio]
	// attending carries who comes and goes, which is how an agent that did not start the
	// call knows somebody is there to talk to.
	attending *emit.Emitter[agent.Attendance]
	speaker   *speaker
	// echo cancels the agent's voice out of the lines EchoCancellation names; nil when off.
	echo *echocancel.Call
	// quality counts the session's media on the agent's leg, observed once when it leaves.
	quality *mediaQuality
	// keys carries the keys a person on the phone presses.
	keys *emit.Emitter[agent.KeyPress]

	client *rtc.Client
	call   *rtc.Call
	pcall  *piccolo.Call
	// ctx is the context of the call that Join got. The goroutines that decode the audio
	// of a participant start under it.
	ctx context.Context

	mu sync.Mutex
	// listening holds what stops the decoding of each subscribed track, so a track that
	// goes away stops being decoded.
	listening           map[string]chan struct{}
	piccoloRosterMu     sync.Mutex
	piccoloReady        bool
	piccoloSFU          agent.SFU
	piccoloPumpDone     chan struct{}
	piccoloTracks       map[piccoloTrackKey]*piccoloTrack
	piccoloParticipants map[string]piccoloParticipant
	piccoloByPID        map[uint32]stt.Participant
	// present are the sessions reported as in the call, with the name they were reported
	// under, so one announced both by joining and by publishing arrives once.
	present     map[string]string
	unregisters []func()
	left        bool
	// people are the participants reported in the call, by session id. A key event names only
	// the user who pressed it, so the edge looks the participant up here.
	people map[string]stt.Participant
	// hungUp are the users seen leaving with no session left in the call, by user id. A key
	// from one of them comes after they left, and is not heard.
	hungUp map[string]bool
	// droppedKey is whether a key was dropped on a full queue. Only the first drop is logged.
	droppedKey bool

	leaveOnce sync.Once
	leftDone  chan struct{}
}

// New validates the options and returns an Edge. It connects nothing; Join does that.
func New(options Options) (*Edge, error) {
	if options.CallID == "" {
		return nil, stack.Wrap(errors.New("streamedge: a call id is required"))
	}
	if options.User.ID == "" {
		return nil, stack.Wrap(errors.New("streamedge: a user id is required"))
	}
	if options.CallType == "" {
		options.CallType = defaultCallType
	}
	if options.APIKey == "" {
		return nil, stack.Wrap(errors.New("streamedge: an api key is required"))
	}
	if options.APISecret == "" && options.UserToken == "" {
		return nil, stack.Wrap(errors.New("streamedge: a secret or a user token is required"))
	}
	if err := ValidateTransport(options.Transport); err != nil {
		return nil, err
	}
	if options.Transport == "" {
		options.Transport = TransportWebRTC
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}

	var echo *echocancel.Call
	if options.EchoCancellation != nil {
		if options.EchoCancellation.From == nil {
			return nil, stack.Wrap(errors.New("streamedge: echo cancellation needs to say whose audio it is from"))
		}
		var err error
		if echo, err = echocancel.NewCall(options.EchoCancellation.Config); err != nil {
			return nil, err
		}
	}

	return &Edge{
		options:   options,
		logger:    options.Logger.With("call", options.CallType+":"+options.CallID),
		inbound:   emit.New[agent.InboundAudio](audioBuffer),
		attending: emit.New[agent.Attendance](attendanceBuffer),
		keys:      emit.New[agent.KeyPress](keysBuffer),
		speaker:   newSpeaker(options.Logger, echo),
		echo:      echo,
		quality:   newMediaQuality(),
		listening: map[string]chan struct{}{},
		present:   map[string]string{},
		people:    map[string]stt.Participant{},
		hungUp:    map[string]bool{},
		leftDone:  make(chan struct{}),
	}, nil
}

// publisherPeer publishes without the SFU's TURN servers. The router reaches the SFU directly,
// as its subscriber already does with no ICE servers at all, so a relay was never chosen,
// yet each agent allocated and refreshed one per TURN address. An empty list, not nil:
// nil is what has the SDK fill in the SFU's.
var publisherPeer = pc.PeerConfig{Config: webrtc.Configuration{ICEServers: []webrtc.ICEServer{}}}

// Join connects, joins the call with the agent's audio track, and watches who is in it.
// The SFU auto-subscribes every participant to audio tracks on both the fast and legacy
// join flows, so no separate subscription RPC is needed.
func (e *Edge) Join(ctx context.Context) error {
	e.ctx = ctx
	switch e.options.Transport {
	case TransportPiccolo:
		return e.joinPiccolo(ctx)
	case TransportAuto:
		err := e.joinPiccolo(ctx)
		if err == nil || errors.Is(err, agent.ErrNoVideo) || errors.Is(err, errEdgeLeft) || ctx.Err() != nil {
			return err
		}
		e.logger.Warn("piccolo join failed, falling back to webrtc", "error", err)
		return e.joinWebRTC(ctx)
	default:
		return e.joinWebRTC(ctx)
	}
}

func (e *Edge) joinWebRTC(ctx context.Context) error {
	started := time.Now()
	// The voice track is built before the join, so the SDK's fast join publishes it in
	// the same round trip that joins (FastJoin carries the publisher offer).
	info, voice, err := e.voice()
	if err != nil {
		return err
	}
	client, err := e.connect()
	if err != nil {
		return err
	}

	// Kept off the edge until the join succeeds: leaving a call that never connected panics
	// in the SDK, which has no signaling client yet to report its stats through.
	call := client.Call(e.options.CallType, e.options.CallID)
	// Registered before the join, so a key pressed while the agent joins is heard.
	unhearKeys := e.listenForKeys(call)
	signalingStarted := time.Now()
	joined, err := e.joinCall(ctx, call, info, voice)
	if err != nil {
		unhearKeys()
		// Close the SDK client now so a failed join does not leak its reconnecting
		// coordinator websocket if the caller does not call Leave.
		_ = client.Close()
		return err
	}
	e.client = client
	e.call = call
	e.mu.Lock()
	e.unregisters = append(e.unregisters, unhearKeys)
	e.mu.Unlock()
	signalingMs := float64(time.Since(signalingStarted).Microseconds()) / 1000

	// Registered before the people already here are reported, so somebody arriving during
	// this is reported once rather than not at all.
	e.watchAttendance()
	e.reportPresent(joined.GetCallState())

	flow := call.JoinFlow()
	e.logger.Info("call connection timing", "signaling_ms", signalingMs,
		"flow", flow,
		"join_ms", float64(time.Since(started).Microseconds())/1000)
	if flow != rtc.JoinFlowFast {
		// The SDK falls back to the legacy join without failing it, so this is the only word of it.
		e.logger.Warn("joined without the fast join, fell back to legacy", "flow", flow)
	}
	goroutine.Go(ctx, func() { e.reportICE(ctx, started) })

	e.logger.Info("joined the call",
		"user", e.options.User.ID, "session", e.call.SessionID.Load())
	sfu := e.SFU()
	e.logger.Info("joined an sfu", "sfu_edge", sfu.Edge, "sfu_host", sfu.Host)
	goroutine.Go(ctx, func() {
		watchSFU(e.SFU, sfuCheckEvery, e.leftDone, func(was, now agent.SFU) {
			e.logger.Info("moved to another sfu",
				"was_sfu_edge", was.Edge, "sfu_edge", now.Edge, "sfu_host", now.Host)
		})
	})
	return nil
}

// joinCall signals the join of call. A refusal for an account or a server that runs no video
// is also agent.ErrNoVideo.
func (e *Edge) joinCall(ctx context.Context, call *rtc.Call, info *sfu_models.TrackInfo, voice webrtc.TrackLocal) (*sfu_events.JoinResponse, error) {
	joined, err := call.Join(ctx,
		rtc.WithJoinFlow(rtc.JoinFlowFast),
		// Published in the join: with the fast flow the publisher offer rides FastJoin; a
		// legacy fallback adds it right after the join.
		rtc.WithTrack(info, voice),
		// Audio of whoever is already speaking, or starts to, reaches the agent through
		// these slots without waiting for a subscription round trip or a renegotiation.
		rtc.WithAudioReceiveSlots(audioReceiveSlots),
		rtc.WithOnTrack(rtc.SubscriberFunc(func(remote rtc.OnTrackReceived) {
			e.listen(remote)
		})), rtc.WithPublisherPeerConfiguration(publisherPeer))
	if err != nil {
		return nil, e.joinErr(err)
	}
	return joined, nil
}

func (e *Edge) joinErr(err error) error {
	if videoOff(err) {
		err = noVideo{err}
	}
	return stack.Wrap(fmt.Errorf("streamedge: join %s:%s: %w", e.options.CallType, e.options.CallID, err))
}

// codeNotAllowed is the code Stream refuses a video request with when the customer's account
// has Video off or the server its app is on runs none: 17, Not Allowed
// (https://getstream.io/docs/platform/api-error-codes/). The code alone is not enough: Stream
// answers 17 to a join a call type's permissions refuse, or to a single-use call that has
// ended, as well.
const codeNotAllowed = 17

// noVideoMessages are Stream's words for the two refusals, inside a message that names the
// request first: JoinCall failed with error: "video is not enabled on this server".
var noVideoMessages = []string{"video is not enabled for your account", "video is not enabled on this server"}

// videoOff reports whether err is Stream refusing a join because the customer's account or
// its app's server runs no video.
func videoOff(err error) bool {
	refused, ok := errors.AsType[*coordinator.Error](err)
	return ok && refused.Code == codeNotAllowed && slices.ContainsFunc(noVideoMessages, func(words string) bool {
		return strings.Contains(refused.Message, words)
	})
}

// noVideo is the error when Stream does not let the agent join the call, because Stream Video is
// not enabled for the account or for the server. Its text is the text of the Stream error, for
// the log. errors.Is finds agent.ErrNoVideo in it.
type noVideo struct{ error }

func (noVideo) Is(target error) bool { return target == agent.ErrNoVideo }

func (n noVideo) Unwrap() error { return n.error }

// SFU is the SFU the call is on now, satisfying agent.SFUReporter. It is zero before the join.
func (e *Edge) SFU() agent.SFU {
	if e.call != nil {
		return sfuOf(e.call.GetState())
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.piccoloSFU
}

// Audio carries what the participants said, as 16 kHz mono PCM.
func (e *Edge) Audio() <-chan agent.InboundAudio { return e.inbound.Events() }

// Attendance reports who comes and goes, satisfying agent.Roster.
func (e *Edge) Attendance() <-chan agent.Attendance { return e.attending.Events() }

// Keys carries each key a person on the phone presses. It satisfies agent.Keypad.
func (e *Edge) Keys() <-chan agent.KeyPress { return e.keys.Events() }

// PublishAudio sends a chunk of the agent's speech to the call.
func (e *Edge) PublishAudio(pcm audio.PcmData) error { return e.speaker.Write(pcm) }

// PublishAudioMarked sends a chunk of speech like PublishAudio, and tells marks when its first
// frame was queued and when the call took the first one that was not silence, satisfying
// agent.MarkedPlayout.
func (e *Edge) PublishAudioMarked(pcm audio.PcmData, marks agent.PlayoutMarks) error {
	return e.speaker.WriteMarked(pcm, marks)
}

// PublishAudioGated sends a chunk like PublishAudioMarked, dropping it under the speaker
// queue lock if abandoned reports true so a chunk mid-flight across DropSpeech cannot leak
// onto the WebRTC track after an interruption.
func (e *Edge) PublishAudioGated(pcm audio.PcmData, marks agent.PlayoutMarks, abandoned func() bool) error {
	return e.speaker.WriteGated(pcm, marks, abandoned)
}

// SpeechPending reports whether published speech is still waiting to go out, satisfying
// agent.Playout.
func (e *Edge) SpeechPending() bool { return e.speaker.pending() }

// DropSpeech throws away published speech that has not been heard yet, satisfying
// agent.Playout.
func (e *Edge) DropSpeech() { e.speaker.drop() }

// PauseSpeech mutes outgoing audio without throwing away queued frames, satisfying
// agent.PausablePlayout.
func (e *Edge) PauseSpeech() { e.speaker.pause() }

// ResumeSpeech resumes sending queued frames after PauseSpeech, satisfying
// agent.PausablePlayout.
func (e *Edge) ResumeSpeech() { e.speaker.resume() }

// PlayoutStats counts what the outgoing queue has done with the agent's speech, satisfying
// agent.PlayoutCounter.
func (e *Edge) PlayoutStats() agent.PlayoutStats { return e.speaker.stats() }

// Leave releases the call. It is safe to call more than once.
func (e *Edge) Leave() error {
	var err error
	e.leaveOnce.Do(func() { err = e.leave() })
	return err
}

// Call exposes the underlying call, so a caller can reach the SDK's own features.
func (e *Edge) Call() *rtc.Call { return e.call }

func (e *Edge) leave() error {
	close(e.leftDone)
	e.mu.Lock()
	e.left = true
	e.piccoloReady = false
	unregisters := e.unregisters
	e.unregisters = nil
	pumpDone := e.piccoloPumpDone
	e.piccoloPumpDone = nil
	pcall := e.pcall
	tracks := e.stopPiccoloTracksLocked()
	for _, stop := range e.listening {
		close(stop)
	}
	e.listening = map[string]chan struct{}{}
	e.mu.Unlock()

	for _, tr := range tracks {
		tr.src.close()
	}
	for _, unregister := range unregisters {
		unregister()
	}
	e.inbound.Close()
	e.attending.Close()
	e.keys.Close()
	if pumpDone != nil {
		<-pumpDone
	}

	// Read before the call is left, while the outgoing connection still holds its ICE totals.
	var publisher *webrtc.PeerConnection
	if e.call != nil {
		publisher = e.call.PublisherPC()
	}
	e.quality.summary(iceRoundTrip(publisher)).observe(e.logger)

	var failures []error
	if err := e.speaker.Close(); err != nil {
		failures = append(failures, err)
	}
	if pcall != nil {
		leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(e.ctx), piccoloLeaveTimeout)
		if err := pcall.Leave(leaveCtx); err != nil {
			failures = append(failures, fmt.Errorf("streamedge: leave: %w", err))
		}
		cancel()
	}
	if e.call != nil {
		if err := e.call.Leave("the agent finished"); err != nil {
			failures = append(failures, fmt.Errorf("streamedge: leave: %w", err))
		}
	}
	if e.client != nil {
		e.client.Close()
	}
	return errors.Join(failures...)
}

// iceTimeout is how long the agent's outgoing (publisher) connection is given to come up.
var iceTimeout = 30 * time.Second

// reportICE observes the two peer connections without replacing the SDK's own ICE
// callbacks. Sampling adds at most 20 ms to the reported connection time. The publisher's is
// the end of the session's start-up (agent.Startup), the connection the agent is heard on.
func (e *Edge) reportICE(ctx context.Context, started time.Time) {
	startup := agent.StartupOf(ctx)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(iceTimeout)
	defer timeout.Stop()
	timeoutCh := timeout.C
	var publisherMs, subscriberMs float64
	for {
		if pc := e.call.PublisherPC(); pc != nil && publisherMs == 0 && iceConnected(pc.ICEConnectionState()) {
			connected := time.Now()
			startup.Connected(connected)
			publisherMs = float64(connected.Sub(started).Microseconds()) / 1000
			e.logger.Info("ice connection timing", "peer", "publisher", "connected_ms", publisherMs)
			timeout.Stop()
			timeoutCh = nil
		}
		if pc := e.call.SubscriberPC(); pc != nil && subscriberMs == 0 && iceConnected(pc.ICEConnectionState()) {
			subscriberMs = float64(time.Since(started).Microseconds()) / 1000
			e.logger.Info("ice connection timing", "peer", "subscriber", "connected_ms", subscriberMs)
		}
		if publisherMs > 0 && subscriberMs > 0 {
			return
		}
		select {
		case <-ticker.C:
		case <-timeoutCh:
			startup.TimedOut()
			e.logger.Warn("publisher ice connection did not complete")
			return
		case <-ctx.Done():
			return
		case <-e.leftDone:
			return
		}
	}
}

func iceConnected(state webrtc.ICEConnectionState) bool {
	return state == webrtc.ICEConnectionStateConnected || state == webrtc.ICEConnectionStateCompleted
}

// connect builds the SDK client, preferring a token over a secret.
//
// The coordinator websocket stays on even though the agent reads none of its events: it is
// what registers the agent as a user, and the coordinator refuses to let a user it has never
// seen join a call.
func (e *Edge) connect() (*rtc.Client, error) {
	user := rtc.User{ID: e.options.User.ID, Name: e.options.User.Name}
	if user.Name == "" {
		user.Name = user.ID
	}

	if e.options.UserToken != "" {
		var options []rtc.Option
		if e.options.BaseURL != "" {
			options = append(options, coordinatorAt(e.options.BaseURL))
		}
		client, err := rtc.NewClient(e.options.APIKey, user, rtc.StaticToken(e.options.UserToken),
			append(options, e.options.clientOptions...)...)
		if err != nil {
			return nil, stack.Wrap(fmt.Errorf("streamedge: connect: %w", err))
		}
		return client, nil
	}

	options := []rtc.ClientOption{rtc.WithUser(user)}
	if e.options.BaseURL != "" {
		options = append(options, getstream.WithBaseUrl(e.options.BaseURL), coordinatorAt(e.options.BaseURL))
	}
	if e.options.HTTPClient != nil {
		options = append(options, getstream.WithHTTPClient(e.options.HTTPClient))
	}
	client, err := rtc.NewRTCClient(e.options.APIKey, e.options.APISecret, options...)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("streamedge: connect: %w", err))
	}
	return client, nil
}

// coordinatorAt sends the client's joins and its websocket to the Stream API at baseURL, since
// the SDK's coordinator has an address of its own that getstream.WithBaseUrl does not change.
func coordinatorAt(baseURL string) rtc.Option {
	return rtc.WithCoordinatorOptions(coordinator.ApiURL(baseURL), coordinator.WithWsURL(websocketURL(baseURL)))
}

// websocketURL is the coordinator websocket of the Stream API at baseURL. A local backend
// serves REST on port 3030 and its websocket on 8800; a hosted one serves both on one address.
func websocketURL(baseURL string) string {
	address := "ws" + strings.TrimPrefix(baseURL, "http")
	if host, local := strings.CutSuffix(address, ":3030"); local {
		address = host + ":8800"
	}
	return address + "/api/v2/connect"
}

// audioReceiveSlots is how many audio receive slots the agent asks for at join: one per
// person it is likely to hear first (a caller, maybe a second one). More slots cost
// m-lines in the subscriber offer; later audio still arrives by renegotiation.
const audioReceiveSlots = 2

// voice is the agent's Opus track, published by the join. The track starts pulling
// frames from the speaker as soon as the transceiver is bound.
func (e *Edge) voice() (*sfu_models.TrackInfo, webrtc.TrackLocal, error) {
	info := &sfu_models.TrackInfo{
		TrackId:   uuid.NewString(),
		TrackType: sfu_models.TrackType_TRACK_TYPE_AUDIO,
	}
	voice, err := e.voiceTrack(info)
	if err != nil {
		return nil, nil, err
	}
	return info, voice, nil
}

// voiceTrack is the agent's Opus track, with the SFU's reports on it counted.
func (e *Edge) voiceTrack(info *sfu_models.TrackInfo) (*track.Local, error) {
	var voice *track.Local
	// Replaces the SDK's default handler, which asks a video provider for key frames: the
	// speaker publishes audio, which has none.
	reports := track.WithRTCPHandler(func(_ track.SampleProvider, packet rtcp.Packet) error {
		e.quality.reported(packet, uint32(voice.SSRC()))
		return nil
	})
	voice, err := track.NewAudioTrack(info, e.speaker, webrtc.RTPCodecCapability{
		MimeType:  webrtc.MimeTypeOpus,
		ClockRate: opusSampleRate,
		Channels:  opusNegotiatedChannels,
	}, reports)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("streamedge: build audio track: %w", err))
	}
	return voice, nil
}

// listen decodes one participant's track into the audio the agent listens to. Reading the
// track is also what pulls media through the receiver, so a track nobody reads is a track
// that never arrives.
func (e *Edge) listen(remote rtc.OnTrackReceived) {
	if remote.TrackType != sfu_models.TrackType_TRACK_TYPE_AUDIO {
		return
	}
	// Subscribing skips the agent's own user, but the SFU forwards what it forwards. A
	// second instance of the same agent left behind in the call arrives here and is heard
	// as a caller, and the two then answer each other until nobody else can get a word in.
	if string(remote.ParticipantID.UserID) == e.options.User.ID {
		e.logger.Warn("another instance of this agent is in the call, ignoring it",
			"user", e.options.User.ID, "session", string(remote.ParticipantID.SessionID))
		return
	}

	participant := stt.Participant{
		ID:     string(remote.ParticipantID.SessionID),
		UserID: string(remote.ParticipantID.UserID),
	}
	if remote.Participant != nil {
		participant.Name = remote.Participant.Name
	}

	codec := remote.Track.Codec().RTPCodecCapability
	stream := e.quality.inbound(remote.Track, codec.ClockRate)
	reader, err := newInboundReader(stream, codec)
	if err != nil {
		e.logger.Error("could not decode a participant's audio",
			"participant", participant.UserID, "error", err)
		return
	}

	trackID := remote.Track.ID()
	stop := make(chan struct{})
	e.mu.Lock()
	if e.left {
		e.mu.Unlock()
		return
	}
	if previous, ok := e.listening[trackID]; ok {
		close(previous)
	}
	e.listening[trackID] = stop
	e.mu.Unlock()
	e.quality.listening(stream)

	e.logger.Debug("listening to a participant", "participant", participant.UserID)
	goroutine.Go(e.ctx, func() {
		defer func() {
			e.mu.Lock()
			if e.listening[trackID] == stop {
				delete(e.listening, trackID)
			}
			e.mu.Unlock()
		}()
		e.hearFrames(reader, stream, participant, stop)
	})
}

// hear hands one participant's decoded audio to the agent until the track ends or stop is
// closed.
func (e *Edge) hear(reader *audiortc.TrackReader, stream *inboundStream, participant stt.Participant,
	stop <-chan struct{}) {
	e.hearFrames(&trackReaderAdapter{reader: reader}, stream, participant, stop)
}

func (e *Edge) hearFrames(reader inboundFrameReader, stream *inboundStream, participant stt.Participant,
	stop <-chan struct{}) {
	defer reader.Close()
	defer e.quality.stopped(stream)
	line := e.echoLine(participant)
	if line != nil {
		done := make(chan struct{})
		defer func() {
			close(done)
			metrics := line.Close()
			e.logger.Info("stopped cancelling echo", "participant", participant.UserID,
				"erl_db", metrics.ERL, "erle_db", metrics.ERLE, "echo_delay", metrics.Delay)
		}()
		// The reader is only let go of once its next frame arrives, which a track replaced
		// by another may never send: the line stops taking the agent's voice at once.
		goroutine.Go(e.ctx, func() {
			select {
			case <-stop:
				line.Detach()
			case <-done:
			}
		})
	}
	// next is where in the track the next frame starts, by the audio handed over so far:
	// the reader times the first frame at zero.
	var next time.Duration
	for {
		frame, err := reader.readFrame()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				e.logger.Debug("stopped hearing a participant", "participant", participant.UserID, "error", err)
			}
			return
		}
		stream.decoded()
		select {
		case <-stop:
			return
		default:
		}
		samples := frame.samples
		if line != nil {
			// The reader fills in lost packets only up to a point, and none at all where the
			// phone sent nothing for a while (Opus DTX), whose timestamps move on regardless.
			// The agent's voice went on going out, so the line steps over what is missing.
			// The timeline runs on what was handed over, not on each frame's own stamp:
			// packets stamped a little late, or a concealed frame stamped a frame early, even
			// out against the frames after them rather than each adding silence. Only a whole
			// frame or more of missing time is stepped over, and only a jump of a second or
			// more, past anything a line holds, starts the timeline again.
			switch gap := frame.pts - next; {
			case gap >= time.Second || gap <= -time.Second:
				if gap > 0 {
					line.Missed(gap)
				}
				next = frame.pts
			case gap >= echocancel.FrameDuration:
				missed := (gap + echocancel.FrameDuration/2).Truncate(echocancel.FrameDuration)
				line.Missed(missed)
				next += missed
			}
			next += frame.duration
			// A call's 20 ms packets are whole frames and come back at once; anything else
			// waits for the rest of its last frame.
			if samples = line.Clean(samples); len(samples) == 0 {
				continue
			}
		} else if frame.borrowed {
			owned := make([]int16, len(samples))
			copy(owned, samples)
			samples = owned
		}
		e.inbound.Send(agent.InboundAudio{
			Participant: participant,
			Audio: audio.PcmData{
				Samples:    samples,
				SampleRate: stt.SampleRate,
				Channels:   1,
			},
		})
	}
}

// HearsKeys reports whether the edge listens for the keys pressed in the call.
func (e *Edge) HearsKeys() bool { return e.options.Keypad }

// EchoCancelled reports whether the agent's voice is taken out of the audio of the participant
// with userID.
func (e *Edge) EchoCancelled(userID string) bool {
	return e.echo != nil && e.options.EchoCancellation.From(userID)
}

// echoLine starts cancelling the agent's voice out of participant's audio, when it comes
// over a line EchoCancellation names, and is nil otherwise. A line that cannot be cancelled is
// heard as it is: the agent still hears the caller, and withoutEcho still drops its own words.
func (e *Edge) echoLine(participant stt.Participant) *echocancel.Line {
	if e.echo == nil || !e.options.EchoCancellation.From(participant.UserID) {
		return nil
	}
	line, err := e.echo.Listen()
	if err != nil {
		e.logger.Warn("could not cancel echo on a participant's audio", "participant", participant.UserID, "error", err)
		return nil
	}
	e.logger.Debug("cancelling echo", "participant", participant.UserID)
	return line
}

// trackPublished reports who published a track as arriving. Audio tracks are auto-subscribed
// by the SFU, so no subscription RPC is needed here.
func (e *Edge) trackPublished(published *sfu_events.TrackPublished) {
	e.publishedBy(published)
}

// watchAttendance reports arrivals and departures.
//
// The SFU says who is there whether or not they have published anything, which is the point:
// a caller who has not spoken yet is still somebody to say hello to, and a track is the only
// other evidence there would be. TrackPublished is also watched because the SFU may leave a
// join unannounced and name the participant on their track instead.
func (e *Edge) watchAttendance() {
	joined := rtc.HandleCallEvent(e.call, func(event *sfu_events.SfuEvent_ParticipantJoined) {
		e.report(event.ParticipantJoined.GetParticipant(), true)
	})
	left := rtc.HandleCallEvent(e.call, func(event *sfu_events.SfuEvent_ParticipantLeft) {
		e.report(event.ParticipantLeft.GetParticipant(), false)
	})
	published := rtc.HandleCallEvent(e.call, func(event *sfu_events.SfuEvent_TrackPublished) {
		e.trackPublished(event.TrackPublished)
	})

	e.mu.Lock()
	e.unregisters = append(e.unregisters, joined, left, published)
	e.mu.Unlock()
}

// reportPresent reports the people who were already in the call when the agent joined. An
// agent that answers a call the caller reached first would otherwise be told about nobody.
func (e *Edge) reportPresent(state *sfu_models.CallState) {
	for _, participant := range state.GetParticipants() {
		e.report(participant, true)
	}
}

// publishedBy reports whoever published a track as arriving. The SFU may leave a join
// unannounced and name the participant on their track instead (TrackPublished.Participant),
// and a join it sent while the agent was still joining reached no handler. Either way the
// agent hears them, and without this nobody is told they are there.
func (e *Edge) publishedBy(published *sfu_events.TrackPublished) {
	participant := published.GetParticipant()
	if participant == nil {
		participant = &sfu_models.Participant{UserId: published.GetUserId(), SessionId: published.GetSessionId()}
	}
	e.report(participant, true)
}

// report puts one arrival or departure on the channel, leaving out the agent itself and
// anybody reported as arriving already, unless this names somebody reported without a name:
// an unnamed track carries no name, and the arrivals are where the name is read from.
func (e *Edge) report(participant *sfu_models.Participant, joined bool) {
	if participant == nil || participant.GetUserId() == e.options.User.ID {
		return
	}

	e.mu.Lock()
	left := e.left
	name, present := e.present[participant.GetSessionId()]
	known := present && (name != "" || participant.GetName() == "")
	if joined && !known {
		e.present[participant.GetSessionId()] = participant.GetName()
		e.people[participant.GetSessionId()] = stt.Participant{
			ID:     participant.GetSessionId(),
			UserID: participant.GetUserId(),
			Name:   participant.GetName(),
		}
		delete(e.hungUp, participant.GetUserId())
	} else if !joined {
		delete(e.present, participant.GetSessionId())
		delete(e.people, participant.GetSessionId())
		if _, stays := e.personLocked(participant.GetUserId()); !stays {
			e.hungUp[participant.GetUserId()] = true
		}
	}
	// Whoever will be cleaned of the agent's voice is told to the canceller as they arrive,
	// before their audio does: what the agent says to them meanwhile comes back as echo too.
	if joined != present && e.EchoCancelled(participant.GetUserId()) {
		if joined {
			e.echo.Expect(1)
		} else {
			e.echo.Expect(-1)
		}
	}
	e.mu.Unlock()
	if left || (joined && known) {
		return
	}

	e.attending.Send(agent.Attendance{
		Participant: stt.Participant{
			ID:     participant.GetSessionId(),
			UserID: participant.GetUserId(),
			Name:   participant.GetName(),
		},
		Joined: joined,
	})
}

// listenForKeys puts the keys pressed in call on Keys when the keypad is on. It returns a
// function that stops it.
func (e *Edge) listenForKeys(call *rtc.Call) func() {
	if !e.options.Keypad {
		return func() {}
	}
	return rtc.HandleCallCoordinatorEvent(call, e.pressed)
}

// pressed puts a key on Keys. It drops the key when the agent pressed it, when it is not a phone
// key, or when the user has hung up. A key can come before the event that reports the person, so
// a user not reported yet is named by the key event.
func (e *Edge) pressed(event *models.CallDTMFEvent) {
	if event.User.ID == e.options.User.ID || !phoneKey(event.Digit) {
		return
	}
	e.mu.Lock()
	participant, reported := e.personLocked(event.User.ID)
	hungUp := e.hungUp[event.User.ID]
	e.mu.Unlock()
	if hungUp {
		return
	}
	if !reported {
		participant = stt.Participant{UserID: event.User.ID}
		if event.User.Name != nil {
			participant.Name = *event.User.Name
		}
	}
	if e.keys.SendWithin(agent.KeyPress{Participant: participant, Digit: event.Digit}, 0) {
		return
	}
	// A dropped key changes the digits the agent gets, such as a PIN 1234 that becomes 124.
	e.mu.Lock()
	first := !e.droppedKey
	e.droppedKey = true
	e.mu.Unlock()
	if first {
		e.logger.Debug("a key was dropped: the agent did not read its keys in time", "participant", participant.UserID)
	}
}

// personLocked returns the participant of the user in the call, or false if there is none. The
// caller holds e.mu.
func (e *Edge) personLocked(userID string) (stt.Participant, bool) {
	for _, person := range e.people {
		if person.UserID == userID {
			return person, true
		}
	}
	return stt.Participant{}, false
}

// phoneKey reports whether digit is one key of a phone: 0-9, *, # or A-D.
func phoneKey(digit string) bool {
	return len(digit) == 1 && strings.Contains("0123456789*#ABCD", digit)
}
