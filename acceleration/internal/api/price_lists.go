package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/prices"
)

// idempotencyHeader carries the key a price change is written once under.
const idempotencyHeader = "Idempotency-Key"

// maxIdempotencyKeyLength is the longest an idempotency key may be, in characters: the usage
// service's limit, so one key a caller makes fits both.
const maxIdempotencyKeyLength = 255

// confirmationFactor is how far a price may move before a change must be confirmed: by this
// factor or more either way, which is a misplaced decimal point rather than a new price.
const confirmationFactor = 2

var (
	errNoPriceList        = notConfigured("price_list", "this deployment cannot store a price list")
	errPriceListNotSeeded = APIError{Type: ErrorTypeUnavailable, Code: codePriceListNotSeeded,
		Message: "the price list is not loaded yet: try again later"}
	errPriceChangeInForce = APIError{Type: ErrorTypeConflict, Code: codePriceChangeInForce,
		Message: "only a scheduled price change from the API can be cancelled: create a new price change"}
	errIdempotencyKeyReused = APIError{Type: ErrorTypeConflict, Code: codeIdempotencyKeyReused,
		Message: "the " + idempotencyHeader + " is in use for another price change: set a new key for a new change"}
	errPriceChangeExists = APIError{Type: ErrorTypeConflict, Code: codePriceChangeExists,
		Message: "a price change with this name was made in the same second: use another name, or try again later"}
	errPriceChangeInPast = invalidRequest(fmt.Sprintf("effective_at must be %s ago or later", store.PriceChangeGrace))
	errNothingToChange   = invalidRequest("entries must not be empty")
)

// priceChangeNotFound is the error for a price change name that no change has.
func priceChangeNotFound(name string) APIError {
	return notFound(fmt.Sprintf("the price change with the name %q does not exist", quote.Value(name)))
}

// priceListBusyRetry is the wait a write refused with price_list_busy is told to take: about
// as long as it waited for the lock. A choice, not a measurement.
const priceListBusyRetry = 5 * time.Second

// priceListBusy refuses a write that waited its lock timeout for another write to the price
// list, or a router's start loading it, with a 503 to send again after Retry-After.
func priceListBusy() error {
	seconds := int(priceListBusyRetry.Seconds())
	return huma.ErrorWithHeaders(APIError{Type: ErrorTypeUnavailable, Code: codePriceListBusy, Message: fmt.Sprintf(
		"another write to the price list is in progress: send the request again after %ds", seconds)},
		http.Header{"Retry-After": {strconv.Itoa(seconds)}})
}

// invalidPrice is a change whose entries do not make a price list, naming what is wrong.
func invalidPrice(message string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeInvalidPrice, Message: message}
}

// refusedSKU is the 400 a change whose SKUs AssignSKUs refused answers, or nil for any other
// error. It sets exception_fields at the sku of the entry that the refusal is about. A BYOK twin
// that withTwins added gets the index of the entry that it was made from.
func refusedSKU(err error, entries []PriceEntryInput) error {
	var failure APIError
	switch {
	case errors.Is(err, store.ErrSKUInUse):
		failure = APIError{Type: ErrorTypeInvalidRequest, Code: codeSKUInUse, Message: strings.TrimPrefix(err.Error(), "store: ")}
	case errors.Is(err, store.ErrSKUChanged):
		failure = APIError{Type: ErrorTypeInvalidRequest, Code: codeSKUChanged, Message: strings.TrimPrefix(err.Error(), "store: ")}
	default:
		return nil
	}
	item, _ := store.SKUItem(err)
	index := map[string]int{}
	for i, entry := range entries {
		for _, written := range pricing.WithBYOK([]pricing.Entry{toPricingEntry(entry)}) {
			index[prices.Name(written)] = i
		}
	}
	// A twin the change writes itself is its own entry.
	for i, entry := range entries {
		index[prices.Name(toPricingEntry(entry))] = i
	}
	if i, ok := index[item]; ok {
		failure = failure.WithExceptionFields(map[string]string{fmt.Sprintf("entries.%d.sku", i): failure.Message})
	}
	return failure
}

// checkIdempotencyKey refuses a key the usage service would refuse too: 1 to 255 characters of
// UTF-8 with no control character. An absent key is refused only when required.
func checkIdempotencyKey(key string, required bool) error {
	if key == "" && !required {
		return nil
	}
	if n := utf8.RuneCountInString(key); n == 0 || n > maxIdempotencyKeyLength {
		return invalidRequest(fmt.Sprintf("the %s header must have 1 to %d characters",
			idempotencyHeader, maxIdempotencyKeyLength))
	}
	if !utf8.ValidString(key) || strings.ContainsFunc(key, unicode.IsControl) {
		return invalidRequest("the " + idempotencyHeader + " header must be UTF-8 with no control characters")
	}
	return nil
}

// PriceRate is US dollars for every Per units of a meter.
type PriceRate struct {
	USD       float64 `json:"usd" doc:"The price in US dollars for the number of units in per."`
	Per       int64   `json:"per" doc:"The number of units of the rate: 1000000 for a rate per million tokens, 1 for a rate per image."`
	Increment int64   `json:"increment,omitempty" doc:"The rounding step of the quantity. The router rounds the quantity up to a multiple of this value before it prices it, for example 60 for a call billed by the started minute."`
	Minimum   int64   `json:"minimum,omitempty" doc:"The minimum billed quantity when there is use."`
}

// PriceTier prices a long prompt at rates of its own.
type PriceTier struct {
	AboveInputTokens int64                `json:"above_input_tokens" doc:"The input token threshold. If a prompt has more input tokens than this value, the router prices the full request with these rates."`
	Rates            map[string]PriceRate `json:"rates" doc:"The rates, by meter."`
}

// PriceItem is what is priced: a model of a provider in a modality, in a region and with or
// without the customer's own key, and the attributes that choose between its entries.
type PriceItem struct {
	Modality string            `json:"modality" doc:"The modality, for example llm, stt, tts, sms or phone."`
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Region   string            `json:"region" pattern:"^[a-z][a-z0-9-]{0,31}$" doc:"The region of the work, for example us or eu. The router prices work only with an entry of its own region."`
	BYOK     bool              `json:"byok" required:"false" doc:"If true, the entry is for work with the customer's own key, which the vendor bills to the customer. Only a BYOK entry prices this work, and a BYOK entry prices no other work."`
	When     map[string]string `json:"when,omitempty" doc:"The item attributes of the entry, for example {\"service_tier\": \"flex\"}. If it is absent, the entry is the default entry of the item."`
}

