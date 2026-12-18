// Package keypool spreads a provider's requests across several API keys, so one key that
// is rate limited does not take the provider down with it.
//
// Keys come from the variable a provider already reads, comma separated, and from the same
// name with a number after it: OPENAI_API_KEY=k1,k2 and OPENAI_API_KEY_1=k3 make a pool of
// three. Requests take the keys in turn. A key answered with 429 is put on cooldown for as
// long as Retry-After asks, and one whose quota or credit is spent for MaxCooldown, and the
// request is sent again at once with the next key; only when every key has been refused does
// the refusal reach the router, which then fails over to another provider as it always did.
//
// A pool of the router's own keys is shared by every provider built from them, so a key one
// session wore out is not handed to the next.
package keypool

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// DefaultCooldown is how long a key rests after a 429 that does not say for how long.
const DefaultCooldown = 30 * time.Second

// MaxCooldown caps what a Retry-After can ask for, so one bad header cannot retire a key
// for the day.
const MaxCooldown = 15 * time.Minute

// drainLimit is how much of a refused response is read before it is closed, so its
// connection can be reused.
const drainLimit = 4 << 10

// Parse splits each value on commas and returns the keys in order, trimmed, without blanks
// or repeats.
func Parse(raw ...string) []string {
	var keys []string
	for _, value := range raw {
		for key := range strings.SplitSeq(value, ",") {
			key = strings.TrimSpace(key)
			if key != "" && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// Env reads the keys of the first of names that holds any: NAME itself, then NAME_1,
// NAME_2 and on in numeric order. It remembers that variable as where those keys come from, which the
// vendor metrics name a pool by.
func Env(names ...string) []string {
	for _, name := range names {
		if name == "" {
			continue
		}
		if keys := Parse(numbered(name)...); len(keys) > 0 {
			sharedMu.Lock()
			if _, ok := readFrom[strings.Join(keys, ",")]; !ok {
				readFrom[strings.Join(keys, ",")] = name
			}
			sharedMu.Unlock()
			return keys
		}
	}
	return nil
}

// Getenv is Env joined with commas, for a provider that keeps its key in a string.
func Getenv(names ...string) string {
	return strings.Join(Env(names...), ",")
}

// numbered is NAME followed by the values of NAME_<n>, in the order of n.
func numbered(name string) []string {
	type entry struct {
		n     int
		value string
	}
	var entries []entry
	prefix := name + "_"
	for _, pair := range os.Environ() {
		key, value, _ := strings.Cut(pair, "=")
		suffix, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err != nil || n < 0 || strconv.Itoa(n) != suffix {
			continue
		}
		entries = append(entries, entry{n: n, value: value})
	}
	slices.SortFunc(entries, func(a, b entry) int { return a.n - b.n })

	values := []string{os.Getenv(name)}
	for _, e := range entries {
		values = append(values, e.value)
	}
	return values
}

var (
	sharedMu sync.Mutex
	shared   = map[string]*Pool{}
	// readFrom is the variable Env first read each set of keys from, by the keys joined with
	// commas. Keys that were never read from one, such as a customer's own, are not in it.
	readFrom = map[string]string{}
)

// The status labels of a refusal that came in a websocket frame or close after the handshake,
// which has no HTTP status: a spent quota, and a key the provider does not take.
const (
	quotaExceededStatus = "quota_exceeded"
	invalidKeyStatus    = "invalid_key"
)

// spendLimitStatus is the label of a 429 that says the account is past its spend cap, which
// is no rate limit: the key stays refused until the cap is raised or resets.
const spendLimitStatus = "spend_limit"

// outOfFundsStatus is the label of a refusal in a frame for the lack of money, the one the
// same refusal gets at the handshake as an HTTP 402.
var outOfFundsStatus = strconv.Itoa(http.StatusPaymentRequired)

// FromEnv returns the pool for the keys in explicit, or, when explicit holds none, for the keys
// Env finds under envVars.
//
// Keys that Env read share one pool with every provider built from them, so a key that one
// session wore out is rested for all of them. Any other keys, such as a customer's own, get a
// pool of their own, which goes with the provider.
//
// Metrics name a pool by the variable Env read its keys from. The refusal counter names keys
// that were never read from a variable by the first of envVars, and the vendor metrics keep no
// series for them. A pool that has such a variable is served with its rate-limit refusal series
// at 0 from the moment it is built.
func FromEnv(explicit string, envVars ...string) *Pool {
	keys := Parse(explicit)
	if len(keys) == 0 {
		keys = Env(envVars...)
	}
	id := strings.Join(keys, ",")

	sharedMu.Lock()
	defer sharedMu.Unlock()
	source, ours := readFrom[id]
	pool, kept := shared[id]
	if !kept {
		pool = &Pool{ring: newRing(keys)}
		// Only the router's own keys are kept, since nothing removes a pool from shared: a
		// customer's key kept there would stay in memory until the router restarts.
		if ours {
			shared[id] = pool
		}
	}
	if len(envVars) > 0 {
		pool.name(envVars[0])
	}
	if ours {
		pool.from(source)
		zeroRateLimited(source, len(keys))
	}
	return pool
}

// New returns a pool of its own over the keys in raw, shared with nobody.
func New(raw ...string) *Pool {
	return &Pool{ring: newRing(Parse(raw...))}
}

// Pool is a set of keys for one provider, taken in turn and rested after a 429.
type Pool struct {
	*ring
	// pin is set on a pool made by Pin.
	pin *pin
	// first is set on a pool made by First.
	first bool
}

// ring is the state every pool over the same keys shares: whose turn it is and which keys
// are resting.
type ring struct {
	keys []string
	now  func() time.Time

	mu   sync.Mutex
	next int
	// until is when each key's cooldown ends, zero for a key that is not resting.
	until []time.Time
	// keyVar is the variable a FromEnv named the pool for, "" until one does.
	keyVar string
	// source is the variable Env read the keys from, "" for keys it never read: unlike
	// keyVar, a customer's own key passed to FromEnv beside the router's variable has none.
	source string
	// restOnCredit is set by RestOnAnthropicCredit.
	restOnCredit bool
}

type pin struct {
	mu  sync.Mutex
	key string
}

func newRing(keys []string) *ring {
	return &ring{keys: keys, now: time.Now, until: make([]time.Time, len(keys))}
}

// Pin is a view of the pool that keeps to one key, taken in turn the first time it is
// asked for, and moves to the next only once that key is resting. It shares the pool's
// turn and cooldowns.
//
// It is for a session whose requests build on state the provider keeps under the key that
// made it: a stored response continued on another project's key is not found, and a
// resumed socket is refused.
func (p *Pool) Pin() *Pool {
	return &Pool{ring: p.ring, pin: &pin{}}
}

// First is a view of the pool that sends every request on the first key, the one Peek
// names. It never takes a turn and never moves to another key, so a request is sent once.
// A refusal on it is counted, and rests the key for every view of the pool, as on any other.
//
// It is for a client whose requests reach state kept under one account for as long as the
// process lives: a voice cloned on one key is found and deleted only on that key.
func (p *Pool) First() *Pool {
	return &Pool{ring: p.ring, first: true}
}

// Len is how many keys the pool holds, or for First the one it sends on.
func (p *Pool) Len() int {
	if p.first {
		return min(1, len(p.keys))
	}
	return len(p.keys)
}

// Peek is the first key, without taking a turn, or "" for an empty pool.
func (p *Pool) Peek() string {
	if len(p.keys) == 0 {
		return ""
	}
	return p.keys[0]
}

// Next takes the next key that is not resting, or for a pin the key it keeps to while
// that key is not resting, or for First the first key whether it rests or not. When every
// key is, it is the one whose cooldown ends first: a request sent on it may still go through,
// and failing it here would only fail it sooner.
// It is "" for an empty pool.
func (p *Pool) Next() string {
	if p.first {
		return p.Peek()
	}
	if p.pin == nil {
		return p.ring.take()
	}
	p.pin.mu.Lock()
	defer p.pin.mu.Unlock()
	if p.pin.key == "" || p.ring.resting(p.pin.key) {
		p.pin.key = p.ring.take()
	}
	return p.pin.key
}

func (r *ring) take() string {
	if len(r.keys) == 0 {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	soonest := -1
	for range r.keys {
		index := r.next
		r.next = (r.next + 1) % len(r.keys)
		if !r.until[index].After(now) {
			return r.keys[index]
		}
		if soonest < 0 || r.until[index].Before(r.until[soonest]) {
			soonest = index
		}
	}
	return r.keys[soonest]
}

// name gives the ring the variable a refusal of keys Env never read is counted under, unless
// it has one.
func (r *ring) name(keyVar string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.keyVar == "" {
		r.keyVar = keyVar
	}
}

// from gives the ring the variable Env read its keys from.
func (r *ring) from(source string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.source = source
}

// countRefused counts a refused attempt under the pool's key variable, never its key, under
// whose key it is: the router's own when Env read the keys from a variable, else a customer's,
// and under the product and model ctx was made for (WithCaller). A customer's model is counted
// under no name: the customer names their own models, so the names are no fixed set. The key
// variable is the one Env read the keys from, as the vendor metrics name it, whatever name a
// provider gave the pool: the keys of an instance's api_key_env are counted under it, not under
// the provider's variable. Only a customer's own keys take the name FromEnv gave.
func (r *ring) countRefused(ctx context.Context, status string) {
	r.mu.Lock()
	keyVar, source := cmp.Or(r.source, r.keyVar, unnamedKeyVar), r.source
	r.mu.Unlock()
	asked, _ := ctx.Value(callerKey{}).(caller)
	owner := customerOwner
	if source != "" {
		owner = ourOwner
	} else {
		asked.model = ""
	}
	refusedAttempts.WithLabelValues(keyVar, status, owner, asked.product, asked.model).Inc()
}

func (r *ring) resting(key string) bool {
	index := slices.Index(r.keys, key)
	if index < 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.until[index].After(r.now())
}

// Cooldown rests key for d, at most MaxCooldown. A key resting longer already keeps its
// longer rest.
func (p *Pool) Cooldown(key string, d time.Duration) {
	index := slices.Index(p.keys, key)
	if index < 0 || d <= 0 {
		return
	}
	until := p.now().Add(min(d, MaxCooldown))

	p.mu.Lock()
	defer p.mu.Unlock()
	if until.After(p.until[index]) {
		p.until[index] = until
	}
}

// QuotaExceeded rests key for as long as a pool can, after a websocket frame said its quota
// is spent, and counts it as refused under the status "quota_exceeded": the frame has no
// HTTP status. ctx is the socket's, which names its caller (WithCaller).
func (p *Pool) QuotaExceeded(ctx context.Context, key string) {
	p.countRefused(ctx, quotaExceededStatus)
	p.Cooldown(key, MaxCooldown)
}

// InvalidKey counts as refused, under the status "invalid_key", a key a provider accepted at
// the websocket handshake and refused in a frame or close after it. Like a 401 at the
// handshake it leaves the key in turn: a key to replace, not one to wait out. ctx is the
// socket's, as for QuotaExceeded.
func (p *Pool) InvalidKey(ctx context.Context) {
	p.countRefused(ctx, invalidKeyStatus)
}

// OutOfFunds counts as refused, under the status "402", a key a provider accepted at the
// websocket handshake and then refused in a frame for want of funds: the status the handshake
// gives the same refusal. Like a 402 there it leaves the key in turn. ctx is the socket's, as
// for QuotaExceeded.
func (p *Pool) OutOfFunds(ctx context.Context) {
	p.countRefused(ctx, outOfFundsStatus)
}

// sentKey is the context key of the sentOn Sending makes.
type sentKey struct{}

// sentOn is the pool and the key the last attempt of a request went out on.
type sentOn struct {
	mu   sync.Mutex
	ring *ring
	key  string
}

func (s *sentOn) store(ring *ring, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring, s.key = ring, key
}

// Sending is ctx for a request whose provider can refuse it in the body of a response it
// answered 200, as a stream's error event: a pool that sends the request under it keeps the key
// each attempt goes out on, for RateLimitedInStream.
func Sending(ctx context.Context) context.Context {
	return context.WithValue(ctx, sentKey{}, &sentOn{})
}

// RateLimitedInStream counts a rate limit a provider sent in the stream of a response it had
// answered 200 on the key the request under ctx (Sending) last went out on, as a 429 on that key
// is counted: in the vendor rate-limit counter for one of the router's own keys, and in the
// refusal counter under the status 429. It rests no key. It counts once per attempt, though a
// provider may say so in two events (OpenAI's error and response.failed), and a request no
// pool sent counts nothing.
func RateLimitedInStream(ctx context.Context) {
	sent, ok := ctx.Value(sentKey{}).(*sentOn)
	if !ok {
		return
	}
	sent.mu.Lock()
	ring, key := sent.ring, sent.key
	sent.key = ""
	sent.mu.Unlock()
	if key == "" {
		return
	}
	if source, index, ok := ring.own(key); ok {
		rateLimited.WithLabelValues(source, index).Inc()
	}
	ring.countRefused(ctx, strconv.Itoa(http.StatusTooManyRequests))
}

// CooldownFromResponse rests key for as long as the response's Retry-After asks, or for
// DefaultCooldown when it does not say.
func (p *Pool) CooldownFromResponse(key string, response *http.Response) {
	p.Cooldown(key, p.retryAfter(response))
}

func (p *Pool) retryAfter(response *http.Response) time.Duration {
	if response == nil {
		return DefaultCooldown
	}
	if ms, err := strconv.ParseFloat(response.Header.Get("Retry-After-Ms"), 64); err == nil && ms > 0 {
		return time.Duration(ms * float64(time.Millisecond))
	}
	value := response.Header.Get("Retry-After")
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds > 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	if at, err := http.ParseTime(value); err == nil {
		if d := at.Sub(p.now()); d > 0 {
			return d
		}
	}
	return DefaultCooldown
}

// refused reports whether a response says its key cannot be used for now, and for how long the
// key rests. A 429 rests the key for as long as Retry-After asks. A key whose quota or credit is
// spent rests for MaxCooldown, because a retry soon will not change it: a 401 or 402 whose body
// says the quota is spent, and, on a pool that asked for it (RestOnAnthropicCredit), Anthropic's
// 400 for a credit balance too low. The body is read only far enough to tell, and the caller can
// still read it whole.
func (p *Pool) refused(response *http.Response) (time.Duration, bool) {
	switch response.StatusCode {
	case http.StatusTooManyRequests:
		return p.retryAfter(response), true
	case http.StatusUnauthorized, http.StatusPaymentRequired:
		if bytes.Contains(peek(response), []byte("quota_exceeded")) {
			return MaxCooldown, true
		}
	case http.StatusBadRequest:
		if p.anthropicCredit() && creditTooLow(peek(response)) {
			return MaxCooldown, true
		}
	}
	return 0, false
}

// RestOnAnthropicCredit makes the pool rest a key for MaxCooldown when Anthropic refuses it for a
// credit balance too low. Only Anthropic's pool asks for it, because another vendor's 400 may
// quote a caller's text, and a pool of the router's keys serves every organization.
func (p *Pool) RestOnAnthropicCredit() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.restOnCredit = true
}

func (r *ring) anthropicCredit() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.restOnCredit
}

// creditTooLow reports whether body is Anthropic's refusal of an account with no credit left. A
// request with any key of that account fails the same way until someone adds credit. Anthropic
// sends it as a 400 invalid_request_error, so only the message tells it from a bad request.
func creditTooLow(body []byte) bool {
	var refusal struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &refusal) == nil && refusal.Type == "error" &&
		refusal.Error.Type == "invalid_request_error" && strings.HasPrefix(refusal.Error.Message, "Your credit balance is too low")
}

// badKeyMarker is what a provider that answers a key it does not know with a 400 or 403, not
// a 401, says in the body, as each answered a made-up key on 2026-10-27. It counts only on its
// own status, so a generic text on another status is not taken for a bad key.
type badKeyMarker struct {
	status int
	text   []byte
}

var badKeyMarkers = []badKeyMarker{
	// Google's native API (x-goog-api-key, ?key=): a 400 whose google.rpc.ErrorInfo reason
	// is API_KEY_INVALID.
	{http.StatusBadRequest, []byte(`"API_KEY_INVALID"`)},
	// Gemini's OpenAI-compatible endpoint: a 400 that gives no reason, only this message.
	{http.StatusBadRequest, []byte("Please pass a valid API key")},
	// xAI: a 400, on HTTP and on the websocket handshake alike.
	{http.StatusBadRequest, []byte("Incorrect API key provided")},
	// Baseten's inference API: a 403.
	{http.StatusForbidden, []byte("please check the api-key you provided")},
	// Baseten's dedicated deployments (HTTP and websocket handshake): a 403 with only this
	// generic text, so it counts on a 403 alone.
	{http.StatusForbidden, []byte("Authentication failed")},
	// Inworld: a 403, gRPC code 7 (PERMISSION_DENIED), for a key that is not base64 of
	// id:secret (the websocket answers that one with a 101 and a frame, counted there)...
	{http.StatusForbidden, []byte("Invalid authorization credentials")},
	// ...and for a key of that shape that is revoked or made up.
	{http.StatusForbidden, []byte("API key does not exist or was deleted")},
}

// rejectsKey reports whether a response says the provider would not take the key at all: a
// 401 for a key it does not know, a 402 for an account out of credit, such as Gemini's
// "prepayment credits are depleted", or a 400 or 403 whose body says the key is not valid,
// which is how Google, xAI, Baseten and Inworld refuse one. Each is counted as refused, so a
// key to replace or top up shows up, even when refused leaves it in turn. Any other 400 or
// 403 is the request's fault, or a key allowed in but not to this, and is not counted.
func rejectsKey(response *http.Response) bool {
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired:
		return true
	case http.StatusBadRequest, http.StatusForbidden:
		peeked := peek(response)
		return slices.ContainsFunc(badKeyMarkers, func(marker badKeyMarker) bool {
			return marker.status == response.StatusCode && bytes.Contains(peeked, marker.text)
		})
	}
	return false
}

