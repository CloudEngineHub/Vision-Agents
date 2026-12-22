package core

import (
	"strings"

	"github.com/stretchr/testify/require"
)

// approvedDigest and otherDigest are SHA-256 digests in lowercase hex that no test tool has.
const (
	approvedDigest = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	otherDigest    = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

// approving is a manifest that captures user_id and team_id, masks both and approves send at
// approvedDigest and otherDigest.
func approving() []byte {
	return minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\nscopes:\n  list: [chat:write]\n" +
		"capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n" +
		"  - name: team_id\n    from: token_response\n    path: $.team.id\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    masked_captures: [user_id, team_id]\n    tools:\n" +
		"      - name: send\n        approved_digests: [" + approvedDigest + ", " + otherDigest + "]\n")
}

// A revision that only adds approved digests or masked captures reads as the one before, since
// sessions and validates read both from the latest revision. Defect caught: a connection shown
// outdated after an approval.
func (s *ManifestSuite) TestARevisionThatOnlyApprovesDigestsOrMasksAValueReadsAsTheOneBefore() {
	pinned := s.revisedFrom("    read_only_tools:", "    tools:\n      - name: run_select\n        needs_scopes: [read]\n    read_only_tools:")
	later := s.revisedFrom("    read_only_tools:", "    tools:\n      - name: run_select\n        needs_scopes: [read]\n"+
		"        approved_digests: ["+approvedDigest+"]\n      - name: list_tables\n        approved_digests: ["+otherDigest+"]\n"+
		"    read_only_tools:")
	later.ToolSources[0].MaskedCaptures = []string{"user_id"}
	s.Require().NotEqual(pinned, later)

	s.True(pinned.ReadsAsConnection(later))
	s.True(later.ReadsAsConnection(pinned))
	s.True(s.pinned().ReadsAsConnection(s.revisedFrom("    read_only_tools:",
		"    tools:\n      - name: run_select\n        approved_digests: ["+approvedDigest+"]\n    read_only_tools:")))
}

// The scopes of a tool still count beside its approved digests. Defect caught: a rule dropped
// whole because it approves a digest.
func (s *ManifestSuite) TestARevisionChangingTheScopesOfAToolWithApprovedDigestsReadsOtherwise() {
	pinned := s.revisedFrom("    read_only_tools:", "    tools:\n      - name: run_select\n        needs_scopes: [read]\n"+
		"        approved_digests: ["+approvedDigest+"]\n    read_only_tools:")
	later := s.revisedFrom("    read_only_tools:", "    tools:\n      - name: run_select\n        needs_scopes: [read, write]\n"+
		"        approved_digests: ["+approvedDigest+"]\n    read_only_tools:")

	s.False(pinned.ReadsAsConnection(later))
}

func (s *ManifestSuite) TestAToolWithApprovedDigestsNeedsNoScope() {
	_, err := ParseManifest(approving())
	s.NoError(err)
}

func (s *ManifestSuite) TestAToolWithApprovedDigestsEmptyAndNoScopesIsRejected() {
	_, err := ParseManifest(toolSource("      - name: send\n"))
	s.ErrorContains(err, `tool_sources[0].tools[0].needs_scopes: is required when approved_digests is empty: a tool that needs no scope is left out`)
}

func (s *ManifestSuite) TestAnApprovedDigestThatIsNotLowercaseHexSHA256IsRejected() {
	for _, digest := range []string{strings.ToUpper(approvedDigest), approvedDigest[1:], approvedDigest + "1", "sha256:" + approvedDigest[7:]} {
		_, err := ParseManifest(toolSource("      - name: send\n        approved_digests: [\"" + digest + "\"]\n"))
		s.ErrorContains(err, `tool_sources[0].tools[0].approved_digests[0]: "`+digest+`" is not a SHA-256 in lowercase hex`, digest)
	}
}

