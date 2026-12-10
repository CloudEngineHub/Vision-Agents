//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A binding's templates: the approved WhatsApp message templates its agent may send. What the
// configs endpoints and the sync accept, store and read back.

// orderConfirmation is a template as Meta names it: a name and the language of one translation.
var orderConfirmation = map[string]any{"name": "jaspers_market_order_confirmation_v1", "language": "en_US"}

// sessionWhatsApp binds the whatsapp connector through a connection picked per session. It
// grants no tools, as whatsapp.yaml lists none.
func sessionWhatsApp(templates ...map[string]any) map[string]any {
	binding := map[string]any{
		"name": "whatsapp", "connector_id": "whatsapp",
		"connection": map[string]any{"type": "session"},
		"tools":      []map[string]any{},
		"required":   false,
	}
	if templates != nil {
		binding["templates"] = templates
	}
	return binding
}

// fixedWhatsApp binds the whatsapp connector to the app's connection with that id, the only
// binding that can list templates.
func fixedWhatsApp(connection string, templates ...map[string]any) map[string]any {
	binding := sessionWhatsApp(templates...)
	binding["connection"] = map[string]any{"type": "fixed", "connection_id": connection}
	return binding
}

// TestAWhatsAppBindingsTemplatesAreReadBackAsWritten catches templates dropped on the way into
// the row or out of it.
func (s *ConfigsSuite) TestAWhatsAppBindingsTemplatesAreReadBackAsWritten() {
	binding := fixedWhatsApp(s.appWhatsApp("1234567890"), orderConfirmation,
		map[string]any{"name": "appointment_reminder", "language": "pt_BR"})
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{binding}})

	read, stored := s.readConnectors(created.Id)
	written, err := json.Marshal([]map[string]any{binding})
	s.Require().NoError(err)
	s.JSONEq(string(written), string(read))
	s.Contains(stored, `"templates": [{"name": "jaspers_market_order_confirmation_v1", "language": "en_US"}, `+
		`{"name": "appointment_reminder", "language": "pt_BR"}]`)
}

// appWhatsApp is an app connection to the whatsapp connector, whose one scheme is bearer, made
// with waba as its waba_id, or with none when waba is empty. Like every real WhatsApp line it
// has a phone_number_id (whatsapp.yaml: required), so a connection "without a waba_id" is one a
// customer can have.
func (r *RouterSuite) appWhatsApp(waba string) string {
	ctx := context.Background()
	definition, err := r.store.ConnectorDefinitions.Latest(ctx, r.customerID(), "whatsapp")
	r.Require().NoError(err)
	connection := &store.ConnectorConnection{
		CustomerID: r.customerID(), ConnectorID: definition.ID, DefinitionRevision: definition.Revision,
		OwnerType: store.OwnerApp, AuthScheme: "bearer",
		Inputs: map[string]string{"phone_number_id": "1555" + digits(r.utils.uuid())},
	}
	if waba != "" {
		connection.Inputs[channelbridge.WABAInput] = waba
	}
	r.Require().NoError(r.store.ConnectorConnections.Insert(ctx,
		core.Registry{Schemes: map[string]core.Scheme{"bearer": namedScheme("bearer")}}, connection))
	return connection.ID
}

// TestTemplatesOnASessionBindingAreRefused catches templates stored where no line reads them: a
// session binding names no connection until a session opens, so the agent would never be
// offered them.
func (s *ConfigsSuite) TestTemplatesOnASessionBindingAreRefused() {
	s.refusedEverywhere(sessionWhatsApp(orderConfirmation), `connector binding "whatsapp" lists templates and is `+
		`chosen per session: bind it to the WhatsApp line's connection with connection.type fixed`)
}

// TestTemplatesOnALineWithoutAWABAAreRefused catches templates stored on a connection the bridge
// cannot read templates from, where the agent would never be offered them. The refusal is
// validation_failed, as the other refusals of templates are, not invalid_request.
func (s *ConfigsSuite) TestTemplatesOnALineWithoutAWABAAreRefused() {
	connection := s.appWhatsApp("")
	kept := s.createConfig(map[string]any{"name": "kept-" + s.utils.uuid()})
	for _, write := range []struct{ method, path string }{
		{http.MethodPost, "/v1/agents/configs"},
		{http.MethodPut, "/v1/agents/configs/" + kept.Id},
		{http.MethodPatch, "/v1/agents/configs/" + kept.Id},
	} {
		name := "refused-" + s.utils.uuid()
		status, answered := s.refusalOf(write.method, write.path,
			map[string]any{"name": name, "connectors": []map[string]any{fixedWhatsApp(connection, orderConfirmation)}})
		s.Equal(http.StatusBadRequest, status, write.method)
		s.Equal("validation_failed", answered.Code, write.method)
		s.Equal(fmt.Sprintf(`connection %q of connector binding "whatsapp" has no waba_id: bind a WhatsApp `+
			`connection that has one`, connection), answered.Message, write.method)
		s.Empty(s.configsNamed(name), write.method)
	}
	s.Empty(value(s.read(kept.Id).Connectors), "a refused write left the kept config's bindings alone")
}

