package permission

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

type PermissionSuite struct {
	suite.Suite
}

func TestPermissionSuite(t *testing.T) {
	suite.Run(t, new(PermissionSuite))
}

func (s *PermissionSuite) TestServerCanDoEverything() {
	set := For(auth.KindServer, routing.Caller{})
	for _, name := range All {
		s.True(set.Can(name), string(name))
	}
}

// The names come from the source, not from All, so this test fails when someone declares a constant and forgets All.
func (s *PermissionSuite) TestAllListsEveryDeclaredName() {
	declared := s.declaredNames()
	s.NotEmpty(declared)
	for _, name := range declared {
		s.True(s.contains(All, name), "%s is declared but missing from All, so the server loses it: add it to All", name)
	}
	s.Len(All, len(declared), "All lists a permission twice or one no constant declares, or two constants share a value")
}

// What each caller kind may do, written here and not read from permission.go, so a grant in the code that
// covers more than this list (of(All...), or a Can that answers true for any name) is caught.
var (
	grantedToUsers = []Name{
		SessionCreate, SessionRead, SessionList, SessionUpdate, SessionStop, SessionDelete,
		SessionVoice, SessionVideo, SessionMemory, SessionIncognito, SessionNavigate,
		SessionConnectors, SessionTools, ToolApprove, TurnCreate, TurnRewrite, TurnSettings, TurnFiles,
		TaskRead, TaskManage, SearchRun, SandboxRun, ImageGenerate, AgentDelegate,
	}
	grantedToGuests    = []Name{SessionCreate, SessionRead, SessionList, SessionStop, SessionVoice, TurnCreate}
	notGrantedToGuests = []Name{
		SessionUpdate, SessionDelete, SessionVideo, SessionMemory, SessionIncognito, SessionNavigate,
		SessionConnectors, SessionTools, ToolApprove, TurnRewrite, TurnSettings, TurnFiles, TaskRead, TaskManage,
		SearchRun, SandboxRun, ImageGenerate, AgentDelegate,
	}
)

// decision is what the test says about one caller kind: the permissions it has and the ones it does not have.
type decision struct {
	granted, notGranted []Name
}

// Every kind must name each declared permission in granted or in notGranted, and the code must answer as the test
// says. A new permission is therefore a decision for each kind, and a grant that covers more than the list fails.
func (s *PermissionSuite) TestEveryKindDecidesEveryPermission() {
	declared := s.declaredNames()
	decisions := map[auth.Kind]decision{
		auth.KindServer:        {granted: declared},
		auth.KindAuthenticated: {granted: grantedToUsers},
		auth.KindGuest:         {granted: grantedToGuests, notGranted: notGrantedToGuests},
		auth.KindAnonymous:     {granted: grantedToGuests, notGranted: notGrantedToGuests},
	}
	s.ElementsMatch(slices.Collect(maps.Keys(permissionsByCallerKind)), slices.Collect(maps.Keys(decisions)),
		"every caller kind needs a decision here, and a decision for a kind that is gone is stale")
	for kind, want := range decisions {
		set := For(kind, routing.Caller{})
		for _, name := range declared {
			granted, refused := s.contains(want.granted, name), s.contains(want.notGranted, name)
			s.False(granted && refused, "%s is both granted to %s and listed as not granted", name, kind)
			s.True(granted || refused, "%s has no decision for %s: add it to the granted or the not granted list of %s in this test", name, kind, kind)
			s.Equal(granted, set.Can(name), "%s for %s", name, kind)
		}
		s.False(set.Can(Name("not.declared")), "a name no constant declares reaches %s", kind)
	}
}

func (s *PermissionSuite) TestDeclaredNamesReadsEveryWayToDeclareAName() {
	s.T().Chdir(s.T().TempDir())
	source := "package permission\n\nconst (\n\tA Name = \"a.one\"\n\tB = Name(\"b.two\")\n)\n\n" +
		"var C Name = \"c.three\"\nvar D = Name(\"d.four\")\n\nconst E = \"not.a.name\"\n"
	s.Require().NoError(os.WriteFile("forms.go", []byte(source), 0o600))
	s.ElementsMatch([]Name{"a.one", "b.two", "c.three", "d.four"}, s.declaredNames())
}

func (s *PermissionSuite) TestGuestAndAnonymousCanDoExactlyTheGuestPermissions() {
	for _, kind := range []auth.Kind{auth.KindGuest, auth.KindAnonymous} {
		set := For(kind, routing.Caller{})
		for _, name := range All {
			s.Equal(s.contains(grantedToGuests, name), set.Can(name), "%s %s", kind, name)
		}
		// A guest tries the agent before signing up, and the website's demo does that by voice.
		s.True(set.Can(SessionVoice))
		s.False(set.Can(SessionVideo))
	}
}

func (s *PermissionSuite) TestAnUnknownKindCanDoNothing() {
	set := For(auth.Kind("robot"), routing.Caller{})
	s.Empty(set.CallerKind(), "a kind the map does not have is no label of its own")
	for _, name := range All {
		s.False(set.Can(name), string(name))
	}
}

func (s *PermissionSuite) TestForReadsServerSideAsTheBackend() {
	s.True(For(auth.KindGuest, routing.Caller{ServerSide: true}).Can(SessionVideo))
}

