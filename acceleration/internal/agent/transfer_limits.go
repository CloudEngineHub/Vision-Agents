package agent

import (
	"sync"
	"time"
)

// transferLimits decides when a conversation may start another transfer. When voice stops or starts, the
// old and the new agent share it, since the old one may still be ending a transfer.
type transferLimits struct {
	mu sync.Mutex
	// transferring is the agent that is ringing a person or introducing the caller in a warm
	// transfer, so no other transfer starts.
	transferring *Agent
	// ringingUntil is when the phone of an interrupted warm transfer has stopped ringing for sure.
	ringingUntil time.Time
	// unreached counts the warm transfers of the conversation that reached nobody.
	unreached int
	// awaitsCaller is set when nobody answered a warm transfer, until the caller speaks.
	awaitsCaller bool
}

// begin returns why agent cannot start a transfer now, or nil if it can. When it returns nil for a
// warm transfer, that transfer is in progress until end is called.
func (l *transferLimits) begin(agent *Agent, warm bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.transferring != nil:
		return errTransferring
	case time.Now().Before(l.ringingUntil):
		return errStillRinging
	case warm && l.unreached >= maxUnreached:
		return errTooManyUnreached
	case warm && l.awaitsCaller:
		return errCallerNotAsked
	}
	if warm {
		l.transferring = agent
	}
	return nil
}

func (l *transferLimits) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.transferring = nil
}

// interrupted counts a warm transfer whose phone may ring until the given time.
func (l *transferLimits) interrupted(until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ringingUntil = until
	l.unreached++
}

// unanswered counts a warm transfer that nobody answered, and reports whether it was the last one allowed.
func (l *transferLimits) unanswered() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unreached++
	// The caller has to speak again before the next try, or a model could keep dialling on its own.
	l.awaitsCaller = true
	return l.unreached >= maxUnreached
}

func (l *transferLimits) callerSpoke() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.awaitsCaller = false
}

// inTransfer reports whether the warm transfer in progress is agent's own.
func (l *transferLimits) inTransfer(agent *Agent) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.transferring == agent
}
