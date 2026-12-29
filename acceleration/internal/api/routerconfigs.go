package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/danielgtaylor/huma/v2"
)

// errNoRouterConfigs is what the router config paths say on a deployment without a database.
var errNoRouterConfigs = notConfigured("router_configs", "this deployment cannot store router configs")

// routerConfigNotFound is the error for a config that does not belong to the caller. The caller
// gets the same error for a config that never existed.
func routerConfigNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the router config with ID %q does not exist", quote.Value(id)))
}

// errRouterNameTaken is a create or a rename to a name another of the customer's router
// configs has.
var errRouterNameTaken = APIError{
	Type: ErrorTypeConflict, Code: codeNameTaken,
	Message: "a router config with this name already exists",
}.WithExceptionFields(map[string]string{"name": "a router config with this name already exists"})

// listRouterConfigs returns the calling customer's router configs, newest first.
func (s *Server) listRouterConfigs(ctx context.Context, _ *listRouterConfigsRequest) (*listRouterConfigsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoRouterConfigs
	}

	stored, err := s.store.RouterConfigs.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}

	listed := make([]RouterConfig, 0, len(stored))
	for _, config := range stored {
		listed = append(listed, toRouterConfig(config))
	}
	return &listRouterConfigsResponse{Body: listed}, nil
}

// createRouterConfig stores a named set of per-modality routing options.
func (s *Server) createRouterConfig(ctx context.Context, request *createRouterConfigRequest) (*createRouterConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoRouterConfigs
	}
	if message, ok := s.routerConfigComplaint(request.Body); !ok {
		return nil, invalidRequest(message)
	}

	config := storedRouterConfig(request.Body, customerID)
	if err := s.store.RouterConfigs.Insert(ctx, &config); err != nil {
		return nil, storeFailure(err, errRouterNameTaken)
	}
	stored := toRouterConfig(config)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditRouterConfig, ResourceID: config.ID, ResourceName: config.Name,
		Action: store.AuditCreated, Changes: auditDiff(nil, stored),
	})
	return &createRouterConfigResponse{Body: stored}, nil
}

// getRouterConfig returns one router config.
func (s *Server) getRouterConfig(ctx context.Context, request *getRouterConfigRequest) (*getRouterConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoRouterConfigs
	}

	config, err := s.store.RouterConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoRouterConfig, routerConfigNotFound(request.Id))
	}
	return &getRouterConfigResponse{Body: toRouterConfig(config)}, nil
}

// updateRouterConfig replaces a router config with what it now is.
func (s *Server) updateRouterConfig(ctx context.Context, request *updateRouterConfigRequest) (*updateRouterConfigResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoRouterConfigs
	}
	if message, ok := s.routerConfigComplaint(request.Body); !ok {
		return nil, invalidRequest(message)
	}

	existing, err := s.store.RouterConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoRouterConfig, routerConfigNotFound(request.Id))
	}

	config := storedRouterConfig(request.Body, customerID)
	// A sync of the file last synced onto the config, which nothing has written since: every
	// other write clears the hash. The content is compared too, so a body that differs under
	// the same hash is written rather than dropped.
	if config.SyncHash != "" && config.SyncHash == existing.SyncHash &&
		len(auditDiff(toRouterConfig(existing), toRouterConfig(config))) == 0 {
		return &updateRouterConfigResponse{Body: toRouterConfig(existing)}, nil
	}
	// A checked sync over a config no sync wrote, such as a dashboard edit, would write over it.
	if request.Body.CheckChanges && existing.SyncHash == "" &&
		len(auditDiff(toRouterConfig(existing), toRouterConfig(config))) > 0 {
		return nil, errChangedOutsideSync
	}
	// That body is no sync of the file the hash names, such as a read sent back edited, so
	// the hash is not kept on content it does not describe.
	if config.SyncHash == existing.SyncHash {
		config.SyncHash = ""
	}
	config.ID = existing.ID
	config.CreatedAt = existing.CreatedAt
	// A checked sync is written only over the config it was checked against: a write that
	// lands in between is one the check never saw, so the sync is refused as it would be after.
	if request.Body.CheckChanges {
		err = s.store.RouterConfigs.UpdateIfUnchanged(ctx, &config, existing.UpdatedAt)
	} else {
		err = s.store.RouterConfigs.Update(ctx, &config)
	}
	if errors.Is(err, store.ErrStaleRouterConfig) {
		return nil, errChangedOutsideSync
	}
	if err != nil {
		return nil, storeFailure(err, errRouterNameTaken)
	}
	stored := toRouterConfig(config)
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditRouterConfig, ResourceID: config.ID, ResourceName: config.Name,
		Action: store.AuditUpdated, Changes: auditDiff(toRouterConfig(existing), stored),
	})
	return &updateRouterConfigResponse{Body: stored}, nil
}

