package phone

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nyaruka/phonenumbers"

	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/region"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/sipuri"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// National is a number's digits after its country code, as a vendor's search takes them, or
// empty when it cannot be parsed.
func National(e164 string) string {
	parsed, err := phonenumbers.Parse(strings.TrimSpace(e164), "")
	if err != nil {
		return ""
	}
	return phonenumbers.GetNationalSignificantNumber(parsed)
}

// Country is the ISO 3166-1 alpha-2 region of a number (region.Of), since the price of a text
// or a minute depends on it. For a SIP address it is sipuri.Country.
func Country(e164 string) string {
	if sipuri.Is(e164) {
		return sipuri.Country
	}
	return region.Of(e164)
}

// soldIn are the countries numbers are sold in. A number elsewhere waits on documents and a
// carrier's review before it works, while a bought number is taken to work at once.
var soldIn = []string{"US", "CA"}

// sold refuses a country numbers are not sold in, before any vendor is asked.
func sold(country string) error {
	if slices.Contains(soldIn, strings.ToUpper(country)) {
		return nil
	}
	if country == "" {
		return stack.Wrap(Invalid(errors.New("numbers outside the US and Canada are not for sale")))
	}
	return stack.Wrap(Invalid(fmt.Errorf("numbers in the country %q are not for sale: use %s",
		quote.Value(country), quote.OneOf(soldIn))))
}

// calledIn lists the countries the vendor accounts may call. It is separate from soldIn,
// because each list grows on its own.
var calledIn = []string{"US", "CA"}

// called refuses a call to a country outside calledIn before a vendor is asked.
// It lets through calls on a SIP trunk and +1 numbers with no known country.
func called(vendor, to string) error {
	if vendor == SIPTrunkVendor {
		return nil
	}
	country := Country(to)
	if slices.Contains(calledIn, country) {
		return nil
	}
	// The phone library gives no country to a North American area code newer than itself.
	if country == "" && strings.HasPrefix(to, "+1") {
		return nil
	}
	refused := "to must be a number in " + quote.OneOf(calledIn)
	if country != "" {
		refused += fmt.Sprintf(", not in %q", country)
	}
	return stack.Wrap(notDialable{marked{errors.New(refused), ErrDestinationRefused}})
}