// peek reads the start of a response's body and puts it back, so the caller still reads it
// whole.
func peek(response *http.Response) []byte {
	if response.Body == nil {
		return nil
	}
	peeked, _ := io.ReadAll(io.LimitReader(response.Body, drainLimit))
	response.Body = peekedBody{Reader: io.MultiReader(bytes.NewReader(peeked), response.Body), Closer: response.Body}
	return peeked
}

// peekedBody is a body with what was read of it put back in front.
type peekedBody struct {
	io.Reader
	io.Closer
}

// minRedactedKeyLen is the minimum API key length scrubbed from provider error responses and
// transport errors so short placeholder test keys are not substituted inside prose words.
const minRedactedKeyLen = 10

// redactedError wraps a transport error with the sent API key scrubbed from Error() while
// keeping Unwrap intact for errors.Is / errors.As.
type redactedError struct {
	err error
	msg string
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

func keyNeedles(key string) []string {
	if len(key) < minRedactedKeyLen {
		return nil
	}
	escaped := url.QueryEscape(key)
	if escaped != key {
		return []string{key, escaped}
	}
	return []string{key}
}

func redactKeyFromError(err error, key string) error {
	needles := keyNeedles(key)
	if err == nil || len(needles) == 0 {
		return err
	}
	msg := err.Error()
	replaced := msg
	for _, needle := range needles {
		replaced = strings.ReplaceAll(replaced, needle, "[redacted]")
	}
	if replaced == msg {
		return err
	}
	return &redactedError{err: err, msg: replaced}
}

// redactKeyFromResponse scrubs the exact API key sent on this attempt from 4xx/5xx provider
// response bodies before any SDK, logger, or caller sees them.
func redactKeyFromResponse(response *http.Response, key string) {
	if response == nil || response.StatusCode < http.StatusBadRequest || response.Body == nil {
		return
	}
	needles := keyNeedles(key)
	if len(needles) == 0 {
		return
	}
	maxNeedle := 0
	for _, n := range needles {
		if len(n) > maxNeedle {
			maxNeedle = len(n)
		}
	}
	response.Body = &scrubReadCloser{
		src:       response.Body,
		needles:   needles,
		maxNeedle: maxNeedle,
	}
	response.ContentLength = -1
	response.Header.Del("Content-Length")
}

// scrubReadCloser streams bytes from src while replacing every occurrence of needles with
// "[redacted]", holding an overlap tail of maxNeedle-1 bytes across reads so keys split across
// read boundaries are still scrubbed.
type scrubReadCloser struct {
	src       io.ReadCloser
	needles   []string
	maxNeedle int
	buf       []byte
	ready     []byte
	eof       bool
	err       error
}

func (s *scrubReadCloser) Read(p []byte) (int, error) {
	for len(s.ready) == 0 && !s.eof && s.err == nil {
		var tmp [4096]byte
		n, err := s.src.Read(tmp[:])
		if n > 0 {
			s.buf = append(s.buf, tmp[:n]...)
		}
		if err == io.EOF {
			s.eof = true
		} else if err != nil {
			s.err = err
		}
		s.flush()
	}
	if len(s.ready) > 0 {
		n := copy(p, s.ready)
		s.ready = s.ready[n:]
		if len(s.ready) == 0 {
			s.ready = s.ready[:0]
		}
		return n, nil
	}
	if s.err != nil {
		return 0, s.err
	}
	return 0, io.EOF
}

func (s *scrubReadCloser) flush() {
	if len(s.buf) == 0 {
		return
	}
	replaced := string(s.buf)
	for _, needle := range s.needles {
		replaced = strings.ReplaceAll(replaced, needle, "[redacted]")
	}
	draining := s.eof || s.err != nil
	if draining || len(replaced) <= s.maxNeedle-1 {
		if draining {
			s.ready = append(s.ready, replaced...)
			s.buf = nil
		} else {
			s.buf = append(s.buf[:0], replaced...)
		}
		return
	}
	cut := len(replaced) - (s.maxNeedle - 1)
	s.ready = append(s.ready, replaced[:cut]...)
	s.buf = append(s.buf[:0], replaced[cut:]...)
}

func (s *scrubReadCloser) Close() error { return s.src.Close() }

// Send calls send with a key from the pool, and again with the next key for as long as
// the key it was given is refused and there are keys it has not been given. A refused
// response it moves past is drained and closed; the last one is returned as it came, so
// the caller fails over as it would have on any refusal.
func (p *Pool) Send(ctx context.Context, send func(key string) (*http.Response, error)) (*http.Response, error) {
	return p.sendTimes(ctx, max(1, p.Len()), send)
}

func (p *Pool) sendTimes(ctx context.Context, attempts int, send func(key string) (*http.Response, error)) (*http.Response, error) {
	sent, _ := ctx.Value(sentKey{}).(*sentOn)
	for attempt := 0; ; attempt++ {
		key := p.Next()
		if sent != nil {
			sent.store(p.ring, key)
		}
		response, err := send(key)
		if err != nil {
			redactKeyFromResponse(response, key)
			return response, redactKeyFromError(err, key)
		}
		if key == "" {
			return response, nil
		}
		redactKeyFromResponse(response, key)
		p.observe(key, response)
		rest, refused := p.refused(response)
		if refused || rejectsKey(response) {
			p.countRefused(ctx, refusalStatus(response))
		}
		if !refused {
			return response, nil
		}
		p.Cooldown(key, rest)

		if attempt >= attempts-1 || ctx.Err() != nil {
			// The cooldown already holds the wait; a client that read it again would sleep
			// on a key the pool has rested instead of failing over to another provider.
			if p.Len() > 1 {
				response.Header.Del("Retry-After")
				response.Header.Del("Retry-After-Ms")
			}
			return response, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, drainLimit))
		_ = response.Body.Close()
	}
}

