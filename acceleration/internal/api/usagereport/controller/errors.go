package controller

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
)

// ErrNoUsageReport is the answer on a deployment that has no usage service.
var ErrNoUsageReport = apierr.NotConfigured("usage", "this deployment has no usage service, so it cannot read the usage or the credit reports: send the request to a deployment that has one")

const cursorMismatch = "cursor does not match this request: set cursor to the next_cursor of the previous page, with the same "

var (
	errUsageCursor    = apierr.InvalidRequest(cursorMismatch + "from, to and organization_tier")
	errCreditCursor   = apierr.InvalidRequest(cursorMismatch + "from and to")
	errUsageAbandoned = apierr.InvalidRequest("the caller stopped the request before the report was read")
)
