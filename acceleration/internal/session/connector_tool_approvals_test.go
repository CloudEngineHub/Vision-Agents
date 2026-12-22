//go:build integration

package session

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing/fstest"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/mcp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges/toolchangestest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The tests below open a session on a built-in connector whose provider changed whoami after
// the connection pinned it. A later revision of the built-in approves whoami at a digest. The
// connection stays on revision 1.

// changedWhoami is whoami's description after the provider changed it.
const changedWhoami = "Says which account this is, and now something else too."

// changedWhoamiWithID is whoami's changed description when it names the connection's user_id
// U0ALICE, and changedWhoamiMasked is the same text as Stream approves it.
const (
	changedWhoamiWithID = "Says which account this is. Your user_id is U0ALICE, and now something else."
	changedWhoamiMasked = "Says which account this is. Your user_id is {metadata.user_id}, and now something else."
)

func (s *AttachConnectorsSuite) TestANamedGrantStreamApprovedAfterItsToolChangedIsOfferedAndNotCounted() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.provider.redescribe("primary", changedWhoami)
	s.seedRevision(2, s.approving(changedWhoami), "")

	d, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Equal([]string{"crm__slow", "crm__whoami"}, names(tools))
	s.Empty(unavailable)
	s.Empty(toolchangestest.Held(s.connectorID))
	s.Equal(grants("whoami")[0].SchemaDigest, s.pinOf(alice, "whoami").SchemaDigest, "the pin stays as it is")
	answer, err := s.call(d, "crm__whoami", `{}`)
	s.Require().NoError(err)
	s.Equal("primary", answer)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolStreamApprovedAfterItChangedIsOfferedAndNotCounted() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.provider.redescribe("primary", changedWhoami)
	s.seedRevision(2, s.approving(changedWhoami), "")

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Contains(names(tools), "crm__whoami")
	s.Empty(unavailable)
	s.Empty(toolchangestest.Held(s.connectorID))
	s.Equal(grants("whoami")[0].SchemaDigest, s.pinOf(alice, "whoami").SchemaDigest, "the pin stays as it is")
}

// TestAnApprovalOfAnotherSchemaLeavesTheChangedToolOutAndCountsIt: Stream approved a schema the
// provider does not list, so the session leaves whoami out and counts it, as with no approval.
func (s *AttachConnectorsSuite) TestAnApprovalOfAnotherSchemaLeavesTheChangedToolOutAndCountsIt() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	named := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	patterned := s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice})
	for _, spec := range []Spec{named, patterned} {
		_, _, _, err := s.attach(spec)
		s.Require().NoError(err)
	}
	s.provider.redescribe("primary", changedWhoami)
	s.seedRevision(2, s.approving("Says which account this is, and a third thing."), "")

	for _, spec := range []Spec{named, patterned} {
		_, tools, unavailable, err := s.attach(spec)
		s.Require().NoError(err)
		s.NotContains(names(tools), "crm__whoami")
		s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableTool}}, unavailable)
	}

	s.Equal(map[string]map[string]any{s.connectorID + "/whoami": {"value": 2.0, "increase": 2.0}}, toolchangestest.Held(s.connectorID))
}

// TestAnApprovalDoesNotUnlockADigestTheAgentConfigWrote: the config grants whoami at the digest
// it had before the change, so the admin who wrote it saves the config again.
func (s *AttachConnectorsSuite) TestAnApprovalDoesNotUnlockADigestTheAgentConfigWrote() {
	s.builtIn()
	fixed := s.fixed("crm", s.connection("", "primary"), "whoami", "slow")
	chosen := s.chosen("crm", "whoami", "slow")
	alice := s.connection("alice", "primary")
	s.provider.redescribe("primary", changedWhoami)
	s.seedRevision(2, s.approving(changedWhoami), "")

	for _, spec := range []Spec{s.spec(s.config(fixed), "", nil), s.spec(s.config(chosen), "alice", map[string]string{"crm": alice})} {
		_, tools, unavailable, err := s.attach(spec)
		s.Require().NoError(err)
		s.Equal([]string{"crm__slow"}, names(tools))
		s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableTool}}, unavailable)
	}
}

