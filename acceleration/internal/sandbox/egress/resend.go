package egress

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"
)

// maxKeptBodies is how much request body the proxy holds in memory across all tunnels at once, 64 MiB: a sixteenth of
// the router container's 1 GiB memory limit.
// A body counts from before it is read, by its declared length (maxResentBody when it has none), until its request has
// gone to the host or is answered, so stalled bodies pin no more than this, plus the first body of each sandbox that
// holds none (keptBudget.take), and with a SQL check's body its dry run's copy and answer.
// Past it a body streams, and a body a GraphQL, SQL or LFS check must read, or a SQL check's dry-run copy or answer, is
// refused.
const maxKeptBodies = 64 << 20

// maxSandboxKeptBodies is how much of maxKeptBodies the bodies of one sandbox may hold, 8 MiB. It is 32 KiB for each
// of the maxTunnels tunnels a sandbox may open, three times the body of a git-lfs batch of 100 objects (about 10 KiB,
// see maxLFSBody), so a sandbox whose every tunnel sends such a body at once still fits. It takes eight sandboxes to
// fill maxKeptBodies, so one sandbox cannot take the room the checks of the others need.
const maxSandboxKeptBodies = maxKeptBodies / 8

// maxResentBody is the most of a request's body the proxy keeps to send it again, 1 MiB: what it already holds of
// one request's body to read it (maxGraphQLBody, maxLFSBody, maxQueryBody; AI-2033). A larger body streams to the
// host as it comes.
const maxResentBody = 1 << 20

// resendable keeps r's body in memory with a GetBody, so Go's transport can send the request again after an HTTP/2
// GOAWAY; without one the sandbox gets a 502.
// The body is kept only when it is at most maxResentBody, arrives whole, has no GetBody yet, and owner's share and the
// whole budget have room.
// The returned func gives the share back, and the caller runs it on every path.
func (p *Proxy) resendable(r *http.Request, owner string) (release func()) {
	release = func() {}
	if r.GetBody != nil {
		return release
	}
	reserve := share(r)
	if reserve > maxResentBody {
		return release
	}
	release, full := p.bodies.take(owner, reserve)
	if full != roomLeft {
		return release
	}
	// Reading the body to its end fills r.Trailer, and no trailer the proxy did not check may reach the host.
	checked := r.Trailer.Clone()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxResentBody+1))
	r.Trailer = checked
	if err != nil || len(body) > maxResentBody {
		r.Body = &rest{reader: io.MultiReader(bytes.NewReader(body), r.Body), body: r.Body, release: release}
		return release
	}
	keep(r, body, release)
	return release
}

// share is what r's body may take of the budget before it is read: its declared length, or maxResentBody, the most
// kept, when it has none.
func share(r *http.Request) int64 {
	if r.ContentLength >= 0 {
		return r.ContentLength
	}
	return maxResentBody
}

// checkShare is what r's body takes of the budget while a GraphQL, SQL or LFS check reads it: its share, and no more
// than maxResentBody, since a check reads no more than that and refuses a larger body.
func checkShare(r *http.Request) int64 {
	return min(share(r), maxResentBody)
}

// errGivenBack answers a GetBody that comes after the kept body was given back. No transport asks for one once its
// round trip has returned.
var errGivenBack = errors.New("egress: the kept request body was given back after the request went to the host")

// keptBody is a request body held in memory so the transport can send it again (GetBody). Once the request has gone
// to the host, it drops the bytes and runs release, which gives back the budget share, so a sandbox that reads a long
// answer slowly does not hold them while the answer streams. The request has gone to the host when its round trip
// has returned, so no retry asks for the bytes again, and the transport has closed every copy it got from GetBody.
type keptBody struct {
	mu      sync.Mutex
	bytes   []byte
	release func()
	open    int
	// sent is true once the round trip has returned; given is true once the bytes are dropped.
	sent, given bool
}

// keep sets body, which was read whole from r, as r's body and as what r's GetBody hands out again. release, when not
// nil, runs once the request has gone to the host.
func keep(r *http.Request, body []byte, release func()) {
	kept := &keptBody{bytes: body, release: release}
	r.Body, _ = kept.copy()
	r.GetBody = kept.copy
}

func (k *keptBody) copy() (io.ReadCloser, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.given {
		return nil, errGivenBack
	}
	k.open++
	return &keptCopy{kept: k, reader: bytes.NewReader(k.bytes)}, nil
}

// roundTripped marks the request's round trip as returned.
func (k *keptBody) roundTripped() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sent = true
	k.giveBack()
}

