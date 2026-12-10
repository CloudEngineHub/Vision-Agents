//go:build integration

package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// writeAnswer is what one write of an agent config was answered with.
type writeAnswer struct {
	write  string
	status int
	body   []byte
}

// everyWrite writes fields to an agent config each way the API takes: a create of a new agent,
// and an update, a patch and a sync of stored.
func (s *RouterSuite) everyWrite(client *testClient, stored AgentConfig, fields map[string]any) []writeAnswer {
	var answers []writeAnswer
	write := func(name, method, path string, body map[string]any) {
		status, payload := client.call(method, path, body)
		answers = append(answers, writeAnswer{write: name, status: status, body: payload})
	}
	created := maps.Clone(fields)
	created["name"] = "agent-" + s.utils.uuid()
	write("create", http.MethodPost, "/v1/agents/configs", created)
	updated := maps.Clone(fields)
	updated["name"] = stored.Name
	write("update", http.MethodPut, "/v1/agents/configs/"+stored.Id, updated)
	write("patch", http.MethodPatch, "/v1/agents/configs/"+stored.Id, fields)
	synced := maps.Clone(updated)
	synced["hash"] = s.utils.uuid()
	write("sync", http.MethodPost, "/v1/agents/sync", synced)
	return answers
}

// writtenPolicy is the routing policy a write answered with, nil for none.
func (s *RouterSuite) writtenPolicy(answer writeAnswer) *RoutingPolicy {
	var config AgentConfig
	if answer.write == "sync" {
		var result SyncAgentResult
		s.Require().NoError(json.Unmarshal(answer.body, &result), string(answer.body))
		config = result.Config
	} else {
		s.Require().NoError(json.Unmarshal(answer.body, &config), string(answer.body))
	}
	return config.RoutingPolicy
}

// refusedAt checks that a write was refused with a 400 validation_failed located at field of
// the body, and returns its message.
func (s *RouterSuite) refusedAt(field string, answer writeAnswer) string {
	s.Require().Equal(http.StatusBadRequest, answer.status, "%s: %s", answer.write, answer.body)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(answer.body, &answered), string(answer.body))
	s.Equal("validation_failed", answered.Error.Code, answer.write)
	s.Contains(answered.Error.Message, "(body."+field, answer.write)
	return answered.Error.Message
}

// Control: with no policy on the app or the agent, every write saves in either region as before.
func (s *ConfigsSuite) TestAnAgentWithNoPolicyInAnAppWithNoPolicySavesInEitherRegionOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "plain-" + s.utils.uuid()})
	for _, region := range []string{"eu", "us"} {
		for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"region": region}) {
			s.Less(answer.status, 300, "%s %s: %s", answer.write, region, answer.body)
			s.Nil(s.writtenPolicy(answer), "%s %s", answer.write, region)
		}
	}
}

// Catches check (a) missing on any write: an agent cannot set a policy other than its app's
// strict one, which shardmap.Effective would put in place of the app's.
func (s *ConfigsSuite) TestAnAgentPolicyOtherThanItsAppsStrictOneIsRefusedOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid(), "region": "eu"})
	s.setAppPolicy(shardmap.PolicyEUOnly)

	for _, sent := range []string{"closest", "us_east", "us_only"} {
		for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"routing_policy": sent, "region": "eu"}) {
			message := s.refusedAt("routing_policy", answer)
			s.Contains(message, `the app has the routing_policy "eu_only": `+
				`set routing_policy to "eu_only" or to an empty value`, "%s %s", answer.write, sent)
		}
	}
	s.storedPolicy(stored.Id, "")
}

// Catches check (a) telling a stored agent to leave routing_policy out: an update, a patch and a
// sync that leave it out keep the stored policy, so the caller must set it.
func (s *ConfigsSuite) TestAStoredAgentWhosePolicyLoosensItsAppsIsToldWhatToSetItTo() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "loose-" + s.utils.uuid(), Mode: store.AgentModeVoice,
		Region: "eu", RoutingPolicy: string(shardmap.PolicyClosest)}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	s.setAppPolicy(shardmap.PolicyEUOnly)

	for _, answer := range s.everyWrite(s.serverClient, AgentConfig{Id: config.ID, Name: config.Name}, map[string]any{"region": "eu"}) {
		if answer.write == "create" {
			continue
		}
		message := s.refusedAt("routing_policy", answer)
		s.Contains(message, `set routing_policy to "eu_only" or to an empty value`, answer.write)
	}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"routing_policy": ""}, nil))
	s.storedPolicy(config.ID, "")
}

