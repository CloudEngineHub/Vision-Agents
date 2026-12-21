package core

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/suite"
)

const (
	advLowerUnit = "aaaa%2f"
	advUpperUnit = "aaaa%2F"
	advLowerTail = "AAAA%2f"
	advUpperTail = "AAAA%2F"
)

type ErrorBodySuite struct {
	suite.Suite
}

func TestErrorBodySuite(t *testing.T) {
	suite.Run(t, new(ErrorBodySuite))
}

func (s *ErrorBodySuite) TestPathEscapeByteTableAndEscapedCharacters() {
	for b := range 256 {
		raw := string([]byte{byte(b)})
		escaped := url.PathEscape(raw)
		for i := 0; i < len(escaped); i++ {
			c := escaped[i]
			s.GreaterOrEqual(c, byte(0x20), "byte 0x%02x produced control char", b)
			s.Less(c, byte(0x7f), "byte 0x%02x produced non-ASCII char", b)
			s.NotContains(`"\/<>'`, string(c), "byte 0x%02x produced escaped char %q", b, c)
		}
		for _, form := range jsonEscaped(escaped) {
			if b == '&' {
				s.Contains([]string{escaped, `\u0026`}, form)
			} else {
				s.Equal(escaped, form, "byte 0x%02x differed under jsonEscaped", b)
			}
		}
		expectedLiteral := isUnreserved(byte(b)) || strings.IndexByte(pathEscapedExtras, byte(b)) >= 0
		s.Equal(expectedLiteral, escaped == raw, "pathEscapedExtras byte 0x%02x", b)
		s.Equal(len(escaped), pathEscapeLen(raw), "pathEscapeLen byte 0x%02x", b)
		s.Equal(len(url.QueryEscape(raw)), queryEscapeLen(raw), "queryEscapeLen byte 0x%02x", b)
		s.Equal(len(html4Replacer.Replace(raw)), htmlEscapedLen(raw, false), "htmlEscapedLen(false) byte 0x%02x", b)
		s.Equal(len(html.EscapeString(raw)), htmlEscapedLen(raw, true), "htmlEscapedLen(true) byte 0x%02x", b)
		if isECUnreserved(byte(b)) {
			s.Equal(raw, encodeURIComponent(raw, 1), "encodeURIComponent literal byte 0x%02x", b)
		} else {
			s.Equal(fmt.Sprintf("%%%02X", b), encodeURIComponent(raw, 3), "encodeURIComponent escaped byte 0x%02x", b)
		}
	}
}

func (s *ErrorBodySuite) TestRedactionFromLargeInputsAvoidsAmplification() {
	slash100K := strings.Repeat("/", 100_000)
	bytes, allocs := measureAlloc(func() {
		forms := redactionFrom([]string{slash100K})
		s.NotEmpty(forms)
	})
	// Before the fix, 100 KB of '/' allocated ~43.7 MB and ~158 allocs.
	s.Less(bytes, uint64(12<<20))
	s.Less(allocs, uint64(58))

	slash10K := strings.Repeat("/", 10_000)
	singleBytes, singleAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{"other", slash10K})
	})
	dupBytes, dupAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{"other", slash10K, slash10K})
	})
	s.LessOrEqual(dupAllocs, singleAllocs+10)
	s.LessOrEqual(dupBytes, singleBytes+256<<10)

	bang10K := strings.Repeat("!", 10_000)
	bangBytes, bangAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{bang10K})
	})
	s.Less(bangBytes, uint64(760_000))
	s.Less(bangAllocs, uint64(45))

	space100K := strings.Repeat(" ", 100_000)
	spaceBytes, spaceAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{space100K})
	})
	s.Less(spaceBytes, uint64(7_600_000))
	s.Less(spaceAllocs, uint64(52))

	slash30KPlus9KAmp := strings.Repeat("/", 30_000) + strings.Repeat("+", 9_000) + "&"
	ampMaxBytes, ampMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{slash30KPlus9KAmp}, 100_000)
	})
	s.Less(ampMaxBytes, uint64(3_050_000))
	s.Less(ampMaxAllocs, uint64(48))

	spaceAmp10K := strings.Repeat(" &", 10_000)
	spaceAmpBytes, spaceAmpAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{spaceAmp10K})
	})
	s.Less(spaceAmpBytes, uint64(5_600_000))
	s.Less(spaceAmpAllocs, uint64(90))

	bangSlash10K := strings.Repeat("!/", 10_000)
	bangSlashBytes, bangSlashAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{bangSlash10K})
	})
	s.Less(bangSlashBytes, uint64(2_600_000))
	s.Less(bangSlashAllocs, uint64(58))

	// redactionFromMax cuts oversized inputs before escaping so bounded prefix forms never allocate full escaped strings.
	quote10K := strings.Repeat("'", 10_000)
	quoteMaxBytes, quoteMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{quote10K}, 10_000)
	})
	s.Less(quoteMaxBytes, uint64(160_000))
	s.Less(quoteMaxAllocs, uint64(34))

	slashMaxBytes, slashMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{slash10K}, 10_000)
	})
	s.Less(slashMaxBytes, uint64(220_000))
	s.Less(slashMaxAllocs, uint64(42))

	comma10K := strings.Repeat(",", 10_000)
	commaMaxBytes, commaMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{comma10K}, 10_000)
	})
	s.Less(commaMaxBytes, uint64(200_000))
	s.Less(commaMaxAllocs, uint64(42))

	spaceComma10K := strings.Repeat(" ,", 10_000)
	spaceCommaBytes, spaceCommaAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{spaceComma10K})
	})
	s.Less(spaceCommaBytes, uint64(2_200_000))
	s.Less(spaceCommaAllocs, uint64(58))

	ampOnly10K := strings.Repeat("&", 10_000)
	ampOnlyMaxBytes, ampOnlyMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{ampOnly10K}, 10_000)
	})
	s.Less(ampOnlyMaxBytes, uint64(290_000))
	s.Less(ampOnlyMaxAllocs, uint64(38))

	lt10K := strings.Repeat("<", 10_000)
	ltMaxBytes, ltMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{lt10K}, 10_000)
	})
	s.Less(ltMaxBytes, uint64(340_000))
	s.Less(ltMaxAllocs, uint64(46))

	dq40K := strings.Repeat(`"`, 40_000)
	dqMaxBytes, dqMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{dq40K}, 40_000)
	})
	s.Less(dqMaxBytes, uint64(510_000))
	s.Less(dqMaxAllocs, uint64(36))

	spaceAt40K := strings.Repeat(" ", 40_000) + "@"
	spaceAtMaxBytes, spaceAtMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{spaceAt40K}, 40_003)
	})
	s.Less(spaceAtMaxBytes, uint64(400_000))
	s.Less(spaceAtMaxAllocs, uint64(38))

	spaceBang40K := strings.Repeat(" ", 40_000) + "!"
	spaceBangMax40Bytes, spaceBangMax40Allocs := measureAlloc(func() {
		_ = redactionFromMax([]string{spaceBang40K}, 40_001)
	})
	s.Less(spaceBangMax40Bytes, uint64(420_000))
	s.Less(spaceBangMax40Allocs, uint64(38))

	spaceBangMax120Bytes, spaceBangMax120Allocs := measureAlloc(func() {
		_ = redactionFromMax([]string{spaceBang40K}, 120_001)
	})
	s.Less(spaceBangMax120Bytes, uint64(1_150_000))
	s.Less(spaceBangMax120Allocs, uint64(40))

	spaceSlash10K := strings.Repeat(" /", 10_000)
	spaceSlashMaxBytes, spaceSlashMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{spaceSlash10K}, 60_000)
	})
	s.Less(spaceSlashMaxBytes, uint64(1_100_000))
	s.Less(spaceSlashMaxAllocs, uint64(58))
}

