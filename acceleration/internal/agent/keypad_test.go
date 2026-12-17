package agent

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openairealtime"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

func TestKeypadSuite(t *testing.T) {
	suite.Run(t, new(KeypadSuite))
}

// KeypadSuite checks how the keys a person presses are collected into entries. Each test
// runs on a fake clock, so a wait of seconds takes no time.
type KeypadSuite struct {
	suite.Suite
	alice, bob stt.Participant
}

func (s *KeypadSuite) SetupTest() {
	s.alice = stt.Participant{ID: "session-alice", UserID: "alice"}
	s.bob = stt.Participant{ID: "session-bob", UserID: "bob"}
}

// entry is one entry the collector sent, and when.
type entry struct {
	participant stt.Participant
	digits      string
	at          time.Time
}

// keypad is a running collector, with what it sent.
type keypad struct {
	keys    chan KeyPress
	entries chan entry
	firsts  chan stt.Participant
	done    chan struct{}
	// busy has the collector's receiver refuse each entry, as an agent does while it writes
	// the person's last key reply.
	busy atomic.Bool
	// dropped counts the keys and entries the collector dropped.
	dropped atomic.Int32
}

// collecting starts a collector with endKey and a wait of 2 s. Call it inside the bubble.
func (s *KeypadSuite) collecting(endKey string) *keypad {
	k := &keypad{
		keys:    make(chan KeyPress),
		entries: make(chan entry, 8),
		firsts:  make(chan stt.Participant, 512),
		done:    make(chan struct{}),
	}
	collector := keyEntries{
		endKey:  endKey,
		wait:    2 * time.Second,
		pressed: func(participant stt.Participant) { k.firsts <- participant },
		dropped: func(stt.Participant) { k.dropped.Add(1) },
		entered: func(participant stt.Participant, entries []string) bool {
			if k.busy.Load() {
				return false
			}
			k.entries <- entry{participant: participant, digits: strings.Join(entries, " "), at: time.Now()}
			return true
		},
	}
	go func() {
		defer close(k.done)
		collector.collect(k.keys)
	}()
	return k
}

func (k *keypad) press(participant stt.Participant, digits string) {
	for _, digit := range digits {
		k.keys <- KeyPress{Participant: participant, Digit: string(digit)}
	}
}

// sent returns the entries sent so far, once every goroutine of the bubble waits.
func (k *keypad) sent() []entry {
	synctest.Wait()
	var sent []entry
	for {
		select {
		case e := <-k.entries:
			sent = append(sent, e)
		default:
			return sent
		}
	}
}

func (k *keypad) stop() {
	close(k.keys)
	<-k.done
}

func (s *KeypadSuite) TestTheEndKeySendsTheEntryAtOnce() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		started := time.Now()

		k.press(s.alice, "123#")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("123", sent[0].digits, "the end key is not one of the digits")
		s.Equal(s.alice, sent[0].participant)
		s.Equal(started, sent[0].at, "the end key does not wait")
	})
}

// Entries the agent cannot take yet are held, and the entries that end meanwhile join them.
// Each stays its own entry, so an account number and a PIN are not read as one number. The
// agent gets all of them at once.
func (s *KeypadSuite) TestEntriesNotTakenYetAreSentTogetherAndApart() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		k.press(s.alice, "12#")
		k.press(s.alice, "3#")
		time.Sleep(5 * time.Second)
		s.Empty(k.sent(), "the agent took nothing")

		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1, "one turn for the entries held")
		s.Equal("12 3", sent[0].digits)
	})
}

// An entry that ends by the wait, not by the end key, is added to the entries held, like one that
// ends by the end key.
func (s *KeypadSuite) TestAnEntryEndedByTheWaitJoinsTheEntriesHeld() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		k.press(s.alice, "1#")
		k.press(s.alice, "2")
		time.Sleep(3 * time.Second)
		synctest.Wait()
		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1, "one turn for the entries held")
		s.Equal("1 2", sent[0].digits)
	})
}

// A person who keeps pressing the end key while the agent is busy fills the held entries up to the
// limit. The entries over the limit are dropped.
func (s *KeypadSuite) TestEntriesHeldStopAtTheLimit() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		k.press(s.alice, strings.Repeat("#", 300))
		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(strings.TrimSpace(strings.Repeat("# ", 16)), sent[0].digits, "16 entries, the first ones pressed")
		s.Equal(int32(284), k.dropped.Load())
	})
}

