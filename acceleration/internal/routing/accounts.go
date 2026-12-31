package routing

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

// AuthType identifies how a provider account authenticates outbound requests.
type AuthType string

const (
	AuthAPIKey           AuthType = "api_key"
	AuthWorkloadIdentity AuthType = "workload_identity"
	AuthKeyless          AuthType = "keyless"
	AuthTenantKey        AuthType = "tenant_key"
)

// WorkloadUse classifies the authorized purpose of traffic on a provider account.
type WorkloadUse string

const (
	UseGeneral       WorkloadUse = "general"
	UseApprovedHIPAA WorkloadUse = "approved_hipaa"
)

// AccountAuth declares how an account obtains its outbound credential without storing any
// secret value in YAML.
type AccountAuth struct {
	Type AuthType `yaml:"type"`
	// APIKeyEnv names the primary Rocky environment variable for this account's pool.
	APIKeyEnv string `yaml:"api_key_env"`
	// LegacyAPIKeyEnv names an optional same-account general Rocky variable permitted only
	// during migration when APIKeyEnv is absent. It is forbidden on HIPAA-authorized accounts.
	LegacyAPIKeyEnv string `yaml:"legacy_api_key_env"`
	// ProjectEnv names the environment variable holding a cloud project ID for workload
	// identity accounts such as Google Cloud Vertex AI.
	ProjectEnv string `yaml:"project_env"`
}

// EffectiveType returns the resolved authentication type, defaulting to api_key when
// api_key_env is declared.
func (a AccountAuth) EffectiveType() AuthType {
	if a.Type != "" {
		return a.Type
	}
	if a.APIKeyEnv != "" {
		return AuthAPIKey
	}
	return ""
}

// AccountHandling declares the contractual data handling verified for one provider account
// or operating mode.
type AccountHandling struct {
	HIPAA           bool              `yaml:"hipaa"`
	TrainsOnData    options.Claim     `yaml:"trains_on_data"`
	Retention       options.Retention `yaml:"retention"`
	OwnKeyRetention options.Retention `yaml:"own_key_retention"`
}

// DataHandling converts AccountHandling into options.DataHandling for policy evaluation.
func (h AccountHandling) DataHandling() options.DataHandling {
	return options.DataHandling{
		TrainsOnData:    h.TrainsOnData,
		Retention:       h.Retention,
		OwnKeyRetention: h.OwnKeyRetention,
	}
}

// AdapterControls holds typed mandatory request parameters that an adapter must enforce on
// outbound calls for a binding's data guarantees to hold.
type AdapterControls struct {
	Store      *bool `yaml:"store,omitempty"`
	Background *bool `yaml:"background,omitempty"`
	MIPOptOut  *bool `yaml:"mip_opt_out,omitempty"`
}

// Empty reports whether no mandatory adapter control is configured.
func (c AdapterControls) Empty() bool {
	return c.Store == nil && c.Background == nil && c.MIPOptOut == nil
}

// Merge returns c with any non-nil field of over applied on top.
func (c AdapterControls) Merge(over AdapterControls) AdapterControls {
	merged := c
	if over.Store != nil {
		v := *over.Store
		merged.Store = &v
	}
	if over.Background != nil {
		v := *over.Background
		merged.Background = &v
	}
	if over.MIPOptOut != nil {
		v := *over.MIPOptOut
		merged.MIPOptOut = &v
	}
	return merged
}

// Equal reports whether both AdapterControls specify identical settings.
func (c AdapterControls) Equal(other AdapterControls) bool {
	return equalBoolPtr(c.Store, other.Store) &&
		equalBoolPtr(c.Background, other.Background) &&
		equalBoolPtr(c.MIPOptOut, other.MIPOptOut)
}

// Key returns a deterministic cache-key fragment representing the configured controls.
func (c AdapterControls) Key() string {
	return fmt.Sprintf("store=%s,bg=%s,mip=%s", formatBoolPtr(c.Store), formatBoolPtr(c.Background), formatBoolPtr(c.MIPOptOut))
}