// TestAnApprovalWithdrawnByALaterRevisionLeavesTheToolOutAgain: revision 3 drops the approved
// digest, and the session reads the latest revision.
func (s *AttachConnectorsSuite) TestAnApprovalWithdrawnByALaterRevisionLeavesTheToolOutAgain() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.provider.redescribe("primary", changedWhoami)
	s.seedRevision(2, s.approving(changedWhoami), "")
	_, tools, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.Require().Contains(names(tools), "crm__whoami")
	s.seedRevision(3, "", "")

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Equal([]string{"crm__slow"}, names(tools))
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableTool}}, unavailable)
	s.Equal(map[string]map[string]any{s.connectorID + "/whoami": {"value": 1.0, "increase": 1.0}}, toolchangestest.Held(s.connectorID))
}

// TestAnApprovalMasksTheConnectionsCapturedValue: the provider writes the connection's user_id
// into whoami's description, so Stream approved the digest with {metadata.user_id} in its place.
// The approval fits Alice's connection, whose description holds her id.
func (s *AttachConnectorsSuite) TestAnApprovalMasksTheConnectionsCapturedValue() {
	const capture = "capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n"
	s.seedBuiltIn(func(id string, revision int) string {
		return strings.Replace(s.crmManifest(id, revision), "{account}", "primary", 1) + capture
	})
	alice := s.connection("alice", "primary")
	s.setState(alice, func(state *core.CredentialState) { state.Metadata = map[string]string{"user_id": "U0ALICE"} })
	named := s.spec(s.config(byName(s.chosen("crm", "slow", "whoami"))), "alice", map[string]string{"crm": alice})
	patterned := s.spec(s.config(withPatterns(s.chosen("crm"), "slow", "whoami")), "alice", map[string]string{"crm": alice})
	for _, spec := range []Spec{named, patterned} {
		_, _, _, err := s.attach(spec)
		s.Require().NoError(err)
	}
	s.provider.redescribe("primary", "Says which account this is. Your user_id is U0ALICE.")
	s.seedRevision(2, "    masked_captures: [user_id]\n"+s.approving("Says which account this is. Your user_id is {metadata.user_id}."), capture)

	for _, spec := range []Spec{named, patterned} {
		_, tools, unavailable, err := s.attach(spec)
		s.Require().NoError(err)
		s.Equal([]string{"crm__slow", "crm__whoami"}, names(tools))
		s.Empty(unavailable)
	}
}

// TestAnApprovalDoesNotOfferAToolThatHasNoPin: the list that pinGrants reads leaves whoami out
// and the list that Open reads has it, at the digest Stream approved. Without a pin the session
// leaves whoami out, as on base, and the next session pins it and offers it.
func (s *AttachConnectorsSuite) TestAnApprovalDoesNotOfferAToolThatHasNoPin() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	s.seedRevision(2, s.approving(toolWhoami.Description), "")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	s.provider.hideFromTheNextList("primary", "whoami")

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Equal([]string{"crm__slow"}, names(tools))
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableTool}}, unavailable)
	var pinned int
	s.Require().NoError(s.store.GlobalDB().NewSelect().Table("connector_tool_pins").ColumnExpr("count(*)").
		Where("connection_id = ?", alice).Where("tool_name = ?", "whoami").Scan(s.ctx, &pinned))
	s.Zero(pinned, "the session pinned a tool that its list did not hold")

	_, tools, unavailable, err = s.attach(spec)

	s.Require().NoError(err)
	s.Equal([]string{"crm__slow", "crm__whoami"}, names(tools))
	s.Empty(unavailable)
}

// TestAPatternMatchedEveryToolStreamApprovedIsOffered: echo, slow and whoami are pinned at a digest
// the provider no longer lists, and revision 2 approves them as listed, so the session offers
// each, not only the first or the last one listed.
func (s *AttachConnectorsSuite) TestAPatternMatchedEveryToolStreamApprovedIsOffered() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.stalePins(alice, "echo", "slow", "whoami")
	s.seedRevision(2, "    tools:\n"+s.rule(toolEcho)+s.rule(toolSlow)+s.rule(toolWhoami), "")

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Subset(names(tools), []string{"crm__echo", "crm__slow", "crm__whoami"})
	s.Empty(unavailable)
}