func (s *ErrorBodySuite) TestRedactionFromMaxSkipsOversizedForms() {
	const slashSecret = "a/b"
	s.Empty(redactionFromMax([]string{slashSecret}, 2))

	forms4 := redactionFromMax([]string{slashSecret}, 4)
	s.Len(forms4, 2) // "a\/b" and "a/b"

	forms6 := redactionFromMax([]string{slashSecret}, 6)
	s.Len(forms6, 3) // "a%2fb", "a\/b", "a/b"

	forms5Slash := redactionFromMax([]string{slashSecret}, 5)
	s.Len(forms5Slash, 3) // "a%2fb", "a\/b", "a/b"
	s.Equal("a%2fb", forms5Slash[0].text)

	forms5Space := redactionFromMax([]string{"c d"}, 5)
	s.Len(forms5Space, 4) // "c%2bd", "c%20d", "c d", "c+d"
	s.Equal("[redacted]", forms5Space.apply("c%20d", true))
	s.Equal("[redacted]", redactionFromMax([]string{"c d"}, 3).apply("c+d", true))

	forms7Amp := redactionFromMax([]string{"a&b"}, 7)
	// forms7Amp keeps "a&amp;b", "a%2526b", "a%26b", and "a&b" because 8-byte "a\u0026b" exceeds maxLen 7.
	s.Len(forms7Amp, 4)
	s.Equal("[redacted]", forms7Amp.apply("a&amp;b", true))

	forms6Amp := redactionFromMax([]string{"a&b"}, 6)
	// forms6Amp keeps "a%26b" and "a&b" because 7-byte "a%2526b" and "a&amp;b" exceed maxLen 6.
	s.Len(forms6Amp, 2)
	s.Equal("a&amp;b", forms6Amp.apply("a&amp;b", true))

	forms4Amp := redactionFromMax([]string{"a&b"}, 4)
	// forms4Amp keeps "a&b" because 5-byte "a%26b" exceeds maxLen 4.
	s.Len(forms4Amp, 1)

	forms7Quote := redactionFromMax([]string{`a"b`}, 7)
	s.Equal("[redacted]", forms7Quote.apply("a&#34;b", true))
	s.Equal("a&quot;b", forms7Quote.apply("a&quot;b", true))

	forms8Quote := redactionFromMax([]string{`a"b`}, 8)
	s.Equal("[redacted]", forms8Quote.apply("a&quot;b", true))
	s.Equal("[redacted]", forms8Quote.apply("a&#34;b", true))

	s.Equal("a&#39;b", redactionFromMax([]string{"a'b"}, 6).apply("a&#39;b", true))
	s.Equal("[redacted]", redactionFromMax([]string{"a'b"}, 7).apply("a&#39;b", true))

	forms7Bang := redactionFromMax([]string{"!!/!!"}, 7)
	s.Equal("[redacted]", forms7Bang.apply("!!%2f!!", true))
	s.Equal("!!%2F!!", redactionFromMax([]string{"!!/!!"}, 6).apply("!!%2F!!", true))

	forms8EC := redactionFromMax([]string{"a!b/c"}, 8)
	s.Equal("[redacted]", forms8EC.apply("a!b%2fc", true))
	s.Equal("a!b%252fc", forms8EC.apply("a!b%252fc", true))
	forms9EC := redactionFromMax([]string{"a!b/c"}, 9)
	s.Equal("[redacted]", forms9EC.apply("a!b%252fc", true))
	s.Equal("a%21b%252fc", forms9EC.apply("a%21b%252fc", true))
	s.Equal("[redacted]", redactionFromMax([]string{"a!b/c"}, 11).apply("a%21b%252fc", true))

	forms8U := redactionFromMax([]string{"a b&c"}, 8)
	s.Equal("a%20b%26c", forms8U.apply("a%20b%26c", true))
	forms9U := redactionFromMax([]string{"a b&c"}, 9)
	s.Equal("[redacted]", forms9U.apply("a%20b%26c", true))
	s.Equal("[redacted]", forms9U.apply("a%2520b&c", true))
	s.Equal("a%2520b%2526c", forms9U.apply("a%2520b%2526c", true))
	s.Equal("[redacted]", redactionFromMax([]string{"a b&c"}, 13).apply("a%2520b%2526c", true))
	s.Equal(`a%2520b&amp;c`, redactionFromMax([]string{"a b&c"}, 12).apply(`a%2520b&amp;c`, true))
	s.Equal("[redacted]", redactionFromMax([]string{"a b&c"}, 13).apply(`a%2520b&amp;c`, true))
	s.Equal(`a%2520b\u0026c`, redactionFromMax([]string{"a b&c"}, 13).apply(`a%2520b\u0026c`, true))
	s.Equal("[redacted]", redactionFromMax([]string{"a b&c"}, 14).apply(`a%2520b\u0026c`, true))
	s.Equal("[redacted]", redactionFromMax([]string{"a b/c"}, 9).apply("a+b%252fc", true))
}

func (s *ErrorBodySuite) TestRedactionFromDeduplicatesFoldedPercentEscapes() {
	forms := redactionFrom([]string{"a%2Fb", "a%2fb"})
	s.Len(forms, 5)
}

func (s *ErrorBodySuite) TestRedactionFromMergesHexMaskAcrossNarrowAndWideForms() {
	doubleFirst := redactionFrom([]string{"a/b", "a%252fb"})
	s.Equal("[redacted]", doubleFirst.apply("a%252Fb", true))

	narrowFirst := redactionFrom([]string{"a%252fb", "a/b"})
	s.Equal("[redacted]", narrowFirst.apply("a%252Fb", true))
	count := 0
	for _, f := range narrowFirst {
		if f.text == "a%252fb" {
			count++
		}
	}
	s.Equal(1, count)

	jsonNarrowFirst := redactionFrom([]string{`a\u003cb`, "a<b"})
	s.Equal("[redacted]", jsonNarrowFirst.apply(`a\u003Cb`, true))

	jsonWideFirst := redactionFrom([]string{"a<b", `a\u003cb`})
	s.Equal("[redacted]", jsonWideFirst.apply(`a\u003Cb`, true))
}

