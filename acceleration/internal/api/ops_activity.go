package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// defaultActivityPage is how many rows a page of every organization's activity holds when the
// caller names no limit: a day of a few hundred organizations in a few pages. A judgement, not
// a measurement.
const defaultActivityPage = 500

var (
	errActivitySpan    = invalidRequest(fmt.Sprintf("the range between from and to must have %d days or fewer", store.ActivityKeepDays))
	errActivityFilters = invalidRequest("the cursor is for a different from, to, org_id or app_id: set the values of the previous page")
	errActivityText    = func(field string) error { return invalidRequest(field + " must be UTF-8 text with no NUL characters") }
)

// isActivityText is whether text is one the query reads as it is: bun drops a NUL from a value
// and Postgres refuses bytes that are not UTF-8, so such an id would read another one's rows.
func isActivityText(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// activityFilters is what a page of listActivity was read with, kept in its cursor so that the
// next page is read with the same.
type activityFilters struct {
	From           string `json:"f"`
	To             string `json:"t"`
	OrganizationID string `json:"fo,omitempty"`
	AppID          string `json:"fa,omitempty"`
}

// activityCursor is where a page of listActivity ended, and what it was read with.
type activityCursor struct {
	store.ActivityPosition
	Filters activityFilters `json:"q"`
}

// ActivityDay is what one app of an organization did in one area of the API from one client on
// one UTC day.
type ActivityDay struct {
	OrganizationId string `json:"organization_id" doc:"The ID of the organization of the app when the router last wrote the row."`
	AppId          string `json:"app_id" doc:"The ID of the app."`
	Day            string `json:"day" format:"date" doc:"The UTC day, as YYYY-MM-DD."`
	ActivityArea
}

// OrganizationProgress is how far one organization got with Agents.
type OrganizationProgress struct {
	OrganizationId string            `json:"organization_id" doc:"The ID of the organization."`
	FurthestStep   ActivityStep      `json:"furthest_step" doc:"The furthest step of the organization in the range between from and to. The router reads it from all rows of the organization, also if you set app_id."`
	Steps          []ActivityStepDay `json:"steps" nullable:"false" doc:"The steps where the apps of the organization had an answered request, in the order of furthest_step. Each step has the first day of such a request. The router reads them from all stored days, not from the range only. If you set app_id, the router still reads the rows of all apps."`
	Funded         *bool             `json:"funded,omitempty" doc:"If true, the organization got credit that is not trial credit, also if it spent that credit. It is false for an organization with only trial credit, with no credit or with no account. The value is for the time of the request, not for to."`
}

// ActivityPage is a page of every organization's activity.
type ActivityPage struct {
	Items         []ActivityDay          `json:"items" nullable:"false" doc:"One item for each organization, day, app, area and client, sorted in this order."`
	Organizations []OrganizationProgress `json:"organizations" nullable:"false" doc:"The organizations of the items, sorted by ID. An organization with items on two pages is on the two pages."`
	HasMore       bool                   `json:"has_more"`
	NextCursor    *string                `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor, with the same from, to, org_id and app_id. It is absent on the last page."`
}

type listActivityRequest struct {
	From   time.Time             `query:"from" timeFormat:"2006-01-02" required:"true" doc:"The first UTC day, as YYYY-MM-DD."`
	To     time.Time             `query:"to" timeFormat:"2006-01-02" required:"true" doc:"The last UTC day, as YYYY-MM-DD. It must not be before from. The range between from and to must have 400 days or fewer."`
	OrgId  optionalParam[string] `query:"org_id" doc:"Only the rows of the organization with this ID. If the value is empty, the router does not filter the rows."`
	AppId  optionalParam[string] `query:"app_id" doc:"Only the rows of the app with this ID. If the value is empty, the router does not filter the rows."`
	Limit  int                   `query:"limit" minimum:"1" maximum:"1000" doc:"The maximum number of items on the page. Defaults to 500."`
	Cursor string                `query:"cursor" doc:"The next_cursor of the previous page. Set the same from, to, org_id and app_id as for the previous page."`
}

type listActivityResponse struct{ Body ActivityPage }

// listActivity returns a page of what every organization's apps did over a range of UTC days,
// with how far each organization on the page got.
func (s *Server) listActivity(ctx context.Context, request *listActivityRequest) (*listActivityResponse, error) {
	if s.store == nil {
		return nil, errNoActivity
	}
	if request.To.Before(request.From) {
		return nil, apierr.ErrToBeforeFrom
	}
	if request.To.Sub(request.From) >= store.ActivityKeepDays*24*time.Hour {
		return nil, errActivitySpan
	}
	if !isActivityText(request.OrgId.Value) {
		return nil, errActivityText("org_id")
	}
	if !isActivityText(request.AppId.Value) {
		return nil, errActivityText("app_id")
	}
	filters := activityFilters{
		From: request.From.Format(time.DateOnly), To: request.To.Format(time.DateOnly),
		OrganizationID: request.OrgId.Value, AppID: request.AppId.Value,
	}
	cursor, err := decodeCursor[activityCursor](&request.Cursor)
	if err == nil && cursor != nil {
		_, err = time.Parse(time.DateOnly, cursor.Day)
		if !isActivityText(cursor.OrganizationID) || !isActivityText(cursor.AppID) ||
			!isActivityText(cursor.Area) || !isActivityText(cursor.Client) {
			err = errBadCursor
		}
	}
	if err != nil {
		return nil, invalidRequest(errBadCursor.Error())
	}
	var after *store.ActivityPosition
	if cursor != nil {
		if cursor.Filters != filters {
			return nil, errActivityFilters
		}
		after = &cursor.ActivityPosition
	}

	limit := cmp.Or(request.Limit, defaultActivityPage)
	rows, err := s.store.Activities.Select(ctx, store.ActivityFilter{
		From: request.From, To: request.To, OrganizationID: filters.OrganizationID, AppID: filters.AppID,
	}, after, limit+1)
	if err != nil {
		return nil, err
	}
	kept, more := page(rows, limit)
	answer := ActivityPage{Items: make([]ActivityDay, 0, len(kept)), HasMore: more}
	var organizations []string
	for _, row := range kept {
		answer.Items = append(answer.Items, ActivityDay{
			OrganizationId: row.OrganizationID, AppId: row.AppID, Day: row.Day.Format(time.DateOnly), ActivityArea: ActivityArea(row.ActivityArea),
		})
		if len(organizations) == 0 || organizations[len(organizations)-1] != row.OrganizationID {
			organizations = append(organizations, row.OrganizationID)
		}
	}
	if answer.Organizations, err = s.organizationProgress(ctx, organizations, request.From, request.To); err != nil {
		return nil, err
	}
	s.markFunded(ctx, answer.Organizations, organizations)
	if more {
		last := kept[len(kept)-1]
		answer.NextCursor = encodeCursor(activityCursor{ActivityPosition: store.ActivityPosition{
			OrganizationID: last.OrganizationID, Day: last.Day.Format(time.DateOnly), AppID: last.AppID, Area: last.Area, Client: last.Client,
		}, Filters: filters})
	}
	return &listActivityResponse{Body: answer}, nil
}

// organizationProgress is how far each of organizations, sorted, got: the furthest step from
// from to to, and every step it ever reached with its first day.
func (s *Server) organizationProgress(ctx context.Context, organizations []string, from, to time.Time) ([]OrganizationProgress, error) {
	areas, err := s.store.Activities.OrganizationAreas(ctx, organizations, from, to)
	if err != nil {
		return nil, err
	}
	days, err := s.store.Activities.OrganizationDays(ctx, organizations, from, to, []string{activity.AreaConversations, activity.AreaModelAPI})
	if err != nil {
		return nil, err
	}
	sums := make(map[string][]store.ActivityArea, len(organizations))
	firsts := make(map[string][]store.ActivityAreaDay, len(organizations))
	for _, area := range areas {
		sums[area.OrganizationID] = append(sums[area.OrganizationID], store.ActivityArea{Area: area.Area, Requests: area.Requests, Refused: area.Refused})
		if area.FirstAnswered != nil {
			firsts[area.OrganizationID] = append(firsts[area.OrganizationID], store.ActivityAreaDay{Area: area.Area, Day: *area.FirstAnswered})
		}
	}
	progress := make([]OrganizationProgress, 0, len(organizations))
	for _, organization := range organizations {
		progress = append(progress, OrganizationProgress{
			OrganizationId: organization, FurthestStep: furthestStep(sums[organization], days[organization]),
			Steps: reachedSteps(firsts[organization]),
		})
	}
	return progress, nil
}

// markFunded sets funded on each organization of progress, from one read of the usage service
// for organizations, the ids progress holds. A deployment without one, or a service that did not answer, leaves it unset: how far
// the organizations got is still worth answering.
func (s *Server) markFunded(ctx context.Context, progress []OrganizationProgress, organizations []string) {
	funded, ok, err := s.policies.Funded(ctx, organizations)
	if err != nil {
		s.logger.Error("could not read whether organizations are funded from the usage service", "organizations", len(organizations), "error", err)
	}
	if !ok {
		return
	}
	for i := range progress {
		value := funded[progress[i].OrganizationId]
		progress[i].Funded = &value
	}
}

// registerActivity declares Stream staff's read of every organization's activity.
func (s *Server) registerActivity(route *apirouting.Router) {
	route.Get("/activity", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listActivity",
		Summary:     "List the activity of all organizations",
		Description: "Lists the activity of the apps of all organizations on each UTC day in the range between from and to: " +
			"one item for each organization, day, app, area of the API and client, from the rows that have an organization. " +
			"The page also has the progress of each of its organizations, from the rows of the organization. " +
			"For apps that stayed in the organization, it is the same as in getOrganizationActivity. " +
			"org_id and app_id filter the items. They do not filter the progress. The router stores rows for 400 days. " +
			"The counts of the current UTC day increase until the day ends, so set to to the day before. " +
			"If the deployment has no usage service or the service did not answer, no organization of the page has funded.\n\n" +
			"Use these definitions for a dashboard:\n\n" +
			"- Tried: at least one answered request in agent_setup or a later step of steps. " +
			"dashboard_reads is not such a step. It has the pages of the dashboard, a GET of a route in a step area, " +
			"a search of the sessions or the audit log, and changes to policies, settings and spend limits, from all clients.\n" +
			"- API calls: answered requests (requests minus refused) of all areas except dashboard_reads, hooks_in " +
			"and webhooks_out. hooks_in has the hooks from vendors, and webhooks_out has the deliveries of the router. " +
			"The client of an item shows who made the requests: the dashboard, the SDK, the CLI or the API. " +
			"To get only the requests of the dashboard, filter dashboard_reads by the client dashboard. The client router is work " +
			"that the router did for the app, for example the run of a scheduled task, a call of a campaign or a simulation run.\n" +
			"- Production: funded is true for the organization. On 5 of the last 7 UTC days, an item of conversations " +
			"has more requests than refused.\n" +
			"- Churned: the organization was in production, and then had no answered request in conversations or " +
			"model_api for 30 days.\n\n" +
			"Only Stream staff can call it, with a management JWT that has the scope `manage` or `activity:read`.",
		Tags:      []string{staffTag},
		Security:  activitySecurity,
		Responses: map[string]*huma.Response{"200": {Description: "A page of the activity of all organizations"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listActivity))
}