// PriceEntry is one item's entry in force: its SKU, the vendor's cost and its price.
type PriceEntry struct {
	PriceItem
	SKU         string               `json:"sku,omitempty" doc:"The SKU of the item. It does not change when the price changes, and each row that the entry prices records it. It is absent only on a local model that no price change prices."`
	Free        bool                 `json:"free,omitempty" doc:"If true, the vendor charges nothing for the item."`
	Local       bool                 `json:"local,omitempty" doc:"If true, the deployment runs the model itself. The routing config marks the model as local. Local work with no price is free."`
	Rates       map[string]PriceRate `json:"rates,omitempty" doc:"The cost of the vendor, by meter, for reference. The router charges nothing from it."`
	Tiers       []PriceTier          `json:"tiers,omitempty" doc:"The cost of the vendor for long prompts, for reference."`
	Prices      map[string]PriceRate `json:"prices,omitempty" doc:"The charges to customers, by the meters of rates."`
	PriceTiers  []PriceTier          `json:"price_tiers,omitempty" doc:"The charges to customers for long prompts, at the thresholds of tiers."`
	Version     string               `json:"version,omitempty" doc:"The price change that wrote the entry. Each row that the entry prices has it as its price_version."`
	EffectiveAt *time.Time           `json:"effective_at,omitempty" doc:"The time when the entry took effect or takes effect."`
}

// UpcomingPriceEntry is an entry a scheduled change sets.
type UpcomingPriceEntry struct {
	PriceEntry
	Withdrawn bool   `json:"withdrawn,omitempty" doc:"If true, the router stops pricing this item from effective_at. The item is the one with the same modality, provider, model, region, byok and when."`
	Reason    string `json:"reason" doc:"The reason for the price change."`
}

// PriceList is the price list in force at a moment.
type PriceList struct {
	At       time.Time            `json:"at" doc:"The time of the read."`
	Entries  []PriceEntry         `json:"entries" nullable:"false"`
	Unpriced []PriceItem          `json:"unpriced" nullable:"false" doc:"The routed items with billable work and no entry. The router records their rows at no charge until a price change prices them or marks them free."`
	Upcoming []UpcomingPriceEntry `json:"upcoming" nullable:"false" doc:"The entries of the price changes that are not cancelled and that take effect after at, soonest first."`
}

// PriceChangeKind is what wrote a price change.
type PriceChangeKind string

func (PriceChangeKind) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "PriceChangeKind",
		"The source of a price change. With seed, it is the first load of the database from the price files "+
			"of the router. With release, it has the items of the price files of a release that the database did "+
			"not have. With api, it came from the management API.",
		store.PriceChangeSeed, store.PriceChangeRelease, store.PriceChangeAPI)
}

// PriceChangeEntry is an entry a change wrote: its SKU, the vendor's cost and its price.
type PriceChangeEntry struct {
	PriceItem
	SKU        string               `json:"sku" doc:"The SKU of the item: the SKU of its price, or the SKU that a withdrawal stopped pricing."`
	Free       bool                 `json:"free,omitempty"`
	Rates      map[string]PriceRate `json:"rates,omitempty" doc:"The cost of the vendor, by meter, for reference."`
	Tiers      []PriceTier          `json:"tiers,omitempty" doc:"The cost of the vendor for long prompts, for reference."`
	Prices     map[string]PriceRate `json:"prices,omitempty" doc:"The charges to customers, by meter."`
	PriceTiers []PriceTier          `json:"price_tiers,omitempty" doc:"The charges to customers for long prompts."`
	Withdrawn  bool                 `json:"withdrawn,omitempty" doc:"If true, the price change stopped pricing this item. The item is the one with the same modality, provider, model, region, byok and when."`
}

// PriceChange is one write to the price list. None is ever deleted, and none of its entries is
// ever changed: a correction is a newer change.
type PriceChange struct {
	Name         string             `json:"name" doc:"The name of the price change: <UTC yyyymmddhhmmss>_<name>. Each row that its entries price has it as its price_version."`
	Kind         PriceChangeKind    `json:"kind"`
	Reason       string             `json:"reason"`
	Source       string             `json:"source"`
	EffectiveAt  time.Time          `json:"effective_at"`
	CreatedBy    string             `json:"created_by" doc:"The actor that made the price change, or the router release that loaded it."`
	CreatedAt    time.Time          `json:"created_at"`
	CancelledAt  *time.Time         `json:"cancelled_at,omitempty"`
	CancelledBy  string             `json:"cancelled_by,omitempty"`
	CancelReason string             `json:"cancel_reason,omitempty"`
	Entries      []PriceChangeEntry `json:"entries,omitempty" doc:"The entries of the price change. It is absent in a list of price changes."`
}

// PriceChangePage is one page of price changes, newest first.
type PriceChangePage struct {
	Items      []PriceChange `json:"items" nullable:"false"`
	HasMore    bool          `json:"has_more"`
	NextCursor *string       "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it in `cursor`. It is absent on the last page.\""
}

// PriceEntryInput is one item's entry as a change writes it, its vendor's cost and its price,
// or its withdrawal.
type PriceEntryInput struct {
	PriceItem
	SKU        string               `json:"sku,omitempty" maxLength:"255" pattern:"^[a-z0-9]+(-[a-z0-9]+)*$" doc:"The SKU of the item. By default, the item has the SKU that it has now, or a new item gets a SKU from its modality, provider, model, when, region and byok. A new item can use the SKU of another item, for example when the vendor renamed a model."`
	Free       bool                 `json:"free,omitempty" doc:"If true, the vendor charges nothing for the item. A free entry must not have prices."`
	Rates      map[string]PriceRate `json:"rates,omitempty" doc:"The cost of the vendor, by meter, for reference: input_tokens, cached_input_tokens, cache_write_input_tokens, output_tokens, characters, audio_ms, images, requests, message_segments, call_seconds and the other meters of pricing. It is required if the entry is not free or withdrawn."`
	Tiers      []PriceTier          `json:"tiers,omitempty" doc:"The cost of the vendor for long prompts. Each tier must have a rate for each meter of the entry."`
	Prices     map[string]PriceRate `json:"prices,omitempty" doc:"The charges to customers, in the same form as rates. It must have the same meters as rates. Otherwise, the response is a 400 price_meters_mismatch. It is required with rates. The router does not calculate it from rates, including for a BYOK entry in the change. Each price has the same limits as a rate."`
	PriceTiers []PriceTier          `json:"price_tiers,omitempty" doc:"The charges to customers for long prompts. It must have one tier for each tier of tiers, with its threshold and its meters. If it does not, the response is a 400 price_tiers_mismatch."`
	Withdrawn  bool                 `json:"withdrawn,omitempty" doc:"If true, the router stops pricing the item from effective_at. The entries of the same item with other when attributes do not change. A withdrawal must not have rates, prices, free or a SKU."`
	Local      bool                 `json:"local,omitempty" doc:"Do not set it: the response is a 400 invalid_price. A model is local if the routing config marks it as local."`
	Version    string               `json:"version,omitempty" doc:"Do not set it: the response is a 400 invalid_price. The version of an entry is the price change that writes it."`
}

