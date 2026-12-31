package streamedge

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GetStream/PiccoloRTC/go/piccolo"
	"github.com/GetStream/PiccoloRTC/go/piccolopb"
	"github.com/GetStream/PiccoloRTC/go/quicmedia"
	rtc "github.com/GetStream/getstream-go-webrtc"
	"github.com/GetStream/getstream-go-webrtc/coordinator"
	"github.com/gorilla/websocket"
	"github.com/pion/rtp"
	"github.com/thesyncim/gopus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type pipeReliableConn struct {
	in     chan []byte
	out    chan []byte
	done   chan struct{}
	once   sync.Once
	closed atomic.Bool
}

func newPipeReliablePair() (*pipeReliableConn, *pipeReliableConn) {
	aToB := make(chan []byte, 64)
	bToA := make(chan []byte, 64)
	a := &pipeReliableConn{in: bToA, out: aToB, done: make(chan struct{})}
	b := &pipeReliableConn{in: aToB, out: bToA, done: make(chan struct{})}
	return a, b
}

func (c *pipeReliableConn) Transport() string { return "quic" }

func (c *pipeReliableConn) ReadFrame(ctx context.Context, dst []byte) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	case frame := <-c.in:
		return append(dst[:0], frame...), nil
	}
}

func (c *pipeReliableConn) WriteFrame(ctx context.Context, frame []byte) error {
	cp := append([]byte(nil), frame...)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return io.EOF
	case c.out <- cp:
		return nil
	}
}

func (c *pipeReliableConn) Close() error {
	c.once.Do(func() {
		c.closed.Store(true)
		close(c.done)
	})
	return nil
}

type piccoloConnectorFunc func(ctx context.Context, target string) (piccolo.ReliableConn, *quicmedia.Conn, error)

func (f piccoloConnectorFunc) Connect(ctx context.Context, target string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
	return f(ctx, target)
}

type piccoloMarshaler interface {
	MarshalToVT([]byte) (int, error)
	MarshalToSizedBufferVT([]byte) (int, error)
	SizeVT() int
}

func sendPiccoloFrameErr(ctx context.Context, c piccolo.ReliableConn, frameType byte, m piccoloMarshaler) error {
	buf, err := piccolo.MarshalTypedFrame(frameType, m)
	if err != nil {
		return err
	}
	return c.WriteFrame(ctx, buf)
}

func readPiccoloAttachErr(ctx context.Context, c piccolo.ReliableConn) (*piccolopb.Attach, error) {
	rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := c.ReadFrame(rCtx, nil)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || raw[0] != piccolo.FrameAttach {
		return nil, errors.New("expected Attach frame")
	}
	att := &piccolopb.Attach{}
	if err := att.UnmarshalVT(raw[1:]); err != nil {
		return nil, err
	}
	return att, nil
}

func (s *StreamEdgeSuite) newPiccoloCoordinator(handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(handler))
	s.T().Cleanup(srv.Close)
	return srv
}

func (s *StreamEdgeSuite) fastJoinCoordinator(candidates ...map[string]any) *httptest.Server {
	return s.newPiccoloCoordinator(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"candidates": candidates})
	})
}

func (s *StreamEdgeSuite) singleCandidateCoordinator() *httptest.Server {
	return s.fastJoinCoordinator(map[string]any{
		"token": "jwt-1",
		"server": map[string]any{
			"edge_name":   "gcp-us-east4-vp1",
			"url":         "https://sfu-a.stream-io-video.com",
			"ws_endpoint": "wss://sfu-a.stream-io-video.com/ws",
		},
	})
}

func (s *StreamEdgeSuite) newPiccoloEdge(coordURL string, transport Transport, connector piccolo.Connector) *Edge {
	edge, err := New(Options{
		CallID:    "call-1",
		User:      User{ID: "agent"},
		APIKey:    "key",
		UserToken: "token",
		Transport: transport,
		clientOptions: []rtc.Option{
			rtc.WithoutCoordinatorWS(),
			rtc.WithCoordinatorOptions(coordinator.ApiURL(coordURL)),
		},
		piccoloConnector: connector,
	})
	s.Require().NoError(err)
	return edge
}

func (s *StreamEdgeSuite) encodeOpusFrame(rate int, durationMs int) []byte {
	enc, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  rate,
		Channels:    1,
		Application: gopus.ApplicationLowDelay,
	})
	s.Require().NoError(err)
	pcm := speech(rate, durationMs).Samples
	out := make([]byte, maxOpusPacketBytes)
	n, err := enc.EncodeInt16(pcm, out)
	s.Require().NoError(err)
	return out[:n]
}

