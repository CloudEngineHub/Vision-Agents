package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

func TestAUserIdStartingWithTheReservedPrefixIsRefused(t *testing.T) {
	failure, refused := refuseReservedUserID("user_id", "!anon")

	require.True(t, refused)
	require.Equal(t, ErrorTypeInvalidRequest, failure.Type)
	require.Contains(t, failure.Message, `user_id must not start with "!"`)
}

func TestAReservedUserIdIsRefusedThroughLeadingSpace(t *testing.T) {
	_, refused := refuseReservedUserID("user_id", "  !anon")

	require.True(t, refused)
}

func TestAnOrdinaryOrEmptyUserIdIsLetThrough(t *testing.T) {
	for _, id := range []string{"", "alice", "a!ice", "@alice"} {
		_, refused := refuseReservedUserID("user_id", id)

		require.False(t, refused, id)
	}
}

func TestABackendNamingAReservedUserIdForASessionIsRefused(t *testing.T) {
	for field, sent := range map[string]CreateSessionRequest{
		"user_id":        {UserId: new("!anon")},
		"agent_id":       {AgentId: new("!anon")},
		"memory.user_id": {Memory: &SessionMemory{Enabled: true, UserId: new("!anon")}},
	} {
		failure, refused := refuseSessionRequest(backendAsking(), sent)

		require.True(t, refused, field)
		require.Contains(t, failure.Message, `must not start with "!"`, field)
		require.Contains(t, failure.Message, "(body."+field+": !anon)", field)
	}
}

func TestABackendNamingOrdinaryIdsForASessionIsLetThrough(t *testing.T) {
	_, refused := refuseSessionRequest(backendAsking(), CreateSessionRequest{
		UserId: new("support-bot"), AgentId: new("support"), Memory: &SessionMemory{Enabled: true, UserId: new("alice")},
	})

	require.False(t, refused)
}

// actingFor is a backend's request made for userID, named in its token's user_id claim.
func actingFor(userID string) context.Context {
	return routing.WithCaller(backendAsking(), routing.Caller{UserID: userID, ServerSide: true})
}

// actingForRefusal is what a backend reads when its token names a reserved user id.
const actingForRefusal = `the user_id in your token starts with "!", which Stream uses for its own users: use a user ID that does not start with "!"`

func TestABackendActingForAReservedUserIdOpensNoSession(t *testing.T) {
	t.Setenv(actingfor.Switch.Env, "true")

	failure, refused := refuseSessionRequest(actingFor("!anon"), CreateSessionRequest{})

	require.True(t, refused)
	require.Equal(t, actingForRefusal, failure.Message)
}

func TestABackendActingForAnOrdinaryUserIdOpensASession(t *testing.T) {
	_, refused := refuseSessionRequest(actingFor("alice"), CreateSessionRequest{})

	require.False(t, refused)
}

// A device's user id comes from its verified token, and Chat has already checked that token against its own rules.
// So even an anonymous user's own id is not refused as the id a request acts for.
func TestADeviceOfAnAnonymousUserOpensASession(t *testing.T) {
	t.Setenv(actingfor.Switch.Env, "true")
	device := routing.WithCaller(context.Background(), routing.Caller{UserID: "!anon"})

	_, refused := refuseSessionRequest(device, CreateSessionRequest{})

	require.False(t, refused)
}

// A voice session that names no agent id is keyed under its call id (Spec.KeyedAgentID). Only POST
// /v1/agents/sessions takes a call, so these go through it.
func TestABackendsCallIdThatWouldBecomeAReservedAgentIdIsRefused(t *testing.T) {
	t.Setenv(actingfor.Switch.Env, "true")

	status, answered := sessionCreatedAs(t, backendAsking(), `{"call":{"type":"default","id":"!anon"},"start_voice":true}`)

	require.Equal(t, http.StatusBadRequest, status)
	require.Contains(t, answered.Error.Message, `must not start with "!"`)
	require.Contains(t, answered.Error.Message, "(body.call.id: !anon)")
}

