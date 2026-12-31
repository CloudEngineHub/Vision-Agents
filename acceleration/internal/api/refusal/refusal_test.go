package refusal

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

const (
	unkeptText  = "this deployment cannot store a session: set incognito to true"
	setupText   = "the setup of the agent does not allow this session: create the session from your backend to see the reason"
	accountText = "the agent uses an account that is not connected or needs a new connection: connect the account, then start the session again"
)

type RefusalSuite struct {
	suite.Suite
}

func TestRefusalSuite(t *testing.T) {
	suite.Run(t, new(RefusalSuite))
}

// answers checks what a caller reads: the status, type, code and message, and no header when retry is empty.
func (s *RefusalSuite) answers(err error, status int, errorType, code, message, retry string) {
	s.T().Helper()
	answer, refused := apierr.Of(err)
	s.Require().True(refused, "%v", err)
	s.Equal(status, answer.GetStatus(), message)
	s.EqualValues(errorType, answer.Type, message)
	s.Equal(code, answer.Code, message)
	s.Equal(message, answer.Message)
	s.Empty(answer.Limit, message)
	withHeaders, has := err.(interface{ GetHeaders() http.Header })
	s.Equal(retry != "", has, message)
	if has {
		s.Equal(http.Header{"Retry-After": {retry}}, withHeaders.GetHeaders())
	}
}

// A refusal about money under another status or code would have a client pay, wait or give up when it should
// not, and one without its Retry-After would have it ask again at once.
func (s *RefusalSuite) TestARefusalAboutMoneyKeepsItsAnswer() {
	for _, row := range []struct {
		err                            error
		status                         int
		errorType, code, message, wait string
	}{
		{policy.ErrSuspended, 403, "permission", "account_suspended", "the organization is suspended: contact support", ""},
		{policy.ErrNoCredits, 402, "payment_required", "insufficient_credits", "the organization has no credit left", ""},
		{policy.ErrTopUpRequired, 402, "payment_required", "top_up_required", "the organization has only trial credit: add credit first", ""},
		{policy.ErrSystemLimit, 402, "payment_required", "system_limit_reached", "the organization reached its spend hard limit", ""},
		{policy.ErrBudgetSpent, 402, "payment_required", "spend_limit_reached", "a spend limit is reached", ""},
		{policy.ErrUserLimit, 429, "rate_limited", "user_limit_reached", "the spend limit of the user is reached", ""},
		{policy.ErrSpendCheckUnavailable, 503, "unavailable", "spend_check_unavailable",
			"the router cannot check the spend now: try again later", "5"},
	} {
		s.answers(RefusedRequest(row.err), row.status, row.errorType, row.code, row.message, row.wait)
		answer, refused := MoneyError(row.err)
		s.True(refused, row.code)
		s.answers(answer, row.status, row.errorType, row.code, row.message, "")
		s.True(MoneyCode(row.code), row.code)
	}
}