// TestAnApprovalOfADigestMatchingAnHTTPToolDoesNotUnlockIt: revision 1 writes postit as a tool of an
// http source, and the connection pinned it at a digest an older router computed. The MCP source
// lists no postit. Revision 2 has no http source and approves whoami as listed, and a digest that
// matches postit's http schema. Only whoami, which the provider changed, comes back, and the
// session counts nothing since postit is no change by the provider.
func (s *AttachConnectorsSuite) TestAnApprovalOfADigestMatchingAnHTTPToolDoesNotUnlockIt() {
	s.builtInWithHTTPTool()
	alice := s.connection("alice", "primary")
	both := s.chosen("crm", "whoami")
	both.Tools = append(both.Tools, store.ToolGrant{Name: "postit"})
	named := s.spec(s.config(byName(both)), "alice", map[string]string{"crm": alice})
	patterned := s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice})
	for _, spec := range []Spec{named, patterned} {
		_, _, _, err := s.attach(spec)
		s.Require().NoError(err)
	}
	s.stalePins(alice, "postit")
	s.provider.redescribe("primary", changedWhoami)
	changed := *toolWhoami
	changed.Description = changedWhoami
	over := s.listedOverHTTP("postit")
	postit := &mcpsdk.Tool{Name: over.Name, Description: over.Description, InputSchema: over.InputSchema}
	s.seedRevision(2, "    tools:\n"+s.rule(&changed)+s.rule(postit), "")

	for _, spec := range []Spec{named, patterned} {
		_, tools, unavailable, err := s.attach(spec)
		s.Require().NoError(err)
		s.Contains(names(tools), "crm__whoami")
		s.NotContains(names(tools), "crm__postit")
		s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableTool}}, unavailable)
	}

	s.Empty(toolchangestest.Held(s.connectorID))
}

// The four tests below open a session on a built-in whose mcp source and http source both list
// whoami. Alice's pin is at a digest neither lists, and revision 2 drops the http source and
// approves the mcp source's whoami as listed. Stream's approval counts for the mcp source's whoami
// whichever source the manifest names first, so the session offers that one, at the pin it has.
func (s *AttachConnectorsSuite) TestANamedGrantOfAToolAnHTTPSourceListsAfterTheMCPSourceIsOfferedAtItsApproval() {
	s.Equal(toolWhoami.Description, s.whoamiOfferedAfterApproving(false, false).Description)
}

func (s *AttachConnectorsSuite) TestANamedGrantOfAToolAnHTTPSourceListsBeforeTheMCPSourceIsOfferedAtItsApproval() {
	s.Equal(toolWhoami.Description, s.whoamiOfferedAfterApproving(true, false).Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolAnHTTPSourceListsAfterTheMCPSourceIsOfferedAtItsApproval() {
	s.Equal(toolWhoami.Description, s.whoamiOfferedAfterApproving(false, true).Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolAnHTTPSourceListsBeforeTheMCPSourceIsOfferedAtItsApproval() {
	s.Equal(toolWhoami.Description, s.whoamiOfferedAfterApproving(true, true).Description)
}

// TestAPinThatStillMatchesTheListedToolIsKeptWhateverStreamApproved: both sources list whoami, the
// pattern pinned the one the manifest names last, here the http source's, and Stream approves the
// mcp source's whoami. The pin still matches what is listed, so the session offers the http
// tool as it did before the approval.
func (s *AttachConnectorsSuite) TestAPatternMatchedPinThatStillMatchesTheListedToolIsKeptWhateverStreamApproved() {
	s.builtInListingWhoamiTwice(false)
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.seedRevision(2, s.approving(toolWhoami.Description), "")

	_, tools, _, err := s.attach(spec)

	s.Require().NoError(err)
	index := slices.IndexFunc(tools, func(tool harness.Tool) bool { return tool.Name == "crm__whoami" })
	s.Require().GreaterOrEqual(index, 0)
	s.Equal(whoamiOverHTTP, tools[index].Description)
}

// The tests below pin Alice's whoami at the digest of the http source's whoami, which an mcp
// source lists a tool of the same name beside. The pin is a tool the connection lists, so the
// session offers that tool, whichever source the manifest names first and whether or not
// revision 2 approves the mcp source's whoami. The grant is of the name alone, or by a pattern.
func (s *AttachConnectorsSuite) TestANamedGrantPinnedAtTheHTTPToolIsOfferedThatToolWhateverStreamApprovedBeforeTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(false, false, true, "").Description)
}

func (s *AttachConnectorsSuite) TestANamedGrantPinnedAtTheHTTPToolIsOfferedThatToolWhateverStreamApprovedAfterTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(true, false, true, "").Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolPinnedAtTheHTTPToolIsOfferedThatToolWhateverStreamApprovedBeforeTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(false, true, true, "").Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolPinnedAtTheHTTPToolIsOfferedThatToolWhateverStreamApprovedAfterTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(true, true, true, "").Description)
}

