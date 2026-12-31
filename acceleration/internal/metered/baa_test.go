package metered

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/turbopuffer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory/mem0"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/daytona"
)

// BAASuite checks which work is kept from a vendor that has signed no business associate
// agreement.
type BAASuite struct {
	suite.Suite
}

func TestBAASuite(t *testing.T) { suite.Run(t, new(BAASuite)) }

// appPolicies is the data policy of every app, or why it cannot be read.
type appPolicies struct {
	policy options.DataPolicy
	err    error
}

func (p appPolicies) DataPolicy(context.Context, string) (options.DataPolicy, error) {
	return p.policy, p.err
}

func (s *BAASuite) TestOnlyHealthDataIsKeptFromAVendorWithNoBAA() {
	yes := true
	hipaa := routing.Owner{CustomerID: "acme", Attribution: routing.Attribution{HIPAA: true}}
	plain := routing.Owner{CustomerID: "acme"}
	byApp := appPolicies{policy: options.DataPolicy{HIPAA: &yes}}

	for name, asked := range map[string]struct {
		baas    BAAs
		owner   routing.Owner
		own     bool
		refused string
	}{
		"nothing asks for one":             {BAAs{Policies: appPolicies{}}, plain, false, ""},
		"no policy to ask":                 {BAAs{}, plain, false, ""},
		"the agent asks":                   {BAAs{}, hipaa, false, "its provider mem0 has no signed BAA"},
		"the app asks":                     {BAAs{Policies: byApp}, plain, false, "its provider mem0 has no signed BAA"},
		"another vendor signed":            {BAAs{Signed: routing.BAAs{"daytona"}}, hipaa, false, "its provider mem0 has no signed BAA"},
		"the vendor signed":                {BAAs{Signed: routing.BAAs{"mem0"}, Policies: byApp}, hipaa, false, ""},
		"the vendor signed, not for them":  {BAAs{Signed: routing.BAAs{"mem0"}}, hipaa, true, "does not cover your account"},
		"their own account, of plain work": {BAAs{Policies: appPolicies{}}, plain, true, ""},
	} {
		err := asked.baas.refuse(context.Background(), asked.owner, "memory", "mem0", asked.own)

		if asked.refused == "" {
			s.NoError(err, name)
			continue
		}
		s.ErrorIs(err, ErrNoBAA, name)
		s.ErrorIs(err, routing.ErrRequest, name)
		s.ErrorContains(err, asked.refused, name)
	}
}

// Going ahead would hand health data to a vendor the app ruled out.
func (s *BAASuite) TestWorkIsRefusedWhenTheAppsPolicyCannotBeRead() {
	down := errors.New("the database is down")

	err := BAAs{Policies: appPolicies{err: down}}.refuse(context.Background(), routing.Owner{CustomerID: "acme"}, "memory", "mem0", false)

	s.ErrorIs(err, down)
	s.NotErrorIs(err, ErrNoBAA)
}

// hipaa_providers names the vendors as their packages do, or signing one would change nothing.
func (s *BAASuite) TestTheVendorsAreNamedAsTheRoutersConfigNamesThem() {
	s.Equal("mem0", (&mem0.Store{}).Provider())
	s.Equal("turbopuffer", (&turbopuffer.Store{}).Provider())
	s.Equal("daytona", daytona.Provider)
}

// An app that turns hipaa on while a sandbox is already open stops it on the next admission.
func (s *BAASuite) TestAnOpenedSandboxIsRefusedOnceItsAppSetsHipaa() {
	yes := true
	policies := &appPolicies{}
	sandboxes := NewSandboxes(SandboxesOptions{}).WithBAAs(BAAs{Policies: policies})
	admit := sandboxes.admit(routing.Owner{CustomerID: "acme"}, routing.ProviderConfig{}, false)
	s.Require().NotNil(admit)

	s.NoError(admit(context.Background(), false))

	policies.policy = options.DataPolicy{HIPAA: &yes}
	err := admit(context.Background(), true)

	s.ErrorIs(err, ErrNoBAA)
	s.ErrorIs(err, routing.ErrRequest)
}

func (s *BAASuite) TestCoveredFeatureRefusesUnsignedVendorEvenWhenKnowledgeBaseIsCovered() {
	yes := true
	knowledge := NewKnowledge(&turbopuffer.Store{}, nil, nil).WithBAAs(BAAs{
		Signed:   routing.BAAs{"turbopuffer"},
		Policies: appPolicies{policy: options.DataPolicy{HIPAA: &yes}},
	})
	owned := knowledge.For(routing.Owner{CustomerID: "acme"})

	s.NoError(owned.Covered(context.Background(), "docs"))
	err := owned.CoveredFeature(context.Background(), "reading web pages into a knowledge base", "exa")
	s.ErrorIs(err, ErrNoBAA)
	s.ErrorIs(err, routing.ErrRequest)
	s.ErrorContains(err, "provider exa has no signed BAA")

	// Agent-level HIPAA without app-level policy still refuses unsigned feature vendors.
	agentOnly := NewKnowledge(&turbopuffer.Store{}, nil, nil).WithBAAs(BAAs{
		Signed: routing.BAAs{"turbopuffer"},
	}).For(routing.Owner{CustomerID: "acme", Attribution: routing.Attribution{HIPAA: true}})
	s.NoError(agentOnly.Covered(context.Background(), "docs"))
	err = agentOnly.CoveredFeature(context.Background(), "reading web pages into a knowledge base", "exa")
	s.ErrorIs(err, ErrNoBAA)
}
