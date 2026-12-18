//go:build integration

package egress_test

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/egress"
)

// shareAnswer is what the sandbox reads in the 429 of a check body past its sandbox's share of share bytes.
func shareAnswer(share int) string {
	return fmt.Sprintf("egress: too many request bodies in flight: the sandbox's requests hold %d bytes "+
		"of body, the most it may; wait for one to finish and try again", share)
}

// routerBudgetAnswer is what the sandbox reads in the 503 of a check body past the budget of every sandbox's bodies.
const routerBudgetAnswer = "egress: the proxy holds as many request bodies as it can just now; try again in a moment"

// checkedRequest is a request whose body a GraphQL, SQL or LFS check reads, and that the check lets through.
type checkedRequest struct {
	name, host, target, contentType, body string
	// grant gives credential's sandbox the read that has the check run.
	grant func(credential string)
	lfs   bool
}

// as has grant, which gives the test's own credential its reads, give them to credential instead.
func (s *ProxySuite) as(grant func()) func(credential string) {
	return func(credential string) {
		own := s.credential
		s.credential = credential
		defer func() { s.credential = own }()
		grant()
	}
}

func (s *ProxySuite) checkedRequests() []checkedRequest {
	as := s.as
	return []checkedRequest{
		{name: "the GraphQL check", host: "api.github.test", target: "/graphql", contentType: "application/json",
			body: `{"query":"query { viewer { login } }"}`, grant: as(func() { s.readGraphQL() })},
		{name: "the SQL check", host: "bigquery.github.test", target: "/bigquery/v2/projects/p/queries", contentType: "application/json",
			body: `{"query":"SELECT 1"}`, grant: as(func() { s.readBigQuery() })},
		{name: "the LFS check", host: "github.test", target: "/o/r.git/info/lfs/objects/batch", contentType: "application/vnd.git-lfs+json",
			body: lfsDownload, grant: as(s.readLFS), lfs: true},
	}
}

// serve has the suite's proxy server serve proxy.
func (s *ProxySuite) serve(proxy *egress.Proxy) {
	s.proxy.Close()
	s.proxy = httptest.NewServer(proxy)
	s.T().Cleanup(s.proxy.Close)
}

// holdShare sends c's request in a tunnel of credential's with a body declared keptBody long and stops after its
// first byte, so the check holds keptBody of the budget while it waits for the rest. It returns once the proxy holds
// held bytes of the budget in all.
func (s *ProxySuite) holdShare(proxy *egress.Proxy, credential string, c checkedRequest, held int64) *tls.Conn {
	conn := s.tunnelFor(credential, c.host, &tls.Config{})
	s.Require().NoError(conn.SetDeadline(time.Time{}), c.name)
	_, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: %s\r\n"+
		"Content-Length: %d\r\n\r\n{", c.target, c.host, s.placeholder, c.contentType, keptBody)
	s.Require().NoError(err, c.name)
	s.Eventually(func() bool { return proxy.KeptBodies() == held }, 5*time.Second, time.Millisecond,
		"%s: the stalled body holds its share", c.name)
	return conn
}

// sendChecked sends c's request whole by credential's sandbox and returns its status and answer.
func (s *ProxySuite) sendChecked(credential string, c checkedRequest) (int, string) {
	request := s.request(http.MethodPost, "https://"+c.host+c.target, "Bearer "+s.placeholder, c.body)
	request.Header.Set("Content-Type", c.contentType)
	client := s.sandbox(credential)
	defer client.CloseIdleConnections()
	response, answer, err := s.send(client, request)
	s.Require().NoError(err, c.name)
	return response.StatusCode, answer
}

// refusal is the body of the proxy's refusal of c with message.
func (c checkedRequest) refusal(message string) string {
	if c.lfs {
		return lfsErrorBody(message)
	}
	return message + "\n"
}

// TestACheckPastItsSandboxsShareOfTheBudgetIsRefused: a sandbox whose stalled check body holds its whole share of
// the budget of kept bodies gets 429 for its next check body, which reaches no host; the proxy counts it as
// denied_request and logs it. Another sandbox's check goes through meanwhile, and once the stalled body's tunnel
// closes the first sandbox's check goes through too. On the base (ea080c136) check bodies took nothing from the
// budget.
func (s *ProxySuite) TestACheckPastItsSandboxsShareOfTheBudgetIsRefused() {
	for _, c := range s.checkedRequests() {
		s.answerAt("")
		other := egress.NewCredential()
		c.grant(other)
		c.grant(s.credential)
		proxy := s.newProxy(s.store, func(options *egress.Options) {
			options.KeptBodies, options.SandboxKeptBodies = 4*keptBody, keptBody
		})
		s.serve(proxy)
		denied := s.requestCount(c.host, http.MethodPost, "denied_request", "4xx")
		held := s.holdShare(proxy, s.credential, c, keptBody)
		reached := len(s.dialed())

		status, answer := s.sendChecked(s.credential, c)

		s.Equal(http.StatusTooManyRequests, status, c.name)
		s.Equal(c.refusal(shareAnswer(keptBody)), answer, c.name)
		s.Equal(denied+1, s.requestCount(c.host, http.MethodPost, "denied_request", "4xx"), c.name)
		s.Len(s.dialed(), reached, "%s: the refused request reaches no host", c.name)
		status, _ = s.sendChecked(other, c)
		s.Equal(http.StatusOK, status, "%s: another sandbox's check goes through", c.name)
		_ = held.Close()
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			"%s: the closed tunnel gives its share back", c.name)
		status, _ = s.sendChecked(s.credential, c)
		s.Equal(http.StatusOK, status, "%s: the sandbox's check goes through once its share is back", c.name)
	}
	s.Contains(s.logs.String(), "refused a request body past the sandbox's share of the kept-body budget")
}

