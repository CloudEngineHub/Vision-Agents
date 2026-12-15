package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
)

type DayReportSuite struct {
	suite.Suite
}

func TestDayReportSuite(t *testing.T) {
	suite.Run(t, new(DayReportSuite))
}

// Defect: the answer to a caller that left names the usage, so a caller of the credit report
// reads a report it did not ask for.
func (s *DayReportSuite) TestACallerThatLeftIsToldThatTheReportWasNotRead() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, report := range map[string]dayReport{"usage": usageReport, "credit": creditReport} {
		err := report.failure(ctx, logger, errors.New("gone"), false)

		var answered apierr.APIError
		s.Require().ErrorAs(err, &answered, name)
		s.Equal("the caller stopped the request before the report was read", answered.Message, name)
	}
}
