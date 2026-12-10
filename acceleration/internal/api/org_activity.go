package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// activityWindow is how far back an organization's activity is read when the caller names no
// start, a month, and activityHorizon how far it may be: three months, so one read scans a
// bounded part of every shard's requests. Both are judgements, not measurements.
const (
	activityWindow  = 30 * 24 * time.Hour
	activityHorizon = 90 * 24 * time.Hour
)

// latestSessions is how many of an organization's newest sessions an activity read lists: a
// page a person reads at a glance. A judgement, not a measurement.
const latestSessions = 20

// steadyDays is how many days with conversations or model calls make an organization a
// steady user rather than one trying it out. A judgement, not a measurement.
const steadyDays = 3

var (
	errNoActivity      = notConfigured("activity", "this deployment cannot read activity")
	errActivityHorizon = invalidRequest("since must be 90 days ago or later")
)

// ActivityStep is how far an organization has got with Agents.
type ActivityStep string

const (
	activityStepNone           ActivityStep = "none"
	activityStepDashboardReads ActivityStep = activity.AreaDashboardReads
	activityStepAgentSetup     ActivityStep = activity.AreaAgentSetup
	activityStepWorkers        ActivityStep = activity.AreaWorkers
	activityStepConversations  ActivityStep = activity.AreaConversations
	activityStepVoiceVideo     ActivityStep = activity.AreaVoiceVideo
	activityStepPhoneSMS       ActivityStep = activity.AreaPhoneSMS
	activityStepSteadyUse      ActivityStep = "steady_use"
)

func (ActivityStep) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ActivityStep",
		"The furthest step of an organization from since on. The steps in order: none, dashboard_reads, "+
			"agent_setup, workers, conversations, voice_video, phone_sms, steady_use. With steady_use, the "+
			"router answered conversations or model calls of the organization on 3 UTC days or more. A step counts only "+
			"answered requests.",
		string(activityStepNone), string(activityStepDashboardReads), string(activityStepAgentSetup),
		string(activityStepWorkers), string(activityStepConversations), string(activityStepVoiceVideo),
		string(activityStepPhoneSMS), string(activityStepSteadyUse))
}

// ActivityArea is what an organization's apps did in one area of the API from one client.
type ActivityArea struct {
	Area            string    `json:"area" doc:"The area of the API, for example agent_setup or conversations."`
	Client          string    `json:"client" doc:"The client of the requests. With dashboard, cli, sdk or api, the requests came from this client. With router, the router did the work for the app, for example the run of a scheduled task, a call of a campaign, a simulation run or a forward to the endpoint of the app."`
	FirstAt         time.Time `json:"first_at" doc:"The time of the first request."`
	LastAt          time.Time `json:"last_at" doc:"The time of the last request."`
	Requests        int64     `json:"requests" doc:"The number of requests, including refused requests."`
	Refused         int64     `json:"refused" doc:"The number of requests with a response status of 400 or higher."`
	LastRefusalCode string    `json:"last_refusal_code" doc:"The error code of the last refused request. It is empty if no request was refused."`
}

// ActivityStepDay is a step an organization reached and the day it first did.
type ActivityStepDay struct {
	Step          string `json:"step" enum:"dashboard_reads,agent_setup,workers,conversations,voice_video,phone_sms" doc:"A step of the organization, one of the values of furthest_step. A step is a stage of the use of Agents, and each step here is the area of the API with the same name. The values none and steady_use do not appear here."`
	FirstAnswered string `json:"first_answered" format:"date" doc:"The UTC day of the first answered request in the API area with the name of the step, as YYYY-MM-DD. It can be before since."`
}

