package core_test

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// LoggedDescriptionSuite is what a log line keeps of a provider's error_description (AI-1245):
// what the request carried redacted, URLs kept to their host, at most 256 bytes.
type LoggedDescriptionSuite struct {
	suite.Suite
}

func TestLoggedDescriptionSuite(t *testing.T) {
	suite.Run(t, new(LoggedDescriptionSuite))
}

func (s *LoggedDescriptionSuite) TestAnEchoedSecretIsRedactedAndAURLKeepsItsHost() {
	text := "refresh token rt-secret-1 is revoked, see https://idp.example/errors/rt-secret-1?client_secret=cs-2 now"

	s.Equal("refresh token [redacted] is revoked, see https://idp.example now",
		core.LoggedDescription(text, "rt-secret-1", "cs-2"))
}

// TestAURLEscapedEchoOfASecretIsRedacted (AI-1649): a token request's form body and basic auth
// carry a secret QueryEscaped, and a provider may echo it so, or PathEscaped.
func (s *LoggedDescriptionSuite) TestAURLEscapedEchoOfASecretIsRedacted() {
	text := "bad s3cr%2Fet%2Btok%3Den%26x, path s3cr%2Fet+tok=en&x, raw s3cr/et+tok=en&x"

	s.Equal("bad [redacted], path [redacted], raw [redacted]", core.LoggedDescription(text, "s3cr/et+tok=en&x"))
}

func (s *LoggedDescriptionSuite) TestALowercasePercentEscapedEchoOfASecretIsRedacted() {
	text := "query s3cr%2fet%2btok%3den%26x, path s3cr%2fet+tok=en&x, upper s3cr%2Fet%2Btok%3Den%26x"

	s.Equal("query [redacted], path [redacted], upper [redacted]", core.LoggedDescription(text, "s3cr/et+tok=en&x"))
}

func (s *LoggedDescriptionSuite) TestNonEscapeLettersStayCaseSensitive() {
	s.Equal("header [redacted], literal x-key",
		core.LoggedDescription("header X-Key, literal x-key", "X-Key"))
	s.Equal("pair [redacted], lower-pair X-ab",
		core.LoggedDescription("pair X-AB, lower-pair X-ab", "X-AB"))
	s.Equal("mixed [redacted], lower-non-esc x-key%2fa",
		core.LoggedDescription("mixed X-Key%2fA, lower-non-esc x-key%2fa", "X-Key%2FA"))
	s.Equal("pct [redacted], non-esc %00X-ab",
		core.LoggedDescription("pct %00X-AB, non-esc %00X-ab", "%00X-AB"))
}

func (s *LoggedDescriptionSuite) TestMixedCasePercentEscapesNormalizeBothNibbles() {
	s.Equal("hex [redacted]", core.LoggedDescription("hex s%a2%af%fa", "s%A2%aF%Fa"))
	s.Equal("raw [redacted]", core.LoggedDescription(`raw a"b\c`, `a"b\c`))
}

func (s *LoggedDescriptionSuite) TestInvalidPercentHexNibblesMatchOnlyExactCase() {
	s.Equal("ok [redacted], bad-second s%a2%Fg",
		core.LoggedDescription("ok s%a2%FG, bad-second s%a2%Fg", "s%A2%FG"))
	s.Equal("ok [redacted], bad-first s%a2%gF",
		core.LoggedDescription("ok s%a2%GF, bad-first s%a2%gF", "s%A2%GF"))
	s.Equal("ok [redacted], bad-G s%0f%Gf",
		core.LoggedDescription("ok s%0f%GF, bad-G s%0f%Gf", "s%0F%GF"))
	s.Equal("ok [redacted], bad-second-nonhex s%f/a",
		core.LoggedDescription("ok s%F/a, bad-second-nonhex s%f/a", "s%F/a"))
}

func (s *LoggedDescriptionSuite) TestPercentHexDigitBoundariesRejectAdjacentNonHexASCII() {
	const boundarySecret = "s%0F%9F%fA%/F%:F%@F%`F%gF"
	s.Equal("ok [redacted]", core.LoggedDescription("ok s%0f%9f%fa%/F%:F%@F%`F%gF", boundarySecret))
	s.Equal("bad-slash s%0f%9f%fa%/f%:F%@F%`F%gF", core.LoggedDescription("bad-slash s%0f%9f%fa%/f%:F%@F%`F%gF", boundarySecret))
	s.Equal("bad-colon s%0f%9f%fa%/F%:f%@F%`F%gF", core.LoggedDescription("bad-colon s%0f%9f%fa%/F%:f%@F%`F%gF", boundarySecret))
	s.Equal("bad-at s%0f%9f%fa%/F%:F%@f%`F%gF", core.LoggedDescription("bad-at s%0f%9f%fa%/F%:F%@f%`F%gF", boundarySecret))
	s.Equal("bad-tick s%0f%9f%fa%/F%:F%@F%`f%gF", core.LoggedDescription("bad-tick s%0f%9f%fa%/F%:F%@F%`f%gF", boundarySecret))
	s.Equal("bad-g s%0f%9f%fa%/F%:F%@F%`F%gf", core.LoggedDescription("bad-g s%0f%9f%fa%/F%:F%@F%`F%gf", boundarySecret))
}

