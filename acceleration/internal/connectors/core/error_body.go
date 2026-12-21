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

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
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
// hexMask marks lowercase hex letters in %XX, %25XX, or \uXXXX escapes to match them in any case.
type redactionForm struct {
	text        string
	hexMask     []bool
	lps         []int32
	unmaskedHex int
	prefix      bool
}

const (
	// minTruncatedPrefixBytes is the shortest prefix redacted for oversized values, so short texts like "denied" skip large secrets without allocating.
	minTruncatedPrefixBytes = 16
	// maxDerivedSecretBytes caps the input prefix used for derived forms because real tokens fit under 8 KiB while bad inputs can be huge.
	maxDerivedSecretBytes = 8 << 10
	// maxTotalDerivedBytes caps derived-form bytes across one redactionFromMax call so many
	// large secrets do not allocate tens of megabytes of heap.
	maxTotalDerivedBytes = 4 << 20
)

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
	found := secretStrings(credential)
	found = append(found, request.URL.RequestURI(), request.URL.EscapedPath(), request.URL.Path, request.URL.RawQuery)
	return redactionFrom(found)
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

// redactionFromMax builds redaction forms within memory and length caps.
// Oversized inputs become bounded prefix forms when maxLen allows prefix matching, so truncated echoes redact without large allocations.
func redactionFromMax(found []string, maxLen int) redaction {
	allowPrefix := maxLen <= 0 || maxLen >= minTruncatedPrefixBytes
	var entries []string
	if len(found) == 1 {
		s := found[0]
		if len(s) > 1 && (maxLen <= 0 || len(s) <= maxLen || allowPrefix) {
			entries = found
		}
	} else if len(found) > 1 {
		seenInput := make(map[string]struct{}, len(found))
		for _, s := range found {
			// Why: a one-byte value, the path "/" of a URL with none, would take every such byte
			// out of the body, and a byte alone names nothing.
			if len(s) <= 1 || (maxLen > 0 && len(s) > maxLen && !allowPrefix) {
				continue
			}
			if _, ok := seenInput[s]; ok {
				continue
			}
			seenInput[s] = struct{}{}
			entries = append(entries, s)
		}
	}
	if len(entries) == 0 {
		return nil
	}

	var r redaction
	var formIdx map[string]int
	var seenRaw map[formKey]string
	derivedBytes := 0
	budgetExhausted := false
	inputLimit := maxDerivedSecretBytes
	if maxLen > 0 && maxLen < inputLimit {
		inputLimit = maxLen
	}
	appendForm := func(form redactionForm, charge bool) string {
		if idx, ok := formIdx[form.text]; ok {
			oldCost := formCost(r[idx])
			r[idx].hexMask = mergeHexMask(r[idx].hexMask, form.hexMask)
			r[idx].prefix = r[idx].prefix || form.prefix
			if charge {
				derivedBytes += formCost(r[idx]) - oldCost
			}
			return r[idx].text
		}
		if formIdx == nil {
			formIdx = make(map[string]int, 24)
		}
		if charge {
			derivedBytes += formCost(form)
		}
		formIdx[form.text] = len(r)
		r = append(r, form)
		return form.text
	}
	add := func(raw string, flags foldFlags, isPrefix bool) string {
		if maxLen > 0 && len(raw) > maxLen {
			if !allowPrefix {
				return ""
			}
			raw, isPrefix = raw[:maxLen], true
		}
		if isPrefix && len(raw) < minTruncatedPrefixBytes {
			return ""
		}
		key := formKey{raw: raw, flags: flags}
		if text, ok := seenRaw[key]; ok {
			if isPrefix {
				if idx, ok := formIdx[text]; ok {
					r[idx].prefix = true
				}
			}
			return text
		}
		if derivedBytes+estimatedFormCost(raw, flags, isPrefix) > maxTotalDerivedBytes {
			budgetExhausted = true
			return ""
		}
		if seenRaw == nil {
			seenRaw = make(map[formKey]string, 16)
		}
		form := newRedactionForm(raw, flags)
		form.prefix = isPrefix
		seenRaw[key] = form.text
		return appendForm(form, true)
	}
	capSrc := func(src string, truncated bool, outLen int, cut func() string) (string, bool, bool) {
		if maxLen <= 0 || outLen <= maxLen {
			return src, truncated, true
		}
		if !allowPrefix {
			return "", false, false
		}
		return cut(), true, true
	}
	addQuery := func(x string, flags foldFlags, isPrefix bool) {
		if src, pfx, ok := capSrc(x, isPrefix, queryEscapeLen(x), func() string { return cutToLen(x, maxLen, queryByteLen) }); ok {
			add(url.QueryEscape(src), flags, pfx)
		}
	}
	addPathEscaped := func(x string, flags foldFlags, isPrefix, addBase bool) {
		if addBase && add(x, flags, isPrefix) == "" {
			return
		}
		if count := strings.Count(x, "&"); count > 0 {
			for _, ex := range []struct {
				add int
				rep string
			}{{5, `\u0026`}, {4, htmlAmp}} {
				if src, pfx, ok := capSrc(x, isPrefix, len(x)+ex.add*count, func() string { return cutToLen(x, maxLen, expandByteLen('&', ex.add)) }); ok {
					add(strings.ReplaceAll(src, "&", ex.rep), flags, pfx)
				}
			}
		}
	}

	type secondaryForms struct {
		q, p, u, ec             string
		qPfx, pPfx, uPfx, ecPfx bool
	}
	var pass2Buf [1]secondaryForms
	pass2 := pass2Buf[:0]

	// Pass 1 keeps zero-copy raw forms and primary single-level escapes across all entries so
	// earlier large URLs or secrets cannot starve primary escaped forms of later credentials.
	for _, s := range entries {
		oversized := len(s) > maxDerivedSecretBytes
		inputTruncated := oversized || (maxLen > 0 && len(s) > maxLen)
		rawText := s
		if maxLen > 0 && len(s) > maxLen {
			rawText = s[:inputLimit]
		}
		rawCoveredPrefix := oversized && (maxLen <= 0 || len(s) <= maxLen)
		deriveInput := s
		if len(deriveInput) > inputLimit {
			deriveInput = deriveInput[:inputLimit]
		}
		keptRaw := false
		if !budgetExhausted && derivedBytes < maxTotalDerivedBytes && !rawCoveredPrefix && hasFoldableHex(deriveInput, 0) {
			keptRaw = add(deriveInput, 0, inputTruncated) != ""
		}
		if !keptRaw {
			appendForm(redactionForm{text: rawText, prefix: inputTruncated}, false)
		}
		if budgetExhausted || derivedBytes >= maxTotalDerivedBytes {
			continue
		}
		if rawCoveredPrefix && hasFoldableHex(deriveInput, 0) {
			add(deriveInput, 0, inputTruncated)
		}
		// We cut jsonInput on a UTF-8 rune boundary from s so jsonEscaped never turns a split rune into \ufffd.
		jsonInput := s
		if inputTruncated {
			jsonInput = quote.CutAtRune(s, inputLimit)
		}
		if len(jsonInput) > 0 && derivedBytes+len(jsonInput) <= maxTotalDerivedBytes {
			for _, j := range jsonEscaped(jsonInput) {
				if rawCoveredPrefix && j == deriveInput && !hasFoldableHex(j, foldJSON) {
					continue
				}
				add(j, foldJSON, inputTruncated)
			}
		}
		for _, goEsc := range []bool{false, true} {
			trig := "&<>\""
			if goEsc {
				trig = "\"'"
			}
			if !strings.ContainsAny(deriveInput, trig) {
				continue
			}
			src, pfx, ok := capSrc(deriveInput, inputTruncated, htmlEscapedLen(deriveInput, goEsc), func() string { return cutToLen(deriveInput, maxLen, htmlByteLen(goEsc)) })
			if !ok {
				continue
			}
			if goEsc {
				add(html.EscapeString(src), 0, pfx)
			} else {
				add(html4Replacer.Replace(src), 0, pfx)
			}
		}

		var item secondaryForms
		var q, qSrc string
		var qPfx bool
		if src, pfx, ok := capSrc(deriveInput, inputTruncated, queryEscapeLen(deriveInput), func() string { return cutToLen(deriveInput, maxLen, queryByteLen) }); ok {
			q = url.QueryEscape(src)
			qSrc, qPfx = src, pfx
			if (q == rawText && pfx == inputTruncated && !hasFoldableHex(q, 0)) || (rawCoveredPrefix && q == deriveInput && !hasFoldableHex(q, 0)) {
				// QueryEscape leaves q identical to deriveInput only when every byte is unreserved, so double-escaping is identical too.
			} else if add(q, 0, pfx) != "" {
				item.q, item.qPfx = q, pfx
			}
		}
		if pSrc, pfx, ok := capSrc(deriveInput, inputTruncated, pathEscapeLen(deriveInput), func() string { return cutToLen(deriveInput, maxLen, pathByteLen) }); ok {
			if p := url.PathEscape(pSrc); p != q || pfx != qPfx {
				if (p == rawText && pfx == inputTruncated && !hasFoldableHex(p, 0)) || (rawCoveredPrefix && p == deriveInput && !hasFoldableHex(p, 0)) {
					item.p, item.pPfx = p, pfx
				} else if add(p, 0, pfx) != "" {
					item.p, item.pPfx = p, pfx
				}
			}
		}
		// Any '+' in q came from a space because QueryEscape encodes literal '+' as '%2B'.
		// We skip building RFC 3986 form u unless q has '+' and qSrc has pathEscapedExtras, because otherwise u equals q or p.
		if item.q != "" && strings.IndexByte(item.q, '+') >= 0 && strings.ContainsAny(qSrc, pathEscapedExtras) {
			if uSrc, upfx, ok := capSrc(item.q, item.qPfx, len(item.q)+2*strings.Count(item.q, "+"), func() string { return cutToLen(item.q, maxLen, expandByteLen('+', 2)) }); ok {
				u := strings.ReplaceAll(uSrc, "+", "%20")
				if add(u, 0, upfx) != "" {
					item.u, item.uPfx = u, upfx
				}
			}
		}
		if strings.ContainsAny(deriveInput, ecUnreservedExtras) {
			if ecLen := escapedLen(deriveInput, isECUnreserved); ecLen > len(deriveInput) {
				if ecSrc, ecpfx, ok := capSrc(deriveInput, inputTruncated, ecLen, func() string { return cutToLen(deriveInput, maxLen, ecByteLen) }); ok {
					ec := encodeURIComponent(ecSrc, escapedLen(ecSrc, isECUnreserved))
					if add(ec, 0, ecpfx) != "" {
						item.ec, item.ecPfx = ec, ecpfx
					}
				}
			}
		}
		if !budgetExhausted && derivedBytes < maxTotalDerivedBytes && (item.q != "" || item.p != "" || item.u != "" || item.ec != "") {
			pass2 = append(pass2, item)
		}
	}

	// Pass 2 adds secondary and double-escaped forms only while budget remains, so secondary forms cannot crowd out primary ones.
	for _, item := range pass2 {
		if budgetExhausted || derivedBytes >= maxTotalDerivedBytes {
			break
		}
		if item.q != "" {
			addQuery(item.q, foldDoublePercent, item.qPfx)
			if qp, qpPfx, ok := capSrc(item.q, item.qPfx, pathEscapeLen(item.q), func() string { return cutToLen(item.q, maxLen, pathByteLen) }); ok {
				addPathEscaped(url.PathEscape(qp), foldDoublePercent, qpPfx, true)
			}
		}
		if item.p != "" {
			addPathEscaped(item.p, 0, item.pPfx, false)
			addQuery(item.p, foldDoublePercent, item.pPfx)
			if pp, ppPfx, ok := capSrc(item.p, item.pPfx, pathEscapeLen(item.p), func() string { return cutToLen(item.p, maxLen, pathByteLen) }); ok {
				addPathEscaped(url.PathEscape(pp), foldDoublePercent, ppPfx, true)
			}
		}
		if item.u != "" {
			addQuery(item.u, foldDoublePercent, item.uPfx)
		}
		if item.ec != "" {
			if e2, e2Pfx, ok := capSrc(item.ec, item.ecPfx, len(item.ec)+2*strings.Count(item.ec, "%"), func() string { return cutToLen(item.ec, maxLen, expandByteLen('%', 2)) }); ok {
				add(strings.ReplaceAll(e2, "%", "%25"), foldDoublePercent, e2Pfx)
			}
			addQuery(item.ec, foldDoublePercent, item.ecPfx)
		}
	}

	for i := range r {
		prepareForm(&r[i])
	}
	slices.SortStableFunc(r, func(a, b redactionForm) int { return cmp.Compare(len(b.text), len(a.text)) })
	return r
}