func (s *ErrorBodySuite) TestRedactionFromCoversRFC3986EncodeURIComponentAndHTMLEntities() {
	forms := redactionFrom([]string{"a b!c*d'e(f)/g&h<i\"j"})
	for _, echoed := range []string{
		"a%20b%21c%2Ad%27e%28f%29%2Fg%26h%3Ci%22j",
		"a%2520b%2521c%252ad%2527e%2528f%2529%252Fg%2526h%253ci%2522j",
		"a%20b!c*d'e(f)%2Fg%26h%3Ci%22j",
		"a%2520b!c*d'e(f)%252fg%2526h%253Ci%2522j",
		"a%2520b%21c%2ad%27e%28f%29%252Fg%2526h%253ci%2522j",
		"a b!c*d'e(f)/g&amp;h&lt;i&quot;j",
		"a b!c*d&#39;e(f)/g&amp;h&lt;i&#34;j",
		"a%20b%21c%2Ad%27e%28f%29%2Fg&amp;h%3Ci%22j",
		"a%2520b%2521c%252Ad%2527e%2528f%2529%252fg&amp;h%253Ci%2522j",
	} {
		s.Equal("[redacted]", forms.apply(echoed, true), echoed)
	}
	s.Equal("[redacted]", redactionFrom([]string{"a>b"}).apply("a&gt;b", true))
	s.Equal("[redacted]", redactionFrom([]string{"a<b"}).apply("a&lt;b", true))
	s.Equal("[redacted]", redactionFrom([]string{"a!-_.~b/c"}).apply("a!-_.~b%2Fc", true))
	for _, ch := range []string{"$", "+", ":", "=", "@"} {
		rfcSecret := "a b" + ch + "c"
		rfcForm := strings.ReplaceAll(url.QueryEscape(rfcSecret), "+", "%20")
		rfcForms := redactionFrom([]string{rfcSecret})
		s.Equal("[redacted]", rfcForms.apply(rfcForm, true), ch)
		s.Equal("[redacted]", rfcForms.apply(url.QueryEscape(rfcForm), true), ch)
	}
}

func (s *ErrorBodySuite) TestRedactionFromFoldsJSONUnicodeAndMixedInnerDoublePercentOnlyWhereAllowed() {
	s.Equal("[redacted]", redactionFrom([]string{"a<b"}).apply(`a\u003Cb`, true))
	s.Equal("[redacted]", redactionFrom([]string{"a>b"}).apply(`a\u003Eb`, true))
	s.Equal("[redacted]", redactionFrom([]string{"a/b<c"}).apply("a%252fb%253Cc", true))
	s.Equal("[redacted]", redactionFrom([]string{`a\<b`}).apply(`a\\\u003Cb`, true))
	s.Equal("[redacted]", redactionFrom([]string{`a\u003cb`}).apply(`a\\u003cb`, true))
	s.Equal(`a\\u003Cb`, redactionFrom([]string{`a\u003cb`}).apply(`a\\u003Cb`, true))
	s.Equal(`a\u003Cb`, redactionFrom([]string{`a\u003cb`}).apply(`a\u003Cb`, true))
	// Literal \u003g in input is JSON-escaped to \\u003g, so \\ skipping keeps G case-sensitive.
	s.Equal(`a\u003G`, redactionFrom([]string{`a\u003g`}).apply(`a\u003G`, true))
	s.Equal(`a\n003C`, redactionFrom([]string{"a\n003c"}).apply(`a\n003C`, true))
	s.Equal("%25AB", redactionFrom([]string{"%25ab"}).apply("%25AB", true))
	s.Equal("%20%25AB", redactionFrom([]string{" %ab"}).apply("%20%25AB", true))
	s.Equal("a%26AB", redactionFrom([]string{"a&ab"}).apply("a%26AB", true))
	s.Equal("a%20%25AB%26c", redactionFrom([]string{"a %ab&c"}).apply("a%20%25AB%26c", true))
	s.Equal("a!%25AB", redactionFrom([]string{"a!%ab"}).apply("a!%25AB", true))
	s.Equal("%25AB %2525AB", redactionFrom([]string{"%ab"}).apply("%25AB %2525AB", true))
	s.Equal("[redacted] [redacted]", redactionFrom([]string{"%ab"}).apply("%25ab %2525ab", true))
	s.Equal("[redacted] [redacted]", redactionFrom([]string{"a%2fb"}).apply("a%252fb a%25252fb", true))
	s.Equal("a%252Fb a%25252Fb", redactionFrom([]string{"a%2fb"}).apply("a%252Fb a%25252Fb", true))
	s.Equal("p ", redactionFrom([]string{"a<b"}).apply(`p a\u003C`, false))
	s.Equal("p ", redactionFrom([]string{"a/b<c"}).apply("p a%252fb%253C", false))
}

func (s *ErrorBodySuite) TestOnlyASCIIHexLettersUseFoldMatcher() {
	for _, c := range []struct {
		raw   string
		flags foldFlags
	}{
		{"a%20b", 0},
		{"a%2520b", foldDoublePercent},
		{`a\u0026b`, foldJSON},
		{`a\u2028b`, foldJSON},
	} {
		f := newRedactionForm(c.raw, c.flags)
		s.Nil(f.hexMask, "digit-only form %q should stay on ReplaceAll", f.text)
	}
	for _, f := range redactionFrom([]string{"a b", "a&b"}) {
		if f.text == "a%20b" || f.text == `a\u0026b` || f.text == "a%2520b" {
			s.Nil(f.hexMask, "digit-only derived form %q should stay on ReplaceAll", f.text)
		}
	}
	foundFolded := false
	for _, f := range redactionFrom([]string{"a/b"}) {
		if f.text == "a%2fb" {
			foundFolded = true
			s.NotNil(f.hexMask)
			s.NotEmpty(f.lps)
		}
	}
	s.True(foundFolded)
}

func (s *ErrorBodySuite) TestIndexPercentFoldMatchesReferenceAcrossAlignedAndMergedCases() {
	refIndex := func(text string, f redactionForm) int {
		n := len(f.text)
		for pos := 0; pos <= len(text)-n; pos++ {
			if matchPercentFold(text[pos:pos+n], f) {
				return pos
			}
		}
		return -1
	}
	cases := []struct {
		raw   string
		flags foldFlags
		text  string
	}{
		{"a%2aa", 0, "a%2Aa a%2AA a%2aa"},
		{"%2aa", 0, "%2Aa %2AA %2aa"},
		{"a%2fb", 0, "xxa%2fb"},
		{"A%2fb", 0, "a%2Fb A%2FB"},
		{"a%252Fb", foldDoublePercent, "a%252fb a%252FB"},
		{`a\u003cb`, foldJSON, `a\\u003Cb a\u003Cb`},
		{"%25ab", 0, "%25AB %25ab"},
		{"aaaa%2fAAAA%2f", 0, "aaaa%2Faaaa%2FAAAA%2F"},
		{"a%2fa", 0, "a%2fA a%2Fa"},
	}
	for _, c := range cases {
		f := newRedactionForm(c.raw, c.flags)
		prepareForm(&f)
		if f.hexMask == nil {
			continue
		}
		want := refIndex(c.text, f)
		s.Equal(want, indexPercentFold(c.text, f), "raw=%q text=%q", c.raw, c.text)
		if f.unmaskedHex > 0 {
			s.Equal(want, indexPercentFoldNTT(c.text, f), "ntt raw=%q text=%q", c.raw, c.text)
		}
	}
}

