package api

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/resolver"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// CredentialAdviceSuite covers which resolver errors a validate answers in their own words.
type CredentialAdviceSuite struct {
	suite.Suite
}

func TestCredentialAdviceSuite(t *testing.T) {
	suite.Run(t, new(CredentialAdviceSuite))
}

// Defect: a store error or a missing scheme is kept as the answer, so a caller reads the router's
// tables; or a reconnect, a renewal that failed for now or a refused endpoint is hidden, so the
// caller loses the advice.
func (s *CredentialAdviceSuite) TestOnlyAReconnectALaterRenewalOrARefusedEndpointIsKeptAsTheAnswer() {
	cases := map[string]struct {
		err    error
		advice bool
	}{
		"needs a reconnect":      {fmt.Errorf("%w: it is needs_reauthorization", resolver.ErrNotConnected), true},
		"renewal failed for now": {fmt.Errorf("%w: provider said 503", resolver.ErrTemporarilyUnavailable), true},
		"refused endpoint":       {fmt.Errorf("oauth2code: %w", &core.EndpointError{Endpoint: "https://10.0.0.1/token", Err: errors.New("private")}), true},
		"refused manifest":       {fmt.Errorf("oauth2code: %w", &oauth2code.ManifestError{Reason: "an authorization server endpoint is not an https URL without userinfo or fragment"}), true},
		"client changed":         {&oauth2code.ClientError{Reason: "the OAuth client changed during the consent: start the consent again"}, true},
		"client without secret":  {&oauth2code.ClientError{Reason: `the OAuth client has no client_secret for the client authentication "client_secret_basic"`}, true},
		"no token lifetime":      {fmt.Errorf("mint: %w", oauth2cc.ErrNoLifetime), true},
		"no definition":          {fmt.Errorf("%w: connector revision 99", store.ErrNoConnectorDefinition), false},
		"unregistered scheme":    {fmt.Errorf("%w: %q", store.ErrUnregisteredScheme, "x"), false},
		"unknown error":          {errors.New("pq: connection refused"), false},
	}
	for name, c := range cases {
		s.Equal(c.advice, credentialAdvice(c.err), name)
	}
}

// Defect: a store error the transport met getting a request's credential is answered as an
// unreachable provider, since the request's *url.Error around it is a net.Error; or a provider's
// own failure, or a store the router could not reach, is taken for a fault of the router's.
func (s *CredentialAdviceSuite) TestARouterFaultIsTheResolversWhereverItWasMet() {
	missing := fmt.Errorf("%w: connector revision 99", store.ErrNoConnectorDefinition)
	unreached := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	sent := func(err error) error {
		return fmt.Errorf("mcp: connect to x: %w", &url.Error{Op: "Post", URL: "https://x/mcp", Err: err})
	}
	cases := map[string]struct {
		err          error
		fromResolver bool
		fault        bool
	}{
		"a store error before any request":     {missing, true, true},
		"a store error while listing":          {sent(&core.ResolveError{Err: missing}), false, true},
		"a store not reached before a request": {unreached, true, false},
		"a store not reached while listing":    {sent(&core.ResolveError{Err: unreached}), false, false},
		"a reconnect while listing":            {sent(&core.ResolveError{Err: fmt.Errorf("%w: it is revoked", resolver.ErrNotConnected)}), false, false},
		"a provider not reached":               {sent(unreached), false, false},
		"a provider's answer":                  {errors.New(`calling "initialize": Service Unavailable`), false, false},
	}
	for name, c := range cases {
		s.Equal(c.fault, routerFault(c.err, c.fromResolver), name)
	}
}