func (s *ManifestSuite) TestAnApprovedDigestNamedTwiceIsRejected() {
	_, err := ParseManifest(toolSource("      - name: send\n        approved_digests: [" + approvedDigest + ", " + otherDigest + ", " + approvedDigest + "]\n"))
	s.ErrorContains(err, `tool_sources[0].tools[0].approved_digests[2]: "`+approvedDigest+`" is named twice`)
}

func (s *ManifestSuite) TestAMaskedCaptureTheManifestDoesNotCaptureIsRejected() {
	raw := strings.Replace(string(approving()), "masked_captures: [user_id, team_id]", "masked_captures: [user_id, enterprise_id]", 1)
	_, err := ParseManifest([]byte(raw))
	s.ErrorContains(err, `tool_sources[0].masked_captures[1]: "enterprise_id" is not a capture of the manifest`)
}

func (s *ManifestSuite) TestAMaskedCaptureNamedTwiceIsRejected() {
	raw := strings.Replace(string(approving()), "masked_captures: [user_id, team_id]", "masked_captures: [team_id, user_id, team_id]", 1)
	_, err := ParseManifest([]byte(raw))
	s.ErrorContains(err, `tool_sources[0].masked_captures[2]: "team_id" is named twice`)
}

// The approval of a tool is its approved digests, and each masked capture the connection has
// a value for, with the placeholder that replaces it.
func (s *ManifestSuite) TestAnApprovalHoldsTheDigestsAndAMaskForEachCapturedValue() {
	m, err := ParseManifest(approving())
	s.Require().NoError(err)

	s.Equal(ToolApproval{Digests: []string{approvedDigest, otherDigest},
		Masks: []string{"U0ALICE", "{metadata.user_id}", "T0ACME", "{metadata.team_id}"}},
		m.Approval("send", map[string]string{"user_id": "U0ALICE", "team_id": "T0ACME", "enterprise_id": "E0ACME"}))
}

// Defect caught: an empty value masked, which strings.NewReplacer would write between every two
// characters of the description.
func (s *ManifestSuite) TestACapturedValueThatIsEmptyOrMissingIsNotMasked() {
	m, err := ParseManifest(approving())
	s.Require().NoError(err)

	s.Equal(ToolApproval{Digests: []string{approvedDigest, otherDigest}, Masks: []string{"T0ACME", "{metadata.team_id}"}},
		m.Approval("send", map[string]string{"user_id": "", "team_id": "T0ACME"}))
	s.Equal(ToolApproval{Digests: []string{approvedDigest, otherDigest}}, m.Approval("send", nil))
}

func (s *ManifestSuite) TestAToolTheManifestDoesNotNameHasNoApproval() {
	m, err := ParseManifest(approving())
	s.Require().NoError(err)

	s.Equal(ToolApproval{Masks: []string{"U0ALICE", "{metadata.user_id}"}}, m.Approval("search", map[string]string{"user_id": "U0ALICE"}),
		"no digests, and the masks the source has, so a log can say what to approve")
	s.Zero(Manifest{}.Approval("send", map[string]string{"user_id": "U0ALICE"}))
}

// beside is a manifest whose mcp source has rule among its tools and whose http source writes the
// tool postit.
func beside(rule string) []byte {
	return minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\n  http: https://api.example.com/api\n" +
		"scopes:\n  list: [chat:write]\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n    tools:\n" + rule +
		"  - kind: http\n    endpoint: http\n    http_tools:\n      - name: postit\n        description: Posts a note.\n" +
		"        method: GET\n        path: /postit\n        read_only: true\n")
}

// An http tool's digest holds its method and path, which the digest of an mcp tool does not, so
// no approval fits it. Defect caught: an approval of an mcp tool offering the http tool of the
// same name.
func (s *ManifestSuite) TestAnApprovedDigestOnAToolOfAnHTTPSourceIsRejected() {
	_, err := ParseManifest(beside("      - name: send\n        approved_digests: [" + approvedDigest + "]\n" +
		"      - name: postit\n        approved_digests: [" + approvedDigest + "]\n"))

	s.ErrorContains(err, `tool_sources[0].tools[1].approved_digests: must be empty: "postit" is a tool of tool_sources[1], an http source, and only a tool of an mcp source can be approved`)
	s.NotContains(err.Error(), `tools[0]`, "send is not an http tool")
}

