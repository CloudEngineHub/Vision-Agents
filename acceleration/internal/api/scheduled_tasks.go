package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/getsentry/sentry-go"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// errNoScheduledTasks is what the task paths say on a deployment without a database.
var errNoScheduledTasks = notConfigured("scheduled_tasks", "this deployment cannot store scheduled tasks")

// scheduledTaskNotFound is the error for a task that does not belong to the caller or that does
// not exist. The error is the same for both, so a guessed id reveals nothing.
func scheduledTaskNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the scheduled task with ID %q does not exist", quote.Value(id)))
}

// errTooManyScheduledTasks is a user at their active-task limit on the task's agent.
var errTooManyScheduledTasks = APIError{Type: ErrorTypeConflict, Code: codeTooManyTasks,
	Message: "the user has the maximum number of active scheduled tasks for this agent config: " +
		"delete or pause a scheduled task first"}

// errScheduledTaskChanged is a write to a task that changed between its read and its save, by a
// pause, an edit or a delivery: saving the copy read would undo that change.
var errScheduledTaskChanged = APIError{Type: ErrorTypeConflict, Code: codeTaskChanged,
	Message: "the scheduled task changed during the request: send the request again"}

// unkeptTaskSession is the error for a create request that selects a session whose conversation
// is not stored. A task occurrence continues by reopening the conversation, and an incognito
// session does not store its conversation.
func unkeptTaskSession(id string) APIError {
	return invalidRequest(fmt.Sprintf("the session with ID %q does not store its conversation: "+
		"set agent or config_id in place of session_id", quote.Value(id)))
}

// scheduleFailure renders a scheduling refusal with its own code, as the model is told it.
func scheduleFailure(err error) error {
	var failure *scheduling.Error
	if errors.As(err, &failure) {
		return APIError{Type: ErrorTypeInvalidRequest, Code: failure.Code, Message: failure.Message}
	}
	return err
}

// scheduledTasksCustomer is the preamble of every task operation: who is calling, and
// whether this deployment holds tasks at all.
func (s *Server) scheduledTasksCustomer(ctx context.Context) (string, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return "", errMissingCustomer
	}
	if s.store == nil {
		return "", errNoScheduledTasks
	}
	return customerID, nil
}

// loadScheduledTask reads one of the customer's tasks and refuses it as not there when
// the caller may not reach it: a task belongs to its user, recorded as user id plus
// caller kind, and reachability is a session owner's (Owner.Reaches), so a task a
// backend made is still its user's own device's to read. To an end user the teams gate
// checks, a task on a config of a team they are not in now is not there either, as the
// list leaves it out: what it says and what it runs are that team's agent's.
func (s *Server) loadScheduledTask(ctx context.Context, customerID, id string) (store.ScheduledTask, error) {
	task, err := s.ownScheduledTask(ctx, customerID, id)
	if err != nil {
		return store.ScheduledTask{}, err
	}
	if err := s.refuseOutsideTeam(ctx, customerID, task.ConfigID); err != nil {
		return store.ScheduledTask{}, unknownOr(err, errUnknownConfig, scheduledTaskNotFound(id))
	}
	return task, nil
}

// ownScheduledTask is loadScheduledTask without the teams check, for what only stops a task: a
// pause or a delete runs nothing of its agent, so a user who left its team can still stop a task
// of theirs that would otherwise go on firing for them.
func (s *Server) ownScheduledTask(ctx context.Context, customerID, id string) (store.ScheduledTask, error) {
	task, err := s.store.ScheduledTasks.Get(ctx, customerID, id)
	if errors.Is(err, store.ErrNoScheduledTask) {
		return store.ScheduledTask{}, scheduledTaskNotFound(id)
	}
	if err != nil {
		return store.ScheduledTask{}, err
	}
	owner := session.Owner{CustomerID: task.CustomerID, UserID: task.UserID, Kind: auth.Kind(task.CallerKind)}
	if !OwnerFrom(ctx).Reaches(owner) {
		return store.ScheduledTask{}, scheduledTaskNotFound(id)
	}
	return task, nil
}

// scheduledTaskScope is who a list is of: a backend naming a user lists that user's
// tasks, a backend naming nobody lists the customer's, and a device lists its own,
// including the ones its backend made in its name. A device naming nobody has no tasks
// of its own, so ok is false and it is told about none, as session lists do
// (session.Manager.find): an empty user id narrows nothing in the store.
func (s *Server) scheduledTaskScope(ctx context.Context) (store.ScheduledTaskScope, bool) {
	caller := CallerFrom(ctx)
	if ServerSideFrom(ctx) {
		return store.ScheduledTaskScope{UserID: caller.UserID}, true
	}
	if caller.UserID == "" {
		return store.ScheduledTaskScope{}, false
	}
	kinds := []string{string(KindFrom(ctx))}
	if KindFrom(ctx).Verified() {
		kinds = append(kinds, string(auth.KindServer))
	}
	return store.ScheduledTaskScope{UserID: caller.UserID, Kinds: kinds}, true
}

