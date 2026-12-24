package sandbox

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type TimedOutSuite struct {
	suite.Suite
}

func TestTimedOutSuite(t *testing.T) {
	suite.Run(t, new(TimedOutSuite))
}

func (s *TimedOutSuite) TestTheDefaultTimeoutIsSaidInSeconds() {
	s.Equal("30 seconds", Words(DefaultRunTimeout))
}

func (s *TimedOutSuite) TestATimeoutOfWholeMinutesIsSaidInMinutes() {
	s.Equal("2 minutes", Words(2*time.Minute))
}

func (s *TimedOutSuite) TestATimeoutOfMinutesAndSecondsSaysBoth() {
	s.Equal("1 minute 30 seconds", Words(90*time.Second))
}

func (s *TimedOutSuite) TestATimeoutOfHoursSaysEachUnit() {
	s.Equal("1 hour 1 second", Words(time.Hour+time.Second))
}

func (s *TimedOutSuite) TestAPartOfASecondIsLeftOutRatherThanRoundedUp() {
	s.Equal("59 seconds", Words(59600*time.Millisecond))
	s.Equal("1 second", Words(1500*time.Millisecond))
}

func (s *TimedOutSuite) TestATimeoutUnderASecondIsSaidInMilliseconds() {
	s.Equal("10 milliseconds", Words(10*time.Millisecond))
}

func (s *TimedOutSuite) TestOneOfAThingIsSingular() {
	s.Equal("1 sandbox", Count(1, "sandbox"))
}

func (s *TimedOutSuite) TestMoreThanOneOfAThingIsPlural() {
	s.Equal("5 sandboxes", Count(5, "sandbox"))
	s.Equal("2 seconds", Count(2, "second"))
}

func (s *TimedOutSuite) TestATimeoutNamesTheTimeItRanPast() {
	s.Equal("sandbox: the code ran longer than 30 seconds and was stopped", (&TimedOut{After: 30 * time.Second}).Error())
}
