package session

import (
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// keypadEdge is an attended edge that also hears keys.
type keypadEdge struct {
	attendedEdge
	keys  chan agent.KeyPress
	close *sync.Once
}

func (e keypadEdge) Keys() <-chan agent.KeyPress { return e.keys }

// Leave ends the keys, as Stream's edge does, so the agent's key reader ends.
func (e keypadEdge) Leave() error {
	err := e.quietEdge.Leave()
	e.close.Do(func() { close(e.keys) })
	return err
}

// pressesOn starts a session from a config with keypad and has a caller press 5#. It returns
// the keys the edge has, so a test can see whether the agent read them.
func (s *SessionSuite) pressesOn(keypad *store.KeypadSettings) chan agent.KeyPress {
	s.manages()
	keys := make(chan agent.KeyPress, 2)
	edge := newQuietEdge()
	edge.attended = true
	s.opens = keypadEdge{attendedEdge: attendedEdge{edge}, keys: keys, close: &sync.Once{}}
	spec := FromConfig(store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Keypad: keypad}})
	spec.Origin = OriginBackend
	s.joins(spec)
	s.eventually(func() bool {
		edge.mu.Lock()
		defer edge.mu.Unlock()
		return edge.joined
	}, "the agent never joined")
	caller := stt.Participant{ID: "alice", UserID: "alice"}
	keys <- agent.KeyPress{Participant: caller, Digit: "5"}
	keys <- agent.KeyPress{Participant: caller, Digit: "#"}
	return keys
}

// askedForKeys reports whether a request to the model holds the keys the caller pressed.
func (s *SessionSuite) askedForKeys() bool {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	for _, asked := range s.model.asked {
		for _, message := range asked.Input {
			if strings.Contains(message.Content, "[pressed on the phone keypad: 5]") {
				return true
			}
		}
	}
	return false
}

func (s *SessionSuite) TestASessionWithTheKeypadOnAnswersTheKeys() {
	s.pressesOn(&store.KeypadSettings{Enabled: true, EndKey: "#", WaitMs: 2000})

	s.eventually(s.askedForKeys, "the keys were never answered")
}

func (s *SessionSuite) TestASessionWithTheKeypadOffReadsNoKeys() {
	keys := s.pressesOn(&store.KeypadSettings{Enabled: false, EndKey: "#", WaitMs: 2000})

	s.Never(func() bool { return len(keys) < 2 }, 300*time.Millisecond, 10*time.Millisecond,
		"the agent read the keys of a config with the keypad off")
	s.Len(keys, 2)
	s.False(s.askedForKeys())
}
