package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/shardmap"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// AppSettings is what the router does for the calling app, as far as the app can see it.
type AppSettings struct {
	Stream        StreamSettings `json:"stream"`
	RoutingPolicy RoutingPolicy  `json:"routing_policy" doc:"The regions where the router can place the work of the app. If the value is closest or us_east, the routing_policy of an agent config overrides it. Defaults to closest."`
}

// UpdateAppSettings is what the calling app changes of its settings. A field left out stays.
type UpdateAppSettings struct {
	RoutingPolicy *RoutingPolicy `json:"routing_policy,omitempty" doc:"The regions where the router can place the work of the app. If the value is closest or us_east, the routing_policy of an agent config overrides it. With an empty value, the policy is closest. If you do not set it, the stored value does not change."`
}

// RoutingPolicy is which regions an app's or an agent's work may be placed in (shardmap.Policy).
type RoutingPolicy string

func (RoutingPolicy) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "RoutingPolicy", "The regions where the router can place work. With closest or us_east, "+
		"the router places the work in the region that receives the request. With us_only, eu_only or canada_only, "+
		"the router keeps the work in that geography. It refuses a request that a region outside the geography receives. "+
		"With an empty value, an agent config uses the policy of the app, and the app uses closest.", "",
		string(shardmap.PolicyClosest), string(shardmap.PolicyUSEast), string(shardmap.PolicyUSOnly), string(shardmap.PolicyEUOnly), string(shardmap.PolicyCanadaOnly))
	// Named, so the Go SDK's constants are not a bare Empty and Closest.
	registry.Map()["RoutingPolicy"].Extensions = map[string]any{"x-enum-varnames": []string{"RoutingPolicyUnset",
		"RoutingPolicyClosest", "RoutingPolicyUSEast", "RoutingPolicyUSOnly", "RoutingPolicyEUOnly", "RoutingPolicyCanadaOnly"}}
	return ref
}

func (*AppSettings) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The settings of the router for the calling app. They never contain a secret."
	return schema
}

// StreamSettings is which Stream app the router writes the app's conversations and calls
// into, and whether that app holds what they need.
type StreamSettings struct {
	Tenancy     StreamTenancy    `json:"tenancy"`
	WritesInto  StreamWritesInto `json:"writes_into"`
	ChannelType StreamTypeState  `json:"channel_type" doc:"The state of the agent channel type in the Stream app. The router stores conversations in channels of this type. With unsafe, its grants let a user other than the app backend create, change or join a conversation channel, or read a channel that the user is not a member of."`
	CallType    StreamTypeState  `json:"call_type" doc:"The state of the agent call type in the Stream app, for calls. Stream reports no grants for it, so it is present, missing or unknown."`
	CheckedAt   *time.Time       `json:"checked_at,omitempty" doc:"The time of the last check with Stream. It is absent if the check failed, and then the types are unknown. The router uses the result of a check for one minute."`

	StreamAppID *int64 `json:"stream_app_id,omitempty" doc:"The ID of the calling app's own Stream app, in app mode, if the router writes its work there."`
}

func (*StreamSettings) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The Stream app where the router writes the conversations, transcripts, calls and phone " +
		"lines of the calling app, and the state of the types that they need."
	return schema
}

// StreamTenancy is whose Stream app the router acts in.
type StreamTenancy string

func (StreamTenancy) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "StreamTenancy", "The owner of the Stream app that the router uses. With "+
		"deployment, the router uses its own Stream app for all apps. With app, the router uses each "+
		"app's own Stream app.",
		config.TenancyDeployment, config.TenancyApp)
}

// StreamWritesInto is which Stream app the calling app's work is written into.
type StreamWritesInto string

const (
	WritesIntoThisApp       StreamWritesInto = "this_app"
	WritesIntoDeploymentApp StreamWritesInto = "deployment_app"
	WritesIntoNowhere       StreamWritesInto = "nowhere"
)

func (StreamWritesInto) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "StreamWritesInto", "The Stream app where the router writes the work of the "+
		"calling app. With this_app, it is the app's own Stream app. With deployment_app, it is the Stream "+
		"app of the router, shared with all apps that have no Stream app of their own. With nowhere, the router "+
		"has no Stream app that it can use for the app, so it stores no conversations and cannot make calls.",
		string(WritesIntoThisApp), string(WritesIntoDeploymentApp), string(WritesIntoNowhere))
}

// StreamTypeState is whether a Stream app holds a type the router needs.
type StreamTypeState string

func (StreamTypeState) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "StreamTypeState", "The state of a type that the router needs in a Stream "+
		"app. With present, the type exists. With missing, the type does not exist. With unsafe, the grants "+
		"of the type are not safe. With unknown, the router could not get the state from Stream.",
		string(streamapp.TypePresent), string(streamapp.TypeMissing),
		string(streamapp.TypeUnsafe), string(streamapp.TypeUnknown))
}

type appSettingsResponse struct {
	Body AppSettings
}

type updateAppSettingsRequest struct {
	Body UpdateAppSettings
}

