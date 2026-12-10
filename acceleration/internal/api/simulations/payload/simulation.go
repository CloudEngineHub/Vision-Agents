// Package payload holds the wire types of the simulation operations, and how they are
// read from and written to the store.
package payload

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

type ListSimulationsInput struct{}

type ListSimulationsOutput struct {
	Body []Simulation `nullable:"false"`
}

type CreateSimulationInput struct {
	Body SimulationRequest
}

type CreateSimulationOutput struct {
	Body Simulation
}

type GetSimulationInput struct {
	Id string `path:"id" doc:"The ID of the simulation."`
}

type GetSimulationOutput struct {
	Body Simulation
}

type UpdateSimulationInput struct {
	Id   string `path:"id" doc:"The ID of the simulation."`
	Body SimulationRequest
}

type UpdateSimulationOutput struct {
	Body Simulation
}

type DeleteSimulationInput struct {
	Id string `path:"id" doc:"The ID of the simulation."`
}

type DeleteSimulationOutput struct{}

type RunSimulationInput struct {
	Id string `path:"id" doc:"The ID of the simulation."`
}

type RunSimulationOutput struct {
	Body SimulationRun
}

type ListSimulationRunsInput struct {
	SimulationId schema.OptionalParam[string]                        `query:"simulation_id" doc:"The ID of a simulation. If you set it, the list has only the runs of this simulation."`
	State        schema.OptionalParam[ListSimulationRunsParamsState] `query:"state" doc:"If you set it, the list has only the runs in this state." enum:"running,passed,failed,cancelled,errored"`
	Limit        schema.OptionalParam[int]                           `query:"limit" doc:"The maximum number of runs in the list. Defaults to 50." minimum:"1" maximum:"500"`
}

type ListSimulationRunsOutput struct {
	Body []SimulationRun `nullable:"false"`
}

type GetSimulationRunInput struct {
	Id string `path:"id" doc:"The ID of the simulation run."`
}

type GetSimulationRunOutput struct {
	Body SimulationRun
}

type CancelSimulationRunInput struct {
	Id string `path:"id" doc:"The ID of the simulation run."`
}

type CancelSimulationRunOutput struct {
	Body SimulationRun
}

// Simulation is the Simulation schema.
type Simulation struct {
	Assertion    string             `json:"assertion"`
	CallerStt    *string            `json:"caller_stt,omitempty"`
	CallerTarget *string            `json:"caller_target,omitempty"`
	CallerTts    *string            `json:"caller_tts,omitempty"`
	CallerVoice  *string            `json:"caller_voice,omitempty"`
	ConfigId     string             `json:"config_id"`
	CreatedAt    time.Time          `json:"created_at"`
	Id           string             `json:"id"`
	JudgeTarget  *string            `json:"judge_target,omitempty"`
	MaxTurns     int                `json:"max_turns"`
	Mode         SimulationMode     `json:"mode" enum:"text,audio"`
	Name         string             `json:"name"`
	Scenario     string             `json:"scenario"`
	Tags         *map[string]string `json:"tags,omitempty"`
	UpdatedAt    *time.Time         `json:"updated_at,omitempty"`
	Variations   int                `json:"variations"`
}

func (*Simulation) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_turns"].Format = ""
	schema.Properties["variations"].Format = ""
	return schema
}

