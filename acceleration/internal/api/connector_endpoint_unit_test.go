package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"syscall"
	"testing"

	"github.com/stretchr/testify/suite"
)

// TransientFailureSuite covers transientFailure, which tells a new MCP endpoint that failed for
// a time from one that is no MCP server.
type TransientFailureSuite struct {
	suite.Suite
}

func TestTransientFailureSuite(t *testing.T) {
	suite.Run(t, new(TransientFailureSuite))
}

// dialFailed is a request that got no answer because of cause, as net/http reports it.
func dialFailed(cause error) error {
	return fmt.Errorf("Post \"https://8.8.8.8/mcp\": dial tcp 8.8.8.8:443: connect: %w", cause)
}

// A refusal after a 503 is the last word, and a refused connection is a server that may be
// restarting: it is not read as the earlier 503.
func (s *TransientFailureSuite) TestARefusedConnectionAfterA503IsARefusal() {
	why, transient := transientFailure(errors.New("discover"), dialFailed(syscall.ECONNREFUSED), http.StatusServiceUnavailable)

	s.True(transient)
	s.Equal("refused the connection", why)
}

func (s *TransientFailureSuite) TestARefusedConnectionIsToldToRetry() {
	why, transient := transientFailure(errors.New("discover"), dialFailed(syscall.ECONNREFUSED), 0)

	s.True(transient)
	s.Equal("refused the connection", why)
}

func (s *TransientFailureSuite) TestABrokenPipeIsAClosedConnection() {
	why, transient := transientFailure(errors.New("discover"), fmt.Errorf("write: %w", syscall.EPIPE), 0)

	s.True(transient)
	s.Equal("closed the connection before it answered", why)
}

// A last request that failed for a reason no case names, such as a certificate the client
// refused, says nothing about retrying, and an earlier 503 does not make it transient.
func (s *TransientFailureSuite) TestAnUnknownFailureAfterA503IsNotTransient() {
	_, transient := transientFailure(errors.New("discover"), errors.New("tls: failed to verify certificate"), http.StatusServiceUnavailable)

	s.False(transient)
}

// A canceled request leaves the answer before it to decide.
func (s *TransientFailureSuite) TestACanceledRequestAfterA503IsThe503() {
	why, transient := transientFailure(errors.New("discover"), fmt.Errorf("post: %w", context.Canceled), http.StatusServiceUnavailable)

	s.True(transient)
	s.Equal("answered 503", why)
}

// Only the 5xx answers that say the server is failing for a time are transient: 501 and 505 say
// the server does not do what was asked (RFC 9110 sections 15.6.2 and 15.6.6).
func (s *TransientFailureSuite) TestOnly500To504ButNot501AreTransient() {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		why, transient := transientFailure(errors.New("discover"), nil, status)
		s.True(transient, status)
		s.Equal(fmt.Sprintf("answered %d", status), why)
	}
	for _, status := range []int{http.StatusNotImplemented, http.StatusHTTPVersionNotSupported, 507, 599} {
		_, transient := transientFailure(errors.New("discover"), nil, status)
		s.False(transient, status)
	}
}

// roundTrip is a transport that answers with what answer gives for each request.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// The DELETE that ends a session is not the server's last word on the try: one that fails after
// a 405 leaves the 405, a URL that is no MCP server, to decide.
func (s *TransientFailureSuite) TestAFailedSessionDeleteIsNotTheLastFailure() {
	answer := &mcpAnswer{base: roundTrip(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			return nil, dialFailed(syscall.ECONNRESET)
		}
		return &http.Response{StatusCode: http.StatusMethodNotAllowed, Header: http.Header{}, Body: http.NoBody}, nil
	})}

	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		request, err := http.NewRequestWithContext(s.T().Context(), method, "https://8.8.8.8/mcp", nil)
		s.Require().NoError(err)
		if response, err := answer.RoundTrip(request); err == nil {
			s.Require().NoError(response.Body.Close())
		}
	}

	s.NoError(answer.failure())
	_, transient := transientFailure(errors.New("discover"), answer.failure(), http.StatusMethodNotAllowed)
	s.False(transient)
}
