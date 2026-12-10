package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// The codes the limits operations answer beside the shared ones.
const (
	codeLimitAboveParent = errcode.LimitAboveParent
	codeLimitExists      = errcode.LimitExists
	codeNoLimit          = errcode.NoLimit
	codeUseTeam          = errcode.UseTeam
)

var (
	errNoLimits           = notConfigured("spend_limits", "this deployment cannot use spend limits")
	errManageOrganization = invalidRequest("organization_id must not be empty")
	// errLimitsManaged is the one answer to every limits operation of an app with sharedID, so it
	// says nothing of any limit or organization.
	errLimitsManaged = forbidden("only Stream support can manage the spend limits of this app")
)

// limitNotFound is the error for a limit that does not exist or is of another organization.
func limitNotFound(id int64) APIError {
	return notFound(fmt.Sprintf("the spend limit with ID %q does not exist", strconv.FormatInt(id, 10)))
}

// appNotFound returns the same error for an app of another organization and for an app that
// does not exist. The error does not show the owner of the app.
func appNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the app with ID %q does not exist", quote.Value(id)))
}

// What a limit's ids may hold. A key is never an origin (hook:chat), which holds a ':'. A user
// id is held to Stream Chat's rule for user ids: 1 to 255 bytes of ASCII letters, digits, @, _,
// ., - and space.
var (
	limitKeyID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	limitUserID = regexp.MustCompile(`^[@\w .-]{1,255}$`)
)

// LimitSubject is what a limit is on: whose spend it counts.
type LimitSubject string

const (
	LimitSubjectOrganization LimitSubject = "organization"
	LimitSubjectApp          LimitSubject = "app"
	LimitSubjectAPIKey       LimitSubject = "api_key"
	LimitSubjectUser         LimitSubject = "user"
	LimitSubjectCategory     LimitSubject = "category"
	LimitSubjectAppCategory  LimitSubject = "app_category"
	LimitSubjectTeam         LimitSubject = "team"
	LimitSubjectAppTeam      LimitSubject = "app_team"
)

// namedConstants names an enum's constants in the generated clients: two enums sharing a value
// make oapi-codegen prefix both, renaming constants callers already use (as ConnectionOwnerType
// explains).
func namedConstants(registry huma.Registry, enum string, ref *huma.Schema) *huma.Schema {
	schema := registry.Map()[enum]
	names := make([]any, len(schema.Enum))
	for i, value := range schema.Enum {
		words := strings.Split(value.(string), "_")
		for j, word := range words {
			words[j] = strings.ToUpper(word[:1]) + word[1:]
		}
		names[i] = enum + strings.Join(words, "")
	}
	schema.Extensions = map[string]any{"x-enum-varnames": names}
	return ref
}

func (LimitSubject) Schema(registry huma.Registry) *huma.Schema {
	return namedConstants(registry, "LimitSubject", namedEnum(registry, "LimitSubject",
		"The subject of a limit: the spend that the limit counts. With organization, it is the spend of the "+
			"organization. With app, it is the spend of one app. With api_key, it is the spend of a key. With user, "+
			"it is the spend of an end user of an app. With category, it is the spend of a usage category in the "+
			"organization. With app_category, it is the spend of a usage category in one app. With team, it is the "+
			"spend of a team in the organization. With app_team, it is the spend of a team in one app. The token "+
			"of a user contains the team.",
		string(LimitSubjectOrganization), string(LimitSubjectApp), string(LimitSubjectAPIKey), string(LimitSubjectUser),
		string(LimitSubjectCategory), string(LimitSubjectAppCategory), string(LimitSubjectTeam), string(LimitSubjectAppTeam)))
}

// LimitLevel is whose ids a limit names.
type LimitLevel string

func (LimitLevel) Schema(registry huma.Registry) *huma.Schema {
	return namedConstants(registry, "LimitLevel", namedEnum(registry, "LimitLevel",
		"The level of the IDs of a limit. With organization, a limit on api_key or user is a default for each "+
			"key or user of the organization. With app, a limit on api_key or user is a default for each key or "+
			"user of the app. For a default, the router counts the spend of each key or user separately. With "+
			"api_key, the limit is for one key. With user, the limit is for one user. The most specific level "+
			"applies. The subjects organization, category and team have only the level organization. The "+
			"subjects app, app_category and app_team have only the level app.",
		string(store.LevelOrganization), string(store.LevelApp), string(store.LevelAPIKey), string(store.LevelUser)))
}

// LimitInterval is the window a limit counts over.
type LimitInterval string

func (LimitInterval) Schema(registry huma.Registry) *huma.Schema {
	return namedConstants(registry, "LimitInterval", namedEnum(registry, "LimitInterval",
		"The window of a limit, in UTC. With daily, it is the day. With weekly, it is the week from Monday. "+
			"With biweekly, it is 14 days, counted from Monday 2024-01-01. With monthly, it is the calendar month.",
		string(usage.Daily), string(usage.Weekly), string(usage.Biweekly), string(usage.Monthly)))
}

