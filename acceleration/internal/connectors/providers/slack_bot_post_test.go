package providers_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// postTool is the name of slack_bot's post tool. The model calls it through the binding's name,
// slack.
const postTool = "post_message_as_bot"

// botToken is the synthetic bot token the test connection holds.
const botToken = "xoxb-synthetic-bot-token"

// SlackBotPostSuite calls slack_bot's post tool through the http source and the oauth2_code
// scheme. Its Slack is a local server that records each request and answers as the test sets it.
type SlackBotPostSuite struct {
	suite.Suite
	manifest core.Manifest
	slack    *recordingSlack
	resolver *botResolver
}

func TestSlackBotPostSuite(t *testing.T) {
	suite.Run(t, new(SlackBotPostSuite))
}

func (s *SlackBotPostSuite) SetupTest() {
	raw, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	s.Require().NoError(err)
	s.manifest, err = core.ParseManifest(raw)
	s.Require().NoError(err)
	s.resolver = &botResolver{}
	s.slack = &recordingSlack{answer: `{"ok":true,"channel":"C0000CHAN","ts":"1759740000.000200"}`}
	server := httptest.NewTLSServer(s.slack)
	s.T().Cleanup(server.Close)
	s.slack.server = server
}

// The tool is Slack's chat.postMessage: a POST of JSON with the connection's bot token, and
// thread_ts only when the model gives one. Each post asks for no link preview, as a reply does.
// The model reads Slack's answer.
func (s *SlackBotPostSuite) TestThePostToolSendsChatPostMessageWithTheBotToken() {
	result, err := s.call(`{"channel":"C0000CHAN","text":"Weekly report","thread_ts":"1759740000.000100"}`)
	s.Require().NoError(err)
	s.Equal(`{"ok":true,"channel":"C0000CHAN","ts":"1759740000.000200"}`, llm.TextOf(result.Parts))

	_, err = s.call(`{"channel":"C0000CHAN","text":"Weekly report"}`)
	s.Require().NoError(err)

	s.Require().Len(s.slack.received, 2)
	for _, sent := range s.slack.received {
		s.Equal(http.MethodPost, sent.Method)
		s.Equal("/api/chat.postMessage", sent.URL.RequestURI())
		s.Equal("Bearer "+botToken, sent.Header.Get("Authorization"))
		s.Equal("application/json", sent.Header.Get("Content-Type"))
	}
	s.JSONEq(`{"channel":"C0000CHAN","text":"Weekly report","thread_ts":"1759740000.000100","unfurl_links":false,"unfurl_media":false}`, s.slack.bodies[0])
	s.JSONEq(`{"channel":"C0000CHAN","text":"Weekly report","unfurl_links":false,"unfurl_media":false}`, s.slack.bodies[1])
}

// Every post asks Slack for no link preview (above), so Slack's servers fetch no link the model
// wrote. The model cannot ask for one: the tool has no such parameter, so nothing is sent.
func (s *SlackBotPostSuite) TestTheModelCannotAskForALinkPreview() {
	_, err := s.call(`{"channel":"C0000CHAN","text":"see https://example.com","unfurl_links":true}`)

	s.ErrorContains(err, "an argument is not one of the tool's parameters, so nothing was sent")
	s.Empty(s.slack.bodies)
}

// The test's Slack answers "ok": false, as for a channel the bot is not in. The model reads a tool
// error with Slack's reason, not a message that was posted.
func (s *SlackBotPostSuite) TestAPostSlackRefusesIsAToolErrorWithSlacksReason() {
	s.slack.answer = `{"ok":false,"error":"not_in_channel"}`

	_, err := s.call(`{"channel":"C0000OTHER","text":"Weekly report"}`)

	var refused *core.ToolError
	s.Require().ErrorAs(err, &refused)
	s.Equal(`The API answered 200 OK: {"ok":false,"error":"not_in_channel"}`, refused.Message)
}

