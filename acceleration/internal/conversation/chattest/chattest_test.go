package chattest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
)

// A request's Body is what it carried: the fake keeps the sent message and adds fields to it
// (user, custom), which must not show in the Body a test reads back.
func TestARequestsBodyIsWhatItCarried(t *testing.T) {
	t.Parallel()
	server := chattest.NewServer(t)
	resp, err := http.Post(server.URL+"/channels/messaging/general/message?api_key="+server.Key, "application/json",
		strings.NewReader(`{"message":{"text":"hi","user_id":"amy"}}`))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	requests := server.Requests(server.Key)
	require.Len(t, requests, 1)
	require.Equal(t, map[string]any{"message": map[string]any{"text": "hi", "user_id": "amy"}}, requests[0].Body)
	require.Equal(t, server.Key, requests[0].Query.Get("api_key"))
}

// A request the fake refuses before reading its body still shows what its query carried.
func TestARefusedRequestKeepsItsQuery(t *testing.T) {
	t.Parallel()
	server := chattest.NewServer(t)
	server.RateLimit("/message")
	resp, err := http.Post(server.URL+"/channels/messaging/general/message?api_key="+server.Key+"&user_id=amy", "application/json",
		strings.NewReader(`{"message":{"text":"hi","user_id":"amy"}}`))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

	requests := server.Requests(server.Key)
	require.Len(t, requests, 1)
	require.Equal(t, "amy", requests[0].Query.Get("user_id"))
}