// The refusal is about the approval alone: a rule that gives the http tool's name scopes keeps
// working as it did.
func (s *ManifestSuite) TestAToolRuleThatNamesAnHTTPToolAndApprovesNothingIsAccepted() {
	_, err := ParseManifest(beside("      - name: postit\n        needs_scopes: [chat:write]\n"))

	s.NoError(err)
}

// whoami is a tool whose description holds the signed-in user's id, as the provider lists it.
func whoami() ToolSpec {
	return ToolSpec{Name: "whoami", Description: "Says who you are. Your user_id is U0ALICE.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"verbose": map[string]any{"type": "boolean"}}}}
}

// digestWithMaskedID is the digest of whoami as Stream approves it, with the placeholder in
// place of the id.
func digestWithMaskedID(t require.TestingT) string {
	spec := whoami()
	digest, err := MCPToolDigest(spec.Name, "Says who you are. Your user_id is {metadata.user_id}.", spec.InputSchema)
	require.NoError(t, err)
	return digest
}

// The digest of an MCP tool is the SHA-256 of the JSON of its name, description and input schema,
// in that order and with sorted keys. The expected value is that JSON hashed outside Go:
// printf '%s' '{"name":"echo","description":"Says hi.","input_schema":{"properties":{"text":{"type":"string"}},"type":"object"}}' | shasum -a 256.
// Defect caught: a digest that every stored pin of the tool no longer matches.
func (s *ManifestSuite) TestTheDigestOfAnMCPToolIsTheSHA256OfItsNameDescriptionAndSchema() {
	digest, err := MCPToolDigest("echo", "Says hi.", map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}})

	s.Require().NoError(err)
	s.Equal("ee79a77cd7093081ccb141a068f042f7fa44932a28e04b10fa93cc612118bb3f", digest)
}

func (s *ManifestSuite) TestTheDigestOfAnMCPToolWhoseSchemaIsNotJSONNamesTheTool() {
	_, err := MCPToolDigest("echo", "Says hi.", make(chan int))

	s.EqualError(err, `the input schema of the MCP tool "echo" is not valid JSON`)
}

// A tool is approved when its description, with the connection's own id replaced, has an approved
// digest. Defect caught: the raw description compared, which differs for every user.
func (s *ManifestSuite) TestAnApprovalApprovesAToolWhoseMaskedDescriptionHasAnApprovedDigest() {
	approval := ToolApproval{Digests: []string{otherDigest, digestWithMaskedID(s.T())}, Masks: []string{"U0ALICE", "{metadata.user_id}"}}

	s.True(approval.Approves(whoami()))
	s.False(ToolApproval{Digests: approval.Digests}.Approves(whoami()), "no mask, so the id stays in the description")
	other := whoami()
	other.Description = strings.Replace(other.Description, "U0ALICE", "U0BOB", 1)
	s.False(approval.Approves(other), "another user's id is not the one the mask names")
}

// The digest an approval compares holds the name, the description and the input schema, so a
// tool that differs in any of them is not approved.
func (s *ManifestSuite) TestAnApprovalDoesNotApproveAToolThatDiffersInOneOfTheThreeParts() {
	approval := ToolApproval{Digests: []string{digestWithMaskedID(s.T())}, Masks: []string{"U0ALICE", "{metadata.user_id}"}}
	renamed, redescribed, reshaped := whoami(), whoami(), whoami()
	renamed.Name = "whoareyou"
	redescribed.Description += " It also says more."
	reshaped.InputSchema = map[string]any{"type": "object"}

	s.True(approval.Approves(whoami()))
	s.False(approval.Approves(renamed))
	s.False(approval.Approves(redescribed))
	s.False(approval.Approves(reshaped))
}

