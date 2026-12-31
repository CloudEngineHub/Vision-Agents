// Package routing picks a provider for a request and records what happened. It knows
// nothing about any particular modality.
//
// A caller asks for either a concrete "provider/model" or a capability shortcut such as
// en-low-latency. Shortcuts resolve against the capabilities declared in config and are
// then ranked by live health, so a degraded provider drops down the list without anyone
// editing config. Selection walks the ranked list until one provider starts, which is
// where failover happens.
//
// What a started provider then does with audio, text or tokens is the modality's business:
// each one wraps Select in a session that knows how to read its own events and turn them
// into stat rows.
package routing

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"

	// quotes is internal/quote, which cuts values. The name quote is the function of this package that prices a request.
	quotes "github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tracing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

var tracer = tracing.Tracer("routing")

// Provider is the little a router needs from a model provider: it can be opened, closed
// and named. Everything that makes a modality itself lives on the modality's own
// interface.
type Provider interface {
	Start(ctx context.Context) error
	Close() error
	// Provider is the stable provider name used in stats, e.g. "elevenlabs".
	Provider() string
	// Model is the model identifier used in stats.
	Model() string
}

// Inspector is the part of a router that does not depend on what it routes: which
// providers exist and where a target would go. It is what lets one HTTP surface serve
// every modality, since Router is generic and so a different type per modality.
type Inspector interface {
	Modality() Modality
	Config() ModalityConfig
	Providers(ctx context.Context) []Candidate
	Resolve(ctx context.Context, target string, languageHints []string) ([]Candidate, error)
	InRegion(ctx context.Context, target, region string, languageHints []string) (bool, error)
	Meets(ctx context.Context, customerID, target, region string, policy options.DataPolicy) (bool, error)
}

// ErrVoiceNotPrepared says a customer's own voice exists but this provider was never
// given it. The router treats that as a reason to try the next candidate rather than as a
// failure, because another provider may well have it.
var ErrVoiceNotPrepared = errors.New("the provider does not have the voice")

// VoiceResolver turns what a caller asked for into the id one provider knows the voice by.
//
// It exists because a customer's own voice is one row to us and a different id at every
// provider, and the router only learns which provider it has once it is picking between
// them. A name that is not a customer's own voice is returned unchanged, so a provider's
// library voices keep working, unless the provider says it has no such voice: that is
// refused as an ErrRequest.
type VoiceResolver interface {
	ResolveVoice(ctx context.Context, customerID, provider, voice string) (string, error)
}

// VoiceVetter is a VoiceResolver asked once per request, before any candidate is tried,
// which providers may not be handed the voice as asked. A provider that cannot look a voice
// up takes any id and fails on the first line spoken, so once one that can confirms the
// voice is its own, every other provider is left out, and once one says the voice does not
// exist, the others may take it only if their own library vouches for it. Asking before the
// first candidate is what keeps the answer the same in whatever order health or Failed
// ranked them. A provider it names is left out; a provider it never names refuses the voice
// itself, in ResolveVoice.
type VoiceVetter interface {
	Unvouched(ctx context.Context, customerID, voice string, providers []string) []string
}

type voiceOverwritten struct{}

// VoiceOverwritten reports that the voice being resolved is not the one that will be
// spoken: this candidate's overwrites name a voice_id, which wins over the request's.
// A resolver has no reason to check a voice nobody will ask the provider for.
func VoiceOverwritten(ctx context.Context) bool {
	_, ok := ctx.Value(voiceOverwritten{}).(bool)
	return ok
}

// CustomProvider is what a customer's own model is routed under: custom/<name>.
const CustomProvider = "custom"

// CustomName is the name of the customer's model a target names as custom/<name>, if it
// names one.
func CustomName(target string) (string, bool) {
	name, own := strings.CutPrefix(target, CustomProvider+"/")
	return name, own && name != ""
}

// Endpoint is where a customer's own model is served and what it wants to let a request in.
type Endpoint struct {
	// BaseURL is the endpoint root, up to and including /v1.
	BaseURL string
	// Model is the id the endpoint serves the weights under. The candidate's own model is
	// the customer's name for them, which is what stats and targets read.
	Model string
	// APIKey is empty for an endpoint that takes none.
	APIKey string
	// ContextWindow is how many tokens the endpoint serves the model with, zero when not
	// known.
	ContextWindow int64
	// Client is how requests reach it. On a router tenants share it dials public addresses
	// only, because the endpoint is whatever a tenant wrote.
	Client *http.Client
}

// ModelResolver finds the models a customer serves themselves.
//
// They are not in the catalogue because they are nobody else's: two customers may each
// have a model called prod. So a target naming one is resolved for the customer asking.
type ModelResolver interface {
	CustomModel(ctx context.Context, customerID, name string) (ProviderConfig, Endpoint, error)
}

// CustomerKeys are the keys customers keep with the router for their own accounts at a vendor,
// one per vendor and region (BYOK). Work routed on one is billed to the customer by the vendor,
// and priced at its BYOK entry.
type CustomerKeys interface {
	// CustomerKey is the customer's key for the provider in region, and false when they keep
	// none there. Its error never holds the key.
	CustomerKey(ctx context.Context, customerID, provider, region string) (string, bool, error)
}

// ErrCustomerKeyUnavailable means the customer keeps a key for the provider under the app's data
// key, but it could not be opened, for example because KMS does not answer or the data key is
// gone. The work fails rather than running on the deployment's key, since the customer asked to
// be billed on their own account. Callers answer with text of their own, since the wrapped cause
// can name a KMS key.
var ErrCustomerKeyUnavailable = errors.New("routing: the customer's own key for this provider cannot be opened " +
	"just now, since the key that protects it is unavailable")

// ErrModelNotAllowed says the customer's policies allow none of the models a request could
// be routed to.
var ErrModelNotAllowed = errors.New("the policies of the organization or the app do not allow the model")

// Gate is what an organization's and an app's policies say about a customer's request
// before anything is routed. Admit refuses a customer who may do no work at all, and
// otherwise returns what every request of theirs is held to on top of its own, money
// included: Admission.Spend refuses only the work that costs something. The owner's key, user
// and categories are what the customer's limits on them are checked against.
type Gate interface {
	Admit(ctx context.Context, owner Owner) (Admission, error)
}

// Spender is a Gate that is told what a unit of work cost as soon as it is recorded, before
// its row is written, so a customer spending fast is measured without waiting for the writer:
// Settle sets the unit's hold, reserved before it started or not, to its cost. It answers the
// grants the work is drawn from, past a spent limit, which its row names.
type Spender interface {
	Settle(owner Owner, usageID uuid.UUID, micros int64) []int64
}

// Reserver is a Gate that sets money aside for a unit of work before it starts, under the
// usage id its row will carry, so a customer spending fast on several routers at once is
// stopped before the work rather than after. A nil Reserve is the admission; a refusal is the
// money error Admit would give, and nothing is held. Release lets go of a reservation whose
// work never reached a vendor; the recorder settles the rest.
type Reserver interface {
	Reserve(owner Owner, usageID uuid.UUID, micros int64, ttl time.Duration) error
	Release(usageID uuid.UUID)
}

// RunningGate is a Gate that admits work already running, which a refusal stops rather than
// turns away: AdmitRunning is Admit with a Spend that counts what was spent and not what is set
// aside, so a reservation, the work's own lease among them, never stops it while there is
// credit left.
type RunningGate interface {
	AdmitRunning(ctx context.Context, owner Owner) (Admission, error)
}

// Booker sets credit aside for a purchase that costs a known amount at once, such as a number,
// before the vendor is asked: Book refuses unless the organization's credit covers all of it,
// whatever the limits mode. Its answer is never nil, so its methods can always be called.
type Booker interface {
	Book(ctx context.Context, owner Owner, micros int64) (Booked, error)
}

// Booked is credit a Booker set aside. Charged says the purchase was made and its rows
// recorded, which then count for themselves; Release says it was not, and frees the credit at
// once. Either may be called more than once. One never called expires on its own.
type Booked interface {
	Charged()
	Release()
}

// NoBooking is a booking that set nothing aside, for a purchase there was nothing to check.
var NoBooking Booked = noBooking{}

type noBooking struct{}

func (noBooking) Charged() {}
func (noBooking) Release() {}

// Admission is what a customer's policies hold every request of theirs to.
type Admission struct {
	// DataPolicy is the floor every request is held to, on top of whatever it asked for.
	DataPolicy options.DataPolicy
	// Models are the "provider/model" names the customer may be routed to. Nil allows
	// every model, and an empty list allows none.
	Models []string
	// Tags are laid over the request's own on every row its work records, so a request
	// cannot relabel what its policies attribute.
	Tags Tags
	// OrganizationID is the organization the customer is in, who its work is billed to.
	// Empty when it is not known yet.
	OrganizationID string
	// OrganizationTier is that organization's current tier, which replaces the one a row was
	// opened with, so a session's later work carries a tier Stream changed. Empty when it is
	// not known.
	OrganizationTier string
	// Spend is why the customer may not spend money now: no credit, or a spend limit reached.
	// Nil when they may. Work that costs nothing is still admitted.
	Spend error
	// Grants are the customer's one-time grants the work is admitted on, past limits of its
	// subjects that are spent. The row its work records names them.
	Grants []int64
	// Limits are the settings in force for the organization, its tier's with its overrides laid
	// over them, as its standing last said, for the checks admission leaves to the work's own
	// path, such as a channel's. LimitsTier names that tier. Nil with no organization, before
	// its standing is first read, and with money not enforced. Read only: it is shared.
	Limits     *usage.Limits
	LimitsTier string
	// Unfunded says the organization's standing, as last read, shows no paid credit. Its work is
	// reserved for the most the provider may bill, because the reservation is what keeps it
	// within its balance. False before the standing is first read.
	Unfunded bool
	// Available is what the organization has left of its balance after every hold, as the
	// reservation counts it. Zero before the standing is first read.
	Available int64
}

