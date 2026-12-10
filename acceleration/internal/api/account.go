package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// Where an account's balance warning threshold comes from.
const (
	warningFromTier               = "tier"
	warningFromAccount            = "account"
	warningFromOrganizationPolicy = "organization_policy"
)

// defaultCredits is how many credit entries a page holds when the caller names no limit.
const defaultCredits = 50

var (
	errBillingNotEnabled    = notConfigured("billing", "this deployment has no billing for this app")
	errUsageUnavailable     = unavailable("the usage service is not available now: try again later")
	errPageCursor           = invalidRequest("cursor must be the next_cursor of the previous page")
	errOtherApp             = invalidRequest("with scope=app, app_id must be the ID of the calling app: set scope=organization to read another app")
	errUserWithoutApp       = invalidRequest("with scope=organization and user_id, you must also set app_id")
	errTeamAndCategory      = invalidRequest("you cannot set both team and category")
	errOriginRenamed        = invalidRequest("api_key_id is not accepted: use origin")
	errGroupByOriginRenamed = invalidRequest("the group_by value \"who:api_key\" is not accepted: use \"who:origin\"")
)

// Account is the calling organization's money, as its dashboard shows it.
type Account struct {
	OrganizationId       string               `json:"organization_id"`
	Status               string               `json:"status" enum:"active,suspended" doc:"The status of the account. With suspended, the router refuses all work of the organization, including free work, until Stream restores the account."`
	Tier                 string               `json:"tier" doc:"The billing tier of the organization."`
	BalanceMicros        int64                `json:"balance_micros" doc:"The amount that the organization can spend now, in millionths of a dollar. It is the credit, less the spend and the amount reserved for work in progress. The X-Stream-Balance-Micros response header shows the same balance."`
	GrantedMicros        int64                `json:"granted_micros" doc:"The sum of all credit entries, in millionths of a dollar."`
	TrialMicros          int64                `json:"trial_micros" doc:"The part of granted_micros that is trial credit from Stream, in millionths of a dollar."`
	Funded               bool                 `json:"funded" doc:"If true, the organization has credit that is not trial credit: a top-up, less its refunds and disputes, or credit from Stream staff. If the organization has only trial credit, a purchase of a phone number or a 10DLC registration fails with top_up_required."`
	SpentMicros          int64                `json:"spent_micros" doc:"The sum of all recorded billable work, in millionths of a dollar."`
	BalanceWarningMicros int64                `json:"balance_warning_micros" doc:"The warning threshold of the balance, in millionths of a dollar. At or below it, the X-Stream-Balance-Warning header is low, and the stream event destinations of the organization get account.balance_low. It is 0 if no threshold is set."`
	BalanceWarningSource string               `json:"balance_warning_source" enum:"tier,account,organization_policy" doc:"The source of balance_warning_micros. With tier, it is the threshold of the tier. With account, Stream set it for this organization. With organization_policy, it is the balance_warning_micros of the organization policy. The organization policy overrides the other two sources."`
	BalanceState         string               `json:"balance_state" enum:"ok,low,exhausted" doc:"The state of balance_micros. With exhausted, it is 0 or lower. With low, it is at or below balance_warning_micros. With ok, it is above both."`
	Limits               usage.Limits         `json:"limits" doc:"The limits of the organization: the settings of its tier, with the overrides that Stream set for this organization."`
	OwnLimits            []string             `json:"own_limits,omitempty" doc:"The settings in limits that Stream set for this organization. Each one replaces the tier value. Each setting is a dotted path such as channels.voice.concurrent."`
	SpendHardLimit       *SpendHardLimitUsage `json:"spend_hard_limit,omitempty" doc:"The maximum spend of the organization in the UTC day and in the calendar month, with the current spend and the remaining amount. It applies in addition to the credit and the limits of the organization. It is absent if Stream sets no spend hard limit."`
}

func (*Account) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The account of an organization: balance, credit, spend, status, tier, warning threshold and limits."
	return schema
}

// CreditEntry is one change to the organization's credit.
type CreditEntry struct {
	Id           int64     `json:"id"`
	Kind         string    `json:"kind" enum:"top_up,grant,trial,refund,dispute,dispute_reversal,adjustment"`
	AmountMicros int64     `json:"amount_micros" doc:"The change to the credit, in millionths of a dollar. A negative value decreases the credit."`
	Reference    string    `json:"reference,omitempty" doc:"The reference of the payment, for example the payment ID of a top-up. It is absent on entries from Stream staff."`
	CreatedAt    time.Time `json:"created_at"`
}

