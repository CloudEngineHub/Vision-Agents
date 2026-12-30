package metagraph

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/suite"
)

// ClientSuite is how a request to Graph fails, which page is read after one, and what of Meta's
// error answer is kept. Reading and sending a template end to end is WhatsAppChannelSuite's in
// internal/api.
type ClientSuite struct {
	suite.Suite
}

func TestClientSuite(t *testing.T) {
	suite.Run(t, new(ClientSuite))
}

// The last page has no paging.next, or no paging at all.
func (s *ClientSuite) TestTheLastPageHasNoNext() {
	for _, answer := range []string{`{"data": []}`, `{"data": [], "paging": {"cursors": {"before": "a", "after": "b"}}}`} {
		next, err := nextPage([]byte(answer))

		s.NoError(err, answer)
		s.Empty(next, answer)
	}
}

// A next page on Graph's own host over HTTPS is followed as Meta wrote it.
func (s *ClientSuite) TestANextPageOnGraphIsFollowed() {
	next, err := nextPage([]byte(`{"paging": {"next": "https://graph.facebook.com/v25.0/1/message_templates?name=a&after=MjQZD%3D"}}`))

	s.Require().NoError(err)
	s.Equal("https://graph.facebook.com/v25.0/1/message_templates?name=a&after=MjQZD%3D", next)
}

// A token in a next page's query is dropped, since the client sends its own in a header and an
// error that names the URL would hold it. Defect caught: page 2 times out and the error, the log
// and the model's tool result hold the line's token.
func (s *ClientSuite) TestATokenInANextPageIsDropped() {
	next, err := nextPage([]byte(`{"paging": {"next": "https://graph.facebook.com/v25.0/1/message_templates?access_token=synthetic-token&after=MjQZD"}}`))

	s.Require().NoError(err)
	s.Equal("https://graph.facebook.com/v25.0/1/message_templates?after=MjQZD", next)
}

// A next page with user info before Graph's host is refused, like a page on another host. Defect
// caught: a link with user info before Graph's host is followed, so a credential Meta (or a proxy
// in front of it) put in the link travels with the request and into the URL. The link is built in
// code, so no credential-shaped literal sits in the file.
func (s *ClientSuite) TestANextPageWithUserInfoIsRefused() {
	link := url.URL{Scheme: "https", Host: host, Path: "/v25.0/1/message_templates", RawQuery: "after=b", User: url.UserPassword("synthetic-user", "synthetic-pass")}
	next, err := nextPage([]byte(`{"paging": {"next": "` + link.String() + `"}}`))

	s.Require().Error(err)
	s.NotContains(err.Error(), "synthetic-pass")
	s.Empty(next)
}

// A next page whose query cannot be read is refused, since the pair the reader would drop could
// be the token, and the URL would then reach Meta, the error and the log with it. Defect caught:
// the query is read with Query(), which drops an unreadable pair, so «access_token=...;x=1» keeps
// the token.
func (s *ClientSuite) TestANextPageWhoseQueryCannotBeReadIsRefused() {
	for _, query := range []string{"access_token=synthetic-token;x=1&after=b", "after=b&access_token=synthetic-token%zz", "after=b;access_token=synthetic-token"} {
		next, err := nextPage([]byte(`{"paging": {"next": "https://graph.facebook.com/v25.0/1/message_templates?` + query + `"}}`))

		s.Require().Error(err, query)
		s.NotContains(err.Error(), "synthetic-token", query)
		s.Empty(next, query)
	}
}

// A request that fails names the host alone, whatever net/http says about the failure. Defect
// caught: a redirect to a Location header that cannot be parsed, which net/http quotes in its
// error, reaches the error, the log and the model's tool result.
func (s *ClientSuite) TestARequestThatFailsNamesOnlyTheHost() {
	badLocation := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://other.example/%zz?marker=synthetic-marker")
		w.WriteHeader(http.StatusFound)
	}))
	defer badLocation.Close()

	_, err := New(http.DefaultClient, time.Minute).do(s.T().Context(), http.MethodGet, badLocation.URL+"/page?after=b", nil)

	s.Require().Error(err)
	s.NotContains(err.Error(), "synthetic-marker")
	s.NotContains(err.Error(), "other.example")
	s.Contains(err.Error(), strings.TrimPrefix(badLocation.URL, "http://"))
}

