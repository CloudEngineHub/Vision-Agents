// Package stream is the client half of the acceleration backend: a whole voice or text
// pipeline that runs there rather than here, and the phone numbers it answers on.
//
// Types written acceleration.* in this package's signatures come from the generated package
// github.com/GetStream/agents-go/acceleration, which is part of this module.
// Import that path to name or build them; there is no sdks/go/generated/... package.
package stream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/GetStream/agents-go/acceleration"
)

const (
	// URLEnv points this SDK at another router, such as one running locally.
	URLEnv = "STREAM_ACCELERATION_URL"
	// RegionEnv holds this SDK to the hosted router in one region, such as us-east4.
	RegionEnv = "STREAM_ACCELERATION_REGION"
	// AppEnv names the app for a local router running in noauth mode.
	AppEnv = "STREAM_ACCELERATION_APP_ID"
	// OrganizationEnv names the organization for a local router running in noauth mode.
	OrganizationEnv = "STREAM_ACCELERATION_ORGANIZATION_ID"
	// CustomerEnv is an alias for AppEnv kept for local development scripts.
	CustomerEnv = "STREAM_ACCELERATION_CUSTOMER_ID"
	// APIKeyEnv and APISecretEnv are the API key id and shared
	// secret (HS256) used to sign caller JWTs.
	APIKeyEnv    = "STREAM_API_KEY"
	APISecretEnv = "STREAM_API_SECRET"
	// APIKeyParam is the query parameter carrying the public API key id on HTTP and WS.
	APIKeyParam = "api_key"
	// AuthorizationHeader carries the Bearer JWT.
	AuthorizationHeader = "Authorization"
	// WSProtocol is the WebSocket subprotocol negotiated with the router.
	WSProtocol = "stream-agents.v1"
	// WSAuthProtocolPrefix is the WebSocket subprotocol prefix carrying the JWT.
	WSAuthProtocolPrefix = "stream-auth."
	// ClientHeader says which client a request came from, which is what the router's audit
	// log records a configuration change as having been made with. An SDK syncing an agent
	// directory is this one; the dashboard and the CLI name themselves.
	ClientHeader = "X-Stream-Client"
	// ClientSDK is how this SDK names itself there: its name and release, in the shape other
	// Stream SDKs send (stream-chat-go's stream-go-client-<version>). The router counts any
	// client starting stream-agents- as the SDK. A browser cannot set User-Agent, so this
	// header is the one every SDK can name its release in.
	ClientSDK = "stream-agents-go-v" + Version
	// Version is this SDK's release, the tag vX.Y.Z (sdks/go/vX.Y.Z in the monorepo) without its v.
	// It is written here by hand at each release (see the sdk-go skill), because build info reads
	// (devel) for any build not fetched by tag.
	Version = "0.8.0"
	// UserAgent is what every request says this SDK is, which is how the router's request log
	// tells which SDK, and which release of it, made a call.
	UserAgent = "stream-agents-go/" + Version
	// MaxUsageCategories is the most usage categories a caller may name, its team included.
	MaxUsageCategories = 10
	// DefaultURL is the hosted router in the nearest healthy region.
	// STREAM_ACCELERATION_URL or STREAM_ACCELERATION_REGION moves it.
	DefaultURL = httpsPrefix + "accelerate." + hostedDomain
	// hostedDomain is the domain under which the hosted router and each of its regions are
	// served.
	hostedDomain = "gcp.stream-io-api.com"
)

// tokenValidity is how long a minted token lasts. Short, because it is minted per request
// and a stolen one should stop working sooner than the credential behind it.
const tokenValidity = time.Hour

// region is the shape of a region name, such as us-east4 or europe-west4. Only the shape
// is checked: which regions are served is the hosted router's to say, so offering another
// needs no release of this SDK.
var region = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)

// A team is a usage category of its own, team:<name>, which is why its name is shorter and
// has no ':'.
const teamPrefix = "team:"