func (s *Server) listScheduledTasks(ctx context.Context, request *listScheduledTasksRequest) (*listScheduledTasksResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	scope, ok := s.scheduledTaskScope(ctx)
	if !ok {
		return &listScheduledTasksResponse{Body: ScheduledTaskPage{Items: []ScheduledTask{}}}, nil
	}
	after, err := decodeCursor[store.ScheduledTaskPosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	reachable, err := s.reachableTaskConfigs(ctx, customerID, scope)
	if err != nil {
		return nil, err
	}
	limit := store.ScheduledTaskLimit(value(request.Limit.ptr()))
	rows, err := s.store.ScheduledTasks.Select(ctx, customerID, store.ScheduledTaskFilter{
		Scope:     scope,
		State:     value(request.State.ptr()),
		ConfigID:  value(request.ConfigId.ptr()),
		SessionID: value(request.SessionId.ptr()),
		Configs:   reachable,
		Limit:     limit,
		After:     after,
	})
	if err != nil {
		return nil, err
	}
	rows, more := page(rows, limit)
	items, err := s.renderScheduledTasks(ctx, customerID, rows)
	if err != nil {
		return nil, err
	}
	listed := ScheduledTaskPage{Items: items, HasMore: more}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.ScheduledTaskPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listScheduledTasksResponse{Body: listed}, nil
}

// reachableTaskConfigs are the configs of the tasks in scope that the caller may reach, for a
// list to leave out the tasks on any other, as loadScheduledTask refuses them: nil for a caller
// the teams gate does not check. They are found before the list is read, so a page is cut from
// the tasks the caller may see and comes back full.
func (s *Server) reachableTaskConfigs(ctx context.Context, customerID string, scope store.ScheduledTaskScope) (*[]string, error) {
	teams, err := s.teamsGateFor(ctx, customerID)
	if err != nil || !teams.Checked() {
		return nil, err
	}
	configs, err := s.store.ScheduledTasks.Configs(ctx, customerID, scope)
	if err != nil {
		return nil, err
	}
	reachable := []string{}
	for _, config := range configs {
		if !teams.Refuses(ctx, config) {
			reachable = append(reachable, config.ID)
		}
	}
	return &reachable, nil
}

func (s *Server) createScheduledTask(ctx context.Context, request *createScheduledTaskRequest) (*createScheduledTaskResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	if failure, refused := actingfor.Refuse(ctx, "CreateScheduledTask"); refused {
		return nil, failure
	}
	body := request.Body
	// A task is made for one named user: without one there is nobody for it to
	// belong to, which is also what a router without authentication answers,
	// since no user is verified there for anybody to name.
	userID := CallerFrom(ctx).UserID
	if userID == "" {
		return nil, invalidRequest("the JWT has no user_id claim: set it to the ID of the user of the task")
	}

	// Every occurrence is owned by the key and the categories that scheduled it.
	scheduler := routing.AttributionFrom(ctx)
	task := store.ScheduledTask{
		CustomerID: customerID, UserID: userID, CallerKind: string(auth.KindServer),
		APIKey: scheduler.APIKey, UsageCategories: scheduler.UsageCategories,
		Title: strings.TrimSpace(body.Title), Instructions: body.Instructions,
		State: store.ScheduledTaskActive, CreatedBy: "api",
	}
	where, err := parseDeliverTo(body.DeliverTo)
	if err != nil {
		return nil, err
	}
	task.Channels = where
	quiet, err := parseQuietHours(body.QuietHours)
	if err != nil {
		return nil, err
	}
	task.QuietHours = quiet
	if body.Id != nil {
		task.ID = *body.Id
	}
	if body.Custom != nil {
		task.Custom = *body.Custom
	}

	var config *store.AgentConfig
	switch {
	case value(body.SessionId) != "":
		configID, conversationID, failure := s.scheduledTaskSession(ctx, customerID, userID, value(body.SessionId))
		if failure != nil {
			return nil, failure
		}
		task.SessionID, task.OriginSessionID, task.ConversationID = value(body.SessionId), value(body.SessionId), conversationID
		task.ConfigID = configID
		if configID != "" {
			found, failure := s.configFor(ctx, customerID, &configID, nil)
			if failure != nil {
				return nil, failure
			}
			config = found
		}
	default:
		found, failure := s.configFor(ctx, customerID, body.ConfigId, body.Agent)
		if failure != nil {
			return nil, failure
		}
		if found == nil {
			return nil, invalidRequest("the request has no agent: set agent, config_id or session_id")
		}
		config = found
		task.ConfigID = config.ID
	}

	stored, err := s.store.Users.GetTimezone(ctx, customerID, userID)
	if err != nil {
		return nil, err
	}
	configDefault := ""
	if config != nil {
		configDefault = config.Scheduling.DefaultTimezone
	}
	zone, err := scheduling.ResolveZone(value(body.Schedule.Timezone), "", stored, configDefault)
	if err != nil {
		return nil, scheduleFailure(err)
	}
	now := time.Now()
	parsed, err := scheduling.Parse(scheduling.Input{
		At: value(body.Schedule.At), In: value(body.Schedule.In),
		Repeat: value(body.Schedule.Repeat), Until: value(body.Schedule.Until),
		Timezone: zone,
	}, now)
	if err != nil {
		return nil, scheduleFailure(err)
	}
	// A repeat's first occurrence may have passed (09:00 daily, written at
	// 10:00); it starts at the next one, its COUNT counted from there, as the
	// agent's tools do.
	next, ok := parsed.FromNow(now)
	if !ok {
		return nil, scheduleFailure(&scheduling.Error{Code: scheduling.CodeScheduleInPast,
			Message: "the schedule has no occurrence in the future"})
	}
	task.StartLocal, task.Timezone, task.RRule = parsed.StartLocal, parsed.Timezone, parsed.Repeat
	if !parsed.Until.IsZero() {
		until := parsed.Until
		task.UntilDate = &until
	}
	task.NextRunAt = &next

	maxActive := store.DefaultMaxActiveTasks
	if config != nil {
		maxActive = config.Scheduling.MaxActive()
	}
	if err := s.store.ScheduledTasks.Insert(ctx, &task, maxActive); err != nil {
		switch {
		case errors.Is(err, store.ErrScheduledTaskIDTaken):
			return nil, conflict(fmt.Sprintf("the scheduled task with ID %q already exists: set a different id", quote.Value(task.ID)))
		case errors.Is(err, store.ErrTooManyScheduledTasks):
			return nil, errTooManyScheduledTasks
		case errors.Is(err, store.ErrNoAgentConfig):
			// Deleted since it was read above.
			return nil, errUnknownConfig
		}
		return nil, err
	}
	s.kickScheduled()
	rendered := s.renderScheduledTask(ctx, task)
	return &createScheduledTaskResponse{Body: rendered}, nil
}

// scheduledTaskSession returns the config and the conversation of the session that the request
// selects, or sessionNotFound when the session does not belong to that user. It looks in the
// live sessions first, since a session that has just opened can still have no stored row.
func (s *Server) scheduledTaskSession(ctx context.Context, customerID, userID, id string) (string, string, error) {
	if s.sessions != nil {
		if live, ok := s.sessions.Get(id, session.Owner{CustomerID: customerID, UserID: userID, Kind: auth.KindServer}); ok {
			spec := live.Spec()
			if spec.Caller.UserID != userID {
				return "", "", sessionNotFound(id)
			}
			if !spec.PersistConversation {
				return "", "", unkeptTaskSession(id)
			}
			return spec.ConfigID, spec.ConversationID, nil
		}
	}
	row, err := s.storedSession(ctx, customerID, id)
	if err != nil {
		return "", "", unknownOr(err, store.ErrNoSession, sessionNotFound(id))
	}
	if row.UserID != userID {
		return "", "", sessionNotFound(id)
	}
	// What reopenedFromRow needs to carry the conversation on.
	if row.ConversationID == "" {
		return "", "", unkeptTaskSession(id)
	}
	return row.ConfigID, row.ConversationID, nil
}

func (s *Server) getScheduledTask(ctx context.Context, request *getScheduledTaskRequest) (*getScheduledTaskResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	task, err := s.loadScheduledTask(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	rendered := s.renderScheduledTask(ctx, task)
	return &getScheduledTaskResponse{Body: rendered}, nil
}

func (s *Server) updateScheduledTask(ctx context.Context, request *updateScheduledTaskRequest) (*updateScheduledTaskResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	task, err := s.loadScheduledTask(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	body := request.Body
	if body.Title != nil {
		task.Title = strings.TrimSpace(*body.Title)
	}
	if body.Instructions != nil {
		task.Instructions = *body.Instructions
	}
	if body.DeliverTo != nil {
		// A task made in a thread is delivered on its thread (deliverOnThread), which
		// deliver_to does not name.
		if task.ChannelThread != "" {
			return nil, invalidRequest(fmt.Sprintf("the scheduled task with ID %q was made in a message thread: "+
				"do not set deliver_to", quote.Value(task.ID)))
		}
		where, err := parseDeliverTo(*body.DeliverTo)
		if err != nil {
			return nil, err
		}
		task.Channels = where
	}
	if body.QuietHours != nil {
		quiet, err := parseQuietHours(body.QuietHours)
		if err != nil {
			return nil, err
		}
		task.QuietHours = quiet
	}
	now := time.Now()
	current := task.NextRunAt
	if body.Schedule != nil {
		if err := s.rescheduleTask(ctx, &task, *body.Schedule, current, now); err != nil {
			return nil, err
		}
	}
	if body.Next != nil {
		if task.State == store.ScheduledTaskCompleted {
			return nil, invalidRequest(fmt.Sprintf("the scheduled task with ID %q is completed and has no next occurrence",
				quote.Value(task.ID)))
		}
		moved, err := scheduling.Parse(scheduling.Input{
			At: value(body.Next.At), In: value(body.Next.In), Timezone: task.Timezone,
		}, now)
		if err != nil {
			return nil, scheduleFailure(err)
		}
		next, ok := moved.First()
		if !ok {
			return nil, scheduleFailure(&scheduling.Error{Code: scheduling.CodeScheduleInPast,
				Message: "the time is in the past: set a time in the future"})
		}
		if err := checkNextMove(ctx, next, current, now); err != nil {
			return nil, scheduleFailure(err)
		}
		task.NextRunAt = &next
		if task.RRule == "" {
			// A one-shot has no schedule after its one occurrence, so moving
			// the next moves the schedule with it.
			task.StartLocal = moved.StartLocal
		}
	}
	if err := s.store.ScheduledTasks.Update(ctx, &task); err != nil {
		switch {
		case errors.Is(err, store.ErrNoAgentConfig):
			return nil, errUnknownConfig
		case errors.Is(err, store.ErrScheduledTaskChanged):
			return nil, errScheduledTaskChanged
		}
		return nil, err
	}
	s.kickScheduled()
	rendered := s.renderScheduledTask(ctx, task)
	return &updateScheduledTaskResponse{Body: rendered}, nil
}

// scheduledTaskChannels are the channels a task may be delivered on: the
// conversation the follow-up lands in, the channels the user already talks
// to the agent on, and a call.
var scheduledTaskChannels = []string{"conversation", "sms", "whatsapp", "imessage", "phone"}

// parseDeliverTo reads a written deliver_to, in the order written, each
// channel once. Left out or empty is the conversation alone, as every task
// before channels was. A name nothing carries is refused here rather than
// at three in the morning.
func parseDeliverTo(written []string) ([]string, error) {
	where := make([]string, 0, len(written))
	for _, channel := range written {
		if !slices.Contains(scheduledTaskChannels, channel) {
			return nil, invalidRequest(`must contain only "conversation", "sms", "whatsapp", "imessage" or "phone"`)
		}
		if !slices.Contains(where, channel) {
			where = append(where, channel)
		}
	}
	if len(where) == 0 {
		where = []string{store.ScheduledTaskDeliveredConversation}
	}
	return where, nil
}

// parseQuietHours reads a written quiet_hours, or nil for no hold: both
// boundaries left empty is the hold cleared, which is also what an update
// that clears one sends.
func parseQuietHours(written *ScheduledTaskQuietHours) (*store.ScheduledTaskQuietHours, error) {
	if written == nil || (written.Start == "" && written.End == "") {
		return nil, nil
	}
	if _, _, ok := scheduling.QuietHours(written.Start, written.End); !ok {
		return nil, invalidRequest(`start and end must be different times in the format HH:MM, such as "22:00" and "07:00"`)
	}
	return &store.ScheduledTaskQuietHours{Start: written.Start, End: written.End}, nil
}

// checkNextMove holds the move of a task's next run to what its caller may do: a backend may
// re-arm it from now down to scheduling.MinMove, a device only to or past the run pending.
func checkNextMove(ctx context.Context, next time.Time, current *time.Time, now time.Time) error {
	if ServerSideFrom(ctx) {
		return scheduling.CheckMove(next, current, now)
	}
	if err := scheduling.CheckPending(current, now); err != nil {
		return err
	}
	return scheduling.CheckLater(next, current)
}

// checkScheduleMove holds the first run of a written schedule to the same. A device with no
// pending run is left to the floor: giving a failed or paused task a new schedule, then
// resuming it, is how it is brought back.
func (s *Server) checkScheduleMove(ctx context.Context, task store.ScheduledTask, next time.Time, current *time.Time, now time.Time) error {
	if !ServerSideFrom(ctx) {
		owed, err := s.owedRun(ctx, task, current, now)
		if err != nil {
			return err
		}
		if err := scheduling.CheckLater(next, owed); err != nil {
			return err
		}
	}
	return scheduling.CheckMove(next, current, now)
}

// owedRun is the run a device's new schedule may not start before. A run ahead is that run. A
// run due (in flight, held for quiet hours, or left due by a pause) is owed the stored schedule's
// next occurrence after it: the save fences the worker's finish, so the new time is the one that
// stays. An active task with no occurrence after its due run has none left to move, nor has a
// paused one whose due run already ran.
func (s *Server) owedRun(ctx context.Context, task store.ScheduledTask, current *time.Time, now time.Time) (*time.Time, error) {
	if current == nil || current.After(now) {
		return current, nil
	}
	stored, err := scheduling.FromStored(task)
	if err != nil {
		return nil, err
	}
	if after, ok := stored.Next(*current); ok {
		return &after, nil
	}
	if task.State == store.ScheduledTaskActive {
		return nil, scheduling.CheckPending(current, now)
	}
	// A paused task's due run that already ran (a pause over a run in flight settles it) is no
	// run to move either; only one that slept through its time is brought back at the floor.
	ran, err := s.store.ScheduledTaskRuns.LastFinishedAt(ctx, task.CustomerID, []string{task.ID})
	if err != nil {
		return nil, err
	}
	if last, ok := ran[task.ID]; ok && !last.Before(*current) {
		return nil, scheduling.CheckPending(current, now)
	}
	return current, nil
}

// rescheduleTask replaces a task's schedule with the one written, keeping the
// task's zone when the new one names none.
func (s *Server) rescheduleTask(ctx context.Context, task *store.ScheduledTask, written ScheduledTaskSchedule, current *time.Time, now time.Time) error {
	zone := value(written.Timezone)
	if zone == "" {
		zone = task.Timezone
	}
	at := value(written.At)
	if value(written.Repeat) != "" {
		at = scheduling.StoredClock(at, task.StartLocal)
	}
	parsed, err := scheduling.Parse(scheduling.Input{
		At: at, In: value(written.In),
		Repeat: value(written.Repeat), Until: value(written.Until),
		Timezone: zone, StoredRepeat: task.RRule,
	}, now)
	if err != nil {
		return scheduleFailure(err)
	}
	if task.State == store.ScheduledTaskActive || task.State == store.ScheduledTaskPaused {
		// A new start that has passed moves to the next occurrence, its COUNT
		// counted from there, as a create does. The stored start sent back
		// (an edit of the repeat or until alone) keeps counting from it. A
		// moved start is parsed.StartLocal, so the task takes it after.
		next, ok := parsed.Next(now)
		if parsed.MovesStartFrom(task.StartLocal) {
			next, ok = parsed.FromNow(now)
		}
		if !ok {
			return scheduleFailure(&scheduling.Error{Code: scheduling.CodeScheduleInPast,
				Message: "the schedule has no occurrence in the future"})
		}
		if err := s.checkScheduleMove(ctx, *task, next, current, now); err != nil {
			return scheduleFailure(err)
		}
		task.NextRunAt = &next
	}
	// A failed task's resume, and the agent's reschedule of a completed one that names no new
	// time, arm the next occurrence of this schedule as written and check nothing, so that
	// occurrence is held to the floor here.
	if task.State == store.ScheduledTaskFailed || task.State == store.ScheduledTaskCompleted {
		if next, ok := parsed.Next(now); ok {
			if err := scheduling.CheckMove(next, current, now); err != nil {
				return scheduleFailure(err)
			}
		}
	}
	task.StartLocal, task.Timezone, task.RRule = parsed.StartLocal, parsed.Timezone, parsed.Repeat
	task.UntilDate = nil
	if !parsed.Until.IsZero() {
		until := parsed.Until
		task.UntilDate = &until
	}
	return nil
}

func (s *Server) pauseScheduledTask(ctx context.Context, request *pauseScheduledTaskRequest) (*pauseScheduledTaskResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	task, err := s.ownScheduledTask(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	// A task a data move paused is paused by the user once they say so, so the cut-over leaves it.
	if task.State == store.ScheduledTaskActive || (task.State == store.ScheduledTaskPaused && task.MovePaused) {
		task.State, task.MovePaused = store.ScheduledTaskPaused, false
		if err := s.store.ScheduledTasks.Update(ctx, &task); err != nil {
			if errors.Is(err, store.ErrScheduledTaskChanged) {
				return nil, errScheduledTaskChanged
			}
			return nil, err
		}
	}
	rendered := s.renderScheduledTask(ctx, task)
	return &pauseScheduledTaskResponse{Body: rendered}, nil
}

func (s *Server) resumeScheduledTask(ctx context.Context, request *resumeScheduledTaskRequest) (*resumeScheduledTaskResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	task, err := s.loadScheduledTask(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	if task.State == store.ScheduledTaskCompleted {
		return nil, conflict(fmt.Sprintf("the scheduled task with ID %q is completed: create a new scheduled task", quote.Value(task.ID)))
	}
	if task.State == store.ScheduledTaskPaused || task.State == store.ScheduledTaskFailed {
		schedule, err := scheduling.FromStored(task)
		if err != nil {
			return nil, scheduleFailure(err)
		}
		// Counted from now: what a pause slept through is never replayed.
		next, ok := schedule.Next(s.resumedAt())
		if !ok {
			// A one-shot whose time came while it was paused takes no place and runs
			// on nothing: it is only closed, with the occurrence it slept through on
			// record. Any other task with nothing left to run is left as it is.
			missed := scheduling.SleptThrough(task)
			if missed == nil {
				return nil, scheduleFailure(&scheduling.Error{Code: scheduling.CodeScheduleInPast,
					Message: fmt.Sprintf("the scheduled task with ID %q has no occurrence in the future: "+
						"set a new schedule, then resume the task", quote.Value(task.ID))})
			}
			task.State, task.NextRunAt = store.ScheduledTaskCompleted, nil
			task.ConsecutiveFailures, task.MovePaused = 0, false
			err = s.store.ScheduledTasks.Close(ctx, &task, missed)
		} else {
			// A deleted config leaves a task nothing to run on; any other failure to read it is not that.
			if _, err := s.store.AgentConfigs.Get(ctx, customerID, task.ConfigID); errors.Is(err, store.ErrNoAgentConfig) {
				return nil, errUnknownConfig
			}
			task.State, task.NextRunAt = store.ScheduledTaskActive, &next
			task.ConsecutiveFailures, task.MovePaused = 0, false
			// The save counts the user's active tasks against the config's limit.
			err = s.store.ScheduledTasks.Update(ctx, &task)
		}
		if err != nil {
			switch {
			case errors.Is(err, store.ErrNoAgentConfig):
				return nil, errUnknownConfig
			case errors.Is(err, store.ErrScheduledTaskChanged):
				return nil, errScheduledTaskChanged
			case errors.Is(err, store.ErrTooManyScheduledTasks):
				return nil, errTooManyScheduledTasks
			}
			return nil, err
		}
		s.kickScheduled()
	}
	rendered := s.renderScheduledTask(ctx, task)
	return &resumeScheduledTaskResponse{Body: rendered}, nil
}

// runScheduledTask sets one occurrence going by hand, now, and answers 202
// with its run. The schedule does not move: this is the task tested, or
// triggered from the customer's own system, not an occurrence brought forward.
func (s *Server) runScheduledTask(ctx context.Context, request *runScheduledTaskRequest) (*runScheduledTaskResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	task, err := s.loadScheduledTask(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	run := store.ScheduledTaskRun{
		TaskID: task.ID, CustomerID: customerID, ScheduledFor: now,
		Trigger: store.ScheduledTaskTriggerManual, Prompt: task.Instructions,
		State: store.ScheduledTaskRunRunning, Attempts: 1, StartedAt: &now,
	}
	if err := s.store.ScheduledTaskRuns.Insert(ctx, &run); err != nil {
		return nil, err
	}
	go s.deliverManualRun(context.WithoutCancel(ctx), task, run)
	return &runScheduledTaskResponse{Body: toScheduledTaskRun(task, run)}, nil
}

// deliverManualRun delivers a run made by hand and records how it landed: a
// delivery too late to make, such as a call that would ring long after the
// run was asked for, is missed, as a scheduled occurrence's is.
func (s *Server) deliverManualRun(ctx context.Context, task store.ScheduledTask, run store.ScheduledTaskRun) {
	defer func() {
		// Unrecovered, a panic in the delivery ends the process: record the run failed. A run
		// whose outcome was written before the panic is no longer running, and keeps it.
		recovered := recover()
		if recovered == nil {
			return
		}
		s.logger.Error("a scheduled task run by hand panicked",
			"task", task.ID, "run", run.ID, "app_id", task.CustomerID,
			"panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
		sentry.CurrentHub().Recover(recovered)
		if err := s.store.ScheduledTaskRuns.FinishManual(ctx, run.CustomerID, run.ID,
			store.ScheduledTaskRunFailed, "", "", scheduling.ReasonFailed); err != nil {
			s.logger.Error("could not record a scheduled task run by hand",
				"task", task.ID, "run", run.ID, "error", err)
		}
	}()
	deliveredTo, sessionID, err := s.DeliverScheduledTask(ctx, store.ClaimedScheduledTask{Task: task, Run: run})
	state := store.ScheduledTaskRunDelivered
	failure := ""
	var late *scheduling.Missed
	switch {
	case errors.As(err, &late):
		state = store.ScheduledTaskRunMissed
		s.logger.Info("a scheduled task run by hand was too late to deliver",
			"task", task.ID, "run", run.ID, "error", err)
	case err != nil:
		state, failure = store.ScheduledTaskRunFailed, scheduling.ReasonOf(err)
		s.logger.Error("a scheduled task run by hand did not land",
			"task", task.ID, "run", run.ID, "error", err)
	}
	if err := s.store.ScheduledTaskRuns.FinishManual(ctx, run.CustomerID, run.ID, state, deliveredTo, sessionID, failure); err != nil {
		s.logger.Error("could not record a scheduled task run by hand",
			"task", task.ID, "run", run.ID, "error", err)
	}
	// Counted here whether or not its run was written: no worker takes a run by hand up again.
	request := activity.Request{
		AppID: task.CustomerID, Area: activity.AreaScheduling, Client: activity.ClientRouter, At: time.Now(),
	}
	if state != store.ScheduledTaskRunDelivered {
		request.Refused, request.Code = true, cmp.Or(failure, state)
	}
	s.activity.Record(request)
}

func (s *Server) deleteScheduledTask(ctx context.Context, request *deleteScheduledTaskRequest) (*struct{}, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	if _, err := s.ownScheduledTask(ctx, customerID, request.Id); err != nil {
		return nil, err
	}
	if err := s.store.ScheduledTasks.Delete(ctx, customerID, request.Id); err != nil {
		if errors.Is(err, store.ErrNoScheduledTask) {
			return nil, scheduledTaskNotFound(request.Id)
		}
		return nil, err
	}
	return nil, nil
}

func (s *Server) listScheduledTaskRuns(ctx context.Context, request *listScheduledTaskRunsRequest) (*listScheduledTaskRunsResponse, error) {
	customerID, failure := s.scheduledTasksCustomer(ctx)
	if failure != nil {
		return nil, failure
	}
	task, err := s.loadScheduledTask(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	after, err := decodeCursor[store.ScheduledTaskPosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	limit := store.ScheduledTaskLimit(value(request.Limit.ptr()))
	rows, err := s.store.ScheduledTaskRuns.Select(ctx, customerID, store.ScheduledTaskRunFilter{TaskID: task.ID, Limit: limit, After: after})
	if err != nil {
		return nil, err
	}
	rows, more := page(rows, limit)
	listed := ScheduledTaskRunPage{Items: make([]ScheduledTaskRun, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		listed.Items = append(listed.Items, toScheduledTaskRun(task, row))
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.ScheduledTaskPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listScheduledTaskRunsResponse{Body: listed}, nil
}

// renderScheduledTask renders one task, as renderScheduledTasks does. It answers a
// change already saved, so a failed read of when the task last ran leaves
// last_run_at out rather than failing a change that stands, which a client
// retrying a create would make twice.
func (s *Server) renderScheduledTask(ctx context.Context, task store.ScheduledTask) ScheduledTask {
	last, err := s.store.ScheduledTaskRuns.LastFinishedAt(ctx, task.CustomerID, []string{task.ID})
	if err != nil {
		s.logger.Error("could not read when a scheduled task last ran", "task", task.ID,
			"app_id", task.CustomerID, "error", err)
	}
	return scheduledTaskRendered(task, last[task.ID])
}

// renderScheduledTasks renders tasks, reading when each last ran in one query.
func (s *Server) renderScheduledTasks(ctx context.Context, customerID string, tasks []store.ScheduledTask) ([]ScheduledTask, error) {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	last, err := s.store.ScheduledTaskRuns.LastFinishedAt(ctx, customerID, ids)
	if err != nil {
		return nil, err
	}
	rendered := make([]ScheduledTask, 0, len(tasks))
	for _, task := range tasks {
		rendered = append(rendered, scheduledTaskRendered(task, last[task.ID]))
	}
	return rendered, nil
}

// scheduledTaskRendered renders a task, its times read in its own zone: one
// string gives both the instant and the user's wall clock. lastRunAt is zero
// when no run has finished.
func scheduledTaskRendered(task store.ScheduledTask, lastRunAt time.Time) ScheduledTask {
	loc, err := scheduling.LoadZone(task.Timezone)
	if err != nil {
		loc = time.UTC
	}
	schedule, _ := scheduling.FromStored(task)
	rendered := ScheduledTask{
		Id: task.ID, UserId: task.UserID, ConfigId: task.ConfigID, SessionId: task.SessionID,
		Title: task.Title, Instructions: task.Instructions, State: task.State,
		ConsecutiveFailures: task.ConsecutiveFailures, CreatedBy: task.CreatedBy,
		Custom: task.Custom, CreatedAt: task.CreatedAt, UpdatedAt: task.UpdatedAt,
		Upcoming:  []string{},
		DeliverTo: task.Channels,
	}
	if len(rendered.DeliverTo) == 0 {
		rendered.DeliverTo = []string{store.ScheduledTaskDeliveredConversation}
	}
	if task.QuietHours != nil {
		rendered.QuietHours = &ScheduledTaskQuietHours{Start: task.QuietHours.Start, End: task.QuietHours.End}
	}
	rendered.Schedule = ScheduledTaskSchedule{
		At:       optional(task.StartLocal.Format("2006-01-02T15:04:05")),
		Timezone: optional(task.Timezone),
	}
	if task.RRule != "" {
		rendered.Schedule.Repeat = optional(task.RRule)
	}
	if task.UntilDate != nil {
		rendered.Schedule.Until = optional(task.UntilDate.Format("2006-01-02"))
	}
	if schedule != nil {
		rendered.Schedule.Description = schedule.Describe()
	}
	if task.NextRunAt != nil {
		next := task.NextRunAt.In(loc).Format(time.RFC3339)
		rendered.NextRunAt = &next
		if schedule != nil {
			for _, occurrence := range schedule.Upcoming(task.NextRunAt.Add(-time.Second), 5) {
				rendered.Upcoming = append(rendered.Upcoming, occurrence.In(loc).Format(time.RFC3339))
			}
		}
	}
	if !lastRunAt.IsZero() {
		rendered.LastRunAt = optional(lastRunAt.UTC().Format(time.RFC3339))
	}
	return rendered
}

// toScheduledTaskRun renders a run, its due time in its task's zone.
func toScheduledTaskRun(task store.ScheduledTask, run store.ScheduledTaskRun) ScheduledTaskRun {
	loc, err := scheduling.LoadZone(task.Timezone)
	if err != nil {
		loc = time.UTC
	}
	// A running run's error is the reason its last attempt failed under, kept for a worker that
	// takes the run over (ScheduledTaskRuns.SetAttemptReason): not listed, as nothing has failed
	// the run yet. A placed call's reason is (SetCallReason).
	if run.State == store.ScheduledTaskRunRunning && run.SessionID == "" {
		run.Error = nil
	}
	return ScheduledTaskRun{
		Id: run.ID, TaskId: run.TaskID,
		ScheduledFor: run.ScheduledFor.In(loc).Format(time.RFC3339),
		Trigger:      run.Trigger, State: run.State, DeliveredTo: run.DeliveredTo,
		SessionId: run.SessionID, Attempts: run.Attempts,
		StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Error: run.Error,
	}
}

// registerScheduledTasks declares the operations served in scheduled_tasks.go.
func (s *Server) registerScheduledTasks(route *apirouting.Router) {
	route.Get("/agents/scheduled-tasks", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listScheduledTasks",
		Summary:     "List the scheduled tasks",
		Description: "Lists scheduled tasks with their instructions. The newest task is first. " +
			"A client device gets the tasks of its user, also the tasks that your backend made for the user. " +
			"It does not get the tasks of an agent config of a team that the user is not in. " +
			"A server-side caller with a user_id claim in its token gets the tasks of that user. " +
			"A server-side caller without a user_id claim gets all tasks of your app. " +
			"A client device can call it.",
		Responses:  map[string]*huma.Response{"200": {Description: "A page of scheduled tasks"}},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotImplemented},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.listScheduledTasks))
	route.Post("/agents/scheduled-tasks", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createScheduledTask",
		Summary:     "Create a scheduled task",
		Description: "Creates a scheduled task for the user in the user_id claim of the token. " +
			"If the token has no user_id claim, the response is a 400. " +
			"The agent config does not need scheduling.enabled. " +
			"If a task with the same id exists, or the user has the maximum number of active tasks, the response is a 409. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The router stored the task"},
			"409": errorResponse("A task with this id exists, or the user has the maximum number of active tasks"),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusNotImplemented},
	}, s.createScheduledTask))
	route.Get("/agents/scheduled-tasks/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getScheduledTask",
		Summary:     "Get a scheduled task",
		Description: "Returns the scheduled task. If the caller cannot get the task, the response is a 404. " +
			"A client device can call it.",
		Responses:  map[string]*huma.Response{"200": {Description: "The task"}},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.getScheduledTask))
	route.Patch("/agents/scheduled-tasks/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateScheduledTask",
		Summary:     "Update a scheduled task",
		Description: "Changes the fields of the scheduled task that you set. If you do not set a field, its stored value does not change. " +
			"From a client device, the first occurrence of schedule must also be at or after the next occurrence that is still to come. " +
			"If the next occurrence is due now and the stored schedule has no occurrence after it, a client device gets a 400 interval_too_short. " +
			"This rule does not apply to a paused task whose due occurrence did not run. " +
			"From a client device, next must be at or after the next occurrence that is still to come. " +
			"If the task has no such occurrence, the response is a 400 interval_too_short. " +
			"If the task changes during the request, the response is a 409. A client device can call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated task"},
			"409": errorResponse("The task changed during the request: send the request again"),
		},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.updateScheduledTask))
	route.Post("/agents/scheduled-tasks/{id}/pause", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "pauseScheduledTask",
		Summary:     "Pause a scheduled task",
		Description: "Pauses an active scheduled task. No occurrence runs while the task is paused. " +
			"A task that is not active does not change. A client device can call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The paused task"},
			"409": errorResponse("The task changed during the request: send the request again"),
		},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.pauseScheduledTask))
	route.Post("/agents/scheduled-tasks/{id}/resume", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "resumeScheduledTask",
		Summary:     "Resume a scheduled task",
		Description: "Makes a paused or failed scheduled task active. The next occurrence is the first occurrence after now. " +
			"The task does not run the occurrences that it missed. The count of failures in a row goes back to 0. " +
			"If a one-time task was paused at its time, the task becomes completed, and its runs show a missed run with the error task_paused. " +
			"In other cases, if the task has no occurrence in the future, the response is a 400 schedule_in_past. The task does not change. " +
			"If the task is completed, the response is a 409. A client device can call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The resumed task"},
			"400": errorResponse("The task has no occurrence in the future (schedule_in_past), or the request is not valid"),
			"409": errorResponse("The task is completed, the user has the maximum number of active tasks, or the task changed during the request"),
		},
		Errors:     []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.resumeScheduledTask))
	route.Post("/agents/scheduled-tasks/{id}/run", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "runScheduledTask",
		Summary:     "Run a scheduled task now",
		Description: "Starts a manual run of the scheduled task now. The response is the run in progress. " +
			"The schedule does not change. A client device cannot call it.",
		DefaultStatus: http.StatusAccepted,
		Responses:     map[string]*huma.Response{"202": {Description: "The run that started"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusNotImplemented},
	}, s.runScheduledTask))
	route.Delete("/agents/scheduled-tasks/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteScheduledTask",
		Summary:       "Delete a scheduled task",
		Description:   "Deletes the scheduled task and its runs. To cancel a task, delete it. A client device can call it.",
		DefaultStatus: http.StatusNoContent,
		Responses:     map[string]*huma.Response{"204": {Description: "The router deleted the task"}},
		Errors:        []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions:    map[string]any{clientAccessibleExtension: true},
	}, s.deleteScheduledTask))
	route.Get("/agents/scheduled-tasks/{id}/runs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listScheduledTaskRuns",
		Summary:     "List the runs of a scheduled task",
		Description: "Lists the runs of the scheduled task: the occurrences that came due and the manual runs. " +
			"The newest run is first. " +
			"After a run with the error already_called, the router does not call the user again for that occurrence, and the run does not count as a failure. " +
			"After tier_limit_reached, the router tries again unless the limit is for a country. " +
			"After not_in_team, the router does not try again. " +
			"After a money code, the router tries again only if it could not check the balance or the spend of the organization. " +
			"A client device can call it.",
		Responses:  map[string]*huma.Response{"200": {Description: "A page of the runs of the task"}},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.listScheduledTaskRuns))
}

