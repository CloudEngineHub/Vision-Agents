package phone

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"
)

// reportingProvider is a vendor that posts who picked up its calls.
type reportingProvider struct{ Provider }

func (reportingProvider) ReadMachine(string, []byte) (MachineReport, error) {
	return MachineReport{}, nil
}

// silentProvider is a vendor that does not.
type silentProvider struct{ Provider }

// withTelnyx is a registry whose telnyx opens as provider, needing no credentials.
func withTelnyx(t *testing.T, provider Provider) *Registry {
	config, err := DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	for i := range config.Vendors {
		if config.Vendors[i].Vendor == "telnyx" {
			config.Vendors[i].Credentials = nil
		}
	}
	registry := NewRegistry(config)
	registry.Register("telnyx", func() (Provider, error) { return provider, nil })
	return registry
}

type MachinesSuite struct {
	suite.Suite
}

func TestMachines(t *testing.T) { suite.Run(t, new(MachinesSuite)) }

func (s *MachinesSuite) reports(provider Provider, vendor string) bool {
	service, err := NewService(ServiceOptions{Registry: withTelnyx(s.T(), provider)})
	s.Require().NoError(err)
	reports, err := service.ReportsMachines(context.Background(), "acme", vendor, "+15550000300")
	s.Require().NoError(err)
	return reports
}

func (s *MachinesSuite) TestACallOnTheCustomersOwnTrunkIsReportedByNobody() {
	s.False(s.reports(reportingProvider{}, SIPTrunkVendor))
}

func (s *MachinesSuite) TestAVendorThatPostsWhoPickedUpReportsIt() {
	s.True(s.reports(reportingProvider{}, "telnyx"))
}

func (s *MachinesSuite) TestAVendorThatDoesNotPostWhoPickedUpReportsNothing() {
	s.False(s.reports(silentProvider{}, "telnyx"))
}

func (s *MachinesSuite) TestACallWithNoVendorNeedsADatabaseToReadItsNumber() {
	service, err := NewService(ServiceOptions{Registry: withTelnyx(s.T(), reportingProvider{})})
	s.Require().NoError(err)

	_, err = service.ReportsMachines(context.Background(), "acme", "", "+15550000300")

	s.Error(err)
}