// TestACheckPastTheWholeBudgetIsRefused: when stalled check bodies hold the whole budget of kept bodies, the check
// body of a sandbox that holds one of them gets 503, which reaches no host; the proxy counts it as error and logs it.
// Once another sandbox's stalled body goes, the check goes through. On the base (ea080c136) check bodies took nothing
// from the budget.
func (s *ProxySuite) TestACheckPastTheWholeBudgetIsRefused() {
	for _, c := range s.checkedRequests() {
		s.answerAt("")
		other := egress.NewCredential()
		c.grant(other)
		c.grant(s.credential)
		proxy := s.newProxy(s.store, func(options *egress.Options) {
			options.KeptBodies, options.SandboxKeptBodies = 2*keptBody, 2*keptBody
		})
		s.serve(proxy)
		failed := s.requestCount(c.host, http.MethodPost, "error", "5xx")
		first := s.holdShare(proxy, s.credential, c, keptBody)
		second := s.holdShare(proxy, other, c, 2*keptBody)
		reached := len(s.dialed())

		status, answer := s.sendChecked(other, c)

		s.Equal(http.StatusServiceUnavailable, status, c.name)
		s.Equal(c.refusal(routerBudgetAnswer), answer, c.name)
		s.Equal(failed+1, s.requestCount(c.host, http.MethodPost, "error", "5xx"), c.name)
		s.Len(s.dialed(), reached, "%s: the refused request reaches no host", c.name)
		_ = first.Close()
		s.Eventually(func() bool { return proxy.KeptBodies() == keptBody }, 5*time.Second, 10*time.Millisecond,
			"%s: the closed tunnel gives its share back", c.name)
		status, _ = s.sendChecked(other, c)
		s.Equal(http.StatusOK, status, "%s: the check goes through once the budget has room", c.name)
		_ = second.Close()
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			"%s: the second tunnel gives its share back", c.name)
	}
	s.Contains(s.logs.String(), "refused a request body past the kept-body budget")
}

// TestACheckOfASandboxHoldingNothingGoesThroughWhenOthersFillTheBudget: stalled check bodies of other sandboxes hold
// the whole budget of kept bodies, and a sandbox that holds none still gets its check through, since it always gets
// one body, and its body gives its share back as any does. On the base (ea080c136) check bodies took nothing
// from the budget.
func (s *ProxySuite) TestACheckOfASandboxHoldingNothingGoesThroughWhenOthersFillTheBudget() {
	for _, c := range s.checkedRequests() {
		s.answerAt("")
		other := egress.NewCredential()
		c.grant(other)
		c.grant(s.credential)
		proxy := s.newProxy(s.store, func(options *egress.Options) {
			options.KeptBodies, options.SandboxKeptBodies = keptBody, keptBody
		})
		s.serve(proxy)
		held := s.holdShare(proxy, s.credential, c, keptBody)

		status, _ := s.sendChecked(other, c)

		s.Equal(http.StatusOK, status, "%s: a sandbox that holds nothing gets its check through", c.name)
		s.Eventually(func() bool { return proxy.KeptBodies() == keptBody }, 5*time.Second, 10*time.Millisecond,
			"%s: its body gave its share back", c.name)
		_ = held.Close()
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			"%s: the stalled body gave its share back once closed", c.name)
	}
}

// TestTheNextRunOfASandboxSharesItsShareOfTheBudget: the share of the budget is the sandbox's, not its run's
// credential's: when a run's record is gone, its stalled bodies still hold the share, and the next run of the same
// sandbox, with a credential of its own, gets 429 for a check while they do. The bodies are a GraphQL check's, or
// bodies kept to send again.
func (s *ProxySuite) TestTheNextRunOfASandboxSharesItsShareOfTheBudget() {
	graphQL := s.checkedRequests()[0]
	uploadPack := checkedRequest{name: "a body kept to send again", host: "api.github.test",
		target: "/o/r.git/git-upload-pack", contentType: "application/octet-stream"}
	for _, held := range []checkedRequest{graphQL, uploadPack} {
		s.answerAt("")
		grant := s.grant(s.placeholder, "api.github.test")
		grant.Reads = []core.SandboxRead{{Host: "api.github.test", Path: "/graphql", GraphQL: true},
			{Host: "api.github.test", Method: http.MethodPost, Path: "/*/*/git-upload-pack"}}
		first, next := egress.NewCredential(), egress.NewCredential()
		s.put(first, egress.Record{Session: s.session, Sandbox: "sandbox-one", Grants: []egress.Grant{grant}})
		s.put(next, egress.Record{Session: s.session, Sandbox: "sandbox-one", Grants: []egress.Grant{grant}})
		proxy := s.newProxy(s.store, func(options *egress.Options) {
			options.KeptBodies, options.SandboxKeptBodies = 4*keptBody, keptBody
		})
		s.serve(proxy)
		conn := s.holdShare(proxy, first, held, keptBody)
		s.Require().NoError(s.store.Delete(s.ctx, first), held.name)

		status, answer := s.sendChecked(next, graphQL)

		s.Equal(http.StatusTooManyRequests, status, "%s: the next run of the sandbox gets what is left of its share", held.name)
		s.Equal(shareAnswer(keptBody)+"\n", answer, held.name)
		_ = conn.Close()
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			held.name)
	}
}

// TestASQLRequestNoCheckReadsTakesNoShare: a jobs.query POST with a method override header is refused as a write
// before the SQL check reads its body, so it takes no share and gets the read-only 403 even when its sandbox's share
// is full.
func (s *ProxySuite) TestASQLRequestNoCheckReadsTakesNoShare() {
	c := s.checkedRequests()[1]
	open := s.metric("router_sandbox_egress_tunnels_open", nil)
	c.grant(s.credential)
	proxy := s.newProxy(s.store, func(options *egress.Options) {
		options.KeptBodies, options.SandboxKeptBodies = 4*keptBody, keptBody
	})
	s.serve(proxy)
	held := s.holdShare(proxy, s.credential, c, keptBody)
	request := s.request(http.MethodPost, "https://"+c.host+c.target, "Bearer "+s.placeholder, c.body)
	request.Header.Set("Content-Type", c.contentType)
	request.Header.Set("X-HTTP-Method-Override", "GET")

	client := s.sandbox(s.credential)
	defer client.CloseIdleConnections()
	response, _, err := s.send(client, request)

	s.Require().NoError(err)
	s.Equal(http.StatusForbidden, response.StatusCode)
	_ = held.Close()
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
		"the stalled body gave its share back once closed")
	client.CloseIdleConnections()
	s.Eventually(func() bool { return s.metric("router_sandbox_egress_tunnels_open", nil) == open }, 5*time.Second,
		10*time.Millisecond, "the tunnels are closed")
}

