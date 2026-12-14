//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// confirmationTemplate is the test WABA's template with three body variables and a text header
// with none (whatsapptemplate's testdata/test_waba.json).
var confirmationTemplate = store.WhatsAppTemplate{Name: "jaspers_market_order_confirmation_v1", Language: "en_US"}

// orderCall is a send_whatsapp_template call for confirmationTemplate with variables.
func orderCall(variables map[string]string) string {
	raw, err := json.Marshal(map[string]any{"name": confirmationTemplate.Name, "language": confirmationTemplate.Language, "variables": variables})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// templateLine connects a second business number of the test's customer with waba, when not
// empty, binds the test's agent to it with templates, and has the agent answer with the
// scheduling model, whose tool calls the test queues. It returns the number's phone_number_id.
func (s *WhatsAppChannelSuite) templateLine(waba string, templates ...store.WhatsAppTemplate) string {
	unit, connection := s.connectNumber(waba)
	s.config.Connectors[0].Connection.ConnectionID = connection
	s.config.Connectors[0].Templates = templates
	s.schedulingModelOn(&s.config)
	return unit
}

// connectNumber connects a new business number of the test's customer with waba, when not
// empty, and returns its phone_number_id and the connection's id.
func (s *WhatsAppChannelSuite) connectNumber(waba string) (unit, connection string) {
	unit = s.digits()
	inputs := []string{"phone_number_id", unit}
	if waba != "" {
		inputs = append(inputs, "waba_id", waba)
	}
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned("whatsapp", inputs...), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		map[string]any{"expected_revision": created.Revision, "values": map[string]string{bearer.SuppliedToken: s.token}}, &created))
	return unit, created.ID
}

// testWABATemplates are the templates of the test WABA, as Meta listed them.
func (s *WhatsAppChannelSuite) testWABATemplates() []map[string]any {
	raw, err := os.ReadFile("../channelbridge/whatsapptemplate/testdata/test_waba.json")
	s.Require().NoError(err)
	var answer struct {
		Data []map[string]any `json:"data"`
	}
	s.Require().NoError(json.Unmarshal(raw, &answer))
	return answer.Data
}

// templateTurn has person write to the number unit and waits until the agent's reply ends the
// turn, after any template the turn sent: count messages in all reach the test's Meta.
func (s *WhatsAppChannelSuite) templateTurn(unit, person string, count int) string {
	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Please confirm my order")))
	channel := s.threadChannel(person)
	s.written(channel, 1)
	s.took(count)
	s.threadTurnIsFree(channel)
	return channel
}

// templatesSent are the template messages the test's Meta took.
func (s *WhatsAppChannelSuite) templatesSent() []metaMessage {
	var templates []metaMessage
	for _, message := range s.meta.sent() {
		if message.kind == "template" {
			templates = append(templates, message.withoutAuthorization())
		}
	}
	return templates
}

// The tool reads the template by name and language with the line's token, fills its three body
// variables and sends it to the person's number in E.164 from the line's number. The model is
// told the id Meta gave the message.
func (s *WhatsAppChannelSuite) TestTheAgentSendsAnApprovedTemplateWithItsVariables() {
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, person, 2)

	sent := s.templatesSent()
	s.Require().Len(sent, 1)
	s.Equal(unit, sent[0].unit)
	s.Equal("+"+person, sent[0].to)
	s.JSONEq(`{"name": "jaspers_market_order_confirmation_v1", "language": {"code": "en_US"}, "components": [
		{"type": "body", "parameters": [{"type": "text", "text": "Kanat"}, {"type": "text", "text": "1234"}, {"type": "text", "text": "tomorrow"}]}]}`,
		sent[0].template)
	s.Equal([]url.Values{confirmationRead, confirmationRead}, s.meta.reads(), "the tool's description and the send each read the template")
	s.toldTheModel(`"message_id":"wamid.sent"`)
}

// anotherTemplate is what the model is told when a turn asks for a second template.
const anotherTemplate = "this turn can send no more templates: do not try again until the person writes"

