package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// An inline job is answered in the response and never stored. A provider's failure is told as
// a stored job's is, since its text can carry the vendor's body, its URL or the key it was sent.
func TestInlineResultTellsAProvidersFailureWithNoneOfItsText(t *testing.T) {
	key := "sk-test-" + rand.Text()
	failure := errors.New("deepgram: 401 Unauthorized from https://api.deepgram.com/v1/listen\nAuthorization: Bearer " + key)

	job := inlineResult(context.Background(), store.Recording{}, "deepgram", "nova", nil, failure)

	require.Equal(t, "failed", job.Status)
	require.Equal(t, store.RecordingFailure, job.Error)
}

// A refusal is the caller's to fix, so it is told in its own words, without a key it echoed.
func TestInlineResultTellsARefusalInItsOwnWords(t *testing.T) {
	key := "sk-test-" + rand.Text()
	refusal := routing.Refused(fmt.Errorf("routing: unknown target %q\nAuthorization: Bearer %s", "nova-9", key))

	job := inlineResult(context.Background(), store.Recording{}, "deepgram", "nova", nil, refusal)

	require.Equal(t, "failed", job.Status)
	require.Equal(t, "routing: unknown target \"nova-9\"\n[redacted]", job.Error)
}

// Defect: a job refused for money is stored without the money code, so the customer does not
// know that it must add credit.
func TestARecordingRefusedForMoneyHasTheMoneyCode(t *testing.T) {
	reason, code := recordingReason(fmt.Errorf("ttsrouter: %w", policy.Refusal(errcode.InsufficientCredits, false)))

	require.Equal(t, store.RecordingFailure, reason)
	require.Equal(t, errcode.InsufficientCredits, code)
}

// Defect: a job for a model that the customer's policy does not allow is stored as
// model_failed, so the customer does not know that the request must change.
func TestARecordingOfAModelThePolicyRefusesIsInvalidRequest(t *testing.T) {
	_, code := recordingReason(fmt.Errorf("%w: it allows none of deepgram/nova-3", routing.ErrModelNotAllowed))

	require.Equal(t, errcode.InvalidRequest, code)
}

// Defect: a job that failed in the router is stored as model_failed, so the customer blames
// the vendor.
func TestARecordingThatFailedInTheRouterIsInternal(t *testing.T) {
	_, failure := stt.Subtitles(stt.Transcription{}, "docx")
	require.Error(t, failure)

	_, code := recordingReason(failure)

	require.Equal(t, errcode.InternalError, code)
}

func TestARecordingThatTheVendorFailedIsModelFailed(t *testing.T) {
	failure := providerfailure.Wrap(errors.New(`deepgram: transcribe: 500 Internal Server Error: {"err_code":"INTERNAL"}`))

	reason, code := recordingReason(failure)

	require.Equal(t, store.RecordingFailure, reason)
	require.Equal(t, errcode.ModelFailed, code)
}

func TestBuildRecordingMapsTranscriptionModes(t *testing.T) {
	_, smart := buildRecording(options.STT{Mode: options.ModeSmart}, "https://example.com/a.mp3", nil)
	require.True(t, smart.Smart)
	require.False(t, smart.FillerWords)

	_, verbatim := buildRecording(options.STT{Mode: options.ModeVerbatim}, "https://example.com/a.mp3", nil)
	require.False(t, verbatim.Smart)
	require.True(t, verbatim.FillerWords)
}
