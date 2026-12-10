//go:build integration

package api

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	simulationpayload "github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

// SimulationsSuite covers writing down a conversation to put an agent through, running it,
// and reading what it came to.
type SimulationsSuite struct {
	RouterSuite
}

func TestSimulationsSuite(t *testing.T) {
	runSuite(t, new(SimulationsSuite))
}

// SimulationsShutDownSuite covers a run asked of a router whose simulation runner has
// stopped. It is a suite of its own because the runner stays stopped.
type SimulationsShutDownSuite struct {
	RouterSuite
}

func TestSimulationsShutDownSuite(t *testing.T) {
	runSuite(t, new(SimulationsShutDownSuite))
}

// SimulationsQueuedSuite covers a run put on the task queue, as cmd/router's runner puts it,
// rather than held in the process. It is a suite of its own because the queue is the
// runner's for the whole suite.
type SimulationsQueuedSuite struct {
	RouterSuite
}

func TestSimulationsQueuedSuite(t *testing.T) {
	runSuite(t, new(SimulationsQueuedSuite))
}

func (s *SimulationsQueuedSuite) SetupSuite() {
	s.simulationTasks = taskstest.New(s.T(), taskstest.Manual())
	s.RouterSuite.SetupSuite()
}

func (s *SimulationsQueuedSuite) TestARunWaitsOnTheQueueAndIsHadWhenItsTaskRuns() {
	s.useApp(s.data.createApp())
	var created simulationpayload.Simulation
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/simulations", simulationpayload.SimulationRequest{
		Name: "orders-" + s.utils.uuid(), ConfigId: s.data.createAgentConfig().Id,
		Scenario: "order a pizza", Assertion: "was one ordered?",
	}, &created))

	var started simulationpayload.SimulationRun
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(
		http.MethodPost, "/v1/agents/simulations/"+created.Id+"/run", nil, &started))
	s.Equal(simulationpayload.SimulationRunStateRunning, started.State)
	s.Equal(1, s.simulationTasks.PendingCount(), "the run waits on the queue, not in a goroutine of the request")

	s.Require().NoError(s.simulationTasks.Drain(s.T().Context()))

	var read simulationpayload.SimulationRun
	s.Require().Equal(http.StatusOK, s.serverClient.do(
		http.MethodGet, "/v1/agents/simulation-runs/"+started.Id, nil, &read))
	s.NotEqual(simulationpayload.SimulationRunStateRunning, read.State, "the queued task is what had the conversations")
	s.Require().NotNil(read.Conversations)
	s.Len(*read.Conversations, 1)
}

func (s *SimulationsShutDownSuite) TestARunAskedOfARouterThatIsShuttingDownIsUnavailable() {
	s.useApp(s.data.createApp())
	var created simulationpayload.Simulation
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/simulations", simulationpayload.SimulationRequest{
		Name: "sim-" + s.utils.uuid(), ConfigId: s.data.createAgentConfig().Id, Scenario: "ask about the weather",
		Assertion: "did the agent answer?",
	}, &created))
	s.router.simulations.Close()

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/simulations/"+created.Id+"/run", nil)

	s.Equal(http.StatusServiceUnavailable, status, string(body))
	s.Contains(string(body), `"type":"unavailable"`)
	s.NotContains(string(body), "simulation:")
}

func (s *SimulationsSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *SimulationsSuite) TestASimulationSurvivesBeingStoredAndReadBack() {
	agent := s.data.createAgentConfig()

	created := s.createSimulation(simulationpayload.SimulationRequest{
		Name: "orders", ConfigId: agent.Id,
		Scenario:  "order a pizza and then change your mind",
		Assertion: "did the agent cancel the order?", Variations: pointerTo(3),
		MaxTurns: pointerTo(4), Tags: &map[string]string{"project": "support"},
	})

	s.Require().NotEmpty(created.Id)
	read := s.simulation(created.Id)
	s.Equal("orders", read.Name)
	s.Equal(agent.Id, read.ConfigId)
	s.Equal("order a pizza and then change your mind", read.Scenario)
	s.Equal("did the agent cancel the order?", read.Assertion)
	s.Equal(3, read.Variations)
	s.Equal(4, read.MaxTurns)
	s.Equal(simulationpayload.SimulationMode("text"), read.Mode, "text is what a simulation is unless it says otherwise")
}

