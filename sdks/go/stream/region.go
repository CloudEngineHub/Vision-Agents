package stream

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/GetStream/Agents/sdks/go/acceleration"
)

const (
	// RegionURLHeader is where a router refused for the wrong region names the one that serves
	// the app.
	RegionURLHeader = "Stream-Region-URL"
	// WrongRegionCode is the error code of that refusal, a 403.
	WrongRegionCode = "wrong_region"
)

const (
	httpsPrefix = "https://"
	// regionLabel starts the host name of a region, as in accelerate-us-east4.
	regionLabel = "accelerate-"
)

// maxRefusal is how much of a 403 is read to find its code. The router's error envelope is a
// few hundred bytes, so we never need more.
const maxRefusal = 64 << 10

// keptRegions holds, for the life of the process, the region each app was sent to. An app is
// its router URL and API key, so a copy of a Backend set to another app or router starts at
// its own URL, and every Backend of one app, resolved or not, shares one region.
var keptRegions = struct {
	mu   sync.Mutex
	urls map[regionKey]string
}{urls: map[regionKey]string{}}

type regionKey struct{ home, apiKey string }

// keptRegion is the router to talk to for the app: the region it was sent to, else home.
func keptRegion(home, apiKey string) string {
	keptRegions.mu.Lock()
	defer keptRegions.mu.Unlock()
	if url, ok := keptRegions.urls[regionKey{home, apiKey}]; ok {
		return url
	}
	return home
}

func keepRegion(home, apiKey, url string) {
	keptRegions.mu.Lock()
	defer keptRegions.mu.Unlock()
	keptRegions.urls[regionKey{home, apiKey}] = url
}

// regionFollower resends a request once to the region that a 403 wrong_region names, then sends
// later requests there. The resend is safe because a router in the wrong region refuses before
// it does any work.
type regionFollower struct {
	next acceleration.HttpRequestDoer
	// home is the router URL the client was built with. A kept region replaces it.
	home   string
	apiKey string
}

// Do sends the request and, on a wrong_region answer, sends it once more to the region named.
func (f regionFollower) Do(request *http.Request) (*http.Response, error) {
	if kept := keptRegion(f.home, f.apiKey); kept != f.home {
		request = movedTo(request, kept)
	}
	response, err := f.next.Do(request)
	if err != nil {
		return nil, err
	}
	target, ok := regionToFollow(request.URL, response)
	if !ok {
		return response, nil
	}
	retry, ok := replayedAt(request, target)
	if !ok {
		return response, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxRefusal))
	_ = response.Body.Close()

	again, err := f.next.Do(retry)
	if err != nil {
		return nil, err
	}
	// A second wrong_region is returned as it is and the host is not kept, since following it
	// could go on for ever.
	if !refusedForRegion(again) {
		keepRegion(f.home, f.apiKey, target)
	}
	return again, nil
}

// regionToFollow returns the region to retry at when response is a 403 wrong_region that names
// a hosted region other than the one in asked.
func regionToFollow(asked *url.URL, response *http.Response) (string, bool) {
	target, ok := regionOf(asked, response.Header.Get(RegionURLHeader))
	if !ok || !refusedForRegion(response) {
		return "", false
	}
	return target, true
}

// refusedForRegion says whether response is a 403 wrong_region.
//
// It puts back the body it read, so the answer is still whole for the caller.
func refusedForRegion(response *http.Response) bool {
	if response.StatusCode != http.StatusForbidden {
		return false
	}
	head, _ := io.ReadAll(io.LimitReader(response.Body, maxRefusal))
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), response.Body), response.Body}
	var envelope acceleration.ErrorResponse
	_ = json.Unmarshal(head, &envelope)
	return envelope.Error.Code == WrongRegionCode
}

// regionOf returns named without a trailing slash when it is the URL of a hosted region other
// than the host the request went to. A URL with a path, a port, user info or another domain
// is not one.
func regionOf(asked *url.URL, named string) (string, bool) {
	named = strings.TrimSuffix(named, "/")
	name := strings.TrimSuffix(strings.TrimPrefix(named, httpsPrefix+regionLabel), "."+hostedDomain)
	want, err := RegionURL(name)
	if err != nil || named != want || httpsPrefix+asked.Host == want {
		return "", false
	}
	return want, true
}

// movedTo returns request for the router at base, an https URL, with the same path, query and
// body.
func movedTo(request *http.Request, base string) *http.Request {
	moved := request.Clone(request.Context())
	moved.URL.Host = strings.TrimPrefix(base, httpsPrefix)
	moved.Host = moved.URL.Host
	return moved
}

// replayedAt returns request again for the router at base. It returns false when the body
// cannot be read a second time.
func replayedAt(request *http.Request, base string) (*http.Request, bool) {
	replay := movedTo(request, base)
	if request.Body == nil || request.Body == http.NoBody {
		return replay, true
	}
	if request.GetBody == nil {
		return nil, false
	}
	body, err := request.GetBody()
	if err != nil {
		return nil, false
	}
	replay.Body = body
	return replay, true
}
