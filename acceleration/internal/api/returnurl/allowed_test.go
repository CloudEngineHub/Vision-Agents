package returnurl

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// appPrefixEntry is an entry that matches every path under /app/.
const appPrefixEntry = "https://app.example/app/*"

type AllowedSuite struct {
	suite.Suite
}

func TestAllowedSuite(t *testing.T) {
	suite.Run(t, new(AllowedSuite))
}

// assertMatch checks that each sent URL passes Check and matches entry, alone and listed second.
func (s *AllowedSuite) assertMatch(entry string, sent ...string) {
	s.T().Helper()
	s.Require().NoError(CheckEntry(entry), entry)
	for _, raw := range sent {
		s.Require().NoError(Check(raw), raw)
		s.True(Allowed([]string{entry}, raw), "%s should match %s", raw, entry)
		s.True(Allowed([]string{"https://unrelated.example/x", entry}, raw), "%s should match %s listed second", raw, entry)
	}
}

// assertNoMatch checks that each sent URL passes Check and matches no entry of entries.
func (s *AllowedSuite) assertNoMatch(entries []string, sent ...string) {
	s.T().Helper()
	for _, entry := range entries {
		s.Require().NoError(CheckEntry(entry), entry)
	}
	for _, raw := range sent {
		s.Require().NoError(Check(raw), raw)
		s.False(Allowed(entries, raw), "%s should match none of %v", raw, entries)
	}
}

func (s *AllowedSuite) TestAnHTTPSURLMatchesWhateverTheCaseOfItsHostItsDefaultPortOrItsQuery() {
	s.assertMatch("https://app.example/connected",
		"https://app.example/connected", "https://APP.example:443/connected?x=1", "https://app.example/connected?",
		"https://app.example/connected?next=%2Fhome")
	s.assertMatch("https://app.example:443/connected", "https://app.example/connected")
}

func (s *AllowedSuite) TestAnHTTPSURLWithAnotherHostPortOrPathDoesNotMatch() {
	s.assertNoMatch([]string{"https://app.example/connected"},
		"https://app.example/connected/", "https://app.example/Connected", "https://app.example/connected/x",
		"https://app.example.other/connected", "https://other.app.example/connected", "https://app.example:8443/connected",
		"https://app.example/conn%65cted", "https://app.example")
	s.assertNoMatch([]string{"https://app.example:8443/connected"}, "https://app.example/connected")
}

func (s *AllowedSuite) TestAnEntryEndingInSlashStarMatchesEveryPathUnderIt() {
	s.assertMatch(appPrefixEntry, "https://app.example/app/", "https://app.example/app/a/b?c=d")
	s.assertMatch("https://app.example/*", "https://app.example/", "https://app.example/anything")
	s.assertNoMatch([]string{appPrefixEntry},
		"https://app.example/apple/x", "https://app.example/app", "https://app.example/", "https://other.example/app/x")
}

func (s *AllowedSuite) TestAnEntryWithoutSlashStarIsNotAPrefix() {
	s.assertNoMatch([]string{"https://app.example/app/"}, "https://app.example/app/x")
}

// RFC 8252 section 7.3: the app picks a free loopback port when it runs.
func (s *AllowedSuite) TestALoopbackEntryWithNoPortMatchesEveryPort() {
	s.assertMatch("http://127.0.0.1/callback", "http://127.0.0.1/callback", "http://127.0.0.1:53123/callback?state=x")
	s.assertMatch("http://localhost/callback", "http://localhost:8080/callback")
	s.assertMatch("http://[::1]/callback", "http://[::1]:9000/callback")
}

func (s *AllowedSuite) TestALoopbackEntryWithAPortMatchesOnlyThatPort() {
	s.assertMatch("http://localhost:5173/connected.html", "http://localhost:5173/connected.html")
	s.assertNoMatch([]string{"http://localhost:5173/connected.html"},
		"http://localhost:5174/connected.html", "http://localhost/connected.html")
}