// TestChecksUnderTheBudgetGoThroughAsOnBase is the control: with the default budget, a sandbox's check bodies go
// through while another of its tunnels holds a stalled check body, and the budget is whole again afterwards. On the
// base (ea080c136) the same requests got 200 too.
func (s *ProxySuite) TestChecksUnderTheBudgetGoThroughAsOnBase() {
	for _, c := range s.checkedRequests() {
		s.answerAt("")
		c.grant(s.credential)
		proxy := s.newProxy(s.store)
		s.serve(proxy)
		held := s.holdShare(proxy, s.credential, c, keptBody)

		for range 3 {
			status, _ := s.sendChecked(s.credential, c)
			s.Equal(http.StatusOK, status, c.name)
		}

		_ = held.Close()
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond, c.name)
	}
}

// TestASandboxsShareIsAnEighthOfTheBudgetByDefault: with the default budget, eight stalled check bodies of 1 MiB hold a
// sandbox's whole share, 8 MiB, and its next check gets 429, while another sandbox's check goes through.
func (s *ProxySuite) TestASandboxsShareIsAnEighthOfTheBudgetByDefault() {
	c := s.checkedRequests()[0]
	other := egress.NewCredential()
	c.grant(other)
	c.grant(s.credential)
	proxy := s.newProxy(s.store)
	s.serve(proxy)
	for held := int64(1); held <= 8; held++ {
		conn := s.holdShare(proxy, s.credential, c, held*keptBody)
		defer conn.Close()
	}

	status, answer := s.sendChecked(s.credential, c)

	s.Equal(http.StatusTooManyRequests, status)
	s.Equal(c.refusal(shareAnswer(8<<20)), answer)
	status, _ = s.sendChecked(other, c)
	s.Equal(http.StatusOK, status, "another sandbox's check goes through")
}

// TestStalledBodiesOfOneSandboxKeepNoMoreThanItsShare: a body kept to send again takes from its sandbox's share too.
// With a share of one keptBody, a sandbox whose stalled body holds it gets its next body streamed to the host, while
// another sandbox's stalled body is still kept on that sandbox's own share.
func (s *ProxySuite) TestStalledBodiesOfOneSandboxKeepNoMoreThanItsShare() {
	other := egress.NewCredential()
	s.as(s.readsUploadPack)(other)
	s.readsUploadPack()
	proxy := s.newProxy(s.store, func(options *egress.Options) {
		options.KeptBodies, options.SandboxKeptBodies = 4*keptBody, keptBody
	})
	s.serve(proxy)
	arrived := make(chan string, 3)
	release := make(chan struct{})
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadFull(r.Body, make([]byte, 1))
		arrived <- r.URL.Path
		<-release
	})
	// The handlers end before the next test starts: they read the suite's fields.
	defer close(release)

	a := s.stalledFor(s.credential, "/o/a.git/git-upload-pack", false)
	defer a.Close()
	s.Eventually(func() bool { return proxy.KeptBodies() == keptBody }, 5*time.Second, time.Millisecond,
		"the first stalled body holds the sandbox's share")
	b := s.stalledFor(s.credential, "/o/b.git/git-upload-pack", false)
	defer b.Close()
	select {
	case path := <-arrived:
		s.Equal("/o/b.git/git-upload-pack", path)
	case <-time.After(5 * time.Second):
		s.Fail("the sandbox's second stalled body was kept past its share: the host got nothing from it")
	}
	c := s.stalledFor(other, "/o/c.git/git-upload-pack", false)
	defer c.Close()

	s.Eventually(func() bool { return proxy.KeptBodies() == 2*keptBody }, 5*time.Second, time.Millisecond,
		"another sandbox's stalled body is kept on its own share")
}

// TestACheckedBodyGivesItsShareBackOnceItReachedTheHost: a check body takes its share of the budget once, and gives it
// back once its request has reached the host and the host's answer has started, while the sandbox is still reading
// that answer. A second share taken for the same body, by resendable, would be held until the answer ends.
func (s *ProxySuite) TestACheckedBodyGivesItsShareBackOnceItReachedTheHost() {
	first, last := strings.Repeat("f", 32<<10), "and last"
	more := make(chan struct{})
	host := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		// The SQL check sends BigQuery a dry run first, which BigQuery answers with the statement's type.
		if strings.Contains(string(body), `"dryRun":true`) {
			_, _ = io.WriteString(w, `{"statementType":"SELECT"}`)
			return
		}
		_, _ = io.WriteString(w, first)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-more:
			_, _ = io.WriteString(w, last)
		case <-r.Context().Done():
		}
	}
	for _, c := range s.checkedRequests() {
		c.grant(s.credential)
		s.answering(host)
		proxy := s.newProxy(s.store)
		s.serve(proxy)
		request := s.request(http.MethodPost, "https://"+c.host+c.target, "Bearer "+s.placeholder, c.body)
		request.Header.Set("Content-Type", c.contentType)

		response, err := s.sandbox(s.credential).Do(request)
		s.Require().NoError(err, c.name)
		started := make([]byte, 1<<10)
		_, err = io.ReadFull(response.Body, started)
		s.Require().NoError(err, c.name)

		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			"%s: the body's share is given back while the answer streams", c.name)
		more <- struct{}{}
		rest, err := io.ReadAll(response.Body)
		s.Require().NoError(err, c.name)
		_ = response.Body.Close()
		s.Equal(first+last, string(started)+string(rest), c.name)
	}
}

// noRows is the fake BigQuery's answer to a query.
const noRows = `{"kind":"bigquery#queryResponse","jobComplete":true,"rows":[]}`

