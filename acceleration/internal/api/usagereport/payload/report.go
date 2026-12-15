package payload

import (
	"context"
	"fmt"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// DayRange is the range of UTC days a report reads.
type DayRange struct {
	From time.Time `query:"from" timeFormat:"2006-01-02" required:"true" doc:"The first UTC day, as YYYY-MM-DD."`
	To   time.Time `query:"to" timeFormat:"2006-01-02" required:"true" doc:"The last UTC day, as YYYY-MM-DD. It must not be before from. The range between from and to must have 31 days or fewer."`
}

// The paths of the two fields in a refusal, as exception_fields writes a query parameter.
const (
	fromField = "query.from"
	toField   = "query.to"
)

// Validate refuses a range that the usage service would refuse, so the caller gets a 400 that
// names the field instead of a 503.
func (r DayRange) Validate(context.Context) error {
	var refusals []*field.Error
	// The usage service refuses a day before year 1, since Postgres has no such day.
	if r.From.Year() < 1 {
		refusals = append(refusals, field.Invalid(fromField, "from must be 0001-01-01 or later", nil))
	}
	switch {
	case r.To.Before(r.From):
		refusals = append(refusals, field.Invalid(toField, "to must not be before from", nil))
	case r.To.Sub(r.From) >= usage.MaxReportDays*24*time.Hour:
		refusals = append(refusals, field.Invalid(toField, fmt.Sprintf("the range between from and to must have %d days or fewer", usage.MaxReportDays), nil))
	}
	return field.List(refusals...).Err()
}

// PageLimit is the size of a page of a report.
type PageLimit struct {
	Limit int `query:"limit" minimum:"1" maximum:"500" doc:"The maximum number of items on the page. Defaults to 500."`
}