// Labelled returns the tags with the policies' laid over them, leaving the ones passed in
// untouched.
func (a Admission) Labelled(tags Tags) Tags {
	if len(a.Tags) == 0 {
		return tags
	}
	merged := maps.Clone(tags)
	if merged == nil {
		merged = Tags{}
	}
	maps.Copy(merged, a.Tags)
	return merged
}

// Allowed narrows models to the ones the admission lets the customer's work go to: those on its
// Models, and of them those whose handling of data its DataPolicy permits. None left is the
// refusal a routed request gets. No models given is that refusal too, unless the admission holds
// the customer to neither, which returns none and no error.
func (a Admission) Allowed(models []ProviderConfig) ([]ProviderConfig, error) {
	candidates := make([]Candidate, len(models))
	for i, model := range models {
		candidates[i].Config = model
	}
	candidates, err := allowed(candidates, a.Models)
	if err != nil {
		return nil, err
	}
	candidates, err = permitted(candidates, a.DataPolicy)
	if err != nil {
		return nil, err
	}
	kept := make([]ProviderConfig, len(candidates))
	for i, candidate := range candidates {
		kept[i] = candidate.Config
	}
	return kept, nil
}

// Options configures a Router. Store, Live and Voices are optional: without them the
// router still routes, it just stops recording and stops resolving custom voices.
type Options[P Provider] struct {
	Validate func(P, ProviderConfig) error
	Modality Modality
	Config   ModalityConfig
	Registry *Registry[P]
	Store    *store.Store
	Live     *live.Client
	Voices   VoiceResolver
	// Models resolves custom/<name>. Nil leaves a deployment with no models of a
	// customer's own.
	Models ModelResolver
	// Keys are the customers' own keys, which each candidate whose factory honors
	// OverrideAPIKey is asked on first. Nil routes on the deployment's keys alone.
	Keys CustomerKeys
	// Gate enforces the customer's policies. Nil enforces nothing.
	Gate Gate
	// Pricer prices every row the router records. Nil prices them with Prices: Config's own
	// rates, then the vendor list embedded in the binary.
	Pricer pricing.Pricer
	// Writer is the process's writer, shared by every recorder. Nil gives the router one of
	// its own over Store and Live.
	Writer *Writer
	// SafetyKey is the secret the end user's safety identifier is hashed with. When it is nil the
	// router sends no identifier, because anyone who guesses the user ids could recompute an
	// unkeyed hash.
	SafetyKey []byte
	// Rollout controls shadow comparison and gradual enforcement for explicit account bindings.
	Rollout RolloutPolicy
	// Now returns the current clock time for authorization evidence expiry checks. Nil uses time.Now().UTC().
	Now    func() time.Time
	Logger *slog.Logger
}

// Router selects providers and records per-request statistics.
type Router[P Provider] struct {
	validate func(P, ProviderConfig) error
	modality Modality
	config   ModalityConfig
	registry *Registry[P]
	recorder *Recorder
	live     *live.Client
	voices   VoiceResolver
	models   ModelResolver
	gate     Gate
	// keys are the bindings' own keys, read from their configured credential pools when the
	// router was made.
	keys map[string]string
	// projects are the cloud project IDs resolved from workload-identity project_env settings.
	projects map[string]string
	// missingKeys are the bindings whose required credential or project variable was unset or
	// invalid at start, mapped to that variable's name so ready marks them unavailable rather
	// than letting their factory fall back to a vendor's default (US) key variable.
	missingKeys map[string]string
	// legacyAliases tracks explicit bindings currently using a permitted same-account legacy
	// environment variable alias during migration.
	legacyAliases map[string]string
	// customerKeys are the keys customers keep for their own accounts. Nil is none.
	customerKeys CustomerKeys
	safetyKey    []byte
	rollout      RolloutPolicy
	now          func() time.Time
	logger       *slog.Logger
}

// Caller is the end user a request was made on behalf of, and where they made it from. It
// is what a per-user limit is counted against, and it is empty for work a customer's own
// backend does for itself, which is not limited.
type Caller struct {
	// UserID is who the customer's token named. It is only unique within the customer, so
	// a limit keyed by it is keyed by the pair. An anonymous caller's is the name it goes by,
	// counted against but never recorded: the user a row records is Attribution.UserID.
	UserID string
	// IP is where the request came from, as far as the trusted proxies can tell.
	IP string
	// ServerSide is a customer's own process, trusted with its spend even when it names a
	// user, so it is held only to the daily quotas the customer set for that user, never to
	// the deployment's default.
	ServerSide bool
	// Verified is a UserID something vouched for: a token the app signed, the proxy's word,
	// or a delivery the app's channel or plugin signed. An anonymous caller's name is not,
	// so it is never held to that user's own quota nor spends their day.
	Verified bool
	// Guest is a user with a temporary account: one whose token says the role guest, or one this
	// router minted (store.Users.Minted), whose token may say no role and so read as an account's.
	// It decides what a session offers them, never what is theirs: that is the caller's kind.
	Guest bool
}

// CountedAddress is what a count by address is keyed by: an IPv4 address itself, an IPv4-mapped
// IPv6 one as the IPv4 address it carries, and any other IPv6 address as its /64, since one
// device holds a whole /64 and may call from any address of it. An IP that is not an address
// is counted as it is written.
func (c Caller) CountedAddress() string {
	address, err := netip.ParseAddr(c.IP)
	if err != nil {
		return c.IP
	}
	if address = address.Unmap(); address.Is4() {
		return address.String()
	}
	// No error: every IPv6 address has 64 bits. The prefix carries no zone.
	network, _ := address.Prefix(64)
	return network.String()
}

// IsZero says nobody was named: a turn that was heard, not typed.
func (c Caller) IsZero() bool {
	return c == Caller{}
}

type callerKey struct{}

// WithCaller says who sent what ctx carries: the request, or the turn of a session it asks
// a model to answer.
func WithCaller(ctx context.Context, caller Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, caller)
}

// CallerFrom returns who WithCaller said sent what ctx carries, and false when nobody said.
func CallerFrom(ctx context.Context) (Caller, bool) {
	caller, ok := ctx.Value(callerKey{}).(Caller)
	return caller, ok
}

// Client is the device or process a request came from, as the turn log records it (session
// turnLog). It is a record and never a limit's key: Caller.IP is that, and is left empty
// where counting by address would put every user in one bucket, while Address never is.
type Client struct {
	// Address is where the request came from, as far as the trusted proxies can tell, or the
	// connection's own address when none of them vouched for one.
	Address string
	// Forwarded says Address was read out of X-Forwarded-For past a trusted proxy, rather
	// than being the address the connection came from, which behind a proxy is the proxy's.
	Forwarded bool
	// UserAgent and Name are the request's User-Agent and X-Stream-Client, as it sent them,
	// capped. Nothing vouches for either.
	UserAgent string
	Name      string
}

type clientKey struct{}

// WithClient says which device or process sent what ctx carries.
func WithClient(ctx context.Context, client Client) context.Context {
	return context.WithValue(ctx, clientKey{}, client)
}

// ClientFrom returns what WithClient said sent what ctx carries, and false when nothing did:
// work a webhook, a job or a call started.
func ClientFrom(ctx context.Context) (Client, bool) {
	client, ok := ctx.Value(clientKey{}).(Client)
	return client, ok
}

type scheduledTurnKey struct{}

// WithScheduledTurn marks what ctx carries as a turn a scheduled task fired:
// nobody asked for it just now, so the work is the customer's and is never
// counted against an end user's day.
func WithScheduledTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, scheduledTurnKey{}, true)
}

// ScheduledTurn says whether what ctx carries was fired by a scheduled task.
func ScheduledTurn(ctx context.Context) bool {
	scheduled, _ := ctx.Value(scheduledTurnKey{}).(bool)
	return scheduled
}

// Request is what a caller wants served.
type Request struct {
	// CustomerID owns the request. It is what every statistic is keyed by.
	CustomerID string
	// Attribution is who beside the customer the work is billed to and asked for by. A
	// router takes it from the context it is opened with (AttributionFrom).
	Attribution
	// Caller is the end user the work is for, when the request came from a device rather
	// than from the customer's own backend. It is what daily limits are counted against.
	Caller Caller
	// AgentID is the agent the work is for. Empty outside a conversation.
	AgentID string
	// CallID is the call the work happens in. Empty outside a conversation.
	CallID string
	// Region is where the work is done: the agent's, from its config. Empty names none, and
	// the region DataPolicy asks for, else pricing.DefaultRegion, holds. Only instances in it
	// serve the request.
	Region string
	// Tags are the customer's own cost labels, recorded on every row the session writes.
	Tags Tags
	// Spent adds up what the session's rows cost for the request or socket that opened it. A
	// router takes it from the context it is opened with (SpentFrom).
	Spent *Spent
	// Purpose is stored on the rows the request itself records, such as a provider that failed
	// to start, as Meter.Purpose is on the rows of its work. Empty names nothing.
	Purpose string
	// Target is a "provider/model" name or a capability shortcut.
	Target string
	// Providers is a priority list of where to try, in the order given, and it wins over
	// Target when it holds anything. Each entry is a bare provider name, a
	// "provider/model" or a capability shortcut, and each is expanded where it stands, so
	// the caller's order is the order candidates are tried in. Health only demotes what
	// is unavailable rather than reordering the list.
	Providers []string
	// Realtime restricts a priority list to one half of a vendor's models: a socket must
	// not be served by a batch model, and a recording should not be streamed at a live
	// one. Nil does not filter, which is what a concrete target has always done.
	Realtime *bool
	// LanguageHints narrow multilingual models.
	LanguageHints []string
	// InputModalities restrict candidates to models that accept those extra input kinds,
	// the way LanguageHints restrict them to a language. Empty leaves text-only models in.
	InputModalities []string
	// Voice selects the speaker for modalities that produce audio.
	Voice string
	// Failed names the candidates, as "provider/model", that the caller has already seen
	// fail, so they are tried only after everything else. A voice lost part way through a
	// call reopens with the one it lost named here, rather than with it again.
	Failed []string
	// FailedBindings names specific binding IDs that already failed so they are demoted
	// behind other bindings of the same model.
	FailedBindings []string
	// Exclude names the candidates, as "provider/model", that must not serve at all. A
	// transcription the vendor refused part way through reopens with every model that
	// refused it named here: health would only sort them last, and is written after the
	// reopen has already read it.
	Exclude []string
	// ExcludeBindings excludes specific opaque binding IDs from selection.
	ExcludeBindings []string
	// BindingID pins selection to one exact compiled binding ID (used by fallback/hedge
	// child sessions so retries never cross account or policy boundaries).
	BindingID string
	// BYOK keeps only the instances built with the customer's own keys (true), or only the
	// deployment's (false). Nil walks both, each model's on the customer's key first. A model's
	// two instances share its name, so a caller that saw one fail asks for the other this way.
	BYOK *bool
	// Keyterms are the words a modality that recognises speech should expect.
	Keyterms []string
	// Tools are what a modality that converses may call. They are here rather than in an
	// option block because they are the session's rather than the config's, and some
	// models take them only as the session opens.
	Tools []llm.Tool
	// Terms are the optional terms this request asks for beyond a target and a language.
	// A candidate that has not declared one of them is not a candidate, so a term is
	// either honoured or the request fails saying nothing can serve it.
	Terms []options.Term
	// DataPolicy is what the caller requires of what happens to their data afterwards.
	// It narrows candidates the same way a term does, and for the same reason: being
	// refused is better than being served by a provider who keeps what they were sent.
	DataPolicy options.DataPolicy
	// STT, TTS, STS and Search are the per-modality options, handed to the factory of
	// whichever modality this router serves.
	STT    options.STT
	TTS    options.TTS
	STS    options.STS
	Search options.Search
	// Failovers carries a caller's own walk over candidates, each asked with a Select of its
	// own, from one Select to the next: the candidate the last one moved past on a failure,
	// or the caller marked failed in its use, counts as a failover once the next Select
	// starts a candidate. Nil is a walk Select makes alone.
	Failovers *Failovers
}