// Three calls for the template in one round, which run at the same time, send it once, and the
// model is told the others were refused. Defect caught: each call checking for a template before
// any of them is marked, so all three go out and Meta bills each.
func (s *WhatsAppChannelSuite) TestTemplatesAskedForInOneRoundGoOutOnce() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	call := orderCall(orderVariables)
	s.schedulingScript.plan(
		llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: call},
		llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: call},
		llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: call})

	s.templateTurn(unit, "16505551234", 2)

	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond, "the template and the reply")
	s.Len(s.templatesSent(), 1)
	s.toldTheModel(anotherTemplate)
}

// A template asked for in a later round of the turn, with other values, is refused once the first
// went out. Defect caught: only calls of the same round, or the same exact call, held to one.
func (s *WhatsAppChannelSuite) TestATemplateAskedForInALaterRoundOfTheTurnIsRefused() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.schedulingScript.planRound(llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template",
		Arguments: orderCall(map[string]string{"1": "Sam", "2": "5678", "3": "today"})})

	s.templateTurn(unit, "16505551234", 2)

	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond, "the template and the reply")
	sent := s.templatesSent()
	s.Require().Len(sent, 1)
	s.Contains(sent[0].template, orderVariables["1"], "the first call's template went out")
	s.toldTheModel(anotherTemplate)
}

// The person's next message starts a new turn, which may send a template again. Defect caught: the
// limit kept for the whole session, so the agent can never send a second template to the person.
func (s *WhatsAppChannelSuite) TestTheNextTurnMaySendATemplateAgain() {
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	channel := s.templateTurn(unit, person, 2)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Please send it once more")))
	s.took(4)
	s.threadTurnIsFree(channel)

	s.Len(s.templatesSent(), 2)
}

// loseTheNextAnswer has the test's Meta take the next template but answer with no message id, so
// the bridge cannot tell whether the template went out.
func (s *WhatsAppChannelSuite) loseTheNextAnswer() {
	s.meta.mu.Lock()
	defer s.meta.mu.Unlock()
	s.meta.lostAnswers = 1
}

// A template whose answer from Meta was lost is not sent again in a later round of the turn: Meta
// may have sent and billed it. Defect caught: no mark after a send with an unknown outcome, so the
// model's retry sends a second template.
func (s *WhatsAppChannelSuite) TestATemplateWhoseAnswerWasLostIsNotSentAgainInALaterRound() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.loseTheNextAnswer()
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.schedulingScript.planRound(llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: orderCall(orderVariables)})

	s.templateTurn(unit, "16505551234", 2)

	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond, "the template and the reply")
	s.Len(s.templatesSent(), 1)
	s.toldTheModel(anotherTemplate)
}

// A template whose connection dropped after the POST is not sent again in a later round: Meta may
// have taken and billed it. Defect caught: a transport error of the POST counted as "not sent", so
// the model's retry sends a second template.
func (s *WhatsAppChannelSuite) TestATemplateWhoseConnectionDroppedIsNotSentAgainInALaterRound() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.mu.Lock()
	s.meta.dropAnswers = 1
	s.meta.mu.Unlock()
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.schedulingScript.planRound(llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: orderCall(orderVariables)})

	s.templateTurn(unit, "16505551234", 2)

	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond, "the template and the reply")
	s.Len(s.templatesSent(), 1)
	s.toldTheModel(anotherTemplate)
}

// A call that waited in the same round for a send whose answer was lost sends nothing. Defect
// caught: the waiting call finding no mark and sending a second template at once.
func (s *WhatsAppChannelSuite) TestATemplateWhoseAnswerWasLostIsNotSentAgainByACallOfTheSameRound() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.loseTheNextAnswer()
	call := orderCall(orderVariables)
	s.schedulingScript.plan(
		llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: call},
		llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: call})

	s.templateTurn(unit, "16505551234", 2)

	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond, "the template and the reply")
	s.Len(s.templatesSent(), 1)
	s.toldTheModel(anotherTemplate)
}

