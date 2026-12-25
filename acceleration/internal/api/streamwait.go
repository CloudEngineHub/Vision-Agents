package api

import (
	"net/http"
	"strconv"
	"time"
)

// streamRetryAfter is how long a caller is told to wait while the router does not yet know
// which Stream app is its own, which it learns from Stream within a few attempts.
const streamRetryAfter = 30 * time.Second

// errStreamUnknown is what work that may be the deployment app's answers until that app's
// id is known: try again shortly, rather than a guess at which app to act in.
var errStreamUnknown = unavailable("the router has no information about its own Stream app yet: try again later")

// errStreamTokenUnavailable is the answer when the token the router holds for a customer's Stream
// app is under the app's data key and could not be opened (streamapp.ErrTokenKeyUnavailable).
// Its text differs from errProviderKeyUnavailable's, since no provider key is involved.
var errStreamTokenUnavailable = unavailable("the router cannot read the token of your Stream app now: try again in a few minutes")

// errStreamTokenRefused is the answer when Stream refused the credential the router acts in a
// customer's Stream app with (streamapp.Refused).
var errStreamTokenRefused = unavailable("the router has no token that your Stream app accepts now: try again in a few minutes")

// writeStreamWaiting answers a request waiting on the deployment's own app: try again.
func writeStreamWaiting(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(int(streamRetryAfter.Seconds())))
	writeError(w, errStreamUnknown)
}

// streamWaitingError is errStreamUnknown with the Retry-After Huma answers it with.
type streamWaitingError struct{ APIError }

func (streamWaitingError) GetHeaders() http.Header {
	return http.Header{"Retry-After": {strconv.Itoa(int(streamRetryAfter.Seconds()))}}
}

// streamWaiting is the same answer from an operation declared in Go.
func streamWaiting() error {
	return streamWaitingError{errStreamUnknown}
}
