package payload

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

type CreditKindSuite struct {
	suite.Suite
}

func TestCreditKindSuite(t *testing.T) {
	suite.Run(t, new(CreditKindSuite))
}

func enumOf(t *testing.T, value any) []string {
	kind, ok := reflect.TypeOf(value).FieldByName("Kind")
	if !ok {
		t.Fatalf("%T has no Kind", value)
	}
	return strings.Split(kind.Tag.Get("enum"), ",")
}

// Defect: a credit kind added to the usage service, or dropped from it, that the report's enum
// does not follow: the spec then refuses or hides a kind the report returns.
func (s *CreditKindSuite) TestTheKindEnumIsTheKindsOfTheUsageService() {
	kinds := []usage.CreditKind{
		usage.CreditTopUp, usage.CreditGrant, usage.CreditTrial, usage.CreditRefund,
		usage.CreditDispute, usage.CreditDisputeReversal, usage.CreditAdjustment,
	}
	var want []string
	for _, kind := range kinds {
		want = append(want, string(kind))
	}

	s.ElementsMatch(want, enumOf(s.T(), CreditDay{}), "the report's enum")
	s.ElementsMatch(want, enumOf(s.T(), usage.CreditDay{}), "the usage service's own report")
	s.ElementsMatch(want, enumOf(s.T(), usage.CreditEntry{}), "the usage service's entry")
	for _, kind := range kinds {
		s.True(kind.AmountProblem(1) == "" || kind.AmountProblem(-1) == "", string(kind)+" is a kind the usage service takes")
	}
}
