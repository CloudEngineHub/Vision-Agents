package payload

// CreditDay is the credit entries of one kind that an organization got on one UTC day.
type CreditDay struct {
	OrganizationId string `json:"organization_id" doc:"The ID of the organization."`
	Day            string `json:"day" format:"date" doc:"The UTC day, as YYYY-MM-DD."`
	Kind           string `json:"kind" enum:"top_up,grant,trial,refund,dispute,dispute_reversal,adjustment" doc:"The kind of the credit entries, such as top_up for credit the organization paid for or grant for credit Stream gave."`
	AmountMicros   int64  `json:"amount_micros" doc:"The sum of the entries, in micros of a US dollar. The sum is below 0 for a refund or a dispute, and can be below 0 for an adjustment."`
	Entries        int64  `json:"entries" doc:"The number of credit entries."`
}

// CreditDayPage is a page of every organization's credit per UTC day.
type CreditDayPage struct {
	Items      []CreditDay `json:"items" nullable:"false" doc:"One item for each UTC day, organization and credit kind, sorted by day, then organization, then kind."`
	HasMore    bool        `json:"has_more" doc:"If true, another page follows and next_cursor is set."`
	NextCursor *string     `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor, with the same from and to. It is absent on the last page."`
}

type ListCreditsByDayInput struct {
	DayRange
	PageLimit
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. Set the same from and to as for the previous page."`
}

type ListCreditsByDayOutput struct {
	Body CreditDayPage
}
