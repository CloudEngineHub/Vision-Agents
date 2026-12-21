package core

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// DescriptionBytes bounds a provider's error_description on a log line: 256 B, the owner's
// choice (AI-1245, agreed 2026-10-14), enough for the sentence RFC 6749 section 5.2 means it
// to be while a provider's page of text cannot fill the line.
const DescriptionBytes = 256

// LoggedDescription is a provider's error_description (RFC 6749 sections 4.1.2.1 and 5.2) as a
// log line has it: each secret is replaced by [redacted], every URL KeepHosts matches is reduced
// to its scheme and host, //host, or "<url>", and the text is cut to DescriptionBytes at a UTF-8 boundary. secrets are what
// the request carried that the provider may echo, such as the refresh token and the client
// secret; one of a byte or none is left alone, as redactionOf leaves it.
//
// Example: "refresh token rt-1 revoked, see https://idp.example/e?t=rt-1" with secret rt-1 is
// "refresh token [redacted] revoked, see https://idp.example".
func LoggedDescription(text string, secrets ...string) string {
	if text == "" {
		return ""
	}
	return quote.CutAtRune(KeepHosts(redactionFromMax(secrets, len(text)).apply(text, true)), DescriptionBytes)
}

// MessageBytes bounds provider_message on a log line (LoggedMessage): 1 KiB, the ticket's choice
// (AI-1242), enough for a provider's error sentence while a gateway's HTML page cannot fill the
// log.
const MessageBytes = 1 << 10

// LoggedMessage is what err, the error a failed call returned, says, for its log line: the
// tool's own words for an MCP isError (ToolError, whose Error is its Message), the SDK's
// or the JSON-RPC error's text, or the refusal's reason (session's dispatcher.recheck), and
// for an UnreachedError its Message followed by its Err's text. Empty for nil.
//
// Malformed HTTP/1.x response and MIME header errors are collapsed before URL redaction
// because their quoted suffixes can hold raw headers or response lines. Every URL KeepHosts
// matches reduces to its scheme and host, //host, or "<url>", since its userinfo, path or
// query can carry a token. The text is searched rather than a *url.Error unwrapped: the MCP
// SDK also flattens one into text with %v (go-sdk v1.8.0 mcp/streamable.go:2174 and :2560),
// and a connector's endpoints are all https (internal/connectors/core/AGENTS.md, «Untrusted
// values cannot steer a request»). It is then passed through redact, when it is not nil: the
// call's Exchange.Redact, which takes out the last request's path and query and the strings of
// its credential, since the MCP client puts a JSON-RPC error's message, and a tool its isError
// text, in the error, and a provider may echo either there (AI-1244). It is then cut to
// MessageBytes at a UTF-8 boundary. The session's dispatcher logs it for a session's tool
// call, and a connection's validate for a credential the provider refused (api.checkConnection).
//
// Example: `Post "https://crm.example/mcp?access_token=x": EOF` is logged as
// `Post "https://crm.example": EOF`, and `invalid token <the token> for /primary/mcp` as
// `invalid token [redacted] for [redacted]`.
func LoggedMessage(err error, redact func(string) string) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	// What an UnreachedError hides from the model is what the line is for.
	if unreached, ok := errors.AsType[*UnreachedError](err); ok && unreached.Err != nil {
		text += ": " + unreached.Err.Error()
	}
	if fixed, ok := collapseMalformedHTTPResponse(text); ok {
		text = fixed
	}
	text = KeepHosts(text)
	if redact != nil {
		text = redact(text)
	}
	return quote.CutAtRune(text, MessageBytes)
}

// LoggedBody is the start of a 4xx's or a 5xx's body (Exchange.ErrorBody, already redacted) as
// a log line has it: without the UTF-8 sequence its 1 KiB cut may end inside, with every URL
// KeepHosts matches reduced to its scheme and host, //host, or "<url>", at most maxErrorExcerpt bytes.
func LoggedBody(body string) string {
	return quote.CutAtRune(KeepHosts(wholeRunes(body)), maxErrorExcerpt)
}

