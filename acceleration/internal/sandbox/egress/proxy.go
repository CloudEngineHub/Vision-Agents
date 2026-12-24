// Package egress is the router's egress proxy for code in a sandbox: the sandbox holds a
// placeholder, and the proxy puts the connection's token in its place on the way out, only
// in the Authorization header of a request to one of the grant's hosts. The token never
// enters the sandbox. A host of the config's allowed domains gets the sandbox's bytes as they
// are.
package egress

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpguts"

	publicegress "github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

const (
	// handshakeTimeout bounds a sandbox's TLS handshake and each request's headers in a
	// tunnel: http.DefaultTransport's TLSHandshakeTimeout (net/http/transport.go).
	handshakeTimeout = 10 * time.Second
	// keepAliveTimeout closes a connection to the proxy, or to a grant's tunnel, that sends no
	// next request, and a tunnel to an allowed domain that has carried no byte for it. It
	// outlasts the idle limit of every client in the sandbox that pools one, so the client
	// closes it first: a server that closes it as the client reuses it fails a request the
	// client may not replay, such as a POST read in Go (net/http/transport.go,
	// shouldRetryRequest). The longest is libcurl's (curl, git), 118 s
	// (https://curl.se/libcurl/c/CURLOPT_MAXAGE_CONN.html), and 4 min is twice it. Go's
	// http.DefaultTransport keeps 90 s (net/http/transport.go, IdleConnTimeout), httpx 5 s
	// (httpx/_config.py, Limits) and Node's undici 4 s (lib/dispatcher/client.js,
	// keepAliveTimeout). urllib3 (requests) keeps a connection with no limit and checks that it
	// is open before it reuses it (urllib3/connectionpool.py, _get_conn): no server value
	// removes that race, and a longer one makes it rarer.
	keepAliveTimeout = 4 * time.Minute
	// headerTimeout ends a request whose host sends no response header in time: nginx's
	// proxy_read_timeout default
	// (https://nginx.org/en/docs/http/ngx_http_proxy_module.html#proxy_read_timeout).
	headerTimeout = 60 * time.Second
	// bodyTimeout cuts off a request body in a grant's tunnel when a read of it waits this long for a byte: nginx's
	// client_body_timeout default, which times the wait between two reads, not the whole body, and answers 408
	// (https://nginx.org/en/docs/http/ngx_http_core_module.html#client_body_timeout). A body whose bytes keep coming
	// keeps going, however long it takes.
	bodyTimeout = 60 * time.Second
	// bodyRate and bodyGrace cut off a request body in a grant's tunnel that arrives slower than 240 bytes a second
	// once its first 5 s have passed, even when each of its bytes comes within bodyTimeout. These are the defaults of
	// Kestrel's MinRequestBodyDataRate
	// (https://learn.microsoft.com/en-us/dotnet/api/microsoft.aspnetcore.server.kestrel.core.kestrelserverlimits.minrequestbodydatarate).
	// Kestrel gives the grace so that a body can start slowly under TCP slow start, and it also answers 408. A body
	// that sends faster than the rate saves the extra time for a later pause, up to bodyTimeout, so a short pause in a
	// steady upload is not cut, and a body that once ran fast cannot trickle for long after it.
	bodyRate  = 240
	bodyGrace = 5 * time.Second
	// sendTimeout closes a grant's tunnel when a write of the answer waits this long with the sandbox taking none of its
	// bytes: nginx's send_timeout default, which closes the connection when the client takes nothing for that long, not
	// when the whole answer takes longer (https://nginx.org/en/docs/http/ngx_http_core_module.html#send_timeout). A
	// reader that frees space only in large steps (a TLS client, some TCP stacks) can be cut sooner, even while it
	// reads, since the write sees progress only when space opens.
	sendTimeout = 60 * time.Second
	// leafValidity is how long a host's certificate is valid for the handshake it is minted
	// for; an hour each side leaves room for a sandbox clock that is off by that much. A kept
	// certificate is served up to leafValidity/2 later, so it is dated leafValidity/2 longer
	// (sign), and a client's clock may still be off by an hour.
	leafValidity = time.Hour
	// maxLeaves caps the certificates kept. A wildcard grant lets a sandbox name any host under
	// a domain, so the hosts are not bounded by the grants. A DER certificate here is under
	// 1 KiB (P-256 key and CA signature), so the cap holds under 1 MiB. Once it is full, a
	// sandbox that keeps fewer takes the place of the oldest certificate of the one that keeps
	// the most (leaves.room); the one that keeps the most gets a host's certificate signed for
	// the handshake alone, as it was before the cache.
	maxLeaves = 1024
	// authenticate is the challenge a 407 must carry (RFC 9110 section 15.5.8), for the
	// Basic credential a proxy URL's userinfo sends (RFC 7617).
	authenticate = `Basic realm="sandbox egress"`
	// httpsPort is the one port a tunnel may open: HTTPS's (RFC 9110 section 4.2.2).
	httpsPort = "443"
)

// Options configure a Proxy.
type Options struct {
	Store  *Store
	Tokens Tokens
	// CACert and CAKey are the PEM certificate and key of the CA each granted host's
	// certificate is signed with: the CA the sandbox trusts.
	CACert, CAKey []byte
	// Transport sends a request on to its host. Nil is internal/egress's, which dials public
	// addresses only and verifies the host with the system's roots.
	Transport http.RoundTripper
	// Dial opens a tunnel to an allowed domain. Nil is internal/egress's DialPublic, which dials
	// public addresses only.
	Dial   func(ctx context.Context, network, address string) (net.Conn, error)
	Logger *slog.Logger
	// HandshakeTimeout, KeepAliveTimeout, HeaderTimeout, DryRunTimeout, BodyTimeout, BodyGrace and SendTimeout replace
	// handshakeTimeout, keepAliveTimeout, headerTimeout, dryRunTimeout, bodyTimeout, bodyGrace and sendTimeout when
	// set, for tests.
	HandshakeTimeout, KeepAliveTimeout, HeaderTimeout, DryRunTimeout, BodyTimeout, BodyGrace, SendTimeout time.Duration
	// BodyRate replaces bodyRate, in bytes a second, when set, for tests.
	BodyRate int
	// Now replaces time.Now when set, for tests: it dates a certificate and tells when a kept
	// one is renewed.
	Now func() time.Time
	// KeptBodies and SandboxKeptBodies replace maxKeptBodies and maxSandboxKeptBodies when set, for tests.
	KeptBodies, SandboxKeptBodies int64
	// MaxTunnels replaces maxTunnels when set, for tests.
	MaxTunnels int
	// MaxLeaves replaces maxLeaves when set, for tests.
	MaxLeaves int
}

