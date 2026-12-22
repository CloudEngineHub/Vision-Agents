package mcp

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core/contracttest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// otherDigest is a SHA-256 in lowercase hex that no tool of the provider has.
const otherDigest = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"

// TestAPinnedToolStreamApprovedAfterItChangedIsOffered: echo was granted at its old schema,
// and the approval names the schema the provider lists now.
func (s *SourceSuite) TestAPinnedToolStreamApprovedAfterItChangedIsOffered() {
	granted := s.grants(contracttest.ToolEcho)
	s.provider.changeSchema()
	granted[0].Approval = core.ToolApproval{Digests: []string{otherDigest, s.listed(contracttest.ToolEcho).SchemaDigest}}

	set, err := s.source.Open(s.ctx, s.binding(), granted)

	s.Require().NoError(err)
	defer set.Close()
	s.Equal([]string{"crm__" + contracttest.ToolEcho}, offeredNames(set))
	_, err = set.Call(s.ctx, llm.ToolCall{Name: "crm__" + contracttest.ToolEcho, Arguments: `{"text":"hi"}`})
	s.Require().NoError(err)
	s.Equal(1, s.provider.calls(contracttest.ToolEcho))
}

// TestAPinnedToolWhoseNewSchemaStreamDidNotApproveIsNotOffered: the approval names another
// schema, so the change waits for an approve as before.
func (s *SourceSuite) TestAPinnedToolWhoseNewSchemaStreamDidNotApproveIsNotOffered() {
	granted := s.grants(contracttest.ToolEcho)
	s.provider.changeSchema()
	granted[0].Approval = core.ToolApproval{Digests: []string{otherDigest}}

	set, err := s.source.Open(s.ctx, s.binding(), granted)

	s.Require().NoError(err)
	defer set.Close()
	s.Empty(offeredNames(set))
}

// TestAnApprovalComparesTheDescriptionWithTheConnectionsValueMasked: the provider writes the
// signed-in user's id into whoami's description, and Stream approved the digest of the tool with
// the placeholder in its place. Open and a listed spec agree. Defect caught: the raw digest
// compared, which differs for every user.
func (s *SourceSuite) TestAnApprovalComparesTheDescriptionWithTheConnectionsValueMasked() {
	schema := map[string]any{"type": "object"}
	s.provider.addTool(&mcp.Tool{Name: "whoami", Description: "Says who you are. Your user_id is U0ALICE.", InputSchema: schema})
	approved, err := ToolSchemaDigest(&mcp.Tool{Name: "whoami", Description: "Says who you are. Your user_id is {metadata.user_id}.",
		InputSchema: schema})
	s.Require().NoError(err)
	masked := core.ToolApproval{Digests: []string{approved}, Masks: []string{"U0ALICE", "{metadata.user_id}"}}
	unmasked := core.ToolApproval{Digests: []string{approved}}

	s.True(masked.Approves(s.listed("whoami")))
	s.False(unmasked.Approves(s.listed("whoami")))
	s.Equal([]string{"crm__whoami"}, s.offeredWith(core.ToolGrant{Name: "whoami", SchemaDigest: otherDigest, Approval: masked}))
	s.Empty(s.offeredWith(core.ToolGrant{Name: "whoami", SchemaDigest: otherDigest, Approval: unmasked}))
}

// TestAGrantedToolLeftOutSaysItsMaskedDigest: two granted tools changed, and the grant masks the
// user's id. Each tool Open leaves out has the digest Stream would approve for it, with the id
// replaced. Without masks there is none, since GET .../tools shows the tool's own digest.
func (s *SourceSuite) TestAGrantedToolLeftOutSaysItsMaskedDigest() {
	schema := map[string]any{"type": "object"}
	s.provider.addTool(&mcp.Tool{Name: "whoami", Description: "Says who you are. Your user_id is U0ALICE.", InputSchema: schema})
	s.provider.addTool(&mcp.Tool{Name: "whereami", Description: "Says where you are. Your user_id is U0ALICE.", InputSchema: schema})
	masks := core.ToolApproval{Masks: []string{"U0ALICE", "{metadata.user_id}"}}
	digest := func(name, description string) string {
		digest, err := ToolSchemaDigest(&mcp.Tool{Name: name, Description: description, InputSchema: schema})
		s.Require().NoError(err)
		return digest
	}
	grants := func(approval core.ToolApproval) []core.ToolGrant {
		return []core.ToolGrant{{Name: "whoami", SchemaDigest: otherDigest, Approval: approval}, {Name: "whereami", SchemaDigest: otherDigest, Approval: approval}}
	}

	masked, err := s.source.Open(s.ctx, s.binding(), grants(masks))
	s.Require().NoError(err)
	defer masked.Close()
	plain, err := s.source.Open(s.ctx, s.binding(), grants(core.ToolApproval{}))
	s.Require().NoError(err)
	defer plain.Close()

	s.Equal(map[string]string{
		"whoami":   digest("whoami", "Says who you are. Your user_id is {metadata.user_id}."),
		"whereami": digest("whereami", "Says where you are. Your user_id is {metadata.user_id}."),
	}, masked.(*Toolset).MaskedDigests())
	s.Empty(plain.(*Toolset).MaskedDigests())
}

// listed is the tool name as Discover lists it now.
func (s *SourceSuite) listed(name string) core.ToolSpec {
	specs, err := s.source.Discover(s.ctx, s.binding())
	s.Require().NoError(err)
	for _, spec := range specs {
		if spec.Name == name {
			return spec
		}
	}
	s.FailNow("the provider does not list " + name)
	return core.ToolSpec{}
}

// offeredWith returns the names that Open offers for grant.
func (s *SourceSuite) offeredWith(grant core.ToolGrant) []string {
	set, err := s.source.Open(s.ctx, s.binding(), []core.ToolGrant{grant})
	s.Require().NoError(err)
	defer set.Close()
	return offeredNames(set)
}

func offeredNames(set core.Toolset) []string {
	var names []string
	for _, tool := range set.Tools() {
		names = append(names, tool.Name)
	}
	return names
}