// CreditPage is one page of the organization's credit entries, newest first.
type CreditPage struct {
	Items      []CreditEntry `json:"items" nullable:"false"`
	HasMore    bool          `json:"has_more"`
	NextCursor *string       `json:"next_cursor,omitempty"`
}

// UsageEvent is one unit of work recorded for the organization, as its dashboard lists it.
type UsageEvent struct {
	UsageId         string            `json:"usage_id" format:"uuid" doc:"The ID of the usage event. The router records each unit of work once, with this ID."`
	OccurredAt      time.Time         `json:"occurred_at" doc:"The time of the work."`
	AppId           string            `json:"app_id" doc:"The ID of the app of the work."`
	Origin          string            `json:"origin" doc:"The origin of the work: the public API key that started it, or an origin such as hook:chat, phone:inbound or job:<name> for work that no key started."`
	UserId          string            `json:"user_id,omitempty" doc:"The ID of the end user of the work, from the token of the app. It is unique only in the app. It is absent if there was no user or the caller was anonymous."`
	Team            string            `json:"team,omitempty" doc:"The team in the token of the user: the name in the team:<name> category of usage_categories. It is absent if the token has no team."`
	UsageCategories []string          `json:"usage_categories" nullable:"false" doc:"The usage categories in the token. The team is one of them, as team:<name>."`
	AgentId         string            `json:"agent_id,omitempty" doc:"The ID of the agent of the work."`
	CallId          string            `json:"call_id,omitempty" doc:"The ID of the call of the work."`
	SessionId       string            `json:"session_id,omitempty" doc:"The ID of the session of the work."`
	Meter           string            `json:"meter" doc:"The type of work: a modality such as llm, stt, tts, sts, search, image, detection, decision_model, memory, knowledge or phone, or runtime or sandbox. More values can be added."`
	Provider        string            `json:"provider,omitempty" doc:"The provider of the work, for example openai."`
	Model           string            `json:"model,omitempty" doc:"The model of the work."`
	Label           string            `json:"label,omitempty" doc:"The name to show in place of provider and model. Only the model that the router selects for its own checks has it: guardrails, the prompt injection screen and turn-taking."`
	Purpose         string            `json:"purpose,omitempty" doc:"The purpose of the work in the request, for example subagent."`
	Quantities      map[string]int64  `json:"quantities" doc:"The quantities of the work, by price unit, for example input_tokens, output_tokens, audio_ms, seconds or bytes."`
	Attributes      map[string]string `json:"attributes,omitempty" doc:"The attributes that select the price or describe the work, for example country or direction."`
	Sku             string            `json:"sku,omitempty" doc:"The SKU of the price item of the work, as in getPrices. It does not change when the price changes. It is absent for work with no price item and for old work."`
	CostMicros      int64             `json:"cost_micros" doc:"The charge to the organization for the work, in millionths of a dollar."`
	Billable        bool              `json:"billable" doc:"If true, cost_micros counts against the credit and the limits of the organization."`
	Success         bool              `json:"success" doc:"If true, the work succeeded."`
	ErrorCode       string            `json:"error_code,omitempty" doc:"The error code if the work failed. With key_refused, the vendor refused the API key that the app stores for it (BYOK)."`
	Tags            map[string]string `json:"tags,omitempty" doc:"The cost labels of the request."`
}

func (*UsageEvent) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A unit of work that the router recorded for the organization."
	return schema
}

// UsageEventPage is one page of the organization's usage events, newest first.
type UsageEventPage struct {
	Items      []UsageEvent `json:"items" nullable:"false"`
	HasMore    bool         `json:"has_more"`
	NextCursor *string      `json:"next_cursor,omitempty" doc:"The cursor of the next page. It is absent on the last page."`
}

func (*UsageEventPage) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A page of the usage events of the organization, newest first by occurred_at, then by usage_id."
	return schema
}

// WindowSpend is what a subject spent in its current window of one interval.
type WindowSpend struct {
	Interval    LimitInterval `json:"interval"`
	WindowStart time.Time     `json:"window_start"`
	WindowEnd   time.Time     `json:"window_end"`
	SpentMicros int64         `json:"spent_micros"`
}