func (s *SimulationsSuite) TestTheAppsSimulationsAreListedBack() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))

	var listed []simulationpayload.Simulation
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/simulations", nil, &listed))

	named := make([]string, 0, len(listed))
	for _, simulation := range listed {
		named = append(named, simulation.Id)
	}
	s.Contains(named, created.Id)
}

func (s *SimulationsSuite) TestASimulationIsEditedWithoutBeingRewritten() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))

	edited := s.against(AgentConfig{Id: created.ConfigId})
	edited.Name = "renamed"
	edited.Scenario = "ask for a refund"
	var updated simulationpayload.Simulation
	s.Require().Equal(http.StatusOK, s.serverClient.do(
		http.MethodPut, "/v1/agents/simulations/"+created.Id, edited, &updated))

	s.Equal("renamed", updated.Name)
	s.Equal("ask for a refund", s.simulation(created.Id).Scenario)
}

func (s *SimulationsSuite) TestADeletedSimulationIsGone() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/simulations/"+created.Id, nil, nil))

	status, _ := s.serverClient.call(http.MethodGet, "/v1/agents/simulations/"+created.Id, nil)
	s.Equal(http.StatusNotFound, status)
}

func (s *SimulationsSuite) TestASimulationWithNothingToCheckIsRefusedNamingTheField() {
	s.refusesBlank("assertion",
		func(request *simulationpayload.SimulationRequest, text string) { request.Assertion = text })
}

func (s *SimulationsSuite) TestASimulationWithNothingToAskIsRefusedNamingTheField() {
	s.refusesBlank("scenario",
		func(request *simulationpayload.SimulationRequest, text string) { request.Scenario = text })
}

func (s *SimulationsSuite) TestASimulationWithoutANameIsRefusedNamingTheField() {
	s.refusesBlank("name",
		func(request *simulationpayload.SimulationRequest, text string) { request.Name = text })
}

func (s *SimulationsSuite) TestASimulationWithoutAnAgentIsRefusedNamingTheField() {
	s.refusesBlank("config_id",
		func(request *simulationpayload.SimulationRequest, text string) { request.ConfigId = text })
}

func (s *SimulationsSuite) TestEveryBlankFieldIsNamedInOneAnswer() {
	_, body := s.serverClient.call(http.MethodPost, "/v1/agents/simulations",
		simulationpayload.SimulationRequest{Name: " ", ConfigId: s.utils.uuid(), Scenario: "", Assertion: "  "})

	for _, field := range []string{"body.name", "body.scenario", "body.assertion"} {
		s.Contains(string(body), field)
	}
	s.NotContains(string(body), "body.config_id", "a field that is set is not named")
}

func (s *SimulationsSuite) TestBlankFieldsAndANumberOutOfRangeAreNamedInOneAnswer() {
	request := simulationpayload.SimulationRequest{Name: "   ", ConfigId: "", Scenario: "order a pizza",
		Assertion: "was one ordered?", Variations: pointerTo(11)}

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/simulations", request)

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `"code":"validation_failed"`)
	s.Contains(string(body), "expected string to be not blank (body.name")
	s.Contains(string(body), "expected string to be not blank (body.config_id")
	s.Contains(string(body), "expected number <= 10 (body.variations")
	s.NotContains(string(body), "body.scenario", "a field that says something is not named")
}

func (s *SimulationsSuite) TestASpaceAroundALetterIsAcceptedInAnyTextField() {
	for _, space := range []string{"\u00a0", "\u2003", "\v", "\u0085"} {
		request := s.against(s.data.createAgentConfig())
		request.Name, request.Scenario, request.Assertion = space+"a"+space, space+"b"+space, space+"c"+space

		status, body := s.serverClient.call(http.MethodPost, "/v1/agents/simulations", request)

		s.Equal(http.StatusCreated, status, "%q: %s", space, body)
	}
}

