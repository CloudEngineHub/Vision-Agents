//go:build integration

package egress_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/rueidis"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
)

// keptRequest is a request of code in the sandbox whose body the proxy reads whole before it puts the token on.
type keptRequest struct {
	name, host, path, authorization, contentType, body string
	// chunked sends the body with no declared length, as git does for a large upload-pack request.
	chunked bool
}

const (
	// uploadPackWant is the body of a git-upload-pack request that wants one object.
	uploadPackWant = "0032want 0123456789012345678901234567890123456789\n00000009done\n"
	// notAPlaceholder is a password that is no grant's placeholder.
	notAPlaceholder = "not-a-placeholder"
	// grantEnded and grantsUnreadable are the proxy's refusals once a run's grants are gone or cannot be read.
	grantEnded        = "egress: the sandbox's grant for this host has ended"
	grantsUnreadable  = "egress: the sandbox's grants cannot be read just now"
	logGrantsUnread   = "could not read a sandbox's grants"
	logRefusedToWrite = "refused a request that may write"
)

// readsWithABody gives the grant a GraphQL, SQL, LFS and upload-pack read, and answers every host with a fake
// BigQuery. It returns the fake, the stored record and one request for each read, plus an upload-pack request with no
// placeholder.
func (s *ProxySuite) readsWithABody() (*bigQuery, egress.Record, []keptRequest) {
	grant := s.grant(s.placeholder, "api.github.test", "bigquery.github.test", "github.test")
	grant.Reads = []core.SandboxRead{
		{Host: "api.github.test", Path: "/graphql", GraphQL: true},
		{Host: "bigquery.github.test", Path: "/bigquery/v2/projects/*/queries", SQL: true},
		{Host: "github.test", Path: "/*/*/info/lfs/objects/batch", LFS: true},
		{Host: "github.test", Method: http.MethodPost, Path: "/*/*/git-upload-pack"},
	}
	record := egress.Record{Session: s.session, Sandbox: s.sandboxID, Grants: []egress.Grant{grant}}
	s.put(s.credential, record)
	fake := &bigQuery{dryStatus: http.StatusOK, dryAnswer: `{"kind":"bigquery#queryResponse","statementType":"SELECT"}`}
	s.answering(fake.serve)
	git := basic("x-access-token", s.placeholder)
	return fake, record, []keptRequest{
		{name: "GraphQL", host: "api.github.test", path: "/graphql", authorization: "Bearer " + s.placeholder,
			contentType: "application/json", body: `{"query":"query { viewer { login } }"}`},
		{name: "SQL", host: "bigquery.github.test", path: "/bigquery/v2/projects/p/queries", authorization: "Bearer " + s.placeholder,
			contentType: "application/json", body: `{"query":"SELECT 1"}`},
		{name: "LFS", host: "github.test", path: "/o/r.git/info/lfs/objects/batch", authorization: git,
			contentType: "application/vnd.git-lfs+json", body: lfsDownload},
		{name: "upload-pack", host: "github.test", path: "/o/r.git/git-upload-pack", authorization: git,
			contentType: "application/x-git-upload-pack-request", body: uploadPackWant,
			chunked: true},
		{name: "upload-pack, no placeholder", host: "github.test", path: "/o/r.git/git-upload-pack",
			authorization: basic("x-access-token", notAPlaceholder), contentType: "application/x-git-upload-pack-request",
			body: uploadPackWant},
	}
}

// sendWithAGap sends c's headers in its own tunnel and calls between after the proxy has started to read the body (the
// server answers Expect: 100-continue). It then sends the body.
func (s *ProxySuite) sendWithAGap(c keptRequest, between func()) (*http.Response, string) {
	conn := s.tunnelFor(s.credential, c.host, &tls.Config{})
	length, body := fmt.Sprintf("Content-Length: %d", len(c.body)), c.body
	if c.chunked {
		length, body = "Transfer-Encoding: chunked", fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(c.body), c.body)
	}
	_, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\n%s\r\nExpect: 100-continue\r\n\r\n",
		c.path, c.host, c.authorization, c.contentType, length)
	s.Require().NoError(err, c.name)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	s.Require().NoError(err, c.name)
	s.Require().Equal(http.StatusContinue, response.StatusCode, c.name)
	between()
	_, err = io.WriteString(conn, body)
	s.Require().NoError(err, c.name)
	response, err = http.ReadResponse(reader, nil)
	s.Require().NoError(err, c.name)
	answer, err := io.ReadAll(response.Body)
	s.Require().NoError(err, c.name)
	s.read = append(s.read, string(answer))
	return response, string(answer)
}