// A template Meta refused with an error code was not sent, so a later round of the turn may send
// it. Defect caught: Meta's refusal counted as a template that may have gone out.
func (s *WhatsAppChannelSuite) TestATemplateMetaRefusedMayBeSentInALaterRound() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.refuseOnce = &metaRefusal{status: http.StatusServiceUnavailable, body: `{"error": {"message": "synthetic outage", "code": 131016}}`}
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.schedulingScript.planRound(llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template", Arguments: orderCall(orderVariables)})

	s.templateTurn(unit, "16505551234", 2)

	s.Len(s.templatesSent(), 1)
	s.toldTheModel("try again in a few minutes")
}

// A call with two of the template's three variables sends nothing, and the model is told which
// one to give.
func (s *WhatsAppChannelSuite) TestACallMissingAVariableSendsNothingAndNamesIt() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("give a value for {{3}}")
	s.Empty(s.templatesSent())
}

// A value that makes the body longer than Meta's 1024 characters is refused before the send, and
// the model is told which value to shorten. Defect caught: the send goes to Meta, whose refusal the
// model hears as a cause it cannot fix.
func (s *WhatsAppChannelSuite) TestACallWithATooLongValueSendsNothingAndNamesIt() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": strings.Repeat("a", 1100), "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("WhatsApp allows: shorten {{1}}")
	s.Empty(s.templatesSent())
}

// A marketing template the line lists is read from Meta and then refused: nothing is sent, and the
// model is told to use a utility template. Defect caught: the bridge sends marketing templates, whose
// refusals arrive only in a status webhook it does not read, so the run counts as delivered.
func (s *WhatsAppChannelSuite) TestAMarketingTemplateSendsNothingAndAsksForAUtilityOne() {
	waba := s.digits()
	marketing := store.WhatsAppTemplate{Name: "jaspers_market_plain_text_v1", Language: "en_US"}
	unit := s.templateLine(waba, marketing)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", `{"name": "jaspers_market_plain_text_v1", "language": "en_US"}`)

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("is a marketing template: use a utility template")
	s.Empty(s.templatesSent())
}

// A code the bridge once answered with a bare number now tells the model what to do. Defect caught:
// the model retrying other templates after Meta limited the phone number for spam.
func (s *WhatsAppChannelSuite) TestASpamLimitTellsTheModelToSendNoMoreTemplates() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.refusal = &metaRefusal{status: http.StatusBadRequest,
		body: `{"error": {"message": "(#131048) synthetic meta text", "type": "OAuthException", "code": 131048}}`}
	s.planTool("send_whatsapp_template", orderCall(orderVariables))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("flagged as spam: do not send another template")
	s.Empty(s.templatesSent())
}

// A template the line's binding does not list is refused before Meta is asked about it, even
// one the account has.
func (s *WhatsAppChannelSuite) TestATemplateTheLineDoesNotListIsRefusedBeforeMeta() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", `{"name": "hello_world", "language": "en_US"}`)

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("this template is not allowed on this line")
	s.Equal([]url.Values{confirmationRead}, s.meta.reads(), "only the tool's description read the listed template")
	s.Empty(s.templatesSent())
}

// The same template in another language than the one listed is not allowed either.
func (s *WhatsAppChannelSuite) TestATemplateInALanguageTheLineDoesNotListIsRefused() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.planTool("send_whatsapp_template", `{"name": "jaspers_market_order_confirmation_v1", "language": "en_GB", "variables": {"1": "a", "2": "b", "3": "c"}}`)

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("this template is not allowed on this line")
	s.Equal([]url.Values{confirmationRead}, s.meta.reads(), "only the tool's description read the listed template")
}

// Meta's name filter also answers the templates whose names only contain the name, so the
// template asked for can be on a later page: the tool follows paging.next to it.
func (s *WhatsAppChannelSuite) TestATemplatePastTheFirstPageIsFound() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	var wanted, others []map[string]any
	for _, template := range s.testWABATemplates() {
		if template["name"] == confirmationTemplate.Name {
			wanted = append(wanted, template)
		} else {
			others = append(others, template)
		}
	}
	s.meta.templates[waba] = [][]map[string]any{others[:2], others[2:], wanted}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 2)

	s.Len(s.templatesSent(), 1)
	s.Len(s.meta.reads(), 6, "the tool's description and the send each read three pages")
	s.Equal("2", s.meta.reads()[5].Get("after"))
}