func (s *SimulationsSuite) TestOneCharacterIsEnoughForATextField() {
	request := s.against(s.data.createAgentConfig())
	request.Name, request.Scenario, request.Assertion = "a", "b", "c"

	created := s.createSimulation(request)

	s.Equal("a", created.Name)
}

func (s *SimulationsSuite) TestZeroAndTheMostVariationsAndTurnsAreAccepted() {
	agent := s.data.createAgentConfig()
	for _, bound := range [][2]int{{0, 0}, {10, 200}} {
		request := s.against(agent)
		request.Variations, request.MaxTurns = pointerTo(bound[0]), pointerTo(bound[1])

		var created simulationpayload.Simulation
		s.Equal(http.StatusCreated,
			s.serverClient.do(http.MethodPost, "/v1/agents/simulations", request, &created), "%v", bound)
	}
}

func (s *SimulationsSuite) TestANegativeOrTooLargeMaxTurnsIsRefusedNamingTheField() {
	agent := s.data.createAgentConfig()
	for turns, says := range map[int]string{-1: "expected number >= 0", 201: "expected number <= 200"} {
		request := s.against(agent)
		request.MaxTurns = pointerTo(turns)

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/simulations", request)

		s.Equal(http.StatusBadRequest, status, failure)
		s.Contains(failure, says+" (body.max_turns", turns)
	}
}

func (s *SimulationsSuite) TestATagKeyWithASpaceIsRefusedNamingTheField() {
	s.refusesTags(map[string]string{"bad key": "x"}, `the tag key "bad key" must have 1 to 64 characters`)
}

func (s *SimulationsSuite) TestATagValueThatIsTooLongIsRefusedNamingTheField() {
	s.refusesTags(map[string]string{"team": strings.Repeat("x", 257)}, `the value of the tag "team" must have 256 bytes or fewer`)
}

func (s *SimulationsSuite) TestMoreTagsThanAreAllowedIsRefusedNamingTheField() {
	tooMany := map[string]string{}
	for range 17 {
		tooMany[rand.Text()] = "x"
	}
	s.refusesTags(tooMany, "the number of tags must be 16 or fewer")
}

func (s *SimulationsSuite) TestTagsTheRollupsCanCarryAreStored() {
	request := s.against(s.data.createAgentConfig())
	request.Tags = &map[string]string{"team": "support", "env.name": "dev"}

	created := s.createSimulation(request)

	s.Equal(*request.Tags, *s.simulation(created.Id).Tags)
}

func (s *SimulationsSuite) TestTextAroundASimulationsFieldsIsTrimmedNotRefused() {
	request := s.against(s.data.createAgentConfig())
	request.Name = "  " + request.Name + "\t"
	request.Scenario = " order a pizza\n"
	request.Assertion = " was one ordered? "

	created := s.createSimulation(request)

	s.Equal("order a pizza", created.Scenario)
	s.Equal("was one ordered?", created.Assertion)
}

func (s *SimulationsSuite) TestAnEditThatBlanksAFieldIsRefusedAndLeavesTheSimulationAsItWas() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	edited := s.against(AgentConfig{Id: created.ConfigId})
	edited.Scenario = "  "

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/simulations/"+created.Id, edited)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "expected string to be not blank (body.scenario")
	s.Equal(created.Scenario, s.simulation(created.Id).Scenario)
	s.Equal(created.Name, s.simulation(created.Id).Name)
}

func (s *SimulationsSuite) TestAnEditWithTagsTheRollupsCannotCarryIsRefusedAndLeavesTheSimulationAsItWas() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	edited := s.against(AgentConfig{Id: created.ConfigId})
	edited.Tags = &map[string]string{"bad key": "x"}

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/simulations/"+created.Id, edited)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `the tag key "bad key" must have 1 to 64 characters`)
	s.Nil(s.simulation(created.Id).Tags)
	s.Equal(created.Name, s.simulation(created.Id).Name)
}

