package quote

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type QuoteSuite struct {
	suite.Suite
}

func TestQuoteSuite(t *testing.T) {
	suite.Run(t, new(QuoteSuite))
}

// The one place the number is checked: every other test and caller uses Limit.
func (s *QuoteSuite) TestTheLimitIs200Bytes() {
	s.Equal(200, Limit)
}

func (s *QuoteSuite) TestAChoiceNamesEachValue() {
	s.Equal(`"US"`, OneOf([]string{"US"}))
	s.Equal(`"US" or "CA"`, OneOf([]string{"US", "CA"}))
	s.Equal(`"US", "CA" or "GB"`, OneOf([]string{"US", "CA", "GB"}))
}

func (s *QuoteSuite) TestAShortValueIsQuotedWhole() {
	s.Equal("transfer", Value("transfer"))
}

func (s *QuoteSuite) TestAValueAtTheLimitIsQuotedWhole() {
	atLimit := strings.Repeat("n", Limit)

	s.Equal(atLimit, Value(atLimit))
}

func (s *QuoteSuite) TestAValueOneBytePastTheLimitLosesThatByte() {
	s.Equal(strings.Repeat("n", Limit), Value(strings.Repeat("n", Limit+1)))
}

// The cut falls inside the second byte of the last character, so it moves back to its start.
func (s *QuoteSuite) TestACharacterCrossingTheLimitIsDroppedWhole() {
	s.Equal(strings.Repeat("n", Limit-1), Value(strings.Repeat("n", Limit-1)+"é"+"tail"))
}

func (s *QuoteSuite) TestTextThatIsNotUTF8IsStillCutNearTheLimit() {
	text := strings.Repeat("\x80", Limit*2)

	s.Len(CutAtRune(text, Limit), Limit-3)
}

// A limit smaller than the bytes a character takes must not move the cut below zero.
func (s *QuoteSuite) TestALimitBelowACharacterCutsNotUTF8TextToNothing() {
	for _, limit := range []int{0, 1, 2} {
		s.Equal("", CutAtRune("\x80\x80\x80\x80", limit), "limit %d", limit)
	}
}
