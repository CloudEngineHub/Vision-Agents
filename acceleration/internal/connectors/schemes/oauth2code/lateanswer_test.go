package oauth2code_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing/iotest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
)

// registerPath is the registration endpoint of the metadata servers of these tests.
const registerPath = "/register"

// registeredClient is a registration answer that gives a public client.
const registeredClient = `{"client_id":"registered-client","token_endpoint_auth_method":"none"}`

// answer is what a request for one path gets from answersAt.
type answer int

const (
	// emptyOK is a 200 with no body. net/http hands one over when the server's handler returns
	// because the client closed the connection at its deadline.
	emptyOK answer = iota
	// unreadableOK is a 200 whose body fails to read.
	unreadableOK
	// requestCut is no answer at all: the request goes out only once the context has ended.
	requestCut
)

// unreadableAsTheDeadlineFires is the log line of an unreadableOK answer that comes after the
// deadline.
const unreadableAsTheDeadlineFires = "context deadline exceeded: the router cannot read the answer of the provider: unexpected EOF"

func (a answer) String() string { return [...]string{"empty", "unreadable", "cut"}[a] }

// endsAfter is when a caller's context or a client's Timeout ends a request in these tests.
const endsAfter = 100 * time.Millisecond

// timeoutLabel names a row of an answer and a client Timeout.
const timeoutLabel = "%s, Timeout %s"

// clientTimeouts are no Timeout, the router's (connectorHTTPTimeout in cmd/router) and one second.
// An answer that comes at once ends before each of them, and a check of the deadline that allows
// a second of slack reads it as cut by the one-second Timeout.
var clientTimeouts = []time.Duration{0, 10 * time.Second, time.Second}

// endings are the two ways a caller's context ends, endsAfter after the late request of
// answersAt starts.
var endings = []struct {
	name string
	want error
	make func(context.Context) (context.Context, context.CancelFunc)
}{
	{"deadline", context.DeadlineExceeded, func(parent context.Context) (context.Context, context.CancelFunc) {
		return endsAtTheLateRequest(parent, context.DeadlineExceeded)
	}},
	{"canceled", context.Canceled, func(parent context.Context) (context.Context, context.CancelFunc) {
		return endsAtTheLateRequest(parent, context.Canceled)
	}},
}

// lateEnding is a caller's context that ends with want endsAfter after the late request of
// answersAt starts. The requests before it do not count, so a slow runner cannot end the
// context before the request a test is about. It has no deadline, since the code under test
// asks a context that has ended only for its error (cutBy).
type lateEnding struct {
	context.Context
	want  error
	done  chan struct{}
	ended sync.Once
	mu    sync.Mutex
	err   error
}

// lateEndingKey finds the lateEnding a request's context comes from.
type lateEndingKey struct{}

func endsAtTheLateRequest(parent context.Context, want error) (context.Context, context.CancelFunc) {
	ending := &lateEnding{Context: parent, want: want, done: make(chan struct{})}
	return ending, ending.end
}

func (c *lateEnding) Done() <-chan struct{} { return c.done }

func (c *lateEnding) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *lateEnding) Value(key any) any {
	if key == (lateEndingKey{}) {
		return c
	}
	return c.Context.Value(key)
}

// start ends the context endsAfter from now.
func (c *lateEnding) start() { time.AfterFunc(endsAfter, c.end) }

func (c *lateEnding) end() {
	c.ended.Do(func() {
		c.mu.Lock()
		c.err = c.want
		c.mu.Unlock()
		close(c.done)
	})
}

// answersAt wraps base so that a request for path gets the answer named by what, once armed is
// set. With late, the answer comes after the request's context has ended.
func answersAt(base *http.Client, path string, what answer, late bool) (*http.Client, *atomic.Bool) {
	var armed atomic.Bool
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != path || !armed.Load() {
			// The requests before the armed one can be slow on a busy runner, so neither the
			// client's Timeout nor the caller's context may cut them. A new request drops both.
			fresh := &http.Request{Method: r.Method, URL: r.URL, Header: r.Header, Body: r.Body, ContentLength: r.ContentLength}
			return base.Transport.RoundTrip(fresh.WithContext(context.WithoutCancel(r.Context())))
		}
		if late || what == requestCut {
			if ending, ok := r.Context().Value(lateEndingKey{}).(*lateEnding); ok {
				ending.start()
			}
			<-r.Context().Done()
		}
		if what == requestCut {
			return base.Transport.RoundTrip(r)
		}
		body := io.NopCloser(strings.NewReader(""))
		if what == unreadableOK {
			body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body, Request: r}, nil
	})}, &armed
}

