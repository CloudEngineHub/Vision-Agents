package auth

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Environment separates a key that spends money from one that does not. It is in the
// credential itself so that a production secret pasted into a test config is visible as
// one before it is used rather than after.
type Environment string

const (
	Live Environment = "live"
	Test Environment = "test"
)

const (
	keyPrefix    = "vak"
	secretPrefix = "vas"
)

// NewCredential mints the two halves of a symmetric HS256 credential. The key id travels
// in the clear (?api_key=<id>) and names which sealed secret to verify with; the secret
// is shown once and stored encrypted in api_keys.secret_sealed.
func NewCredential(env Environment) (key, secret string, err error) {
	if env != Live && env != Test {
		return "", "", fmt.Errorf("auth: unknown environment %q", env)
	}

	body := make([]byte, 8)
	if _, err := rand.Read(body); err != nil {
		return "", "", fmt.Errorf("auth: read random: %w", err)
	}
	// The checksum lets a client library reject a truncated paste locally, with a message
	// that says the key is malformed rather than a 401 that reads as a permissions problem.
	id := hex.EncodeToString(body)
	key = fmt.Sprintf("%s_%s_%s%08x", keyPrefix, env, id, crc32.ChecksumIEEE([]byte(id)))

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("auth: read random: %w", err)
	}
	secret = fmt.Sprintf("%s_%s_%s", secretPrefix, env, base64.RawURLEncoding.EncodeToString(raw))

	return key, secret, nil
}

// Last4 returns the trailing four characters of a secret, for human identification in lists.
func Last4(secret string) string {
	if len(secret) <= 4 {
		return secret
	}
	return secret[len(secret)-4:]
}

// ValidKey reports whether a key is well formed and its checksum matches. It says nothing
// about whether the key exists: it is the cheap check that runs before the database one.
func ValidKey(key string) bool {
	parts := strings.Split(key, "_")
	if len(parts) != 3 || parts[0] != keyPrefix {
		return false
	}
	if Environment(parts[1]) != Live && Environment(parts[1]) != Test {
		return false
	}
	if len(parts[2]) != 24 {
		return false
	}
	id, sum := parts[2][:16], parts[2][16:]
	if _, err := hex.DecodeString(id); err != nil {
		return false
	}
	return sum == fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(id)))
}

// MinSigningKeyBytes is the shortest HMAC secret accepted in ROUTER_AUTH_SIGNING_KEYS and
// ROUTER_AUTH_MANAGE_KEYS (256 bits).
const MinSigningKeyBytes = 32

// KeyEntry is one named HMAC signing key from a KeySet.
type KeyEntry struct {
	ID     string
	Secret []byte
}

// KeySet holds named HMAC keys parsed from "kid1:secret1,kid2:secret2".
type KeySet struct {
	byID    map[string][]byte
	ordered []KeyEntry
}

// ParseKeySet parses a comma-separated list of "kid:secret" entries. An empty string yields
// an empty KeySet with no error. Each secret must be at least MinSigningKeyBytes bytes.
func ParseKeySet(raw string) (KeySet, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return KeySet{}, nil
	}
	parts := strings.Split(trimmed, ",")
	byID := make(map[string][]byte, len(parts))
	ordered := make([]KeyEntry, 0, len(parts))
	for i, part := range parts {
		entry := strings.TrimSpace(part)
		// An entry is named by its place and, when it has one, its kid, never quoted: one that
		// has no kid is often a secret pasted on its own, and the router logs this error.
		place := fmt.Sprintf("entry %d", i+1)
		if entry == "" {
			return KeySet{}, fmt.Errorf("auth: %s of the key set is empty", place)
		}
		kid, secret, ok := strings.Cut(entry, ":")
		kid = strings.TrimSpace(kid)
		secret = strings.TrimSpace(secret)
		if !ok || kid == "" {
			return KeySet{}, fmt.Errorf("auth: %s of the key set has no key id, want kid:secret", place)
		}
		place = fmt.Sprintf("%s (key id %q)", place, kid)
		if secret == "" {
			return KeySet{}, fmt.Errorf("auth: %s of the key set has no secret, want kid:secret", place)
		}
		if len(secret) < MinSigningKeyBytes {
			return KeySet{}, fmt.Errorf("auth: %s of the key set must have a secret of at least %d bytes", place, MinSigningKeyBytes)
		}
		if _, dup := byID[kid]; dup {
			return KeySet{}, fmt.Errorf("auth: %s of the key set repeats a key id", place)
		}
		rawSecret := []byte(secret)
		byID[kid] = rawSecret
		ordered = append(ordered, KeyEntry{ID: kid, Secret: rawSecret})
	}
	return KeySet{byID: byID, ordered: ordered}, nil
}