func (s *StreamEdgeSuite) TestUnknownTransportIsRefused() {
	_, err := New(Options{
		CallID:    "call-1",
		User:      User{ID: "agent"},
		APIKey:    "key",
		UserToken: "token",
		Transport: Transport("carrier-pigeon"),
	})

	s.Require().Error(err)
	s.ErrorContains(err, "carrier-pigeon")
}

func (s *StreamEdgeSuite) TestPiccoloJoinFetchesFastJoinCandidatesAndPublishesAudio() {
	var reqPath, reqMethod string
	var mu sync.Mutex
	coord := s.newPiccoloCoordinator(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hi" {
			mu.Lock()
			reqMethod, reqPath = r.Method, r.URL.Path
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []map[string]any{{
				"token": "jwt-1",
				"server": map[string]any{
					"edge_name":   "gcp-us-east4-vp1",
					"url":         "https://sfu-a.stream-io-video.com",
					"ws_endpoint": "wss://sfu-a.stream-io-video.com/ws",
				},
			}},
		})
	})

	cliConn, srvConn := newPipeReliablePair()
	uplinkRTP := make(chan []byte, 16)
	attachCh := make(chan *piccolopb.Attach, 1)
	hsErr := make(chan error, 1)
	var dialedTarget atomic.Value

	connector := piccoloConnectorFunc(func(ctx context.Context, target string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		dialedTarget.Store(target)
		go func() {
			att, err := readPiccoloAttachErr(s.ctx, srvConn)
			if err != nil {
				hsErr <- err
				return
			}
			attachCh <- att
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId:         "agent-sess",
				ResumeToken:       []byte("r1"),
				SelfParticipantId: 1,
				Epoch:             1,
				SessionUpdate: &piccolopb.SessionUpdate{
					Grants: &piccolopb.CallGrants{CanPublishAudio: true},
				},
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
			})
		}()
		mc := quicmedia.NewTunnelConn(context.WithoutCancel(ctx), func(frame []byte) bool {
			if len(frame) > 1 && frame[0] == quicmedia.FlowRTP {
				cp := append([]byte(nil), frame[1:]...)
				select {
				case uplinkRTP <- cp:
				default:
				}
			}
			return true
		})
		return cliConn, mc, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()

	startup := agent.NewStartup(agent.StartupPhone, time.Now())
	startup.JoinStarted(time.Now())
	startup.JoinEnded(time.Now())
	ctx := agent.WithStartup(s.ctx, startup)
	timedBefore, _ := s.startupSeries()
	s.Require().NoError(edge.Join(ctx))
	s.Require().NoError(<-hsErr)

	mu.Lock()
	s.Equal(http.MethodPost, reqMethod)
	s.Equal("/api/v2/video/call/agent/call-1/fast_join", reqPath)
	mu.Unlock()
	s.Equal("sfu-a.stream-io-video.com:443", dialedTarget.Load())
	s.Equal(agent.SFU{Edge: "gcp-us-east4-vp1", Host: "sfu-a.stream-io-video.com"}, edge.SFU())
	att := <-attachCh
	s.NotNil(att.GetActiveTracks(), "audio track should be published in Attach")
	s.Len(att.GetActiveTracks().GetTracks(), 1)
	timedAfter, _ := s.startupSeries()
	s.Greater(timedAfter, timedBefore, "join must record startup media connected")

	s.Require().NoError(edge.PublishAudio(speech(opusSampleRate, 40)))
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case pktBytes := <-uplinkRTP:
			var pkt rtp.Packet
			s.Require().NoError(pkt.Unmarshal(pktBytes))
			if len(pkt.Payload) <= dtxFrameBytes || bytes.Equal(pkt.Payload, silenceFrame) || bytes.Equal(pkt.Payload, piccoloDTXFrame) {
				continue
			}
			s.Greater(len(pkt.Payload), len(silenceFrame), "expected encoded speech frame rather than silence")
			return
		case <-deadline.C:
			s.FailNow("timed out waiting for outbound Piccolo speech RTP packet")
		}
	}
}