// Owner returns who the request is billed to and how it is labelled, and the region its work
// is done in.
func (r Request) Owner() Owner {
	return Owner{
		CustomerID:  r.CustomerID,
		Attribution: r.Attribution,
		Caller:      r.Caller,
		AgentID:     r.AgentID,
		CallID:      r.CallID,
		Region:      cmp.Or(r.Region, r.DataPolicy.Region),
		Tags:        r.Tags,
		Spent:       r.Spent,
	}
}

// needsBAA reports whether only a vendor with a signed BAA may serve the request.
func (r Request) needsBAA() bool { return r.Attribution.HIPAA || r.DataPolicy.NeedsBAA() }

// workRegion is the region the request's work is done in: Region, else the one its data policy
// asks for, empty when neither names one. The two naming different regions is
// options.ErrRegionConflict, a refusal: no instance runs in both.
func (r Request) workRegion() (string, error) {
	if r.Region != "" && r.DataPolicy.Region != "" && r.Region != r.DataPolicy.Region {
		return "", Refused(stack.Wrap(fmt.Errorf("%w: the region of the work is %q and the region of the data policy is %q",
			options.ErrRegionConflict, r.Region, r.DataPolicy.Region)))
	}
	return cmp.Or(r.Region, r.DataPolicy.Region), nil
}

// Candidate is one option for serving a request, in preference order.
type Candidate struct {
	Config ProviderConfig
	Health live.Health
	// endpoint is where a customer's own model is served, and empty for the catalogue's.
	endpoint Endpoint
	// key is the customer's own key a BYOK instance is built with, and empty for every other.
	key string
}

// New validates the options and returns a Router.
func New[P Provider](options Options[P]) (*Router[P], error) {
	if options.Modality == "" {
		return nil, errors.New("routing: modality is required")
	}
	if err := options.Config.Validate(); err != nil {
		return nil, err
	}
	if options.Registry == nil {
		return nil, errors.New("routing: registry is required")
	}
	keys, projects, missingKeys, legacyAliases, err := instanceKeys(options.Modality, options.Config, options.Registry)
	if err != nil {
		return nil, err
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	pricer := options.Pricer
	if pricer == nil {
		list, err := Prices(Config{options.Modality: options.Config}, logger)
		if err != nil {
			return nil, err
		}
		pricer = list
	}

	router := &Router[P]{
		validate:    options.Validate,
		modality:    options.Modality,
		config:      options.Config,
		registry:    options.Registry,
		recorder:    newRecorder(options.Modality, options.Store, options.Live, options.Gate, options.Writer, pricer, logger),
		live:        options.Live,
		voices:      options.Voices,
		models:      options.Models,
		gate:        options.Gate,
		keys:          keys,
		projects:      projects,
		missingKeys:   missingKeys,
		legacyAliases: legacyAliases,
		logger:        logger,

		customerKeys: options.Keys,
		safetyKey:    options.SafetyKey,
		rollout:      options.Rollout,
		now:          options.Now,
	}
	if router.live != nil {
		var buildable []ProviderConfig
		for _, provider := range options.Config.Providers {
			if router.ready(provider) == nil {
				buildable = append(buildable, provider)
			}
		}
		router.live.Track(router.liveModels(buildable)...)
	}
	setLegacyAliasBindings(options.Modality, options.Config, legacyAliases)
	return router, nil
}

// SetRollout configures shadow comparison and gradual enforcement for explicit account
// bindings. It is called at startup before the router serves requests.
func (r *Router[P]) SetRollout(policy RolloutPolicy) {
	r.rollout = policy
}

// SetCostPricer attaches the private operator CostPricer to the router's recorder.
func (r *Router[P]) SetCostPricer(costPricer pricing.CostPricer) {
	if r != nil && r.recorder != nil {
		r.recorder.SetCostPricer(costPricer)
	}
}

// instanceKeys refuses an instance its factory cannot build as declared, and reads the key of
// each instance that names one. An endpoint or a key the factory would not take would be
// dropped in silence, and an instance outside the default region with neither an endpoint
// nor a factory that picks the region's host would send its work to the vendor's default
// host, which is taken to be in the default region: refusing to start is what keeps a request
// in the region it asked for. A provider with no factory takes no override at all.
//
// An instance whose api_key_env is unset is recorded in missing rather than failing startup,
// so deployments without that region's key still boot and treat the instance as unavailable
// (matching how unconfigured vendors behave) while never falling back to the vendor's default
// key variable.
func instanceKeys[P Provider](modality Modality, config ModalityConfig, registry *Registry[P]) (keys, projects, missing, legacyAliases map[string]string, err error) {
	keys = map[string]string{}
	projects = map[string]string{}
	missing = map[string]string{}
	legacyAliases = map[string]string{}
	for _, provider := range config.Providers {
		// A router that has no factory for a provider never builds or calls it (for
		// example, the batch STT router shares config.STT with realtime-only vendors).
		if !registry.Has(provider.Provider) {
			continue
		}
		named := instanceOf(provider)
		slot := bindingKeyOf(provider)
		if provider.Endpoint != "" && !registry.Honors(provider.Provider, OverrideBaseURL) {
			return nil, nil, nil, nil, fmt.Errorf("routing: %s: %s sets an endpoint, which the %s factory does not take", modality, named, provider.Provider)
		}
		if regionOf(provider) != pricing.DefaultRegion && provider.Endpoint == "" && !registry.Honors(provider.Provider, OverrideRegion) {
			return nil, nil, nil, nil, fmt.Errorf("routing: %s: %s sets no endpoint, and %s's default host is taken to be in %s: set the instance's regional endpoint",
				modality, named, provider.Provider, pricing.DefaultRegion)
		}
		if provider.Binding.Explicit {
			if !provider.Binding.Controls.Empty() && !registry.Honors(provider.Provider, OverrideControls) {
				return nil, nil, nil, nil, fmt.Errorf("routing: %s: %s requires mandatory controls (%s), which the %s factory does not honor",
					modality, named, provider.Binding.Controls.Key(), provider.Provider)
			}
			switch provider.Binding.Auth.EffectiveType() {
			case AuthAPIKey:
				if !registry.Honors(provider.Provider, OverrideAPIKey) {
					return nil, nil, nil, nil, fmt.Errorf("routing: %s: %s sets api_key_env, which the %s factory does not take", modality, named, provider.Provider)
				}
				allowLegacy := !provider.BAA && !slices.Contains(provider.Binding.AllowedUses, UseApprovedHIPAA) && provider.Binding.Auth.LegacyAPIKeyEnv != ""
				res, resErr := keypool.ResolveAccountPool(provider.Binding.Auth.APIKeyEnv, provider.Binding.Auth.LegacyAPIKeyEnv, allowLegacy)
				if resErr != nil || res.Raw == "" {
					missing[slot] = provider.Binding.Auth.APIKeyEnv
					continue
				}
				keys[slot] = res.Raw
				if res.UsedLegacyAlias {
					legacyAliases[slot] = res.SourceEnv
				}
			case AuthWorkloadIdentity:
				if env := provider.Binding.Auth.ProjectEnv; env != "" {
					if !registry.Honors(provider.Provider, OverrideProjectID) {
						return nil, nil, nil, nil, fmt.Errorf("routing: %s: %s sets project_env, which the %s factory does not honor", modality, named, provider.Provider)
					}
					project := strings.TrimSpace(os.Getenv(env))
					if project == "" {
						missing[slot] = env
						continue
					}
					projects[slot] = project
				}
			}
			continue
		}
		if provider.APIKeyEnv == "" {
			continue
		}
		if !registry.Honors(provider.Provider, OverrideAPIKey) {
			return nil, nil, nil, nil, fmt.Errorf("routing: %s: %s sets api_key_env, which the %s factory does not take", modality, named, provider.Provider)
		}
		// Read as every key variable is, so the keys are known as the router's own: their
		// refusals are counted as owner "ours" and their rate limits are kept (keypool.Env).
		key := keypool.Getenv(provider.APIKeyEnv)
		if key == "" {
			missing[slot] = provider.APIKeyEnv
			continue
		}
		keys[slot] = key
	}
	return keys, projects, missing, legacyAliases, nil
}

// Modality is what this router serves.
func (r *Router[P]) Modality() Modality { return r.modality }

// Config returns the capability configuration in use.
func (r *Router[P]) Config() ModalityConfig { return r.config }

// Recorder is where a modality's session writes its stat rows.
func (r *Router[P]) Recorder() *Recorder { return r.recorder }

// Quote is what work on the provider that used that costs, priced as its row is.
func (r *Router[P]) Quote(config ProviderConfig, used pricing.Quantities) pricing.Quote {
	var stat Stat
	stat.Use(used)
	return r.recorder.QuoteStat(config, stat)
}

// Builds reports whether a provider has a factory registered here. It does not build
// anything, so a provider whose factory would fail (a missing key) still reports true. A
// candidate with no factory is one Select passes over, as is one Ready refuses.
func (r *Router[P]) Builds(provider string) bool { return r.registry.Has(provider) }

// HasReady reports whether at least one configured provider has a factory registered and
// can be built on this deployment (either ready on the deployment's own config or able to
// run on a customer's own key).
func (r *Router[P]) HasReady() bool {
	for _, provider := range r.config.Providers {
		if !r.registry.Has(provider.Provider) {
			continue
		}
		if r.TakesCustomerKey(provider.Provider) || r.ready(provider) == nil {
			return true
		}
	}
	return false
}

// TakesCustomerKey reports whether work on the provider can be routed on a key the customer keeps
// for their own account at it: its factory builds with an instance's own key. A provider with no
// factory takes none, and neither does a customer's own model, which keeps its key itself.
func (r *Router[P]) TakesCustomerKey(provider string) bool {
	return provider != CustomProvider && r.registry.Honors(provider, OverrideAPIKey)
}

// Logger returns the router's logger.
func (r *Router[P]) Logger() *slog.Logger { return r.logger }

// Close writes what is queued and stops the stat writer, unless the router shares one.
func (r *Router[P]) Close() { r.recorder.Close() }

// Providers returns every configured provider with its live health, in config order.
func (r *Router[P]) Providers(ctx context.Context) []Candidate {
	return r.candidates(ctx, r.config.Providers)
}

// Resolve returns the candidates for a target, best first.
//
// A concrete "provider/model" resolves to itself, once per region it is declared in. A
// capability shortcut resolves to every provider that meets its requirements, ranked by
// availability, then error rate, then average latency. Providers with no recent history keep
// their config order rather than jumping the queue on an unmeasured zero latency. A shortcut
// that names a preferred model puts that one first instead, for as long as it is available,
// and the one it prefers next right behind it.
// Which region serves a request is Walk's to say, so every region's instances are here, and so
// are the models only a request that needs a BAA reaches (ProviderConfig.Reaches).
func (r *Router[P]) Resolve(ctx context.Context, target string, languageHints []string) ([]Candidate, error) {
	if target == "" {
		return nil, stack.Wrap(errors.New("the target must not be empty"))
	}

	if instances := r.config.Instances(target); len(instances) > 0 {
		return r.candidates(ctx, instances), nil
	}
	if err := r.config.checkShortcut(target); err != nil {
		return nil, err
	}

	alias := r.config.Aliases[target]

	var matching []ProviderConfig
	for _, provider := range r.config.Providers {
		provider = provider.unnamed()
		if !alias.matches(provider) {
			continue
		}
		// A hinted language the model cannot handle rules it out, whatever the alias says.
		if !provider.Speaks(languageHints) {
			continue
		}
		matching = append(matching, provider)
	}

	if len(matching) == 0 {
		return nil, stack.Wrap(Refused(fmt.Errorf("the target %q has no model for the languages %q", target, quotes.Value(strings.Join(languageHints, ",")))))
	}

	candidates := r.candidates(ctx, matching)
	rank(candidates)
	// The sort is stable, so the pin applied last leads and the other stands right behind it.
	prefer(candidates, alias.PreferNext)
	prefer(candidates, alias.Prefer)
	return candidates, nil
}

// InRegion reports whether a request naming target could be served in region, empty being
// pricing.DefaultRegion: whether one of the instances it resolves to runs there, as a
// provider/model, a capability shortcut or a vendor's name in a priority list resolves. A
// customer's own model runs in pricing.DefaultRegion alone. Only instances that speak every one
// of languageHints count, as when a request carrying them is routed. A target that resolves to
// nothing in any region is the resolution's error.
func (r *Router[P]) InRegion(ctx context.Context, target, region string, languageHints []string) (bool, error) {
	region = cmp.Or(region, pricing.DefaultRegion)
	if _, own := CustomName(target); own {
		return region == pricing.DefaultRegion, nil
	}
	candidates, err := r.resolveEntry(ctx, "", target, languageHints)
	if err != nil {
		return false, err
	}
	_, err = regional(reached(candidates, target, false), region)
	return err == nil, nil
}

func (r *Router[P]) currentTime() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}

