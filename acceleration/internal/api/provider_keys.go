package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// errNoProviderKeys is what the provider key paths say on a deployment without a database.
var errNoProviderKeys = notConfigured("provider_keys", "this deployment cannot store provider keys")

// errNoProviderKeySealer is a provider key put on a deployment that could only store it in the
// clear.
var errNoProviderKeySealer = notConfigured("provider_keys", "this deployment cannot encrypt provider keys")

var errProviderKeyUnavailable = apierr.ErrProviderKeyUnavailable

// errInvalidKeyRegion is the error for a region that pricing.ValidRegion refuses.
var errInvalidKeyRegion = invalidRequest("region must have a letter, then up to 31 characters of a-z, 0-9 and hyphens, for example us or eu")

// providerKeyNotFound is the error for a delete of a key that the customer did not store.
func providerKeyNotFound(provider, region string) APIError {
	return notFound(fmt.Sprintf("the key of the provider %q in the region %q does not exist", quote.Value(provider), quote.Value(region)))
}

// listProviderKeys returns a page of the keys the calling customer keeps, by provider and then
// region. A key itself is never returned, only its last four characters.
func (s *Server) listProviderKeys(ctx context.Context, request *listProviderKeysRequest) (*listProviderKeysResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoProviderKeys
	}
	after, err := decodeCursor[store.ProviderKeyPosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	limit := store.ProviderKeyLimit(value(request.Limit.ptr()))
	rows, err := s.store.ProviderKeys.Select(ctx, customerID, store.ProviderKeyFilter{Limit: limit, After: after})
	if err != nil {
		return nil, err
	}
	rows, more := page(rows, limit)
	listed := ProviderKeyPage{Items: make([]ProviderKey, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		listed.Items = append(listed.Items, toProviderKey(row))
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.ProviderKeyPosition{Provider: last.Provider, Region: last.Region})
	}
	return &listProviderKeysResponse{Body: listed}, nil
}

// putProviderKey stores the key the calling customer keeps for a provider in a region, sealed,
// replacing the one they kept there.
func (s *Server) putProviderKey(ctx context.Context, request *putProviderKeyRequest) (*putProviderKeyResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoProviderKeys
	}
	sent := request.Body
	region := value(sent.Region)
	if region == "" {
		region = pricing.DefaultRegion
	}
	if !pricing.ValidRegion(region) {
		return nil, errInvalidKeyRegion
	}
	if failure := s.keyComplaint(sent.Provider); failure != nil {
		return nil, failure
	}
	if !providerkeys.Valid(sent.ApiKey) {
		return nil, invalidRequest("api_key must have " + providerkeys.KeyShape)
	}
	if s.secrets == nil {
		return nil, errNoProviderKeySealer
	}
	sealed, err := providerkeys.Seal(ctx, s.secrets, s.dataKeys, customerID, sent.Provider, region, sent.ApiKey)
	if err != nil {
		return nil, err
	}
	was, replaced, err := s.store.ProviderKeys.Upsert(ctx, &sealed)
	if err != nil {
		return nil, err
	}
	record := auditRecord{
		ResourceType: store.AuditProviderKey, ResourceID: providerKeyName(sealed), ResourceName: providerKeyName(sealed),
		Action: store.AuditCreated, Changes: auditDiff(nil, auditedProviderKey(sealed)),
	}
	if replaced {
		// A key replaced by one ending in the same four characters is still a change.
		record.Action = store.AuditUpdated
		record.Changes = []store.AuditChange{{Field: "api_key", Before: maskedKey(was.KeyHint), After: maskedKey(sealed.KeyHint)}}
	}
	s.audit(ctx, record)
	return &putProviderKeyResponse{Body: toProviderKey(sealed)}, nil
}

// deleteProviderKey forgets the key the calling customer keeps for a provider in a region. Work
// is routed on the deployment's own key from then on.
func (s *Server) deleteProviderKey(ctx context.Context, request *deleteProviderKeyRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoProviderKeys
	}
	region := value(request.Region.ptr())
	if region == "" {
		region = pricing.DefaultRegion
	}
	if !pricing.ValidRegion(region) {
		return nil, errInvalidKeyRegion
	}
	deleted, err := s.store.ProviderKeys.Delete(ctx, customerID, request.Provider, region)
	if errors.Is(err, store.ErrNoProviderKey) {
		return nil, providerKeyNotFound(request.Provider, region)
	}
	if err != nil {
		return nil, err
	}
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditProviderKey, ResourceID: providerKeyName(deleted), ResourceName: providerKeyName(deleted),
		Action: store.AuditDeleted, Changes: auditDiff(auditedProviderKey(deleted), nil),
	})
	return nil, nil
}

// keyComplaint refuses a provider whose work is never routed on a customer's own key here.
func (s *Server) keyComplaint(provider string) error {
	keyed := s.keyedProviders()
	if slices.Contains(keyed, provider) {
		return nil
	}
	return APIError{
		Type: ErrorTypeInvalidRequest, Code: codeProviderTakesNoKey,
		Message: fmt.Sprintf("this deployment does not use your own key for the provider %q: use one of %s",
			quote.Value(provider), strings.Join(keyed, ", ")),
	}
}

// keyedProviders is every provider a customer may keep a key for on this deployment, sorted:
// each language model vendor it routes whose factory builds with a key of the instance's own,
// turbopuffer for knowledge and Daytona for sandboxes.
func (s *Server) keyedProviders() []string {
	keyed := []string{providerkeys.Turbopuffer, providerkeys.Daytona}
	for _, router := range s.routers {
		takes, ok := router.(interface{ TakesCustomerKey(provider string) bool })
		if !ok {
			continue
		}
		for _, provider := range router.Config().Providers {
			if takes.TakesCustomerKey(provider.Provider) && !slices.Contains(keyed, provider.Provider) {
				keyed = append(keyed, provider.Provider)
			}
		}
	}
	slices.Sort(keyed)
	return keyed
}