func (s *LoggedDescriptionSuite) TestTrailingPercentAndShortEscapeAreRedactedExact() {
	s.Equal("tail [redacted]", core.LoggedDescription("tail ab%2", "ab%2"))
	s.Equal("short ab%", core.LoggedDescription("short ab%", "ab%2"))
}

func (s *LoggedDescriptionSuite) TestAMixedCasePercentEscapedEchoOfASecretIsRedacted() {
	s.Equal("mixed [redacted], byte-a [redacted], byte-b [redacted], utf8-a [redacted], utf8-b [redacted]",
		core.LoggedDescription(
			"mixed s4cr%2Fet%2btok%3Den%26y, byte-a s%Fa, byte-b s%fA, utf8-a caf%c3%A9%21, utf8-b caf%C3%a9%21",
			"s4cr/et+tok=en&y", "s\xfa", "café!",
		))
	s.Equal("upper [redacted], lower-non-esc z-key%2fa",
		core.LoggedDescription("upper Z-Key%2FA, lower-non-esc z-key%2fa", "Z-Key%2fA"))
}

func (s *LoggedDescriptionSuite) TestPercentRedactionPreservesUnmatchedCaseAndHandlesMultipleAndNestedSecrets() {
	const shortKey = "Z-Key%2fB"
	s.Equal("[redacted]", core.LoggedDescription("Z-Key%2FB", shortKey))
	s.Equal("[redacted] tail", core.LoggedDescription("Z-Key%2FB tail", shortKey))
	s.Equal("keep %2F before [redacted] then [redacted] dup [redacted][redacted] adj [redacted][redacted] nest [redacted] tail [redacted] and %2B",
		core.LoggedDescription(
			"keep %2F before Z-Key%2FB then Z-Key%2fB dup Z-Key%2FBZ-Key%2fB adj Z-Key%2fBY-Tok%2b1 nest Z-Key-9f8e%2FA tail Z-Key%2FB and %2B",
			shortKey, "Y-Tok%2B1", "Z-Key-9f8e%2fA",
		))
	s.Equal("overlap a[redacted] end", core.LoggedDescription("overlap aa%2fb end", "a%2Fb"))
	s.Equal("lower-key AB%2f1", core.LoggedDescription("lower-key AB%2f1", "ab%2f1"))
}

func (s *LoggedDescriptionSuite) TestHexLeadingSecretAfterPercentIsRedacted() {
	s.Equal("50%[redacted] tail", core.LoggedDescription("50%AB1234 tail", "AB1234"))
	s.Equal("50%[redacted] tail", core.LoggedDescription("50%AB%2f12 tail", "AB%2F12"))
	s.Equal("50%ab%2f12 tail", core.LoggedDescription("50%ab%2f12 tail", "AB%2F12"))
	s.Equal("pct [redacted], bad %%2g", core.LoggedDescription("pct %%2f, bad %%2g", "%%2F", "%%2G"))
}

// TestAJSONEscapedEchoOfASecretIsRedacted: a JSON body echoes a secret escaped, its & as \u0026
// by Go's encoding/json, its / as \/ by PHP's json_encode, or with only its " and \ escaped.
func (s *LoggedDescriptionSuite) TestAJSONEscapedEchoOfASecretIsRedacted() {
	secret := `tok/a&b<c"d\e`
	text := `go tok/a\u0026b\u003cc\"d\\e, php tok\/a\u0026b\u003cc\"d\\e, plain tok/a&b<c\"d\\e, plain php tok\/a&b<c\"d\\e`

	s.Equal("go [redacted], php [redacted], plain [redacted], plain php [redacted]", core.LoggedDescription(text, secret))
}

func (s *LoggedDescriptionSuite) TestADoubleURLEscapedEchoOfASecretIsRedacted() {
	secret := "a b/c&d"
	text := "qq a%2Bb%252Fc%2526d, qq-l a%2bb%252fc%2526d, pq a+b%252Fc%2526d, pq-l a+b%252fc%2526d, qp a%2520b%252Fc%26d, qp-l a%2520b%252fc%26d, pp a%2520b%252Fc&d, pp-l a%2520b%252fc&d"

	s.Equal("qq [redacted], qq-l [redacted], pq [redacted], pq-l [redacted], qp [redacted], qp-l [redacted], pp [redacted], pp-l [redacted]", core.LoggedDescription(text, secret))
}

func (s *LoggedDescriptionSuite) TestAPathEscapedJSONHTMLEscapedEchoOfASecretIsRedacted() {
	secret := "a b/c&d"
	text := `p a%20b%2Fc\u0026d, p-l a%20b%2fc\u0026d, pp a%2520b%252Fc\u0026d, pp-l a%2520b%252fc\u0026d`

	s.Equal("p [redacted], p-l [redacted], pp [redacted], pp-l [redacted]", core.LoggedDescription(text, secret))
	s.Equal("p [redacted], pp [redacted]",
		core.LoggedDescription(`p a%20b%2Fc\u0026d\u0026e, pp a%2520b%252fc\u0026d\u0026e`, "a b/c&d&e"))
}