// The test's Slack refuses a token that no longer works with "ok": false and one of three error
// names. The scheme reads that as the grant ending, and the connection is told, as when a reply is
// refused. Any other refusal leaves the connection as it is, including Slack's own failures
// (internal_error, fatal_error), which the scheme cannot tell from a working token, and a missing
// scope (insufficient_scope), which says nothing about the token's other uses.
func (s *SlackBotPostSuite) TestAPostSlackRefusesForItsTokenEndsTheGrant() {
	for _, code := range []string{"invalid_auth", "token_revoked", "account_inactive"} {
		s.resolver.invalidated = nil
		s.slack.answer = `{"ok":false,"error":"` + code + `"}`

		_, err := s.call(`{"channel":"C0000CHAN","text":"Weekly report"}`)

		var refused *core.ToolError
		s.Require().ErrorAs(err, &refused, code)
		s.Contains(refused.Message, code)
		s.Equal([]core.Outcome{{Kind: core.OutcomeInvalidGrant}}, s.resolver.invalidated, code)
	}
	for _, answer := range []string{`{"ok":false,"error":"not_in_channel"}`, `{"ok":false,"error":"internal_error"}`, `{"ok":false,"error":"fatal_error"}`,
		`{"ok":false,"error":"insufficient_scope"}`, `{"ok":true,"ts":"1759740000.000200"}`} {
		s.resolver.invalidated = nil
		s.slack.answer = answer

		_, _ = s.call(`{"channel":"C0000CHAN","text":"Weekly report"}`)

		s.Empty(s.resolver.invalidated, answer)
	}
}

// A tool with no accepted values does not ask for its answer to be read, so a 2xx that looks like a
// refused token is the tool's result and the connection is not told.
func (s *SlackBotPostSuite) TestAToolWithoutAcceptedValuesLeavesA2xxUnread() {
	s.manifest.ToolSources[0].HTTPTools[0].Accepted = nil
	s.slack.answer = `{"ok":false,"error":"invalid_auth"}`

	result, err := s.call(`{"channel":"C0000CHAN","text":"Weekly report"}`)

	s.Require().NoError(err)
	s.Equal(`{"ok":false,"error":"invalid_auth"}`, llm.TextOf(result.Parts))
	s.Empty(s.resolver.invalidated)
}

// The source opens a tool only when a grant names it, so a slack_bot binding with no grants gets
// none, as before revision 8.
func (s *SlackBotPostSuite) TestABindingThatNamesNoToolGetsNone() {
	source, binding := httpsource.New(), s.binding()

	none, err := source.Open(s.T().Context(), binding, nil)
	s.Require().NoError(err)
	granted, err := source.Open(s.T().Context(), binding, s.grant(binding))
	s.Require().NoError(err)

	s.Empty(none.Tools())
	s.Require().Len(granted.Tools(), 1)
	s.Equal("slack"+httpsource.Separator+postTool, granted.Tools()[0].Name)
}

// Revision 8 only adds the tool and a longer description to revision 7. A connection on revision 7
// reads as outdated, since its sessions read revision 7, which has no tool.
func (s *SlackBotPostSuite) TestRevision8OnlyAddsThePostToolToRevision7() {
	raw, err := os.ReadFile(filepath.Join("..", "..", "store", "testdata", "slack_bot-revision-7.json"))
	s.Require().NoError(err)
	var seven core.Manifest
	s.Require().NoError(json.Unmarshal(raw, &seven))
	s.Require().Equal(7, seven.Revision)

	s.Equal(8, s.manifest.Revision)
	s.False(s.manifest.Sensitive)
	s.Equal([]string{"chat:write", "channels:history", "im:history"}, s.manifest.Scopes.List)
	s.False(seven.ReadsAsConnection(s.manifest))
	without := s.manifest
	without.Revision, without.ToolSources, without.Description = 7, nil, seven.Description
	s.Equal(seven, without)
}

// An older router decodes revision 8 and ignores accepted and flags, so it computes the digest
// below for the post tool (computed on main, 91d234f6e, from this tool's other fields). The new
// router's digest differs, and so does the one with only one of the two removed, so no older
// router offers the tool for a grant made here and none runs it without the no-preview flags.
func (s *SlackBotPostSuite) TestAnOlderRouterComputesAnotherDigestForThePostTool() {
	const olderRouterDigest = "105856c2e485a318a2b01517854d364de2867cd128840b7e20d2debe7d0c16fd"
	tool := s.manifest.ToolSources[0].HTTPTools[0]
	s.Require().NotEmpty(tool.Accepted)
	s.Require().NotEmpty(tool.Flags)
	noAccepted, noFlags, neither := tool, tool, tool
	noAccepted.Accepted, noFlags.Flags, neither.Accepted, neither.Flags = nil, nil, nil, nil
	now, err := httpsource.ToolSchemaDigest(tool)
	s.Require().NoError(err)

	for name, older := range map[string]core.HTTPTool{"neither field": neither, "no accepted": noAccepted, "no flags": noFlags} {
		digest, err := httpsource.ToolSchemaDigest(older)

		s.Require().NoError(err, name)
		s.NotEqual(now, digest, name)
		if name == "neither field" {
			s.Equal(olderRouterDigest, digest)
		}
	}
	binding := s.binding()
	set, err := httpsource.New().Open(s.T().Context(), binding, []core.ToolGrant{{Name: postTool, SchemaDigest: olderRouterDigest}})
	s.Require().NoError(err)
	s.Empty(set.Tools())
}