// TestARequestWhoseRunEndsWhileItsBodyArrivesReachesNoHost: the proxy reads the grants again after the body, so a run
// that ended meanwhile sends nothing on, not even the SQL dry run.
func (s *ProxySuite) TestARequestWhoseRunEndsWhileItsBodyArrivesReachesNoHost() {
	fake, record, requests := s.readsWithABody()
	for _, c := range requests {
		s.put(s.credential, record)
		fake.forget()
		asked := s.asked

		response, answer := s.sendWithAGap(c, func() { s.Require().NoError(s.store.Delete(s.ctx, s.credential)) })

		contentType, ended := s.endedAnswer(c)
		s.Equal(http.StatusForbidden, response.StatusCode, c.name)
		s.Equal(contentType, response.Header.Get("Content-Type"), c.name)
		s.Equal(ended, answer, c.name)
		s.Empty(fake.requests(), c.name)
		s.Equal(asked, s.asked, "%s: no token was asked for", c.name)
	}
}

// TestARequestWhoseRunIsFollowedByTheNextReachesNoHost: the next run stores its record under a new credential. A
// request of the earlier run whose body ends later still reaches no host.
func (s *ProxySuite) TestARequestWhoseRunIsFollowedByTheNextReachesNoHost() {
	fake, next, requests := s.readsWithABody()
	c := requests[0]

	response, answer := s.sendWithAGap(c, func() {
		s.Require().NoError(s.store.Delete(s.ctx, s.credential))
		s.put(egress.NewCredential(), next)
	})

	_, ended := s.endedAnswer(c)
	s.Equal(http.StatusForbidden, response.StatusCode)
	s.Equal(ended, answer)
	s.Empty(fake.requests())
}

// TestATokenComesFromTheRecordInPlaceWhenTheBodyEnds: a record rewritten under the same credential while the body
// arrives decides the token. Its grant has another placeholder, so the request goes on without a token.
func (s *ProxySuite) TestATokenComesFromTheRecordInPlaceWhenTheBodyEnds() {
	fake, record, requests := s.readsWithABody()
	c := requests[0]
	grant := record.Grants[0]
	grant.Placeholder = "va_ph_another"
	record.Grants = []egress.Grant{grant}
	asked := s.asked

	response, _ := s.sendWithAGap(c, func() { s.put(s.credential, record) })

	s.Equal(http.StatusOK, response.StatusCode)
	s.Equal(asked, s.asked, "no token was asked for")
	got := fake.requests()
	s.Require().Len(got, 1)
	s.Equal(c.authorization, got[0].authorization)
	s.Equal(c.body, got[0].body)
}

// TestGrantsThatCannotBeReadOnceTheBodyIsReadSendNothingOn: when the grants cannot be read again after the body, the
// sandbox gets the 503 it gets when they cannot be read at the request's headers.
func (s *ProxySuite) TestGrantsThatCannotBeReadOnceTheBodyIsReadSendNothingOn() {
	fake, _, requests := s.readsWithABody()
	lost, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{os.Getenv("ROUTER_REDIS_ADDR")}, DisableCache: true})
	s.Require().NoError(err)
	s.proxy = httptest.NewServer(s.newProxy(egress.NewStore(lost)))
	s.T().Cleanup(s.proxy.Close)

	storeErrors := s.requestCount("api.github.test", http.MethodPost, "error", "5xx")

	response, answer := s.sendWithAGap(requests[0], lost.Close)

	s.Equal(http.StatusServiceUnavailable, response.StatusCode)
	s.Equal(grantsUnreadable+"\n", answer)
	s.Empty(fake.requests())
	s.Contains(s.logs.String(), logGrantsUnread)
	s.Equal(storeErrors+1, s.requestCount("api.github.test", http.MethodPost, "error", "5xx"))
}

