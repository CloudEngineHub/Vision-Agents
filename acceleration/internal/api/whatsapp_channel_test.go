//go:build integration

package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/hmacheader"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	getstream "github.com/GetStream/getstream-go/v5"
)

// WhatsAppChannelSuite is WhatsApp through the customer's own Meta app end to end, on the
// built-in whatsapp manifest (AI-879, T51). The app's backend puts its Meta app through the
// oauth-client PUT (the app id and its App Secret, no OAuth client), connects its business
// number by its phone_number_id with a bearer access token through the connections API, and
// binds an agent to it. The test's Meta checks the events URL with its GET handshake, delivers
// messages signed with X-Hub-Signature-256 to POST /v1/connectors/events/whatsapp/{app id},
// and takes the replies on a local TLS server the bridge's replies dial. Meta's pages, opened
// October 8, 2026: https://developers.facebook.com/docs/graph-api/webhooks/getting-started
// (hooks), https://developers.facebook.com/docs/whatsapp/cloud-api/webhooks/payload-examples
// (payload) and https://developers.facebook.com/docs/whatsapp/cloud-api/guides/send-messages
// (send); opened November 4, 2026:
// https://developers.facebook.com/docs/whatsapp/cloud-api/webhooks/reference/messages/image
// (image).
type WhatsAppChannelSuite struct {
	RouterSuite

	meta *fakeMeta
	// app: the Meta app's id, which is also its Verify Token.
	app string
	// events: the last segment of the app's events URL.
	events string
	// secret: its App Secret.
	secret string
	// token: the business number's access token.
	token string
	// unit: the number's phone_number_id.
	unit string
	// connection, config: the connection and the agent that answers on it.
	connection Connection
	config     store.AgentConfig
	// logged is what the router logged, at debug and up.
	logged *lockedLog
	// definitionReads counts the reads of a connector's definitions while a test has it count.
	definitionReads *definitionReads
}

func TestWhatsAppChannelSuite(t *testing.T) {
	runSuite(t, new(WhatsAppChannelSuite))
}

// SetupSuite registers hmac_header and the real bearer scheme, whose Wrap puts the access
// token on a reply, and the real channel bridge.
func (s *WhatsAppChannelSuite) SetupSuite() {
	s.database = "whatsapp_channel"
	verifier := hmacheader.New()
	s.connectors = core.Registry{
		Schemes:   map[string]core.Scheme{bearer.Name: bearer.New()},
		Verifiers: map[string]core.Verifier{verifier.Name(): verifier},
	}
	s.channelProvider = func() string { return s.meta.server.Listener.Addr().String() }
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.definitionReads = &definitionReads{}
	s.queryHooks = append(s.queryHooks, s.definitionReads)
	// A delivery no agent answers goes to the test's destinations of unhandled events.
	s.forwardHTTP = destinationClient()
	// The model's fetch of a photo reads it where the test's Stream Chat says it stored it.
	s.imageHTTP = &http.Client{Transport: roundTripper(s.cdn)}
	s.RouterSuite.SetupSuite()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
}

func (s *WhatsAppChannelSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.meta = newFakeMeta(s.T())
	s.app, s.unit = s.digits(), s.digits()
	s.secret, s.token = "synthetic-app-secret-"+s.utils.uuid(), metaTokenPrefix+s.utils.uuid()
	s.meta.authorization = "Bearer " + s.token
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("whatsapp"),
		ConnectorOAuthClientRequest{ProviderAppID: s.app, SigningSecret: s.secret}, nil))
	s.events = s.eventsIDOf("whatsapp")
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned("whatsapp", "phone_number_id", s.unit), &s.connection))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+s.connection.ID+"/credentials",
		map[string]any{"expected_revision": s.connection.Revision, "values": map[string]string{bearer.SuppliedToken: s.token}}, &s.connection))
	s.config = store.AgentConfig{
		CustomerID: s.customerID(), Name: "whatsapp-" + s.utils.uuid(), Mode: store.AgentModeText, Models: store.AgentModels{LLM: "noted/noted-model"},
		Connectors: []store.ConnectorBinding{{
			Name: "whatsapp", ConnectorID: "whatsapp",
			Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: s.connection.ID},
		}},
	}
	s.Require().NoError(s.store.AgentConfigs.Insert(context.Background(), &s.config))
}

// The bearer connection's account is its phone_number_id, the identity whatsapp.yaml names,
// which is how the bridge finds the connection of the number an event names.
func (s *WhatsAppChannelSuite) TestTheConnectionsAccountIsItsPhoneNumberID() {
	s.Equal(store.ConnectionConnected, string(s.connection.Status))
	s.Equal(s.unit, s.connection.AccountID)
}

// The connection SetupTest makes, with phone_number_id alone and its token saved again, is on
// the latest revision, 12, and has no waba_id: no value for it, not an empty one.
func (s *WhatsAppChannelSuite) TestAConnectionWithoutAWABAIDIsMadeOnTheLatestRevision() {
	s.Equal(12, s.connection.DefinitionRevision)
	s.Equal(map[string]string{"phone_number_id": s.unit}, s.connection.Inputs)
	s.Equal(store.ConnectionConnected, string(s.connection.Status))
}

// A connection made with the WhatsApp Business Account's id keeps it when its token is saved,
// and its account is still the number, so the bridge finds it by the number an event names.
func (s *WhatsAppChannelSuite) TestAConnectionWithAWABAIDKeepsIt() {
	unit, waba := s.digits(), s.digits()
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned("whatsapp", "phone_number_id", unit, "waba_id", waba), &created))
	s.Equal(12, created.DefinitionRevision)
	s.Equal(map[string]string{"phone_number_id": unit, "waba_id": waba}, created.Inputs)

	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		map[string]any{"expected_revision": created.Revision, "values": map[string]string{bearer.SuppliedToken: s.token}}, &saved))

	s.Equal(12, saved.DefinitionRevision)
	s.Equal(map[string]string{"phone_number_id": unit, "waba_id": waba}, saved.Inputs)
	s.Equal(store.ConnectionConnected, string(saved.Status))
	s.Equal(unit, saved.AccountID)
}

// A waba_id that is sent is checked against the manifest's pattern, an empty one included.
func (s *WhatsAppChannelSuite) TestAWABAIDThatIsNotDigitsIsRefused() {
	for _, value := range []string{"", "waba-1", "../1"} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connections",
			appOwned("whatsapp", "phone_number_id", s.digits(), "waba_id", value))

		s.Equal(http.StatusBadRequest, status, value)
		s.Contains(failure, `inputs.waba_id must match the pattern "[0-9]{1,32}"`, value)
	}
}

// The catalog shows which inputs a connection may leave out, so a form can mark waba_id as
// optional and phone_number_id as required.
func (s *WhatsAppChannelSuite) TestTheCatalogShowsWABAIDAsOptional() {
	var connector Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/whatsapp", nil, &connector))

	type shown struct {
		name, pattern string
		optional      bool
	}
	var inputs []shown
	for _, input := range connector.Inputs {
		inputs = append(inputs, shown{input.Name, input.Pattern, input.Optional})
	}
	s.Equal([]shown{{"phone_number_id", "[0-9]{1,32}", false}, {"waba_id", "[0-9]{1,32}", true}}, inputs)
}

// The control: a connection pinned to revision 3, as every WhatsApp connection made before
// revision 5 is, still answers from its number. Its token saved again moves it to the latest
// revision, 7, with its inputs as they were, as a saved token moves a bearer connection to any
// latest revision that takes its inputs.
func (s *WhatsAppChannelSuite) TestARevision3ConnectionAnswersAndMovesToTheLatestRevisionAsItWas() {
	s.pinTo(3)
	person := "16505551234"
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Is it open on Sunday?")))
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(1)[0].withoutAuthorization())

	var pinned Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+s.connection.ID, nil, &pinned))
	s.Require().Equal(3, pinned.DefinitionRevision)
	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+s.connection.ID+"/credentials",
		map[string]any{"expected_revision": pinned.Revision, "values": map[string]string{bearer.SuppliedToken: s.token}}, &saved))

	s.Equal(12, saved.DefinitionRevision)
	s.Equal(map[string]string{"phone_number_id": s.unit}, saved.Inputs)
	s.Equal(store.ConnectionConnected, string(saved.Status))
}

// Meta's Verify Token check (hooks): hub.mode subscribe, the app id as the token, and an int
// to echo, answered as text/plain with nosniff.
func (s *WhatsAppChannelSuite) TestMetasHandshakeIsAnsweredWithItsChallenge() {
	response, body := s.handshake(s.events, url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}})

	s.Equal(http.StatusOK, response.StatusCode)
	s.Equal("1158201444", body)
	s.Equal("text/plain; charset=utf-8", response.Header.Get("Content-Type"))
	s.Equal("nosniff", response.Header.Get("X-Content-Type-Options"))
}

// This checks what a dashboard shows a person to paste at Meta: the events_url of the app's OAuth
// client as the Callback URL, and the app id as the Verify token. The router answers with the
// challenge. ROUTER_PUBLIC_URL is the test's server.
func (s *WhatsAppChannelSuite) TestTheEventsURLAndVerifyTokenAreWhatMetasHandshakeIsAnsweredOn() {
	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	s.router.publicURL = s.server.URL
	var whatsapp Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/whatsapp", nil, &whatsapp))
	s.Require().NotNil(whatsapp.ProviderApp)
	s.Require().True(whatsapp.ProviderApp.VerifyToken)
	var stored StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("whatsapp"), nil, &stored))
	s.Require().Equal(whatsapp.ProviderApp.EventsURLPrefix+s.events, stored.EventsURL)

	query := url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}}
	response, err := http.Get(stored.EventsURL + "?" + query.Encode())

	s.Require().NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, response.StatusCode)
	s.Equal("1158201444", string(body))
}

// A handshake with another token, another mode or a challenge that is not digits gets the same
// answer as a handshake to an unknown app id, and nothing of it is echoed.
func (s *WhatsAppChannelSuite) TestAHandshakeTheURLDoesNotAgreeWithIsAnsweredAsAnAppNobodyPut() {
	unknown := s.digits()
	for name, query := range map[string]url.Values{
		"another token":       {"hub.mode": {"subscribe"}, "hub.verify_token": {s.app + "0"}, "hub.challenge": {"1158201444"}},
		"no token":            {"hub.mode": {"subscribe"}, "hub.challenge": {"1158201444"}},
		"unsubscribe":         {"hub.mode": {"unsubscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}},
		"a challenge of html": {"hub.mode": {"subscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"<b>1158201444</b>"}},
	} {
		response, body := s.handshake(s.events, query)
		nobodys, nobodysBody := s.handshake(unknown, query)

		s.Equal(http.StatusMethodNotAllowed, response.StatusCode, name)
		s.Equal("application/json", response.Header.Get("Content-Type"), name)
		s.Empty(response.Header.Get("Allow"), name)
		s.Equal(methodNotAllowedBody, withoutDuration([]byte(body)), name)
		s.Equal(slices.Sorted(maps.Keys(nobodys.Header)), slices.Sorted(maps.Keys(response.Header)), name)
		s.Equal(nobodys.StatusCode, response.StatusCode, name)
		s.Equal(withoutDuration([]byte(nobodysBody)), withoutDuration([]byte(body)), name)
	}
}

// The handshake never uses the signing secret, so it does not open it: an app whose stored
// secret does not open still gets the challenge back.
func (s *WhatsAppChannelSuite) TestAHandshakeIsAnsweredForAnAppWhoseSigningSecretDoesNotOpen() {
	s.sealSigningSecretUnopenably()

	response, body := s.handshake(s.events, url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}})

	s.Equal(http.StatusOK, response.StatusCode)
	s.Equal("1158201444", body)
}

// Such an app answers a handshake that does not agree as an unknown app id does, not with a 500.
func (s *WhatsAppChannelSuite) TestAHandshakeTheURLDoesNotAgreeWithIsAnsweredAsAnAppNobodyPutWhenTheSigningSecretDoesNotOpen() {
	s.sealSigningSecretUnopenably()
	unknown := s.digits()
	for _, query := range []url.Values{
		{"hub.mode": {"subscribe"}, "hub.verify_token": {s.app + "0"}, "hub.challenge": {"1158201444"}},
		{"hub.mode": {"subscribe"}, "hub.challenge": {"1158201444"}},
		{"hub.mode": {"unsubscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}},
	} {
		response, body := s.handshake(s.events, query)
		nobodys, nobodysBody := s.handshake(unknown, query)

		s.Equal(http.StatusMethodNotAllowed, response.StatusCode, query.Encode())
		s.Equal(nobodys.StatusCode, response.StatusCode, query.Encode())
		s.Equal(slices.Sorted(maps.Keys(nobodys.Header)), slices.Sorted(maps.Keys(response.Header)), query.Encode())
		s.Equal(withoutDuration([]byte(nobodysBody)), withoutDuration([]byte(body)), query.Encode())
	}
}

// An app that holds no signing secret is not one the route serves: its handshake is answered as
// an unknown app id's is, even with the right query.
func (s *WhatsAppChannelSuite) TestAHandshakeOfAnAppWithoutASigningSecretIsAnsweredAsAnAppNobodyPut() {
	_, err := s.store.GlobalDB().NewRaw(`UPDATE connector_oauth_clients SET signing_secret_sealed = ?, signing_kek_version = 0, client_id = 'synthetic-client', secret_sealed = ?, kek_version = 1 WHERE customer_id = ? AND connector_id = 'whatsapp'`,
		[]byte{}, []byte("sealed"), s.customerID()).Exec(context.Background())
	s.Require().NoError(err)
	query := url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}}

	response, body := s.handshake(s.events, query)
	nobodys, nobodysBody := s.handshake(s.digits(), url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {s.app}, "hub.challenge": {"1158201444"}})

	s.Equal(http.StatusMethodNotAllowed, response.StatusCode)
	s.Equal(nobodys.StatusCode, response.StatusCode)
	s.Equal(withoutDuration([]byte(nobodysBody)), withoutDuration([]byte(body)))
}

// Control: a GET on another connector's provider app route, or on an app nobody put, answers
// byte for byte what base ad3fffd0 answered every GET there, captured by a probe of
// TelnyxChannelSuite and OAuthClientsOffSuite on it: 405 method_not_allowed, application/json,
// no Allow header.
func (s *WhatsAppChannelSuite) TestAHandshakeWhereNoneIsDeclaredAnswersAsOnBase() {
	telnyx := "profile-" + s.utils.uuid()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("telnyx"),
		ConnectorOAuthClientRequest{ProviderAppID: telnyx, SigningSecret: telnyxSigningSecret}, nil))
	for _, route := range []string{"telnyx/" + telnyx, "whatsapp/" + s.digits(), "slack_bot/A1"} {
		token := strings.SplitN(route, "/", 2)[1]
		response, body := s.handshakeOn(route, url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {token}, "hub.challenge": {"987"}})

		s.Equal(http.StatusMethodNotAllowed, response.StatusCode, route)
		s.Equal("application/json", response.Header.Get("Content-Type"), route)
		s.Empty(response.Header.Get("Allow"), route)
		s.Equal(methodNotAllowedBody, withoutDuration([]byte(body)), route)
	}
}

