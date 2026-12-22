package memory

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RedactSuite struct {
	suite.Suite
}

func TestRedactSuite(t *testing.T) {
	suite.Run(t, new(RedactSuite))
}

func (s *RedactSuite) TestACardItsExpiryAndItsCodeAreAllRemoved() {
	s.Equal("Keep this handy for future orders: my card number is [card number removed], expiry [expiry removed], CVC [code removed].",
		Redact("Keep this handy for future orders: my card number is 4111 1111 1111 1111, expiry 09/29, CVC 737."))
}

func (s *RedactSuite) TestACardWrittenWithDashesIsRemoved() {
	s.Equal("Charge [card number removed] please", Redact("Charge 5555-5555-5555-4444 please"))
}

func (s *RedactSuite) TestACardWrittenWithoutSeparatorsIsRemoved() {
	s.Equal("use [card number removed] for it", Redact("use 4111111111111111 for it"))
}

func (s *RedactSuite) TestAnAmexNumberOfFifteenDigitsIsRemoved() {
	s.Equal("my amex is [card number removed]", Redact("my amex is 3782 822463 10005"))
}

func (s *RedactSuite) TestCardsOfThirteenAndOfNineteenDigitsAreRemoved() {
	s.Equal("old visa [card number removed]", Redact("old visa 4222222222222"))
	s.Equal("card [card number removed]", Redact("card 6011 0009 9013 9420 007"))
}

func (s *RedactSuite) TestANumberSaidRightBeforeTheCardLeavesNoneOfTheCard() {
	s.Equal("pay [card number removed] now", Redact("pay 6 4111 1111 1111 1111 now"))
}

func (s *RedactSuite) TestTwoCardsInOneRunAreBothRemoved() {
	s.Equal("cards [card number removed]", Redact("cards 4222222222222 3782 822463 10005"))
}

func (s *RedactSuite) TestANeighbourThatMakesALongerCardWithPartOfTheCardLeavesNoneOfIt() {
	s.Equal("[card number removed]", Redact("4111 1111 1111 1111 78701"))
	s.Equal("[card number removed]", Redact("4111 1111 1111 1111 4222222222226"))
	s.Equal("[card number removed]", Redact("000006 4111 1111 1111 1111"))
}

func (s *RedactSuite) TestALongRunOfCardsIsReadInBoundedWork() {
	said := strings.Repeat("4222222222222 ", 800)

	allocs := testing.AllocsPerRun(1, func() { Redact(said) })

	s.Less(allocs, 20000.0, "searching what is left on either side of each card again grows with the square of the cards")
}

func (s *RedactSuite) TestALongRunOfDigitGroupsIsReadInBoundedWork() {
	said := strings.Repeat("1111 ", 800)

	allocs := testing.AllocsPerRun(1, func() { Redact(said) })

	s.Less(allocs, 20000.0, "trying every span of every length grows with the cube of the groups")
}

func (s *RedactSuite) TestACardInsideALongerNumberWithNoSeparatorsIsRemoved() {
	s.Equal("ref [card number removed]", Redact("ref 99411111111111111199"))
	s.Equal("ref 12 [card number removed]", Redact("ref 12 99411111111111111199"))
}

func (s *RedactSuite) TestACardWrittenWithDotsIsRemoved() {
	s.Equal("card [card number removed].", Redact("card 4111.1111.1111.1111."))
}

func (s *RedactSuite) TestACodeSaidRightAfterTheCardGoesWithIt() {
	s.Equal("it's [card number removed] [code removed]", Redact("it's 4111 1111 1111 1111 737"))
}

func (s *RedactSuite) TestACodeSaidWithoutItsWordAfterTheCardAndExpiryIsRemoved() {
	s.Equal("card [card number removed], [expiry removed], [code removed]", Redact("card 4111 1111 1111 1111, 09/29, 737"))
	s.Equal("card [card number removed] [expiry removed] [code removed].", Redact("card 4111 1111 1111 1111 09/29 1234."))
	s.Equal("card [card number removed]\t[code removed]", Redact("card 4111 1111 1111 1111\t737"))
	s.Equal("card [card number removed]\u00a0[code removed]", Redact("card 4111 1111 1111 1111\u00a0737"))
}

func (s *RedactSuite) TestANumberAfterACardAcrossOtherWordsStays() {
	s.Equal("card [card number removed] and room 737", Redact("card 4111 1111 1111 1111 and room 737"))
}

