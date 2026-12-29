package session

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ScheduleToolsSuite struct {
	suite.Suite
}

func TestScheduleToolsSuite(t *testing.T) {
	suite.Run(t, new(ScheduleToolsSuite))
}

func (s *ScheduleToolsSuite) TestIsSchedulingToolMatchesEveryScheduleTool() {
	for _, tool := range scheduleTools() {
		s.True(IsSchedulingTool(tool.Name), tool.Name)
	}
	s.False(IsSchedulingTool("lookup_order"))
}