// Proxy is an HTTP proxy that takes CONNECT only.
type Proxy struct {
	store     *Store
	tokens    Tokens
	ca        *x509.Certificate
	caKey     crypto.Signer
	leafKey   *ecdsa.PrivateKey
	transport http.RoundTripper
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
	logger    *slog.Logger

	handshakeTimeout, keepAliveTimeout, dryRunTimeout, bodyTimeout, bodyGrace, sendTimeout time.Duration
	// bodyRate is the bytes a second a request body in a grant's tunnel must keep up once bodyGrace has passed.
	bodyRate int

	now func() time.Time
	// bodies is the budget of request bodies held in memory: those kept to send again (resendable) and those a GraphQL,
	// SQL or LFS check reads.
	bodies *keptBudget
	// leaves holds each host's certificate until it is half of leafValidity old, so a handshake
	// costs no CA signature (P-256 about 66 us, RSA-4096 about 4.5 ms) once a host has one.
	leaves leaves
	// tunnels are each sandbox's open tunnels, up to maxTunnels.
	tunnels sandboxTunnels
}

// leaves are the kept certificates, each counted to the sandbox whose handshake kept it, so one
// sandbox's hosts never take the room of another's that keeps fewer.
type leaves struct {
	max    int
	mu     sync.Mutex
	byHost map[string]keptLeaf
	// owned is how many certificates each sandbox keeps, keyed as sandboxTunnels keys its count
	// (Record.owner). The key "" is the listener's. A sandbox that keeps none has no entry.
	owned map[string]int
}

type keptLeaf struct {
	certificate tls.Certificate
	// renewAt is when the certificate is signed anew: leafValidity/2 after it was dated, so a
	// client still has half of leafValidity left on it.
	renewAt time.Time
	// owner is the key (Record.owner) of the sandbox whose handshake kept this certificate.
	owner string
}

func New(options Options) (*Proxy, error) {
	pair, err := tls.X509KeyPair(options.CACert, options.CAKey)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("egress: the proxy's CA certificate and key: %w", err))
	}
	caKey, signer := pair.PrivateKey.(crypto.Signer)
	if !pair.Leaf.IsCA || !signer {
		return nil, stack.Wrap(errors.New("egress: the proxy's CA certificate is not a CA's, or its key cannot sign"))
	}
	// One key for every host's certificate: it never leaves the process.
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	transport := options.Transport
	if transport == nil {
		// Unpooled: a POST must not ride a connection the origin is closing. Go never sends one twice on HTTP/1.1,
		// even when resendable gave its body a GetBody.
		transport = publicegress.NewUnpooledClient(0, nil).Transport
	}
	dial := options.Dial
	if dial == nil {
		dial = publicegress.DialPublic
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Proxy{store: options.Store, tokens: options.Tokens, ca: pair.Leaf, caKey: caKey, leafKey: leafKey,
		transport: outbound{next: transport, headerTimeout: cmp.Or(options.HeaderTimeout, headerTimeout)}, dial: dial, logger: options.Logger,
		handshakeTimeout: cmp.Or(options.HandshakeTimeout, handshakeTimeout),
		keepAliveTimeout: cmp.Or(options.KeepAliveTimeout, keepAliveTimeout),
		dryRunTimeout:    cmp.Or(options.DryRunTimeout, dryRunTimeout), now: now,
		bodies:      newKeptBudget(cmp.Or(options.KeptBodies, maxKeptBodies), cmp.Or(options.SandboxKeptBodies, maxSandboxKeptBodies)),
		leaves:      leaves{max: cmp.Or(options.MaxLeaves, maxLeaves), byHost: map[string]keptLeaf{}, owned: map[string]int{}},
		tunnels:     sandboxTunnels{max: cmp.Or(options.MaxTunnels, maxTunnels), open: map[string]int{}},
		bodyTimeout: cmp.Or(options.BodyTimeout, bodyTimeout), sendTimeout: cmp.Or(options.SendTimeout, sendTimeout),
		bodyGrace: cmp.Or(options.BodyGrace, bodyGrace), bodyRate: cmp.Or(options.BodyRate, bodyRate)}, nil
}