func (s *ErrorBodySuite) TestIndexPercentFoldRunsLinearlyOnLargeBodyAndAdversarialNTT() {
	body := strings.Repeat("a", (1<<20)-1) + "!"
	secret := strings.Repeat("a", 10_000) + "%2F"
	f := newRedactionForm(secret, 0)
	prepareForm(&f)
	allocBytes, allocCount := measureAlloc(func() {
		if indexPercentFold(body, f) != -1 {
			s.Fail("unexpected match")
		}
	})
	s.Zero(allocBytes)
	s.Zero(allocCount)

	matchBody := body + strings.Repeat("a", 10_000) + "%2f"
	s.Equal(len(body), indexPercentFold(matchBody, f))

	advPat := strings.Repeat(advLowerUnit, 100) + advLowerTail
	fAdv := newRedactionForm(advPat, 0)
	prepareForm(&fAdv)
	advNoMatch := strings.Repeat(advUpperUnit, 10_000)
	fsAdv := foldSearch{f: fAdv}
	s.Equal(-1, fsAdv.index(advNoMatch))
	s.NotNil(fsAdv.bFreq)
	s.LessOrEqual(fsAdv.verified, 4*len(advNoMatch))

	// A 7 KB pattern against a 700 KB body triggers the NTT fallback because KMP case verification exceeds the linear budget.
	advBigPat := strings.Repeat(advLowerUnit, 1000) + advLowerTail
	fAdvBig := newRedactionForm(advBigPat, 0)
	prepareForm(&fAdvBig)
	advBigBody := strings.Repeat(advUpperUnit, 100_000)
	fsBig := foldSearch{f: fAdvBig}
	s.Equal(-1, fsBig.index(advBigBody))
	s.NotNil(fsBig.bFreq)
	s.LessOrEqual(fsBig.verified, 4*len(advBigBody))
	s.Equal(-1, indexPercentFold(advBigBody, fAdvBig))

	// We place the exact match past multiple chunk boundaries so NTT overlap-save covers them.
	target := strings.Repeat(advUpperUnit, 100) + advUpperTail
	for _, pad := range []int{0, 1000, 3000, 4096} {
		advMatch := strings.Repeat(advUpperUnit, pad) + target + "tail"
		want := pad * len(advUpperUnit)
		s.Equal(want, indexPercentFold(advMatch, fAdv), "pad=%d", pad)
		s.Equal(want, indexPercentFoldNTT(advMatch, fAdv), "ntt pad=%d", pad)
		s.Equal(strings.Repeat(advUpperUnit, pad)+"[redacted]tail", replacePercentFold(advMatch, fAdv), "replace pad=%d", pad)
	}
}

func (s *ErrorBodySuite) TestRedactionFromMaxRedactsTruncatedRawAndEscapedPrefixes() {
	tok := "tok-" + strings.Repeat("abc12345", 32)
	s.Equal("err [redacted]", redactionFromMax([]string{tok}, 200).apply("err "+tok[:196], true))
	s.Equal("err [redacted] (cut)", redactionFromMax([]string{tok}, 210).apply("err "+tok[:196]+" (cut)", true))
	s.Equal("err [redacted] end", redactionFromMax([]string{tok}, 248).apply("err "+tok[:240]+" end", true))

	escTok := "a/b&c<d\"e " + tok
	q := url.QueryEscape(escTok)
	s.Equal("err [redacted]", LoggedDescription("err "+q[:196], escTok))
	s.Equal("err [redacted] tail", LoggedDescription("err "+strings.ToLower(q[:196])+" tail", escTok))
	// We truncate mid-percent-escape ("%2") because providers cut responses at byte boundaries.
	slashTok := "tok-0123456789ab" + strings.Repeat("/", 80)
	slashQ := url.QueryEscape(slashTok)
	s.Equal("err [redacted]", LoggedDescription("err "+slashQ[:20], slashTok))

	// This checks that a token with multi-byte runes near maxLen does not leak \ufffd from jsonEscaped.
	utfTok := "tok-" + strings.Repeat("é", 120) + "<end"
	s.True(utf8.ValidString(utfTok))
	s.Equal("err [redacted] x", redactionFromMax([]string{utfTok}, 205).apply("err "+utfTok[:199]+" x", true))
	jsonTok := strings.Repeat("a<b", 80)
	jsonForm := jsonEscaped(jsonTok)[0]
	s.Equal("err [redacted] x", redactionFromMax([]string{jsonTok}, 205).apply("err "+jsonForm[:196]+" x", true))
	s.Equal("err [redacted] x", redactionFromMax([]string{jsonTok}, 205).apply("err "+strings.ReplaceAll(jsonForm[:196], `\u003c`, `\u003C`)+" x", true))

	// A token under maxLen (180 <= 200) still yields longer escaped forms that must become prefix forms to redact truncated echoes.
	rawFits := strings.Repeat("a/&", 60)
	s.Equal("err [redacted] x", redactionFromMax([]string{rawFits}, 200).apply("err "+url.QueryEscape(rawFits)[:190]+" x", true))
	s.Equal("err [redacted] x", redactionFromMax([]string{rawFits}, 200).apply("err "+html4Replacer.Replace(rawFits)[:190]+" x", true))
	s.Equal("err [redacted] x", redactionFromMax([]string{rawFits}, 200).apply("err "+jsonEscaped(rawFits)[0][:190]+" x", true))

	// applyAllForms breaks start-position ties by longest match so a shared 20-byte head does not leave the remaining echo unredacted.
	sharedTok := "01234567890123456789/" + strings.Repeat("b/c&d", 60)
	sharedQ := url.QueryEscape(sharedTok)
	s.Equal("err [redacted] x", redactionFromMax([]string{sharedTok}, 210).apply("err "+sharedQ[:196]+" x", true))
	s.Equal("err [redacted] x", redactionFromMax([]string{sharedTok}, 210).apply("err "+sharedTok[:196]+" x", true))

	// Exact and prefix forms resolve together by earliest start and longest match so a 22-byte secret cannot split a longer prefix match.
	shortExact := tok[:22]
	s.Equal("err [redacted] x", redactionFromMax([]string{shortExact, tok}, 210).apply("err "+tok[:196]+" x", true))
	// Short exact secrets resolve in the same earliest-longest pass so they redact without breaking longer prefix matches.
	s.Equal("err [redacted] and [redacted] end", redactionFromMax([]string{"secret-10!", tok}, 210).apply("err "+tok[:196]+" and secret-10! end", true))
	// An exact secret equal in length to a prefix form wins tie-breaks so its final byte is not left unredacted.
	exact200 := strings.Repeat("a", 199) + "Z"
	prefix260 := strings.Repeat("a", 199) + "Q" + strings.Repeat("b", 60)
	s.Equal("err [redacted] end", redactionFromMax([]string{exact200, prefix260}, 200).apply("err "+exact200+" end", true))
	// Deduplicating an exact form onto a prefix form must preserve prefix matching so truncated echoes of that form still redact.
	pctPrefix := "tok-" + strings.Repeat("a", 192) + "%2F" + strings.Repeat("b", 60)
	pctExact := strings.ToLower(pctPrefix[:200])
	s.Equal("err [redacted]", redactionFromMax([]string{pctPrefix, pctExact}, 200).apply("err "+pctPrefix[:199], true))
	// Deduplicating a prefix form onto an existing exact form via seenRaw must enable prefix matching so truncated echoes redact.
	s.Equal("err [redacted]", redactionFromMax([]string{tok[:200], tok}, 200).apply("err "+tok[:196], true))
	// Cutting on a UTF-8 boundary below 16 bytes skips the prefix form so indexPrefixHead cannot slice out of bounds.
	emojiTok := "a" + strings.Repeat("😀", 5)
	s.Equal("err a"+strings.Repeat("😀", 3), redactionFromMax([]string{emojiTok}, 16).apply("err a"+strings.Repeat("😀", 3), true))

	// Truncated echoes redact only at minTruncatedPrefixBytes (16) or more so shorter common substrings stay untouched.
	s.Equal("err [redacted]", redactionFromMax([]string{tok}, 200).apply("err "+tok[:16], true))
	s.Equal("err "+tok[:15], redactionFromMax([]string{tok}, 200).apply("err "+tok[:15], true))
	s.Empty(redactionFromMax([]string{tok}, 15))
	s.Equal("[redacted]", redactionFromMax([]string{tok}, 16).apply(tok[:16], true))

	// Incomplete bodies trim trailing prefixes under 16 bytes instead of leaking partial secrets because applyAllForms only redacts prefix forms of 16 bytes or more.
	s.Equal("err ", redactionFromMax([]string{tok}, 200).apply("err "+tok[:10], false))
	s.Equal("err [redacted]", redactionFromMax([]string{tok}, 200).apply("err "+tok[:20], false))

	// We use more than 32 prefix forms so applyAllForms exercises its heap-allocated nextPos slice.
	s.Equal("a [redacted] b [redacted]", redactionFromMax([]string{tok}, 200).apply("a "+tok[:40]+" b "+tok[:60], true))
	many := make([]string, 40)
	for i := range many {
		many[i] = fmt.Sprintf("p%02d-%s", i, strings.Repeat("x", 220))
	}
	s.Equal("[redacted] [redacted]", redactionFromMax(many, 100).apply(many[0][:30]+" "+many[39][:30], true))
}