// Team is one of the organization's teams: one a limit names, or one this month's work
// carried. It has no members: each user's token names its team.
type Team struct {
	Name   string        `json:"name"`
	Apps   []string      `json:"apps" nullable:"false" doc:"The IDs of the apps with work of the team in this calendar month (UTC)."`
	Spent  []WindowSpend `json:"spent" nullable:"false" doc:"The spend of the team in the current daily, weekly, biweekly and monthly windows."`
	Limits []Limit       `json:"limits" nullable:"false" doc:"The spend limits of the team, in the organization and in each app."`
}

func (*Team) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A team of the organization: a team that has a spend limit, or a team with work in " +
		"this month. A team has no members: the token of each user contains the team."
	return schema
}

type accountResponse struct{ Body Account }

type listCreditsRequest struct {
	Limit  int    `query:"limit" minimum:"1" maximum:"100" doc:"The maximum number of entries on a page. Defaults to 50."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page."`
}

type creditPageResponse struct{ Body CreditPage }

type listUsageEventsRequest struct {
	Scope    optionalParam[SpendScope] `query:"scope" doc:"The scope of the events. With app, the list has the events of the calling app. With organization, it has the events of all apps of the organization. Defaults to app."`
	AppId    string                    `query:"app_id" maxLength:"255" doc:"The ID of an app. With scope=organization, the list has only the events of this app. With scope=app, it must be the ID of the calling app."`
	From     optionalParam[time.Time]  `query:"from" doc:"The start of the time range, inclusive."`
	To       optionalParam[time.Time]  `query:"to" doc:"The end of the time range, exclusive. It must be after from."`
	Meter    string                    `query:"meter" maxLength:"255" doc:"Only the events of this type of work, for example llm or runtime."`
	Origin   string                    `query:"origin" maxLength:"255" doc:"Only the events of this origin: a public API key, or an origin such as hook:chat for work that no key started."`
	UserId   string                    `query:"user_id" maxLength:"255" doc:"Only the events of this end user of the app. With scope=organization, you must also set app_id."`
	Team     string                    `query:"team" pattern:"^[A-Za-z0-9_.-]{1,59}$" doc:"Only the events of this team, from the team claim of the user tokens. You cannot set both team and category."`
	Category string                    `query:"category" doc:"Only the events with this usage category, from the user tokens. You cannot set both team and category."`
	Limit    int                       `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"The maximum number of events on a page."`
	Cursor   string                    `query:"cursor" doc:"The next_cursor of the previous page. Set the same filters as for the previous page."`

	// ApiKeyId is origin's old name, refused rather than ignored: a caller still sending it
	// would otherwise read every key's events as if they were one key's.
	ApiKeyId string `query:"api_key_id" hidden:"true"`
}

type usageEventPageResponse struct{ Body UsageEventPage }

// ListTeamsParams narrow a list of teams to one app.
type ListTeamsParams struct {
	AppId string `query:"app_id" doc:"The ID of an app. If you set it, the list has only the teams with work or limits in this app, with their spend and limits in this app."`
}

type manageListTeamsRequest struct {
	ListTeamsParams
	OrganizationId string `query:"organization_id" required:"true"`
}

type teamsResponse struct {
	Body []Team `nullable:"false"`
}

func (s *Server) registerAccount(app, manage *apirouting.Router) {
	serverSide := " A client device cannot call it."
	notEnabled := " If the deployment has no usage service, or the app is in no organization, the response is a 400. " +
		"A suspended organization can also call it."
	errs := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable}
	app.Get("/account", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getAccount",
		Summary:     "Get the account of the organization",
		Description: "Gets the account of the organization of the calling app: the balance, credit, spend, status, " +
			"tier, balance warning threshold and limits. The balance is the credit, less the spend and the amount " +
			"reserved for work in progress." + notEnabled + serverSide,
		Errors: errs,
	}, s.getAccount))
	app.Get("/account/credits", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listCredits",
		Summary:     "List the credit entries",
		Description: "Lists the credit entries of the organization, newest first: top-ups, grants, trial credit, refunds, disputes and adjustments." + notEnabled + serverSide,
		Errors:      errs,
	}, s.listCredits))
	app.Get("/usage/events", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listUsageEvents",
		Summary:     "List the usage events",
		Description: "Lists the usage events of the calling app, newest first by the time of the work, then by " +
			"usage_id. With scope=organization, the list has the events of all apps of the organization. For the " +
			"next page, set cursor and the same filters again. The newest events can appear after a short delay." +
			notEnabled + serverSide,
		Errors: errs,
	}, s.listUsageEvents))
	list := huma.Operation{
		OperationID: "listTeams",
		Summary:     "List the teams of the organization",
		Description: "Lists the teams of the organization by name: each team that has a spend limit or " +
			"work in this month. For each team, the list gives the apps with its work in this month, its spend in " +
			"each current window and its spend limits. A team has no members: the token of a user contains the team." +
			serverSide,
		Errors: errs,
	}
	app.Get("/teams", apirouting.LegacyHumaController(list, func(ctx context.Context, request *ListTeamsParams) (*teamsResponse, error) {
		organization, _, err := s.limitsCaller(ctx)
		if err != nil {
			return nil, err
		}
		return s.listTeams(ctx, organization, s.billedOrganization(ctx), request.AppId)
	}))
	list.OperationID = "manageListTeams"
	list.Description = strings.TrimSuffix(list.Description, serverSide) + " The organization has the ID in organization_id." +
		" Only Stream staff can call it, with a management JWT that has the scope `manage`."
	list.Tags, list.Security = []string{staffTag}, manageSecurity
	manage.Get("/teams", apirouting.LegacyHumaController(list, func(ctx context.Context, request *manageListTeamsRequest) (*teamsResponse, error) {
		if s.store == nil {
			return nil, errNoLimits
		}
		return s.listTeams(ctx, request.OrganizationId, true, request.AppId)
	}))
}

