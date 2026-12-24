package egress

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
)

// errEndedFirst is a streamed body whose run's grant ended before the body did.
var errEndedFirst = errors.New("egress: the sandbox's grant for this host ended before the request body did")

// endGate is a request body that streams to the host as it comes. Before it hands on the read that ends the body, it
// reads the run's grants again. When they ended, or cannot be read, it fails that read in place of it. The transport
// then ends the request to the host before the body's last bytes (net/http, transferWriter.writeBody), so the host
// never gets the request whole: a body with a declared length is short of it, a chunked one has no last chunk, and an
// HTTP/2 stream is reset with no END_STREAM.
type endGate struct {
	io.ReadCloser
	// left is how many bytes of a body with a declared length are still to come, or -1 for a chunked body, which ends
	// at EOF.
	left int64
	// check reads the grants again, and returns errEndedFirst, a store error or the request's own.
	check   func() error
	mu      sync.Mutex
	checked bool
	failed  error
}

// gateEnd puts an endGate in place of r's body, a body that streams to host in t's tunnel, and returns it. grant is the
// grant whose token the request carries, nil for none: the record read at the end must still place it (Record.places).
func (p *Proxy) gateEnd(r *http.Request, t tunnel, host string, grant *Grant) *endGate {
	gate := &endGate{ReadCloser: r.Body, left: r.ContentLength, check: func() error {
		// A cancelled request fails the forward on its own; the store would fail on its context too.
		if err := r.Context().Err(); err != nil {
			return err
		}
		record, _, err := p.lookup(r.Context(), t.credential)
		if err != nil {
			return storeError{err: err}
		}
		if !record.granted(host) || !record.places(host, r.Header.Get("Authorization"), grant) {
			return errEndedFirst
		}
		return nil
	}}
	r.Body = gate
	return gate
}

func (g *endGate) Read(p []byte) (int, error) {
	g.mu.Lock()
	checked, failed := g.checked, g.failed
	g.mu.Unlock()
	if failed != nil {
		return 0, failed
	}
	if checked {
		return g.ReadCloser.Read(p)
	}
	n, err := g.ReadCloser.Read(p)
	if g.left > 0 {
		g.left -= int64(n)
	}
	if err != io.EOF && g.left != 0 {
		return n, err
	}
	failed = g.check()
	g.mu.Lock()
	g.checked, g.failed = true, failed
	g.mu.Unlock()
	if failed != nil {
		return 0, failed
	}
	return n, err
}

// refused answers the request when the gate ended it, and says whether it did: 403 when the grant ended, 503 when the
// grants could not be read, as stillGranted answers. The forward counts the request under its own decision. A gate the
// request's cancelling failed answers nothing: the sandbox is gone.
func (g *endGate) refused(w http.ResponseWriter, r *http.Request, logger *slog.Logger) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	failed := g.failed
	g.mu.Unlock()
	var unread storeError
	switch {
	case errors.Is(failed, errEndedFirst):
		logger.Warn("the sandbox egress proxy ended a streamed request whose grant ended before its body did",
			"method", loggedMethod(r.Method))
		writeRefusal(w, r, http.StatusForbidden, grantEnded)
	case errors.As(failed, &unread):
		logger.Warn("the sandbox egress proxy could not read a sandbox's grants", "error", unread.err)
		writeRefusal(w, r, http.StatusServiceUnavailable, grantsUnreadable)
	default:
		return false
	}
	return true
}

// storeError is a store that could not be read.
type storeError struct {
	err error
}

func (s storeError) Error() string { return s.err.Error() }
func (s storeError) Unwrap() error { return s.err }