func repeatedMixedSecret(size int) string {
	unit := "a b!c/d&e<f\"g'h"
	return strings.Repeat(unit, size/len(unit))
}

func (s *ErrorBodySuite) TestRedactionFromBoundsLargeAdversarialSecretsAndKeepsRawAndPrefixRedaction() {
	mix300K := repeatedMixedSecret(300_000)
	bytes, _ := measureAlloc(func() {
		forms := redactionFrom([]string{mix300K})
		s.NotEmpty(forms)
	})
	s.Less(bytes, uint64(2<<20))

	forms := redactionFrom([]string{mix300K})
	s.Equal("err [redacted] end", forms.apply("err "+mix300K+" end", true))
	s.Equal("err [redacted] end", forms.apply("err "+mix300K[:5000]+" end", true))
	s.Equal("err [redacted] end", forms.apply("err "+mix300K[:200]+" end", true))
	s.Equal("err [redacted] end", forms.apply("err "+url.QueryEscape(mix300K[:200])+" end", true))

	// Secrets up to maxDerivedSecretBytes (8 KiB) keep all 22 derived forms because truncation applies only above 8 KiB.
	mix8K := repeatedMixedSecret(maxDerivedSecretBytes)
	s.Len(redactionFrom([]string{mix8K}), 22)

	// Many large secrets stay within maxTotalDerivedBytes while preserving raw echoes because raw secrets do not count toward the derived budget.
	many := make([]string, 30)
	for i := range many {
		many[i] = fmt.Sprintf("k%02d-", i) + repeatedMixedSecret(8100)
	}
	manyBytes, _ := measureAlloc(func() {
		_ = redactionFrom(many)
	})
	s.Less(manyBytes, uint64(8<<20))
	manyForms := redactionFrom(many)
	totalDerived := 0
	for _, f := range manyForms {
		if !slices.Contains(many, f.text) {
			totalDerived += formCost(f)
		}
	}
	s.LessOrEqual(totalDerived, maxTotalDerivedBytes)
	s.Greater(totalDerived, 2<<20)
	s.Equal("last [redacted]", manyForms.apply("last "+many[29], true))

	// An oversized plain secret without escapes keeps only the uncharged full raw form without adding a duplicate 8 KiB prefix form.
	s.Len(redactionFrom([]string{strings.Repeat("z", 9000)}), 1)

	// Merging hexMask onto an unmasked duplicate must enable hex-case folding because the later derived form carries escape positions.
	merged := redactionFrom([]string{"a%252fb", "a/b"})
	s.Equal("[redacted]", merged.apply("a%252Fb", true))
}

func (s *ErrorBodySuite) TestShortExactSecretsOverlapPrefixFormsWithoutLeakingTails() {
	overlap := redactionFromMax([]string{"12345678901234567890", "3456789012345678" + strings.Repeat("Z", 200)}, 200)
	s.Equal("[redacted]", overlap.apply("12345678901234567890", true))

	longTok := strings.Repeat("x", 9000)
	s.Equal("[redacted]", redactionFrom([]string{"/p/" + longTok[:16], longTok}).apply("/p/"+longTok[:16], true))

	const sharedHeader = "hdr-shared-prefix-0123456789."
	shortPrefixed := sharedHeader + "short-body"
	largePrefixed := sharedHeader + strings.Repeat("a", 9000)
	s.Equal("err [redacted]", redactionFrom([]string{shortPrefixed, largePrefixed}).apply("err "+shortPrefixed, true))

	// A request path and a large credential sharing a 16-byte prefix keep both full exact and prefix redactions intact.
	credPrefix := "cred-0123456789abcdef" + strings.Repeat("K", 9000)
	req, err := http.NewRequest(http.MethodGet, "https://api.example.com/"+credPrefix[:21], nil)
	s.Require().NoError(err)
	reqRedact := redactionOf(req, AccessCredential{secret: []byte(fmt.Sprintf(`{"token":%q}`, credPrefix))})
	s.Equal("err [redacted]", reqRedact.apply("err /"+credPrefix[:21], true))
	s.Equal("err [redacted]", reqRedact.apply("err "+credPrefix[:196], true))
}