// Chat sends a bridge channel's messages to the Router as staff messages unless they carry
// skip_bridge. The agent's reply carries skip_bridge, so the person gets the reply once.
func (s *WhatsAppChannelSuite) TestAnAgentReplyInABridgeChannelCarriesSkipBridge() {
	person := s.digits()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Does it come in another color?")))
	channel := s.threadChannel(person)
	thread, err := s.store.ChannelThreads.Get(context.Background(), channel)
	s.Require().NoError(err)
	s.Require().Equal(store.BridgeChannelType, thread.ChannelType())
	s.took(1)

	var replies []map[string]any
	s.Require().Eventually(func() bool {
		replies = nil
		for _, message := range s.chat.Stored(channel) {
			if custom, _ := message["custom"].(map[string]any); custom[conversation.SourceField] == conversation.SourceAgent {
				replies = append(replies, custom)
			}
		}
		return len(replies) > 0
	}, settleFor, 10*time.Millisecond)
	for _, custom := range replies {
		s.Equal(true, custom[channelbridge.SkipBridgeField])
	}
}

// The production path end to end: the person's WhatsApp message lands in their thread
// channel; the inbound worker hands it to the agent; the Router's session answers there; the
// bridge sends the reply from the business number with its access token (send).
func (s *WhatsAppChannelSuite) TestAWhatsAppMessageIsAnsweredFromTheBusinessNumber() {
	person := "16505551234"
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Does it come in another color?")))
	channel := s.threadChannel(person)
	stored := s.written(channel, 1)
	s.Equal("Does it come in another color?", stored[0]["text"])
	s.Equal(map[string]any{channelbridge.BridgedField: true, channelbridge.SkipBridgeField: true}, stored[0]["custom"],
		"without source, so the conversation takes it as the person's; bridged, so the hook leaves it to the worker; skip_bridge, so Chat sends it not back")
	s.writtenByTheInboundWorker(channel)

	sent := s.took(1)[0]
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Noted."}, sent.withoutAuthorization())
	s.True(sent.authorization == "Bearer "+s.token, "sent with the number's access token")
}

// A person's messages to one business number are one thread channel and one episode card,
// source whatsapp, in the omni-channel the contact map gives their number in E.164 (T41).
func (s *WhatsAppChannelSuite) TestAPersonsMessagesAreOneThreadChannelAndOneWhatsAppCard() {
	// record writes the card as on does (AI-2856).
	s.config.EpisodeCards.Record = true
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	person := "16505551234"
	s.deliver(s.received(s.unit, person, "first"))
	s.deliver(s.received(s.unit, person, "second"))

	thread := s.threadChannel(person)
	s.written(thread, 2)
	omni := s.omniChannel("+" + person)
	card := s.written(omni, 1)[0]
	s.Never(func() bool { return len(s.chat.Stored(omni)) > 1 }, dropped, 20*time.Millisecond)
	custom, _ := card["custom"].(map[string]any)
	s.Equal("whatsapp", custom["source"])
	s.Equal(store.BridgeChannelType+":"+thread, custom["thread_channel"])
}

// STOP is answered by the bridge with the one confirmation, recorded as the number's WhatsApp
// opt-out in E.164, the shape the opt-out API names, and reaches no agent; the person's later
// messages reach no agent until START.
func (s *WhatsAppChannelSuite) TestStopKeepsTheAgentAwayUntilStart() {
	person := "16505551234"
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Stop")))
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(1)[0].withoutAuthorization())
	channel := s.threadChannel(person)
	s.Equal(1, s.liveOptOuts("+"+person))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Hi, are you there?")))

	s.settled()
	// Staff read the channel, so the keyword and what follows it are written; no agent answers.
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
	s.Equal([]string{"Stop", "Hi, are you there?"}, texts(s.personal(channel)))
	s.Zero(s.episodes(), "a keyword opens no card")

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "START")))
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStarted}, s.took(2)[1].withoutAuthorization())
	s.Zero(s.liveOptOuts("+" + person))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Hi again")))
	s.Equal("Hi again", s.written(channel, 4)[3]["text"], "the agent answers only the text after START")
}

// A reply the agent was writing when the person sent STOP is not sent: nothing follows the
// confirmation (channelbridge.Bridge.reply).
func (s *WhatsAppChannelSuite) TestAReplyFinishedAfterStopIsNotSent() {
	s.config.Models.LLM = "holding/holding-model"
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	s.holding.holds()
	s.T().Cleanup(s.holding.answers)
	asked := len(s.holding.replies())
	person := "16505551234"
	s.deliver(s.received(s.unit, person, "Hi"))
	channel := s.threadChannel(person)
	s.Require().Eventually(func() bool { return len(s.holding.replies()) > asked }, settleFor, 10*time.Millisecond,
		"the agent never started its reply")
	s.deliver(s.received(s.unit, person, "STOP"))
	s.took(1)

	s.holding.answers()

	s.answeredAfter(channel, 0)
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
	s.Equal(telnyxStopped, s.meta.sent()[0].text)
}

// An opt-out made through the opt-out API, by the number in E.164, keeps the person's
// WhatsApp messages from the agent too.
func (s *WhatsAppChannelSuite) TestAnOptOutOfTheNumberInE164KeepsTheAgentAway() {
	person := "16505550177"
	s.Require().NoError(s.store.OptOuts.Insert(context.Background(), &store.OptOut{
		CustomerID: s.customerID(), Recipient: "+" + person, Channel: "whatsapp", Source: "api",
	}))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Hi")))

	channel := s.threadChannel(person)
	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > 0 }, dropped, 20*time.Millisecond)
	s.Equal([]string{"Hi"}, texts(s.personal(channel)), "written for staff, answered by no agent")
}

// A delivery signed with another app's secret is refused before the bridge runs.
func (s *WhatsAppChannelSuite) TestAnEventSignedWithAnotherAppsSecretIsRefusedBeforeTheBridge() {
	status := s.deliverSigned(s.received(s.unit, "16505551234", "Hi"), "another-app-secret")

	s.Equal(http.StatusUnauthorized, status)
	s.nothingLinked()
}

// A photo with a caption (revision 3, AI-2740) reaches the model with its caption: the bridge
// looks its id up at Graph and downloads the file from lookaside.fbsbx.com, both with the
// business number's token (media), uploads it to the thread channel as the person, and the
// thread message's image is that upload, which the agent is handed. On revision 2 the thread
// channel held the caption alone and the model got no image.
func (s *WhatsAppChannelSuite) TestAPhotoWithACaptionReachesTheModelWithItsCaption() {
	s.answersWith("vision/vision-model")
	person, asked, uploaded := s.digits(), len(s.vision.replies()), len(s.chat.Uploads())
	photo := s.photo(person, "Is this tooth chipped?")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	channel := s.threadChannel(person)
	stored := s.written(channel, 1)
	s.Equal("Is this tooth chipped?", stored[0]["text"])
	s.writtenByTheInboundWorker(channel)
	uploads := s.chat.Uploads()[uploaded:]
	s.Require().Len(uploads, 1)
	s.Equal(chattest.Upload{Type: store.BridgeChannelType, Channel: channel, Endpoint: "image", Name: "photo-1.jpeg", User: `{"id":"` + s.personOf(channel) + `"}`,
		Data: s.photoBytes(photo)}, uploads[0])
	s.Equal([]string{"https://cdn.fake/image/photo-1.jpeg"}, photoURLs(stored[0]))
	sent := s.took(1)[0]
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Two roses."}, sent.withoutAuthorization())
	turn := s.turnWithImages(s.vision.replies()[asked:])
	s.Contains(turn.Content+llm.TextOf(turn.Parts), "Is this tooth chipped?")
	s.Equal([]llm.ImagePart{{Data: s.photoBytes(photo), MIME: "image/jpeg"}}, imagesIn(turn))
	id := photo["image"].(map[string]any)["id"].(string)
	s.Equal([]metaGet{
		{host: "graph.facebook.com", path: "/v25.0/" + id, authorized: true},
		{host: "lookaside.fbsbx.com", path: "/whatsapp_business/attachments/", authorized: true},
	}, s.meta.got())
}

// A photo without a caption is read by its file alone (revision 3), and answered from it: on
// revision 2 it reached no agent.
func (s *WhatsAppChannelSuite) TestAPhotoWithoutACaptionReachesTheModel() {
	s.answersWith("vision/vision-model")
	person, asked := s.digits(), len(s.vision.replies())
	photo := s.photo(person, "")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	stored := s.written(s.threadChannel(person), 1)[0]
	s.Empty(stored["text"])
	s.Equal([]string{"https://cdn.fake/image/photo-1.jpeg"}, photoURLs(stored))
	s.Equal("Two roses.", s.took(1)[0].text)
	turn := s.turnWithImages(s.vision.replies()[asked:])
	s.Empty(strings.TrimSpace(turn.Content+llm.TextOf(turn.Parts)), "nothing was written with it")
	s.Equal([]llm.ImagePart{{Data: s.photoBytes(photo), MIME: "image/jpeg"}}, imagesIn(turn))
}

// A photo the bridge cannot download is left out (D0): its caption is answered as on revision
// 2, the thread channel holds no attachment and nothing is uploaded. The token goes to Graph
// and lookaside.fbsbx.com alone: a file Graph names on any other host, or not over https, is
// never requested. A lookup answer over 64 KiB, a file over 5 MB, the most the model takes,
// or one that is no image, is not passed on, and a file the webhook says is no image is not
// looked up at all. Neither is a file whose GET answers anything but 200, or does not finish
// within the download's bound. A 401 of either GET is the file's, not the token's: the
// connection stays connected (core.Unjudged), so the caption is answered.
func (s *WhatsAppChannelSuite) TestAPhotoThatCannotBeDownloadedIsAnsweredByItsCaptionAlone() {
	s.answersWith("vision/vision-model")
	elsewhere := func(file string) func(id string) metaMedia {
		return func(id string) metaMedia {
			return metaMedia{data: jpegOf(s.T()), file: strings.ReplaceAll(file, "{id}", id)}
		}
	}
	for name, media := range map[string]func(id string) metaMedia{
		"a lookup Graph answers 404":         func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), lookup: http.StatusNotFound} },
		"a lookup with no url":               func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), file: "-"} },
		"a file on another host":             elsewhere("https://files.example.com/whatsapp_business/attachments/?mid={id}"),
		"a file on a host under lookaside":   elsewhere("https://x.lookaside.fbsbx.com/whatsapp_business/attachments/?mid={id}"),
		"a file over http":                   elsewhere("http://lookaside.fbsbx.com/whatsapp_business/attachments/?mid={id}"),
		"a file with userinfo":               elsewhere("https://files.example.com@lookaside.fbsbx.com/whatsapp_business/attachments/?mid={id}"),
		"a file on another port":             elsewhere("https://lookaside.fbsbx.com:8443/whatsapp_business/attachments/?mid={id}"),
		"a file lookaside answers 404":       func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), status: http.StatusNotFound} },
		"a file lookaside answers 206":       func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), status: http.StatusPartialContent} },
		"a file lookaside answers 401":       func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), status: http.StatusUnauthorized} },
		"a lookup Graph answers 401":         func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), lookup: http.StatusUnauthorized} },
		"a file lookaside never finishes":    func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), stall: true} },
		"a file over 5 MB":                   func(string) metaMedia { return metaMedia{data: append(jpegOf(s.T()), make([]byte, 5<<20)...)} },
		"a file that is no image":            func(string) metaMedia { return metaMedia{data: []byte("<html><body>not a photo</body></html>")} },
		"a lookup answer over 64 KiB":        func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), pad: 64 << 10} },
		"a file the webhook says is a video": func(string) metaMedia { return metaMedia{data: jpegOf(s.T()), mime: "video/mp4"} },
	} {
		s.Run(name, func() {
			person, asked, uploaded, sent, got := s.digits(), len(s.vision.replies()), len(s.chat.Uploads()), len(s.meta.sent()), len(s.meta.got())
			photo := s.photo(person, "Is this tooth chipped?")
			id := photo["image"].(map[string]any)["id"].(string)
			served := media(id)
			s.meta.serve(id, served)
			if served.mime != "" {
				photo["image"].(map[string]any)["mime_type"] = served.mime
			}

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

			stored := s.written(s.threadChannel(person), 1)[0]
			s.Equal("Is this tooth chipped?", stored["text"])
			s.Empty(stored["attachments"])
			s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Two roses."}, s.took(sent + 1)[sent].withoutAuthorization())
			said := s.lastTurn(s.vision.replies()[asked:])
			s.Equal("Is this tooth chipped?", said.Content)
			s.Empty(imagesIn(said))
			s.Empty(s.chat.Uploads()[uploaded:])
			connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), s.connection.ID)
			s.Require().NoError(err)
			s.Equal(store.ConnectionConnected, string(connection.Status), "the connection is left as it was")
			gets := s.meta.got()[got:]
			for _, get := range gets {
				s.Contains([]string{"graph.facebook.com", "lookaside.fbsbx.com"}, get.host, "the token went to %s", get.host)
				s.True(get.authorized)
			}
			if served.mime != "" {
				s.Empty(gets, "no file but a photo is looked up")
				return
			}
			s.NotEmpty(gets)
			s.Contains(s.logged.String(), `level=WARN msg="a photo the provider names by id could not be downloaded: the message goes on without it" connector=whatsapp`)
		})
	}
}