// Meets reports whether a request of the customer's naming target, asking for policy, could be
// served in region, empty being pricing.DefaultRegion: whether one of the instances it resolves
// to both runs there and handles data as the policy asks on a single concrete binding, which
// are the filters Walk applies. A target that resolves to nothing is the resolution's error,
// an ErrRequest when no model answers to the name.
func (r *Router[P]) Meets(ctx context.Context, customerID, target, region string, policy options.DataPolicy) (bool, error) {
	candidates, err := r.resolveEntry(ctx, customerID, target, nil)
	if err != nil {
		return false, err
	}
	candidates = reached(candidates, target, policy.NeedsBAA())
	eff := EffectivePolicyFor(region, policy, policy.NeedsBAA(), "")
	now := r.currentTime()
	for _, candidate := range candidates {
		if EvaluateBinding(candidate.Config, eff, now).Allowed {
			return true, nil
		}
	}
	return false, nil
}

// Select builds and starts the best provider that will have it, falling back to the next
// candidate when one fails to start. Failures are recorded so the next request routes
// around them. A request error (ErrRequest) is not recorded, and when nothing serves it is
// what the caller is told. The caller owns the returned provider and must Close it.
func (r *Router[P]) Select(ctx context.Context, request Request) (P, ProviderConfig, error) {
	var chosen P
	config, err := r.Walk(ctx, request, func(provider P, _ ProviderConfig) error {
		chosen = provider
		return nil
	})
	if err != nil {
		var zero P
		return zero, ProviderConfig{}, err
	}
	return chosen, config, nil
}