const (
	colonSep      = `(?::|%(?:25)*3a|\\+u003a)`
	slashSep      = `(?:\\*/|%(?:25)*2f|\\+u002f)`
	querySep      = `(?:\?|%(?:25)*3f|\\+u003f)`
	hashSep       = `(?:#|%(?:25)*23|\\+u0023)`
	atSep         = `(?:@|%(?:25)*40|\\+u0040)`
	urlTail       = `(?:\\[^\s]|[^\s"\\])+`
	nonSlashTail  = `(?:[^\s"\\/%]|%(?:25)*(?:[^2\s"\\]|2[^5f\s"\\])|(?:\\\\)*\\[^\s/\\u]|(?:\\\\)+[^\s"\\/u]|\\+u(?:[^\s"\\0]|0(?:[^\s"\\0]|0(?:[^\s"\\2]|2[^\s"\\f]))))(?:\\[^\s]|[^\s"\\])*`
	splitTail     = `(?:(?:\s+|")(?:` + slashSep + `+` + nonSlashTail + `|(?:` + querySep + `|` + hashSep + `)` + urlTail + `))+`
	protoRelDelim = `(?:` + slashSep + `|` + querySep + `|` + hashSep + `|` + atSep + `)`
)

// anyURL matches scheme://, //, mailto:, and file:/ URLs in one pass so KeepHosts never re-scans rewritten text.
// Matching crosses spaces or quotes before /, ?, or # because trailing parts can leak.
var anyURL = regexp.MustCompile(`(?i)` +
	`(?P<scheme>(?:[a-z][a-z0-9+.-]*|[0-9][0-9+.-]*)` + colonSep + slashSep + `{2}` + urlTail + `)(?P<stail>` + splitTail + `)?` +
	`|(?P<obound>^|\\[nrt]|[^a-z0-9+.-])(?P<opaque>(?:mailto` + colonSep + `|file` + colonSep + slashSep + `)(?:` + urlTail + `(?:` + splitTail + `)?|` + splitTail + `))` +
	`|(?P<pbound>^|\\[nrt]|[^a-z0-9+.:/\\-])(?P<proto>` + slashSep + `{2}(?:\\[^\s]|[^\s"\\])+?` + protoRelDelim + `(?:\\[^\s]|[^\s"\\])*)(?P<ptail>` + splitTail + `)?`,
)

var (
	idxScheme = anyURL.SubexpIndex("scheme")
	idxSTail  = anyURL.SubexpIndex("stail")
	idxOBound = anyURL.SubexpIndex("obound")
	idxOpaque = anyURL.SubexpIndex("opaque")
	idxPBound = anyURL.SubexpIndex("pbound")
	idxProto  = anyURL.SubexpIndex("proto")
	idxPTail  = anyURL.SubexpIndex("ptail")
)

// onlySlashes skips comment dividers such as //// that contain no host or target text.
var onlySlashes = regexp.MustCompile(`(?i)^` + slashSep + `+$`)

// redactedURL replaces any URL that fails decoding, parsing, or host checks because keeping
// unparsed URLs can leak secrets.
const redactedURL = "<url>"

