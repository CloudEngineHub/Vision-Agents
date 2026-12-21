//go:build integration

package llmrouter

import (
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy/policytest"
)

// AnswersOfAFailingModel are the errors a caller reads when its model fails at the vendor, once
// with a fallback that has no room for output under the per-request cap and once with no
// fallback at all. The answers are checked in package llmrouter_test, which can import the
// package that turns an error into one.
func AnswersOfAFailingModel(t *testing.T) (withNoRoomFallback, withNoFallback error) {
	_, _, withNoRoomFallback = fallbackOutOfRoom(t)
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice))
	_, withNoFallback = askedForAnswer(t, session, llm.ResponseParams{})
	return withNoRoomFallback, withNoFallback
}