func equalBoolPtr(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func formatBoolPtr(v *bool) string {
	if v == nil {
		return "-"
	}
	if *v {
		return "true"
	}
	return "false"
}

// AccountConfig describes one deployment-owned provider account in private
// provider-accounts.yaml. It carries references and guarantees, never raw secret values.
type AccountConfig struct {
	Provider          string          `yaml:"provider"`
	Service           string          `yaml:"service"`
	Organization      string          `yaml:"organization"`
	Project           string          `yaml:"project"`
	QuotaGroup        string          `yaml:"quota_group"`
	InvoiceAccountRef string          `yaml:"invoice_account_ref"`
	CostCard          string          `yaml:"cost_card"`
	EvidenceRef       string          `yaml:"evidence_ref"`
	EvidenceExpiresAt string          `yaml:"evidence_expires_at"`
	Revoked           bool            `yaml:"revoked"`
	Auth              AccountAuth     `yaml:"auth"`
	AllowedUses       []WorkloadUse   `yaml:"allowed_uses"`
	Handling          AccountHandling `yaml:"handling"`
}

// ProfileRoute binds one account inside a profile region with optional endpoint, geography,
// control, cost card, or customer-safe pricing attribute overrides.
type ProfileRoute struct {
	Account         string            `yaml:"account"`
	Endpoint        string            `yaml:"endpoint"`
	Processing      string            `yaml:"processing"`
	Storage         string            `yaml:"storage"`
	CostCard        string            `yaml:"cost_card"`
	Operation       string            `yaml:"operation"`
	Controls        AdapterControls   `yaml:"controls"`
	PriceAttributes map[string]string `yaml:"price_attributes,omitempty"`
}

// ProfileRegion configures the regional endpoint and ordered accounts or routes for a
// serving profile.
type ProfileRegion struct {
	Endpoint        string            `yaml:"endpoint"`
	Processing      string            `yaml:"processing"`
	Storage         string            `yaml:"storage"`
	Accounts        []string          `yaml:"accounts"`
	Routes          []ProfileRoute    `yaml:"routes"`
	PriceAttributes map[string]string `yaml:"price_attributes,omitempty"`
}

// ProfileMode defines an operating mode on a serving profile that changes outbound controls
// and effective handling on the same underlying account (for example Deepgram mip_opt_out).
type ProfileMode struct {
	Name               string            `yaml:"name"`
	AllowedUses        []WorkloadUse     `yaml:"allowed_uses"`
	Controls           AdapterControls   `yaml:"controls"`
	Handling           *AccountHandling  `yaml:"handling"`
	RegionalProcessing bool              `yaml:"regional_processing"`
	CostCard           string            `yaml:"cost_card"`
	PriceAttributes    map[string]string `yaml:"price_attributes,omitempty"`
}

// ServingProfile defines a reusable operation, regional routes, controls and optional modes
// referenced by models in router.yaml via `profiles: <name>`.
type ServingProfile struct {
	Operation       string                   `yaml:"operation"`
	Controls        AdapterControls          `yaml:"controls"`
	Regions         map[string]ProfileRegion `yaml:"regions"`
	Modes           []ProfileMode            `yaml:"modes"`
	PriceAttributes map[string]string        `yaml:"price_attributes,omitempty"`
}

// ProviderAccountsConfig is the private per-deployment overlay defining provider accounts
// and serving profiles.
type ProviderAccountsConfig struct {
	Revision string                    `yaml:"revision"`
	Accounts map[string]AccountConfig  `yaml:"accounts"`
	Profiles map[string]ServingProfile `yaml:"profiles"`
}

// Binding is the immutable compiled execution target attached to a ProviderConfig. Legacy
// router.yaml declarations produce a non-explicit binding; profile-backed declarations
// produce an explicit binding with an opaque ID, revision, authorization scope and cost
// attribution.
type Binding struct {
	ID                string
	Revision          string
	AccountID         string
	ProfileName       string
	Mode              string
	Operation         string
	Processor         string
	QuotaGroup        string
	InvoiceAccountRef string
	CostCard          string
	CostRegion        string
	// PriceAttributes are customer-safe pricing condition attributes (such as
	// data_residency="us" or inference_geo="us") attached to every ItemOf/CostItemOf
	// lookup and recorded on the request row so privacy-policy surcharges select the
	// matching customer sell SKU and vendor cost card.
	PriceAttributes   map[string]string
	AllowedUses       []WorkloadUse
	ProcessingRegion  string
	StorageRegion     string
	Controls          AdapterControls
	Auth              AccountAuth
	EvidenceRef       string
	EvidenceExpiresAt time.Time
	Revoked           bool
	Explicit          bool
}

// AllowsUse reports whether the binding authorizes traffic with the given purpose. Legacy
// non-explicit bindings retain pre-profile behavior and allow general and HIPAA traffic
// subject to ProviderConfig.Permits.
func (b Binding) AllowsUse(use WorkloadUse) bool {
	if !b.Explicit {
		return true
	}
	return slices.Contains(b.AllowedUses, use)
}

// EvidenceValidAt reports whether the binding's authorization evidence is still valid at at.
func (b Binding) EvidenceValidAt(at time.Time) bool {
	if b.EvidenceExpiresAt.IsZero() {
		return true
	}
	return !at.After(b.EvidenceExpiresAt)
}

// LoadProviderAccounts loads and validates the private provider-accounts overlay from either
// a file path or inline YAML (for example ROUTER_PROVIDER_ACCOUNTS_YAML). Setting both is
// refused so deployments never silently pick the wrong source.
func LoadProviderAccounts(filePath, inlineYAML string) (*ProviderAccountsConfig, error) {
	filePath = strings.TrimSpace(filePath)
	inlineYAML = strings.TrimSpace(inlineYAML)
	if filePath != "" && inlineYAML != "" {
		return nil, errors.New("routing: provider accounts cannot set both file and inline YAML")
	}
	if filePath == "" && inlineYAML == "" {
		return nil, nil
	}
	var raw []byte
	if filePath != "" {
		var err error
		raw, err = os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("routing: read provider accounts %s: %w", filePath, err)
		}
	} else {
		raw = []byte(inlineYAML)
	}
	return ParseProviderAccounts(raw)
}