// ServeHTTP opens a tunnel to port 443 of a host the sandbox's grants or allowed domains cover,
// and nothing else: a request that is not CONNECT, a sandbox without a valid proxy credential,
// an IP literal, a host outside both or another port is refused. A host both cover is a grant's.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		w.Header().Set("Allow", http.MethodConnect)
		refuse(w, otherHost, r.Method, decisionDeniedRequest, http.StatusMethodNotAllowed, "egress: only CONNECT is proxied")
		return
	}
	credential := proxyCredential(r.Header.Get("Proxy-Authorization"))
	record, found, err := p.lookup(r.Context(), credential)
	if err != nil {
		p.logger.Warn("the sandbox egress proxy could not read a sandbox's grants", "error", err)
		refuse(w, otherHost, r.Method, decisionError, http.StatusServiceUnavailable, "egress: the sandbox's grants cannot be read just now")
		return
	}
	if !found {
		w.Header().Set("Proxy-Authenticate", authenticate)
		refuse(w, otherHost, r.Method, decisionDeniedAuth, http.StatusProxyAuthRequired, "egress: no such sandbox")
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		refuse(w, otherHost, r.Method, decisionDeniedRequest, http.StatusBadRequest, "egress: CONNECT takes a host and a port")
		return
	}
	// A name with a trailing dot is the name without it: matching and dialing take the same host.
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	// A grant names hosts, never addresses, so an address cannot be told apart from another
	// host's (core.SandboxRule). A * is no host's name: a wildcard grant would match it, and
	// its certificate would be one for every name under the domain.
	granted := record.granted(host)
	label := record.hostLabel(host)
	if host == "" || net.ParseIP(host) != nil || strings.Contains(host, "*") || !granted && !record.allowed(host) {
		p.logger.Warn("the sandbox egress proxy refused a host", "session", record.Session, "host", host)
		refuse(w, label, r.Method, decisionDeniedHost, http.StatusForbidden, "egress: the sandbox has no grant for this host")
		return
	}
	// A grant is for a host's HTTPS API; another port is another service on it.
	if port != httpsPort {
		p.logger.Warn("the sandbox egress proxy refused a port", "session", record.Session, "host", host, "port", port)
		refuse(w, label, r.Method, decisionDeniedHost, http.StatusForbidden, "egress: only port 443 is proxied")
		return
	}
	// Every sandbox on the router shares its file descriptors, so each holds at most max tunnels:
	// a CONNECT past it is refused before anything is dialed or taken over. The count is the
	// sandbox's, so its runs share it: a tunnel an earlier run left open still counts.
	owner := record.owner(credential)
	if !p.tunnels.hold(owner) {
		p.logger.Warn("the sandbox egress proxy refused a tunnel past the sandbox's limit", "session", record.Session,
			"host", host, "limit", p.tunnels.max)
		refuse(w, label, r.Method, decisionDeniedTunnels, http.StatusTooManyRequests,
			fmt.Sprintf("egress: too many open tunnels: the sandbox holds %d, the most it may; close one and try again", p.tunnels.max))
		return
	}
	if !granted {
		p.passthrough(w, r, owner, record.Session, host)
		return
	}
	hijacked, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.tunnels.release(owner)
		refuse(w, label, r.Method, decisionError, http.StatusInternalServerError, "egress: the connection cannot be taken over")
		return
	}
	conn := p.tunnels.held(hijacked, owner)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	// The listener's send deadline stays on: the tunnel's TLS runs over this connection, and the deadline times what
	// the listener's own TLS writes under it.
	early, _ := buffered.Reader.Peek(buffered.Reader.Buffered())
	p.tunnel(&readFirst{Conn: conn, first: bytes.NewReader(early)},
		tunnel{credential: credential, owner: owner, host: host, label: label, session: record.Session})
}

// passthrough tunnels the sandbox's bytes to port 443 of host, an allowed domain, as they are:
// no certificate of the router's, no token, nothing read or logged. A host that resolves to a
// non-public address is not dialed (502). The tunnel is one of owner's, which ServeHTTP held.
func (p *Proxy) passthrough(w http.ResponseWriter, r *http.Request, owner, session, host string) {
	upstream, err := p.dial(r.Context(), "tcp", net.JoinHostPort(host, httpsPort))
	if err != nil {
		p.tunnels.release(owner)
		// A dial's error holds no byte the host sent.
		p.logger.Warn("the sandbox egress proxy could not reach an allowed host", "session", session, "host", host, "error", err)
		refuse(w, otherHost, http.MethodConnect, decisionBlind, http.StatusBadGateway, "egress: the host cannot be reached")
		return
	}
	hijacked, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.tunnels.release(owner)
		_ = upstream.Close()
		refuse(w, otherHost, http.MethodConnect, decisionError, http.StatusInternalServerError, "egress: the connection cannot be taken over")
		return
	}
	conn := p.tunnels.held(hijacked, owner)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		_ = conn.Close()
		_ = upstream.Close()
		return
	}
	untime(hijacked)
	count(otherHost, http.MethodConnect, decisionBlind, http.StatusOK)
	tunnelsOpen.Inc()
	defer tunnelsOpen.Dec()
	early, _ := buffered.Reader.Peek(buffered.Reader.Buffered())
	// The tunnel's idle clock starts when the proxy reads a byte, before the sandbox's client has
	// it, so its limit must outlast the client's pooling one as a kept connection's does: a
	// client that pools the connection reaches its own limit first (AI-2346).
	idle := &idleTunnel{timeout: p.keepAliveTimeout, ends: [2]net.Conn{conn, upstream}}
	idle.touch()
	sandbox := idle.watch(conn)
	remote := idle.watch(upstream)
	// Either side ending, or the tunnel going idle, ends it: closing both stops the other copy.
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(remote, &readFirst{Conn: sandbox, first: bytes.NewReader(early)})
		done <- struct{}{}
	}()
	go func() { _, _ = io.Copy(sandbox, remote); done <- struct{}{} }()
	<-done
	_ = conn.Close()
	_ = upstream.Close()
}

// KeepAliveTimeout is how long a connection to the proxy may sit with no request before the
// server closes it. A grant's tunnel gets the same limit, and so does a tunnel to an allowed domain
// that carries no byte.
func (p *Proxy) KeepAliveTimeout() time.Duration {
	return p.keepAliveTimeout
}

// BodyTimeout is how long a request body may take to arrive before the proxy stops waiting for it. The
// router's listener allows it as a deadline on the whole drain of a request it refuses; a grant's
// tunnel allows it for each wait on a read.
func (p *Proxy) BodyTimeout() time.Duration {
	return p.bodyTimeout
}

// idleTunnel is the idle deadline of a blind tunnel's two ends. Each byte either end sends moves
// the deadline of both, so a tunnel with a transfer in one direction and silence in the other
// lives on, and a copy stuck writing to a peer that reads nothing fails at the deadline too.
type idleTunnel struct {
	timeout time.Duration
	ends    [2]net.Conn
}

// touch gives both ends timeout from now to send a byte.
func (i *idleTunnel) touch() {
	deadline := time.Now().Add(i.timeout)
	for _, end := range i.ends {
		_ = end.SetDeadline(deadline)
	}
}

// watch is conn with each read a touch. Only Read and Write are on it, so io.Copy cannot hand
// the bytes to the kernel and skip the touch.
func (i *idleTunnel) watch(conn net.Conn) net.Conn {
	return &watched{Conn: conn, tunnel: i}
}