// A request that fails names no path or query. From the second page on the URL is the paging.next
// Meta wrote, and its query can hold a token. Defect caught: the error names request.URL, not
// request.URL.Host, so a page-2 URL with its query reaches the error, the log and the tool result.
func (s *ClientSuite) TestAFailedRequestNamesNoPathOrQuery() {
	badLocation := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://other.example/%zz")
		w.WriteHeader(http.StatusFound)
	}))
	defer badLocation.Close()

	_, err := New(http.DefaultClient, time.Minute).do(s.T().Context(), http.MethodGet, badLocation.URL+"/synthetic-path?after=synthetic-cursor", nil)

	s.Require().Error(err)
	s.NotContains(err.Error(), "synthetic-path")
	s.NotContains(err.Error(), "synthetic-cursor")
}

// A request whose transport fails with a *url.Error of a request of its own, such as a token
// refresh, does not name that request's URL. Defect caught: the inner *url.Error kept as a
// net.Error, with a URL that can hold a token.
func (s *ClientSuite) TestARequestThatFailsInsideItsTransportNamesNoURL() {
	inner := &url.Error{Op: "Post", URL: "https://token.example/refresh?access_token=synthetic-secret", Err: errors.New("synthetic failure")}
	client := &http.Client{Transport: failingTransport{err: fmt.Errorf("refresh the token: %w", inner)}}

	_, err := New(client, time.Minute).do(s.T().Context(), http.MethodGet, "https://graph.example/page", nil)

	s.Require().ErrorIs(err, errUnshownFailure)
	s.Contains(err.Error(), "the request failed, and its error text is left out because it can contain a URL")
	s.NotContains(err.Error(), "synthetic-secret")
	s.NotContains(err.Error(), "token.example")
	s.Contains(err.Error(), "graph.example")
}

// A request that fails to connect, or whose context was cancelled, keeps that error, since it
// names no URL. Defect caught: every failure replaced by one fixed text, so the log no longer says
// whether Meta refused the connection or the session ended.
func (s *ClientSuite) TestARequestKeepsAConnectionOrContextError() {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, err := New(http.DefaultClient, time.Minute).do(s.T().Context(), http.MethodGet, closed.URL+"/page?after=b", nil)
	var network net.Error
	s.Require().ErrorAs(err, &network)
	s.NotErrorIs(err, errUnshownFailure)

	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()
	_, err = New(http.DefaultClient, time.Minute).do(ctx, http.MethodGet, closed.URL+"/page?after=b", nil)
	s.ErrorIs(err, context.Canceled)
}

// The line's token goes with the next page, so a next page anywhere but Graph over HTTPS is
// refused: plain HTTP, another host, a host that only starts with Graph's, and a URL whose
// Graph part is a user name.
func (s *ClientSuite) TestANextPageAnywhereElseIsRefused() {
	for _, next := range []string{
		"http://graph.facebook.com/v25.0/1/message_templates?after=b",
		"https://example.com/v25.0/1/message_templates?after=b",
		"https://graph.facebook.com.example/v25.0/1/message_templates?after=b",
		"https://graph.facebook.com@example.com/v25.0/1/message_templates?after=b",
		"/v25.0/1/message_templates?after=b",
	} {
		_, err := nextPage([]byte(`{"paging": {"next": "` + next + `"}}`))

		s.Error(err, next)
	}
}

// An answer that is not JSON, or whose paging is of the wrong type, has no page to follow.
func (s *ClientSuite) TestAnAnswerItCannotReadIsAnError() {
	for _, answer := range []string{`<html>`, `{"paging": "next"}`, `{"paging": {"next": 1}}`} {
		_, err := nextPage([]byte(answer))

		s.Error(err, answer)
	}
}

// failingTransport fails every request with err, as a transport whose own request failed.
type failingTransport struct{ err error }

func (t failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }

// fakeGraph answers each request as Graph would, from answer, and keeps a line for each request it
// was asked: the method, the URL, the Content-Type and the body.
type fakeGraph struct {
	answer func(asked int, request *http.Request) (int, string)
	asked  []string
}

func (f *fakeGraph) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	f.asked = append(f.asked, fmt.Sprintf("%s %s %q %s", request.Method, request.URL, request.Header.Get("Content-Type"), body))
	status, answer := f.answer(len(f.asked), request)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer)), Request: request}, nil
}

// pageLinking answers a page of templates whose paging.next is next.
func pageLinking(next string) string {
	return `{"data": [], "paging": {"next": "` + next + `"}}`
}

// pages reads every value Pages gives for a list of templates, as a caller that reads to the end.
func (s *ClientSuite) pages(fake *fakeGraph) ([]Answer, []error) {
	var answers []Answer
	var errs []error
	for answer, err := range New(&http.Client{Transport: fake}, time.Minute).Pages(s.T().Context(), "100000000000001/message_templates", url.Values{"name": {"order_update"}}) {
		answers, errs = append(answers, answer), append(errs, err)
	}
	return answers, errs
}