func (s *StreamEdgeSuite) TestPiccoloJoinFallsBackFromFastJoinToJoinCallWhenUnavailable() {
	var paths []string
	var mu sync.Mutex
	coord := s.newPiccoloCoordinator(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hi" {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/video/call/agent/call-1/fast_join" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":143,"message":"fast join unavailable","StatusCode":404}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"credentials": map[string]any{
				"token": "legacy-jwt",
				"server": map[string]any{
					"edge_name":   "gcp-eu-vp1",
					"url":         "https://sfu-b.stream-io-video.com",
					"ws_endpoint": "wss://sfu-b.stream-io-video.com/ws",
				},
			},
		})
	})

	cliConn, srvConn := newPipeReliablePair()
	attachCh := make(chan *piccolopb.Attach, 1)
	hsErr := make(chan error, 1)
	connector := piccoloConnectorFunc(func(context.Context, string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		go func() {
			att, err := readPiccoloAttachErr(s.ctx, srvConn)
			if err != nil {
				hsErr <- err
				return
			}
			attachCh <- att
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId: "agent-sess", ResumeToken: []byte("r1"), Epoch: 1,
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
			})
		}()
		return cliConn, nil, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()

	s.Require().NoError(edge.Join(s.ctx))
	s.Require().NoError(<-hsErr)
	s.Equal("legacy-jwt", string((<-attachCh).GetJoin().GetToken()))
	mu.Lock()
	defer mu.Unlock()
	s.Equal([]string{
		"/api/v2/video/call/agent/call-1/fast_join",
		"/api/v2/video/call/agent/call-1/join",
	}, paths)
	s.Equal(agent.SFU{Edge: "gcp-eu-vp1", Host: "sfu-b.stream-io-video.com"}, edge.SFU())
}

func (s *StreamEdgeSuite) TestPiccoloJoinClassifiesNoVideoRefusalWithoutFallback() {
	var hits atomic.Int32
	coord := s.newPiccoloCoordinator(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hi" {
			hits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":17,"message":"` + noVideoRefusal + `","StatusCode":403}`))
	})
	edge := s.newPiccoloEdge(coord.URL, TransportAuto, nil)

	err := edge.Join(s.ctx)

	s.Require().Error(err)
	s.ErrorIs(err, agent.ErrNoVideo)
	s.Equal(int32(1), hits.Load(), "ErrNoVideo must not fall back to WebRTC")
	s.Nil(edge.client, "failed join must not leak the coordinator client")
}

func (s *StreamEdgeSuite) TestPiccoloJoinTriesSecondFastJoinCandidateWhenFirstFails() {
	coord := s.fastJoinCoordinator(
		map[string]any{
			"token":  "jwt-1",
			"server": map[string]any{"edge_name": "edge-1", "url": "https://sfu-1.stream-io-video.com"},
		},
		map[string]any{
			"token":  "jwt-2",
			"server": map[string]any{"edge_name": "edge-2", "url": "https://sfu-2.stream-io-video.com"},
		},
	)

	var mu sync.Mutex
	var targets []string
	cliConn, srvConn := newPipeReliablePair()
	hsErr := make(chan error, 1)
	connector := piccoloConnectorFunc(func(_ context.Context, target string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		mu.Lock()
		targets = append(targets, target)
		mu.Unlock()
		if target == "sfu-1.stream-io-video.com:443" {
			return nil, nil, errors.New("edge refused")
		}
		go func() {
			if _, err := readPiccoloAttachErr(s.ctx, srvConn); err != nil {
				hsErr <- err
				return
			}
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId: "agent-sess", ResumeToken: []byte("r2"), Epoch: 1,
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
			})
		}()
		return cliConn, nil, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()

	started := time.Now()
	s.Require().NoError(edge.Join(s.ctx))
	elapsed := time.Since(started)
	s.Require().NoError(<-hsErr)
	s.Less(elapsed, 500*time.Millisecond, "candidate failover must not stall on MaxRetries backoff")
	mu.Lock()
	s.Equal([]string{
		"sfu-1.stream-io-video.com:443",
		"sfu-2.stream-io-video.com:443",
	}, targets)
	mu.Unlock()
	s.Equal(agent.SFU{Edge: "edge-2", Host: "sfu-2.stream-io-video.com"}, edge.SFU())
}

