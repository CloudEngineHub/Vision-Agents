package controller

import (
	"context"
	"net/http"

	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport/payload"
)

// ListCreditsByDay returns the credit every organization got over a range of UTC days, by kind,
// as the usage service sums it.
type ListCreditsByDay struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.ListCreditsByDayInput, *payload.ListCreditsByDayOutput] = ListCreditsByDay{}

func (ListCreditsByDay) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "listCreditsByDay",
		Summary: "List the credit of all organizations per day",
		Description: "Lists the credit entries of all organizations for each UTC day from `from` to `to`, summed by kind. " +
			"Each item is one day, organization and kind, with the sum in micros of a US dollar and the number of entries. " +
			"A day with no credit entries has no items. " +
			"An entry counts on the UTC day its write started. A write that starts just before midnight and ends after it counts on the earlier day, so the total of a past day can still change.\n\n" +
			"If the deployment has no usage service, the response is a 400 with the code not_configured. " +
			"If the usage service does not answer, the response is a 503.\n\n" +
			"Only Stream staff can call it, with a management JWT that has the scope `manage` or `activity:read`.",
		Tags:              []string{apiauth.StaffTag},
		StatusDescription: "A page of the credit of all organizations per day",
		Errors: map[int]string{
			http.StatusBadRequest:         "",
			http.StatusUnauthorized:       "",
			http.StatusForbidden:          "",
			http.StatusServiceUnavailable: "",
		},
	}
}

func (c ListCreditsByDay) Handle(ctx context.Context, in *payload.ListCreditsByDayInput) (*payload.ListCreditsByDayOutput, error) {
	query := dayQuery(in.From, in.To, in.Limit, in.Cursor)
	// failure gets ctx and not the page context: a request that hit the page timeout is a failure,
	// and only a caller that left is not.
	page, cancel := context.WithTimeout(ctx, c.Deps.ReportTimeout())
	defer cancel()
	read, err := c.Deps.Policies().CreditDays(page, query)
	if err != nil {
		return nil, creditReport.failure(ctx, c.Deps.Logger(), err, in.Cursor != "")
	}
	answer := payload.CreditDayPage{Items: make([]payload.CreditDay, 0, len(read.Items)), HasMore: read.HasMore}
	for _, item := range read.Items {
		answer.Items = append(answer.Items, payload.CreditDay{
			OrganizationId: item.OrganizationID, Day: item.Day, Kind: string(item.Kind), AmountMicros: item.AmountMicros, Entries: item.Entries,
		})
	}
	if read.HasMore {
		answer.NextCursor = &read.NextCursor
	}
	return &payload.ListCreditsByDayOutput{Body: answer}, nil
}