var (
	teamName     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,59}$`)
	categoryName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
)

// RegionURL is the hosted router held to one region: requests to it are served there and
// nowhere else, even when that region is full or down. A backend set to it, or to any URL
// but DefaultURL, is never moved: a 403 wrong_region comes back to the caller as an error.
// Only a backend on DefaultURL follows that answer to the region it names.
func RegionURL(name string) (string, error) {
	if !region.MatchString(name) {
		return "", fmt.Errorf("stream: %q is not a region, such as us-east4", name)
	}
	return httpsPrefix + regionLabel + name + "." + hostedDomain, nil
}

// hosted says whether url is the hosted router, nearest or in some region.
func hosted(raw string) bool {
	if raw == DefaultURL {
		return true
	}
	name, ok := strings.CutPrefix(raw, httpsPrefix+regionLabel)
	if !ok {
		return false
	}
	name, ok = strings.CutSuffix(name, "."+hostedDomain)
	return ok && region.MatchString(name)
}

// ErrNoCredential is what Resolve refuses a backend with when the router wants a credential
// and half of it is missing. The error returned names that half; match it with errors.Is.
var ErrNoCredential = errors.New("stream: " + APIKeyEnv + " or " + APISecretEnv + " is not set")

// noCredential is ErrNoCredential with the message that names what is missing.
type noCredential struct{ message string }

func (e *noCredential) Error() string { return e.message }

func (e *noCredential) Is(target error) bool { return target == ErrNoCredential }

// Backend is where the acceleration router is, and who is calling it.
type Backend struct {
	// URL is the router's base URL. Empty falls back to Region, then to
	// STREAM_ACCELERATION_URL, then to STREAM_ACCELERATION_REGION, then to the hosted router.
	URL string
	// Region holds this SDK to the hosted router in one region, such as us-east4. It
	// can be set together with URL only when URL names that region.
	Region string
	// AppID is the app identifier placed in unsigned noauth JWTs. Empty falls back to
	// CustomerID, STREAM_ACCELERATION_APP_ID, then STREAM_ACCELERATION_CUSTOMER_ID.
	AppID string
	// OrganizationID is the organization identifier placed in unsigned noauth JWTs. Empty
	// falls back to STREAM_ACCELERATION_ORGANIZATION_ID.
	OrganizationID string
	// CustomerID is an alias for AppID in noauth mode.
	CustomerID string
	// Authenticate makes requests carry ?api_key= and a signed Bearer JWT. Resolve turns it on
	// unless you set a local app ID, and always turns it on for the hosted router or when you
	// pass a credential.
	Authenticate bool
	// APIKey and APISecret are the public key id (?api_key=) and shared secret (HS256)
	// used to sign JWTs. Empty falls back to STREAM_API_KEY and
	// STREAM_API_SECRET.
	APIKey    string
	APISecret string
	// UserID is the end user this SDK is acting as ("authenticated" kind). Empty speaks for
	// the app itself ("server" kind).
	UserID string
	// Token is a credential somebody else minted to hold, used instead of signing one here.
	Token string
	// ActingFor is the end user a server-side credential speaks for: signed into the JWT as
	// kind "server" with user_id set to ActingFor.
	//
	// Deprecated: name the user on the call where the call takes one, such as the UserID of
	// client.Connections() options.
	ActingFor string
	// Team is the app's team the work is counted against, such as finance: its spend
	// and its spend limits. 1 to 59 characters of A-Z, a-z, 0-9, _ . and -.
	Team string
	// UsageCategories are your own groupings the work is counted against, such as
	// project:onboarding. Resolve refuses a bad name, a team: category, or more than 10
	// together with Team, then sorts them and drops repeats.
	UsageCategories []string
	// HTTPClient is used for both the REST calls and the socket handshake. Nil uses the
	// default client.
	HTTPClient *http.Client
}

// Resolve fills in whatever the environment knows and refuses a backend with no credential.
func (b Backend) Resolve() (Backend, error) {
	categories, err := checkedCategories(b.Team, b.UsageCategories)
	if err != nil {
		return b, err
	}
	b.UsageCategories = categories
	if b.Token != "" && (b.Team != "" || len(b.UsageCategories) > 0) {
		return b, errors.New("stream: a token handed in carries the team and usage categories " +
			"it was signed with; sign them into the token instead")
	}
	if b.URL != "" && b.Region != "" {
		// Clients retain the resolved backend and resolve it again for resource calls.
		if u, err := RegionURL(b.Region); err != nil || strings.TrimSuffix(b.URL, "/") != u {
			return b, errors.New("stream: set a URL or a region, not both")
		}
	}
	if b.URL == "" && b.Region == "" {
		b.URL = os.Getenv(URLEnv)
	}
	if b.URL == "" && b.Region == "" {
		b.Region = os.Getenv(RegionEnv)
	}
	if b.URL == "" && b.Region != "" {
		u, err := RegionURL(b.Region)
		if err != nil {
			return b, err
		}
		b.URL = u
	}
	if b.URL == "" {
		b.URL = DefaultURL
	}
	b.URL = strings.TrimSuffix(b.URL, "/")

	if b.AppID == "" {
		b.AppID = b.CustomerID
	}
	if b.AppID == "" {
		b.AppID = os.Getenv(AppEnv)
	}
	if b.AppID == "" {
		b.AppID = os.Getenv(CustomerEnv)
	}
	if b.CustomerID == "" {
		b.CustomerID = b.AppID
	}
	if b.OrganizationID == "" {
		b.OrganizationID = os.Getenv(OrganizationEnv)
	}

	asked := b.Authenticate
	passed := b.APIKey != "" && (b.APISecret != "" || b.Token != "")
	if b.AppID == "" || hosted(b.URL) || passed {
		b.Authenticate = true
	}
	if b.Authenticate {
		if b.APIKey == "" {
			b.APIKey = os.Getenv(APIKeyEnv)
		}
		if b.APISecret == "" {
			b.APISecret = os.Getenv(APISecretEnv)
		}
		if b.APIKey == "" {
			message := "stream: " + APIKeyEnv + " is not set: set Backend.APIKey or the " + APIKeyEnv +
				" environment variable"
			// Only a local router nothing asked to authenticate takes an app id in its place.
			if !asked && b.AppID == "" && !hosted(b.URL) {
				message += ", or " + AppEnv + " for a local noauth router"
			}
			return b, &noCredential{message}
		}
		if b.APISecret == "" && b.Token == "" {
			return b, &noCredential{"stream: " + APISecretEnv + " is not set: set Backend.APISecret or the " +
				APISecretEnv + " environment variable, or Backend.Token"}
		}
		// Only a signed request sends the token; a noauth one mints its own and may name the user.
		if b.Token != "" && b.ActingFor != "" {
			return b, errors.New("stream: a token handed in is sent as it is, so it cannot act for another user; " +
				"mint the token for that user, or hold the secret and leave Token off")
		}
	}
	return b, nil
}

// appID returns the app identifier configured for noauth JWTs.
func (b Backend) appID() string {
	if b.AppID != "" {
		return b.AppID
	}
	return b.CustomerID
}

// UserTokenOptions are the optional claims and lifetime on a token minted by UserToken.
type UserTokenOptions struct {
	// Team is the app's team the user's work is counted against, such as finance.
	Team string
	// UsageCategories are the groupings the user's work is counted against, such as
	// project:onboarding.
	UsageCategories []string
	// Validity is how long the token stays accepted. Zero uses the default (1 hour).
	Validity time.Duration
}

// UserToken mints an HS256 JWT for one end user's device to hold, naming their team and
// usage categories.
//
// The claims are fixed when it is signed, so a device holding it cannot move its own work to
// another team or category. Server side only, because it is signed with the app's secret.
func (b Backend) UserToken(userID string, options UserTokenOptions) (string, error) {
	if b.APISecret == "" || b.UserID != "" {
		return "", errors.New("stream: a user token is signed with the app's secret, which only a backend holds")
	}
	if userID == "" {
		return "", errors.New("stream: a user token needs the user's id")
	}
	validity := options.Validity
	if validity == 0 {
		validity = tokenValidity
	} else if validity < time.Second {
		return "", errors.New("stream: a user token has to be valid for at least one second")
	}
	categories, err := checkedCategories(options.Team, options.UsageCategories)
	if err != nil {
		return "", err
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"kind":    "authenticated",
		"user_id": userID,
		"iat":     jwt.NewNumericDate(now),
		"exp":     jwt.NewNumericDate(now.Add(validity)),
	}
	if options.Team != "" {
		claims["team"] = options.Team
	}
	if len(categories) > 0 {
		claims["usage_categories"] = categories
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(b.APISecret))
	if err != nil {
		return "", fmt.Errorf("stream: signing user token for %s: %w", userID, err)
	}
	return signed, nil
}

// token returns the JWT for this backend: a caller-supplied Token, a signed HS256 JWT
// when Authenticate is true, or an unsigned noauth JWT (alg unset) otherwise.
func (b Backend) token() (string, error) {
	if b.Authenticate && b.Token != "" {
		return b.Token, nil
	}
	claims := jwt.MapClaims{}
	switch {
	case b.ActingFor != "":
		claims["kind"] = "server"
		claims["user_id"] = b.ActingFor
	case b.UserID != "":
		claims["kind"] = "authenticated"
		claims["user_id"] = b.UserID
	default:
		claims["kind"] = "server"
	}
	if b.Team != "" {
		claims["team"] = b.Team
	}
	if len(b.UsageCategories) > 0 {
		claims["usage_categories"] = b.UsageCategories
	}

	if !b.Authenticate {
		if appID := b.appID(); appID != "" {
			claims["app_id"] = appID
		}
		if b.OrganizationID != "" {
			claims["organization_id"] = b.OrganizationID
		}
		return unsignedJWT(claims)
	}

	now := time.Now()
	claims["iat"] = jwt.NewNumericDate(now)
	claims["exp"] = jwt.NewNumericDate(now.Add(tokenValidity))

	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(b.APISecret))
	if err != nil {
		return "", fmt.Errorf("stream: signing token for %s: %w", b.APIKey, err)
	}
	return signed, nil
}

// unsignedJWT builds a noauth JWT with alg unset ({"typ":"JWT"}) and an empty signature.
func unsignedJWT(claims jwt.MapClaims) (string, error) {
	hdrBytes, err := json.Marshal(map[string]string{"typ": "JWT"})
	if err != nil {
		return "", err
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(hdrBytes) + "." + enc.EncodeToString(payloadBytes) + ".", nil
}

// Credentials returns the HTTP headers every request to the router carries:
// X-Stream-Client, User-Agent, and Authorization: Bearer <jwt>.
func (b Backend) Credentials() (http.Header, error) {
	header := http.Header{}
	header.Set(ClientHeader, ClientSDK)
	header.Set("User-Agent", UserAgent)
	if !b.Authenticate && b.appID() == "" && b.Token == "" {
		return header, nil
	}
	tok, err := b.token()
	if err != nil {
		return nil, err
	}
	header.Set(AuthorizationHeader, "Bearer "+tok)
	return header, nil
}

// checkedCategories are the categories each once and sorted, or an error naming the entry
// the router would refuse.
func checkedCategories(team string, categories []string) ([]string, error) {
	if team != "" && !teamName.MatchString(team) {
		return nil, fmt.Errorf("stream: team %q is not 1 to 59 characters of A-Z, a-z, 0-9, _ . and -", team)
	}
	for _, category := range categories {
		if !categoryName.MatchString(category) {
			return nil, fmt.Errorf("stream: usage category %q is not 1 to 64 characters of A-Z, a-z, 0-9, _ . : and -", category)
		}
		if strings.HasPrefix(strings.ToLower(category), teamPrefix) {
			return nil, fmt.Errorf("stream: usage category %q names a team: use Team for a team", category)
		}
	}
	kept := slices.Compact(slices.Sorted(slices.Values(categories)))
	counted := len(kept)
	if team != "" {
		counted++
	}
	if counted > MaxUsageCategories {
		return nil, fmt.Errorf("stream: at most %d usage categories, the team included; these are %d", MaxUsageCategories, counted)
	}
	if len(kept) == 0 {
		return nil, nil
	}
	return kept, nil
}

// defaultMaxIdleConnsPerHost is how many keep-alive connections the SDK's default transport
// keeps open to one router host. net/http's DefaultTransport caps MaxIdleConnsPerHost at 2,
// which closes connections and forces fresh TCP/TLS handshakes whenever more than two
// requests to the router complete concurrently.
const defaultMaxIdleConnsPerHost = 64

var defaultTransport = sync.OnceValue(func() http.RoundTripper {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport := base.Clone()
		transport.MaxIdleConns = max(transport.MaxIdleConns, defaultMaxIdleConnsPerHost)
		transport.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
		return transport
	}
	return http.DefaultTransport
})

var defaultHTTPClient = sync.OnceValue(func() *http.Client {
	return &http.Client{Transport: DefaultTransport()}
})

// DefaultTransport returns the shared keep-alive transport the SDK uses when a Backend leaves
// HTTPClient (or HTTPClient.Transport) nil.
func DefaultTransport() http.RoundTripper {
	return defaultTransport()
}

// Client is an HTTP client for the generated API, already carrying the credentials.
func (b Backend) Client() (*acceleration.ClientWithResponses, error) {
	resolved, err := b.Resolve()
	if err != nil {
		return nil, err
	}

	doer := acceleration.HttpRequestDoer(defaultHTTPClient())
	if resolved.HTTPClient != nil {
		if resolved.HTTPClient.Transport == nil {
			copied := *resolved.HTTPClient
			copied.Transport = DefaultTransport()
			doer = &copied
		} else {
			doer = resolved.HTTPClient
		}
	}
	doer = readable{doer: doer}
	if resolved.URL == DefaultURL {
		doer = regionFollower{next: doer, home: resolved.URL, apiKey: resolved.APIKey}
	}
	options := []acceleration.ClientOption{
		acceleration.WithHTTPClient(doer),
		acceleration.WithRequestEditorFn(func(_ context.Context, request *http.Request) error {
			// Minted per request, so a client left idle longer than a token lasts does not
			// wake up holding an expired one.
			credentials, err := resolved.Credentials()
			if err != nil {
				return err
			}
			for name, values := range credentials {
				request.Header[name] = values
			}
			if resolved.Authenticate && resolved.APIKey != "" {
				q := request.URL.Query()
				q.Set(APIKeyParam, resolved.APIKey)
				request.URL.RawQuery = q.Encode()
			}
			return nil
		}),
	}
	return acceleration.NewClientWithResponses(resolved.URL, options...)
}

// SocketURL is the WebSocket URL for a path on the router, including ?api_key= when
// Authenticate is enabled.
func (b Backend) SocketURL(path string) string {
	base := keptRegion(b.URL, b.APIKey)
	var raw string
	if host, ok := strings.CutPrefix(base, httpsPrefix); ok {
		raw = "wss://" + host + path
	} else if host, ok := strings.CutPrefix(base, "http://"); ok {
		raw = "ws://" + host + path
	} else {
		raw = base + path
	}
	if b.Authenticate && b.APIKey != "" {
		if parsed, err := url.Parse(raw); err == nil {
			q := parsed.Query()
			q.Set(APIKeyParam, b.APIKey)
			parsed.RawQuery = q.Encode()
			return parsed.String()
		}
	}
	return raw
}

// socket describes a socket to path on the router of a resolved backend.
func (b Backend) socket(path string, headers http.Header, logger *slog.Logger) *Socket {
	socket := NewSocket(b.SocketURL(path), headers, b.HTTPClient, logger)
	// Only a backend on DefaultURL follows a region, as requests do, so the app's token is not
	// sent to another host from a custom URL.
	if b.URL == DefaultURL {
		socket.app = &regionKey{b.URL, b.APIKey}
	}
	return socket
}
