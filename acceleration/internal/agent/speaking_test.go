package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// heardAt is where the Speaking for a synthesis is among events, -1 for none.
func heardAt(events []Event, synthesisID string) int {
	return slices.IndexFunc(events, func(event Event) bool {
		speaking, ok := event.(Speaking)
		return ok && speaking.SynthesisID == synthesisID
	})
}

// spokeAt is where the Spoke for a synthesis is among events, -1 for none.
func spokeAt(events []Event, synthesisID string) int {
	return slices.IndexFunc(events, func(event Event) bool {
		spoke, ok := event.(Spoke)
		return ok && spoke.SynthesisID == synthesisID
	})
}

// sentTo is what the voice was sent for each synthesis.
func sentTo(requests []tts.Request) map[string]string {
	sent := map[string]string{}
	for _, request := range requests {
		sent[request.ID] += request.Text
	}
	return sent
}

// sayQuietly has the agent say a line to a voice that makes no audio of its own, so the
// test sends it.
func (s *AgentSuite) sayQuietly(line string) Said {
	s.voice.mu.Lock()
	s.voice.silent = true
	s.voice.mu.Unlock()
	s.Require().NoError(s.agent.Say(s.ctx, line))
	s.eventually(func() bool { return countOf[Said](s.reported()) == 1 }, "the line was never said")
	said, _ := firstOf[Said](s.reported())
	return said
}

func (s *AgentSuite) TestEachSentenceIsReportedHeardWithItsWordsBeforeItIsReportedSpoken() {
	s.join(false)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "hello")

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 2 }, "the reply was never spoken")
	reported := s.reported()
	sent := sentTo(s.voice.spoken())
	s.Equal(2, countOf[Speaking](reported), "one for each sentence the voice took")
	for index, event := range reported {
		spoke, ok := event.(Spoke)
		if !ok {
			continue
		}
		heard := heardAt(reported, spoke.SynthesisID)
		s.Require().GreaterOrEqual(heard, 0, "%s was never reported heard", spoke.SynthesisID)
		s.Less(heard, index, "it is heard before it is reported spoken")
		speaking := reported[heard].(Speaking)
		s.Equal(spoke.TurnID, speaking.TurnID)
		s.Equal(sent[spoke.SynthesisID], speaking.Text, "the words are exactly what the voice was sent")
		s.EqualValues(len(sent[spoke.SynthesisID]), spoke.Characters, "the characters are the voice's")
		s.False(speaking.At.IsZero())
	}
}

func (s *AgentSuite) TestAGreetingIsReportedHeardWithTheWordsItSays() {
	s.join(true)

	s.Require().NoError(s.agent.Say(s.ctx, "welcome"))

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the greeting was never spoken")
	reported := s.reported()
	said, _ := firstOf[Said](reported)
	speaking, _ := firstOf[Speaking](reported)
	spoke, _ := firstOf[Spoke](reported)
	s.Equal(said.TurnID, speaking.TurnID)
	s.Equal("welcome", speaking.Text)
	s.Equal(speaking.SynthesisID, spoke.SynthesisID)
	s.EqualValues(len("welcome"), spoke.Characters)
	s.Less(heardAt(reported, spoke.SynthesisID), spokeAt(reported, spoke.SynthesisID))
}

func (s *AgentSuite) TestAStreamedReplyIsReportedHeardWithTheStartOfWhatItSays() {
	s.join(true)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "hello")

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the reply was never spoken")
	reported := s.reported()
	spoke, _ := firstOf[Spoke](reported)
	s.Equal(1, countOf[Speaking](reported), "a streaming voice says the whole reply as one utterance")
	speaking, _ := firstOf[Speaking](reported)
	whole := sentTo(s.voice.spoken())[spoke.SynthesisID]
	s.NotEmpty(speaking.Text)
	s.True(strings.HasPrefix(whole, speaking.Text), "%q is not how %q starts", speaking.Text, whole)
	s.Less(heardAt(reported, spoke.SynthesisID), spokeAt(reported, spoke.SynthesisID))
}

func (s *AgentSuite) TestAnUtteranceIsReportedHeardWhenTheTrackTakesItsFirstFrame() {
	s.onFakeClock(func() {
		s.edgeFactory = func(base *loopbackEdge) Edge {
			return &markedEdge{loopbackEdge: base, trackDelay: 150 * time.Millisecond}
		}
		s.join(true)
		said := s.sayQuietly("welcome")
		published := time.Now()

		s.synthesises(said.TurnID)

		s.eventually(func() bool { return countOf[Speaking](s.reported()) == 1 }, "the line was never reported heard")
		speaking, _ := firstOf[Speaking](s.reported())
		s.GreaterOrEqual(speaking.At.Sub(published), 100*time.Millisecond,
			"reported when it was published rather than when the track took it")
		s.Equal("welcome", speaking.Text)
		s.Zero(countOf[Spoke](s.reported()), "the voice has not finished it")

		s.voice.emitter.Send(tts.SynthesisComplete{SynthesisID: said.TurnID, Characters: 7, AudioDurationMs: 10})

		s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the line was never spoken")
		reported := s.reported()
		s.Less(heardAt(reported, said.TurnID), spokeAt(reported, said.TurnID))
		s.Equal(1, countOf[Speaking](reported))
	})
}

func (s *AgentSuite) TestAnUtteranceFinishedBeforeTheTrackTakesItIsStillHeardBeforeItIsSpoken() {
	s.onFakeClock(func() {
		// A short line behind speech already queued is all synthesised before the track gets to
		// it, which is what the stub voice does with every line.
		s.edgeFactory = func(base *loopbackEdge) Edge {
			return &markedEdge{loopbackEdge: base, trackDelay: 150 * time.Millisecond}
		}
		s.join(true)

		s.Require().NoError(s.agent.Say(s.ctx, "welcome"))

		s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the line was never spoken")
		reported := s.reported()
		spoke, _ := firstOf[Spoke](reported)
		s.Require().GreaterOrEqual(heardAt(reported, spoke.SynthesisID), 0, "the line was never reported heard")
		s.Less(heardAt(reported, spoke.SynthesisID), spokeAt(reported, spoke.SynthesisID))
		events := s.events
		s.Never(func() bool { return countOf[Speaking](events.seen()) > 1 }, 300*time.Millisecond, 10*time.Millisecond,
			"the track taking it later reported it heard a second time")
	})
}

func (s *AgentSuite) TestAnUtteranceTalkedOverIsStillReportedHeard() {
	s.join(true)
	said := s.sayQuietly("welcome to the clinic")
	s.synthesises(said.TurnID)
	s.eventually(func() bool { return countOf[Speaking](s.reported()) == 1 }, "the line was never reported heard")

	s.agent.Interrupt()

	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
	reported := s.reported()
	s.Less(heardAt(reported, said.TurnID), slices.IndexFunc(reported, func(event Event) bool {
		_, ok := event.(Interrupted)
		return ok
	}))
	s.Zero(countOf[Spoke](reported), "it was not heard in full")
}

