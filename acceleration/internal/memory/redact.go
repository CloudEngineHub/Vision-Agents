package memory

import (
	"regexp"
	"slices"
	"sort"
	"strings"
)

// The placeholders that stand where payment card data was.
const (
	CardRemoved   = "[card number removed]"
	CodeRemoved   = "[code removed]"
	ExpiryRemoved = "[expiry removed]"
)

var (
	// digitRun is digits in groups as a card number is written: joined by one or two spaces, tabs
	// or no-break spaces, or by a dot, a hyphen, an en dash or an em dash with at most one space on
	// each side. A slash or a newline joins nothing, so a date beside a card starts a run of its own
	// at the slash.
	digitRun = regexp.MustCompile(`\d+(?:(?:[ \t\x{00A0}\x{202F}]{1,2}|[ \t\x{00A0}\x{202F}]?[.\x{2013}\x{2014}-][ \t\x{00A0}\x{202F}]?)\d+)*`)
	// digits is one group of a run.
	digits = regexp.MustCompile(`\d+`)
	// securityCode is a card's security code after the word for it, which is kept.
	securityCode = regexp.MustCompile(`(?i)\b(cvc2?|cvv2?|csc|cvn|security code|verification code)` + codeConnectors + `\d{3,4}\b`)
	// cardID is a code after "CID", which is also how a customer or channel id is named, so it is
	// a code only near a removed card.
	cardID = regexp.MustCompile(`(?i)\b(cid)` + codeConnectors + `\d{3,4}\b`)
	// bareCode is 3 or 4 digits said after a removed card or expiry with only spaces, tabs,
	// no-break spaces or commas between, as a code is when its word is left out ("4111 1111 1111 1111, 09/29, 737").
	bareCode = regexp.MustCompile(`(` + regexp.QuoteMeta(CardRemoved) + `|` + regexp.QuoteMeta(ExpiryRemoved) + `)([ \t\x{00A0}\x{202F},]+)\d{3,4}\b`)
	// expiryDate is a month and a year as a card's expiry is written.
	expiryDate = regexp.MustCompile(`\b(?:0?[1-9]|1[0-2])\s?/\s?(?:20\d{2}|\d{2})\b`)
	// expiryWord is a word that says the date beside it is an expiry.
	expiryWord = regexp.MustCompile(`(?i)\bexp(?:iry|ires?|ired|iration)?\b`)
	// splitBefore is the year of an expiry whose month a card took, and splitAfter the month of
	// one whose year it took.
	splitBefore = regexp.MustCompile(regexp.QuoteMeta(CardRemoved) + `\s?/\s?(?:20\d{2}|\d{2})\b`)
	splitAfter  = regexp.MustCompile(`\b(?:0?[1-9]|1[0-2])\s?/\s?` + regexp.QuoteMeta(CardRemoved))
	// cardRemoved is the placeholder a card number was replaced with.
	cardRemoved = regexp.MustCompile(regexp.QuoteMeta(CardRemoved))
)

// codeConnectors is what may stand between a code's word and its digits, in any number and order,
// as in `CVC is: 737`, `CVC (737)` or `"cvc":"737"`.
const codeConnectors = `((?:\s*(?:code|number|is|:|-|=|,|\(|"|'))*\s*)`

// expiryReach is how far, in bytes, a date may sit from a card number or an expiry word to be
// taken for the card's expiry, so a date said elsewhere in the same message stays as it is.
const expiryReach = 24

// Redact takes payment card data out of text written to a memory store. A memory is recalled
// into later conversations and kept long after the call, so a card number, its security code
// and its expiry are never written to one, whatever the person asked.
//
// A card number is 13 to 19 digits that pass the Luhn check, which keeps order and phone
// numbers as they are. An expiry is a month and year only near a card number or an expiry
// word, so other dates stay.
func Redact(text string) string {
	text = redactRuns(text)
	// A card may take the month or the year of an expiry beside it into its span, and what is left
	// of the date is still the card's.
	text = splitBefore.ReplaceAllString(text, CardRemoved+" "+ExpiryRemoved)
	text = splitAfter.ReplaceAllString(text, ExpiryRemoved+" "+CardRemoved)
	// Expiries go before codes, since a code's placeholder is longer than its digits and would
	// move a date after it out of expiryReach.
	text = redactExpiries(text)
	text = bareCode.ReplaceAllString(text, "${1}${2}"+CodeRemoved)
	text = redactCardIDs(text)
	return securityCode.ReplaceAllString(text, "${1}${2}"+CodeRemoved)
}