// dryRunOf returns what a dry run sent, or answers the query itself with noRows and says it was no dry run.
func dryRunOf(w http.ResponseWriter, r *http.Request) (sent string, dry bool) {
	got, _ := io.ReadAll(r.Body)
	if !strings.Contains(string(got), `"dryRun":true`) {
		_, _ = io.WriteString(w, noRows)
		return "", false
	}
	return string(got), true
}

// noRoomForCopy and noRoomForAnswer are what the log says of a SQL check whose dry run's copy or answer the budget
// has no room for.
const (
	noRoomForCopy   = `why="the kept-body budget has no room for the dry run's copy of the body"`
	noRoomForAnswer = `why="the kept-body budget has no room for the dry run's answer"`
)

// sqlCheckQuery is the SQL of sqlCheckBody.
var sqlCheckQuery = "SELECT 1 -- " + strings.Repeat("x", 10000-24)

// sqlCheckBody is a jobs.query body of 10,000 bytes, so the room a SQL check takes for its body, for the dry run's copy
// of it and for the dry run's answer each show in the budget.
var sqlCheckBody = `{"query":"` + sqlCheckQuery + `"}`

// sqlCheckCopy is the dry run's copy of sqlCheckBody that BigQuery gets: the same query with dryRun true.
var sqlCheckCopy = `{"dryRun":true,"query":"` + sqlCheckQuery + `"}`

// dryRunAnswer is a dry run's answer of 3,000 bytes that says statementType.
func dryRunAnswer(statementType string) string {
	tail := `","statementType":"` + statementType + `"}`
	return `{"schema":"` + strings.Repeat("s", 3000-11-len(tail)) + tail
}

// sendSQLCheck sends sqlCheckBody in a tunnel of the test's sandbox and returns the tunnel, whose answer the caller reads.
func (s *ProxySuite) sendSQLCheck() (*tls.Conn, *bufio.Reader) {
	return s.sendSQLCheckAs(s.credential, "Bearer "+s.placeholder, false)
}

// sendSQLCheckAs is sendSQLCheck in a tunnel of credential's, with authorization when it is not "", and with no length
// when chunked.
func (s *ProxySuite) sendSQLCheckAs(credential, authorization string, chunked bool) (*tls.Conn, *bufio.Reader) {
	conn := s.tunnelFor(credential, "bigquery.github.test", &tls.Config{})
	s.Require().NoError(conn.SetDeadline(time.Now().Add(30 * time.Second)))
	header := ""
	if authorization != "" {
		header = "Authorization: " + authorization + "\r\n"
	}
	framed := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(sqlCheckBody), sqlCheckBody)
	if chunked {
		framed = fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(sqlCheckBody), sqlCheckBody)
	}
	_, err := fmt.Fprintf(conn, "POST /bigquery/v2/projects/p/queries HTTP/1.1\r\nHost: bigquery.github.test\r\n%s"+
		"Content-Type: application/json\r\n%s", header, framed)
	s.Require().NoError(err)
	return conn, bufio.NewReader(conn)
}

// TestASQLChecksDryRunHoldsRoomForItsCopyAndItsAnswerUntilItEnds: while BigQuery sends the dry run's answer, the check
// holds room for its body, for the dry run's copy of the body and for the answer bytes read so far. All of it goes back
// however the dry run ends.
func (s *ProxySuite) TestASQLChecksDryRunHoldsRoomForItsCopyAndItsAnswerUntilItEnds() {
	s.readBigQuery()
	body := int64(len(sqlCheckBody))
	// first is the part of the answer BigQuery sends before it waits.
	const first = 1000
	ends := []struct {
		name string
		// status and answer are BigQuery's; want is the status the sandbox gets.
		status, want int
		answer       string
		// finish ends the dry run's answer once the test lets it; nil waits until the proxy ends the dry run.
		finish func(w http.ResponseWriter, answer string)
		// hangUp has the sandbox close its tunnel during the dry run.
		hangUp bool
		// dryRunTimeout is the proxy's limit for the dry run when the row needs a short one; 0 keeps the default.
		dryRunTimeout time.Duration
	}{
		{name: "a dry run that says SELECT", status: http.StatusOK, want: http.StatusOK, answer: dryRunAnswer("SELECT"),
			finish: func(w http.ResponseWriter, answer string) { _, _ = io.WriteString(w, answer[first:]) }},
		{name: "a dry run that says SCRIPT", status: http.StatusOK, want: http.StatusForbidden, answer: dryRunAnswer("SCRIPT"),
			finish: func(w http.ResponseWriter, answer string) { _, _ = io.WriteString(w, answer[first:]) }},
		{name: "a dry run BigQuery refuses", status: http.StatusBadRequest, want: http.StatusForbidden,
			answer: `{"error":{"message":"` + strings.Repeat("m", 3000-24) + `"}}`,
			finish: func(w http.ResponseWriter, answer string) { _, _ = io.WriteString(w, answer[first:]) }},
		{name: "a dry run whose answer is cut short", status: http.StatusOK, want: http.StatusForbidden, answer: dryRunAnswer("SELECT"),
			finish: func(w http.ResponseWriter, _ string) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}},
		{name: "a dry run that times out", status: http.StatusOK, want: http.StatusForbidden, answer: dryRunAnswer("SELECT"),
			dryRunTimeout: 3 * time.Second},
		{name: "a dry run whose sandbox hangs up", status: http.StatusOK, answer: dryRunAnswer("SELECT"), hangUp: true},
	}
	for _, end := range ends {
		arrived, next := make(chan string, 1), make(chan struct{})
		s.answering(func(w http.ResponseWriter, r *http.Request) {
			sent, dry := dryRunOf(w, r)
			if !dry {
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(end.answer)))
			w.WriteHeader(end.status)
			_, _ = io.WriteString(w, end.answer[:first])
			_ = http.NewResponseController(w).Flush()
			arrived <- string(sent)
			select {
			case <-next:
				if end.finish != nil {
					end.finish(w, end.answer)
				}
			case <-r.Context().Done():
			}
		})
		proxy := s.newProxy(s.store, func(options *egress.Options) {
			if end.dryRunTimeout > 0 {
				options.DryRunTimeout = end.dryRunTimeout
			}
		})
		s.serve(proxy)

		conn, answers := s.sendSQLCheck()
		var sent string
		select {
		case sent = <-arrived:
		case <-time.After(10 * time.Second):
			s.FailNow("the dry run did not reach BigQuery", end.name)
		}

		s.Equal(sqlCheckCopy, sent, end.name)
		held := body + int64(len(sent)) + first
		s.Eventually(func() bool { return proxy.KeptBodies() == held }, 5*time.Second, time.Millisecond,
			"%s: the check holds its body, the copy BigQuery got and the answer read so far", end.name)
		switch {
		case end.hangUp:
			_ = conn.Close()
		case end.finish != nil:
			close(next)
		}
		if !end.hangUp {
			status, got := s.readSQLCheck(conn, answers)
			s.Equal(end.want, status, end.name)
			if end.want == http.StatusForbidden {
				s.True(strings.HasSuffix(got, sqlRefused), "%s: %s", end.name, got)
			}
		}
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 10*time.Second, 10*time.Millisecond,
			"%s: the check gives all its room back", end.name)
	}
}