// requireEndedBy checks that err says the caller's context ended, once.
func (s *OAuth2CodeSuite) requireEndedBy(err, want error, label string) {
	s.Require().ErrorIs(err, want, label)
	s.Equal(1, strings.Count(err.Error(), want.Error()), "%s: %v", label, err)
}

// eachEnding runs check for each answer and each ending of the context.
func (s *OAuth2CodeSuite) eachEnding(answers []answer, check func(what answer, ctx context.Context, want error, label string)) {
	for _, what := range answers {
		for _, ending := range endings {
			ctx, cancel := ending.make(s.ctx)
			check(what, ctx, ending.want, ending.name+" "+what.String())
			cancel()
		}
	}
}

// A registration answer that fails as the context ends gives the same error as a request the
// context cuts: ErrRegistration, which the API reports as a network failure and not as a refusal
// by the provider.
func (s *OAuth2CodeSuite) TestARegistrationAnswerThatFailsAsTheContextEndsIsTheFailureOfACutRequest() {
	s.eachEnding([]answer{emptyOK, unreadableOK, requestCut}, func(what answer, ctx context.Context, want error, label string) {
		srv, _ := s.registrar(http.StatusCreated, registeredClient)
		client, armed := answersAt(srv.Client(), registerPath, what, true)
		scheme := s.scheme(client, oauth2code.Config{})
		armed.Store(true)

		_, err := scheme.Begin(ctx, core.BeginInput{Ref: s.ref, Manifest: s.registering(srv), RedirectURI: fakeprovider.RedirectURI})

		s.Require().ErrorIs(err, oauth2code.ErrRegistration, label)
		s.requireEndedBy(err, want, label)
		s.Equal(`the provider did not register an OAuth client: Post "`+srv.URL+registerPath+`": `+want.Error(), err.Error(), label)
		_, network := errors.AsType[net.Error](err)
		s.True(network, "%s: the API answers a request that did not get through as a network failure: %v", label, err)
	})
}

// The log line of a registration the deadline cuts keeps the registration URL to its host, and
// names the deadline and what was wrong with the answer.
func (s *OAuth2CodeSuite) TestARegistrationTheDeadlineCutsLogsItsHostAndWhatWasWrongWithTheAnswer() {
	const query = "query-only-the-endpoint-holds"
	path := "/r/" + endpointSegment + registerPath
	srv := s.metadataServer(func(base string) map[string]any {
		metadata := asMetadata(base, base+"/authorize")
		metadata["registration_endpoint"] = base + path + "?tok=" + query
		return map[string]any{"/.well-known/oauth-authorization-server": metadata}
	})
	cut := `the provider did not register an OAuth client: Post "` + srv.URL + `": context deadline exceeded`
	for what, logged := range map[answer]string{
		emptyOK:      cut + ": the answer of the provider is not valid JSON",
		unreadableOK: cut + ": the router cannot read the answer of the provider: unexpected EOF",
		requestCut:   cut,
	} {
		client, armed := answersAt(srv.Client(), path, what, true)
		scheme := s.scheme(client, oauth2code.Config{})
		armed.Store(true)
		ctx, cancel := endings[0].make(s.ctx)

		_, err := scheme.Begin(ctx, core.BeginInput{Ref: s.ref, Manifest: s.registering(srv), RedirectURI: fakeprovider.RedirectURI})
		cancel()

		s.Require().ErrorIs(err, oauth2code.ErrRegistration, what.String())
		s.Contains(err.Error(), path+"?tok="+query, what.String())
		s.Equal(logged, core.LoggedError(err), what.String())
	}
}