// SimulationRequest is the SimulationRequest schema.
type SimulationRequest struct {
	Assertion    string                 `json:"assertion" validate:"notblank" doc:"A statement that must be true at the end of a conversation for the conversation to pass. The judge model checks it."`
	CallerStt    *string                `json:"caller_stt,omitempty" doc:"The routing target of the transcriber that the simulated caller uses to hear the agent. Defaults to en-low-latency. Only an audio simulation uses it."`
	CallerTarget *string                `json:"caller_target,omitempty" doc:"The routing target of the model that plays the caller. Defaults to llm-scenario-runner."`
	CallerTts    *string                `json:"caller_tts,omitempty" doc:"The routing target of the voice model of the simulated caller. Defaults to en-low-latency. Only an audio simulation uses it."`
	CallerVoice  *string                `json:"caller_voice,omitempty" doc:"The voice of the simulated caller. Only an audio simulation uses it."`
	ConfigId     string                 `json:"config_id" validate:"notblank" doc:"The ID of the agent config to test."`
	JudgeTarget  *string                `json:"judge_target,omitempty" doc:"The routing target of the judge model, which decides if each conversation passed. Defaults to llm-judge."`
	MaxTurns     *int                   `json:"max_turns,omitempty" minimum:"0" maximum:"200" doc:"The maximum number of times that the simulated caller speaks in a conversation. Defaults to 12. The value 0 means 12."`
	Mode         *SimulationRequestMode `json:"mode,omitempty" doc:"How the simulated caller talks to the agent. With text, the caller sends text. With audio, the caller speaks, and the agent uses its full audio pipeline. Defaults to text." enum:"text,audio"`
	Name         string                 `json:"name" validate:"notblank" doc:"The name of the simulation."`
	Scenario     string                 `json:"scenario" validate:"notblank" doc:"The goal of the simulated caller, in your own words. The caller model uses it as a brief and replies to what the agent says."`
	Tags         *map[string]string     `json:"tags,omitempty"`
	Variations   *int                   `json:"variations,omitempty" minimum:"0" maximum:"10" doc:"The number of wordings of the scenario that one run tries, each in its own conversation. The first wording is the scenario as written. Defaults to 1. The value 0 means 1."`
}

func (*SimulationRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_turns"].Format = ""
	schema.Properties["variations"].Format = ""
	return schema
}

// Validate refuses tags the cost rollups cannot carry. Whether config_id names an agent config
// is left to the handler, since only the store can say.
func (r *SimulationRequest) Validate(_ context.Context) error {
	if r.Tags == nil {
		return nil
	}
	if err := routing.Tags(*r.Tags).Validate(); err != nil {
		return field.List(field.Invalid("tags", err.Error(), nil)).Err()
	}
	return nil
}

// SimulationMode is the SimulationMode schema.
type SimulationMode string

// Defines values for SimulationMode.
const (
	SimulationModeAudio SimulationMode = "audio"
	SimulationModeText  SimulationMode = "text"
)

// Valid indicates whether the value is a known member of the SimulationMode enum.
func (e SimulationMode) Valid() bool {
	switch e {
	case SimulationModeAudio:
		return true
	case SimulationModeText:
		return true
	default:
		return false
	}
}

// SimulationRequestMode is the SimulationRequestMode schema.
type SimulationRequestMode string

// Defines values for SimulationRequestMode.
const (
	SimulationRequestModeAudio SimulationRequestMode = "audio"
	SimulationRequestModeText  SimulationRequestMode = "text"
)

// Valid indicates whether the value is a known member of the SimulationRequestMode enum.
func (e SimulationRequestMode) Valid() bool {
	switch e {
	case SimulationRequestModeAudio:
		return true
	case SimulationRequestModeText:
		return true
	default:
		return false
	}
}

