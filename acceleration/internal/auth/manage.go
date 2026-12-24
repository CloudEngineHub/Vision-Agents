package auth

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// MaxManageTokenTTL is the longest lifetime (exp - iat) accepted on a Management API JWT.
	MaxManageTokenTTL = 15 * time.Minute
	// manageClockSkew allows a small clock skew when validating exp - iat.
	manageClockSkew = time.Minute
)

// ManagePrincipal is the authenticated operator or service calling a Management API endpoint.
type ManagePrincipal struct {
	ActorID   string
	ActorName string
	Scope     string
	KeyID     string
}

// ManageAuthenticator verifies Management API JWTs and checks their scope.
type ManageAuthenticator interface {
	AuthenticateManage(ctx context.Context, r *http.Request, allowedScopes ...string) (ManagePrincipal, error)
}

type manageAuth struct {
	keys KeySet
}

// NewManage returns a ManageAuthenticator backed by keys (ROUTER_AUTH_MANAGE_KEYS).
// When keys is empty, every call fails with ErrManageDisabled.
func NewManage(keys KeySet) ManageAuthenticator {
	return manageAuth{keys: keys}
}

func (m manageAuth) AuthenticateManage(_ context.Context, r *http.Request, allowedScopes ...string) (ManagePrincipal, error) {
	if m.keys.Empty() {
		return ManagePrincipal{}, ErrManageDisabled
	}
	token := ExtractBearerToken(r)
	if token == "" {
		return ManagePrincipal{}, ErrUnauthenticated
	}

	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)
	unverified, _, err := parser.ParseUnverified(token, jwt.MapClaims{})
	if err != nil {
		return ManagePrincipal{}, ErrUnauthenticated
	}
	kid, _ := unverified.Header[headerKID].(string)
	kid = strings.TrimSpace(kid)
	if kid == "" {
		return ManagePrincipal{}, ErrUnauthenticated
	}
	secret, ok := m.keys.Lookup(kid)
	if !ok {
		return ManagePrincipal{}, ErrUnauthenticated
	}

	claims := jwt.MapClaims{}
	if _, err := parser.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
		return secret, nil
	}); err != nil {
		return ManagePrincipal{}, ErrUnauthenticated
	}

	// iat and exp are required, and a management token must be short-lived.
	iat, err := claims.GetIssuedAt()
	if err != nil || iat == nil {
		return ManagePrincipal{}, ErrUnauthenticated
	}
	exp, err := claims.GetExpirationTime()
	if err != nil || exp == nil {
		return ManagePrincipal{}, ErrUnauthenticated
	}
	ttl := exp.Time.Sub(iat.Time)
	if ttl < 0 || ttl > MaxManageTokenTTL+manageClockSkew {
		return ManagePrincipal{}, ErrUnauthenticated
	}

	// Every management call must name its actor for audit logs.
	actorID := stringClaim(claims, "actor_id")
	if actorID == "" {
		return ManagePrincipal{}, ErrUnauthenticated
	}

	scope := stringClaim(claims, "scope")
	if scope != ScopeManage && scope != ScopeActivityRead {
		return ManagePrincipal{}, ErrUnauthenticated
	}
	if len(allowedScopes) > 0 && !slices.Contains(allowedScopes, scope) {
		return ManagePrincipal{}, ErrForbidden
	}

	return ManagePrincipal{
		ActorID:   actorID,
		ActorName: stringClaim(claims, "actor_name"),
		Scope:     scope,
		KeyID:     kid,
	}, nil
}