// accountCaller is the organization a customer's account read is about, refused when nothing
// bills it.
func (s *Server) accountCaller(ctx context.Context) (string, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return "", errMissingCustomer
	}
	organization := OrganizationFrom(ctx)
	if organization == "" || s.policies == nil {
		return "", errBillingNotEnabled
	}
	return organization, nil
}

func (s *Server) getAccount(ctx context.Context, _ *struct{}) (*accountResponse, error) {
	organization, err := s.accountCaller(ctx)
	if err != nil {
		return nil, err
	}
	read, ok, err := s.policies.Account(ctx, organization)
	if !ok {
		return nil, s.usageFailure(err, "account", organization)
	}
	held := s.policies.Held(organization)
	threshold, source := read.LowBalanceMicros, read.LowBalanceSource
	if source == "" {
		source = warningFromTier
	}
	if s.store != nil {
		own, err := s.store.Policies.Get(ctx, store.ScopeOrganization, organization)
		if err != nil {
			return nil, err
		}
		if own.BalanceWarningMicros != nil {
			threshold, source = own.BalanceWarningMicros, warningFromOrganizationPolicy
		}
	}
	balance := read.BalanceMicros - held.BalanceMicros
	account := Account{
		OrganizationId: organization, Status: string(read.Status), Tier: cmp.Or(read.OrganizationTier, read.Tier.Name),
		BalanceMicros: balance, GrantedMicros: read.GrantedMicros, TrialMicros: read.TrialMicros, Funded: read.Funded,
		SpentMicros:          read.SpentMicros,
		BalanceWarningSource: source, BalanceState: string(policy.StateOf(balance, threshold)),
		Limits: read.Limits, OwnLimits: read.OwnLimits,
		SpendHardLimit: hardLimitUsage(read.Limits, read.SpendWindows, held, time.Now()),
	}
	if threshold != nil {
		account.BalanceWarningMicros = *threshold
	}
	if len(account.OwnLimits) == 0 {
		account.OwnLimits = nil
	}
	return &accountResponse{Body: account}, nil
}

func (s *Server) listCredits(ctx context.Context, request *listCreditsRequest) (*creditPageResponse, error) {
	organization, err := s.accountCaller(ctx)
	if err != nil {
		return nil, err
	}
	limit := request.Limit
	if limit == 0 {
		limit = defaultCredits
	}
	read, ok, err := s.policies.Credits(ctx, organization, limit, request.Cursor)
	var refused *usage.StatusError
	if errors.As(err, &refused) && refused.Status == http.StatusBadRequest && request.Cursor != "" {
		return nil, errPageCursor
	}
	if !ok {
		return nil, s.usageFailure(err, "credits", organization)
	}
	page := CreditPage{Items: make([]CreditEntry, 0, len(read.Items)), HasMore: read.HasMore}
	for _, entry := range read.Items {
		page.Items = append(page.Items, CreditEntry{
			Id: entry.ID, Kind: string(entry.Kind), AmountMicros: entry.AmountMicros, Reference: entry.Reference, CreatedAt: entry.CreatedAt,
		})
	}
	if read.NextCursor != "" {
		page.NextCursor = &read.NextCursor
	}
	return &creditPageResponse{Body: page}, nil
}

