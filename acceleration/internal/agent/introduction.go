package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// greetingDue is how long an introduction waits for the first words of the person who joined. People
// greet when they pick up, and the transcriber needs a moment to write the greeting down.
const greetingDue = time.Second

// greetingLimit is the longest an introduction waits for people to stop talking before it begins, and for a
// decision after it ends. It is also the longest that one question about a refusal takes. A greeting takes two or
// three seconds, and a recording or a loud room may never be quiet.
const greetingLimit = 5 * time.Second

// introduction tracks the progress of a warm transfer's introduction from when the person joins. Agent.mu
// guards it.
type introduction struct {
	// asked is set once the voice or the native model has been given the summary.
	asked bool
	// turn is the id of the reply that says the introduction. A native model gives that id only when the
	// reply starts.
	turn string
	// played is set once the voice has sent the whole introduction.
	played bool

	// ctx is the transfer's. The request about the person's words ends with it.
	ctx context.Context
	// known is everybody heard before the dial. Anybody else counts as the person who joined.
	known map[string]struct{}
	// said is what the people who joined have said since, oldest first.
	said []personSaid
	// weighing is the request about said that is not answered yet, or nil.
	weighing *weighing
	// refused is the last clear answer: whether the person refuses to take the caller.
	refused bool
	// warned is set once the log says that a request got no clear answer.
	warned bool
}

// personSaid is one line of a person who joined.
type personSaid struct {
	participantID, text string
}

// weighing is a request to the model about what the person who joined has said.
type weighing struct{ cancel context.CancelFunc }

// refusalPrefix starts the id of a request that asks whether a person refuses the caller.
const refusalPrefix = "refusal-"

// decisionPoll is how often the agent looks for the answer before it leaves. It is short, since the people on the
// call wait in silence.
const decisionPoll = 20 * time.Millisecond

// lastOf returns the index of the last line of a participant, or -1.
func (i *introduction) lastOf(participantID string) int {
	for at, line := range slices.Backward(i.said) {
		if line.participantID == participantID {
			return at
		}
	}
	return -1
}

// news reports whether the words can change the answer. Words of somebody in known and words already asked about
// cannot. A murmur can only take back a refusal, so it counts after one, and while an answer is on its way.
func (i *introduction) news(ready candidate) bool {
	if _, known := i.known[ready.Participant.ID]; known {
		return false
	}
	if onlyMurmurs(ready.Said()) && !i.refused && i.weighing == nil {
		return false
	}
	last := i.lastOf(ready.Participant.ID)
	return last < 0 || !sameWords(i.said[last].text, ready.Said())
}

// adds keeps the words, and returns all that the people who joined have said.
func (i *introduction) adds(ready candidate) string {
	line := personSaid{participantID: ready.Participant.ID, text: ready.Said()}
	// The cadence sends a sentence again when it grows, so the longer text replaces the shorter one. It goes last,
	// since the last decision counts.
	if last := i.lastOf(line.participantID); last >= 0 && opensWith(line.text, i.said[last].text) {
		i.said = slices.Delete(i.said, last, last+1)
	}
	i.said = append(i.said, line)
	lines := make([]string, len(i.said))
	for at, line := range i.said {
		lines[at] = line.text
	}
	return strings.Join(lines, "\n")
}

// onlyMurmurs reports whether text has nothing but noise and the words of somebody who listens.
func onlyMurmurs(text string) bool {
	return !slices.ContainsFunc(wordList(text), func(word string) bool {
		_, murmur := murmurs[word]
		return !murmur && !nonSpeechNoise[word]
	})
}

// weigh asks the model about a refusal each time a person who joined says something new. It cancels the older
// request, so the answer to that one does not count.
func (a *Agent) weigh(ready candidate) {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := a.introduction
	if a.closed || a.harness == nil || i == nil || !i.news(ready) {
		return
	}
	said, current := i.adds(ready), a.harness
	if i.weighing != nil {
		i.weighing.cancel()
	}
	ctx, cancel := context.WithTimeout(i.ctx, greetingLimit)
	asked := &weighing{cancel: cancel}
	i.weighing = asked
	a.running.Add(1)
	goroutine.Go(a.ctx, func() {
		defer a.running.Done()
		defer cancel()
		refuses, err := current.Refuses(ctx, refusalPrefix+turnStamp(), said)
		a.mu.Lock()
		defer a.mu.Unlock()
		if i.weighing != asked {
			return
		}
		i.weighing = nil
		if err == nil {
			i.refused = refuses
		} else if i.ctx.Err() == nil && !i.warned {
			i.warned = true
			a.logger.Warn("could not tell whether the person accepts the transfer", "reason", unclearBecause(err))
		}
	})
}

