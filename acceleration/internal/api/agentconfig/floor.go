package agentconfig

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// FloorControlOr is what a caller sent in place of stored: left out keeps it, sent replaces
// it whole, and empty is no choice again, which the router's default rules.
func FloorControlOr(stored store.FloorControl, sent *schema.FloorControl) store.FloorControl {
	if sent == nil {
		return stored
	}
	return store.FloorControl{Model: schema.Value(sent.Model), MaxWaitMs: schema.Value(sent.MaxWaitMs)}
}

// RenderedFloorControl renders a stored choice for the wire, the opt-out included, and nothing
// for none chosen: an agent reads back what it stored.
func RenderedFloorControl(stored store.FloorControl) *schema.FloorControl {
	if stored.IsZero() {
		return nil
	}
	rendered := &schema.FloorControl{Model: new(stored.Model)}
	if stored.MaxWaitMs != 0 {
		rendered.MaxWaitMs = new(stored.MaxWaitMs)
	}
	return rendered
}

// FloorRefusal is why a floor control sent is refused, if it is: end_of_turn, which it
// replaced; the input rules in schema.FloorControl.Validate; and stream/chorus-asr on a router
// without a chorus-asr server. Only what is sent is held to the router: a stored choice a write
// leaves out stays as it is, and its sessions ask nothing of a router without a server.
func FloorRefusal(audioFloor *audiofloor.Client, sent *schema.FloorControl, endOfTurn any) (apierr.APIError, bool) {
	if endOfTurn != nil {
		return apierr.ErrEndOfTurn, true
	}
	if err := sent.Validate(); err != nil {
		return apierr.InvalidRequest(err.Error()), true
	}
	return FloorDeploymentRefusal(audioFloor, sent)
}

// FloorDeploymentRefusal refuses floor_control when the deployment lacks the chorus-asr server
// it asks for. Pure input rules live in schema.FloorControl.Validate.
func FloorDeploymentRefusal(audioFloor *audiofloor.Client, sent *schema.FloorControl) (apierr.APIError, bool) {
	if sent != nil && session.FloorModeOf(FloorControlOr(store.FloorControl{}, sent)).Asks() && audioFloor == nil {
		return apierr.ErrNoChorusASR, true
	}
	return apierr.APIError{}, false
}

// SessionFloorRuntimeRefusal checks what only this deployment and its chorus-asr server can
// decide about a session's floor_control. Callers whose request already passed
// CreateSessionRequest.Validate call this; legacy callers that did not call SessionFloorRefusal.
func SessionFloorRuntimeRefusal(ctx context.Context, audioFloor *audiofloor.Client, logger *slog.Logger, sent *schema.FloorControl) (apierr.APIError, bool) {
	if failure, refused := FloorDeploymentRefusal(audioFloor, sent); refused {
		return failure, true
	}
	if sent == nil {
		return apierr.APIError{}, false
	}
	if _, message, ok := FloorComplaint(ctx, audioFloor, logger, FloorControlOr(store.FloorControl{}, sent), store.FloorControl{}); !ok {
		return apierr.InvalidRequest(message), true
	}
	return apierr.APIError{}, false
}

// SessionFloorRefusal is why a new session's request is refused for what it sends of
// floor_control, if it is: held to what a config's write is.
func SessionFloorRefusal(ctx context.Context, audioFloor *audiofloor.Client, logger *slog.Logger, sent *schema.FloorControl, endOfTurn any) (apierr.APIError, bool) {
	if failure, refused := FloorRefusal(audioFloor, sent, endOfTurn); refused {
		return failure, true
	}
	return SessionFloorRuntimeRefusal(ctx, audioFloor, logger, sent)
}

// maxWaitCheck bounds asking the chorus-asr server what it publishes while an agent is
// written, so a server that is down does not hold the write.
const maxWaitCheck = 2 * time.Second

// FloorComplaint reports what is wrong with a floor control's max_wait_ms, if anything,
// and what a sync should be told about one it keeps that may not do what it says. chosen is
// the agent's floor control after the write, and was before it.
//
// A wait is checked against the frontier the chorus-asr server publishes, so one shorter than
// every measured point's is refused while the agent is written, unless it is unchanged. A wait
// the server could not be asked about is kept, with a warning: the agent is not refused for a
// server that is down. So is one that chooses a point failing the dictation guard, with what it
// was measured to do.
func FloorComplaint(ctx context.Context, audioFloor *audiofloor.Client, logger *slog.Logger, chosen, was store.FloorControl) (warning, message string, ok bool) {
	if chosen.MaxWaitMs == 0 || chosen == was || audioFloor == nil || !session.FloorModeOf(chosen).Asks() {
		return "", "", true
	}
	// As the server publishes it now, rather than as the sessions last read it: the agent is
	// written once, and a session reads the policy again as it goes.
	asking, cancel := context.WithTimeout(ctx, maxWaitCheck)
	defer cancel()
	policy, err := audioFloor.PolicyNow(asking)
	if err != nil {
		logger.Warn("could not check an agent's floor_control.max_wait_ms against the chorus-asr server", "error", err)
		return "the router did not check floor_control.max_wait_ms because it could not get the points from the chorus-asr server", "", true
	}
	ending, err := policy.Resolve(session.EndOfTurnOf(chosen))
	if err != nil {
		return "", err.Error(), false
	}
	return guardWarning(ending), "", true
}

// guardWarning says, of a measured point that fails the dictation guard, what it was measured
// to do to callers reading out a number, an ID or a spelled name: the app asking for it is
// told rather than finding out on a call.
func guardWarning(ending audiofloor.Ending) string {
	point := ending.Point
	if point == nil || point.Measured.DictationGuard {
		return ""
	}
	m := point.Measured
	return fmt.Sprintf("the %d ms point of floor_control.max_wait_ms fails the dictation guard because it ends the turn in %d of %d slow counts "+
		"before the last number and in %s of the real pauses in dictated numbers, IDs and spelled names",
		point.MaxWaitMs, m.SlowCountsCut, m.SlowCounts, strconv.FormatFloat(100*m.DictationPausesCut, 'f', 1, 64)+"%")
}