func (s *AllowedSuite) TestALoopbackURLOnAnotherHostOrSchemeDoesNotMatch() {
	s.assertNoMatch([]string{"http://localhost/callback"},
		"http://127.0.0.1/callback", "http://[::1]/callback", "https://localhost/callback", "http://localhost/callback/x")
	s.assertNoMatch([]string{"http://127.0.0.1/callback"}, "http://127.0.0.2/callback")
}

func (s *AllowedSuite) TestAnAppSchemeURLMatchesOnItsSchemeHostAndPath() {
	s.assertMatch("com.example.app:/connected", "com.example.app:/connected", "Com.Example.App:/connected?status=x")
	s.assertMatch("com.example.app://sign-in", "com.example.app://sign-in", "com.example.app://SIGN-IN")
	s.assertMatch("com.example.app:/connectors/*", "com.example.app:/connectors/done")
	s.assertMatch("com.example.app:connected", "com.example.app:connected")
	s.assertNoMatch([]string{"com.example.app:/connected"},
		"com.example.other:/connected", "com.example.app:/connected/x", "com.example.app://connected", "com.example.app:connected")
	s.assertNoMatch([]string{"com.example.app://sign-in"}, "com.example.app://sign-out", "com.example.app://sign-in/x")
	s.assertNoMatch([]string{"com.example.app:connected"}, "com.example.app:other")
	s.assertNoMatch([]string{"com.example.app://host:8000/x"}, "com.example.app://host:9000/x", "com.example.app://host/x")
}

func (s *AllowedSuite) TestASentURLWithADotSegmentOrAnEncodedSeparatorMatchesNoEntry() {
	s.assertNoMatch([]string{appPrefixEntry, "https://app.example/*"},
		"https://app.example/app/../admin", "https://app.example/app/./x", "https://app.example/app/%2e%2e/admin",
		"https://app.example/app/%2E/x", "https://app.example/app/a%2fb", "https://app.example/app/a%2Fb",
		"https://app.example/app/a%5cb", "https://app.example/app/a%5Cb", `https://app.example/app/a\b`,
		"https://app.example/app/a%2eb", "https://app.example/app/a%2Eb")
	s.assertNoMatch([]string{appSchemePrefixEntry}, "com.example.app:/app/../x", "com.example.app:/app/%2e%2e/x")
	s.assertNoMatch([]string{"com.example.app:connected"}, "com.example.app:./connected")
}

func (s *AllowedSuite) TestAPathParameterUnderASlashStarEntryMatchesNothing() {
	s.assertNoMatch([]string{appPrefixEntry},
		"https://app.example/app/..;/admin", "https://app.example/app/a;b", "https://app.example/app/a/b;c=d/e")
	s.assertNoMatch([]string{appSchemePrefixEntry}, "com.example.app:/app/a;b")
}

const appSchemePrefixEntry = "com.example.app:/app/*"

// assertNoMatchUnderBoth asserts that each tail, sent under /app/, matches neither an https nor an
// app-scheme entry that ends in /*.
func (s *AllowedSuite) assertNoMatchUnderBoth(tails ...string) {
	for _, tail := range tails {
		s.assertNoMatch([]string{appPrefixEntry}, "https://app.example/app/"+tail)
		s.assertNoMatch([]string{appSchemePrefixEntry}, "com.example.app:/app/"+tail)
	}
}

func (s *AllowedSuite) TestAnEncodedDotAtAnyDepthUnderASlashStarEntryMatchesNothing() {
	s.assertNoMatchUnderBoth(
		"%252e%252e/admin", "%252e/x", "a%252eb", "%252E%252E/admin", "a%252Eb",
		"%25%32e/x", "%25%32E/x", "%25%32%65/x", "%252%65/x", "%25%32%45/x", "%25%32e%25%32e/admin",
		"%25252e/x", "%2525252e/x", "%2525%32%65/x", "%25252E%25252e/x", ".%252e/x", "%252e./x", "%252e%252e%25")
}

func (s *AllowedSuite) TestAnEncodedSlashAtAnyDepthUnderASlashStarEntryMatchesNothing() {
	s.assertNoMatchUnderBoth(
		"a%252fb", "a%252Fb", "a%25%32fb", "a%25%32Fb", "a%252%46b", "a%25252fb", "a%2525%32fb", "a%2525252fb")
}