// giveBack drops the bytes once the round trip returned and no copy is open. The caller holds mu.
func (k *keptBody) giveBack() {
	if !k.sent || k.open > 0 {
		return
	}
	k.bytes, k.given = nil, true
	if k.release != nil {
		k.release()
	}
}

// keptCopy is one read of a keptBody. Close drops its reader, so the request no longer holds the bytes, though the
// handler and the transport may hold the request until the answer ends.
type keptCopy struct {
	kept   *keptBody
	reader *bytes.Reader
}

func (c *keptCopy) Read(p []byte) (int, error) {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	if c.reader == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return c.reader.Read(p)
}

func (c *keptCopy) Close() error {
	c.kept.mu.Lock()
	defer c.kept.mu.Unlock()
	if c.reader == nil {
		return nil
	}
	c.reader = nil
	c.kept.open--
	c.kept.giveBack()
	return nil
}

// givesKeptBack is a transport that tells a kept body when its round trip returns. ReverseProxy passes the request's
// own body to the transport, so the body here is the keptCopy that keep made.
type givesKeptBack struct {
	next http.RoundTripper
}

func (s givesKeptBack) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := s.next.RoundTrip(request)
	if kept, ok := request.Body.(*keptCopy); ok {
		kept.kept.roundTripped()
	}
	return response, err
}

// room says whether the budget of kept bodies had room for a body, and if not, which part of it had none.
type room int

const (
	roomLeft room = iota
	// noSandboxRoom is a body, or a SQL check's dry-run copy or answer, past what its sandbox's bodies may hold
	// (maxSandboxKeptBodies).
	noSandboxRoom
	// noRouterRoom is the same past what every sandbox's bodies may hold together (maxKeptBodies).
	noRouterRoom
)

// keptBudget is how much request body the proxy holds in memory: every sandbox's bodies hold at most max together,
// except the first body of a sandbox that holds none (see take), and one sandbox's at most perSandbox. A sandbox is keyed as sandboxTunnels keys it (Record.owner).
type keptBudget struct {
	max, perSandbox int64
	mu              sync.Mutex
	held            int64
	// bySandbox is the bytes each sandbox's bodies hold. A sandbox that holds none has no entry.
	bySandbox map[string]int64
}

func newKeptBudget(max, perSandbox int64) *keptBudget {
	return &keptBudget{max: max, perSandbox: perSandbox, bySandbox: map[string]int64{}}
}

// take reserves n bytes for a body of owner's, and returns the func that gives them back, once however many times it
// runs. When either owner's share or the whole budget has no room, it reserves nothing and says which. The whole
// budget refuses only a sandbox that holds some of it already: a sandbox that holds nothing always gets its first
// body, so other sandboxes' bodies cannot shut it out. The bodies held at once are therefore at most max plus one
// body for each sandbox, and with a SQL check's body its dry-run copy and answer (reserve).
func (b *keptBudget) take(owner string, n int64) (release func(), full room) {
	if full := b.reserve(owner, 0, n); full != roomLeft {
		return func() {}, full
	}
	var once sync.Once
	return func() { once.Do(func() { b.giveBack(owner, n) }) }, roomLeft
}

// reserve adds n bytes to owner's, for a request that holds own bytes of owner's share already, or says which part of
// the budget has no room. When own is all that owner holds, the request is still its sandbox's first body, so the
// whole budget does not refuse it. The caller gives the bytes back with giveBack.
func (b *keptBudget) reserve(owner string, own, n int64) room {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.bySandbox[owner]+n > b.perSandbox:
		return noSandboxRoom
	case b.held+n > b.max && b.bySandbox[owner] > own:
		return noRouterRoom
	}
	b.held += n
	b.bySandbox[owner] += n
	return roomLeft
}

func (b *keptBudget) giveBack(owner string, n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held -= n
	if b.bySandbox[owner] -= n; b.bySandbox[owner] <= 0 {
		delete(b.bySandbox, owner)
	}
}

// taken is the bytes every sandbox's bodies hold now.
func (b *keptBudget) taken() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.held
}

// rest is a body whose first bytes were read already: they come first, then the rest of the body it closes. It has no
// GetBody, so no transport sends it again: once the transport has closed it, the request has gone to the host, and
// Close drops the first bytes and gives back the budget share, while the answer may still be streaming.
type rest struct {
	mu      sync.Mutex
	reader  io.Reader
	body    io.Closer
	release func()
}

func (r *rest) Read(p []byte) (int, error) {
	r.mu.Lock()
	reader := r.reader
	r.mu.Unlock()
	if reader == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return reader.Read(p)
}

func (r *rest) Close() error {
	r.mu.Lock()
	r.reader = nil
	r.mu.Unlock()
	r.release()
	return r.body.Close()
}