// KeepHosts keeps only scheme://host or //host on URLs in free-form text because userinfo,
// paths, queries, and fragments can carry tokens. KeepHosts writes "<url>" for invalid URLs,
// URLs split across spaces or quotes, and mailto: and single-slash file:/ URIs with a target.
// Use HostOnlyURLOr for a single structured URL because KeepHosts leaves unmatched text and
// other opaque URIs intact.
//
// Example: `Post "https://crm.example/mcp?access_token=x": EOF` is
// `Post "https://crm.example": EOF`.
func KeepHosts(text string) string {
	if !strings.ContainsAny(text, ":/%\\") {
		return text
	}
	matches := anyURL.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, m := range matches {
		b.WriteString(text[last:m[0]])
		switch {
		case m[2*idxScheme] != -1:
			if m[2*idxSTail] != -1 {
				b.WriteString(redactedURL)
			} else {
				b.WriteString(origin(text[m[2*idxScheme]:m[2*idxScheme+1]]))
			}
		case m[2*idxOpaque] != -1:
			b.WriteString(text[m[2*idxOBound]:m[2*idxOBound+1]])
			b.WriteString(redactedURL)
		default:
			raw := text[m[2*idxProto]:m[2*idxProto+1]]
			b.WriteString(text[m[2*idxPBound]:m[2*idxPBound+1]])
			switch {
			case onlySlashes.MatchString(raw):
				b.WriteString(raw)
				if m[2*idxPTail] != -1 {
					b.WriteString(KeepHosts(text[m[2*idxPTail]:m[2*idxPTail+1]]))
				}
			case m[2*idxPTail] != -1:
				b.WriteString(redactedURL)
			default:
				b.WriteString(origin(raw))
			}
		}
		last = m[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// origin returns raw's normalized scheme://host (or //host for protocol-relative URLs) without
// userinfo, path, query, or fragment. Failed checks return "<url>" because raw URLs leak secrets.
func origin(raw string) string {
	normalized := unescapeSlashes(raw)
	if hasPercentEncodedSeparator(normalized) {
		// Validate every percent escape before decoding only structural delimiters.
		if _, err := url.PathUnescape(normalized); err != nil {
			return redactedURL
		}
		normalized = unescapeURLDelimiters(normalized)
	}
	parsed, err := url.Parse(normalized)
	if err != nil || strings.EqualFold(parsed.Scheme, "mailto") || hasUnsafeHost(parsed.Host) || hasInvalidHostname(parsed.Host, parsed.Hostname()) {
		return redactedURL
	}
	if parsed.Scheme == "" {
		return "//" + parsed.Host
	}
	return parsed.Scheme + "://" + parsed.Host
}

// unescapeURLDelimiters decodes only the seven RFC 3986 section 2.2 general delimiters so url.Parse
// can split the URL while non-delimiter percent escapes in the host still fail validation.
func unescapeURLDelimiters(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '%' && i+2 < len(raw) {
			if delim, ok := unescapeURLDelimiter(raw[i+1], raw[i+2]); ok {
				b.WriteByte(delim)
				i += 2
				continue
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func unescapeURLDelimiter(hi, lo byte) (byte, bool) {
	if lo >= 'A' && lo <= 'F' {
		lo += 'a' - 'A'
	}
	switch {
	case hi == '3' && lo == 'a':
		return ':', true
	case hi == '2' && lo == 'f':
		return '/', true
	case hi == '3' && lo == 'f':
		return '?', true
	case hi == '2' && lo == '3':
		return '#', true
	case hi == '4' && lo == '0':
		return '@', true
	case hi == '5' && lo == 'b':
		return '[', true
	case hi == '5' && lo == 'd':
		return ']', true
	default:
		return 0, false
	}
}

// unescapeSlashes turns \/ into / while keeping \\/ intact because stripping the backslash
// from \\/ turns a malformed host into a valid one.
func unescapeSlashes(raw string) string {
	if !strings.Contains(raw, `\/`) {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			if raw[i+1] == '/' {
				b.WriteByte('/')
			} else {
				b.WriteByte('\\')
				b.WriteByte(raw[i+1])
			}
			i++
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

// hasPercentEncodedSeparator returns false for literal :// and // URLs because decoding
// percent escapes in their hosts hides unsafe bytes from url.Parse.
func hasPercentEncodedSeparator(raw string) bool {
	if strings.HasPrefix(raw, "//") {
		return false
	}
	i := strings.IndexAny(raw, ":%")
	return i >= 0 && !strings.HasPrefix(raw[i+1:], "//")
}

// hasInvalidHostname rejects empty hostnames and, except in IPv6 literals, bytes outside
// [A-Za-z0-9.-] because net/url.Parse accepts delimiters and non-ASCII bytes that leak text.
func hasInvalidHostname(host, hostname string) bool {
	if hostname == "" {
		return true
	}
	if strings.HasPrefix(host, "[") {
		return false
	}
	for i := 0; i < len(hostname); i++ {
		c := hostname[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.') {
			return true
		}
	}
	return false
}

// wholeRunes is text without the UTF-8 sequence its last bytes start and do not finish; text
// that ends on a whole rune, or is not UTF-8, is unchanged.
func wholeRunes(text string) string {
	for back := 1; back < utf8.UTFMax && back <= len(text); back++ {
		if start := len(text) - back; utf8.RuneStart(text[start]) {
			if !utf8.FullRuneInString(text[start:]) {
				return text[:start]
			}
			return text
		}
	}
	return text
}