func (s *ErrorBodySuite) TestLoggedDescriptionAndExactSecretsSharingEscapedPrefixRedactWhole() {
	slashTok := "tok-0123456789ab//REST_OF_SECRET_TOKEN_HERE"
	s.Equal("bad [redacted]", LoggedDescription("bad "+slashTok, slashTok))

	ampTok := "xoxe-0123456789a&&TAIL_SECRET_HERE_9999"
	s.Equal("bad [redacted]", LoggedDescription("bad "+ampTok, ampTok))

	quoteTok := `tok-0123456789ab""TAIL_SECRET_HERE_9999`
	s.Equal("bad [redacted]", LoggedDescription("bad "+quoteTok, quoteTok))

	angleTok := "tok-0123456789ab<<TAIL_SECRET_HERE_9999"
	s.Equal("bad [redacted]", LoggedDescription("bad "+angleTok, angleTok))

	oauthTok := "tok-0123456789ab/8+9/0=TAIL_SECRET_VALUE"
	s.Equal("invalid_token [redacted]", LoggedDescription("invalid_token "+oauthTok, oauthTok))

	cfgTok := "xoxe-1-My0x-1234567890-a&b&c&d&TAIL_SECRET"
	s.Equal("bad [redacted]", LoggedDescription("bad "+cfgTok, cfgTok))

	cfgTok2 := "xoxe-1-My0x-1234567890//TAIL_SECRET_END"
	s.Equal("err: [redacted]", LoggedDescription("err: "+cfgTok2, cfgTok2))

	raw135 := "tok-0123456789ab" + strings.Repeat("/a", 51) + "/SECRET_TAIL_9999"
	s.Equal("err [redacted]", redactionFromMax([]string{raw135}, len("err "+raw135)).apply("err "+raw135, true))
}

func (s *ErrorBodySuite) TestApplyAllFormsOrdersEarlierAndShorterPrefixMatchesCorrectly() {
	f0 := "aaaa_short_head0" + strings.Repeat("Q", 200)
	f1 := "bbbb_longer_head" + strings.Repeat("R", 200)
	s.Equal("[redacted] gap [redacted]", redactionFromMax([]string{f0, f1}, 200).apply(f0[:16]+" gap "+f1[:40], true))

	g0 := "bbbb_first_slice" + strings.Repeat("R", 200)
	g1 := "aaaa_secnd_slice" + strings.Repeat("Q", 200)
	s.Equal("[redacted] gap [redacted]", redactionFromMax([]string{g0, g1}, 200).apply(g1[:20]+" gap "+g0[:20], true))
}

func (s *ErrorBodySuite) TestRedactionOfLongURLDoesNotStarveCredentialDerivedForms() {
	cred := "sk-live/abc+def=123&xyz<456"
	req, err := http.NewRequest(http.MethodGet,
		"https://api.example.com/%20"+strings.Repeat("&/", 2000)+"?q="+strings.Repeat("&/", 2000), nil)
	s.Require().NoError(err)

	forms := redactionOf(req, AccessCredential{secret: []byte(fmt.Sprintf(`{"token":%q}`, cred))})
	s.Equal("err [redacted]", forms.apply("err "+cred, true))
	s.Equal("err [redacted]", forms.apply("err "+url.QueryEscape(cred), true))
	s.Equal("err [redacted]", forms.apply("err "+url.QueryEscape(url.QueryEscape(cred)), true))
	s.Equal("err [redacted]", forms.apply("err "+url.PathEscape(cred), true))
	s.Equal("err [redacted]", forms.apply("err "+jsonEscaped(cred)[0], true))
	s.Equal("err [redacted]", forms.apply("err "+html4Replacer.Replace(cred), true))
}

func (s *ErrorBodySuite) TestPrimaryCredentialEscapesSurvivePrecedingLargeSecrets() {
	s.assertPrimaryCredentialEscapesSurviveLargeSecrets(3000)
	s.assertPrimaryCredentialEscapesSurviveLargeSecrets(4096)
	s.assertPrimaryCredentialEscapesSurviveLargeSecrets(8192)
}

func (s *ErrorBodySuite) assertPrimaryCredentialEscapesSurviveLargeSecrets(size int) {
	cred := "sk-live/abc+def=123&xyz<456"
	t1 := "s1-" + repeatedMixedSecret(size-3)
	t2 := "s2-" + repeatedMixedSecret(size-3)
	t3 := "s3-" + repeatedMixedSecret(size-3)
	forms := redactionFrom([]string{t1, t2, t3, cred})
	s.Equal("err [redacted]", forms.apply("err "+cred, true), "size=%d raw", size)
	s.Equal("err [redacted]", forms.apply("err "+url.QueryEscape(cred), true), "size=%d query", size)
	s.Equal("err [redacted]", forms.apply("err "+url.PathEscape(cred), true), "size=%d path", size)
	s.Equal("err [redacted]", forms.apply("err "+jsonEscaped(cred)[0], true), "size=%d json", size)
	s.Equal("err [redacted]", forms.apply("err "+html4Replacer.Replace(cred), true), "size=%d html", size)
}

func (s *ErrorBodySuite) TestBudgetExhaustionKeepsRawPrefixesAndSmallExactSecrets() {
	many := make([]string, 20)
	for i := range many {
		many[i] = fmt.Sprintf("b%02d-", i) + repeatedMixedSecret(8000)
	}
	overMax := "OVER_MAX_" + strings.Repeat("m", 5000)
	normal := "norm-" + strings.Repeat("n", 195)
	forms := redactionFromMax(append(append([]string(nil), many...), overMax, normal), 3000)
	s.Equal("err [redacted] tail", forms.apply("err "+overMax[:3000]+" tail", true))
	s.Equal("err [redacted] tail", forms.apply("err "+overMax[:200]+" tail", true))
	s.Equal("err [redacted] tail", forms.apply("err "+normal+" tail", true))

	// When derivedBytes reaches maxTotalDerivedBytes with maxLen < minTruncatedPrefixBytes, subsequent exact secrets stay kept raw.
	small := make([]string, 5500)
	for i := range small {
		small[i] = fmt.Sprintf("k%04d/a&b<c\"d", i)
	}
	target14 := "final-secret14"
	smallForms := redactionFromMax(append(small, target14), 14)
	s.Equal("err [redacted]", smallForms.apply("err "+target14, true))
}

func (s *ErrorBodySuite) TestEightKiBDerivedCapCoversLargerSecretsAndDeduplicatesDistinctInputsFast() {
	tok := strings.Repeat("/", 4096) + "TAIL_SECRET_123456"
	s.Equal("[redacted]", LoggedDescription(url.QueryEscape(tok), tok))
	forms := redactionFrom([]string{tok})
	s.Equal("[redacted]", forms.apply(url.QueryEscape(tok), true))
	s.Equal("[redacted]", forms.apply(jsonEscaped(tok)[1], true))

	exact8K := "s8k-" + strings.Repeat("x", maxDerivedSecretBytes-4)
	s.Equal("err "+exact8K[:20], redactionFrom([]string{exact8K}).apply("err "+exact8K[:20], true))

	over8K := "s8k-" + strings.Repeat("x", maxDerivedSecretBytes-3)
	s.Equal("err [redacted]", redactionFrom([]string{over8K}).apply("err "+over8K[:20], true))

	distinct := make([]string, 2000)
	for i := range distinct {
		distinct[i] = fmt.Sprintf("u%04d-", i) + strings.Repeat("x", maxDerivedSecretBytes+10)
	}
	dForms := redactionFrom(distinct)
	s.GreaterOrEqual(len(dForms), 2000)
	s.Equal("err [redacted]", dForms.apply("err "+distinct[0][:24], true))
	s.Equal("err [redacted]", dForms.apply("err "+distinct[1999][:24], true))
}