func (s *SimulationsSuite) TestAnEditToAnAgentThatIsNotThereIsRefused() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	edited := s.against(AgentConfig{Id: s.utils.uuid()})

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/agents/simulations/"+created.Id, edited)

	s.Equal(http.StatusNotFound, status)
	s.Contains(failure, agentConfigNotFound(edited.ConfigId).Message)
	s.Equal(created.ConfigId, s.simulation(created.Id).ConfigId)
}

func (s *SimulationsSuite) TestAnotherAppsAgentCannotBeNamedByASimulationOnCreateOrReplace() {
	theirs := s.data.createAgentConfig()
	s.useApp(s.data.createApp())
	own := s.createSimulation(s.against(s.data.createAgentConfig()))
	request := s.against(theirs)

	createStatus, createFailure := s.serverClient.failure(http.MethodPost, "/v1/agents/simulations", request)
	replaceStatus, replaceFailure := s.serverClient.failure(http.MethodPut, "/v1/agents/simulations/"+own.Id, request)

	s.Equal(http.StatusNotFound, createStatus)
	s.Contains(createFailure, agentConfigNotFound(theirs.Id).Message)
	s.Equal(http.StatusNotFound, replaceStatus)
	s.Contains(replaceFailure, agentConfigNotFound(theirs.Id).Message)
	s.Equal(own.ConfigId, s.simulation(own.Id).ConfigId, "the refused replace left the simulation as it was")
}

func (s *SimulationsSuite) TestAnotherAppsSimulationCannotBeReplaced() {
	theirs := s.createSimulation(s.against(s.data.createAgentConfig()))
	s.useApp(s.data.createApp())
	request := s.against(s.data.createAgentConfig())

	status, _ := s.serverClient.call(http.MethodPut, "/v1/agents/simulations/"+theirs.Id, request)

	s.Equal(http.StatusNotFound, status)
}

func (s *SimulationsSuite) TestASimulationAgainstAnAgentThatIsNotThereIsRefused() {
	missing := s.utils.uuid()
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/simulations",
		simulationpayload.SimulationRequest{Name: "orders", ConfigId: missing,
			Scenario: "order a pizza", Assertion: "was one ordered?"})

	s.Equal(http.StatusNotFound, status)
	s.Contains(failure, agentConfigNotFound(missing).Message)
}

func (s *SimulationsSuite) TestRunningASimulationStartsTheConversationsItAsksFor() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))

	var run simulationpayload.SimulationRun
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(
		http.MethodPost, "/v1/agents/simulations/"+created.Id+"/run", nil, &run))

	s.Equal(created.Id, run.SimulationId)
	s.Equal(1, run.Cases, "one way of asking, as the simulation was written")
	s.NotEmpty(run.State)
}

func (s *SimulationsSuite) TestARunIsReadBackWithTheConversationsItHad() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	started := s.run(created.Id)

	var read simulationpayload.SimulationRun
	s.Require().Equal(http.StatusOK, s.serverClient.do(
		http.MethodGet, "/v1/agents/simulation-runs/"+started.Id, nil, &read))

	s.Equal(started.Id, read.Id)
	s.NotNil(read.Conversations, "one run asked for by itself carries its transcripts")
}

// Defect: the router returned a failed run and conversation with only their error. A client then
// had only the text to identify the failure.
func (s *SimulationsSuite) TestARunAndItsConversationsAreReadBackWithTheirErrorCodes() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	ctx := s.T().Context()
	run := store.SimulationRun{CustomerID: s.customerID(), SimulationID: created.Id, Mode: store.SimulationText}
	s.Require().NoError(s.store.SimulationRuns.Start(ctx, &run, []store.SimulationCase{{Scenario: "Ask for a refund."}}, time.Minute))
	cases, err := s.store.SimulationCases.Select(ctx, run.ID)
	s.Require().NoError(err)
	kase := cases[0]
	kase.State, kase.Error, kase.ErrorCode = store.SimulationErrored, "the agent did not answer", errcode.ModelFailed
	s.Require().NoError(s.store.SimulationCases.Finish(ctx, kase))
	run.State, run.Error, run.ErrorCode = store.SimulationErrored, "the router failed to start the run: run the simulation again", errcode.InternalError
	s.Require().NoError(s.store.SimulationRuns.Finish(ctx, run))

	var read simulationpayload.SimulationRun
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/simulation-runs/"+run.ID, nil, &read))

	s.Require().NotNil(read.ErrorCode)
	s.Equal(errcode.InternalError, *read.ErrorCode)
	s.Require().NotNil(read.Conversations)
	s.Require().Len(*read.Conversations, 1)
	s.Require().NotNil((*read.Conversations)[0].ErrorCode)
	s.Equal(errcode.ModelFailed, *(*read.Conversations)[0].ErrorCode)
}