func (s *StreamEdgeSuite) TestPiccoloAutoTransportFallsBackToWebRTCWhenPiccoloIsRefused() {
	var mu sync.Mutex
	var fastJoinHits int
	coord := s.newPiccoloCoordinator(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/video/call/agent/call-1/fast_join" {
			mu.Lock()
			fastJoinHits++
			first := fastJoinHits == 1
			mu.Unlock()
			if first {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"candidates": []map[string]any{{
						"token":  "jwt-1",
						"server": map[string]any{"edge_name": "edge-1", "url": "https://sfu-1.stream-io-video.com"},
					}},
				})
				return
			}
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":17,"message":"` + noVideoRefusal + `","StatusCode":403}`))
	})

	dialed := false
	connector := piccoloConnectorFunc(func(context.Context, string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		dialed = true
		return nil, nil, errors.New("piccolo disabled")
	})

	edge := s.newPiccoloEdge(coord.URL, TransportAuto, connector)
	err := edge.Join(s.ctx)

	s.True(dialed, "auto transport should try Piccolo first")
	s.ErrorIs(err, agent.ErrNoVideo)
	mu.Lock()
	s.Equal(2, fastJoinHits, "auto transport must run WebRTC fast_join after Piccolo fails")
	mu.Unlock()
}

func (s *StreamEdgeSuite) TestPiccoloInboundOpusAudioDecodesTo16kHzPCMAndIgnoresOwnUser() {
	coord := s.singleCandidateCoordinator()
	cliConn, srvConn := newPipeReliablePair()
	var clientMedia atomic.Pointer[quicmedia.Conn]
	hsErr := make(chan error, 1)

	connector := piccoloConnectorFunc(func(ctx context.Context, _ string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		go func() {
			if _, err := readPiccoloAttachErr(s.ctx, srvConn); err != nil {
				hsErr <- err
				return
			}
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId:         "agent-sess",
				ResumeToken:       []byte("r1"),
				SelfParticipantId: 1,
				Epoch:             1,
				SessionUpdate: &piccolopb.SessionUpdate{
					InboundTracks: &piccolopb.InboundTracks{
						IsSnapshot: true,
						Tracks: []*piccolopb.InboundTrack{
							{ReceiverId: 10, ParticipantId: 2, TrackId: 1, Ssrc: 2002},
							{ReceiverId: 11, ParticipantId: 3, TrackId: 1, Ssrc: 3003},
						},
					},
				},
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
				Participants: []*piccolopb.Participant{
					{
						ParticipantId: 2, UserId: "caller", SessionId: "caller-sess",
						Metadata: &piccolopb.ParticipantMetadata{Name: "Alice"},
						Tracks:   &piccolopb.TrackList{Tracks: []*piccolopb.Track{{TrackId: 1, TrackType: piccolopb.TrackType_TRACK_TYPE_AUDIO}}},
					},
					{
						ParticipantId: 3, UserId: "agent", SessionId: "other-agent-sess",
						Tracks: &piccolopb.TrackList{Tracks: []*piccolopb.Track{{TrackId: 1, TrackType: piccolopb.TrackType_TRACK_TYPE_AUDIO}}},
					},
				},
			})
		}()
		mc := quicmedia.NewTunnelConn(context.WithoutCancel(ctx), func([]byte) bool { return true })
		clientMedia.Store(mc)
		return cliConn, mc, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()

	s.Require().NoError(edge.Join(s.ctx))
	s.Require().NoError(<-hsErr)
	select {
	case ev := <-edge.Attendance():
		s.True(ev.Joined)
		s.Equal("caller-sess", ev.Participant.ID)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for caller arrival")
	}

	opus := s.encodeOpusFrame(opusSampleRate, 20)
	inject := func(ssrc uint32, seq uint16, ts uint32) {
		frame := make([]byte, 1+12+len(opus))
		frame[0] = quicmedia.FlowRTP
		frame[1] = 0x80
		frame[2] = quicmedia.DefaultPayloadType
		binary.BigEndian.PutUint16(frame[3:5], seq)
		binary.BigEndian.PutUint32(frame[5:9], ts)
		binary.BigEndian.PutUint32(frame[9:13], ssrc)
		copy(frame[13:], opus)
		clientMedia.Load().HandleDatagram(frame)
	}

	// HandleDatagram calls onPiccoloAudio synchronously, so asserting no track was created
	// deterministically fails if the self-user guard is removed.
	inject(3003, 1, 960)
	edge.mu.Lock()
	selfTracks := len(edge.piccoloTracks)
	edge.mu.Unlock()
	s.Zero(selfTracks, "self-user audio must not open a track")

	inject(2002, 1, 960)
	select {
	case chunk := <-edge.Audio():
		s.Equal(stt.Participant{ID: "caller-sess", UserID: "caller", Name: "Alice"}, chunk.Participant)
		s.Equal(stt.SampleRate, chunk.Audio.SampleRate)
		s.Equal(1, chunk.Audio.Channels)
		s.Equal(inboundFrameSamples, len(chunk.Audio.Samples))
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for decoded inbound Piccolo audio")
	}
	edge.mu.Lock()
	callerTracks := len(edge.piccoloTracks)
	edge.mu.Unlock()
	s.Equal(1, callerTracks)
}