// watched is a tunnel end whose reads keep the tunnel's deadline.
type watched struct {
	net.Conn
	tunnel *idleTunnel
}

func (c *watched) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.tunnel.touch()
	}
	return n, err
}

// tunnel is one CONNECT: the run's credential, its Record's owner, the host it asked for, the
// host's label in the metrics and the session its record names, for the log.
type tunnel struct {
	credential, owner, host, label, session string
}

// tunnel serves conn as host with a certificate the CA signs, and sends each request in it
// on through the proxy's transport.
func (p *Proxy) tunnel(conn net.Conn, t tunnel) {
	leaf, err := p.leaf(t.host, t.owner)
	if err != nil {
		p.logger.Warn("the sandbox egress proxy could not sign a host's certificate", "host", t.host, "error", err)
		_ = conn.Close()
		return
	}
	// Each write to the sandbox waits sendTimeout at most. The deadline sits below TLS so that it also times what the
	// server writes outside the handler, such as the answer's last bytes after the handler returns.
	conn = &sendDeadline{Conn: conn, timeout: p.sendTimeout, stalled: func() {
		p.logger.Warn("the sandbox egress proxy closed a tunnel whose answer the sandbox stopped reading",
			"session", t.session, "host", t.host, "timeout", p.sendTimeout)
	}}
	server := &http.Server{
		Handler:           p.inner(t),
		ReadHeaderTimeout: p.handshakeTimeout,
		IdleTimeout:       p.keepAliveTimeout,
		// What it logs is the sandbox's side of the tunnel, a failed handshake or a panic in
		// inner.
		ErrorLog: slog.NewLogLogger(p.logger.Handler(), slog.LevelInfo),
		// Serve returns once the connection is taken, so the connection's own states tell
		// how long the tunnel is open.
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				tunnelsOpen.Inc()
			case http.StateClosed:
				tunnelsOpen.Dec()
			}
		},
	}
	// HTTP/1.1 only: the server here serves no HTTP/2, so a sandbox offering h2 is held to
	// HTTP/1.1 rather than refused.
	tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{leaf}, NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12})
	// Serve returns once the one connection is taken; the server goes on serving it.
	_ = server.Serve(&single{conn: tlsConn})
}

