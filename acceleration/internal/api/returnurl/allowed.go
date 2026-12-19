package returnurl

import (
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"
)

// prefixSuffix ends an entry that matches every path under its own.
const prefixSuffix = "/*"

// CheckEntry returns the reason an entry cannot be an allowed return URL of an app, or nil if it
// can. An entry follows the rules of Check and may end in /* to match each path under it.
func CheckEntry(entry string) error {
	base, _ := splitEntry(entry)
	if strings.Contains(base, "*") {
		return errors.New("must not have * except in a final /*")
	}
	if len(entry) > MaxBytes {
		return errTooLong()
	}
	if err := Check(base); err != nil {
		return err
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return err
	}
	// The query of a sent return_url is not compared, so a query in an entry would only mislead.
	if parsed.RawQuery != "" || parsed.ForceQuery {
		return errors.New("must not have a query")
	}
	if unsafePath(base, parsed) {
		return errors.New(`must not have a . or .. segment, %2e, %2f, %5c or \ in the path`)
	}
	// A scheme alone would let every page of the app take the consent.
	if NativeAppScheme(parsed.Scheme) && parsed.Host == "" && strings.Trim(pathOf(parsed), "/") == "" {
		return errors.New("must have a host or a path after the scheme, such as com.example.app:/connected")
	}
	return nil
}

// Allowed reports whether raw, a URL that passed Check, matches one of entries. Each entry
// passed CheckEntry.
func Allowed(entries []string, raw string) bool {
	sent, err := url.Parse(raw)
	if err != nil || unsafePath(raw, sent) {
		return false
	}
	for _, entry := range entries {
		if matches(entry, sent) {
			return true
		}
	}
	return false
}

// matches reports whether sent is the URL entry names: the same scheme, host and port, and the
// same path, or a path under it for an entry that ends in /*.
func matches(entry string, sent *url.URL) bool {
	base, prefix := splitEntry(entry)
	listed, err := url.Parse(base)
	if err != nil || listed.Scheme != sent.Scheme || asciiLower(listed.Hostname()) != asciiLower(sent.Hostname()) ||
		!samePort(listed, sent) {
		return false
	}
	if prefix {
		rest, under := strings.CutPrefix(escapedPathOf(sent), escapedPathOf(listed))
		return under && !hasAmbiguousSegment(rest)
	}
	return escapedPathOf(sent) == escapedPathOf(listed)
}

// asciiLower lowers only A to Z: a host name is the same whatever its ASCII case, and a letter
// outside ASCII is never the same as an ASCII one.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// samePort reports whether two URLs of one scheme name the same port.
func samePort(listed, sent *url.URL) bool {
	switch listed.Scheme {
	case "https":
		return httpsPort(listed) == httpsPort(sent)
	case "http":
		// RFC 8252 section 7.3: a native app listens on a loopback port it picks at run time,
		// so an entry with no port matches every port.
		return listed.Port() == "" || listed.Port() == sent.Port()
	}
	return listed.Port() == sent.Port()
}

// httpsPort is the port of an https URL, 443 when it names none.
func httpsPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	return "443"
}

// splitEntry is entry without the * of a final /*, and whether it had one.
func splitEntry(entry string) (string, bool) {
	if strings.HasSuffix(entry, prefixSuffix) {
		return strings.TrimSuffix(entry, "*"), true
	}
	return entry, false
}

// unsafePath reports whether raw, up to its query, has %2e, %2f, %5c or a backslash, or its path
// has a dot segment. A browser or a server can read each of them as another path.
func unsafePath(raw string, parsed *url.URL) bool {
	beforeQuery, _, _ := strings.Cut(strings.ToLower(raw), "?")
	for _, encoded := range []string{"%2e", "%2f", "%5c", `\`} {
		if strings.Contains(beforeQuery, encoded) {
			return true
		}
	}
	for segment := range strings.SplitSeq(pathOf(parsed), "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

// maxDecodeRounds is how many times hasAmbiguousSegment decodes a path before it gives up.
const maxDecodeRounds = 5

// hasAmbiguousSegment reports whether rest, the part of a sent path under a /* entry, can be read
// as another path. It decodes rest until it stops changing; a ; or \, or bytes that are not UTF-8,
// at any stage, or a . or / that decoding produced, makes it ambiguous, and so does a path that
// still changes after maxDecodeRounds. A server that decodes more often than a browser can read
// each of them as another path, so the entry does not cover it.
func hasAmbiguousSegment(rest string) bool {
	current := rest
	for round := 0; ; round++ {
		if strings.ContainsAny(current, `;\`) || !utf8.ValidString(current) {
			return true
		}
		if round == maxDecodeRounds {
			return decodeEscapes(current) != current
		}
		next := decodeEscapes(current)
		if strings.Count(next, "/") > strings.Count(current, "/") || strings.Count(next, ".") > strings.Count(current, ".") {
			return true
		}
		current = next
	}
}

// decodeEscapes replaces each %XX (either case) in s by its byte and leaves a % that is not
// followed by two hex digits as it is.
func decodeEscapes(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				out.WriteByte(b[0])
				i += 2
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

// pathOf is the decoded path of u, or what follows the scheme of an app URL with no slash
// after it (com.example.app:connected).
func pathOf(u *url.URL) string {
	if u.Opaque != "" {
		return u.Opaque
	}
	return u.Path
}

// escapedPathOf is the path of u as it was written, which is what an entry is compared on.
func escapedPathOf(u *url.URL) string {
	if u.Opaque != "" {
		return u.Opaque
	}
	return u.EscapedPath()
}