func (s *StreamEdgeSuite) TestPiccoloRosterReportsInitialArrivalsAndDepartures() {
	coord := s.singleCandidateCoordinator()
	cliConn, srvConn := newPipeReliablePair()
	hsErr := make(chan error, 1)
	connector := piccoloConnectorFunc(func(context.Context, string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		go func() {
			if _, err := readPiccoloAttachErr(s.ctx, srvConn); err != nil {
				hsErr <- err
				return
			}
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId: "agent-sess", ResumeToken: []byte("r1"), Epoch: 1,
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
				Participants: []*piccolopb.Participant{{
					ParticipantId: 2, UserId: "caller", SessionId: "caller-sess",
					Metadata: &piccolopb.ParticipantMetadata{Name: "Alice"},
				}},
			})
		}()
		return cliConn, nil, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()

	s.Require().NoError(edge.Join(s.ctx))
	s.Require().NoError(<-hsErr)
	select {
	case ev := <-edge.Attendance():
		s.True(ev.Joined)
		s.Equal(stt.Participant{ID: "caller-sess", UserID: "caller", Name: "Alice"}, ev.Participant)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for initial Piccolo arrival")
	}

	s.Require().NoError(sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
		Epoch: 1, Version: 2,
		RemovedParticipantIds: []uint32{2},
		Participants: []*piccolopb.Participant{{
			ParticipantId: 4, UserId: "bob", SessionId: "bob-sess",
			Metadata: &piccolopb.ParticipantMetadata{Name: "Bob"},
		}},
	}))
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case ev := <-edge.Attendance():
			got[ev.Participant.ID] = ev.Joined
		case <-time.After(2 * time.Second):
			s.FailNow("timed out waiting for dynamic Piccolo attendance")
		}
	}
	s.Equal(map[string]bool{"caller-sess": false, "bob-sess": true}, got)

	s.Require().NoError(edge.Leave())
	s.Require().NoError(edge.Leave())
	_, audioOpen := <-edge.Audio()
	_, attOpen := <-edge.Attendance()
	_, keysOpen := <-edge.Keys()
	s.False(audioOpen)
	s.False(attOpen)
	s.False(keysOpen)
}

func (s *StreamEdgeSuite) TestPiccoloAllowSameSFUDomainBlocksForeignHosts() {
	allow := allowSameSFUDomain("sfu-a.stream-io-video.com")
	s.True(allow("sfu-b.stream-io-video.com:443"))
	s.True(allow("sfu-b.stream-io-video.com.:443"))
	s.True(allow("wss://sfu-c.stream-io-video.com/signal/v2"))
	s.False(allow("evil.example.com:443"))
	s.False(allow("wss://notstream-io-video.com/signal/v2"))
	s.False(allow("127.0.0.1:443"))

	allowTrailingDot := allowSameSFUDomain("sfu-a.stream-io-video.com.")
	s.True(allowTrailingDot("sfu-b.stream-io-video.com:443"))
	s.False(allowTrailingDot("attacker.com.:443"))

	allowUK := allowSameSFUDomain("sfu-a.example.co.uk")
	s.True(allowUK("sfu-b.example.co.uk:443"))
	s.False(allowUK("evil.co.uk:443"))

	allowIP := allowSameSFUDomain("127.0.0.1")
	s.True(allowIP("127.0.0.1:8443"))
	s.False(allowIP("127.0.0.2:8443"))

	allowIPv6 := allowSameSFUDomain("fe80::1%eth0")
	s.True(allowIPv6("[fe80::1%eth0]:443"))
	s.False(allowIPv6("evil.example.com:443"))
}