// ScheduledTaskSchedule is the schedule object, the same on create, on update and in
// responses: responses only ever carry at, never in.
type ScheduledTaskSchedule struct {
	At          *string `json:"at,omitempty" doc:"The local date and time of the first occurrence, in the timezone of the schedule, such as \"2026-10-20T09:00:00\". A value with an offset or Z is an exact time. A time of day alone, such as \"09:00\", is the next occurrence of that time of day. In a request, set exactly one of at and in."`
	In          *string `json:"in,omitempty" doc:"The time from now to the first occurrence, as an ISO 8601 duration, such as \"PT20M\" or \"P1D\". A day is a calendar day: \"P1D\" is the same time tomorrow. It must be 366 days or shorter. A response does not include it." example:"PT20M"`
	Timezone    *string `json:"timezone,omitempty" doc:"An IANA timezone, such as \"Europe/Amsterdam\". On create, the default is the stored timezone of the user, then the default_timezone of the agent config. On update, the default is the timezone of the task." example:"Europe/Amsterdam"`
	Repeat      *string `json:"repeat,omitempty" doc:"The repeat rule, in a subset of RRULE, such as \"FREQ=WEEKLY;BYDAY=MO,WE,FR\". Without it, the task runs once. FREQ must be \"DAILY\", \"WEEKLY\", \"MONTHLY\" or \"YEARLY\". It must not contain DTSTART or UNTIL. With \"WEEKLY\", BYDAY can have days without an ordinal. With \"MONTHLY\", BYDAY can have one day with an ordinal (1 to 5, -1 or -2), or BYMONTHDAY can have days (1 to 31, -1 or -2). With \"YEARLY\", INTERVAL must be 1." example:"FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR"`
	Until       *string `json:"until,omitempty" doc:"The last local date of the repeat, such as \"2026-12-31\". The task can run on this date. You can set it only with repeat." example:"2026-12-31"`
	Description string  `json:"description,omitempty" doc:"The schedule in one sentence. The router writes it, and the model gets the same sentence. The router ignores it in a request." example:"Every weekday at 09:00 (Europe/Amsterdam)"`
}