// ActivityMeter is what an organization's apps' work of one modality came to.
type ActivityMeter struct {
	Meter        string `json:"meter" doc:"The modality, for example llm, tts, runtime or sandbox."`
	Requests     int64  `json:"requests" doc:"The number of requests. It is 0 for runtime and sandbox."`
	InputTokens  int64  `json:"input_tokens" doc:"The number of input tokens, including cached tokens."`
	OutputTokens int64  `json:"output_tokens" doc:"The number of output tokens."`
	AudioMs      int64  `json:"audio_ms" doc:"The billable audio, transcribed or made, in milliseconds."`
	Characters   int64  `json:"characters" doc:"The billable text, in characters."`
	DurationMs   int64  `json:"duration_ms" doc:"The duration of the work, in milliseconds. For runtime and sandbox, it is the time that the work ran."`
	CostMicros   int64  `json:"cost_micros" doc:"The charge, in millionths of a dollar."`
}

// ActivitySessions is the sessions an organization's apps opened, on every shard.
type ActivitySessions struct {
	Opened  int64             `json:"opened" doc:"The number of opened sessions, including running sessions."`
	Running int64             `json:"running" doc:"The number of these sessions that did not end."`
	Ended   []ActivityEnding  `json:"ended" doc:"The number of ended sessions for each end reason. The sessions with no recorded reason are first."`
	Latest  []ActivitySession `json:"latest" doc:"The 20 last opened sessions, newest first."`
}

// ActivityEnding is how many of an organization's sessions ended for one reason.
type ActivityEnding struct {
	EndReason *SessionEndReason `json:"end_reason,omitempty" doc:"The end reason. It is absent for the sessions that ended with no recorded reason."`
	Sessions  int64             `json:"sessions" doc:"The number of sessions that ended with this reason."`
}

// ActivitySession is one session of an organization's, enough to find it by.
type ActivitySession struct {
	ID        string            `json:"id" doc:"The ID of the session."`
	AppID     string            `json:"app_id" doc:"The ID of the app of the session."`
	AgentName string            `json:"agent_name" doc:"The name of the agent config of the session."`
	Modality  string            `json:"modality" doc:"The modality of the session. Available values: \"text\", \"voice\", \"video\"."`
	CreatedAt time.Time         `json:"created_at" doc:"The time when the session opened."`
	ClosedAt  *time.Time        `json:"closed_at,omitempty" doc:"The time when the session ended. It is absent while the session runs."`
	EndReason *SessionEndReason `json:"end_reason,omitempty" doc:"The end reason. It is absent while the session runs, and for a session that ended with no recorded reason."`
}

// ActivityLatency is how long one leg of an organization's turns took.
type ActivityLatency struct {
	Leg   string   `json:"leg" doc:"The leg of the turn. With stt_latency, it is the time that the speech-to-text vendor used to decode the final transcript of the turn. With llm_ttft, it is the time from the request to the model to its first token. With tts_ttfb, it is the time from the first sentence to its first audio. With roundtrip, it is the time from the final transcript to the first published audio."`
	Turns int64    `json:"turns" doc:"The number of turns with this leg."`
	P50Ms *float64 `json:"p50_ms,omitempty" nullable:"true" doc:"The median, in milliseconds. It is absent if no turn had this leg."`
	P95Ms *float64 `json:"p95_ms,omitempty" nullable:"true" doc:"The 95th percentile, in milliseconds. It is absent if no turn had this leg."`
	P99Ms *float64 `json:"p99_ms,omitempty" nullable:"true" doc:"The 99th percentile, in milliseconds. It is absent if no turn had this leg."`
}