// PriceChangeInput is one change to the price list: the entries it writes.
type PriceChangeInput struct {
	Name        string            `json:"name" pattern:"^[a-z0-9_]{1,48}$" doc:"The name of the price change. The router adds the UTC time of the change before it."`
	Reason      string            `json:"reason" minLength:"1" maxLength:"2000" doc:"What the change is, with the old and the new values. The router removes the spaces at the start and the end. It must not be blank."`
	Source      string            `json:"source" minLength:"1" maxLength:"1000" doc:"The page of the vendor and the date when you read it, or the decision of the operator. The router removes the spaces at the start and the end. It must not be blank."`
	EffectiveAt *time.Time        `json:"effective_at,omitempty" doc:"The time when the price change takes effect. It must be 2 years from now or earlier, and 5 minutes ago or later. The router uses now for a time in the last 5 minutes. Defaults to now."`
	Entries     []PriceEntryInput `json:"entries,omitempty" maxItems:"1000" doc:"The entries. Each entry replaces the current entry that has the same item and the same when. The new entry replaces the cost, the price and all tiers of both. The list must not be empty."`
	Confirm     bool              `json:"confirm,omitempty" doc:"Set it to true if the preview returns confirmation_required."`
}

// PricedEntry is how an item is priced before or after a change.
type PricedEntry struct {
	SKU        string               `json:"sku,omitempty" doc:"The SKU of the price."`
	Free       bool                 `json:"free,omitempty"`
	Local      bool                 `json:"local,omitempty"`
	Rates      map[string]PriceRate `json:"rates,omitempty" doc:"The cost of the vendor, for reference."`
	Tiers      []PriceTier          `json:"tiers,omitempty"`
	Prices     map[string]PriceRate `json:"prices,omitempty" doc:"The charges to customers."`
	PriceTiers []PriceTier          `json:"price_tiers,omitempty"`
	Version    string               `json:"version,omitempty" doc:"The price change that wrote the entry. It is absent for the previewed price change."`
}

// PricePreviewItem is one item a change moves.
type PricePreviewItem struct {
	PriceItem
	Before            *PricedEntry       `json:"before,omitempty" doc:"The price before the change. It is absent if no entry prices the item."`
	After             *PricedEntry       `json:"after,omitempty" doc:"The price after the change. It is absent if no entry will price the item."`
	PriceFactors      map[string]float64 `json:"price_factors,omitempty" doc:"The factor of the price change, by meter. It is absent for a meter with no price before or after."`
	Unpriced          bool               `json:"unpriced,omitempty" doc:"If true, the item has a price before the change and is billable with no price after it."`
	NeedsConfirmation bool               `json:"needs_confirmation,omitempty"`
}

// PricePreview is what a change would do, written nowhere.
type PricePreview struct {
	EffectiveAt          time.Time          `json:"effective_at" doc:"The time when the change takes effect if you create it."`
	Items                []PricePreviewItem `json:"items" nullable:"false"`
	ConfirmationRequired bool               `json:"confirmation_required" doc:"If true, createPriceChange returns a 409 confirmation_required until you set confirm to true."`
	NeedsConfirmation    []PriceItem        `json:"needs_confirmation,omitempty" doc:"The items that need confirmation."`
}

// CancelPriceChangeInput says why a change is called off.
type CancelPriceChangeInput struct {
	Reason string `json:"reason" minLength:"1" maxLength:"2000" doc:"The reason for the cancellation. It must not be blank."`
}

// A field a price body does not know is refused rather than dropped, so a misspelt rate is
// a 400 and never a price of nothing.