func (s *AgentSuite) TestAnUtteranceCutOffBeforeAnyOfItWentOutIsNeverReportedHeard() {
	s.onFakeClock(func() {
		s.join(true)
		said := s.sayQuietly("welcome to the clinic")
		s.agent.Interrupt()
		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")

		s.synthesises(said.TurnID)

		events := s.events
		s.Never(func() bool { return countOf[Speaking](events.seen()) > 0 }, 200*time.Millisecond, 10*time.Millisecond,
			"audio that was dropped was reported heard")
	})
}

func (s *AgentSuite) TestANativeReplyIsReportedHeardWithItsTranscriptBeforeItIsSpoken() {
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { agent.Close() })
	seen := collect(agent)
	source := make(chan sts.Event, 8)
	ordered := make(chan sts.Event, 8)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(2)
	go agent.receiveSTS(agent.pipe, source, ordered)
	go agent.consumeSTS(agent.pipe, nil, ordered)
	s.T().Cleanup(func() { close(source) })

	pcm := audio.PcmData{Samples: []int16{1, 2, 3}, SampleRate: 24000, Channels: 1}
	source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()}
	source <- sts.OutputTranscript{ResponseID: "r1", Mode: stt.ModeDelta, Text: "Hi there."}
	source <- sts.AudioChunk{ResponseID: "r1", Generation: 1, Audio: pcm}
	source <- sts.ResponseComplete{ResponseID: "r1", Generation: 1, AudioDurationMs: 10}

	s.Eventually(func() bool { return countOf[Spoke](seen.seen()) == 1 }, 2*time.Second, time.Millisecond)
	reported := seen.seen()
	speaking, _ := firstOf[Speaking](reported)
	spoke, _ := firstOf[Spoke](reported)
	s.Equal("r1", speaking.TurnID)
	s.Equal("Hi there.", speaking.Text)
	s.Equal("r1", spoke.SynthesisID)
	s.EqualValues(len("Hi there."), spoke.Characters, "a speech-to-speech model's are its transcript's")
	s.Equal(&MessageSpan{End: 9}, speaking.Message, "its message is its transcript")
	s.Equal(&MessageSpan{End: 9}, spoke.Message)
	s.Less(heardAt(reported, "r1"), spokeAt(reported, "r1"))
}

// repliesUnderOneTurn has the agent answer, and checks every utterance of the reply is
// reported heard and spoken under the turn its text was written under: the transcript stores
// a reply under the turn its deltas name, and a page pairs that message with how much of it
// has been heard by the turn speaking and spoke name.
func (s *AgentSuite) repliesUnderOneTurn(streamingVoice bool) {
	s.join(streamingVoice)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "hello")

	s.eventually(func() bool { return countOf[Responded](s.reported()) == 1 && countOf[Spoke](s.reported()) > 0 },
		"the reply was never spoken")
	reported := s.reported()
	responded, _ := firstOf[Responded](reported)
	delta, _ := firstOf[ResponseDelta](reported)
	s.Require().NotEmpty(responded.TurnID)
	s.Equal(responded.TurnID, delta.TurnID)
	s.Positive(countOf[Speaking](reported))
	for _, event := range reported {
		switch typed := event.(type) {
		case Speaking:
			s.Equal(responded.TurnID, typed.TurnID, "%s", typed.SynthesisID)
		case Spoke:
			s.Equal(responded.TurnID, typed.TurnID, "%s", typed.SynthesisID)
		}
	}
}

func (s *AgentSuite) TestASentenceAtATimeIsReportedHeardUnderTheTurnTheReplyIsWrittenAs() {
	s.repliesUnderOneTurn(false)
}

func (s *AgentSuite) TestAStreamedReplyIsReportedHeardUnderTheTurnItIsWrittenAs() {
	s.repliesUnderOneTurn(true)
}

// queuedMarkedEdge is a marked edge that also counts its queue, holding as much speech
// waiting as the test says.
type queuedMarkedEdge struct {
	*markedEdge
	mu      sync.Mutex
	waiting time.Duration
}

func (e *queuedMarkedEdge) PlayoutStats() PlayoutStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return PlayoutStats{Waiting: e.waiting}
}

func (s *AgentSuite) TestAnUtteranceReportedBeforeTheTrackGetsToItSaysHowLongUntilItIsHeard() {
	// Its speaking comes as it finishes being made, behind speech still queued: the page
	// starts it when that has played, not when it was told.
	edge := &queuedMarkedEdge{waiting: 2 * time.Second}
	s.edgeFactory = func(base *loopbackEdge) Edge {
		edge.markedEdge = &markedEdge{loopbackEdge: base, trackDelay: time.Hour}
		return edge
	}
	s.join(true)

	s.Require().NoError(s.agent.Say(s.ctx, "welcome"))

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the line was never spoken")
	speaking, _ := firstOf[Speaking](s.reported())
	spoke, _ := firstOf[Spoke](s.reported())
	s.InDelta(2000-spoke.AudioDurationMs, speaking.DelayMs, 0.001, "the queue ahead of it, less its own audio")
}

func (s *AgentSuite) TestAnUtteranceHeardFromTheStartIsNotDelayed() {
	s.join(true)

	s.Require().NoError(s.agent.Say(s.ctx, "welcome"))

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the line was never spoken")
	speaking, _ := firstOf[Speaking](s.reported())
	s.Zero(speaking.DelayMs)
}

func (s *AgentSuite) TestAnUtteranceTalkedOverSaysHowMuchOfItWasHeard() {
	s.join(true)
	said := s.sayQuietly("welcome to the clinic")
	s.synthesises(said.TurnID)
	s.synthesises(said.TurnID)
	s.eventually(func() bool { return countOf[Speaking](s.reported()) == 1 }, "the line was never reported heard")

	s.agent.Interrupt()

	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
	cut, _ := firstOf[Interrupted](s.reported())
	s.Equal(said.TurnID, cut.SynthesisID)
	s.Positive(cut.HeardMs)
	s.LessOrEqual(cut.HeardMs, 20.0, "never more than the two 10 ms chunks published")
	s.Equal(&MessageSpan{End: 21}, cut.Message, "where the line it was heard of is in its message")
}

func (s *AgentSuite) TestAReplyCutOffBeforeAnyOfItWasHeardSaysNothingOfWhatWasHeard() {
	s.join(true)
	said := s.sayQuietly("welcome to the clinic")

	s.agent.Interrupt()

	s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
	cut, _ := firstOf[Interrupted](s.reported())
	s.Equal(said.TurnID, cut.TurnID)
	s.Empty(cut.SynthesisID)
	s.Zero(cut.HeardMs)
	s.Nil(cut.Message)
}

func (s *AgentSuite) TestAnUtteranceThatFinishedIsNotOpenedAgainByALateDelta() {
	s.join(true)
	s.agent.sending("turn-1", "turn-1", "Hello", MessageSpan{End: 5})
	s.agent.takeUtterance("turn-1")

	s.agent.sending("turn-1", "turn-1", " again", MessageSpan{Start: 5, End: 11})

	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	s.Nil(s.agent.utteranceLocked("turn-1"), "it would wait forever for a completion that never comes")
}