// One entry has a limit on its keys too. The keys over the limit are dropped.
func (s *KeypadSuite) TestAnEntryStopsAtTheLimit() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, strings.Repeat("1", 40)+"#")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(strings.Repeat("1", 32), sent[0].digits, "the first 32 keys")
		s.Equal(int32(8), k.dropped.Load())
	})
}

func (s *KeypadSuite) TestTheEntriesKeptAtTheLimitAreTheFirstOnes() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		for _, digit := range strings.Split("1234567890ABCD*12", "") {
			k.press(s.alice, digit+"#")
		}
		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("1 2 3 4 5 6 7 8 9 0 A B C D * 1", sent[0].digits)
	})
}

func (s *KeypadSuite) TestTheKeysKeptAtTheLimitAreTheFirstOnes() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, "1234567890ABCD*1234567890ABCD*1234#")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("1234567890ABCD*1234567890ABCD*12", sent[0].digits)
	})
}

// Keys dropped over the 32-key limit still count as pressing,
// so the entry stays open until the person stops.
func (s *KeypadSuite) TestKeysOverTheLimitKeepTheEntryOpen() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("")
		defer k.stop()

		k.press(s.alice, strings.Repeat("1", 32))
		for range 4 {
			time.Sleep(1500 * time.Millisecond)
			k.press(s.alice, "1")
			s.Empty(k.sent(), "the entry ended while the person kept pressing")
		}
		time.Sleep(2 * time.Second)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(strings.Repeat("1", 32), sent[0].digits)
		s.Len(k.firsts, 1, "the keys over the limit started another entry")
	})
}

// Keys of an entry not ended yet are not sent with the entries held: they wait for their own
// end.
func (s *KeypadSuite) TestAnEntryStillOpenIsNotSentWithTheEntriesHeld() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		k.press(s.alice, "1#")
		k.press(s.alice, "2")
		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1, "the held entry was never sent")
		s.Equal("1", sent[0].digits)

		time.Sleep(2 * time.Second)
		sent = k.sent()
		s.Require().Len(sent, 1, "the open entry was never sent at its wait")
		s.Equal("2", sent[0].digits)
	})
}

// A later entry that names only the user does not take away the session of entries held.
func (s *KeypadSuite) TestHeldEntriesKeepTheSessionOfAnEarlierEntry() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		k.press(s.alice, "1#")
		k.press(stt.Participant{UserID: s.alice.UserID}, "2#")
		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(s.alice, sent[0].participant)
	})
}

// A key that names only the user does not take away the session of the entry it joins.
func (s *KeypadSuite) TestAnEntryKeepsItsSessionWhenALaterKeyNamesOnlyTheUser() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, "1")
		k.press(stt.Participant{UserID: s.alice.UserID}, "2#")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(s.alice, sent[0].participant)
	})
}

// A key can name only the user, before the person is reported. Entries held from such a key
// take the session from a later entry that names it.
func (s *KeypadSuite) TestHeldEntriesTakeThePersonFromALaterEntry() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		k.busy.Store(true)

		k.press(stt.Participant{UserID: "alice"}, "1#")
		k.press(s.alice, "2#")
		k.busy.Store(false)
		time.Sleep(keysRetry)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(s.alice, sent[0].participant)
	})
}

// An entry started by a key from before the person was reported takes the person from a later
// key, which names their session.
func (s *KeypadSuite) TestAnEntryTakesThePersonFromAKeyThatNamesTheirSession() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(stt.Participant{UserID: "alice"}, "1")
		k.press(s.alice, "2#")

		sent := k.sent()
		s.Require().Len(sent, 1, "one entry for one person")
		s.Equal("12", sent[0].digits)
		s.Equal(s.alice, sent[0].participant)
	})
}

func (s *KeypadSuite) TestAnEntryWithoutTheEndKeyIsSentAfterTheWait() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		started := time.Now()

		k.press(s.alice, "12")
		time.Sleep(1999 * time.Millisecond)
		s.Empty(k.sent(), "the wait is not over")
		time.Sleep(time.Millisecond)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("12", sent[0].digits)
		s.Equal(started.Add(2*time.Second), sent[0].at)
	})
}

func (s *KeypadSuite) TestEachKeyStartsTheWaitAgain() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, "1")
		time.Sleep(1500 * time.Millisecond)
		k.press(s.alice, "2")
		time.Sleep(1500 * time.Millisecond)
		s.Empty(k.sent(), "the second key started the wait again")
		time.Sleep(500 * time.Millisecond)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("12", sent[0].digits)
	})
}