// Auth is where a provider puts its key on a request: in a header after a prefix, or in a
// query parameter.
type Auth struct {
	header string
	prefix string
	query  string
}

// Bearer is a key sent as a bearer token.
var Bearer = Header("Authorization", "Bearer ")

// Header is a key sent in the header name, after prefix.
func Header(name, prefix string) Auth { return Auth{header: name, prefix: prefix} }

// Query is a key sent as the query parameter param.
func Query(param string) Auth { return Auth{query: param} }

// carried reports whether the request already holds a key where this puts one. Only such
// a request has its key swapped: one without was not meant to carry it, and might be going
// somewhere the key must not.
func (a Auth) carried(request *http.Request) bool {
	if a.query != "" {
		return request.URL.Query().Has(a.query)
	}
	return request.Header.Get(a.header) != ""
}

func (a Auth) set(request *http.Request, key string) {
	if a.query == "" {
		request.Header.Set(a.header, a.prefix+key)
		return
	}
	u := *request.URL
	query := u.Query()
	query.Set(a.query, key)
	u.RawQuery = query.Encode()
	request.URL = &u
}

// Doer is what sends a request: an *http.Client, or the SDK clients that take one.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// WrapDoer sends every request that carries a key through base on a key from the pool,
// moving to the next key on a 429. A nil base is http.DefaultClient.
func (p *Pool) WrapDoer(base Doer, auth Auth) Doer {
	if base == nil {
		base = http.DefaultClient
	}
	return wrapped{send: base.Do, pool: p, auth: auth}
}