func (s *SimulationsSuite) TestTheLogOfRunsIsNotOneOfTheRuns() {
	// A run named "runs" would otherwise be the log, and the log would never be reachable.
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	started := s.run(created.Id)

	var log []simulationpayload.SimulationRun
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/agents/simulation-runs?simulation_id="+created.Id, nil, &log))

	ran := make([]string, 0, len(log))
	for _, run := range log {
		ran = append(ran, run.Id)
	}
	s.Contains(ran, started.Id)
	s.Nil(log[0].Conversations, "a log of fifty runs is not fifty transcripts")
}

func (s *SimulationsSuite) TestAListOfRunsIsAskedForUpToFiveHundred() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	s.run(created.Id)
	newest := s.run(created.Id)

	for limit, held := range map[string]int{"1": 1, "500": 2} {
		var log []simulationpayload.SimulationRun
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
			"/v1/agents/simulation-runs?simulation_id="+created.Id+"&limit="+limit, nil, &log))
		s.Require().Len(log, held, limit)
		s.Equal(newest.Id, log[0].Id, "newest first")
	}
	for _, limit := range []string{"0", "-1", "501", "1000000000"} {
		status, answered := s.serverClient.failure(http.MethodGet, "/v1/agents/simulation-runs?limit="+limit, nil)
		s.Equal(http.StatusBadRequest, status, limit)
		s.Contains(answered, "limit", limit)
	}
}

func (s *SimulationsSuite) TestARunNobodyStartedIsNotFound() {
	status, _ := s.serverClient.call(http.MethodGet, "/v1/agents/simulation-runs/"+s.utils.uuid(), nil)

	s.Equal(http.StatusNotFound, status)
}

func (s *SimulationsSuite) TestAnotherAppsSimulationIsNotFound() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/simulations/"+created.Id, nil, nil)
	})
}

func (s *SimulationsSuite) TestOnlyTheAppsOwnBackendMayWriteASimulation() {
	agent := s.data.createAgentConfig()

	s.assertPosture(serverOnly, func(as *testClient) int {
		status, _ := as.call(http.MethodPost, "/v1/agents/simulations", s.against(agent))
		return status
	})
}

func (s *SimulationsSuite) TestASimulationTheDatabaseCannotStoreIsAnsweredAsInternalWithNothingOfTheDatabase() {
	request := s.against(s.data.createAgentConfig())
	s.failQueries(`INSERT INTO "simulations"`)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/simulations", request)

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "simulations")
	s.NotContains(string(body), "deadline")
}

func (s *SimulationsSuite) TestASimulationTheDatabaseCannotEditIsAnsweredAsInternalWithNothingOfTheDatabase() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	s.failQueries(`UPDATE "simulations"`)

	status, body := s.serverClient.call(http.MethodPut, "/v1/agents/simulations/"+created.Id,
		s.against(AgentConfig{Id: created.ConfigId}))

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "simulations")
	s.NotContains(string(body), "deadline")
}

func (s *SimulationsSuite) TestARunTheDatabaseCannotStartIsAnsweredAsInternalWithNothingOfTheDatabase() {
	created := s.createSimulation(s.against(s.data.createAgentConfig()))
	s.failQueries(`INSERT INTO "simulation_runs"`)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/simulations/"+created.Id+"/run", nil)

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "simulation_runs")
	s.NotContains(string(body), "deadline")
}

