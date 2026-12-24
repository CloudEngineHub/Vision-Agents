// Package auth decides who a request is from.
//
// Four modes, because four deployments have four different answers already available to
// them:
//   - api_key: verifies an HS256 JWT against the sealed secret registered for ?api_key=.
//   - proxy: verifies an HS256 JWT signed by an authenticating proxy using ROUTER_AUTH_SIGNING_KEYS.
//   - noauth: reads unsigned JWT claims (alg unset) with no verification; requires DEVELOPMENT=true.
//   - custom: uses an Authenticator supplied in code via api.WithAuthenticator.
package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// Mode names how a request proves who it is.
type Mode string

const (
	// APIKey verifies an API key (?api_key=) and an HS256 JWT signed with that key's
	// symmetric secret (stored encrypted in the global database). It is the default.
	APIKey Mode = "api_key"
	// Proxy verifies an HS256 JWT signed by an authenticating proxy in front of the router
	// using a key from ROUTER_AUTH_SIGNING_KEYS.
	Proxy Mode = "proxy"
	// NoAuth reads unsigned JWT claims (alg unset) without signature verification.
	// It requires DEVELOPMENT=true.
	NoAuth Mode = "noauth"
	// Custom is an Authenticator the deployment supplies itself via api.WithAuthenticator.
	Custom Mode = "custom"
)

// ParseMode reads a mode from configuration.
func ParseMode(value string) (Mode, error) {
	switch mode := Mode(strings.TrimSpace(value)); mode {
	case "":
		return APIKey, nil
	case APIKey, Proxy, NoAuth, Custom:
		return mode, nil
	default:
		return "", fmt.Errorf("auth: unknown mode %q, want %q, %q, %q or %q",
			value, APIKey, Proxy, NoAuth, Custom)
	}
}

const (
	// HookAppHeader is the header in which the proxy writes the app a Stream webhook came from. The
	// router does not read it, since only the signed hook token (HookApp) is trusted to name the app.
	HookAppHeader = "X-Stream-Hook-App"
	// APIKeyParam is the query parameter carrying the public API key id on HTTP and WS.
	APIKeyParam = "api_key"
	// WSProtocol is the WebSocket subprotocol negotiated by the router.
	WSProtocol = "stream-agents.v1"
	// WSAuthProtocolPrefix is the prefix of the WebSocket subprotocol carrying the JWT.
	WSAuthProtocolPrefix = "stream-auth."
)

// The OrganizationKYC values: an organization that passed identity verification, and one that has not.
const (
	KYCVerified    = "verified"
	KYCNotVerified = "not-verified"
)

// Management API JWT scopes.
const (
	ScopeManage       = "manage"
	ScopeActivityRead = "activity:read"
)

// NoAuthKey is the key recorded when no ?api_key= query parameter is supplied in NoAuth mode.
const NoAuthKey = "noauth"

// ErrUnauthenticated is every authentication failure. It is one error rather than several
// because telling a caller that the key was real but the token was not is a way to find
// out which keys exist.
var ErrUnauthenticated = errors.New("auth: unauthenticated")

// ErrForbidden says the caller authenticated, but lacks the permission/scope required.
var ErrForbidden = errors.New("auth: forbidden")

// ErrLevelRefused says the caller proved who it is and the app does not admit that sort of
// user.
var ErrLevelRefused = errors.New("auth: this app does not admit this kind of user")

// ErrInvalidUsageCategories is usage categories that break the rule every usage entry is held
// to (usage.CheckCategories). The request is refused rather than recorded under fewer.
var ErrInvalidUsageCategories = errors.New("the usage_categories or team claim of the token is not valid")

// ErrManageDisabled says management authentication has no keys configured.
var ErrManageDisabled = errors.New("auth: management API is not configured")

// Kind is what sort of caller a request is from.
type Kind string