// Defect caught: an approval that reads a digest it cannot compute as approved.
func (s *ManifestSuite) TestAnApprovalApprovesNothingForASchemaThatIsNotJSON() {
	spec := whoami()
	spec.InputSchema = map[string]any{"bad": make(chan int)}

	s.False(ToolApproval{Digests: []string{digestWithMaskedID(s.T())}}.Approves(spec))
	s.False(ToolApproval{Digests: []string{""}}.Approves(spec), "the digest it fails to compute is empty, which no list approves")
}

func (s *ManifestSuite) TestTheMaskedDigestReplacesEveryValueTheApprovalMasks() {
	spec := whoami()
	spec.Description = "Team T0ACME says who you are. Your user_id is U0ALICE."
	approval := ToolApproval{Masks: []string{"U0ALICE", "{metadata.user_id}", "T0ACME", "{metadata.team_id}"}}

	digest, err := approval.MaskedDigest(spec)

	s.Require().NoError(err)
	want, err := MCPToolDigest(spec.Name, "Team {metadata.team_id} says who you are. Your user_id is {metadata.user_id}.", spec.InputSchema)
	s.Require().NoError(err)
	s.Equal(want, digest)
}

func (s *ManifestSuite) TestTheMaskedDigestOfAnApprovalWithNoMaskIsTheDigestOfTheToolAsListed() {
	digest, err := ToolApproval{}.MaskedDigest(whoami())

	s.Require().NoError(err)
	want, err := MCPToolDigest("whoami", whoami().Description, whoami().InputSchema)
	s.Require().NoError(err)
	s.Equal(want, digest)
}

// approvingWhoami is a manifest whose mcp source masks user_id and approves whoami at the digest
// of its description with the placeholder in the id's place.
func (s *ManifestSuite) approvingWhoami() Manifest {
	m, err := ParseManifest(minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\nscopes:\n  list: [chat:write]\n" +
		"capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    masked_captures: [user_id]\n    tools:\n" +
		"      - name: whoami\n        approved_digests: [" + digestWithMaskedID(s.T()) + "]\n"))
	s.Require().NoError(err)
	return m
}

// listedBy is the tools that the source of kind lists, as a connection's sources list them.
func listedBy(kind string, specs ...ToolSpec) MCPListed {
	listed := MCPListed{}
	listed.Add(kind, specs)
	return listed
}

func (s *ManifestSuite) TestOnlyTheMCPSourceAddsToTheToolsItListed() {
	other := ToolSpec{Name: "slow", Description: "Takes a while."}

	s.Empty(listedBy("http", whoami(), other))
	s.Equal(MCPListed{"whoami": whoami(), "slow": other}, listedBy(SourceKindMCP, whoami(), other), "every spec, not only the first")
}

// A tool that another source lists under the same name adds nothing and replaces nothing, so the
// order of the sources in a manifest changes no answer.
func (s *ManifestSuite) TestAnHTTPToolOfTheSameNameChangesNothingAboutWhatTheMCPSourceListed() {
	overHTTP := ToolSpec{Name: "whoami", Description: "Says who over http."}
	before, after := MCPListed{}, MCPListed{}
	before.Add("http", []ToolSpec{overHTTP})
	before.Add(SourceKindMCP, []ToolSpec{whoami()})
	after.Add(SourceKindMCP, []ToolSpec{whoami()})
	after.Add("http", []ToolSpec{overHTTP})

	s.Equal(MCPListed{"whoami": whoami()}, before)
	s.Equal(before, after)
}

func (s *ManifestSuite) TestAnApprovedSpecIsTheOneTheMCPSourceListed() {
	spec, approved := s.approvingWhoami().ApprovedSpec(listedBy(SourceKindMCP, whoami()), "whoami", map[string]string{"user_id": "U0ALICE"})

	s.True(approved)
	s.Equal(whoami(), spec)
}

func (s *ManifestSuite) TestAToolTheMCPSourceListedAtAnotherSchemaIsNotApproved() {
	edited := whoami()
	edited.Description += " It also says more."

	_, approved := s.approvingWhoami().ApprovedSpec(listedBy(SourceKindMCP, edited), "whoami", map[string]string{"user_id": "U0ALICE"})

	s.False(approved)
}