func (*PriceChangeInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

func (*PriceEntryInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

func (*PriceRate) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

func (*PriceTier) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

func (*CancelPriceChangeInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

type getActivePriceListRequest struct {
	At string `query:"at" format:"date-time" doc:"The time of the list, in RFC 3339. Defaults to now."`
}

type priceListResponse struct {
	Body PriceList
}

type listPriceChangesRequest struct {
	Kind   PriceChangeKind `query:"kind" doc:"Only the price changes of this kind. By default, the list has all kinds."`
	Limit  int             `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of price changes on a page. Defaults to 25."`
	Cursor string          `query:"cursor" doc:"The next_cursor of the previous page. Set the same kind as for the previous page."`
}

type priceChangePageResponse struct {
	Body PriceChangePage
}

type priceChangeNameRequest struct {
	Name string `path:"name" doc:"The name of the price change."`
}

type priceChangeResponse struct {
	Status int
	Body   PriceChange
}

type previewPriceChangeRequest struct {
	Body PriceChangeInput
}

type pricePreviewResponse struct {
	Body PricePreview
}

type createPriceChangeRequest struct {
	IdempotencyKey string `header:"Idempotency-Key" doc:"The idempotency key: 1 to 255 characters. It is required. The router writes the change once for this key."`
	Body           PriceChangeInput
}

type cancelPriceChangeRequest struct {
	Name           string `path:"name" doc:"The name of the price change."`
	IdempotencyKey string `header:"Idempotency-Key" doc:"An optional idempotency key: 1 to 255 characters. The router cancels a change only once, so a repeated cancel changes nothing."`
	Body           CancelPriceChangeInput
}

// routedConfig is the routing config of every modality this deployment serves.
func (s *Server) routedConfig() routing.Config {
	config := routing.Config{}
	for modality, router := range s.routers {
		config[modality] = router.Config()
	}
	return config
}

// billed is every item of work the deployment bills, the routed providers in config where it
// was not told.
func (s *Server) billed(config routing.Config) []pricing.Item {
	if len(s.billable) > 0 {
		return s.billable
	}
	return routing.Items(config)
}

// getActivePriceList answers the list in force at a moment, read from the database rather
// than from this router's memory, so it answers for any moment and for every router at once.
func (s *Server) getActivePriceList(ctx context.Context, request *getActivePriceListRequest) (*priceListResponse, error) {
	if s.store == nil {
		return nil, errNoPriceList
	}
	at := time.Now()
	if request.At != "" {
		parsed, err := time.Parse(time.RFC3339Nano, request.At)
		if err != nil {
			return nil, invalidRequest("at must be an RFC 3339 time")
		}
		at = parsed
	}
	snapshot, err := s.store.PriceEntries.At(ctx, at)
	if err != nil {
		return nil, err
	}
	rows := snapshot.Entries
	config := s.routedConfig()
	local := routing.LocalItems(config)
	entries := make([]pricing.Entry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, row.Entry())
	}
	list, err := pricing.NewList(pricing.ActiveVersion, pricing.WithLocal(entries, local), slog.New(slog.DiscardHandler))
	if err != nil {
		return nil, err
	}
	answer := PriceList{At: at.UTC(), Entries: []PriceEntry{}, Unpriced: []PriceItem{}, Upcoming: []UpcomingPriceEntry{}}
	for _, row := range rows {
		entry := row.Entry()
		entry.Local = isLocal(entry, local)
		answer.Entries = append(answer.Entries, renderPriceEntry(entry, row.EffectiveAt))
	}
	for _, item := range list.Unpriced(s.billed(config)) {
		answer.Unpriced = append(answer.Unpriced, toPriceItem(item))
	}
	for _, row := range snapshot.Upcoming {
		entry := row.Entry()
		entry.Local = isLocal(entry, local)
		answer.Upcoming = append(answer.Upcoming, UpcomingPriceEntry{
			PriceEntry: renderPriceEntry(entry, row.EffectiveAt), Withdrawn: row.Withdrawn, Reason: row.Reason,
		})
	}
	return &priceListResponse{Body: answer}, nil
}

func (s *Server) listPriceChanges(ctx context.Context, request *listPriceChangesRequest) (*priceChangePageResponse, error) {
	if s.store == nil {
		return nil, errNoPriceList
	}
	after, err := decodeCursor[store.PriceChangePosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.PriceChanges.Select(ctx, store.PriceChangeFilter{Kind: string(request.Kind), Limit: request.Limit, After: after})
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.PriceChangeLimit(request.Limit))
	answer := PriceChangePage{HasMore: more, Items: make([]PriceChange, 0, len(kept))}
	for _, change := range kept {
		answer.Items = append(answer.Items, renderPriceChange(change, nil))
	}
	if more {
		last := kept[len(kept)-1]
		answer.NextCursor = encodeCursor(store.PriceChangePosition{CreatedAt: last.CreatedAt, Name: last.Name})
	}
	return &priceChangePageResponse{Body: answer}, nil
}

func (s *Server) getPriceChange(ctx context.Context, request *priceChangeNameRequest) (*priceChangeResponse, error) {
	if s.store == nil {
		return nil, errNoPriceList
	}
	change, rows, err := s.store.PriceChanges.Get(ctx, request.Name)
	if errors.Is(err, store.ErrNoPriceChange) {
		return nil, priceChangeNotFound(request.Name)
	}
	if err != nil {
		return nil, err
	}
	return &priceChangeResponse{Status: http.StatusOK, Body: renderPriceChange(change, rows)}, nil
}

func (s *Server) previewPriceChange(ctx context.Context, request *previewPriceChangeRequest) (*pricePreviewResponse, error) {
	if s.store == nil {
		return nil, errNoPriceList
	}
	input, err := normalized(request.Body)
	if err != nil {
		return nil, err
	}
	writes, err := priceEntryWrites(input)
	if err != nil {
		return nil, err
	}
	before, err := s.store.PriceEntries.Before(ctx, input.EffectiveAt)
	if errors.Is(err, store.ErrPriceChangeInPast) {
		return nil, errPriceChangeInPast
	}
	if err != nil {
		return nil, err
	}
	writes, err = before.Assign(withTwins(before, writes))
	if refused := refusedSKU(err, input.Entries); refused != nil {
		return nil, refused
	}
	if err != nil {
		return nil, err
	}
	preview, err := s.buildPricePreview(before, writes)
	if err != nil {
		return nil, err
	}
	return &pricePreviewResponse{Body: preview}, nil
}

func (s *Server) createPriceChange(ctx context.Context, request *createPriceChangeRequest) (*priceChangeResponse, error) {
	if s.store == nil {
		return nil, errNoPriceList
	}
	if err := checkIdempotencyKey(request.IdempotencyKey, true); err != nil {
		return nil, err
	}
	input, err := normalized(request.Body)
	if err != nil {
		return nil, err
	}
	writes, err := priceEntryWrites(input)
	if err != nil {
		return nil, err
	}
	actor := managedBy(ctx)
	change, rows, replayed, err := s.store.PriceChanges.Insert(ctx, store.PriceChangeWrite{
		Name: input.Name, Reason: input.Reason, Source: input.Source, EffectiveAt: input.EffectiveAt,
		Entries: writes, Expand: withTwins, IdempotencyKey: request.IdempotencyKey, ActorID: actor.ID, ActorName: actor.Name,
	}, func(before store.PriceListAt, assigned []store.PriceEntryWrite) error {
		preview, err := s.buildPricePreview(before, assigned)
		if err != nil {
			return err
		}
		if preview.ConfirmationRequired && !input.Confirm {
			return confirmationRequired(preview.NeedsConfirmation)
		}
		return nil
	})
	if refused := refusedSKU(err, input.Entries); refused != nil {
		return nil, refused
	}
	switch {
	case errors.Is(err, store.ErrPriceListNotSeeded):
		return nil, errPriceListNotSeeded
	case errors.Is(err, store.ErrPriceChangeKeyReused):
		return nil, errIdempotencyKeyReused
	case errors.Is(err, store.ErrPriceChangeExists):
		return nil, errPriceChangeExists
	case errors.Is(err, store.ErrPriceChangeInPast):
		return nil, errPriceChangeInPast
	case errors.Is(err, store.ErrPriceListBusy):
		return nil, priceListBusy()
	case err != nil:
		return nil, err
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	} else {
		s.reloadPrices(ctx)
	}
	return &priceChangeResponse{Status: status, Body: renderPriceChange(change, rows)}, nil
}

func (s *Server) cancelPriceChange(ctx context.Context, request *cancelPriceChangeRequest) (*priceChangeResponse, error) {
	if s.store == nil {
		return nil, errNoPriceList
	}
	if err := checkIdempotencyKey(request.IdempotencyKey, false); err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(request.Body.Reason)
	if reason == "" {
		return nil, invalidRequest("reason must not be blank")
	}
	actor := managedBy(ctx)
	change, rows, cancelled, err := s.store.PriceChanges.Cancel(ctx, request.Name, reason, actor.ID, actor.Name)
	switch {
	case errors.Is(err, store.ErrNoPriceChange):
		return nil, priceChangeNotFound(request.Name)
	case errors.Is(err, store.ErrPriceChangeInForce):
		return nil, errPriceChangeInForce
	case errors.Is(err, store.ErrPriceListBusy):
		return nil, priceListBusy()
	case err != nil:
		return nil, err
	}
	if cancelled {
		s.reloadPrices(ctx)
	}
	return &priceChangeResponse{Status: http.StatusOK, Body: renderPriceChange(change, rows)}, nil
}

// reloadPrices reads the price list again after this router wrote to it, so its next request
// is priced by the change. A read that fails is logged by the list, which keeps the one it
// had and reads again within its interval, as every other router does.
func (s *Server) reloadPrices(ctx context.Context) {
	if s.prices != nil {
		_ = s.prices.Reload(context.WithoutCancel(ctx))
	}
}

// confirmationRequired refuses a change that moves a price too far without confirm: true.
func confirmationRequired(items []PriceItem) APIError {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, priceItemName(item))
	}
	return APIError{Type: ErrorTypeConflict, Code: codeConfirmationRequired, Message: fmt.Sprintf(
		"the price change moves a price by a factor of %d or more, or removes the price of a routed model, "+
			"for %s: set confirm to true", confirmationFactor, strings.Join(names, "; "))}
}