const (
	// KindServer is a process the customer runs, acting for itself or on behalf of a user.
	KindServer Kind = "server"
	// KindAuthenticated is an end user whose token was verified.
	KindAuthenticated Kind = "authenticated"
	// KindGuest is an end user with a temporary guest account.
	KindGuest Kind = "guest"
	// KindAnonymous is an unauthenticated or anonymous caller with no verified user id.
	KindAnonymous Kind = "anonymous"
)

// KindHook is the kind of token the proxy signs for a Stream hook whose signature it checked.
// A hook token names no caller, so Kind.Valid rejects it and no API route accepts it.
const KindHook Kind = "hook"

// The JWT header and claims the router reads by name.
const (
	// headerKID is the JWT header that names the signing key.
	headerKID  = "kid"
	claimKind  = "kind"
	claimAppID = "app_id"
)

// Valid reports whether k is one of the four recognised kinds.
func (k Kind) Valid() bool {
	switch k {
	case KindServer, KindAuthenticated, KindGuest, KindAnonymous:
		return true
	default:
		return false
	}
}

// Verified reports whether a token was checked for this kind of caller, which is what
// makes the user id worth anything.
func (k Kind) Verified() bool {
	return k == KindServer || k == KindAuthenticated || k == KindGuest
}

// IsServer reports whether the caller is a customer backend.
func (k Kind) IsServer() bool { return k == KindServer }

// IsGuest reports whether the caller is a temporary guest account.
func (k Kind) IsGuest() bool { return k == KindGuest }

// IsEndUser reports whether the caller is a verified end-user device (authenticated or guest).
func (k Kind) IsEndUser() bool { return k == KindAuthenticated || k == KindGuest }

// UserRecordKind returns the users-table kind ("guest" or "authenticated") for a verified
// caller, or ("", false) when the caller is anonymous or unrecognized and must not be recorded.
func (k Kind) UserRecordKind() (string, bool) {
	switch k {
	case KindGuest:
		return "guest", true
	case KindAuthenticated, KindServer:
		return "authenticated", true
	default:
		return "", false
	}
}

// Reaches reports whether a caller of kind k going by userID may have what is kept under the
// same user id for a caller of kind owner.
func (k Kind) Reaches(owner Kind, userID string) bool {
	return k == KindServer || k == owner ||
		(owner == KindServer && k.Verified() && userID != "")
}

// Principal is who a request is from. AppID is the tenant: it is what rows are keyed by,
// and what CustomerFrom reports.
type Principal struct {
	OrganizationID string
	AppID          string
	// UserID is the end user the caller is acting for. A name nobody checked, and optional, when
	// Kind == KindAnonymous; optional when Kind == KindServer; required when Kind ==
	// KindAuthenticated or KindGuest.
	UserID string
	// Email is the address the end user signs in with, as the app's backend knows it, from the
	// email claim of a server token. Empty for any other kind: a token a device holds could
	// otherwise claim another person's address.
	Email string
	// Kind is what sort of caller this is.
	Kind Kind
	// ServerSide is true when Kind == KindServer.
	ServerSide bool
	// APIKey is the public key id from ?api_key=, NoAuthKey in noauth mode when absent,
	// or empty in proxy mode when absent.
	APIKey string
	// OrganizationKYC is whether the organization passed identity verification ("verified" or
	// "not-verified"), read from the proxy JWT's organization_kyc claim in proxy mode (defaulting
	// to "not-verified" when absent). Empty in api_key and noauth modes.
	OrganizationKYC string
	// OrganizationTier is the billing tier from a valid organization_tier claim in proxy mode.
	// Unproxied modes leave it empty so callers cannot spoof their tier.
	OrganizationTier string
	// OrganizationName and AppName are the organization's and the app's display names, read
	// from the proxy JWT's organization_name and app_name claims in proxy mode. Empty in every
	// other mode or when the proxy named none.
	OrganizationName string
	AppName          string
	// Levels is which sorts of end user the app its key resolved to turns away.
	Levels Levels
	// UsageCategories are what the customer counts the request's usage under, sorted, each
	// once, the user's team among them as team:<name>. Nil names none.
	UsageCategories []string
}

