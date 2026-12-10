//go:build integration

package api

import (
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// SettingsSuite reads what the router does for an app, against the suite's deployment app
// and apps of the customers' own, each a Stream app in memory.
type SettingsSuite struct {
	RouterSuite
}

func TestSettingsSuite(t *testing.T) {
	runSuite(t, new(SettingsSuite))
}

func (s *SettingsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *SettingsSuite) settings() StreamSettings {
	var read AppSettings
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/settings/app", nil, &read))
	return read.Stream
}

func (s *SettingsSuite) TestAppSettingsReportTheDeploymentAppInDeploymentMode() {
	read := s.settings()

	s.Equal(StreamTenancy("deployment"), read.Tenancy)
	s.Equal(WritesIntoDeploymentApp, read.WritesInto, "an app with none of its own writes into the router's")
	s.Equal(StreamTypeState(streamapp.TypePresent), read.ChannelType)
	s.Equal(StreamTypeState(streamapp.TypePresent), read.CallType)
	s.NotNil(read.CheckedAt)
}

func (s *SettingsSuite) TestAppSettingsReportAnAppsOwnStreamApp() {
	own := s.giveApp(s.customerID(), 4242, "own-key")

	read := s.settings()

	s.Equal(WritesIntoThisApp, read.WritesInto)
	s.Equal(1, own.AppReads(), "what the app holds is read from its own app")
}

func (s *SettingsSuite) TestAppSettingsReportAMissingAgentChannelType() {
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{ID: 4242, ChannelTypes: map[string]map[string][]string{"messaging": {}}})

	read := s.settings()

	s.Equal(StreamTypeState(streamapp.TypeMissing), read.ChannelType)
	s.Equal(StreamTypeState(streamapp.TypeMissing), read.CallType)
}

func (s *SettingsSuite) TestCheckReportsAnAgentChannelTypeClientsCanForge() {
	// A user who may update an agent channel may rewrite whose conversation it says it is.
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{
		ID:           4242,
		ChannelTypes: map[string]map[string][]string{"agent": {"user": {"update-channel-owner"}}},
		CallTypes:    []string{"agent"},
	})

	s.Equal(StreamTypeState(streamapp.TypeUnsafe), s.settings().ChannelType)
}

func (s *SettingsSuite) TestAppSettingsCarryNoSecret() {
	s.giveApp(s.customerID(), 918273645, "own-key")

	status, body := s.serverClient.call(http.MethodGet, "/v1/settings/app", nil)
	s.Require().Equal(http.StatusOK, status)

	s.NotContains(string(body), "own-key-secret")
	s.NotContains(string(body), suiteStreamSecret)
	s.NotContains(string(body), "918273645", "v1 names no app by its id")
	var fields struct {
		Stream map[string]any `json:"stream"`
	}
	s.Require().NoError(json.Unmarshal(body, &fields))
	s.ElementsMatch([]string{"tenancy", "writes_into", "channel_type", "call_type", "checked_at"},
		slices.Collect(maps.Keys(fields.Stream)))
}

func (s *SettingsSuite) TestAppSettingsAreServerSideOnly() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/settings/app", nil, nil)
	})
}

func (s *SettingsSuite) TestAppSettingsAnswerWhenStreamCannotBeReached() {
	// The settings are worth reading most when Stream is the trouble.
	closed := httptest.NewServer(nil)
	closed.Close()
	s.apps.mu.Lock()
	s.apps.own[s.customerID()] = streamapp.Identity{
		CustomerID: s.customerID(), StreamApp: 4242, APIKey: "own-key",
		Secret: streamapp.NewSecret("own-key-secret"), BaseURL: closed.URL,
	}
	s.apps.mu.Unlock()
	s.stream.Invalidate(s.customerID())

	read := s.settings()

	s.Equal(WritesIntoThisApp, read.WritesInto)
	s.Equal(StreamTypeState(streamapp.TypeUnknown), read.ChannelType)
	s.Equal(StreamTypeState(streamapp.TypeUnknown), read.CallType)
	s.Nil(read.CheckedAt)
}

func (s *SettingsSuite) routingPolicy() RoutingPolicy {
	var read AppSettings
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/settings/app", nil, &read))
	return read.RoutingPolicy
}

