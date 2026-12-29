package agent

import (
	"errors"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// KeypadOptions is how the agent collects the keys a person presses into one entry.
type KeypadOptions struct {
	// EndKey sends the keys pressed before it at once. Empty means only Wait sends them.
	EndKey string
	// Wait is how long to wait after the last key before the keys pressed are sent.
	Wait time.Duration
}

// keyEntries collects the keys each person presses into one entry. An entry ends at endKey,
// or wait after the person's last key.
type keyEntries struct {
	endKey string
	wait   time.Duration
	// pressed is called with the person when they press the first key of an entry.
	pressed func(participant stt.Participant)
	// entered offers a person's ended entries to the agent, in order. It returns false when the
	// agent cannot take them yet. They are offered again after keysRetry, with the entries that
	// end meanwhile.
	entered func(participant stt.Participant, entries []string) bool
	// dropped is called with the person who pressed the key each time a key or an entry goes over a
	// limit below.
	dropped func(participant stt.Participant)
}

// The model reads every key of a turn and keeps it in the conversation, so one turn has limits on
// its size. A key over a limit is dropped, as the edge drops keys when its queue is full.
const (
	// maxHeldEntries is how many ended entries of one person one turn carries.
	maxHeldEntries = 16
	// maxEntryDigits is how many keys one entry carries.
	maxEntryDigits = 32
)

// keysRetry is how soon entries the agent did not take yet are offered again.
const keysRetry = 250 * time.Millisecond

// keyEntry is the keys one person has pressed so far.
type keyEntry struct {
	participant stt.Participant
	digits      string
	due         time.Time
}

// heldEntries are the ended entries of one person that the agent did not take yet.
type heldEntries struct {
	participant stt.Participant
	entries     []string
	due         time.Time
}

// collect runs until keys closes. Entries still open or held then are dropped, since the call
// is over and nobody hears an answer to them.
func (k keyEntries) collect(keys <-chan KeyPress) {
	open := map[string]*keyEntry{}
	held := map[string]*heldEntries{}
	timer := time.NewTimer(k.wait)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case key, ok := <-keys:
			if !ok {
				return
			}
			k.press(open, held, key)
		case <-timer.C:
			now := time.Now()
			for person, entry := range open {
				if !now.Before(entry.due) {
					delete(open, person)
					k.end(held, entry)
				}
			}
			for person, waiting := range held {
				if !now.Before(waiting.due) {
					delete(held, person)
					k.offer(held, waiting)
				}
			}
		}
		var next time.Time
		for _, entry := range open {
			if next.IsZero() || entry.due.Before(next) {
				next = entry.due
			}
		}
		for _, waiting := range held {
			if next.IsZero() || waiting.due.Before(next) {
				next = waiting.due
			}
		}
		if !next.IsZero() {
			timer.Reset(time.Until(next))
		}
	}
}

func (k keyEntries) press(open map[string]*keyEntry, held map[string]*heldEntries, key KeyPress) {
	person := key.Participant.UserID
	entry := open[person]
	if entry == nil {
		entry = &keyEntry{participant: key.Participant}
		open[person] = entry
		k.pressed(key.Participant)
	}
	// A key pressed before the person was reported names them by user only.
	if key.Participant.ID != "" {
		entry.participant = key.Participant
	}
	if k.endKey != "" && key.Digit == k.endKey {
		delete(open, person)
		// A menu can ask for the end key alone ("press # to hear this again").
		if entry.digits == "" {
			entry.digits = key.Digit
		}
		k.end(held, entry)
		return
	}
	entry.due = time.Now().Add(k.wait)
	if len(entry.digits) >= maxEntryDigits {
		k.dropped(entry.participant)
		return
	}
	entry.digits += key.Digit
}

// end gives an ended entry to entered. While the person has entries held, it joins them, so
// the entries go to the agent in the order the person pressed them.
func (k keyEntries) end(held map[string]*heldEntries, entry *keyEntry) {
	waiting := held[entry.participant.UserID]
	if waiting == nil {
		k.offer(held, &heldEntries{participant: entry.participant, entries: []string{entry.digits}})
		return
	}
	if entry.participant.ID != "" {
		waiting.participant = entry.participant
	}
	if len(waiting.entries) >= maxHeldEntries {
		k.dropped(entry.participant)
		return
	}
	waiting.entries = append(waiting.entries, entry.digits)
}