// unclearBecause names the reason in fixed words, since the text of an error can repeat what a person said.
func unclearBecause(err error) string {
	switch {
	case errors.Is(err, harness.ErrDecisionUnreadable):
		return "not readable"
	case errors.Is(err, harness.ErrDecisionUnknown):
		return "neither leave nor stay"
	}
	return "no answer"
}

// awaitDecision waits until the person who joined has finished their sentence and the model has answered about it.
// It returns at once if neither is pending.
func (a *Agent) awaitDecision(ctx context.Context, joined []string) {
	ctx, cancel := context.WithTimeout(ctx, greetingLimit)
	defer cancel()
	ticker := time.NewTicker(decisionPoll)
	defer ticker.Stop()
	for a.undecided() && !a.allLeft(joined) {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// undecided reports whether what the person who joined says can still change the decision to leave.
func (a *Agent) undecided() bool {
	unsettled := a.cadence.Unsettled()
	a.mu.Lock()
	defer a.mu.Unlock()
	i := a.introduction
	return a.introducedLocked() && !a.callerLeftLocked() && (i.weighing != nil || slices.ContainsFunc(unsettled, func(saying candidate) bool {
		_, known := i.known[saying.Participant.ID]
		return !known && saying.Text == "" || i.news(saying)
	}))
}

// refused reports whether the agent must stay because the person refused to take the caller.
func (a *Agent) refused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.introduction.refused && !a.callerLeftLocked()
}

// callerLeftLocked reports whether everybody heard before the dial has left, so nobody is there to stay with. The
// function that calls it holds a.mu.
func (a *Agent) callerLeftLocked() bool {
	for id := range a.introduction.known {
		if _, left := a.departed[id]; !left {
			return false
		}
	}
	return len(a.introduction.known) > 0
}

// started reports whether the introduction has begun. From then on, speech does not stop the agent.
func (i *introduction) started() bool { return i != nil && i.asked }

// awaited reports whether a native model was asked for the introduction and has not begun it.
func (i *introduction) awaited() bool { return i.started() && i.turn == "" }

// sent notes that the voice has finished a turn. whole is false when it stopped before the end.
func (i *introduction) sent(turnID string, whole bool) {
	if i.started() && i.turn == turnID && whole {
		i.played = true
	}
}

// spokenWhole reports whether a voice made all the sound of an utterance.
func spokenWhole(done tts.SynthesisComplete) bool {
	return !done.Interrupted && done.AudioDurationMs > 0
}

// awaitGreeting waits until the person who joined has finished their greeting, so the agent does not
// talk over it.
func (a *Agent) awaitGreeting(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, greetingLimit)
	defer cancel()
	ticker := time.NewTicker(arrivalPoll)
	defer ticker.Stop()
	for joined := time.Now(); ; {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		a.mu.Lock()
		talking := a.callerHasFloorLocked()
		a.mu.Unlock()
		if !talking && !a.converse.Listening() && time.Since(joined) >= greetingDue {
			return
		}
	}
}

// introducedLocked reports whether the introduction played to its end. The caller holds the lock.
func (a *Agent) introducedLocked() bool {
	if a.introduction == nil || !a.introduction.played {
		return false
	}
	_, cut := a.abandoned[a.introduction.turn]
	return !cut
}

// introductionCut returns the error for a transfer that keeps the agent on the call after the person
// joined. If the agent is closed, the error says why the agent closed, since there is nobody to speak to.
func (a *Agent) introductionCut(joined []string) error {
	if err := a.ctx.Err(); err != nil {
		return fmt.Errorf("agent: finish the handover summary: %w", err)
	}
	if a.allLeft(joined) {
		return errPersonLeft
	}
	return errIntroductionCut
}
