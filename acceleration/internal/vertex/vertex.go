// Package vertex reaches Google's models on Google Cloud, which takes Google Cloud credentials
// and a project where the Gemini API takes an API key. A request goes to a location, and the
// location is where it is processed.
package vertex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ProviderName is what the routing config and the statistics call Google Cloud. It is not
// "gemini", because the two are separate contracts: Google signs a BAA for Google Cloud only.
const ProviderName = "vertex"

const scope = "https://www.googleapis.com/auth/cloud-platform"

// livePath is the Live API's socket on Google Cloud.
const livePath = "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent"

// Endpoint is one location of a Google Cloud project.
type Endpoint struct {
	// BaseURL is the scheme and host of the location's API.
	BaseURL string
	// Location is the region or multi-region the host serves, such as eu.
	Location string
	// ProjectID is the project that is billed.
	ProjectID string
	// TokenSource is where access tokens come from.
	TokenSource oauth2.TokenSource
}

// Location is the location rawURL's host serves, and false when it is not a Google Cloud host.
func Location(rawURL string) (string, bool) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if rest, ok := strings.CutPrefix(host, "aiplatform."); ok {
		location, ok := strings.CutSuffix(rest, ".rep.googleapis.com")
		return location, ok && location != "" && !strings.Contains(location, ".")
	}
	location, ok := strings.CutSuffix(host, "-aiplatform.googleapis.com")
	return location, ok && location != "" && !strings.Contains(location, ".")
}

// New is the endpoint at rawURL, in the project VERTEX_PROJECT_ID or GOOGLE_CLOUD_PROJECT names,
// on the process's Google Application Default Credentials. They are looked up on the first
// request, so building an endpoint never waits on the metadata server.
func New(rawURL string) (*Endpoint, error) {
	return NewWithProject(rawURL, "")
}

// NewWithProject is New pinned to an explicit Google Cloud project ID when projectID is non-empty,
// avoiding ambient environment fallback for workload-identity accounts with a dedicated project_env.
func NewWithProject(rawURL, projectID string) (*Endpoint, error) {
	location, ok := Location(rawURL)
	if !ok {
		return nil, stack.Wrap(fmt.Errorf("vertex: %q is not a Google Cloud host, such as https://aiplatform.eu.rep.googleapis.com", rawURL))
	}
	project := strings.TrimSpace(projectID)
	if project == "" {
		project = cmp.Or(os.Getenv("VERTEX_PROJECT_ID"), os.Getenv("GOOGLE_CLOUD_PROJECT"))
	}
	if project == "" {
		return nil, stack.Wrap(errors.New("vertex: VERTEX_PROJECT_ID is required"))
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	return &Endpoint{
		BaseURL:     "https://" + parsed.Host,
		Location:    location,
		ProjectID:   project,
		TokenSource: credentials,
	}, nil
}

// parent is the resource name of the project's location.
func (e *Endpoint) parent() string {
	return "projects/" + e.ProjectID + "/locations/" + e.Location
}

// ModelName is the resource name of one of Google's own models, which the Live API is set up with.
func (e *Endpoint) ModelName(model string) string {
	return e.parent() + "/publishers/google/models/" + model
}

// ModelURL is where a method of a model is called, such as generateContent.
func (e *Endpoint) ModelURL(model, method string) string {
	return e.BaseURL + "/v1/" + e.ModelName(url.PathEscape(model)) + ":" + method
}

// ChatURL is the base URL of the OpenAI-compatible API.
func (e *Endpoint) ChatURL() string {
	return e.BaseURL + "/v1/" + e.parent() + "/endpoints/openapi/"
}

// LiveURL is the Live API's socket.
func (e *Endpoint) LiveURL() string {
	return "ws" + strings.TrimPrefix(e.BaseURL, "http") + livePath
}

// Client is client with an access token on every request. A nil client is a plain one.
func (e *Endpoint) Client(client *http.Client) *http.Client {
	copied := &http.Client{}
	if client != nil {
		*copied = *client
	}
	copied.Transport = &oauth2.Transport{Source: e.TokenSource, Base: copied.Transport}
	return copied
}

// Header is what a socket is dialled with. The Live API reads the token from the header.
func (e *Endpoint) Header() (http.Header, error) {
	token, err := e.TokenSource.Token()
	if err != nil {
		return nil, stack.Wrap(err)
	}
	return http.Header{"Authorization": {"Bearer " + token.AccessToken}}, nil
}

// credentials is shared by every endpoint of the process, so a token is fetched once an hour
// rather than once a session.
var credentials oauth2.TokenSource = &lazySource{}

// lazySource finds the Application Default Credentials on the first token. A failure to find
// them is not kept, so credentials that appear later are used.
type lazySource struct {
	mu     sync.Mutex
	source oauth2.TokenSource
}

func (l *lazySource) Token() (*oauth2.Token, error) {
	source, err := l.found()
	if err != nil {
		return nil, err
	}
	token, err := source.Token()
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("vertex: access token: %w", err))
	}
	return token, nil
}

func (l *lazySource) found() (oauth2.TokenSource, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.source == nil {
		source, err := google.DefaultTokenSource(context.Background(), scope)
		if err != nil {
			return nil, stack.Wrap(fmt.Errorf("vertex: credentials: %w", err))
		}
		l.source = source
	}
	return l.source, nil
}