// ScheduledTaskNext moves a task's next occurrence only.
type ScheduledTaskNext struct {
	At *string `json:"at,omitempty" doc:"The local date and time of the next occurrence, in the timezone of the task. Set exactly one of at and in."`
	In *string `json:"in,omitempty" doc:"The time from now to the next occurrence, as an ISO 8601 duration, such as \"PT15M\"." example:"PT15M"`
}

// ScheduledTaskQuietHours is the part of the user's day an occurrence is
// held through rather than delivered into, as their clock reads it in the
// task's zone.
type ScheduledTaskQuietHours struct {
	Start string `json:"start" doc:"The local time when the quiet hours start, such as \"22:00\". If start and end are both empty, the task has no quiet hours." example:"22:00"`
	End   string `json:"end" doc:"The local time when the quiet hours end, such as \"07:00\". It must be different from start. If it is earlier than start, the quiet hours end on the next day, for example from \"22:00\" to \"07:00\"." example:"07:00"`
}

// CreateScheduledTaskRequest is the body of createScheduledTask.
type CreateScheduledTaskRequest struct {
	Id           *string                  `json:"id,omitempty" doc:"The ID of the task. By default, the router makes an ID. If a task with this ID exists, the response is a 409." pattern:"^[A-Za-z0-9_-]{1,64}$" example:"booking-4821-reminder"`
	Agent        *string                  `json:"agent,omitempty" doc:"The name of the agent config. Set agent, config_id or session_id. You cannot set both agent and config_id."`
	ConfigId     *string                  `json:"config_id,omitempty" doc:"The ID of the agent config. Set agent, config_id or session_id. You cannot set both agent and config_id."`
	SessionId    *string                  `json:"session_id,omitempty" doc:"The ID of a session of the user. The task follows up in the conversation of this session and uses its agent config. If you set it, the router ignores agent and config_id. By default, the first occurrence opens a new session."`
	Title        string                   `json:"title" doc:"A short name of the task for the user. It must not contain only spaces." minLength:"1" maxLength:"80" example:"Dentist tomorrow"`
	Instructions string                   `json:"instructions" doc:"The instructions that the agent gets when the task is due. The user of the task can read them. They must not contain only spaces." minLength:"1" maxLength:"2000"`
	Schedule     ScheduledTaskSchedule    `json:"schedule" doc:"When the task runs."`
	DeliverTo    []string                 `json:"deliver_to,omitempty" doc:"The channels for each occurrence, in order. The router uses the first channel that delivers. Available channels: \"conversation\", \"sms\", \"whatsapp\", \"imessage\", \"phone\". The reply of the agent is always in its conversation. With phone, the agent calls the user. Defaults to [\"conversation\"]."`
	QuietHours   *ScheduledTaskQuietHours `json:"quiet_hours,omitempty" doc:"The local hours in which the router delays an occurrence, on all channels. The router delivers it when the quiet hours end."`
	Custom       *map[string]any          `json:"custom,omitempty" doc:"Your own data for the task. The router returns it with no change."`
}

