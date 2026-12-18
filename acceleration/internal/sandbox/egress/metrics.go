package egress

import (
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	publicegress "github.com/GetStream/Vision-Agents/acceleration/internal/egress"
)

// The values of the decision label: what the proxy did with a request. denied_method is for
// a method a grant's host does not take.
const (
	// decisionToken is a request whose placeholder was put in place of the token.
	decisionToken = "token"
	// decisionGrantedNoToken is a request to a granted host that carried no placeholder.
	decisionGrantedNoToken = "granted_no_token"
	// decisionBlind is a tunnel to an allowed domain.
	decisionBlind = "blind"
	// decisionDeniedHost is a host or a port the sandbox has no grant or allowed domain for.
	decisionDeniedHost = "denied_host"
	// decisionDeniedAuth is a missing, unknown or expired proxy credential (407).
	decisionDeniedAuth = "denied_auth"
	// decisionDeniedMethod is a method refused on a granted host.
	decisionDeniedMethod = "denied_method"
	// decisionDeniedTunnels is a CONNECT of a sandbox that holds as many tunnels open as it may
	// (429).
	decisionDeniedTunnels = "denied_tunnels"
	// decisionDeniedRequest is a request the proxy does not serve: not a CONNECT, a CONNECT
	// without a host and a port, an upgrade, or a body a check would read, or a SQL check's
	// dry-run copy or answer, past its sandbox's share of the kept-body budget (429).
	decisionDeniedRequest = "denied_request"
	// decisionError is a request the proxy could not serve: the grants unreadable, a
	// connection it could not take over, a grant that gives no token, or a body a check would
	// read, or a SQL check's dry-run copy or answer, when the kept-body budget is full (503).
	decisionError = "error"
)

// otherHost is the host label of a request to no granted host. An allowed domain is the
// customer's to name, so it never adds a value.
const otherHost = "other"

var (
	requests = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "sandbox_egress_requests_total",
		Help: "Requests of sandbox code through the egress proxy, by granted host, method, decision and status class. " +
			"A tunnel opened to a granted host is counted by the requests in it, one to an allowed domain by its CONNECT",
	}, []string{"host", "method", "decision", "status"})
	// upstreamSeconds times a request from sending it to the response header, less the time spent waiting for the
	// sandbox's request body (see timed). The time the sandbox takes to read the answer's body is not counted.
	upstreamSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "router",
		Name:      "sandbox_egress_upstream_seconds",
		Help: "How long a granted host took to answer a request the proxy sent on, to its response header or its failure, " +
			"less the time the proxy waited for the sandbox to send the request body",
		// 50 ms to 51.2 s, up to the 60 s header timeout (headerTimeout).
		Buckets: prometheus.ExponentialBuckets(0.05, 2, 11),
	}, []string{"host"})
	tunnelsOpen = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "router",
		Name:      "sandbox_egress_tunnels_open",
		Help:      "Tunnels of sandbox code open now, to granted hosts and to allowed domains",
	})
)

// count adds one request of method to requests. status is a status code.
func count(host, method, decision string, status int) {
	requests.WithLabelValues(host, publicegress.MethodLabel(method), decision, strconv.Itoa(status/100)+"xx").Inc()
}

// refuse answers with status and message, and counts the request.
func refuse(w http.ResponseWriter, host, method, decision string, status int, message string) {
	count(host, method, decision, status)
	http.Error(w, message, status)
}

// counted is w, which keeps the status sent, and the func that counts the request once it is
// answered. Call it deferred, so a response lost mid-body is counted too.
func counted(w http.ResponseWriter, host, method, decision string) (*statusWriter, func()) {
	sent := &statusWriter{ResponseWriter: w}
	return sent, func() { count(host, method, decision, sent.status) }
}

// statusWriter keeps the last status a handler sent, which is the final one: an informational
// response comes before it.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// timed is a transport that records how long next takes to answer a request to host, less the time next waited inside
// reads of the request body. A body that streams from the sandbox is read while it arrives, so a sandbox that sends it
// slowly, or stops sending it until the body timeout cuts it off, would otherwise be counted as the host's time.
// A body's reads wait for the sandbox and for nothing else, so next's dial, its TLS handshake, its writes to the host
// and the host's answer all stay in the time.
type timed struct {
	next http.RoundTripper
	host string
}

func (t timed) RoundTrip(request *http.Request) (*http.Response, error) {
	start := time.Now()
	var body *waitedBody
	// A body held in memory has a GetBody and is sent as it is: net/http writes its headers and a body it recognises
	// in one go, and a wrapper would hide it, so the headers would go out in a write of their own. Its reads wait for
	// nothing, either.
	if request.Body != nil && request.Body != http.NoBody && request.GetBody == nil {
		// A round tripper must not change the request it is given, so next gets a copy that has the timed body.
		body = &waitedBody{ReadCloser: request.Body}
		sent := *request
		sent.Body = body
		request = &sent
	}
	response, err := t.next.RoundTrip(request)
	upstreamSeconds.WithLabelValues(t.host).Observe(body.hostTime(start).Seconds())
	return response, err
}

// waitedBody is a request body that adds up how long its reads wait. Go's transport reads it in a goroutine of its own,
// which can still be inside a read when the round trip returns, since a host may answer before the body ends.
type waitedBody struct {
	io.ReadCloser
	mu     sync.Mutex
	waited time.Duration
	// reading is when the read in flight began. It is the zero time when no read is running.
	reading time.Time
}

func (b *waitedBody) Read(p []byte) (int, error) {
	began := time.Now()
	b.mu.Lock()
	b.reading = began
	b.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	b.waited += time.Since(began)
	b.reading = time.Time{}
	b.mu.Unlock()
	return n, err
}

// hostTime is the time since start, less what the body's reads waited, a read still running included. It reads the clock
// under the lock, so the elapsed time and the waited time are measured at the same moment. A request with no body has a
// nil waitedBody, which waited for nothing.
func (b *waitedBody) hostTime(start time.Time) time.Duration {
	if b == nil {
		return time.Since(start)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	waited := b.waited
	if !b.reading.IsZero() {
		waited += now.Sub(b.reading)
	}
	return now.Sub(start) - waited
}