func (s *AgentSuite) TestOnlyTheLatestFinishedUtterancesAreRemembered() {
	s.join(true)
	for index := range finishedKept + 1 {
		s.agent.takeUtterance(fmt.Sprintf("turn-%d", index))
	}

	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	s.Len(s.agent.finished, finishedKept)
	s.NotContains(s.agent.finished, "turn-0")
	s.Contains(s.agent.finished, fmt.Sprintf("turn-%d", finishedKept))
}

func (s *AgentSuite) TestAnUtteranceTheVoiceRefusedIsLetGoOf() {
	s.join(false)
	s.voice.mu.Lock()
	s.voice.refuses = errors.New("stub: refused")
	s.voice.mu.Unlock()

	s.Error(s.agent.speakSentence("turn-1", "Hello there.", MessageSpan{End: 12}))

	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	s.Empty(s.agent.heard)
}

func (s *AgentSuite) TestAStreamedDeltaTheVoiceRefusedIsLetGoOf() {
	s.join(true)
	s.voice.mu.Lock()
	s.voice.refuses = errors.New("stub: refused")
	s.voice.mu.Unlock()

	s.Error(s.agent.speakSentence("turn-1", "Hello there.", MessageSpan{End: 12}))

	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	s.Empty(s.agent.heard, "only a final request was let go of before")
}

func (s *AgentSuite) TestClosingTheAgentLetsGoOfWhatItWasSaying() {
	s.join(true)
	s.agent.sending("turn-1", "turn-1", "Hello", MessageSpan{End: 5})

	s.Require().NoError(s.agent.Close())

	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	s.Empty(s.agent.heard)
}

func (s *AgentSuite) TestANativeReplyTheSessionDroppedIsLetGoOfWhenTheSessionEnds() {
	agent, err := New(Options{CustomerID: "acme", Edge: newLoopbackEdge(), STS: &stsrouter.Router{}, STSTarget: "openai/gpt-realtime-2"})
	s.Require().NoError(err)
	agent.ctx, agent.cancel = context.WithCancel(s.ctx)
	s.T().Cleanup(func() { agent.Close() })
	collect(agent)
	source := make(chan sts.Event, 8)
	ordered := make(chan sts.Event, 8)
	agent.pipe = newPipeline(agent.ctx, true)
	agent.pipe.running.Add(2)
	go agent.receiveSTS(agent.pipe, source, ordered)
	go agent.consumeSTS(agent.pipe, nil, ordered)

	source <- sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()}
	s.Eventually(func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		return agent.utteranceLocked("r1") != nil
	}, 2*time.Second, time.Millisecond)

	close(source)

	s.Eventually(func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		return len(agent.heard) == 0
	}, 2*time.Second, time.Millisecond, "it never completes, so it would be kept forever")
}

// repliedWith has the agent answer with the model's deltas, and returns the reply's message as
// the transcript keeps it once said (the Responded text), with what was reported of it. It
// first checks that message is how the message shown while it was written (its deltas)
// starts, so offsets into one are offsets into the other.
func (s *AgentSuite) repliedWith(streamingVoice bool, deltas ...string) (string, []Event) {
	s.join(streamingVoice)
	s.model.reply = deltas
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "hello")

	s.eventually(func() bool {
		reported := s.reported()
		return countOf[Responded](reported) == 1 && countOf[Spoke](reported) == len(sentTo(s.voice.spoken()))
	}, "the reply was never spoken")
	reported := s.reported()
	responded, _ := firstOf[Responded](reported)
	var written strings.Builder
	for _, event := range reported {
		if delta, ok := event.(ResponseDelta); ok {
			written.WriteString(delta.Text)
		}
	}
	s.True(strings.HasPrefix(written.String(), responded.Text),
		"the message settled as %q, which is not how %q started", responded.Text, written.String())
	return responded.Text, reported
}

// heardIn is the part of a message an utterance was said from.
func heardIn(message string, span *MessageSpan) string {
	runes := []rune(message)
	return string(runes[min(span.Start, len(runes)):min(span.End, len(runes))])
}

// spokenFrom checks each utterance reported spoken was said from the message, one after
// another from its start to its end, and returns what each was said from, by synthesis.
func (s *AgentSuite) spokenFrom(message string, reported []Event) map[string]string {
	from := map[string]string{}
	at := 0
	for _, event := range reported {
		spoke, ok := event.(Spoke)
		if !ok {
			continue
		}
		s.Require().NotNil(spoke.Message, "%s says nothing of where it is in the message", spoke.SynthesisID)
		s.Equal(at, spoke.Message.Start, "%s does not start where the one before it ended", spoke.SynthesisID)
		at = spoke.Message.End
		from[spoke.SynthesisID] = heardIn(message, spoke.Message)
	}
	s.Equal(utf8.RuneCountInString(message), at, "the utterances do not reach the end of %q", message)
	return from
}

func (s *AgentSuite) TestEachSentenceIsSaidFromWhereItIsInTheReplysMessage() {
	message, reported := s.repliedWith(false, "Hello there. ", "How are you?")

	from := s.spokenFrom(message, reported)

	sent := sentTo(s.voice.spoken())
	s.Len(from, 2)
	for id, said := range from {
		s.Equal(sent[id], strings.TrimSpace(said))
	}
	for _, event := range reported {
		if speaking, ok := event.(Speaking); ok {
			s.Equal(sent[speaking.SynthesisID], strings.TrimSpace(heardIn(message, speaking.Message)),
				"it starts being heard from the same place")
		}
	}
}

func (s *AgentSuite) TestADirectionTheVoiceActsIsNotCountedInTheMessage() {
	s.performing = "You may write stage directions in square brackets."
	message, reported := s.repliedWith(false, "[laughs] That ", "is a good one. Sure thing [sighs] that ", "works for me.")

	from := s.spokenFrom(message, reported)

	s.Equal("That is a good one. Sure thing that works for me.", message)
	s.Contains(said(s.voice.spoken()), "[laughs]", "the voice is still given the directions to act")
	s.ElementsMatch([]string{"That is a good one.", " Sure thing that works for me."}, slices.Collect(maps.Values(from)))
}

func (s *AgentSuite) TestADirectionTheVoiceCannotActIsTakenOutOfTheMessageAndWhatItIsSentAlike() {
	message, reported := s.repliedWith(false, "[laughs] That ", "is a good one.")

	from := s.spokenFrom(message, reported)

	s.Equal("That is a good one.", message)
	s.ElementsMatch([]string{"That is a good one."}, slices.Collect(maps.Values(from)))
}