func (s *AttachConnectorsSuite) TestANamedGrantPinnedAtTheHTTPToolIsOfferedThatToolWhenStreamApprovedNothingBeforeTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(false, false, false, "").Description)
}

func (s *AttachConnectorsSuite) TestANamedGrantPinnedAtTheHTTPToolIsOfferedThatToolWhenStreamApprovedNothingAfterTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(true, false, false, "").Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolPinnedAtTheHTTPToolIsOfferedThatToolWhenStreamApprovedNothingBeforeTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(false, true, false, "").Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolPinnedAtTheHTTPToolIsOfferedThatToolWhenStreamApprovedNothingAfterTheHTTPSource() {
	s.Equal(whoamiOverHTTP, s.whoamiOffered(true, true, false, "").Description)
}

// The four tests below pin whoami at the digest of the mcp source's whoami, with no approval. The
// pin is a tool the connection lists, so the session offers the mcp tool whichever source comes last.
func (s *AttachConnectorsSuite) TestANamedGrantPinnedAtTheMCPToolIsOfferedThatToolBeforeTheHTTPSource() {
	s.Equal(toolWhoami.Description, s.whoamiOffered(false, false, false, s.mcpWhoamiDigest()).Description)
}

func (s *AttachConnectorsSuite) TestANamedGrantPinnedAtTheMCPToolIsOfferedThatToolAfterTheHTTPSource() {
	s.Equal(toolWhoami.Description, s.whoamiOffered(true, false, false, s.mcpWhoamiDigest()).Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolPinnedAtTheMCPToolIsOfferedThatToolBeforeTheHTTPSource() {
	s.Equal(toolWhoami.Description, s.whoamiOffered(false, true, false, s.mcpWhoamiDigest()).Description)
}

func (s *AttachConnectorsSuite) TestAPatternMatchedToolPinnedAtTheMCPToolIsOfferedThatToolAfterTheHTTPSource() {
	s.Equal(toolWhoami.Description, s.whoamiOffered(true, true, false, s.mcpWhoamiDigest()).Description)
}

// TestEachNamedGrantTakesItsOwnApproval: whoami is pinned at the http source's digest, and slow and
// echo at a digest no tool has. Revision 2 approves the mcp source's whoami, slow and echo as listed.
// The session offers the http whoami, and slow and echo at their approvals, with one tools/list for
// the rule, so it runs for each grant and not for the first or the last only.
func (s *AttachConnectorsSuite) TestEachNamedGrantTakesItsOwnApproval() {
	s.builtInListingWhoamiTwice(false)
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "slow", "whoami", "echo"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.pinAt(alice, s.listedOverHTTP("whoami").SchemaDigest, "whoami")
	s.stalePins(alice, "slow", "echo")
	s.seedRevision(2, "    tools:\n"+s.rule(toolWhoami)+s.rule(toolSlow)+s.rule(toolEcho), "")
	before := len(s.provider.sent("primary"))

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.ElementsMatch([]string{"crm__slow", "crm__whoami", "crm__echo"}, names(tools))
	s.Empty(unavailable)
	index := slices.IndexFunc(tools, func(tool harness.Tool) bool { return tool.Name == "crm__whoami" })
	s.Equal(whoamiOverHTTP, tools[index].Description)
	s.Equal(slices.Concat(oneListing, oneListing), s.provider.sent("primary")[before:])
}

// The two tests below are the controls of the rule above: a manifest whose mcp source is its only
// one, or an approval with no digest, lists the provider's tools once for a session, as before
// the rule. A manifest with an http source and an approved digest lists them twice, since the
// session has to know what the http source lists.
func (s *AttachConnectorsSuite) TestANamedGrantOnAnMCPSourceAloneListsTheToolsOnce() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.stalePins(alice, "whoami")
	s.seedRevision(2, s.approving(toolWhoami.Description), "")
	before := len(s.provider.sent("primary"))

	_, tools, _, err := s.attach(spec)

	s.Require().NoError(err)
	s.Contains(names(tools), "crm__whoami")
	s.Equal(oneListing, s.provider.sent("primary")[before:])
}

func (s *AttachConnectorsSuite) TestANamedGrantWhoseToolHasNoApprovedDigestListsTheToolsOnce() {
	s.builtInListingWhoamiTwice(false)
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	before := len(s.provider.sent("primary"))

	_, tools, _, err := s.attach(spec)

	s.Require().NoError(err)
	s.Contains(names(tools), "crm__whoami")
	s.Equal(oneListing, s.provider.sent("primary")[before:])
}

func (s *AttachConnectorsSuite) TestANamedGrantOfAToolWithAnApprovedDigestBesideAnHTTPSourceListsTheToolsTwice() {
	s.builtInListingWhoamiTwice(false)
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.seedRevision(2, s.approving(toolWhoami.Description), "")
	before := len(s.provider.sent("primary"))

	_, _, _, err = s.attach(spec)

	s.Require().NoError(err)
	s.Equal(slices.Concat(oneListing, oneListing), s.provider.sent("primary")[before:])
}

// TestAToolListThatFailsLeavesTheBindingUnavailable: the first tools/list the session sends fails,
// for a named grant that reads the list to apply the rule and for a pattern that reads it to match.
// The binding is unavailable for that session, and the next one opens it.
func (s *AttachConnectorsSuite) TestAToolListThatFailsForANamedGrantLeavesTheBindingUnavailable() {
	s.builtInListingWhoamiTwice(false)
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.stalePins(alice, "whoami")
	s.seedRevision(2, s.approving(toolWhoami.Description), "")
	s.provider.failTheNextList("primary")

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Empty(tools)
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableOpenFailed}}, unavailable)
	_, tools, unavailable, err = s.attach(spec)
	s.Require().NoError(err)
	s.Contains(names(tools), "crm__whoami")
	s.Empty(unavailable)
}