// TestEveryOtherRefusalOfABindingKeepsItsCode is the control for the code above: the other
// refusals of unboundConnectors still answer 400 invalid_request, as they did before templates.
// Defect caught: a refusal that moved to validation_failed breaks a client that reads the old
// code. Each row fails when its own refusal changes code.
func (s *ConfigsSuite) TestEveryOtherRefusalOfABindingKeepsItsCode() {
	missing := "missing-" + s.utils.uuid()
	user := s.connection("user-" + s.utils.uuid())
	slack := sessionSlack("inbox")
	slack["connection"] = map[string]any{"type": "fixed", "connection_id": user}
	otherConnector := fixedWhatsApp(s.appWhatsApp("1234567890"))
	otherConnector["connector_id"] = "telnyx"
	unknown := sessionWhatsApp()
	unknown["connector_id"] = "no_such_connector"
	for name, row := range map[string]struct {
		binding map[string]any
		message string
	}{
		"a connection the app does not have": {fixedWhatsApp(missing, orderConfirmation),
			fmt.Sprintf(`the connection %q of the connector binding "whatsapp" does not exist`, missing)},
		"a connector that does not exist": {unknown,
			`the connector "no_such_connector" of the connector binding "whatsapp" does not exist`},
		"a grant the connector leaves out": {sessionMetabase("search", "execute_sql"),
			`the connector "metabase" does not request the scopes`},
		"a connection of a user":            {slack, fmt.Sprintf(`the connection %q of the fixed connector binding "inbox" belongs to a user`, user)},
		"a connection to another connector": {otherConnector, `is for the connector`},
	} {
		status, answered := s.refusalOf(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "refused-" + s.utils.uuid(),
			"connectors": []map[string]any{row.binding}})

		s.Equal(http.StatusBadRequest, status, name)
		s.Equal("invalid_request", answered.Code, name+": "+answered.Message)
		s.Contains(answered.Message, row.message, name)
	}
}

// workerToolBinding is a connector binding naming a function a worker hosts, the mistake of
// putting it under connectors rather than in a tool group.
func workerToolBinding() map[string]any {
	return map[string]any{"name": "weather_lookup", "connector_id": "weather_lookup",
		"connection": map[string]any{"type": "session"}, "tools": []map[string]any{}, "required": false}
}

// weatherGroup is a tool group granting the worker's weather_lookup.
var weatherGroup = []any{map[string]any{"name": "weather", "tools": []any{"weather_lookup"}}}

// TestABindingNamingAToolOfAToolGroupSaysItIsATool: a config whose tool group names
// weather_lookup and whose connectors name it too is refused with the code it had, saying the
// function is a tool to grant under tools.
func (s *ConfigsSuite) TestABindingNamingAToolOfAToolGroupSaysItIsATool() {
	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "weather-" + s.utils.uuid(),
		"tools": weatherGroup, "connectors": []map[string]any{workerToolBinding()}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", answered.Code)
	s.Equal(`the connector "weather_lookup" of the connector binding "weather_lookup" does not exist: `+
		`grant "weather_lookup" in the tool group "weather" under tools`, answered.Message)
}

// TestABindingNamingNoConnectorSaysWhereAWorkersFunctionGoes: with no tool group naming it, the
// refusal says where a function an SDK or a worker hosts is granted, since that is the usual
// mistake behind a name that is no connector.
func (s *ConfigsSuite) TestABindingNamingNoConnectorSaysWhereAWorkersFunctionGoes() {
	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/configs", map[string]any{"name": "weather-" + s.utils.uuid(),
		"connectors": []map[string]any{workerToolBinding()}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", answered.Code)
	s.Equal(`the connector "weather_lookup" of the connector binding "weather_lookup" does not exist: `+
		`grant a function of an SDK or a worker in a tool group under tools`, answered.Message)
}