// inner forwards one request in t's tunnel: a GET or a HEAD, or one a grant's reads list (to a
// GraphQL read, with queries alone; to a SQL read, one SELECT, as the host's dry run of it
// says; to an LFS read, a download). It reads the grants for each request, again after its body, after its token and
// after a dry run, and before the last bytes of a body it streams, so a request sent after Delete reaches no host
// whole.
func (p *Proxy) inner(t tunnel) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Every read of the body, by a check, resendable or the forward, waits bodyTimeout at most for a byte, and less
		// once the body has fallen behind bodyRate.
		body := p.timeBody(w, r)
		defer body.stop()
		host := strings.ToLower(r.Host)
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		// Host decides which site of the address gets the request; one other than the
		// tunnel's could be another tenant's (domain fronting).
		if host != t.host {
			refuseRequest(w, r, t.label, decisionDeniedHost, http.StatusMisdirectedRequest, "egress: Host is not the host the tunnel was opened to")
			return
		}
		// An upgraded connection's bytes would pass without the response rewrite.
		if r.Header.Get("Upgrade") != "" {
			refuseRequest(w, r, t.label, decisionDeniedRequest, http.StatusNotImplemented, "egress: protocol upgrades are not proxied")
			return
		}
		record, ok := p.stillGranted(w, r, t, host)
		if !ok {
			return
		}
		logger := p.logger.With("session", record.Session, "host", host)
		// Code in the sandbox reads a granted host; it writes through the connector's tools, which
		// a binding can make ask the user first. The answer tells the model so.
		reads, graphQL, sql, lfs := record.reads(host, r.Method, r.URL)
		unlisted, said := !reads && lfsAPI(r.URL.Path), logger
		if name := overrider(r.Header); name != "" {
			reads, logger = false, logger.With("why", "a method override header: "+name)
		}
		// A check holds the body in memory while it reads it, so the body takes its share of the budget first. The
		// check hands the share on with the body, and it goes back once the request has gone to the host or is
		// answered.
		checked := func() {}
		if graphQL || lfs || (sql && reads) {
			var full room
			if checked, full = p.bodies.take(t.owner, checkShare(r)); full != roomLeft {
				p.refuseBody(w, r, t, logger, full)
				return
			}
		}
		defer checked()
		if graphQL {
			// Its error names the check alone, never the body's bytes.
			if err := onlyQueries(r, checked); err != nil {
				reads, logger = false, logger.With("why", err.Error())
			}
		}
		if lfs {
			if err := onlyDownloads(r, checked); err != nil {
				reads, logger = false, logger.With("why", err.Error())
			}
		}
		var query map[string]json.RawMessage
		var why error
		if sql && reads {
			if query, why = onlyOneQuery(r, checked); why != nil {
				reads, logger = false, logger.With("why", why.Error())
			}
		}
		// A body read to its end fills r.Trailer, which ReverseProxy sends on with the rest, so
		// the trailer is checked after every body read (GraphQL's, a SQL read's and an LFS
		// read's), before the dry run.
		if name := overrider(r.Trailer); name != "" {
			reads, logger = false, logger.With("why", "a method override trailer: "+name)
		}
		// A check that read a body which stopped arriving checked it as far as it came: the answer is the 408.
		if p.cutOff(w, r, t, logger, body, false) {
			return
		}
		// A refusal logs one why: the LFS one only when no check above gave its own.
		if unlisted && logger == said {
			logger = logger.With("why", "a Git LFS request that no read lists")
		}
		if !reads {
			p.refuseWrite(w, r, t, logger, record.readsSQL(host), why)
			return
		}
		// A host's GOAWAY can leave the request unprocessed; a body kept in memory lets Go send it again.
		release := p.resendable(r, t.owner)
		defer release()
		if p.cutOff(w, r, t, logger, body, false) {
			return
		}
		// A body can end long after its headers came, even after its run ended, so the grants are read again before the
		// dry run or the token. A request with no body needs no second read. A cancelled request (a body cut short, a
		// sandbox gone) skips it too: the read would fail, and the forward fails without reaching the host.
		if r.ContentLength != 0 && r.Context().Err() == nil {
			if record, ok = p.stillGranted(w, r, t, host); !ok {
				return
			}
		}
		grant, form, placed := record.placed(host, r.Header.Get("Authorization"))
		// A body that is not kept goes to the host as it comes, so its run can end before it does. Its last bytes wait
		// for one more read of the grants (gateEnd), which checks what the other reads check.
		var gate *endGate
		if r.GetBody == nil && r.ContentLength != 0 {
			var placedGrant *Grant
			if placed {
				placedGrant = &grant
			}
			gate = p.gateEnd(r, t, host, placedGrant)
		}
		forward := &httputil.ReverseProxy{
			Rewrite:   func(pr *httputil.ProxyRequest) { p.toHost(pr, t) },
			Transport: givesKeptBack{next: timed{next: p.transport, host: t.label}},
			// It logs a body lost mid-copy, whose error may quote the host's bytes: a
			// malformed trailer line that echoes the token.
			ErrorLog: log.New(fixedLine{logger: logger, message: "the sandbox egress proxy lost a host's response mid-body"}, "", 0),
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				// A body that stopped arriving as it streamed to the host is the sandbox's: a 408, not the host's 502.
				if p.cutOff(w, r, t, logger, body, true) {
					return
				}
				if gate.refused(w, r, logger) {
					return
				}
				failed(logger, err)
				w.WriteHeader(http.StatusBadGateway)
			},
		}
		if !placed {
			if err := p.selectsOrRefuse(w, r, t, logger, query, r.Header.Get("Authorization"), nil, nil); err != nil {
				return
			}
			sent, done := counted(w, t.label, r.Method, decisionGrantedNoToken)
			defer done()
			// The tunnel's server answers Expect: 100-continue itself on the body's first read, for a request with
			// a body (expectContinueReader, net/http server.go, go1.27.4). A read of no bytes has it write that 100
			// Continue here, before the request is forwarded, and the host's 100 is then a second one. Any other
			// request gets the host's 100. A read that fails fails the same way on the forward's first read.
			var to http.ResponseWriter = sent
			if r.ContentLength != 0 && httpguts.HeaderValuesContainsToken(r.Header["Expect"], "100-continue") {
				_, _ = r.Body.Read(nil)
				to = ownContinue{sent}
			}
			forward.ServeHTTP(to, r)
			return
		}
		token, err := p.token(r.Context(), grant)
		if err != nil {
			// A provider's refresh error may quote its answer (resolver.statusAfter wraps it),
			// so only its class is logged.
			logger.Warn("the sandbox egress proxy has no token for a grant", "binding", grant.Binding, "class", errorClass(err))
			status := http.StatusBadGateway
			if errors.Is(err, sandbox.ErrNoCredential) {
				status = http.StatusUnauthorized
			}
			refuseRequest(w, r, t.label, decisionError, status, "egress: the connection gives no token: "+grant.Binding)
			return
		}
		// The connection can take a while to give the token, such as when it refreshes it, so the grants are read again
		// once it has, before a SQL request's dry run carries it too. The token goes on only while the record read now
		// still places the grant it was resolved for. A cancelled request skips the read, as after the body.
		if r.Context().Err() == nil && !p.stillPlaces(w, r, t, host, &grant) {
			return
		}
		pairs := echoes(token, grant.Placeholder)
		if form.basic {
			pairs = append(pairs, form.credential(token), form.credential(grant.Placeholder))
		}
		// An echo of the whole Authorization value in base64 holds the token at another
		// alignment than the token's own base64.
		pairs = append(pairs, wholeInBase64(form.scheme+" "+form.credential(token), form.scheme+" "+form.credential(grant.Placeholder))...)
		if err := p.selectsOrRefuse(w, r, t, logger, query, form.scheme+" "+form.credential(token), pairs, &grant); err != nil {
			return
		}
		sent, done := counted(w, t.label, r.Method, decisionToken)
		defer done()
		forward.Rewrite = func(pr *httputil.ProxyRequest) {
			p.toHost(pr, t)
			pr.Out.Header.Set("Authorization", form.scheme+" "+form.credential(token))
			// An Accept-Encoding the request sets keeps the transport from asking for gzip and
			// decompressing it: the transport decodes the first of two Content-Encoding lines
			// and drops both, leaving encoded nothing to see (net/http Transport.DisableCompression).
			pr.Out.Header.Set("Accept-Encoding", "identity")
			// A connection reused after a host sent more than its response logs those bytes,
			// an echo of the token, to the process's log ("Unsolicited response received on
			// idle HTTP channel", net/http transport.go).
			pr.Out.Close = true
			// A range of an echo is a piece of the token no rewrite recognises.
			pr.Out.Header.Del("Range")
			pr.Out.Header.Del("If-Range")
		}
		forward.ModifyResponse = func(response *http.Response) error {
			// An encoding the transport did not undo hides the token from the rewrite, and
			// the sandbox decodes it.
			if encoded(response.Header) {
				return errEncoded
			}
			replacer := strings.NewReplacer(pairs...)
			for _, values := range response.Header {
				for i, value := range values {
					values[i] = replacer.Replace(value)
				}
			}
			// The transport fills Trailer in at the body's end, after this rewrite, and
			// ReverseProxy sends it on, so it is dropped: Trailer here, the rest on Close.
			response.Trailer = nil
			response.Body = &trailerless{ReadCloser: newRewriting(response.Body, pairs...), response: response}
			response.ContentLength = -1
			response.Header.Del("Content-Length")
			logger.Info("a sandbox request carried a connection's token", "binding", grant.Binding, "status", response.StatusCode)
			return nil
		}
		// ReverseProxy sends a 1xx's headers on before ModifyResponse sees any.
		forward.ServeHTTP(finalOnly{sent}, r)
	}
}