// App is what an API key resolves to.
type App struct {
	OrganizationID string
	AppID          string
	// Secret is the unsealed HS256 symmetric secret used to verify caller JWTs.
	Secret string
	// Levels is which sorts of end user this app turns away.
	Levels Levels
}

// Levels says which sorts of end user an app refuses.
type Levels struct {
	NoAnonymous bool
	NoGuest     bool
}

// Admits reports whether an app takes this sort of caller.
func (l Levels) Admits(kind Kind) bool {
	switch kind {
	case KindAnonymous:
		return !l.NoAnonymous
	case KindGuest:
		return !l.NoGuest
	default:
		return true
	}
}

// Lookup resolves the public half of a credential (?api_key=) to the app holding it.
// It returns ErrUnauthenticated when there is no such key, or it has been revoked or expired.
type Lookup func(ctx context.Context, key string) (App, error)

// Authenticator resolves the principal a request carries. A credential it refuses is
// ErrUnauthenticated; any other error is answered as the router's own failure.
type Authenticator interface {
	Authenticate(ctx context.Context, r *http.Request) (Principal, error)
}

// AnonymousAuthenticator is optionally implemented by authenticators that can resolve an
// unauthenticated request (such as POST /v1/agents/guests with only ?api_key=).
type AnonymousAuthenticator interface {
	AuthenticateAnonymous(ctx context.Context, r *http.Request) (Principal, error)
}

// Func adapts a plain function to an Authenticator.
type Func func(ctx context.Context, r *http.Request) (Principal, error)

// Authenticate calls f.
func (f Func) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	return f(ctx, r)
}

// Options configures New.
type Options struct {
	Mode        Mode
	Development bool
	Lookup      Lookup
	SigningKeys KeySet
}

// New returns the authenticator for the configured mode.
func New(opts Options) (Authenticator, error) {
	switch opts.Mode {
	case NoAuth:
		if !opts.Development {
			return nil, errors.New("auth: noauth mode requires DEVELOPMENT=true")
		}
		return noAuth{}, nil
	case Proxy:
		if opts.SigningKeys.Empty() {
			return nil, fmt.Errorf("auth: %s requires ROUTER_AUTH_SIGNING_KEYS", Proxy)
		}
		return proxied{keys: opts.SigningKeys}, nil
	case APIKey:
		if opts.Lookup == nil {
			return nil, fmt.Errorf("auth: %s needs a store to look keys up in", APIKey)
		}
		return keyed{lookup: opts.Lookup}, nil
	case Custom:
		return nil, fmt.Errorf("auth: %s builds no authenticator; supply one with api.WithAuthenticator", Custom)
	default:
		return nil, fmt.Errorf("auth: unknown mode %q", opts.Mode)
	}
}

// noAuth parses an unsigned JWT (alg unset) without verifying any signature.
type noAuth struct{}

func (noAuth) Authenticate(_ context.Context, r *http.Request) (Principal, error) {
	token := requestToken(r, false)
	if token == "" {
		return Principal{}, ErrUnauthenticated
	}
	claims, err := parseUnsignedJWT(token)
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	apiKey := strings.TrimSpace(r.URL.Query().Get(APIKeyParam))
	if apiKey == "" {
		apiKey = NoAuthKey
	}
	return principalFromClaims(claims, "", "", apiKey, Levels{}, true)
}

func (noAuth) AuthenticateAnonymous(_ context.Context, r *http.Request) (Principal, error) {
	apiKey := strings.TrimSpace(r.URL.Query().Get(APIKeyParam))
	if apiKey == "" {
		apiKey = NoAuthKey
	}
	return Principal{Kind: KindAnonymous, APIKey: apiKey}, nil
}

// proxied verifies an HS256 JWT signed by an authenticating proxy.
// In proxy mode, the Authorization header is expected for both HTTP and WebSockets.
type proxied struct {
	keys KeySet
}