// An agent may repeat its app's strict policy, and may narrow an app that keeps work anywhere.
func (s *ConfigsSuite) TestAnAgentMayRepeatItsAppsStrictPolicyOrNarrowAClosestOne() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid(), "region": "eu"})
	s.setAppPolicy(shardmap.PolicyEUOnly)
	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"routing_policy": "eu_only", "region": "eu"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
		s.Equal(RoutingPolicy("eu_only"), value(s.writtenPolicy(answer)), answer.write)
	}

	s.setAppPolicy("")
	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"routing_policy": "us_only", "region": "us"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
	}
	s.storedPolicy(stored.Id, "us_only")
}

// Catches check (d) missing on any write: no model runs in Canada, so the agent's work would
// leave it.
func (s *ConfigsSuite) TestCanadaOnlyIsRefusedOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid()})

	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"routing_policy": "canada_only"}) {
		message := s.refusedAt("routing_policy", answer)
		s.Contains(message, `no model is available in Canada, where the routing_policy "canada_only" keeps the work: set a different routing_policy`, answer.write)
	}
	s.storedPolicy(stored.Id, "")
}

// Catches check (d) reading only the agent's own policy: an agent that follows a canada_only app
// is kept in Canada too.
func (s *ConfigsSuite) TestAnAgentOfACanadaOnlyAppIsRefusedOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid()})
	s.setAppPolicy(shardmap.PolicyCanadaOnly)

	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"instructions": "Be brief."}) {
		message := s.refusedAt("routing_policy", answer)
		s.Contains(message, `the routing_policy "canada_only" of the app`, answer.write)
		s.Contains(message, "change the routing_policy of the app first", answer.write)
	}
}

// Catches the refusal of another policy advising canada_only, or empty, in a canada_only app: both
// are refused next, so the only advice that works is to change the app's policy.
func (s *ConfigsSuite) TestAnAgentPolicyOtherThanACanadaOnlyAppsIsToldToChangeTheAppFirst() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid(), "region": "eu"})
	s.setAppPolicy(shardmap.PolicyCanadaOnly)

	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"routing_policy": "eu_only", "region": "eu"}) {
		message := s.refusedAt("routing_policy", answer)
		s.Contains(message, `the app has the routing_policy "canada_only": `+
			"change the routing_policy of the app first", answer.write)
		s.NotContains(message, `set routing_policy to "canada_only"`, answer.write)
	}
	s.storedPolicy(stored.Id, "")
}

// Catches check (c) missing on any write, or reading a region left out as no region: an agent
// with none is in us.
func (s *ConfigsSuite) TestAStrictPolicyOfAGeographyTheAgentsRegionIsOutsideIsRefusedOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid()})
	for _, sent := range []map[string]any{
		{"routing_policy": "eu_only"},
		{"routing_policy": "eu_only", "region": "us"},
		{"routing_policy": "us_only", "region": "eu"},
	} {
		region, named := sent["region"].(string)
		if !named {
			region = "us"
		}
		for _, answer := range s.everyWrite(s.serverClient, stored, sent) {
			message := s.refusedAt("region", answer)
			residency := shardmap.Policy(sent["routing_policy"].(string)).Residency()
			s.Contains(message, "the region "+strconv.Quote(region)+" is outside "+
				map[string]string{"us": "the US", "eu": "the EU"}[residency]+
				", where the routing_policy "+strconv.Quote(sent["routing_policy"].(string))+
				" keeps the work: set region to "+strconv.Quote(residency), "%s %v", answer.write, sent)
			s.True(strings.HasSuffix(message, "(body.region: "+region+")"), "%s %v: %s", answer.write, sent, message)
		}
	}
	s.storedPolicy(stored.Id, "")
}

// Catches check (c) reading only the agent's own policy: an agent that follows an eu_only app
// runs its models in the EU too.
func (s *ConfigsSuite) TestAnAgentOfAnEUOnlyAppWithItsRegionInUSIsRefusedOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid()})
	s.setAppPolicy(shardmap.PolicyEUOnly)

	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"region": "us"}) {
		message := s.refusedAt("region", answer)
		s.Contains(message, `the routing_policy "eu_only" of the app`, answer.write)
	}
	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"region": "eu"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
	}
}