func (s *KeypadSuite) TestTheEndKeyAloneIsSentAsItsDigit() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, "#")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("#", sent[0].digits, "a menu can ask for # alone")
	})
}

func (s *KeypadSuite) TestWithNoEndKeyTheHashIsADigit() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("")
		defer k.stop()

		k.press(s.alice, "1#2")
		s.Empty(k.sent(), "only the wait sends an entry")
		time.Sleep(2 * time.Second)

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("1#2", sent[0].digits)
	})
}

func (s *KeypadSuite) TestTheStarCanBeTheEndKey() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("*")
		defer k.stop()

		k.press(s.alice, "5#*")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal("5#", sent[0].digits)
	})
}

func (s *KeypadSuite) TestTwoPeopleGetAnEntryEach() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, "1")
		k.press(s.bob, "9")
		k.press(s.alice, "2#")

		sent := k.sent()
		s.Require().Len(sent, 1)
		s.Equal(entry{participant: s.alice, digits: "12", at: sent[0].at}, sent[0], "bob's key is not in alice's entry")
		time.Sleep(2 * time.Second)
		sent = k.sent()
		s.Require().Len(sent, 1)
		s.Equal(s.bob, sent[0].participant)
		s.Equal("9", sent[0].digits)
	})
}

// Each person's wait runs from their own last key.
func (s *KeypadSuite) TestEachPersonsEntryEndsAtTheirOwnWait() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()
		started := time.Now()

		k.press(s.alice, "1")
		time.Sleep(1500 * time.Millisecond)
		k.press(s.bob, "2")
		time.Sleep(3 * time.Second)

		sent := k.sent()
		s.Require().Len(sent, 2)
		s.Equal(s.alice, sent[0].participant)
		s.Equal(started.Add(2*time.Second), sent[0].at)
		s.Equal(s.bob, sent[1].participant)
		s.Equal(started.Add(3500*time.Millisecond), sent[1].at)
	})
}

func (s *KeypadSuite) TestOnlyTheFirstKeyOfAnEntryIsReportedAsPressed() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")
		defer k.stop()

		k.press(s.alice, "123#")
		k.press(s.alice, "4")
		synctest.Wait()

		s.Len(k.firsts, 2, "one for 123#, one for the entry that 4 starts")
		s.Equal(s.alice, <-k.firsts)
	})
}

func (s *KeypadSuite) TestAnOpenEntryIsDroppedWhenTheKeysEnd() {
	synctest.Test(s.T(), func(*testing.T) {
		k := s.collecting("#")

		k.press(s.alice, "12")
		k.stop()
		time.Sleep(2 * time.Second)

		s.Empty(k.sent(), "the call is over, so nobody hears an answer")
	})
}

// keypadEdge is a loopback edge that hears the keys a person presses.
type keypadEdge struct {
	*loopbackEdge
	keys  chan KeyPress
	close *sync.Once
}

func (e keypadEdge) Keys() <-chan KeyPress { return e.keys }

func (e keypadEdge) Leave() error {
	err := e.loopbackEdge.Leave()
	e.close.Do(func() { close(e.keys) })
	return err
}

// hearsKeys has the agent joined next on an edge with keys, with the keypad on unless off,
// and returns where the test presses them.
func (s *AgentSuite) hearsKeys(on bool) chan KeyPress {
	keys := make(chan KeyPress, 8)
	s.edgeFactory = func(edge *loopbackEdge) Edge {
		return keypadEdge{loopbackEdge: edge, keys: keys, close: &sync.Once{}}
	}
	if on {
		s.keypad = &KeypadOptions{EndKey: "#", Wait: 2 * time.Second}
	}
	return keys
}

func pressing(keys chan KeyPress, participant stt.Participant, digits string) {
	for _, digit := range digits {
		keys <- KeyPress{Participant: participant, Digit: string(digit)}
	}
}