// offer gives held entries to entered, or holds them again if entered does not take them yet.
func (k keyEntries) offer(held map[string]*heldEntries, waiting *heldEntries) {
	if k.entered(waiting.participant, waiting.entries) {
		return
	}
	waiting.due = time.Now().Add(keysRetry)
	held[waiting.participant.UserID] = waiting
}

// consumeKeys answers each entry of keys a person presses as a turn of theirs.
func (a *Agent) consumeKeys(keypad Keypad) {
	defer a.running.Done()
	logged := false
	keyEntries{
		endKey:  a.options.Keypad.EndKey,
		wait:    a.options.Keypad.Wait,
		pressed: a.keyPressed,
		entered: a.keysEntered,
		// Only the first drop of a call is logged, since a person who holds a key down drops many
		// keys.
		dropped: func(participant stt.Participant) {
			if !logged {
				logged = true
				a.logger.Debug(
					"keys were dropped: a person pressed more keys than one turn can hold",
					"participant", participant.UserID)
			}
		},
	}.collect(keypad.Keys())
}

// keyPressed stops the reply that is being spoken, as the person's voice would, because a key
// pressed over a spoken menu answers the menu. A speech-to-speech model decides on its own turns.
// A key does not stop a key reply while the model writes it: the key goes into the next entry.
func (a *Agent) keyPressed(participant stt.Participant) {
	if a.native() {
		return
	}
	if !a.floor().Talking || a.writingKeyReply() {
		return
	}
	a.perform(Action{Kind: ActInterrupt, Participant: participant, Interruption: interruption{cause: causeKeys}})
}

// keysEntered answers a person's entries of keys as a turn of theirs, unless they left the
// call. It does not take them while the model writes a key reply, so people who keep pressing
// keys start one request at a time.
func (a *Agent) keysEntered(participant stt.Participant, entries []string) bool {
	if a.writingKeyReply() {
		return false
	}
	a.mu.Lock()
	_, left := a.departed[participant.ID]
	if participant.ID == "" {
		// The edge names by user only a person it has not reported yet, or one who left.
		sessions, seen := a.sessionsOf[participant.UserID]
		left = seen && len(sessions) == 0
	}
	a.mu.Unlock()
	if left {
		return true
	}
	text := keysText(entries)
	if a.native() {
		// A speech-to-speech model starts its reply only when it says so. Until then, later keys
		// must not send another turn.
		a.mu.Lock()
		a.nativeKeysAsked = true
		a.mu.Unlock()
		session := a.speech()
		if err := a.respondNativeSession(a.ctx, session, text, nil, participant); err != nil {
			a.mu.Lock()
			a.nativeKeysAsked = false
			a.mu.Unlock()
			if !errors.Is(err, errNotJoined) && !a.deliveredUnpaidRefusal(session, err) {
				a.fail(err, "sts")
			}
		}
		return true
	}
	turnID := replyPrefix + turnStamp()
	a.mu.Lock()
	a.keyTurn = turnID
	a.mu.Unlock()
	sendHeard(a.emitter, a.options.OnHeard, Heard{Participant: participant, Text: text})
	err := a.respondTurn(turnID, participant, text, heard{at: time.Now()}, "", nil, options.LLM{}, routing.Caller{}, false, "")
	if err != nil && !errors.Is(err, errNotJoined) {
		a.fail(err, "llm")
	}
	return true
}

// writingKeyReply reports whether the model is writing a reply to keys. A speech-to-speech model
// does not say which reply answers the keys, so any reply it writes counts. A key turn it has
// not started yet counts too.
func (a *Agent) writingKeyReply() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.native() {
		return a.generating || a.nativeKeysAsked
	}
	return a.generating && a.speakingTurn == a.keyTurn
}

// keysText returns the entries as the model reads them, each in its own brackets. The brackets
// say that the person pressed the keys and did not say them. Two entries are not read as one
// number.
func keysText(entries []string) string {
	var text strings.Builder
	for i, digits := range entries {
		if i > 0 {
			text.WriteString(" ")
		}
		text.WriteString("[pressed on the phone keypad: " + digits + "]")
	}
	return text.String()
}