func (s *PermissionSuite) TestForReadsARouterMintedGuestAsAGuest() {
	set := For(auth.KindAuthenticated, routing.Caller{Guest: true})
	s.False(set.Can(SessionVideo))
	s.True(set.Can(TurnCreate))
	s.Equal(auth.KindGuest, set.CallerKind())
}

func (s *PermissionSuite) TestMissingNamesOnlyWhatIsMissing() {
	need := []Name{TurnCreate, SessionVideo, SearchRun}
	s.Equal([]Name{SessionVideo, SearchRun}, For(auth.KindGuest, routing.Caller{}).Missing(need))
	s.Nil(For(auth.KindAuthenticated, routing.Caller{}).Missing(need))
}

func (s *PermissionSuite) TestDeniedErrorNamesEachPermissionAndWhatToDo() {
	err := &DeniedError{Kind: auth.KindGuest, Missing: []Name{SessionVideo, SearchRun}}
	s.Equal(`the permissions of a guest do not include "session.video", "search.run": sign the user in, or send the request from your server`,
		err.Error())
}

func (s *PermissionSuite) TestDeniedErrorNamesAnAnonymousUserAndAnUnknownKind() {
	s.Equal(`the permissions of an anonymous user do not include "search.run": sign the user in, or send the request from your server`,
		(&DeniedError{Kind: auth.KindAnonymous, Missing: []Name{SearchRun}}).Error())
	s.Equal(`the permissions of this user do not include "search.run": sign the user in, or send the request from your server`,
		(&DeniedError{Missing: []Name{SearchRun}}).Error())
}

func (s *PermissionSuite) TestOperationsOpenToEveryDeviceNeedNothing() {
	for _, id := range []string{"createGuestUser", "getPrices"} {
		need, ok := Operations[id]
		s.True(ok, id)
		s.NotNil(need, id)
		s.Empty(need, id)
	}
}

func (s *PermissionSuite) TestEveryOperationNeedsOnlyKnownPermissions() {
	for id, need := range Operations {
		for _, name := range need {
			s.True(s.contains(All, name), "%s needs unknown %s", id, name)
		}
	}
	require.Len(s.T(), Operations, 34)
	for id, need := range Variants {
		for _, name := range need {
			s.True(s.contains(All, name), "%s needs unknown %s", id, name)
		}
	}
}

// The posture test reads the map it checks, so only this table catches a row of Operations that
// gives a device more, or less, than the design says.
func (s *PermissionSuite) TestEachOperationNeedsTheDesignsPermissions() {
	design := map[string][]Name{
		"createSession": {SessionCreate}, "openSocketSession": {SessionCreate, SessionVoice},
		"forkSession": {SessionCreate, SessionRead}, "resumeSession": {SessionRead, TurnCreate},
		"getSession": {SessionRead}, "watchSession": {SessionRead}, "querySessions": {SessionList},
		"updateSession": {SessionUpdate}, "stopSession": {SessionStop}, "deleteSession": {SessionDelete},
		"startSessionVoice": {SessionUpdate, SessionVoice}, "stopSessionVoice": {SessionUpdate},
		"addSessionTools": {SessionTools}, "removeSessionTool": {SessionTools},
		"answerConversationToolApproval": {ToolApprove}, "createResponse": {TurnCreate},
		"activateResponse": {TurnRewrite}, "rewindSession": {TurnRewrite},
		"listResponses": {SessionRead}, "getResponseBranch": {SessionRead},
		"listResponseSiblings": {SessionRead}, "listResponseItems": {SessionRead},
		"listUserMemories": {SessionMemory}, "listSessionMemories": {SessionMemory},
		"listScheduledTasks": {TaskRead}, "getScheduledTask": {TaskRead}, "listScheduledTaskRuns": {TaskRead},
		"updateScheduledTask": {TaskManage}, "deleteScheduledTask": {TaskManage},
		"pauseScheduledTask": {TaskManage}, "resumeScheduledTask": {TaskManage},
		"createGuestUser": {}, "getPrices": {}, "search": {SearchRun},
	}
	s.Len(Operations, len(design))
	for id, want := range design {
		s.ElementsMatch(want, Operations[id], id)
	}
	s.Equal(map[string][]Name{
		ReplaceResponse: {TurnRewrite}, ResponseVideos: {SessionVideo}, ResponseAudio: {SessionVoice},
		ResponseSettings: {TurnSettings}, ResponseFiles: {TurnFiles},
	}, Variants)
}

// declaredNames returns the value of every constant or variable of type Name in the package's source files,
// whether it is written as `X Name = "a.b"` or `X = Name("a.b")`.
func (s *PermissionSuite) declaredNames() []Name {
	files, err := filepath.Glob("*.go")
	s.Require().NoError(err)
	var declared []Name
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		s.Require().NoError(err)
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST && gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				typ, ok := value.Type.(*ast.Ident)
				typed := ok && typ.Name == "Name"
				for _, expr := range value.Values {
					if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
						if fun, ok := call.Fun.(*ast.Ident); ok && fun.Name == "Name" {
							expr, typed = call.Args[0], true
						}
					}
					if !typed {
						continue
					}
					literal, ok := expr.(*ast.BasicLit)
					s.Require().True(ok && literal.Kind == token.STRING, "%s: write a Name constant as a string literal", file)
					text, err := strconv.Unquote(literal.Value)
					s.Require().NoError(err)
					declared = append(declared, Name(text))
				}
			}
		}
	}
	return declared
}

func (s *PermissionSuite) contains(names []Name, name Name) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}