func (s *AgentSuite) TestTheKeysAPersonPressesAreATurnOfTheirs() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}

		pressing(keys, caller, "42#")

		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the keys were never answered")
		var said []string
		for _, message := range s.model.requests()[0].Input {
			if message.Role == llm.User && !strings.HasPrefix(message.Content, "[Note from the system") {
				said = append(said, message.Content)
			}
		}
		s.Require().Len(said, 1, "one turn for the whole entry")
		s.Equal("[pressed on the phone keypad: 42]", said[0],
			"the brackets tell the model the keys were pressed, not said; the end key is not a digit")
		s.eventually(func() bool {
			_, responding := firstOf[Responding](s.reported())
			_, heard := firstOf[Heard](s.reported())
			return responding && heard
		}, "the turn was never reported")
		responding, _ := firstOf[Responding](s.reported())
		s.Equal(caller, responding.Participant, "the turn is the caller's, not a typed one")
		heard, _ := firstOf[Heard](s.reported())
		s.Equal(caller, heard.Participant, "the transcript takes a caller's line from Heard")
	})
}

func (s *AgentSuite) TestKeysAreNotHeardWithTheKeypadOff() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(false)
		s.join(true)

		pressing(keys, stt.Participant{ID: "session-1", UserID: "sip-+15550100"}, "1#")
		time.Sleep(3 * time.Second)
		synctest.Wait()

		s.Empty(s.model.requests(), "a config that did not turn on the keypad")
		s.Zero(countOf[Heard](s.reported()), "the keys went into the transcript")
	})
}

// With the keypad off nothing reads the keys: a reader started without keypad options would
// fail and take the call down with it.
func (s *AgentSuite) TestNothingReadsTheKeysWithTheKeypadOff() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(false)
		s.join(true)

		pressing(keys, stt.Participant{ID: "session-1", UserID: "sip-+15550100"}, "1#")
		time.Sleep(3 * time.Second)
		synctest.Wait()

		s.Len(keys, 2, "the keys were read")
		s.Zero(countOf[Left](s.reported()), "the agent left the call")
	})
}

func (s *AgentSuite) TestAKeyStopsTheReplyThatIsPlaying() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		// A silent voice keeps the reply open until the test says some of it.
		s.voice.mu.Lock()
		s.voice.silent = true
		s.voice.mu.Unlock()
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.speak(caller)
		s.says(caller, "read me the menu")
		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the caller was never answered")
		turnID := s.model.requests()[0].ID
		s.heardSomeOf(turnID)

		pressing(keys, caller, "1")
		synctest.Wait()

		s.True(s.agent.abandonedTurn(turnID), "the first key stops the reply, as the caller's voice does")
		s.Len(s.model.requests(), 1, "the entry waits for more keys")
		time.Sleep(2 * time.Second)
		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the key was never answered")
	})
}

func (s *AgentSuite) TestTheKeysOfSomebodyWhoLeftAreNotAnswered() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.edge.attending <- Attendance{Participant: caller, Joined: true}

		pressing(keys, caller, "12")
		synctest.Wait()
		s.edge.attending <- Attendance{Participant: caller, Joined: false}
		synctest.Wait()
		time.Sleep(3 * time.Second)
		synctest.Wait()

		s.Empty(s.model.requests(), "nobody is there to hear the answer")
		s.Zero(countOf[Heard](s.reported()), "the keys went into the transcript")
	})
}

// A key that the edge cannot tie to a session in the call, such as one pressed after the caller
// left, gets no answer.
func (s *AgentSuite) TestAKeyNamedOnlyByUserAfterTheCallerLeftIsNotAnswered() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.edge.attending <- Attendance{Participant: caller, Joined: true}
		synctest.Wait()
		s.edge.attending <- Attendance{Participant: caller, Joined: false}
		synctest.Wait()

		pressing(keys, stt.Participant{UserID: caller.UserID}, "7#")
		time.Sleep(3 * time.Second)
		synctest.Wait()

		s.Empty(s.model.requests(), "nobody is there to hear the answer")
	})
}

// A key that names only the user of a session still in the call is answered.
func (s *AgentSuite) TestAKeyNamedOnlyByUserOfACallerInTheCallIsAnswered() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.edge.attending <- Attendance{Participant: caller, Joined: true}
		synctest.Wait()

		pressing(keys, stt.Participant{UserID: caller.UserID}, "7#")

		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the key was never answered")
	})
}

// A leave can come with no join before it. A key that names only that user came after they
// left.
func (s *AgentSuite) TestAKeyNamedOnlyByUserAfterALeaveWithNoJoinIsNotAnswered() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.edge.attending <- Attendance{Participant: caller, Joined: false}
		synctest.Wait()

		pressing(keys, stt.Participant{UserID: caller.UserID}, "7#")
		time.Sleep(3 * time.Second)
		synctest.Wait()

		s.Empty(s.model.requests(), "nobody is there to hear the answer")
	})
}