// TestABodyCutShortAsItsRunEndsGetsTheAnswerItGotOnBase: a sandbox that closes its side in the middle of a body
// cancels the request. It gets the 502 of an upload-pack body cut short, the host gets nothing, and no store error is logged or
// counted.
func (s *ProxySuite) TestABodyCutShortAsItsRunEndsGetsTheAnswerItGotOnBase() {
	host := s.readsUploadPackAt()
	storeErrors, tokens := s.requestCount(host, http.MethodPost, "error", "5xx"), s.requestCount(host, http.MethodPost, "token", "5xx")
	conn := s.tunnelFor(s.credential, host, &tls.Config{})
	_, err := fmt.Fprintf(conn, "POST /o/r.git/git-upload-pack HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n"+
		"Transfer-Encoding: chunked\r\nExpect: 100-continue\r\n\r\n", host, s.placeholder)
	s.Require().NoError(err)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	s.Require().NoError(err)
	s.Require().Equal(http.StatusContinue, response.StatusCode)
	s.Require().NoError(s.store.Delete(s.ctx, s.credential))
	_, err = io.WriteString(conn, "4\r\n0000\r\n")
	s.Require().NoError(err)
	s.Require().NoError(conn.CloseWrite())

	response, err = http.ReadResponse(reader, nil)

	s.Require().NoError(err)
	_ = response.Body.Close()
	s.Equal(http.StatusBadGateway, response.StatusCode)
	s.Empty(s.granted.requests())
	s.NotContains(s.logs.String(), logGrantsUnread)
	s.Equal(storeErrors, s.requestCount(host, http.MethodPost, "error", "5xx"))
	s.Equal(tokens+1, s.requestCount(host, http.MethodPost, "token", "5xx"))
}

// TestABodyCutShortGetsTheAnswerOfItsKindAsItsRunEnds: a body cut short after the run ended gets the answer the base
// gave for its kind. A GraphQL or LFS part that fails its check gets the check's 403, else 502. SQL gets 403, upload-pack 502.
// No row reaches the host.
func (s *ProxySuite) TestABodyCutShortGetsTheAnswerOfItsKindAsItsRunEnds() {
	fake, record, requests := s.readsWithABody()
	want := map[string][2]int{"GraphQL": {403, 502}, "SQL": {403, 403}, "LFS": {403, 502},
		"upload-pack": {502, 502}, "upload-pack, no placeholder": {502, 502}}
	for _, c := range requests {
		for i, part := range []string{c.body[:len(c.body)/2], c.body} {
			row := fmt.Sprintf("%s, %d of %d bytes", c.name, len(part), len(c.body))
			s.put(s.credential, record)
			fake.forget()
			conn := s.tunnelFor(s.credential, c.host, &tls.Config{})
			_, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: %s\r\nContent-Type: %s\r\n"+
				"Content-Length: %d\r\nExpect: 100-continue\r\n\r\n", c.path, c.host, c.authorization, c.contentType, len(c.body)+10)
			s.Require().NoError(err, row)
			reader := bufio.NewReader(conn)
			response, err := http.ReadResponse(reader, nil)
			s.Require().NoError(err, row)
			s.Require().Equal(http.StatusContinue, response.StatusCode, row)
			s.Require().NoError(s.store.Delete(s.ctx, s.credential), row)
			_, err = io.WriteString(conn, part)
			s.Require().NoError(err, row)
			s.Require().NoError(conn.CloseWrite(), row)

			response, err = http.ReadResponse(reader, nil)

			s.Require().NoError(err, row)
			_ = response.Body.Close()
			s.Equal(want[c.name][i], response.StatusCode, row)
			s.Empty(fake.requests(), row)
			s.Require().NoError(conn.Close(), row)
		}
	}
}