// Limit is one of the organization's spend limits.
type Limit struct {
	Id                   int64         `json:"id"`
	Subject              LimitSubject  `json:"subject"`
	Level                LimitLevel    `json:"level"`
	AppId                string        `json:"app_id,omitempty" doc:"The ID of the app, for a limit at the level app, api_key or user, and for a limit on app_category or app_team."`
	ApiKey               string        `json:"api_key,omitempty" doc:"The key, for a limit at the level api_key."`
	UserId               string        `json:"user_id,omitempty" doc:"The ID of the end user, for a limit at the level user."`
	Team                 string        `json:"team,omitempty" doc:"The team, for a limit on team or app_team."`
	Category             string        `json:"category,omitempty" doc:"The usage category, for a limit on category or app_category."`
	Interval             LimitInterval `json:"interval"`
	LimitMicros          int64         `json:"limit_micros" doc:"The maximum spend of the subject in each window, in millionths of a dollar."`
	EffectiveLimitMicros int64         `json:"effective_limit_micros" doc:"The lowest of limit_micros and the limits in the same interval of all subjects that contain this subject."`
	Note                 string        `json:"note,omitempty"`
	UpdatedBy            string        `json:"updated_by" doc:"The actor of the last change, as in the audit log."`
	CreatedAt            time.Time     `json:"created_at"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

func (*Limit) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A spend limit: the maximum spend of one subject in each window of its interval. " +
		"The limits of all subjects that contain a subject also apply to it. If a subject has no room under a " +
		"limit and no live grant, the router refuses its billable work with a 402 spend_limit_reached. For an " +
		"end user, it is a 429 user_limit_reached with Retry-After."
	return schema
}

// LimitTarget names the subject a write is about.
type LimitTarget struct {
	Subject  LimitSubject `json:"subject"`
	AppId    string       `json:"app_id,omitempty" maxLength:"255" doc:"The ID of the app. It is required at the level app, api_key or user, and for subject app_category or app_team."`
	ApiKey   string       `json:"api_key,omitempty" maxLength:"128" doc:"The key. It must have 1 to 128 characters of A-Z, a-z, 0-9, _ and -."`
	UserId   string       `json:"user_id,omitempty" maxLength:"255" doc:"The ID of the end user, from the tokens of the app. It must have 1 to 255 characters of A-Z, a-z, 0-9, @, _, ., - and space, as a Stream Chat user ID."`
	Team     string       `json:"team,omitempty" maxLength:"59" doc:"The team, for subject team or app_team. It must have 1 to 59 characters of A-Z, a-z, 0-9, \"_\", \".\" and \"-\"."`
	Category string       `json:"category,omitempty" maxLength:"64" doc:"The usage category, for subject category or app_category. It must have 1 to 64 characters of A-Z, a-z, 0-9, \"_\", \".\", \":\" and \"-\". It must not start with \"team:\". For a team, use subject team or app_team."`
}

// LimitInput is a limit to create.
type LimitInput struct {
	LimitTarget
	Level       LimitLevel    `json:"level,omitempty" doc:"The level of the limit. By default, it is the level of the most specific ID that you set: api_key or user, then app for app_id, then organization."`
	Interval    LimitInterval `json:"interval"`
	LimitMicros int64         `json:"limit_micros" minimum:"0" maximum:"1000000000000000" doc:"The maximum spend of the subject in each window, in millionths of a dollar. With 0, the router refuses all billable requests of the subject."`
	Note        string        `json:"note,omitempty" maxLength:"500"`
}

// closed refuses a field the schema does not define, so a limit is never written from a field
// a caller thought meant something.
func closed(schema *huma.Schema, description string) *huma.Schema {
	schema.Description = description
	schema.AdditionalProperties = false
	return schema
}

func (*LimitInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "A spend limit to create. The request must not have unknown fields.")
}

// ManageLimitInput is a limit staff create for an organization.
type ManageLimitInput struct {
	LimitInput
	OrganizationId string `json:"organization_id" minLength:"1" maxLength:"255" doc:"The ID of the organization of the limit."`
}

func (*ManageLimitInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "A spend limit that Stream staff create for an organization. The organization changes it with the same operations as for its own limits.")
}

// LimitChange is what an update changes: the amount and the note. What a limit is on never
// changes; delete it and create another.
type LimitChange struct {
	LimitMicros *int64  `json:"limit_micros,omitempty" minimum:"0" maximum:"1000000000000000"`
	Note        *string `json:"note,omitempty" maxLength:"500"`
}

func (*LimitChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "The changes to a spend limit: the amount and the note. If you do not set a field, its stored value does not change.")
}

// LimitPage is one page of limits, by id.
type LimitPage struct {
	Items      []Limit `json:"items"`
	HasMore    bool    `json:"has_more"`
	NextCursor *string `json:"next_cursor,omitempty"`
}

// limitPosition is where a page of limits ends.
type limitPosition struct {
	ID int64 `json:"id"`
}

// LimitInForce is the limit a subject has in one interval.
type LimitInForce struct {
	Id                   int64      `json:"id"`
	Level                LimitLevel `json:"level"`
	LimitMicros          int64      `json:"limit_micros"`
	EffectiveLimitMicros int64      `json:"effective_limit_micros"`
}

// LimitWindow is one subject's current window of one interval.
type LimitWindow struct {
	Interval       LimitInterval `json:"interval"`
	WindowStart    time.Time     `json:"window_start"`
	WindowEnd      time.Time     `json:"window_end"`
	SpentMicros    int64         `json:"spent_micros" doc:"The spend of the subject in the window, from the usage records."`
	Limit          *LimitInForce `json:"limit,omitempty" doc:"The limit that applies. It is absent if the subject has no limit in this interval."`
	BaselineMicros int64         `json:"baseline_micros" doc:"The spend of the subject in the window at the last reset. The limit counts only the spend above this value."`
	RoomMicros     *int64        `json:"room_micros,omitempty" doc:"The remaining amount that the subject can spend under its own limit in the window: the limit, less the spend above the baseline. It is absent if there is no limit."`
	OnGrant        bool          `json:"on_grant" doc:"If true, the limit is spent and the router admits the work of the subject on one of its grants."`
}

// SpendHardLimitWindow is the operator's limit on the organization in one window.
type SpendHardLimitWindow struct {
	LimitMicros int64     `json:"limit_micros"`
	SpentMicros int64     `json:"spent_micros" doc:"The spend of the organization in the window, from the usage records."`
	RoomMicros  int64     `json:"room_micros" doc:"The remaining amount that the organization can spend in the window: the limit, less the spend and the amount reserved for work in progress."`
	WindowEnd   time.Time `json:"window_end"`
}

// SpendHardLimitUsage is the operator's spend hard limit on the organization.
type SpendHardLimitUsage struct {
	Daily   *SpendHardLimitWindow `json:"daily,omitempty"`
	Monthly *SpendHardLimitWindow `json:"monthly,omitempty"`
}

func (*SpendHardLimitUsage) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The maximum spend of the organization in the UTC day and in the calendar month. " +
		"It applies in addition to the credit and the limits of the organization. Only Stream sets it. " +
		"An absent interval has no limit."
	return schema
}

// SubjectUsage is what one subject spent in its current windows, against its limits.
type SubjectUsage struct {
	Subject        LimitSubject         `json:"subject"`
	AppId          string               `json:"app_id,omitempty"`
	ApiKey         string               `json:"api_key,omitempty"`
	UserId         string               `json:"user_id,omitempty"`
	Team           string               `json:"team,omitempty"`
	Category       string               `json:"category,omitempty"`
	Windows        []LimitWindow        `json:"windows" doc:"The current window of each interval, daily first."`
	Grants         []LimitGrant         `json:"grants" doc:"The live grants of the subject. When one of its limits is spent, the router admits its work on a grant."`
	SpendHardLimit *SpendHardLimitUsage `json:"spend_hard_limit,omitempty"`
}

// LimitResetInput resets a subject's spend for its limits.
type LimitResetInput struct {
	LimitTarget
	Intervals []LimitInterval `json:"intervals,omitempty" maxItems:"4" doc:"The intervals of the windows to reset. By default, the router resets all intervals."`
	Reason    string          `json:"reason" minLength:"1" maxLength:"500"`
}

func (*LimitResetInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "A reset of the spend of one subject for its limits, in the current windows of the intervals.")
}

// ManageLimitResetInput is a reset staff make for an organization.
type ManageLimitResetInput struct {
	LimitResetInput
	OrganizationId string `json:"organization_id" minLength:"1" maxLength:"255"`
}

func (*ManageLimitResetInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	return closed(schema, "A reset that Stream staff make of the spend of one subject for its limits.")
}

// ListLimitsParams pick the limits a list answers.
type ListLimitsParams struct {
	Subject  LimitSubject  `query:"subject" doc:"Only the limits on this subject. With team, the list has the limits of teams. With category, it has the limits of the other categories."`
	Level    LimitLevel    `query:"level"`
	AppId    string        `query:"app_id"`
	ApiKeyId string        `query:"api_key_id" doc:"Only the limits on this key. The name is api_key_id because api_key in the query is the credential of the caller."`
	UserId   string        `query:"user_id"`
	Team     string        `query:"team"`
	Category string        `query:"category"`
	Interval LimitInterval `query:"interval"`
	Limit    int           `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of limits on a page. Defaults to 50."`
	Cursor   string        `query:"cursor" doc:"The next_cursor of the previous page. Set the same filters as for the previous page."`
}