// SimulationCase is the SimulationCase schema.
type SimulationCase struct {
	CallId     *string              `json:"call_id,omitempty" doc:"The ID of the session of the conversation. The router sets it when the session starts, so you can watch a conversation in progress."`
	Ended      *SimulationCaseEnded `json:"ended,omitempty" doc:"Why the conversation stopped. With complete, the simulated caller asked all that it had to ask. With turns, the caller used all its turns. With timeout, the time of the conversation or of the run ended, or the run was cancelled. With failed, an error stopped the conversation: the agent did not answer, or the simulated caller failed." enum:"complete,turns,timeout,failed"`
	Error      *string              `json:"error,omitempty" doc:"The error that stopped the conversation or the ruling."`
	ErrorCode  *string              `json:"error_code,omitempty" doc:"The code of the error. A caller can use it to select an action. It is a code of the error envelope, for example model_failed, not_configured or insufficient_credits. The field is absent when error is absent. An older conversation can have error and no error_code."`
	FinishedAt *time.Time           `json:"finished_at,omitempty"`
	Id         string               `json:"id"`
	Passed     *bool                `json:"passed,omitempty" doc:"The ruling of the judge. It is absent if the judge gave no ruling."`
	Scenario   string               `json:"scenario" doc:"The wording of the scenario in this conversation."`
	Score      *int                 `json:"score,omitempty" doc:"The confidence of the judge in the ruling, from 1 to 5."`
	StartedAt  time.Time            `json:"started_at"`
	State      SimulationCaseState  `json:"state" enum:"pending,running,passed,failed,errored,cancelled"`
	Transcript *[]SimulationLine    `json:"transcript,omitempty"`
	Turns      int                  `json:"turns" doc:"The number of times that the simulated caller spoke."`
	Variation  int                  `json:"variation" doc:"The index of the wording of the scenario. The first index is 0. The conversations of a run are sorted by this index."`
	Verdict    *string              `json:"verdict,omitempty" doc:"The reason of the judge for the ruling."`
}

func (*SimulationCase) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["score"].Format = ""
	schema.Properties["turns"].Format = ""
	schema.Properties["variation"].Format = ""
	return schema
}

// SimulationCaseEnded is the SimulationCaseEnded schema.
type SimulationCaseEnded string

// Defines values for SimulationCaseEnded.
const (
	SimulationCaseEndedComplete SimulationCaseEnded = "complete"
	SimulationCaseEndedFailed   SimulationCaseEnded = "failed"
	SimulationCaseEndedTimeout  SimulationCaseEnded = "timeout"
	SimulationCaseEndedTurns    SimulationCaseEnded = "turns"
)

// Valid indicates whether the value is a known member of the SimulationCaseEnded enum.
func (e SimulationCaseEnded) Valid() bool {
	switch e {
	case SimulationCaseEndedComplete:
		return true
	case SimulationCaseEndedFailed:
		return true
	case SimulationCaseEndedTimeout:
		return true
	case SimulationCaseEndedTurns:
		return true
	default:
		return false
	}
}

// SimulationCaseState is the SimulationCaseState schema.
type SimulationCaseState string

// Defines values for SimulationCaseState.
const (
	SimulationCaseStateCancelled SimulationCaseState = "cancelled"
	SimulationCaseStateErrored   SimulationCaseState = "errored"
	SimulationCaseStateFailed    SimulationCaseState = "failed"
	SimulationCaseStatePassed    SimulationCaseState = "passed"
	SimulationCaseStatePending   SimulationCaseState = "pending"
	SimulationCaseStateRunning   SimulationCaseState = "running"
)

// Valid indicates whether the value is a known member of the SimulationCaseState enum.
func (e SimulationCaseState) Valid() bool {
	switch e {
	case SimulationCaseStateCancelled:
		return true
	case SimulationCaseStateErrored:
		return true
	case SimulationCaseStateFailed:
		return true
	case SimulationCaseStatePassed:
		return true
	case SimulationCaseStatePending:
		return true
	case SimulationCaseStateRunning:
		return true
	default:
		return false
	}
}

// SimulationLine is the SimulationLine schema.
type SimulationLine struct {
	At       *time.Time `json:"at,omitempty"`
	Caller   bool       `json:"caller" doc:"If true, the simulated caller said the line."`
	Intended *string    `json:"intended,omitempty" doc:"The text that the agent wrote for the line. It can differ from text, which is the text that the simulated caller heard. Only an audio simulation has it."`
	Text     string     `json:"text"`
}