// A voice session that names its own agent id is keyed under that id, so its call id never becomes the agent id.
func TestABackendsReservedCallIdIsLetThroughWhenTheSessionNamesItsAgentId(t *testing.T) {
	t.Setenv(actingfor.Switch.Env, "true")

	_, answered := sessionCreatedAs(t, backendAsking(),
		`{"call":{"type":"default","id":"!anon"},"agent_id":"support","start_voice":true}`)

	require.Equal(t, apierr.ErrNoSessions.Code, answered.Error.Code)
}

// Until its switch is on, the change keeps the old answer: the request is let through.
func TestWithTheSwitchOffAReservedActingForIdOrCallIdIsLetThrough(t *testing.T) {
	_, answered := sessionCreatedAs(t, actingFor("!anon"), `{"call":{"type":"default","id":"!anon"},"start_voice":true}`)

	require.Equal(t, apierr.ErrNoSessions.Code, answered.Error.Code)
}

// actingForPrincipal is a backend's credential acting for userID.
func actingForPrincipal(app, userID string) auth.Principal {
	return auth.Principal{AppID: app, UserID: userID, Kind: auth.KindServer, ServerSide: true}
}

func TestABackendActingForAReservedUserIdIsNotRecorded(t *testing.T) {
	t.Cleanup(actingfor.Switch.EnableForApp("cha7323-on"))

	for _, id := range []string{"!anon", "  !anon"} {
		require.False(t, recordsActingFor(actingForPrincipal("cha7323-on", id)), id)
	}
}

// Until its switch is on, writes for such an id still go through, and so does recording it:
// an owner_email consent of that user reads the address recordEmail keeps.
func TestWithTheSwitchOffABackendActingForAReservedUserIdIsRecordedAsBefore(t *testing.T) {
	require.True(t, recordsActingFor(actingForPrincipal("cha7323-off", "!anon")))
}

func TestOrdinaryCallersAreRecorded(t *testing.T) {
	t.Cleanup(actingfor.Switch.EnableForApp("cha7323-ordinary"))

	require.True(t, recordsActingFor(actingForPrincipal("cha7323-ordinary", "alice")))
	require.True(t, recordsActingFor(auth.Principal{
		AppID: "cha7323-ordinary", UserID: "!anon", Kind: auth.KindAnonymous,
	}), "only a backend's acting-for id is covered")
}

func TestAMemoryFilterNamingTheTurnLabelIsRefused(t *testing.T) {
	failure, refused := refuseSessionRequest(backendAsking(), CreateSessionRequest{
		Memory: &SessionMemory{Enabled: true, UserId: new("alice"), Filter: &map[string]string{"agent_turn_id": "t1"}},
	})

	require.True(t, refused)
	require.Equal(t, ErrorTypeInvalidRequest, failure.Type)
	require.Contains(t, failure.Message, `must not have the label "agent_turn_id"`)
	require.Contains(t, failure.Message, "(body.memory.filter)")
}

func TestAMemoryFilterOfTheCallersOwnLabelsIsLetThrough(t *testing.T) {
	_, refused := refuseSessionRequest(backendAsking(), CreateSessionRequest{
		Memory: &SessionMemory{Enabled: true, UserId: new("alice"), Filter: &map[string]string{"company": "acme"}},
	})

	require.False(t, refused)
}

func TestAMemoryFilterNamingTheMovedLabelIsRefused(t *testing.T) {
	failure, refused := refuseSessionRequest(backendAsking(), CreateSessionRequest{
		Memory: &SessionMemory{Enabled: true, UserId: new("alice"), Filter: &map[string]string{"moved_from": "m1"}},
	})

	require.True(t, refused)
	require.Equal(t, ErrorTypeInvalidRequest, failure.Type)
	require.Contains(t, failure.Message, `must not have the label "moved_from"`)
	require.Contains(t, failure.Message, "(body.memory.filter)")
}
