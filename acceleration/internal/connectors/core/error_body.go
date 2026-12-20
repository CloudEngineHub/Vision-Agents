package core

import (
	"cmp"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// recordedBody is the body of a 4xx or a 5xx answer to a request whose context carries an
// Exchange. It reads nothing on its own: each read its reader makes is passed through as it
// came, and the first maxErrorExcerpt bytes of it are recorded on the Exchange
// (Exchange.ErrorBody), redacted. So the caller gets the answer when its headers come, as it
// would without an Exchange, and whatever reads the body (Scheme.Classify's read of a 401, a
// 403 or a 429, the MCP client's of a 400, the connection proxy's copy) records it as it goes.
//
// A reader that closes it before maxErrorExcerpt bytes or the end (the MCP client closes a
// 500's, 502's, 503's or 504's body unread, go-sdk v1.8.0 mcp/streamable.go checkResponse)
// has Close wait for the rest of that KiB, at most closeReadWait (Close).
type recordedBody struct {
	body     io.ReadCloser
	exchange *Exchange
	redact   redaction
	// deadline is the request's, zero when it has none.
	deadline time.Time
	// read is the start of the body read so far, at most maxErrorExcerpt bytes.
	read []byte
	// ended says the body returned an error, io.EOF included: nothing more comes. whole says
	// that error was io.EOF and read holds every byte before it; past says a byte came that
	// read has no room for.
	ended, whole, past bool
	closed             bool
}

// recordBody is body, of the answer to request, recording on exchange what is read of it.
func recordBody(request *http.Request, body io.ReadCloser, exchange *Exchange, redact redaction) io.ReadCloser {
	deadline, _ := request.Context().Deadline()
	return &recordedBody{body: body, exchange: exchange, redact: redact, deadline: deadline}
}

func (b *recordedBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	b.keep(p[:n], err)
	return n, err
}

// keep records read, which the body returned with err, as far as maxErrorExcerpt.
func (b *recordedBody) keep(read []byte, err error) {
	took := min(maxErrorExcerpt-len(b.read), len(read))
	b.read = append(b.read, read[:took]...)
	b.past = b.past || took < len(read)
	if err != nil {
		b.ended, b.whole = true, err == io.EOF && !b.past
	}
	if took > 0 || err != nil {
		b.exchange.bodyRead(b.redact.apply(string(b.read), b.whole))
	}
}

// Close closes the body. One read short of maxErrorExcerpt bytes and of its end is first read
// on for at most closeReadWait, and never closer to the request's deadline than twice that.
//
// Why: the MCP client closes a 5xx's body unread, so without this read the log line of a 502
// whose page came at once would have no body; and a provider whose 5xx body stalls must not
// hold the call (a 500 that stalls was back at once, external_server, on 11102295). The margin
// before the deadline is net/http's own wait on a Close of a body read short
// (maxPostCloseReadTime, net/http/transport.go:2425 in go1.27.0) and as much again, so the call
// still ends before its deadline, which the session's dispatcher would read as outcome_unknown.
func (b *recordedBody) Close() error {
	if !b.closed && !b.ended && len(b.read) < maxErrorExcerpt {
		b.closed = true
		if closed, err := b.readRest(); closed {
			return err
		}
	}
	b.closed = true
	return b.body.Close()
}

// readRest reads on to maxErrorExcerpt bytes or the end of the body, for the wait Close allows.
// When that wait ends first it closes the body, which ends the read, and reports that it did,
// with Close's error.
//
// Why the read runs on a goroutine: a Read of a body that stalls returns only once the body is
// closed; it returns then, so the goroutine never outlives Close. net/http's HTTP/1 body gives
// up its connection on a Close before the end, which fails the Read in progress
// (bodyEOFSignal.Close's earlyCloseFn, persistConn.readLoop, net/http/transport.go:2565-2627 in
// go1.27.0); its HTTP/2 body breaks the pipe the Read waits on.
func (b *recordedBody) readRest() (bool, error) {
	wait := closeReadWait
	if !b.deadline.IsZero() {
		wait = min(wait, time.Until(b.deadline)-2*closeReadWait)
	}
	if wait <= 0 {
		return false, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := make([]byte, maxErrorExcerpt-len(b.read))
		for !b.ended && len(b.read) < maxErrorExcerpt {
			n, err := b.body.Read(buffer[:maxErrorExcerpt-len(b.read)])
			b.keep(buffer[:n], err)
		}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
		return false, nil
	case <-timer.C:
	}
	err := b.body.Close()
	<-done
	return true, err
}

// redacted is what a redaction puts in place of what it takes out.
const redacted = "[redacted]"

// redactionForm is one form of a secret or request value to strip from error bodies.
// hexMask marks lowercase hex digits in %XX, %25XX, or \uXXXX escapes to match them in any case.
type redactionForm struct {
	text    string
	hexMask []bool
}

type foldFlags uint8

const (
	foldDoublePercent foldFlags = 1 << iota
	foldJSON
)

type formKey struct {
	raw   string
	flags foldFlags
}

const (
	// pathEscapedExtras lists the bytes beyond RFC 3986 unreserved that url.PathEscape leaves
	// unescaped, because length checks and RFC 3986 guards depend on them.
	pathEscapedExtras = "$&+:=@"
	// ecUnreservedExtras lists the bytes beyond RFC 3986 unreserved that JavaScript
	// encodeURIComponent (ECMA-262) leaves unescaped, because its forms and length checks need them.
	ecUnreservedExtras = "!*'()"
	htmlAmp            = "&amp;"
)

// html4Replacer writes &quot; and leaves single quotes literal because Go's html.EscapeString writes &#34; and &#39; instead.
var html4Replacer = strings.NewReplacer("&", htmlAmp, "<", "&lt;", ">", "&gt;", "\"", "&quot;")

// redaction is what a provider's error body may echo of the request that must not be kept,
// in the order it is taken out: the path and query together before the path apart.
type redaction []redactionForm

// redactionOf is what of request and credential an error body must not keep: the request's
// path and query, together and apart, as sent and decoded, and each string in the
// credential's secret (AccessCredential.Secret). Example: Express's default 404 is
// "Cannot POST /primary/mcp", and a provider may answer "invalid token <the token>".
func redactionOf(request *http.Request, credential AccessCredential) redaction {
	found := []string{request.URL.RequestURI(), request.URL.EscapedPath(), request.URL.Path, request.URL.RawQuery}
	return redactionFrom(append(found, secretStrings(credential)...))
}

// secretStrings is each string in the credential's secret (AccessCredential.Secret): bearer's
// token, api_key's header and key.
func secretStrings(credential AccessCredential) []string {
	var secret any
	if json.Unmarshal(credential.Secret(), &secret) != nil {
		return nil
	}
	return appendStrings(nil, secret)
}

// secretValues is each secret value of the credential scheme issued: its SecretValues when it
// is a SecretValuer, else every string of the secret (secretStrings).
func secretValues(scheme Scheme, credential AccessCredential) []string {
	if valuer, ok := scheme.(SecretValuer); ok {
		return valuer.SecretValues(credential)
	}
	return secretStrings(credential)
}

// redactionFrom builds plain, URL-escaped, HTML-escaped, and JSON-escaped forms of values over one byte and sorts
// them longest first so nested values are redacted whole. It omits triple URL-escaping, JSON-then-URL,
// URL-after-HTML, HTML-after-JSON, HTML-after-URL (except & on PathEscape), &apos;, extra numeric HTML entities,
// and mixed-quote or &<>-only HTML variants because emitting every combination would amplify allocations.
func redactionFrom(found []string) redaction {
	return redactionFromMax(found, 0)
}

// redactionFromMax builds the same forms as redactionFrom while skipping inputs and derived
// forms longer than maxLen when maxLen > 0, since whole-match redaction cannot match them.
func redactionFromMax(found []string, maxLen int) redaction {
	var r redaction
	var seenRaw map[formKey]string
	add := func(raw string, flags foldFlags) string {
		if maxLen > 0 && len(raw) > maxLen {
			return ""
		}
		key := formKey{raw: raw, flags: flags}
		if text, ok := seenRaw[key]; ok {
			return text
		}
		if seenRaw == nil {
			seenRaw = make(map[formKey]string, 16)
		}
		form := newRedactionForm(raw, flags)
		seenRaw[key] = form.text
		if idx := slices.IndexFunc(r, func(existing redactionForm) bool { return existing.text == form.text }); idx >= 0 {
			r[idx].hexMask = mergeHexMask(r[idx].hexMask, form.hexMask)
		} else {
			r = append(r, form)
		}
		return form.text
	}
	addQuery := func(x string, flags foldFlags) {
		if maxLen > 0 && queryEscapeLen(x) > maxLen {
			return
		}
		add(url.QueryEscape(x), flags)
	}
	addPathEscaped := func(x string, flags foldFlags) {
		if add(x, flags) == "" {
			return
		}
		if count := strings.Count(x, "&"); count > 0 {
			if maxLen <= 0 || len(x)+5*count <= maxLen {
				add(strings.ReplaceAll(x, "&", `\u0026`), flags)
			}
			if maxLen <= 0 || len(x)+4*count <= maxLen {
				add(strings.ReplaceAll(x, "&", htmlAmp), flags)
			}
		}
	}
	for i, s := range found {
		// Why: a one-byte value, the path "/" of a URL with none, would take every such byte
		// out of the body, and a byte alone names nothing.
		if len(s) <= 1 || (maxLen > 0 && len(s) > maxLen) || slices.Contains(found[:i], s) {
			continue
		}
		add(s, 0)
		for _, j := range jsonEscaped(s) {
			add(j, foldJSON)
		}
		if strings.ContainsAny(s, "&<>\"") && (maxLen <= 0 || htmlEscapedLen(s, false) <= maxLen) {
			add(html4Replacer.Replace(s), 0)
		}
		if strings.ContainsAny(s, "\"'") && (maxLen <= 0 || htmlEscapedLen(s, true) <= maxLen) {
			add(html.EscapeString(s), 0)
		}
		var q string
		if maxLen <= 0 || queryEscapeLen(s) <= maxLen {
			q = url.QueryEscape(s)
			add(q, 0)
			addQuery(q, foldDoublePercent)
			if maxLen <= 0 || pathEscapeLen(q) <= maxLen {
				addPathEscaped(url.PathEscape(q), foldDoublePercent)
			}
		}
		if maxLen <= 0 || pathEscapeLen(s) <= maxLen {
			if p := url.PathEscape(s); p != q {
				addPathEscaped(p, 0)
				addQuery(p, foldDoublePercent)
				if maxLen <= 0 || pathEscapeLen(p) <= maxLen {
					addPathEscaped(url.PathEscape(p), foldDoublePercent)
				}
			}
		}
		// Any '+' in q came from a space because QueryEscape encodes literal '+' as '%2B'.
		// We skip building RFC 3986 form u unless q has '+' and s has pathEscapedExtras, because otherwise u equals q or p.
		if q != "" && strings.IndexByte(q, '+') >= 0 && strings.ContainsAny(s, pathEscapedExtras) {
			if maxLen <= 0 || len(q)+2*strings.Count(q, "+") <= maxLen {
				u := strings.ReplaceAll(q, "+", "%20")
				add(u, 0)
				addQuery(u, foldDoublePercent)
			}
		}
		if strings.ContainsAny(s, ecUnreservedExtras) {
			if ecLen := escapedLen(s, isECUnreserved); ecLen > len(s) && (maxLen <= 0 || ecLen <= maxLen) {
				ec := encodeURIComponent(s, ecLen)
				add(ec, 0)
				if maxLen <= 0 || len(ec)+2*strings.Count(ec, "%") <= maxLen {
					add(strings.ReplaceAll(ec, "%", "%25"), foldDoublePercent)
				}
				addQuery(ec, foldDoublePercent)
			}
		}
	}
	slices.SortStableFunc(r, func(a, b redactionForm) int { return cmp.Compare(len(b.text), len(a.text)) })
	return r
}

func mergeHexMask(dst, src []bool) []bool {
	if src == nil {
		return dst
	}
	if dst == nil {
		return src
	}
	for j := range dst {
		dst[j] = dst[j] || src[j]
	}
	return dst
}

// newRedactionForm lowercases and marks %XX, flagged %25XX, and flagged \uXXXX hex digits in hexMask to fold only escape case.
// newRedactionForm skips \\ pairs on JSON forms because \\uXXXX is a literal backslash, not a Unicode escape.
func newRedactionForm(s string, flags foldFlags) redactionForm {
	foldJSON := flags&foldJSON != 0
	if strings.IndexByte(s, '%') < 0 && (!foldJSON || strings.IndexByte(s, '\\') < 0) {
		return redactionForm{text: s}
	}
	foldDouble := flags&foldDoublePercent != 0
	var out []byte
	var mask []bool
	mark := func(start, end int) {
		if out == nil {
			out = []byte(s)
			mask = make([]bool, len(s))
		}
		for j := start; j < end; j++ {
			out[j] = lowerHex(out[j])
			mask[j] = true
		}
	}
	for i := 0; i < len(s); i++ {
		if foldJSON && s[i] == '\\' {
			if i+1 < len(s) && s[i+1] == '\\' {
				i++
				continue
			}
			if i+5 < len(s) && s[i+1] == 'u' && isHex(s[i+2]) && isHex(s[i+3]) && isHex(s[i+4]) && isHex(s[i+5]) {
				mark(i+2, i+6)
				i += 5
				continue
			}
			continue
		}
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			mark(i+1, i+3)
			if foldDouble && s[i+1] == '2' && s[i+2] == '5' && i+4 < len(s) && isHex(s[i+3]) && isHex(s[i+4]) {
				mark(i+3, i+5)
			}
		}
	}
	if out == nil {
		return redactionForm{text: s}
	}
	return redactionForm{text: string(out), hexMask: mask}
}