// WrapClient is a copy of client whose transport sends every request that carries a key on
// a key from the pool, moving to the next key on a 429. A nil client is a new default one.
func (p *Pool) WrapClient(client *http.Client, auth Auth) *http.Client {
	copied := &http.Client{}
	if client != nil {
		*copied = *client
	}
	base := copied.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copied.Transport = wrapped{send: base.RoundTrip, pool: p, auth: auth}
	return copied
}

// wrapped is both the Doer and the RoundTripper the pool puts in front of a client.
type wrapped struct {
	send func(*http.Request) (*http.Response, error)
	pool *Pool
	auth Auth
}

func (w wrapped) Do(request *http.Request) (*http.Response, error) { return w.do(request) }

func (w wrapped) RoundTrip(request *http.Request) (*http.Response, error) { return w.do(request) }

// do sends the request on one key after another. A body that cannot be read again is
// sent once, on whichever key's turn it is.
func (w wrapped) do(request *http.Request) (*http.Response, error) {
	if !w.auth.carried(request) {
		return w.send(request)
	}
	attempts := max(1, w.pool.Len())
	if request.Body != nil && request.Body != http.NoBody && request.GetBody == nil {
		attempts = 1
	}
	first := true
	return w.pool.sendTimes(request.Context(), attempts, func(key string) (*http.Response, error) {
		attempt := request.Clone(request.Context())
		if !first && request.GetBody != nil {
			body, err := request.GetBody()
			if err != nil {
				return nil, err
			}
			attempt.Body = body
		}
		first = false
		if key != "" {
			w.auth.set(attempt, key)
		}
		return w.send(attempt)
	})
}