// call runs the post tool with these arguments. The tool is granted at its current schema digest.
func (s *SlackBotPostSuite) call(arguments string) (core.Result, error) {
	source, binding := httpsource.New(), s.binding()
	set, err := source.Open(s.T().Context(), binding, s.grant(binding))
	s.Require().NoError(err)
	s.T().Cleanup(set.Close)
	return set.Call(s.T().Context(), llm.ToolCall{Name: "slack" + httpsource.Separator + postTool, Arguments: arguments})
}

// grant returns the grant for the post tool, at the schema digest that the source lists for it.
func (s *SlackBotPostSuite) grant(binding core.ResolvedBinding) []core.ToolGrant {
	specs, err := httpsource.New().Discover(s.T().Context(), binding)
	s.Require().NoError(err)
	s.Require().Len(specs, 1)
	s.Require().Equal(postTool, specs[0].Name)
	return []core.ToolGrant{{Name: specs[0].Name, SchemaDigest: specs[0].SchemaDigest}}
}

// binding returns slack_bot as a binding named slack, on a connection that holds botToken. Its Web
// API address is the test's Slack.
func (s *SlackBotPostSuite) binding() core.ResolvedBinding {
	resolved, err := s.manifest.Resolve(oauth2code.Name, nil, map[string]string{"team_id": "T0000TEAM", "bot_user_id": "U0000BOT"})
	s.Require().NoError(err)
	resolved.Endpoints["api_base"] = s.slack.server.URL + "/api"
	scheme, err := oauth2code.New(oauth2code.Config{HTTP: http.DefaultClient})
	s.Require().NoError(err)
	server := s.slack.server.Client()
	transports, err := core.NewTransports(core.TransportsConfig{Resolver: s.resolver, Timeout: 5 * time.Second,
		NewClient: func(timeout time.Duration, wrap func(http.RoundTripper) http.RoundTripper) *http.Client {
			return &http.Client{Transport: wrap(server.Transport), Timeout: timeout}
		}})
	s.Require().NoError(err)
	return core.ResolvedBinding{
		Binding:  core.Binding{Name: "slack", ConnectorID: "slack_bot"},
		Manifest: resolved,
		HTTP:     transports.Client(core.ConnectionRef{CustomerID: "app", ConnectionID: "bot-1"}, scheme),
	}
}

// recordingSlack records each request and answers each with answer.
type recordingSlack struct {
	server   *httptest.Server
	mu       sync.Mutex
	answer   string
	received []*http.Request
	bodies   []string
}

func (r *recordingSlack) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	body, _ := io.ReadAll(request.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.received = append(r.received, request.Clone(request.Context()))
	r.bodies = append(r.bodies, string(body))
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, r.answer)
}

// botResolver hands out botToken as an oauth2_code access token for every connection, and keeps
// the outcome of each Invalidate.
type botResolver struct {
	mu          sync.Mutex
	invalidated []core.Outcome
}

func (*botResolver) Resolve(_ context.Context, _ core.ConnectionRef, _ core.CredentialRequest) (core.AccessCredential, error) {
	secret, err := json.Marshal(map[string]string{"access_token": botToken})
	if err != nil {
		return core.AccessCredential{}, err
	}
	credential := core.NewAccessCredential(oauth2code.Name, time.Time{}, secret)
	credential.Revision = 1
	return credential, nil
}

func (r *botResolver) Invalidate(_ context.Context, _ core.ConnectionRef, rejected core.AccessCredential, why core.Outcome) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rejected.Revision != 1 {
		return errors.New("invalidated a credential this test did not hand out")
	}
	r.invalidated = append(r.invalidated, why)
	return nil
}

// Revoke does nothing: a tool call never receives a revoke signal.
func (*botResolver) Revoke(context.Context, core.ConnectionRef, core.SignalKind, time.Time) error {
	return nil
}

func (*botResolver) RevokeOfClient(context.Context, core.ConnectionRef, core.SignalKind, core.ClientRegistrationMethod, string) error {
	return nil
}