// Lookup returns the secret for kid.
func (ks KeySet) Lookup(kid string) ([]byte, bool) {
	s, ok := ks.byID[kid]
	return s, ok
}

// Empty reports whether the key set has no keys.
func (ks KeySet) Empty() bool { return len(ks.ordered) == 0 }

// Len returns the number of keys in the set.
func (ks KeySet) Len() int { return len(ks.ordered) }

// Entries returns a copy of all key entries in declaration order.
func (ks KeySet) Entries() []KeyEntry { return slices.Clone(ks.ordered) }

// TokenClaims are the JWT claims carried on Router API requests.
type TokenClaims struct {
	Kind             Kind
	UserID           string
	Email            string
	OrganizationID   string
	OrganizationKYC  string
	OrganizationName string
	OrganizationTier string
	AppID            string
	AppName          string
	APIKey           string
	UsageCategories  []string
	Team             string
	IssuedAt         time.Time
	ExpiresAt        time.Time
}

func (c TokenClaims) toMap() jwt.MapClaims {
	m := jwt.MapClaims{}
	if c.Kind != "" {
		m[claimKind] = string(c.Kind)
	}
	if c.UserID != "" {
		m["user_id"] = c.UserID
	}
	if c.Email != "" {
		m["email"] = c.Email
	}
	if c.OrganizationID != "" {
		m["organization_id"] = c.OrganizationID
	}
	if c.OrganizationKYC != "" {
		m["organization_kyc"] = c.OrganizationKYC
	}
	if c.OrganizationName != "" {
		m["organization_name"] = c.OrganizationName
	}
	if c.OrganizationTier != "" {
		m["organization_tier"] = c.OrganizationTier
	}
	if c.AppID != "" {
		m[claimAppID] = c.AppID
	}
	if c.AppName != "" {
		m["app_name"] = c.AppName
	}
	if c.APIKey != "" {
		m["api_key"] = c.APIKey
	}
	if len(c.UsageCategories) > 0 {
		m["usage_categories"] = c.UsageCategories
	}
	if c.Team != "" {
		m["team"] = c.Team
	}
	now := time.Now().UTC()
	iat := c.IssuedAt
	if iat.IsZero() {
		iat = now
	}
	m["iat"] = iat.Unix()
	if !c.ExpiresAt.IsZero() {
		m["exp"] = c.ExpiresAt.Unix()
	}
	return m
}

// SignTokenHS256 mints an HS256-signed Router API JWT for api_key or proxy mode.
// If kid is non-empty, it is set in the JWT header.
func SignTokenHS256(kid, secret string, claims TokenClaims) (string, error) {
	if secret == "" {
		return "", errors.New("auth: a secret is required to sign a token")
	}
	if claims.ExpiresAt.IsZero() {
		claims.ExpiresAt = time.Now().UTC().Add(time.Hour)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims.toMap())
	if kid != "" {
		tok.Header[headerKID] = kid
	}
	signed, err := tok.SignedString([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("auth: sign HS256 token: %w", err)
	}
	return signed, nil
}

// UnsignedToken builds an unsigned JWT with an unset alg header for noauth mode.
func UnsignedToken(claims TokenClaims) (string, error) {
	header, err := json.Marshal(map[string]string{"typ": "JWT"})
	if err != nil {
		return "", fmt.Errorf("auth: marshal header: %w", err)
	}
	payload, err := json.Marshal(claims.toMap())
	if err != nil {
		return "", fmt.Errorf("auth: marshal claims: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(header) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + ".", nil
}

// ManageClaims are the JWT claims carried on Management API requests.
type ManageClaims struct {
	ActorID   string
	ActorName string
	Scope     string
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// SignManageToken mints an HS256 Management API JWT with kid in the header.
func SignManageToken(kid, secret string, claims ManageClaims) (string, error) {
	if kid == "" || secret == "" {
		return "", errors.New("auth: kid and secret are required to sign a manage token")
	}
	now := time.Now().UTC()
	iat := claims.IssuedAt
	if iat.IsZero() {
		iat = now
	}
	exp := claims.ExpiresAt
	if exp.IsZero() {
		exp = iat.Add(15 * time.Minute)
	}
	m := jwt.MapClaims{
		"scope": claims.Scope,
		"iat":   iat.Unix(),
		"exp":   exp.Unix(),
	}
	if claims.ActorID != "" {
		m["actor_id"] = claims.ActorID
	}
	if claims.ActorName != "" {
		m["actor_name"] = claims.ActorName
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, m)
	tok.Header[headerKID] = kid
	signed, err := tok.SignedString([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("auth: sign manage token: %w", err)
	}
	return signed, nil
}