// stillGranted reads t's record from the store again and checks that it grants host. If the store cannot be read or
// the record does not grant host, it answers the request and returns false.
func (p *Proxy) stillGranted(w http.ResponseWriter, r *http.Request, t tunnel, host string) (Record, bool) {
	record, _, err := p.lookup(r.Context(), t.credential)
	if err != nil {
		p.logger.Warn("the sandbox egress proxy could not read a sandbox's grants", "error", err)
		refuseRequest(w, r, t.label, decisionError, http.StatusServiceUnavailable, grantsUnreadable)
		return Record{}, false
	}
	// No record, after Delete or expiry, grants nothing.
	if !record.granted(host) {
		refuseRequest(w, r, t.label, decisionDeniedHost, http.StatusForbidden, grantEnded)
		return Record{}, false
	}
	return record, true
}

const (
	// grantEnded and grantsUnreadable are the answers to a request in a tunnel whose run's grants, read again, are gone
	// or cannot be read.
	grantEnded       = "egress: the sandbox's grant for this host has ended"
	grantsUnreadable = "egress: the sandbox's grants cannot be read just now"
)

// stillPlaces is stillGranted, and when grant is not nil, a check that the record read now still places a grant with
// its connection, binding and scheme for the request's Authorization: the token resolved for grant goes on only then.
// Otherwise it answers the request 403 and returns false.
func (p *Proxy) stillPlaces(w http.ResponseWriter, r *http.Request, t tunnel, host string, grant *Grant) bool {
	record, ok := p.stillGranted(w, r, t, host)
	if !ok {
		return false
	}
	if !record.places(host, r.Header.Get("Authorization"), grant) {
		refuseRequest(w, r, t.label, decisionDeniedHost, http.StatusForbidden, grantEnded)
		return false
	}
	return true
}

// places says whether the record places a grant with grant's connection, binding and scheme for authorization on
// host. A nil grant, a request that carries no token, is placed by any record.
func (r Record) places(host, authorization string, grant *Grant) bool {
	if grant == nil {
		return true
	}
	again, _, placed := r.placed(host, authorization)
	return placed && again.Connection == grant.Connection && again.Binding == grant.Binding && again.Scheme == grant.Scheme
}

// refuseBody answers a request whose body a check would read, or a SQL check's dry-run copy or answer, when the budget of
// kept bodies has no room for it:
// 429 when its sandbox's bodies hold their whole share, 503 when every sandbox's bodies together hold the whole budget.
func (p *Proxy) refuseBody(w http.ResponseWriter, r *http.Request, t tunnel, logger *slog.Logger, full room) {
	if full == noSandboxRoom {
		logger.Warn("the sandbox egress proxy refused a request body past the sandbox's share of the kept-body budget",
			"limit", p.bodies.perSandbox)
		refuseRequest(w, r, t.label, decisionDeniedRequest, http.StatusTooManyRequests, fmt.Sprintf(
			"egress: too many request bodies in flight: the sandbox's requests hold %d bytes of body, the most it may; "+
				"wait for one to finish and try again", p.bodies.perSandbox))
		return
	}
	logger.Warn("the sandbox egress proxy refused a request body past the kept-body budget", "limit", p.bodies.max)
	refuseRequest(w, r, t.label, decisionError, http.StatusServiceUnavailable,
		"egress: the proxy holds as many request bodies as it can just now; try again in a moment")
}

// sqlHint is how code in the sandbox reads a host with a SQL read, which a refusal there tells the
// model: google-cloud-bigquery's client.query_and_wait sends jobs.query, and its client.query
// sends jobs.insert (POST .../jobs), which no read lists (_job_helpers.py, 3.41.0).
const sqlHint = "code in the sandbox reads BigQuery with one SELECT per request, sent as POST /bigquery/v2/projects/<project>/queries " +
	"(jobs.query, such as client.query_and_wait in Python); client.query() sends jobs.insert, which is refused, and so are scripts, " +
	"DML, DDL and EXPORT DATA; write with the connector's tools"

// refuseWrite answers a request that is no read 403, saying how code in the sandbox reads the
// host: on a host with a SQL read, with why, when a check of the body said it, and what BigQuery
// said when it refused the dry run.
func (p *Proxy) refuseWrite(w http.ResponseWriter, r *http.Request, t tunnel, logger *slog.Logger, sqlHost bool, why error) {
	logger.Warn("the sandbox egress proxy refused a request that may write", "method", loggedMethod(r.Method))
	refused := fmt.Sprintf("egress: %s %s%s refused", r.Method, t.host, r.URL.EscapedPath())
	var dry refusedDryRun
	switch {
	case sqlHost && errors.As(why, &dry) && dry.said != "":
		refused += " (" + why.Error() + ": " + dry.said + "): " + sqlHint
	case sqlHost && why != nil:
		refused += " (" + why.Error() + "): " + sqlHint
	case sqlHost:
		refused += ": " + sqlHint
	default:
		refused += ": code in the sandbox only reads through a connector; write with the connector's tools"
	}
	refuseRequest(w, r, t.label, decisionDeniedMethod, http.StatusForbidden, refused)
}

// selectsOrRefuse asks the host's dry run whether the SQL request is one SELECT, and answers 403 when it is not.
// The 403 quotes BigQuery's error message with the token replaced by its placeholder. A request with no query passes.
// The grants are read again after the dry run, which can take dryRunTimeout, so a grant that ended meanwhile, or no
// longer places grant (the one whose token the request carries, nil for none), sends nothing on. When the budget has
// no room for the dry run's copy or answer, the sandbox gets the budget's refusal, as for a body past it.
func (p *Proxy) selectsOrRefuse(w http.ResponseWriter, r *http.Request, t tunnel, logger *slog.Logger,
	query map[string]json.RawMessage, authorization string, pairs []string, grant *Grant) error {
	if query == nil {
		return nil
	}
	if err := p.selects(r.Context(), r, t, query, authorization, pairs); err != nil {
		if none, ok := errors.AsType[noRoom](err); ok {
			p.refuseBody(w, r, t, logger.With("why", err.Error()), none.full)
			return err
		}
		p.refuseWrite(w, r, t, logger.With("why", err.Error()), true, err)
		return err
	}
	if !p.stillPlaces(w, r, t, t.host, grant) {
		return errGrantEnded
	}
	return nil
}