func isUnreserved(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '-' || b == '_' || b == '.' || b == '~'
}

func isECUnreserved(b byte) bool {
	return isUnreserved(b) || strings.IndexByte(ecUnreservedExtras, b) >= 0
}

func escapedLen(s string, keep func(byte) bool) int {
	n := len(s)
	for i := 0; i < len(s); i++ {
		if !keep(s[i]) {
			n += 2
		}
	}
	return n
}

func queryEscapeLen(s string) int {
	return escapedLen(s, func(b byte) bool { return isUnreserved(b) || b == ' ' })
}

func pathEscapeLen(s string) int {
	return escapedLen(s, func(b byte) bool { return isUnreserved(b) || strings.IndexByte(pathEscapedExtras, b) >= 0 })
}

func encodeURIComponent(s string, size int) string {
	const hexDigits = "0123456789ABCDEF"
	var out strings.Builder
	out.Grow(size)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isECUnreserved(c) {
			out.WriteByte(c)
		} else {
			out.WriteByte('%')
			out.WriteByte(hexDigits[c>>4])
			out.WriteByte(hexDigits[c&0x0f])
		}
	}
	return out.String()
}

func htmlEscapedLen(s string, goEscape bool) int {
	n := len(s)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			n += 4
		case '<', '>':
			n += 3
		case '"':
			if goEscape {
				n += 4
			} else {
				n += 5
			}
		case '\'':
			if goEscape {
				n += 4
			}
		}
	}
	return n
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'F' || b >= 'a' && b <= 'f'
}

