package errcode

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/suite"
)

type ErrcodeSuite struct {
	suite.Suite
	// declaredCodes contains the value of each string constant of errcode.go.
	declaredCodes map[string]bool
}

func TestErrcodeSuite(t *testing.T) {
	suite.Run(t, new(ErrcodeSuite))
}

func (s *ErrcodeSuite) SetupSuite() {
	file, err := parser.ParseFile(token.NewFileSet(), "errcode.go", nil, 0)
	s.Require().NoError(err)
	s.declaredCodes = map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			value, err := strconv.Unquote(literal.Value)
			s.Require().NoError(err)
			s.declaredCodes[value] = true
		}
		return true
	})
}

// A code that has no entry and is not excluded is not on the error codes page.
func (s *ErrcodeSuite) TestEveryCodeHasAnEntryOrIsExcluded() {
	listedCodes := map[string]bool{}
	for _, entry := range Entries {
		listedCodes[entry.Code] = true
		s.True(s.declaredCodes[entry.Code], "%s has an entry but is not a constant of errcode.go", entry.Code)
	}
	for _, code := range ExcludedCodes {
		listedCodes[code] = true
		s.True(s.declaredCodes[code], "%s is excluded but is not a constant of errcode.go", code)
	}
	for code := range s.declaredCodes {
		s.True(listedCodes[code], "%s has no entry in Entries and is not in ExcludedCodes", code)
	}
}

func (s *ErrcodeSuite) TestNoCodeIsBothListedAndExcluded() {
	for _, entry := range Entries {
		s.NotContains(ExcludedCodes, entry.Code, "%s has an entry and is excluded", entry.Code)
	}
}

// With two entries for one code, the page has two sections with the same anchor.
func (s *ErrcodeSuite) TestEachCodeHasOneEntry() {
	seenCodes := map[string]bool{}
	for _, entry := range Entries {
		s.False(seenCodes[entry.Code], "%s has more than one entry", entry.Code)
		seenCodes[entry.Code] = true
	}
}

// The docs pages accept only ASCII text.
func (s *ErrcodeSuite) TestADescriptionHasOnlyASCII() {
	for _, entry := range Entries {
		s.NotEmpty(entry.Description, entry.Code)
		for _, r := range entry.Description {
			s.Less(r, rune(utf8.RuneSelf), "%s has the character %q", entry.Code, r)
		}
	}
}

func (s *ErrcodeSuite) TestTheDocURLOfACodeIsItsSectionOfThePage() {
	s.Equal("https://getstream.io/agents/docs/api/errors/#no_limit", DocURL("no_limit"))
}