// ParseProviderAccounts parses and validates a provider-accounts YAML document.
func ParseProviderAccounts(raw []byte) (*ProviderAccountsConfig, error) {
	var cfg ProviderAccountsConfig
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("routing: parse provider accounts: %w", err)
	}
	if cfg.Revision == "" {
		sum := sha256.Sum256(raw)
		cfg.Revision = "rev_" + hex.EncodeToString(sum[:6])
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate checks every account and serving profile in the overlay before activation.
func (c *ProviderAccountsConfig) Validate() error {
	if c == nil {
		return nil
	}
	if len(c.Accounts) == 0 {
		return errors.New("routing: provider accounts must declare at least one account")
	}
	for _, id := range slices.Sorted(maps.Keys(c.Accounts)) {
		if err := validateAccount(id, c.Accounts[id]); err != nil {
			return fmt.Errorf("routing: account %q: %w", id, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		if err := validateProfile(c.Profiles[name], c.Accounts); err != nil {
			return fmt.Errorf("routing: profile %q: %w", name, err)
		}
	}
	return nil
}

func validateAccount(id string, acct AccountConfig) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("account id must not be empty")
	}
	if strings.TrimSpace(acct.Provider) == "" {
		return errors.New("provider is required")
	}
	if len(acct.AllowedUses) == 0 {
		return errors.New("allowed_uses must list at least one use")
	}
	seenUse := make(map[WorkloadUse]struct{}, len(acct.AllowedUses))
	for _, use := range acct.AllowedUses {
		if use != UseGeneral && use != UseApprovedHIPAA {
			return fmt.Errorf("unknown allowed_uses value %q", use)
		}
		if _, dup := seenUse[use]; dup {
			return fmt.Errorf("duplicate allowed_uses value %q", use)
		}
		seenUse[use] = struct{}{}
	}
	if !acct.Handling.DataHandling().Valid() {
		return fmt.Errorf("invalid handling (%q, %q)", acct.Handling.TrainsOnData, acct.Handling.Retention)
	}
	if acct.EvidenceExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, acct.EvidenceExpiresAt); err != nil {
			return fmt.Errorf("evidence_expires_at must be RFC3339: %w", err)
		}
	}
	return validateAccountAuth(acct)
}

func validateAccountAuth(acct AccountConfig) error {
	auth := acct.Auth
	kind := auth.EffectiveType()
	switch kind {
	case AuthAPIKey:
		if auth.APIKeyEnv == "" || !envName.MatchString(auth.APIKeyEnv) {
			return fmt.Errorf("api_key auth requires a valid api_key_env, got %q", auth.APIKeyEnv)
		}
		if auth.LegacyAPIKeyEnv != "" {
			if !envName.MatchString(auth.LegacyAPIKeyEnv) {
				return fmt.Errorf("legacy_api_key_env %q is not a valid environment variable name", auth.LegacyAPIKeyEnv)
			}
			if auth.LegacyAPIKeyEnv == auth.APIKeyEnv {
				return errors.New("legacy_api_key_env must differ from api_key_env")
			}
			// A HIPAA-authorized account must never silently read a general legacy pool.
			if acct.Handling.HIPAA || slices.Contains(acct.AllowedUses, UseApprovedHIPAA) {
				return errors.New("legacy_api_key_env is not permitted on HIPAA-authorized accounts")
			}
		}
	case AuthWorkloadIdentity:
		if auth.APIKeyEnv != "" || auth.LegacyAPIKeyEnv != "" {
			return errors.New("workload_identity auth cannot set api_key_env or legacy_api_key_env")
		}
		if auth.ProjectEnv != "" && !envName.MatchString(auth.ProjectEnv) {
			return fmt.Errorf("project_env %q is not a valid environment variable name", auth.ProjectEnv)
		}
	case AuthKeyless, AuthTenantKey:
		if auth.APIKeyEnv != "" || auth.LegacyAPIKeyEnv != "" {
			return fmt.Errorf("%s auth cannot set api_key_env or legacy_api_key_env", kind)
		}
	default:
		return fmt.Errorf("unsupported auth type %q", kind)
	}
	return nil
}