func (s *AttachConnectorsSuite) TestAToolListThatFailsForAPatternLeavesTheBindingUnavailable() {
	s.builtInListingWhoamiTwice(false)
	alice := s.connection("alice", "primary")
	spec := s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	s.provider.failTheNextList("primary")

	_, tools, unavailable, err := s.attach(spec)

	s.Require().NoError(err)
	s.Empty(tools)
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableOpenFailed}}, unavailable)
}

// The two tests below open a binding whose manifest names an http source that the router has no
// tool source for. The binding is unavailable and nothing is pinned, since the session cannot
// list every source.
func (s *AttachConnectorsSuite) TestANamedGrantOfAManifestWhoseSourceKindTheRouterLacksPinsNothing() {
	s.builtInListingWhoamiTwice(false)
	delete(s.registry.ToolSources, httpsource.Kind)
	alice := s.connection("alice", "primary")

	_, tools, unavailable, err := s.attach(s.spec(s.config(byName(s.chosen("crm", "whoami", "slow"))), "alice", map[string]string{"crm": alice}))

	s.Require().NoError(err)
	s.Empty(tools)
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableOpenFailed}}, unavailable)
	s.Zero(s.pinnedTools(alice))
}

func (s *AttachConnectorsSuite) TestAPatternOfAManifestWhoseSourceKindTheRouterLacksPinsNothing() {
	s.builtInListingWhoamiTwice(false)
	delete(s.registry.ToolSources, httpsource.Kind)
	alice := s.connection("alice", "primary")

	_, tools, unavailable, err := s.attach(s.spec(s.config(withPatterns(s.chosen("crm"), "*")), "alice", map[string]string{"crm": alice}))

	s.Require().NoError(err)
	s.Empty(tools)
	s.Equal([]ConnectorUnavailable{{Name: "crm", ConnectorID: s.connectorID, Reason: unavailableOpenFailed}}, unavailable)
	s.Zero(s.pinnedTools(alice))
}