// A template on no page is refused as not existing on the account, after the last page.
func (s *WhatsAppChannelSuite) TestATemplateOnNoPageIsRefusedAsMissing() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()[:1], s.testWABATemplates()[:1]}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("does not exist on this WhatsApp account")
	s.Len(s.meta.reads(), 4, "the tool's description and the send each read both pages")
	s.Empty(s.templatesSent())
}

// A paging.next on another host is not followed, since the line's token would go with it.
func (s *WhatsAppChannelSuite) TestAPageOnAnotherHostIsNotFollowed() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()[:1], s.testWABATemplates()}
	s.meta.pagingHost = "graph.facebook.com.example"
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("the tool failed")
	s.Len(s.meta.reads(), 2, "the tool's description and the send each read the first page only")
	s.Empty(s.templatesSent())
}

// A token in Meta's paging.next is not sent back with the next page, and a later page whose
// connection is reset leaves the token in no log line and no text the model reads. Defect caught:
// the error of page 2 names its URL with the line's token, and the tool's failure takes it to the
// router's log.
func (s *WhatsAppChannelSuite) TestATokenInAPagingLinkIsNotSentAndNotTold() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()[:1], s.testWABATemplates()}
	s.meta.pagingToken, s.meta.dropFrom = s.token, 1
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("the tool failed")
	s.Empty(s.templatesSent())
	reads := s.meta.reads()
	s.Require().Greater(len(reads), 2, "the tool's description and the send each asked for page 2")
	for _, read := range reads {
		s.False(read.Has("access_token"), "a read sent the token in its query: %v", read)
	}
	s.NotContains(s.logged.String(), s.token)
	s.False(s.heardAny(s.token))
}

// Meta refuses a token that does not work with HTTP 401 and code 190 (a probe of v25.0 with a
// made-up token on December 3, 2026), and a read refused so moves the connection to
// needs_reauthorization, as a send does. The transport moves the connection on a 401 by itself,
// so this holds without the read's own check; the next test covers that check.
func (s *WhatsAppChannelSuite) TestAReadMetaRefusesForItsTokenMovesTheConnection() {
	s.refusedRead(&metaRefusal{status: http.StatusUnauthorized, challenge: `OAuth "Facebook Platform" "invalid_token" "synthetic"`,
		body: `{"error": {"message": "synthetic", "type": "OAuthException", "code": 190}}`})
}

// A refusal only the scheme reads, a 403 that asks for a scope the grant lacks, moves the
// connection too. The transport does not end a grant on a 403. Defect caught: the read ignores
// the refusal that postTemplate hands to the resolver, so the line keeps showing connected.
func (s *WhatsAppChannelSuite) TestAReadRefusedForAScopeMovesTheConnection() {
	s.refusedRead(&metaRefusal{status: http.StatusForbidden, challenge: `Bearer error="insufficient_scope", scope="whatsapp_business_management"`,
		body: `{"error": {"message": "synthetic", "type": "OAuthException", "code": 200}}`})
}

// A send Meta refuses for a scope the grant lacks moves the connection, as a refused read does.
// Defect caught: the send's answer not handed to the resolver, so the line keeps showing connected
// while Meta refuses each template.
func (s *WhatsAppChannelSuite) TestASendRefusedForAScopeMovesTheConnection() {
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.refusal = &metaRefusal{status: http.StatusForbidden, challenge: `Bearer error="insufficient_scope", scope="whatsapp_business_messaging"`,
		body: `{"error": {"message": "synthetic", "type": "OAuthException", "code": 200}}`}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Please confirm my order")))

	connection := s.config.Connectors[0].Connection.ConnectionID
	s.Require().Eventually(func() bool {
		stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), connection)
		return err == nil && stored.Status == store.ConnectionNeedsReauthorization
	}, settleFor, 10*time.Millisecond)
	s.threadTurnIsFree(s.threadChannel(person))
	s.Empty(s.templatesSent())
}