// OrganizationActivity is whether an organization tried Agents, how far it got and how much
// it used.
type OrganizationActivity struct {
	OrganizationId string            `json:"organization_id" doc:"The ID of the organization."`
	Since          time.Time         `json:"since" doc:"The start of the time range. Areas use UTC days, so they include all of the day of since."`
	FurthestStep   ActivityStep      `json:"furthest_step"`
	Steps          []ActivityStepDay `json:"steps" doc:"One item for each step that the organization reached, in the order of furthest_step. A step is a stage of the use of Agents, and the organization reaches it with an answered request in the API area of the same name. Each item has the day of the first such request, also from before since."`
	FirstSeen      *time.Time        `json:"first_seen,omitempty" doc:"The time of the first request in any area, from since on. It is absent if there are no requests."`
	LastSeen       *time.Time        `json:"last_seen,omitempty" doc:"The time of the last request in any area. It is absent if there are no requests."`
	Areas          []ActivityArea    `json:"areas" doc:"The requests of the apps of the organization for each area and client, from since on, by area, then by client."`
	Meters         []ActivityMeter   `json:"meters" doc:"The work of the apps of the organization for each modality, from since on, from the shards in shards."`
	Shards         []string          `json:"shards" doc:"The names of the shards that the router reads meters and sessions from, this shard first. If the deployment sets no shards, the list has only this shard, with a digest as its name. The router reads areas from all shards."`
	Sessions       ActivitySessions  `json:"sessions" doc:"The sessions that the apps of the organization opened from since on, from the shards in shards."`
	Latency        []ActivityLatency `json:"latency" doc:"The latency of the turns of the apps of the organization for all agents, one item for each leg: stt_latency, llm_ttft, tts_ttfb, then roundtrip. The router groups turns by the hour when they started, so the list includes all of the hour of since. The percentiles have an error of 5% or lower."`
}

type organizationActivityRequest struct {
	OrgID string                   `path:"org_id" maxLength:"255" doc:"The ID of the organization."`
	Since optionalParam[time.Time] `query:"since" doc:"The start of the time range. It must be 90 days ago or later. Defaults to 30 days ago."`
}

type organizationActivityResponse struct {
	Body OrganizationActivity
}

// getOrganizationActivity reads what an organization's apps did and used. An organization
// with nothing recorded is answered with empty lists, so a digest can say it has not started.
func (s *Server) getOrganizationActivity(ctx context.Context, request *organizationActivityRequest) (*organizationActivityResponse, error) {
	if s.store == nil {
		return nil, errNoActivity
	}
	now := time.Now()
	since := now.Add(-activityWindow)
	if named := request.Since.ptr(); named != nil {
		since = *named
	}
	if since.Before(now.Add(-activityHorizon)) {
		return nil, errActivityHorizon
	}
	apps, err := s.store.Apps.ActivityApps(ctx, request.OrgID)
	if err != nil {
		return nil, err
	}
	areas, err := s.store.Activities.Areas(ctx, apps, since)
	if err != nil {
		return nil, err
	}
	firsts, err := s.store.Activities.FirstAnswered(ctx, apps)
	if err != nil {
		return nil, err
	}
	days, err := s.store.Activities.Days(ctx, apps, since, []string{activity.AreaConversations, activity.AreaModelAPI})
	if err != nil {
		return nil, err
	}
	uses, err := s.store.Spend.Meters(ctx, apps, since)
	if err != nil {
		return nil, err
	}
	endings, err := s.store.Sessions.Endings(ctx, apps, since)
	if err != nil {
		return nil, err
	}
	latest, err := s.store.Sessions.Latest(ctx, apps, since, latestSessions)
	if err != nil {
		return nil, err
	}
	latency := s.store.TurnBuckets.Latency
	if s.store.StatsShipped() {
		latency = s.store.TurnBuckets.ShippedLatency
	}
	legs, err := latency(ctx, apps, since)
	if err != nil {
		return nil, err
	}

	answer := OrganizationActivity{
		OrganizationId: request.OrgID,
		Since:          since.UTC(),
		FurthestStep:   furthestStep(areas, days),
		Steps:          reachedSteps(firsts),
		Areas:          make([]ActivityArea, 0, len(areas)),
		Meters:         make([]ActivityMeter, 0, len(uses)),
		Shards:         s.store.Spend.Shards(),
		Sessions:       activitySessions(endings, latest),
		Latency:        make([]ActivityLatency, 0, len(legs)),
	}
	for _, leg := range legs {
		answer.Latency = append(answer.Latency, ActivityLatency(leg))
	}
	for _, area := range areas {
		answer.Areas = append(answer.Areas, ActivityArea(area))
		if answer.FirstSeen == nil || area.FirstAt.Before(*answer.FirstSeen) {
			answer.FirstSeen = &area.FirstAt
		}
		if answer.LastSeen == nil || area.LastAt.After(*answer.LastSeen) {
			answer.LastSeen = &area.LastAt
		}
	}
	for _, used := range uses {
		answer.Meters = append(answer.Meters, ActivityMeter{
			Meter: used.Modality, Requests: used.Requests, InputTokens: used.InputTokens,
			OutputTokens: used.OutputTokens, AudioMs: used.AudioMs, Characters: used.Characters,
			DurationMs: used.DurationMs, CostMicros: used.CostMicros,
		})
	}
	return &organizationActivityResponse{Body: answer}, nil
}