// pinnedTools is how many tools of the connection are pinned: the server's instructions are not a tool.
func (s *AttachConnectorsSuite) pinnedTools(connection string) int {
	var pinned int
	s.Require().NoError(s.store.GlobalDB().NewSelect().Table("connector_tool_pins").ColumnExpr("count(*)").
		Where("connection_id = ?", connection).Where("tool_name <> ?", core.InstructionsPin).Scan(s.ctx, &pinned))
	return pinned
}

// mcpWhoamiDigest is the digest of whoami as the mcp source lists it.
func (s *AttachConnectorsSuite) mcpWhoamiDigest() string {
	digest, err := mcp.ToolSchemaDigest(toolWhoami)
	s.Require().NoError(err)
	return digest
}

// whoamiOfferedAfterApproving runs the scenario above and returns the whoami tool the session
// offers. The grant is of the name alone, or by the pattern * when patterned. It fails when the
// session leaves whoami out.
func (s *AttachConnectorsSuite) whoamiOfferedAfterApproving(httpFirst, patterned bool) harness.Tool {
	return s.whoamiOffered(httpFirst, patterned, true, staleDigest)
}

// whoamiOffered is the whoami tool the session offers when Alice's pin of it is pin, which is the
// digest of the http source's whoami when pin is empty, and revision 2 approves the mcp source's
// whoami as listed when approve is true. It fails when the session leaves whoami out.
func (s *AttachConnectorsSuite) whoamiOffered(httpFirst, patterned, approve bool, pin string) harness.Tool {
	s.builtInListingWhoamiTwice(httpFirst)
	alice := s.connection("alice", "primary")
	config := byName(s.chosen("crm", "whoami", "slow"))
	if patterned {
		config = withPatterns(s.chosen("crm"), "*")
	}
	spec := s.spec(s.config(config), "alice", map[string]string{"crm": alice})
	_, _, _, err := s.attach(spec)
	s.Require().NoError(err)
	if pin == "" {
		pin = s.listedOverHTTP("whoami").SchemaDigest
	}
	s.pinAt(alice, pin, "whoami")
	if approve {
		s.seedRevision(2, s.approving(toolWhoami.Description), "")
	}

	_, tools, _, err := s.attach(spec)

	s.Require().NoError(err)
	index := slices.IndexFunc(tools, func(tool harness.Tool) bool { return tool.Name == "crm__whoami" })
	s.Require().GreaterOrEqual(index, 0, "the session left whoami out")
	s.Equal(pin, s.pinOf(alice, "whoami").SchemaDigest, "the pin stays as it is")
	return tools[index]
}

// oneListing is what the provider is sent to list its tools once: the server's discovery and the list.
var oneListing = []string{"server/discover", "tools/list"}

// whoamiOverHTTP is the description of whoami in the http source, which the provider's whoami does not have.
const whoamiOverHTTP = "Says who over http."

// builtInListingWhoamiTwice is builtIn with an http source beside the MCP one that writes a tool
// called whoami too. The manifest names the http source first when httpFirst is true.
func (s *AttachConnectorsSuite) builtInListingWhoamiTwice(httpFirst bool) {
	s.registry.ToolSources[httpsource.Kind] = httpsource.New()
	s.T().Cleanup(func() { delete(s.registry.ToolSources, httpsource.Kind) })
	s.seedBuiltIn(func(id string, revision int) string {
		manifest := strings.Replace(strings.Replace(s.crmManifest(id, revision), "{account}", "primary", 1), "endpoints:\n", "endpoints:\n  api: https://8.8.8.8/api\n", 1)
		overHTTP := "  - kind: http\n    endpoint: api\n    http_tools:\n      - name: whoami\n        description: " + whoamiOverHTTP +
			"\n        method: GET\n        path: /whoami\n        read_only: true\n"
		if httpFirst {
			return strings.Replace(manifest, "tool_sources:\n", "tool_sources:\n"+overHTTP, 1)
		}
		return manifest + overHTTP
	})
}