func (s *ErrorBodySuite) TestReplacePercentFoldReusesNTTBuffersAndLimitsAllocations() {
	target := strings.Repeat(advUpperUnit, 100) + advUpperTail
	f := newRedactionForm(strings.Repeat(advLowerUnit, 100)+advLowerTail, 0)
	prepareForm(&f)

	prefix := strings.Repeat(advUpperUnit, 8)
	unit := prefix + target
	reps := (1 << 20) / len(unit)
	body := strings.Repeat(unit, reps)
	want := strings.Repeat(prefix+redacted, reps)

	var got string
	allocBytes, allocCount := measureAllocSampled(1, func() {
		got = replacePercentFold(body, f)
	})
	s.Equal(want, got)
	s.Less(allocBytes, uint64(len(body)+(256<<10)))
	s.Less(allocCount, uint64(16))
}

func (s *ErrorBodySuite) TestOversizedPercentSecretKeepsTruncatedFoldedPrefixAndUTF8Boundary() {
	pctTok := "a%2Fb\"c-" + strings.Repeat("x", 200)
	s.Equal("err [redacted]", redactionFromMax([]string{pctTok}, 200).apply("err a%2fb\"c-"+strings.Repeat("x", 180), true))

	utfCut := strings.Repeat("a", 199) + "éb"
	forms := redactionFromMax([]string{utfCut}, 200)
	found199 := false
	for _, f := range forms {
		s.NotContains(f.text, "\ufffd")
		if f.text == utfCut[:199] && f.prefix {
			found199 = true
		}
	}
	s.True(found199)
}

func (s *ErrorBodySuite) TestFormCostAndEstimatedFormCostChargePrefixLPSSizes() {
	pfx := redactionForm{text: strings.Repeat("a%2f", 100), hexMask: make([]bool, 400), prefix: true}
	s.Equal(864, formCost(pfx))
	s.Equal(864, estimatedFormCost(pfx.text, 0, true))
	s.Equal(5, estimatedFormCost("a%20b", 0, false))
	s.Equal(9, estimatedFormCost(`a\\u003cb`, foldJSON, false))
}

func (s *ErrorBodySuite) TestCutToLenAndByteLenHelpersRespectExactBoundaries() {
	s.Equal("ab", cutToLen("abcdef", 4, func(byte) int { return 2 }))
	s.Equal(1, queryByteLen(' '))
	for i := 0; i < len(pathEscapedExtras); i++ {
		s.Equal(1, pathByteLen(pathEscapedExtras[i]))
	}
	for i := 0; i < len(ecUnreservedExtras); i++ {
		s.Equal(1, ecByteLen(ecUnreservedExtras[i]))
	}
}

func (s *ErrorBodySuite) TestNTTBoundariesAndHexCaseWeightCoverEdgeCases() {
	fExact := newRedactionForm("aaaa%2fAAAA%2f", 0)
	prepareForm(&fExact)
	s.Equal(0, indexPercentFoldNTT(fExact.text, fExact))

	fLower := newRedactionForm("f%2fa", 0)
	prepareForm(&fLower)
	s.Equal(6, indexPercentFoldNTT("F%2Fa f%2Fa", fLower))

	fUpper := newRedactionForm("F%2fa", 0)
	prepareForm(&fUpper)
	s.Equal(6, indexPercentFoldNTT("f%2Fa F%2Fa", fUpper))

	fBacktrack := newRedactionForm("a%2faa", 0)
	prepareForm(&fBacktrack)
	s.Equal(4, indexPercentFoldNTT("a%2Fa%2faa", fBacktrack))

	fStep := newRedactionForm(strings.Repeat(advLowerUnit, 40)+advLowerTail, 0)
	prepareForm(&fStep)
	s.Equal(738, indexPercentFoldNTT(strings.Repeat("x", 738)+strings.ReplaceAll(fStep.text, "%2f", "%2F")+"tail", fStep))
}

func (s *ErrorBodySuite) TestFormMergeDeltaCountsTowardDerivedBudget() {
	s1 := "a%252fb" + strings.Repeat("x", 8000)
	s2 := "a/b" + strings.Repeat("x", 8000)
	// s1 starts without hexMask (8007 B) so s2 merges a 40,035 B mask+LPS delta onto it in Pass 2.
	inputs := []string{s1, s2}
	for i := range 77 {
		inputs = append(inputs, fmt.Sprintf("p%03d/%s", i, strings.Repeat("x", 3995)))
	}
	for i := range 4 {
		inputs = append(inputs, fmt.Sprintf("sm%d/%s", i, strings.Repeat("y", 400)))
	}
	probe := "probe/" + strings.Repeat("p", 6000)
	inputs = append(inputs, probe)

	forms := redactionFrom(inputs)
	// Because the 40,035 B merge delta leaves only ~28 KB of budget for Pass 2, probe's 36 KB double-escaped form is skipped.
	doubleEsc := url.QueryEscape(url.QueryEscape(probe))
	s.Equal("err "+doubleEsc, forms.apply("err "+doubleEsc, true))
}

func (s *ErrorBodySuite) TestReplacePercentFoldAndApplyAllFormsHandleOverlappingNTTMatches() {
	pat := strings.Repeat("a%2f", 100) + "A%2f" + strings.Repeat("a%2f", 100) + "A%2f"
	f := newRedactionForm(pat, 0)
	prepareForm(&f)
	seg := strings.Repeat("a%2F", 100) + "A%2F"
	overlapBody := strings.Repeat("a%2F", 230) + "A%2F" + seg + seg + seg + seg + "tail"
	want := strings.Repeat("a%2F", 130) + "[redacted][redacted]" + seg + "tail"
	s.Equal(want, replacePercentFold(overlapBody, f))

	// applyAllForms reuses per-form NTT state across multiple matches of an exact form when a prefix form is also present.
	advExact := strings.Repeat(advLowerUnit, 100) + advLowerTail
	pfx := "prefix-form-" + strings.Repeat("z", 200)
	advBody := strings.Repeat(strings.Repeat(advUpperUnit, 8)+strings.Repeat(advUpperUnit, 100)+advUpperTail, 300)
	r := redaction{
		newRedactionForm(advExact, 0),
		redactionForm{text: pfx, prefix: true},
	}
	prepareForm(&r[0])
	allocBytes, _ := measureAlloc(func() {
		out := r.apply(advBody, true)
		s.NotContains(out, advUpperTail)
	})
	s.Less(allocBytes, uint64(len(advBody)+(256<<10)))
}