// Defect caught: an approval that fits the http source's tool of the same name.
func (s *ManifestSuite) TestAToolNoSourceListedIsNotApprovedEvenAtTheDigestOfAnEmptyTool() {
	empty, err := MCPToolDigest("", "", nil)
	s.Require().NoError(err)
	m, err := ParseManifest(minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\nscopes:\n  list: [chat:write]\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    tools:\n      - name: ghost\n        approved_digests: [" + empty + "]\n"))
	s.Require().NoError(err)

	_, approved := m.ApprovedSpec(MCPListed{}, "ghost", nil)

	s.False(approved)
}

func (s *ManifestSuite) TestAToolOnlyAnHTTPSourceListedIsNotApprovedWhateverItsSchema() {
	_, approved := s.approvingWhoami().ApprovedSpec(listedBy("http", whoami()), "whoami", map[string]string{"user_id": "U0ALICE"})

	s.False(approved)
}

func (s *ManifestSuite) TestTheMaskedDigestIsThatOfTheToolTheMCPSourceListed() {
	digest, masked := s.approvingWhoami().MaskedDigest(listedBy(SourceKindMCP, whoami()), "whoami", map[string]string{"user_id": "U0ALICE"})

	s.True(masked)
	s.Equal(digestWithMaskedID(s.T()), digest)
}

func (s *ManifestSuite) TestThereIsNoMaskedDigestForASchemaThatIsNotJSON() {
	spec := whoami()
	spec.InputSchema = map[string]any{"bad": make(chan int)}

	digest, masked := s.approvingWhoami().MaskedDigest(listedBy(SourceKindMCP, spec), "whoami", map[string]string{"user_id": "U0ALICE"})

	s.False(masked)
	s.Empty(digest)
}

func (s *ManifestSuite) TestThereIsNoMaskedDigestWithoutAMaskedValueOrAToolTheMCPSourceListed() {
	m := s.approvingWhoami()

	_, masked := m.MaskedDigest(listedBy(SourceKindMCP, whoami()), "whoami", nil)
	s.False(masked, "the connection has no user_id to mask")
	_, masked = m.MaskedDigest(listedBy("http", whoami()), "whoami", map[string]string{"user_id": "U0ALICE"})
	s.False(masked, "only an http source lists it")
	_, masked = m.MaskedDigest(listedBy(SourceKindMCP, whoami()), "slow", map[string]string{"user_id": "U0ALICE"})
	s.False(masked, "the mcp source lists no tool of that name")
}

// beyondTheFirst is a manifest whose first source is mcp and whose second is of kind, with rule
// as the second source's fields after its endpoint. Manifest.Approval reads only the first mcp
// source.
func beyondTheFirst(kind, rule string) []byte {
	return minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\n  http: https://api.example.com/api\nscopes:\n  list: [chat:write]\n" +
		"capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    tools:\n      - name: send\n        needs_scopes: [chat:write]\n" +
		"  - kind: " + kind + "\n    endpoint: mcp\n" + rule)
}

const (
	maskingUserID = "    masked_captures: [user_id]\n"
	approvingFind = "    tools:\n      - name: first\n        needs_scopes: [chat:write]\n      - name: find\n        approved_digests: [" + approvedDigest + "]\n"
)

// A source that Manifest.Approval does not read, which is every source but the first one of kind
// mcp, is refused masked_captures and approved_digests, since they would change nothing.
// Defect caught: a rule that Stream wrote in a manifest and that no session ever applies.
func (s *ManifestSuite) TestMaskedCapturesOnASourceOfAnotherKindAreRejected() {
	_, err := ParseManifest(beyondTheFirst("search", maskingUserID))

	s.ErrorContains(err, `tool_sources[1].masked_captures: must be empty on a source of kind "search": only the first mcp source takes it`)
}

func (s *ManifestSuite) TestApprovedDigestsOnASourceOfAnotherKindAreRejected() {
	_, err := ParseManifest(beyondTheFirst("search", approvingFind))

	s.ErrorContains(err, `tool_sources[1].tools[1].approved_digests: must be empty on a source of kind "search": only the first mcp source takes it`)
	s.NotContains(err.Error(), "tools[0]", "the tool that approves nothing is fine")
}

