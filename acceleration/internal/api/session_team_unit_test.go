package api

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func backendAsking(categories ...string) context.Context {
	ctx := reqctx.WithServerSide(context.Background(), true)
	return routing.WithAttribution(ctx, routing.Attribution{UsageCategories: categories})
}

func TestADeviceMayNotNameASessionsTeam(t *testing.T) {
	failure, refused := refuseSessionRequest(context.Background(), CreateSessionRequest{Team: new("finance")})

	require.True(t, refused)
	require.Equal(t, deviceRefusal("team"), failure)
}

func TestABackendNamesATeamOrTheOneItsTokenWasSignedFor(t *testing.T) {
	_, refused := refuseSessionRequest(backendAsking(), CreateSessionRequest{Team: new("finance")})
	require.False(t, refused)
	_, refused = refuseSessionRequest(backendAsking("team:finance"), CreateSessionRequest{Team: new("finance")})
	require.False(t, refused, "the team its token names")

	failure, refused := refuseSessionRequest(backendAsking("team:sales"), CreateSessionRequest{Team: new("finance")})
	require.True(t, refused)
	require.Contains(t, failure.Message, `must be the team "sales" of the token`)

	failure, refused = refuseSessionRequest(backendAsking(), CreateSessionRequest{Team: new("fin:ance")})
	require.True(t, refused)
	require.Equal(t, ErrorTypeInvalidRequest, failure.Type)
}

func TestASessionReportsTheTeamItsUsageIsCountedUnder(t *testing.T) {
	stored := Session{}
	mergeStored(&stored, &store.AgentSession{Team: "finance"})
	require.Equal(t, new("finance"), stored.Team)

	none := Session{}
	mergeStored(&none, &store.AgentSession{})
	require.Nil(t, none.Team, "a session counted under no team reports none")
}

func TestASessionsTeamIsItsRequestsOverItsConfigsTag(t *testing.T) {
	config := &store.AgentConfig{ID: "c", Tags: map[string]string{"team": "support"}}

	require.Equal(t, "support", testSessionSpec(CreateSessionRequest{}, "acme", config).Team)
	require.Equal(t, "finance", testSessionSpec(CreateSessionRequest{Team: new("finance")}, "acme", config).Team)
	require.Empty(t, testSessionSpec(CreateSessionRequest{Tags: &map[string]string{"team": "sales"}}, "acme", nil).Team,
		"a session's own tags name no team")
}

func TestAConfigsTeamTagIsATeamsName(t *testing.T) {
	_, ok := teamTagComplaint(map[string]string{"team": "support"}, nil)
	require.True(t, ok)
	_, ok = teamTagComplaint(map[string]string{"env": "prod"}, nil)
	require.True(t, ok, "no team tag")

	message, ok := teamTagComplaint(map[string]string{"team": "customer support"}, nil)
	require.False(t, ok)
	require.Contains(t, message, `tags.team "customer support" is not a correct team name`)

	_, ok = teamTagComplaint(map[string]string{"team": "customer support"}, map[string]string{"team": "customer support"})
	require.True(t, ok, "a tag the config already held is let through")
}

func TestATeamRefusalPointsAtTheTeamField(t *testing.T) {
	for name, ctx := range map[string]context.Context{"malformed": backendAsking(), "not the signed one": backendAsking("team:sales")} {
		team := "fin:ance"
		if name != "malformed" {
			team = "finance"
		}
		err := (&CreateSessionRequest{Team: &team}).Validate(ctx)

		errs, ok := errors.AsType[field.Errors](err)
		require.True(t, ok, name)
		require.Len(t, errs, 1, name)
		require.Equal(t, "team", errs[0].Field, name)
		require.Contains(t, errs.Prefix("body").Error(), "(body.team:", name)
	}
}
