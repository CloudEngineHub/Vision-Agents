package policy

import "time"

// LimitRefusal builds a spent limit's refusal, for a test of what reads its reset.
var LimitRefusal = limitRefusal

// SetReserveTimeout lengthens the bound of a reservation's round trip, so a timing test that waits
// out the bound stays clear of a slow machine, and answers the function that puts it back. Only a
// test listed in SequentialTests may call it: the others read the bound while they run.
func SetReserveTimeout(bound time.Duration) (restore func()) {
	was := reserveTimeout
	reserveTimeout = bound
	return func() { reserveTimeout = was }
}
