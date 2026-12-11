//go:build integration

package store

func (s *StoreSuite) TestAScopeSubsetPutAgainReplacesItsOneRow() {
	first := &ConnectorScopeSubset{CustomerID: "acme-app", ConnectorID: "slack", Scopes: []string{"chat:write"}}
	s.Require().NoError(s.store.ConnectorScopeSubsets.Upsert(s.ctx, first))
	s.Require().NoError(s.store.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{
		CustomerID: "acme-app", ConnectorID: "slack", Scopes: []string{"files:read", "chat:write"}}))

	var found ConnectorScopeSubset
	queries := s.countQueries(func() {
		var err error
		found, err = s.store.ConnectorScopeSubsets.Get(s.ctx, "acme-app", "slack")
		s.Require().NoError(err)
	})

	s.Equal(1, queries)
	s.Equal([]string{"files:read", "chat:write"}, found.Scopes)
	s.True(found.CreatedAt.Equal(first.CreatedAt), "the row is the first put's")
	var rows int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx, "SELECT count(*) FROM connector_scope_subsets").Scan(&rows))
	s.Equal(1, rows)
}

func (s *StoreSuite) TestAScopeSubsetIsOnlyItsOwnCustomersAndConnectors() {
	s.Require().NoError(s.store.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{
		CustomerID: "acme-app", ConnectorID: "slack", Scopes: []string{"chat:write"}}))

	_, otherCustomer := s.store.ConnectorScopeSubsets.Get(s.ctx, "other-app", "slack")
	_, otherConnector := s.store.ConnectorScopeSubsets.Get(s.ctx, "acme-app", "github")
	s.Require().NoError(s.store.ConnectorScopeSubsets.Delete(s.ctx, "other-app", "slack"))
	_, kept := s.store.ConnectorScopeSubsets.Get(s.ctx, "acme-app", "slack")

	s.ErrorIs(otherCustomer, ErrNoConnectorScopeSubset)
	s.ErrorIs(otherConnector, ErrNoConnectorScopeSubset)
	s.NoError(kept, "another customer's delete leaves it")
}

func (s *StoreSuite) TestAnEmptyScopeSubsetIsRefusedAndNothingIsStored() {
	err := s.store.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{CustomerID: "acme-app", ConnectorID: "slack"})

	var invalid *ValidationError
	s.Require().ErrorAs(err, &invalid)
	s.Equal("scopes", invalid.Field)
	_, err = s.store.ConnectorScopeSubsets.Get(s.ctx, "acme-app", "slack")
	s.ErrorIs(err, ErrNoConnectorScopeSubset)
}

// The table refuses an empty list from a writer outside the store, such as a psql session.
func (s *StoreSuite) TestTheTableRefusesAnEmptyScopeList() {
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"INSERT INTO connector_scope_subsets (customer_id, connector_id, scopes) VALUES ('acme-app', 'slack', '[]'::jsonb)")

	s.ErrorContains(err, "connector_scope_subsets_scopes_check")
}

func (s *StoreSuite) TestDeletingAScopeSubsetRemovesItAndAGoneOneIsNoError() {
	s.Require().NoError(s.store.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{
		CustomerID: "acme-app", ConnectorID: "slack", Scopes: []string{"chat:write"}}))

	s.Require().NoError(s.store.ConnectorScopeSubsets.Delete(s.ctx, "acme-app", "slack"))
	s.Require().NoError(s.store.ConnectorScopeSubsets.Delete(s.ctx, "acme-app", "slack"))

	_, err := s.store.ConnectorScopeSubsets.Get(s.ctx, "acme-app", "slack")
	s.ErrorIs(err, ErrNoConnectorScopeSubset)
}

func (s *StoreSuite) TestDeletingAnotherConnectorsScopeSubsetLeavesThisOne() {
	s.Require().NoError(s.store.ConnectorScopeSubsets.Upsert(s.ctx, &ConnectorScopeSubset{
		CustomerID: "acme-app", ConnectorID: "slack", Scopes: []string{"chat:write"}}))

	s.Require().NoError(s.store.ConnectorScopeSubsets.Delete(s.ctx, "acme-app", "github"))

	_, err := s.store.ConnectorScopeSubsets.Get(s.ctx, "acme-app", "slack")
	s.NoError(err)
}