type manageListLimitsRequest struct {
	ListLimitsParams
	OrganizationId string `query:"organization_id" required:"true"`
}

// maxUsageSubjects is the most subjects one usage read names.
const maxUsageSubjects = 100

// LimitUsageParams name the subjects a usage read is of: each id the subject has, repeated for
// several subjects, a list of one going with every subject.
type LimitUsageParams struct {
	Subject  LimitSubject `query:"subject" required:"true"`
	AppId    []string     `query:"app_id,explode" maxItems:"100" doc:"The ID of the app of each subject, for all subjects except organization, category and team. With one value, it applies to all subjects."`
	ApiKeyId []string     `query:"api_key_id,explode" maxItems:"100" doc:"The key of each subject, for subject api_key. The name is api_key_id because api_key in the query is the credential of the caller."`
	UserId   []string     `query:"user_id,explode" maxItems:"100" doc:"The ID of the end user of each subject, for subject user."`
	Team     []string     `query:"team,explode" maxItems:"100" doc:"The team of each subject, for subject team or app_team."`
	Category []string     `query:"category,explode" maxItems:"100" doc:"The usage category of each subject, for subject category or app_category."`
}

// targets are the subjects the params name, in order: every list of more than one names that
// many subjects, each taking its place's id, and a list of one goes with every subject.
func (p *LimitUsageParams) targets() ([]LimitTarget, error) {
	lists := map[string][]string{"app_id": p.AppId, "api_key_id": p.ApiKeyId, "user_id": p.UserId, "team": p.Team, "category": p.Category}
	count := 1
	for _, list := range lists {
		count = max(count, len(list))
	}
	if count > maxUsageSubjects {
		return nil, invalidRequest(fmt.Sprintf("the request must have %d subjects or fewer", maxUsageSubjects))
	}
	for _, name := range slices.Sorted(maps.Keys(lists)) {
		if list := lists[name]; len(list) > 1 && len(list) != count {
			return nil, invalidRequest(fmt.Sprintf("%s has %d values and another list has %d: set one value for all subjects, or one value for each subject", name, len(list), count))
		}
	}
	at := func(list []string, i int) string {
		switch len(list) {
		case 0:
			return ""
		case 1:
			return list[0]
		}
		return list[i]
	}
	targets := make([]LimitTarget, count)
	for i := range targets {
		targets[i] = LimitTarget{Subject: p.Subject, AppId: at(p.AppId, i), ApiKey: at(p.ApiKeyId, i), UserId: at(p.UserId, i),
			Team: at(p.Team, i), Category: at(p.Category, i)}
	}
	return targets, nil
}

type manageLimitUsageRequest struct {
	LimitUsageParams
	OrganizationId string `query:"organization_id" required:"true"`
}

type limitIDRequest struct {
	LimitId int64 `path:"limit_id"`
}

type createLimitRequest struct{ Body LimitInput }
type manageCreateLimitRequest struct{ Body ManageLimitInput }

type updateLimitRequest struct {
	LimitId int64 `path:"limit_id"`
	Body    LimitChange
}

type resetLimitUsageRequest struct{ Body LimitResetInput }
type manageResetLimitUsageRequest struct{ Body ManageLimitResetInput }

type limitResponse struct{ Body Limit }
type createdLimitResponse struct {
	Status int
	Body   Limit
}
type limitPageResponse struct{ Body LimitPage }
type subjectUsageResponse struct{ Body SubjectUsage }
type subjectUsagesResponse struct {
	Body []SubjectUsage `nullable:"false"`
}