// Keys pressed after a session left are dropped, and do not go with the keys of the person's
// next session.
func (s *AgentSuite) TestKeysOfASessionThatLeftAreNotAnsweredWhenThePersonComesBack() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		first := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.edge.attending <- Attendance{Participant: first, Joined: true}
		synctest.Wait()
		s.edge.attending <- Attendance{Participant: first, Joined: false}
		synctest.Wait()
		pressing(keys, first, "7#")
		synctest.Wait()

		second := stt.Participant{ID: "session-2", UserID: first.UserID}
		s.edge.attending <- Attendance{Participant: second, Joined: true}
		synctest.Wait()
		pressing(keys, second, "8#")

		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the keys of the new session were never answered")
		var text string
		for _, message := range s.model.requests()[0].Input {
			if message.Role == llm.User {
				text += message.Content
			}
		}
		s.Contains(text, "[pressed on the phone keypad: 8]")
		s.NotContains(text, "[pressed on the phone keypad: 7]", "a key pressed after the session left was answered")
	})
}

// A user whose session left, and who joins again with a new session, is still in the call. A key
// that names only the user is answered.
func (s *AgentSuite) TestAKeyNamedOnlyByUserAfterTheUserJoinedAgainIsAnswered() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		first := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		s.edge.attending <- Attendance{Participant: first, Joined: true}
		synctest.Wait()
		s.edge.attending <- Attendance{Participant: first, Joined: false}
		synctest.Wait()
		s.edge.attending <- Attendance{Participant: stt.Participant{ID: "session-3", UserID: first.UserID}, Joined: true}
		synctest.Wait()

		pressing(keys, stt.Participant{UserID: first.UserID}, "7#")

		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the key was never answered")
	})
}

// A key can come before the event that reports the person who pressed it, so a key that
// names only a user who has not joined yet is answered.
func (s *AgentSuite) TestAKeyOfSomebodyNotReportedYetIsAnswered() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)

		pressing(keys, stt.Participant{UserID: "sip-+15550100"}, "7#")

		s.eventually(func() bool { return len(s.model.requests()) == 1 }, "the key was never answered")
	})
}

func (s *AgentSuite) TestAKeyWhileTheAgentIsQuietStopsNothing() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		prefetch, cancel := context.WithCancel(s.ctx)
		defer cancel()
		s.agent.mu.Lock()
		s.agent.speculations["prefetch"] = &speculation{id: "spec-prefetch", ctx: prefetch, cancel: cancel, release: make(chan bool, 1)}
		s.agent.mu.Unlock()

		pressing(keys, stt.Participant{ID: "session-1", UserID: "sip-+15550100"}, "1")
		synctest.Wait()

		s.NoError(prefetch.Err(), "a key with no reply playing is no barge-in, so the work for the caller's next turn goes on")
	})
}

// A caller who keeps pressing the end key must not start a model request on every press:
// keys pressed while the model writes their key reply go into the next entry.
func (s *AgentSuite) TestAnEndKeyPressedAgainAndAgainStartsAHandfulOfRequests() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		s.slowModel()
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}

		for range 40 {
			pressing(keys, caller, "#")
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()

		s.NotEmpty(s.model.requests(), "the keys were never answered")
		s.LessOrEqual(len(s.model.requests()), 5, "one request per press")
	})
}

// slowModel has each model request take a second, as a real model's does. Call it after join.
func (s *AgentSuite) slowModel() {
	s.model.mu.Lock()
	s.model.takes = time.Second
	s.model.mu.Unlock()
}

func (s *AgentSuite) TestKeysPressedWhileTheModelWritesTheirReplyAreAnsweredAfterIt() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		s.slowModel()
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}

		pressing(keys, caller, "1#")
		synctest.Wait()
		time.Sleep(500 * time.Millisecond)
		pressing(keys, caller, "2#")
		synctest.Wait()
		s.Len(s.model.requests(), 1, "the second entry waits for the first reply")

		time.Sleep(time.Second)
		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the second entry was never answered")
		var last string
		for _, message := range s.model.requests()[1].Input {
			if message.Role == llm.User && strings.HasPrefix(message.Content, "[pressed") {
				last = message.Content
			}
		}
		s.Equal("[pressed on the phone keypad: 2]", last, "the second request answers the second entry")
	})
}