// TestASecretHoldingAnotherIsTakenOutWhole (AI-3675 S1.2): api_key's key may hold its header
// name, and taking the name out first would leave the rest of the key.
func (s *LoggedDescriptionSuite) TestASecretHoldingAnotherIsTakenOutWhole() {
	s.Equal("seen [redacted], header [redacted]",
		core.LoggedDescription("seen X-Key-9f8e7d6c5b, header X-Key", "X-Key", "X-Key-9f8e7d6c5b"))
}

// TestASecretOfOneByteIsLeftAlone: a byte alone names nothing, and taking it out would take
// out every such byte, as the Exchange's redaction leaves it.
func (s *LoggedDescriptionSuite) TestASecretOfOneByteIsLeftAlone() {
	s.Equal("a denied consent", core.LoggedDescription("a denied consent", "a", ""))
}

func (s *LoggedDescriptionSuite) TestALongDescriptionIsCutTo256Bytes() {
	described := core.LoggedDescription(strings.Repeat("a", 300))

	s.Equal(strings.Repeat("a", 256), described)
	s.LessOrEqual(len(described), 256)
}

// TestACutInsideARuneLeavesThatRuneOut: 255 bytes and a two-byte rune are 257 bytes, so the cut
// at 256 falls inside the rune.
func (s *LoggedDescriptionSuite) TestACutInsideARuneLeavesThatRuneOut() {
	described := core.LoggedDescription(strings.Repeat("a", 255) + "é")

	s.Equal(strings.Repeat("a", 255), described)
	s.True(utf8.ValidString(described))
}

func (s *LoggedDescriptionSuite) TestADescriptionOf256BytesIsKeptWhole() {
	text := strings.Repeat("a", 254) + "é"

	s.Equal(text, core.LoggedDescription(text))
}

func (s *LoggedDescriptionSuite) TestACompleteTextEndingWithASecretPrefixIsKept() {
	s.Equal("prefix abcd", core.LoggedDescription("prefix abcd", "abcd/ef"))
}

func (s *LoggedDescriptionSuite) TestLoggedDescriptionSkipsOversizedSecretsWithLowAllocations() {
	slash100K := strings.Repeat("/", 100_000)

	emptyAllocs := testing.AllocsPerRun(10, func() {
		s.Empty(core.LoggedDescription("", slash100K))
	})
	s.Zero(emptyAllocs)

	deniedAllocs := testing.AllocsPerRun(10, func() {
		s.Equal("denied", core.LoggedDescription("denied", slash100K))
	})
	s.Less(deniedAllocs, float64(10))

	longText := strings.Repeat("a", 100_000)
	slash40K := strings.Repeat("/", 40_000)
	// When the secret fits in text (40 KB <= 100 KB) but its URL-escaped form does not
	// (120 KB > 100 KB), skip double-escaping so allocations stay well below 2 MB.
	bytes40K := measureAllocBytes(func() {
		_ = core.LoggedDescription(longText, slash40K)
	})
	s.Less(bytes40K, uint64(1_500_000))

	space40K := strings.Repeat(" ", 40_000)
	bytesSpace40K := measureAllocBytes(func() {
		_ = core.LoggedDescription(longText, space40K)
	})
	s.Less(bytesSpace40K, uint64(1_300_000))

	slash30KAmp := strings.Repeat("/", 30_000) + "&"
	bytes30KAmp := measureAllocBytes(func() {
		_ = core.LoggedDescription(longText, slash30KAmp)
	})
	s.Less(bytes30KAmp, uint64(5_000_000))

	spaceAmp25K := strings.Repeat(" &", 25_000)
	bytesSpaceAmp25K := measureAllocBytes(func() {
		_ = core.LoggedDescription(longText, spaceAmp25K)
	})
	s.Less(bytesSpaceAmp25K, uint64(2_800_000))
}

func (s *LoggedDescriptionSuite) TestRFC3986EncodeURIComponentAndHTMLEscapedSecretsAreRedacted() {
	secret := "a b!c&d<e\"f'g"
	text := strings.Join([]string{
		"rfc a%20b%21c%26d%3Ce%22f%27g",
		"rfc2 a%2520b%2521c%2526d%253ce%2522f%2527g",
		"ec a%20b!c%26d%3Ce%22f'g",
		"ec2 a%2520b!c%2526d%253ce%2522f'g",
		"qec a%2520b%21c%2526d%253Ce%2522f%27g",
		"h4 a b!c&amp;d&lt;e&quot;f'g",
		"goh a b!c&amp;d&lt;e&#34;f&#39;g",
		"ph a%20b%21c&amp;d%3Ce%22f%27g",
		"pph a%2520b%2521c&amp;d%253Ce%2522f%2527g",
	}, " ")
	s.Equal("rfc [redacted] rfc2 [redacted] ec [redacted] ec2 [redacted] qec [redacted] h4 [redacted] goh [redacted] ph [redacted] pph [redacted]",
		core.LoggedDescription(text, secret))
}

