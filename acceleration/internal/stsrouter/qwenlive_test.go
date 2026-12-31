package stsrouter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openairealtime"
)

// A Qwen-Audio-Live session takes no settings of its own, so an overwrites block for it is
// refused rather than accepted and dropped, as every other provider's is.
func (s *STSRouterSuite) TestAQwenLiveOverwriteIsRefused() {
	s.T().Setenv("DASHSCOPE_API_KEY", "sk-test")
	_, err := DefaultRegistry().Build("qwen", routing.Spec{
		Model:      "qwen-audio-4-live",
		Overwrites: json.RawMessage(`{"bogus":1}`),
	})
	s.Require().Error(err)
	s.ErrorContains(err, `the overwrites have no field "bogus"`)

	provider, err := DefaultRegistry().Build("qwen", routing.Spec{
		Model:      "qwen-audio-4-live",
		Overwrites: json.RawMessage(`{}`),
	})
	s.Require().NoError(err)
	s.Equal("qwen-audio-4-live", provider.Model())
}

// The qwen factory builds the Live provider for a Qwen-Audio-Live model and the Realtime one
// for the models on dashscope: the same vendor on the same key, on two sockets and dialects,
// which the model's name decides.
func (s *STSRouterSuite) TestTheQwenFactoryBuildsQwenLiveForAQwenAudioLiveModel() {
	updates := make(chan map[string]any, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","session":{"id":"sess_1","model":"beta"}}`))
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var update map[string]any
		if err := json.Unmarshal(raw, &update); err != nil {
			return
		}
		updates <- update
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.updated","session":{"id":"sess_1","model":"beta"}}`))
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame map[string]any
			if json.Unmarshal(raw, &frame) == nil && frame["type"] == "session.close" {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.closed","event_id":"evt_c","reason":"close_requested","usage":{"seconds":1,"active_seconds":1,"paused_seconds":0}}`))
				return
			}
		}
	}))
	s.T().Cleanup(server.Close)
	s.T().Setenv("DASHSCOPE_API_KEY", "sk-test")
	s.T().Setenv("QWEN_BASE_URL", server.URL+"/compatible-mode/v1")

	provider, err := DefaultRegistry().Build("qwen", routing.Spec{Model: "qwen-audio-4-live", Voice: "yunshu"})
	s.Require().NoError(err)
	s.True(provider.Capabilities().SessionBilled, "Live bills the session's seconds")
	s.True(provider.Capabilities().FullDuplex)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.Require().NoError(provider.Start(ctx))
	defer func() { _ = provider.Close() }()

	select {
	case update := <-updates:
		session := update["session"].(map[string]any)
		s.Equal(map[string]any{"type": "none"}, session["delegation"])
		s.Equal("yunshu", session["voice"])
	case <-time.After(5 * time.Second):
		s.FailNow("the provider never sent session.update")
	}

	// The models on dashscope stay on the Realtime provider.
	realtimeModel := openairealtime.CapabilitiesFor(openairealtime.Qwen, "qwen-audio-3.1-realtime-plus")
	provider, err = DefaultRegistry().Build("qwen", routing.Spec{Model: "qwen-audio-3.1-realtime-plus"})
	s.Require().NoError(err)
	s.Equal(realtimeModel, provider.Capabilities())
	s.False(provider.Capabilities().SessionBilled)
}