func formCost(f redactionForm) int {
	if f.hexMask == nil {
		return len(f.text)
	}
	// We reserve space for the mask and KMP table because prepareForm builds them after deduplication.
	lpsLen := len(f.text)
	if f.prefix {
		lpsLen = minTruncatedPrefixBytes
	}
	return len(f.text) + len(f.hexMask) + lpsLen*4
}

func estimatedFormCost(raw string, flags foldFlags, isPrefix bool) int {
	if !hasFoldableHex(raw, flags) {
		return len(raw)
	}
	lpsLen := len(raw)
	if isPrefix {
		lpsLen = minTruncatedPrefixBytes
	}
	return len(raw)*2 + lpsLen*4
}

func hasFoldableHex(s string, flags foldFlags) bool {
	foldJSON := flags&foldJSON != 0
	if strings.IndexByte(s, '%') < 0 && (!foldJSON || strings.IndexByte(s, '\\') < 0) {
		return false
	}
	foldDouble := flags&foldDoublePercent != 0
	for i := 0; i < len(s); i++ {
		if foldJSON && s[i] == '\\' {
			if i+1 < len(s) && s[i+1] == '\\' {
				i++
				continue
			}
			if i+5 < len(s) && s[i+1] == 'u' && isHex(s[i+2]) && isHex(s[i+3]) && isHex(s[i+4]) && isHex(s[i+5]) {
				if isHexLetter(s[i+2]) || isHexLetter(s[i+3]) || isHexLetter(s[i+4]) || isHexLetter(s[i+5]) {
					return true
				}
				i += 5
				continue
			}
			continue
		}
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			if isHexLetter(s[i+1]) || isHexLetter(s[i+2]) {
				return true
			}
			if foldDouble && s[i+1] == '2' && s[i+2] == '5' && i+4 < len(s) && isHex(s[i+3]) && isHex(s[i+4]) {
				if isHexLetter(s[i+3]) || isHexLetter(s[i+4]) {
					return true
				}
			}
		}
	}
	return false
}

