package core

import (
	"cmp"
	"encoding/json"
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

// redactionForm is one secret or request form to redact. When hexMask is non-nil,
// hexMask[j] is true iff byte j is a hex digit inside a valid %XX escape of text, and text
// holds that hex digit in lowercase.
type redactionForm struct {
	text    string
	hexMask []bool
}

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

// redactionFrom builds plain, single/double URL-escaped, and JSON-escaped forms of values over
// one byte because providers may echo them. Longest forms sort first so nested values are redacted whole.
func redactionFrom(found []string) redaction {
	return redactionFromMax(found, 0)
}

// redactionFromMax builds the same forms as redactionFrom while skipping inputs and derived
// forms longer than maxLen when maxLen > 0, since whole-match redaction cannot match them.
func redactionFromMax(found []string, maxLen int) redaction {
	var r redaction
	var seenRaw map[string]string
	add := func(raw string) string {
		if maxLen > 0 && len(raw) > maxLen {
			return ""
		}
		if text, ok := seenRaw[raw]; ok {
			return text
		}
		if seenRaw == nil {
			seenRaw = make(map[string]string, 16)
		}
		form := newRedactionForm(raw)
		seenRaw[raw] = form.text
		if !slices.ContainsFunc(r, func(existing redactionForm) bool { return existing.text == form.text }) {
			r = append(r, form)
		}
		return form.text
	}
	addPathJSON := func(x string) string {
		text := add(x)
		if text == "" {
			return ""
		}
		if strings.IndexByte(x, '&') >= 0 {
			add(strings.ReplaceAll(x, "&", `\u0026`))
		}
		return text
	}
	for i, s := range found {
		// Why: a one-byte value, the path "/" of a URL with none, would take every such byte
		// out of the body, and a byte alone names nothing.
		if len(s) <= 1 || (maxLen > 0 && len(s) > maxLen) || slices.Contains(found[:i], s) {
			continue
		}
		add(s)
		for _, j := range jsonEscaped(s) {
			add(j)
		}
		q := url.QueryEscape(s)
		if maxLen <= 0 || len(q) <= maxLen {
			qLow := add(q)
			add(url.QueryEscape(q))
			addPathJSON(url.PathEscape(q))
			if qLow != "" && qLow != q {
				add(url.QueryEscape(qLow))
				addPathJSON(url.PathEscape(qLow))
			}
		}
		if p := url.PathEscape(s); p != q && (maxLen <= 0 || len(p) <= maxLen) {
			pLow := addPathJSON(p)
			add(url.QueryEscape(p))
			addPathJSON(url.PathEscape(p))
			if pLow != "" && pLow != p {
				add(url.QueryEscape(pLow))
				addPathJSON(url.PathEscape(pLow))
			}
		}
	}
	slices.SortStableFunc(r, func(a, b redactionForm) int { return cmp.Compare(len(b.text), len(a.text)) })
	return r
}

// newRedactionForm records s with any valid %XX escapes lowercased and marked in hexMask so
// matching folds hex case only inside those escapes while leaving non-escape letters exact.
func newRedactionForm(s string) redactionForm {
	if strings.IndexByte(s, '%') < 0 {
		return redactionForm{text: s}
	}
	var out []byte
	var mask []bool
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '%' && isHex(s[i+1]) && isHex(s[i+2]) {
			if out == nil {
				out = []byte(s)
				mask = make([]bool, len(s))
			}
			out[i+1], out[i+2] = lowerHex(s[i+1]), lowerHex(s[i+2])
			mask[i+1], mask[i+2] = true, true
		}
	}
	if out == nil {
		return redactionForm{text: s}
	}
	return redactionForm{text: string(out), hexMask: mask}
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