func (s *Server) registerSettings(route *apirouting.Router) {
	route.Get("/settings/app", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getAppSettings",
		Summary:     "Get the app settings",
		Description: "Gets the Stream app where the router writes the conversations and calls of the calling app. " +
			"It also gets the state of the agent channel type and the call type in that Stream app. The router sends a request to Stream at most once a minute. " +
			"It also gets the regions where the router can place the work of the app. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The app settings"}},
		Errors:    []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.getAppSettings))
	route.Patch("/settings/app", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateAppSettings",
		Summary:     "Update the app settings",
		Description: "Changes only the fields that you set, and returns the updated settings. Work that the router " +
			"placed before does not move. After a change to us_only, eu_only or canada_only, the sessions of the app " +
			"cannot reach a dispatch worker that is connected outside the geography. When the worker connects " +
			"again, the router places it in the geography. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The app settings"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusServiceUnavailable},
	}, s.updateAppSettings))
}

// updateAppSettings writes what the calling app changed of its settings.
func (s *Server) updateAppSettings(ctx context.Context, request *updateAppSettingsRequest) (*appSettingsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConfigs
	}
	if refusal, ok := s.residencyRefusal(request.Body.RoutingPolicy); !ok {
		return nil, refusal
	}
	if request.Body.RoutingPolicy != nil {
		err := s.store.Apps.SetRoutingPolicy(ctx, customerID, shardmap.Policy(*request.Body.RoutingPolicy))
		if errors.Is(err, store.ErrNoApp) {
			return nil, appNotFound(customerID)
		}
		if err != nil {
			return nil, err
		}
	}
	return s.getAppSettings(ctx, nil)
}

// residencyRefusal refuses a routing policy that keeps work in a geography where this deployment has
// no shard, since no shard could serve that work. An unsharded deployment allows every policy.
func (s *Server) residencyRefusal(policy *RoutingPolicy) (APIError, bool) {
	if policy == nil {
		return APIError{}, true
	}
	if allowed := s.shards.Allowed(shardmap.Policy(*policy)); allowed == nil || len(allowed) > 0 {
		return APIError{}, true
	}
	message := fmt.Sprintf("this deployment has no region in %s, where the routing_policy %q keeps the work: %s",
		geographyName(shardmap.Policy(*policy).Residency()), *policy, chooseAnotherPolicy)
	return bodyFieldRefusal(routingPolicyField, message, string(*policy)), false
}

// geographyName is the place a caller reads for a geography key of shardmap.
func geographyName(geography string) string {
	switch geography {
	case shardmap.GeographyUS:
		return "the US"
	case shardmap.GeographyEU:
		return "the EU"
	case shardmap.GeographyCanada:
		return "Canada"
	}
	return geography
}

// getAppSettings reports which Stream app the calling app's work goes into, and whether it
// is ready for it. A failure to reach Stream is reported, not answered with: the settings
// are worth reading most when Stream is the trouble.
func (s *Server) getAppSettings(ctx context.Context, _ *struct{}) (*appSettingsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	policy := shardmap.PolicyClosest
	if s.store != nil {
		stored, err := s.store.Apps.GetSettings(ctx, customerID)
		if err != nil {
			return nil, err
		}
		policy = shardmap.Effective(stored.RoutingPolicy, "")
	}
	settings := StreamSettings{
		Tenancy:     s.tenancy(),
		WritesInto:  WritesIntoNowhere,
		ChannelType: StreamTypeState(streamapp.TypeUnknown),
		CallType:    StreamTypeState(streamapp.TypeUnknown),
	}
	bound, found, err := s.streamFor(ctx, customerID)
	if errors.Is(err, streamapp.ErrStreamAppDisconnected) || (err == nil && !found) {
		return &appSettingsResponse{Body: AppSettings{Stream: settings, RoutingPolicy: RoutingPolicy(policy)}}, nil
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return nil, streamWaiting()
	}
	if err != nil {
		return nil, unavailable("the router cannot read the Stream app of this app now: try again later")
	}
	settings.WritesInto = s.writesInto(customerID, bound.Identity)
	if s.stream.PerApp() && settings.WritesInto == WritesIntoThisApp {
		settings.StreamAppID = &bound.Identity.StreamApp
	}
	if readiness, err := s.stream.Readiness(ctx, bound); err == nil {
		settings.ChannelType = StreamTypeState(readiness.ChannelType)
		settings.CallType = StreamTypeState(readiness.CallType)
		settings.CheckedAt = &readiness.CheckedAt
	} else {
		s.logger.Warn("stream: could not read what an app holds", "customer_id", customerID, "error", err)
	}
	return &appSettingsResponse{Body: AppSettings{Stream: settings, RoutingPolicy: RoutingPolicy(policy)}}, nil
}

// writesInto names the app an identity acts in, as the calling app should read it. The
// router's own app is the caller's own only when the caller is that app; to anybody else
// it is shared, and which app it is is not theirs to know.
func (s *Server) writesInto(customerID string, identity streamapp.Identity) StreamWritesInto {
	deployment := s.stream.DeploymentApp()
	if identity.StreamApp != 0 && identity.StreamApp != deployment {
		return WritesIntoThisApp
	}
	if deployment != 0 && customerID == streamapp.CustomerOf(deployment) {
		return WritesIntoThisApp
	}
	return WritesIntoDeploymentApp
}

// tenancy is whose Stream app the router acts in.
func (s *Server) tenancy() StreamTenancy {
	if s.stream != nil && s.stream.PerApp() {
		return config.TenancyApp
	}
	return config.TenancyDeployment
}