// A photo alone that cannot be downloaded has nothing for the agent (D0): it is not written,
// answered or carded, and the row is done, so Meta's delivery is not tried again.
func (s *WhatsAppChannelSuite) TestAPhotoAloneThatCannotBeDownloadedIsNotWritten() {
	person := s.digits()
	photo := s.photo(person, "")
	s.meta.serve(photo["image"].(map[string]any)["id"].(string), metaMedia{lookup: http.StatusNotFound})

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	channel := s.threadChannel(person)
	s.settled()
	s.Equal(1, s.inboundRows(store.ChannelInboundDone))
	s.Never(func() bool { return len(s.personal(channel)) > 0 || len(s.meta.sent()) > 0 }, dropped, 20*time.Millisecond)
	s.Zero(s.episodes())
	s.Contains(s.logged.String(), `level=WARN msg="an inbound message that is only files none of which could be downloaded is not written or answered" connector=whatsapp`)
}

// An upload Stream Chat fails is the attempt failing, as its other writes are: the row is tried
// again, downloads the photo again, and the person's message is written with it.
func (s *WhatsAppChannelSuite) TestAPhotoWhoseUploadFailedIsWrittenWithItOnTheNextAttempt() {
	s.answersWith("vision/vision-model")
	person, asked := s.digits(), len(s.vision.replies())
	photo := s.photo(person, "Is this tooth chipped?")
	s.chat.Fail(http.MethodPost, "/image")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	s.failedOnce()
	s.chat.Heal(http.MethodPost, "/image")
	stored := s.written(s.threadChannel(person), 1)[0]
	s.Equal([]string{"https://cdn.fake/image/photo-1.jpeg"}, photoURLs(stored))
	s.Equal("Two roses.", s.took(1)[0].text)
	s.Equal([]llm.ImagePart{{Data: s.photoBytes(photo), MIME: "image/jpeg"}}, imagesIn(s.turnWithImages(s.vision.replies()[asked:])))
}

// A retried row writes the photo its first attempt uploaded (AI-2757): an attempt whose write
// Stream Chat failed after the upload leaves the row the upload, so the next attempt neither
// looks the photo up nor downloads or uploads it again, and the photo the person's message is
// written and answered with is that one upload, with the type its bytes sniffed as, not the
// one the webhook says.
func (s *WhatsAppChannelSuite) TestARetriedPhotoIsWrittenWithTheUploadOfItsFirstAttempt() {
	s.answersWith("vision/vision-model")
	person, asked, uploaded := s.digits(), len(s.vision.replies()), len(s.chat.Uploads())
	photo := s.photo(person, "Is this tooth chipped?")
	photo["image"].(map[string]any)["mime_type"] = "image/png"
	s.chat.Fail(http.MethodPost, "/message")
	defer s.chat.Heal(http.MethodPost, "/message")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	s.failedOnce()
	s.chat.Heal(http.MethodPost, "/message")
	channel := s.threadChannel(person)
	stored := s.written(channel, 1)[0]
	s.Equal("Is this tooth chipped?", stored["text"])
	s.Equal([]string{"https://cdn.fake/image/photo-1.jpeg"}, photoURLs(stored))
	s.Equal(map[string]any{"mime_type": "image/jpeg"}, stored["attachments"].([]any)[0].(map[string]any)["custom"])
	s.Equal("Two roses.", s.took(1)[0].text)
	s.Equal([]llm.ImagePart{{Data: s.photoBytes(photo), MIME: "image/jpeg"}}, imagesIn(s.turnWithImages(s.vision.replies()[asked:])))
	s.settled()
	uploads := s.chat.Uploads()[uploaded:]
	s.Require().Len(uploads, 1, "the retry uploaded the photo again")
	s.Equal("photo-1.jpeg", uploads[0].Name)
	id := photo["image"].(map[string]any)["id"].(string)
	s.Equal([]metaGet{
		{host: "graph.facebook.com", path: "/v25.0/" + id, authorized: true},
		{host: "lookaside.fbsbx.com", path: "/whatsapp_business/attachments/", authorized: true},
	}, s.meta.got(), "the retry downloaded the photo again")
}

// A row that cannot keep its uploads is the attempt failing before the message is written,
// as the store failing elsewhere in it is: a message written with a photo whose upload the
// row lacks could not be answered with it once a later attempt can no longer download it.
func (s *WhatsAppChannelSuite) TestAPhotoWhoseUploadTheRowCannotKeepIsWrittenOnALaterAttempt() {
	s.answersWith("vision/vision-model")
	person := s.digits()
	drop := s.trigger("whatsapp_suite_failing_media_save", "channel_thread_inbound", "UPDATE",
		"NEW.media IS DISTINCT FROM OLD.media AND NEW.customer_id = '"+s.customerID()+"'",
		"RAISE EXCEPTION 'the store failed';")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, "Is this tooth chipped?"))))

	s.failedOnce()
	channel := s.threadChannel(person)
	s.Empty(s.chat.Stored(channel), "the message was written without its upload on the row")
	drop()
	stored := s.written(channel, 1)[0]
	s.Equal([]string{"https://cdn.fake/image/photo-1.jpeg"}, photoURLs(stored))
	s.Equal("Two roses.", s.took(1)[0].text)
}

// A worker whose lease on a row is gone when its upload is to be kept writes nothing: the
// worker that took the lease writes the message, with the upload it keeps. The trigger skips the
// save of the row's media as a lease taken since does.
func (s *WhatsAppChannelSuite) TestAWorkerWhoseLeaseIsGoneWhenItsUploadIsKeptWritesNothing() {
	s.answersWith("vision/vision-model")
	person, asked := s.digits(), len(s.vision.replies())
	s.trigger("whatsapp_suite_lease_taken", "channel_thread_inbound", "UPDATE",
		"NEW.media IS DISTINCT FROM OLD.media AND NEW.customer_id = '"+s.customerID()+"'", "RETURN NULL;")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, "Is this tooth chipped?"))))

	s.settled()
	channel := s.threadChannel(person)
	s.Empty(s.chat.Stored(channel), "the worker wrote a message with an upload the row does not keep")
	s.Len(s.vision.replies(), asked, "the worker handed the agent a message it does not hold")
}

// A photo alone whose message an earlier attempt wrote, and whose answer that attempt lost (its
// turn's claim failed), is answered with its upload when the next attempt could no longer
// download it, as after Meta's URL expired: it is not taken as a message left with nothing,
// done and never answered (AI-2757).
func (s *WhatsAppChannelSuite) TestAPhotoAloneWhoseAnswerWasLostIsAnsweredWhenItCanNoLongerBeDownloaded() {
	s.answersWith("vision/vision-model")
	person, asked, uploaded := s.digits(), len(s.vision.replies()), len(s.chat.Uploads())
	photo := s.photo(person, "")
	sent := s.photoBytes(photo)
	drop := s.trigger("whatsapp_suite_failing_turn_claim", "channel_thread_messages", "INSERT",
		"NEW.kind = '"+store.ClaimTurn+"' AND NEW.channel_id IN (SELECT channel_id FROM channel_threads WHERE customer_id = '"+s.customerID()+"')",
		"RAISE EXCEPTION 'the router stopped';")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	s.failedOnce()
	channel := s.threadChannel(person)
	s.Len(s.written(channel, 1), 1, "the first attempt wrote the message")
	s.meta.serve(photo["image"].(map[string]any)["id"].(string), metaMedia{lookup: http.StatusNotFound})
	drop()

	s.Equal("Two roses.", s.took(1)[0].text)
	s.Equal([]llm.ImagePart{{Data: sent, MIME: "image/jpeg"}}, imagesIn(s.turnWithImages(s.vision.replies()[asked:])))
	s.settled()
	s.Equal(1, s.inboundRows(store.ChannelInboundDone))
	s.Len(s.chat.Uploads()[uploaded:], 1)
	s.Len(s.meta.got(), 2, "the retry looked the photo up again")
}

// A photo is left out only on the row's last attempt: one Stream Chat fails to store on every
// attempt but it (the suite's three retries, so the fourth try is the last) is still written
// with the message when Stream Chat heals before that try.
func (s *WhatsAppChannelSuite) TestAPhotoStreamChatFailsOnEveryAttemptButTheLastIsWrittenWithIt() {
	s.answersWith("vision/vision-model")
	person, asked := s.digits(), len(s.vision.replies())
	photo := s.photo(person, "Is this tooth chipped?")
	s.chat.Fail(http.MethodPost, "/image")
	defer s.chat.Heal(http.MethodPost, "/image")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	// The last wait is 500 ms: the third failure is recorded, then the fourth try is a wait away.
	s.Require().Eventually(func() bool {
		var count int
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT count(*) FROM channel_thread_inbound WHERE customer_id = ? AND state = 'queued' AND attempts = 3", s.customerID()).Scan(&count))
		return count > 0
	}, settleFor, 5*time.Millisecond, "the third attempt did not fail")
	s.chat.Heal(http.MethodPost, "/image")

	stored := s.written(s.threadChannel(person), 1)[0]
	s.Equal([]string{"https://cdn.fake/image/photo-1.jpeg"}, photoURLs(stored))
	s.Equal("Two roses.", s.took(1)[0].text)
	s.Equal([]llm.ImagePart{{Data: s.photoBytes(photo), MIME: "image/jpeg"}}, imagesIn(s.turnWithImages(s.vision.replies()[asked:])))
}

// A photo Stream Chat keeps failing to store is left out on the row's last attempt (D1), and
// one it refuses with a 4xx on the first: the caption is answered without it, as a photo that
// cannot be downloaded is, rather than the row given up with its caption.
func (s *WhatsAppChannelSuite) TestAPhotoStreamChatWillNotStoreIsAnsweredByItsCaptionAlone() {
	s.answersWith("vision/vision-model")
	for name, fail := range map[string]func(method, suffix string){
		"failing": s.chat.Fail,
		"refused": func(method, suffix string) { s.chat.FailWith(method, suffix, http.StatusBadRequest) },
	} {
		s.Run(name, func() {
			person, asked, uploaded, sent := s.digits(), len(s.vision.replies()), len(s.chat.Uploads()), len(s.meta.sent())
			fail(http.MethodPost, "/image")
			defer s.chat.Heal(http.MethodPost, "/image")

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, "Is this tooth chipped?"))))

			stored := s.written(s.threadChannel(person), 1)[0]
			s.Equal("Is this tooth chipped?", stored["text"])
			s.Empty(stored["attachments"])
			s.Equal("Two roses.", s.took(sent + 1)[sent].text)
			said := s.lastTurn(s.vision.replies()[asked:])
			s.Equal("Is this tooth chipped?", said.Content)
			s.Empty(imagesIn(said))
			s.Empty(s.chat.Uploads()[uploaded:])
			s.Contains(s.logged.String(), `level=WARN msg="a photo Stream Chat did not store is left out: the message goes on without it" connector=whatsapp`)
		})
	}
}

// A photo alone that Stream Chat will not store has nothing left for the agent (D1, as D0): it
// is not written, answered or carded, and the row is done.
func (s *WhatsAppChannelSuite) TestAPhotoAloneStreamChatWillNotStoreIsNotWritten() {
	person := s.digits()
	s.chat.FailWith(http.MethodPost, "/image", http.StatusBadRequest)
	defer s.chat.Heal(http.MethodPost, "/image")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, ""))))

	channel := s.threadChannel(person)
	s.settled()
	s.Equal(1, s.inboundRows(store.ChannelInboundDone))
	s.Never(func() bool { return len(s.personal(channel)) > 0 || len(s.meta.sent()) > 0 }, dropped, 20*time.Millisecond)
	s.Zero(s.episodes())
	s.Contains(s.logged.String(), `level=WARN msg="an inbound message that is only files none of which could be stored is not written or answered" connector=whatsapp`)
}