// refusedRead has Meta refuse every read of the templates with refusal, and waits until a turn
// that sends a template has moved the line's connection to needs_reauthorization.
func (s *WhatsAppChannelSuite) refusedRead(refusal *metaRefusal) {
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.readRefusal = refusal
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Please confirm my order")))

	connection := s.config.Connectors[0].Connection.ConnectionID
	s.Require().Eventually(func() bool {
		stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), connection)
		return err == nil && stored.Status == store.ConnectionNeedsReauthorization
	}, settleFor, 10*time.Millisecond)
	s.threadTurnIsFree(s.threadChannel(person))
	s.Empty(s.templatesSent())
}

// A reply reads its connection's definition once, and the connector's latest one for the
// reply's flags. Defect caught: the window check and the send each read the connection and its
// definition, two more store reads for every WhatsApp reply.
func (s *WhatsAppChannelSuite) TestAReplyReadsItsConnectionsDefinitionOnce() {
	person := "16505551234"
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "Is it open on Sunday?")))
	s.took(1)
	channel := s.threadChannel(person)
	s.threadTurnIsFree(channel)
	bridge, built := s.bridge.(*channelbridge.Bridge)
	s.Require().True(built)
	connector := "whatsapp"
	before := s.definitionReads.reads.Load()
	s.definitionReads.connector.Store(&connector)

	err := bridge.Send(conversation.FinishedReply{Customer: s.customerID(), CID: chatlog.ChannelType + ":" + channel,
		MessageID: s.utils.uuid(), Text: "Yes, from 10 to 4."})
	s.definitionReads.connector.Store(nil)

	s.Require().NoError(err)
	s.took(2)
	s.Equal(int64(2), s.definitionReads.reads.Load()-before)
}

// Meta's refusal of a send reaches the model as the text for its code. The log gets Meta's code,
// error_subcode and fbtrace_id, and neither the log nor the model gets Meta's message or details.
func (s *WhatsAppChannelSuite) TestMetasRefusalIsToldByItsCodeAndLoggedWithoutItsMessage() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.refusal = &metaRefusal{status: http.StatusBadRequest,
		body: `{"error": {"message": "(#132000) synthetic meta text", "type": "OAuthException", "code": 132000, "error_subcode": 2494073, "fbtrace_id": "synthetic-trace", "error_data": {"details": "synthetic details"}}}`}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("read the template again, then send a value for each of its variables")
	s.False(s.heardAny("synthetic meta text", "synthetic details"))
	s.NotContains(s.logged.String(), "synthetic meta text")
	s.NotContains(s.logged.String(), "synthetic details")
	s.Contains(s.logged.String(), "code=132000")
	s.Contains(s.logged.String(), "error_subcode=2494073")
	s.Contains(s.logged.String(), "fbtrace_id=synthetic-trace")
	s.Empty(s.templatesSent())
}

// heardAny reports whether any scheduling model was sent text holding one of needles.
func (s *WhatsAppChannelSuite) heardAny(needles ...string) bool {
	s.scheduledMu.Lock()
	defer s.scheduledMu.Unlock()
	for _, model := range s.scheduled {
		for _, needle := range needles {
			if model.heard(needle) {
				return true
			}
		}
	}
	return false
}

// The control: a line whose binding lists no templates, or whose connection has no waba_id, is
// offered what it was before the tool. The expected list is a probe of these turns on the base
// (0a61afa2e).
func (s *WhatsAppChannelSuite) TestALineWithoutTemplatesOrAWABAIsNotOfferedTheTool() {
	unit := s.templateLine(s.digits())
	s.templateTurn(unit, "16505551234", 1)
	s.Equal([]string{}, s.everyToolOffered())
	s.Empty(s.meta.reads())

	unit = s.templateLine("", confirmationTemplate)
	// The binding of another line, which can send templates, does not offer the tool on this line.
	_, other := s.connectNumber(s.digits())
	s.config.Connectors = append(s.config.Connectors, store.ConnectorBinding{Name: "whatsapp_other", ConnectorID: "whatsapp",
		Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: other}, Templates: []store.WhatsAppTemplate{confirmationTemplate}})
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	s.templateTurn(unit, "16505551235", 2)
	s.Equal([]string{}, s.everyToolOffered())
	s.Empty(s.meta.reads())
}