func (s *SimulationsSuite) TestARunBeyondTheRunsTheRouterHasAtOnceIsAskedToWait() {
	// The caller takes a minute over each thing it says, so every run is still going when the
	// next one is asked for.
	request := s.against(s.data.createAgentConfig())
	request.CallerTarget = pointerTo("stuck/stuck-model")

	status, payload := http.StatusAccepted, []byte(nil)
	for range 10 {
		created := s.createSimulation(request)
		status, payload = s.serverClient.call(http.MethodPost, "/v1/agents/simulations/"+created.Id+"/run", nil)
		if status != http.StatusAccepted {
			break
		}
		var run simulationpayload.SimulationRun
		s.Require().NoError(json.Unmarshal(payload, &run))
		s.T().Cleanup(func() {
			s.serverClient.do(http.MethodPost, "/v1/agents/simulation-runs/"+run.Id+"/cancel", nil, nil)
		})
	}

	s.Equal(http.StatusTooManyRequests, status, string(payload))
	s.Contains(string(payload), `"type":"rate_limited"`)
	s.NotContains(string(payload), "simulation:")
}

func (s *SimulationsSuite) TestANegativeOrTooLargeVariationsIsRefusedSayingHowMany() {
	agent := s.data.createAgentConfig()
	for variations, says := range map[int]string{-1: "expected number >= 0", 11: "expected number <= 10"} {
		request := s.against(agent)
		request.Variations = pointerTo(variations)

		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/simulations", request)

		s.Equal(http.StatusBadRequest, status, failure)
		s.Contains(failure, says+" (body.variations", variations)
	}
}

// refusesBlank sends a simulation whose one field is empty and then only spaces, to create
// and to replace, and expects a 400 that names the field as the caller sent it.
func (s *SimulationsSuite) refusesBlank(field string, blank func(*simulationpayload.SimulationRequest, string)) {
	agent := s.data.createAgentConfig()
	created := s.createSimulation(s.against(agent))
	for _, text := range []string{"", "   ", "\t\n", "\u00a0", "\u2003", "\v", "\u0085"} {
		request := s.against(agent)
		blank(&request, text)
		for method, path := range map[string]string{
			http.MethodPost: "/v1/agents/simulations",
			http.MethodPut:  "/v1/agents/simulations/" + created.Id,
		} {
			status, failure := s.serverClient.failure(method, path, request)

			s.Equal(http.StatusBadRequest, status, "%s %q: %s", method, text, failure)
			s.Contains(failure, "expected string to be not blank (body."+field, "%s %q", method, text)
		}
	}
}

// refusesTags sends a simulation carrying tags and expects a 400 that names body.tags and says
// what is wrong with them.
func (s *SimulationsSuite) refusesTags(tags map[string]string, message string) {
	request := s.against(s.data.createAgentConfig())
	request.Tags = &tags

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/simulations", request)

	s.Equal(http.StatusBadRequest, status, failure)
	s.Contains(failure, message)
	s.Contains(failure, "(body.tags")
}

// against is a simulation to put one agent through, named so that two tests' rows are not
// each other's.
func (s *SimulationsSuite) against(agent AgentConfig) simulationpayload.SimulationRequest {
	return simulationpayload.SimulationRequest{
		Name: "orders-" + s.utils.uuid(), ConfigId: agent.Id,
		Scenario: "order a pizza", Assertion: "was one ordered?",
	}
}

func (s *SimulationsSuite) createSimulation(request simulationpayload.SimulationRequest) simulationpayload.Simulation {
	var created simulationpayload.Simulation
	s.Require().Equal(http.StatusCreated,
		s.serverClient.do(http.MethodPost, "/v1/agents/simulations", request, &created))
	return created
}

func (s *SimulationsSuite) simulation(id string) simulationpayload.Simulation {
	var read simulationpayload.Simulation
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/simulations/"+id, nil, &read))
	return read
}

func (s *SimulationsSuite) run(id string) simulationpayload.SimulationRun {
	var started simulationpayload.SimulationRun
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(
		http.MethodPost, "/v1/agents/simulations/"+id+"/run", nil, &started))
	return started
}
