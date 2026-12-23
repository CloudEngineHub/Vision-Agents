package memory

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// RedactPropertySuite says what holds for every card number, however it is written and whatever
// is said around it, rather than for the cases someone thought of.
type RedactPropertySuite struct {
	suite.Suite
	random *rand.Rand
}

func TestRedactPropertySuite(t *testing.T) {
	suite.Run(t, new(RedactPropertySuite))
}

func (s *RedactPropertySuite) SetupTest() {
	s.random = rand.New(rand.NewPCG(5360, 2026))
}

func (s *RedactPropertySuite) TestNoFourDigitsOfACardSurviveWhateverIsSaidAroundIt() {
	for range 5000 {
		var cards, pieces []string
		for range 1 + s.random.IntN(3) {
			card := s.card()
			cards = append(cards, card)
			pieces = append(pieces, s.written(card))
		}
		for range s.random.IntN(5) {
			pieces = append(pieces, s.neighbour())
		}
		s.random.Shuffle(len(pieces), func(i, j int) { pieces[i], pieces[j] = pieces[j], pieces[i] })

		s.noCardDigitsSurvive(pieces, cards, []string{" ", " ", ", ", " and ", "\n", "; exp ", "/"})
	}
}

// A date beside a card shares its run when only a space parts them, and a slash joins the card to
// the date's other half, so these are tried on their own and many times.
func (s *RedactPropertySuite) TestNoFourDigitsOfACardSurviveBesideADate() {
	for range 20000 {
		card := s.card()
		date := []string{fmt.Sprintf("%d/%02d", 1+s.random.IntN(12), s.random.IntN(100)), fmt.Sprintf("%02d/20%02d", 1+s.random.IntN(12), s.random.IntN(100))}[s.random.IntN(2)]
		pieces := []string{s.written(card), date}
		if s.random.IntN(2) == 0 {
			pieces[0], pieces[1] = pieces[1], pieces[0]
		}
		// A month said before the card, with a slash, makes the card's first group the year of a
		// date.
		if s.random.IntN(2) == 0 {
			pieces = append([]string{fmt.Sprint(1 + s.random.IntN(12))}, pieces...)
		}
		if s.random.IntN(2) == 0 {
			pieces = append(pieces, s.digits(1+s.random.IntN(6)))
		}

		s.noCardDigitsSurvive(pieces, []string{card}, []string{" ", "/"})
	}
}

// noCardDigitsSurvive says pieces joined by any of joiners, and fails if four digits in a row of
// any of cards are left after Redact. Four digits that the text around the cards also holds may
// stay, since they are not only the card's.
func (s *RedactPropertySuite) noCardDigitsSurvive(pieces, cards, joiners []string) {
	said, around := s.joined(pieces, cards, joiners)
	redacted := Redact(said)

	kept := quadsOf(around)
	left := quadsOf(redacted)
	for _, card := range cards {
		for at := 0; at+4 <= len(card); at++ {
			quad := card[at : at+4]
			if kept[quad] {
				continue
			}
			s.Require().Falsef(left[quad], "%q of card %s survived in %q, said as %q", quad, card, redacted, said)
		}
	}
}

// card is a number of 13 to 19 digits that passes the Luhn check.
func (s *RedactPropertySuite) card() string {
	length := 13 + s.random.IntN(7)
	number := make([]byte, length)
	for i := range length - 1 {
		number[i] = byte('0' + s.random.IntN(10))
	}
	for check := byte('0'); check <= '9'; check++ {
		number[length-1] = check
		if luhn(number) {
			break
		}
	}
	return string(number)
}

// written is a card as a person may write it: in groups of any size, joined by one separator, or
// with none.
func (s *RedactPropertySuite) written(card string) string {
	if s.random.IntN(5) == 0 {
		return card
	}
	separators := []string{" ", "-", ".", "  ", "\t", "\u00a0", "\u202f", "\u2013", "\u2014", " - "}
	separator := separators[s.random.IntN(len(separators))]
	var groups []string
	for rest := card; rest != ""; {
		size := min(len(rest), 1+s.random.IntN(6))
		if s.random.IntN(2) == 0 {
			size = min(len(rest), 4)
		}
		groups = append(groups, rest[:size])
		rest = rest[size:]
	}
	return strings.Join(groups, separator)
}

// neighbour is something said beside a card: its expiry, its code, an order number, a phone
// number or another number.
func (s *RedactPropertySuite) neighbour() string {
	switch s.random.IntN(6) {
	case 0:
		return fmt.Sprintf("%02d/%02d", 1+s.random.IntN(12), s.random.IntN(100))
	case 1:
		return fmt.Sprintf("%d/20%02d", 1+s.random.IntN(12), s.random.IntN(100))
	case 2:
		return fmt.Sprintf("CVC %03d", s.random.IntN(1000))
	case 3:
		return s.digits(16)
	case 4:
		return fmt.Sprintf("+1 %03d-%03d-%04d", s.random.IntN(1000), s.random.IntN(1000), s.random.IntN(10000))
	default:
		return s.digits(1 + s.random.IntN(6))
	}
}

func (s *RedactPropertySuite) digits(n int) string {
	number := make([]byte, n)
	for i := range number {
		number[i] = byte('0' + s.random.IntN(10))
	}
	return string(number)
}

// joined says pieces one after another, each joined to the last by one of joiners, and returns
// it with what it says around the cards: the same text with each card replaced by a word.
func (s *RedactPropertySuite) joined(pieces, cards, joiners []string) (string, string) {
	written := map[string]bool{}
	for _, card := range cards {
		written[card] = true
	}
	var said, around strings.Builder
	for i, piece := range pieces {
		if i > 0 {
			joiner := joiners[s.random.IntN(len(joiners))]
			said.WriteString(joiner)
			around.WriteString(joiner)
		}
		said.WriteString(piece)
		if written[digitsOf(piece)] {
			around.WriteString("card")
			continue
		}
		around.WriteString(piece)
	}
	return said.String(), around.String()
}

// quadsOf is every four digits in a row in text, counting digits joined by a separator as in a
// row.
func quadsOf(text string) map[string]bool {
	quads := map[string]bool{}
	for _, run := range digitRun.FindAllString(text, -1) {
		number := digitsOf(run)
		for at := 0; at+4 <= len(number); at++ {
			quads[number[at:at+4]] = true
		}
	}
	return quads
}

// digitsOf is the digits of text, in order.
func digitsOf(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, text)
}
