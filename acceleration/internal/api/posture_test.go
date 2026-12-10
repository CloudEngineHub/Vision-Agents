//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/go-chi/chi/v5"
)

// PostureSuite is about who may reach what, asked of the whole surface rather than of one
// endpoint: the spec is the list of operations, so nothing is left out because no test
// named it.
type PostureSuite struct {
	RouterSuite
}

func TestPostureSuite(t *testing.T) {
	runSuite(t, new(PostureSuite))
}

func (s *PostureSuite) SetupSuite() {
	s.RouterSuite.SetupSuite()
	// Room to keep the connection of each caller that calls at once (answersOf). The default
	// keeps two, and every other call of the walk would leave a closed one behind.
	s.server.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 16
}

func (s *PostureSuite) SetupTest() {
	s.useFixture("standard")
}

func (s *PostureSuite) TestTheCommittedSpecIsRenderedFromTheOperations() {
	// api/openapi.yaml is what every client generator reads, so one edited by hand or
	// left behind by a change to an operation is a client out of step with the server.
	committed, err := os.ReadFile("../../api/openapi.yaml")
	s.Require().NoError(err)
	rendered, err := Spec()
	s.Require().NoError(err)

	s.Equal(string(rendered), string(committed), "run go run ./cmd/openapi in acceleration/")
}

func (s *PostureSuite) TestEveryOperationTheSpecDoesNotOpenIsRefusedToEveryDevice() {
	// The spec lists every operation, the hand-written routes included. So this test reaches
	// each one that takes an app credential, not only those a test named. It catches a route
	// that a device can reach although the spec does not mark it x-client-accessible.
	// It does not catch a route that lacks a mark it should have.
	// It skips the routes with Security: [], which take no app credential.
	// A hand-written handler can refuse a device itself, as ExportData does. Such a route
	// passes even when it is outside the ServerOnly group.
	devices, refused := s.devices(), 0
	for _, operation := range s.operations() {
		if operation.public || operation.open {
			continue
		}
		refused++

		want := http.StatusForbidden
		if strings.HasPrefix(operation.path, "/v1/manage/") {
			want = http.StatusUnauthorized
		}
		for name, answer := range s.answersOf(operation, devices) {
			s.Equal(want, answer.status, "%s %s by %s", operation.method, operation.path, name)
		}
	}
	s.NotZero(refused, "the spec leaves nothing server-side only")
}

func (s *PostureSuite) TestEveryOperationTheSpecOpensAnswersEachDeviceAsItsPermissionsSay() {
	// A default that refused everything would pass the test above and leave nobody able to hold a conversation,
	// so this test checks the other half: a device is refused only what permission.Operations does not give it,
	// and then with permission_denied. Any other 401 or 403 is a route that answers a device against its mark.
	// A signed-in user is refused no open operation.
	kinds := map[string]auth.Kind{"a guest": auth.KindGuest, "an anonymous caller": auth.KindAnonymous}
	opened, deniedSomewhere := 0, 0
	for _, operation := range s.operations() {
		if !operation.open {
			continue
		}
		opened++

		for name, answer := range s.answersOf(operation, s.devices()) {
			kind, limited := kinds[name]
			need, listed := permission.Operations[operation.id]
			missing := permission.For(kind, routing.Caller{}).Missing(need)
			if limited && (!listed || missing != nil) {
				deniedSomewhere++
				s.Equal(http.StatusForbidden, answer.status, "%s %s by %s", operation.method, operation.path, name)
				s.Equal(codePermissionDenied, answer.code, "%s %s by %s", operation.method, operation.path, name)
				for _, lacked := range missing {
					s.Contains(answer.message, `"`+string(lacked)+`"`, "%s %s by %s", operation.method, operation.path, name)
				}
				continue
			}
			s.NotContains([]int{http.StatusUnauthorized, http.StatusForbidden}, answer.status,
				"%s %s by %s", operation.method, operation.path, name)
		}
	}
	s.NotZero(opened, "the spec opens nothing to a client")
	s.NotZero(deniedSomewhere, "the permission map refuses a guest nothing")
}

func (s *PostureSuite) TestEveryOperationTellsACallerWithoutBothCredentialsToAuthenticateFirst() {
	// This covers opened operations, hand-written routes with their sockets, and server-side
	// operations. The server-side check refuses only a caller it knows. So a caller without
	// both credentials gets a 401 before that check.
	tokenOnly := *s.serverClient
	tokenOnly.apiKey = ""
	keyOnly := s.serverClient.without("Authorization")
	badTokenWithKey := s.serverClient.with("Authorization", "Bearer invalid-token")
	callers := map[string]*testClient{
		"nobody": s.unauthenticatedClient, "a token alone": &tokenOnly,
		"a key alone": keyOnly, "a bad token with a key": badTokenWithKey,
	}
	asked := 0
	for _, operation := range s.operations() {
		if operation.public {
			continue
		}
		asked++

		for name, answer := range s.answersOf(operation, callers) {
			status := answer.status
			// POST /v1/agents/guests allows anonymous creation when an app api_key is provided
			// with no Authorization header; a bad token must still be 401.
			if operation.method == http.MethodPost && operation.path == "/v1/agents/guests" && name == "a key alone" {
				s.NotEqual(http.StatusUnauthorized, status, "%s %s by %s", operation.method, operation.path, name)
				continue
			}
			s.Equal(http.StatusUnauthorized, status, "%s %s by %s", operation.method, operation.path, name)
		}
	}
	s.NotZero(asked, "the spec asks nobody for a credential")
}

