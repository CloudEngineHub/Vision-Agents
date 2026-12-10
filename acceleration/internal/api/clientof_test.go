package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// ClientOfSuite is the device a request came from as the turn log records it: the address
// the trusted proxies vouch for, whether a proxy reported it, and what the caller said it was.
type ClientOfSuite struct {
	suite.Suite
}

func TestClientOfSuite(t *testing.T) {
	suite.Run(t, new(ClientOfSuite))
}

func (s *ClientOfSuite) server(trusted ...string) *Server {
	ranges, err := TrustedProxies(trusted)
	s.Require().NoError(err)
	return &Server{trusted: ranges}
}

func (s *ClientOfSuite) TestAnAddressAProxyVouchesForIsForwarded() {
	request := httptest.NewRequest("POST", "/v1/agents/sessions", nil)
	request.RemoteAddr = "10.214.0.9:41000"
	request.Header.Set(ForwardedHeader, "1.2.3.4, 203.0.113.9, 35.191.0.1")
	request.Header.Set("User-Agent", "stream-go/3.0")
	request.Header.Set(clientHeader, "stream-go-v3")

	s.Equal(routing.Client{Address: "203.0.113.9", Forwarded: true, UserAgent: "stream-go/3.0", Name: "stream-go-v3"},
		s.server("10.214.0.0/15", "35.191.0.0/16").clientOf(request),
		"walked from the right past the proxies; the leftmost entry is whatever the caller wrote")
}

func (s *ClientOfSuite) TestWithoutTrustedProxiesTheConnectionIsTheClient() {
	request := httptest.NewRequest("POST", "/v1/agents/sessions", nil)
	request.RemoteAddr = "198.51.100.4:41000"
	request.Header.Set(ForwardedHeader, "1.2.3.4")

	client := s.server().clientOf(request)
	s.Equal("198.51.100.4", client.Address)
	s.False(client.Forwarded)
}

func (s *ClientOfSuite) TestWhatTheCallerSaysItIsIsCut() {
	request := httptest.NewRequest("POST", "/v1/agents/sessions", nil)
	request.RemoteAddr = "198.51.100.4:41000"
	request.Header.Set("User-Agent", strings.Repeat("a", 2*maxLoggedValue))

	s.Len(s.server().clientOf(request).UserAgent, maxLoggedValue)
}

func (s *ClientOfSuite) TestTheAccessLineNamesTheAddressAProxyVouchesFor() {
	request := httptest.NewRequest("GET", "/v1/agents/configs", nil)
	request.RemoteAddr = "10.1.0.9:41000"
	request.Header.Set(ForwardedHeader, "6.6.6.6, 203.0.113.9")

	fields := s.server("10.1.0.0/16").accessFields(request, &loggedResponse{}, "")
	s.Equal("203.0.113.9", fieldOf(fields, "client_ip"), "the leftmost entry is whatever the caller wrote")
}

func (s *ClientOfSuite) TestTheAccessLineOfAnUnproxiedRequestNamesTheConnection() {
	request := httptest.NewRequest("GET", "/v1/agents/configs", nil)
	request.RemoteAddr = "198.51.100.4:41000"
	request.Header.Set(ForwardedHeader, "6.6.6.6")

	s.Equal("198.51.100.4", fieldOf(s.server().accessFields(request, &loggedResponse{}, ""), "client_ip"))
}

func (s *ClientOfSuite) TestTheAccessLineLeavesOutAnAddressTheRouterCannotRead() {
	request := httptest.NewRequest("GET", "/v1/agents/configs", nil)
	request.RemoteAddr = ""

	s.Nil(fieldOf(s.server().accessFields(request, &loggedResponse{}, ""), "client_ip"))
}

// fieldOf is the value of name among the key-value pairs of a log line, or nil.
func fieldOf(fields []any, name string) any {
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == name {
			return fields[i+1]
		}
	}
	return nil
}