// Walk is Select for a caller that learns whether a candidate served only once it has used
// it, as a recording does when the vendor answers. Each candidate Select would start is
// handed to use, started, in Select's order, from one resolution of the request: the
// filters, the ranking and the overwrite rule are Select's, applied once. use owns the
// provider and closes it. The walk stops at the first use that returns nil, and returns
// that candidate's config.
//
// An error use returns is classed as a start error is: ErrRequest moves on without
// touching the model's health, anything else is a failure use has already counted. Once
// use has failed, a context that has ended asks no further candidate. When use's error is
// the only one the walk met, it is returned as is, with that candidate's config, as a
// caller of Select that used the provider itself would have reported it. Otherwise every
// candidate's error is joined in the order met (Join). The join is ErrRequest only when each
// of them is a refusal: when a candidate failed on its own account, the caller cannot correct
// it. A candidate the walk moves past on a failure counts in router_failovers_total.
func (r *Router[P]) Walk(ctx context.Context, request Request, use func(P, ProviderConfig) error) (ProviderConfig, error) {
	if request.CustomerID == "" {
		return ProviderConfig{}, stack.Wrap(errors.New("routing: customer id is required"))
	}
	if err := request.Tags.Validate(); err != nil {
		return ProviderConfig{}, err
	}
	region, err := request.workRegion()
	if err != nil {
		return ProviderConfig{}, err
	}

	admission, err := r.Admit(ctx, request.Owner())
	if err != nil {
		return ProviderConfig{}, err
	}
	// Every row is recorded under the merged tags, so they have to fit what a row carries.
	if err := admission.Labelled(request.Tags).Validate(); err != nil {
		return ProviderConfig{}, Refused(err)
	}
	request.DataPolicy = request.DataPolicy.Stricter(admission.DataPolicy)
	if request.Attribution.HIPAA {
		request.DataPolicy.HIPAA = &request.Attribution.HIPAA
	}

	candidates, err := r.Candidates(ctx, request)
	if err != nil {
		return ProviderConfig{}, err
	}
	candidates, err = allowed(candidates, admission.Models)
	if err != nil {
		return ProviderConfig{}, err
	}
	candidates, err = serving(candidates, request.Terms, request.Target)
	if err != nil {
		return ProviderConfig{}, err
	}
	eff := EffectivePolicyFor(region, request.DataPolicy, request.Attribution.HIPAA, "")
	candidates, err = r.filterByPolicy(request, candidates, eff)
	if err != nil {
		return ProviderConfig{}, err
	}
	candidates, err = seeing(candidates, request.InputModalities)
	if err != nil {
		return ProviderConfig{}, err
	}
	candidates = slices.DeleteFunc(candidates, func(candidate Candidate) bool {
		if slices.Contains(request.Exclude, candidate.Config.Name()) {
			return true
		}
		if candidate.Config.Binding.ID != "" && slices.Contains(request.ExcludeBindings, candidate.Config.Binding.ID) {
			return true
		}
		return false
	})
	if request.BindingID != "" {
		candidates = slices.DeleteFunc(candidates, func(candidate Candidate) bool {
			return candidate.Config.Binding.ID != request.BindingID
		})
		if len(candidates) == 0 {
			return ProviderConfig{}, Refused(stack.Wrap(fmt.Errorf("the pinned binding %q cannot serve the request under its effective policy", quotes.Value(request.BindingID))))
		}
	}
	// Last of the filters, so a customer refused money is told so only when a paying one
	// would have been served.
	candidates, err = affordable(candidates, admission.Spend, r.recorder.Billable)
	if err != nil {
		return ProviderConfig{}, err
	}
	untried(candidates, request.Failed)
	untriedBindings(candidates, request.FailedBindings)
	candidates = r.vouched(ctx, request, candidates)
	candidates, err = r.voiced(request, candidates)
	if err != nil {
		return ProviderConfig{}, err
	}

	var failures, refusals []error
	// met is the error of every candidate asked, in the order met, and used the last candidate whose
	// use failed, with usedErr its error. They matter only once use has failed, which
	// Select's never does.
	var met []error
	var used ProviderConfig
	var usedErr error
	// overwritten is the vendor whose candidate refused its overwrite block. An overwrite
	// is one vendor's: the same vendor's other models may read it (OpenAI's realtime and
	// Live models read different structs out of one block), but another vendor is handed
	// its own block, so serving there would drop the overwrite in silence. From then on
	// only that vendor's candidates are tried, and if none reads it the request is refused.
	overwritten := ""
	// moves holds the candidate the walk last moved past on a failure, a failover once
	// another candidate is started in its place: the caller's, when its own walk goes on
	// past this one.
	moves := request.Failovers
	if moves == nil {
		moves = &Failovers{}
	}
	// vendorFailed is whether a candidate on the deployment's own key failed at its vendor.
	vendorFailed := false
	for _, candidate := range candidates {
		if overwritten != "" && candidate.Config.Provider != overwritten {
			continue
		}
		// A caller who has gone, or a deadline that has passed, is not served by the next.
		if usedErr != nil && ctx.Err() != nil {
			break
		}
		if !r.registry.Has(candidate.Config.Provider) {
			failures = append(failures, fmt.Errorf("%s: no factory registered", candidate.Config.Name()))
			continue
		}
		// A model this deployment has no config for fails the same way for every caller, so
		// it is passed over the way a missing factory is, with no stat to mark it down: its
		// health is every customer's, and it was never tried. An instance on the customer's
		// own key is built with that key, which says nothing of whether the deployment's is set.
		if !candidate.Config.BYOK {
			if err := r.ready(candidate.Config); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", candidate.Config.Name(), err))
				continue
			}
		}

		if moves.moved != nil {
			countFailover(r.modality, *moves.moved)
			moves.moved = nil
		}
		provider, err := r.startCandidate(ctx, request, candidate)
		started := err == nil
		stage := failoverStart
		if started {
			if err = use(provider, candidate.Config); err == nil {
				return candidate.Config, nil
			}
			used, usedErr = candidate.Config, err
			stage = failoverUse
		}
		moves.moved = &failover{config: candidate.Config, stage: stage, reason: failoverReason(candidate.Config, err, ctx.Err() != nil)}
		met = append(met, fmt.Errorf("for the model %q, %w", candidate.Config.Name(), err))
		if errors.Is(err, ErrRequest) {
			// One vendor's models refuse the same voice in the same words, and saying it
			// once per model would bury it.
			if !slices.ContainsFunc(refusals, func(seen error) bool {
				return strings.HasSuffix(seen.Error(), ", "+err.Error())
			}) {
				refusals = append(refusals, fmt.Errorf("for the model %q, %w", candidate.Config.Name(), err))
			}
			if errors.Is(err, ErrOverwrite) {
				overwritten = candidate.Config.Provider
			}
			continue
		}

		if !started {
			r.logger.Warn("provider failed to start, trying the next candidate",
				"modality", r.modality, "target", request.Target, "provider", candidate.Config.Name(), "error", err)
		}
		vendorFailed = vendorFailed || moves.moved.reason == failoverVendor
		failures = append(failures, fmt.Errorf("%s: %w", candidate.Config.Name(), err))
	}

	if usedErr != nil {
		if len(met) == 1 {
			return used, usedErr
		}
		return ProviderConfig{}, stack.Wrap(Join(met...))
	}
	// What the caller asked for is what they can fix, so a refusal is the answer even when
	// another candidate also failed on its own account.
	if len(refusals) > 0 {
		return ProviderConfig{}, stack.Wrap(Join(refusals...))
	}
	err = fmt.Errorf("routing: every candidate for %q failed: %w", request.Target, errors.Join(failures...))
	if vendorFailed {
		err = vendorsFailed{err: err}
	}
	return ProviderConfig{}, stack.Wrap(err)
}

// Admit asks the customer's policies whether they may spend anything, and what their
// requests are held to. A modality whose session serves many units of work asks it again
// before each one, since a spend limit can run out mid-session.
func (r *Router[P]) Admit(ctx context.Context, owner Owner) (Admission, error) {
	if r.gate == nil {
		return Admission{}, nil
	}
	return r.gate.Admit(ctx, owner)
}

// Candidates is where a request may go, best first: a priority list where one was given,
// and the ranked resolution of a single target otherwise, each candidate the customer keeps a
// key for preceded by their own instance of it (owned). A modality that fails over after it
// has started walks this, so it falls back in the order the caller wrote.
func (r *Router[P]) Candidates(ctx context.Context, request Request) ([]Candidate, error) {
	var candidates []Candidate
	var err error
	if len(request.Providers) == 0 {
		candidates, err = r.resolveFor(ctx, request.CustomerID, request.Target, request.LanguageHints)
		candidates = reached(candidates, request.Target, request.needsBAA())
		if err == nil && len(candidates) == 0 {
			err = Refused(stack.Wrap(fmt.Errorf("the target %q has only models for a request with hipaa", quotes.Value(request.Target))))
		}
	} else {
		candidates, err = r.resolveChain(ctx, request)
	}
	if err != nil {
		return nil, err
	}
	return r.owned(ctx, request, candidates)
}

// owned puts the customer's own instance of a candidate right before it, when the customer keeps
// a key for that vendor in the work's region. The instance is a copy of the candidate's config
// at the deployment's endpoint, built with the customer's key and priced at its BYOK entry. The
// order of models does not change: each model is asked on the customer's key first, then on the
// deployment's.
//
// Only a vendor whose factory honors OverrideAPIKey gets one. The key is looked up once per
// vendor, for the work's region only. A key that cannot be read, or a key under the router's key
// that does not open, is logged, and the deployment's instance serves. A key under the app's
// data key that does not open (ErrCustomerKeyUnavailable) fails the work. request.BYOK keeps one
// kind of instance.
func (r *Router[P]) owned(ctx context.Context, request Request, candidates []Candidate) ([]Candidate, error) {
	if r.customerKeys != nil {
		region := cmp.Or(request.Owner().Region, pricing.DefaultRegion)
		keys := map[string]string{}
		// Emit at most one BYOK candidate per logical (provider/model, region) regardless of
		// how many deployment serving profiles back that model.
		type byokSlot struct{ name, region string }
		emittedBYOK := map[byokSlot]struct{}{}
		withOwn := make([]Candidate, 0, len(candidates))
		for _, candidate := range candidates {
			config := candidate.Config
			slot := byokSlot{name: config.Name(), region: regionOf(config)}
			if !config.BYOK && regionOf(config) == region && r.TakesCustomerKey(config.Provider) {
				if _, already := emittedBYOK[slot]; !already {
					key, looked := keys[config.Provider]
					if !looked {
						var err error
						key, err = r.customerKey(ctx, request.CustomerID, config.Provider, region)
						if err != nil {
							return nil, err
						}
						keys[config.Provider] = key
					}
					if key != "" {
						emittedBYOK[slot] = struct{}{}
						withOwn = append(withOwn, r.ownInstance(ctx, candidate, key))
					}
				}
			}
			withOwn = append(withOwn, candidate)
		}
		candidates = withOwn
	}
	if request.BYOK == nil {
		return candidates, nil
	}
	kept := slices.DeleteFunc(candidates, func(candidate Candidate) bool { return candidate.Config.BYOK != *request.BYOK })
	if len(kept) == 0 {
		whose := "the provider key of this deployment"
		if *request.BYOK {
			whose = "your provider key"
		}
		return nil, stack.Wrap(fmt.Errorf("the target %q has no model that uses %s", quotes.Value(request.Target), whose))
	}
	return kept, nil
}

// ownInstance is the customer's instance of a candidate, built with their key. Its health is the
// vendor's, read and never written: what the customer's key does is theirs, and is kept out of
// what every customer is routed by (Recorder.Record).
func (r *Router[P]) ownInstance(ctx context.Context, candidate Candidate, key string) Candidate {
	config := candidate.Config
	config.BYOK = true
	// The account is the customer's, so what our own agreements, bindings and managed
	// controls promise do not hold on it.
	config.BAA = false
	config.Binding = Binding{}
	config.DataPolicy = config.DataPolicy.OnOwnKey()
	health := candidate.Health
	// The deployment's instance reads as unavailable when it cannot be built, which the
	// customer's key can be.
	if r.ready(candidate.Config) != nil {
		health = r.vendorHealths(ctx, []ProviderConfig{candidate.Config})[0]
	}
	return Candidate{Config: config, Health: health, key: key}
}

// customerKey is the customer's key for provider in region, and empty when they keep none there
// or it cannot be read, which is logged without the key. A key under the app's data key that
// does not open is an error, so the work is never routed on the deployment's key in its place.
func (r *Router[P]) customerKey(ctx context.Context, customerID, provider, region string) (string, error) {
	key, ok, err := r.customerKeys.CustomerKey(ctx, customerID, provider, region)
	if errors.Is(err, ErrCustomerKeyUnavailable) {
		return "", err
	}
	if err != nil {
		r.logger.Error("could not read a customer's own key, so the deployment's serves",
			"modality", r.modality, "customer_id", customerID, "provider", provider, "region", region, "error", err)
		return "", nil
	}
	if !ok {
		return "", nil
	}
	return key, nil
}

// resolveFor is Resolve, plus the customer's own models, which only a request can name
// because only it says whose they are.
func (r *Router[P]) resolveFor(ctx context.Context, customerID, target string, languageHints []string) ([]Candidate, error) {
	name, own := CustomName(target)
	if !own {
		return r.Resolve(ctx, target, languageHints)
	}
	if r.models == nil {
		return nil, stack.Wrap(fmt.Errorf("this deployment cannot use the custom model %q", quotes.Value(target)))
	}
	config, endpoint, err := r.models.CustomModel(ctx, customerID, name)
	if err != nil {
		return nil, err
	}
	// Live health is kept per provider and model for everyone, and two customers may give
	// their models the same name, so a model of one's own is never measured against it.
	health := live.Health{Provider: config.Provider, Model: config.Model, Available: true}
	return []Candidate{{Config: config, Health: health, endpoint: endpoint}}, nil
}