func (s *PostureSuite) TestHealthStaysReachableWithoutACredential() {
	// A liveness probe holds no API key, and neither does the vendor fetching a call plan.
	status, _ := s.unauthenticatedClient.call(http.MethodGet, "/health", nil)

	s.Equal(http.StatusOK, status)
}

// The four ways a credential can be wrong have to be one answer. Telling a caller that the
// key was real but the token was not is a free way to find out which keys exist.

func (s *PostureSuite) TestAnUnknownKeyIsRefusedLikeNoCredentialAtAll() {
	stranger, _, err := auth.NewCredential(auth.Test)
	s.Require().NoError(err)

	s.assertRefusedAlike(func(c *testClient) { c.apiKey = stranger })
}

func (s *PostureSuite) TestAKeyThatIsNotAKeyIsRefusedLikeNoCredentialAtAll() {
	s.assertRefusedAlike(func(c *testClient) { c.apiKey = "nonsense" })
}

func (s *PostureSuite) TestATokenSignedWithTheWrongSecretIsRefusedLikeNoCredentialAtAll() {
	elsewhere := s.data.createApp()

	s.assertRefusedAlike(func(c *testClient) {
		c.header.Set("Authorization", "Bearer "+s.signedFor(elsewhere.secret))
	})
}

func (s *PostureSuite) TestAnAppTurnsAwayALevelOfUserWithAForbidden() {
	// A level an app refuses is not a caller that gets a narrower API, it is a caller
	// that does not get in, so it is answered at the door.
	no := false
	s.useApp(s.data.createAppAdmitting(store.AppSettings{AllowAnonymous: &no}))

	status, failure := s.anonymousClient.failure(http.MethodPost, "/v1/agents/sessions/query", empty)

	s.Equal(http.StatusForbidden, status)
	s.Contains(failure, `a caller of the kind "anonymous"`,
		"a caller that has proved who it is should be told what the problem is")
}

func (s *PostureSuite) TestAnAppTakesTheLevelsItHasNotTurnedAway() {
	// The other half: the default admits, so an app with no settings written is not one
	// whose users have all been locked out.
	status, _ := s.anonymousClient.call(http.MethodPost, "/v1/agents/sessions/query", empty)

	s.Equal(http.StatusOK, status)
}

// assertRefusedAlike checks a credential wrong in one way is refused the same way as one
// that is missing altogether, body and all.
func (s *PostureSuite) assertRefusedAlike(wrongly func(*testClient)) {
	presenting := *s.client
	presenting.header = s.client.header.Clone()
	wrongly(&presenting)

	status, refusal := presenting.call(http.MethodGet, "/v1/stt/providers", nil)
	s.Equal(http.StatusUnauthorized, status)

	_, nothingAtAll := s.unauthenticatedClient.call(http.MethodGet, "/v1/stt/providers", nil)
	s.Equal(withoutDuration(nothingAtAll), withoutDuration(refusal))
}

// withoutDuration is an answer with the time it took taken out of it, which two refusals
// are never going to agree on. What is left is what a caller could tell them apart by.
func withoutDuration(body []byte) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return string(body)
	}
	delete(fields, "duration")
	rendered, err := json.Marshal(fields)
	if err != nil {
		return string(body)
	}
	return string(rendered)
}

// devices are every caller the router takes for an end user's device.
func (s *PostureSuite) devices() map[string]*testClient {
	return map[string]*testClient{
		"a user":              s.client,
		"a guest":             s.guestClient,
		"an anonymous caller": s.anonymousClient,
	}
}

// postureAnswer is a caller's status, and the error code and message when the body is the error envelope.
type postureAnswer struct {
	status        int
	code, message string
}

// answersOf is what each caller is answered by one operation. They call at once: the
// session socket waits seconds for a session still starting before it says there is none.
func (s *PostureSuite) answersOf(operation operationSummary, callers map[string]*testClient) map[string]postureAnswer {
	var mu sync.Mutex
	var calls sync.WaitGroup
	answers := map[string]postureAnswer{}
	failed := map[string]error{}
	for name, caller := range callers {
		request, err := http.NewRequest(operation.method, caller.requestURL(caller.base(), fill(operation.path)), strings.NewReader("{}"))
		s.Require().NoError(err)
		request.Header = caller.header.Clone()
		request.Header.Set("Content-Type", "application/json")
		calls.Go(func() {
			var body []byte
			response, err := s.server.Client().Do(request)
			if err == nil {
				// Read to the end, so the connection is used again.
				body, err = readAll(response)
				_ = response.Body.Close()
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed[name] = err
				return
			}
			var envelope ErrorResponse
			_ = json.Unmarshal(body, &envelope)
			answers[name] = postureAnswer{status: response.StatusCode, code: envelope.Error.Code, message: envelope.Error.Message}
		})
	}
	calls.Wait()
	s.Require().Empty(failed, "%s %s", operation.method, operation.path)
	return answers
}

// without is the same caller leaving one header out.
func (c *testClient) without(header string) *testClient {
	less := *c
	less.header = c.header.Clone()
	less.header.Del(header)
	return &less
}

// operations are the ones the spec describes. They include the hand-written routes. So the
// tests below ask those routes too. For those routes, the mark in the spec decides nothing.
func (s *PostureSuite) operations() []operationSummary {
	return specifiedOperations((&Server{}).newAPI(chi.NewRouter()).OpenAPI())
}

// empty is a body that validates nowhere, for a call that has to be refused before a
// handler reads it.
var empty = map[string]any{}

// pathParameter fills in for an id, because a refusal comes before the handler that would
// look the resource up.
var pathParameter = regexp.MustCompile(`\{[^}]+\}`)

func fill(path string) string { return pathParameter.ReplaceAllString(path, "x") }
