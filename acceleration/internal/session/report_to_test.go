//go:build integration

package session

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
)

// A failure reported to one watcher is sent to it alone, and the router logs it as it does one sent to
// every watcher, so a refused frame leaves a trace even where nothing counts it.
func (s *SessionSuite) TestAFailureReportedToOneWatcherIsLoggedAndSentToItAlone() {
	s.manages()
	logged := &syncBuffer{}
	s.manager.logger = slog.New(slog.NewTextHandler(logged, nil))
	created := s.joins(Spec{Origin: OriginBackend})
	sender, detachSender := created.Watch()
	defer detachSender()
	other, detachOther := created.Watch()
	defer detachOther()
	refusal := errors.New("the frame needs a permission the caller lacks")
	later := errors.New("a failure for every watcher")

	created.ReportTo(sender, refusal, "frame")
	created.Report(later, "command")

	s.True(sawError(sender, refusal), "the sender was not sent the failure")
	var sawRefusal bool
	s.True(awaitEvent(other, func(event Event) bool {
		failed, ok := event.(agent.Error)
		sawRefusal = sawRefusal || ok && errors.Is(failed.Err, refusal)
		return ok && errors.Is(failed.Err, later)
	}), "the other watcher was not sent the later failure")
	s.False(sawRefusal, "the other watcher was sent the failure for the sender")
	var lines []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, `context=frame`) {
			lines = append(lines, line)
		}
	}
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=WARN")
	s.Contains(lines[0], `msg="a failure reported to the session's watchers"`)
	s.Contains(lines[0], "session="+created.ID())
	s.Contains(lines[0], "the frame needs a permission the caller lacks")
}