// maxEffectiveAhead is how far ahead a change may be scheduled: past it, a date is a typo in
// its year rather than a vendor's announced price.
const maxEffectiveAhead = 2 * 365 * 24 * time.Hour

// normalized is a change's input as it is checked and stored: its reason and source trimmed.
// One with either blank, or scheduled further ahead than maxEffectiveAhead, is refused.
func normalized(input PriceChangeInput) (PriceChangeInput, error) {
	input.Reason, input.Source = strings.TrimSpace(input.Reason), strings.TrimSpace(input.Source)
	if input.Reason == "" || input.Source == "" {
		return PriceChangeInput{}, invalidRequest("reason and source must not be blank")
	}
	if input.EffectiveAt != nil && input.EffectiveAt.After(time.Now().Add(maxEffectiveAhead)) {
		return PriceChangeInput{}, APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
			Message: "effective_at must be 2 years from now or earlier"}
	}
	return input, nil
}

// priceEntryWrites checks what a change asks for before the database is read: at least one
// entry, and no entry setting what no column holds, writing an item twice, withdrawing with a
// rate, a price or a SKU, or a price that is not in the shape of its vendor cost. Whether its
// entries make a list, and their SKUs, are checked against the list in force.
func priceEntryWrites(input PriceChangeInput) ([]store.PriceEntryWrite, error) {
	if len(input.Entries) == 0 {
		return nil, errNothingToChange
	}
	writes := make([]store.PriceEntryWrite, 0, len(input.Entries))
	seen := map[string]bool{}
	for i, entry := range input.Entries {
		written := toPricingEntry(entry)
		name := prices.Name(written)
		priced := len(entry.Rates) > 0 || len(entry.Tiers) > 0 || len(entry.Prices) > 0 || len(entry.PriceTiers) > 0
		// at returns failure with exception_fields set at the field of entry i. With no field, it
		// sets the whole entry.
		at := func(field string, failure APIError) APIError {
			path := fmt.Sprintf("entries.%d", i)
			if field != "" {
				path += "." + field
			}
			return failure.WithExceptionFields(map[string]string{path: failure.Message})
		}
		switch {
		case entry.Local:
			return nil, at("local", invalidPrice(fmt.Sprintf("the entry %q must not have local", quote.Value(name))))
		case entry.Version != "":
			return nil, at("version", invalidPrice(fmt.Sprintf("the entry %q must not have version", quote.Value(name))))
		case seen[name]:
			return nil, at("", invalidPrice(fmt.Sprintf("the entry %q is in the change more than once", quote.Value(name))))
		case entry.Withdrawn && (entry.Free || priced || entry.SKU != ""):
			return nil, at("withdrawn", invalidPrice(fmt.Sprintf("the withdrawn entry %q must not have free, rates, prices or sku", quote.Value(name))))
		case entry.Free && (len(entry.Prices) > 0 || len(entry.PriceTiers) > 0):
			return nil, at("free", invalidPrice(fmt.Sprintf("the free entry %q must not have prices or price_tiers", quote.Value(name))))
		case !entry.Free && !entry.Withdrawn && len(entry.Rates) == 0:
			return nil, at("rates", invalidPrice(fmt.Sprintf("the entry %q has no rates: set rates and prices, or set free", quote.Value(name))))
		}
		if !entry.Free && !entry.Withdrawn {
			if err := pricing.Validate(written); errors.Is(err, pricing.ErrPriceMeters) {
				return nil, at("prices", APIError{Type: ErrorTypeInvalidRequest, Code: codePriceMetersMismatch, Message: strings.TrimPrefix(err.Error(), "pricing: ")})
			} else if errors.Is(err, pricing.ErrPriceTiers) {
				return nil, at("price_tiers", APIError{Type: ErrorTypeInvalidRequest, Code: codePriceTiersMismatch, Message: strings.TrimPrefix(err.Error(), "pricing: ")})
			}
		}
		seen[name] = true
		writes = append(writes, store.PriceEntryWrite{Entry: written, Withdrawn: entry.Withdrawn})
	}
	return writes, nil
}

// withTwins is writes, each of a modality a customer may bring their own key for followed by its
// BYOK twin where the change does not write the twin itself, as a price file's entries are. A
// new entry's twin is written when the list in force has none, at the vendor's rates and
// pricing.BYOKFeeBps of them; a twin staff priced is kept. A withdrawal withdraws the twin in
// force with it. A new item taking a renamed item's SKU gives its twin the renamed twin's.
// Without the twin, the work done on a customer's own key would have no price.
func withTwins(before store.PriceListAt, writes []store.PriceEntryWrite) []store.PriceEntryWrite {
	inForce := map[string]bool{}
	skuOf := map[string]string{}
	ownerOf := map[string]pricing.Entry{}
	for _, row := range before.Entries {
		entry := row.Entry()
		inForce[prices.Name(entry)] = true
		skuOf[prices.Name(entry)] = entry.SKU
		ownerOf[entry.SKU] = entry
	}
	// renamedTwinSKU is the SKU of the twin of the item whose SKU entry takes, empty when there
	// is none.
	renamedTwinSKU := func(entry pricing.Entry) string {
		owner, ok := ownerOf[entry.SKU]
		if entry.SKU == "" || !ok {
			return ""
		}
		owner.BYOK = true
		return skuOf[prices.Name(owner)]
	}
	written := map[string]bool{}
	for _, write := range writes {
		written[prices.Name(write.Entry)] = true
	}
	all := make([]store.PriceEntryWrite, 0, len(writes))
	for _, write := range writes {
		all = append(all, write)
		paired := pricing.WithBYOK([]pricing.Entry{write.Entry})
		if len(paired) < 2 {
			continue
		}
		twin := paired[1]
		name := prices.Name(twin)
		switch {
		case written[name]:
		case write.Withdrawn && inForce[name]:
			all = append(all, store.PriceEntryWrite{Entry: twin, Withdrawn: true})
		case !write.Withdrawn && !inForce[name]:
			twin.SKU = renamedTwinSKU(write.Entry)
			all = append(all, store.PriceEntryWrite{Entry: pricing.Priced(twin)})
		}
		written[name] = true
	}
	return all
}