// The tool is offered on a line with templates and a waba_id, and its description lists them.
func (s *WhatsAppChannelSuite) TestALineWithTemplatesAndAWABAIsOfferedTheToolWithThem() {
	unit := s.templateLine(s.digits(), confirmationTemplate)

	s.templateTurn(unit, "16505551234", 1)

	s.Equal([]string{"send_whatsapp_template"}, s.everyToolOffered())
	s.toldTheTool("send_whatsapp_template", "jaspers_market_order_confirmation_v1 (en_US)")
}

// A config that binds two WhatsApp lines offers on each thread the templates of its own line
// only: a line whose binding lists none gets no tool.
func (s *WhatsAppChannelSuite) TestTheTemplatesOfAnotherLineAreNotOffered() {
	unit := s.templateLine(s.digits())
	_, other := s.connectNumber(s.digits())
	s.config.Connectors = append(s.config.Connectors, store.ConnectorBinding{
		Name: "whatsapp_other", ConnectorID: "whatsapp", Templates: []store.WhatsAppTemplate{confirmationTemplate},
		Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: other},
	})
	s.schedulingModelOn(&s.config)

	s.templateTurn(unit, "16505551234", 1)

	s.Equal([]string{}, s.everyToolOffered())
}

// A failed read of the line's templates opens the session without send_whatsapp_template, and the
// person's message is still answered. Defect caught: the session refused for an optional tool, so
// a slow Postgres leaves the person with no answer.
func (s *WhatsAppChannelSuite) TestAFailedTemplateLookupOpensTheSessionWithoutTheTool() {
	unit := s.templateLine(s.digits(), confirmationTemplate)
	// The session's connectors read the line's connection first, and the template lookup
	// (Bridge.Templates) reads it next. The log line below shows the failure hit the lookup.
	s.failQueriesAfter("id = '"+s.config.Connectors[0].Connection.ConnectionID+"'", 1, 1)

	s.templateTurn(unit, "16505551234", 1)

	s.Equal([]string{}, s.everyToolOffered())
	s.Contains(s.logged.String(), "could not read the WhatsApp templates of a thread's line")
}

// toldTheTool fails unless a scheduling model was offered the tool called name with a description
// holding needle.
func (s *WhatsAppChannelSuite) toldTheTool(name, needle string) {
	s.scheduledMu.Lock()
	defer s.scheduledMu.Unlock()
	for _, model := range s.scheduled {
		model.mu.Lock()
		asked := slices.Clone(model.asked)
		model.mu.Unlock()
		for _, params := range asked {
			for _, tool := range params.Tools {
				if tool.Name == name && strings.Contains(tool.Description, needle) {
					return
				}
			}
		}
	}
	s.Failf("not offered", "no model was offered %s with %q in its description", name, needle)
}