// Resolve refuses blank title/instructions (Huma's minLength counts spaces), unknown
// delivery channels and malformed quiet hours.
func (r *CreateScheduledTaskRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	_, deliverErr := parseDeliverTo(r.DeliverTo)
	_, quietErr := parseQuietHours(r.QuietHours)
	return problems(
		blankProblem(prefix, "title", r.Title, "must not contain only spaces"),
		blankProblem(prefix, "instructions", r.Instructions, "must not contain only spaces"),
		errorDetailFrom(prefix, "deliver_to", deliverErr),
		errorDetailFrom(prefix, "quiet_hours", quietErr),
	)
}

// UpdateScheduledTaskRequest is the body of updateScheduledTask. A field left out is kept.
type UpdateScheduledTaskRequest struct {
	Title        *string                  `json:"title,omitempty" doc:"A short name of the task for the user. It must not be empty or contain only spaces." maxLength:"80"`
	Instructions *string                  `json:"instructions,omitempty" doc:"The instructions that the agent gets when the task is due. They must not be empty or contain only spaces. Only a server-side caller can set it." maxLength:"2000" serverside:"true"`
	Schedule     *ScheduledTaskSchedule   `json:"schedule,omitempty" doc:"The new schedule. It replaces the whole schedule. By default, the timezone of the task does not change. The first occurrence must be 15 minutes from now or later, or at or after the current next occurrence."`
	Next         *ScheduledTaskNext       `json:"next,omitempty" doc:"The new time of the next occurrence. Only the next occurrence moves. On a one-time task, it also changes the schedule. From a server-side caller, it must be 15 minutes from now or later, or at or after the current next occurrence."`
	DeliverTo    *[]string                `json:"deliver_to,omitempty" doc:"The new channels for each occurrence, in order. With an empty list, the router delivers only to the conversation. You cannot set it on a task that was made in a message thread."`
	QuietHours   *ScheduledTaskQuietHours `json:"quiet_hours,omitempty" doc:"The new quiet hours. To remove the quiet hours, set start and end to empty strings."`
}