func validateProfile(profile ServingProfile, accounts map[string]AccountConfig) error {
	if strings.TrimSpace(profile.Operation) == "" {
		return errors.New("operation is required")
	}
	if len(profile.Regions) == 0 {
		return errors.New("must declare at least one region")
	}
	if err := validatePriceAttributes(profile.PriceAttributes); err != nil {
		return fmt.Errorf("price_attributes: %w", err)
	}
	seenModes := make(map[string]struct{}, len(profile.Modes))
	for _, mode := range profile.Modes {
		if strings.TrimSpace(mode.Name) == "" {
			return errors.New("mode name must not be empty")
		}
		if _, dup := seenModes[mode.Name]; dup {
			return fmt.Errorf("duplicate mode %q", mode.Name)
		}
		seenModes[mode.Name] = struct{}{}
		for _, use := range mode.AllowedUses {
			if use != UseGeneral && use != UseApprovedHIPAA {
				return fmt.Errorf("mode %q declares unknown allowed_uses %q", mode.Name, use)
			}
		}
		if mode.Handling != nil && !mode.Handling.DataHandling().Valid() {
			return fmt.Errorf("mode %q declares invalid handling (%q, %q)", mode.Name, mode.Handling.TrainsOnData, mode.Handling.Retention)
		}
		if err := validatePriceAttributes(mode.PriceAttributes); err != nil {
			return fmt.Errorf("mode %q price_attributes: %w", mode.Name, err)
		}
	}

	for _, region := range slices.Sorted(maps.Keys(profile.Regions)) {
		if !pricing.ValidRegion(region) {
			return fmt.Errorf("region %q is invalid", region)
		}
		reg := profile.Regions[region]
		if err := validatePriceAttributes(reg.PriceAttributes); err != nil {
			return fmt.Errorf("region %q price_attributes: %w", region, err)
		}
		if reg.Endpoint != "" {
			if err := validateEndpointURL(reg.Endpoint); err != nil {
				return fmt.Errorf("region %q endpoint: %w", region, err)
			}
		}
		if len(reg.Accounts) > 0 && len(reg.Routes) > 0 {
			return fmt.Errorf("region %q cannot declare both accounts and routes", region)
		}
		routes := reg.resolvedRoutes()
		if len(routes) == 0 {
			return fmt.Errorf("region %q must declare at least one account or route", region)
		}
		seenAccount := make(map[string]struct{}, len(routes))
		for _, route := range routes {
			acct, ok := accounts[route.Account]
			if !ok {
				return fmt.Errorf("region %q references unknown account %q", region, route.Account)
			}
			if _, dup := seenAccount[route.Account]; dup {
				return fmt.Errorf("region %q lists account %q twice", region, route.Account)
			}
			seenAccount[route.Account] = struct{}{}
			if err := validatePriceAttributes(route.PriceAttributes); err != nil {
				return fmt.Errorf("region %q route %q price_attributes: %w", region, route.Account, err)
			}
			if route.Endpoint != "" {
				if err := validateEndpointURL(route.Endpoint); err != nil {
					return fmt.Errorf("region %q route %q endpoint: %w", region, route.Account, err)
				}
			}
			for _, mode := range profile.Modes {
				if mode.Handling != nil && mode.Handling.HIPAA && !acct.Handling.HIPAA {
					return fmt.Errorf("region %q route %q mode %q cannot grant hipaa on a non-HIPAA account", region, route.Account, mode.Name)
				}
				if len(mode.AllowedUses) > 0 && len(intersectUses(acct.AllowedUses, mode.AllowedUses)) == 0 {
					return fmt.Errorf("region %q route %q mode %q has no allowed_uses in common with account %q", region, route.Account, mode.Name, route.Account)
				}
			}
		}
	}
	return nil
}

var priceAttrPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

var forbiddenPriceAttrKeys = map[string]struct{}{
	"account_id":           {},
	"api_key":              {},
	"api_key_env":          {},
	"binding_id":           {},
	"binding_revision":     {},
	"caller":               {},
	"cost_card":            {},
	"cost_version":         {},
	"evidence_ref":         {},
	"free_cost_micros":     {},
	"invoice_account_ref":  {},
	"measured_by":          {},
	"provider_cost_micros": {},
	"quota_group":          {},
	"usage_estimated":      {},
	"vendor_cost_micros":   {},
}

func validatePriceAttributes(attrs map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		if !priceAttrPattern.MatchString(k) {
			return fmt.Errorf("invalid attribute key %q (must match %s)", k, priceAttrPattern.String())
		}
		if _, forbidden := forbiddenPriceAttrKeys[k]; forbidden {
			return fmt.Errorf("attribute key %q is reserved and cannot be exposed in customer pricing", k)
		}
		v := attrs[k]
		if !priceAttrPattern.MatchString(v) {
			return fmt.Errorf("invalid attribute value %q for key %q (must match %s)", v, k, priceAttrPattern.String())
		}
	}
	return nil
}

func mergePriceAttributes(layers ...map[string]string) map[string]string {
	var merged map[string]string
	for _, layer := range layers {
		if len(layer) == 0 {
			continue
		}
		if merged == nil {
			merged = make(map[string]string, len(layer))
		}
		maps.Copy(merged, layer)
	}
	return merged
}

func validateEndpointURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http" && parsed.Scheme != "wss" && parsed.Scheme != "ws") || parsed.Host == "" {
		return fmt.Errorf("invalid endpoint URL %q", raw)
	}
	return nil
}

func (r ProfileRegion) resolvedRoutes() []ProfileRoute {
	if len(r.Routes) > 0 {
		return r.Routes
	}
	routes := make([]ProfileRoute, len(r.Accounts))
	for i, acct := range r.Accounts {
		routes[i] = ProfileRoute{Account: acct}
	}
	return routes
}

// LoadConfigWithAccounts reads router.yaml from configPath (or the embedded default when
// empty) and compiles any profile-backed models against accounts. When accounts is nil,
// LoadConfigWithAccounts behaves identically to LoadConfig.
func LoadConfigWithAccounts(configPath string, accounts *ProviderAccountsConfig) (Config, BAAs, error) {
	raw, err := readConfig(configPath)
	if err != nil {
		return nil, nil, err
	}
	return parseFileWithAccounts(raw, accounts)
}

