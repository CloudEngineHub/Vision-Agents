// Package actingfor refuses a backend that acts for a user id Stream keeps for itself, named in the user_id claim of
// its token. It is a package of its own until the auth middleware checks the claim once.
package actingfor

import (
	"context"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/transitional"
)

// actingForField names the acting-for user id in the check.
const actingForField = "user_id"

// refusal is what a backend reads when its token names a user id Stream keeps for itself.
const refusal = `the user_id in your token starts with "!", which Stream uses for its own users: use a user ID that does not start with "!"`

// Switch turns on refusing a reserved user id in the places CHA-7277 added: the
// acting-for id, a guest's id and a call id that becomes the agent id. Off, such a request is
// let through as before and counted (transitional.Switch).
var Switch = transitional.Switch{
	Name: "security.cha7277.reserved_user_ids",
	Env:  "ROUTER_SECURITY_CHA7277_RESERVED_USER_IDS",
}

// Refuse refuses a backend's session, run, task or connection made for a user
// id Stream keeps for itself, named in the user_id claim of its token. The router stores what it
// writes under that id and acts as it in Chat.
//
// Why: the Chat proxy refuses such an id, but the router is reachable by other ways too. Reads
// and deletes are left open, so what is already kept under the id stays readable and erasable.
// A device's id comes from its verified token, which the proxy has already held to Chat's rules.
func Refuse(ctx context.Context, endpoint string) (apierr.APIError, bool) {
	if !reqctx.ServerSideFrom(ctx) {
		return apierr.APIError{}, false
	}
	refused := validation.UserID(actingForField, reqctx.CallerFrom(ctx).UserID)
	if refused == nil || !Applies(ctx, endpoint) {
		return apierr.APIError{}, false
	}
	return apierr.InvalidRequest(refusal), true
}

// Applies is whether a reserved id is refused to the caller of endpoint, which
// Switch decides, and counts when it is not.
func Applies(ctx context.Context, endpoint string) bool {
	customer, _ := reqctx.CustomerFrom(ctx)
	return Switch.Applies(customer, endpoint)
}