func lowerHex(b byte) byte {
	if b >= 'A' && b <= 'F' {
		return b + ('a' - 'A')
	}
	return b
}

// jsonEscaped is s as a JSON string's content may hold it: as Go's encoding/json writes it,
// with <, > and & as \u003c, \u003e and \u0026, and as an encoder without that HTML escape
// writes it, each also with every / as \/, as PHP's json_encode writes it by default.
//
// Example: "tok/a&b" is "tok/a\u0026b", "tok\/a\u0026b", "tok/a&b" and "tok\/a&b".
func jsonEscaped(s string) []string {
	var plain strings.Builder
	encoder := json.NewEncoder(&plain)
	encoder.SetEscapeHTML(false)
	// Why the errors are dropped: a string always encodes, its invalid UTF-8 as \ufffd.
	_ = encoder.Encode(s)
	html, _ := json.Marshal(s)
	var forms []string
	for _, quoted := range []string{string(html), strings.TrimSuffix(plain.String(), "\n")} {
		unquoted := quoted[1 : len(quoted)-1]
		forms = append(forms, unquoted, strings.ReplaceAll(unquoted, "/", `\/`))
	}
	return forms
}

// appendStrings appends every string in value, a decoded JSON value, to found: a string, or
// the strings of an object, which is what every scheme's secret is (bearer's {"token"},
// oauth2cc's {"client_secret", "access_token", ...}).
func appendStrings(found []string, value any) []string {
	switch value := value.(type) {
	case string:
		return append(found, value)
	case map[string]any:
		for _, item := range value {
			found = appendStrings(found, item)
		}
	}
	return found
}