// The first page is Graph's v25.0 URL of path with the query, and each later page is the
// paging.next of the one before, without its access_token. Defect caught: a read that asks another
// version than the one whatsapp.yaml posts replies to, or that stops after the first page.
func (s *ClientSuite) TestPagesReadsEachPageMetaLinksUntilTheLast() {
	fake := &fakeGraph{answer: func(asked int, _ *http.Request) (int, string) {
		switch asked {
		case 1:
			return http.StatusOK, pageLinking("https://graph.facebook.com/v25.0/100000000000001/message_templates?access_token=synthetic-token&after=QVFI")
		case 2:
			return http.StatusOK, pageLinking("https://graph.facebook.com/v25.0/100000000000001/message_templates?after=QVFJ")
		}
		return http.StatusOK, `{"data": []}`
	}}

	answers, errs := s.pages(fake)

	s.Equal([]error{nil, nil, nil}, errs)
	s.Len(answers, 3)
	s.Equal([]string{
		`GET https://graph.facebook.com/v25.0/100000000000001/message_templates?name=order_update "" `,
		`GET https://graph.facebook.com/v25.0/100000000000001/message_templates?after=QVFI "" `,
		`GET https://graph.facebook.com/v25.0/100000000000001/message_templates?after=QVFJ "" `,
	}, fake.asked)
}

// A read stops at 10 pages and says that Meta had more. Defect caught: a read that follows Meta's
// links for as long as Meta writes them, each with the line's token.
func (s *ClientSuite) TestPagesStopsAtTenPages() {
	fake := &fakeGraph{answer: func(int, *http.Request) (int, string) {
		return http.StatusOK, pageLinking("https://graph.facebook.com/v25.0/100000000000001/message_templates?after=QVFI")
	}}

	answers, errs := s.pages(fake)

	s.Len(fake.asked, 10)
	s.Len(answers, 11)
	s.ErrorIs(errs[10], ErrMorePages)
	s.Equal(make([]error, 10), errs[:10])
}

// A read stops after an answer that is not OK, even when the caller goes on and the answer has
// a paging.next. Defect caught: the paging of an error answer followed, or a refused token sent
// again on the next page.
func (s *ClientSuite) TestPagesStopsAfterARefusal() {
	fake := &fakeGraph{answer: func(int, *http.Request) (int, string) {
		return http.StatusForbidden, pageLinking("https://graph.facebook.com/v25.0/100000000000001/message_templates?after=QVFI")
	}}

	answers, errs := s.pages(fake)

	s.Len(fake.asked, 1)
	s.Equal([]error{nil}, errs)
	s.Equal(http.StatusForbidden, answers[0].Response.StatusCode)
	s.False(answers[0].OK())
}

// Each status from 200 to 299 is an answer Meta took, and the statuses next to them are not.
// Defect caught: a 2xx other than 200 read as a refusal, or a 300 or a 199 read as a page.
func (s *ClientSuite) TestOnlyA2xxIsOK() {
	for status, ok := range map[int]bool{199: false, 200: true, 201: true, 299: true, 300: false, 401: false} {
		s.Equal(ok, Answer{Response: &http.Response{StatusCode: status}}.OK(), status)
	}
}

// A read stops when its caller stops. Defect caught: the next page read after the caller found
// what it looked for.
func (s *ClientSuite) TestPagesStopsWhenTheCallerStops() {
	fake := &fakeGraph{answer: func(int, *http.Request) (int, string) {
		return http.StatusOK, pageLinking("https://graph.facebook.com/v25.0/100000000000001/message_templates?after=QVFI")
	}}

	for range New(&http.Client{Transport: fake}, time.Minute).Pages(s.T().Context(), "100000000000001/message_templates", nil) {
		break
	}

	s.Len(fake.asked, 1)
}

// A read stops at a request that fails and at a next page it does not follow, and gives the error
// last. Defect caught: a read that goes on after an error, or one that ends without it, so the
// caller takes the template as missing.
func (s *ClientSuite) TestPagesStopsAtAnError() {
	failing := &http.Client{Transport: failingTransport{err: errors.New("synthetic failure")}}
	var errs []error
	for _, err := range New(failing, time.Minute).Pages(s.T().Context(), "100000000000001/message_templates", nil) {
		errs = append(errs, err)
	}
	s.Len(errs, 1)
	s.ErrorIs(errs[0], errUnshownFailure)

	fake := &fakeGraph{answer: func(int, *http.Request) (int, string) {
		return http.StatusOK, pageLinking("https://example.com/v25.0/100000000000001/message_templates?after=QVFI")
	}}
	_, errs = s.pages(fake)
	s.Len(fake.asked, 1)
	s.Len(errs, 2)
	s.NoError(errs[0])
	s.ErrorContains(errs[1], "paging.next is not a Graph API URL")
}