// The log line of a discovery whose answer is unreadable as the deadline fires names the
// deadline and the read error.
func (s *OAuth2CodeSuite) TestAnUnreadableAnswerAsTheDeadlineFiresAtDiscoveryLogsTheDeadlineAndTheReadError() {
	err := s.beginWithADeadline(resourceAtThePath, unreadableOK, true)

	s.Equal(unreadableAsTheDeadlineFires, core.LoggedError(err))
}

// The log line of a code exchange whose answer is unreadable as the deadline fires names the
// deadline and the read error.
func (s *OAuth2CodeSuite) TestAnUnreadableTokenAnswerAsTheDeadlineFiresLogsTheDeadlineAndTheReadError() {
	srv := fakeprovider.New(s.T())
	resolved := s.preregistered(srv)
	client, armed := answersAt(srv.Client(), fakeprovider.PathToken, unreadableOK, true)
	scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
	out, callback := s.consent(srv, scheme, resolved)
	armed.Store(true)
	ctx, cancel := endings[0].make(s.ctx)
	defer cancel()

	_, _, err := scheme.Complete(ctx, core.CompleteInput{Ref: s.ref, Manifest: resolved, State: out.State, Query: callback})

	s.Equal(unreadableAsTheDeadlineFires, core.LoggedError(err))
	s.ErrorIs(err, io.ErrUnexpectedEOF, "the error still holds the read error")
}

// A registration answer that fails with its context live is the provider's fault, as before.
func (s *OAuth2CodeSuite) TestARegistrationAnswerThatFailsInTimeKeepsItsRefusal() {
	for what, text := range map[answer]string{
		emptyOK:      "the provider did not register an OAuth client: the answer of the provider is not valid JSON",
		unreadableOK: "the provider did not register an OAuth client: the router cannot read the answer of the provider",
	} {
		for _, timeout := range clientTimeouts {
			label := fmt.Sprintf(timeoutLabel, what, timeout)
			srv, _ := s.registrar(http.StatusCreated, `{}`)
			client, armed := answersAt(srv.Client(), registerPath, what, false)
			client.Timeout = timeout
			scheme := s.scheme(client, oauth2code.Config{})
			armed.Store(true)

			_, err := scheme.Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: s.registering(srv), RedirectURI: fakeprovider.RedirectURI})

			s.Require().ErrorIs(err, oauth2code.ErrRegistration, label)
			s.Equal(text, err.Error(), label)
			_, network := errors.AsType[net.Error](err)
			s.False(network, label)
		}
	}
}

// A registration answer that fails as the client's own Timeout fires gives the same error as a
// request the Timeout cuts, which the API reports as a network failure and not as a refusal by
// the provider.
func (s *OAuth2CodeSuite) TestARegistrationAnswerThatFailsAsTheClientsTimeoutFiresIsTheFailureOfACutRequest() {
	for _, what := range []answer{emptyOK, unreadableOK, requestCut} {
		srv, _ := s.registrar(http.StatusCreated, registeredClient)
		client, armed := answersAt(srv.Client(), registerPath, what, true)
		client.Timeout = endsAfter
		scheme := s.scheme(client, oauth2code.Config{})
		armed.Store(true)

		_, err := scheme.Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: s.registering(srv), RedirectURI: fakeprovider.RedirectURI})

		s.Require().ErrorIs(err, oauth2code.ErrRegistration, what.String())
		s.Require().ErrorIs(err, context.DeadlineExceeded, what.String())
		_, network := errors.AsType[net.Error](err)
		s.True(network, "%s: %v", what, err)
		if what != requestCut {
			s.Equal(`the provider did not register an OAuth client: Post "`+srv.URL+registerPath+`": context deadline exceeded`, err.Error(), what.String())
		}
	}
}