// resolveChain expands a priority list in the order it was written.
//
// Each entry is expanded where it stands and the results are concatenated, so a caller
// who said one vendor comes first is asked about the second only once the first is out.
// Within a single entry the old rules still apply: a shortcut ranks its own members by
// health, because naming a shortcut is declining to choose between them.
//
// Health does not reorder the list itself. A caller who wanted the fastest available
// model has a shortcut for that; a priority list means the order is the point, and the
// most an unavailable provider earns is a place at the back.
func (r *Router[P]) resolveChain(ctx context.Context, request Request) ([]Candidate, error) {
	if err := CheckPriorityList(request.Providers); err != nil {
		return nil, err
	}
	var chain []Candidate
	var refusals []error

	for _, target := range request.Providers {
		found, err := r.resolveEntry(ctx, request.CustomerID, target, request.LanguageHints)
		if err != nil {
			refusals = append(refusals, err)
			continue
		}
		reachable := reached(found, target, request.needsBAA())
		if len(found) > 0 && len(reachable) == 0 {
			refusals = append(refusals, Refused(stack.Wrap(fmt.Errorf("the target %q has only models for a request with hipaa", quotes.Value(target)))))
			continue
		}
		for _, candidate := range reachable {
			if request.Realtime != nil && candidate.Config.Realtime != *request.Realtime {
				continue
			}
			// First position wins, so naming a vendor and then a shortcut they are in
			// keeps them where the caller put them. A model's instances in other regions
			// are other candidates.
			if slices.ContainsFunc(chain, func(held Candidate) bool {
				return bindingKeyOf(held.Config) == bindingKeyOf(candidate.Config)
			}) {
				continue
			}
			chain = append(chain, candidate)
		}
	}

	if len(chain) == 0 {
		message := fmt.Sprintf("no model in the priority list %q can serve the request",
			quotes.Value(strings.Join(request.Providers, ", ")))
		// Every entry resolved and was filtered out, so there is no refusal to wrap.
		if len(refusals) == 0 {
			return nil, stack.Wrap(errors.New(message))
		}
		return nil, stack.Wrap(fmt.Errorf("%s: %w", message, Join(refusals...)))
	}

	demote(chain)
	return chain, nil
}

// MaxPriorityList is the most entries a priority list may have. Every entry is looked up before
// anything is routed, so the list needs a limit. An agent config allows 5 fallbacks, and 16 leaves
// room for any list a caller really writes.
const MaxPriorityList = 16

// CheckPriorityList refuses a priority list with more than MaxPriorityList entries. The error is
// Refused because the caller can fix it, so the API answers it with a 400.
func CheckPriorityList(providers []string) error {
	if len(providers) <= MaxPriorityList {
		return nil
	}
	return stack.Wrap(Refused(fmt.Errorf("providers must have %d items or fewer", MaxPriorityList)))
}

// resolveEntry is Resolve, plus the bare vendor name only a priority list may hold.
//
// The vendor name is tried last, so a name that is somehow both an alias and a provider
// still means the alias, which is what it means everywhere else.
func (r *Router[P]) resolveEntry(ctx context.Context, customerID, target string, languageHints []string) ([]Candidate, error) {
	candidates, err := r.resolveFor(ctx, customerID, target, languageHints)
	if err == nil {
		return candidates, nil
	}

	var named []ProviderConfig
	for _, provider := range r.config.Providers {
		// A model reached only by name is not named by its vendor's name alone.
		if provider.Provider != target || provider.ExplicitOnly || !provider.Speaks(languageHints) {
			continue
		}
		named = append(named, provider.unnamed())
	}
	if len(named) == 0 {
		// An empty entry, or a model of the customer's own on a router that has none, is the
		// caller's to correct, as a name nothing answers to is.
		if _, own := CustomName(target); target == "" || (own && r.models == nil) {
			return nil, Refused(err)
		}
		return nil, err
	}
	return r.candidates(ctx, named), nil
}

func (r *Router[P]) startCandidate(ctx context.Context, request Request, candidate Candidate) (P, error) {
	var zero P
	// A provider keeps the context it starts with for its sockets and requests, so a refusal of
	// its key names the modality and the model (keypool.WithCaller).
	ctx = keypool.WithCaller(ctx, string(r.modality), candidate.Config.Model)

	voiceCtx := ctx
	overwritten := r.overwriteVoice(request, candidate.Config.Provider)
	if overwritten != "" {
		voiceCtx = context.WithValue(ctx, voiceOverwritten{}, true)
	}
	voice, err := r.voice(voiceCtx, request, candidate.Config.Provider)
	if err != nil {
		return zero, err
	}
	// The voice overwrites name is handed to the provider as written, and is no more any
	// customer's to speak in than the request's voice is.
	if overwritten != "" && r.voices != nil {
		if _, err := r.voices.ResolveVoice(voiceCtx, request.CustomerID, candidate.Config.Provider, overwritten); err != nil {
			return zero, err
		}
	}
	// With no top-level voice, a TTS overwrite is the voice spoken: a factory that reads no
	// overwrites, as Cartesia's does not, would otherwise speak its own default. A top-level
	// voice stays what is handed over, as it always was, and no other modality reads a
	// voice_id, so STS is left to its factories.
	if overwritten != "" && request.Voice == "" && r.modality == TTS {
		voice = overwritten
	}

	spec := r.instanceSpec(candidate)
	spec.LanguageHints = request.LanguageHints
	spec.Voice = voice
	spec.Keyterms = request.Keyterms
	spec.Tools = request.Tools
	spec.STT, spec.TTS, spec.STS, spec.Search = request.STT, request.TTS, request.STS, request.Search
	spec.DataPolicy = request.DataPolicy
	spec.Overwrites = r.overwrites(request, candidate.Config.Provider)
	spec.Endpoint = candidate.endpoint
	spec.SafetyIdentifier = r.safetyIdentifier(request, candidate.Config)

	if !candidate.Config.BYOK {
		if envVar, missing := r.missingKeys[bindingKeyOf(candidate.Config)]; missing {
			err := fmt.Errorf("%s names its key in %s, which is not set", instanceOf(candidate.Config), envVar)
			r.recorder.Record(candidate.Config, Stat{
				Owner:        request.Owner(),
				Purpose:      request.Purpose,
				StartedAt:    time.Now().UTC(),
				Success:      false,
				ErrorCode:    errcode.BuildFailed,
				ErrorMessage: err.Error(),
			})
			return zero, err
		}
	}

	provider, err := r.registry.Build(candidate.Config.Provider, spec)
	// A setting the model cannot take says nothing about the model, and its health is
	// every customer's.
	if errors.Is(err, ErrRequest) {
		return zero, err
	}
	if err != nil {
		r.recorder.Record(candidate.Config, Stat{
			Owner:        request.Owner(),
			Purpose:      request.Purpose,
			StartedAt:    time.Now().UTC(),
			Success:      false,
			ErrorCode:    errcode.BuildFailed,
			ErrorMessage: err.Error(),
		})
		return zero, err
	}

	startedAt := time.Now()
	if r.validate != nil {
		if err := r.validate(provider, candidate.Config); err != nil {
			provider.Close()
			return zero, stack.Wrap(err)
		}
	}
	started, span := tracer.Start(ctx, "routing.provider.start", trace.WithAttributes(
		attribute.String("routing.modality", string(r.modality)),
		attribute.String("routing.provider", candidate.Config.Provider),
		attribute.String("routing.model", candidate.Config.Model)))
	err = provider.Start(started)
	tracing.Fail(span, err)
	span.End()
	if err != nil {
		provider.Close()
		r.recorder.Record(candidate.Config, Stat{
			Owner:        request.Owner(),
			Purpose:      request.Purpose,
			StartedAt:    startedAt.UTC(),
			LatencyMs:    MsSince(startedAt),
			Success:      false,
			ErrorCode:    errcode.StartFailed,
			ErrorMessage: err.Error(),
		})
		return zero, err
	}

	return provider, nil
}

// overwriteVoice is the voice_id this provider's overwrites name, which is spoken in place
// of the request's voice. Empty when they name none.
func (r *Router[P]) overwriteVoice(request Request, provider string) string {
	var named struct {
		VoiceID string `json:"voice_id"`
	}
	if json.Unmarshal(r.overwrites(request, provider), &named) != nil {
		return ""
	}
	return named.VoiceID
}

// voiced leaves out the candidates that would speak in their own default voice when the
// caller asked for one. A voice named only in overwrites is one vendor's: any other vendor
// is handed no voice and answers in its default, and nothing in the audio says that is
// wrong. A voice at the top level is handed to every candidate, so nothing is left out.
// Only TTS: no STS vendor reads a voice_id, so there it routes as it always did.
// When none of the named vendors can be built, the request is refused as the caller's,
// rather than spoken by a vendor nobody asked a voice of.
func (r *Router[P]) voiced(request Request, candidates []Candidate) ([]Candidate, error) {
	if request.Voice != "" || r.modality != TTS {
		return candidates, nil
	}
	var named []string
	for provider := range r.overwriteBlocks(request) {
		if r.overwriteVoice(request, provider) != "" {
			named = append(named, provider)
		}
	}
	if len(named) == 0 {
		return candidates, nil
	}
	slices.Sort(named)

	voiced := slices.DeleteFunc(slices.Clone(candidates), func(candidate Candidate) bool {
		return !slices.Contains(named, candidate.Config.Provider)
	})
	var unbuilt []string
	for _, candidate := range voiced {
		if r.registry.Has(candidate.Config.Provider) {
			return voiced, nil
		}
		unbuilt = append(unbuilt, candidate.Config.Name())
	}
	why := fmt.Sprintf("no model for the request is from %[1]s: select a model of %[1]s", strings.Join(named, " or "))
	if len(unbuilt) > 0 {
		why = "this deployment cannot use " + strings.Join(unbuilt, ", ")
	}
	return nil, Refused(stack.Wrap(fmt.Errorf("the voice is set only in overwrites.%s, and %s",
		strings.Join(named, ", overwrites."), why)))
}