// An agent stored outside its geography before the checks is refused on its next save, even one
// that changes neither its policy nor its region, so it is not kept there unnoticed.
func (s *ConfigsSuite) TestAnAgentStoredOutsideItsGeographyIsRefusedUntilItsRegionMatches() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "resident-" + s.utils.uuid(), Mode: store.AgentModeVoice,
		Region: "us", RoutingPolicy: string(shardmap.PolicyEUOnly)}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))

	status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"instructions": "Be brief."})
	s.refusedAt("region", writeAnswer{write: "patch", status: status, body: body})

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+config.ID,
		map[string]any{"instructions": "Be brief.", "region": "eu"}, nil))
}

// A sync of agent.yaml's routing_policy stores it, and a value that is none is refused at the
// field.
func (s *ConfigsSuite) TestASyncStoresTheRoutingPolicyAndRefusesOneThatIsNone() {
	name := "resident-" + s.utils.uuid()
	var synced SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": name, "hash": "v1", "routing_policy": "us_only"}, &synced))
	s.Equal(RoutingPolicy("us_only"), value(synced.Config.RoutingPolicy))
	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+synced.Config.Id, nil, &read))
	s.Equal(RoutingPolicy("us_only"), value(read.RoutingPolicy))

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": name, "hash": "v2", "routing_policy": "mars"})
	s.refusedAt("routing_policy", writeAnswer{write: "sync", status: status, body: body})
	s.storedPolicy(synced.Config.Id, "us_only")
}

// Catches a sync that cannot hand the choice back to the app: an empty routing_policy clears the
// stored one, as a patch does.
func (s *ConfigsSuite) TestASyncOfAnEmptyRoutingPolicyClearsTheStoredOne() {
	name := "resident-" + s.utils.uuid()
	var synced SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": name, "hash": "v1", "routing_policy": "us_only"}, &synced))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": name, "hash": "v2", "routing_policy": ""}, nil))

	s.storedPolicy(synced.Config.Id, "")
}

// Catches a sync of a policy that no shard of the deployment can serve answering invalid_request
// with no field, or with a message that does not name the place. The sync must name
// routing_policy and the policy it was sent, as its other refusals do.
func (s *ConfigsSuite) TestASyncOfAResidencyPolicyOfAGeographyWithNoShardIsRefusedAtTheFieldOnAShardedDeployment() {
	s.syncRefusedWithPlace("us_only", "the US")
	s.syncRefusedWithPlace("canada_only", "Canada")
}

func (s *ConfigsSuite) syncRefusedWithPlace(policy, place string) {
	status, body := s.onShardedNode().call(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "resident-" + s.utils.uuid(), "hash": "v1", "routing_policy": policy})

	message := s.refusedAt("routing_policy", writeAnswer{write: "sync " + policy, status: status, body: body})
	reason := "this deployment has no region in " + place + ", where the routing_policy " + strconv.Quote(policy) +
		" keeps the work: set a different routing_policy"
	s.Contains(message, reason, policy)
	s.Contains(message, "(body.routing_policy: "+policy+")", policy)
	s.NotContains(message, "shard_routing", policy)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered), policy)
	s.Equal(map[string]string{"routing_policy": reason}, answered.Error.ExceptionFields, policy)
}

// Control: every write accepts a policy whose geography has a region in this deployment, as before.
func (s *ConfigsSuite) TestAResidencyPolicyOfAGeographyWithARegionIsTakenOnEveryWrite() {
	stored := s.createConfig(map[string]any{"name": "resident-" + s.utils.uuid(), "region": "eu"})

	for _, answer := range s.everyWrite(s.onShardedNode(), stored, map[string]any{"routing_policy": "eu_only", "region": "eu"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
		s.Equal(RoutingPolicy("eu_only"), *s.writtenPolicy(answer), answer.write)
	}
}

// Catches a sync of canada_only that loses its field once the deployment has a Canada shard. The
// app's us_only policy then refuses the sync, and the refusal must still name routing_policy.
func (s *ConfigsSuite) TestASyncOfCanadaOnlyInAUSOnlyAppIsRefusedAtTheFieldOnADeploymentWithACanadaShard() {
	node, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(o *Options) {
		o.ShardRouting = shardmap.Map{Home: "there", Residency: map[string][]string{shardmap.GeographyCanada: {"there"}}}
	})
	s.setAppPolicy(shardmap.PolicyUSOnly)

	status, body := s.serverClient.on(node).call(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "resident-" + s.utils.uuid(), "hash": "v1", "routing_policy": "canada_only", "region": "us"})

	message := s.refusedAt("routing_policy", writeAnswer{write: "sync", status: status, body: body})
	s.Contains(message, `the app has the routing_policy "us_only"`)
}