func expandProvidersWithAccounts(modality Modality, providers []ProviderConfig, accounts *ProviderAccountsConfig) ([]ProviderConfig, error) {
	expanded := make([]ProviderConfig, 0, len(providers))
	for _, provider := range providers {
		if provider.Profiles == "" {
			legacy, err := expandRegions([]ProviderConfig{provider})
			if err != nil {
				return nil, err
			}
			for i := range legacy {
				legacy[i].Binding = Binding{Revision: "legacy"}
			}
			expanded = append(expanded, legacy...)
			continue
		}
		if provider.Region != "" || provider.Endpoint != "" || provider.APIKeyEnv != "" || len(provider.Regions) > 0 {
			return nil, fmt.Errorf("%s cannot mix profiles with region, endpoint, api_key_env or regions", provider.Name())
		}
		if accounts == nil {
			return nil, fmt.Errorf("%s references profile %q, but no provider accounts overlay was loaded", provider.Name(), provider.Profiles)
		}
		profile, ok := accounts.Profiles[provider.Profiles]
		if !ok {
			return nil, fmt.Errorf("%s references unknown profile %q", provider.Name(), provider.Profiles)
		}

		regions := slices.Sorted(maps.Keys(profile.Regions))
		if idx := slices.Index(regions, pricing.DefaultRegion); idx > 0 {
			copy(regions[1:idx+1], regions[:idx])
			regions[0] = pricing.DefaultRegion
		}

		modes := profile.Modes
		if len(modes) == 0 {
			modes = []ProfileMode{{}}
		}

		for _, region := range regions {
			reg := profile.Regions[region]
			for _, route := range reg.resolvedRoutes() {
				acct := accounts.Accounts[route.Account]
				var expiresAt time.Time
				if acct.EvidenceExpiresAt != "" {
					expiresAt, _ = time.Parse(time.RFC3339, acct.EvidenceExpiresAt)
				}
				for _, mode := range modes {
					handling := effectiveHandling(acct.Handling, mode.Handling)
					uses := acct.AllowedUses
					if len(mode.AllowedUses) > 0 {
						uses = intersectUses(acct.AllowedUses, mode.AllowedUses)
					}
					operation := cmp.Or(route.Operation, profile.Operation)
					controls := profile.Controls.Merge(route.Controls).Merge(mode.Controls)
					processing := cmp.Or(route.Processing, reg.Processing)
					if processing == "" && mode.RegionalProcessing {
						processing = region
					}
					if processing == "" {
						processing = region
					}
					storage := cmp.Or(route.Storage, reg.Storage)
					costCard := cmp.Or(route.CostCard, mode.CostCard, acct.CostCard)
					endpoint := cmp.Or(route.Endpoint, reg.Endpoint)
					priceAttrs := mergePriceAttributes(profile.PriceAttributes, reg.PriceAttributes, route.PriceAttributes, mode.PriceAttributes)

					compiled := provider
					compiled.Profiles = ""
					compiled.Regions = nil
					compiled.Region = region
					compiled.Endpoint = endpoint
					if acct.Auth.EffectiveType() == AuthAPIKey {
						compiled.APIKeyEnv = acct.Auth.APIKeyEnv
					} else {
						compiled.APIKeyEnv = ""
					}
					compiled.DataPolicy = handling.DataHandling()
					compiled.BAA = handling.HIPAA
					compiled.Binding = Binding{
						ID:                makeBindingID(modality, provider.Provider, provider.Model, region, route.Account, mode.Name, operation),
						Revision:          accounts.Revision,
						AccountID:         route.Account,
						ProfileName:       provider.Profiles,
						Mode:              mode.Name,
						Operation:         operation,
						Processor:         cmp.Or(acct.Service, acct.Provider),
						QuotaGroup:        cmp.Or(acct.QuotaGroup, route.Account),
						InvoiceAccountRef: acct.InvoiceAccountRef,
						CostCard:          costCard,
						CostRegion:        region,
						PriceAttributes:   priceAttrs,
						AllowedUses:       slices.Clone(uses),
						ProcessingRegion:  processing,
						StorageRegion:     storage,
						Controls:          controls,
						Auth:              acct.Auth,
						EvidenceRef:       acct.EvidenceRef,
						EvidenceExpiresAt: expiresAt,
						Revoked:           acct.Revoked,
						Explicit:          true,
					}
					expanded = append(expanded, compiled)
				}
			}
		}
	}
	return expanded, nil
}

func effectiveHandling(base AccountHandling, override *AccountHandling) AccountHandling {
	if override == nil {
		return base
	}
	out := base
	if override.TrainsOnData != "" {
		out.TrainsOnData = override.TrainsOnData
	}
	if override.Retention != "" {
		out.Retention = override.Retention
	}
	if override.OwnKeyRetention != "" {
		out.OwnKeyRetention = override.OwnKeyRetention
	}
	// A mode may restrict HIPAA (false) when base is true, or keep base's HIPAA flag,
	// and validation guarantees a mode never elevates a non-HIPAA account.
	if override.HIPAA {
		out.HIPAA = base.HIPAA
	}
	return out
}

func intersectUses(a, b []WorkloadUse) []WorkloadUse {
	var out []WorkloadUse
	for _, use := range a {
		if slices.Contains(b, use) {
			out = append(out, use)
		}
	}
	return out
}