// TestASQLCheckWhoseDryRunFindsNoRoomGetsTheBudgetsRefusal: a SQL check takes room for the dry run's copy of its body
// and for the dry run's answer, as well as for its body. When either finds no room, the sandbox gets the refusal for a
// body past the budget: 429 past its sandbox's share, 503 past the whole budget. A check that fits to the byte goes
// through.
func (s *ProxySuite) TestASQLCheckWhoseDryRunFindsNoRoomGetsTheBudgetsRefusal() {
	stalled := s.checkedRequests()[1]
	// withCopy is the body and the dry run's copy of it that BigQuery gets.
	withCopy, answer := int64(len(sqlCheckBody)+len(sqlCheckCopy)), int64(len(dryRunAnswer("SELECT")))
	cases := []struct {
		name string
		// share is the sandbox's share. whole is 0, or the whole budget when the sandbox already holds another body.
		share, whole int64
		status       int
		refusal      string
		// reached is how many requests BigQuery got: the dry run, then the query.
		reached int
		// why is what the log says of a refusal.
		why string
	}{
		{name: "a check that fits its share to the byte", share: withCopy + answer, status: http.StatusOK, reached: 2},
		{name: "a copy past the sandbox's share", share: withCopy - 1, status: http.StatusTooManyRequests,
			refusal: shareAnswer(int(withCopy - 1)), reached: 0, why: noRoomForCopy},
		{name: "an answer past the sandbox's share", share: withCopy + answer - 1, status: http.StatusTooManyRequests,
			refusal: shareAnswer(int(withCopy + answer - 1)), reached: 1, why: noRoomForAnswer},
		{name: "a check that fits the whole budget to the byte", share: 8 << 20, whole: keptBody + withCopy + answer,
			status: http.StatusOK, reached: 2},
		{name: "a copy past the whole budget", share: 8 << 20, whole: keptBody + withCopy - 1,
			status: http.StatusServiceUnavailable, refusal: routerBudgetAnswer, reached: 0, why: noRoomForCopy},
		{name: "an answer past the whole budget", share: 8 << 20, whole: keptBody + withCopy + answer - 1,
			status: http.StatusServiceUnavailable, refusal: routerBudgetAnswer, reached: 1, why: noRoomForAnswer},
	}
	for _, c := range cases {
		fake := s.readBigQuery()
		fake.dryRunAnswers(http.StatusOK, dryRunAnswer("SELECT"))
		whole := c.whole
		if whole == 0 {
			whole = 64 << 20
		}
		proxy := s.newProxy(s.store, func(options *egress.Options) {
			options.KeptBodies, options.SandboxKeptBodies = whole, c.share
		})
		s.serve(proxy)
		var held *tls.Conn
		if c.whole != 0 {
			held = s.holdShare(proxy, s.credential, stalled, keptBody)
		}

		logged := strings.Count(s.logs.String(), c.why)
		conn, answers := s.sendSQLCheck()
		status, got := s.readSQLCheck(conn, answers)

		s.Equal(c.status, status, c.name)
		if c.refusal != "" {
			s.Equal(c.refusal+"\n", got, c.name)
			s.Equal(logged+1, strings.Count(s.logs.String(), c.why), "%s: the log says why", c.name)
		}
		s.Len(fake.requests(), c.reached, c.name)
		if held != nil {
			_ = held.Close()
		}
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			"%s: the check gives all its room back", c.name)
	}
}

// TestASQLCheckWhoseConnectionGivesNoTokenGivesItsRoomBack: a SQL check that ends before its dry run, as when the
// connection gives no token, sends BigQuery nothing and gives its body's room back.
func (s *ProxySuite) TestASQLCheckWhoseConnectionGivesNoTokenGivesItsRoomBack() {
	fake := s.readBigQuery()
	s.fail(errors.New("the provider is down"))
	proxy := s.newProxy(s.store)
	s.serve(proxy)

	conn, answers := s.sendSQLCheck()
	status, _ := s.readSQLCheck(conn, answers)

	s.Equal(http.StatusBadGateway, status)
	s.Empty(fake.requests())
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestChecksThatFitAnswerAsOnBase is the control: with the default budget, a GraphQL, a SQL and an LFS check get the
// same status and answer as before this change, and give all their room back.
func (s *ProxySuite) TestChecksThatFitAnswerAsOnBase() {
	// The test hosts echo the Authorization they got, the token in it turned back into the placeholder; the fake
	// BigQuery answers a query with no rows.
	echo := `{"authorization":"Bearer ` + s.placeholder + `"}`
	answers := map[string]string{
		"the GraphQL check": echo,
		"the SQL check":     noRows,
		"the LFS check":     echo,
	}
	for _, c := range s.checkedRequests() {
		s.answerAt("")
		c.grant(s.credential)
		proxy := s.newProxy(s.store)
		s.serve(proxy)

		status, answer := s.sendChecked(s.credential, c)

		s.Equal(http.StatusOK, status, c.name)
		s.Equal(answers[c.name], answer, c.name)
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond, c.name)
	}
}