func (s *Server) registerLimits(app, manage *apirouting.Router) {
	errs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}
	serverSide := " A server-side credential of any app of the organization can read and change all limits of " +
		"the organization. A client device cannot call it."
	staff := " Only Stream staff can call it, with a management JWT that has the scope `manage`. The audit log records " +
		"a change with the source manage. The organization can change a limit that Stream staff write."
	op := func(id, summary, description string, extra ...int) huma.Operation {
		return huma.Operation{
			OperationID: id, Summary: summary, Description: description + serverSide,
			Errors: append(slices.Clone(errs), extra...),
		}
	}
	manageOp := func(operation huma.Operation) huma.Operation {
		operation.OperationID = "manage" + strings.ToUpper(operation.OperationID[:1]) + operation.OperationID[1:]
		operation.Description = strings.ReplaceAll(strings.TrimSuffix(operation.Description, serverSide),
			"the organization of the caller", "an organization") + staff
		operation.Tags, operation.Security = []string{staffTag}, manageSecurity
		return operation
	}

	list := op("listLimits", "List the spend limits",
		"Lists the spend limits of the organization of the caller by ID, each with its effective limit.")
	app.Get("/spend/limits", apirouting.LegacyHumaController(list, func(ctx context.Context, request *ListLimitsParams) (*limitPageResponse, error) {
		organization, _, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.listLimits(ctx, organization, request)
	}))
	manage.Get("/spend/limits", apirouting.LegacyHumaController(manageOp(list), func(ctx context.Context, request *manageListLimitsRequest) (*limitPageResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.listLimits(ctx, request.OrganizationId, &request.ListLimitsParams)
	}))

	create := op("createLimit", "Create a spend limit",
		"Creates a spend limit on one subject, at one level, for one interval. A subject can have one limit "+
			"for each level and interval. If the limit exists, the response is a 409 limit_exists with the ID of "+
			"that limit. If limit_micros is higher than the limit in the same interval of a subject that contains "+
			"this subject, the response is a 400 limit_above_parent with that limit. The organization contains "+
			"its apps and categories. An app contains its keys, users and categories. A category of the "+
			"organization contains the same category in each app. A parent limit can be lower than a child limit, "+
			"and the effective_limit_micros of the child shows it. If category starts with team:, the response "+
			"is a 400 use_team.",
		http.StatusConflict)
	create.DefaultStatus = http.StatusCreated
	create.Responses = map[string]*huma.Response{"201": {Description: "The limit was created"}}
	app.Post("/spend/limits", apirouting.LegacyHumaController(create, func(ctx context.Context, request *createLimitRequest) (*createdLimitResponse, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.createLimit(ctx, organization, s.billedOrganization(ctx), request.Body, audit)
	}))
	manageCreate := manageOp(create)
	manageCreate.Responses = map[string]*huma.Response{"201": {Description: "The limit was created"}}
	manage.Post("/spend/limits", apirouting.LegacyHumaController(manageCreate, func(ctx context.Context, request *manageCreateLimitRequest) (*createdLimitResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		organization := strings.TrimSpace(request.Body.OrganizationId)
		if organization == "" {
			return nil, errManageOrganization
		}
		return s.createLimit(ctx, organization, true, request.Body.LimitInput, s.manageAudit(ctx, organization))
	}))

	get := op("getLimit", "Get a spend limit", "Gets a spend limit of the organization of the caller.")
	app.Get("/spend/limits/{limit_id}", apirouting.LegacyHumaController(get, func(ctx context.Context, request *limitIDRequest) (*limitResponse, error) {
		organization, _, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.getLimit(ctx, organization, request.LimitId)
	}))
	manage.Get("/spend/limits/{limit_id}", apirouting.LegacyHumaController(manageOp(get), func(ctx context.Context, request *limitIDRequest) (*limitResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.getLimit(ctx, "", request.LimitId)
	}))

	update := op("updateLimit", "Update a spend limit",
		"Changes the amount or the note of a spend limit. The new amount must not be higher than the limits "+
			"of the parents, as for a new limit (400 limit_above_parent). The change applies at once on this "+
			"router and within 10 seconds by default on the other routers.")
	app.Patch("/spend/limits/{limit_id}", apirouting.LegacyHumaController(update, func(ctx context.Context, request *updateLimitRequest) (*limitResponse, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.updateLimit(ctx, organization, request.LimitId, request.Body, audit)
	}))
	manage.Patch("/spend/limits/{limit_id}", apirouting.LegacyHumaController(manageOp(update), func(ctx context.Context, request *updateLimitRequest) (*limitResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.updateLimit(ctx, "", request.LimitId, request.Body, NewLimitAudit(managedBy(ctx), RequestIDFrom(ctx), ""))
	}))

	remove := op("deleteLimit", "Delete a spend limit",
		"Deletes a spend limit. If a default limit exists at a higher level, it then applies to the subject.")
	remove.DefaultStatus = http.StatusNoContent
	remove.Responses = map[string]*huma.Response{"204": {Description: "The limit was deleted"}}
	app.Delete("/spend/limits/{limit_id}", apirouting.LegacyHumaController(remove, func(ctx context.Context, request *limitIDRequest) (*struct{}, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return nil, s.deleteLimit(ctx, organization, request.LimitId, audit)
	}))
	manageRemove := manageOp(remove)
	manageRemove.Responses = map[string]*huma.Response{"204": {Description: "The limit was deleted"}}
	manage.Delete("/spend/limits/{limit_id}", apirouting.LegacyHumaController(manageRemove, func(ctx context.Context, request *limitIDRequest) (*struct{}, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return nil, s.deleteLimit(ctx, "", request.LimitId, NewLimitAudit(managedBy(ctx), RequestIDFrom(ctx), ""))
	}))

	read := op("getLimitUsage", "Get the spend of subjects against their limits",
		"Gets the current window of each interval for each subject: the spend, the limit that applies with its "+
			"effective amount, the baseline after a reset and the remaining amount. It also gives the spend hard "+
			"limit of the organization, the same for each subject. The request can have 100 subjects or fewer of "+
			"one subject type, and the response has them in the same order. Set the ID of each subject: app_id for "+
			"an app, api_key_id for a key, user_id, team or category. Set app_id once for subjects in one app, or "+
			"once for each subject. Each list must have one value or one value for each subject. The spend comes "+
			"from the usage records. It can differ for some seconds from the spend that the router uses to admit work.")
	app.Get("/spend/limits/usage", apirouting.LegacyHumaController(read, func(ctx context.Context, request *LimitUsageParams) (*subjectUsagesResponse, error) {
		organization, _, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.limitUsage(ctx, organization, s.billedOrganization(ctx), request)
	}))
	manage.Get("/spend/limits/usage", apirouting.LegacyHumaController(manageOp(read), func(ctx context.Context, request *manageLimitUsageRequest) (*subjectUsagesResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.limitUsage(ctx, request.OrganizationId, true, &request.LimitUsageParams)
	}))

	reset := op("resetLimitUsage", "Reset the spend of a subject for its limits",
		"Resets the spend of a subject for its limits. Until each window ends, the limits of the subject count "+
			"only the spend after the reset. The reset does not change the usage records, the credit or the spend "+
			"hard limit. Usage and invoices show all spend. Work just before the reset can get to the usage records "+
			"after the reset, and then counts after the reset. If the subject has no limit, the response is a 409 "+
			"no_limit.",
		http.StatusConflict)
	app.Post("/spend/limits/usage/reset", apirouting.LegacyHumaController(reset, func(ctx context.Context, request *resetLimitUsageRequest) (*subjectUsageResponse, error) {
		organization, audit, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.resetLimitUsage(ctx, organization, s.billedOrganization(ctx), request.Body, audit)
	}))
	manage.Post("/spend/limits/usage/reset", apirouting.LegacyHumaController(manageOp(reset), func(ctx context.Context, request *manageResetLimitUsageRequest) (*subjectUsageResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		organization := strings.TrimSpace(request.Body.OrganizationId)
		if organization == "" {
			return nil, errManageOrganization
		}
		return s.resetLimitUsage(ctx, organization, true, request.Body.LimitResetInput, s.manageAudit(ctx, organization))
	}))
}