// redactCardIDs replaces the digits after "CID" that sit within expiryReach of a removed card.
func redactCardIDs(text string) string {
	cards := cardRemoved.FindAllStringIndex(text, -1)
	if len(cards) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, at := range cardID.FindAllStringSubmatchIndex(text, -1) {
		from, to := at[0]-expiryReach, at[1]+expiryReach
		next := sort.Search(len(cards), func(i int) bool { return cards[i][1] > from })
		if next == len(cards) || cards[next][0] >= to {
			continue
		}
		b.WriteString(text[last:at[5]])
		b.WriteString(CodeRemoved)
		last = at[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// redactRuns replaces the card numbers in each run of digit groups in text, keeping the rest of
// each run as it was written.
func redactRuns(text string) string {
	var b strings.Builder
	last := 0
	for _, at := range digitRun.FindAllStringIndex(text, -1) {
		groups := digits.FindAllStringIndex(text[at[0]:at[1]], -1)
		for _, group := range groups {
			group[0], group[1] = group[0]+at[0], group[1]+at[0]
		}
		card := markCards(text, groups)
		for i := 0; i < len(groups); i++ {
			if !card[i] {
				continue
			}
			b.WriteString(text[last:groups[i][0]])
			b.WriteString(CardRemoved)
			for i+1 < len(groups) && card[i+1] {
				i++
			}
			last = groups[i][1]
		}
	}
	b.WriteString(text[last:])
	return b.String()
}

// markCards marks the groups of a run that are part of a card number. A run may hold more than a
// card, such as a code said right after it, a number right before it or the month of its expiry,
// and a span joining part of the card with its neighbour can pass the Luhn check too, so every
// group of every span of whole groups of 13 to 19 digits that passes it is marked.
//
// A group of more than 19 digits is part of no such span, but may still hold a card written with
// nothing around it, so every window of 13 to 19 digits in it is tried and the whole group goes
// when one passes. A group of 13 to 19 digits is tried only whole, so an order number that fails
// the check stays.
func markCards(text string, groups [][]int) []bool {
	card := make([]bool, len(groups))
	for i, group := range groups {
		if group[1]-group[0] > 19 {
			card[i] = holdsCard([]byte(text[group[0]:group[1]]))
		}
	}
	var number []byte
	for start := range groups {
		number = number[:0]
		for end := start; end < len(groups); end++ {
			number = append(number, text[groups[end][0]:groups[end][1]]...)
			if len(number) > 19 {
				break
			}
			if len(number) >= 13 && luhn(number) {
				for in := start; in <= end; in++ {
					card[in] = true
				}
			}
		}
	}
	return card
}

// holdsCard reports whether any window of 13 to 19 digits of number passes the Luhn check.
func holdsCard(number []byte) bool {
	for start := range number {
		for end := start + 13; end <= min(start+19, len(number)); end++ {
			if luhn(number[start:end]) {
				return true
			}
		}
	}
	return false
}

// luhn reports whether digits pass the Luhn check every card number carries.
func luhn(digits []byte) bool {
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// redactExpiries replaces the dates that sit near a removed card number or an expiry word.
func redactExpiries(text string) string {
	anchors := expiryAnchors(text)
	var b strings.Builder
	last := 0
	for _, at := range expiryDate.FindAllStringIndex(text, -1) {
		from, to := at[0]-expiryReach, at[1]+expiryReach
		next := sort.Search(len(anchors), func(i int) bool { return anchors[i][1] > from })
		if next == len(anchors) || anchors[next][0] >= to {
			continue
		}
		b.WriteString(text[last:at[0]])
		b.WriteString(ExpiryRemoved)
		last = at[1]
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// expiryAnchors are where text holds a removed card number or an expiry word, in order. The word
// inside an expiry's own placeholder is not one, so text redacted again loses no other date.
func expiryAnchors(text string) [][]int {
	anchors := cardRemoved.FindAllStringIndex(text, -1)
	for _, at := range expiryWord.FindAllStringIndex(text, -1) {
		if at[0] > 0 && strings.HasPrefix(text[at[0]-1:], ExpiryRemoved) {
			continue
		}
		anchors = append(anchors, at)
	}
	slices.SortFunc(anchors, func(a, b []int) int { return a[0] - b[0] })
	return anchors
}