func (s *ManifestSuite) TestMaskedCapturesOnASecondMCPSourceAreRejected() {
	_, err := ParseManifest(beyondTheFirst(SourceKindMCP, maskingUserID))

	s.ErrorContains(err, `tool_sources[1].masked_captures: must be empty on a source of kind "mcp": only the first mcp source takes it`)
}

func (s *ManifestSuite) TestApprovedDigestsOnASecondMCPSourceAreRejected() {
	_, err := ParseManifest(beyondTheFirst(SourceKindMCP, approvingFind))

	s.ErrorContains(err, `tool_sources[1].tools[1].approved_digests: must be empty on a source of kind "mcp": only the first mcp source takes it`)
}

// A second source with no approval is as accepted as it was, and the first mcp source takes both
// fields wherever the manifest names it.
func (s *ManifestSuite) TestASourceBeyondTheFirstThatApprovesNothingIsAccepted() {
	for _, kind := range []string{"search", SourceKindMCP} {
		_, err := ParseManifest(beyondTheFirst(kind, "    tools:\n      - name: find\n        needs_scopes: [chat:write]\n"))
		s.NoError(err, kind)
	}
}

func (s *ManifestSuite) TestTheFirstMCPSourceTakesApprovalsWhateverSourcePrecedesIt() {
	m, err := ParseManifest(minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\nscopes:\n  list: [chat:write]\n" +
		"capture:\n  - name: user_id\n    from: token_response\n    path: $.user_id\n" +
		"tool_sources:\n  - kind: search\n    endpoint: mcp\n  - kind: mcp\n    endpoint: mcp\n" + maskingUserID +
		"    tools:\n      - name: send\n        approved_digests: [" + approvedDigest + "]\n"))

	s.Require().NoError(err)
	s.Equal(ToolApproval{Digests: []string{approvedDigest}, Masks: []string{"U0ALICE", "{metadata.user_id}"}},
		m.Approval("send", map[string]string{"user_id": "U0ALICE"}))
}

// An http source has its own refusal of the same fields, which is the one it says.
func (s *ManifestSuite) TestAnHTTPSourceIsRefusedMaskedCapturesInItsOwnWords() {
	_, err := ParseManifest(beyondTheFirst(SourceKindHTTP, maskingUserID+"    http_tools:\n      - name: postit\n        description: Posts a note.\n"+
		"        method: GET\n        path: /postit\n        read_only: true\n"))

	s.ErrorContains(err, `tool_sources[1].masked_captures: must be empty on an http source`)
	s.NotContains(err.Error(), "only the first mcp source")
}

// Defect caught: a digest list that keeps only the first tool of a source, or the tools of one
// source, so a pin that another source lists is taken for one that nothing lists.
func (s *ManifestSuite) TestTheDigestsASourcesListAreKeptForEveryToolOfEverySource() {
	listed := ListedDigests{}
	listed.Add([]ToolSpec{{Name: "echo", SchemaDigest: "e1"}, {Name: "whoami", SchemaDigest: "m1"}})
	listed.Add([]ToolSpec{{Name: "post", SchemaDigest: "p1"}, {Name: "whoami", SchemaDigest: "h1"}})

	s.True(listed.Lists("whoami", "m1"))
	s.True(listed.Lists("whoami", "h1"))
	s.True(listed.Lists("echo", "e1"))
	s.True(listed.Lists("post", "p1"))
	s.False(listed.Lists("echo", "p1"), "a digest of another tool")
	s.False(listed.Lists("whoami", "e1"), "a digest of another tool")
	s.False(listed.Lists("other", "m1"), "a tool nothing lists")
	s.False(ListedDigests{}.Lists("whoami", ""))
	listed.Add([]ToolSpec{{Name: "", SchemaDigest: "n1"}})
	s.False(listed.Lists("whoami", "n1"), "a digest of a tool with no name")
}
