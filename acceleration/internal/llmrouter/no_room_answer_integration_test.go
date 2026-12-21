//go:build integration

package llmrouter_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/refusal"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
)

// A model fails at its vendor and its only fallback has no room for output. The caller is answered
// as when there is no fallback at all: a plain error, which the API turns into a 500, and not a 402
// system_limit_reached.
func TestAFallbackWithNoRoomIsAnsweredAsNoFallbackIs(t *testing.T) {
	withNoRoomFallback, withNoFallback := llmrouter.AnswersOfAFailingModel(t)

	var api apierr.APIError
	require.NotErrorAs(t, refusal.RefusedRequest(withNoFallback), &api, "the answer with no fallback is no APIError")
	require.NotErrorAs(t, refusal.RefusedRequest(withNoRoomFallback), &api)
}