// Holding a key down drops many keys in a row.
// The log line is written once per call, not once per drop.
func (s *AgentSuite) TestOnlyTheFirstDropOfKeysIsLogged() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		keys := s.hearsKeys(true)
		s.join(true)
		s.slowModel()
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}

		pressing(keys, caller, "1#")
		synctest.Wait()
		pressing(keys, caller, strings.Repeat("#", 20))
		synctest.Wait()

		dropped := s.logs.records("keys were dropped: a person pressed more keys than one turn can hold")
		s.Require().Len(dropped, 1)
		s.Equal("phone_caller", dropped[0]["participant"])
	})
}

// Only the person's own key reply holds their keys: a reply to their speech does not.
func (s *AgentSuite) TestKeysWhileTheModelWritesASpokenReplyAreAnsweredAtOnce() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		s.slowModel()
		caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		pressing(keys, caller, "1#")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		s.speak(caller)
		s.says(caller, "and the opening hours")
		s.eventually(func() bool { return len(s.model.requests()) == 2 }, "the caller was never answered")

		pressing(keys, caller, "2#")
		synctest.Wait()

		s.Len(s.model.requests(), 3, "the keys waited for the reply to the caller's speech")
	})
}

// A key that stops a reply passing on an answer also takes the floor, as speech does: the next
// reply still owes the caller the answer they did not hear.
func (s *AgentSuite) TestAnAnswerCutOffByAKeyIsToldAgain() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.delegates()
		s.join(true)
		s.model.reply = []string{`Let me check. <ask skill="think">15% of 84.20</ask>`}
		s.model.then = []string{"That comes to 12.63.", "We open at nine."}
		s.subagent.reply = nil
		participant := stt.Participant{ID: "alice", UserID: "alice"}
		s.speak(participant)

		s.says(participant, "what is 15% of 84.20")
		s.eventually(func() bool {
			requests := s.subagent.requests()
			return len(requests) > 0 && s.subagent.script(requests[0].ID) != nil
		}, "nothing was handed over")
		s.eventually(func() bool { return countOf[Responded](s.reported()) == 1 }, "the first reply never finished")
		s.voice.mu.Lock()
		s.voice.silent = true
		s.voice.mu.Unlock()
		taskID := s.subagent.requests()[0].ID
		s.subagent.writes(taskID, "It is 12.63.")
		s.subagent.finishes(taskID)

		s.eventually(func() bool { return countOf[Responded](s.reported()) == 2 }, "the answer was never written")
		s.heardSomeOf(s.model.requests()[1].ID)
		s.replyWentOut()

		pressing(keys, participant, "1#")
		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 },
			"the key over the answer never cut it off")

		s.eventually(func() bool { return len(s.model.requests()) == 3 }, "the keys were never answered")
		s.Contains(shown(s.model.requests()[2]), "talked over your last reply passing this on",
			"an answer the caller cut off with a key goes with the reply to the keys")
	})
}

// joinNativeHearingKeys joins a native agent on an edge with keys, with # as the end key, and
// returns where the test presses them.
func (s *AgentSuite) joinNativeHearingKeys() (*nativePeer, chan KeyPress) {
	keys := make(chan KeyPress, 8)
	peer := s.joinNativeWith(func(o *Options) {
		o.Edge = keypadEdge{loopbackEdge: s.edge, keys: keys, close: &sync.Once{}}
		o.Keypad = &KeypadOptions{EndKey: "#", Wait: 2 * time.Second}
	})
	s.nativeFrame(peer, "session.update")
	return peer, keys
}

func (s *AgentSuite) TestANativeModelGetsTheKeysAsATurn() {
	peer, keys := s.joinNativeHearingKeys()

	pressing(keys, stt.Participant{ID: "session-1", UserID: "sip-+15550100"}, "42#")

	item := s.nativeFrame(peer, "conversation.item.create")
	s.Contains(string(item["item"]), "[pressed on the phone keypad: 42]")
	s.nativeFrame(peer, "response.create")
}

// On a speech-to-speech model too, the keys are a turn of the person who pressed them.
func (s *AgentSuite) TestANativeKeyTurnIsThePersonsWhoPressedTheKeys() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}

	pressing(keys, caller, "42#")
	s.nativeFrame(peer, "response.create")

	s.Eventually(func() bool { _, ok := firstOf[Heard](s.reported()); return ok }, time.Second, time.Millisecond)
	heard, _ := firstOf[Heard](s.reported())
	s.Equal(caller, heard.Participant, "the transcript names the person, not a typed caller")
}