func (s *LoggedDescriptionSuite) TestUppercaseJSONUnicodeAndMixedInnerDoubleEscapesAreRedacted() {
	s.Equal("json [redacted] esc [redacted] dbl [redacted] keep literal \\\\u003C",
		core.LoggedDescription(`json a\u003Cb esc a\\\u003Cb dbl a%252fb%253Cc keep literal \\u003C`, "a<b", `a\<b`, "a/b<c", `a\u003cb`))
	s.Equal("keep %25AB and %2525AB", core.LoggedDescription("keep %25AB and %2525AB", "%ab"))
}

func (s *LoggedDescriptionSuite) TestNormalNonSecretTextIsUnchanged() {
	s.Equal("access denied for scope read:user, see https://idp.example",
		core.LoggedDescription("access denied for scope read:user, see https://idp.example/docs?x=1", "rt-secret/1&2"))
	s.Equal("plain text with &lt;tag&gt; and !*'() symbols",
		core.LoggedDescription("plain text with &lt;tag&gt; and !*'() symbols", "tok/1!2&3"))
	s.Equal(`literal \\u003c and %25AB and &amp;`,
		core.LoggedDescription(`literal \\u003c and %25AB and &amp;`, "a/b<c&d"))
}

func (s *LoggedDescriptionSuite) TestExactLengthEncodedFormsAreRedacted() {
	s.Equal("[redacted]", core.LoggedDescription("a%2Fb", "a/b"))
	s.Equal("[redacted]", core.LoggedDescription("a%20b", "a b"))
}

func (s *LoggedDescriptionSuite) TestLeadingAmpersandPathEscapedJSONFormIsRedacted() {
	s.Equal("[redacted]", core.LoggedDescription(`\u0026a%2Fb`, "&a/b"))
}

func (s *LoggedDescriptionSuite) TestEncodedURLsInDescriptionKeepOnlyTheirHosts() {
	text := `token rt-1 failed, see https:\/\/idp.example\/e?t=rt-1 and https%3A%2F%2Fother.example%2Fp%3Fs%3D2`

	s.Equal("token [redacted] failed, see https://idp.example and https://other.example",
		core.LoggedDescription(text, "rt-1"))
}

func (s *LoggedDescriptionSuite) TestEncodedHostnameBytesInPercentEncodedURLsAreRedacted() {
	const secret = "rt-1"
	s.Equal(seeRedactedURL, core.LoggedDescription("see https%3A%2F%2F%72%74-1.example%2Fp?x=1", secret))
	s.Equal(seeRedactedURL, core.LoggedDescription("see https%3A%2F%2Frt%2D1.example%2Fp?x=1", secret))
}

const seeRedactedURL = "see <url>"

func measureAllocBytes(fn func()) uint64 {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	// Warm up runtime state and take the minimum of twelve runs because GC or pool misses under -race add jitter.
	fn()
	minBytes := ^uint64(0)
	for range 12 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		fn()
		runtime.ReadMemStats(&after)
		minBytes = min(minBytes, after.TotalAlloc-before.TotalAlloc)
	}
	return minBytes
}

// LoggedMessageSuite is what a log line says of the error a call returned (LoggedMessage,
// AI-1242): the provider's or the refusal's words, with no URL's path or query, cut to 1 KiB.
type LoggedMessageSuite struct {
	suite.Suite
}

func TestLoggedMessageSuite(t *testing.T) {
	suite.Run(t, new(LoggedMessageSuite))
}

func (s *LoggedMessageSuite) TestAToolErrorIsTheToolsOwnWords() {
	err := stack.Wrap(&core.ToolError{Message: "the record is locked"})

	s.Equal("the record is locked", core.LoggedMessage(err, nil))
}

// S1.1 of AI-3674: what an UnreachedError keeps from the model is on the line, its URL kept to
// its host as any other's.
func (s *LoggedMessageSuite) TestAnUnreachedErrorAddsWhatFailed() {
	sending := &url.Error{Op: "Get", URL: "https://crm.example/people/u1?email=alice%40example.com", Err: io.EOF}
	err := stack.Wrap(&core.UnreachedError{Message: "http: crm__lookup: the API could not be reached", Err: sending})

	s.Equal(`http: crm__lookup: the API could not be reached: Get "https://crm.example": EOF`, core.LoggedMessage(err, nil))
}

// R2.1 of AI-3674: an UnreachedError with no cause is its Message alone on the line.
func (s *LoggedMessageSuite) TestAnUnreachedErrorWithNoCauseIsItsMessage() {
	err := stack.Wrap(&core.UnreachedError{Message: "http: crm__lookup: the API could not be reached"})

	s.Equal("http: crm__lookup: the API could not be reached", core.LoggedMessage(err, nil))
}

func (s *LoggedMessageSuite) TestNoErrorIsNoMessage() {
	s.Empty(core.LoggedMessage(nil, nil))
}

