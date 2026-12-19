package core_test

import (
	"errors"
	"fmt"
	"io"
	"net/url"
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