// TestAPatchAddingTheBindingReadsTheStoredToolGroups: a patch that sends connectors and no tools
// keeps the stored groups, so the refusal reads those, as an update leaving tools out does.
func (s *ConfigsSuite) TestAPatchAddingTheBindingReadsTheStoredToolGroups() {
	created := s.createConfig(map[string]any{"name": "weather-" + s.utils.uuid(), "tools": weatherGroup})

	patched, byPatch := s.refusalOf(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{workerToolBinding()}})
	updated, byUpdate := s.refusalOf(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": created.Name, "connectors": []map[string]any{workerToolBinding()}})

	s.Equal(http.StatusBadRequest, patched)
	s.Contains(byPatch.Message, `grant "weather_lookup" in the tool group "weather" under tools`)
	s.Equal(http.StatusBadRequest, updated)
	s.Contains(byUpdate.Message, `grant "weather_lookup" in the tool group "weather" under tools`)
}

// TestALineWithoutAWABAIsBoundWithoutTemplates is the control for the rule above: a fixed binding
// that lists no templates, or an empty list, is stored as before whatever the connection holds.
func (s *ConfigsSuite) TestALineWithoutAWABAIsBoundWithoutTemplates() {
	for _, templates := range []any{nil, []map[string]any{}} {
		// A line answers for one agent, so each config binds a connection of its own.
		connection := s.appWhatsApp("")
		binding := fixedWhatsApp(connection)
		if templates != nil {
			binding["templates"] = templates
		}
		created := s.createConfig(map[string]any{"name": "support-" + s.utils.uuid(), "connectors": []map[string]any{binding}})
		read, _ := s.readConnectors(created.Id)
		s.JSONEq(`[{"name":"whatsapp","connector_id":"whatsapp","connection":{"type":"fixed","connection_id":"`+connection+
			`"},"tools":[],"required":false}]`, string(read))
	}
}

// TestAnUpdateOrAPatchReplacesTheTemplates catches a write path that keeps the stored templates,
// or one that drops them: the update and the patch each send their own list, and a patch whose
// binding has none leaves the binding without templates.
func (s *ConfigsSuite) TestAnUpdateOrAPatchReplacesTheTemplates() {
	line := s.appWhatsApp("1234567890")
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{fixedWhatsApp(line, orderConfirmation)}})
	reminder := map[string]any{"name": "appointment_reminder", "language": "en"}

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+created.Id,
		map[string]any{"name": "support", "connectors": []map[string]any{fixedWhatsApp(line, reminder)}}, nil))
	s.Equal([]WhatsAppTemplate{{Name: "appointment_reminder", Language: "en"}}, value(s.read(created.Id).Connectors)[0].Templates)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{fixedWhatsApp(line, orderConfirmation, reminder)}}, nil))
	s.Equal([]WhatsAppTemplate{{Name: "jaspers_market_order_confirmation_v1", Language: "en_US"},
		{Name: "appointment_reminder", Language: "en"}}, value(s.read(created.Id).Connectors)[0].Templates)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+created.Id,
		map[string]any{"connectors": []map[string]any{fixedWhatsApp(line)}}, nil))
	read, stored := s.readConnectors(created.Id)
	s.NotContains(string(read), "templates")
	s.NotContains(stored, "templates")
}

// TestATemplateNameMetaWouldNotTakeIsRefusedAtTheField catches a name stored that Meta never
// approves, so the agent could never send it: Meta takes lowercase letters, digits and _ only.
func (s *ConfigsSuite) TestATemplateNameMetaWouldNotTakeIsRefusedAtTheField() {
	line := s.appWhatsApp("1234567890")
	for _, name := range []any{"Bad Name!", "Order_confirmation", "order-confirmation", "order confirmation", "",
		strings.Repeat("a", 513), 7, nil} {
		s.refusedEverywhere(fixedWhatsApp(line, map[string]any{"name": name, "language": "en_US"}),
			"body.connectors[0].templates[0].name")
	}
}

// TestALanguageThatIsNotAMetaCodeIsRefusedAtTheField catches a language stored in a form Meta
// does not list, such as a BCP 47 tag with a hyphen or a region in lowercase.
func (s *ConfigsSuite) TestALanguageThatIsNotAMetaCodeIsRefusedAtTheField() {
	line := s.appWhatsApp("1234567890")
	for _, language := range []any{"en-US", "en_us", "EN", "english", "engl", "e", "en_USA", "", 1, nil} {
		s.refusedEverywhere(fixedWhatsApp(line, orderConfirmation, map[string]any{"name": "appointment_reminder", "language": language}),
			"body.connectors[0].templates[1].language")
	}
}