// A person who opted out of WhatsApp gets no template, and the model is told not to write to them.
func (s *WhatsAppChannelSuite) TestAPersonWhoOptedOutGetsNoTemplate() {
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	channel := s.templateTurn(unit, person, 1)
	s.Require().NoError(s.store.OptOuts.Insert(context.Background(), &store.OptOut{
		CustomerID: s.customerID(), Recipient: "+" + person, Channel: "whatsapp", Source: "api",
	}))
	described := len(s.meta.reads())

	_, err := s.bridge.(*channelbridge.Bridge).SendTemplate(context.Background(), s.customerID(), channel,
		confirmationTemplate.Name, confirmationTemplate.Language, map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"})

	s.True(errors.Is(err, harness.ErrCorrectable), "%v", err)
	s.Contains(err.Error(), "the person opted out of WhatsApp messages from this business")
	s.Len(s.meta.reads(), described, "the send read nothing")
	s.Empty(s.templatesSent())
}

// A person the sandbox does not list gets no template, as they get no reply.
func (s *WhatsAppChannelSuite) TestAPersonTheSandboxHoldsBackGetsNoTemplate() {
	s.holdSandbox(dlc.Sandbox{Enabled: true, Recipients: 2, MessagesPerDay: 30})
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Hi")))
	channel := s.threadChannel(person)
	s.settled()

	_, err := s.bridge.(*channelbridge.Bridge).SendTemplate(context.Background(), s.customerID(), channel,
		confirmationTemplate.Name, confirmationTemplate.Language, map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"})

	s.True(errors.Is(err, harness.ErrCorrectable), "%v", err)
	s.Contains(err.Error(), "this WhatsApp line cannot send to this person now")
	s.Empty(s.meta.reads())
	s.Empty(s.templatesSent())
}

// A template the person gets counts against the sandbox's daily limit, as a reply does.
func (s *WhatsAppChannelSuite) TestATemplateCountsAsAMessageOfTheDay() {
	s.holdSandbox(dlc.Sandbox{Enabled: true, Recipients: 2, MessagesPerDay: 30})
	waba, person := s.digits(), "16505551234"
	s.Require().NoError(s.store.SandboxRecipients.Replace(context.Background(), s.customerID(), []string{"+" + person}))
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, person, 2)

	s.Len(s.templatesSent(), 1)
	usage, err := s.gate.Usage(context.Background(), s.customerID())
	s.Require().NoError(err)
	s.Equal(int64(2), usage.Messages, "the template and the reply after it")
}

// The bridge sends a template only to a thread of the customer that asks, and only on a line
// that names its WABA; neither is a refusal the model can act on.
func (s *WhatsAppChannelSuite) TestATemplateIsSentOnlyOnTheCustomersLineWithAWABA() {
	waba, person := s.digits(), "16505551234"
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	channel := s.templateTurn(unit, person, 1)
	described := len(s.meta.reads())
	bridge := s.bridge.(*channelbridge.Bridge)
	variables := map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}

	_, err := bridge.SendTemplate(context.Background(), "another-customer", channel, confirmationTemplate.Name, confirmationTemplate.Language, variables)
	s.Error(err)
	s.False(errors.Is(err, harness.ErrCorrectable))

	plain, connection := s.connectNumber("")
	s.config.Connectors = append(s.config.Connectors, store.ConnectorBinding{Name: "whatsapp_plain", ConnectorID: "whatsapp",
		Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: connection}})
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	s.Require().Equal(http.StatusOK, s.deliver(s.received(plain, "16505550002", "Hi")))
	without := s.threadChannel("16505550002")
	s.took(2)
	_, err = bridge.SendTemplate(context.Background(), s.customerID(), without, confirmationTemplate.Name, confirmationTemplate.Language, variables)
	s.Error(err)
	s.False(errors.Is(err, harness.ErrCorrectable))

	s.Len(s.meta.reads(), described, "neither send read a template")
	s.Empty(s.meta.got(), "nothing else was asked of Graph either")
	s.Empty(s.templatesSent())
}

// A send Meta answers with no error code, or with no message id, is the router's failure. The
// model is told only that the tool failed.
func (s *WhatsAppChannelSuite) TestASendMetaAnswersWithoutACodeOrAnIDFails() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	for i, refusal := range []metaRefusal{{status: http.StatusBadGateway, body: "<html>Bad Gateway</html>"}, {status: http.StatusOK, body: `{"messages": []}`}} {
		s.meta.mu.Lock()
		s.meta.refusal = &refusal
		s.meta.mu.Unlock()
		s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": strconv.Itoa(i)}))

		s.templateTurn(unit, "1650555123"+strconv.Itoa(i), i+1)

		s.toldTheModel("That did not work: the tool failed")
	}
	s.Empty(s.templatesSent())
}

// Meta's refusal to list the templates reaches the model as the text for its code, as a refused
// send does.
func (s *WhatsAppChannelSuite) TestARefusedReadIsToldByItsCode() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.readRefusal = &metaRefusal{status: http.StatusBadRequest, body: `{"error": {"message": "synthetic limit", "code": 80007}}`}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("WhatsApp could not send the template now: try again in a few minutes")
	s.Empty(s.templatesSent())
}

// A read of the templates sends no value, so Meta's code 100 there (a wrong waba_id answers it) is
// not a value the model can fix. Defect caught: the model told to check each value, so it retries
// with other values that fail the same way.
func (s *WhatsAppChannelSuite) TestARefusedReadWithAValueCodeTellsTheModelToStop() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.readRefusal = &metaRefusal{status: http.StatusBadRequest,
		body: `{"error": {"message": "synthetic unsupported get request", "type": "OAuthException", "code": 100}}`}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("WhatsApp refused the template with error code 100, and the cause is not known: do not send another template")
	s.Empty(s.templatesSent())
}