// dialAttempt lets context cancellation close the raw transport while Gorilla is waiting
// for the TLS or HTTP upgrade handshake. Once finish(true) succeeds, cancellation no longer
// owns the connection.
type dialAttempt struct {
	mu       sync.Mutex
	raw      net.Conn
	finished bool
	canceled bool
	callback chan struct{}
}

func (a *dialAttempt) setRaw(conn net.Conn) {
	a.mu.Lock()
	if a.finished || a.canceled {
		a.mu.Unlock()
		// Close a connection established after cancellation or completion.
		_ = conn.Close()
		return
	}
	a.raw = conn
	a.mu.Unlock()
}

func (a *dialAttempt) abort() {
	defer close(a.callback)
	a.mu.Lock()
	var conn net.Conn
	if !a.finished {
		a.canceled = true
		conn = a.raw
	}
	a.mu.Unlock()
	if conn != nil {
		// Unblock Gorilla's handshake read on context cancellation.
		_ = conn.Close()
	}
}

func (a *dialAttempt) finish(keep bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.canceled {
		return false
	}
	a.finished = true
	conn := a.raw
	a.raw = nil
	if !keep && conn != nil {
		// Clean up the raw transport on a failed dial.
		_ = conn.Close()
	}
	return true
}

func dialWithCancel(
	ctx context.Context,
	dialer *websocket.Dialer,
	endpoint string,
	header http.Header,
) (*websocket.Conn, *http.Response, error) {
	if dialer == nil {
		dialer = websocket.DefaultDialer
	}
	d := *dialer
	attempt := &dialAttempt{callback: make(chan struct{})}
	if d.NetDialTLSContext != nil {
		baseTLS := d.NetDialTLSContext
		d.NetDialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := baseTLS(ctx, network, addr)
			if err == nil {
				attempt.setRaw(conn)
			}
			return conn, err
		}
	}
	baseDial := d.NetDialContext
	if baseDial == nil && d.NetDial != nil {
		legacy := d.NetDial
		baseDial = func(_ context.Context, network, addr string) (net.Conn, error) {
			return legacy(network, addr)
		}
	}
	if baseDial == nil {
		baseDial = (&net.Dialer{}).DialContext
	}
	d.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := baseDial(ctx, network, addr)
		if err == nil {
			attempt.setRaw(conn)
		}
		return conn, err
	}

	stop := context.AfterFunc(ctx, attempt.abort)
	conn, response, err := d.DialContext(ctx, endpoint, header)
	if !stop() {
		<-attempt.callback
	}
	if err != nil {
		attempt.finish(false)
		if response == nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, response, err
	}
	if ctx.Err() != nil || !attempt.finish(true) {
		// Context cancelled concurrently with upgrade completion; discard the socket.
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, response, ctx.Err()
		}
		return nil, response, context.Canceled
	}
	return conn, response, nil
}