// providerKeyName is what a key's audit entries name it by: its provider and region.
func providerKeyName(key store.ProviderKey) string { return key.Provider + "/" + key.Region }

// maskedKey is a key as an audit entry shows it: its last four characters at most.
func maskedKey(hint string) string { return "****" + hint }

// auditedProviderKey is a key as its audit entries show it, the key itself masked.
func auditedProviderKey(key store.ProviderKey) map[string]string {
	return map[string]string{"provider": key.Provider, "region": key.Region, "api_key": maskedKey(key.KeyHint)}
}

// toProviderKey renders a key for the wire. The key itself never goes back out.
func toProviderKey(key store.ProviderKey) ProviderKey {
	return ProviderKey{
		Provider:  key.Provider,
		Region:    key.Region,
		KeyHint:   key.KeyHint,
		CreatedAt: key.CreatedAt,
		UpdatedAt: key.UpdatedAt,
	}
}

// registerProviderKeys declares the operations served in provider_keys.go.
func (s *Server) registerProviderKeys(route *apirouting.Router) {
	route.Get("/agents/provider-keys", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listProviderKeys",
		Summary:     "List the provider keys",
		Description: "Lists the keys that the calling customer stores for their own accounts at vendors: the " +
			"provider, region, last four characters and times of each key. The response never contains a key. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The keys of the customer, by provider, then by region"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listProviderKeys))
	route.Put("/agents/provider-keys", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "putProviderKey",
		Summary:     "Store a provider key",
		Description: "Stores a key for the customer's own account at a vendor (bring your own key, BYOK). The " +
			"key replaces the stored key for the provider in the region. The router stores it encrypted and never " +
			"returns it. From the next request, the router tries each model of this provider in this region with " +
			"the key of the customer first. If that fails, the router tries the instance of the deployment next, as " +
			"any next candidate. The vendor bills the customer for the work on the key of the customer. The router " +
			"charges its BYOK price, by default a fee of 20% of the cost at the vendor rates. With a turbopuffer key, " +
			"the router stores each knowledge base that the customer writes for the first time after this in the " +
			"turbopuffer account of the customer. With a daytona key, the router makes the sandboxes of the customer in their " +
			"own Daytona organization. For a provider that takes no keys of customers, the response is a 400 " +
			"provider_takes_no_key with the providers that do. The customer sets only a key. The router uses the " +
			"endpoint of the deployment. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The stored key"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.putProviderKey))
	route.Delete("/agents/provider-keys/{provider}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteProviderKey",
		Summary:     "Delete a provider key",
		Description: "Deletes the key that the customer stores for a vendor. From the next request, the router " +
			"uses the keys of the deployment. The router refuses a knowledge base in the customer's own turbopuffer " +
			"account until the customer stores a key for its region again. The router never reads it from " +
			"the account of the deployment. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The key is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteProviderKey))
}

type listProviderKeysRequest struct {
	Limit  optionalParam[int]    `query:"limit" doc:"The maximum number of keys on a page. Defaults to 25." minimum:"1" maximum:"200"`
	Cursor optionalParam[string] "query:\"cursor\" doc:\"The `next_cursor` of the previous page. By default, the response has the first page.\""
}

type listProviderKeysResponse struct {
	Body ProviderKeyPage
}

type putProviderKeyRequest struct {
	Body ProviderKeyRequest
}

type putProviderKeyResponse struct {
	Body ProviderKey
}

type deleteProviderKeyRequest struct {
	Provider string                `path:"provider" doc:"The provider of the key, for example anthropic."`
	Region   optionalParam[string] `query:"region" doc:"The region of the key. Defaults to us."`
}

// ProviderKeyRequest is the ProviderKeyRequest schema.
type ProviderKeyRequest struct {
	Provider string  `json:"provider" doc:"The provider of the key, for example anthropic. Available providers are the language model providers that take a customer key on this deployment (openai, anthropic, gemini, xai, and deepseek if routed), turbopuffer and daytona." pattern:"^[a-z0-9][a-z0-9._-]{0,63}$" example:"anthropic"`
	Region   *string `json:"region,omitempty" pattern:"^[a-z][a-z0-9-]{0,31}$" patternDescription:"a letter, then up to 31 characters of a-z, 0-9 and hyphens, for example us or eu" example:"eu" doc:"The region of the work for this key. The router tries only the instances in this region with the key. Defaults to us."`
	ApiKey   string  `json:"api_key" doc:"The key from the provider. The router stores it encrypted and never returns it." minLength:"1" maxLength:"1024" writeOnly:"true"`
}

// ProviderKey is the ProviderKey schema.
type ProviderKey struct {
	Provider  string    `json:"provider" example:"anthropic"`
	Region    string    `json:"region" example:"us"`
	KeyHint   string    `json:"key_hint" doc:"The last four characters of the key, to tell keys apart. It is empty for a key with fewer than 16 characters." example:"x9Qa"`
	CreatedAt time.Time `json:"created_at" doc:"The time when the customer first stored a key for the provider in the region."`
	UpdatedAt time.Time `json:"updated_at" doc:"The time when the customer stored the current key."`
}

// ProviderKeyPage is the ProviderKeyPage schema.
type ProviderKeyPage struct {
	HasMore    bool          `json:"has_more"`
	Items      []ProviderKey `json:"items" nullable:"false"`
	NextCursor *string       "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it in `cursor`. It is absent on the last page.\""
}