// A post sends its body as JSON, and a page is read with no Content-Type. Defect caught: Meta
// refusing a template whose body it reads as a form.
func (s *ClientSuite) TestAPostSendsJSON() {
	fake := &fakeGraph{answer: func(int, *http.Request) (int, string) {
		return http.StatusOK, `{"messages": [{"id": "wamid.synthetic"}]}`
	}}

	answer, err := New(&http.Client{Transport: fake}, time.Minute).Post(s.T().Context(), "https://graph.facebook.com/v25.0/200000000000001/messages", []byte(`{"to": "x"}`))

	s.Require().NoError(err)
	s.JSONEq(`{"messages": [{"id": "wamid.synthetic"}]}`, string(answer.Body))
	s.Equal([]string{`POST https://graph.facebook.com/v25.0/200000000000001/messages "application/json" {"to": "x"}`}, fake.asked)
}

// An answer is read up to 1 MiB. Defect caught: a server that answers without end keeps the
// router reading, and holds it all in memory.
func (s *ClientSuite) TestAnAnswerIsReadUpTo1MiB() {
	fake := &fakeGraph{answer: func(int, *http.Request) (int, string) { return http.StatusOK, strings.Repeat("a", 2<<20) }}

	answer, err := New(&http.Client{Transport: fake}, time.Minute).Post(s.T().Context(), "https://graph.facebook.com/v25.0/200000000000001/messages", nil)

	s.Require().NoError(err)
	s.Len(answer.Body, 1<<20)
}

// Each request ends at the client's timeout. Defect caught: a Graph that does not answer holds
// the session's read, or the template send, until the caller's own context ends.
func (s *ClientSuite) TestARequestEndsAtTheTimeout() {
	// The server answers after 10 s at the latest, so a client with no timeout gets an answer and
	// fails the test rather than hang it.
	hangs := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer hangs.Close()

	_, err := New(http.DefaultClient, 50*time.Millisecond).do(s.T().Context(), http.MethodGet, hangs.URL+"/page", nil)

	s.ErrorIs(err, context.DeadlineExceeded)
}

// Meta's code, error_subcode and fbtrace_id are kept from its error answer, and its message,
// which can quote the person's text or number, is not. Defect caught: the subcode or the trace id
// lost, so a send is told by its code alone and Meta's support cannot find the request.
func (s *ClientSuite) TestARefusalKeepsTheCodeTheSubcodeAndTheTrace() {
	refusal, found := ReadRefusal([]byte(`{"error": {"message": "synthetic", "code": 100, "error_subcode": 33, "fbtrace_id": "synthetic-trace"}}`))

	s.True(found)
	s.Equal(Refusal{Code: 100, Subcode: 33, TraceID: "synthetic-trace"}, refusal)
}

// An answer that is not Meta's error answer, or one with no code, is no refusal: a gateway's
// error page, an empty body, code 0 and an error that is a string.
func (s *ClientSuite) TestAnAnswerWithNoCodeIsNoRefusal() {
	for _, answer := range []string{`<html>Bad Gateway</html>`, ``, `{"error": {"message": "x", "code": 0}}`, `{"error": "x"}`} {
		_, found := ReadRefusal([]byte(answer))

		s.False(found, answer)
	}
}

// An answer whose body breaks off is an error, not a shorter answer. Defect caught: a page cut
// short read as a whole one, so the template on it is missing or its JSON is refused as Meta's.
func (s *ClientSuite) TestAnAnswerThatBreaksOffIsAnError() {
	client := &http.Client{Transport: brokenBody{}}

	_, err := New(client, time.Minute).Post(s.T().Context(), "https://graph.facebook.com/v25.0/200000000000001/messages", nil)

	s.ErrorIs(err, io.ErrUnexpectedEOF)
}

// brokenBody answers 200 with a body that breaks off after its first bytes.
type brokenBody struct{}

func (brokenBody) RoundTrip(request *http.Request) (*http.Response, error) {
	body := io.MultiReader(strings.NewReader(`{"messages": [`), iotest.ErrReader(io.ErrUnexpectedEOF))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body), Request: request}, nil
}