func (s *Server) listUsageEvents(ctx context.Context, request *listUsageEventsRequest) (*usageEventPageResponse, error) {
	organization, err := s.accountCaller(ctx)
	if err != nil {
		return nil, err
	}
	if request.ApiKeyId != "" {
		return nil, errOriginRenamed
	}
	app, _ := CustomerFrom(ctx)
	query := usage.UsageQuery{
		AppID: app, Meter: request.Meter, Origin: request.Origin, UserID: request.UserId, Team: request.Team,
		Category: request.Category, Limit: request.Limit, Cursor: request.Cursor,
	}
	if scope := request.Scope.ptr(); scope != nil && *scope == spendScopeOrganization {
		query.AppID = request.AppId
	} else if request.AppId != "" && request.AppId != app {
		return nil, errOtherApp
	}
	if from := request.From.ptr(); from != nil {
		query.From = *from
	}
	if to := request.To.ptr(); to != nil {
		query.To = *to
	}
	switch {
	case query.UserID != "" && query.AppID == "":
		return nil, errUserWithoutApp
	case query.Team != "" && query.Category != "":
		return nil, errTeamAndCategory
	case !query.From.IsZero() && !query.To.IsZero() && !query.To.After(query.From):
		return nil, invalidRequest("to must be after from")
	}
	if query.Category != "" {
		if err := usage.CheckCategories([]string{query.Category}); err != nil {
			return nil, APIError{Type: ErrorTypeInvalidRequest, Code: codeInvalidUsageCategories, Message: err.Error()}
		}
	}
	read, ok, err := s.policies.Usage(ctx, organization, query)
	var refused *usage.StatusError
	if errors.As(err, &refused) && refused.Status == http.StatusBadRequest && request.Cursor != "" {
		return nil, errPageCursor
	}
	if !ok {
		return nil, s.usageFailure(err, "usage events", organization)
	}
	page := UsageEventPage{Items: make([]UsageEvent, 0, len(read.Items)), HasMore: read.HasMore}
	for _, event := range read.Items {
		page.Items = append(page.Items, toUsageEvent(event))
	}
	if read.NextCursor != "" {
		page.NextCursor = &read.NextCursor
	}
	return &usageEventPageResponse{Body: page}, nil
}

// toUsageEvent is the event as the organization's dashboard lists it, its team read off its
// categories.
func toUsageEvent(event usage.CustomerUsageEvent) UsageEvent {
	listed := UsageEvent{
		UsageId: event.UsageID.String(), OccurredAt: event.OccurredAt, AppId: event.AppID, Origin: event.Origin,
		UserId: event.UserID, UsageCategories: event.UsageCategories, AgentId: event.AgentID, CallId: event.CallID,
		SessionId: event.SessionID, Meter: event.Meter, Provider: event.Provider, Model: event.Model,
		Purpose: event.Purpose, Quantities: event.Quantities, Attributes: event.Attributes, Sku: event.SKU,
		CostMicros: event.CostMicros, Billable: event.Billable, Success: event.Success, ErrorCode: event.ErrorCode,
		Tags: event.Tags,
	}
	// A customer's own /v1/classify request is no check of the router's: it named its model.
	if event.Purpose != decisionrouter.PurposeClassify {
		listed.Label = checksLabelFor(event.Meter)
	}
	if listed.UsageCategories == nil {
		listed.UsageCategories = []string{}
	}
	if listed.Quantities == nil {
		listed.Quantities = map[string]int64{}
	}
	for _, category := range listed.UsageCategories {
		if team, ok := usage.TeamOf(category); ok {
			listed.Team = team
			break
		}
	}
	return listed
}

// usageFailure returns the error for a failed request to the usage service. With no usage
// service, it returns 400 not_configured. Otherwise it logs the request and returns 503.
func (s *Server) usageFailure(err error, read, organization string) error {
	if err == nil {
		return errBillingNotEnabled
	}
	s.logger.Error("could not read an organization's "+read+" from the usage service", "organization", organization, "error", err)
	return errUsageUnavailable
}

// teamSpend is what one team spent, across the organization or within one app, in each
// interval's current window, and the apps whose work carried it this month.
type teamSpend struct {
	spent map[usage.Interval]int64
	apps  map[string]map[usage.Interval]int64
	// carried are the apps whose work carried it this month.
	carried map[string]bool
}

