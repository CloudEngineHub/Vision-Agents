package core

import (
	"fmt"
	"html"
	"net/url"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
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
	s.Less(bangSlashAllocs, uint64(55))

	// Pre-allocation length checks must skip oversized escaped forms before allocating them.
	quote10K := strings.Repeat("'", 10_000)
	quoteMaxBytes, quoteMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{quote10K}, 10_000)
	})
	s.Less(quoteMaxBytes, uint64(65_000))
	s.Less(quoteMaxAllocs, uint64(24))

	slashMaxBytes, slashMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{slash10K}, 10_000)
	})
	s.Less(slashMaxBytes, uint64(105_000))
	s.Less(slashMaxAllocs, uint64(26))

	comma10K := strings.Repeat(",", 10_000)
	commaMaxBytes, commaMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{comma10K}, 10_000)
	})
	s.Less(commaMaxBytes, uint64(65_000))
	s.Less(commaMaxAllocs, uint64(24))

	spaceComma10K := strings.Repeat(" ,", 10_000)
	spaceCommaBytes, spaceCommaAllocs := measureAlloc(func() {
		_ = redactionFrom([]string{spaceComma10K})
	})
	s.Less(spaceCommaBytes, uint64(2_200_000))
	s.Less(spaceCommaAllocs, uint64(55))

	ampOnly10K := strings.Repeat("&", 10_000)
	ampOnlyMaxBytes, ampOnlyMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{ampOnly10K}, 10_000)
	})
	s.Less(ampOnlyMaxBytes, uint64(200_000))
	s.Less(ampOnlyMaxAllocs, uint64(25))

	lt10K := strings.Repeat("<", 10_000)
	ltMaxBytes, ltMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{lt10K}, 10_000)
	})
	s.Less(ltMaxBytes, uint64(175_000))
	s.Less(ltMaxAllocs, uint64(25))

	dq40K := strings.Repeat(`"`, 40_000)
	dqMaxBytes, dqMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{dq40K}, 40_000)
	})
	s.Less(dqMaxBytes, uint64(450_000))
	s.Less(dqMaxAllocs, uint64(25))

	spaceAt40K := strings.Repeat(" ", 40_000) + "@"
	spaceAtMaxBytes, spaceAtMaxAllocs := measureAlloc(func() {
		_ = redactionFromMax([]string{spaceAt40K}, 40_003)
	})
	s.Less(spaceAtMaxBytes, uint64(400_000))
	s.Less(spaceAtMaxAllocs, uint64(30))

	spaceBang40K := strings.Repeat(" ", 40_000) + "!"
	spaceBangMax40Bytes, spaceBangMax40Allocs := measureAlloc(func() {
		_ = redactionFromMax([]string{spaceBang40K}, 40_001)
	})
	s.Less(spaceBangMax40Bytes, uint64(200_000))
	s.Less(spaceBangMax40Allocs, uint64(25))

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
	s.Less(spaceSlashMaxAllocs, uint64(55))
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

func measureAlloc(fn func()) (uint64, uint64) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	// measureAlloc warms up runtime state and takes the minimum of twelve runs because GC or pool misses under -race add jitter.
	fn()
	minBytes, minAllocs := ^uint64(0), ^uint64(0)
	for range 12 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		minBytes = min(minBytes, after.TotalAlloc-before.TotalAlloc)
		minAllocs = min(minAllocs, after.Mallocs-before.Mallocs)
	}
	return minBytes, minAllocs
}