func (p proxied) Authenticate(_ context.Context, r *http.Request) (Principal, error) {
	token := ExtractBearerToken(r)
	if token == "" {
		return Principal{}, ErrUnauthenticated
	}
	claims, err := verifyHS256(token, p.keys, false)
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	// In proxy mode, api_key and organization_kyc are trusted only from the proxy-signed JWT claims.
	apiKey := stringClaim(claims, "api_key")
	principal, err := principalFromClaims(claims, "", "", apiKey, Levels{}, true)
	if err != nil {
		return principal, err
	}
	kyc := stringClaim(claims, "organization_kyc")
	if kyc == "" {
		// Fail closed in proxy mode: a proxy JWT omitting organization_kyc is treated as not-verified.
		kyc = KYCNotVerified
	}
	principal.OrganizationKYC = kyc
	principal.OrganizationName = stringClaim(claims, "organization_name")
	principal.AppName = stringClaim(claims, "app_name")
	if tier := stringClaim(claims, "organization_tier"); principal.OrganizationID != "" && usage.ValidTierName(tier) {
		principal.OrganizationTier = tier
	}
	return principal, nil
}

func (p proxied) AuthenticateAnonymous(_ context.Context, _ *http.Request) (Principal, error) {
	return Principal{Kind: KindAnonymous}, nil
}

// keyed verifies ?api_key= and an HS256 JWT signed with that key's symmetric secret.
type keyed struct {
	lookup Lookup
}

func (k keyed) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	key := strings.TrimSpace(r.URL.Query().Get(APIKeyParam))
	token := requestToken(r, false)
	if key == "" || token == "" {
		return Principal{}, ErrUnauthenticated
	}
	app, err := k.lookup(ctx, key)
	if err != nil {
		return Principal{}, err
	}
	if app.Secret == "" {
		return Principal{}, ErrUnauthenticated
	}
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return []byte(app.Secret), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	principal, err := principalFromClaims(claims, app.OrganizationID, app.AppID, key, app.Levels, false)
	if err != nil {
		return principal, err
	}
	if !app.Levels.Admits(principal.Kind) {
		return principal, ErrLevelRefused
	}
	return principal, nil
}

func (k keyed) AuthenticateAnonymous(ctx context.Context, r *http.Request) (Principal, error) {
	key := strings.TrimSpace(r.URL.Query().Get(APIKeyParam))
	if key == "" {
		return Principal{}, ErrUnauthenticated
	}
	app, err := k.lookup(ctx, key)
	if err != nil {
		return Principal{}, err
	}
	p := Principal{
		OrganizationID: app.OrganizationID,
		AppID:          app.AppID,
		Kind:           KindAnonymous,
		APIKey:         key,
		Levels:         app.Levels,
	}
	if !app.Levels.Admits(KindAnonymous) {
		return p, ErrLevelRefused
	}
	return p, nil
}

// principalFromClaims validates the Router API JWT claims and constructs a Principal.
// When fromClaims is true (proxy/noauth), organization_id and app_id are read from claims;
// otherwise fixedOrg and fixedApp (from ?api_key= DB lookup) are authoritative.
func principalFromClaims(claims jwt.MapClaims, fixedOrg, fixedApp, apiKey string, levels Levels, fromClaims bool) (Principal, error) {
	// A proxy signs its own tokens and writes the kind of each. A token the app signs with its
	// secret may come from a Stream SDK, which writes none.
	kind, ok := claimedKind(claims, !fromClaims)
	if !ok {
		return Principal{}, ErrUnauthenticated
	}

	userID := stringClaim(claims, "user_id")
	email := ""
	switch kind {
	case KindAnonymous:
		// The name is one nobody checked, as the header an anonymous caller went by on the
		// router before. The kind keeps it apart from a verified user of the same name, and
		// it is what keeps one anonymous device's sessions from another's.
	case KindAuthenticated, KindGuest:
		if userID == "" {
			return Principal{}, ErrUnauthenticated
		}
	case KindServer:
		// user_id is optional: empty when acting for itself, set when acting on behalf of a user.
		email = stringClaim(claims, "email")
	}

	orgID, appID := fixedOrg, fixedApp
	if fromClaims {
		orgID = stringClaim(claims, "organization_id")
		appID = stringClaim(claims, claimAppID)
	}
	if appID == "" {
		return Principal{}, ErrUnauthenticated
	}

	categories, err := claimCategories(claims, fromClaims)
	if err != nil {
		return Principal{OrganizationID: orgID, AppID: appID, APIKey: apiKey}, err
	}

	return Principal{
		OrganizationID:  orgID,
		AppID:           appID,
		UserID:          userID,
		Email:           email,
		Kind:            kind,
		ServerSide:      kind == KindServer,
		APIKey:          apiKey,
		Levels:          levels,
		UsageCategories: categories,
	}, nil
}