// vouched leaves out the candidates the voice may not be handed to, see VoiceVetter. A
// provider whose overwrites name a voice is not asked about: the voice it speaks is its own.
func (r *Router[P]) vouched(ctx context.Context, request Request, candidates []Candidate) []Candidate {
	vetter, ok := r.voices.(VoiceVetter)
	if !ok || request.Voice == "" {
		return candidates
	}
	var asked []string
	for _, candidate := range candidates {
		provider := candidate.Config.Provider
		if !slices.Contains(asked, provider) && r.overwriteVoice(request, provider) == "" {
			asked = append(asked, provider)
		}
	}
	unvouched := vetter.Unvouched(ctx, request.CustomerID, request.Voice, asked)
	return slices.DeleteFunc(candidates, func(candidate Candidate) bool {
		return slices.Contains(unvouched, candidate.Config.Provider)
	})
}

// overwrites is the block this candidate was given, out of whichever modality's options
// this router serves. A router only ever reads its own: the same request carries every
// block, and a vendor that transcribes and speaks would otherwise be handed the settings
// meant for its other half.
func (r *Router[P]) overwrites(request Request, provider string) json.RawMessage {
	return r.overwriteBlocks(request)[provider]
}

// overwriteBlocks is every vendor's block out of this router's modality's options.
func (r *Router[P]) overwriteBlocks(request Request) map[string]json.RawMessage {
	switch r.modality {
	case STT:
		return request.STT.Overwrites
	case TTS:
		return request.TTS.Overwrites
	case STS:
		return request.STS.Overwrites
	default:
		return nil
	}
}

// voice is the id this candidate knows the requested voice by. For a name that is not a
// customer's own voice, and where there is no resolver to say, it is what was asked for.
func (r *Router[P]) voice(ctx context.Context, request Request, provider string) (string, error) {
	if request.Voice == "" {
		return "", nil
	}
	if r.voices == nil {
		// A deployment with no resolver has no voices of its own, so a name asked for as
		// one is a mistake, and passing it on would send the prefix to the provider.
		if strings.HasPrefix(request.Voice, options.OwnVoicePrefix) {
			return "", stack.Wrap(fmt.Errorf("this deployment cannot use the custom voice %q", quotes.Value(request.Voice)))
		}
		return request.Voice, nil
	}
	return r.voices.ResolveVoice(ctx, request.CustomerID, provider, request.Voice)
}

// instanceSpec is what every build of this instance is given, whatever the request: the
// model's own settings, and where the instance is and the key it takes, the customer's own for
// an instance built with theirs.
func (r *Router[P]) instanceSpec(candidate Candidate) Spec {
	config := candidate.Config
	slot := bindingKeyOf(config)
	key := r.keys[slot]
	if config.BYOK {
		key = candidate.key
	}
	spec := Spec{
		Model:           config.Model,
		Thinking:        config.Thinking,
		ReasoningEffort: config.ReasoningEffort,
		BaseURL:         config.Endpoint,
		APIKey:          key,
		BYOK:            config.BYOK,
		Region:          regionOf(config),
		Logger:          r.logger,
	}
	if !config.BYOK && config.Binding.Explicit {
		spec.BindingID = config.Binding.ID
		spec.ConfigRevision = config.Binding.Revision
		spec.AccountID = config.Binding.AccountID
		spec.Controls = config.Binding.Controls
		spec.ProjectID = r.projects[slot]
		spec.ExplicitBinding = true
	}
	return spec
}

// ready is Registry.Ready for one of the deployment's instances, built as its requests are.
func (r *Router[P]) ready(config ProviderConfig) error {
	// A customer's own model carries its endpoint and key per request, and a BYOK instance
	// carries the customer's key rather than the deployment's, so neither is probed against
	// the deployment's environment.
	if config.Provider == CustomProvider || config.BYOK {
		return nil
	}
	if envVar, missing := r.missingKeys[bindingKeyOf(config)]; missing {
		return fmt.Errorf("%s names its key in %s, which is not set", instanceOf(config), envVar)
	}
	return r.registry.ReadyAs(config.Provider, r.instanceSpec(Candidate{Config: config}))
}

// candidates are the providers with their live health, in order.
func (r *Router[P]) candidates(ctx context.Context, providers []ProviderConfig) []Candidate {
	healths := r.healths(ctx, providers)
	candidates := make([]Candidate, len(providers))
	for i, provider := range providers {
		candidates[i] = Candidate{Config: provider, Health: healths[i]}
	}
	return candidates
}

// healths is each provider's live health, in order, from the router's snapshot, with the ones
// missing from it read together (live.Client.Healths). A model this deployment cannot build,
// for a key or an endpoint it was never given, is unavailable whatever its history says.
//
// Health is kept per provider and model, not per instance: a model's instance in one region
// shares the errors and latency of its twin in another, which is the vendor's health more
// than the host's, and a request is only ever served in one region anyway. Work on a
// customer's own key is kept out of it.
func (r *Router[P]) healths(ctx context.Context, providers []ProviderConfig) []live.Health {
	var ready []ProviderConfig
	var at []int
	healths := make([]live.Health, len(providers))
	for i, provider := range providers {
		if r.ready(provider) != nil {
			healths[i] = live.Health{Provider: provider.Provider, Model: provider.Model}
			continue
		}
		ready = append(ready, provider)
		at = append(at, i)
	}
	for j, health := range r.vendorHealths(ctx, ready) {
		healths[at[j]] = health
	}
	return healths
}

// vendorHealths is each provider and model's live health, whether or not this deployment can
// build it. A failed read is "no information", so a broken stats path cannot take routing down
// with it.
func (r *Router[P]) vendorHealths(ctx context.Context, providers []ProviderConfig) []live.Health {
	if len(providers) == 0 {
		return nil
	}
	if r.live == nil {
		healths := make([]live.Health, len(providers))
		for i, provider := range providers {
			healths[i] = live.Health{Provider: provider.Provider, Model: provider.Model, Available: true}
		}
		return healths
	}

	healths, err := r.live.Healths(ctx, r.liveModels(providers))
	if err != nil {
		r.logger.Warn("health lookup failed, treating the providers it missed as unmeasured",
			"modality", r.modality, "providers", len(providers), "error", err)
	}
	return healths
}

// liveModels names the providers' health in the live snapshot.
func (r *Router[P]) liveModels(providers []ProviderConfig) []live.Model {
	models := make([]live.Model, len(providers))
	for i, provider := range providers {
		models[i] = live.Model{Modality: string(r.modality), Provider: provider.Provider, Model: provider.Model}
	}
	return models
}

// Reaches reports whether target leads a request to this model: always, unless the model is
// HIPAAOnly, which a shortcut leads only a request that needs a BAA to.
func (p ProviderConfig) Reaches(target string, needsBAA bool) bool {
	return !p.HIPAAOnly || needsBAA || target == p.Name() || target == p.Provider
}

// reached narrows candidates to the ones target leads the request to.
func reached(candidates []Candidate, target string, needsBAA bool) []Candidate {
	return slices.DeleteFunc(candidates, func(candidate Candidate) bool {
		return !candidate.Config.Reaches(target, needsBAA)
	})
}

// serving narrows candidates to the ones that can express every term the request names.
//
// A request asking for something none of them can do fails here rather than being served
// by a provider that ignores the term: a transcript that was quietly not diarized is
// worse than one that was refused, because nothing about it says so. A target that named
// the one model refused is named back, since "no provider" reads as if the router had
// looked elsewhere when the caller ruled everywhere else out.
func serving(candidates []Candidate, terms []options.Term, target string) ([]Candidate, error) {
	if len(terms) == 0 {
		return candidates, nil
	}

	kept := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Config.Supports(terms) {
			kept = append(kept, candidate)
		}
	}
	if len(kept) > 0 {
		return kept, nil
	}

	// Which terms to name is the ones nothing offered, since a request refused for
	// asking two things of which one is available should say which one is not.
	var unserved []string
	for _, term := range terms {
		if !slices.ContainsFunc(candidates, func(candidate Candidate) bool {
			return candidate.Config.Supports([]options.Term{term})
		}) {
			unserved = append(unserved, fmt.Sprintf("%q", term))
		}
	}
	if len(unserved) == 0 {
		unserved = []string{"this combination of options"}
	}
	if target != "" && !slices.ContainsFunc(candidates, func(c Candidate) bool { return c.Config.Name() != target }) {
		return nil, Refused(stack.Wrap(fmt.Errorf("the model %q does not accept %s", target, strings.Join(unserved, ", "))))
	}
	return nil, Refused(stack.Wrap(fmt.Errorf("no model for the request accepts %s", strings.Join(unserved, ", "))))
}

// allowed narrows candidates to the models the customer's policies allow. A request none of
// whose candidates is allowed is refused rather than sent somewhere else, since an
// allowlist that fell back to any model would not be one.
func allowed(candidates []Candidate, models []string) ([]Candidate, error) {
	if models == nil {
		return candidates, nil
	}

	kept := make([]Candidate, 0, len(candidates))
	asked := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if name := fmt.Sprintf("%q", candidate.Config.Name()); !slices.Contains(asked, name) {
			asked = append(asked, name)
		}
		if slices.Contains(models, candidate.Config.Name()) {
			kept = append(kept, candidate)
		}
	}
	if len(kept) == 0 {
		return nil, stack.Wrap(fmt.Errorf("%w %s", ErrModelNotAllowed, strings.Join(asked, " or ")))
	}
	return kept, nil
}

// affordable keeps only work that costs nothing when the customer may not spend money, the
// refusal saying why, and is refused with it when there is none: a customer with no credit
// still gets a model the deployment runs itself or one that is free.
func affordable(candidates []Candidate, refusal error, billable func(ProviderConfig) bool) ([]Candidate, error) {
	if refusal == nil {
		return candidates, nil
	}
	free := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if !billable(candidate.Config) {
			free = append(free, candidate)
		}
	}
	if len(free) == 0 {
		return nil, refusal
	}
	return free, nil
}