// The errors around a refusal can say what the router was doing. The answer leaves out the text of every wrapper outside the one directly around the refusal.
func (s *RefusalSuite) TestARefusalAboutMoneyReadsAsThePolicyWroteIt() {
	for _, row := range []struct {
		err     error
		message string
	}{
		{policy.Refusal("insufficient_credits", false), "the organization has no credit left"},
		{fmt.Errorf("open session: %w", policy.Refusal("insufficient_credits", false)), "the organization has no credit left"},
		{fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", policy.Refusal("insufficient_credits", false))), "the organization has no credit left"},
		{fmt.Errorf("%w: %w", session.ErrInvalid, policy.Refusal("insufficient_credits", false)), "the organization has no credit left"},
		{errors.Join(errors.New("first"), policy.ErrNoCredits), "the organization has no credit left"},
		{errors.Join(fmt.Errorf("first: %w", policy.ErrNoCredits), fmt.Errorf("second: %w", policy.ErrNoCredits)), "first: the organization has no credit left"},
		{fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", policy.ErrNoCredits)), "inner: the organization has no credit left"},
		{errors.Join(errors.New("first"), fmt.Errorf("outer: %w", policy.ErrNoCredits)), "outer: the organization has no credit left"},
	} {
		answer, refused := MoneyError(row.err)
		s.True(refused, "%v", row.err)
		s.answers(answer, 402, "payment_required", "insufficient_credits", row.message, "")
	}
}

// An error that only reads like a refusal about money would be answered as one.
func (s *RefusalSuite) TestAnyOtherErrorIsNotAboutMoney() {
	for _, err := range []error{nil, errors.New("the organization has no credit left"), session.ErrInvalid, policy.ErrSandboxLimit} {
		answer, refused := MoneyError(err)
		s.False(refused, "%v", err)
		s.Zero(answer)
		s.Nil(MoneyHeaders(err), "%v", err)
	}
	for _, code := range []string{"", "not_configured", "rate_limited", "payment_required"} {
		s.False(MoneyCode(code), code)
	}
}

// A Retry-After on a refusal with no known end would have the client ask again too early.
func (s *RefusalSuite) TestARefusalWithNoKnownEndHasNoRetryAfter() {
	s.Equal(http.Header{"Retry-After": {"5"}}, MoneyHeaders(fmt.Errorf("outer: %w", policy.ErrSpendCheckUnavailable)))
	for _, err := range []error{policy.ErrUserLimit, policy.Refusal("user_limit_reached", false), policy.ErrNoCredits, policy.ErrBudgetSpent} {
		s.Nil(MoneyHeaders(err), "%v", err)
	}
}

// A refusal answered as another one, or not at all, would send the caller a 500 or the wrong thing to correct.
func (s *RefusalSuite) TestARefusedRequestKeepsItsAnswer() {
	for _, row := range []struct {
		err                      error
		status                   int
		errorType, code, message string
	}{
		{session.ErrNoStreamKeys, 400, "invalid_request", "not_configured", unkeptText},
		{session.ErrStreamKeysRejected, 400, "invalid_request", "not_configured", unkeptText},
		{routing.ErrCustomerKeyUnavailable, 503, "unavailable", "unavailable",
			"the router cannot read your provider key for this model now: try again later"},
		{store.ErrCallUnchecked, 503, "unavailable", "unavailable", "the router cannot check the owner of the call now: try again later"},
		{session.ErrToolNotConfigured, 400, "invalid_request", "tool_not_configured",
			"outer: no tool group of the agent config has the tools: " +
				"add them to a tool group under tools in the agent config"},
		{session.ErrNoMemory, 400, "invalid_request", "not_configured", "this deployment cannot use memory"},
		{session.ErrNotConfigured, 400, "invalid_request", "not_configured", "this deployment cannot run this session"},
		{conversation.ErrNotYours, 404, "not_found", "not_found", "the session does not exist"},
		{conversation.ErrAlreadyOpen, 409, "conflict", "conflict", "outer: the conversation is already open in a different session"},
	} {
		s.answers(RefusedRequest(fmt.Errorf("outer: %w", row.err)), row.status, row.errorType, row.code, row.message, "")
	}
}

// A device refused for a permission would read a 500, or a 403 with another code, when it
// should read which permissions to ask for.
func (s *RefusalSuite) TestADeniedErrorIsAPermissionDenied() {
	denied := &permission.DeniedError{Missing: []permission.Name{permission.SessionVoice}}
	s.answers(RefusedRequest(stack.Wrap(denied)), 403, "permission", "permission_denied", denied.Error(), "")
	s.Contains(denied.Error(), `"session.voice"`)
}

// A refusal taken out of the list would send the caller a 500 that says nothing of what to correct.
func (s *RefusalSuite) TestACallersMistakeIsAnsweredInItsOwnWords() {
	for _, row := range []struct {
		err     error
		message string
	}{
		{session.ErrInvalid, "session: invalid request"},
		{conversation.ErrInvalid, "conversation: invalid request"},
		{agent.ErrInvalid, "agent: invalid request"},
		{harness.ErrInvalid, "harness: invalid skills or tools"},
		{routing.ErrRequest, "routing: the request was refused"},
		{routing.ErrModelNotAllowed, "the policies of the organization or the app do not allow the model"},
		{session.ErrNoStreamApp, "the app has no Stream app for the conversation: " +
			"call through the gateway with Stream keys that belong to the app, or set incognito to true"},
		{session.ErrAppStreamKeysRejected, "Stream does not accept the Stream keys of the app: " +
			"correct the keys in the gateway, or set incognito to true"},
		{session.ErrNoAgentChannelType, `the Stream app of the app has no channel type "agent"`},
		{session.ErrUnsafeAgentChannelType, `the grants of the channel type "agent" let clients create, change or join channels, ` +
			"or read channels that they are not members of: restrict the grants"},
		{session.ErrConversationReadOnly, "the conversation is in the shared Stream app of the router and is read-only: " +
			"fork a session of the conversation to continue it"},
		{session.ErrConversationElsewhere, "the conversation is in a different Stream app from the Stream app of the call: " +
			"fork a session of the conversation to continue it"},
		{session.ErrMemoryRegion, `memory is available only in the region "us"`},
		{streamapp.ErrStreamAppMoved, "the data is in a Stream app that the router no longer uses for your app"},
		{streamapp.ErrReadOnly, "the data is in the shared Stream app of the router, and you can only read it"},
		{conversation.ErrResponseRunning, "a response is already running"},
		{conversation.ErrCommandNotFound, "the command does not exist"},
		{sts.ErrNoText, "the speech-to-speech model of the session does not accept text"},
		{sts.ErrNoImages, "the speech-to-speech model of the session does not accept images"},
		{sts.ErrNoTools, "the speech-to-speech model of the session cannot use tools"},
		{sts.ErrInstructionsFixed, "the speech-to-speech model of the session cannot change its instructions during the call"},
		{sts.ErrToolsFixed, "the speech-to-speech model of the session cannot change its tools during the call"},
		{sts.ErrNoCallUpdates, "the speech-to-speech model of the session cannot get updates about a running tool call"},
		{tts.ErrIDSpoken, "use a different ID for the next utterance"},
	} {
		s.True(session.CallerMistake(row.err), row.message)
		s.answers(RefusedRequest(fmt.Errorf("outer: %w", row.err)), 400, "invalid_request", "invalid_request", "outer: "+row.message, "")
	}
	refused := conversation.RefusedRead("the conversation belongs to another user")
	s.True(session.CallerMistake(refused))
	s.answers(RefusedRequest(fmt.Errorf("outer: %w", refused)), 400, "invalid_request", "invalid_request",
		"the conversation belongs to another user", "")
}

// A caller that reads where in the router a mistake was found, such as "agent: start llm: ", reads
// our internals and a package name.
func (s *RefusalSuite) TestACallersMistakeIsAnsweredWithoutTheContextAroundIt() {
	mistake := routing.Refused(errors.New(`the model "x/y" does not exist`))

	s.answers(RefusedRequest(fmt.Errorf("agent: start llm: %w", mistake)), 400, "invalid_request", "invalid_request",
		`the model "x/y" does not exist`, "")
}

func (s *RefusalSuite) TestAJoinWhenStreamVideoIsNotEnabledGetsAFixedMessage() {
	joined := fmt.Errorf(`agent: join edge: streamedge: join default:call-1: join call default:call-1: `+
		`code: , message: JoinCall failed with error: "video is not enabled on this server": %w`, agent.ErrNoVideo)

	var refused apierr.APIError
	s.Require().ErrorAs(RefusedRequest(joined), &refused)
	s.Equal(http.StatusBadRequest, refused.GetStatus())
	s.Equal("invalid_request", refused.Code)
	s.Equal("Stream Video is not enabled for the Stream app of the call", refused.Message)
	s.True(session.CallerMistake(joined), "it is still a mistake of the caller")
}

// The text of any other error can name the database, so it goes on unchanged to be answered as a 500.
func (s *RefusalSuite) TestAnyOtherErrorGoesOnUnchanged() {
	s.NoError(RefusedRequest(nil))
	for _, err := range []error{
		errors.New("dial tcp 10.0.0.7"), session.ErrSessionExists, session.ErrNoAgentCallType,
		streamapp.ErrDeploymentAppUnknown, session.ErrConnectorSetup, session.ErrConnectorAccount, policy.ErrPromptInjection,
	} {
		s.False(session.CallerMistake(err), "%v", err)
		s.Same(err, RefusedRequest(err))
	}
}

// An error can be two refusals at once. The wrong one of them would tell the caller to correct the wrong thing.
func (s *RefusalSuite) TestTheFirstOfTwoRefusalsIsAnswered() {
	for _, row := range []struct {
		first, second error
		code, message string
	}{
		{policy.ErrSuspended, policy.ErrNoCredits, "account_suspended", "the organization is suspended: contact support"},
		{policy.ErrNoCredits, policy.ErrTopUpRequired, "insufficient_credits", "the organization has no credit left"},
		{policy.ErrTopUpRequired, policy.ErrSystemLimit, "top_up_required", "the organization has only trial credit: add credit first"},
		{policy.ErrSystemLimit, policy.ErrBudgetSpent, "system_limit_reached", "the organization reached its spend hard limit"},
		{policy.ErrBudgetSpent, policy.ErrUserLimit, "spend_limit_reached", "a spend limit is reached"},
		{policy.ErrUserLimit, policy.ErrSpendCheckUnavailable, "user_limit_reached", "the spend limit of the user is reached"},
		{policy.ErrNoCredits, session.ErrNoStreamKeys, "insufficient_credits", "the organization has no credit left"},
		{session.ErrNoStreamKeys, routing.ErrCustomerKeyUnavailable, "not_configured", unkeptText},
		{routing.ErrCustomerKeyUnavailable, store.ErrCallUnchecked, "unavailable", apierr.ErrProviderKeyUnavailable.Message},
		{store.ErrCallUnchecked, session.ErrToolNotConfigured, "unavailable", "the router cannot check the owner of the call now: try again later"},
		{session.ErrToolNotConfigured, session.ErrNoMemory, "tool_not_configured",
			"session: memory is unavailable; configure the backend memory provider\nno tool group of the agent config has the tools: " +
				"add them to a tool group under tools in the agent config"},
		{session.ErrNoMemory, session.ErrNotConfigured, "not_configured", "this deployment cannot use memory"},
		{session.ErrNotConfigured, conversation.ErrNotYours, "not_configured", "this deployment cannot run this session"},
		{conversation.ErrNotYours, conversation.ErrAlreadyOpen, "not_found", "the session does not exist"},
		{conversation.ErrAlreadyOpen, session.ErrInvalid, "conflict", "session: invalid request\nthe conversation is already open in a different session"},
		{conversation.ErrNotYours, conversation.RefusedRead("conversation belongs to another"), "not_found", "the session does not exist"},
	} {
		answer, refused := apierr.Of(RefusedRequest(errors.Join(row.second, row.first)))
		s.Require().True(refused)
		s.Equal(row.code, answer.Code, row.message)
		s.Equal(row.message, answer.Message)
	}
}

// The reason a connector binding refused a session names the app's bindings, so a device that read it would
// learn what the app's developer set up.
func (s *RefusalSuite) TestADeviceIsNotToldWhatAConnectorBindingRefused() {
	for _, row := range []struct {
		err     error
		message string
	}{
		{session.ErrConnectorSetup, setupText},
		{session.ErrConnectorAccount, accountText},
		{errors.Join(session.ErrConnectorSetup, session.ErrConnectorAccount), accountText},
	} {
		named := fmt.Errorf("binding crm of connector salesforce: %w: %w", session.ErrInvalid, row.err)
		s.answers(RefusalFor(false, named), 400, "invalid_request", "invalid_request", row.message, "")
		s.answers(RefusedRequest(RefusalFor(false, named)), 400, "invalid_request", "invalid_request", row.message, "")
		s.Same(named, RefusalFor(true, named), "the app's server reads the full reason")
		s.ErrorContains(RefusedRequest(named), "binding crm of connector salesforce")
	}
}

// Hiding any other error would keep a device from reading what it can correct.
func (s *RefusalSuite) TestAnyOtherRefusalIsTheSameForADeviceAndAServer() {
	for _, err := range []error{errors.New("dial tcp 10.0.0.7"), session.ErrInvalid, session.ErrNoStreamKeys, policy.ErrNoCredits} {
		s.Same(err, RefusalFor(false, err))
		s.Same(err, RefusalFor(true, err))
	}
	s.NoError(RefusalFor(false, nil))
}

// The words of these shared answers are what a caller acts on.
func (s *RefusalSuite) TestTheSharedAnswersKeepTheirWords() {
	s.answers(ErrUnkept, 400, "invalid_request", "not_configured", unkeptText, "")
	s.answers(ErrSessionNotConfigured, 400, "invalid_request", "not_configured", "this deployment cannot run this session", "")
	s.answers(ErrNoAgentCallType, 400, "invalid_request", "not_configured",
		`the Stream app has no "agent" call type: create it with `+
			`getstream api CreateCallType --request '{"name":"agent"}'`, "")
	s.answers(RefusedRequest(session.ErrConcurrencyLimited), 429, "rate_limited", "concurrency_limited",
		"maximum concurrent sessions reached for this agent; try again later", "")
}

func (s *RefusalSuite) TestCallerToolsLimitErrorIsAnsweredAsValidationFailed() {
	err := routing.Refused(&session.CallerToolsLimitError{
		Field:  "tools[0].description",
		Reason: "must have 4096 characters or fewer",
	})

	answer, ok := apierr.Of(RefusedRequest(err))
	s.Require().True(ok)
	s.Equal(http.StatusBadRequest, answer.Status())
	s.Equal(errcode.ValidationFailed, answer.Code)
	s.Equal("validation failed: must have 4096 characters or fewer (body.tools[0].description)", answer.Message)
	s.Equal(map[string]string{"tools.0.description": "must have 4096 characters or fewer"}, answer.ExceptionFields())
	s.Equal(errcode.ValidationFailed, session.FailureCode(err))
}

// Defect: RefusedRequest gets a new refusal and session.FailureCode does not. The error frame
// then has the code of the refusal, and the stored turn has internal_error.
func (s *RefusalSuite) TestFailureCodeKnowsEachErrorThatRefusedRequestRefuses() {
	files := token.NewFileSet()
	parse := func(name string) *ast.File {
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		s.Require().NoError(err)
		return file
	}
	refusals := refusedErrors(parse("refusal.go"), "RefusedRequest", "unkeptAnswer")
	stored := parse(filepath.Join("..", "..", "session", "caller_mistake.go"))
	known := refusedErrors(stored, "FailureCode")
	for name := range refusedErrors(stored, "callerMistakes") {
		known[name] = true
	}
	s.Require().NotEmpty(refusals)
	for name := range refusals {
		s.True(known[name], "session.FailureCode gives no code for %s, which RefusedRequest refuses", name)
	}
}

// refusedErrors returns the names of the errors that the named functions or variables of file
// compare an error with: the second argument of errors.Is and each element of an []error.
func refusedErrors(file *ast.File, names ...string) map[string]bool {
	found := map[string]bool{}
	add := func(expr ast.Expr) {
		name := ""
		switch typed := expr.(type) {
		case *ast.Ident:
			name = typed.Name
		case *ast.SelectorExpr:
			name = typed.Sel.Name
		}
		// A local variable, such as the loop variable of unkeptAnswer, is not the name of an error.
		if strings.HasPrefix(name, "Err") {
			found[name] = true
		}
	}
	for _, declaration := range file.Decls {
		var body ast.Node
		switch typed := declaration.(type) {
		case *ast.FuncDecl:
			if slices.Contains(names, typed.Name.Name) {
				body = typed.Body
			}
		case *ast.GenDecl:
			for _, spec := range typed.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok && slices.Contains(names, value.Names[0].Name) {
					body = value
				}
			}
		}
		if body == nil {
			continue
		}
		ast.Inspect(body, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.CallExpr:
				if call, ok := typed.Fun.(*ast.SelectorExpr); ok && call.Sel.Name == "Is" && len(typed.Args) == 2 {
					add(typed.Args[1])
				}
				if call, ok := typed.Fun.(*ast.SelectorExpr); ok && call.Sel.Name == "CallerMistake" {
					found["CallerMistake"] = true
				}
				if call, ok := typed.Fun.(*ast.Ident); ok && call.Name == "CallerMistake" {
					found["CallerMistake"] = true
				}
			case *ast.CompositeLit:
				if array, ok := typed.Type.(*ast.ArrayType); ok {
					if element, ok := array.Elt.(*ast.Ident); ok && element.Name == "error" {
						for _, value := range typed.Elts {
							add(value)
						}
					}
				}
			}
			return true
		})
	}
	return found
}