// TestARequestWhoseBodyEndsDuringItsRunGoesOnAsOnBase: a request whose body ends while its run is on reaches the host,
// with the token when it carries a placeholder.
func (s *ProxySuite) TestARequestWhoseBodyEndsDuringItsRunGoesOnAsOnBase() {
	fake, _, requests := s.readsWithABody()
	sent := map[string]int{"GraphQL": 1, "SQL": 2, "LFS": 1, "upload-pack": 1, "upload-pack, no placeholder": 1}
	tokens := map[string]string{"GraphQL": "Bearer gho_first-token-of-the-connection", "SQL": "Bearer gho_first-token-of-the-connection",
		"LFS": basic("x-access-token", "gho_first-token-of-the-connection"), "upload-pack": basic("x-access-token", "gho_first-token-of-the-connection"),
		"upload-pack, no placeholder": basic("x-access-token", notAPlaceholder)}
	for _, c := range requests {
		fake.forget()

		response, answer := s.sendWithAGap(c, func() {})

		s.Equal(http.StatusOK, response.StatusCode, c.name)
		s.Equal(`{"kind":"bigquery#queryResponse","jobComplete":true,"rows":[]}`, answer, c.name)
		got := fake.requests()
		s.Require().Len(got, sent[c.name], c.name)
		last := got[len(got)-1]
		s.Equal(c.path, last.uri, c.name)
		s.Equal(tokens[c.name], last.authorization, c.name)
		s.Equal(c.body, last.body, c.name)
	}
}