// limitsCaller is the organization a customer's limits call is about and who it is recorded
// as made by. An app seen in no organization, as with a self-hosted router's own keys, is its
// own, unless its id is also an organization's (sharedID), whose limits are its apps' alone.
func (s *Server) limitsCaller(ctx context.Context) (string, store.LimitAudit, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return "", store.LimitAudit{}, errMissingCustomer
	}
	if s.store == nil {
		return "", store.LimitAudit{}, errNoLimits
	}
	organization := OrganizationFrom(ctx)
	if organization != "" {
		return organization, NewLimitAudit(ActorFrom(ctx), RequestIDFrom(ctx), customerID), nil
	}
	shared, err := s.sharedID(ctx, customerID)
	if err != nil {
		return "", store.LimitAudit{}, err
	}
	if shared {
		return "", store.LimitAudit{}, errLimitsManaged
	}
	return customerID, NewLimitAudit(ActorFrom(ctx), RequestIDFrom(ctx), customerID), nil
}

// sharedID reports whether an app a request names no organization for has the id of an
// organization it is not in: one with Members, the app not among them. It reads Postgres, so an
// organization counts as soon as an app of it is recorded.
func (s *Server) sharedID(ctx context.Context, app string) (bool, error) {
	members, err := s.store.Apps.Members(ctx, app)
	return len(members) > 0 && !slices.Contains(members, app), err
}

// billedOrganization reports whether the caller's organization is one the usage service bills,
// rather than an app that is its own.
func (s *Server) billedOrganization(ctx context.Context) bool { return OrganizationFrom(ctx) != "" }

// checkLimitApps returns appNotFound for a subject in an app that does not belong to the
// organization, so no caller reads another organization's spend or writes a limit, a reset or a grant on its
// apps. The caller's own app is its organization's whatever is recorded. An app in no organization
// (billed false) holds only itself: an organization whose id is the same as the app's is another
// customer's. The apps a read names, up to maxUsageSubjects, are looked up together.
func (s *Server) checkLimitApps(ctx context.Context, organization string, billed bool, refs ...usage.SubjectRef) error {
	own, _ := CustomerFrom(ctx)
	var named []string
	for _, ref := range refs {
		// A subject of the whole organization names no app.
		if ref.AppID != "" && ref.AppID != own && !slices.Contains(named, ref.AppID) {
			named = append(named, ref.AppID)
		}
	}
	if len(named) == 0 {
		return nil
	}
	if !billed {
		return appNotFound(named[0])
	}
	owners, err := s.store.Apps.OrganizationsOf(ctx, named)
	if err != nil {
		return err
	}
	for _, app := range named {
		if owner, ok := owners[app]; !ok || owner != organization {
			return appNotFound(app)
		}
	}
	return nil
}

// manageAudit is who a management write on an organization's limits is recorded as made by.
// The audit log keeps it under the organization, since staff act as no app.
func (s *Server) manageAudit(ctx context.Context, organization string) store.LimitAudit {
	return NewLimitAudit(managedBy(ctx), RequestIDFrom(ctx), organization)
}

// NewLimitAudit builds an audit record for a write of limits against customer by actor. An empty customer is
// filled in with the organization of the row written, for a management call by id.
func NewLimitAudit(actor Actor, requestID, customer string) store.LimitAudit {
	return store.LimitAudit{CustomerID: customer, Source: actor.Source, ActorID: actor.ID, ActorName: actor.Name, RequestID: requestID}
}

// actorName is who a write is by, as a row's updated_by and a reset's actor keep it.
func actorName(audit store.LimitAudit) string {
	if audit.ActorID != "" {
		return audit.Source + ":" + audit.ActorID
	}
	return audit.Source
}

// target is the subject, the level and the ids a write names, as the table keeps them. A team
// is kept as the category team:<name>. A refusal names the key by keyField: api_key in a body,
// api_key_id in a usage read's query. It reports the category at categoryField: category in a
// body, query.category.<index> in the query of a usage read.
func target(sent LimitTarget, level LimitLevel, organization, keyField, categoryField string) (usage.SubjectRef, store.LimitLevel, error) {
	ref := usage.SubjectRef{OrganizationID: organization, AppID: strings.TrimSpace(sent.AppId), APIKey: sent.ApiKey, UserID: sent.UserId}
	if _, team := usage.TeamOf(sent.Category); team {
		message := fmt.Sprintf("the category %q is a team: set subject to team or app_team, and set team", quote.Value(sent.Category))
		return ref, "", APIError{Type: ErrorTypeInvalidRequest, Code: codeUseTeam, Message: message}.
			WithExceptionFields(map[string]string{categoryField: message})
	}
	switch sent.Subject {
	case LimitSubjectTeam, LimitSubjectAppTeam:
		if sent.Category != "" {
			return ref, "", invalidRequest("a limit on a team must not have category: use team")
		}
		if err := usage.CheckCategories([]string{usage.TeamPrefix + sent.Team}); err != nil || sent.Team == "" {
			return ref, "", invalidRequest(fmt.Sprintf("team %q must have 1 to %d characters of A-Z, a-z, 0-9, _, . and -", quote.Value(sent.Team), usage.MaxTeamLength))
		}
		ref.Category = usage.TeamPrefix + sent.Team
		ref.Subject = usage.SubjectCategory
		if sent.Subject == LimitSubjectAppTeam {
			ref.Subject = usage.SubjectAppCategory
		}
	case LimitSubjectCategory, LimitSubjectAppCategory:
		if sent.Team != "" {
			return ref, "", invalidRequest("a limit on a category must not have team")
		}
		if err := usage.CheckCategories([]string{sent.Category}); err != nil || sent.Category == "" {
			return ref, "", invalidRequest(fmt.Sprintf(`category %q must have 1 to 64 characters of A-Z, a-z, 0-9, "_", ".", ":" and "-"`, quote.Value(sent.Category)))
		}
		ref.Category, ref.Subject = sent.Category, usage.Subject(sent.Subject)
	case LimitSubjectOrganization, LimitSubjectApp, LimitSubjectAPIKey, LimitSubjectUser:
		if sent.Team != "" || sent.Category != "" {
			return ref, "", invalidRequest(fmt.Sprintf("a limit on %q must not have team or category", string(sent.Subject)))
		}
		ref.Subject = usage.Subject(sent.Subject)
	default:
		return ref, "", invalidRequest(fmt.Sprintf("the subject %q does not exist", quote.Value(string(sent.Subject))))
	}
	chosen := store.LimitLevel(level)
	if chosen == "" {
		chosen = impliedLevel(ref)
	}
	if !slices.Contains(store.LimitLevels(ref.Subject), chosen) {
		return ref, "", invalidRequest(fmt.Sprintf("a limit on %q cannot have the level %q", string(sent.Subject), quote.Value(string(chosen))))
	}
	// The ids are the level's: a default names no key or user, and the organization's level no app.
	wants := map[string]bool{
		"app_id":  chosen != store.LevelOrganization,
		"api_key": chosen == store.LevelAPIKey,
		"user_id": chosen == store.LevelUser,
	}
	for name, value := range map[string]string{"app_id": ref.AppID, "api_key": ref.APIKey, "user_id": ref.UserID} {
		field := name
		if name == "api_key" {
			field = keyField
		}
		switch {
		case wants[name] && value == "":
			return ref, "", invalidRequest(fmt.Sprintf("a limit on %q at the level %q must have %s", string(sent.Subject), string(chosen), field))
		case !wants[name] && value != "":
			return ref, "", invalidRequest(fmt.Sprintf("a limit on %q at the level %q must not have %s", string(sent.Subject), string(chosen), field))
		}
	}
	if ref.AppID != "" && usage.IDProblem(ref.AppID) != "" {
		return ref, "", invalidRequest("app_id has a character that an ID cannot have, or has more than 255 bytes")
	}
	if ref.APIKey != "" && !limitKeyID.MatchString(ref.APIKey) {
		return ref, "", invalidRequest(keyField + " must have 1 to 128 characters of A-Z, a-z, 0-9, _ and -")
	}
	if ref.UserID != "" && (!limitUserID.MatchString(ref.UserID) || usage.IDProblem(ref.UserID) != "") {
		return ref, "", invalidRequest("user_id must have 1 to 255 characters of A-Z, a-z, 0-9, @, _, ., - and space")
	}
	return ref, chosen, nil
}