// activitySessions is the sessions counted in endings, with latest listed.
func activitySessions(endings []store.SessionEnding, latest []store.AgentSession) ActivitySessions {
	sessions := ActivitySessions{
		Ended:  make([]ActivityEnding, 0, len(endings)),
		Latest: make([]ActivitySession, 0, len(latest)),
	}
	for _, ending := range endings {
		sessions.Opened += ending.Sessions
		if ending.Running {
			sessions.Running += ending.Sessions
			continue
		}
		sessions.Ended = append(sessions.Ended, ActivityEnding{EndReason: toEndReason(ending.EndReason), Sessions: ending.Sessions})
	}
	for _, row := range latest {
		sessions.Latest = append(sessions.Latest, ActivitySession{
			ID: row.ID, AppID: row.CustomerID, AgentName: row.AgentName, Modality: row.Modality,
			CreatedAt: row.CreatedAt, ClosedAt: row.ClosedAt, EndReason: toEndReason(row.EndReason),
		})
	}
	return sessions
}

// toEndReason is a row's end reason, nil for the empty one a row keeps when none was.
func toEndReason(reason string) *SessionEndReason {
	if reason == "" {
		return nil
	}
	named := SessionEndReason(reason)
	return &named
}

// furthestStep is the furthest step areas reached, given how many days had conversations or
// model calls answered.
func furthestStep(areas []store.ActivityArea, days int) ActivityStep {
	if days >= steadyDays {
		return activityStepSteadyUse
	}
	if step := activity.FurthestStep(areas); step != "" {
		return ActivityStep(step)
	}
	return activityStepNone
}

// reachedSteps is every step first has a day for, with the day each first had a request answered.
func reachedSteps(first []store.ActivityAreaDay) []ActivityStepDay {
	reached := activity.ReachedSteps(first)
	steps := make([]ActivityStepDay, 0, len(reached))
	for _, step := range reached {
		steps = append(steps, ActivityStepDay{Step: step.Step, FirstAnswered: step.FirstAnswered.Format(time.DateOnly)})
	}
	return steps
}

// registerOrganizationActivity declares Stream staff's read of an organization's activity.
func (s *Server) registerOrganizationActivity(route *apirouting.Router) {
	route.Get("/orgs/{org_id}/activity", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getOrganizationActivity",
		Summary:     "Get the activity of an organization",
		Description: "Gets the Agents activity of an organization: the requests of its apps in each area of the API " +
			"from each client, their work by modality, their sessions and the latency of their turns. For an " +
			"organization with no records, the lists are empty and furthest_step is none. The lists have no cursor. " +
			"Areas, first_seen, last_seen, furthest_step and steps come from activity counts, and meters come from " +
			"all requests. So an organization with old use can have furthest_step none and meters with use. " +
			"A step that the organization did not reach has no item in steps, for example voice_video for an " +
			"organization that uses only text. " +
			"Only Stream staff can call it, with a management JWT that has the scope `manage` or `activity:read`.",
		Tags:      []string{staffTag},
		Security:  activitySecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The activity of the organization"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getOrganizationActivity))
}