// TestARedactedURLStillKeepsItsHost: the URLs are cut before redact runs, so a URL whose path
// redact takes out still keeps its host, and redact takes the token out of the rest.
func (s *LoggedMessageSuite) TestARedactedURLStillKeepsItsHost() {
	redact := strings.NewReplacer("/primary/mcp", "[redacted]", queryToken, "[redacted]").Replace
	err := errors.New(`Post "https://crm.example/primary/mcp": invalid token ` + queryToken)

	s.Equal(`Post "https://crm.example": invalid token [redacted]`, core.LoggedMessage(err, redact))
}

func (s *LoggedMessageSuite) TestAURLErrorKeepsOnlyItsHost() {
	sending := &url.Error{Op: "Post", URL: "https://user:pass@crm.example/mcp/v1?access_token=" + queryToken + "#frag", Err: io.EOF}
	err := stack.Wrap(fmt.Errorf("mcp: crm__whoami: %w", sending))

	s.Equal(`mcp: crm__whoami: Post "https://crm.example": EOF`, core.LoggedMessage(err, nil))
}

// TestAURLTheSDKFlattenedIntoTextKeepsOnlyItsHost: the MCP SDK wraps a failed reconnect with
// %v (go-sdk v1.8.0 mcp/streamable.go:2174 and :2560), so no *url.Error is left to find.
func (s *LoggedMessageSuite) TestAURLTheSDKFlattenedIntoTextKeepsOnlyItsHost() {
	sending := &url.Error{Op: "Get", URL: "https://crm.example/mcp?access_token=" + queryToken, Err: io.EOF}
	err := fmt.Errorf("standalone SSE request failed (session ID: s1): %v", sending)

	s.Equal(`standalone SSE request failed (session ID: s1): Get "https://crm.example": EOF`, core.LoggedMessage(err, nil))
}

// An unparseable URL (the %zz) is replaced whole, its query token with it.
func (s *LoggedMessageSuite) TestAURLThatDoesNotParseIsReplacedWhole() {
	err := errors.New(`Get "https://crm.example/%zz?access_token=` + queryToken + `": EOF`)

	s.Equal(`Get "<url>": EOF`, core.LoggedMessage(err, nil))
}

func (s *LoggedMessageSuite) TestAnUppercaseSchemeKeepsOnlyItsHost() {
	err := errors.New(`Get "HTTPS://crm.example/mcp?access_token=` + queryToken + `": EOF`)

	s.Equal(`Get "https://crm.example": EOF`, core.LoggedMessage(err, nil))
}

func (s *LoggedMessageSuite) TestKeepHostsHandlesEscapedQuotesAndBackslashes() {
	s.Equal(`Post "https://evil.example": redirect refused`,
		core.KeepHosts(`Post "https://evil.example/cb?a=\"b&secret=1": redirect refused`))
	s.Equal(`Post "https://evil.example": redirect refused`,
		core.KeepHosts(`Post "https://evil.example/cb?a=1\\": redirect refused`))
	s.Equal(`Post "https://evil.example": redirect refused`,
		core.KeepHosts(`Post "https://evil.example/cb?a=\\\"b&secret=1": redirect refused`))
	s.Equal(`Post "https://evil.example": redirect refused`,
		core.KeepHosts(`Post "https://evil.example/cb?a=1\nb&secret=1": redirect refused`))
	s.Equal(`Post "https://evil.example": redirect refused`,
		core.KeepHosts(`Post "https://evil.example/cb?a=1\"": redirect refused`))
	s.Equal(`Post "<url>": redirect refused`,
		core.KeepHosts(`Post "https://evil.example\\?secret=1": redirect refused`))
	s.Equal(`see https://evil.example\ next`,
		core.KeepHosts(`see https://evil.example/path\ next`))
	s.Equal(`plain prose with "quotes" and \\ backslashes`,
		core.KeepHosts(`plain prose with "quotes" and \\ backslashes`))
}

