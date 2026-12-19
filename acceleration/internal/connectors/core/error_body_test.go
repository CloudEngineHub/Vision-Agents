package core

import (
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

func (s *ErrorBodySuite) TestPathEscapeOnlyLeavesAmpersandAmongJSONEscapedBytes() {
	for b := range 256 {
		escaped := url.PathEscape(string([]byte{byte(b)}))
		for i := 0; i < len(escaped); i++ {
			c := escaped[i]
			s.GreaterOrEqual(c, byte(0x20), "byte 0x%02x produced control char", b)
			s.Less(c, byte(0x7f), "byte 0x%02x produced non-ASCII char", b)
			s.NotContains(`"\/<>`, string(c), "byte 0x%02x produced JSON-escaped char %q", b, c)
		}
		for _, form := range jsonEscaped(escaped) {
			if b == '&' {
				s.Contains([]string{escaped, `\u0026`}, form)
			} else {
				s.Equal(escaped, form, "byte 0x%02x differed under jsonEscaped", b)
			}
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

	forms8 := redactionFromMax([]string{"a&b"}, 7)
	s.Len(forms8, 3) // "a%2526b", "a%26b", "a&b" (skips "a\u0026b" len 8)
}

func (s *ErrorBodySuite) TestRedactionFromDeduplicatesFoldedPercentEscapes() {
	forms := redactionFrom([]string{"a%2Fb", "a%2fb"})
	s.Len(forms, 5)
}

func measureAlloc(fn func()) (uint64, uint64) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	// measureAlloc warms up runtime state and takes the minimum of three runs because GC or pool misses under -race add jitter.
	fn()
	minBytes, minAllocs := ^uint64(0), ^uint64(0)
	for range 3 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		minBytes = min(minBytes, after.TotalAlloc-before.TotalAlloc)
		minAllocs = min(minAllocs, after.Mallocs-before.Mallocs)
	}
	return minBytes, minAllocs
}