// TestSQLChecksAtOnceHoldRoomForTheCopiesBigQueryGot: while their dry runs wait, SQL checks sent at once in one sandbox
// each hold room for their body and for the copy BigQuery got. A body with no length takes 1 MiB, and its copy takes
// only its own size, so five small ones still fit the sandbox's share and all go through, as they did before.
func (s *ProxySuite) TestSQLChecksAtOnceHoldRoomForTheCopiesBigQueryGot() {
	s.readBigQuery()
	rows := []struct {
		name   string
		checks int
		// chunked sends each body with no length; share is the room each body takes.
		chunked bool
		share   int64
	}{
		{name: "bodies with a length", checks: 4, share: int64(len(sqlCheckBody))},
		{name: "bodies with no length", checks: 5, chunked: true, share: keptBody},
	}
	for _, row := range rows {
		arrived, release := make(chan string, row.checks), make(chan struct{})
		s.answering(func(w http.ResponseWriter, r *http.Request) {
			sent, dry := dryRunOf(w, r)
			if !dry {
				return
			}
			arrived <- string(sent)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, dryRunAnswer("SELECT"))
		})
		proxy := s.newProxy(s.store)
		s.serve(proxy)

		var answers []*bufio.Reader
		var copies int64
		for range row.checks {
			_, answer := s.sendSQLCheckAs(s.credential, "Bearer "+s.placeholder, row.chunked)
			answers = append(answers, answer)
			select {
			case sent := <-arrived:
				copies += int64(len(sent))
			case <-time.After(10 * time.Second):
				s.FailNow("a dry run did not reach BigQuery", "%s: check %d", row.name, len(answers))
			}
		}

		s.Equal(int64(row.checks*len(sqlCheckCopy)), copies, row.name)
		s.Eventually(func() bool { return proxy.KeptBodies() == int64(row.checks)*row.share+copies }, 5*time.Second,
			time.Millisecond, "%s: the checks hold their bodies and the copies BigQuery got", row.name)
		close(release)
		for _, answer := range answers {
			response, err := http.ReadResponse(answer, nil)
			s.Require().NoError(err, row.name)
			got, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			s.Equal(http.StatusOK, response.StatusCode, row.name)
			s.Equal(noRows, string(got), row.name)
		}
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond,
			"%s: the checks give all their room back", row.name)
	}
}

// TestADryRunAnswerSentInTinyPartsTakesRoomForItsSize: a dry run's answer that BigQuery sends one byte at a time takes
// room for the bytes read, as an answer in one part does, and the check gives all of it back.
func (s *ProxySuite) TestADryRunAnswerSentInTinyPartsTakesRoomForItsSize() {
	s.readBigQuery()
	answer := dryRunAnswer("SELECT")
	arrived, next := make(chan struct{}, 1), make(chan struct{})
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, dry := dryRunOf(w, r)
		if !dry {
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
		for i := range len(answer) - 1 {
			_, _ = io.WriteString(w, answer[i:i+1])
			_ = http.NewResponseController(w).Flush()
		}
		arrived <- struct{}{}
		select {
		case <-next:
			_, _ = io.WriteString(w, answer[len(answer)-1:])
		case <-r.Context().Done():
		}
	})
	proxy := s.newProxy(s.store)
	s.serve(proxy)

	conn, answers := s.sendSQLCheck()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		s.FailNow("the dry run did not reach BigQuery")
	}
	held := int64(len(sqlCheckBody) + len(sqlCheckCopy) + len(answer) - 1)
	s.Eventually(func() bool { return proxy.KeptBodies() == held }, 5*time.Second, time.Millisecond,
		"the check holds its body, its copy and every byte of the answer read so far")
	close(next)
	status, _ := s.readSQLCheck(conn, answers)
	s.Equal(http.StatusOK, status)
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestASQLCheckWithoutThePlaceholderHoldsRoomForItsCopyAndItsAnswer: a SQL check that carries no placeholder, with no
// Authorization or with the sandbox's own, holds room for its copy and its answer while BigQuery answers, as one with
// the placeholder does.
func (s *ProxySuite) TestASQLCheckWithoutThePlaceholderHoldsRoomForItsCopyAndItsAnswer() {
	s.readBigQuery()
	const first = 1000
	answer := dryRunAnswer("SELECT")
	arrived, next := make(chan struct{}, 1), make(chan struct{})
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, dry := dryRunOf(w, r)
		if !dry {
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
		_, _ = io.WriteString(w, answer[:first])
		_ = http.NewResponseController(w).Flush()
		arrived <- struct{}{}
		select {
		case <-next:
			_, _ = io.WriteString(w, answer[first:])
		case <-r.Context().Done():
		}
	})
	proxy := s.newProxy(s.store)
	s.serve(proxy)
	held := int64(len(sqlCheckBody) + len(sqlCheckCopy) + first)
	for _, authorization := range []string{"", "Bearer ya29.the-sandboxs-own"} {
		conn, answers := s.sendSQLCheckAs(s.credential, authorization, false)
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			s.FailNow("the dry run did not reach BigQuery", authorization)
		}
		s.Eventually(func() bool { return proxy.KeptBodies() == held }, 5*time.Second, time.Millisecond,
			"%q: the check holds its body, its copy and the answer read so far", authorization)
		next <- struct{}{}
		status, _ := s.readSQLCheck(conn, answers)
		s.Equal(http.StatusOK, status, authorization)
		s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond, authorization)
	}
}