// impliedLevel is the level of the most specific id a write names.
func impliedLevel(ref usage.SubjectRef) store.LimitLevel {
	switch {
	case ref.Subject == usage.SubjectAPIKey && ref.APIKey != "":
		return store.LevelAPIKey
	case ref.Subject == usage.SubjectUser && ref.UserID != "":
		return store.LevelUser
	case ref.Subject == usage.SubjectApp || ref.Subject == usage.SubjectAppCategory || ref.AppID != "":
		return store.LevelApp
	}
	return store.LevelOrganization
}

// parents are the subjects that contain the subjects a row limits, nearest first: what its
// amount is held to.
func parents(subject usage.Subject, level store.LimitLevel, organization, app, category string) []usage.SubjectRef {
	org := usage.SubjectRef{OrganizationID: organization, Subject: usage.SubjectOrganization}
	ofApp := usage.SubjectRef{OrganizationID: organization, Subject: usage.SubjectApp, AppID: app}
	switch subject {
	case usage.SubjectApp, usage.SubjectCategory:
		return []usage.SubjectRef{org}
	case usage.SubjectAPIKey, usage.SubjectUser:
		if level == store.LevelOrganization {
			return []usage.SubjectRef{org}
		}
		return []usage.SubjectRef{ofApp, org}
	case usage.SubjectAppCategory:
		return []usage.SubjectRef{ofApp, {OrganizationID: organization, Subject: usage.SubjectCategory, Category: category}, org}
	}
	return nil
}

// aboveParent is the refusal of an amount above a parent's limit in the same interval, or nil.
func aboveParent(limits []store.Limit, row store.Limit) error {
	for _, parent := range parents(row.Subject, row.Level, row.OrganizationID, row.AppID, row.Category) {
		found, ok := policy.Resolve(limits, parent, row.Interval)
		if !ok || row.LimitMicros <= found.LimitMicros {
			continue
		}
		message := fmt.Sprintf(
			"limit_micros %d is higher than the %s limit of %d on %s (limit %d)",
			row.LimitMicros, row.Interval, found.LimitMicros, describedParent(parent), found.ID)
		return APIError{Type: ErrorTypeInvalidRequest, Code: codeLimitAboveParent, Message: message}.
			WithExceptionFields(map[string]string{"limit_micros": message})
	}
	return nil
}

func describedParent(ref usage.SubjectRef) string {
	switch ref.Subject {
	case usage.SubjectApp:
		return "app " + ref.AppID
	case usage.SubjectCategory:
		if team, ok := usage.TeamOf(ref.Category); ok {
			return "team " + team
		}
		return "category " + ref.Category
	}
	return "the organization"
}

// effective is the lowest of a row's own amount and its parents' in the same interval.
func effective(limits []store.Limit, row store.Limit) int64 {
	lowest := row.LimitMicros
	for _, parent := range parents(row.Subject, row.Level, row.OrganizationID, row.AppID, row.Category) {
		if found, ok := policy.Resolve(limits, parent, row.Interval); ok {
			lowest = min(lowest, found.LimitMicros)
		}
	}
	return lowest
}