// errGrantEnded is a request whose grants, read again after its dry run, ended or could not be read.
var errGrantEnded = errors.New("egress: the grant ended during the dry run")

// methodOverrides are the headers in which a client names the method a host should run in place
// of the request's own, in net/http's canonical form. Google runs a GET with
// X-HTTP-Method-Override: POST as the POST (live probe 2026-10-27T20:42Z, AI-2120: a GET to
// .../datasets answered «Required parameter is missing: dataset_id», datasets.insert's). It
// ignored X-HTTP-Method and X-Method-Override in the same probe; they are refused too, since no
// read needs one.
var methodOverrides = []string{"X-Http-Method-Override", "X-Http-Method", "X-Method-Override"}

// overrider is the first header of methodOverrides that header holds, whatever its value, or "".
func overrider(header http.Header) string {
	for _, name := range methodOverrides {
		if _, ok := header[name]; ok {
			return name
		}
	}
	return ""
}

// errEncoded is a substituted request's response in an encoding the rewrite cannot read.
var errEncoded = errors.New("egress: the host's response is encoded")

// encoded says whether header names a Content-Encoding other than identity: net/http's
// transport undoes the gzip it asked for itself and removes the header.
func encoded(header http.Header) bool {
	for _, value := range header.Values("Content-Encoding") {
		for coding := range strings.SplitSeq(value, ",") {
			if coding = strings.TrimSpace(coding); coding != "" && !strings.EqualFold(coding, "identity") {
				return true
			}
		}
	}
	return false
}

// loggedMethod is method cut to 32 bytes: a method is any token up to the server's 1 MB header
// limit, and the longest in the IANA HTTP Method Registry
// (https://www.iana.org/assignments/http-methods), UPDATEREDIRECTREF, has 17.
func loggedMethod(method string) string {
	if len(method) > 32 {
		return method[:32] + "…"
	}
	return method
}

// failed logs why a request got no answer from its host. Only an error from before the
// connection was had, a dial or a TLS handshake, is logged as it is: any later one may quote
// the host's answer, an echo of the token in a malformed header line.
func failed(logger *slog.Logger, err error) {
	var early unconnected
	switch {
	case errors.Is(err, errEncoded):
		logger.Warn("the sandbox egress proxy refused an encoded response to a request with a token")
	case errors.As(err, &early):
		logger.Warn("the sandbox egress proxy could not reach a host", "error", early.err)
	default:
		logger.Warn("the sandbox egress proxy got no answer it could read from a host", "class", errorClass(err))
	}
}

// errorClass is the kind of err, for a log that must not hold its text.
func errorClass(err error) string {
	if errors.Is(err, errNoHeader) {
		return "header_timeout"
	}
	return sandbox.ErrorClass(err)
}

// fixedLine is a log.Logger's writer that logs message, never what it was given.
type fixedLine struct {
	logger  *slog.Logger
	message string
}

func (f fixedLine) Write(p []byte) (int, error) {
	f.logger.Warn(f.message)
	return len(p), nil
}

// trailerless is a response body that leaves its response no trailer once it is closed,
// which is when ReverseProxy reads it.
type trailerless struct {
	io.ReadCloser
	response *http.Response
}

func (b *trailerless) Close() error {
	err := b.ReadCloser.Close()
	b.response.Trailer = nil
	return err
}

// finalOnly is a ResponseWriter that sends no informational (1xx) response.
type finalOnly struct {
	http.ResponseWriter
}

func (w finalOnly) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w finalOnly) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ownContinue is a ResponseWriter that sends every response on but a 100 Continue. The tunnel's server
// answers Expect: 100-continue itself when the body is first read (expectContinueReader, net/http server.go,
// go1.27.4), so the host's would be a second one.
type ownContinue struct {
	http.ResponseWriter
}

func (w ownContinue) WriteHeader(status int) {
	if status != http.StatusContinue {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w ownContinue) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// errNoHeader is a host that sent no response header within the header timeout.
var errNoHeader = errors.New("egress: the host sent no response header in time")

// outbound sends a request with next, ends it when the host sends no response header
// within headerTimeout, and marks an error from before a connection was had as unconnected.
type outbound struct {
	next          http.RoundTripper
	headerTimeout time.Duration
}

func (o outbound) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(request.Context())
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	timer := time.AfterFunc(o.headerTimeout, cancel)
	response, err := o.next.RoundTrip(request.WithContext(ctx))
	if !timer.Stop() {
		if err == nil {
			_ = response.Body.Close()
		}
		cancel()
		return nil, stack.Wrap(errNoHeader)
	}
	if err != nil {
		cancel()
		if !connected.Load() {
			return nil, unconnected{err: err}
		}
		return nil, err
	}
	response.Body = cancelling{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

// unconnected is an error from before a connection to the host was had, which holds no byte
// the host sent.
type unconnected struct {
	err error
}

func (u unconnected) Error() string { return u.err.Error() }
func (u unconnected) Unwrap() error { return u.err }

// cancelling is a response body that ends its request's context once closed.
type cancelling struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelling) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// toHost sends pr to port 443 of the tunnel's host, whatever its URL says.
func (p *Proxy) toHost(pr *httputil.ProxyRequest, t tunnel) {
	pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "https", t.host, ""
}

// placed is the grant covering host whose placeholder value carries, and how it carries it.
func (r Record) placed(host, value string) (Grant, authorization, bool) {
	for _, grant := range r.Grants {
		if !grant.covers(host) {
			continue
		}
		if form, ok := placed(value, grant.Placeholder); ok {
			return grant, form, true
		}
	}
	return Grant{}, authorization{}, false
}

// token is grant's token as its connection gives it now. A late grant the broker has not bound
// yet has no connection, and gets no token whatever Tokens would make of an empty one.
func (p *Proxy) token(ctx context.Context, grant Grant) (string, error) {
	if grant.Connection.ConnectionID == "" {
		return "", stack.Wrap(fmt.Errorf("%w: egress: the grant has no connection yet", sandbox.ErrNoCredential))
	}
	return p.tokens(ctx, grant)
}

func (p *Proxy) lookup(ctx context.Context, credential string) (Record, bool, error) {
	if credential == "" {
		return Record{}, false, nil
	}
	return p.store.lookup(ctx, credential)
}

// ListenerTLS is the TLS the proxy is served with when a sandbox reaches it at address, an IP
// address: the sandbox's proxy credential then never crosses the network in the clear. Each
// handshake gets the certificate kept for address (Proxy.leaf), signed by the CA the sandbox
// trusts, as each tunnel does.
func (p *Proxy) ListenerTLS(address string) *tls.Config {
	// The same floor and HTTP/1.1 as tunnel() holds a sandbox to: the server here serves no HTTP/2.
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			// The handshake comes before any CONNECT, so no sandbox is known yet.
			leaf, err := p.leaf(address, "")
			return &leaf, err
		}}
}

