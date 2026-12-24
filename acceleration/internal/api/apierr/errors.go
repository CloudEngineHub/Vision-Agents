package apierr

import (
	"fmt"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

var ErrMissingCustomer = APIError{
	Type: ErrorTypeAuthentication, Code: errcode.MissingCustomer,
	Message: `the request is not authenticated: set your key ID in the api_key query parameter, and a JWT signed with the secret of the key in the Authorization header as "Bearer <jwt>"`,
}

// ErrNoConfigs is what the config and skill paths say on a deployment without a database.
// They are stored rather than computed, so there is nothing to serve without one.
var ErrNoConfigs = NotConfigured("agent_configs", "this deployment cannot store agent configs")

// ErrNoConnectors is returned by the connector routes when the deployment has no database, so
// no connector definitions exist.
var ErrNoConnectors = NotConfigured("connectors", "this deployment cannot store connectors")

// ErrNoConnections is what the connection routes say on a deployment without a database.
var ErrNoConnections = NotConfigured("connections", "this deployment cannot store connections")

// ConnectionNotFound refuses an ID that refers to no connection the caller may have.
// The caller must cut id with quote.Value first, because this package cannot import quote.
func ConnectionNotFound(id string) APIError {
	return NotFound(fmt.Sprintf("the connection with ID %q does not exist", id))
}

// ErrUnknownConfig is what a caller is told about a config that is not theirs, which is the
// same thing they are told about one that never existed.
var ErrUnknownConfig = NotFound("the agent config does not exist")

// AgentConfigNotFound refuses an ID that refers to no agent config of the customer. The caller
// cuts id with quote.Value, which this package does not import.
func AgentConfigNotFound(id string) APIError {
	return NotFound(fmt.Sprintf("the agent config with ID %q does not exist", id))
}

// ConnectorNotFound refuses an ID that is neither a built-in connector nor one of the app's own.
// The caller cuts id with quote.Value, which this package does not import.
func ConnectorNotFound(id string) APIError {
	return NotFound(fmt.Sprintf("the connector with ID %q does not exist", id))
}

// ErrNoSessions is what every session path says on a deployment that only inspects routing.
var ErrNoSessions = NotConfigured("sessions", "this deployment does not run sessions")

// ErrNoManagement is what every management path says on a deployment with no manage keys. It names
// no setting, since any caller reads it, an unauthenticated one included.
var ErrNoManagement = NotConfigured("management", "this deployment does not run the management API")

// ErrUnknownSession is what a caller is told about a session that is not theirs, which is the
// same thing they are told about one that never existed.
var ErrUnknownSession = NotFound("the session does not exist")

// SessionExists returns the error for a session ID that is in use. The caller cuts
// id with quote.Value, which this package does not import.
func SessionExists(id string) APIError {
	if id == "" {
		return Conflict("a session with this ID already exists")
	}
	return Conflict(fmt.Sprintf("the session with ID %q already exists", id))
}

// ErrTeamsUnreadable refuses a config to an end user whose teams Stream did not tell, in an
// app that keeps each team's configs to its own users. Opening it anyway would let anybody in
// while Stream is down, and a 404 would say the config is gone when asking again may work.
var ErrTeamsUnreadable = Unavailable("the router cannot read the teams of the user from Stream now: try again later")

// ErrNoChorusASR refuses stream/chorus-asr on a router with no chorus-asr server to ask.
var ErrNoChorusASR = NotConfigured("chorus_asr", `this deployment cannot use the floor_control model "stream/chorus-asr": use "flow-controller"`)

// ErrEndOfTurn refuses end_of_turn, which floor_control's max_wait_ms replaced.
var ErrEndOfTurn = InvalidRequest("end_of_turn is not supported: set floor_control.model and floor_control.max_wait_ms")

// ErrCallWithPhone refuses a call named for a phone session, which is on its own call.
var ErrCallWithPhone = InvalidRequest("a phone session cannot join another call: remove call from the request")

// ErrCallInAnotherApp refuses a call another Stream app holds than the one the session acts
// in: the agent would join a call of the same name in its own app, where nobody is.
var ErrCallInAnotherApp = InvalidRequest("the call is in a different Stream app from the session")

// ErrCallInSharedApp refuses a call named by a session that acts in a Stream app shared with
// other customers: every customer's calls are in that app, so a named call could be anyone's.
var ErrCallInSharedApp = Forbidden("a session in a shared Stream app cannot join an existing call: remove call from the request")

// ErrProviderKeyUnavailable is the answer when a request would run on the app's own provider key,
// but the key could not be opened under the app's data key (routing.ErrCustomerKeyUnavailable).
// appkeys logs a KMS error that caused it, and providerkeys.Open logs any other cause.
var ErrProviderKeyUnavailable = Unavailable("the router cannot read your provider key for this model now: try again later")

// ErrCallUnchecked refuses a session id whose call the router could not tell the customer of.
var ErrCallUnchecked = Unavailable("the router cannot check the owner of the call now: try again later")

var ErrNoMemory = NotConfigured("memory", "this deployment cannot use memory")

// ErrUsageUnavailable is the answer when the usage service did not give what a request asked it for.
var ErrUsageUnavailable = Unavailable("the usage service is not available now: try again later")

// ErrToBeforeFrom refuses a range of days that ends before it starts.
var ErrToBeforeFrom = InvalidRequest("to must not be before from")