func prepareForm(f *redactionForm) {
	if f.hexMask == nil {
		return
	}
	patLen := len(f.text)
	if f.prefix {
		patLen = min(patLen, minTruncatedPrefixBytes)
		if !slices.Contains(f.hexMask[:patLen], true) {
			return
		}
	}
	pat := f.text[:patLen]
	f.lps = buildFoldLPS(pat)
	unmasked := 0
	for j := 0; j < patLen; j++ {
		if !f.hexMask[j] && isHexLetter(pat[j]) {
			unmasked++
		}
	}
	f.unmaskedHex = unmasked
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

// newRedactionForm marks hexMask and lowercases %XX, %25XX (foldDoublePercent), and \uXXXX (foldJSON) hex letters so only escapes ignore case.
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
		for j := start; j < end; j++ {
			c := lowerHex(s[j])
			// Only ASCII hex letters fold case, so digit-only escapes like %20 and \u0026 stay on ReplaceAll.
			if c >= 'a' && c <= 'f' {
				if out == nil {
					out = []byte(s)
					mask = make([]bool, len(s))
				}
				out[j] = c
				mask[j] = true
			}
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

func htmlByteLen(goEscape bool) func(byte) int {
	return func(b byte) int {
		switch b {
		case '&':
			return 5
		case '<', '>':
			return 4
		case '"':
			if goEscape {
				return 5
			}
			return 6
		case '\'':
			if goEscape {
				return 5
			}
		}
		return 1
	}
}

func htmlEscapedLen(s string, goEscape bool) int {
	n, bl := 0, htmlByteLen(goEscape)
	for i := 0; i < len(s); i++ {
		n += bl(s[i])
	}
	return n
}

func queryByteLen(b byte) int {
	if isUnreserved(b) || b == ' ' {
		return 1
	}
	return 3
}

func pathByteLen(b byte) int {
	if isUnreserved(b) || strings.IndexByte(pathEscapedExtras, b) >= 0 {
		return 1
	}
	return 3
}

func ecByteLen(b byte) int {
	if isECUnreserved(b) {
		return 1
	}
	return 3
}

func expandByteLen(target byte, add int) func(byte) int {
	return func(b byte) int {
		if b == target {
			return 1 + add
		}
		return 1
	}
}

func cutToLen(s string, maxOut int, byteLen func(byte) int) string {
	n := 0
	for i := 0; i < len(s); i++ {
		n += byteLen(s[i])
		if n >= maxOut {
			return s[:i+1]
		}
	}
	return s
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'F' || b >= 'a' && b <= 'f'
}

func isHexLetter(b byte) bool {
	return b >= 'A' && b <= 'F' || b >= 'a' && b <= 'f'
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
	hasPrefix := false
	for _, f := range r {
		if f.prefix {
			hasPrefix = true
			break
		}
	}
	if !hasPrefix {
		for _, f := range r {
			text = replaceForm(text, f)
		}
	} else {
		text = applyAllForms(text, r)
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

func replaceForm(text string, f redactionForm) string {
	if f.hexMask == nil {
		return strings.ReplaceAll(text, f.text, redacted)
	}
	return replacePercentFold(text, f)
}

func applyAllForms(text string, forms []redactionForm) string {
	minLen := len(text) + 1
	for _, f := range forms {
		if len(f.text) == 0 {
			continue
		}
		fl := len(f.text)
		if f.prefix {
			fl = minTruncatedPrefixBytes
		}
		if fl < minLen {
			minLen = fl
		}
	}
	if len(text) < minLen {
		return text
	}
	var nextBuf [32]int
	var nextPos []int
	if len(forms) <= len(nextBuf) {
		nextPos = nextBuf[:len(forms)]
	} else {
		nextPos = make([]int, len(forms))
	}
	for i := range nextPos {
		nextPos[i] = -1
	}
	var foldCache map[int]*foldSearch
	var out strings.Builder
	pos := 0
	for pos <= len(text)-minLen {
		bestPos, bestLen := -1, 0
		for i, f := range forms {
			if len(f.text) == 0 || nextPos[i] == -2 {
				continue
			}
			if nextPos[i] < pos {
				var rel int
				rel, foldCache = searchFormAt(text, pos, f, foldCache, i)
				if rel < 0 {
					nextPos[i] = -2
					continue
				}
				nextPos[i] = pos + rel
			}
			if bestPos >= 0 && nextPos[i] > bestPos {
				continue
			}
			candLen := formMatchLen(text, nextPos[i], f)
			if bestPos < 0 || nextPos[i] < bestPos || candLen > bestLen {
				bestPos, bestLen = nextPos[i], candLen
			}
		}
		if bestPos < 0 {
			break
		}
		bestEnd := bestPos + bestLen
		// We merge every overlapping span iteratively so later or re-matching forms cannot leak tails past bestEnd.
		for {
			extended := false
			for i, f := range forms {
				for nextPos[i] >= 0 && nextPos[i] < bestEnd {
					candEnd := nextPos[i] + formMatchLen(text, nextPos[i], f)
					if candEnd > bestEnd {
						bestEnd = candEnd
						extended = true
						break
					}
					if candEnd == bestEnd {
						break
					}
					var rel int
					rel, foldCache = searchFormAt(text, candEnd, f, foldCache, i)
					if rel < 0 {
						nextPos[i] = -2
						break
					}
					nextPos[i] = candEnd + rel
				}
			}
			if !extended {
				break
			}
		}
		if out.Cap() == 0 {
			out.Grow(len(text))
		}
		out.WriteString(text[pos:bestPos])
		out.WriteString(redacted)
		pos = bestEnd
	}
	if out.Cap() == 0 {
		return text
	}
	out.WriteString(text[pos:])
	return out.String()
}

func searchFormAt(text string, pos int, f redactionForm, cache map[int]*foldSearch, idx int) (int, map[int]*foldSearch) {
	if f.prefix {
		return indexPrefixHead(text[pos:], f), cache
	}
	if f.hexMask != nil && f.unmaskedHex > 0 {
		return searchFoldForm(text, pos, f, cache, idx)
	}
	return indexExactForm(text[pos:], f), cache
}

func formMatchLen(text string, pos int, f redactionForm) int {
	if f.prefix {
		return extendPrefix(text, pos, f)
	}
	return len(f.text)
}

func searchFoldForm(text string, pos int, f redactionForm, cache map[int]*foldSearch, idx int) (int, map[int]*foldSearch) {
	if fs := cache[idx]; fs != nil {
		if fs.bFreq != nil {
			return fs.indexNTT(text[pos:]), cache
		}
		fs.scanned = pos
		return fs.index(text[pos:]), cache
	}
	fs := foldSearch{f: f, scanned: pos}
	rel := fs.index(text[pos:])
	if rel >= 0 {
		if cache == nil {
			cache = make(map[int]*foldSearch, 4)
		}
		cached := fs
		cache[idx] = &cached
	}
	return rel, cache
}

func indexExactForm(text string, f redactionForm) int {
	if f.hexMask == nil {
		return strings.Index(text, f.text)
	}
	return indexPercentFold(text, f)
}

func indexPrefixHead(text string, f redactionForm) int {
	head := f.text[:minTruncatedPrefixBytes]
	if f.hexMask == nil || !slices.Contains(f.hexMask[:minTruncatedPrefixBytes], true) {
		return strings.Index(text, head)
	}
	return indexPercentFold(text, redactionForm{
		text: head, hexMask: f.hexMask[:minTruncatedPrefixBytes], lps: f.lps, unmaskedHex: f.unmaskedHex,
	})
}

func extendPrefix(text string, pos int, f redactionForm) int {
	limit := min(len(f.text), len(text)-pos)
	k := minTruncatedPrefixBytes
	for k < limit {
		c := text[pos+k]
		if f.hexMask != nil && f.hexMask[k] {
			c = lowerHex(c)
		}
		if c != f.text[k] {
			break
		}
		k++
	}
	return k
}

// replacePercentFold replaces every occurrence of f in text, folding ASCII hex case only at
// positions marked in f.hexMask, without allocating when text contains no match.
func replacePercentFold(text string, f redactionForm) string {
	s := foldSearch{f: f}
	idx := s.index(text)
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
		if s.bFreq != nil {
			s.writeNTT(&out, text[pos:])
			return out.String()
		}
		s.scanned = pos
		next := s.index(text[pos:])
		if next < 0 {
			out.WriteString(text[pos:])
			return out.String()
		}
		idx = next
	}
}

type foldSearch struct {
	f        redactionForm
	scanned  int
	verified int
	size     int
	step     int
	a        []int64
	b        []int64
	bFreq    []int64
}

func buildFoldLPS(pat string) []int32 {
	lps := make([]int32, len(pat))
	j := int32(0)
	for i := 1; i < len(pat); i++ {
		c := lowerHex(pat[i])
		for j > 0 && lowerHex(pat[j]) != c {
			j = lps[j-1]
		}
		if lowerHex(pat[j]) == c {
			j++
		}
		lps[i] = j
	}
	return lps
}

// indexPercentFold matches f in text using hex-folded KMP without allocating.
// When unmasked case checks exceed a linear budget, indexPercentFold falls back to chunked NTT to stay O(N log M).
func indexPercentFold(text string, f redactionForm) int {
	s := foldSearch{f: f}
	return s.index(text)
}

func (s *foldSearch) index(text string) int {
	n := len(s.f.text)
	if n == 0 || len(text) < n {
		return -1
	}
	skipFirst := !isHexLetter(s.f.text[0])
	first := s.f.text[0]
	j := 0
	for i := 0; i < len(text); {
		if j == 0 && skipFirst {
			if i > len(text)-n {
				return -1
			}
			off := strings.IndexByte(text[i:len(text)-n+1], first)
			if off < 0 {
				return -1
			}
			i += off
		}
		c := lowerHex(text[i])
		for j > 0 && lowerHex(s.f.text[j]) != c {
			j = int(s.f.lps[j-1])
		}
		if lowerHex(s.f.text[j]) == c {
			j++
		}
		i++
		if j != n {
			continue
		}
		pos := i - n
		if s.f.unmaskedHex == 0 {
			return pos
		}
		// We credit linear verify work across scanned bytes so repeated matches in replacePercentFold stay bounded.
		if s.verified+s.f.unmaskedHex > 4*(s.scanned+pos+n) {
			if rel := s.indexNTT(text[pos:]); rel >= 0 {
				return pos + rel
			}
			return -1
		}
		ok := true
		for k := 0; k < n; k++ {
			if !s.f.hexMask[k] && isHexLetter(s.f.text[k]) {
				s.verified++
				if text[pos+k] != s.f.text[k] {
					ok = false
					break
				}
			}
		}
		if ok {
			return pos
		}
		j = int(s.f.lps[n-1])
	}
	return -1
}

const (
	nttMod  int64 = 998244353
	nttRoot int64 = 3
)

func indexPercentFoldNTT(text string, f redactionForm) int {
	s := foldSearch{f: f}
	return s.indexNTT(text)
}

func (s *foldSearch) initNTT() {
	if s.bFreq != nil {
		return
	}
	m := len(s.f.text)
	size := 256
	for size < 2*m {
		size <<= 1
	}
	s.size = size
	s.step = size - m + 1
	s.a, s.b, s.bFreq = make([]int64, size), make([]int64, size), make([]int64, size)
	for k := range m {
		if j := m - 1 - k; !s.f.hexMask[j] {
			s.bFreq[k] = hexCaseWeight(s.f.text[j])
		}
	}
	ntt(s.bFreq, false)
}

func (s *foldSearch) indexNTT(text string) int {
	found := -1
	s.forEachNTTMatch(text, func(matchPos int) bool {
		found = matchPos
		return false
	})
	return found
}

func (s *foldSearch) writeNTT(out *strings.Builder, text string) {
	written := 0
	m := len(s.f.text)
	s.forEachNTTMatch(text, func(matchPos int) bool {
		if matchPos >= written {
			out.WriteString(text[written:matchPos])
			out.WriteString(redacted)
			written = matchPos + m
		}
		return true
	})
	out.WriteString(text[written:])
}

func (s *foldSearch) forEachNTTMatch(text string, fn func(matchPos int) bool) {
	s.initNTT()
	m := len(s.f.text)
	target := int64(s.f.unmaskedHex)
	for base := 0; base <= len(text)-m; base += s.step {
		window := text[base:min(len(text), base+s.size)]
		clear(s.a)
		for t := range len(window) {
			s.a[t] = hexCaseWeight(window[t])
		}
		ntt(s.a, false)
		for i := range s.size {
			s.b[i] = (s.a[i] * s.bFreq[i]) % nttMod
		}
		ntt(s.b, true)
		for i, j := 0, 0; i < len(window); i++ {
			c := lowerHex(window[i])
			for j > 0 && lowerHex(s.f.text[j]) != c {
				j = int(s.f.lps[j-1])
			}
			if lowerHex(s.f.text[j]) == c {
				j++
			}
			if j == m {
				if s.b[i] == target && !fn(base+i+1-m) {
					return
				}
				j = int(s.f.lps[m-1])
			}
		}
	}
}

// hexCaseWeight returns -1 (mod nttMod) for a-f, +1 for A-F, and 0 otherwise.
// The correlation equals unmaskedHex only when every unmasked hex letter matches case.
func hexCaseWeight(c byte) int64 {
	if c >= 'a' && c <= 'f' {
		return nttMod - 1
	}
	if c >= 'A' && c <= 'F' {
		return 1
	}
	return 0
}

func ntt(a []int64, invert bool) {
	n := len(a)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		wlen := modPow(nttRoot, (nttMod-1)/int64(length))
		if invert {
			wlen = modPow(wlen, nttMod-2)
		}
		half := length >> 1
		for i := 0; i < n; i += length {
			for j, w := 0, int64(1); j < half; j, w = j+1, (w*wlen)%nttMod {
				u, v := a[i+j], (a[i+j+half]*w)%nttMod
				a[i+j], a[i+j+half] = (u+v)%nttMod, (u-v+nttMod)%nttMod
			}
		}
	}
	if invert {
		invN := modPow(int64(n), nttMod-2)
		for i := range a {
			a[i] = (a[i] * invN) % nttMod
		}
	}
}

func modPow(base, exp int64) int64 {
	res := int64(1)
	for base %= nttMod; exp > 0; exp >>= 1 {
		if exp&1 != 0 {
			res = (res * base) % nttMod
		}
		base = (base * base) % nttMod
	}
	return res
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