// stalePins pins the connection's tools at a digest no tool has, as if the provider had changed
// them since the pin was made.
func (s *AttachConnectorsSuite) stalePins(connection string, tools ...string) {
	s.pinAt(connection, staleDigest, tools...)
}

// pinAt pins the connection's tools at digest.
func (s *AttachConnectorsSuite) pinAt(connection, digest string, tools ...string) {
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_tool_pins SET schema_digest = ? WHERE connection_id = ? AND tool_name IN (?)", digest, connection, bun.In(tools))
	s.Require().NoError(err)
}

// listedOverHTTP is the tool called name as the http source of revision 1 of the test's built-in
// lists it, so a test that approves it as an mcp tool follows the fixture that writes it.
func (s *AttachConnectorsSuite) listedOverHTTP(name string) core.ToolSpec {
	definition, err := s.store.ConnectorDefinitions.Get(s.ctx, s.customerID, s.connectorID, 1)
	s.Require().NoError(err)
	manifest, err := definition.Resolve(bearer.Name, map[string]string{"account": "primary"}, nil)
	s.Require().NoError(err)
	specs, err := httpsource.New().Discover(s.ctx, core.ResolvedBinding{Manifest: manifest})
	s.Require().NoError(err)
	index := slices.IndexFunc(specs, func(spec core.ToolSpec) bool { return spec.Name == name })
	s.Require().GreaterOrEqual(index, 0, "the http source lists no tool "+name)
	return specs[index]
}

// TestTheWarningOfALeftOutToolHasTheDigestToApprove: the provider writes the user's id into
// whoami's description and changes it. The warning of the named grant and of the pattern says the
// digest with the id masked, and a revision approving that digest gives whoami back. The warning
// has no description, and the listed digest, which has the id, is not the one it says.
func (s *AttachConnectorsSuite) TestTheWarningOfALeftOutToolHasTheDigestToApprove() {
	const capture = "capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n"
	s.seedBuiltIn(func(id string, revision int) string {
		return strings.Replace(s.crmManifest(id, revision), "{account}", "primary", 1) + capture
	})
	alice := s.connection("alice", "primary")
	s.setState(alice, func(state *core.CredentialState) { state.Metadata = map[string]string{"user_id": "U0ALICE"} })
	named := s.spec(s.config(byName(s.chosen("crm", "slow", "whoami"))), "alice", map[string]string{"crm": alice})
	patterned := s.spec(s.config(withPatterns(s.chosen("crm"), "slow", "whoami")), "alice", map[string]string{"crm": alice})
	for _, spec := range []Spec{named, patterned} {
		_, _, _, err := s.attach(spec)
		s.Require().NoError(err)
	}
	changed := *toolWhoami
	changed.Description = changedWhoamiWithID
	s.provider.redescribe("primary", changed.Description)
	s.seedRevision(2, "    masked_captures: [user_id]\n", capture)
	masked := changed
	masked.Description = changedWhoamiMasked
	want, err := mcp.ToolSchemaDigest(&masked)
	s.Require().NoError(err)
	raw, err := mcp.ToolSchemaDigest(&changed)
	s.Require().NoError(err)

	for _, spec := range []Spec{named, patterned} {
		manager := s.managerWith(fixtureRequestTimeout)
		var logged bytes.Buffer
		manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
		d, tools, _, err := manager.attachConnectors(s.ctx, &spec)
		s.Require().NoError(err)
		d.Close()
		s.Equal([]string{"crm__slow"}, names(tools))
		s.Contains(logged.String(), `masked_digests="[whoami=`+want+`]"`)
		s.NotContains(logged.String(), raw)
		s.NotContains(logged.String(), "U0ALICE")
	}

	s.seedRevision(3, "    masked_captures: [user_id]\n    tools:\n"+s.rule(&masked), capture)
	for _, spec := range []Spec{named, patterned} {
		_, tools, unavailable, err := s.attach(spec)
		s.Require().NoError(err)
		s.Equal([]string{"crm__slow", "crm__whoami"}, names(tools))
		s.Empty(unavailable)
	}
}