// permitted narrows candidates to the ones allowed to do this work at all.
//
// It reads like serving and fails like it, but it is a different kind of no. A term is
// something a provider cannot express; a data policy is something they are not permitted
// to be asked. Both end in a refusal naming what went unmet, because a request that said
// "not somewhere that trains on this" and was answered anyway has been answered wrongly
// in a way nothing about the transcript would show.
func permitted(candidates []Candidate, policy options.DataPolicy) ([]Candidate, error) {
	if !policy.Asks() {
		return candidates, nil
	}

	kept := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Config.Permits(policy) {
			kept = append(kept, candidate)
		}
	}
	if len(kept) > 0 {
		return kept, nil
	}

	// Which half to name is the half nothing met, since a request refused for asking two
	// things of which one is available should say which one is not.
	var unmet []string
	if policy.AllowTraining != nil && !*policy.AllowTraining {
		if !slices.ContainsFunc(candidates, func(candidate Candidate) bool {
			return candidate.Config.DataPolicy.TrainsOnData == options.ClaimNo
		}) {
			unmet = append(unmet, "allow_training false")
		}
	}
	if policy.Retention != "" {
		ceiling := options.DataPolicy{Retention: policy.Retention}
		if !slices.ContainsFunc(candidates, func(candidate Candidate) bool {
			return candidate.Config.Permits(ceiling)
		}) {
			unmet = append(unmet, fmt.Sprintf("retention %q", policy.Retention))
		}
	}
	if policy.NeedsBAA() && !slices.ContainsFunc(candidates, func(candidate Candidate) bool { return candidate.Config.BAA }) {
		unmet = append(unmet, "hipaa true")
	}
	if len(unmet) == 0 {
		return nil, Refused(stack.Wrap(errors.New("no model for the request meets the data policy")))
	}
	return nil, Refused(stack.Wrap(fmt.Errorf("no model for the request meets the data policy: %s",
		strings.Join(unmet, " and "))))
}

// regional narrows candidates to the instances running in the region the work is done in,
// pricing.DefaultRegion when it names none. None there is a refusal naming the region: a
// request is never served in another one, whatever else is available.
func regional(candidates []Candidate, region string) ([]Candidate, error) {
	if region == "" {
		region = pricing.DefaultRegion
	}
	kept := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if regionOf(candidate.Config) == region {
			kept = append(kept, candidate)
		}
	}
	if len(kept) == 0 {
		return nil, Refused(stack.Wrap(fmt.Errorf("no model for the request runs in the region %q", quotes.Value(region))))
	}
	return kept, nil
}

// seeing narrows candidates to the ones that accept every extra input kind the request
// named. A request carrying an image that is answered by a text-only model has been
// answered wrongly in a way nothing about the transcript would show.
func seeing(candidates []Candidate, modalities []string) ([]Candidate, error) {
	if len(modalities) == 0 {
		return candidates, nil
	}

	kept := make([]Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Config.Sees(modalities) {
			kept = append(kept, candidate)
		}
	}
	if len(kept) > 0 {
		return kept, nil
	}

	var unmet []string
	for _, modality := range modalities {
		if modality == "" || modality == "text" {
			continue
		}
		if !slices.ContainsFunc(candidates, func(candidate Candidate) bool {
			return candidate.Config.Sees([]string{modality})
		}) {
			unmet = append(unmet, modality)
		}
	}
	if len(unmet) == 0 {
		unmet = []string{"this combination of"}
	}
	return nil, Refused(stack.Wrap(fmt.Errorf("no model for the request accepts %s input", strings.Join(unmet, ", "))))
}

// demote moves unavailable candidates to the back of a priority list without disturbing
// the order of the rest.
//
// It is the whole of what health is allowed to do to a list the caller ordered by hand.
// A provider that is down should be tried last rather than first, and a provider that is
// merely slower than the next one down the list is still the one that was asked for.
func demote(candidates []Candidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Health.Available && !candidates[j].Health.Available
	})
}

// untried moves the candidates the caller has already seen fail to the back, keeping the
// order of the rest, so something not yet tried is started before any of them is again.
func untried(candidates []Candidate, failed []string) {
	if len(failed) == 0 {
		return
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return !slices.Contains(failed, candidates[i].Config.Name()) &&
			slices.Contains(failed, candidates[j].Config.Name())
	})
}

func untriedBindings(candidates []Candidate, failedBindings []string) {
	if len(failedBindings) == 0 {
		return
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return !slices.Contains(failedBindings, candidates[i].Config.Binding.ID) &&
			slices.Contains(failedBindings, candidates[j].Config.Binding.ID)
	})
}

// filterByPolicy applies EvaluateBinding across candidates, preserving exact legacy error
// wording for legacy declarations while enforcing per-binding purpose, geography, revocation,
// evidence expiry and single-binding BAA/training/retention conjunction on explicit bindings.
// When RolloutMode is shadow, it compares legacy vs policy-routed candidates on metadata alone
// without sending a second upstream call or writing a second usage row.
func (r *Router[P]) filterByPolicy(request Request, candidates []Candidate, eff EffectivePolicy) ([]Candidate, error) {
	hasExplicit := slices.ContainsFunc(candidates, func(c Candidate) bool { return c.Config.Binding.Explicit })
	if !hasExplicit {
		filtered, err := permitted(candidates, eff.DataPolicy)
		if err != nil {
			return nil, err
		}
		return regional(filtered, eff.Region)
	}

	operation := ""
	for _, c := range candidates {
		if c.Config.Binding.Operation != "" {
			operation = c.Config.Binding.Operation
			break
		}
	}
	mode := r.rollout.EffectiveMode(request.CustomerID, eff.Region, operation)

	now := r.currentTime()
	policyKept := make([]Candidate, 0, len(candidates))
	var denyReasons []string
	firstReason := ""
	for _, candidate := range candidates {
		verdict := EvaluateBinding(candidate.Config, eff, now)
		if verdict.Allowed {
			policyKept = append(policyKept, candidate)
		} else {
			if firstReason == "" {
				firstReason = verdict.Reason
			}
			if verdict.Detail != "" && !slices.Contains(denyReasons, verdict.Detail) {
				denyReasons = append(denyReasons, verdict.Detail)
			}
		}
	}

	if mode == RolloutShadow || mode == RolloutLegacy {
		legacyKept, legacyErr := permitted(candidates, eff.DataPolicy)
		if legacyErr == nil {
			legacyKept, legacyErr = regional(legacyKept, eff.Region)
		}
		if mode == RolloutShadow {
			diff := CompareShadow(legacyKept, policyKept)
			switch {
			case diff.PolicyDenied:
				countPolicyDecision(r.modality, mode, "shadow_denied", firstReason)
				countShadowDivergence(r.modality, eff.Purpose)
			case diff.Diverged:
				countPolicyDecision(r.modality, mode, "shadow_diverged", "candidate_order")
				countShadowDivergence(r.modality, eff.Purpose)
			default:
				countPolicyDecision(r.modality, mode, "shadow_match", "ok")
			}
			if diff.Diverged || diff.PolicyDenied {
				r.logger.Info("policy routing shadow divergence",
					"modality", r.modality,
					"customer_id", request.CustomerID,
					"region", eff.Region,
					"purpose", eff.Purpose,
					"legacy_top", diff.LegacyTop,
					"policy_top", diff.PolicyTop,
					"legacy_count", diff.LegacyCount,
					"policy_count", diff.PolicyCount,
					"policy_denied", diff.PolicyDenied)
			}
		}
		if legacyErr != nil {
			return nil, legacyErr
		}
		return legacyKept, nil
	}

	if len(policyKept) > 0 {
		countPolicyDecision(r.modality, mode, "allowed", "ok")
		return policyKept, nil
	}
	countPolicyDecision(r.modality, mode, "denied", firstReason)

	// Preserve familiar refusal wording when region or standard data policy explains the denial,
	// and otherwise surface the exact binding denial details.
	if _, err := permitted(candidates, eff.DataPolicy); err != nil {
		return nil, err
	}
	if _, err := regional(candidates, eff.Region); err != nil {
		return nil, err
	}
	if len(denyReasons) == 0 {
		return nil, Refused(stack.Wrap(errors.New("no provider account binding can serve the request under its effective policy")))
	}
	return nil, Refused(stack.Wrap(fmt.Errorf("no provider account binding can serve the request: %s", strings.Join(denyReasons, " and "))))
}

// rank orders candidates best first. The sort is stable, so equally-ranked candidates keep
// the order they were declared in.
func rank(candidates []Candidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i].Health, candidates[j].Health

		if left.Available != right.Available {
			return left.Available
		}
		if left.ErrorRate() != right.ErrorRate() {
			return left.ErrorRate() < right.ErrorRate()
		}
		return latencyRank(left) < latencyRank(right)
	})
}

// prefer moves the alias's pinned model to the front, every region's instance of it, leaving
// the rest in ranked order behind it: the region is chosen after, and the pin holds in each.
//
// Only while it is available: a pin says which model this deployment wants, not that a
// request should fail with it. Once it is back the ranking stops mattering again, which is
// the point of pinning in the first place.
func prefer(candidates []Candidate, name string) {
	if name == "" {
		return
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		pinned := func(candidate Candidate) bool { return candidate.Config.Name() == name && candidate.Health.Available }
		return pinned(candidates[i]) && !pinned(candidates[j])
	})
}

// latencyRank keeps unmeasured providers from winning on a latency of zero.
func latencyRank(health live.Health) float64 {
	if health.Requests == 0 {
		return math.Inf(1)
	}
	return health.LatencyMsAvg
}

// MsSince returns the elapsed milliseconds, which is how every latency is measured.
func MsSince(started time.Time) float64 {
	return float64(time.Since(started).Microseconds()) / 1000
}

// RoundMs rounds a latency to the microsecond MsSince measures in, so a sum of two latencies
// is logged and stored as 1921.726 and not as the float 1921.7259999999999.
func RoundMs(ms float64) float64 {
	return math.Round(ms*1000) / 1000
}