func (s *StreamEdgeSuite) TestPiccoloJoinWithMoreThanBufferParticipantsAndConcurrentLeaveDoesNotDeadlock() {
	coord := s.singleCandidateCoordinator()
	cliConn, srvConn := newPipeReliablePair()
	hsErr := make(chan error, 1)
	parts := make([]*piccolopb.Participant, 0, attendanceBuffer+8)
	for i := range attendanceBuffer + 8 {
		parts = append(parts, &piccolopb.Participant{
			ParticipantId: uint32(i + 2),
			UserId:        fmt.Sprintf("user-%d", i),
			SessionId:     fmt.Sprintf("sess-%d", i),
		})
	}
	connector := piccoloConnectorFunc(func(context.Context, string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		go func() {
			if _, err := readPiccoloAttachErr(s.ctx, srvConn); err != nil {
				hsErr <- err
				return
			}
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId: "agent-sess", ResumeToken: []byte("r1"), Epoch: 1,
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true, Participants: parts,
			})
		}()
		return cliConn, nil, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	joinDone := make(chan error, 1)
	go func() {
		joinDone <- edge.Join(s.ctx)
	}()

	s.Require().Eventually(func() bool {
		edge.mu.Lock()
		ready := edge.piccoloReady
		edge.mu.Unlock()
		return ready && len(edge.Attendance()) == attendanceBuffer
	}, 2*time.Second, 5*time.Millisecond)

	leaveDone := make(chan error, 1)
	go func() {
		leaveDone <- edge.Leave()
	}()

	select {
	case <-leaveDone:
	case <-time.After(2 * time.Second):
		s.FailNow("Leave deadlocked while syncPiccoloParticipants was blocked on a full attendance channel")
	}
	select {
	case err := <-joinDone:
		s.NoError(err)
	case <-time.After(2 * time.Second):
		s.FailNow("Join did not return after Leave closed attendance")
	}
	s.Require().NoError(<-hsErr)
}

func (s *StreamEdgeSuite) TestPiccoloParticipantIDChangeClosesStaleInboundTrack() {
	coord := s.singleCandidateCoordinator()
	cliConn, srvConn := newPipeReliablePair()
	var clientMedia atomic.Pointer[quicmedia.Conn]
	hsErr := make(chan error, 1)

	connector := piccoloConnectorFunc(func(ctx context.Context, _ string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		go func() {
			if _, err := readPiccoloAttachErr(s.ctx, srvConn); err != nil {
				hsErr <- err
				return
			}
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId:         "agent-sess",
				ResumeToken:       []byte("r1"),
				SelfParticipantId: 1,
				Epoch:             1,
				SessionUpdate: &piccolopb.SessionUpdate{
					InboundTracks: &piccolopb.InboundTracks{
						IsSnapshot: true,
						Tracks: []*piccolopb.InboundTrack{
							{ReceiverId: 10, ParticipantId: 2, TrackId: 1, Ssrc: 2002},
						},
					},
				},
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
				Participants: []*piccolopb.Participant{{
					ParticipantId: 2, UserId: "caller", SessionId: "caller-sess",
					Metadata: &piccolopb.ParticipantMetadata{Name: "Alice"},
					Tracks:   &piccolopb.TrackList{Tracks: []*piccolopb.Track{{TrackId: 1, TrackType: piccolopb.TrackType_TRACK_TYPE_AUDIO}}},
				}},
			})
		}()
		mc := quicmedia.NewTunnelConn(context.WithoutCancel(ctx), func([]byte) bool { return true })
		clientMedia.Store(mc)
		return cliConn, mc, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()
	s.Require().NoError(edge.Join(s.ctx))
	s.Require().NoError(<-hsErr)
	select {
	case ev := <-edge.Attendance():
		s.True(ev.Joined)
		s.Equal("caller-sess", ev.Participant.ID)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for caller arrival")
	}

	opus := s.encodeOpusFrame(opusSampleRate, 20)
	inject := func(ssrc uint32, seq uint16, ts uint32) {
		frame := make([]byte, 1+12+len(opus))
		frame[0] = quicmedia.FlowRTP
		frame[1] = 0x80
		frame[2] = quicmedia.DefaultPayloadType
		binary.BigEndian.PutUint16(frame[3:5], seq)
		binary.BigEndian.PutUint32(frame[5:9], ts)
		binary.BigEndian.PutUint32(frame[9:13], ssrc)
		copy(frame[13:], opus)
		clientMedia.Load().HandleDatagram(frame)
	}

	inject(2002, 1, 960)
	select {
	case chunk := <-edge.Audio():
		s.Equal("caller-sess", chunk.Participant.ID)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for initial audio on PID 2")
	}

	// Simulate an epoch change where caller-sess keeps its session id but gets PID 5.
	s.Require().NoError(sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
		Epoch: 2, Version: 1, IsSnapshot: true,
		Participants: []*piccolopb.Participant{{
			ParticipantId: 5, UserId: "caller", SessionId: "caller-sess",
			Metadata: &piccolopb.ParticipantMetadata{Name: "Alice"},
			Tracks:   &piccolopb.TrackList{Tracks: []*piccolopb.Track{{TrackId: 7, TrackType: piccolopb.TrackType_TRACK_TYPE_AUDIO}}},
		}},
	}))
	s.Require().NoError(sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameSessionUpdate, &piccolopb.SessionUpdate{
		InboundTracks: &piccolopb.InboundTracks{
			IsSnapshot: true,
			Tracks: []*piccolopb.InboundTrack{
				{ReceiverId: 10, ParticipantId: 5, TrackId: 7, Ssrc: 5005},
			},
		},
	}))

	oldKey := piccoloTrackKey{sessionID: "caller-sess", participantID: 2, trackID: 1}
	s.Require().Eventually(func() bool {
		edge.mu.Lock()
		_, exists := edge.piccoloTracks[oldKey]
		edge.mu.Unlock()
		return !exists
	}, 2*time.Second, 5*time.Millisecond, "stale PID 2 track must be closed on participantID change")

	inject(5005, 1, 960)
	select {
	case chunk := <-edge.Audio():
		s.Equal("caller-sess", chunk.Participant.ID)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for audio on migrated PID 5")
	}
	newKey := piccoloTrackKey{sessionID: "caller-sess", participantID: 5, trackID: 7}
	edge.mu.Lock()
	_, hasNew := edge.piccoloTracks[newKey]
	count := len(edge.piccoloTracks)
	edge.mu.Unlock()
	s.True(hasNew)
	s.Equal(1, count)

	// Late audio arriving after departure must not open a zombie track.
	s.Require().NoError(sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
		Epoch: 2, Version: 2, RemovedParticipantIds: []uint32{5},
	}))
	s.Require().Eventually(func() bool {
		edge.mu.Lock()
		n := len(edge.piccoloTracks)
		edge.mu.Unlock()
		return n == 0
	}, 2*time.Second, 5*time.Millisecond, "departed participant track must close")
	inject(5005, 2, 1920)
	edge.mu.Lock()
	afterDepart := len(edge.piccoloTracks)
	edge.mu.Unlock()
	s.Zero(afterDepart, "late audio after departure must not reopen a track")
}