// Control: a sync of a policy whose geography the sharded deployment has a shard in is taken.
func (s *ConfigsSuite) TestASyncOfAResidencyPolicyOfAGeographyWithAShardIsTakenOnAShardedDeployment() {
	status, body := s.onShardedNode().call(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "resident-" + s.utils.uuid(), "hash": "v1", "routing_policy": "eu_only", "region": "eu"})

	s.Equal(http.StatusOK, status, string(body))
}

// storedPolicy checks the routing policy the agent config holds.
func (s *ConfigsSuite) storedPolicy(id, policy string) {
	stored, err := s.store.AgentConfigs.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(policy, stored.RoutingPolicy)
}

// setAppPolicy sets the test's app's routing policy.
func (s *RouterSuite) setAppPolicy(policy shardmap.Policy) {
	s.Require().NoError(s.store.Apps.SetRoutingPolicy(context.Background(), s.customerID(), policy))
}

// Catches check (b) missing: work under eu_only is refused on a router of shard here, outside the
// EU, so the save is refused there and taken on a router of the EU's shard.
func (s *RoutingPolicySuite) TestAStrictPolicyIsRefusedOnARouterOutsideItsGeography() {
	written := s.agentInEU()

	inUSElsewhere, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(o *Options) {
		o.ShardRouting = shardmap.Map{Home: "there", Residency: map[string][]string{shardmap.GeographyUS: {nowhere}}}
	})
	for _, refused := range []struct {
		policy, region, place string
		client                *testClient
	}{
		{"eu_only", "eu", "the EU", s.serverClient},
		{"us_only", "us", "the US", s.serverClient.on(inUSElsewhere)},
	} {
		for _, answer := range s.everyWrite(refused.client, s.agentIn(refused.region),
			map[string]any{"routing_policy": refused.policy, "region": refused.region}) {
			message := s.refusedAt("routing_policy", answer)
			s.Contains(message, "the region of the app is outside "+refused.place+", where the routing_policy "+
				strconv.Quote(refused.policy)+" keeps the work: set a different routing_policy", answer.write)
		}
	}
	for _, answer := range s.everyWrite(s.serverClient.on(s.other), written, map[string]any{"routing_policy": "eu_only", "region": "eu"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
	}
}

// Catches check (b) reading only the agent's own policy: an agent that follows an eu_only app is
// refused on a router outside the EU too.
func (s *RoutingPolicySuite) TestAnAgentOfAStrictAppIsRefusedOnARouterOutsideItsGeography() {
	written := s.agentInEU()
	s.appPolicy(shardmap.PolicyEUOnly)

	for _, answer := range s.everyWrite(s.serverClient, written, map[string]any{"region": "eu"}) {
		message := s.refusedAt("routing_policy", answer)
		s.Contains(message, "change the routing_policy of the app first", answer.write)
	}
}

// A router whose deployment routes by no shard keeps work where it lands, so it takes a strict
// policy whatever its own shard is called.
func (s *RoutingPolicySuite) TestAStrictPolicyIsTakenOnARouterThatRoutesByNoShard() {
	unsharded, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler),
		func(o *Options) { o.ShardRouting = shardmap.Map{} })

	for _, answer := range s.everyWrite(s.serverClient.on(unsharded), s.agentInEU(),
		map[string]any{"routing_policy": "eu_only", "region": "eu"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
	}
}

// A router of a sharded deployment with no node directory, which it has without Redis, cannot
// tell which shard serves it, so it takes a strict policy rather than fail every save.
func (s *RoutingPolicySuite) TestAStrictPolicyIsTakenOnAShardedRouterWithNoNodeDirectory() {
	node, _, _ := s.otherNodeHolding(nil, s.sealer, slog.New(slog.DiscardHandler), func(o *Options) {
		o.ShardRouting = shardmap.Map{Home: "there", Residency: map[string][]string{shardmap.GeographyEU: {"there"}}}
		o.Directory = nil
	})

	for _, answer := range s.everyWrite(s.serverClient.on(node), s.agentInEU(),
		map[string]any{"routing_policy": "eu_only", "region": "eu"}) {
		s.Less(answer.status, 300, "%s: %s", answer.write, answer.body)
	}
}