func (s *LoggedMessageSuite) TestKeepHostsRedactsNonHTTPSchemesAndRespectsBoundaries() {
	s.Equal(`Post "ftp://evil.example": refused`,
		core.KeepHosts(`Post "ftp://user:pass@evil.example/path?k=v": refused`))
	s.Equal(`Post "ftp://evil.example": refused`,
		core.KeepHosts(`Post "FTP://user:pass@evil.example/path?k=v": refused`))
	s.Equal(`Post "<url>": refused`,
		core.KeepHosts(`Post "file:///etc/passwd?k=v": refused`))
	s.Equal(`Post "gopher://evil.example": refused`,
		core.KeepHosts(`Post "gopher://evil.example/1/secret?k=v": refused`))
	s.Equal(`Post "custom+scheme://evil.example": refused`,
		core.KeepHosts(`Post "custom+scheme://user:pass@evil.example/p?k=v": refused`))
	s.Equal(`Post "foo+https://evil.example": refused`,
		core.KeepHosts(`Post "foo+https://evil.example/p?k=v": refused`))
	s.Equal(`Post "s3://evil.example": refused`,
		core.KeepHosts(`Post "s3://user:pass@evil.example/p?k=v": refused`))
	s.Equal(`Post "s-://evil.example": refused`,
		core.KeepHosts(`Post "s-://user:pass@evil.example/p?k=v": refused`))
	s.Equal(`Post "s.://evil.example": refused`,
		core.KeepHosts(`Post "s.://user:pass@evil.example/p?k=v": refused`))
	s.Equal(`Post "s+://evil.example": refused`,
		core.KeepHosts(`Post "s+://user:pass@evil.example/p?k=v": refused`))
	s.Equal(`Post "a://evil.example": refused`,
		core.KeepHosts(`Post "a://user:pass@evil.example/p?k=v": refused`))
	s.Equal(`bad(https://evil.example 123https://evil.example 1.https://evil.example 1+https://evil.example`,
		core.KeepHosts(`bad(https://evil.example/p?k=v) 123https://evil.example/p?k=v 1.https://evil.example/p?k=v 1+https://evil.example/p?k=v`))
	s.Equal(`Post "https://a.example": Get "ftp://b.example": refused`,
		core.KeepHosts(`Post "https://a.example/p?x=1": Get "ftp://user:pass@b.example/q?s=2": refused`))
	s.Equal(`the separator is :// and scheme ftp:// or a+b:// has no path`,
		core.KeepHosts(`the separator is :// and scheme ftp:// or a+b:// has no path`))
	s.Equal("see path\\to\\file and ctrl\x01://evil.example/p?k=v",
		core.KeepHosts("see path\\to\\file and ctrl\x01://evil.example/p?k=v"))
	s.Equal("Post \"<url>\": refused",
		core.KeepHosts("Post \"https://evil.example/\x00?s=1\": refused"))
}

func (s *LoggedMessageSuite) TestKeepHostsDecodesJSONEscapedSlashes() {
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https:\/\/evil.example\/cb?secret=1"}`))
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https://evil.example\/cb?secret=1"}`))
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https:\//evil.example\/cb?s=1"}`))
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https:/\/evil.example\/cb?s=1"}`))
	s.Equal(`{"url":"https://evil.example:8443"}`,
		core.KeepHosts(`{"url":"HTTPS:\/\/evil.example:8443\/cb?a=\"b&secret=1"}`))
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https:\/\/evil.example\/"}`))
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https:\/\/evil.example"}`))
	s.Equal(`{"url":"<url>"}`,
		core.KeepHosts(`{"url":"https:\/\/evil.example\cb?secret=1"}`))
	s.Equal(`{"url":"<url>"}`,
		core.KeepHosts(`{"url":"https://evil.example\\/cb?s=1"}`))
	s.Equal(`{"url":"<url>"}`,
		core.KeepHosts(`{"url":"https://evil.example\\\/cb?s=1"}`))
	s.Equal(`{"url":"<url>"}`,
		core.KeepHosts(`{"url":"https:\/\/evil.example\\\/cb?s=1"}`))
	s.Equal(`{"url":"https://evil.example"}`,
		core.KeepHosts(`{"url":"https:\/\/evil.example\/cb?a=1\nb&secret=1"}`))
	s.Equal("see https://evil.example\fnext",
		core.KeepHosts("see https://evil.example/p?s=1\fnext"))
	s.Equal("see https://evil.example\r\nnext",
		core.KeepHosts("see https://evil.example/p?s=1\r\nnext"))
	s.Equal(`<url>`,
		core.KeepHosts(`https:\/\/evil.example%2Fcb?s=1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https:\/\/evil.example\/p?a=%zz`))
}

func (s *LoggedMessageSuite) TestKeepHostsDecodesPercentEncodedURLSeparators() {
	s.Equal(`{"redirect":"https://evil.example"}`,
		core.KeepHosts(`{"redirect":"https%3A%2F%2Fevil.example%2Fcb%3Fsecret%3D1"}`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https%3a%2f%2fevil.example%2fcb%3fsecret%3d1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`HTTPS%3a%2F%2fevil.example%2Fcb%3Fsecret%3D1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https:%2F%2Fevil.example%2Fp%3Fs%3D1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https%3A//evil.example/p?s=1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https:/%2Fevil.example/p?s=1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https:%2F/evil.example/p?s=1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https:\/%2Fevil.example\/p?s=1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https%3A\/\/evil.example\/p?s=1`))
	s.Equal(`custom+scheme://evil.example`,
		core.KeepHosts(`custom+scheme%3A%2F%2Fuser:pass@evil.example%2Fp%3Fk%3Dv`))
	s.Equal(`<url>`,
		core.KeepHosts(`https%3A%2F%2Fevil.example%2Fcb%3Fs%3D1%zz`))
	s.Equal(`<url>`,
		core.KeepHosts(`https%3A%2F%2Fevil.example%252Fcb`))
	s.Equal(`<url>`,
		core.KeepHosts(`https%3A%2F%2Fevil.example%5C%2Fcb`))
	s.Equal(`<url>`,
		core.KeepHosts(`https%3A%2F%2Fevil.example\%2Fcb`))
	s.Equal(`https://[::1]:8080`,
		core.KeepHosts(`https%3A%2F%2F%5B%3A%3A1%5D%3A8080%2Fp%3Fs%3D1`))
	s.Equal(`<url>`,
		core.KeepHosts(`https%3A%2F%2F%5Bfe80%3A%3A1%2525zone%5D%2Fp`))
	s.Equal(`<url>`,
		core.KeepHosts(`https://evil.example%2Fcb?s=1`))
	s.Equal(`https://evil.example`,
		core.KeepHosts(`https://evil.example/p?next=https%3A%2F%2Fother.example%2Fq%3Fs%3D1`))
	s.Equal(`<url>`,
		core.KeepHosts(`https://evil.example%2Fcb?next=https%3A%2F%2Fother.example`))
	s.Equal(`https://evil3a.example`,
		core.KeepHosts(`https%3A%2F%2Fevil3a.example%2Fp`))
}

