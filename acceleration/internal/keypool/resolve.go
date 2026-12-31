package keypool

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// ErrEmptyPrimaryPool says the account's primary credential variable was set in the
// environment but contained no valid keys, so the resolver refused to fall back to a legacy
// alias.
var ErrEmptyPrimaryPool = errors.New("keypool: primary credential variable is set but holds no valid keys")

// AccountPoolResolution describes the credential pool resolved for one provider account.
type AccountPoolResolution struct {
	// Keys are the parsed API keys in deterministic order.
	Keys []string
	// Raw is Keys joined with commas, ready for Spec.APIKey.
	Raw string
	// SourceEnv is the environment variable name the keys were read from.
	SourceEnv string
	// UsedLegacyAlias is true when the primary variable was completely absent and a
	// permitted same-account legacy alias supplied the pool.
	UsedLegacyAlias bool
	// PrimaryPresent is true when the primary variable or any numbered sibling was set in
	// the environment, even if its value was blank.
	PrimaryPresent bool
}

// ResolveAccountPool resolves one account's credential pool from primaryEnv, with an optional
// same-account legacyAliasEnv during Rocky migration.
//
// When primaryEnv (or any numbered primaryEnv_<n>) is present in the environment, it wins
// exclusively: legacy keys are never merged, and a blank or malformed primary value returns
// ErrEmptyPrimaryPool rather than falling back to legacyAliasEnv. Only when primaryEnv is
// completely absent and allowLegacyAlias is true does the resolver read legacyAliasEnv.
func ResolveAccountPool(primaryEnv, legacyAliasEnv string, allowLegacyAlias bool) (AccountPoolResolution, error) {
	if primaryEnv != "" && hasEnvOrNumbered(primaryEnv) {
		keys := Parse(numbered(primaryEnv)...)
		if len(keys) == 0 {
			return AccountPoolResolution{PrimaryPresent: true}, ErrEmptyPrimaryPool
		}
		raw := strings.Join(keys, ",")
		sharedMu.Lock()
		if _, ok := readFrom[raw]; !ok {
			readFrom[raw] = primaryEnv
		}
		sharedMu.Unlock()
		return AccountPoolResolution{
			Keys:           keys,
			Raw:            raw,
			SourceEnv:      primaryEnv,
			PrimaryPresent: true,
		}, nil
	}

	if allowLegacyAlias && legacyAliasEnv != "" {
		if keys := Env(legacyAliasEnv); len(keys) > 0 {
			return AccountPoolResolution{
				Keys:            keys,
				Raw:             strings.Join(keys, ","),
				SourceEnv:       legacyAliasEnv,
				UsedLegacyAlias: true,
			}, nil
		}
	}

	return AccountPoolResolution{}, nil
}

// hasEnvOrNumbered reports whether name itself or any canonical numbered sibling name_<n>
// exists in the process environment.
func hasEnvOrNumbered(name string) bool {
	if _, ok := os.LookupEnv(name); ok {
		return true
	}
	prefix := name + "_"
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		suffix, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err == nil && n >= 0 && strconv.Itoa(n) == suffix {
			return true
		}
	}
	return false
}