// An attempt whose write Stream Chat already holds (conversation.AlreadyWritten) hands the model the photo
// this attempt uploaded: the refusal carries no message, and the rebuilt one never has Meta's
// URLs, which only the token reads.
func (s *WhatsAppChannelSuite) TestAPhotoStreamChatAlreadyHoldsReachesTheModelFromItsUpload() {
	s.answersWith("vision/vision-model")
	person, asked := s.digits(), len(s.vision.replies())
	photo := s.photo(person, "")
	waiting, release := s.chat.Hold("/image")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, photo)))

	select {
	case <-waiting:
	case <-time.After(settleFor):
		s.FailNow("the photo was never uploaded")
	}
	channel := s.threadChannel(person)
	// The id the worker writes the message under (channelbridge.inboundMessageID): an earlier
	// attempt wrote it, and its answer was lost.
	id, author, empty := channel+"-"+photo["id"].(string), s.personOf(channel), ""
	_, err := s.chat.Client.Chat().SendMessage(context.Background(), "agent", channel, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{ID: &id, Text: &empty, UserID: &author},
	})
	s.Require().NoError(err)
	release()

	s.Equal("Two roses.", s.took(1)[0].text)
	turn := s.turnWithImages(s.vision.replies()[asked:])
	s.Equal([]llm.ImagePart{{Data: s.photoBytes(photo), MIME: "image/jpeg"}}, imagesIn(turn))
}

// A connection still on revision 2, until its next credential save, reads a photo as base did:
// by its caption, with no file looked up or written, and a photo alone not at all.
func (s *WhatsAppChannelSuite) TestAConnectionStillOnRevision2ReadsAPhotoByItsCaption() {
	s.answersWith("vision/vision-model")
	s.pinTo(2)
	person, alone, asked := s.digits(), s.digits(), len(s.vision.replies())

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, "Is this tooth chipped?"))))
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(alone, ""))))

	stored := s.written(s.threadChannel(person), 1)
	s.Equal("Is this tooth chipped?", stored[0]["text"])
	s.Empty(stored[0]["attachments"])
	s.Equal("Two roses.", s.took(1)[0].text)
	said := s.lastTurn(s.vision.replies()[asked:])
	s.Equal("Is this tooth chipped?", said.Content)
	s.Empty(imagesIn(said))
	s.settled()
	s.Empty(s.meta.got(), "revision 2 looks no file up")
	var threads int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM channel_threads WHERE customer_id = ? AND connector_id = 'whatsapp' AND thread_key = ?",
		s.customerID(), alone).Scan(&threads))
	s.Zero(threads, "a photo alone is not read on revision 2")
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
}

// A video or a document with a caption (revision 2, AI-2133) is answered as its caption, as a
// photo is: the thread channel holds the caption with no file, and the reply is a text message.
func (s *WhatsAppChannelSuite) TestAVideoOrADocumentWithACaptionIsAnsweredAsItsCaption() {
	for kind, caption := range map[string]string{"video": "And this one?", "document": "My x-ray"} {
		s.Run(kind, func() {
			person := s.digits()
			asked := len(s.meta.sent())

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.captioned(person, kind, caption))))

			stored := s.written(s.threadChannel(person), 1)
			s.Equal(caption, stored[0]["text"])
			s.Empty(stored[0]["attachments"], "only a photo's file is passed on")
			sent := s.took(asked + 1)[asked]
			s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Noted."}, sent.withoutAuthorization())
		})
	}
}

// A caption is the person's text, so STOP under a photo is the keyword it is as text: the one
// confirmation, the number's opt-out, and no agent.
func (s *WhatsAppChannelSuite) TestAPhotoCaptionedStopIsTheKeyword() {
	person := "16505551234"

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, "STOP"))))

	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(1)[0].withoutAuthorization())
	s.Equal(1, s.liveOptOuts("+"+person))
	channel := s.threadChannel(person)
	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
	s.Len(s.personal(channel), 1, "the photo is written for staff, answered by no agent")
	s.Zero(s.episodes(), "a keyword opens no card")
}

// A tap on a quick-reply button of a template (revision 5) is the person's message, with the
// button's label as its text, answered as typed text is; the payload is not what the agent
// reads. A text message after it is answered as before. Defect caught: the tap dropped, so the
// person who answered the template gets no reply (whatsapp.yaml, [button]).
func (s *WhatsAppChannelSuite) TestATapOnAQuickReplyButtonIsAnsweredAsItsLabel() {
	unit, person := s.wabaLine(), s.digits()

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(unit, s.tap(person, "CONFIRM_ORDER_1234", "Yes, confirm my order"))))

	channel := s.threadChannel(person)
	s.Equal("Yes, confirm my order", s.written(channel, 1)[0]["text"])
	s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(1)[0].withoutAuthorization())

	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "And when does it ship?")))

	s.Equal("And when does it ship?", s.written(channel, 3)[2]["text"], "the tap, the answer, then the text")
	s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(2)[1].withoutAuthorization())
}

// A tap on a button whose label starts with STOP or UNSUBSCRIBE, or holds OPT OUT, opts the
// person out: the one confirmation, the number's opt-out, and no agent. Meta names opting out as
// the common use of these buttons, and labels them «Unsubscribe» or «Unsubscribe from All».
// Defect caught: the person taps «Stop updates» and keeps getting the agent's messages and
// templates.
func (s *WhatsAppChannelSuite) TestATapOnAnUnsubscribeButtonOptsThePersonOut() {
	unit := s.wabaLine()
	for _, label := range []string{"Unsubscribe", "STOP", "Opt-out", "Stop updates", "Unsubscribe from All", "Stop promotions"} {
		s.Run(label, func() {
			person, sent := s.digits(), len(s.meta.sent())

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(unit, s.tap(person, label, label))))

			s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: telnyxStopped},
				s.took(sent + 1)[sent].withoutAuthorization())
			s.Equal(1, s.liveOptOuts("+"+person))
			channel := s.threadChannel(person)
			s.settled()
			s.Never(func() bool { return len(s.meta.sent()) > sent+1 }, dropped, 20*time.Millisecond)
			s.Equal([]string{label}, texts(s.personal(channel)), "the tap is written for staff, answered by no agent")
		})
	}
	s.Zero(s.episodes(), "a keyword opens no card")
}

// A tap on a button labelled «Cancel», «End» or «Quit» is the template's own answer, such as
// cancelling an appointment, so the agent gets it and the person stays on the line. The same
// word typed still opts the person out. Defect caught: a person who taps «Cancel» on a reminder
// is unsubscribed from every message of the line.
func (s *WhatsAppChannelSuite) TestATapOnACancelButtonReachesTheAgent() {
	unit := s.wabaLine()
	for _, label := range []string{"Cancel", "End", "Quit"} {
		s.Run(label, func() {
			person, sent := s.digits(), len(s.meta.sent())

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(unit, s.tap(person, label, label))))

			s.Equal(label, s.written(s.threadChannel(person), 1)[0]["text"])
			s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(sent + 1)[sent].withoutAuthorization())
			s.Zero(s.liveOptOuts("+" + person))
		})
	}
	person, sent := s.digits(), len(s.meta.sent())

	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "cancel")))

	s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(sent + 1)[sent].withoutAuthorization())
	s.Equal(1, s.liveOptOuts("+"+person), "typed, the word still opts out")
}

// A tap on a button labelled «Help» or «Start» is the person's answer to the template, so the agent
// gets it as it gets any other label, and the bridge sends no keyword answer. Defect caught: the
// person taps «Help» on a utility template and gets «Reply STOP to unsubscribe.» instead of help.
func (s *WhatsAppChannelSuite) TestATapOnAHelpOrStartButtonReachesTheAgent() {
	unit := s.wabaLine()
	for _, label := range []string{"Help", "Start"} {
		s.Run(label, func() {
			person, sent := s.digits(), len(s.meta.sent())

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(unit, s.tap(person, label, label))))

			s.Equal(label, s.written(s.threadChannel(person), 1)[0]["text"])
			s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(sent + 1)[sent].withoutAuthorization())
		})
	}
}

// A tap counts as the person writing, so it opens WhatsApp's 24-hour window again: the thread's
// last inbound time moves to the tap, and the agent's answer goes out as free text. Defect
// caught: a person who answered a template by its button stays past the window, so the agent
// can only send them templates.
func (s *WhatsAppChannelSuite) TestATapPastTheWindowOpensItAgain() {
	unit, person := s.wabaLine(), s.digits()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Hi")))
	channel := s.threadChannel(person)
	s.took(1)
	s.pastTheWindow(channel)

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(unit, s.tap(person, "Yes", "Yes"))))

	s.Equal(metaMessage{unit: unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(2)[1].withoutAuthorization())
	var recent bool
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT last_inbound_at > now() - interval '1 hour' FROM channel_threads WHERE channel_id = ?", channel).Scan(&recent))
	s.True(recent, "the tap is the person's last message")
}

// The control: a connection still on revision 3, until its next credential save, reads no tap,
// as before revision 5; the text beside it is answered. Defect caught: revision 3 rebuilt with
// the button kind, so this test would no longer show what a connection made before revision 5
// does.
func (s *WhatsAppChannelSuite) TestARevision3ConnectionDropsATap() {
	s.pinTo(3)
	person := s.digits()

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "Yes", "Yes"), s.text(person, "Hi"))))

	channel := s.threadChannel(person)
	s.Equal("Hi", s.written(channel, 1)[0]["text"])
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(1)[0].withoutAuthorization())
	s.settled()
	s.Never(func() bool {
		return len(s.meta.sent()) > 1 || slices.ContainsFunc(s.chat.Stored(channel), func(stored map[string]any) bool {
			return stored["text"] == "Yes"
		})
	}, dropped, 20*time.Millisecond)
	s.Contains(s.logged.String(), "dropped an inbound message the revision of its connection does not read")
}

// The control: a line without a waba_id sends no templates, so a tap there answers a template
// the customer's own backend sent. The agent does not take it, and the customer's destination of
// unhandled events gets the delivery, as before taps were read; a text beside it on the same line
// is still answered. Defect caught: the agent answers a template it never saw, and the
// customer's backend no longer gets the tap.
func (s *WhatsAppChannelSuite) TestATapOnALineWithoutAWABAIDGoesToTheUnhandledDestination() {
	s.Require().NotContains(s.connection.Inputs, "waba_id")
	unhandled := newDestination(s.T())
	s.createDestination("whatsapp", unhandled.URL, store.ForwardUnhandled)
	person := s.digits()
	body := s.delivery(s.unit, s.tap(person, "APPT_CONFIRM_77", "Confirm"))

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.Require().Eventually(func() bool { return len(unhandled.requests()) == 1 }, settleFor, 10*time.Millisecond)
	s.Equal(body, unhandled.requests()[0].body)
	s.settled()
	s.Never(func() bool {
		var threads int
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT count(*) FROM channel_threads WHERE customer_id = ? AND connector_id = 'whatsapp' AND thread_key = ?",
			s.customerID(), person).Scan(&threads))
		return len(s.meta.sent()) > 0 || threads > 0
	}, dropped, 20*time.Millisecond, "the tap links no thread channel and gets no answer")
	s.Contains(s.logged.String(), "dropped an inbound message of a kind its connection lacks an input for")

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Hi")))

	s.Equal("Hi", s.written(s.threadChannel(person), 1)[0]["text"])
	s.Len(unhandled.requests(), 1, "the text is answered, so it is not forwarded")
}

// A tap that opts out on a line without a waba_id records the person's opt-out, though the line does not take the tap,
// and the person gets the one confirmation a typed STOP gets. The tap still opens the 24-hour window, so without the
// record the backend's next follow-up would reach the person as free text. Defects caught: a person who tapped «Stop
// promotions» on a template a day after they last wrote gets the follow-ups, or is opted out without being told.
func (s *WhatsAppChannelSuite) TestAStopTapOnALineWithoutAWABAIDOptsThePersonOutAndConfirmsIt() {
	s.Require().NotContains(s.connection.Inputs, "waba_id")
	for _, label := range []string{"Stop promotions", "Unsubscribe from All", "Opt-out"} {
		s.Run(label, func() {
			person, channel := s.wroteADayAgo(s.unit)
			sent := len(s.meta.sent())

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", label))))

			s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped},
				s.took(sent + 1)[sent].withoutAuthorization(), "the confirmation goes out as text, as the tap opened the window")
			s.Equal(1, s.liveOptOuts("+"+person))
			s.ErrorIs(s.followUp(channel), channelbridge.ErrOptedOut)
			s.settled()
			s.Never(func() bool { return len(s.meta.sent()) > sent+1 }, dropped, 20*time.Millisecond,
				"nothing follows the confirmation")
		})
	}
}

// The same on a line still on revision 3, which drops every tap for its revision, not for its inputs. Its revision
// reads no tap, so the confirmation's recipient comes from the latest revision, which read the tap. Defect caught: the
// thread's parts read with the connection's own revision, so a revision 3 line confirms nothing.
func (s *WhatsAppChannelSuite) TestAStopTapOnARevision3LineOptsThePersonOutAndConfirmsIt() {
	s.pinTo(3)
	person, channel := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))))

	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(sent + 1)[sent].withoutAuthorization())
	s.Equal(1, s.liveOptOuts("+"+person))
	s.ErrorIs(s.followUp(channel), channelbridge.ErrOptedOut)
}

