package llmrouter

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// directCallers are the only non-test files allowed to call llmrouter.Direct, because they
// serve direct non-agent LLM traffic that has no agent config or session policy behind it.
// Agent-related work must build requests through ForConfig, ForAgent or ForOwner so region
// and data policy cannot be omitted by accident.
var directCallers = map[string]string{
	"internal/api/streamws.go": "direct WebSocket LLM endpoint without an agent config",
	"cmd/chat/main.go":         "interactive CLI tool without an agent config",
}

type RequestGuardSuite struct {
	suite.Suite
}

func TestRequestGuardSuite(t *testing.T) {
	suite.Run(t, new(RequestGuardSuite))
}

func (s *RequestGuardSuite) TestOnlyDirectEndpointsCallDirect() {
	root := filepath.Join("..", "..")
	files := token.NewFileSet()
	var unexpected []string

	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			relative, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			slash := filepath.ToSlash(relative)
			if _, allowed := directCallers[slash]; allowed {
				return nil
			}
			parsed, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(parsed, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "Direct" {
					return true
				}
				ident, ok := selector.X.(*ast.Ident)
				if ok && ident.Name == "llmrouter" {
					unexpected = append(unexpected, files.Position(call.Pos()).String())
				}
				return true
			})
			return nil
		})
		s.Require().NoError(err)
	}

	slices.Sort(unexpected)
	s.Empty(unexpected, "agent-related code must use llmrouter.ForConfig, ForAgent or ForOwner rather than llmrouter.Direct")
}