func (s *AgentSuite) TestBlankSpaceBeforeAReplyIsNotInItsMessage() {
	message, reported := s.repliedWith(false, "\n ", "Hello there. ", "How are you?")

	from := s.spokenFrom(message, reported)

	s.Equal("Hello there. How are you?", message)
	s.ElementsMatch([]string{"Hello there.", " How are you?"}, slices.Collect(maps.Values(from)))
}

func (s *AgentSuite) TestAStreamedReplyIsSaidFromItsMessageAsFarAsItHadBeenSent() {
	message, reported := s.repliedWith(true, "Your card ends in last four 1234. ", "Is that right?")

	from := s.spokenFrom(message, reported)

	s.Equal(map[string]string{s.voice.spoken()[0].ID: message}, from, "one utterance, all of the message")
	speaking, _ := firstOf[Speaking](reported)
	s.Require().NotNil(speaking.Message)
	s.Zero(speaking.Message.Start)
	s.True(strings.HasPrefix(message, heardIn(message, speaking.Message)))
	s.GreaterOrEqual(speaking.Message.End, utf8.RuneCountInString("Your card ends in last four 1234."),
		"the first sentence had been sent before any of it was heard")
}

func (s *AgentSuite) TestALineSaidAsWrittenIsAllOfItsMessage() {
	s.join(true)

	s.Require().NoError(s.agent.Say(s.ctx, "Welcome to the café."))

	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 1 }, "the line was never spoken")
	speaking, _ := firstOf[Speaking](s.reported())
	spoke, _ := firstOf[Spoke](s.reported())
	whole := &MessageSpan{End: 20}
	s.Equal(whole, speaking.Message)
	s.Equal(whole, spoke.Message)
}