// claimedKind is the kind of caller a token says. A token that says none is read, when
// readsKindless is true, as the router read one before it had kinds. Nothing but a token saying
// kind: server is a server, so a token that names no kind never gives a caller the reach of a
// backend.
//
//	user_id  role      read as
//	none     any       anonymous
//	set      guest     guest
//	set      other     authenticated
//
// A kind that is present and is not one of the four is refused, an empty one included.
func claimedKind(claims jwt.MapClaims, readsKindless bool) (Kind, bool) {
	if raw, said := claims[claimKind]; said && raw != nil {
		text, isText := raw.(string)
		kind := Kind(strings.TrimSpace(text))
		return kind, isText && kind.Valid()
	}
	if !readsKindless {
		return "", false
	}
	switch {
	case stringClaim(claims, "user_id") == "":
		return KindAnonymous, true
	case strings.EqualFold(stringClaim(claims, "role"), string(KindGuest)):
		return KindGuest, true
	default:
		return KindAuthenticated, true
	}
}

// parseUnsignedJWT parses a JWT whose header leaves "alg" unset (absent or empty).
// Any non-empty alg (including "none", "HS256", "ES256") is rejected so noauth tokens are
// structurally distinct from signed tokens.
func parseUnsignedJWT(token string) (jwt.MapClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrUnauthenticated
	}
	if parts[2] != "" {
		return nil, ErrUnauthenticated
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrUnauthenticated
	}
	var header map[string]any
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, ErrUnauthenticated
	}
	if rawAlg, exists := header["alg"]; exists && rawAlg != nil {
		if alg, ok := rawAlg.(string); !ok || strings.TrimSpace(alg) != "" {
			return nil, ErrUnauthenticated
		}
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrUnauthenticated
	}
	claims := jwt.MapClaims{}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, ErrUnauthenticated
	}
	return claims, nil
}

// verifyHS256 verifies an HS256 JWT against keys. If requireKID is true, the JWT header must
// carry a kid present in keys. Otherwise, a present kid must match keys, and an absent kid
// is tried against every key in keys.
func verifyHS256(token string, keys KeySet, requireKID bool) (jwt.MapClaims, error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	// First peek the unverified header to check kid.
	unverified, _, err := parser.ParseUnverified(token, jwt.MapClaims{})
	if err != nil {
		return nil, ErrUnauthenticated
	}
	kid, _ := unverified.Header[headerKID].(string)
	kid = strings.TrimSpace(kid)
	if kid != "" {
		secret, ok := keys.Lookup(kid)
		if !ok {
			return nil, ErrUnauthenticated
		}
		claims := jwt.MapClaims{}
		if _, err := parser.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
			return secret, nil
		}); err != nil {
			return nil, ErrUnauthenticated
		}
		return claims, nil
	}
	if requireKID {
		return nil, ErrUnauthenticated
	}
	for _, entry := range keys.Entries() {
		claims := jwt.MapClaims{}
		if _, err := parser.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
			return entry.Secret, nil
		}); err == nil {
			return claims, nil
		}
	}
	return nil, ErrUnauthenticated
}

// HookApp is the app named by the proxy's hook token on r, or "" when r holds no valid one.
// The kid is required because the proxy always sets one.
func HookApp(r *http.Request, keys KeySet) string {
	claims, err := verifyHS256(ExtractBearerToken(r), keys, true)
	if err != nil || stringClaim(claims, claimKind) != string(KindHook) {
		return ""
	}
	return stringClaim(claims, claimAppID)
}