// leaf is host's certificate, signed by the CA, for a handshake of the sandbox whose Record's
// owner is owner. host is a name, or the proxy's own IP address. The same one is returned
// until it is half of leafValidity old, whichever sandbox asks. The lock is not held while the
// CA signs, so a flood of new hosts never holds up a host that has a certificate; two
// handshakes for one host may both sign, and the first certificate stored is the one both return.
func (p *Proxy) leaf(host, owner string) (tls.Certificate, error) {
	now := p.now()
	if certificate, ok := p.kept(host, now); ok {
		return certificate, nil
	}
	certificate, err := p.sign(host, now)
	if err != nil {
		return tls.Certificate{}, err
	}
	p.leaves.mu.Lock()
	defer p.leaves.mu.Unlock()
	if kept, ok := p.leaves.byHost[host]; ok {
		if now.Before(kept.renewAt) {
			return kept.certificate, nil
		}
		p.leaves.drop(host)
	}
	if p.leaves.room(owner, now) {
		p.leaves.byHost[host] = keptLeaf{certificate: certificate, renewAt: now.Add(leafValidity / 2), owner: owner}
		p.leaves.owned[owner]++
	}
	return certificate, nil
}

// room says whether owner may keep one more certificate, making room for it when the cache is
// full: first by dropping every certificate due for renewal at now, then by dropping the oldest
// of the sandbox that keeps the most, when that is more than owner keeps. Called with mu held.
func (l *leaves) room(owner string, now time.Time) bool {
	if len(l.byHost) < l.max {
		return true
	}
	for host, kept := range l.byHost {
		if !now.Before(kept.renewAt) {
			l.drop(host)
		}
	}
	if len(l.byHost) < l.max {
		return true
	}
	most := owner
	for other, count := range l.owned {
		if count > l.owned[most] {
			most = other
		}
	}
	if most == owner {
		return false
	}
	oldest, oldestAt := "", time.Time{}
	for host, kept := range l.byHost {
		if kept.owner == most && (oldest == "" || kept.renewAt.Before(oldestAt)) {
			oldest, oldestAt = host, kept.renewAt
		}
	}
	l.drop(oldest)
	return true
}

// drop forgets host's certificate, and its owner once it keeps no other. Called with mu held.
func (l *leaves) drop(host string) {
	owner := l.byHost[host].owner
	delete(l.byHost, host)
	if l.owned[owner] <= 1 {
		delete(l.owned, owner)
		return
	}
	l.owned[owner]--
}

// kept is host's kept certificate, when it is not due for renewal at now.
func (p *Proxy) kept(host string, now time.Time) (tls.Certificate, bool) {
	p.leaves.mu.Lock()
	defer p.leaves.mu.Unlock()
	kept, ok := p.leaves.byHost[host]
	return kept.certificate, ok && now.Before(kept.renewAt)
}

// sign makes host's certificate, dated now.
func (p *Proxy) sign(host string, now time.Time) (tls.Certificate, error) {
	// RFC 5280 section 4.1.2.2: a positive serial of at most 20 octets.
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, stack.Wrap(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    now.Add(-leafValidity),
		// A kept certificate is served up to leafValidity/2 after it is dated, so it is valid
		// that much longer: a client sees leafValidity left on it, as on a certificate signed
		// for its handshake.
		NotAfter:    now.Add(leafValidity + leafValidity/2),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if address := net.ParseIP(host); address != nil {
		// A client checks an IP address against the certificate's iPAddress names alone (RFC 5280
		// section 4.2.1.6), never its DNS names (crypto/x509 Certificate.VerifyHostname).
		template.DNSNames, template.IPAddresses = nil, []net.IP{address}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, p.ca, &p.leafKey.PublicKey, p.caKey)
	if err != nil {
		return tls.Certificate{}, stack.Wrap(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: p.leafKey}, nil
}

// proxyCredential is the password of a Basic Proxy-Authorization, which is where a client
// sends a proxy URL's userinfo; the user name is not read.
func proxyCredential(value string) string {
	scheme, encoded, _ := strings.Cut(value, " ")
	if !strings.EqualFold(scheme, "Basic") {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	_, password, _ := strings.Cut(string(raw), ":")
	return password
}

// readFirst is a hijacked connection that first gives what the server had already read of
// it: a client may send its TLS hello without waiting for the 200.
type readFirst struct {
	net.Conn
	first io.Reader
}

func (c *readFirst) Read(p []byte) (int, error) {
	if c.first != nil {
		n, err := c.first.Read(p)
		if n > 0 || !errors.Is(err, io.EOF) {
			return n, err
		}
		c.first = nil
	}
	return c.Conn.Read(p)
}

// single is a listener of one connection, for a tunnel's server.
type single struct {
	once sync.Once
	conn net.Conn
}

func (l *single) Accept() (net.Conn, error) {
	var conn net.Conn
	l.once.Do(func() { conn = l.conn })
	if conn == nil {
		return nil, net.ErrClosed
	}
	return conn, nil
}

func (l *single) Close() error   { return nil }
func (l *single) Addr() net.Addr { return l.conn.LocalAddr() }