// A save whose app's policy cannot be read is a failure, never a save the policy was not asked of.
func (s *ConfigsSuite) TestASaveWhoseAppPolicyCannotBeReadIsAFailure() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "resident-" + s.utils.uuid(), Mode: store.AgentModeVoice, Region: "eu"}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	s.setAppPolicy(shardmap.PolicyEUOnly)
	s.failQueries(`"ap"."settings"`)

	stored := AgentConfig{Id: config.ID, Name: config.Name}
	for _, answer := range s.everyWrite(s.serverClient, stored, map[string]any{"routing_policy": "closest", "region": "eu"}) {
		s.Equal(http.StatusInternalServerError, answer.status, "%s: %s", answer.write, answer.body)
	}
	s.storedPolicy(stored.Id, "")
}

// agentInEU is an agent config of the test's app in region eu, with no policy of its own.
func (s *RoutingPolicySuite) agentInEU() AgentConfig {
	return s.agentIn("eu")
}

// agentIn is an agent config of the test's app in region, with no policy of its own.
func (s *RoutingPolicySuite) agentIn(region string) AgentConfig {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "config-" + s.utils.uuid(), Mode: store.AgentModeVoice, Region: region}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))
	return AgentConfig{Id: config.ID, Name: config.Name}
}

// Catches check (c) reading only the agent's own region: an agent hands its conversation to its
// children, which run their models in their own regions.
func (s *ChildAgentsSuite) TestAStrictAgentWhoseChildRunsOutsideItsGeographyIsRefused() {
	for _, row := range []struct{ policy, region, childRegion, place string }{
		{"eu_only", "eu", "us", "the EU"},
		{"us_only", "us", "eu", "the US"},
	} {
		child := s.textConfig("echo/echo-model")
		s.change(child.Id, func(config *store.AgentConfig) { config.Region = row.childRegion })
		parent := map[string]any{"name": "lead-" + s.utils.uuid(), "mode": "text", "region": row.region, "routing_policy": row.policy,
			"agents": []ChildAgent{{Config: child.Name, Tool: "ask"}}}

		status, body := s.serverClient.call(http.MethodPost, "/v1/agents/configs", parent)
		message := s.refusedAt("agents[0].config", writeAnswer{write: "create " + row.policy, status: status, body: body})
		s.Contains(message, "the region of the agent config "+strconv.Quote(child.Name)+" is outside "+row.place+
			", where the routing_policy "+strconv.Quote(row.policy)+" keeps the work: set its region to "+strconv.Quote(row.region), row.policy)

		s.change(child.Id, func(config *store.AgentConfig) { config.Region = row.region })
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", parent, nil), row.policy)
	}
}

// Catches a child deleted from the store failing its strict parent's save: a deleted child runs
// nothing, so it cannot run outside the geography, and the parent stays editable.
func (s *ChildAgentsSuite) TestAStrictAgentWhoseChildWasDeletedStillSaves() {
	child := s.textConfig("echo/echo-model")
	s.change(child.Id, func(config *store.AgentConfig) { config.Region = "eu" })
	var parent AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "lead-" + s.utils.uuid(), "mode": "text", "region": "eu", "routing_policy": "eu_only",
		"agents": []ChildAgent{{Config: child.Name, Tool: "ask"}},
	}, &parent))
	s.Require().NoError(s.store.AgentConfigs.Delete(context.Background(), s.customerID(), child.Id))

	status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/configs/"+parent.Id,
		map[string]any{"instructions": "Be brief."})

	s.Equal(http.StatusOK, status, string(body))
}

// Catches a deleted child ending the child check: the children after it are still asked about, so
// a child that moved outside the geography is refused, and the refusal names its place in the list.
func (s *ChildAgentsSuite) TestAStrictAgentWhoseFirstChildWasDeletedStillHasItsLaterChildrenChecked() {
	gone := s.textConfig("echo/echo-model")
	moved := s.textConfig("echo/echo-model")
	for _, child := range []AgentConfig{gone, moved} {
		s.change(child.Id, func(config *store.AgentConfig) { config.Region = "eu" })
	}
	var parent AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "lead-" + s.utils.uuid(), "mode": "text", "region": "eu", "routing_policy": "eu_only",
		"agents": []ChildAgent{{Config: gone.Name, Tool: "ask"}, {Config: moved.Name, Tool: "ask_two"}},
	}, &parent))
	s.Require().NoError(s.store.AgentConfigs.Delete(context.Background(), s.customerID(), gone.Id))
	s.change(moved.Id, func(config *store.AgentConfig) { config.Region = "us" })

	status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/configs/"+parent.Id,
		map[string]any{"instructions": "Be brief."})

	message := s.refusedAt("agents[1].config", writeAnswer{write: "patch", status: status, body: body})
	s.Contains(message, `set its region to "eu"`)
}

