package streamapp

import (
	"errors"
	"net/http"
	"sync/atomic"

	getstream "github.com/GetStream/getstream-go/v5"
)

// tokenTransport sends the requests of one client with the server token its app is acted in with.
// When Stream refuses the token, it sends the request once more with the token that replaces it, and
// the requests after it with that one. So a session that keeps its client for longer than the token
// is accepted still acts.
type tokenTransport struct {
	base    http.RoundTripper
	clients *Clients
	acting  atomic.Pointer[Identity]
}

// withToken is the shared HTTP client sending an identity's server token.
func (c *Clients) withToken(identity Identity) *http.Client {
	transport := &tokenTransport{base: c.http.Transport, clients: c}
	if transport.base == nil {
		transport.base = http.DefaultTransport
	}
	transport.acting.Store(&identity)
	client := *c.http
	client.Transport = transport
	return &client
}

func (t *tokenTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Response != nil {
		// A redirect can lead to another host, which must not get the app's token.
		return t.base.RoundTrip(request)
	}
	sent := *t.acting.Load()
	response, err := t.base.RoundTrip(signedAs(request, sent))
	// Any 401 is about the token: Stream's edge answers a wrong signature with the code it has for
	// every other failure to authenticate, and nothing refused with a 401 was carried out.
	if err != nil || response.StatusCode != http.StatusUnauthorized {
		return response, err
	}
	replaced, ok := t.clients.Rejected(request.Context(), sent)
	if !ok {
		return response, nil
	}
	t.acting.Store(&replaced)
	again := signedAs(request, replaced)
	if request.Body != nil && request.Body != http.NoBody {
		if request.GetBody == nil {
			return response, nil
		}
		body, err := request.GetBody()
		if err != nil {
			return response, nil
		}
		again.Body = body
	}
	_ = response.Body.Close()
	return t.base.RoundTrip(again)
}

// signedAs is a request made with an identity's token and the key it goes with. The request itself
// is not changed, since a RoundTripper must not.
func signedAs(request *http.Request, identity Identity) *http.Request {
	if request.Header.Get("Authorization") == identity.Token.Reveal() {
		return request
	}
	signed := request.Clone(request.Context())
	signed.Header.Set("Authorization", identity.Token.Reveal())
	query := signed.URL.Query()
	query.Set("api_key", identity.APIKey)
	signed.URL.RawQuery = query.Encode()
	return signed
}

// Refused reports whether a call failed because Stream refused the credential it was made with.
func Refused(err error) bool {
	refused, ok := errors.AsType[*getstream.StreamError](err)
	return ok && refused.StatusCode == http.StatusUnauthorized
}
