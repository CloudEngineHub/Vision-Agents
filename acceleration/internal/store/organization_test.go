//go:build integration

package store

import (
	"time"

	"github.com/google/uuid"
)

func (s *StoreSuite) TestAnOrganizationNeedsANameAndIsGivenAnID() {
	s.Error(s.store.Organizations.Insert(s.ctx, &Organization{}))

	first, second := Organization{Name: "acme"}, Organization{Name: "acme"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &first))
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &second))
	s.NotEmpty(first.ID)
	s.NotEqual(first.ID, second.ID, "a name is not an organization's identity")
}

func (s *StoreSuite) TestOrganizationQueryBudgets() {
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Insert(s.ctx, &Organization{Name: "acme"})) }))
}

func (s *StoreSuite) TestAnOrganizationHasTheTierItWasLastWrittenWith() {
	id := "org-" + uuid.NewString()
	tier, err := s.store.Organizations.Tier(s.ctx, id)
	s.Require().NoError(err)
	s.Empty(tier, "an organization nobody wrote has none")

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-a"}))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-b"}))

	tier, err = s.store.Organizations.Tier(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-b", tier)
}

func (s *StoreSuite) TestUpsertingAnOrganizationChangesItsNameAndTierAndKeepsWhenItWasCreated() {
	id := "org-" + uuid.NewString()
	first := Organization{ID: id, Name: "before", Tier: "tier-a"}
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &first))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "after", Tier: ""}))

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("after", got.Name)
	s.Empty(got.Tier, "a tier left out is cleared")
	s.WithinDuration(first.CreatedAt, got.CreatedAt, time.Millisecond)
}

func (s *StoreSuite) TestEnsuringAnOrganizationChangesNothingItAlreadyHas() {
	id := "org-" + uuid.NewString()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-a"}))

	s.Require().NoError(s.store.Organizations.Ensure(s.ctx, id))

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("acme", got.Name)
	s.Equal("tier-a", got.Tier)
	_, err = s.store.Organizations.Get(s.ctx, "org-"+uuid.NewString())
	s.ErrorIs(err, ErrNoOrganization)
}

func (s *StoreSuite) TestNamingAnOrganizationAddsItOrRenamesItAndKeepsItsTier() {
	id := "org-" + uuid.NewString()
	s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "acme"))
	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("acme", got.Name, "an organization nobody wrote is added")

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-a"}))
	s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "Acme Inc"))
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("Acme Inc", got.Name)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestNamingAnOrganizationWritesOnlyANameThisProcessDidNotWrite() {
	id := "org-" + uuid.NewString()
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "acme")) }))
	s.Equal(0, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "acme")) }))
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "Acme Inc")) }))
	s.Equal(0, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "")) }),
		"no name is no write")
}

func (s *StoreSuite) TestOrganizationTierQueryBudgets() {
	id := "org-" + uuid.NewString()
	s.Equal(1, s.countQueries(func() {
		s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "pro"}))
	}))
	s.Equal(1, s.countQueries(func() {
		tier, err := s.store.Organizations.Tier(s.ctx, id)
		s.Require().NoError(err)
		s.Equal("pro", tier)
	}))
	s.Equal(0, s.countQueries(func() {
		tier, err := s.store.Organizations.Tier(s.ctx, "")
		s.Require().NoError(err)
		s.Empty(tier)
	}), "no organization is no query")
}