// deleteRouterConfig stops a router config being usable.
func (s *Server) deleteRouterConfig(ctx context.Context, request *deleteRouterConfigRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoRouterConfigs
	}

	// Read before it goes, so the entry recording the deletion can say what was deleted.
	existing, err := s.store.RouterConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoRouterConfig, routerConfigNotFound(request.Id))
	}
	if err := s.store.RouterConfigs.Delete(ctx, customerID, request.Id); err != nil {
		return nil, unknownOr(err, store.ErrNoRouterConfig, routerConfigNotFound(request.Id))
	}
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditRouterConfig, ResourceID: existing.ID, ResourceName: existing.Name,
		Action: store.AuditDeleted, Changes: auditDiff(toRouterConfig(existing), nil),
	})
	return nil, nil
}

// routerConfigComplaint reports what is wrong with a router config, if anything. The
// keyterms are checked here rather than left to the request that uses the config, because
// a config nothing can be routed under is worth hearing about while it is being written
// and not once a socket is open.
func (s *Server) routerConfigComplaint(request RouterConfigRequest) (string, bool) {
	if strings.TrimSpace(request.Name) == "" {
		return "name must not be empty", false
	}
	if request.Stt != nil && request.Stt.Keyterms != nil && len(*request.Stt.Keyterms) > stt.MaxKeyterms {
		return fmt.Sprintf("stt.keyterms must have %d items or fewer", stt.MaxKeyterms), false
	}
	// Routing refuses a priority list that is too long, so a config holding one would fail every request.
	for _, block := range []struct {
		name      string
		providers []string
	}{
		{"stt", toSTTOptions(request.Stt).Providers},
		{"tts", toTTSOptions(request.Tts).Providers},
		{"sts", toSTSOptions(request.Sts).Providers},
		{"llm", toLLMOptions(request.Llm).Providers},
		{"search", toSearchOptions(request.Search).Providers},
	} {
		if err := routing.CheckPriorityList(block.providers); err != nil {
			return block.name + "." + err.Error(), false
		}
	}

	held := toSTTOptions(request.Stt)
	if err := held.Validate(); err != nil {
		return err.Error(), false
	}
	if message, ok := s.sttComplaint(held); !ok {
		return message, false
	}

	voice := toTTSOptions(request.Tts)
	if err := voice.Validate(); err != nil {
		return err.Error(), false
	}
	if message, ok := s.ttsComplaint(voice); !ok {
		return message, false
	}

	conversation := toSTSOptions(request.Sts)
	if err := conversation.Validate(); err != nil {
		return err.Error(), false
	}
	// A config decides where a conversation goes, not what is said in it. The agent
	// holding it has instructions of its own and sends them when it opens the session,
	// which is the only moment they are known.
	if conversation.Instructions != "" {
		return "sts.instructions must be empty", false
	}
	if message, ok := s.stsComplaint(conversation); !ok {
		return message, false
	}
	answering := toLLMOptions(request.Llm)
	if err := answering.Validate(); err != nil {
		return err.Error(), false
	}
	if message, ok := s.chainComplaint(routing.LLM, answering.Providers); !ok {
		return message, false
	}
	if router, ok := s.routerFor(Modality(routing.LLM)); ok && !router.Config().Meets(answering.DataPolicy) {
		return "no model of this deployment meets llm.data_policy", false
	}
	if message, ok := s.chainComplaint(routing.Search, toSearchOptions(request.Search).Providers); !ok {
		return message, false
	}
	return "", true
}