// TestATemplatesListOfAnotherShapeIsRefused catches a list read in some other way than as a list
// of objects that each name a template and a language.
func (s *ConfigsSuite) TestATemplatesListOfAnotherShapeIsRefused() {
	line := s.appWhatsApp("1234567890")
	for _, templates := range []any{"jaspers_market_order_confirmation_v1", map[string]any{}, []any{"en_US"},
		[]any{map[string]any{}}, []any{map[string]any{"name": "appointment_reminder"}}, []any{map[string]any{"language": "en"}}} {
		binding := fixedWhatsApp(line)
		binding["templates"] = templates
		s.refusedEverywhere(binding, "body.connectors[0].templates")
	}
}

// TestTheLongestNameAndEachLanguageShapeMetaListsAreAccepted catches a pattern tighter than
// Meta's: a 512-character name, a code of two or three letters, and one with a region.
func (s *ConfigsSuite) TestTheLongestNameAndEachLanguageShapeMetaListsAreAccepted() {
	longest := strings.Repeat("a1_", 170) + "ab"
	templates := []map[string]any{{"name": longest, "language": "en"}, {"name": "reminder", "language": "fil"},
		{"name": "reminder", "language": "zh_HK"}}
	created := s.createConfig(map[string]any{"name": "support",
		"connectors": []map[string]any{fixedWhatsApp(s.appWhatsApp("1234567890"), templates...)}})

	s.Len(longest, 512)
	s.Equal([]WhatsAppTemplate{{Name: longest, Language: "en"}, {Name: "reminder", Language: "fil"},
		{Name: "reminder", Language: "zh_HK"}}, value(s.read(created.Id).Connectors)[0].Templates)
}

// TestMoreThan32TemplatesAreRefused catches the cap gone or moved: 32 are stored, 33 are not.
func (s *ConfigsSuite) TestMoreThan32TemplatesAreRefused() {
	templates := make([]map[string]any, 33)
	for index := range templates {
		templates[index] = map[string]any{"name": fmt.Sprintf("reminder_%d", index), "language": "en"}
	}
	line := s.appWhatsApp("1234567890")
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{fixedWhatsApp(line, templates[:32]...)}})
	s.Len(value(s.read(created.Id).Connectors)[0].Templates, 32)

	s.refusedEverywhere(fixedWhatsApp(line, templates...), "body.connectors[0].templates")
}

// TestTemplatesOnABindingOfAnotherConnectorAreRefused catches templates stored on a connector
// that cannot send one, where they would sit unread while the config looks set up.
func (s *ConfigsSuite) TestTemplatesOnABindingOfAnotherConnectorAreRefused() {
	binding := sessionSlack("inbox")
	binding["templates"] = []map[string]any{orderConfirmation}

	s.refusedEverywhere(binding, `connector binding "inbox" is not a whatsapp binding: remove templates from it`)
}

// TestTheConnectorNotTheAliasDecidesWhereTemplatesAreAllowed catches the rule reading the alias:
// a slack binding named "whatsapp" must be refused, and a whatsapp binding under another name kept.
func (s *ConfigsSuite) TestTheConnectorNotTheAliasDecidesWhereTemplatesAreAllowed() {
	binding := sessionSlack("whatsapp")
	binding["templates"] = []map[string]any{orderConfirmation}
	s.refusedEverywhere(binding, `connector binding "whatsapp" is not a whatsapp binding`)

	aliased := fixedWhatsApp(s.appWhatsApp("1234567890"), orderConfirmation)
	aliased["name"] = "support_line"
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{aliased}})
	s.Equal([]WhatsAppTemplate{{Name: "jaspers_market_order_confirmation_v1", Language: "en_US"}},
		value(s.read(created.Id).Connectors)[0].Templates)
}

// TestATemplateListedTwiceIsRefused catches the same name and language stored twice, which tools
// and events already refuse. The same name in another language is a different template.
func (s *ConfigsSuite) TestATemplateListedTwiceIsRefused() {
	line := s.appWhatsApp("1234567890")
	s.refusedEverywhere(fixedWhatsApp(line, orderConfirmation, map[string]any{"name": "appointment_reminder", "language": "en"}, orderConfirmation),
		`connector binding "whatsapp" lists template "jaspers_market_order_confirmation_v1" in language "en_US" twice`)

	otherLanguage := map[string]any{"name": "jaspers_market_order_confirmation_v1", "language": "pt_BR"}
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{fixedWhatsApp(line, orderConfirmation, otherLanguage)}})
	s.Len(value(s.read(created.Id).Connectors)[0].Templates, 2)
}