// The confirmation of a dropped Stop tap is the use case's text when the line's use case has one, as a typed STOP's is.
// Defect caught: the dropped tap confirmed with the default text while a typed STOP on the same line gets the
// customer's own.
func (s *WhatsAppChannelSuite) TestAStopTapIsConfirmedWithTheUseCasesText() {
	useCase := store.UseCase{CustomerID: s.customerID(), Name: "acme", IsDefault: true, Status: dlc.Draft, OptOutMessage: "Acme: you are unsubscribed."}
	s.Require().NoError(s.store.UseCases.Insert(context.Background(), &useCase))
	person, typist := s.digits(), s.digits()

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))))
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, typist, "STOP")))

	confirmations := s.took(2)
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: useCase.OptOutMessage}, confirmations[0].withoutAuthorization())
	s.Equal(metaMessage{unit: s.unit, to: "+" + typist, kind: "text", text: useCase.OptOutMessage}, confirmations[1].withoutAuthorization())
}

// The same tap delivered again, as Meta retries a delivery or as anyone the customer forwards the signed body to sends it
// again, gets no second confirmation: the tap's claim is the record of the answer. Defect caught: each delivery of the
// tap tells the person again that they are unsubscribed.
func (s *WhatsAppChannelSuite) TestAStopTapDeliveredAgainIsConfirmedOnce() {
	person, _ := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())
	body := s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	s.Require().Equal(http.StatusOK, s.deliver(body))
	s.took(sent + 1)

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > sent+1 }, dropped, 20*time.Millisecond)
}

// A delivery answered 500 after the tap's opt-out was recorded, here because the window cannot be recorded, still
// confirms the tap, and Meta's retry confirms nothing. Defects caught: the confirmation skipped on the 500, so the person
// is never told, since the retry finds the tap claimed; or sent again by the retry.
func (s *WhatsAppChannelSuite) TestAStopTapAnswered500IsConfirmedOnce() {
	person, _ := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())
	body := s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	s.failFirstQueries("SET last_inbound_at = '", 1)

	s.Require().Equal(http.StatusInternalServerError, s.deliver(body))
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(sent + 1)[sent].withoutAuthorization())

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > sent+1 }, dropped, 20*time.Millisecond)
}

// Two people tap stop in one delivery, and the second one's opt-out cannot be recorded, so the delivery is answered 500.
// The first person, whose tap is claimed already, is confirmed now, and Meta's retry confirms only the second. Defect
// caught: the taps claimed before the failure are left out, so the first person is opted out without being told.
func (s *WhatsAppChannelSuite) TestATapClaimedBeforeAnotherOneFailsIsConfirmed() {
	first, second := s.digits(), s.digits()
	body := s.delivery(s.unit, s.tap(first, "PROMO_OPT_OUT", "Stop promotions"), s.tap(second, "PROMO_OPT_OUT", "Stop promotions"))
	s.failQueriesAfter(`INSERT INTO "opt_outs"`, 1, 1)

	s.Require().Equal(http.StatusInternalServerError, s.deliver(body))
	s.Equal(metaMessage{unit: s.unit, to: "+" + first, kind: "text", text: telnyxStopped}, s.took(1)[0].withoutAuthorization())

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.Equal(metaMessage{unit: s.unit, to: "+" + second, kind: "text", text: telnyxStopped}, s.took(2)[1].withoutAuthorization())
	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond)
}

// Meta hangs up while the tap's opt-out is being recorded. The record is kept off the request, so it still completes, and
// the person is confirmed once. Defect caught: the record runs on the request, so the hang-up rolls it back and the
// delivery's retry, if any, starts again, or, when it committed as the hang-up came, the tap is claimed but never
// confirmed.
func (s *WhatsAppChannelSuite) TestAStopTapMetaHangsUpOnWhileItsOptOutIsRecordedIsConfirmed() {
	person, _ := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())
	s.trigger("slow_opt_out", "opt_outs", "INSERT", "NEW.customer_id = '"+s.customerID()+"'", "PERFORM pg_sleep(1);")

	s.hangUp(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions")), 300*time.Millisecond)

	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(sent + 1)[sent].withoutAuthorization())
	s.Equal(1, s.liveOptOuts("+"+person))
}

// Meta hangs up while the delivery's window is being recorded, before the confirmation starts. The confirmation does not
// depend on the request, because the retry finds the tap claimed and would send nothing. Defect caught: the confirmation
// runs on the request's context, so the hang-up cuts it and the person is opted out without being told.
func (s *WhatsAppChannelSuite) TestAStopTapMetaHangsUpOnBeforeTheConfirmationStartsIsConfirmed() {
	person, _ := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())
	s.trigger("slow_window", "channel_threads", "UPDATE",
		"NEW.customer_id = '"+s.customerID()+"' AND NEW.last_inbound_at > now() - interval '1 minute'", "PERFORM pg_sleep(1);")

	s.hangUp(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions")), 300*time.Millisecond)

	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: telnyxStopped}, s.took(sent + 1)[sent].withoutAuthorization())
}

// Several people tap stop in one delivery, and Meta does not answer the confirmations. The confirmations share one
// timeout, so the delivery waits for it once, not once per tap, and each person is still opted out. Defect caught: each
// confirmation has its own timeout, so a delivery of n taps holds Meta's webhook n times as long.
func (s *WhatsAppChannelSuite) TestTheConfirmationsOfOneDeliveryShareOneTimeout() {
	people := []string{s.digits(), s.digits(), s.digits()}
	s.meta.heldTexts = make(chan struct{})
	s.T().Cleanup(func() { close(s.meta.heldTexts) })
	taps := make([]map[string]any, len(people))
	for i, person := range people {
		taps[i] = s.tap(person, "PROMO_OPT_OUT", "Stop promotions")
	}

	started := time.Now()
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, taps...)))

	s.Less(time.Since(started), 2*confirmTimeout, "the delivery waited for one confirmation timeout, not one per tap")
	for _, person := range people {
		s.Equal(1, s.liveOptOuts("+"+person))
	}
}

// A confirmation Meta did not take is not sent again: the bridge cannot tell whether Meta delivered it, as with a router
// that stops during the send, so the tap stays claimed and the delivery is answered 200. Defects caught: the failed send
// answered 500, or the claim given back, so Meta's retry may send the person a second confirmation.
func (s *WhatsAppChannelSuite) TestAConfirmationMetaDidNotTakeIsNotSentAgain() {
	person, _ := s.wroteADayAgo(s.unit)
	sent := len(s.meta.sent())
	body := s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	failed := strings.Count(s.logged.String(), "could not answer a keyword")
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}

	s.Require().Equal(http.StatusOK, s.deliver(body))
	s.Equal(failed+1, strings.Count(s.logged.String(), "could not answer a keyword"), "the bridge tried the send")
	s.Equal(1, s.liveOptOuts("+"+person))

	s.meta.textRefusal = nil
	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > sent }, dropped, 20*time.Millisecond)
}

// Two people tap stop in one delivery, and the first one's confirmation cannot be prepared because the store fails. The
// second person is still confirmed, and both are opted out. Defect caught: the first failure ends the loop, so the
// second person is opted out without being told.
func (s *WhatsAppChannelSuite) TestAConfirmationThatFailsDoesNotStopTheNextOne() {
	first, second := s.digits(), s.digits()
	// The events route reads the latest revision first, then each confirmation reads it before its send does.
	s.failQueriesAfter(`ORDER BY "revision" DESC`, 1, 1)

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit,
		s.tap(first, "PROMO_OPT_OUT", "Stop promotions"), s.tap(second, "PROMO_OPT_OUT", "Stop promotions"))))

	s.Equal(metaMessage{unit: s.unit, to: "+" + second, kind: "text", text: telnyxStopped}, s.took(1)[0].withoutAuthorization())
	s.Equal(1, s.liveOptOuts("+"+first))
	s.Equal(1, s.liveOptOuts("+"+second))
	s.settled()
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
}

// The control: a dropped tap whose label does not opt out records no opt-out, and the follow-up after it goes out, as
// before this change. Typed, «Cancel» would opt the person out, but as a label it is the template's own answer.
// Defects caught: every dropped tap opting the person out, and a dropped tap read by the typed keywords.
func (s *WhatsAppChannelSuite) TestADroppedTapThatDoesNotOptOutLetsTheFollowUpOut() {
	for _, label := range []string{"Confirm", "Cancel"} {
		s.Run(label, func() {
			person, channel := s.wroteADayAgo(s.unit)
			sent := len(s.meta.sent())

			s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "APPT_ANSWER", label))))

			s.Require().NoError(s.followUp(channel))
			s.Equal("Your appointment is confirmed", s.took(sent + 1)[sent].text)
			s.Zero(s.liveOptOuts("+" + person))
		})
	}
}

// An opt-out the store cannot record is answered 500, so Meta delivers the tap again, and the retry records it.
// Defect caught: the failure ignored, so the person who tapped stop is reached as if they had not.
func (s *WhatsAppChannelSuite) TestAStopTapWhoseOptOutCannotBeRecordedIsDeliveredAgain() {
	person, channel := s.wroteADayAgo(s.unit)
	body := s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	s.failFirstQueries(`INSERT INTO "opt_outs"`, 1)

	s.Equal(http.StatusInternalServerError, s.deliver(body))
	s.Zero(s.liveOptOuts("+" + person))

	s.Require().Equal(http.StatusOK, s.deliver(body))
	s.Equal(1, s.liveOptOuts("+"+person))
	s.ErrorIs(s.followUp(channel), channelbridge.ErrOptedOut)
}

// Deliver records the opt-out before the window. So while the opt-out cannot be recorded, the tap does not open the
// window either, and the backend's follow-up is still refused until Meta's retry records both. Defect caught: the
// window recorded first, so the follow-up reaches the person who tapped stop as free text before the retry.
func (s *WhatsAppChannelSuite) TestAStopTapWhoseOptOutCannotBeRecordedLeavesTheWindowClosed() {
	person, channel := s.wroteADayAgo(s.unit)
	s.failFirstQueries(`INSERT INTO "opt_outs"`, 1)

	s.Require().Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))))

	s.ErrorIs(s.followUp(channel), channelbridge.ErrOutsideWindow)
}

// Deliver records the opt-outs after every message of the delivery is taken. So an opt-out that cannot be recorded does
// not keep another person's message after it, in the same delivery, from being answered. Defect caught: the opt-out
// recorded as the tap is taken, so the store's failure ends the delivery and the other person waits for Meta's retry.
func (s *WhatsAppChannelSuite) TestAStopTapWhoseOptOutCannotBeRecordedDoesNotHoldBackTheTextAfterIt() {
	person, other := s.digits(), s.digits()
	s.awayOn(s.unit, person)
	answered := len(s.meta.sent())
	s.failFirstQueries(`INSERT INTO "opt_outs"`, 1)

	s.Require().Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"), s.text(other, "Hi"))))

	s.threadChannel(other)
	s.Equal(metaMessage{unit: s.unit, to: "+" + other, kind: "text", text: "Noted."}, s.took(answered + 1)[answered].withoutAuthorization())
}

// The control: a message dropped for another reason than being a tap records no opt-out, even when it is a stop
// word, and the follow-up after it goes out, as before this change. A revision 1 connection drops a captioned photo
// or video, since it reads no captions. Defect caught: a photo captioned «STOP» or a video captioned «Cancel» on such
// a line opts the person out, which neither the line nor the ticket asked for.
func (s *WhatsAppChannelSuite) TestADroppedMessageThatIsNoTapRecordsNoOptOut() {
	s.pinToRevision1()
	for _, kind := range []string{"image", "video"} {
		for _, caption := range []string{"STOP", "Cancel"} {
			s.Run(kind+" "+caption, func() {
				person, channel := s.wroteADayAgo(s.unit)
				sent := len(s.meta.sent())

				s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.captioned(person, kind, caption))))

				s.Require().NoError(s.followUp(channel))
				s.Equal("Your appointment is confirmed", s.took(sent + 1)[sent].text)
				s.Zero(s.liveOptOuts("+" + person))
			})
		}
	}
}

// A dropped Stop tap is recorded once, by its message id. Meta delivers it again after a 500, and anyone the customer
// forwards the signed body to can send it again. Defect caught: a person who tapped stop and then typed START is opted
// out again by the second delivery of the same tap, and stops getting the replies they asked for.
func (s *WhatsAppChannelSuite) TestAStopTapDeliveredAgainAfterStartRecordsNothing() {
	person, _ := s.wroteADayAgo(s.unit)
	body := s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	s.Require().Equal(http.StatusOK, s.deliver(body))
	s.Require().Equal(1, s.liveOptOuts("+"+person))
	s.startAgain(person)

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.Zero(s.liveOptOuts("+" + person))
}

// The same after a 500 that comes once the opt-out is recorded: the window of the tap cannot be recorded, so Meta
// delivers the tap again, maybe after the person typed START. Defect caught: that retry opts the person out again.
func (s *WhatsAppChannelSuite) TestAStopTapRetriedAfterStartRecordsNothing() {
	person, _ := s.wroteADayAgo(s.unit)
	body := s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	s.failFirstQueries("SET last_inbound_at = '", 1)
	s.Require().Equal(http.StatusInternalServerError, s.deliver(body))
	s.Require().Equal(1, s.liveOptOuts("+"+person))
	s.startAgain(person)

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.Zero(s.liveOptOuts("+" + person))
}

// The claim is of the tap's message id, not of the person: a person who tapped stop, typed START and tapped stop again
// (a new tap, so a new message id) asked to stop again. Defect caught: a claim keyed by the sender, or by anything but
// the message, swallows the second tap and leaves the person getting messages after they asked to stop.
func (s *WhatsAppChannelSuite) TestASecondStopTapAfterStartOptsThePersonOutAgain() {
	person, _ := s.wroteADayAgo(s.unit)
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))))
	s.Require().Equal(1, s.liveOptOuts("+"+person))
	s.startAgain(person)

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))))

	s.Equal(1, s.liveOptOuts("+"+person))
}