// Resolve refuses blank title/instructions when sent, unknown delivery channels and
// malformed quiet hours.
func (r *UpdateScheduledTaskRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	var title, instructions, deliverTo, quietHours *huma.ErrorDetail
	if r.Title != nil {
		title = blankProblem(prefix, "title", *r.Title, "must not be empty or contain only spaces")
	}
	if r.Instructions != nil {
		instructions = blankProblem(prefix, "instructions", *r.Instructions, "must not be empty or contain only spaces")
	}
	if r.DeliverTo != nil {
		_, err := parseDeliverTo(*r.DeliverTo)
		deliverTo = errorDetailFrom(prefix, "deliver_to", err)
	}
	if r.QuietHours != nil {
		_, err := parseQuietHours(r.QuietHours)
		quietHours = errorDetailFrom(prefix, "quiet_hours", err)
	}
	return problems(title, instructions, deliverTo, quietHours)
}

// ScheduledTask is a scheduled task as the API renders it.
type ScheduledTask struct {
	Id                  string                   `json:"id"`
	UserId              string                   `json:"user_id"`
	ConfigId            string                   `json:"config_id"`
	SessionId           string                   `json:"session_id" doc:"The ID of the session that the task follows up in. It is empty until the first occurrence opens a session."`
	Title               string                   `json:"title"`
	Instructions        string                   `json:"instructions"`
	Schedule            ScheduledTaskSchedule    `json:"schedule"`
	DeliverTo           []string                 `json:"deliver_to" nullable:"false" doc:"The channels for each occurrence, in order. The router uses the first channel that delivers."`
	QuietHours          *ScheduledTaskQuietHours `json:"quiet_hours,omitempty" doc:"The local hours in which the router delays an occurrence. It is absent if the task has no quiet hours."`
	State               string                   `json:"state" doc:"The state of the task. With active, the task runs at each occurrence. With paused, no occurrence runs. With completed, the task has no occurrence left. With failed, the final occurrence of the task failed, or 5 occurrences in a row failed. A run with the error already_called does not count as a failure. A resume makes a failed task active." enum:"active,paused,completed,failed"`
	NextRunAt           *string                  `json:"next_run_at" doc:"The next occurrence, in RFC 3339 with the offset of the timezone of the task. It is null if the task has no next occurrence."`
	Upcoming            []string                 `json:"upcoming" nullable:"false" doc:"The next 5 occurrences or fewer, in RFC 3339 with the offset of the timezone of the task."`
	LastRunAt           *string                  `json:"last_run_at" doc:"When the last run ended, in UTC. It is null if no run ended."`
	ConsecutiveFailures int                      `json:"consecutive_failures"`
	CreatedBy           string                   `json:"created_by" doc:"The creator of the task. With agent, the model made it in a conversation. With api, a server-side caller made it." enum:"agent,api"`
	Custom              map[string]any           `json:"custom,omitempty"`
	CreatedAt           time.Time                `json:"created_at"`
	UpdatedAt           time.Time                `json:"updated_at"`
}