// Entries pressed while a speech-to-speech model has not started or not finished the reply to
// earlier keys wait for that reply, and then go to the model as one turn.
func (s *AgentSuite) TestEntriesPressedBeforeANativeKeyReplyEndsAreOneTurnAfterIt() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	pressing(keys, caller, "1#")
	s.nativeFrame(peer, "response.create")

	pressing(keys, caller, "2#")
	pressing(keys, caller, "3#")
	s.Zero(s.nativeFramesWithin(peer, "response.create", 600*time.Millisecond),
		"a turn started before the model started its reply")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.Zero(s.nativeFramesWithin(peer, "response.create", 600*time.Millisecond),
		"a turn started while the reply was open")

	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	item := s.nativeFrame(peer, "conversation.item.create")
	s.Contains(string(item["item"]), "[pressed on the phone keypad: 2] [pressed on the phone keypad: 3]")
	s.nativeFrame(peer, "response.create")
}

// A key turn the model refuses never starts a reply, so it does not hold the keys after it.
func (s *AgentSuite) TestKeysAfterANativeKeyTurnTheModelRefusedAreAnswered() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	pressing(keys, caller, "1#")
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_value","message":"refused"}}`)
	s.Eventually(func() bool { return countOf[Error](s.reported()) == 1 }, time.Second, time.Millisecond)

	pressing(keys, caller, "2#")

	s.nativeFrame(peer, "response.create")
}

// A key turn lost with its session never starts a reply, so it does not hold the keys on the
// session that replaces it.
func (s *AgentSuite) TestKeysAfterANativeKeyTurnLostWithItsSessionAreAnswered() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	pressing(keys, caller, "1#")
	s.nativeFrame(peer, "response.create")
	old := s.agent.speech()
	_ = peer.conn.Close()
	select {
	case peer.conn = <-peer.next:
	case <-time.After(settleFor):
		s.FailNow("the lost session was never replaced")
	}
	s.Eventually(func() bool { return !s.agent.switching.Load() && s.agent.speech() != old }, settleFor, time.Millisecond)

	pressing(keys, caller, "2#")

	s.nativeFrame(peer, "response.create")
}

// A key turn the model cannot take is reported as an error. It does not hold back the keys pressed
// after it.
func (s *AgentSuite) TestEachKeyTurnAModelWithoutTypedTurnsCannotTakeIsReported() {
	keys := make(chan KeyPress, 8)
	s.joinRealtimeWith(openairealtime.Qwen, func(o *Options) {
		o.SubagentTarget, o.Skills = "", harness.Skills{}
		o.Edge = keypadEdge{loopbackEdge: s.edge, keys: keys, close: &sync.Once{}}
		o.Keypad = &KeypadOptions{EndKey: "#", Wait: 2 * time.Second}
	})
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}

	pressing(keys, caller, "1#")
	s.Eventually(func() bool { return countOf[Error](s.reported()) == 1 }, time.Second, time.Millisecond)
	pressing(keys, caller, "2#")

	s.Eventually(func() bool { return countOf[Error](s.reported()) == 2 }, time.Second, time.Millisecond,
		"the failed turn held the next keys")
}

// A key pressed before the agent has a model session is not reported as an error. It does not hold
// back the keys pressed once the session exists.
func (s *AgentSuite) TestAKeyTurnWithNoModelSessionYetIsNotAnErrorAndHoldsNothing() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	s.agent.mu.Lock()
	session := s.agent.sts
	s.agent.sts = nil
	s.agent.mu.Unlock()

	pressing(keys, caller, "1#")
	events := s.events
	s.Never(func() bool { return countOf[Error](events.seen()) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"a missing session was reported as an error")
	s.agent.mu.Lock()
	s.agent.sts = session
	s.agent.mu.Unlock()
	pressing(keys, caller, "2#")

	s.nativeFrame(peer, "response.create")
}