func (s *AllowedSuite) TestAnEncodedBackslashAtAnyDepthUnderASlashStarEntryMatchesNothing() {
	s.assertNoMatchUnderBoth(
		"a%255cb", "a%255Cb", "a%25%35cb", "a%25%35%63b", "a%25%35Cb", "a%2525%35cb", "a%25255cb", "a%252525255cb")
}

func (s *AllowedSuite) TestAnEncodedPathParameterAtAnyDepthUnderASlashStarEntryMatchesNothing() {
	s.assertNoMatchUnderBoth(
		"a%3bb", "a%3Bb", "..%3b/x", "a%253bb", "a%253Bb", "a%25%33bb", "a%25%33%42b", "a%2525%3Bb", "a%25253bb", "a%252525253bb")
}

func (s *AllowedSuite) TestAnOverlongEncodingOfADotOrSeparatorUnderASlashStarEntryMatchesNothing() {
	s.assertNoMatchUnderBoth("%c0%ae%c0%ae/x", "%C0%AE/x", "%e0%80%ae/x", "a%c0%afb", "a%c1%9cb", "%25c0%25ae/x", "%25252525ff")
}

func (s *AllowedSuite) TestAPathOfValidUTF8UnderASlashStarEntryStillMatches() {
	s.assertMatch(appPrefixEntry, "https://app.example/app/caf%C3%A9", "https://app.example/app/%25C3%25A9")
}

func (s *AllowedSuite) TestAPathThatStillDecodesAfterFiveRoundsUnderASlashStarEntryMatchesNothing() {
	s.assertMatch(appPrefixEntry, "https://app.example/app/a%2525252520b")
	s.assertNoMatchUnderBoth("a%252525252520b", "a%25252525252520b")
}

func (s *AllowedSuite) TestAPlainPathUnderASlashStarEntryStillMatches() {
	s.assertMatch(appPrefixEntry, "https://app.example/app/a/b", "https://app.example/app/a%20b",
		"https://app.example/app/100%25", "https://app.example/app/a%2520b", "https://app.example/app/a%2525b", "https://app.example/app/a%252",
		"https://app.example/app/a%25%32%30b", "https://app.example/app/a%253Ab")
	s.assertMatch(appSchemePrefixEntry, "com.example.app:/app/a/b", "com.example.app:/app/a%2520b", "com.example.app:/app/100%25")
}

func (s *AllowedSuite) TestAnExactEntryKeepsItsRuleForAPathParameterAndATwiceEncodedDot() {
	s.assertMatch("https://app.example/a;b", "https://app.example/a;b")
	s.assertMatch("https://app.example/a%252eb", "https://app.example/a%252eb")
	s.assertMatch("https://app.example/a%25%32eb", "https://app.example/a%25%32eb")
	s.assertMatch("https://app.example/a%3bb", "https://app.example/a%3bb")
	s.assertNoMatch([]string{"https://app.example/a"}, "https://app.example/a;b", "https://app.example/a%252e")
}

func (s *AllowedSuite) TestNoListAndAnEmptyListMatchNothing() {
	s.False(Allowed(nil, "https://app.example/connected"))
	s.False(Allowed([]string{}, "https://app.example/connected"))
}

func (s *AllowedSuite) TestEntriesThatAReturnURLMayBeAreAccepted() {
	for _, entry := range []string{
		"https://app.example/connected", "https://app.example:8443/connected", appPrefixEntry,
		"https://app.example/*", "https://app.example", "http://localhost/callback", "http://127.0.0.1:8080/callback",
		"http://[::1]/callback", "com.example.app:/connected", "com.example.app://sign-in", "com.example.app:connected",
		"com.example.app:/connectors/*", "https://app.example/" + strings.Repeat("a", MaxBytes-len("https://app.example/*")-1) + "/*",
		"https://app.example/" + strings.Repeat("a", MaxBytes-len("https://app.example/")),
	} {
		s.NoError(CheckEntry(entry), entry)
	}
}

func (s *AllowedSuite) TestAnEntryWithAStarAnywhereButAFinalSlashStarIsRefused() {
	for _, entry := range []string{
		"https://*.app.example/connected", "https://app.example/app*", "https://app.example/*/x", "https://app.example/a*/b/*",
		"*", "https://app.example/**",
	} {
		s.EqualError(CheckEntry(entry), "must not have * except in a final /*", entry)
	}
}