// unavailableTarget is the complaint about a target that is not available in this deployment.
func unavailableTarget(target string) string {
	return fmt.Sprintf("the provider, model or shortcut %q is not available in this deployment", quote.Value(target))
}

// chainComplaint is the priority list half of sttComplaint, for the modalities whose
// configs hold nothing else only their router can check.
func (s *Server) chainComplaint(modality routing.Modality, providers []string) (string, bool) {
	routed, ok := s.routerFor(Modality(modality))
	if !ok {
		return "", true
	}
	config := routed.Config()
	for _, target := range providers {
		if _, own := routing.CustomName(target); own && modality == routing.LLM {
			continue
		}
		if !config.Names(target) {
			return unavailableTarget(target), false
		}
	}
	return "", true
}

// sttComplaint reports what this deployment could never route, which is the half of a
// config's validity that only the router knows.
//
// The same reasoning as the keyterm limit, one step further: a config naming a provider
// this build has never heard of, or a data policy none of its models meet, would fail
// every request made under it. Saying so once, while it is being written, beats saying it
// on every call afterwards.
func (s *Server) sttComplaint(held options.STT) (string, bool) {
	speech, ok := s.routerFor(Modality(routing.STT))
	if !ok {
		return "", true
	}
	config := speech.Config()

	for _, target := range held.Providers {
		if !config.Names(target) {
			return unavailableTarget(target), false
		}
	}
	if !config.Meets(held.DataPolicy) {
		return "no speech-to-text provider of this deployment meets stt.data_policy", false
	}
	if !config.Expresses(held.Terms()) {
		return "no speech-to-text provider of this deployment supports all the options in stt", false
	}
	// An overwrite for a vendor that does not exist is a typo, and the alternative to
	// reporting it is a setting that was stored, sent nowhere and never mentioned again.
	// Being a candidate for one particular request is not asked: which provider a call
	// lands on is the router's business, and a config that prepares for several is doing
	// the right thing.
	for vendor := range held.Overwrites {
		if !config.Declares(vendor) {
			return fmt.Sprintf("the provider %q in stt.overwrites does not exist in this deployment", quote.Value(vendor)), false
		}
	}
	return "", true
}

// ttsComplaint is sttComplaint for the voice half, asked of the voice router's own config.
func (s *Server) ttsComplaint(held options.TTS) (string, bool) {
	voice, ok := s.routerFor(Modality(routing.TTS))
	if !ok {
		return "", true
	}
	config := voice.Config()

	for _, target := range held.Providers {
		if !config.Names(target) {
			return unavailableTarget(target), false
		}
	}
	if !config.Meets(held.DataPolicy) {
		return "no voice of this deployment meets tts.data_policy", false
	}
	if !config.Expresses(held.Terms()) {
		return "no voice of this deployment supports all the options in tts", false
	}
	for vendor := range held.Overwrites {
		if !config.Declares(vendor) {
			return fmt.Sprintf("the provider %q in tts.overwrites has no voice in this deployment", quote.Value(vendor)), false
		}
	}
	return "", true
}

// stsComplaint is sttComplaint for the speech-to-speech half, asked of that router's own
// config. Frames are checked here too: a config that says it will send them and names no
// model that sees would fail every request made under it.
func (s *Server) stsComplaint(held options.STS) (string, bool) {
	conversing, ok := s.routerFor(Modality(routing.STS))
	if !ok {
		return "", true
	}
	config := conversing.Config()

	for _, target := range held.Providers {
		if !config.Names(target) {
			return unavailableTarget(target), false
		}
	}
	if !config.Meets(held.DataPolicy) {
		return "no speech-to-speech model of this deployment meets sts.data_policy", false
	}
	if !config.Expresses(held.Terms()) {
		return "no speech-to-speech model of this deployment supports all the options in sts", false
	}
	if modalities := held.InputModalities(); len(modalities) > 0 && !slices.ContainsFunc(config.Providers, func(provider routing.ProviderConfig) bool {
		return provider.Sees(modalities)
	}) {
		return "no speech-to-speech model of this deployment can receive images", false
	}
	for vendor := range held.Overwrites {
		if !config.Declares(vendor) {
			return fmt.Sprintf("the provider %q in sts.overwrites has no speech-to-speech model in this deployment", quote.Value(vendor)), false
		}
	}
	return "", true
}