// Catches a child running outside the geography its parent's policy keeps work in, which a save
// did not stop: a parent stored before the checks, or a child moved since. The run asks again,
// as it asks again about the child's mode.
func (s *ChildAgentsSuite) TestAChildOutsideItsStrictParentsGeographyIsAFailedToolCall() {
	children := map[string]string{}
	for _, tool := range fanned {
		children[tool] = s.text("echo/echo-model")
	}
	parent := s.parentOf(children, nil)
	s.change(parent, func(config *store.AgentConfig) { config.RoutingPolicy = string(shardmap.PolicyEUOnly) })

	run := s.run(CreateRunRequest{ConfigId: parent, Input: "review this"})

	s.Equal(len(fanned), strings.Count(run.FinalText, "tool: That did not work: the tool failed"), run.FinalText)
}

// Catches a parent deleted while it runs reading as a failed call: its app's policy decides then,
// so a child inside the app's geography still answers.
func (s *ChildAgentsSuite) TestAChildRunsUnderItsAppsPolicyWhenItsParentWasDeletedMeanwhile() {
	var child AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "agent-" + s.utils.uuid(), "mode": "text", "llm": "answering/answering-model", "region": "eu",
	}, &child))
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "lead-" + s.utils.uuid(), "mode": "text", "llm": "retiring/retiring-model", "region": "eu",
		"agents": []ChildAgent{{Config: child.Name, Tool: "ask"}},
	}, &created))
	parent := created.Id
	s.setAppPolicy(shardmap.PolicyEUOnly)
	s.retire = func() {
		s.Require().NoError(s.store.AgentConfigs.Delete(context.Background(), s.customerID(), parent))
	}

	run := s.run(CreateRunRequest{ConfigId: parent, Input: "review this"})

	s.NotContains(run.FinalText, "That did not work", run.FinalText)
	s.Contains(run.FinalText, "tool: answered in the eu", run.FinalText)
}

// An agent whose knowledge base is kept outside its app's geography cannot move there, since a
// knowledge base is never moved: the refusal says to create a new agent, not to set its region.
func (s *RegionsSuite) TestAnAgentWhoseKnowledgeBaseIsKeptOutsideItsAppsGeographyIsToldToCreateANewOne() {
	documents := []map[string]string{{"source": "refunds.md", "text": "Refunds take thirty days."}}
	status, agent, refusal := s.synced(map[string]any{"llm": haiku, "knowledge": documents})
	s.Require().Equal(http.StatusOK, status, refusal)
	s.setAppPolicy(shardmap.PolicyEUOnly)

	status, body := s.serverClient.call(http.MethodPatch, "/v1/agents/configs/"+agent.Id, map[string]any{"instructions": "Be brief."})
	message := s.refusedAt("region", writeAnswer{write: "patch", status: status, body: body})

	s.Contains(message, `create a new agent config with region "eu", because the knowledge base stays in the region "us"`)
	s.NotContains(message, `set region to "eu"`)
}

// Catches a sync of the same hash that answers "unchanged" for a config an older router stored
// without the policy: the SDK then fails on every start until agent.yaml changes.
func (s *ConfigsSuite) TestASyncOfTheSameHashStoresARoutingPolicyTheStoredConfigLacks() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "resident-" + s.utils.uuid(), Mode: store.AgentModeVoice,
		SyncHash: "v1"}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))

	var synced SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": config.Name, "hash": "v1", "routing_policy": "us_only"}, &synced))

	s.False(synced.Unchanged)
	s.storedPolicy(config.ID, "us_only")
}

// Catches a sync that leaves routing_policy out being read as an empty policy: the stored policy
// then differs from it, and the config is rewritten on every sync instead of answering unchanged.
func (s *ConfigsSuite) TestASyncOfTheSameHashWithoutAPolicyLeavesTheStoredPolicyAlone() {
	config := store.AgentConfig{CustomerID: s.customerID(), Name: "resident-" + s.utils.uuid(), Mode: store.AgentModeVoice,
		SyncHash: "v1", RoutingPolicy: "us_only"}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &config))

	var synced SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": config.Name, "hash": "v1"}, &synced))

	s.True(synced.Unchanged)
	s.storedPolicy(config.ID, "us_only")
}
