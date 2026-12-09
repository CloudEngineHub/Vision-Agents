package controller

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type RenderSuite struct {
	suite.Suite
}

func TestRenderSuite(t *testing.T) {
	suite.Run(t, new(RenderSuite))
}

// A state mapped to the wrong side would tell a caller that a session still running has ended, or the other way round.
func (s *RenderSuite) TestToSessionStateMapsLifecycleStatesToWireEnum() {
	s.Equal(payload.SessionState("live"), toSessionState(session.Starting))
	s.Equal(payload.SessionState("live"), toSessionState(session.Live))
	s.Equal(payload.SessionState("live"), toSessionState(session.Retiring))
	s.Equal(payload.SessionState("live"), toSessionState(session.Closing))
	s.Equal(payload.SessionState("ended"), toSessionState(session.Ended))
}

// Reading the team from the spec's own field would report a team that the session's usage is not counted under.
func (s *RenderSuite) TestASessionReportsTheTeamItsUsageIsCountedUnder() {
	var rendered payload.Session
	describe(&rendered, session.Spec{Origin: session.OriginBackend, Team: "sales", Attribution: routing.Attribution{UsageCategories: []string{"team:finance"}}})
	s.Equal(new("finance"), rendered.Team, "the token's team, which the session is counted under")

	none := payload.Session{}
	describe(&none, session.Spec{Origin: session.OriginBackend})
	s.Nil(none.Team, "a session counted under no team reports none")
}

// A label written to the wrong field, or not at all, would not read back as the caller set it.
func (s *RenderSuite) TestASessionReadsBackEveryLabelItWasGiven() {
	var rendered payload.Session
	describe(&rendered, session.Spec{Origin: session.OriginBackend,

		AgentName: "support", ConfigID: "config-1", Incognito: true, Title: "Refund", Description: "Where the order went",
		Project: "project-1", Custom: map[string]any{"order": "42"}, ForkedFrom: "session-1",
		ModelOverwrites: store.ModelOverwrites{LLM: "noted/noted-model"},
	})

	s.Equal(payload.Session{
		Agent: new("support"), ConfigId: new("config-1"), Incognito: new(true), Title: new("Refund"),
		Description: new("Where the order went"), ProjectId: new("project-1"), Custom: &map[string]any{"order": "42"},
		ForkedFrom: new("session-1"), ModelOverwrites: &schema.ModelOverwrites{Llm: new("noted/noted-model")},
	}, rendered)
}

// A missing check for an empty label would send an empty string for a label the caller never set.
func (s *RenderSuite) TestALabelThatWasNotGivenIsLeftOut() {
	var rendered payload.Session
	describe(&rendered, session.Spec{Origin: session.OriginBackend, Custom: map[string]any{}})

	s.Equal(payload.Session{}, rendered)
}

// A check of the model alone would leave out an overwrite of the transcriber.
func (s *RenderSuite) TestASessionWithOnlyATranscriberOverwriteReadsItBack() {
	var rendered payload.Session
	describe(&rendered, session.Spec{Origin: session.OriginBackend, ModelOverwrites: store.ModelOverwrites{STT: "s/s"}})

	s.Equal(&schema.ModelOverwrites{Stt: new("s/s")}, rendered.ModelOverwrites)
}

// An overwrite written to the wrong field would show the caller a model they did not ask for.
func (s *RenderSuite) TestEveryModelOverwriteReadsBackInItsOwnField() {
	s.Equal(&schema.ModelOverwrites{
		Llm: new("l/l"), Stt: new("s/s"), Tts: new("t/t"), Sts: new("ss/ss"), Search: new("se/se"),
		Thinking: new(schema.ModelOverwritesThinkingHigh), Verbosity: new(schema.ModelOverwritesVerbosityLow),
		Temperature: new(0.2), MaxOutputTokens: new(64),
	}, RenderModelOverwrites(store.ModelOverwrites{
		LLM: "l/l", STT: "s/s", TTS: "t/t", STS: "ss/ss", Search: "se/se", Thinking: "high", Verbosity: "low",
		Temperature: new(0.2), MaxOutputTokens: new(64),
	}))
}

// A missing check for an empty overwrite would send an empty model name for one the caller left alone.
func (s *RenderSuite) TestAModelOverwriteThatWasNotGivenIsLeftOut() {
	s.Equal(&schema.ModelOverwrites{}, RenderModelOverwrites(store.ModelOverwrites{}))
}