func (s *ErrorBodySuite) TestApplyAllFormsRetainsVerifiedCreditAndUsesDirectNTT() {
	const pfxLead = "ZZZZZZZZZZ"
	fExact := newRedactionForm(strings.Repeat(advLowerUnit, 1000)+advLowerTail, 0)
	prepareForm(&fExact)
	fPfx := redactionForm{text: pfxLead + fExact.text[:14] + "QQQQ", prefix: true}

	// Non-matching bodies with false KMP verifications do not allocate foldCache state.
	falseOnly := strings.Repeat(advUpperUnit, 1004)
	s.Zero(testing.AllocsPerRun(10, func() {
		rel, cache := searchFoldForm(falseOnly, 0, fExact, nil, 0)
		if rel != -1 || cache != nil {
			s.Fail("unexpected match or cache allocation")
		}
	}))
	r := redaction{fExact, fPfx}
	s.Zero(testing.AllocsPerRun(10, func() {
		if got := r.apply(falseOnly, true); got != falseOnly {
			s.Fail("unexpected redaction")
		}
	}))

	// The matcher retains verified credit across iterations so NTT triggers on the second chunk.
	falseHead := strings.Repeat(advUpperUnit, 1500)
	matchSeg := strings.Repeat(advUpperUnit, 1000) + advUpperTail
	chunk := falseHead + pfxLead + matchSeg
	body := strings.Repeat("x", 524_288) + strings.Repeat(chunk, 30)
	wantChunk := falseHead + redacted

	var cache map[int]*foldSearch
	rel, cache := searchFoldForm(body, 0, fExact, cache, 0)
	s.Equal(524_288+len(falseHead)+len(pfxLead), rel)
	s.Require().NotNil(cache[0])
	s.Greater(cache[0].verified, 0)
	s.Nil(cache[0].bFreq)

	pos := 524_288 + len(falseHead) + len(pfxLead) + 6
	rel2, cache := searchFoldForm(body, pos, fExact, cache, 0)
	s.GreaterOrEqual(rel2, 0)
	s.Require().NotNil(cache[0].bFreq)

	// Once bFreq is populated, searchFoldForm calls indexNTT directly without adding KMP verifications.
	verifiedAtNTT := cache[0].verified
	gapBody := strings.Repeat("x", 1_000_000) + chunk
	rel3, cache := searchFoldForm(gapBody, 800_000, fExact, cache, 0)
	s.GreaterOrEqual(rel3, 0)
	s.Equal(verifiedAtNTT, cache[0].verified)

	applyFalseHead := strings.Repeat(advUpperUnit, 2500)
	applyChunk := applyFalseHead + pfxLead + matchSeg
	applyBody := strings.Repeat("x", 524_288) + chunk + strings.Repeat(applyChunk, 29)
	applyWant := strings.Repeat("x", 524_288) + wantChunk + strings.Repeat(applyFalseHead+redacted, 29)
	var got string
	allocBytes, _ := measureAlloc(func() {
		got = r.apply(applyBody, true)
	})
	s.Equal(applyWant, got)
	s.Less(allocBytes, uint64(len(applyBody)+(512<<10)))
}

func (s *ErrorBodySuite) TestSingleOneByteInputIsNotRedacted() {
	oneByte := "/"
	s.Empty(redactionFrom([]string{oneByte}))
	s.Equal("err "+oneByte, redactionFrom([]string{oneByte}).apply("err "+oneByte, true))
}

func (s *ErrorBodySuite) TestOversizedPercentAndQuoteSecretRedactsLowercasePercentPrefix() {
	ovPctQuote := `a%2F"tok-` + strings.Repeat("x", 9000)
	s.Equal("err [redacted]", redactionFrom([]string{ovPctQuote}).apply(`err a%2f"tok-`+strings.Repeat("x", 30), true))
}

func (s *ErrorBodySuite) TestPlainEightKiBSecretsDoNotExhaustBudgetForLaterEscapedCredentials() {
	plainInputs := make([]string, 550)
	for i := range plainInputs {
		plainInputs[i] = fmt.Sprintf("p%03d-", i) + strings.Repeat("z", maxDerivedSecretBytes-5)
	}
	escCred := "cred/a&b<c"
	plainInputs = append(plainInputs, escCred)
	pForms := redactionFrom(plainInputs)
	s.Equal("err [redacted]", pForms.apply("err "+url.QueryEscape(escCred), true))
}

func (s *ErrorBodySuite) TestApplyAllFormsMergesOverlappingPrefixAndExactSpansWithoutLeakingTails() {
	// A 16-byte prefix match merges an overlapping exact form because advancing past the prefix alone leaks the tail.
	const overlapPrefix = "abcdefghijklmnopZqqqqqqqqqqqqqqqq"
	s.Equal(redacted, redactionFromMax([]string{overlapPrefix, "klmnopQRSTUVWXYZ0123"}, 20).apply("abcdefghijklmnopQRSTUVWXYZ0123", true))
	s.Equal(redacted+"XXXX", redactionFromMax([]string{overlapPrefix}, 20).apply("abcdefghijklmnopXXXX", true))

	// A prefix extending past 16 bytes merges with a later exact form starting before the extended end.
	s.Equal(redacted, redactionFromMax([]string{"aaaaa0123456789a", "0123456789abcdefghijXXXXX", "ghij_0123456789a"}, 24).apply("aaaaa0123456789abcdefghij_0123456789a", true))

	// Chained 3-way overlaps in reverse form order iterate until bestEnd stabilizes.
	s.Equal(redacted, redactionFromMax([]string{"STUVWXYZ_0123456789", "abcdefQRSTUVWXYZ", "0123456789abcdefZZZqqqqqq"}, 20).apply("0123456789abcdefQRSTUVWXYZ_0123456789", true))

	// A form matching at index 0 and twice more inside an extended span merges through the final match without leaking its tail.
	const head16 = "0123456789abcdef"
	bridge := "cdefXX" + head16 + "YY0123456789ab"
	s.Equal(redacted, redactionFromMax([]string{head16, bridge, "unused-prefix-" + strings.Repeat("p", 30)}, 40).apply(head16+"XX"+head16+"YY"+head16, true))

	// Adjacent non-overlapping matches stay separate rather than merging across bestEnd.
	s.Equal(redacted+redacted, redactionFromMax([]string{head16 + "QQQQZ", "klmnopqrstuvwxyz"}, 20).apply(head16+"klmnopqrstuvwxyz", true))
}

func measureAlloc(fn func()) (uint64, uint64) {
	return measureAllocSampled(12, fn)
}

func measureAllocSampled(samples int, fn func()) (uint64, uint64) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	// measureAllocSampled warms up runtime state and takes the minimum across runs because GC or pool misses under -race add jitter.
	fn()
	minBytes, minAllocs := ^uint64(0), ^uint64(0)
	for range samples {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		minBytes = min(minBytes, after.TotalAlloc-before.TotalAlloc)
		minAllocs = min(minAllocs, after.Mallocs-before.Mallocs)
	}
	return minBytes, minAllocs
}