// TestASandboxThatHangsUpDuringTheDryRunGetsNoQueryRun: a sandbox that hangs up during the dry run cancels the dry run.
// The query never runs, and no store error is logged or counted.
func (s *ProxySuite) TestASandboxThatHangsUpDuringTheDryRunGetsNoQueryRun() {
	s.readBigQuery()
	held, ran := make(chan struct{}), make(chan string, 1)
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"dryRun":true`) {
			ran <- string(body)
			return
		}
		close(held)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		_, _ = io.WriteString(w, `{"statementType":"SELECT"}`)
	})
	storeErrors := s.requestCount("bigquery.github.test", http.MethodPost, "error", "5xx")
	conn := s.tunnelFor(s.credential, "bigquery.github.test", &tls.Config{})
	body := `{"query":"SELECT 1"}`
	_, err := fmt.Fprintf(conn, "POST /bigquery/v2/projects/p/queries HTTP/1.1\r\nHost: bigquery.github.test\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", s.placeholder, len(body), body)
	s.Require().NoError(err)
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		s.FailNow("the dry run never reached BigQuery")
	}

	s.Require().NoError(conn.Close())

	s.Eventually(func() bool { return strings.Contains(s.logs.String(), logRefusedToWrite) }, 5*time.Second,
		time.Millisecond, "the proxy refuses the request once its dry run fails")
	s.Empty(ran)
	s.NotContains(s.logs.String(), logGrantsUnread)
	s.Equal(storeErrors, s.requestCount("bigquery.github.test", http.MethodPost, "error", "5xx"))
}

// endedAnswer is the Content-Type and the body of the proxy's refusal of c once its grant has ended: an LFS error under
// /info/lfs/, plain text elsewhere.
func (s *ProxySuite) endedAnswer(c keptRequest) (string, string) {
	if c.name == "LFS" {
		return "application/vnd.git-lfs+json", lfsErrorBody(grantEnded)
	}
	return "text/plain; charset=utf-8", grantEnded + "\n"
}

// streamedRequest is an upload-pack request whose body the proxy does not keep, so it streams to the host as it comes:
// a body past maxResentBody, a chunked one past it, or one the budget has no room for.
type streamedRequest struct {
	name string
	// size is the body's length, and first how much of it the sandbox sends before the host has the request.
	size, first int
	chunked     bool
	// placeholder sends the grant's placeholder; without it the password is no placeholder.
	placeholder bool
	// noRoom gives each sandbox's bodies one byte of the budget, so no body is kept.
	noRoom bool
	// http2 has the proxy reach the host over HTTP/2.
	http2 bool
}

var streamedRequests = []streamedRequest{
	{name: "Content-Length past 1 MiB", size: 1<<20 + 127, first: 64 << 10, placeholder: true},
	{name: "chunked past 1 MiB", size: 1<<20 + 8192, first: 1<<20 + 4096, chunked: true, placeholder: true},
	{name: "no room in the budget", size: 4096, first: 1024, placeholder: true, noRoom: true},
	{name: "Content-Length past 1 MiB, no placeholder", size: 1<<20 + 127, first: 64 << 10},
	{name: "Content-Length past 1 MiB, HTTP/2 host", size: 1<<20 + 127, first: 64 << 10, placeholder: true, http2: true},
	{name: "chunked past 1 MiB, HTTP/2 host", size: 1<<20 + 8192, first: 1<<20 + 4096, chunked: true, placeholder: true, http2: true},
}

// wholeRequests is a host that keeps the requests whose body reached it whole, and says when a request arrives. A
// request whose body ends early gets no answer, as the default host's.
type wholeRequests struct {
	mu      sync.Mutex
	whole   []seen
	arrived chan struct{}
	// protos are the protocols the requests came in, whole or not.
	protos []string
}

func (h *wholeRequests) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.protos = append(h.protos, r.Proto)
	h.mu.Unlock()
	select {
	case h.arrived <- struct{}{}:
	default:
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	h.mu.Lock()
	h.whole = append(h.whole, seen{Host: r.Host, Authorization: r.Header.Get("Authorization"), Body: string(body)})
	h.mu.Unlock()
	_, _ = io.WriteString(w, "ok")
}

func (h *wholeRequests) protocols() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.protos...)
}

// protos is the protocol c's one request reaches the host in.
func protos(c streamedRequest) []string {
	if c.http2 {
		return []string{"HTTP/2.0"}
	}
	return []string{"HTTP/1.1"}
}

func (h *wholeRequests) requests() []seen {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]seen(nil), h.whole...)
}

// stream sends c in a tunnel of its own: its headers and the first part of its body, then, once the request has reached
// the host, between and the rest of the body. It returns the proxy's answer.
func (s *ProxySuite) stream(c streamedRequest, host *wholeRequests, authorization string, between func()) (*http.Response, string) {
	if c.noRoom || c.http2 {
		s.proxy = httptest.NewServer(s.newProxy(s.store, func(options *egress.Options) {
			if c.noRoom {
				options.SandboxKeptBodies = 1
			}
			if c.http2 {
				options.Transport.(*http.Transport).ForceAttemptHTTP2 = true
			}
		}))
		s.T().Cleanup(s.proxy.Close)
	}
	conn := s.tunnelFor(s.credential, "github.test", &tls.Config{})
	s.Require().NoError(conn.SetDeadline(time.Now().Add(10*time.Second)), c.name)
	body := strings.Repeat("0", c.size)
	length, first, rest := fmt.Sprintf("Content-Length: %d", c.size), body[:c.first], body[c.first:]
	if c.chunked {
		length = "Transfer-Encoding: chunked"
		first = fmt.Sprintf("%x\r\n%s\r\n", len(first), first)
		rest = fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(rest), rest)
	}
	_, err := fmt.Fprintf(conn, "POST /o/r.git/git-upload-pack HTTP/1.1\r\nHost: github.test\r\nAuthorization: %s\r\n"+
		"Content-Type: application/x-git-upload-pack-request\r\n%s\r\n\r\n%s", authorization, length, first)
	s.Require().NoError(err, c.name)
	select {
	case <-host.arrived:
	case <-time.After(5 * time.Second):
		s.FailNow("the request never reached the host", c.name)
	}
	between()
	_, err = io.WriteString(conn, rest)
	s.Require().NoError(err, c.name)
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	s.Require().NoError(err, c.name)
	answer, err := io.ReadAll(response.Body)
	s.Require().NoError(err, c.name)
	s.read = append(s.read, string(answer))
	return response, string(answer)
}

// streamedReads gives the grant an upload-pack read on github.test and answers it with host. It returns the record and
// the Authorization of c.
func (s *ProxySuite) streamedReads(c streamedRequest, host *wholeRequests) (egress.Record, string) {
	grant := s.grant(s.placeholder, "github.test")
	grant.Reads = []core.SandboxRead{{Host: "github.test", Method: http.MethodPost, Path: "/*/*/git-upload-pack"}}
	record := egress.Record{Session: s.session, Sandbox: s.sandboxID, Grants: []egress.Grant{grant}}
	s.put(s.credential, record)
	if c.http2 {
		server := httptest.NewUnstartedServer(http.HandlerFunc(host.serve))
		server.EnableHTTP2 = true
		server.TLS = &tls.Config{Certificates: []tls.Certificate{sign(s.T(), s.upstreamCA, s.upstreamKey, "*.github.test", "github.test")}}
		server.StartTLS()
		s.T().Cleanup(server.Close)
		s.answerAt(server.Listener.Addr().String())
	} else {
		s.answering(host.serve)
	}
	if c.placeholder {
		return record, basic("x-access-token", s.placeholder)
	}
	return record, basic("x-access-token", notAPlaceholder)
}

// TestAStreamedBodyWhoseRunEndsFirstIsNotSentWhole: the proxy reads the grants again before it sends the last byte of
// a body it streams. When the run ended meanwhile, the host never gets the request whole, and the sandbox gets the
// refusal of a grant that has ended.
func (s *ProxySuite) TestAStreamedBodyWhoseRunEndsFirstIsNotSentWhole() {
	for _, c := range streamedRequests {
		host := &wholeRequests{arrived: make(chan struct{}, 1)}
		_, authorization := s.streamedReads(c, host)

		response, answer := s.stream(c, host, authorization, func() { s.Require().NoError(s.store.Delete(s.ctx, s.credential)) })

		s.Equal(http.StatusForbidden, response.StatusCode, c.name)
		s.Equal(grantEnded+"\n", answer, c.name)
		s.Zero(len(host.requests()), "%s: requests the host got whole", c.name)
		s.Equal(protos(c), host.protocols(), c.name)
	}
}

// TestAStreamedBodyThatEndsDuringItsRunGoesOn: a body the proxy streams whose run is still on when it ends reaches the
// host whole, with the token when it carries the placeholder.
func (s *ProxySuite) TestAStreamedBodyThatEndsDuringItsRunGoesOn() {
	for _, c := range streamedRequests {
		host := &wholeRequests{arrived: make(chan struct{}, 1)}
		_, authorization := s.streamedReads(c, host)
		sent := basic("x-access-token", notAPlaceholder)
		if c.placeholder {
			sent = basic("x-access-token", "gho_first-token-of-the-connection")
		}

		response, answer := s.stream(c, host, authorization, func() {})

		s.Equal(http.StatusOK, response.StatusCode, c.name)
		s.Equal("ok", answer, c.name)
		got := host.requests()
		s.Require().Len(got, 1, c.name)
		s.Equal(sent, got[0].Authorization, c.name)
		s.Len(got[0].Body, c.size, c.name)
		s.Equal(protos(c), host.protocols(), c.name)
	}
}

// TestARequestWhoseRunEndsWhileItsTokenIsResolvedReachesNoHost: the proxy reads the grants again once it has the
// token, so a run that ended while the connection gave it sends nothing on.
func (s *ProxySuite) TestARequestWhoseRunEndsWhileItsTokenIsResolvedReachesNoHost() {
	grant := s.grant(s.placeholder, "api.github.test", "github.test")
	grant.Reads = []core.SandboxRead{{Host: "github.test", Method: http.MethodPost, Path: "/*/*/git-upload-pack"}}
	record := egress.Record{Session: s.session, Sandbox: s.sandboxID, Grants: []egress.Grant{grant}}
	s.mu.Lock()
	s.resolving = func(context.Context) { s.NoError(s.store.Delete(s.ctx, s.credential)) }
	s.mu.Unlock()
	for _, request := range []*http.Request{
		s.request(http.MethodGet, "https://api.github.test/echo", "Bearer "+s.placeholder, ""),
		s.request(http.MethodPost, "https://github.test/o/r.git/git-upload-pack", basic("x-access-token", s.placeholder), uploadPackWant),
	} {
		s.put(s.credential, record)
		s.granted.forget()

		response, answer, err := s.send(s.sandbox(s.credential), request)

		s.Require().NoError(err, request.Method)
		s.Equal(http.StatusForbidden, response.StatusCode, request.Method)
		s.Equal(grantEnded+"\n", answer, request.Method)
		s.Empty(s.granted.requests(), request.Method)
	}
}

// TestARequestWhoseRunGoesOnWhileItsTokenIsResolvedGetsTheToken: the read after the token lets a request of a run
// still on through, with the token.
func (s *ProxySuite) TestARequestWhoseRunGoesOnWhileItsTokenIsResolvedGetsTheToken() {
	var resolved atomic.Int32
	s.mu.Lock()
	s.resolving = func(context.Context) { resolved.Add(1) }
	s.mu.Unlock()

	response, _ := s.get("Bearer " + s.placeholder)

	s.Equal(http.StatusOK, response.StatusCode)
	s.Equal(int32(1), resolved.Load())
	s.Equal([]string{"Bearer gho_first-token-of-the-connection"}, s.granted.authorizations())
}

// TestAStreamedBodyWhoseGrantsCannotBeReadAtItsEndIsNotSentWhole: when the grants cannot be read before the last byte
// of a streamed body, the host never gets the request whole, and the sandbox gets the 503 it gets when they cannot be
// read at the request's headers. The request is counted under its own decision.
func (s *ProxySuite) TestAStreamedBodyWhoseGrantsCannotBeReadAtItsEndIsNotSentWhole() {
	c := streamedRequests[0]
	host := &wholeRequests{arrived: make(chan struct{}, 1)}
	_, authorization := s.streamedReads(c, host)
	lost, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{os.Getenv("ROUTER_REDIS_ADDR")}, DisableCache: true})
	s.Require().NoError(err)
	s.proxy = httptest.NewServer(s.newProxy(egress.NewStore(lost)))
	s.T().Cleanup(s.proxy.Close)
	tokens := s.requestCount("github.test", http.MethodPost, "token", "5xx")

	response, answer := s.stream(c, host, authorization, lost.Close)

	s.Equal(http.StatusServiceUnavailable, response.StatusCode)
	s.Equal(grantsUnreadable+"\n", answer)
	s.Zero(len(host.requests()), "requests the host got whole")
	s.Contains(s.logs.String(), logGrantsUnread)
	s.Equal(tokens+1, s.requestCount("github.test", http.MethodPost, "token", "5xx"))
}

// TestASQLRequestWhoseRunEndsWhileItsTokenIsResolvedSendsNoDryRun: the read after the token comes before the dry run,
// which carries the token too, so BigQuery gets nothing.
func (s *ProxySuite) TestASQLRequestWhoseRunEndsWhileItsTokenIsResolvedSendsNoDryRun() {
	fake, _, requests := s.readsWithABody()
	s.mu.Lock()
	s.resolving = func(context.Context) { s.NoError(s.store.Delete(s.ctx, s.credential)) }
	s.mu.Unlock()

	response, answer := s.sendWithAGap(requests[1], func() {})

	s.Equal(http.StatusForbidden, response.StatusCode)
	s.Equal(grantEnded+"\n", answer)
	s.Empty(fake.requests())
}

// TestARecordRewrittenWhileTheTokenIsResolvedDecidesIt: a record rewritten under the same credential while the token
// is resolved, whose grant is another one (placeholder, connection, binding or scheme), no longer places the grant the
// token was resolved for, so the request reaches no host.
func (s *ProxySuite) TestARecordRewrittenWhileTheTokenIsResolvedDecidesIt() {
	for name, change := range rewrites() {
		s.put(s.credential, egress.Record{Session: s.session, Sandbox: s.sandboxID, Grants: []egress.Grant{s.grant(s.placeholder, "api.github.test")}})
		s.granted.forget()
		rewritten := s.grant(s.placeholder, "api.github.test")
		change(&rewritten)
		s.mu.Lock()
		s.resolving = func(context.Context) {
			s.NoError(s.store.Put(s.ctx, s.credential, egress.Record{Session: s.session, Sandbox: s.sandboxID,
				Grants: []egress.Grant{rewritten}}, time.Minute))
		}
		s.mu.Unlock()

		response, answer := s.get("Bearer " + s.placeholder)

		s.Equal(http.StatusForbidden, response.StatusCode, name)
		s.Equal(grantEnded+"\n", answer, name)
		s.Empty(s.granted.requests(), name)
	}
}

// rewrites are the changes to a grant that make it another grant than the one a token was resolved for. With another
// placeholder, placed finds no grant and returns the zero Grant, whose empty connection differs too: the row holds
// whichever of the two clauses refuses it.
func rewrites() map[string]func(*egress.Grant) {
	return map[string]func(*egress.Grant){
		"another placeholder": func(g *egress.Grant) { g.Placeholder = "va_ph_another" },
		"another connection":  func(g *egress.Grant) { g.Connection.ConnectionID = "connection-2" },
		"another binding":     func(g *egress.Grant) { g.Binding = "github-other" },
		"another scheme":      func(g *egress.Grant) { g.Scheme = "basic" },
	}
}

// TestARecordRewrittenDuringTheDryRunDecidesTheQuery: the read after the dry run checks the grant the token was resolved
// for as the read after the token does, so a record rewritten meanwhile runs no query.
func (s *ProxySuite) TestARecordRewrittenDuringTheDryRunDecidesTheQuery() {
	for name, change := range rewrites() {
		grant := s.grant(s.placeholder, "bigquery.github.test")
		grant.Reads = []core.SandboxRead{{Host: "bigquery.github.test", Path: "/bigquery/v2/projects/*/queries", SQL: true}}
		s.put(s.credential, egress.Record{Session: s.session, Sandbox: s.sandboxID, Grants: []egress.Grant{grant}})
		rewritten := grant
		change(&rewritten)
		ran := make(chan string, 1)
		s.answering(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"dryRun":true`) {
				ran <- string(body)
				return
			}
			s.NoError(s.store.Put(s.ctx, s.credential, egress.Record{Session: s.session, Sandbox: s.sandboxID,
				Grants: []egress.Grant{rewritten}}, time.Minute))
			_, _ = io.WriteString(w, `{"statementType":"SELECT"}`)
		})

		request := s.request(http.MethodPost, "https://bigquery.github.test/bigquery/v2/projects/p/queries", "Bearer "+s.placeholder,
			`{"query":"SELECT 1"}`)
		request.Header.Set("Content-Type", "application/json")

		response, answer, err := s.send(s.sandbox(s.credential), request)

		s.Require().NoError(err, name)
		s.Equal(http.StatusForbidden, response.StatusCode, name)
		s.Equal(grantEnded+"\n", answer, name)
		s.Empty(ran, name)
	}
}