// buildPricePreview is what writes, with their SKUs, do to the list a change lands on: every item it
// moves, before and after, and whether it needs confirming. Entries that do not make a list
// with the rest are invalid_price, naming the item and what is wrong.
func (s *Server) buildPricePreview(before store.PriceListAt, writes []store.PriceEntryWrite) (PricePreview, error) {
	config := s.routedConfig()
	local := routing.LocalItems(config)
	discard := slog.New(slog.DiscardHandler)

	current := make([]pricing.Entry, 0, len(before.Entries))
	for _, row := range before.Entries {
		current = append(current, row.Entry())
	}
	beforeList, err := pricing.NewList(pricing.ActiveVersion, pricing.WithLocal(current, local), discard)
	if err != nil {
		return PricePreview{}, err
	}
	next := make([]pricing.Entry, 0, len(current)+len(writes))
	replaced := map[string]bool{}
	for _, write := range writes {
		replaced[prices.Name(write.Entry)] = true
	}
	for _, entry := range current {
		if !replaced[prices.Name(entry)] {
			next = append(next, entry)
		}
	}
	for _, write := range writes {
		if !write.Withdrawn {
			next = append(next, write.Entry)
		}
	}
	afterList, err := pricing.NewList(pricing.ActiveVersion, pricing.WithLocal(next, local), discard)
	if err != nil {
		return PricePreview{}, invalidPrice(err.Error())
	}

	// The items to show: every one the change writes, and every billed one that becomes
	// unpriced.
	var items []pricing.Item
	seen := map[string]bool{}
	add := func(entry pricing.Entry) {
		if name := prices.Name(entry); !seen[name] {
			seen[name] = true
			items = append(items, pricing.Item{Modality: entry.Modality, Provider: entry.Provider, Model: entry.Model,
				Region: entry.Region, BYOK: entry.BYOK, Attributes: entry.When})
		}
	}
	for _, write := range writes {
		add(write.Entry)
	}
	billed := s.billed(config)
	routed := map[string]bool{}
	for _, item := range billed {
		routed[itemName(item)] = true
	}
	wasUnpriced := map[string]bool{}
	for _, item := range beforeList.Unpriced(billed) {
		wasUnpriced[itemName(item)] = true
	}
	for _, item := range afterList.Unpriced(billed) {
		if !wasUnpriced[itemName(item)] {
			add(pricing.Entry{Modality: item.Modality, Provider: item.Provider, Model: item.Model, Region: item.Region, BYOK: item.BYOK})
		}
	}

	preview := PricePreview{EffectiveAt: before.At.UTC(), Items: []PricePreviewItem{}}
	for _, item := range items {
		shown := PricePreviewItem{PriceItem: toPriceItem(item)}
		was, wasOK := beforeList.Entry(item)
		now, nowOK := afterList.Entry(item)
		if wasOK {
			shown.Before = pricedEntry(was)
		}
		if nowOK {
			shown.After = pricedEntry(now)
		}
		pricedBefore := len(beforeList.Unpriced([]pricing.Item{item})) == 0
		pricedAfter := len(afterList.Unpriced([]pricing.Item{item})) == 0
		shown.Unpriced = pricedBefore && !pricedAfter
		if shown.Unpriced && routed[itemName(item)] && len(item.Attributes) == 0 {
			shown.NeedsConfirmation = true
		}
		if wasOK && nowOK {
			var moved bool
			if shown.PriceFactors, moved = priceFactors(was, now); moved {
				shown.NeedsConfirmation = true
			}
		}
		if shown.NeedsConfirmation {
			preview.ConfirmationRequired = true
			preview.NeedsConfirmation = append(preview.NeedsConfirmation, shown.PriceItem)
		}
		preview.Items = append(preview.Items, shown)
	}
	slices.SortFunc(preview.Items, func(a, b PricePreviewItem) int {
		return cmp.Compare(priceItemName(a.PriceItem), priceItemName(b.PriceItem))
	})
	slices.SortFunc(preview.NeedsConfirmation, func(a, b PriceItem) int { return cmp.Compare(priceItemName(a), priceItemName(b)) })
	return preview, nil
}

// priceFactors is the factor each meter's price moves by from was to now, the price a meter
// falls back to counting for one with none of its own, and whether any moved far. A meter with
// no price on one side has no factor, and moved far when the other side has one. A price tier
// moved far when its prices did, and when it is on one side only: a long prompt is then
// charged at other prices. The vendor's cost moves no factor.
func priceFactors(was, now pricing.Entry) (map[string]float64, bool) {
	factors := map[string]float64{}
	moved := compareRates(was.Prices, now.Prices, factors)
	tiersOf := func(entry pricing.Entry) map[int64]map[pricing.Meter]pricing.Rate {
		tiers := make(map[int64]map[pricing.Meter]pricing.Rate, len(entry.PriceTiers))
		for _, tier := range entry.PriceTiers {
			tiers[tier.AboveInputTokens] = tier.Rates
		}
		return tiers
	}
	before, after := tiersOf(was), tiersOf(now)
	for above, rates := range after {
		old, ok := before[above]
		if !ok || compareRates(old, rates, nil) {
			moved = true
		}
	}
	for above := range before {
		if _, ok := after[above]; !ok {
			moved = true
		}
	}
	if len(factors) == 0 {
		factors = nil
	}
	return factors, moved
}

func compareRates(was, now map[pricing.Meter]pricing.Rate, factors map[string]float64) bool {
	meters := map[pricing.Meter]bool{}
	for meter := range was {
		meters[meter] = true
	}
	for meter := range now {
		meters[meter] = true
	}
	moved := false
	for _, meter := range slices.Sorted(maps.Keys(meters)) {
		before, after := perUnit(was, meter), perUnit(now, meter)
		if before > 0 && after > 0 && factors != nil {
			factors[string(meter)] = after / before
		}
		// The quantity a rate rounds up to, and the least it bills, move a price as its USD does.
		old, _ := pricing.RateOf(was, meter)
		rate, _ := pricing.RateOf(now, meter)
		if movedFar(before, after) || movedFar(float64(old.Increment), float64(rate.Increment)) ||
			movedFar(float64(old.Minimum), float64(rate.Minimum)) {
			moved = true
		}
	}
	return moved
}

// perUnit is US dollars for one unit of the meter among rates, falling back as pricing does.
func perUnit(rates map[pricing.Meter]pricing.Rate, meter pricing.Meter) float64 {
	rate, ok := pricing.RateOf(rates, meter)
	if !ok || rate.Per <= 0 {
		return 0
	}
	return rate.USD / float64(rate.Per)
}

// movedFar reports whether a figure moved by confirmationFactor or more either way, or from
// nothing to something or back.
func movedFar(before, after float64) bool {
	switch {
	case before == after:
		return false
	case before == 0 || after == 0:
		return true
	}
	return after >= before*confirmationFactor || before >= after*confirmationFactor
}