// SimulationRun is the SimulationRun schema.
type SimulationRun struct {
	Assertion     *string            `json:"assertion,omitempty" doc:"The assertion of the simulation when the run started. An update of the simulation does not change it."`
	Cases         int                `json:"cases" doc:"The number of conversations in the run."`
	ConfigId      *string            `json:"config_id,omitempty" doc:"The ID of the agent config that the run tests."`
	Conversations *[]SimulationCase  `json:"conversations,omitempty" doc:"The conversations of the run. Only getSimulationRun returns them."`
	Error         *string            `json:"error,omitempty" doc:"The error that stopped the run."`
	ErrorCode     *string            `json:"error_code,omitempty" doc:"The code of the error. A caller can use it to select an action. It is a code of the error envelope, for example internal_error or unavailable. unavailable means that the router stopped while it ran the simulation. Start the run again. The field is absent when error is absent. An older run can have error and no error_code."`
	Failed        int                `json:"failed"`
	FinishedAt    *time.Time         `json:"finished_at,omitempty"`
	Id            string             `json:"id"`
	JudgeTarget   *string            `json:"judge_target,omitempty"`
	Mode          *SimulationRunMode `json:"mode,omitempty" enum:"text,audio"`
	Passed        int                `json:"passed"`
	Scenario      *string            `json:"scenario,omitempty"`
	SimulationId  string             `json:"simulation_id"`
	StartedAt     time.Time          `json:"started_at"`
	State         SimulationRunState `json:"state" doc:"The state of the run. With running, the run is in progress. With passed, all conversations passed. With failed, all conversations have a ruling. At least one conversation did not pass. With cancelled, the run stopped before all conversations had a ruling. With errored, at least one conversation has no ruling because of an error." enum:"running,passed,failed,cancelled,errored"`
}

func (*SimulationRun) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["cases"].Format = ""
	schema.Properties["failed"].Format = ""
	schema.Properties["passed"].Format = ""
	return schema
}

// SimulationRunMode is the SimulationRunMode schema.
type SimulationRunMode string

// Defines values for SimulationRunMode.
const (
	SimulationRunModeAudio SimulationRunMode = "audio"
	SimulationRunModeText  SimulationRunMode = "text"
)

// Valid indicates whether the value is a known member of the SimulationRunMode enum.
func (e SimulationRunMode) Valid() bool {
	switch e {
	case SimulationRunModeAudio:
		return true
	case SimulationRunModeText:
		return true
	default:
		return false
	}
}

// SimulationRunState is the SimulationRunState schema.
type SimulationRunState string

// Defines values for SimulationRunState.
const (
	SimulationRunStateCancelled SimulationRunState = "cancelled"
	SimulationRunStateErrored   SimulationRunState = "errored"
	SimulationRunStateFailed    SimulationRunState = "failed"
	SimulationRunStatePassed    SimulationRunState = "passed"
	SimulationRunStateRunning   SimulationRunState = "running"
)

// Valid indicates whether the value is a known member of the SimulationRunState enum.
func (e SimulationRunState) Valid() bool {
	switch e {
	case SimulationRunStateCancelled:
		return true
	case SimulationRunStateErrored:
		return true
	case SimulationRunStateFailed:
		return true
	case SimulationRunStatePassed:
		return true
	case SimulationRunStateRunning:
		return true
	default:
		return false
	}
}

// ListSimulationRunsParamsState is the ListSimulationRunsParamsState schema.
type ListSimulationRunsParamsState string

// Defines values for ListSimulationRunsParamsState.
const (
	ListSimulationRunsParamsStateCancelled ListSimulationRunsParamsState = "cancelled"
	ListSimulationRunsParamsStateErrored   ListSimulationRunsParamsState = "errored"
	ListSimulationRunsParamsStateFailed    ListSimulationRunsParamsState = "failed"
	ListSimulationRunsParamsStatePassed    ListSimulationRunsParamsState = "passed"
	ListSimulationRunsParamsStateRunning   ListSimulationRunsParamsState = "running"
)

// Valid indicates whether the value is a known member of the ListSimulationRunsParamsState enum.
func (e ListSimulationRunsParamsState) Valid() bool {
	switch e {
	case ListSimulationRunsParamsStateCancelled:
		return true
	case ListSimulationRunsParamsStateErrored:
		return true
	case ListSimulationRunsParamsStateFailed:
		return true
	case ListSimulationRunsParamsStatePassed:
		return true
	case ListSimulationRunsParamsStateRunning:
		return true
	default:
		return false
	}
}