// storedRouterConfig turns a request into a row. The customer comes from the trusted
// header rather than the body, the same way an agent config's does.
func storedRouterConfig(request RouterConfigRequest, customerID string) store.RouterConfig {
	config := store.RouterConfig{
		CustomerID: customerID,
		Name:       strings.TrimSpace(request.Name),
		STT:        toSTTOptions(request.Stt),
		TTS:        toTTSOptions(request.Tts),
		LLM:        toLLMOptions(request.Llm),
		STS:        toSTSOptions(request.Sts),
		Search:     toSearchOptions(request.Search),
		SyncHash:   request.SyncHash,
	}
	config.STT.Keyterms = stt.CleanKeyterms(config.STT.Keyterms)
	return config
}

// toRouterConfig renders a config for the wire.
func toRouterConfig(config store.RouterConfig) RouterConfig {
	rendered := RouterConfig{
		Id:        config.ID,
		Name:      config.Name,
		Stt:       sttOptionsFor(config.STT),
		Tts:       ttsOptionsFor(config.TTS),
		Llm:       llmOptionsFor(config.LLM),
		Sts:       stsOptionsFor(config.STS),
		Search:    searchOptionsFor(config.Search),
		SyncHash:  config.SyncHash,
		CreatedAt: config.CreatedAt,
		UpdatedAt: config.UpdatedAt,
	}
	return rendered
}

// routerOptions reads a stored config, if one was named, and writes the per-call options
// over it. Everything a config holds is a default; a keyword on the call overrides that
// one field of it.
//
// A config nobody can find is an error rather than an empty default: a caller that named
// one meant it, and transcribing at whatever the fallback happens to be is not what they
// asked for. It is found by id first and by name second, so a caller can say either.
func (s *Server) routerOptions(ctx context.Context, customerID, configID string) (store.RouterConfig, error) {
	if configID == "" {
		return store.RouterConfig{}, nil
	}
	if s.store == nil {
		return store.RouterConfig{}, errNoRouterConfigs
	}

	config, err := s.findRouterConfig(ctx, customerID, configID)
	if errors.Is(err, store.ErrNoRouterConfig) {
		return store.RouterConfig{}, notFound(fmt.Sprintf("the router config with the ID or name %q does not exist", quote.Value(configID)))
	}
	if err != nil {
		return store.RouterConfig{}, err
	}
	return config, nil
}

// findRouterConfig is the customer's router config with the ID idOrName, or else with that
// name, and store.ErrNoRouterConfig when it holds neither.
func (s *Server) findRouterConfig(ctx context.Context, customerID, idOrName string) (store.RouterConfig, error) {
	return routerConfigByIDOrName(
		func() (store.RouterConfig, error) { return s.store.RouterConfigs.Get(ctx, customerID, idOrName) },
		func() (store.RouterConfig, error) { return s.store.RouterConfigs.GetByName(ctx, customerID, idOrName) },
	)
}

// routerConfigByIDOrName is what byID finds, or else what byName finds. A read by ID that
// failed is not taken for a miss: the name is still asked, since a caller usually names its
// config and a read by name is cached, and if the name finds nothing either the failed read
// is the answer rather than store.ErrNoRouterConfig.
func routerConfigByIDOrName(byID, byName func() (store.RouterConfig, error)) (store.RouterConfig, error) {
	config, err := byID()
	if err == nil {
		return config, nil
	}
	named, nameErr := byName()
	switch {
	case nameErr == nil:
		return named, nil
	case errors.Is(err, store.ErrNoRouterConfig):
		return store.RouterConfig{}, nameErr
	}
	return store.RouterConfig{}, err
}

// tagsSent are the labels a request is billed with, which are the caller's own and
// nobody else's: a router config says where to route, not who to bill.
func tagsSent(sent *map[string]string) routing.Tags {
	tags := routing.Tags{}
	if sent != nil {
		for key, value := range *sent {
			tags[key] = value
		}
	}
	return tags
}

