//go:build integration

package vertex_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testaudio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/vertex"
)

// RoutersIntegrationSuite asks each router, on the configuration that ships, for the work of an
// agent that needs a BAA, and has the vendor it picks do that work.
type RoutersIntegrationSuite struct {
	suite.Suite
	ctx    context.Context
	config routing.Config
}

func TestRoutersIntegrationSuite(t *testing.T) {
	suite.Run(t, new(RoutersIntegrationSuite))
}

func (s *RoutersIntegrationSuite) SetupSuite() {
	if os.Getenv("VERTEX_PROJECT_ID") == "" {
		s.T().Skip("VERTEX_PROJECT_ID not set")
	}
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	s.config = config
}

func (s *RoutersIntegrationSuite) SetupTest() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	s.T().Cleanup(cancel)
	s.ctx = routing.WithAttribution(ctx, routing.Attribution{HIPAA: true})
}

func (s *RoutersIntegrationSuite) TestAHealthAgentsModelAnswersInItsRegion() {
	router, err := llmrouter.New(llmrouter.Options{Registry: llmrouter.DefaultRegistry(), Config: s.config[routing.LLM]})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		for _, target := range []string{"vertex/gemini-3.8-flash", "llm-fast", "llm-flow", "en-low-latency"} {
			session, err := router.Start(s.ctx, llmrouter.ForAgent("acme", region, options.DataPolicy{}, target))
			s.Require().NoError(err, "%s in %s", target, region)
			s.approved(session.Provider(), session.Model(), target, region)

			stream, err := session.Create(s.ctx, llm.ResponseParams{
				Input:           []llm.Message{{Role: llm.User, Content: "What is the capital of France? One word."}},
				MaxOutputTokens: 512,
			})
			s.Require().NoError(err, "%s in %s", target, region)
			answer, err := llm.Collect(stream)
			s.Require().NoError(err, "%s in %s", target, region)
			s.Contains(answer.OutputText, "Paris", "%s in %s", target, region)
			s.Require().NoError(session.Close())
		}
	}
}

func (s *RoutersIntegrationSuite) TestAHealthAgentsCallerIsTranscribedInItsRegion() {
	router, err := sttrouter.New(sttrouter.Options{Registry: sttrouter.DefaultRegistry(), Config: s.config[routing.STT]})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	audio, err := testaudio.Load16kMono("mia.mp3")
	s.Require().NoError(err)

	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		for _, target := range []string{"stt-fast", "stt-accurate", "en-low-latency"} {
			session, err := router.Start(s.ctx, sttrouter.Request{CustomerID: "acme", Region: region, Target: target})
			s.Require().NoError(err, "%s in %s", target, region)
			s.approved(session.Provider(), session.Model(), target, region)

			go func() {
				for _, chunk := range append(testaudio.Chunks(audio, 100), testaudio.Chunks(testaudio.Silence(5000), 100)...) {
					if session.ProcessAudio(chunk, stt.Participant{UserID: "caller"}) != nil {
						return
					}
					time.Sleep(100 * time.Millisecond)
				}
			}()
			s.Contains(s.heard(session.Events()), "village", "%s in %s", target, region)
			s.Require().NoError(session.Close())
		}
	}
}

func (s *RoutersIntegrationSuite) TestAHealthAgentsRecordingIsTranscribedInItsRegion() {
	router, err := sttrouter.NewRecordings(sttrouter.Options{
		Transcribers: sttrouter.DefaultTranscriberRegistry(), Config: s.config[routing.STT],
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	path, err := testaudio.Asset("mia.mp3")
	s.Require().NoError(err)
	audio, err := os.ReadFile(path)
	s.Require().NoError(err)

	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		transcript, served, err := router.Transcribe(s.ctx, sttrouter.Recording{
			CustomerID: "acme", Region: region,
			Options: options.STT{Target: "en-recorded"},
			Source:  stt.Recording{Audio: audio},
		})
		s.Require().NoError(err, region)
		s.approved(served.Provider, served.Model, "en-recorded", region)
		s.Contains(transcript.Text, "village", region)
	}
}

func (s *RoutersIntegrationSuite) TestAHealthAgentSpeaksInItsRegion() {
	router, err := ttsrouter.New(ttsrouter.Options{Registry: ttsrouter.DefaultRegistry(), Config: s.config[routing.TTS]})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		for _, target := range []string{"tts-fast", "tts-quality", "en-low-latency"} {
			session, err := router.Start(s.ctx, ttsrouter.Request{CustomerID: "acme", Region: region, Target: target})
			s.Require().NoError(err, "%s in %s", target, region)
			s.approved(session.Provider(), session.Model(), target, region)

			s.Require().NoError(session.Synthesize(tts.Request{ID: "hello", Text: "Your appointment is on Monday.", Final: true}))
			s.Positive(s.spoken(session.Events()), "%s in %s", target, region)
			s.Require().NoError(session.Close())
		}
	}
}

// heard is the first settled transcript of a session.
func (s *RoutersIntegrationSuite) heard(events <-chan stt.Event) string {
	for {
		select {
		case event, open := <-events:
			s.Require().True(open, "the session ended before a transcript settled")
			switch event := event.(type) {
			case stt.Transcript:
				if event.Final() {
					return event.Text
				}
			case stt.Error:
				s.Require().NoError(event.Err)
			}
		case <-s.ctx.Done():
			s.Require().NoError(s.ctx.Err())
		}
	}
}

// spoken is how many samples of audio a synthesis made.
func (s *RoutersIntegrationSuite) spoken(events <-chan tts.Event) int {
	var size int
	for {
		select {
		case event, open := <-events:
			s.Require().True(open, "the session ended before the synthesis did")
			switch event := event.(type) {
			case tts.AudioChunk:
				size += len(event.Audio.Samples)
			case tts.SynthesisComplete:
				return size
			case tts.Error:
				s.Require().NoError(event.Err)
			}
		case <-s.ctx.Done():
			s.Require().NoError(s.ctx.Err())
		}
	}
}

// approved holds the vendor picked to the BAAs the configuration names.
func (s *RoutersIntegrationSuite) approved(provider, model, target, region string) {
	s.T().Logf("%s in %s: %s/%s", target, region, provider, model)
	s.Contains([]string{"openai", vertex.ProviderName, "deepgram"}, provider, "%s in %s", target, region)
}