// TestTwoBindingsListingTemplatesForOneConnectionAreRefused catches a second list of templates
// for a line, which the bridge never reads: the agent would not be offered those templates.
func (s *ConfigsSuite) TestTwoBindingsListingTemplatesForOneConnectionAreRefused() {
	line := s.appWhatsApp("1234567890")
	second := fixedWhatsApp(line, map[string]any{"name": "appointment_reminder", "language": "en"})
	second["name"] = "reminders"

	s.refusedEverywhereAll([]map[string]any{fixedWhatsApp(line, orderConfirmation), second},
		`connector bindings "whatsapp" and "reminders" list templates for the same connection: list all of its templates on one binding`)
}

// TestOneConnectionBoundTwiceWithTemplatesOnOneBindingIsKept is the control of the rule above: a
// line bound a second time without templates, and two lines with templates of their own, are
// stored. Defect caught: a rule that refuses any connection bound twice, or any two template lists.
func (s *ConfigsSuite) TestOneConnectionBoundTwiceWithTemplatesOnOneBindingIsKept() {
	line := s.appWhatsApp("1234567890")
	plain := fixedWhatsApp(line)
	plain["name"] = "whatsapp_plain"
	other := fixedWhatsApp(s.appWhatsApp("1234567891"), orderConfirmation)
	other["name"] = "second_line"

	created := s.createConfig(map[string]any{"name": "support",
		"connectors": []map[string]any{plain, fixedWhatsApp(line, orderConfirmation), other}})

	connectors := value(s.read(created.Id).Connectors)
	s.Require().Len(connectors, 3)
	s.Empty(connectors[0].Templates)
	s.Len(connectors[1].Templates, 1)
	s.Len(connectors[2].Templates, 1)
}

// TestAnEmptyTemplatesListIsStoredAsNone catches the connector rule refusing a list that names
// nothing, which a client may send for every binding: it is read back as no templates at all.
func (s *ConfigsSuite) TestAnEmptyTemplatesListIsStoredAsNone() {
	slack := sessionSlack("inbox")
	slack["templates"] = []map[string]any{}
	whatsapp := fixedWhatsApp(s.appWhatsApp("1234567890"))
	whatsapp["templates"] = []map[string]any{}

	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{slack, whatsapp}})

	read, stored := s.readConnectors(created.Id)
	s.NotContains(string(read), "templates")
	s.NotContains(stored, "templates")
}

// TestABindingWithoutTemplatesIsReadAndStoredWithoutThem is the control: the GET body and the row
// of bindings without templates are the ones bf1565e25 gave, before templates existed.
func (s *ConfigsSuite) TestABindingWithoutTemplatesIsReadAndStoredWithoutThem() {
	line := s.appWhatsApp("1234567890")
	created := s.createConfig(map[string]any{"name": "support", "connectors": []map[string]any{sessionSlack("inbox"), fixedWhatsApp(line)}})

	read, stored := s.readConnectors(created.Id)
	s.JSONEq(`[{"name":"inbox","connector_id":"slack","connection":{"type":"session"},"tools":[{"name":"search",`+
		`"schema_digest":"`+toolDigest+`"}],"required":false},{"name":"whatsapp","connector_id":"whatsapp",`+
		`"connection":{"type":"fixed","connection_id":"`+line+`"},"tools":[],"required":false}]`, string(read))
	s.Equal(`[{"name": "inbox", "tools": [{"name": "search", "schema_digest": "`+toolDigest+`"}], "required": false, `+
		`"connection": {"type": "session"}, "connector_id": "slack"}, {"name": "whatsapp", "tools": [], "required": false, `+
		`"connection": {"type": "fixed", "connection_id": "`+line+`"}, "connector_id": "whatsapp"}]`, stored)
}

// refusedEverywhere checks that a create, an update and a patch each refuse binding with 400
// validation_failed, naming what the refusal must say, and that no config was stored.
func (s *ConfigsSuite) refusedEverywhere(binding map[string]any, says string) {
	s.T().Helper()
	s.refusedEverywhereAll([]map[string]any{binding}, says)
}