// toLimit is a stored row as the API reads it: a team's category back as its team.
func toLimit(row store.Limit, limits []store.Limit) Limit {
	subject, team, category := apiSubject(row.Subject, row.Category)
	return Limit{
		Id: row.ID, Subject: subject, Level: LimitLevel(row.Level), AppId: row.AppID, ApiKey: row.APIKey, UserId: row.UserID,
		Team: team, Category: category, Interval: LimitInterval(row.Interval), LimitMicros: row.LimitMicros,
		EffectiveLimitMicros: effective(limits, row), Note: row.Note, UpdatedBy: row.UpdatedBy,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

// apiSubject is a stored subject as the API names it, with a team out of its category.
func apiSubject(subject usage.Subject, category string) (LimitSubject, string, string) {
	if team, ok := usage.TeamOf(category); ok {
		if subject == usage.SubjectAppCategory {
			return LimitSubjectAppTeam, team, ""
		}
		return LimitSubjectTeam, team, ""
	}
	return LimitSubject(subject), "", category
}

func (s *Server) listLimits(ctx context.Context, organization string, request *ListLimitsParams) (*limitPageResponse, error) {
	after, err := decodeCursor[limitPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	filter := store.LimitFilter{
		OrganizationID: organization, Level: store.LimitLevel(request.Level), AppID: request.AppId, APIKey: request.ApiKeyId,
		UserID: request.UserId, Category: request.Category, Interval: usage.Interval(request.Interval),
	}
	switch request.Subject {
	case LimitSubjectTeam, LimitSubjectAppTeam:
		filter.Subject = usage.SubjectCategory
		if request.Subject == LimitSubjectAppTeam {
			filter.Subject = usage.SubjectAppCategory
		}
		filter.CategoryPrefix = usage.TeamPrefix
	case LimitSubjectCategory, LimitSubjectAppCategory:
		filter.Subject, filter.NotCategoryPrefix = usage.Subject(request.Subject), usage.TeamPrefix
	default:
		filter.Subject = usage.Subject(request.Subject)
	}
	if request.Team != "" {
		filter.Category, filter.CategoryPrefix = usage.TeamPrefix+request.Team, ""
	}
	if after != nil {
		filter.After = after.ID
	}
	filter.Limit = request.Limit
	rows, err := s.store.Limits.Select(ctx, filter)
	if err != nil {
		return nil, err
	}
	all, err := s.store.Limits.SelectOf(ctx, []string{organization})
	if err != nil {
		return nil, err
	}
	rows, more := page(rows, store.LimitPage(request.Limit))
	answer := LimitPage{Items: make([]Limit, len(rows)), HasMore: more}
	for i, row := range rows {
		answer.Items[i] = toLimit(row, all)
	}
	if more {
		answer.NextCursor = encodeCursor(limitPosition{ID: rows[len(rows)-1].ID})
	}
	return &limitPageResponse{Body: answer}, nil
}

func (s *Server) createLimit(ctx context.Context, organization string, billed bool, sent LimitInput, audit store.LimitAudit) (*createdLimitResponse, error) {
	ref, level, err := target(sent.LimitTarget, sent.Level, organization, "api_key", "category")
	if err != nil {
		return nil, err
	}
	interval := usage.Interval(sent.Interval)
	if !interval.Valid() {
		return nil, invalidRequest(`interval must be "daily", "weekly", "biweekly" or "monthly"`)
	}
	if err := s.checkLimitApps(ctx, organization, billed, ref); err != nil {
		return nil, err
	}
	row := store.Limit{
		Subject: ref.Subject, Level: level, OrganizationID: organization, AppID: ref.AppID, APIKey: ref.APIKey,
		UserID: ref.UserID, Category: ref.Category, Interval: interval, LimitMicros: sent.LimitMicros, Note: sent.Note,
		UpdatedBy: actorName(audit),
	}
	all, err := s.store.Limits.SelectOf(ctx, []string{organization})
	if err != nil {
		return nil, err
	}
	if err := aboveParent(all, row); err != nil {
		return nil, err
	}
	err = s.store.Limits.Insert(ctx, &row, audit)
	var exists *store.ErrLimitExists
	if errors.As(err, &exists) {
		return nil, APIError{Type: ErrorTypeConflict, Code: codeLimitExists, Message: fmt.Sprintf(
			"the subject already has a %s limit at this level (limit %d): update that limit", interval, exists.ID)}
	}
	if err != nil {
		return nil, err
	}
	s.policies.LimitsChanged(ctx, organization)
	return &createdLimitResponse{Status: http.StatusCreated, Body: toLimit(row, append(all, row))}, nil
}

func (s *Server) getLimit(ctx context.Context, organization string, id int64) (*limitResponse, error) {
	row, err := s.store.Limits.Get(ctx, organization, id)
	if errors.Is(err, store.ErrNoLimit) {
		return nil, limitNotFound(id)
	}
	if err != nil {
		return nil, err
	}
	all, err := s.store.Limits.SelectOf(ctx, []string{row.OrganizationID})
	if err != nil {
		return nil, err
	}
	return &limitResponse{Body: toLimit(row, all)}, nil
}

func (s *Server) updateLimit(ctx context.Context, organization string, id int64, change LimitChange, audit store.LimitAudit) (*limitResponse, error) {
	existing, err := s.store.Limits.Get(ctx, organization, id)
	if errors.Is(err, store.ErrNoLimit) {
		return nil, limitNotFound(id)
	}
	if err != nil {
		return nil, err
	}
	if audit.CustomerID == "" {
		audit.CustomerID = existing.OrganizationID
	}
	all, err := s.store.Limits.SelectOf(ctx, []string{existing.OrganizationID})
	if err != nil {
		return nil, err
	}
	if change.LimitMicros != nil && *change.LimitMicros > existing.LimitMicros {
		raised := existing
		raised.LimitMicros = *change.LimitMicros
		if err := aboveParent(all, raised); err != nil {
			return nil, err
		}
	}
	updated, err := s.store.Limits.Update(ctx, existing.OrganizationID, id,
		store.LimitChange{LimitMicros: change.LimitMicros, Note: change.Note, UpdatedBy: actorName(audit)}, audit)
	if errors.Is(err, store.ErrNoLimit) {
		return nil, limitNotFound(id)
	}
	if err != nil {
		return nil, err
	}
	s.policies.LimitsChanged(ctx, existing.OrganizationID)
	for i := range all {
		if all[i].ID == id {
			all[i] = updated
		}
	}
	return &limitResponse{Body: toLimit(updated, all)}, nil
}

func (s *Server) deleteLimit(ctx context.Context, organization string, id int64, audit store.LimitAudit) error {
	existing, err := s.store.Limits.Get(ctx, organization, id)
	if errors.Is(err, store.ErrNoLimit) {
		return limitNotFound(id)
	}
	if err != nil {
		return err
	}
	if audit.CustomerID == "" {
		audit.CustomerID = existing.OrganizationID
	}
	err = s.store.Limits.Delete(ctx, existing.OrganizationID, id, audit)
	if errors.Is(err, store.ErrNoLimit) {
		return limitNotFound(id)
	}
	if err != nil {
		return err
	}
	s.policies.LimitsChanged(ctx, existing.OrganizationID)
	return nil
}

// usageTarget is the subject a read or a reset names, whose ids are exactly the subject's own:
// a usage read is of one subject, never a default.
func usageTarget(sent LimitTarget, organization, keyField, categoryField string) (usage.SubjectRef, error) {
	level := store.LevelOrganization
	switch sent.Subject {
	case LimitSubjectApp, LimitSubjectAppCategory, LimitSubjectAppTeam:
		level = store.LevelApp
	case LimitSubjectAPIKey:
		level = store.LevelAPIKey
	case LimitSubjectUser:
		level = store.LevelUser
	}
	ref, _, err := target(sent, LimitLevel(level), organization, keyField, categoryField)
	return ref, err
}

func (s *Server) limitUsage(ctx context.Context, organization string, billed bool, request *LimitUsageParams) (*subjectUsagesResponse, error) {
	targets, err := request.targets()
	if err != nil {
		return nil, err
	}
	refs := make([]usage.SubjectRef, len(targets))
	for i, sent := range targets {
		if refs[i], err = usageTarget(sent, organization, "api_key_id", fmt.Sprintf("query.category.%d", i)); err != nil {
			return nil, err
		}
	}
	if err := s.checkLimitApps(ctx, organization, billed, refs...); err != nil {
		return nil, err
	}
	answer, err := s.subjectsUsage(ctx, organization, refs, billed)
	if err != nil {
		return nil, err
	}
	return &subjectUsagesResponse{Body: answer}, nil
}

// subjectUsage is what a subject spent in its current windows against its limits, with the
// operator's spend hard limit on the organization.
func (s *Server) subjectUsage(ctx context.Context, ref usage.SubjectRef, billed bool) (SubjectUsage, error) {
	answer, err := s.subjectsUsage(ctx, ref.OrganizationID, []usage.SubjectRef{ref}, billed)
	if err != nil {
		return SubjectUsage{}, err
	}
	return answer[0], nil
}

// subjectsUsage is subjectUsage of every subject of one organization, in order, its limits,
// resets, grants, standing and spend each read once.
func (s *Server) subjectsUsage(ctx context.Context, organization string, refs []usage.SubjectRef, billed bool) ([]SubjectUsage, error) {
	if s.policies == nil {
		return nil, errNoLimits
	}
	limits, err := s.store.Limits.SelectOf(ctx, []string{organization})
	if err != nil {
		return nil, err
	}
	now := time.Now()
	earliest := now
	for _, interval := range usage.Intervals {
		if start, _ := usage.Window(interval, now); start.Before(earliest) {
			earliest = start
		}
	}
	resets, err := s.store.UsageResets.Select(ctx, []string{organization}, earliest)
	if err != nil {
		return nil, err
	}
	spent, err := s.policies.SubjectsSpend(ctx, refs, billed)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	live, err := s.store.LimitGrants.SelectLive(ctx, []string{organization}, now)
	if err != nil {
		return nil, err
	}
	var hardLimit *SpendHardLimitUsage
	if billed {
		standing, ok, err := s.policies.Standing(ctx, organization)
		if err != nil {
			return nil, stack.Wrap(err)
		}
		if ok {
			hardLimit = hardLimitUsage(standing.Limits, standing.SpendWindows, s.policies.Held(organization), now)
		}
	}
	answers := make([]SubjectUsage, 0, len(refs))
	for i, ref := range refs {
		grants := []LimitGrant{}
		for _, grant := range live {
			if grant.Ref() == ref {
				grants = append(grants, toLimitGrant(grant, now))
			}
		}
		drawable := slices.ContainsFunc(grants, func(grant LimitGrant) bool { return grant.State == GrantLive })
		subject, team, category := apiSubject(ref.Subject, ref.Category)
		answer := SubjectUsage{Subject: subject, AppId: ref.AppID, ApiKey: ref.APIKey, UserId: ref.UserID, Team: team, Category: category,
			Grants: grants, SpendHardLimit: hardLimit}
		for _, interval := range usage.Intervals {
			start, end := usage.Window(interval, now)
			window := LimitWindow{Interval: LimitInterval(interval), WindowStart: start, WindowEnd: end}
			if read, ok := spent[i][interval]; ok && read.WindowStart.Equal(start) {
				window.SpentMicros = read.SpentMicros
			}
			if limit, ok := policy.Resolve(limits, ref, interval); ok {
				window.BaselineMicros = policy.Baseline(resets, ref, interval, start)
				window.Limit = &LimitInForce{Id: limit.ID, Level: LimitLevel(limit.Level), LimitMicros: limit.LimitMicros, EffectiveLimitMicros: effective(limits, limit)}
				room := policy.Room(limit, window.BaselineMicros, window.SpentMicros)
				window.RoomMicros = &room
				window.OnGrant = room <= 0 && drawable
			}
			answer.Windows = append(answer.Windows, window)
		}
		answers = append(answers, answer)
	}
	return answers, nil
}

// hardLimitUsage is the operator's spend hard limit as the settings in force have it, with the
// organization's spend in the windows and what work in flight holds against each, or nil when
// it sets none. The room is what admission would admit.
func hardLimitUsage(limits usage.Limits, windows usage.SpendWindows, held policy.Held, now time.Time) *SpendHardLimitUsage {
	window := func(interval usage.Interval, spent usage.WindowSpend, holds int64) *SpendHardLimitWindow {
		limit, ok := limits.SpendHardLimitMicros(interval)
		if !ok {
			return nil
		}
		start, end := usage.Window(interval, now)
		micros := int64(0)
		if spent.WindowStart.Equal(start) {
			micros = spent.SpentMicros
		}
		return &SpendHardLimitWindow{LimitMicros: limit, SpentMicros: micros, RoomMicros: limit - micros - holds, WindowEnd: end}
	}
	answer := &SpendHardLimitUsage{
		Daily:   window(usage.Daily, windows.Daily, held.DailyMicros),
		Monthly: window(usage.Monthly, windows.Monthly, held.MonthlyMicros),
	}
	if answer.Daily == nil && answer.Monthly == nil {
		return nil
	}
	return answer
}

func (s *Server) resetLimitUsage(ctx context.Context, organization string, billed bool, sent LimitResetInput, audit store.LimitAudit) (*subjectUsageResponse, error) {
	ref, err := usageTarget(sent.LimitTarget, organization, "api_key", "category")
	if err != nil {
		return nil, err
	}
	intervals := usage.Intervals
	if len(sent.Intervals) > 0 {
		intervals = nil
		for _, interval := range sent.Intervals {
			if !usage.Interval(interval).Valid() {
				return nil, invalidRequest(`each item of intervals must be "daily", "weekly", "biweekly" or "monthly"`)
			}
			if !slices.Contains(intervals, usage.Interval(interval)) {
				intervals = append(intervals, usage.Interval(interval))
			}
		}
	}
	if err := s.checkLimitApps(ctx, organization, billed, ref); err != nil {
		return nil, err
	}
	limits, err := s.store.Limits.SelectOf(ctx, []string{organization})
	if err != nil {
		return nil, err
	}
	limited := slices.ContainsFunc(usage.Intervals, func(interval usage.Interval) bool {
		_, ok := policy.Resolve(limits, ref, interval)
		return ok
	})
	if !limited {
		return nil, APIError{Type: ErrorTypeConflict, Code: codeNoLimit, Message: "the subject has no limit: create a limit first"}
	}
	spent, err := s.policies.SubjectSpend(ctx, ref, billed)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	now := time.Now()
	resets := make([]store.UsageReset, 0, len(intervals))
	for _, interval := range intervals {
		start, _ := usage.Window(interval, now)
		baseline := int64(0)
		if read, ok := spent[interval]; ok && read.WindowStart.Equal(start) {
			baseline = read.SpentMicros
		}
		resets = append(resets, store.UsageReset{
			OrganizationID: organization, Subject: ref.Subject, AppID: ref.AppID, APIKey: ref.APIKey, UserID: ref.UserID,
			Category: ref.Category, Interval: interval, WindowStart: start, BaselineMicros: baseline,
			Reason: sent.Reason, Actor: actorName(audit),
		})
	}
	if err := s.store.UsageResets.InsertMany(ctx, resets, audit); err != nil {
		return nil, err
	}
	s.policies.LimitsChanged(ctx, organization)
	answer, err := s.subjectUsage(ctx, ref, billed)
	if err != nil {
		return nil, err
	}
	return &subjectUsageResponse{Body: answer}, nil
}
