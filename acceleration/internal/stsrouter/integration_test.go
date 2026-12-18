//go:build integration

package stsrouter

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testaudio"
	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// STSRouterIntegrationSuite routes a real conversation through the built-in config, which
// is where the registry, the config and a vendor meet for the first time.
type STSRouterIntegrationSuite struct {
	suite.Suite
	router *Router
}

func TestSTSRouterIntegrationSuite(t *testing.T) {
	suite.Run(t, new(STSRouterIntegrationSuite))
}

func (s *STSRouterIntegrationSuite) SetupSuite() {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	s.router, err = New(Options{Config: config[routing.STS], Registry: DefaultRegistry()})
	s.Require().NoError(err)
}

func (s *STSRouterIntegrationSuite) TearDownSuite() {
	if s.router != nil {
		s.router.Close()
	}
}

func (s *STSRouterIntegrationSuite) TestATypedTurnIsAnsweredThroughTheRouter() {
	if os.Getenv("OPENAI_API_KEY") == "" {
		s.T().Skip("OPENAI_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	on := true

	session, err := s.router.Start(ctx, Request{
		CustomerID: "integration",
		Target:     "openai/gpt-realtime-2",
		Options: options.STS{
			Instructions:     "Answer in one short sentence.",
			Text:             &on,
			OutputTranscript: &on,
		},
	})
	s.Require().NoError(err)
	defer session.Close()

	s.Require().NoError(session.SendText("Say hello.", sts.Participant{ID: "caller"}))

	deadline := time.After(time.Minute)
	var spoke bool
	for {
		select {
		case event, open := <-session.Events():
			s.Require().True(open, "the session ended before the model answered")
			switch typed := event.(type) {
			case sts.AudioChunk:
				spoke = true
			case sts.ResponseComplete:
				s.True(spoke, "the model should have spoken before the reply settled")
				s.Greater(typed.AudioDurationMs, 0.0)
				return
			case sts.Error:
				s.Require().False(typed.Fatal, "provider error: %v", typed.Err)
			}
		case <-deadline:
			s.FailNow("timed out waiting for the reply")
		}
	}
}

func (s *STSRouterIntegrationSuite) TestGeminiLive1AnswersThroughTheRouter() {
	if os.Getenv("GOOGLE_API_KEY") == "" {
		s.T().Skip("GOOGLE_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	on := true

	session, err := s.router.Start(ctx, Request{
		CustomerID: "integration",
		Target:     "gemini/gemini-live-1",
		Options: options.STS{
			Instructions:     "Answer in one short sentence.",
			Voice:            "Kore",
			Text:             &on,
			OutputTranscript: &on,
		},
	})
	s.Require().NoError(err)
	defer session.Close()

	s.Equal("gemini", session.Provider())
	s.Equal("gemini-live-1", session.Model())
	s.Require().NoError(session.SendText("Say hello.", sts.Participant{ID: "caller"}))

	deadline := time.After(time.Minute)
	var spoke bool
	for {
		select {
		case event, open := <-session.Events():
			s.Require().True(open, "the session ended before gemini-live-1 answered")
			switch typed := event.(type) {
			case sts.AudioChunk:
				spoke = true
			case sts.ResponseComplete:
				s.True(spoke, "gemini-live-1 should have spoken before the reply settled")
				s.Greater(typed.AudioDurationMs, 0.0)
				s.NotEmpty(typed.Text, "TranscriptAssembler should populate ResponseComplete.Text")
				return
			case sts.Error:
				s.Require().False(typed.Fatal, "provider error: %v", typed.Err)
			}
		case <-deadline:
			s.FailNow("timed out waiting for gemini-live-1 reply")
		}
	}
}

func (s *STSRouterIntegrationSuite) TestGeminiLiveDuplex1AnswersThroughTheRouter() {
	if os.Getenv("GOOGLE_API_KEY") == "" {
		s.T().Skip("GOOGLE_API_KEY not set")
	}
	if !testaudio.HasFFmpeg() {
		s.T().Skip("ffmpeg not available to decode audio fixture")
	}
	pcm, err := testaudio.Load16kMono("mia.mp3")
	if err != nil {
		s.T().Skipf("audio fixture unavailable: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	on := true

	session, err := s.router.Start(ctx, Request{
		CustomerID: "integration",
		Target:     "gemini/gemini-live-duplex-1",
		Options: options.STS{
			Instructions:     "Answer in one short sentence.",
			Voice:            "Kore",
			InputTranscript:  &on,
			OutputTranscript: &on,
		},
	})
	s.Require().NoError(err)
	defer session.Close()

	s.Equal("gemini", session.Provider())
	s.Equal("gemini-live-duplex-1", session.Model())
	s.True(session.Capabilities().FullDuplex)

	chunks := testaudio.Chunks(pcm, 100)
	quiet := testaudio.Silence(100)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(time.Minute)

	var spoke, heard bool
	caller := sts.Participant{ID: "caller", UserID: "caller"}
	for {
		select {
		case event, open := <-session.Events():
			s.Require().True(open, "the session ended before gemini-live-duplex-1 answered")
			switch typed := event.(type) {
			case sts.InputTranscript:
				if typed.Text != "" {
					heard = true
				}
			case sts.AudioChunk:
				spoke = true
			case sts.ResponseComplete:
				if spoke && typed.Text != "" {
					s.True(heard, "gemini-live-duplex-1 should have emitted caller input transcript")
					s.Greater(typed.AudioDurationMs, 0.0)
					return
				}
			case sts.Error:
				s.Require().False(typed.Fatal, "provider error: %v", typed.Err)
			}
		case <-ticker.C:
			chunk := quiet
			if len(chunks) > 0 {
				chunk, chunks = chunks[0], chunks[1:]
			}
			s.Require().NoError(session.ProcessAudio(chunk, caller))
		case <-deadline:
			s.FailNow("timed out waiting for gemini-live-duplex-1 reply through router")
		}
	}
}

func (s *STSRouterIntegrationSuite) TestGPTLive12AnswersThroughTheRouter() {
	if os.Getenv("OPENAI_API_KEY") == "" {
		s.T().Skip("OPENAI_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	on := true

	session, err := s.router.Start(ctx, Request{
		CustomerID: "integration",
		Target:     "openai/gpt-live-1.2",
		Options: options.STS{
			Instructions:     "Answer in one short sentence.",
			Voice:            "marin",
			Text:             &on,
			OutputTranscript: &on,
		},
	})
	s.Require().NoError(err)
	defer session.Close()

	s.Equal("openai", session.Provider())
	s.Equal("gpt-live-1.2", session.Model())
	s.True(session.Capabilities().FullDuplex)
	s.Require().NoError(session.SendText("Say hello.", sts.Participant{ID: "caller"}))

	deadline := time.After(time.Minute)
	var spoke bool
	for {
		select {
		case event, open := <-session.Events():
			s.Require().True(open, "the session ended before gpt-live-1.2 answered")
			switch typed := event.(type) {
			case sts.AudioChunk:
				spoke = true
			case sts.ResponseComplete:
				s.True(spoke, "gpt-live-1.2 should have spoken before the reply settled")
				s.Greater(typed.AudioDurationMs, 0.0)
				return
			case sts.Error:
				s.Require().False(typed.Fatal, "provider error: %v", typed.Err)
			}
		case <-deadline:
			s.FailNow("timed out waiting for gpt-live-1.2 reply through router")
		}
	}
}