// TransformSchema names created_by's constants: AgentLogSource has agent too, and two enums
// sharing a value make oapi-codegen prefix both, renaming the Go SDK's Agent (as
// ConnectionOwnerType explains).
func (*ScheduledTask) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["created_by"].Extensions = map[string]any{
		"x-enum-varnames": []any{"ScheduledTaskCreatedByAgent", "ScheduledTaskCreatedByApi"},
	}
	return schema
}

// ScheduledTaskRun is one occurrence of a task, as the API renders it.
type ScheduledTaskRun struct {
	Id           string     `json:"id"`
	TaskId       string     `json:"task_id"`
	ScheduledFor string     `json:"scheduled_for" doc:"When the occurrence was due, in RFC 3339 with the offset of the timezone of the task. For a manual run, it is the time of the request."`
	Trigger      string     `json:"trigger" doc:"The start of the run. With schedule, an occurrence came due. With manual, a caller started the run with runScheduledTask." enum:"schedule,manual"`
	State        string     `json:"state" doc:"The state of the run. With running, the router tries to deliver the occurrence. With delivered, the router delivered it. With failed, the delivery failed. With missed, the router did not deliver the occurrence because it was too late or the task was paused." enum:"running,delivered,failed,missed"`
	DeliveredTo  string     `json:"delivered_to" doc:"The channel that delivered the occurrence: \"conversation\", \"sms\", \"whatsapp\", \"imessage\" or \"phone\". It is empty until the occurrence is delivered."`
	SessionId    string     `json:"session_id"`
	Attempts     int        `json:"attempts"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	Error        *string    `json:"error" doc:"The error code of a failed or missed run. It is null for other runs. The router logs the full error. Codes of a failed run: \"delivery_failed\", \"timed_out\", \"schedule_unreadable\", \"user_on_call\", \"channel_unreachable\", \"no_reply\", \"reply_failed\", \"no_phone_number\", \"no_agent_number\", \"not_answered\", \"already_called\", \"outside_window\", \"thread_gone\", \"connection_removed\", \"tier_limit_reached\", \"not_in_team\", and the money codes \"account_suspended\", \"insufficient_credits\", \"system_limit_reached\", \"spend_limit_reached\", \"user_limit_reached\", \"spend_check_unavailable\". With already_called, the router called the user for this occurrence on an earlier attempt. With outside_window, the person of a WhatsApp thread last wrote more than 24 hours ago, and the router had no template to send. With thread_gone, the message thread of the task does not exist or is not the thread of the user. With connection_removed, the line of the thread was removed. With tier_limit_reached, the tier limits of the organization do not allow the call or the text. With not_in_team, the user who made the task is not in the team of the agent config. The code of a missed run is \"task_paused\" if the time of the run came while the task was paused."`
}

// ScheduledTaskPage is a page of scheduled tasks.
type ScheduledTaskPage struct {
	HasMore    bool            `json:"has_more"`
	Items      []ScheduledTask `json:"items" nullable:"false"`
	NextCursor *string         `json:"next_cursor,omitempty" doc:"The value of cursor for the next page. It is absent on the last page."`
}

// ScheduledTaskRunPage is a page of a task's runs.
type ScheduledTaskRunPage struct {
	HasMore    bool               `json:"has_more"`
	Items      []ScheduledTaskRun `json:"items" nullable:"false"`
	NextCursor *string            `json:"next_cursor,omitempty" doc:"The value of cursor for the next page. It is absent on the last page."`
}

type listScheduledTasksRequest struct {
	Limit     optionalParam[int]    `query:"limit" doc:"The maximum number of items on the page. Defaults to 25." minimum:"1" maximum:"200"`
	Cursor    optionalParam[string] `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
	State     optionalParam[string] `query:"state" doc:"A filter: only the tasks in this state." enum:"active,paused,completed,failed"`
	ConfigId  optionalParam[string] `query:"config_id" doc:"A filter: only the tasks of the agent config with this ID."`
	SessionId optionalParam[string] `query:"session_id" doc:"A filter: only the tasks that follow up in the session with this ID."`
}