// refusedEverywhereAll is refusedEverywhere for a config with all of bindings.
func (s *ConfigsSuite) refusedEverywhereAll(bindings []map[string]any, says string) {
	s.T().Helper()
	kept := s.createConfig(map[string]any{"name": "kept-" + s.utils.uuid()})
	for _, write := range []struct{ method, path string }{
		{http.MethodPost, "/v1/agents/configs"},
		{http.MethodPut, "/v1/agents/configs/" + kept.Id},
		{http.MethodPatch, "/v1/agents/configs/" + kept.Id},
	} {
		name := "refused-" + s.utils.uuid()
		status, answered := s.refusalOf(write.method, write.path, map[string]any{"name": name, "connectors": bindings})
		s.Equal(http.StatusBadRequest, status, "%s %v", write.method, bindings)
		s.Equal("validation_failed", answered.Code, "%s %v", write.method, bindings)
		s.Contains(answered.Message, says, "%s %v", write.method, bindings)
		s.Empty(s.configsNamed(name), "%s %v", write.method, bindings)
	}
	s.Empty(value(s.read(kept.Id).Connectors), "a refused write left the kept config's bindings alone")
}

// refusalOf is the status and the error envelope of a write that is meant to be refused.
func (r *RouterSuite) refusalOf(method, path string, body any) (int, ErrorDetail) {
	status, payload := r.serverClient.call(method, path, body)
	var answered ErrorResponse
	r.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// TestASyncStoresAWhatsAppBindingsTemplates catches agent.yaml's templates dropped by the sync.
func (s *SyncSuite) TestASyncStoresAWhatsAppBindingsTemplates() {
	synced := s.sync(map[string]any{"name": "support", "hash": "v1",
		"connectors": []map[string]any{fixedWhatsApp(s.appWhatsApp("1234567890"), orderConfirmation)}})

	want := []WhatsAppTemplate{{Name: "jaspers_market_order_confirmation_v1", Language: "en_US"}}
	s.Equal(want, value(synced.Config.Connectors)[0].Templates)
	s.Equal(want, value(s.configsNamed("support")[0].Connectors)[0].Templates)
}

// TestASyncWithTemplatesOnAnotherConnectorIsRefused catches the connector rule missing from the
// sync, which checks its bindings apart from the configs endpoints.
func (s *SyncSuite) TestASyncWithTemplatesOnAnotherConnectorIsRefused() {
	binding := sessionSlack("inbox")
	binding["templates"] = []map[string]any{orderConfirmation}

	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{binding}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", answered.Code)
	s.Contains(answered.Message, `connector binding "inbox" is not a whatsapp binding: remove templates from it`)
	s.Empty(s.configsNamed("support"))
}

// TestASyncListingTemplatesTwiceForOneConnectionIsRefused catches the rule for two template lists
// of one line missing from the sync.
func (s *SyncSuite) TestASyncListingTemplatesTwiceForOneConnectionIsRefused() {
	line := s.appWhatsApp("1234567890")
	second := fixedWhatsApp(line, map[string]any{"name": "appointment_reminder", "language": "en"})
	second["name"] = "reminders"

	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/sync", map[string]any{"name": "support", "hash": "v1",
		"connectors": []map[string]any{fixedWhatsApp(line, orderConfirmation), second}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", answered.Code)
	s.Contains(answered.Message, `connector bindings "whatsapp" and "reminders" list templates for the same connection`)
	s.Empty(s.configsNamed("support"))
}

// TestASyncWithTemplatesNoLineReadsIsRefused catches the session and waba_id rules missing from
// the sync: agent.yaml's templates without connection: make a session binding.
func (s *SyncSuite) TestASyncWithTemplatesNoLineReadsIsRefused() {
	status, answered := s.refusalOf(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "support", "hash": "v1", "connectors": []map[string]any{sessionWhatsApp(orderConfirmation)}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", answered.Code)
	s.Contains(answered.Message, `connector binding "whatsapp" lists templates and is chosen per session`)

	connection := s.appWhatsApp("")
	status, answered = s.refusalOf(http.MethodPost, "/v1/agents/sync", map[string]any{"name": "support", "hash": "v1",
		"connectors": []map[string]any{fixedWhatsApp(connection, orderConfirmation)}})
	s.Equal(http.StatusBadRequest, status)
	s.Equal("validation_failed", answered.Code)
	s.Contains(answered.Message, fmt.Sprintf(`connection %q of connector binding "whatsapp" has no waba_id`, connection))
	s.Empty(s.configsNamed("support"))
}