func (s *LoggedMessageSuite) TestKeepHostsDecodesAllSevenStructuralURLDelimiters() {
	for _, raw := range []string{
		`https%3A%2F%2Fuser%3Apass%40evil.example%3A8443%2Fp%3Fa%3D1%23frag`,
		`https%3a%2f%2fuser%3apass%40evil.example%3a8443%2fp%3fa%3d1%23frag`,
		`https%3A%2f%2Fuser%40evil.example%3a8443%2Fp%3fa%3D1%23frag`,
	} {
		s.Equal(`https://evil.example:8443`, core.KeepHosts(raw), raw)
	}
	for _, raw := range []string{
		`https%3A%2F%2Fevil.example%3Fs%3D1`,
		`https%3a%2f%2fevil.example%3fs%3d1`,
		`https%3A%2F%2Fevil.example%23frag`,
		`https%3A%2F%2Fsecret%40evil.example`,
		`https%3A%2F%2Fevil.example%2F`,
	} {
		s.Equal(`https://evil.example`, core.KeepHosts(raw), raw)
	}
	for _, raw := range []string{
		`https%3a%2f%2f%5b%3a%3a1%5d%3a8080%2fp%3fs%3d1`,
		`https%3A%2f%2f%5B%3a%3A1%5d%3A8080%2Fp`,
	} {
		s.Equal(`https://[::1]:8080`, core.KeepHosts(raw), raw)
	}
	s.Equal(`https://[::1]`, core.KeepHosts(`https%3a%2F%2f%5b%3A%3a1%5D%3F%23`))
}

func (s *LoggedMessageSuite) TestKeepHostsRejectsInvalidQueryEscapeAndNonDelimiterHostEscapes() {
	for _, raw := range []string{
		`https%3A%2F%2Fevil.example%2Fp%3Fa%3D%zz`,
		`https%3A%2F%2Fevil.example%2A8080`,
		`https%3A%2F%2Fevil.example%308080`,
		`https%3A%2F%2Fevil%6F.example`,
		`https%3A%2F%2Fevil%2D1.example`,
		`https%3A%2F%2Fevil%39.example`,
		`https%3A%2F%2Fevil%63.example`,
		`https%3A%2F%2F%70evil.example`,
		`https%3A%2F%2F%41evil.example`,
		`https%3A%2F%2F%6b%3A%3A1%5D%2Fp`,
		`https%3A%2F%2F%5A%3A%3A1%5D%2Fp`,
		`https%3A%2F%2F%5B%3A%3A1%2d%2Fp`,
		`https%3A%2F%2F%5B%3A%3A1%5e%2Fp`,
	} {
		s.Equal(`<url>`, core.KeepHosts(raw), raw)
	}
}

func (s *LoggedMessageSuite) TestKeepHostsRejectsHostDelimitersUnsafeHostsAndEmptyHostname() {
	s.Equal(`<url>`, core.KeepHosts(`https://:8080/p?s=1`))
	s.Equal(`<url>`, core.KeepHosts(`https://:/p?s=1`))
	s.Equal(`<url>`, core.KeepHosts(`https://user:pass@:8080/p?s=1`))
	s.Equal(`<url>`, core.KeepHosts(`https%3A%2F%2F:8080%2Fp%3Fs%3D1`))

	for _, delim := range []string{"!", "$", "&", "'", "(", ")", "*", "+", ",", ";", "=", "<", ">", "]", "_", "~", "»", "’", "：", "／", "é"} {
		s.Equal(`<url>`, core.KeepHosts("https://evil.example"+delim+"SECRET"), "delimiter %q", delim)
	}
	s.Equal(`<url>`, core.KeepHosts(`https://_evil.example/p?s=1`))
	s.Equal(`<url>`, core.KeepHosts(`https://!SECRET`))
	s.Equal(`<url>`, core.KeepHosts(`https%3A%2F%2Fevil.example%27SECRET`))
	s.Equal(`<url>`, core.KeepHosts(`https://[fe80::1%25secret-zone]/p`))
	s.Equal(`(<url>`, core.KeepHosts(`(https://evil.example)`))
	s.Equal(`bad(https://evil.example`, core.KeepHosts(`bad(https://evil.example/p?k=v)`))

	s.Equal(`Get https://evil.example: EOF`, core.KeepHosts(`Get https://evil.example: EOF`))
	s.Equal(`Get <url> EOF`, core.KeepHosts(`Get https://evil.example:8080: EOF`))
	s.Equal(`https://a-z.A-Z.0-9.example.:8443`,
		core.KeepHosts(`https://a-z.A-Z.0-9.example.:8443/p?s=1`))
	s.Equal(`https://127.0.0.1:8080`, core.KeepHosts(`https://127.0.0.1:8080/p?s=1`))
	s.Equal(`https://[::1]`, core.KeepHosts(`https://[::1]/p?s=1`))
	s.Equal(`https://[::1]:8080`, core.KeepHosts(`https://[::1]:8080/p?s=1`))
	s.Equal(`Get https://[::1]: EOF`, core.KeepHosts(`Get https://[::1]: EOF`))
}

