package controller

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// RenderSession renders a session for the wire. Its instructions go only to a backend: they are
// the backend's to set, and a brief the person using the agent is not meant to see would be
// read straight off their own session.
func RenderSession(serverSide bool, found *session.Session) payload.Session {
	spec := found.Spec()
	stt, model, voice, think := found.Resolved()
	instructions := spec.Instructions

	rendered := payload.Session{
		ConversationId: &spec.ConversationID, ContextTruncated: &spec.ContextTruncated,
		Id:        found.ID(),
		CallId:    spec.CallID,
		CallType:  spec.CallType,
		UserId:    spec.UserID,
		AgentId:   spec.AgentID,
		State:     toSessionState(found.State()),
		Modality:  payload.SessionModality(found.Modality()),
		CreatedAt: found.CreatedAt(),
	}
	rendered.OwnerUserId = schema.Optional(spec.Caller.UserID)
	if found.CapturesVideo() {
		rendered.Video = &schema.SessionVideo{Source: &spec.VideoSource, MaxFrames: &spec.VideoMaxFrames}
	}
	if spec.Text {
		rendered.Text = &spec.Text
	}
	describe(&rendered, spec)
	if stt != "" {
		rendered.Stt = &stt
	}
	if model != "" {
		rendered.Llm = &model
	}
	if voice != "" {
		rendered.Tts = &voice
	}
	if think != "" {
		rendered.Subagent = &think
	}
	if speech := found.Speech(); speech != "" {
		rendered.Sts = &speech
	}
	_, speaking := found.Voice()
	rendered.Voice = schema.Optional(speaking)
	mode := schema.SessionMode(found.Mode())
	rendered.Mode = &mode
	rendered.MaxDurationSeconds = found.MaxDurationSeconds()
	if instructions != "" && serverSide {
		rendered.Instructions = &instructions
	}
	return rendered
}

// toSessionState maps internal session lifecycle states onto the two-value API enum.
func toSessionState(state session.State) payload.SessionState {
	if state == session.Ended {
		return payload.Ended
	}
	return payload.Live
}

// describe puts the caller's own labels on a rendered session. They are the same fields on
// either side of the wire, so a caller reads back what they asked for rather than having to
// remember it.
func describe(rendered *payload.Session, spec session.Spec) {
	if spec.AgentName != "" {
		rendered.Agent = &spec.AgentName
	}
	if spec.ConfigID != "" {
		rendered.ConfigId = &spec.ConfigID
	}
	if spec.Incognito {
		rendered.Incognito = &spec.Incognito
	}
	if spec.Title != "" {
		rendered.Title = &spec.Title
	}
	if spec.Description != "" {
		rendered.Description = &spec.Description
	}
	if spec.Project != "" {
		rendered.ProjectId = &spec.Project
	}
	if team := usage.Team(spec.Attribution.UsageCategories); team != "" {
		rendered.Team = &team
	}
	if len(spec.Custom) > 0 {
		rendered.Custom = &spec.Custom
	}
	if spec.ForkedFrom != "" {
		rendered.ForkedFrom = &spec.ForkedFrom
	}
	if !spec.ModelOverwrites.Empty() {
		rendered.ModelOverwrites = RenderModelOverwrites(spec.ModelOverwrites)
	}
}

// RenderModelOverwrites renders the held model overwrites back, so a caller reads what they asked for.
func RenderModelOverwrites(held store.ModelOverwrites) *schema.ModelOverwrites {
	rendered := &schema.ModelOverwrites{
		Temperature: held.Temperature, MaxOutputTokens: held.MaxOutputTokens,
	}
	if held.LLM != "" {
		rendered.Llm = &held.LLM
	}
	if held.STT != "" {
		rendered.Stt = &held.STT
	}
	if held.TTS != "" {
		rendered.Tts = &held.TTS
	}
	if held.STS != "" {
		rendered.Sts = &held.STS
	}
	if held.Search != "" {
		rendered.Search = &held.Search
	}
	if held.Thinking != "" {
		thinking := schema.ModelOverwritesThinking(held.Thinking)
		rendered.Thinking = &thinking
	}
	if held.Verbosity != "" {
		verbosity := schema.ModelOverwritesVerbosity(held.Verbosity)
		rendered.Verbosity = &verbosity
	}
	return rendered
}
