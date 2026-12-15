package controller

import (
	"context"
	"net/http"

	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport/payload"
)

// ListUsageByDay returns what every organization's apps used and cost over a range of UTC days,
// as the usage service sums it.
type ListUsageByDay struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.ListUsageByDayInput, *payload.ListUsageByDayOutput] = ListUsageByDay{}

func (ListUsageByDay) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "listUsageByDay",
		Summary: "List the usage of all organizations per day",
		Description: "Lists the usage of all organizations for each UTC day from `from` to `to`. " +
			"Each item is one day, organization, app, meter, provider, model, byok and organization_tier, " +
			"with what the organization was charged and what the provider charged. A day with no usage has no items. " +
			"The totals of a past day can still grow, because usage events can arrive after the day ends.\n\n" +
			"If the deployment has no usage service, the response is a 400 with the code not_configured. " +
			"If the usage service does not answer, the response is a 503.\n\n" +
			"Only Stream staff can call it, with a management JWT that has the scope `manage` or `activity:read`.",
		Tags:              []string{apiauth.StaffTag},
		StatusDescription: "A page of the usage of all organizations per day",
		Errors: map[int]string{
			http.StatusBadRequest:         "",
			http.StatusUnauthorized:       "",
			http.StatusForbidden:          "",
			http.StatusServiceUnavailable: "",
		},
	}
}

func (c ListUsageByDay) Handle(ctx context.Context, in *payload.ListUsageByDayInput) (*payload.ListUsageByDayOutput, error) {
	query := dayQuery(in.From, in.To, in.Limit, in.Cursor)
	// failure reads ctx, not the page's deadline: only a caller that left is not a failure.
	page, cancel := context.WithTimeout(ctx, c.Deps.ReportTimeout())
	defer cancel()
	read, err := c.Deps.Policies().UsageDays(page, query, in.OrganizationTier.Value)
	if err != nil {
		return nil, usageReport.failure(ctx, c.Deps.Logger(), err, in.Cursor != "")
	}
	answer := payload.UsageDayPage{Items: make([]payload.UsageDay, 0, len(read.Items)), HasMore: read.HasMore}
	for _, item := range read.Items {
		answer.Items = append(answer.Items, payload.UsageDay{
			OrganizationId: item.OrganizationID, AppId: item.AppID, Day: item.Day, Meter: item.Meter,
			Provider: item.Provider, Model: item.Model, Byok: item.BYOK, OrganizationTier: item.OrganizationTier,
			ChargedMicros: item.ChargedMicros, VendorCostMicros: item.VendorCostMicros,
			InputTokens: item.InputTokens, CachedInputTokens: item.CachedInputTokens, CacheWriteInputTokens: item.CacheWriteInputTokens,
			OutputTokens: item.OutputTokens, AudioMs: item.AudioMs, Characters: item.Characters, Requests: item.Requests,
		})
	}
	if read.HasMore {
		answer.NextCursor = &read.NextCursor
	}
	return &payload.ListUsageByDayOutput{Body: answer}, nil
}