// TestASQLCheckWithoutThePlaceholderOfASandboxHoldingNothingGoesThrough: a SQL check with no placeholder, from a
// sandbox that holds nothing else, goes through while another sandbox's body fills the whole budget, dry run included.
func (s *ProxySuite) TestASQLCheckWithoutThePlaceholderOfASandboxHoldingNothingGoesThrough() {
	c := s.checkedRequests()[1]
	other := egress.NewCredential()
	c.grant(other)
	c.grant(s.credential)
	proxy := s.newProxy(s.store, func(options *egress.Options) {
		options.KeptBodies, options.SandboxKeptBodies = keptBody, 8<<20
	})
	s.serve(proxy)
	held := s.holdShare(proxy, s.credential, c, keptBody)
	conn, answers := s.sendSQLCheckAs(other, "Bearer ya29.the-sandboxs-own", false)
	status, _ := s.readSQLCheck(conn, answers)
	s.Equal(http.StatusOK, status)
	_ = held.Close()
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestADryRunBigQueryRefusesWhoseAnswerFindsNoRoomGetsTheBudgetsRefusal: when the answer of a dry run that BigQuery
// refuses is past the sandbox's share, the sandbox gets the budget's 429, not the 403 of the refusal.
func (s *ProxySuite) TestADryRunBigQueryRefusesWhoseAnswerFindsNoRoomGetsTheBudgetsRefusal() {
	fake := s.readBigQuery()
	answer := `{"error":{"message":"` + strings.Repeat("m", 3000-24) + `"}}`
	fake.dryRunAnswers(http.StatusBadRequest, answer)
	share := int64(len(sqlCheckBody) + len(sqlCheckCopy) + len(answer) - 1)
	proxy := s.newProxy(s.store, func(options *egress.Options) { options.SandboxKeptBodies = share })
	s.serve(proxy)
	conn, answers := s.sendSQLCheck()
	status, got := s.readSQLCheck(conn, answers)
	s.Equal(http.StatusTooManyRequests, status)
	s.Equal(shareAnswer(int(share))+"\n", got)
	s.Len(fake.requests(), 1)
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestTheEndOfADryRunsAnswerIsNotRefusedOnceTheBudgetFilledElsewhere: the end of an answer adds no bytes, so it is not
// refused when another sandbox's first body pushed the budget past its whole after the answer was read.
func (s *ProxySuite) TestTheEndOfADryRunsAnswerIsNotRefusedOnceTheBudgetFilledElsewhere() {
	c := s.checkedRequests()[1]
	other := egress.NewCredential()
	c.grant(other)
	c.grant(s.credential)
	answer := dryRunAnswer("SELECT")
	arrived, next := make(chan struct{}, 1), make(chan struct{})
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, dry := dryRunOf(w, r)
		if !dry {
			return
		}
		// With no Content-Length the answer is chunked, and its end comes only when the handler returns.
		_, _ = io.WriteString(w, answer)
		_ = http.NewResponseController(w).Flush()
		arrived <- struct{}{}
		select {
		case <-next:
		case <-r.Context().Done():
		}
	})
	whole := keptBody + int64(len(sqlCheckBody)+len(sqlCheckCopy)+len(answer))
	proxy := s.newProxy(s.store, func(options *egress.Options) {
		options.KeptBodies, options.SandboxKeptBodies = whole, 8<<20
	})
	s.serve(proxy)
	held := s.holdShare(proxy, s.credential, c, keptBody)
	conn, answers := s.sendSQLCheck()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		s.FailNow("the dry run did not reach BigQuery")
	}
	s.Eventually(func() bool { return proxy.KeptBodies() == whole }, 5*time.Second, time.Millisecond)
	elsewhere := s.holdShare(proxy, other, c, whole+keptBody)
	close(next)
	status, _ := s.readSQLCheck(conn, answers)
	s.Equal(http.StatusOK, status)
	_ = held.Close()
	_ = elsewhere.Close()
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestADryRunAnswerPastTheShareIsRefusedWithoutWaitingForItsEnd: the read of an answer stops at the first part the
// sandbox's share has no room for. The sandbox gets its 429 at once, and the dry run to BigQuery ends then, though
// BigQuery has not finished the answer.
func (s *ProxySuite) TestADryRunAnswerPastTheShareIsRefusedWithoutWaitingForItsEnd() {
	s.readBigQuery()
	const first = 1000
	answer := dryRunAnswer("SELECT")
	ended := make(chan struct{})
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, dry := dryRunOf(w, r)
		if !dry {
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
		_, _ = io.WriteString(w, answer[:first])
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(ended)
	})
	const dryRunTimeout = 20 * time.Second
	share := int64(len(sqlCheckBody) + len(sqlCheckCopy) + first - 1)
	proxy := s.newProxy(s.store, func(options *egress.Options) {
		options.SandboxKeptBodies, options.DryRunTimeout = share, dryRunTimeout
	})
	s.serve(proxy)
	start := time.Now()
	conn, answers := s.sendSQLCheck()
	status, got := s.readSQLCheck(conn, answers)
	s.Equal(http.StatusTooManyRequests, status)
	s.Equal(shareAnswer(int(share))+"\n", got)
	s.Less(time.Since(start), dryRunTimeout/2)
	select {
	case <-ended:
	case <-time.After(dryRunTimeout / 2):
		s.Fail("the dry run to BigQuery did not end with the refusal")
	}
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// holdDryRuns has the fake BigQuery hold the n-th dry run it gets until releases[n] closes, then answer SELECT; the last
// channel serves every later dry run. arrived gets a value for each dry run that reaches it. The result counts the
// requests that are no dry run, the queries the proxy let through.
func (s *ProxySuite) holdDryRuns(arrived chan struct{}, releases ...chan struct{}) *atomic.Int32 {
	var dryRuns, queries atomic.Int32
	answer := dryRunAnswer("SELECT")
	s.answering(func(w http.ResponseWriter, r *http.Request) {
		_, dry := dryRunOf(w, r)
		if !dry {
			queries.Add(1)
			return
		}
		release := releases[min(int(dryRuns.Add(1))-1, len(releases)-1)]
		arrived <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, answer)
	})
	return &queries
}

// waitForDryRuns waits until n more dry runs have reached the fake BigQuery.
func (s *ProxySuite) waitForDryRuns(arrived chan struct{}, n int) {
	for range n {
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			s.FailNow("a dry run did not reach BigQuery")
		}
	}
}