func (s *LoggedMessageSuite) TestKeepHostsRedactsDigitLeadingSchemes() {
	s.Equal(`<url>`, core.KeepHosts(`123://evil.example/p?t=SECRET`))
	s.Equal(`<url>`, core.KeepHosts(`123:\/\/evil.example\/p?t=SECRET`))
	s.Equal(`<url>`, core.KeepHosts(`123%3A%2F%2Fevil.example%2Fp%3Ft%3DSECRET`))
	s.Equal(`<url>`, core.KeepHosts(`1.2+3-4://evil.example/p?t=SECRET`))
	for _, raw := range []string{
		`0://evil.example/p?t=SECRET`,
		`9://evil.example/p?t=SECRET`,
		`10://evil.example/p?t=SECRET`,
		`19://evil.example/p?t=SECRET`,
	} {
		s.Equal(`<url>`, core.KeepHosts(raw), raw)
	}
}

func (s *LoggedMessageSuite) TestKeepHostsLeavesOpaqueURIsAndNonURLSlashesUnchanged() {
	for _, unchanged := range []string{
		`data:text/html,<script>alert(1)</script>`,
		`javascript:alert(1)`,
		`mailto:alice@example.com?subject=secret`,
		`http: error secret`,
		`oauth2code: error secret`,
		`{"path":"a\/b"}`,
		`https://`,
		`https:\/\/`,
		`https%3A%2F%2F`,
	} {
		s.Equal(unchanged, core.KeepHosts(unchanged), unchanged)
	}
}

func (s *LoggedMessageSuite) TestLoggedBodyAndLoggedMessageRedactEncodedURLsAndKeepNonURLSlashes() {
	body := `{"error":"redirect","url":"https:\/\/evil.example\/cb?secret=1","next":"https%3A%2F%2Fother.example%2Fp%3Ft%3D2","path":"a\/b"}`
	s.Equal(`{"error":"redirect","url":"https://evil.example","next":"https://other.example","path":"a\/b"}`,
		core.LoggedBody(body))

	err := errors.New(`{"url":"https:\/\/evil.example\/cb?secret=1","next":"https%3A%2F%2Fother.example%2Fp%3Ft%3D2","empty":"https://:8080/p?s=1"}`)
	s.Equal(`{"url":"https://evil.example","next":"https://other.example","empty":"<url>"}`,
		core.LoggedMessage(err, nil))

	s.Equal(seeRedactedURL, core.LoggedBody("see https%3A%2F%2F%72%74-1.example%2Fp"))
	s.Equal(seeRedactedURL, core.KeepHosts("see https%3A%2F%2F%65vil.example%2Fp"))
}

// The one KiB is 1024 bytes, not whatever core.MessageBytes holds.
func (s *LoggedMessageSuite) TestAMessageIsCutTo1024Bytes() {
	message := core.LoggedMessage(&core.ToolError{Message: strings.Repeat("a", 5000)}, nil)

	s.Len(message, 1024)
}

// Text that is not UTF-8 (nothing but continuation bytes) is cut at most UTFMax-1 bytes
// before the limit, not back to nothing.
func (s *LoggedMessageSuite) TestTextThatIsNotUTF8IsStillCutNearTheLimit() {
	message := core.LoggedMessage(&core.ToolError{Message: strings.Repeat("\x80", 5000)}, nil)

	s.Len(message, 1024-(utf8.UTFMax-1))
}

func (s *LoggedMessageSuite) TestAMessageOverOneKiBIsCutAtARuneBoundary() {
	// 1023 bytes, then a 3-byte rune across the limit: the cut leaves the rune out whole.
	err := &core.ToolError{Message: strings.Repeat("a", core.MessageBytes-1) + "€ and more"}

	message := core.LoggedMessage(err, nil)

	s.Equal(strings.Repeat("a", core.MessageBytes-1), message)
	s.True(utf8.ValidString(message))
}

func (s *LoggedMessageSuite) TestAMessageOfOneKiBIsKeptWhole() {
	text := strings.Repeat("a", core.MessageBytes-3) + "€"

	s.Equal(text, core.LoggedMessage(&core.ToolError{Message: text}, nil))
}