// An exchange or a refresh whose answer fails as the client's own Timeout fires returns the
// deadline, like one the caller's deadline cuts. The refresh is still Uncertain. Only the empty
// answer is checked by its text, since net/http may mark an unreadable body itself.
func (s *OAuth2CodeSuite) TestATokenAnswerThatFailsAsTheClientsTimeoutFiresNamesTheDeadline() {
	for _, what := range []answer{emptyOK, unreadableOK} {
		srv := fakeprovider.New(s.T())
		resolved := s.preregistered(srv)
		client, armed := answersAt(srv.Client(), fakeprovider.PathToken, what, true)
		client.Timeout = endsAfter
		scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
		out, callback := s.consent(srv, scheme, resolved)
		stored, _, err := s.connect(srv, scheme, resolved)
		s.Require().NoError(err, what.String())
		armed.Store(true)

		_, _, err = scheme.Complete(s.ctx, core.CompleteInput{Ref: s.ref, Manifest: resolved, State: out.State, Query: callback})

		s.Require().ErrorIs(err, context.DeadlineExceeded, "exchange %s: %v", what, err)
		if what == emptyOK {
			s.Equal("context deadline exceeded: oauth2code: token: HTTP 200: not a JSON object: EOF", err.Error())
		}

		s.now = s.now.Add(fakeprovider.AccessTTL)
		_, _, err = scheme.Retrieve(s.ctx, stored, resolved, core.RetrieveOptions{})

		s.Require().ErrorIs(err, context.DeadlineExceeded, "refresh %s: %v", what, err)
		s.Equal(core.OutcomeUncertain, s.outcome(err).Kind, what.String())
	}
}

// An unreadable token answer whose request's deadline has passed names the deadline, even when
// net/http has not marked the read error yet. The caller's context stays live here, as it does
// when the client's Timeout fires.
func (s *OAuth2CodeSuite) TestAnUnreadableTokenAnswerPastItsRequestsDeadlineNamesTheDeadline() {
	srv := fakeprovider.New(s.T())
	resolved := s.preregistered(srv)
	passed, cancel := context.WithDeadline(s.ctx, time.Now().Add(-time.Second))
	defer cancel()
	var armed atomic.Bool
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != fakeprovider.PathToken || !armed.Load() {
			return srv.Client().Transport.RoundTrip(r)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)), Request: r.WithContext(passed)}, nil
	})}
	scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
	out, callback := s.consent(srv, scheme, resolved)
	armed.Store(true)

	_, _, err := scheme.Complete(s.ctx, core.CompleteInput{Ref: s.ref, Manifest: resolved, State: out.State, Query: callback})

	s.Require().Error(err)
	s.Equal("oauth2code: token: context deadline exceeded: the router cannot read the answer of the provider", err.Error())
}

// An exchange whose answer fails as the context ends returns the context's error, like an
// exchange the context cuts.
func (s *OAuth2CodeSuite) TestATokenAnswerThatFailsAsTheContextEndsNamesTheContextAtTheCodeExchange() {
	s.eachEnding([]answer{emptyOK, unreadableOK, requestCut}, func(what answer, ctx context.Context, want error, label string) {
		srv := fakeprovider.New(s.T())
		resolved := s.preregistered(srv)
		client, armed := answersAt(srv.Client(), fakeprovider.PathToken, what, true)
		scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
		out, callback := s.consent(srv, scheme, resolved)
		armed.Store(true)

		_, _, err := scheme.Complete(ctx, core.CompleteInput{Ref: s.ref, Manifest: resolved, State: out.State, Query: callback})

		s.requireEndedBy(err, want, label)
	})
}

// A refresh whose answer fails as the context ends returns the context's error. It is still
// Uncertain, since the provider may have rotated the refresh token.
func (s *OAuth2CodeSuite) TestATokenAnswerThatFailsAsTheContextEndsNamesTheContextAtTheRefresh() {
	s.eachEnding([]answer{emptyOK, unreadableOK}, func(what answer, ctx context.Context, want error, label string) {
		srv := fakeprovider.New(s.T())
		resolved := s.preregistered(srv)
		client, armed := answersAt(srv.Client(), fakeprovider.PathToken, what, true)
		scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
		stored, _, err := s.connect(srv, scheme, resolved)
		s.Require().NoError(err, label)
		armed.Store(true)

		s.now = s.now.Add(fakeprovider.AccessTTL)
		_, _, err = scheme.Retrieve(ctx, stored, resolved, core.RetrieveOptions{})

		s.requireEndedBy(err, want, label)
		s.Equal(core.OutcomeUncertain, s.outcome(err).Kind, label)
	})
}