// A typed turn on a speech-to-speech model is reported as said by the typed caller.
func (s *AgentSuite) TestATypedTurnOnANativeModelIsTheTypedCallers() {
	peer, _ := s.joinNativeHearingKeys()

	_, err := s.agent.RespondTo(s.ctx, "hi", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")

	s.Eventually(func() bool { _, ok := firstOf[Heard](s.reported()); return ok }, time.Second, time.Millisecond)
	heard, _ := firstOf[Heard](s.reported())
	s.Equal(typedCaller, heard.Participant.ID)
}

// A model change replaces the session, and a key turn sent to the old session is lost. The model
// change does not wait for that turn, and keys pressed on the new session are not held back.
func (s *AgentSuite) TestKeysAfterAModelChangeLostANativeKeyTurnAreAnswered() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	pressing(keys, caller, "1#")
	s.nativeFrame(peer, "response.create")
	s.agent.mu.Lock()
	next := s.agent.settingsLocked()
	s.agent.mu.Unlock()
	next.Voice = "other-voice"
	changing, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()

	s.Require().NoError(s.agent.SetSettings(changing, next), "the model change waited for the key turn")
	select {
	case peer.conn = <-peer.next:
	case <-time.After(settleFor):
		s.FailNow("the model change opened no new session")
	}
	pressing(keys, caller, "2#")

	s.nativeFrame(peer, "response.create")
}

// A model can answer a key turn with nothing. The person speaking is the next turn, so the keys
// they press after it are answered.
func (s *AgentSuite) TestKeysAfterTheCallerSpokeOverASilentNativeKeyTurnAreAnswered() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	pressing(keys, caller, "1#")
	s.nativeFrame(peer, "response.create")

	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	pressing(keys, caller, "2#")

	s.nativeFrame(peer, "response.create")
}

// A speech-to-speech model decides on its own turns, so a key does not stop its reply.
func (s *AgentSuite) TestAKeyDoesNotStopANativeReply() {
	peer, keys := s.joinNativeHearingKeys()
	_, err := s.agent.RespondTo(s.ctx, "read me the menu", nil, options.LLM{})
	s.Require().NoError(err)
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r1","delta":"AQACAA=="}`)
	s.Eventually(func() bool { return len(s.edge.heard()) == 1 }, time.Second, time.Millisecond)

	pressing(keys, stt.Participant{ID: "session-1", UserID: "sip-+15550100"}, "1")

	events := s.events
	s.Never(func() bool { return countOf[Interrupted](events.seen()) > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"a key stopped the native reply")
}

// A caller who keeps pressing the end key while a speech-to-speech model has a reply open must
// not start a model turn on every press: the keys wait for the reply to end.
func (s *AgentSuite) TestAnEndKeyPressedAgainAndAgainOverANativeReplyStartsOneTurnAfterIt() {
	peer, keys := s.joinNativeHearingKeys()
	caller := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
	pressing(keys, caller, "1#")
	s.nativeFrame(peer, "response.create")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.output_audio.delta","response_id":"r1","delta":"AQACAA=="}`)
	s.Eventually(func() bool { return len(s.edge.heard()) == 1 }, time.Second, time.Millisecond)

	for range 40 {
		pressing(keys, caller, "#")
		time.Sleep(10 * time.Millisecond)
	}
	s.Zero(s.nativeFramesWithin(peer, "response.create", 600*time.Millisecond), "a turn started while the reply was open")

	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.Equal(1, s.nativeFramesWithin(peer, "response.create", time.Second), "the keys pressed over the reply get one turn")
}

// nativeFramesWithin counts the frames of kind the agent sends the model in the time given.
func (s *AgentSuite) nativeFramesWithin(peer *nativePeer, kind string, within time.Duration) int {
	count := 0
	deadline := time.After(within)
	for {
		select {
		case frame := <-peer.frames:
			if string(frame["type"]) == strconv.Quote(kind) {
				count++
			}
		case <-deadline:
			return count
		}
	}
}

// Two callers take turns pressing the end key. The agent has one key reply at a time, so a key
// reply to one of them holds the keys of the other.
func (s *AgentSuite) TestTwoCallersPressingTheEndKeyInTurnStartAHandfulOfRequests() {
	s.onFakeClock(func() {
		keys := s.hearsKeys(true)
		s.join(true)
		s.slowModel()
		first := stt.Participant{ID: "session-1", UserID: "sip-+15550100"}
		second := stt.Participant{ID: "session-2", UserID: "sip-+15550111"}

		for i := range 40 {
			pressing(keys, []stt.Participant{first, second}[i%2], "#")
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()

		s.NotEmpty(s.model.requests(), "the keys were never answered")
		s.LessOrEqual(len(s.model.requests()), 6, "one request per press")
	})
}