// listTeams is every team of the organization a limit names or this month's work carried, by
// name: within app alone when it is set.
func (s *Server) listTeams(ctx context.Context, organization string, billed bool, app string) (*teamsResponse, error) {
	if s.store == nil {
		return nil, errNoLimits
	}
	now := time.Now()
	limits, err := s.store.Limits.SelectOf(ctx, []string{organization})
	if err != nil {
		return nil, err
	}
	spent, err := s.teamSpend(ctx, organization, billed, now)
	if err != nil {
		return nil, err
	}
	limited := map[string][]store.Limit{}
	for _, row := range limits {
		name, ok := usage.TeamOf(row.Category)
		if !ok || (app != "" && (row.Subject != usage.SubjectAppCategory || row.AppID != app)) {
			continue
		}
		limited[name] = append(limited[name], row)
	}
	names := map[string]bool{}
	for name := range limited {
		names[name] = true
	}
	for name, team := range spent {
		if (app == "" && len(team.carried) > 0) || team.carried[app] {
			names[name] = true
		}
	}
	teams := make([]Team, 0, len(names))
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range names {
			if !yield(name) {
				return
			}
		}
	}) {
		team := Team{Name: name, Apps: []string{}, Limits: []Limit{}}
		found := spent[name]
		windows := map[usage.Interval]int64{}
		if found != nil {
			windows = found.spent
			if app != "" {
				windows = found.apps[app]
			}
			for carried := range found.carried {
				if app == "" || carried == app {
					team.Apps = append(team.Apps, carried)
				}
			}
			slices.Sort(team.Apps)
		}
		for _, interval := range usage.Intervals {
			start, end := usage.Window(interval, now)
			team.Spent = append(team.Spent, WindowSpend{Interval: LimitInterval(interval), WindowStart: start, WindowEnd: end, SpentMicros: windows[interval]})
		}
		rows := limited[name]
		slices.SortFunc(rows, func(a, b store.Limit) int { return cmp.Compare(a.ID, b.ID) })
		for _, row := range rows {
			team.Limits = append(team.Limits, toLimit(row, limits))
		}
		teams = append(teams, team)
	}
	return &teamsResponse{Body: teams}, nil
}

// teamSpend is what each team of the organization spent in the current windows, by name: from
// the usage service when it bills the organization, else summed from the request rows.
func (s *Server) teamSpend(ctx context.Context, organization string, billed bool, now time.Time) (map[string]*teamSpend, error) {
	teams := map[string]*teamSpend{}
	team := func(name string) *teamSpend {
		if teams[name] == nil {
			teams[name] = &teamSpend{spent: map[usage.Interval]int64{}, apps: map[string]map[usage.Interval]int64{}, carried: map[string]bool{}}
		}
		return teams[name]
	}
	current := func(window usage.WindowSpend) bool {
		start, _ := usage.Window(window.Interval, now)
		return window.WindowStart.Equal(start)
	}
	if billed && s.policies != nil {
		read, ok, err := s.policies.Teams(ctx, organization)
		if err != nil {
			return nil, s.usageFailure(err, "teams", organization)
		}
		if ok {
			for _, spent := range read.Teams {
				found := team(spent.Team)
				for _, window := range spent.Windows {
					if current(window) {
						found.spent[window.Interval] = window.SpentMicros
					}
				}
				for _, app := range spent.Apps {
					found.carried[app.AppID] = true
					found.apps[app.AppID] = map[usage.Interval]int64{}
					for _, window := range app.Windows {
						if current(window) {
							found.apps[app.AppID][window.Interval] = window.SpentMicros
						}
					}
				}
			}
			return teams, nil
		}
	}
	since := make([]time.Time, len(usage.Intervals))
	for i, interval := range usage.Intervals {
		since[i], _ = usage.Window(interval, now)
	}
	month, _ := usage.Window(usage.Monthly, now)
	rows, err := s.store.Spend.Teams(ctx, organization, since, month, billed)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		name, _ := usage.TeamOf(row.Category)
		found := team(name)
		if found.apps[row.AppID] == nil {
			found.apps[row.AppID] = map[usage.Interval]int64{}
		}
		for i, interval := range usage.Intervals {
			found.spent[interval] += row.Spent[i]
			found.apps[row.AppID][interval] += row.Spent[i]
		}
		if row.ThisMonth {
			found.carried[row.AppID] = true
		}
	}
	return teams, nil
}