func (s *AllowedSuite) TestAnEntryWithAQueryIsRefused() {
	for _, entry := range []string{"https://app.example/connected?from=app", "https://app.example/connected?", "com.example.app:/x?a=1"} {
		s.EqualError(CheckEntry(entry), "must not have a query", entry)
	}
}

func (s *AllowedSuite) TestAnEntryWithADotSegmentOrAnEncodedSeparatorIsRefused() {
	for _, entry := range []string{
		"https://app.example/app/../x", "https://app.example/./x", "https://app.example/%2e%2e/x", "https://app.example/%2E/x",
		"https://app.example/a%2fb", "https://app.example/a%2Fb", "https://app.example/a%5cb", `https://app.example/a\b`,
		"https://app.example/app/../*", "com.example.app:/a/../b", "https://app.example/a%2eb",
	} {
		s.EqualError(CheckEntry(entry), `must not have a . or .. segment, %2e, %2f, %5c or \ in the path`, entry)
	}
}

func (s *AllowedSuite) TestAnAppSchemeEntryWithNothingAfterTheSchemeIsRefused() {
	for _, entry := range []string{"com.example.app:", "com.example.app:/", "com.example.app:/*", "com.example.app://", "com.example.app:///"} {
		s.EqualError(CheckEntry(entry), "must have a host or a path after the scheme, such as com.example.app:/connected", entry)
	}
}

func (s *AllowedSuite) TestAnEntryThatNoReturnURLMayBeIsRefusedWithTheReasonOfCheck() {
	for _, entry := range []string{
		"", "/connected", "http://app.example/connected", "https://app.example/connected#done", "https://user@app.example/x",
		"javascript:alert(1)", "https://app.example/" + strings.Repeat("a", MaxBytes),
	} {
		reason := Check(entry)
		s.Require().Error(reason, entry)
		s.EqualError(CheckEntry(entry), reason.Error(), entry)
	}
	s.EqualError(CheckEntry("https://app.example/"+strings.Repeat("a", MaxBytes)+"/*"), Check("https://app.example/"+strings.Repeat("a", MaxBytes)+"/").Error())
}

func (s *AllowedSuite) TestAnEntryOfOneByteOverTheLimitIsRefused() {
	for _, entry := range []string{
		"https://app.example/" + strings.Repeat("a", MaxBytes-len("https://app.example/*")) + "/*",
		"https://app.example/" + strings.Repeat("a", MaxBytes-len("https://app.example/")+1),
	} {
		s.Require().Len(entry, MaxBytes+1)
		s.EqualError(CheckEntry(entry), "must have 2048 bytes or fewer")
	}
}

// A host the sender writes with a letter that folds to an ASCII one only under Unicode rules is
// another host (U+017F is the long s).
func (s *AllowedSuite) TestAnAppSchemeHostThatOnlyUnicodeCaseFoldingEqualsIsAnotherHost() {
	s.assertMatch("com.example.app://azones.example/x", "com.example.app://AZONES.example/x")
	s.assertNoMatch([]string{"com.example.app://azones.example/x"}, "com.example.app://azone\u017f.example/x")
}

func (s *AllowedSuite) TestAHostMatchesWhateverTheCaseOfEachLetterOnEitherSide() {
	for c := 'a'; c <= 'z'; c++ {
		upper, lower := string(c-'a'+'A'), string(c)
		s.assertMatch("https://"+upper+"a.example/x", "https://"+lower+"a.example/x")
		s.assertMatch("https://"+lower+"a.example/x", "https://"+upper+"a.example/x")
	}
}

func (s *AllowedSuite) TestAReturnURLOfOneByteOverTheLimitIsRefused() {
	atLimit := "https://app.example/" + strings.Repeat("a", MaxBytes-len("https://app.example/"))
	s.Require().Len(atLimit, MaxBytes)
	s.NoError(Check(atLimit))
	s.EqualError(Check(atLimit+"a"), "must have 2048 bytes or fewer")
}
