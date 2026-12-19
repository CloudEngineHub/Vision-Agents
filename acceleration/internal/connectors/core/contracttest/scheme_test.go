package contracttest

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type FormsSuite struct {
	suite.Suite
}

func TestFormsSuite(t *testing.T) {
	suite.Run(t, new(FormsSuite))
}

func (s *FormsSuite) TestFormsIncludeLowercasePercentEscapesForEveryURLForm() {
	got := forms("a+b/c=d?e#f@g:h;i,j k")

	for _, want := range []string{
		"a%2bb%2fc%3dd%3fe%23f%40g%3ah%3bi%2cj+k",
		"a+b%2fc=d%3fe%23f@g:h%3bi%2cj%20k",
		"a+b/c=d%3fe%23f@g:h;i,j%20k",
		"a+b/c=d?e%23f@g:h;i,j%20k",
		"a+b%2fc=d%3fe%23f%40g%3ah;i,j%20k",
	} {
		s.Contains(got, want)
	}
	s.Contains(forms("X-Key%2FA"), "X-Key%2fA")
	s.NotContains(forms("X-Key%2FA"), "X-Key%2fa")
	s.NotContains(forms("X-Key%2FA"), "x-key%2fA")
	s.Contains(forms("X-Key%FA"), "X-Key%fa")
}

func (s *FormsSuite) TestFormsKeepInvalidPercentSequencesAndTrailingPercentExact() {
	got := forms("s%0F%9F%aF%fA%/F%:F%@F%`F%gF%GF%FG%F/%2")

	s.Contains(got, "s%0f%9f%af%fa%/F%:F%@F%`F%gF%GF%FG%F/%2")
	for _, unexpected := range []string{
		"s%0f%9f%af%fa%/f%:F%@F%`F%gF%GF%FG%F/%2",
		"s%0f%9f%af%fa%/F%:f%@F%`F%gF%GF%FG%F/%2",
		"s%0f%9f%af%fa%/F%:F%@f%`F%gF%GF%FG%F/%2",
		"s%0f%9f%af%fa%/F%:F%@F%`f%gF%GF%FG%F/%2",
		"s%0f%9f%af%fa%/F%:F%@F%`F%gf%GF%FG%F/%2",
		"s%0f%9f%af%fa%/F%:F%@F%`F%gF%Gf%FG%F/%2",
		"s%0f%9f%af%fa%/F%:F%@F%`F%gF%GF%fG%F/%2",
		"s%0f%9f%af%fa%/F%:F%@F%`F%gF%GF%FG%f/%2",
	} {
		s.NotContains(got, unexpected)
	}
}

func (s *FormsSuite) TestFormsIncludeLowercasePercentEscapesForQuotedAndJSONForms() {
	got := forms("X-Key%2FA\x01\"b\\c")

	s.Contains(got, `X-Key%2FA\x01\"b\\c`)
	s.Contains(got, `X-Key%2fA\x01\"b\\c`)
	s.Contains(got, `X-Key%2FA\u0001\"b\\c`)
	s.Contains(got, `X-Key%2fA\u0001\"b\\c`)
	s.NotContains(got, `X-Key%2fa\x01\"b\\c`)
	s.NotContains(got, `X-Key%2fa\u0001\"b\\c`)
	s.NotContains(got, `x-key%2fA\u0001\"b\\c`)
}