// Dial opens a websocket on a key from the pool, moving to the next key when the handshake
// is refused the way Send moves on. build gives the URL and headers for a key. It returns
// the key the connection was opened with, for a protocol that also sends it in a frame.
func (p *Pool) Dial(
	ctx context.Context,
	dialer *websocket.Dialer,
	build func(key string) (string, http.Header),
) (*websocket.Conn, *http.Response, string, error) {
	attempts := max(1, p.Len())
	for attempt := 0; ; attempt++ {
		key := p.Next()
		endpoint, header := build(key)
		conn, response, err := dialWithCancel(ctx, dialer, endpoint, header)
		if response != nil {
			p.observe(key, response)
		}
		if err == nil {
			return conn, response, key, nil
		}
		if response == nil || key == "" {
			return conn, response, key, redactKeyFromError(err, key)
		}
		rest, refused := p.refused(response)
		if refused || rejectsKey(response) {
			p.countRefused(ctx, refusalStatus(response))
		}
		if !refused {
			redactKeyFromResponse(response, key)
			return conn, response, key, redactKeyFromError(err, key)
		}
		p.Cooldown(key, rest)
		if attempt >= attempts-1 || ctx.Err() != nil {
			redactKeyFromResponse(response, key)
			return conn, response, key, redactKeyFromError(err, key)
		}
	}
}
