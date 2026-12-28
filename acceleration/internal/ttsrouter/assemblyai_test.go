package ttsrouter

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/assemblyai"
)

// assemblyAIServer is a socket that opens every session with a Begin naming limits, and
// reports the path each was dialed on.
func (s *TTSRouterSuite) assemblyAIServer(limits string) (*httptest.Server, <-chan string) {
	paths := make(chan string, 4)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, fmt.Appendf(nil,
			`{"type":"Begin","id":"session","expires_at":%d,"configuration":{"sample_rate":24000,`+
				`"encoding":"pcm_s16le","voice_id":"aai-montgomery","model":%q,"unknown_params":[]%s}}`,
			time.Now().Add(time.Hour).Unix(), assemblyai.DefaultModel, limits))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	s.T().Cleanup(server.Close)
	return server, paths
}

// startedAssemblyAI builds an AssemblyAI voice against server the way the router does, and
// starts it.
func (s *TTSRouterSuite) startedAssemblyAI(server *httptest.Server) tts.TTS {
	s.T().Setenv("ASSEMBLYAI_API_KEY", "test-key")
	// router.yaml names a regional host as an https base URL; the test server speaks http,
	// which turns into ws the same way https turns into wss.
	provider, err := DefaultRegistry().Build(assemblyai.ProviderName, routing.Spec{
		Model:   assemblyai.DefaultModel,
		BaseURL: server.URL + "/",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = provider.Close() })
	s.Require().NoError(provider.Start(s.T().Context()))
	select {
	case event := <-provider.Events():
		s.IsType(tts.Connected{}, event)
	case <-time.After(2 * time.Second):
		s.FailNow("the voice never connected")
	}
	return provider
}

func (s *TTSRouterSuite) TestAnAssemblyAIInstanceDialsTheSocketUnderItsBaseURL() {
	server, paths := s.assemblyAIServer("")
	s.startedAssemblyAI(server)
	select {
	case path := <-paths:
		s.Equal(assemblyai.Path, path)
	case <-time.After(2 * time.Second):
		s.FailNow("the socket was never dialed")
	}

	s.Equal("wss://tts.eu.assemblyai.com", websocketBaseURL("https://tts.eu.assemblyai.com"))
}

func (s *TTSRouterSuite) TestAnAssemblyAISettingItCannotTakeIsTheCallersMistake() {
	s.T().Setenv("ASSEMBLYAI_API_KEY", "test-key")
	for name, spec := range map[string]routing.Spec{
		"language": {Model: assemblyai.DefaultModel, LanguageHints: []string{"pl"}},
		"voice":    {Model: assemblyai.DefaultModel, Voice: "NOpBlnGInO9m6vDvFkFC"},
	} {
		_, err := DefaultRegistry().Build(assemblyai.ProviderName, spec)
		s.Require().ErrorIs(err, assemblyai.ErrRefused, name)
		s.ErrorIs(err, routing.ErrRequest, name)
	}
}

// A text longer than the server holds is the caller's to split, so the session answers it as
// a request error and the model is not counted as failing.
func (s *TTSRouterSuite) TestAnAssemblyAITextOverWhatTheServerHoldsIsTheCallersMistake() {
	server, _ := s.assemblyAIServer(`,"limits":{"text_max_buffer_chars":10}`)
	provider := s.startedAssemblyAI(server)
	config := routing.ProviderConfig{
		Provider: assemblyai.ProviderName,
		Model:    assemblyai.DefaultModel,
		Price:    routing.Price{PerMillionChars: 50},
	}
	prices, err := routing.Prices(routing.Config{routing.TTS: {Providers: []routing.ProviderConfig{config}}}, slog.Default())
	s.Require().NoError(err)
	recorder := routing.NewRecorder(routing.TTS, nil, nil, prices, slog.Default())
	s.T().Cleanup(recorder.Close)
	session := newSession(context.Background(), provider, config, routing.Owner{CustomerID: "acme"}, recorder, slog.Default())
	s.T().Cleanup(func() { _ = session.Close() })

	err = session.Synthesize(tts.Request{ID: "u1", Text: strings.Repeat("a", 11), Final: true})
	s.Require().ErrorIs(err, assemblyai.ErrRefused)
	s.ErrorIs(err, routing.ErrRequest)
}

// A Final AssemblyAI dropped for a barge-in before it was sent is an interruption,
// which callers of the session already tell apart from a failure.
func (s *TTSRouterSuite) TestAnAssemblyAITextDroppedByABargeInIsAnInterruption() {
	err := synthesisError(stack.Wrap(assemblyai.ErrInterrupted))
	s.ErrorIs(err, ErrInterrupted)
	s.ErrorIs(err, assemblyai.ErrInterrupted)
	s.NotErrorIs(err, routing.ErrRequest)
}