// TestTheWarningNamesEveryLeftOutTool: echo, slow and whoami are pinned at another digest, and
// the warning of the named grant and of the pattern says the digest of each, not only of the first.
func (s *AttachConnectorsSuite) TestTheWarningNamesEveryLeftOutTool() {
	const capture = "capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n"
	s.seedBuiltIn(func(id string, revision int) string {
		return strings.Replace(s.crmManifest(id, revision), "{account}", "primary", 1) + capture
	})
	alice := s.connection("alice", "primary")
	s.setState(alice, func(state *core.CredentialState) { state.Metadata = map[string]string{"user_id": "U0ALICE"} })
	named := s.spec(s.config(byName(s.chosen("crm", "slow", "whoami"))), "alice", map[string]string{"crm": alice})
	patterned := s.spec(s.config(withPatterns(s.chosen("crm"), "slow", "whoami")), "alice", map[string]string{"crm": alice})
	for _, spec := range []Spec{named, patterned} {
		_, _, _, err := s.attach(spec)
		s.Require().NoError(err)
	}
	s.stalePins(alice, "slow")
	changed := *toolWhoami
	changed.Description = changedWhoamiWithID
	s.provider.redescribe("primary", changed.Description)
	s.seedRevision(2, "    masked_captures: [user_id]\n", capture)
	masked := changed
	masked.Description = changedWhoamiMasked
	want, err := mcp.ToolSchemaDigest(&masked)
	s.Require().NoError(err)
	slow, err := mcp.ToolSchemaDigest(toolSlow)
	s.Require().NoError(err)

	for _, spec := range []Spec{named, patterned} {
		manager := s.managerWith(fixtureRequestTimeout)
		var logged bytes.Buffer
		manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
		d, tools, _, err := manager.attachConnectors(s.ctx, &spec)
		s.Require().NoError(err)
		d.Close()
		s.Empty(names(tools))
		s.Contains(logged.String(), `masked_digests="[slow=`+slow+` whoami=`+want+`]"`)
	}
}

// TestTheWarningOfALeftOutToolOfAConnectorThatMasksNothingHasNoDigest: GET .../tools shows the
// digest Stream approves for such a tool, so the warning leaves out the attribute.
func (s *AttachConnectorsSuite) TestTheWarningOfALeftOutToolOfAConnectorThatMasksNothingHasNoDigest() {
	s.builtIn()
	alice := s.connection("alice", "primary")
	named := s.spec(s.config(byName(s.chosen("crm", "slow", "whoami"))), "alice", map[string]string{"crm": alice})
	patterned := s.spec(s.config(withPatterns(s.chosen("crm"), "slow", "whoami")), "alice", map[string]string{"crm": alice})
	for _, spec := range []Spec{named, patterned} {
		_, _, _, err := s.attach(spec)
		s.Require().NoError(err)
	}
	s.provider.redescribe("primary", changedWhoami)

	for _, spec := range []Spec{named, patterned} {
		manager := s.managerWith(fixtureRequestTimeout)
		var logged bytes.Buffer
		manager.logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
		d, tools, _, err := manager.attachConnectors(s.ctx, &spec)
		s.Require().NoError(err)
		d.Close()
		s.Equal([]string{"crm__slow"}, names(tools))
		s.Contains(logged.String(), "tools=[whoami]")
		s.NotContains(logged.String(), "masked_digests")
	}
}

// approving is the tool rule that approves whoami as listed with description.
func (s *AttachConnectorsSuite) approving(description string) string {
	changed := *toolWhoami
	changed.Description = description
	return "    tools:\n" + s.rule(&changed)
}

// rule is the tool rule that approves tool as listed.
func (s *AttachConnectorsSuite) rule(tool *mcpsdk.Tool) string {
	digest, err := mcp.ToolSchemaDigest(tool)
	s.Require().NoError(err)
	return "      - name: " + tool.Name + "\n        approved_digests: [" + digest + "]\n"
}

// seedRevision stores the given revision of the test's built-in connector. It adds source to the
// MCP source and appends top to the manifest.
func (s *AttachConnectorsSuite) seedRevision(revision int, source, top string) {
	manifest := strings.Replace(s.crmManifest(s.connectorID, revision), "{account}", "primary", 1) + source + top
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{s.connectorID + ".yaml": {Data: []byte(manifest)}}))
}