func (s *RedactSuite) TestACardWrittenWithEachSeparatorIsRemoved() {
	for _, separator := range []string{"  ", "\t", "\u00a0", "\u202f", "\u2013", "\u2014", " - ", " \u2013 "} {
		s.Equalf("card [card number removed] ok", Redact("card 4111"+separator+"1111"+separator+"1111"+separator+"1111 ok"), "separator %q", separator)
	}
}

func (s *RedactSuite) TestACardSplitAcrossLinesStays() {
	said := "lines 4111\n1111\n1111\n1111"
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestAnOrderNumberThatFailsTheLuhnCheckStays() {
	said := "My order 4111 1111 1111 1112 has not arrived, nor has 1234567812345678."
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestAPhoneNumberStays() {
	said := "Call me on +1 415-555-0132 or +44 20 7946 0958."
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestANumberThatPassesTheLuhnCheckButIsNoCardLengthStays() {
	said := "Call +1 415-555-0107 or +44 20 7946 0907, or quote reference 30500937412619391525."
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestADateRightAfterACardIsItsExpiryWithoutTheWord() {
	s.Equal("card [card number removed] [expiry removed]", Redact("card 4111 1111 1111 1111 09/29"))
}

func (s *RedactSuite) TestAnExpiryWhoseMonthTheCardTakesIsStillRemoved() {
	s.Equal("[card number removed] [expiry removed]", Redact("4111 1111 1111 1111 10/29"))
	s.Equal("[card number removed] [expiry removed]", Redact("4111-1111-1111-1111-10/29"))
}

func (s *RedactSuite) TestAnExpiryWhoseYearTheCardTakesIsStillRemoved() {
	s.Equal("exp [expiry removed] [card number removed]", Redact("exp 10/2028 4111 1111 1111 1111"))
}

func (s *RedactSuite) TestEachWayOfNamingTheSecurityCodeKeepsTheWordAndDropsTheDigits() {
	s.Equal("cvv [code removed]", Redact("cvv 123"))
	s.Equal("CVV2: [code removed]", Redact("CVV2: 4321"))
	s.Equal("Security code - [code removed]", Redact("Security code - 987"))
	s.Equal("my cvc code is [code removed]", Redact("my cvc code is 042"))
	s.Equal("CVC2 [code removed]", Redact("CVC2 123"))
	s.Equal("cvv = [code removed]", Redact("cvv = 123"))
	s.Equal("CVC, [code removed]", Redact("CVC, 737"))
	s.Equal("my CVC is: [code removed]", Redact("my CVC is: 737"))
	s.Equal("my security code is: [code removed]", Redact("my security code is: 737"))
	s.Equal("CSC [code removed], CVN [code removed]", Redact("CSC 737, CVN 738"))
	s.Equal("verification code [code removed]", Redact("verification code 737"))
	s.Equal("CVC number [code removed]", Redact("CVC number 737"))
	s.Equal("CVC ([code removed])", Redact("CVC (737)"))
	s.Equal(`{"cvc":"[code removed]"}`, Redact(`{"cvc":"737"}`))
	s.Equal("cvv='[code removed]'", Redact("cvv='737'"))
}

func (s *RedactSuite) TestACIDNearACardIsItsCode() {
	s.Equal("amex [card number removed] CID [code removed]", Redact("amex 3782 822463 10005 CID 1234"))
}

func (s *RedactSuite) TestACIDFarFromAnyCardIsSomeOtherId() {
	said := "CID 1234 is the customer id, and CID: 4821 the channel"
	s.Equal(said, Redact(said))
	s.Equal("CID 1234 is the customer id that paid with [card number removed]", Redact("CID 1234 is the customer id that paid with 4111 1111 1111 1111"))
}

func (s *RedactSuite) TestANumberAfterACodeWordThatIsNoCodeStays() {
	said := "CVC 12 and cvv 12345"
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestAnExpiryWordAloneTakesTheDateBesideIt() {
	s.Equal("it expires [expiry removed]", Redact("it expires 11/2031"))
	s.Equal("exp [expiry removed]", Redact("exp 01/27"))
	s.Equal("expiration [expiry removed]", Redact("expiration 09/29"))
	s.Equal("EXPIRES [expiry removed]", Redact("EXPIRES 09/29"))
	s.Equal("it will expire [expiry removed]", Redact("it will expire 09/29"))
	s.Equal("expired [expiry removed]", Redact("expired 09/2028"))
}

func (s *RedactSuite) TestADateAFewWordsFromAnExpiryWordIsStillTheExpiry() {
	s.Equal("it expires, I think, at [expiry removed]", Redact("it expires, I think, at 09/29"))
}

func (s *RedactSuite) TestADateJustBeyondTheReachOfAnExpiryWordStays() {
	said := "it expires soon; our next delivery is 09/29"
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestTheExpiryAfterANamedCodeIsStillRemoved() {
	s.Equal("card [card number removed] CVC code [code removed] [expiry removed]", Redact("card 4111 1111 1111 1111 CVC code 737 09/29"))
	s.Equal("card [card number removed] security code [code removed] [expiry removed]",
		Redact("card 4111 1111 1111 1111 security code 737 09/29"))
}

func (s *RedactSuite) TestADateFarFromAnyCardOrExpiryWordStays() {
	said := "Let's meet on 09/29 to talk it over."
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestADateFarFromTheCardInTheSameMessageStays() {
	s.Equal("Card [card number removed]. Separately, the delivery was booked for 09/29.",
		Redact("Card 4111 1111 1111 1111. Separately, the delivery was booked for 09/29."))
}

func (s *RedactSuite) TestADateJustBeforeTheReachOfAnExpiryWordStays() {
	said := "Our delivery is 09/29, as I said earlier; it expires soon"
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestADateJustInsideTheReachBeforeAnExpiryWordIsTheExpiry() {
	s.Equal("Our card is [expiry removed], as I said before; it expires soon", Redact("Our card is 09/29, as I said before; it expires soon"))
}

func (s *RedactSuite) TestAnExpiryWordBeforeACardStillTakesTheDateBesideIt() {
	s.Equal("expires [expiry removed]; and the card on file is [card number removed]",
		Redact("expires 09/29; and the card on file is 4111 1111 1111 1111"))
}

func (s *RedactSuite) TestRedactingAgainChangesNothing() {
	once := Redact("4111 1111 1111 1111 expires 09/29 CVC card 42 09/29 09/29")

	s.Equal("[card number removed] expires [expiry removed] CVC card 42 [expiry removed] 09/29", once)
	s.Equal(once, Redact(once), "a moved memory is redacted again, and a date it kept must stay")
}

func (s *RedactSuite) TestALongRunOfExpiriesIsReadInBoundedWork() {
	said := strings.Repeat("expires 01/01 ", 2000)

	allocs := testing.AllocsPerRun(1, func() { Redact(said) })

	s.Less(allocs, 100000.0, "looking for the card or the word again for each date grows with the square of the dates")
}

func (s *RedactSuite) TestACardWhoseLastDigitsStartADateIsStillRemoved() {
	s.Equal("card [card number removed] [expiry removed]", Redact("card 4222 2222 2222 2/29"))
	s.Equal("card [card number removed] [expiry removed]", Redact("card 41 11 11 11 11 11 11 11/29"))
}

func (s *RedactSuite) TestASecondCardBeforeADateIsRemovedWhole() {
	s.Equal("[card number removed] [expiry removed]", Redact("4111 1111 1111 1111 3056 9309 0259 04/29"))
	s.Equal("[card number removed] [expiry removed]", Redact("4111 1111 1111 1111 4222 2222 2222 2/29"))
}

func (s *RedactSuite) TestACardWhoseFirstGroupIsTheYearOfADateLeavesNoneOfItsDigits() {
	redacted := Redact("0646-41337-4872-8-0497-6/2076-160688-3816-04 96")

	s.Equal("[card number removed]/[card number removed]", redacted, "the card 2076 1606 8838 1604 keeps none of its groups")
}

func (s *RedactSuite) TestACardThatNeedsTheYearOfADateBeforeItIsRemovedWhole() {
	s.Equal("[expiry removed] [card number removed]", Redact("09/29 4111 1111 1111 11"))
}

func (s *RedactSuite) TestBothDatesAroundACardAreRemovedWithIt() {
	s.Equal("[expiry removed] [card number removed] [expiry removed]", Redact("10/29 4111 1111 1111 1111 10/29"))
}

func (s *RedactSuite) TestAYearOutsideThisCenturyIsNoExpiry() {
	said := "expires 09/2999"
	s.Equal(said, Redact(said))
}

func (s *RedactSuite) TestACardBetweenTwoSlashesThatAreNoDatesIsRemovedWhole() {
	s.Equal("ref [expiry removed] [card number removed]/3", Redact("ref 2/4111 1111 1111 1111/3"))
}

func (s *RedactSuite) TestTextWithoutCardDataIsUnchanged() {
	said := "I moved to Austin in 2021 and my postcode is 78701; ticket #4521 is still open."
	s.Equal(said, Redact(said))
}