func (s *StreamEdgeSuite) TestPiccoloMigrateUpdatesSFUHost() {
	coord := s.singleCandidateCoordinator()
	cliA, srvA := newPipeReliablePair()
	cliB, srvB := newPipeReliablePair()
	hsErr := make(chan error, 2)
	var dials atomic.Int32

	connector := piccoloConnectorFunc(func(_ context.Context, target string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		n := dials.Add(1)
		if n == 1 {
			go func() {
				if _, err := readPiccoloAttachErr(s.ctx, srvA); err != nil {
					hsErr <- err
					return
				}
				if err := sendPiccoloFrameErr(s.ctx, srvA, piccolo.FrameAttached, &piccolopb.Attached{
					SessionId: "agent-sess", ResumeToken: []byte("r1"), Epoch: 1,
				}); err != nil {
					hsErr <- err
					return
				}
				hsErr <- sendPiccoloFrameErr(s.ctx, srvA, piccolo.FrameCallState, &piccolopb.CallState{
					Epoch: 1, Version: 1, IsSnapshot: true,
				})
			}()
			return cliA, nil, nil
		}
		go func() {
			if target != "sfu-b.stream-io-video.com:443" {
				hsErr <- fmt.Errorf("unexpected migrate target %q", target)
				return
			}
			if _, err := readPiccoloAttachErr(s.ctx, srvB); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvB, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId: "agent-sess", ResumeToken: []byte("r2"), Epoch: 1,
			})
		}()
		return cliB, nil, nil
	})

	edge := s.newPiccoloEdge(coord.URL, TransportPiccolo, connector)
	defer func() { _ = edge.Leave() }()

	s.Require().NoError(edge.Join(s.ctx))
	s.Require().NoError(<-hsErr)
	s.Equal(agent.SFU{Edge: "gcp-us-east4-vp1", Host: "sfu-a.stream-io-video.com"}, edge.SFU())

	s.Require().NoError(sendPiccoloFrameErr(s.ctx, srvA, piccolo.FrameMigrate, &piccolopb.Migrate{
		Url: "sfu-b.stream-io-video.com:443", ResumeToken: []byte("r2"), DeadlineMs: 1000,
	}))
	s.Require().NoError(<-hsErr)
	s.Require().Eventually(func() bool {
		return edge.SFU() == agent.SFU{Host: "sfu-b.stream-io-video.com"}
	}, 2*time.Second, 5*time.Millisecond)
}