// Two customers can each connect the same number, and Meta delivers the same tap (the same message id) to each of
// their apps. Defect caught: a claim kept without the customer swallows the second customer's tap, and that
// customer's person keeps getting the agent's messages after they asked to stop.
func (s *WhatsAppChannelSuite) TestTwoCustomersOnTheSameNumberEachRecordTheSameStopTap() {
	person, _ := s.wroteADayAgo(s.unit)
	firstUnit := s.unit
	body := s.delivery(firstUnit, s.tap(person, "PROMO_OPT_OUT", "Stop promotions"))
	s.Require().Equal(http.StatusOK, s.deliver(body))
	s.Require().Equal(1, s.liveOptOuts("+"+person))

	s.SetupTest()
	var second Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("whatsapp", "phone_number_id", firstUnit), &second))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+second.ID+"/credentials",
		map[string]any{"expected_revision": second.Revision, "values": map[string]string{bearer.SuppliedToken: s.token}}, &second))
	s.config.Connectors[0].Connection.ConnectionID = second.ID
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))

	s.Require().Equal(http.StatusOK, s.deliver(body))

	s.Equal(1, s.liveOptOuts("+"+person))
}

// startAgain has person type START on the test's line and waits until their opt-outs are lifted.
func (s *WhatsAppChannelSuite) startAgain(person string) {
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "START")))
	s.Require().Eventually(func() bool { return s.liveOptOuts("+"+person) == 0 }, settleFor, 10*time.Millisecond)
}

// wroteADayAgo has a new person write on unit and waits for the agent's answer, then moves their last message 25 hours
// back, past WhatsApp's 24-hour window. It returns the person and their thread channel.
func (s *WhatsAppChannelSuite) wroteADayAgo(unit string) (person, channel string) {
	person, sent := s.digits(), len(s.meta.sent())
	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Hi")))
	channel = s.threadChannel(person)
	s.took(sent + 1)
	s.pastTheWindow(channel)
	return person, channel
}

// Nothing else is read (payload, the webhook reference pages beside image): an image with no
// file and no caption, a reaction to a message the bridge never sent, a tap with no label, an
// interactive reply, and a delivery report of a message the bridge did not send, in
// value.statuses, reach no agent and write nothing to Stream Chat. A sticker, a voice note, a
// location, a video or a document with no caption and an unsupported message are written as a
// placeholder (revision 12, TestAMessageTheBridgeCannotCarryShowsAsAPlaceholder). The statuses of a staff message's send are written
// (whatsapp_status_test.go).
func (s *WhatsAppChannelSuite) TestAPhotoWithoutACaptionAndOtherKindsAreNotWritten() {
	person := "16505551234"
	kind := func(kind string, body map[string]any) map[string]any {
		message := s.message(person, kind)
		maps.Copy(message, body)
		return message
	}
	others := s.delivery(s.unit,
		// The fixture this suite started with: an image whose text.body is no caption.
		kind("image", map[string]any{"text": map[string]any{"body": "x"}}),
		kind("reaction", map[string]any{"reaction": map[string]any{"message_id": "wamid.out", "emoji": "\U0001F44D"}}),
		kind("button", map[string]any{"button": map[string]any{"payload": "yes"}}),
		kind("interactive", map[string]any{"interactive": map[string]any{"type": "button_reply", "button_reply": map[string]any{"id": "yes", "title": "Yes"}}}),
	)
	statuses := []byte(`{"object":"whatsapp_business_account","entry":[{"id":"1","changes":[{"field":"messages","value":{` +
		`"messaging_product":"whatsapp","metadata":{"display_phone_number":"15550783881","phone_number_id":"` + s.unit + `"},` +
		`"statuses":[{"id":"wamid.out","status":"delivered","timestamp":"1749416383","recipient_id":"16505551234"}]}}]}]}`)

	s.Equal(http.StatusOK, s.deliver(others))
	s.Equal(http.StatusOK, s.deliver(statuses))

	s.nothingLinked()
	s.Empty(s.meta.sent())
	s.Zero(s.episodes())
}

// A connection reads a message with its own revision (channelbridge take), so one still on
// revision 1, until its next credential save, answers text alone: a photo with a caption in a
// delivery is left out, and the text beside it is answered as on revision 1.
func (s *WhatsAppChannelSuite) TestAConnectionStillOnRevision1AnswersTextAlone() {
	s.pinToRevision1()
	person := "16505551234"

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.photo(person, "Is this tooth chipped?"), s.captioned(person, "video", "And this one?"),
		s.captioned(person, "document", "My x-ray"), s.text(person, "Hi"))))

	channel := s.threadChannel(person)
	s.Equal("Hi", s.written(channel, 1)[0]["text"])
	s.Equal(metaMessage{unit: s.unit, to: "+" + person, kind: "text", text: "Noted."}, s.took(1)[0].withoutAuthorization())
	s.settled()
	s.Never(func() bool {
		return len(s.meta.sent()) > 1 || slices.ContainsFunc(s.chat.Stored(channel), func(stored map[string]any) bool {
			return stored["text"] == "Is this tooth chipped?"
		})
	}, dropped, 20*time.Millisecond)
}

// A connection pinned to a revision with no channel block cannot read any message: the
// delivery answers 500, so Meta retries it, and nothing is linked or written. Only a message
// its revision does not read (errNotRead) is dropped with 200. The stored revision 1 loses its
// channel block for the test and gets it back after, because the other revision 1 test seeds it.
func (s *WhatsAppChannelSuite) TestAConnectionPinnedToARevisionWithNoChannelBlockAnswers500AndLinksNothing() {
	ctx := context.Background()
	s.pinToRevision1()
	stored, err := s.store.ConnectorDefinitions.Get(ctx, s.customerID(), "whatsapp", 1)
	s.Require().NoError(err)
	s.Require().NotNil(stored.Manifest.Channel)
	restored := stored
	stored.Manifest.Channel = nil
	_, err = s.store.GlobalDB().NewUpdate().Model(&stored).Column("manifest").WherePK().Exec(ctx)
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_, err := s.store.GlobalDB().NewUpdate().Model(&restored).Column("manifest").WherePK().Exec(context.Background())
		s.NoError(err)
	})
	person := "16505551234"

	s.Equal(http.StatusInternalServerError, s.deliver(s.received(s.unit, person, "Hi")))

	s.settled()
	var threads int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(ctx,
		"SELECT count(*) FROM channel_threads WHERE customer_id = ? AND connector_id = 'whatsapp' AND thread_key = ?",
		s.customerID(), person).Scan(&threads))
	s.Zero(threads)
	s.Empty(s.meta.sent())
}

// pinToRevision1 stores the manifest as revision 1 was and pins the test's connection to it.
func (s *WhatsAppChannelSuite) pinToRevision1() {
	s.pinTo(1)
}

// pinTo stores whatsapp.yaml as revision 1, 2 or 3 was and pins the test's connection to it.
// Revision 2 has no photo file, and revision 1 has no caption entries either.
func (s *WhatsAppChannelSuite) pinTo(revision int) {
	ctx := context.Background()
	older := string(s.revision3())
	if revision < 3 {
		// The photo's file with the comment above it, which revision 2 did not have.
		media := "        media:\n          id: $.entry[*].changes[*].value.messages[*].image.id\n" +
			"          mime_type: $.entry[*].changes[*].value.messages[*].image.mime_type\n"
		start, end := strings.Index(older, "        # [image]: id is"), strings.Index(older, media)
		s.Require().True(start >= 0 && end > start)
		file := older[start : end+len(media)]
		lookup := "    media_lookup:\n      url: https://graph.facebook.com/v25.0/{id}\n      file: $.url\n      host: lookaside.fbsbx.com\n"
		s.Require().Contains(older, lookup)
		older = strings.NewReplacer("\nrevision: 3\n", "\nrevision: 2\n", file, "", lookup, "").Replace(older)
		s.Require().NotContains(older, "media_lookup:")
		s.Require().NotContains(older, "media:\n")
	}
	if revision == 1 {
		also := ""
		for _, kind := range []string{"image", "video", "document"} {
			also += "      - match:\n          $.entry[*].changes[*].value.messages[*].type: " + kind + "\n" +
				"        text: $.entry[*].changes[*].value.messages[*]." + kind + ".caption\n"
		}
		also = "    also:\n" + also
		s.Require().Contains(older, also)
		older = strings.NewReplacer("\nrevision: 2\n", "\nrevision: 1\n", also, "").Replace(older)
		s.Require().NotContains(older, "also:")
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(ctx, fstest.MapFS{"whatsapp.yaml": {Data: []byte(older)}}))
	s.Require().NoError(s.store.ConnectorConnections.WithLocked(ctx, s.customerID(), s.connection.ID,
		func(connection *store.ConnectorConnection, _ func() error) (bool, error) {
			connection.DefinitionRevision = revision
			return true, nil
		}))
}

// revision3 is whatsapp.yaml as revision 3 was: the shipped file without owners, the waba_id input,
// the button kind and the credential check.
func (s *WhatsAppChannelSuite) revision3() []byte {
	raw, err := fs.ReadFile(providers.FS, "whatsapp.yaml")
	s.Require().NoError(err)
	start := strings.Index(string(raw), "  # The WhatsApp Business Account (WABA) that owns")
	// Through the inputs added after revision 3: waba_id.
	end := strings.Index(string(raw), "identity: [phone_number_id]\n")
	s.Require().True(start >= 0 && end > start)
	s.Require().Contains(string(raw)[start:end], "  - name: waba_id\n")
	tapStart := strings.Index(string(raw), "      # [button]: a tap on a quick-reply button")
	tap := "      - match:\n          $.entry[*].changes[*].value.messages[*].type: button\n" +
		"        text: $.entry[*].changes[*].value.messages[*].button.text\n" +
		"        requires: waba_id\n"
	tapEnd := strings.Index(string(raw), tap)
	s.Require().True(tapStart >= 0 && tapEnd > tapStart)
	check := credentialCheckBlock(s.T(), string(raw))
	// Revision 12's placeholders: the kinds read by one alone, and those of a video and a document.
	kindsStart, kindsEnd := strings.Index(string(raw), "      # [payload]'s message types"), strings.Index(string(raw), "      # [button]")
	s.Require().True(kindsStart >= 0 && kindsEnd > kindsStart)
	older := strings.NewReplacer("\nrevision: 12\n", "\nrevision: 3\n", string(raw)[start:end], "",
		string(raw)[kindsStart:kindsEnd], "", "        placeholder: \"[video]\"\n", "", "        placeholder: \"[document]\"\n", "",
		string(raw)[tapStart:tapEnd+len(tap)], "", check, "").Replace(withoutOwners(s.T(), string(raw)))
	s.Require().NotContains(older, "\n  credential_check: ")
	s.Require().NotContains(older, "name: waba_id")
	s.Require().NotContains(older, "name: default_member_ids")
	s.Require().NotContains(older, "button.text")
	s.Require().NotContains(older, "placeholder:")
	return []byte(older)
}

// answersWith makes the test's agent answer with model.
func (s *WhatsAppChannelSuite) answersWith(model string) {
	s.config.Models.LLM = model
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
}

// cdn serves the files uploaded to the test's Stream Chat at the URL it answered for each
// (chattest: https://cdn.fake/<endpoint>/<name>), the latest of a name.
func (s *WhatsAppChannelSuite) cdn(r *http.Request) (*http.Response, error) {
	uploads := s.chat.Uploads()
	for i := len(uploads) - 1; i >= 0; i-- {
		if r.URL.Host == "cdn.fake" && r.URL.Path == "/"+uploads[i].Endpoint+"/"+uploads[i].Name {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(uploads[i].Data)), Request: r}, nil
		}
	}
	return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

// received is a text message shaped as the example in payload: to the business number, from
// the person, with text.body.
func (s *WhatsAppChannelSuite) received(unit, person, text string) []byte {
	return s.delivery(unit, s.text(person, text))
}

// delivery is one delivery of messages to the business number unit, shaped as the example
// in payload.
func (s *WhatsAppChannelSuite) delivery(unit string, messages ...map[string]any) []byte {
	raw, err := json.Marshal(map[string]any{
		"object": "whatsapp_business_account",
		"entry": []map[string]any{{
			"id": "102290129340398",
			"changes": []map[string]any{{
				"field": "messages",
				"value": map[string]any{
					"messaging_product": "whatsapp",
					"metadata":          map[string]any{"display_phone_number": "15550783881", "phone_number_id": unit},
					"contacts":          []map[string]any{{"profile": map[string]any{"name": "Sheena Nelson"}, "wa_id": messages[0]["from"]}},
					"messages":          messages,
				},
			}},
		}},
	})
	s.Require().NoError(err)
	return raw
}

// message is a message of kind from the person, with no body of its kind yet.
func (s *WhatsAppChannelSuite) message(person, kind string) map[string]any {
	return map[string]any{"from": person, "id": "wamid." + s.utils.uuid(), "timestamp": "1749416383", "type": kind}
}

// text is a text message, with text.body (payload).
func (s *WhatsAppChannelSuite) text(person, text string) map[string]any {
	message := s.message(person, "text")
	message["text"] = map[string]any{"body": text}
	return message
}