// readSQLCheck reads the sandbox's answer to a SQL check sent with sendSQLCheckAs and closes its tunnel.
func (s *ProxySuite) readSQLCheck(conn *tls.Conn, answers *bufio.Reader) (int, string) {
	response, err := http.ReadResponse(answers, nil)
	s.Require().NoError(err)
	got, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	_ = conn.Close()
	return response.StatusCode, string(got)
}

// TestASQLChecksSecondCopyIsRefusedWhenItsSandboxsFirstCheckFillsTheWholeBudget: the first check of a sandbox waits at
// BigQuery. The whole budget has room for the second check's body but not for its copy, and the sandbox holds
// another check, so the first-body rule does not cover the copy: the second check gets the 503 for the copy and
// reaches no host. The first check still goes through.
func (s *ProxySuite) TestASQLChecksSecondCopyIsRefusedWhenItsSandboxsFirstCheckFillsTheWholeBudget() {
	s.readBigQuery()
	body, cp := int64(len(sqlCheckBody)), int64(len(sqlCheckCopy))
	arrived, release, open := make(chan struct{}, 4), make(chan struct{}), make(chan struct{})
	close(open)
	queries := s.holdDryRuns(arrived, release, open)
	proxy := s.newProxy(s.store, func(options *egress.Options) { options.KeptBodies, options.SandboxKeptBodies = 2*body+cp, 8<<20 })
	s.serve(proxy)
	first, firstAnswers := s.sendSQLCheck()
	s.waitForDryRuns(arrived, 1)
	logged := strings.Count(s.logs.String(), noRoomForCopy)

	status, got := s.readSQLCheck(s.sendSQLCheck())
	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal(routerBudgetAnswer+"\n", got)
	s.Equal(logged+1, strings.Count(s.logs.String(), noRoomForCopy))
	s.Zero(queries.Load(), "the refused check reached no host")

	close(release)
	status, got = s.readSQLCheck(first, firstAnswers)
	s.Equal(http.StatusOK, status)
	s.Equal(noRows, got)
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestAChunkedSQLCheckOfASandboxHoldingNothingGoesThroughWhenOthersFillTheBudget: a chunked SQL check has no length, so
// its body takes 1 MiB. It is its sandbox's first check, so it goes through, dry run included, while another sandbox's
// body fills the whole budget.
func (s *ProxySuite) TestAChunkedSQLCheckOfASandboxHoldingNothingGoesThroughWhenOthersFillTheBudget() {
	c := s.checkedRequests()[1]
	other := egress.NewCredential()
	c.grant(other)
	c.grant(s.credential)
	proxy := s.newProxy(s.store, func(options *egress.Options) { options.KeptBodies, options.SandboxKeptBodies = keptBody, 8<<20 })
	s.serve(proxy)
	held := s.holdShare(proxy, s.credential, c, keptBody)
	status, got := s.readSQLCheck(s.sendSQLCheckAs(other, "Bearer "+s.placeholder, true))
	s.Equal(http.StatusOK, status, got)
	s.Equal(noRows, got)
	_ = held.Close()
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestADryRunAnswerIsRefusedWhenAnotherSandboxsCheckFillsTheWholeBudgetBeforeItIsRead: sandbox A holds two checks at
// BigQuery and the whole budget holds exactly those two. Sandbox B holds nothing, so its check goes through past the
// whole budget. When BigQuery then answers A's first check, A holds more than that check and the whole budget has no
// room: A gets the 503, and the query is not sent. Once that check has ended, A's second check and B's, each alone in
// its sandbox, go through.
func (s *ProxySuite) TestADryRunAnswerIsRefusedWhenAnotherSandboxsCheckFillsTheWholeBudgetBeforeItIsRead() {
	c := s.checkedRequests()[1]
	other := egress.NewCredential()
	c.grant(other)
	c.grant(s.credential)
	withCopy := int64(len(sqlCheckBody) + len(sqlCheckCopy))
	arrived := make(chan struct{}, 4)
	firstA, secondA, onlyB := make(chan struct{}), make(chan struct{}), make(chan struct{})
	queries := s.holdDryRuns(arrived, firstA, secondA, onlyB)
	proxy := s.newProxy(s.store, func(options *egress.Options) { options.KeptBodies, options.SandboxKeptBodies = 2*withCopy, 8<<20 })
	s.serve(proxy)
	first, firstAnswers := s.sendSQLCheckAs(s.credential, "Bearer "+s.placeholder, false)
	s.waitForDryRuns(arrived, 1)
	second, secondAnswers := s.sendSQLCheckAs(s.credential, "Bearer "+s.placeholder, false)
	s.waitForDryRuns(arrived, 1)
	third, thirdAnswers := s.sendSQLCheckAs(other, "Bearer "+s.placeholder, false)
	s.waitForDryRuns(arrived, 1)
	s.Eventually(func() bool { return proxy.KeptBodies() == 3*withCopy }, 5*time.Second, time.Millisecond)
	logged := strings.Count(s.logs.String(), noRoomForAnswer)

	close(firstA)
	status, got := s.readSQLCheck(first, firstAnswers)
	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal(routerBudgetAnswer+"\n", got)
	s.Equal(logged+1, strings.Count(s.logs.String(), noRoomForAnswer))
	s.Zero(queries.Load(), "the refused check reached no host")
	s.Eventually(func() bool { return proxy.KeptBodies() == 2*withCopy }, 5*time.Second, time.Millisecond,
		"the refused check gave all its room back")

	close(secondA)
	close(onlyB)
	for _, x := range []struct {
		conn    *tls.Conn
		answers *bufio.Reader
	}{{second, secondAnswers}, {third, thirdAnswers}} {
		status, got = s.readSQLCheck(x.conn, x.answers)
		s.Equal(http.StatusOK, status)
		s.Equal(noRows, got)
	}
	s.Eventually(func() bool { return proxy.KeptBodies() == 0 }, 5*time.Second, 10*time.Millisecond)
}
