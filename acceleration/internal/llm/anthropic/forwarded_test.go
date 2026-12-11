package anthropic

import (
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// claudeCodeBetas is what Claude Code sends Anthropic beside a request of its own.
var claudeCodeBetas = []string{
	"claude-code-20250219", "interleaved-thinking-2025-05-14", "context-management-2025-06-27",
	"per-turn-control-2026-07-01", "mid-conversation-tool-changes-2026-07-01",
	"thinking-token-count-2026-05-13", "effort-2025-11-24", "thinking-display-updates-2026-08-18",
}

func hello() []llm.Message { return []llm.Message{{Role: llm.User, Content: "hi"}} }

func (s *AnthropicSuite) TestTheCallersBetasGoOutLessTheOnesTheStreamReaderCannotRead() {
	_, err := s.collect(s.provider(Options{}), llm.ResponseParams{
		Input:     hello(),
		Anthropic: llm.AnthropicParams{Betas: append(claudeCodeBetas, "context-1m-2025-08-07")},
	})
	s.Require().NoError(err)

	sent := strings.Split(strings.Join(s.sent()[0].header.Values("anthropic-beta"), ","), ",")
	s.ElementsMatch(claudeCodeBetas[:7], sent)
}

func (s *AnthropicSuite) TestThinkingAndContextManagementGoOutAsTheCallerSentThem() {
	edits := map[string]any{"edits": []any{map[string]any{"type": "clear_thinking_20251015", "keep": "all"}}}
	_, err := s.collect(s.provider(Options{}), llm.ResponseParams{
		Input: hello(),
		Anthropic: llm.AnthropicParams{
			Thinking:          map[string]any{"type": "adaptive", "display": "summarized"},
			ContextManagement: edits,
		},
	})
	s.Require().NoError(err)

	body := s.sent()[0].body
	s.Equal(map[string]any{"type": "adaptive", "display": "summarized"}, body["thinking"])
	s.Equal(edits, body["context_management"])
}

func (s *AnthropicSuite) TestAThinkingDisplayOnlyADroppedBetaUnlocksIsLeftOut() {
	asked := map[string]any{"type": "adaptive", "display": "updates"}
	_, err := s.collect(s.provider(Options{}), llm.ResponseParams{
		Input:     hello(),
		Anthropic: llm.AnthropicParams{Betas: claudeCodeBetas, Thinking: asked},
	})
	s.Require().NoError(err)

	s.Equal(map[string]any{"type": "adaptive"}, s.sent()[0].body["thinking"])
	s.Equal("updates", asked["display"], "the caller's own params are left alone")
}

func (s *AnthropicSuite) TestARequestThatAsksForNoneOfThemSendsNoneOfThem() {
	_, err := s.collect(s.provider(Options{}), llm.ResponseParams{Input: hello()})
	s.Require().NoError(err)

	s.Empty(s.sent()[0].header.Values("anthropic-beta"))
	s.NotContains(s.sent()[0].body, "thinking")
	s.NotContains(s.sent()[0].body, "context_management")
}

func (s *AnthropicSuite) TestADeferredToolIsSentDeferred() {
	_, err := s.collect(s.provider(Options{}), llm.ResponseParams{
		Input: hello(),
		Tools: []llm.Tool{
			{Name: "lookup", Description: "Look it up.", Parameters: map[string]any{"type": "object"}},
			{Name: "later", Description: "Loaded by tool search.", Parameters: map[string]any{"type": "object"}, DeferLoading: true},
		},
	})
	s.Require().NoError(err)

	tools := s.sent()[0].body["tools"].([]any)
	s.NotContains(tools[0], "defer_loading")
	s.Equal(true, tools[1].(map[string]any)["defer_loading"])
}