// While the context is live, a failed answer from a token endpoint reports what the provider did
// and does not mention a context.
func (s *OAuth2CodeSuite) TestATokenAnswerThatFailsInTimeNamesNoContext() {
	for what, text := range map[answer]string{emptyOK: "oauth2code: token: HTTP 200: not a JSON object: EOF", unreadableOK: "oauth2code: token: the router cannot read the answer of the provider"} {
		for _, timeout := range clientTimeouts {
			label := fmt.Sprintf(timeoutLabel, what, timeout)
			srv := fakeprovider.New(s.T())
			resolved := s.preregistered(srv)
			client, armed := answersAt(srv.Client(), fakeprovider.PathToken, what, false)
			client.Timeout = timeout
			scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
			out, callback := s.consent(srv, scheme, resolved)
			armed.Store(true)

			_, _, err := scheme.Complete(s.ctx, core.CompleteInput{Ref: s.ref, Manifest: resolved, State: out.State, Query: callback})

			s.Require().Error(err, label)
			s.Equal(text, err.Error(), label)
			s.NotErrorIs(err, context.DeadlineExceeded, label)
			s.NotErrorIs(err, context.Canceled, label)
		}
	}
}

// A refresh whose answer fails while its context is live is Uncertain, and its error says what
// the provider did and does not mention a context.
func (s *OAuth2CodeSuite) TestARefreshAnswerThatFailsInTimeNamesNoContext() {
	for what, text := range map[answer]string{
		emptyOK:      "uncertain: oauth2code: refresh: HTTP 200 without a readable token",
		unreadableOK: "uncertain: oauth2code: refresh: the router cannot read the answer of the provider",
	} {
		for _, timeout := range clientTimeouts {
			label := fmt.Sprintf(timeoutLabel, what, timeout)
			srv := fakeprovider.New(s.T())
			resolved := s.preregistered(srv)
			client, armed := answersAt(srv.Client(), fakeprovider.PathToken, what, false)
			client.Timeout = timeout
			scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
			stored, _, err := s.connect(srv, scheme, resolved)
			s.Require().NoError(err, label)
			armed.Store(true)

			s.now = s.now.Add(fakeprovider.AccessTTL)
			_, _, err = scheme.Retrieve(s.ctx, stored, resolved, core.RetrieveOptions{})

			s.Equal(core.OutcomeUncertain, s.outcome(err).Kind, label)
			s.Equal(text, err.Error(), label)
			s.NotErrorIs(err, context.DeadlineExceeded, label)
			s.NotErrorIs(err, context.Canceled, label)
		}
	}
}

// A revocation whose answer is unreadable as the context ends returns the context's error. An
// empty 200 still counts as revoked, since RFC 7009 section 2.2 has the client ignore the body.
func (s *OAuth2CodeSuite) TestATokenAnswerThatFailsAsTheContextEndsNamesTheContextAtTheRevocation() {
	s.eachEnding([]answer{unreadableOK}, func(what answer, ctx context.Context, want error, label string) {
		srv := fakeprovider.New(s.T())
		resolved := s.preregistered(srv)
		resolved.Endpoints["revoke"] = srv.URL + fakeprovider.PathRevoke
		client, armed := answersAt(srv.Client(), fakeprovider.PathRevoke, what, true)
		scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
		stored, _, err := s.connect(srv, scheme, resolved)
		s.Require().NoError(err, label)
		armed.Store(true)

		err = scheme.Revoke(ctx, stored, resolved)

		s.requireEndedBy(err, want, label)
	})
	srv := fakeprovider.New(s.T())
	resolved := s.preregistered(srv)
	resolved.Endpoints["revoke"] = srv.URL + fakeprovider.PathRevoke
	client, armed := answersAt(srv.Client(), fakeprovider.PathRevoke, emptyOK, true)
	scheme := s.scheme(client, oauth2code.Config{Clients: s.operator(srv), Now: s.clock})
	stored, _, err := s.connect(srv, scheme, resolved)
	s.Require().NoError(err)
	armed.Store(true)
	ctx, cancel := endings[0].make(s.ctx)
	defer cancel()

	s.NoError(scheme.Revoke(ctx, stored, resolved))
}