func (s *StreamEdgeSuite) TestPiccoloKeypadWatchesCoordinatorAndDeliversDTMF() {
	watchConnID := make(chan string, 1)
	dtmfEvents := make(chan string, 4)
	upgrader := websocket.Upgrader{}
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2/connect":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			if conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"connection.ok","connection_id":"conn-piccolo-1","me":{"id":"agent"}}`)) != nil {
				return
			}
			go func() {
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			}()
			for {
				select {
				case ev := <-dtmfEvents:
					if conn.WriteMessage(websocket.TextMessage, []byte(ev)) != nil {
						return
					}
				case <-r.Context().Done():
					return
				}
			}
		case r.URL.Path == "/api/v2/video/call/agent/call-1/fast_join":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{{
					"token": "jwt-1",
					"server": map[string]any{
						"edge_name": "gcp-us-east4-vp1",
						"url":       "https://sfu-a.stream-io-video.com",
					},
				}},
			})
		case r.URL.Path == "/api/v2/video/call/agent/call-1":
			if cid := r.URL.Query().Get("connection_id"); cid != "" {
				select {
				case watchConnID <- cid:
				default:
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	s.T().Cleanup(coord.Close)

	cliConn, srvConn := newPipeReliablePair()
	hsErr := make(chan error, 1)
	connector := piccoloConnectorFunc(func(context.Context, string) (piccolo.ReliableConn, *quicmedia.Conn, error) {
		go func() {
			if _, err := readPiccoloAttachErr(s.ctx, srvConn); err != nil {
				hsErr <- err
				return
			}
			if err := sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameAttached, &piccolopb.Attached{
				SessionId: "agent-sess", ResumeToken: []byte("r1"), Epoch: 1,
			}); err != nil {
				hsErr <- err
				return
			}
			hsErr <- sendPiccoloFrameErr(s.ctx, srvConn, piccolo.FrameCallState, &piccolopb.CallState{
				Epoch: 1, Version: 1, IsSnapshot: true,
			})
		}()
		return cliConn, nil, nil
	})

	wsURL := "ws" + strings.TrimPrefix(coord.URL, "http") + "/api/v2/connect"
	edge, err := New(Options{
		CallID:    "call-1",
		User:      User{ID: "agent"},
		APIKey:    "key",
		UserToken: "token",
		Keypad:    true,
		Transport: TransportPiccolo,
		clientOptions: []rtc.Option{
			rtc.WithCoordinatorOptions(coordinator.ApiURL(coord.URL), coordinator.WithWsURL(wsURL)),
		},
		piccoloConnector: connector,
	})
	s.Require().NoError(err)
	defer func() { _ = edge.Leave() }()

	s.Require().NoError(edge.Join(s.ctx))
	s.Require().NoError(<-hsErr)

	select {
	case cid := <-watchConnID:
		s.Equal("conn-piccolo-1", cid)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for WatchCall registration")
	}

	ev, err := json.Marshal(map[string]any{
		"type":        "call.dtmf",
		"call_cid":    "agent:call-1",
		"digit":       "7",
		"duration_ms": 120,
		"seq_number":  1,
		"created_at":  time.Now().Format(time.RFC3339Nano),
		"timestamp":   time.Now().Format(time.RFC3339Nano),
		"user":        map[string]any{"id": "sip-+15550100", "name": "Alice"},
	})
	s.Require().NoError(err)
	dtmfEvents <- string(ev)

	select {
	case key := <-edge.Keys():
		s.Equal("7", key.Digit)
		s.Equal("sip-+15550100", key.Participant.UserID)
		s.Equal("Alice", key.Participant.Name)
	case <-time.After(2 * time.Second):
		s.FailNow("timed out waiting for DTMF key on Piccolo edge")
	}
}