// TestASandboxThatHangsUpWhileItsTokenIsResolvedReachesNoHost: a sandbox that hangs up while the connection gives the
// token cancels its request. The proxy skips the read after the token, the request reaches no host, and no store error
// is logged.
func (s *ProxySuite) TestASandboxThatHangsUpWhileItsTokenIsResolvedReachesNoHost() {
	proxy := s.newProxy(s.store)
	s.proxy = httptest.NewServer(proxy)
	s.T().Cleanup(s.proxy.Close)
	conn := s.tunnelFor(s.credential, "api.github.test", &tls.Config{})
	cancelled := make(chan bool, 1)
	s.mu.Lock()
	s.resolving = func(ctx context.Context) {
		_ = conn.Close()
		select {
		case <-ctx.Done():
			cancelled <- true
		case <-time.After(5 * time.Second):
			cancelled <- false
		}
	}
	s.mu.Unlock()
	_, err := fmt.Fprintf(conn, "GET /echo HTTP/1.1\r\nHost: api.github.test\r\nAuthorization: Bearer %s\r\n\r\n", s.placeholder)
	s.Require().NoError(err)

	s.Require().True(<-cancelled, "the request was cancelled while its token was resolved")

	s.Eventually(func() bool { return proxy.OpenTunnels() == 0 }, 5*time.Second, time.Millisecond, "the request is done")
	s.Empty(s.granted.requests())
	s.NotContains(s.logs.String(), logGrantsUnread)
}

// TestAStreamedBodyWhoseGrantIsRewrittenFirstIsNotSentWhole: the read before a streamed body's last bytes checks the
// grant as the read after the token does, so a record rewritten meanwhile to another grant ends the request first.
func (s *ProxySuite) TestAStreamedBodyWhoseGrantIsRewrittenFirstIsNotSentWhole() {
	c := streamedRequests[0]
	for name, change := range rewrites() {
		host := &wholeRequests{arrived: make(chan struct{}, 1)}
		record, authorization := s.streamedReads(c, host)
		rewritten := record
		rewritten.Grants = []egress.Grant{record.Grants[0]}
		change(&rewritten.Grants[0])

		response, answer := s.stream(c, host, authorization, func() { s.put(s.credential, rewritten) })

		s.Equal(http.StatusForbidden, response.StatusCode, name)
		s.Equal(grantEnded+"\n", answer, name)
		s.Zero(len(host.requests()), "%s: requests the host got whole", name)
	}
}
