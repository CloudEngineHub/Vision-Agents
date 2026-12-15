// Package controller holds the usage report operations.
package controller

import (
	"log/slog"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
)

// Deps is what the usage report controllers need. usagereport.Deps implements it.
//
// Policies is nil when the deployment has no policy enforcer. The route then answers not_configured
// before a controller runs.
type Deps interface {
	Policies() *policy.Enforcer
	ReportTimeout() time.Duration
	Logger() *slog.Logger
}