func isLocal(entry pricing.Entry, local []pricing.Item) bool {
	return slices.ContainsFunc(local, func(item pricing.Item) bool {
		return item.Modality == entry.Modality && item.Provider == entry.Provider && item.Model == entry.Model
	})
}

func itemName(item pricing.Item) string {
	return prices.Name(pricing.Entry{Modality: item.Modality, Provider: item.Provider, Model: item.Model,
		Region: item.Region, BYOK: item.BYOK, When: item.Attributes})
}

func priceItemName(item PriceItem) string {
	return prices.Name(pricing.Entry{Modality: item.Modality, Provider: item.Provider, Model: item.Model,
		Region: item.Region, BYOK: item.BYOK, When: item.When})
}

func toPriceItem(item pricing.Item) PriceItem {
	return PriceItem{Modality: item.Modality, Provider: item.Provider, Model: item.Model,
		Region: item.Region, BYOK: item.BYOK, When: item.Attributes}
}

func priceItemOfEntry(entry pricing.Entry) PriceItem {
	return PriceItem{Modality: entry.Modality, Provider: entry.Provider, Model: entry.Model,
		Region: entry.Region, BYOK: entry.BYOK, When: entry.When}
}

func renderPriceEntry(entry pricing.Entry, effectiveAt time.Time) PriceEntry {
	rendered := PriceEntry{
		PriceItem:  priceItemOfEntry(entry),
		SKU:        entry.SKU,
		Free:       entry.Free,
		Local:      entry.Local,
		Rates:      priceRates(entry.Rates),
		Tiers:      priceTiers(entry.Tiers),
		Prices:     priceRates(entry.Prices),
		PriceTiers: priceTiers(entry.PriceTiers),
		Version:    entry.Version,
	}
	if !effectiveAt.IsZero() {
		at := effectiveAt.UTC()
		rendered.EffectiveAt = &at
	}
	return rendered
}

func pricedEntry(entry pricing.Entry) *PricedEntry {
	return &PricedEntry{
		SKU:        entry.SKU,
		Free:       entry.Free,
		Local:      entry.Local,
		Rates:      priceRates(entry.Rates),
		Tiers:      priceTiers(entry.Tiers),
		Prices:     priceRates(entry.Prices),
		PriceTiers: priceTiers(entry.PriceTiers),
		Version:    entry.Version,
	}
}

func renderPriceChange(change store.PriceChange, rows []store.PriceEntry) PriceChange {
	rendered := PriceChange{
		Name:         change.Name,
		Kind:         PriceChangeKind(change.Kind),
		Reason:       change.Reason,
		Source:       change.Source,
		EffectiveAt:  change.EffectiveAt.UTC(),
		CreatedBy:    change.CreatedBy,
		CreatedAt:    change.CreatedAt.UTC(),
		CancelledBy:  change.CancelledBy,
		CancelReason: change.CancelReason,
	}
	if change.CancelledAt != nil {
		at := change.CancelledAt.UTC()
		rendered.CancelledAt = &at
	}
	for _, row := range rows {
		entry := row.Entry()
		rendered.Entries = append(rendered.Entries, PriceChangeEntry{
			PriceItem:  priceItemOfEntry(entry),
			SKU:        entry.SKU,
			Free:       entry.Free,
			Rates:      priceRates(entry.Rates),
			Tiers:      priceTiers(entry.Tiers),
			Prices:     priceRates(entry.Prices),
			PriceTiers: priceTiers(entry.PriceTiers),
			Withdrawn:  row.Withdrawn,
		})
	}
	return rendered
}

func toPricingEntry(entry PriceEntryInput) pricing.Entry {
	written := pricing.Entry{
		Modality:   entry.Modality,
		Provider:   entry.Provider,
		Model:      entry.Model,
		Region:     entry.Region,
		BYOK:       entry.BYOK,
		SKU:        entry.SKU,
		Free:       entry.Free,
		Rates:      pricingRates(entry.Rates),
		Tiers:      pricingTiers(entry.Tiers),
		Prices:     pricingRates(entry.Prices),
		PriceTiers: pricingTiers(entry.PriceTiers),
	}
	if len(entry.When) > 0 {
		written.When = entry.When
	}
	return written
}

func pricingTiers(tiers []PriceTier) []pricing.Tier {
	var converted []pricing.Tier
	for _, tier := range tiers {
		converted = append(converted, pricing.Tier{AboveInputTokens: tier.AboveInputTokens, Rates: pricingRates(tier.Rates)})
	}
	return converted
}

func priceRates(rates map[pricing.Meter]pricing.Rate) map[string]PriceRate {
	if len(rates) == 0 {
		return nil
	}
	rendered := make(map[string]PriceRate, len(rates))
	for meter, rate := range rates {
		rendered[string(meter)] = PriceRate{USD: rate.USD, Per: rate.Per, Increment: rate.Increment, Minimum: rate.Minimum}
	}
	return rendered
}

func pricingRates(rates map[string]PriceRate) map[pricing.Meter]pricing.Rate {
	if len(rates) == 0 {
		return nil
	}
	converted := make(map[pricing.Meter]pricing.Rate, len(rates))
	for meter, rate := range rates {
		converted[pricing.Meter(meter)] = pricing.Rate{USD: rate.USD, Per: rate.Per, Increment: rate.Increment, Minimum: rate.Minimum}
	}
	return converted
}

func priceTiers(tiers []pricing.Tier) []PriceTier {
	if len(tiers) == 0 {
		return nil
	}
	rendered := make([]PriceTier, 0, len(tiers))
	for _, tier := range tiers {
		rendered = append(rendered, PriceTier{AboveInputTokens: tier.AboveInputTokens, Rates: priceRates(tier.Rates)})
	}
	return rendered
}

// priceListNote ends every price list operation's description.
const priceListNote = " Only Stream staff can call it, with a management JWT that has the scope `manage`. Set the actor in the " +
	"`actor_id` claim of the token. If the deployment has no database, the response is a 400 `not_configured`."