// apply is text with each of r replaced by redacted. Text that is not the whole body may end
// inside one of r, which is cut off: of a body cut at 1 KiB, the start of the token it echoes.
func (r redaction) apply(text string, whole bool) string {
	if len(r) == 0 || text == "" {
		return text
	}
	for _, f := range r {
		if f.hexMask == nil {
			text = strings.ReplaceAll(text, f.text, redacted)
		} else {
			text = replacePercentFold(text, f)
		}
	}
	if whole {
		return text
	}
	cut := 0
	for _, f := range r {
		for k := min(len(f.text)-1, len(text)); k > cut; k-- {
			var matched bool
			if f.hexMask == nil {
				matched = strings.HasSuffix(text, f.text[:k])
			} else {
				matched = matchPercentFold(text[len(text)-k:], f)
			}
			if matched {
				cut = k
				break
			}
		}
	}
	return text[:len(text)-cut]
}

// replacePercentFold replaces every occurrence of f in text, folding ASCII hex case only at
// positions marked in f.hexMask, without allocating when text contains no match.
func replacePercentFold(text string, f redactionForm) string {
	idx := indexPercentFold(text, f)
	if idx < 0 {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	pos := 0
	for {
		out.WriteString(text[pos : pos+idx])
		out.WriteString(redacted)
		pos += idx + len(f.text)
		next := indexPercentFold(text[pos:], f)
		if next < 0 {
			out.WriteString(text[pos:])
			return out.String()
		}
		idx = next
	}
}

func indexPercentFold(text string, f redactionForm) int {
	n := len(f.text)
	if len(text) < n {
		return -1
	}
	first := f.text[0]
	for pos := 0; pos <= len(text)-n; {
		off := strings.IndexByte(text[pos:len(text)-n+1], first)
		if off < 0 {
			return -1
		}
		pos += off
		if matchPercentFold(text[pos:pos+n], f) {
			return pos
		}
		pos++
	}
	return -1
}

func matchPercentFold(candidate string, f redactionForm) bool {
	for j := 0; j < len(candidate); j++ {
		if f.hexMask[j] {
			if lowerHex(candidate[j]) != f.text[j] {
				return false
			}
		} else if candidate[j] != f.text[j] {
			return false
		}
	}
	return true
}