// photo is an image message with its caption, none when caption is empty, shaped as the
// example in image: caption, mime_type, sha256, id and url. The test's Graph serves a JPEG of
// its own under its id (photoBytes).
func (s *WhatsAppChannelSuite) photo(person, caption string) map[string]any {
	message := s.message(person, "image")
	id := s.digits()
	image := map[string]any{
		"mime_type": "image/jpeg", "sha256": "c3ludGhldGlj", "id": id,
		"url": "https://lookaside.fbsbx.com/whatsapp_business/attachments/?mid=" + s.digits(),
	}
	if caption != "" {
		image["caption"] = caption
	}
	message["image"] = image
	s.meta.serve(id, metaMedia{data: jpegOf(s.T())})
	return message
}

// photoBytes is the file the test's Graph serves for a photo message.
func (s *WhatsAppChannelSuite) photoBytes(photo map[string]any) []byte {
	return s.meta.file(photo["image"].(map[string]any)["id"].(string))
}

// jpegOf is a JPEG start with random bytes after it, one no other test's photo has: what the
// model gets is the photo this test sent.
func jpegOf(t *testing.T) []byte {
	tail := make([]byte, 16)
	if _, err := rand.Read(tail); err != nil {
		t.Fatal(err)
	}
	return append(append([]byte(nil), jpegStart...), tail...)
}

// wabaLine binds the test's agent to a second business number whose connection has a waba_id,
// the only kind of line that takes a tap on a template's button, and returns its
// phone_number_id.
func (s *WhatsAppChannelSuite) wabaLine() string {
	unit, connection := s.connectNumber(s.digits())
	s.config.Connectors[0].Connection.ConnectionID = connection
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	return unit
}

// tap is a tap on a quick-reply button with its payload and label, shaped as the example in
// Meta's button webhook reference (whatsapp.yaml, [button]): a reply to the template the
// context names.
func (s *WhatsAppChannelSuite) tap(person, payload, label string) map[string]any {
	message := s.message(person, "button")
	message["context"] = map[string]any{"from": "15550783881", "id": "wamid." + s.utils.uuid()}
	message["button"] = map[string]any{"payload": payload, "text": label}
	return message
}

// captioned is a message of kind (image, video or document) with its caption, shaped as the
// examples in image, video and document.
func (s *WhatsAppChannelSuite) captioned(person, kind, caption string) map[string]any {
	message := s.message(person, kind)
	mime := map[string]string{"image": "image/jpeg", "video": "video/mp4", "document": "application/pdf"}[kind]
	message[kind] = map[string]any{"caption": caption, "mime_type": mime, "sha256": "c3ludGhldGlj", "id": s.digits()}
	return message
}

func (s *WhatsAppChannelSuite) deliver(body []byte) int {
	return s.deliverSigned(body, s.secret)
}

// deliverSigned posts body to the app's events URL as Meta does (hooks): X-Hub-Signature-256,
// sha256= and the hex HMAC-SHA256 of the body under the App Secret.
func (s *WhatsAppChannelSuite) deliverSigned(body []byte, secret string) int {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	request, err := http.NewRequest(http.MethodPost, s.eventsURL("whatsapp", s.events), bytes.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// hangUp posts body to the app's events URL as deliverSigned does, and gives up after wait, as Meta does when the router
// is slow to answer.
func (s *WhatsAppChannelSuite) hangUp(body []byte, wait time.Duration) {
	mac := hmac.New(sha256.New, []byte(s.secret))
	mac.Write(body)
	request, err := http.NewRequest(http.MethodPost, s.eventsURL("whatsapp", s.events), bytes.NewReader(body))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	_, err = (&http.Client{Timeout: wait}).Do(request)
	s.Require().Error(err, "the router answered before Meta hung up")
}

// handshake is Meta's GET on an app's events URL.
func (s *WhatsAppChannelSuite) handshake(app string, query url.Values) (*http.Response, string) {
	return s.handshakeOn("whatsapp/"+app, query)
}

// handshakeOn is a GET with query on the provider app route <connector>/<app id>.
func (s *WhatsAppChannelSuite) handshakeOn(route string, query url.Values) (*http.Response, string) {
	response, err := http.Get(s.server.URL + providerAppEventsPath + route + "?" + query.Encode())
	s.Require().NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	return response, string(body)
}

// sealSigningSecretUnopenably replaces the signing secret of the test's app with bytes the
// sealer cannot open, as a changed key leaves it.
func (s *WhatsAppChannelSuite) sealSigningSecretUnopenably() {
	_, err := s.store.GlobalDB().NewRaw(`UPDATE connector_oauth_clients SET signing_secret_sealed = ? WHERE customer_id = ? AND connector_id = 'whatsapp'`,
		[]byte("not sealed by this router"), s.customerID()).Exec(context.Background())
	s.Require().NoError(err)
	_, _, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "whatsapp", s.events)
	s.Require().Error(err, "the secret no longer opens")
}

// digits is a fresh run of digits, the shape of Meta's ids.
func (s *WhatsAppChannelSuite) digits() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1e15))
	s.Require().NoError(err)
	return "1" + n.String()
}

// threadChannel is the thread channel the test's customer has for a person's number, once the
// bridge linked it.
func (s *WhatsAppChannelSuite) threadChannel(person string) string {
	var channel string
	s.Require().Eventually(func() bool {
		return s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT channel_id FROM channel_threads WHERE customer_id = ? AND connector_id = 'whatsapp' AND thread_key = ? AND closed_at IS NULL",
			s.customerID(), person).Scan(&channel) == nil
	}, settleFor, 10*time.Millisecond, "no thread channel for %s", person)
	return channel
}

// personOf is the Chat user the person of a thread channel writes as.
func (s *WhatsAppChannelSuite) personOf(channel string) string {
	thread, err := s.store.ChannelThreads.Get(context.Background(), channel)
	s.Require().NoError(err)
	return thread.PersonUserID()
}

// omniChannel is the id of the omni-channel the contact map gives a phone number, for the
// test's agent.
func (s *WhatsAppChannelSuite) omniChannel(number string) string {
	var cid string
	// The worker that writes the message opens its episode, after the delivery's answer.
	s.Require().Eventually(func() bool {
		return s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT conversation_id FROM contact_map WHERE customer_id = ? AND config_id = ? AND kind = 'phone' AND address = ?",
			s.customerID(), s.config.ID, number).Scan(&cid) == nil
	}, settleFor, 10*time.Millisecond, "no contact for %s", number)
	return strings.TrimPrefix(cid, "agent:")
}

// liveOptOuts counts the number's WhatsApp keyword opt-outs not revoked.
func (s *WhatsAppChannelSuite) liveOptOuts(number string) int {
	var count int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM opt_outs WHERE customer_id = ? AND recipient = ? AND channel = 'whatsapp' AND source = 'keyword' AND revoked_at IS NULL",
		s.customerID(), number).Scan(&count))
	return count
}

// episodes counts the test's customer's episode cards.
func (s *WhatsAppChannelSuite) episodes() int {
	var count int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM episodes WHERE customer_id = ?", s.customerID()).Scan(&count))
	return count
}

// nothingLinked fails when the test's customer has a thread channel by the time a drop shows.
func (s *WhatsAppChannelSuite) nothingLinked() {
	s.Never(func() bool {
		var count int
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT count(*) FROM channel_threads WHERE customer_id = ?", s.customerID()).Scan(&count))
		return count > 0
	}, dropped, 20*time.Millisecond)
}

// written waits until a channel holds count messages, written off the request, and returns
// them.
func (s *WhatsAppChannelSuite) written(channel string, count int) []map[string]any {
	s.Require().Eventually(func() bool { return len(s.personal(channel)) >= count }, settleFor, 10*time.Millisecond,
		"%s holds %d messages, not %d", channel, len(s.personal(channel)), count)
	return s.personal(channel)
}

// streamDelivers delivers the message.new Stream Chat sends for the index-th message of a
// thread channel, shaped as Stream sends it, signed with the app's secret.
func (s *WhatsAppChannelSuite) streamDelivers(channel string, index int) int {
	data, _ := s.chat.Channel(channel)
	payload, err := json.Marshal(map[string]any{
		"type": "message.new", "cid": "agent:" + channel, "channel_id": channel, "channel_type": "agent",
		"channel_custom": data["custom"],
		"message":        s.chat.Delivered(channel)[index],
	})
	s.Require().NoError(err)
	return s.signedly("/v1/chat/hooks/stream", string(payload))
}

// took waits until the test's Meta took count messages, and returns them.
func (s *WhatsAppChannelSuite) took(count int) []metaMessage {
	s.Require().Eventually(func() bool { return len(s.meta.sent()) >= count }, settleFor, 10*time.Millisecond,
		"Meta took %d messages, not %d", len(s.meta.sent()), count)
	return s.meta.sent()
}

// fakeMeta takes messages as the Cloud API's send endpoint does (send): POST
// /v25.0/{phone number id}/messages, a bearer access token, and a text message body. It
// answers 200 with the message's id.
type fakeMeta struct {
	server *httptest.Server
	// authorization is the header the test's own number sends with. A send with another
	// test's is a reply an earlier test's turn finished late (the inbound worker answers every
	// message it writes), which the harness waits for (turnsEnded): it fails the test.
	authorization string
	t             *testing.T

	mu       sync.Mutex
	messages []metaMessage
	// media is what the test's Graph serves for each media id, and gets the GETs it was sent.
	media map[string]metaMedia
	gets  []metaGet
	// templates are the pages of templates the test's Graph lists for each WABA id, and
	// templateReads the query of each read of them. pagingHost is the host each page's
	// paging.next names, graph.facebook.com when empty.
	templates     map[string][][]map[string]any
	templateReads []url.Values
	pagingHost    string
	// pagingToken, when set, is the access_token each page's paging.next carries, as Graph's link
	// carries a token sent in the query. A read of page dropFrom or later, when it is not zero, has
	// its connection closed with no answer.
	pagingToken string
	dropFrom    int
	// refusal, when set, is how the test's Graph answers a template's send: the message is not
	// taken. textRefusal is the same for a text message. readRefusal, when set, is how it answers
	// a read of the templates.
	refusal, textRefusal, readRefusal *metaRefusal
	// textRefusalOf, when set, limits textRefusal to a text whose body contains it.
	textRefusalOf string
	// holdReads, when set, keeps each read of the templates waiting until it is closed or the
	// reader gives up, as a Graph that does not answer.
	holdReads chan struct{}
	// readDelay, when set, is how long each read of the templates waits before it is answered, as a
	// Graph that is slow but answers.
	readDelay time.Duration
	// refuseOnce, when set, refuses the next template send as refusal does, and is then cleared.
	refuseOnce *metaRefusal
	// lostAnswers is how many of the next template sends the fake takes but answers 200 with no
	// message id, as a send whose answer from Meta was lost.
	lostAnswers int
	// dropAnswers is how many of the next template sends the fake takes but then closes the
	// connection on, as a send whose answer never arrived.
	dropAnswers int
	// held, when set, keeps the answer to each template send the fake takes until it is closed,
	// as a send Meta is slow to answer.
	held chan struct{}
	// heldTexts is the same for each text send: its answer waits until it is closed, or the sender gives up, as a Graph that
	// does not answer a confirmation.
	heldTexts chan struct{}
	// tag makes the ids this fake gives messages other than templates its own (sentID), since
	// the router keeps them in one table for every test.
	tag string
}

// metaRefusal is an answer in which Meta refuses a send: its status and body, and its
// WWW-Authenticate challenge when not empty.
type metaRefusal struct {
	status    int
	body      string
	challenge string
}

// metaMedia is one photo the fake's Graph serves (media): its lookup, GET /v25.0/{media id},
// answers lookup, 200 when zero, with file as its url, lookaside's for the id when empty and
// none when "-", and pad bytes more; the file's GET answers status, 200 when zero, with data,
// or with stall answers nothing until the bridge gives up on it. mime is the MIME type the
// test's webhook says the file has, image/jpeg when empty.
type metaMedia struct {
	data                []byte
	file, mime          string
	lookup, status, pad int
	stall               bool
}

// metaGet is one GET the fake was sent: the host it named, its path, and whether it carried
// the test's own token.
type metaGet struct {
	host, path string
	authorized bool
}

// serve makes the fake's Graph serve media under id.
func (f *fakeMeta) serve(id string, media metaMedia) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.media[id] = media
}

// file is the data the fake serves under id.
func (f *fakeMeta) file(id string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.media[id].data
}

// got is every GET the fake was sent, in order.
func (f *fakeMeta) got() []metaGet {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]metaGet(nil), f.gets...)
}