type listScheduledTasksResponse struct {
	Body ScheduledTaskPage
}

type createScheduledTaskRequest struct {
	Body CreateScheduledTaskRequest
}

type createScheduledTaskResponse struct {
	Body ScheduledTask
}

type getScheduledTaskRequest struct {
	Id string `path:"id" doc:"The ID of the scheduled task."`
}

type getScheduledTaskResponse struct {
	Body ScheduledTask
}

type updateScheduledTaskRequest struct {
	Id   string `path:"id" doc:"The ID of the scheduled task."`
	Body UpdateScheduledTaskRequest
}

type updateScheduledTaskResponse struct {
	Body ScheduledTask
}

type pauseScheduledTaskRequest struct {
	Id string `path:"id" doc:"The ID of the scheduled task."`
}

type pauseScheduledTaskResponse struct {
	Body ScheduledTask
}

type resumeScheduledTaskRequest struct {
	Id string `path:"id" doc:"The ID of the scheduled task."`
}

type resumeScheduledTaskResponse struct {
	Body ScheduledTask
}

type runScheduledTaskRequest struct {
	Id string `path:"id" doc:"The ID of the scheduled task."`
}

type runScheduledTaskResponse struct {
	Body ScheduledTaskRun
}

type deleteScheduledTaskRequest struct {
	Id string `path:"id" doc:"The ID of the scheduled task."`
}

type listScheduledTaskRunsRequest struct {
	Id     string                `path:"id" doc:"The ID of the scheduled task."`
	Limit  optionalParam[int]    `query:"limit" doc:"The maximum number of items on the page. Defaults to 25." minimum:"1" maximum:"200"`
	Cursor optionalParam[string] `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
}

type listScheduledTaskRunsResponse struct {
	Body ScheduledTaskRunPage
}