// BearerKID is the key id in the header of the bearer token on r, read without checking the token,
// and whether r holds a bearer token at all. Use it to say which key a refused token named, never
// to trust it.
func BearerKID(r *http.Request) (kid string, held bool) {
	token := ExtractBearerToken(r)
	if token == "" {
		return "", false
	}
	unverified, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
	if err != nil {
		return "", true
	}
	kid, _ = unverified.Header[headerKID].(string)
	return strings.TrimSpace(kid), true
}

// IsWebSocketUpgrade reports whether r is a WebSocket upgrade handshake.
func IsWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
}

// ExtractBearerToken extracts the token from an Authorization: Bearer <jwt> header.
func ExtractBearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return ""
	}
	if len(header) > len("Bearer ") && strings.EqualFold(header[:len("Bearer ")], "Bearer ") {
		return strings.TrimSpace(header[len("Bearer "):])
	}
	return ""
}

// ExtractWSToken extracts the JWT from Sec-WebSocket-Protocol: stream-agents.v1, stream-auth.<jwt>.
func ExtractWSToken(r *http.Request) string {
	for _, header := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, proto := range strings.Split(header, ",") {
			proto = strings.TrimSpace(proto)
			if rest, ok := strings.CutPrefix(proto, WSAuthProtocolPrefix); ok {
				if tok := strings.TrimSpace(rest); tok != "" {
					return tok
				}
			}
		}
	}
	return ""
}

// HasCredentials reports whether r carries a JWT credential (Authorization header or
// Sec-WebSocket-Protocol stream-auth.* entry). Used by AllowAnonymous so invalid tokens are
// never silently downgraded to anonymous.
func HasCredentials(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		return true
	}
	return ExtractWSToken(r) != ""
}

func requestToken(r *http.Request, proxyMode bool) string {
	if !proxyMode && IsWebSocketUpgrade(r) {
		return ExtractWSToken(r)
	}
	return ExtractBearerToken(r)
}

func stringClaim(claims jwt.MapClaims, name string) string {
	val, _ := claims[name].(string)
	return strings.TrimSpace(val)
}

// claimCategories reads a token's usage_categories and team claims.
func claimCategories(claims jwt.MapClaims, allowTeamInCategories bool) ([]string, error) {
	var categories []string
	if raw, named := claims["usage_categories"]; named && raw != nil {
		listed, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("%w: the usage_categories claim must be an array of strings", ErrInvalidUsageCategories)
		}
		for _, entry := range listed {
			category, ok := entry.(string)
			if !ok {
				return nil, fmt.Errorf("%w: the usage_categories claim must be an array of strings", ErrInvalidUsageCategories)
			}
			if !allowTeamInCategories {
				if _, team := usage.TeamOf(category); team {
					return nil, fmt.Errorf("%w: the category %q in the usage_categories claim starts with %q in any letter case: use the team claim", ErrInvalidUsageCategories, quote.Value(category), usage.TeamPrefix)
				}
			}
			categories = append(categories, category)
		}
	}
	if raw, named := claims["team"]; named && raw != nil {
		team, ok := raw.(string)
		if !ok || team == "" || strings.Contains(team, ":") {
			return nil, fmt.Errorf("%w: the team claim must be a string of 1 to %d characters of A-Z, a-z, 0-9, \"_\", \".\" and \"-\"", ErrInvalidUsageCategories, usage.MaxTeamLength)
		}
		categories = append(categories, usage.TeamPrefix+team)
	}
	return checkedCategories(categories)
}

// checkedCategories is categories sorted, each once, or why they break the rule.
func checkedCategories(categories []string) ([]string, error) {
	if len(categories) == 0 {
		return nil, nil
	}
	slices.Sort(categories)
	categories = slices.Compact(categories)
	if err := usage.CheckCategories(categories); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidUsageCategories, err)
	}
	return categories, nil
}
