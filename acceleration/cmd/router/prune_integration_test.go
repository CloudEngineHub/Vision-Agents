//go:build integration

package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store/storetest"
)

// PruneSuite runs the async worker's hourly prune against a database of its own.
type PruneSuite struct {
	storetest.Suite
}

func TestPruneSuite(t *testing.T) {
	storetest.RunParallel(t, "router_prune", 1, func() *PruneSuite { return new(PruneSuite) })
}

// The hourly prune deletes the consents that expired, used by a callback or not, and keeps the consents that have
// not.
func (s *PruneSuite) TestTheHourlyPruneDeletesExpiredConsents() {
	db := s.Store.GlobalDB()
	_, err := db.ExecContext(s.Ctx, `INSERT INTO connector_connections (id, customer_id, connector_id, definition_revision, owner_type, auth_scheme)
		VALUES ('connection-prune', 'app-prune', 'custom_prune', 1, 'app', 'oauth2_code')`)
	s.Require().NoError(err)
	_, err = db.ExecContext(s.Ctx, `INSERT INTO connector_authorization_attempts
		(id, customer_id, connection_id, kind, state_hash, attempt_sealed, kek_version, expires_at, consumed_at) VALUES
		('attempt-expired-used', 'app-prune', 'connection-prune', 'consent', 'hash-expired-used', '\x01', 1, now() - interval '1 second', now()),
		('attempt-expired-unused', 'app-prune', 'connection-prune', 'consent', 'hash-expired-unused', '\x01', 1, now() - interval '1 second', NULL),
		('attempt-live', 'app-prune', 'connection-prune', 'consent', 'hash-live', '\x01', 1, now() + interval '10 minutes', now())`)
	s.Require().NoError(err)
	consents, err := api.NewServer(api.Options{Permissions: testPermissions, Routers: map[routing.Modality]routing.Inspector{routing.LLM: noModels{}},
		Store: s.Store})
	s.Require().NoError(err)

	s.Require().NoError(pruneDataChangesOnce(s.Ctx, s.Store, consents, 7*24*time.Hour, slog.New(slog.DiscardHandler)))

	var left []string
	s.Require().NoError(db.NewSelect().Table("connector_authorization_attempts").Column("id").Scan(s.Ctx, &left))
	s.Equal([]string{"attempt-live"}, left)
}

// noModels is a router that serves no model. The API server needs one, and the prune never reads it.
type noModels struct{}

func (noModels) Modality() routing.Modality                    { return routing.LLM }
func (noModels) Config() routing.ModalityConfig                { return routing.ModalityConfig{} }
func (noModels) Providers(context.Context) []routing.Candidate { return nil }
func (noModels) Resolve(context.Context, string, []string) ([]routing.Candidate, error) {
	return nil, nil
}
func (noModels) InRegion(context.Context, string, string, []string) (bool, error) { return false, nil }
func (noModels) Meets(context.Context, string, string, string, options.DataPolicy) (bool, error) {
	return false, nil
}