// These are what a block that names no target falls back to, which is what a session with
// nothing configured falls back to.
const (
	sttDefaultTarget = "en-low-latency"
	ttsDefaultTarget = "en-low-latency"
	llmDefaultTarget = "llm-fast"
	stsDefaultTarget = "sts-fast"
)

// targeted returns the options with a target filled in, since routing has to be told
// where to go and a caller that said nothing meant the usual place.
func targeted(held options.STT) options.STT {
	if held.Target == "" {
		held.Target = sttDefaultTarget
	}
	return held
}

// recordedTarget is where a job with no target of its own goes: the recorded aliases,
// which are the batch models rather than the live ones. A recording streamed at a socket
// would cost more and transcribe worse, so a caller who only said "transcribe this file"
// is not sent there.
func recordedTarget(languages []string) string {
	if routing.Spoken(languages) {
		return "multilingual-recorded"
	}
	return "en-recorded"
}

// registerRouterconfigs declares the operations served in routerconfigs.go.
func (s *Server) registerRouterconfigs(route *apirouting.Router) {
	route.Get("/router/configs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listRouterConfigs",
		Summary:     "List the router configs",
		Description: "Lists your router configs. A router config contains the routing options of each modality: " +
			"speech-to-text, text-to-speech, speech-to-speech, LLM and search. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "Your router configs. The newest config is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listRouterConfigs))
	route.Post("/router/configs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createRouterConfig",
		Summary:     "Create a router config",
		Description: "Creates a router config. A modality with no target uses the default routing of the router. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The new router config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusConflict},
	}, s.createRouterConfig))
	route.Get("/router/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getRouterConfig",
		Summary:     "Get a router config",
		Description: "Returns the router config. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The router config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getRouterConfig))
	route.Put("/router/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateRouterConfig",
		Summary:     "Update a router config",
		Description: "Replaces the router config with the body. The change does not apply to sockets that are open now. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated router config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.updateRouterConfig))
	route.Delete("/router/configs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteRouterConfig",
		Summary:     "Delete a router config",
		Description: "Deletes the router config. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The router config is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteRouterConfig))
}

type listRouterConfigsRequest struct{}

type listRouterConfigsResponse struct {
	Body []RouterConfig `nullable:"false"`
}

type createRouterConfigRequest struct {
	Body RouterConfigRequest
}

type createRouterConfigResponse struct {
	Body RouterConfig
}

type getRouterConfigRequest struct {
	Id string `path:"id" doc:"The ID of the router config."`
}

type getRouterConfigResponse struct {
	Body RouterConfig
}

type updateRouterConfigRequest struct {
	Id   string `path:"id" doc:"The ID of the router config."`
	Body RouterConfigRequest
}

type updateRouterConfigResponse struct {
	Body RouterConfig
}

type deleteRouterConfigRequest struct {
	Id string `path:"id" doc:"The ID of the router config."`
}

// RouterConfigRequest is the RouterConfigRequest schema.
type RouterConfigRequest struct {
	Llm    *LlmOptions    `json:"llm,omitempty"`
	Name   string         `json:"name" doc:"The name of the router config. It must be unique among your router configs."`
	Search *SearchOptions `json:"search,omitempty"`
	Sts    *StsOptions    `json:"sts,omitempty"`
	Stt    *SttOptions    `json:"stt,omitempty"`
	Tts    *TtsOptions    `json:"tts,omitempty"`
	// The limits on a sync hash are CustomConnectorRequest's.
	SyncHash     string `json:"sync_hash,omitempty" maxLength:"128" pattern:"^[!-~]*$" patternDescription:"printable ASCII without a space" doc:"The hash of the file that a sync wrote to this config. If you do not set it, the router clears the stored hash. A replace with the stored hash and the same content changes nothing."`
	CheckChanges bool   `json:"check_changes,omitempty" doc:"If true, a replace fails with a 409 unsynced_changes when the config has no sync_hash and its content is different from the body. Use it for a sync that must not write over a change from outside the sync, for example from the dashboard."`
}