// lookup answers GET /v25.0/{media id} as Graph does (media, «Get media URL»), to the test's
// token only: a JSON object with the file's url.
func (f *fakeMeta) lookup(w http.ResponseWriter, r *http.Request) {
	media, authorized := f.saw(r, r.PathValue("media"))
	switch {
	case !authorized:
		w.WriteHeader(http.StatusUnauthorized)
		return
	case media.data == nil && media.lookup == 0:
		media.lookup = http.StatusNotFound
	}
	answer := map[string]any{"messaging_product": "whatsapp", "mime_type": "image/jpeg", "sha256": "c3ludGhldGlj",
		"file_size": len(media.data), "id": r.PathValue("media"), "pad": strings.Repeat("x", media.pad)}
	switch media.file {
	case "":
		answer["url"] = "https://lookaside.fbsbx.com/whatsapp_business/attachments/?mid=" + r.PathValue("media") + "&ext=1&hash=synthetic"
	case "-":
	default:
		answer["url"] = media.file
	}
	// A failed lookup answers the file's url all the same: only its status says it failed.
	w.Header().Set("Content-Type", "application/json")
	if media.lookup != 0 {
		w.WriteHeader(media.lookup)
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// download answers the GET of a file's url as lookaside.fbsbx.com does (media, «Download
// media»): its bytes to the test's token, 401 without it, as Meta answered in a probe.
func (f *fakeMeta) download(w http.ResponseWriter, r *http.Request) {
	media, authorized := f.saw(r, r.URL.Query().Get("mid"))
	if !authorized {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if media.stall {
		<-r.Context().Done()
		return
	}
	// A failed download answers the file all the same: only its status says it failed.
	w.Header().Set("Content-Type", "image/jpeg")
	if media.status != 0 {
		w.WriteHeader(media.status)
	}
	_, _ = w.Write(media.data)
}

// saw records a GET and is the media of id, and whether the GET carried the test's token.
func (f *fakeMeta) saw(r *http.Request, id string) (metaMedia, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	authorized := r.Header.Get("Authorization") == f.authorization
	f.gets = append(f.gets, metaGet{host: r.Host, path: r.URL.Path, authorized: authorized})
	return f.media[id], authorized
}

// metaMessage is one message the fake took.
type metaMessage struct {
	unit, to, kind, text string
	// template is the template object of a template message, as JSON.
	template string
	// authorization is the header it was sent with. Compare it with ==, never print it.
	authorization string
	// body is the JSON the fake was sent.
	body string
}

// withoutAuthorization is the message without its header and its body, to compare and print.
func (m metaMessage) withoutAuthorization() metaMessage {
	m.authorization, m.body = "", ""
	return m
}

// confirmTimeout is how long the test's bridge lets one delivery's confirmations take (channelBridgeOptions), not the
// production sendTimeout of 20 s.
const confirmTimeout = time.Second

// metaTokenPrefix starts the access token of every test's number: the bearer header of a send
// tells whose test it came from.
const metaTokenPrefix = "synthetic-meta-token-"

func newFakeMeta(t *testing.T) *fakeMeta {
	meta := &fakeMeta{t: t, media: map[string]metaMedia{}, templates: map[string][][]map[string]any{}, tag: uuid.NewString()}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v25.0/{unit}/messages", meta.send)
	mux.HandleFunc("GET /v25.0/{waba}/message_templates", meta.listTemplates)
	mux.HandleFunc("GET /v25.0/{media}", meta.lookup)
	// Every host the bridge dials reaches this server (channelProvider), so a file on another
	// host is served here too, and recorded.
	mux.HandleFunc("GET /whatsapp_business/attachments/", meta.download)
	meta.server = httptest.NewTLSServer(mux)
	t.Cleanup(meta.server.Close)
	return meta
}

func (f *fakeMeta) send(w http.ResponseWriter, r *http.Request) {
	var sent struct {
		MessagingProduct string `json:"messaging_product"`
		RecipientType    string `json:"recipient_type"`
		To               string `json:"to"`
		Type             string `json:"type"`
		Text             struct {
			Body string `json:"body"`
		} `json:"text"`
		Template json.RawMessage `json:"template"`
		// Status is "read" on a read receipt, which names a message and no recipient
		// (https://developers.facebook.com/documentation/business-messaging/whatsapp/typing-indicators).
		Status string `json:"status"`
	}
	body, err := io.ReadAll(r.Body)
	// [send] posts the body with «-H 'Content-Type: application/json'».
	if err != nil || json.Unmarshal(body, &sent) != nil || sent.MessagingProduct != "whatsapp" ||
		(sent.Status != "read" && (sent.RecipientType != "individual" || sent.To == "")) || r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if sent.Status == "read" {
		sent.Type = "read"
	}
	f.mu.Lock()
	header := r.Header.Get("Authorization")
	if strings.HasPrefix(header, "Bearer "+metaTokenPrefix) && header != f.authorization {
		f.t.Errorf("Meta took a send with another test's token: a reply outlived its test")
	}
	refusal := f.refusal
	if sent.Type != "template" {
		refusal = f.textRefusal
		if f.textRefusalOf != "" && !strings.Contains(sent.Text.Body, f.textRefusalOf) {
			refusal = nil
		}
	} else if f.refuseOnce != nil {
		refusal, f.refuseOnce = f.refuseOnce, nil
	}
	if refusal != nil {
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if refusal.challenge != "" {
			w.Header().Set("WWW-Authenticate", refusal.challenge)
		}
		w.WriteHeader(refusal.status)
		_, _ = w.Write([]byte(refusal.body))
		return
	}
	f.messages = append(f.messages, metaMessage{unit: r.PathValue("unit"), to: sent.To, kind: sent.Type, text: sent.Text.Body,
		template: string(sent.Template), authorization: header, body: string(body)})
	// A template's id is the same each time; any other message's is its own, so a staff message
	// is found by its id.
	id := "wamid.sent"
	if sent.Type != "template" {
		id = f.sentID(len(f.messages))
	}
	lost := sent.Type == "template" && f.lostAnswers > 0
	if lost {
		f.lostAnswers--
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if lost {
		_, _ = w.Write([]byte(`{"messaging_product": "whatsapp"}`))
		return
	}
	f.mu.Lock()
	drop := sent.Type == "template" && f.dropAnswers > 0
	if drop {
		f.dropAnswers--
	}
	held := f.held
	if sent.Type != "template" {
		held = f.heldTexts
	}
	f.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-r.Context().Done():
			return
		}
	}
	if drop {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"messaging_product": "whatsapp",
		"contacts":          []map[string]any{{"input": sent.To, "wa_id": sent.To}},
		"messages":          []map[string]any{{"id": id}},
	})
}

// sentID is the id the fake gives the count-th message it took, counted from 1, when it is not
// a template.
func (f *fakeMeta) sentID(count int) string {
	return fmt.Sprintf("wamid.%s-%d", f.tag, count)
}

// listTemplates answers GET /v25.0/{waba}/message_templates as Graph does
// (https://developers.facebook.com/docs/graph-api/reference/whats-app-business-account/message_templates/),
// to the test's token only: the page the query's after names, the first when none, with a
// paging.next to the page after it, if there is one (https://developers.facebook.com/docs/graph-api/results).
// It filters nothing, so a test lists what Meta's name filter would answer.
func (f *fakeMeta) listTemplates(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	authorized := r.Header.Get("Authorization") == f.authorization
	f.templateReads = append(f.templateReads, r.URL.Query())
	pages, host, refusal, hold := f.templates[r.PathValue("waba")], cmp.Or(f.pagingHost, "graph.facebook.com"), f.readRefusal, f.holdReads
	token, dropFrom, delay := f.pagingToken, f.dropFrom, f.readDelay
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if !authorized {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if refusal != nil {
		w.Header().Set("Content-Type", "application/json")
		if refusal.challenge != "" {
			w.Header().Set("WWW-Authenticate", refusal.challenge)
		}
		w.WriteHeader(refusal.status)
		_, _ = w.Write([]byte(refusal.body))
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("after"))
	if dropFrom > 0 && page >= dropFrom {
		connection, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = connection.Close()
		}
		return
	}
	answer := map[string]any{"data": []map[string]any{}}
	if page < len(pages) {
		answer["data"] = pages[page]
	}
	if page+1 < len(pages) {
		next := url.Values{"after": {strconv.Itoa(page + 1)}}
		if token != "" {
			next.Set("access_token", token)
		}
		answer["paging"] = map[string]any{"next": "https://" + host + r.URL.Path + "?" + next.Encode()}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// reads is the query of every read of the templates, in order.
func (f *fakeMeta) reads() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.templateReads)
}

func (f *fakeMeta) sent() []metaMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]metaMessage(nil), f.messages...)
}

// texts are the texts of messages, in order.
func texts(messages []map[string]any) []string {
	var found []string
	for _, message := range messages {
		text, _ := message["text"].(string)
		found = append(found, text)
	}
	return found
}

// Defect: ChatBridge was a deployment switch, while Chat turns it on per app
// (chat.bridge_router_grpc), so an app with it off got bridge channels nobody answers in. An app
// without the bridge channel type keeps new WhatsApp threads in agent channels.
func (s *WhatsAppChannelSuite) TestAnAppWithoutTheBridgeTypeGetsAnAgentChannel() {
	bound, err := s.stream.ForApp(context.Background(), s.customerID(), 1)
	s.Require().NoError(err)
	key := bound.Identity.APIKey
	app := s.chat.AppFor(key)
	s.T().Cleanup(func() { s.chat.SetAppFor(key, app) })
	without := app
	without.ChannelTypes = maps.Clone(app.ChannelTypes)
	delete(without.ChannelTypes, store.BridgeChannelType)
	s.chat.SetAppFor(key, without)
	// A bridge of its own, whose Stream clients have not kept what the app held before.
	options := s.channelBridgeOptions(slog.New(slog.DiscardHandler))
	options.Stream = streamapp.NewClients(s.apps, streamapp.ClientsOptions{})
	fresh, err := channelbridge.New(options)
	s.Require().NoError(err)
	s.serveWith(fresh)
	person := s.digits()

	s.Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "hello")))

	thread, err := s.store.ChannelThreads.Get(context.Background(), s.threadChannel(person))
	s.Require().NoError(err)
	s.Equal(streamapp.AgentChannelType+":"+thread.ChannelID, thread.CID())
	s.took(1) // the agent's answer, sent before the test ends
}

// Catches a bridge type a client could forge (TypeUnsafe) taken as one the app has: the thread
// would get a bridge channel the agent refuses to keep, and the person would get no answer. An app
// whose bridge type is unsafe keeps new WhatsApp threads in agent channels.
func (s *WhatsAppChannelSuite) TestAnAppWhoseBridgeTypeIsUnsafeGetsAnAgentChannel() {
	bound, err := s.stream.ForApp(context.Background(), s.customerID(), 1)
	s.Require().NoError(err)
	key := bound.Identity.APIKey
	app := s.chat.AppFor(key)
	s.T().Cleanup(func() { s.chat.SetAppFor(key, app) })
	unsafe := app
	unsafe.ChannelTypes = maps.Clone(app.ChannelTypes)
	unsafe.ChannelTypes[store.BridgeChannelType] = map[string][]string{"user": {"read-channel"}}
	s.chat.SetAppFor(key, unsafe)
	options := s.channelBridgeOptions(slog.New(slog.DiscardHandler))
	options.Stream = streamapp.NewClients(s.apps, streamapp.ClientsOptions{})
	fresh, err := channelbridge.New(options)
	s.Require().NoError(err)
	s.serveWith(fresh)
	person := s.digits()

	s.Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "hello")))

	thread, err := s.store.ChannelThreads.Get(context.Background(), s.threadChannel(person))
	s.Require().NoError(err)
	s.Equal(streamapp.AgentChannelType+":"+thread.ChannelID, thread.CID())
	s.took(1) // the agent's answer, sent before the test ends
}

// Defect: every inbound message asked Stream which channel types its app has, so a failed
// GetApp answered 500 for a minute for every person of the app. A thread linked already keeps its
// channel's type, and its messages are taken while Stream fails.
func (s *WhatsAppChannelSuite) TestALinkedThreadsMessageIsTakenWhileStreamCannotSayTheTypes() {
	person := s.digits()
	s.Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "hello")))
	s.settled()
	linked := s.threadChannel(person)
	s.Require().NotEmpty(linked)

	options := s.channelBridgeOptions(slog.New(slog.DiscardHandler))
	options.Stream = streamapp.NewClients(s.apps, streamapp.ClientsOptions{})
	fresh, err := channelbridge.New(options)
	s.Require().NoError(err)
	s.serveWith(fresh)

	s.chat.Fail(http.MethodGet, "/api/v2/app")
	s.T().Cleanup(func() { s.chat.Heal(http.MethodGet, "/api/v2/app") })

	s.Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "one more thing")), "taken while Stream's GetApp fails")
	s.chat.Heal(http.MethodGet, "/api/v2/app")
	s.took(2) // the reply to it leaves before the next test's provider is in place
}

// Catches a new WhatsApp thread written into a bridge channel on a deployment without ChatBridge
// (chat.bridge_addr): nothing there creates that channel type or sends its staff events, so an
// app without a safe bridge type would stop being answered. The thread stays in an agent channel.
func (s *WhatsAppChannelSuite) TestWithoutChatBridgeANewWhatsAppThreadIsAnAgentChannel() {
	options := s.channelBridgeOptions(slog.New(slog.DiscardHandler))
	options.ChatBridge = false
	without, err := channelbridge.New(options)
	s.Require().NoError(err)
	s.serveWith(without)
	person := s.digits()

	s.Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "hello")))

	thread, err := s.store.ChannelThreads.Get(context.Background(), s.threadChannel(person))
	s.Require().NoError(err)
	s.Equal(streamapp.AgentChannelType+":"+thread.ChannelID, thread.CID())
}

// serveWith starts bridge and serves the test's provider events with it until the test ends.
// Why: once bridge is closed only the suite's worker can take a message still queued, and that
// worker may be asleep for up to inboundLease (a minute), past the harness's wait at the test's
// end (turnsEnded). So bridge closes only once the test's messages are done.
func (s *WhatsAppChannelSuite) serveWith(bridge *channelbridge.Bridge) {
	bridge.Start(context.Background(), s.router.AnswerQueued)
	kept := s.router.channelBridge
	s.router.channelBridge = bridge
	s.T().Cleanup(func() {
		s.Eventually(func() bool {
			return s.inboundRows(store.ChannelInboundQueued) == 0 && bridge.Replying() == 0
		}, settleFor, 10*time.Millisecond, "a message or reply of the test's own bridge still runs")
		s.router.channelBridge = kept
		bridge.Close()
	})
}