// registerPriceLists declares the price list's management operations: reading the list in
// force and its changes, and changing it, which takes the manage key.
func (s *Server) registerPriceLists(route *apirouting.Router) {
	reads := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound}
	writes := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable}
	route.Get("/price-lists/active", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getActivePriceList",
		Summary:     "Get the price list in force",
		Description: "Gets all entries in force at `at`. Each entry has its item, `region` and `byok`, its SKU, the " +
			"cost of the vendor (`rates`, `tiers`) for reference, the charges to customers (`prices`, " +
			"`price_tiers`) and the price change that wrote it. Each row that the entry prices records the SKU and " +
			"has the price change as its `price_version`. `unpriced` has the routed items with billable work and no " +
			"entry. `upcoming` has the entries of the price changes after `at`." + priceListNote,
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The price list in force"}},
		Errors:    reads,
	}, s.getActivePriceList))
	route.Get("/price-lists/changes", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listPriceChanges",
		Summary:     "List the price changes",
		Description: "Lists all writes to the price list, newest first: the first load, the new items of each " +
			"release and all price changes from this API, including cancelled changes." + priceListNote,
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "A page of price changes"}},
		Errors:    reads,
	}, s.listPriceChanges))
	route.Get("/price-lists/changes/{name}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getPriceChange",
		Summary:     "Get a price change",
		Description: "Gets a price change and its entries. If no price change has this name, the response is a 404 `not_found`." + priceListNote,
		Tags:        []string{staffTag},
		Security:    manageSecurity,
		Responses:   map[string]*huma.Response{"200": {Description: "The price change"}},
		Errors:      reads,
	}, s.getPriceChange))
	route.Post("/price-lists/changes/preview", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "previewPriceChange",
		Summary:     "Preview a price change",
		Description: "Shows the result of `createPriceChange` with the same body. It writes nothing. For each item " +
			"that the change moves, it gives the SKU, the cost of the vendor and the price before and after, the " +
			"factor of each price change, and if the item loses its price. `confirmation_required` is true and " +
			"`needs_confirmation` has the items in these cases: a price, its `increment` or its `minimum` changes by a factor of 2 or more in " +
			"one of the two directions, including to or from 0. A price tier for long prompts is added or removed. A " +
			"routed model that is not local loses its price. A change of the cost of the vendor needs no " +
			"confirmation. If the entries do not make a price list, the response is a 400 `invalid_price`, as for " +
			"`createPriceChange`. If the " +
			"prices do not have the form of their cost, the response is a 400 `price_meters_mismatch` or " +
			"`price_tiers_mismatch`. If a SKU is not permitted, the response is a 400 `sku_in_use` or " +
			"`sku_changed`, as for `createPriceChange`. A preview never returns a 409." + priceListNote,
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The result of the change"}},
		Errors:    reads,
	}, s.previewPriceChange))
	route.Post("/price-lists/changes", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "createPriceChange",
		Summary:       "Create a price change",
		DefaultStatus: http.StatusCreated,
		Description: "Writes a price change, its entries and an audit row in one transaction. Each entry replaces " +
			"the full entry of its item under its `when`: the cost of the vendor in `rates` and `tiers`, for " +
			"reference, and the charges to customers in `prices` and `price_tiers`. For each entry in the change, you " +
			"set both. The router does not calculate the prices from the cost and adds no markup. All routers use " +
			"the change from `effective_at`. This router uses it at once. The other routers use it within 30 " +
			"seconds, or at `effective_at` if it is later. An entry never changes after the write. To correct an " +
			"entry, create a newer change. You can cancel a scheduled change.\n\n" +
			"Each entry must have its `region`, for example `us` or `eu`. Otherwise, the response is a 400 " +
			"`validation_failed`. With `byok: true`, the entry prices work with the customer's own key, which " +
			"the vendor bills to the customer. The router matches both exactly: an entry prices only work of its " +
			"own region and `byok` state. An item with no entry of its own has no price, and the router does not " +
			"use the price of another region or of the other `byok` state. For a new `llm`, `knowledge` or " +
			"`sandbox` item, the router also writes its `byok` entry at a fifth of the vendor rates, unless the " +
			"change sets that entry or that entry is in force. When you withdraw an item, the router also withdraws its " +
			"`byok` entry. The `byok` entry of a renamed item uses the SKU of the old `byok` entry.\n\n" +
			"Each item has one SKU, which does not change when its price changes. Each row that the entry prices " +
			"records it. If an entry has no `sku`, the item has the SKU that it has now, or a new item gets a SKU from its " +
			"modality, provider, model, `when`, `region` and `byok` (`llm-openai-gpt-6-luna-service-tier-flex-us`, " +
			"`llm-openai-gpt-6-luna-us-byok`). The SKU is in lowercase. Each run of other characters is a hyphen. " +
			"If another item had the SKU before, the router adds `-2`, `-3`. A new item can use the SKU of " +
			"another item, for example when the vendor renamed a model, if the same change withdraws that item or " +
			"that item is not in force. Otherwise, or if a later scheduled change gives the SKU to another item, " +
			"the response is a 400 `sku_in_use`. If an item in force gets another SKU, the response is a 400 " +
			"`sku_changed`.\n\n" +
			"An entry that is not free or withdrawn must have `rates` and `prices` with the same meters. " +
			"Otherwise, the response is a 400 `price_meters_mismatch`. It must have a price tier for each tier, " +
			"with its threshold and its meters. Otherwise, the response is a 400 `price_tiers_mismatch`. If an " +
			"entry sets `local` or `version`, or the entries do not make a price list, the response is a 400 " +
			"`invalid_price` with the item. The entries do not make a price list if a meter of `rates` or `prices` " +
			"is unknown, or if a rate or a price is over $1000 a unit. If the preview shows that the change needs confirmation and you do not " +
			"set `confirm: true`, the response is a 409 `confirmation_required`. Until a router loads its price " +
			"files at its first start, the response is a 503 `price_list_not_seeded`. If the change waits more than " +
			"5 seconds for another write to the price list, the response is a 503 `price_list_busy`: send it again " +
			"after `Retry-After`.\n\n" +
			"The router writes the change once for each `" + idempotencyHeader + "` (required, 1 to 255 " +
			"characters). With the same key and body, the response is a 200 with the written change, and the router " +
			"writes nothing. With the same key and another body, the response is a 409 `idempotency_key_reused`. " +
			"For a retry, send the same body with the same entries in the same order: entries in another order " +
			"make another body." + priceListNote,
		Tags:     []string{staffTag},
		Security: manageSecurity,
		Responses: map[string]*huma.Response{
			"201": {Description: "The written change"},
			"200": {
				Description: "The change that the router wrote before for this Idempotency-Key. Nothing changed.",
				Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Ref: "#/components/schemas/PriceChange"}}},
			},
		},
		Errors: writes,
	}, s.createPriceChange))
	route.Post("/price-lists/changes/{name}/cancel", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "cancelPriceChange",
		Summary:     "Cancel a scheduled price change",
		Description: "Cancels a scheduled price change from this API, with an audit row. All routers stop the " +
			"scheduled change, with the same timing as for `createPriceChange`. For a change in force, or a " +
			"change that a router loaded at its start, the response is a 409 `price_change_in_force`: create a new " +
			"price change. For a change that is already cancelled, the response has the change with the actor and " +
			"the reason of the cancellation, and the router writes nothing. `" + idempotencyHeader + "` is optional " +
			"and the router does not store it. If the cancellation waits more than 5 seconds for another write, the " +
			"response is a 503 `price_list_busy`." + priceListNote,
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The cancelled change"}},
		Errors:    writes,
	}, s.cancelPriceChange))
}