// A send Meta refuses with code 100 and error_subcode 33 names an id the line's token cannot load.
// Defect caught: the model told to check each value and send again.
func (s *WhatsAppChannelSuite) TestASendRefusedWithCode100AndSubcode33TellsTheModelToStop() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.refusal = &metaRefusal{status: http.StatusBadRequest,
		body: `{"error": {"message": "synthetic unsupported post request", "type": "GraphMethodException", "code": 100, "error_subcode": 33}}`}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("WhatsApp refused the template with error code 100, and the cause is not known: do not send another template")
}

// A send Meta refuses with code 100 and no subcode is a value the model can fix. Defect caught:
// the step or the subcode ignored, so every code 100 tells the model to stop.
func (s *WhatsAppChannelSuite) TestASendRefusedWithCode100AsksToCheckEachValue() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	s.meta.refusal = &metaRefusal{status: http.StatusBadRequest,
		body: `{"error": {"message": "synthetic invalid parameter", "type": "OAuthException", "code": 100}}`}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("WhatsApp refused a value sent for the template: read the template again and check each value")
}

// The tool reads at most 10 pages of templates, so an account that keeps answering pages does not
// keep the turn.
func (s *WhatsAppChannelSuite) TestTheToolReadsAtMostTenPages() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	for range 12 {
		s.meta.templates[waba] = append(s.meta.templates[waba], s.testWABATemplates()[:1])
	}
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}))

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("That did not work: the tool failed")
	s.Len(s.meta.reads(), 20, "the tool's description and the send each read 10 pages")
}

// Arguments the tool cannot read, such as a variable sent as a number, are refused for the model
// to send again, and nothing reaches Meta.
func (s *WhatsAppChannelSuite) TestArgumentsOfTheWrongTypeAreRefused() {
	waba := s.digits()
	unit := s.templateLine(waba, confirmationTemplate)
	s.planTool("send_whatsapp_template", `{"name": "jaspers_market_order_confirmation_v1", "language": "en_US", "variables": {"1": 5}}`)

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("the arguments are not JSON with name, language and variables as strings")
	s.Equal([]url.Values{confirmationRead}, s.meta.reads(), "only the tool's description read the listed template")
}

// The other tools of a session with the template tool still run: a task is scheduled on a line
// that sends templates.
func (s *WhatsAppChannelSuite) TestALineWithTemplatesStillSchedules() {
	unit := s.templateLine(s.digits(), confirmationTemplate)
	s.schedulingOn(&s.config)
	s.planTool("schedule_task", stretchInTwoHours)

	s.templateTurn(unit, "16505551234", 1)

	s.customersTasks(1)
	s.Contains(s.everyToolOffered(), "send_whatsapp_template")
}

// A config that binds two WhatsApp lines with templates offers on each thread the templates of its
// own line: a template only the other line lists is refused, even when that line's binding comes first.
func (s *WhatsAppChannelSuite) TestEachLineOffersOnlyItsOwnTemplates() {
	unit := s.templateLine(s.digits(), confirmationTemplate)
	_, first := s.connectNumber(s.digits())
	s.config.Connectors = append([]store.ConnectorBinding{{
		Name: "whatsapp_first", ConnectorID: "whatsapp", Templates: []store.WhatsAppTemplate{{Name: "hello_world", Language: "en_US"}},
		Connection: store.ConnectionBinding{Type: "fixed", ConnectionID: first},
	}}, s.config.Connectors...)
	s.schedulingModelOn(&s.config)
	s.planTool("send_whatsapp_template", `{"name": "hello_world", "language": "en_US"}`)

	s.templateTurn(unit, "16505551234", 1)

	s.toldTheModel("this template is not allowed on this line")
	s.toldTheTool("send_whatsapp_template", "jaspers_market_order_confirmation_v1 (en_US)")
	s.Equal([]url.Values{confirmationRead}, s.meta.reads(), "only the tool's description read the listed template")
}