// Catches a policy written and not read back, or read back from a stale cache.
func (s *SettingsSuite) TestAnAppsRoutingPolicyIsClosestUntilSetAndReadBackOnceSet() {
	s.Equal(RoutingPolicy("closest"), s.routingPolicy())

	var written AppSettings
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": "eu_only"}, &written))

	s.Equal(RoutingPolicy("eu_only"), written.RoutingPolicy)
	s.Equal(RoutingPolicy("eu_only"), s.routingPolicy())
}

func (s *SettingsSuite) TestAnEmptyRoutingPolicyMakesTheAppClosestAgainAndOneLeftOutStays() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": "us_east"}, nil))

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app", map[string]any{}, nil))
	s.Equal(RoutingPolicy("us_east"), s.routingPolicy())

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": ""}, nil))
	s.Equal(RoutingPolicy("closest"), s.routingPolicy())
}

func (s *SettingsSuite) TestARoutingPolicyThatIsNoneIsRefusedAndTheStoredOneStays() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": "us_only"}, nil))

	for _, sent := range []any{"eu", "US_ONLY", "canada", 1} {
		status, body := s.serverClient.call(http.MethodPatch, "/v1/settings/app", map[string]any{"routing_policy": sent})
		s.Equal(http.StatusBadRequest, status, "%v", sent)
		s.Contains(string(body), `"code":"validation_failed"`, "%v", sent)
	}
	s.Equal(RoutingPolicy("us_only"), s.routingPolicy())
}

// onShardedNode is the app's backend on a node of a sharded deployment that runs a shard in the
// EU and none in the US.
func (s *RouterSuite) onShardedNode() *testClient {
	return s.onNodeWithShardIn(shardmap.GeographyEU)
}

// onNodeWithShardIn is the app's backend on a node of a sharded deployment that runs a shard in
// geography and none elsewhere.
func (s *RouterSuite) onNodeWithShardIn(geography string) *testClient {
	other, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(o *Options) {
		o.ShardRouting = shardmap.Map{Home: "there", Residency: map[string][]string{geography: {"there"}}}
	})
	return s.serverClient.on(other)
}

// Catches a policy whose work every request would refuse, and no shard would claim, stored.
func (s *SettingsSuite) TestAResidencyPolicyOfAGeographyWithNoShardIsRefusedOnAShardedDeployment() {
	for _, refused := range []struct{ policy, place, shardIn string }{
		{"canada_only", "Canada", shardmap.GeographyEU},
		{"us_only", "the US", shardmap.GeographyEU},
		{"eu_only", "the EU", shardmap.GeographyUS},
	} {
		status, body := s.onNodeWithShardIn(refused.shardIn).call(http.MethodPatch, "/v1/settings/app",
			map[string]any{"routing_policy": refused.policy})

		s.Equal(http.StatusBadRequest, status, string(body))
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(body, &answered), string(body))
		s.Equal("validation_failed", answered.Error.Code, refused.policy)
		reason := "this deployment has no region in " + refused.place + `, where the routing_policy "` + refused.policy +
			`" keeps the work: set a different routing_policy`
		s.Contains(answered.Error.Message, reason, refused.policy)
		s.Contains(answered.Error.Message, "(body.routing_policy: "+refused.policy+")", refused.policy)
		s.Equal(map[string]string{"routing_policy": reason}, answered.Error.ExceptionFields, refused.policy)
		s.NotContains(string(body), "shard_routing")
		s.Equal(RoutingPolicy("closest"), s.routingPolicy())
	}
}

func (s *SettingsSuite) TestAResidencyPolicyOfAGeographyWithAShardIsTakenOnAShardedDeployment() {
	s.Require().Equal(http.StatusOK, s.onShardedNode().do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": "eu_only"}, nil))

	s.Equal(RoutingPolicy("eu_only"), s.routingPolicy())
}

// An unsharded deployment keeps work where it lands, so no geography lacks a shard.
func (s *SettingsSuite) TestAResidencyPolicyIsTakenOnAnUnshardedDeployment() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": "us_only"}, nil))

	s.Equal(RoutingPolicy("us_only"), s.routingPolicy())
}

// Catches an app's policy read by another app.
func (s *SettingsSuite) TestAnAppsRoutingPolicyIsItsOwn() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/settings/app",
		map[string]any{"routing_policy": "canada_only"}, nil))

	s.useApp(s.data.createApp())

	s.Equal(RoutingPolicy("closest"), s.routingPolicy())
}