// What the agent is saying, for the flow controller, is the turn's text so far, or before it has
// any the agent's last line; and that line is the turn's own once the turn has kept it, or else
// the line before a turn that has said and written nothing yet, as the answer after a tool's
// result is until its first words.
func TestWhatTheAgentIsSayingIsItsTurnsOrTheLineBefore(t *testing.T) {
	history := []llm.Message{
		{Role: llm.User, Content: "Where is my order?"},
		{Role: llm.Assistant, Content: "Let me look that up.", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "lookup_order"}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"status":"shipped"}`},
	}
	a := &Agent{speakingTurn: "turn-2", keptReply: "turn-1"}
	reply, unsaid := a.replyLocked(history)
	require.Equal(t, "Let me look that up.", reply)
	require.True(t, unsaid, "the answer after the result has said nothing yet")

	a.speakingTurn = "turn-1"
	reply, unsaid = a.replyLocked(history)
	require.Equal(t, "Let me look that up.", reply)
	require.False(t, unsaid, "the line the turn kept is the one it is saying")

	a.speakingTurn, a.saying = "turn-2", "It shipped"
	reply, unsaid = a.replyLocked(history)
	require.Equal(t, "It shipped", reply)
	require.False(t, unsaid, "the turn's own words so far")
}

// A reply the model finished is kept as the turn's line, which is what the agent goes on saying
// while its audio plays out.
func (s *AgentSuite) TestAFinishedReplyIsKeptAsItsTurnsLine() {
	s.join(true)
	participant := stt.Participant{ID: "alice"}
	s.model.reply = []string{"Sunny and warm."}
	s.speak(participant)
	s.says(participant, "what's the weather like in Lisbon tomorrow")
	s.eventually(func() bool { return countOf[Responded](s.reported()) == 1 }, "the reply never finished")
	responding, _ := firstOf[Responding](s.reported())
	s.agent.mu.Lock()
	defer s.agent.mu.Unlock()
	s.Equal(responding.TurnID, s.agent.keptReply)
}

// What the caller has heard of a reply is told from how long they have been hearing it, at the
// voice's speaking rate on the call, cut back to a whole word: what the model is told the agent
// "has so far said", as its rows were. With no rate measured yet the agent can't tell; with
// none of the reply out nothing was heard; and with every utterance of it finished, all of it.
func TestWhatTheCallerHasHeardOfTheReply(t *testing.T) {
	reply := "Tomorrow in Lisbon it will be sunny and warm, with a high of twenty four degrees."
	a := &Agent{heard: map[string]*utterance{}, speakingTurn: "turn-1", voiced: "turn-1"}
	u := &utterance{agent: a, turnID: "turn-1", synthesisID: "turn-1", text: reply, message: MessageSpan{End: utf8.RuneCountInString(reply)}}
	u.published.Store(true)
	u.publishedUs.Store(10_000_000)
	pulled := time.Now()
	u.pulledAt.Store(pulled.UnixNano())
	a.heard[u.synthesisID] = u
	now := pulled.Add(2 * time.Second)

	_, measured := a.replyHeardLocked(reply, now)
	require.False(t, measured, "no syntheses finished on the call: no rate to tell by")

	a.voicedChars, a.voicedMs = 150, 10_000 // 15 characters a second
	heard, measured := a.replyHeardLocked(reply, now)
	require.True(t, measured)
	require.Equal(t, "Tomorrow in Lisbon it will be", heard, "2 s at 15 a second, to a whole word")

	a.voiced = ""
	heard, measured = a.replyHeardLocked(reply, now)
	require.True(t, measured)
	require.Empty(t, heard, "none of the reply has gone out")

	a.voiced = "turn-1"
	delete(a.heard, u.synthesisID)
	heard, _ = a.replyHeardLocked(reply, now)
	require.Equal(t, reply, heard, "every utterance of it finished")
}

func TestWordTimingsOverrideSpeakingRateEstimateInReplyHeard(t *testing.T) {
	prefix := "Good morning. "
	sentence := "Tomorrow in Lisbon it rains."
	reply := prefix + sentence
	a := &Agent{heard: map[string]*utterance{}, speakingTurn: "turn-1", voiced: "turn-1"}
	u := &utterance{
		agent:       a,
		turnID:      "turn-1",
		synthesisID: "turn-1-2",
		text:        sentence,
		message:     MessageSpan{Start: utf8.RuneCountInString(prefix), End: utf8.RuneCountInString(reply)},
		timings: []tts.WordTiming{
			{Word: "Tomorrow", StartMs: 0, EndMs: 400},
			{Word: "in", StartMs: 400, EndMs: 550},
			{Word: "Lisbon", StartMs: 550, EndMs: 900},
			{Word: "it", StartMs: 900, EndMs: 1100},
			{Word: "rains.", StartMs: 1100, EndMs: 1600},
		},
	}
	u.published.Store(true)
	u.publishedUs.Store(2_000_000)
	pulled := time.Now()
	u.pulledAt.Store(pulled.UnixNano())
	a.heard[u.synthesisID] = u
	now := pulled.Add(950 * time.Millisecond)

	// Even before any synthesis has completed (no speaking rate measured), word timings tell
	// exactly what has been played.
	heard, measured := a.replyHeardLocked(reply, now)
	require.True(t, measured)
	require.Equal(t, "Good morning. Tomorrow in Lisbon", heard)

	// With a fast speaking rate that would overestimate the whole sentence, exact word timings
	// still win.
	a.voicedChars, a.voicedMs = 100, 1000
	heard, measured = a.replyHeardLocked(reply, now)
	require.True(t, measured)
	require.Equal(t, "Good morning. Tomorrow in Lisbon", heard)
}

func TestReplyHeardAndCutShortExcludeMutedPauseDuration(t *testing.T) {
	prefix, sentence := "Good morning. ", "Tomorrow in Lisbon it rains."
	reply := prefix + sentence
	pulled := time.Unix(1_000_000, 0)
	a := &Agent{
		ctx:          context.Background(),
		emitter:      NewEmitter(16),
		heard:        map[string]*utterance{},
		speakingTurn: "turn-1",
		voiced:       "turn-1",
		voicedChars:  10,
		voicedMs:     1000,
	}
	u := &utterance{
		agent:       a,
		turnID:      "turn-1",
		synthesisID: "turn-1-1",
		text:        sentence,
		message:     MessageSpan{Start: utf8.RuneCountInString(prefix), End: utf8.RuneCountInString(reply)},
		timings: []tts.WordTiming{
			{Word: "Tomorrow", StartMs: 0, EndMs: 400},
			{Word: "in", StartMs: 400, EndMs: 550},
			{Word: "Lisbon", StartMs: 550, EndMs: 900},
		},
	}
	u.published.Store(true)
	u.publishedUs.Store(2_000_000)
	u.FirstAudiblePulled(pulled)
	a.heard[u.synthesisID] = u

	// Active mute 600 ms in freezes spokenMs at 600 ms while wall clock advances 500 ms.
	a.playoutPaused = true
	a.playoutPausedTurn = "turn-1"
	a.playoutPausedFrom = pulled.Add(600 * time.Millisecond)
	now := pulled.Add(1100 * time.Millisecond)
	require.InDelta(t, 600.0, a.cutShortLocked("turn-1", now).heardMs, 0.01)
	heard, ok := a.replyHeardLocked(reply, now)
	require.True(t, ok)
	require.Equal(t, "Good morning. Tomorrow in", heard)

	// Resuming accumulates pause into pausedTotal; both word timings and rate estimate exclude it.
	a.mu.Lock()
	a.clearPlayoutPauseLocked(now)
	a.mu.Unlock()
	resumedNow := pulled.Add(1450 * time.Millisecond)
	require.InDelta(t, 950.0, a.cutShortLocked("turn-1", resumedNow).heardMs, 0.01)
	heard, ok = a.replyHeardLocked(reply, resumedNow)
	require.True(t, ok)
	require.Equal(t, "Good morning. Tomorrow in Lisbon", heard)

	u.timings = nil
	rateHeard, ok := a.replyHeardLocked(reply, resumedNow)
	require.True(t, ok)
	require.Equal(t, "Good morning. Tomorrow", rateHeard)

	// Regression: pausing during sentence 1 must not subtract from sentence 2/3 when interrupted later.
	delete(a.heard, u.synthesisID)
	s2 := &utterance{
		agent:       a,
		turnID:      "turn-1",
		synthesisID: "turn-1-2",
		text:        "Clear skies follow.",
		message:     MessageSpan{Start: utf8.RuneCountInString(reply + " "), End: utf8.RuneCountInString(reply + " Clear skies follow.")},
		timings: []tts.WordTiming{
			{Word: "Clear", StartMs: 0, EndMs: 200},
			{Word: "skies", StartMs: 200, EndMs: 400},
			{Word: "follow.", StartMs: 400, EndMs: 700},
		},
	}
	s2.published.Store(true)
	s2.publishedUs.Store(2_000_000)
	s2Pulled := pulled.Add(1600 * time.Millisecond)
	s2.FirstAudiblePulled(s2Pulled)
	a.heard[s2.synthesisID] = s2

	s2InterruptedAt := s2Pulled.Add(450 * time.Millisecond)
	require.InDelta(t, 450.0, a.cutShortLocked("turn-1", s2InterruptedAt).heardMs, 0.01)
	heard, ok = a.replyHeardLocked(reply+" Clear skies follow.", s2InterruptedAt)
	require.True(t, ok)
	require.Equal(t, reply+" Clear skies", heard)

	// Regression: snapshots taken mid-pause include the in-flight pause duration in both publishing and FirstAudiblePulled.
	a.mu.Lock()
	a.abandoned = map[string]struct{}{}
	pausedFrom := time.Now().Add(-300 * time.Millisecond)
	a.playoutPaused = true
	a.playoutPausedFrom = pausedFrom
	a.mu.Unlock()
	pub, first, _ := a.publishing("turn-2", "turn-2-1", false)
	require.True(t, pub && first)
	a.mu.Lock()
	pausedTotal := a.pausedTotal
	voicedPaused := a.voicedPausedAt
	delete(a.heard, s2.synthesisID)
	s3 := &utterance{agent: a, turnID: "turn-2", synthesisID: "turn-2-1", text: "Hello."}
	s3.published.Store(true)
	s3.publishedUs.Store(2_000_000)
	a.heard[s3.synthesisID] = s3
	s3Pulled := pausedFrom.Add(200 * time.Millisecond)
	a.mu.Unlock()
	require.GreaterOrEqual(t, voicedPaused, pausedTotal+250*time.Millisecond)

	s3.FirstAudiblePulled(s3Pulled)
	a.mu.Lock()
	a.clearPlayoutPauseLocked(pausedFrom.Add(250 * time.Millisecond))
	s3Cut := a.cutShortLocked("turn-2", pausedFrom.Add(350*time.Millisecond))
	a.mu.Unlock()
	require.Equal(t, pausedTotal+200*time.Millisecond, s3.pausedAtStart)
	require.InDelta(t, 100.0, s3Cut.heardMs, 0.01)
}

func (s *AgentSuite) TestAnnounceSkipsSpeakingWhenTurnWasAbandoned() {
	// If a turn is abandoned before its FirstAudiblePulled goroutine reaches announce(),
	// announce() must not emit Speaking after Interrupted.
	s.onFakeClock(func() {
		s.join(false)
		s.agent.mu.Lock()
		s.agent.sendingLocked("turn-gone", "turn-gone", "Hello there.", MessageSpan{Start: 0, End: 12})
		u := s.agent.heard["turn-gone"]
		s.agent.markAbandonedLocked("turn-gone")
		s.agent.mu.Unlock()

		s.True(u.abandoned.Load(), "markAbandonedLocked must flip atomic abandoned flag on open utterances")
		s.agent.announce(u, time.Now(), 0)
		// Events reach the test's collector through a buffered channel, so the check waits until
		// the collector has read every event sent.
		synctest.Wait()
		s.Zero(countOf[Speaking](s.reported()), "abandoned utterance must not emit Speaking")
	})
}

func TestCutShortAndReplyHeardRemainAccurateDuringPlayoutTailAfterSynthesisComplete(t *testing.T) {
	reply := "Tomorrow in Lisbon it will be sunny and warm with clear skies."
	pulled := time.Unix(2_000_000, 0)
	a := &Agent{
		heard:        map[string]*utterance{},
		tailHeard:    map[string]*utterance{},
		finished:     map[string]struct{}{},
		speakingTurn: "turn-1",
		voiced:       "turn-1",
		voicedChars:  150,
		voicedMs:     10_000, // 15 chars/s
	}
	u := &utterance{
		agent:       a,
		turnID:      "turn-1",
		synthesisID: "turn-1-0",
		text:        reply,
		message:     MessageSpan{Start: 0, End: utf8.RuneCountInString(reply)},
	}
	u.published.Store(true)
	u.publishedUs.Store(4_000_000) // 4 seconds queued on edge
	u.pulledAt.Store(pulled.UnixNano())
	a.heard[u.synthesisID] = u

	// TTS SynthesisComplete removes the utterance from a.heard, but audio is still playing out.
	require.Same(t, u, a.takeUtterance(u.synthesisID))

	midPlayout := pulled.Add(1500 * time.Millisecond)
	a.mu.Lock()
	cut := a.cutShortLocked("turn-1", midPlayout)
	heard, measured := a.replyHeardLocked(reply, midPlayout)
	a.mu.Unlock()
	require.Equal(t, "turn-1-0", cut.synthesisID, "edge-tail interruption must still report SynthesisID")
	require.InDelta(t, 1500.0, cut.heardMs, 0.01)
	require.Equal(t, &MessageSpan{Start: 0, End: utf8.RuneCountInString(reply)}, cut.message)
	require.True(t, measured)
	require.Equal(t, "Tomorrow in Lisbon it", heard, "mid-playout replyHeardLocked must not claim the full reply was heard")

	// Once playout passes publishedUs, replyHeardLocked reports the full utterance.
	afterPlayout := pulled.Add(4500 * time.Millisecond)
	a.mu.Lock()
	heard, measured = a.replyHeardLocked(reply, afterPlayout)
	a.mu.Unlock()
	require.True(t, measured)
	require.Equal(t, reply, heard)
}

// slowUnmarkedEdge models an unmarked edge (like an audio socket) whose publish waits while
// a long chunk plays out before returning.
type slowUnmarkedEdge struct {
	*loopbackEdge
	wait time.Duration
}

func (e *slowUnmarkedEdge) PublishAudio(pcm audio.PcmData) error {
	if err := e.loopbackEdge.PublishAudio(pcm); err != nil {
		return err
	}
	time.Sleep(e.wait)
	return nil
}

// A cascade cut 300 ms into a 4 s chunk blocked in consumeTTS on a marked edge must report
// ~300 ms in Interrupted.HeardMs, not 0 ms.
func (s *AgentSuite) TestACascadeReplyCutWhileItsChunkPlaysOnAMarkedEdgeReportsWhatWasHeard() {
	s.onFakeClock(func() {
		var played *playingPlayout
		s.edgeFactory = func(base *loopbackEdge) Edge {
			played = &playingPlayout{loopbackEdge: base, dropped: make(chan struct{})}
			return played
		}
		s.join(true)
		line := "Welcome to the clinic today."
		said := s.sayQuietly(line)

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		synctest.Wait()
		s.Require().Len(played.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal(&MessageSpan{End: utf8.RuneCountInString(line)}, cut.Message)
	})
}

// A cascade cut 300 ms into a 4 s chunk on a gated marked edge (Stream speaker shape) must
// report ~300 ms in Interrupted.HeardMs.
func (s *AgentSuite) TestACascadeReplyCutWhileItsGatedChunkPlaysReportsWhatWasHeard() {
	s.onFakeClock(func() {
		var played *playingPlayout
		s.edgeFactory = func(base *loopbackEdge) Edge {
			played = &playingPlayout{loopbackEdge: base, dropped: make(chan struct{})}
			return gatedPlayingPlayout{played}
		}
		s.join(true)
		line := "Welcome to the clinic today."
		said := s.sayQuietly(line)

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		synctest.Wait()
		s.Require().Len(played.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal(&MessageSpan{End: utf8.RuneCountInString(line)}, cut.Message)
	})
}

// A cascade cut 300 ms into a 4 s chunk on an unmarked blocking edge must report ~300 ms in
// Interrupted.HeardMs, populate SynthesisID and Message, and not emit Speaking after the cut.
func (s *AgentSuite) TestACascadeReplyCutWhileItsChunkPlaysOnAnUnmarkedEdgeReportsWhatWasHeard() {
	s.onFakeClock(func() {
		var edge *heldPlayback
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &heldPlayback{loopbackEdge: base, released: make(chan struct{})}
			return edge
		}
		s.join(true)
		line := "Welcome to the clinic today."
		said := s.sayQuietly(line)

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		synctest.Wait()
		s.Require().Len(edge.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		synctest.Wait()
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)
		s.Equal(&MessageSpan{End: utf8.RuneCountInString(line)}, cut.Message)
		s.Zero(countOf[Speaking](s.reported()))
	})
}

// While a long cascade chunk is still blocked in consumeTTS, replyHeardLocked must reflect
// what the caller has already heard of it rather than claiming nothing has played.
func (s *AgentSuite) TestACascadeReplyHeardTextIncludesAnInFlightLongChunk() {
	s.onFakeClock(func() {
		var edge *heldPlayback
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &heldPlayback{loopbackEdge: base, released: make(chan struct{})}
			return edge
		}
		s.join(true)
		line := "Tomorrow in Lisbon it will be sunny and warm with clear skies."
		said := s.sayQuietly(line)
		s.agent.mu.Lock()
		s.agent.ratedVoice = s.agent.tts
		s.agent.voicedChars, s.agent.voicedMs = 150, 10_000 // 15 chars/s
		s.agent.mu.Unlock()

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		s.eventually(func() bool { return len(edge.heard()) == 1 }, "the chunk never reached the edge")
		time.Sleep(2 * time.Second)

		s.agent.mu.Lock()
		heard, measured := s.agent.replyHeardLocked(line, time.Now())
		s.agent.mu.Unlock()
		s.True(measured)
		s.Equal("Tomorrow in Lisbon it will be", heard)

		s.agent.Interrupt()
	})
}

// On an unmarked edge, a long first cascade chunk whose publish returns after playing 3.6 s
// must record its first audible instant at the queue time so a cut 100 ms later reports ~3700 ms.
func (s *AgentSuite) TestACascadeFirstChunkOnAnUnmarkedEdgeIsCountedFromItsQueuingAfterPublishReturns() {
	s.onFakeClock(func() {
		s.edgeFactory = func(base *loopbackEdge) Edge {
			return &slowUnmarkedEdge{loopbackEdge: base, wait: 3600 * time.Millisecond}
		}
		s.join(true)
		line := "Welcome to the clinic today."
		said := s.sayQuietly(line)
		queuedAt := time.Now()

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		time.Sleep(3600 * time.Millisecond)
		synctest.Wait()
		s.Require().Equal(1, countOf[Speaking](s.reported()), "Speaking was never emitted")
		time.Sleep(100 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		speaking, _ := firstOf[Speaking](s.reported())
		s.InDelta(0, float64(speaking.At.Sub(queuedAt)/time.Millisecond), 1, "Speaking.At must be when the first chunk was queued")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(3700, cut.HeardMs, 1)
	})
}

// On a marked edge whose publish took 1 s without the track pulling any frame, a cascade cut
// right after publish must still report 0 ms heard and not fall back to the queue instant.
func (s *AgentSuite) TestACascadeFirstChunkOnAMarkedEdgeIsNotCountedFromItsQueuing() {
	s.onFakeClock(func() {
		s.edgeFactory = func(base *loopbackEdge) Edge {
			return &cuttingMarkedEdge{
				unmarkedPlayout: &unmarkedPlayout{loopbackEdge: base},
				cutIn:           func() { time.Sleep(time.Second) },
			}
		}
		s.join(true)
		said := s.sayQuietly("Welcome to the clinic today.")

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			u := s.agent.heard[said.TurnID]
			return u != nil && u.publishedUs.Load() > 0
		}, "chunk publish never returned")
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Empty(cut.SynthesisID)
		s.Zero(cut.HeardMs)
	})
}

// For a sentence-at-a-time cascade reply whose synthesis ID differs from its turn ID, a cut
// during a long chunk must stamp cutAt on that synthesis and commit only the played portion.
func (s *AgentSuite) TestACascadeMultiSentenceCutRecordsCutInstantOnThePlayingSynthesis() {
	s.onFakeClock(func() {
		var edge *heldPlayback
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &heldPlayback{loopbackEdge: base, released: make(chan struct{})}
			return edge
		}
		s.join(false)
		s.voice.mu.Lock()
		s.voice.silent = true
		s.voice.mu.Unlock()
		s.model.reply = []string{"First sentence here. ", "Second sentence here."}
		participant := stt.Participant{ID: "alice"}
		s.speak(participant)
		s.says(participant, "hello")
		s.eventually(func() bool { return len(s.voice.spoken()) >= 1 }, "no sentence was sent to TTS")
		synthID := s.voice.spoken()[0].ID
		s.Require().NotEqual(turnOf(synthID), synthID, "sentence-at-a-time synthesis ID must differ from turn ID")

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: synthID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		synctest.Wait()
		s.Require().Len(edge.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the reply was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(synthID, cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1)

		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			u := s.agent.heard[synthID]
			return u != nil && u.publishedUs.Load() > 0
		}, "cut chunk never committed publishedUs")
		s.agent.mu.Lock()
		publishedMs := float64(s.agent.heard[synthID].publishedUs.Load()) / 1000
		s.agent.mu.Unlock()
		s.InDelta(300, publishedMs, 1, "cut synthesis must commit only the played portion, not the whole 4 s chunk")
	})
}

// A soft pause active during an in-flight chunk must be excluded from both the heard time
// reported on cut and the published duration committed once the blocked publish unblocks.
func (s *AgentSuite) TestAnInFlightChunkExcludesMutedPauseDuration() {
	s.onFakeClock(func() {
		var edge *heldPlayback
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &heldPlayback{loopbackEdge: base, released: make(chan struct{})}
			return edge
		}
		s.join(true)
		said := s.sayQuietly("Welcome to the clinic today.")

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		synctest.Wait()
		s.Require().Len(edge.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		s.agent.mu.Lock()
		s.agent.startPlayoutPauseLocked(said.TurnID, time.Now())
		s.agent.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(300, cut.HeardMs, 1, "500 ms muted pause must not count as heard")

		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			u := s.agent.heard[said.TurnID]
			return u != nil && u.publishedUs.Load() > 0 && u.inflight.Load() == nil
		}, "cut chunk never committed publishedUs")
		s.agent.mu.Lock()
		publishedMs := float64(s.agent.heard[said.TurnID].publishedUs.Load()) / 1000
		s.agent.mu.Unlock()
		s.InDelta(300, publishedMs, 1, "committed publishedUs must exclude the 500 ms muted pause")
	})
}

// A soft pause that starts and resumes while a long chunk is still in flight must be excluded
// from replyHeardLocked, Interrupted.HeardMs, and committed publishedUs when cut later.
func (s *AgentSuite) TestAnInFlightChunkExcludesAMutedPauseThatResumedBeforeCut() {
	s.onFakeClock(func() {
		var edge *heldPlayback
		s.edgeFactory = func(base *loopbackEdge) Edge {
			edge = &heldPlayback{loopbackEdge: base, released: make(chan struct{})}
			return edge
		}
		s.join(true)
		line := "Tomorrow in Lisbon it will be sunny and warm with clear skies."
		said := s.sayQuietly(line)
		s.agent.mu.Lock()
		s.agent.ratedVoice = s.agent.tts
		s.agent.voicedChars, s.agent.voicedMs = 200, 10_000 // 20 chars/s -> 10 chars in 500 ms, 20 in 1000 ms
		s.agent.mu.Unlock()

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		synctest.Wait()
		s.Require().Len(edge.heard(), 1, "the chunk never reached the edge")
		time.Sleep(300 * time.Millisecond)
		s.agent.mu.Lock()
		s.agent.startPlayoutPauseLocked(said.TurnID, time.Now())
		s.agent.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
		s.agent.mu.Lock()
		s.agent.clearPlayoutPauseLocked(time.Now())
		s.agent.mu.Unlock()
		time.Sleep(200 * time.Millisecond)

		s.agent.mu.Lock()
		heard, measured := s.agent.replyHeardLocked(line, time.Now())
		s.agent.mu.Unlock()
		s.True(measured)
		s.Equal("Tomorrow", heard, "500 ms audible at 20 chars/s must exclude the resumed 500 ms pause")

		s.agent.Interrupt()
		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(500, cut.HeardMs, 1, "300 ms before pause plus 200 ms after resume must equal 500 ms")

		s.eventually(func() bool {
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			u := s.agent.heard[said.TurnID]
			return u != nil && u.publishedUs.Load() > 0 && u.inflight.Load() == nil
		}, "cut chunk never committed publishedUs")
		s.agent.mu.Lock()
		publishedMs := float64(s.agent.heard[said.TurnID].publishedUs.Load()) / 1000
		s.agent.mu.Unlock()
		s.InDelta(500, publishedMs, 1, "committed publishedUs must exclude the resumed 500 ms pause")
	})
}

// On an unmarked edge, a soft pause that starts and resumes while the first chunk finishes
// publishing normally must still be excluded when the caller interrupts later.
func (s *AgentSuite) TestAnUnmarkedFirstChunkExcludesAMutedPauseThatResumedDuringItsPublish() {
	s.onFakeClock(func() {
		s.edgeFactory = func(base *loopbackEdge) Edge {
			return &slowUnmarkedEdge{loopbackEdge: base, wait: 2 * time.Second}
		}
		s.join(true)
		said := s.sayQuietly("Welcome to the clinic today.")

		s.voice.emitter.Send(tts.AudioChunk{
			SynthesisID: said.TurnID,
			Audio:       audio.PcmData{Samples: loudFor(16_000, 4*time.Second), SampleRate: 16_000, Channels: 1},
		})
		time.Sleep(300 * time.Millisecond)
		s.agent.mu.Lock()
		s.agent.startPlayoutPauseLocked(said.TurnID, time.Now())
		s.agent.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
		s.agent.mu.Lock()
		s.agent.clearPlayoutPauseLocked(time.Now())
		s.agent.mu.Unlock()
		time.Sleep(1200 * time.Millisecond)
		synctest.Wait()
		s.Require().Equal(1, countOf[Speaking](s.reported()), "Speaking was never emitted")

		time.Sleep(500 * time.Millisecond)
		s.agent.Interrupt()

		s.eventually(func() bool { return countOf[Interrupted](s.reported()) == 1 }, "the line was never cut off")
		cut, _ := firstOf[Interrupted](s.reported())
		s.Equal(said.TurnID, cut.SynthesisID)
		s.InDelta(2000, cut.HeardMs, 1, "2500 ms elapsed minus 500 ms resumed pause must equal 2000 ms")
	})
}

// delayedReleaseEdge holds its first PublishAudio until releaseFirst is closed, independent of
// DropSpeech, so a test can queue a newer turn before the old cut publish finishes returning.
type delayedReleaseEdge struct {
	*loopbackEdge
	enteredFirst chan struct{}
	releaseFirst chan struct{}
	firstOnce    sync.Once
	dropMu       sync.Mutex
	drops        int
}

func (e *delayedReleaseEdge) PublishAudio(pcm audio.PcmData) error {
	held := false
	e.firstOnce.Do(func() {
		held = true
	})
	if held {
		close(e.enteredFirst)
		<-e.releaseFirst
	}
	return e.loopbackEdge.PublishAudio(pcm)
}

func (e *delayedReleaseEdge) DropSpeech() {
	e.dropMu.Lock()
	e.drops++
	e.dropMu.Unlock()
	e.loopbackEdge.DropSpeech()
}

func (e *delayedReleaseEdge) dropCount() int {
	e.dropMu.Lock()
	defer e.dropMu.Unlock()
	return e.drops
}

type delayedReleaseGatedEdge struct {
	*delayedReleaseEdge
}

func (e delayedReleaseGatedEdge) PublishAudioGated(pcm audio.PcmData, _ PlayoutMarks, abandoned func() bool) error {
	if abandoned != nil && abandoned() {
		return nil
	}
	return e.PublishAudio(pcm)
}

// A late-returning cut publish on an ungated edge must not drop speech already queued for a
// newer turn.
func (s *AgentSuite) TestALateCutPublishOnAnUngatedEdgeDoesNotDropANewerTurnsAudio() {
	s.onFakeClock(func() {
		edge := &delayedReleaseEdge{
			loopbackEdge: newLoopbackEdge(),
			enteredFirst: make(chan struct{}),
			releaseFirst: make(chan struct{}),
		}
		a := startNativeReply(s.T(), edge, "First reply.")
		defer a.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.replyAudio(replySilence(2 * time.Second))
		}()
		<-edge.enteredFirst

		a.Interrupt()
		dropsBeforeNewTurn := edge.dropCount()

		a.replyStarted(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
		a.saidNative(sts.OutputTranscript{ResponseID: "r2", Mode: stt.ModeDelta, Text: "Second reply."})
		a.replyAudio(sts.AudioChunk{ResponseID: "r2", Audio: audio.PcmData{Samples: loudFor(24_000, 100*time.Millisecond), SampleRate: 24_000, Channels: 1}})
		s.Require().Len(edge.heard(), 1, "newer turn's audio never reached the edge")

		close(edge.releaseFirst)
		<-done

		s.Equal(dropsBeforeNewTurn, edge.dropCount(), "late cut publish must not drop speech once a newer turn has queued audio")
		s.Len(edge.heard(), 2, "newer turn's audio must remain queued")
	})
}

// A late-returning cut publish on a gated edge must not invoke DropSpeech again or drop
// speech already queued for a newer turn.
func (s *AgentSuite) TestALateCutPublishOnAGatedEdgeDoesNotDropANewerTurnsAudio() {
	s.onFakeClock(func() {
		base := &delayedReleaseEdge{
			loopbackEdge: newLoopbackEdge(),
			enteredFirst: make(chan struct{}),
			releaseFirst: make(chan struct{}),
		}
		edge := delayedReleaseGatedEdge{delayedReleaseEdge: base}
		a := startNativeReply(s.T(), edge, "First reply.")
		defer a.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.replyAudio(replySilence(2 * time.Second))
		}()
		<-base.enteredFirst

		a.Interrupt()
		dropsBeforeNewTurn := base.dropCount()

		a.replyStarted(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
		a.saidNative(sts.OutputTranscript{ResponseID: "r2", Mode: stt.ModeDelta, Text: "Second reply."})
		a.replyAudio(sts.AudioChunk{ResponseID: "r2", Audio: audio.PcmData{Samples: loudFor(24_000, 100*time.Millisecond), SampleRate: 24_000, Channels: 1}})
		s.Require().Len(base.heard(), 1, "newer turn's audio never reached the edge")

		close(base.releaseFirst)
		<-done

		s.Equal(dropsBeforeNewTurn, base.dropCount(), "gated edge must not call DropSpeech on late cut return")
		s.Len(base.heard(), 2, "newer turn's audio must remain queued")
	})
}

// A finished cascade turn must not leave voiced set across stopPipeline so a later native
// reply's late cut publish on an ungated edge still drops speech when idle.
func (s *AgentSuite) TestStoppingACascadePipelineClearsVoicedSoNativeLateCutDrops() {
	s.onFakeClock(func() {
		edge := &delayedReleaseEdge{
			loopbackEdge: newLoopbackEdge(),
			enteredFirst: make(chan struct{}),
			releaseFirst: make(chan struct{}),
		}
		a := startNativeReply(s.T(), edge, "First reply.")
		defer a.Close()

		a.mu.Lock()
		a.voiced = "prior-cascade-turn"
		a.voicedAt = time.Now()
		a.mu.Unlock()

		a.stopPipeline(true)
		a.replyStarted(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
		a.saidNative(sts.OutputTranscript{ResponseID: "r2", Mode: stt.ModeDelta, Text: "Native reply."})

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.replyAudio(sts.AudioChunk{ResponseID: "r2", Audio: audio.PcmData{Samples: loudFor(24_000, 2*time.Second), SampleRate: 24_000, Channels: 1}})
		}()
		<-edge.enteredFirst

		a.Interrupt()
		dropsBeforeReturn := edge.dropCount()

		close(edge.releaseFirst)
		<-done

		s.Equal(dropsBeforeReturn+1, edge.dropCount(), "late cut publish must still drop speech after a cascade pipeline stops")
	})
}