func makeBindingID(modality Modality, provider, model, region, accountID, mode, operation string) string {
	h := sha256.New()
	for _, part := range []string{string(modality), provider, model, region, accountID, mode, operation} {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return "bnd_" + hex.EncodeToString(h.Sum(nil)[:6])
}

// bindingKeyOf identifies a ProviderConfig's runtime credential and readiness slot: its
// opaque Binding.ID for profile-compiled bindings, or its legacy (name, region) instance.
func bindingKeyOf(p ProviderConfig) string {
	if p.Binding.Explicit && p.Binding.ID != "" {
		return p.Binding.ID
	}
	return instanceOf(p).String()
}

// AccountCheckStatus summarizes the redacted readiness of one configured account. It never
// contains secret values.
type AccountCheckStatus struct {
	AccountID       string
	Provider        string
	AuthType        AuthType
	SourceEnv       string
	KeyCount        int
	UsedLegacyAlias bool
	Ready           bool
	EvidenceExpired bool
	Revoked         bool
	Issue           string
}

// AccountCheckReport is the redacted result of validating a provider-accounts overlay
// against the current environment and routing config.
type AccountCheckReport struct {
	Revision string
	Accounts []AccountCheckStatus
	Issues   []string
}

// OK reports whether no issues were found across accounts or routes.
func (r AccountCheckReport) OK() bool {
	return len(r.Issues) == 0
}

// CheckAccounts validates every account's credential pool resolution, evidence expiry and
// revocation against the current environment without exposing any secret values.
func CheckAccounts(cfg Config, accounts *ProviderAccountsConfig, now time.Time) AccountCheckReport {
	return CheckAccountsWithPricing(cfg, accounts, nil, nil, now)
}

// CheckAccountsWithPricing validates account credentials, evidence expiry, revocation, and
// (when pricer / costPricer are provided) pricing coverage and non-negative margin across
// every compiled binding. This catches privacy-policy bindings (such as US regional data
// residency or HIPAA accounts) whose private vendor cost exceeds the matched customer sell
// price before rollout.
func CheckAccountsWithPricing(cfg Config, accounts *ProviderAccountsConfig, pricer pricing.Pricer, costPricer pricing.CostPricer, now time.Time) AccountCheckReport {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	report := AccountCheckReport{}
	if accounts != nil {
		report.Revision = accounts.Revision
		for _, id := range slices.Sorted(maps.Keys(accounts.Accounts)) {
			acct := accounts.Accounts[id]
			status := AccountCheckStatus{
				AccountID: id,
				Provider:  acct.Provider,
				AuthType:  acct.Auth.EffectiveType(),
				Revoked:   acct.Revoked,
			}
			if acct.EvidenceExpiresAt != "" {
				if exp, err := time.Parse(time.RFC3339, acct.EvidenceExpiresAt); err == nil && now.After(exp) {
					status.EvidenceExpired = true
					status.Issue = "authorization evidence expired"
				}
			}
			if acct.Revoked {
				status.Issue = "account is revoked"
			}
			switch status.AuthType {
			case AuthAPIKey:
				allowLegacy := !acct.Handling.HIPAA && !slices.Contains(acct.AllowedUses, UseApprovedHIPAA) && acct.Auth.LegacyAPIKeyEnv != ""
				res, err := keypool.ResolveAccountPool(acct.Auth.APIKeyEnv, acct.Auth.LegacyAPIKeyEnv, allowLegacy)
				if err != nil {
					status.Issue = fmt.Sprintf("primary env %s is set but holds no valid keys", acct.Auth.APIKeyEnv)
				} else if len(res.Keys) == 0 {
					status.Issue = fmt.Sprintf("credential env %s is not set", acct.Auth.APIKeyEnv)
				} else {
					status.SourceEnv = res.SourceEnv
					status.KeyCount = len(res.Keys)
					status.UsedLegacyAlias = res.UsedLegacyAlias
					status.Ready = !status.Revoked && !status.EvidenceExpired
				}
			case AuthWorkloadIdentity:
				if acct.Auth.ProjectEnv != "" {
					if strings.TrimSpace(os.Getenv(acct.Auth.ProjectEnv)) == "" {
						status.Issue = fmt.Sprintf("project env %s is not set", acct.Auth.ProjectEnv)
					} else {
						status.SourceEnv = acct.Auth.ProjectEnv
						status.Ready = !status.Revoked && !status.EvidenceExpired
					}
				} else {
					status.Ready = !status.Revoked && !status.EvidenceExpired
				}
			case AuthKeyless, AuthTenantKey:
				status.Ready = !status.Revoked && !status.EvidenceExpired
			}
			if status.Issue != "" {
				report.Issues = append(report.Issues, fmt.Sprintf("account %s: %s", id, status.Issue))
			}
			report.Accounts = append(report.Accounts, status)
		}
	}
	for _, modality := range slices.Sorted(maps.Keys(cfg)) {
		for _, provider := range cfg[modality].Providers {
			if provider.Binding.Explicit && provider.Binding.Revoked {
				report.Issues = append(report.Issues, fmt.Sprintf("%s %s (%s): binding %s references revoked account %s",
					modality, provider.Name(), provider.Region, provider.Binding.ID, provider.Binding.AccountID))
			}
			if pricer != nil {
				report.Issues = append(report.Issues, checkBindingPricing(modality, provider, pricer, costPricer)...)
			}
		}
	}
	return report
}

func checkBindingPricing(modality Modality, provider ProviderConfig, pricer pricing.Pricer, costPricer pricing.CostPricer) []string {
	if provider.Provider == CustomProvider || provider.BYOK {
		return nil
	}
	sellItem := ItemOf(modality, provider, nil)
	label := fmt.Sprintf("%s %s (%s)", modality, provider.Name(), sellItem.Region)
	if provider.Binding.ID != "" {
		label += fmt.Sprintf(" binding %s", provider.Binding.ID)
	}
	if len(sellItem.Attributes) > 0 {
		label += fmt.Sprintf(" [%s]", whenKey(sellItem.Attributes))
	}

	if !pricer.Covers(sellItem) {
		return []string{fmt.Sprintf("%s: unpriced in customer price list", label)}
	}
	sellEntry, ok := pricer.Entry(sellItem)
	if !ok || sellEntry.Free || sellEntry.Local {
		return nil
	}

	var issues []string
	// Verify the customer sell entry itself is never below its own reference vendor rates.
	issues = append(issues, compareVendorVsSell(label, "reference", sellEntry.Rates, sellEntry.Tiers, sellEntry.Prices, sellEntry.PriceTiers)...)

	if costPricer != nil && provider.Binding.CostCard != "" {
		costItem := CostItemOf(modality, provider, nil)
		if !costPricer.CoversCost(costItem) {
			issues = append(issues, fmt.Sprintf("%s: missing or withdrawn private cost card entry for cost_card=%q", label, costItem.CostCard))
			return issues
		}
		if costEntry, found := costPricer.CostEntry(costItem); found {
			issues = append(issues, compareVendorVsSell(label, "cost_card="+costItem.CostCard, costEntry.Rates, costEntry.Tiers, sellEntry.Prices, sellEntry.PriceTiers)...)
		}
	}
	return issues
}

func compareVendorVsSell(label, source string, vendorRates map[pricing.Meter]pricing.Rate, vendorTiers []pricing.Tier, sellPrices map[pricing.Meter]pricing.Rate, sellTiers []pricing.Tier) []string {
	var issues []string
	checkMap := func(scope string, vendor map[pricing.Meter]pricing.Rate, sell map[pricing.Meter]pricing.Rate) {
		for _, meter := range slices.Sorted(maps.Keys(vendor)) {
			vr := vendor[meter]
			if vr.USD <= 0 || vr.Per <= 0 {
				continue
			}
			sr, ok := resolveSellRate(sell, meter)
			if !ok {
				issues = append(issues, fmt.Sprintf("%s (%s%s): vendor meter %s ($%g/%d) has no customer sell price",
					label, source, scope, meter, vr.USD, vr.Per))
				continue
			}
			vendorPerUnit := vr.USD / float64(vr.Per)
			sellPerUnit := sr.USD / float64(sr.Per)
			if vendorPerUnit > sellPerUnit*(1+1e-9) {
				issues = append(issues, fmt.Sprintf("%s (%s%s): negative margin on %s: vendor cost $%g/%d exceeds customer sell price $%g/%d (configure price_attributes and a matching customer when price entry)",
					label, source, scope, meter, vr.USD, vr.Per, sr.USD, sr.Per))
			}
		}
	}
	checkMap("", vendorRates, sellPrices)
	for _, vt := range vendorTiers {
		matchedSell := sellPrices
		for _, st := range sellTiers {
			if st.AboveInputTokens <= vt.AboveInputTokens {
				matchedSell = st.Rates
			}
		}
		checkMap(fmt.Sprintf(" >%d input tokens", vt.AboveInputTokens), vt.Rates, matchedSell)
	}
	return issues
}

// resolveSellRate looks up meter in sellPrices, falling back along the same coarse meter
// hierarchy as pricing.List.
func resolveSellRate(sell map[pricing.Meter]pricing.Rate, meter pricing.Meter) (pricing.Rate, bool) {
	if r, ok := sell[meter]; ok {
		return r, true
	}
	switch meter {
	case pricing.CachedInputTokens, pricing.CacheWriteInputTokens, pricing.CacheWrite1hInputTokens,
		pricing.InputTextTokens, pricing.InputAudioTokens, pricing.InputImageTokens:
		r, ok := sell[pricing.InputTokens]
		return r, ok
	case pricing.CachedInputTextTokens, pricing.CachedInputAudioTokens, pricing.CachedInputImageTokens:
		if r, ok := sell[pricing.CachedInputTokens]; ok {
			return r, true
		}
		r, ok := sell[pricing.InputTokens]
		return r, ok
	case pricing.OutputTextTokens, pricing.OutputAudioTokens:
		r, ok := sell[pricing.OutputTokens]
		return r, ok
	}
	return pricing.Rate{}, false
}
