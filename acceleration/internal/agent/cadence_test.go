package agent

import (
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type CadenceSuite struct {
	suite.Suite
	cadence *cadence
}

func TestCadenceSuite(t *testing.T) {
	suite.Run(t, new(CadenceSuite))
}

func (s *CadenceSuite) SetupTest() {
	s.cadence = newCadence(5*time.Millisecond, 10*time.Millisecond, 100*time.Millisecond,
		slog.New(slog.DiscardHandler))
	s.T().Cleanup(s.cadence.Close)
}

func (s *CadenceSuite) ready() candidate {
	select {
	case ready := <-s.cadence.Ready():
		return ready
	case <-time.After(time.Second):
		s.FailNow("the transcript never became ready")
		return candidate{}
	}
}

func (s *CadenceSuite) TestAStableRevisionBecomesReadyWithoutAFinalEvent() {
	alice := stt.Participant{ID: "alice"}

	superseded, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "book a table",
	})
	s.Empty(superseded)
	s.Equal("book a table", saying, "the words so far are what a watcher sees as they arrive")

	ready := s.ready()
	s.Equal(alice, ready.Participant)
	s.Equal("book a table", ready.Text)
	s.NotEmpty(ready.ID)
}

// A final from a transcriber whose finals are the model's end of the turn, the one the agent
// has ask about its pauses, is put at once: the model ended the turn, and the words never
// change after it, so waiting for them to hold still, the grace owed after an overlap or the
// longer wait for a number still being read out would each be a second wait for the end the
// end-of-turn policy already ruled. Another transcriber's final waits as it did.
func (s *CadenceSuite) TestAFinalTheModelEndedIsPutAtOnce() {
	settling := newCadence(400*time.Millisecond, 800*time.Millisecond, time.Second, slog.New(slog.DiscardHandler))
	s.T().Cleanup(settling.Close)
	settling.endedBy = audiofloor.ProviderName
	settling.Grace(150 * time.Millisecond)
	alice := stt.Participant{ID: "alice"}
	heard := time.Now()
	settling.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "My PIN is 4729",
		Provider: audiofloor.ProviderName})
	select {
	case ready := <-settling.Ready():
		s.Less(time.Since(heard), 30*time.Millisecond, "the final waited")
		s.True(ready.Ended)
	case <-time.After(time.Second):
		s.FailNow("the final was never put")
	}

	heard = time.Now()
	settling.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "and the card ending 1234",
		Provider: "deepgram"})
	select {
	case <-settling.Ready():
		s.GreaterOrEqual(time.Since(heard), 800*time.Millisecond, "another transcriber's final, ending on a number, waits for it to grow")
	case <-time.After(2 * time.Second):
		s.FailNow("the final was never put")
	}
}

// So is another transcriber's final of an utterance chorus-asr's floor ended (Floor): the
// floor sends one final an utterance, whoever wrote its words.
func (s *CadenceSuite) TestAFinalTheFloorEndedOnAnotherTranscribersWordsIsPutAtOnce() {
	settling := newCadence(400*time.Millisecond, 800*time.Millisecond, time.Second, slog.New(slog.DiscardHandler))
	s.T().Cleanup(settling.Close)
	settling.endedBy = audiofloor.ProviderName
	alice := stt.Participant{ID: "alice"}
	heard := time.Now()
	settling.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "My PIN is 4729",
		Provider: "assemblyai", Floor: true})
	select {
	case ready := <-settling.Ready():
		s.Less(time.Since(heard), 30*time.Millisecond, "the final waited")
		s.True(ready.Ended)
	case <-time.After(time.Second):
		s.FailNow("the final was never put")
	}
}

// quiet asserts nothing becomes ready, which is how "the agent does not answer that"
// looks from here.
func (s *CadenceSuite) quiet() {
	select {
	case ready := <-s.cadence.Ready():
		s.Failf("nothing should have been ready", "got %q", ready.Text)
	case <-time.After(50 * time.Millisecond):
	}
}

func (s *CadenceSuite) TestOnlyATranscriberThatMarksEndsHasTurnsThatHaveNotEnded() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "a table for four"})
	s.True(s.ready().Ended, "a transcriber that never marks an end is not waited on for one")
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: "a table for four please"})
	s.True(s.ready().Ended)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "a table for four please and"})

	s.False(s.ready().Ended, "the words grew after the end was marked")
}

func (s *CadenceSuite) TestTheFinalCopyOfAnAnsweredUtteranceIsNotAnsweredAgain() {
	// The transcriber settles on words the agent has already started answering, which is
	// not the caller saying them a second time.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "how is your day going",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	superseded, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeFinal,
		Text:        "How is your day going?",
	})
	s.Empty(superseded)
	s.Empty(saying, "the transcriber going over itself is not the caller saying anything")

	s.quiet()
}

func (s *CadenceSuite) TestAnAnsweredUtteranceRespelledOnTheWayOutIsNotAnsweredAgain() {
	// Gemini streams an order number as digits and commits it as words. Both are the same
	// speech, so answering the second one asks the caller for the number they just gave.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "1 2 3",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	superseded, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "one two three",
	})

	s.Empty(superseded)
	s.Empty(saying, "the transcriber respelling itself is not the caller saying anything")
	s.quiet()
}

func (s *CadenceSuite) TestWordsAddedToAnAnsweredUtteranceAreStillHeard() {
	// Answering part of what somebody is saying must not cost them the rest of it, so a
	// run of speech that grows after an answer is new words rather than a respelling.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "order 1 2",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "order 1 2 3 4",
	})

	s.Equal("order 1 2 3 4", s.ready().Text)
}

func (s *CadenceSuite) TestWordsAddedToAnAnsweredRunAreSaidWithoutTheAnsweredOnes() {
	// Deepgram Flux resumes a turn it already ended and sends the whole run each time, so
	// passing the run on would hand the model every earlier answer again, more each turn.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1,
		Text: "Sitting for a long time makes it worse.",
	})
	first := s.ready()
	s.Equal("Sitting for a long time makes it worse.", first.Said())
	s.Require().True(s.cadence.Resolve(first.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1,
		Text: "Sitting for a long time makes it worse. Walking helps.",
	})
	second := s.ready()
	s.Equal("Sitting for a long time makes it worse. Walking helps.", second.Text,
		"turn-taking still compares the whole run")
	s.Equal("Walking helps.", second.Said())
	s.Require().True(s.cadence.Resolve(second.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1,
		Text: "Sitting for a long time makes it worse. Walking helps. It wakes me up at night.",
	})
	s.Equal("It wakes me up at night.", s.ready().Said())
}

func (s *CadenceSuite) TestANumberReadOutInPiecesIsSaidWhole() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "order 1 2",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "order 1 2 3 4",
	})

	s.Equal("order 1 2 3 4", s.ready().Said(), "3 4 alone is not the order number the caller read out")
}

func (s *CadenceSuite) TestANumberSaidAsWordsIsSaidWhole() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 3, Text: "order one two",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 3, Text: "order one two three four",
	})

	s.Equal("order one two three four", s.ready().Said())
}

func (s *CadenceSuite) TestLettersSpelledOutAreSaidWhole() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 4, Text: "my member ID is A B C",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 4, Text: "my member ID is A B C 1 2 3",
	})

	s.Equal("my member ID is A B C 1 2 3", s.ready().Said())
}

func (s *CadenceSuite) TestAnIOrAnAIsAWordNotALetterBeingSpelled() {
	// Answered on "It came on gradually I", the run that goes on is new words, not a spelling
	// to keep whole; local run of 2026-10-20 repeated the whole run after the lone "I".
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 5, Text: "It came on gradually I",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 5, Text: "It came on gradually I sit at a desk all day",
	})

	s.Equal("sit at a desk all day", s.ready().Said())
}

func (s *CadenceSuite) TestARunTheTranscriberDoesNotNumberIsSaidWhole() {
	// Without a number the same words could be the caller starting again, so nothing is
	// taken as already answered.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "yes"})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "yes please"})

	s.Equal("yes please", s.ready().Said())
}

func (s *CadenceSuite) TestAFinalThatGrowsAnAnsweredIdentifierIsStillHeard() {
	// A final of the same utterance that adds a digit to an identifier already answered is
	// the identifier growing, not a restatement of what was answered.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1,
		Text: "Ines Moreau member ID KTR58302",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeFinal, Utterance: 1,
		Text: "Ines Moreau member ID KTR583026",
	})

	grown := s.ready()
	s.Equal("Ines Moreau member ID KTR583026", grown.Text)
	s.Equal("Ines Moreau member ID KTR583026", grown.Said(), "a longer last token is not new words")
}

func (s *CadenceSuite) TestSayingTheSameThingAgainLaterIsHeardAgain() {
	// Repeating yourself is a normal thing to do in a conversation, so only the
	// transcriber's immediate restatement is discarded.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "yes"})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))
	time.Sleep(150 * time.Millisecond)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "yes"})

	repeated := s.ready()
	s.Equal("yes", repeated.Text)
	s.NotEqual(answered.ID, repeated.ID)
}

func (s *CadenceSuite) TestOneUtteranceIsAnsweredOnceHoweverLongTheTranscriberGoesOverIt() {
	// Deepgram Flux restates a word it has settled on for as long as the track is open,
	// which outlasts any wall clock and had the agent answering a single hello six times.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "hey",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	for range 3 {
		time.Sleep(80 * time.Millisecond)
		superseded, _ := s.cadence.Observe(stt.Transcript{
			Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "hey",
		})
		s.Empty(superseded)
	}

	s.quiet()
}

func (s *CadenceSuite) TestTheSameWordSaidAgainInANewUtteranceIsAnswered() {
	// Somebody saying "hey" a second time is owed a second answer, even straight away,
	// which is what the transcriber's own count settles and no amount of waiting can.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "hey",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "hey",
	})

	repeated := s.ready()
	s.Equal("hey", repeated.Text)
	s.NotEqual(answered.ID, repeated.ID)
}

func (s *CadenceSuite) TestNewWordsAfterAnAnswerAreHeard() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "book a table",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "for four people",
	})

	s.Equal("for four people", s.ready().Text)
}

func (s *CadenceSuite) TestNewWordsSupersedeAControllerDecision() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "book a table",
	})
	first := s.ready()

	superseded, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "book a table for four",
	})

	s.Equal(first.ID, superseded)
	s.Equal("book a table for four", saying)
	s.Equal("book a table for four", s.ready().Text)
}

func (s *CadenceSuite) TestAClockTimeSplitAcrossUtterancesIsHeardAsOneTurn() {
	// A transcriber can end an utterance after "6:00." and open the next with "fifteen",
	// splitting one clock time across two utterances. The turn is both of them, not the
	// tail alone.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Utterance:   1,
		Text:        "Hi, could I get a table for three this Friday at 6:00.",
	})
	first := s.ready()

	superseded, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Utterance:   2,
		Text:        "fifteen somewhere quiet if you can, it's a birthday dinner",
	})

	s.Equal(first.ID, superseded)
	s.Contains(saying, "table for three")
	s.Contains(saying, "fifteen somewhere quiet")
	s.Equal(saying, s.ready().Text)
}

func (s *CadenceSuite) TestWordsCarriedIntoANewUtteranceSurviveItsRevisions() {
	// Flux finalizes "Last name Quillon" and starts the callback number as a new
	// utterance, then revises that utterance on its own. Keeping the name for only the
	// first revision is how the agent asked for a name it had been given.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Last name Quillon, q u i l l o n.",
	})
	s.ready()
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "Callback is",
	})

	_, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "Callback is five one two",
	})

	s.Equal("Last name Quillon, q u i l l o n. Callback is five one two", saying)
	s.Equal(saying, s.ready().Text)
}

func (s *CadenceSuite) TestTheTailOfACarriedTurnRestatedIsNotAnsweredAgain() {
	// A test call answered "Is this all working Wow. Okay. Okay.", carried across two
	// utterances, then heard the second utterance's "Wow. Okay. Okay." again as Flux went
	// over it, talked over its own reply with it and answered it a second time.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "Is this all working",
	})
	s.ready()
	_, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "Wow. Okay. Okay.",
	})
	s.Require().Equal("Is this all working Wow. Okay. Okay.", saying)
	answered := s.ready()
	s.Equal(int64(2), answered.Utterance, "a candidate says which run of speech it came from")
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	superseded, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "Wow. Okay. Okay.",
	})

	s.Empty(superseded)
	s.Empty(saying, "the transcriber going over the words it added is not the caller saying them again")
	s.quiet()
}

func (s *CadenceSuite) TestGoingBackOverTheStartOfAnAnsweredUtteranceIsNotNew() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "wow okay okay",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	_, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "Wow. Okay.",
	})

	s.Empty(saying, "a revision that says less than the answered turn adds nothing")
	s.quiet()
}

func (s *CadenceSuite) TestAWordThatOnlyStartsLikeAnAnsweredOneIsHeard() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "is this working",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	_, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "I",
	})

	s.Equal("I", saying, `"I" does not open "is this working": words are compared whole`)
}

func (s *CadenceSuite) TestMoreSaidAfterAnAnsweredUtteranceSaysWhatItRepeats() {
	// Flux sends a run of speech whole: the question answered, then what the caller
	// said over the answer, as one revision of the same utterance.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 3,
		Text: "What is the weather like in Amsterdam today?",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	_, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 3,
		Text: "What is the weather like in Amsterdam today? What about tomorrow?",
	})

	s.Equal("What is the weather like in Amsterdam today? What about tomorrow?", saying,
		"the turn is answered on everything the caller said")
	repeats := s.cadence.Repeating("alice")
	s.Equal("What is the weather like in Amsterdam today?", repeats)
	s.Equal("What about tomorrow?", unrepeated(s.ready().Text, repeats))
}

func (s *CadenceSuite) TestTheSameWordsInANewUtteranceRepeatNothing() {
	// The caller asking again is a line of its own, whole.
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 3, Text: "Where is my order?",
	})
	answered := s.ready()
	s.Require().True(s.cadence.Resolve(answered.ID, false))

	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Utterance: 4, Text: "Where is my order? It is late.",
	})

	s.Empty(s.cadence.Repeating("alice"))
}

func TestWhatALineSaysWithoutWhatWasAlreadyHeard(t *testing.T) {
	for _, tc := range []struct{ text, repeats, want string }{
		{"Okay. Okay. Thanks.", "Okay.", "Okay. Thanks."},
		{"What is it like today? And tomorrow?", "what is it like today", "And tomorrow?"},
		{"Member ID KTR583027", "member id ktr58302", "Member ID KTR583027"},
		{"Hello there", "", "Hello there"},
		{"Okay.", "Okay", ""},
	} {
		if got := unrepeated(tc.text, tc.repeats); got != tc.want {
			t.Errorf("unrepeated(%q, %q) = %q, want %q", tc.text, tc.repeats, got, tc.want)
		}
	}
}

func (s *CadenceSuite) TestASameUtteranceCorrectionReplacesRatherThanConcatenates() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Utterance:   1,
		Text:        "Friday at 6:00",
	})
	s.ready()

	_, saying := s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Utterance:   1,
		Text:        "Friday at 6:15 by the window",
	})
	s.Equal("Friday at 6:15 by the window", saying)
}

func (s *CadenceSuite) TestAFinalCopyDoesNotDriveOrDelayCadence() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "book a table",
	})
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeFinal,
		Text:        "Book a table.",
	})

	s.Equal("book a table", s.ready().Text)
}

func (s *CadenceSuite) TestAFinalSettlesSoonerThanTheGap() {
	// A transcriber that finalizes has already heard the caller stop, so the words are put
	// at once rather than after the gap a revision still waits.
	patient := newCadence(400*time.Millisecond, 800*time.Millisecond, time.Second, slog.New(slog.DiscardHandler))
	s.T().Cleanup(patient.Close)
	alice := stt.Participant{ID: "alice"}
	patient.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "book a table"})
	patient.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: "Book a table."})

	select {
	case ready := <-patient.Ready():
		s.Equal("book a table", ready.Text)
	case <-time.After(250 * time.Millisecond):
		s.Fail("a finalized turn should not wait out the whole gap")
	}
}

func (s *CadenceSuite) TestAFinalEndingOnDigitsStillWaitsForThemToGrow() {
	patient := newCadence(400*time.Millisecond, 800*time.Millisecond, time.Second, slog.New(slog.DiscardHandler))
	s.T().Cleanup(patient.Close)
	alice := stt.Participant{ID: "alice"}
	patient.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: "my member id is KTR58302"})

	select {
	case ready := <-patient.Ready():
		s.Failf("an identifier may still be growing", "got %q", ready.Text)
	case <-time.After(250 * time.Millisecond):
	}
}

// Live call 01a23c60: when an earlier utterance is waiting on a cadence retry (e.g. a stray
// backchannel that got "wait") and the caller starts speaking a newer utterance whose words
// arrive via Glimpsed, the stale retry timer is deferred rather than repeatedly asking the
// flow controller about the old utterance while the caller is talking.
func (s *CadenceSuite) TestGlimpsedNewerUtteranceDefersStaleRetry() {
	synctest.Test(s.T(), func(t *testing.T) {
		patient := newCadence(400*time.Millisecond, 120*time.Millisecond, time.Second, slog.New(slog.DiscardHandler))
		defer patient.Close()
		alice := stt.Participant{ID: "alice"}

		patient.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "mm. Yeah.", Floor: true})
		first := <-patient.Ready()
		s.Equal("mm. Yeah.", first.Text)
		s.True(patient.Retry(first.ID, 120*time.Millisecond))

		// Caller begins speaking utterance 3: interims arrive every 50ms for 250ms (> retry).
		for range 5 {
			time.Sleep(50 * time.Millisecond)
			synctest.Wait()
			patient.Speaking(alice, 3)
			select {
			case stale := <-patient.Ready():
				t.Fatalf("stale retry fired while caller was speaking utterance 3: %+v", stale)
			default:
			}
		}

		// Once utterance 3's final arrives, cadence delivers it cleanly.
		patient.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 3, Text: "Okay. Stop. Tell me about octopuses.", Floor: true})
		select {
		case next := <-patient.Ready():
			s.Contains(next.Text, "Tell me about octopuses.")
		case <-time.After(time.Second):
			t.Fatal("utterance 3 was never delivered")
		}
	})
}

// Under audiofloor, in-progress words arrive via Glimpsed -> cadence.Speaking rather than
// Observe. Active() must report the participant as speaking so Listening()/Undecided() do
// not let queued or unsolicited turns talk over them, and Observe must clear glimpsedAt.
func (s *CadenceSuite) TestSpeakingMarksParticipantActiveForListeningAndClearsOnObserve() {
	alice := stt.Participant{ID: "alice"}
	_, _, active := s.cadence.Active()
	s.False(active)

	s.cadence.Speaking(alice, 1)
	who, when, active := s.cadence.Active()
	s.True(active)
	s.Equal(alice.ID, who.ID)
	s.False(when.IsZero())

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Hello there.", Floor: true})
	ready := s.ready()
	s.True(s.cadence.Resolve(ready.ID, false))
	_, _, active = s.cadence.Active()
	s.False(active, "glimpsedAt must be cleared once the utterance is observed and resolved")

	// A brief noise (Hearing/Glimpsed) that never produces an Observe transcript must expire
	// after callerHold so Tick does not treat a silent line as active speech forever.
	s.cadence.Speaking(alice, 0)
	s.cadence.mu.Lock()
	s.cadence.speakers[alice.ID].glimpsedAt = time.Now().Add(-callerHold - time.Millisecond)
	s.cadence.mu.Unlock()
	_, _, active = s.cadence.Active()
	s.False(active, "expired glimpsedAt must not keep Active() true indefinitely")
}

func (s *CadenceSuite) TestWaitingRetriesUnchangedWords() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "could you",
	})
	first := s.ready()

	s.True(s.cadence.Resolve(first.ID, true))

	retried := s.ready()
	s.NotEqual(first.ID, retried.ID)
	s.Equal(first.Text, retried.Text)
}

func (s *CadenceSuite) TestAnIncompleteIdentifierWaitsTheRetryGap() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{
		Participant: alice,
		Mode:        stt.ModeReplacement,
		Text:        "member ID KTR58302",
	})
	select {
	case ready := <-s.cadence.Ready():
		s.FailNowf("an incomplete identifier became ready on the short gap", "got %q", ready.Text)
	case <-time.After(7 * time.Millisecond):
	}
	s.Equal("member ID KTR58302", s.ready().Text)
}

func (s *CadenceSuite) TestIncompleteIdentifiersAreTheOnesThatStillHaveADigitTail() {
	s.True(incompleteIdentifier("member ID KTR58302"))
	s.True(incompleteIdentifier("Friday at 6:15"))
	s.True(incompleteIdentifier("callback 512-555-0178"))
	s.True(incompleteIdentifier("PIN 3825"))
	s.False(incompleteIdentifier("book a table"))
	s.False(incompleteIdentifier("party of 4"))
}

func (s *CadenceSuite) TestGraceGivesOneTurnLongerToHoldStill() {
	// The turn after an overlap waits longer, because the line is running late and the rest
	// of the sentence is still on its way. The call is not slow for having had one
	// collision in it, so the next turn is settled at the usual pace.
	alice := stt.Participant{ID: "alice"}
	grace := 60 * time.Millisecond
	s.cadence.Grace(grace)

	started := time.Now()
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Text: "book a table",
	})
	first := s.ready()
	s.GreaterOrEqual(time.Since(started), grace)
	s.Require().True(s.cadence.Resolve(first.ID, false))

	started = time.Now()
	s.cadence.Observe(stt.Transcript{
		Participant: alice, Mode: stt.ModeReplacement, Text: "for four people",
	})
	s.ready()

	s.Less(time.Since(started), grace, "the grace was for one turn, not for the rest of the call")
}

func (s *CadenceSuite) TestDeltasAreAccumulated() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeDelta, Text: "hello "})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeDelta, Text: "there"})

	s.Equal("hello there", s.ready().Text)
}

func (s *CadenceSuite) TestParticipantsKeepIndependentCadences() {
	alice := stt.Participant{ID: "alice"}
	bob := stt.Participant{ID: "bob"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "hello"})
	s.cadence.Observe(stt.Transcript{Participant: bob, Mode: stt.ModeReplacement, Text: "background"})

	first := s.ready()
	second := s.ready()
	s.ElementsMatch([]string{"alice", "bob"}, []string{first.Participant.ID, second.Participant.ID})
}

// A new transcriber numbers the caller's utterances from one again (Renumbered). The words
// the agent answered are still known, so the new transcriber's final of those same words,
// heard soon after, is a restatement and is not answered again.
func (s *CadenceSuite) TestAnAnsweredUtteranceRestatedByANewTranscriberIsNotAnsweredAgain() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "my name is dana"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Renumbered(alice.ID)

	_, saying := s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "My name is Dana."})

	s.Empty(saying)
	s.quiet()
}

// A turn queued behind the agent's reply (Hold) when the transcriber is replaced, and
// answered after it, does not bring the old transcriber's number back: the new
// transcriber's first utterance has the same number and is still a turn.
func (s *CadenceSuite) TestATurnQueuedAcrossANewTranscriberDoesNotSilenceItsFirstUtterance() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table"})
	held := s.ready()
	s.Require().True(s.cadence.Hold(&held))
	s.cadence.Renumbered(alice.ID)
	s.Require().True(s.cadence.CommitHeld(held.ID))

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what name did I tell you"})

	s.Equal("what name did I tell you", s.ready().Text)
}

// Nor is the new transcriber's first utterance taken for a revision of the queued turn,
// which would replace the queued words with it.
func (s *CadenceSuite) TestANewTranscribersFirstUtteranceDoesNotReviseAQueuedTurn() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table"})
	held := s.ready()
	s.Require().True(s.cadence.Hold(&held))
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what name did I tell you"})

	s.Equal("what name did I tell you", s.ready().Text)
	s.True(s.cadence.CommitHeld(held.ID), "the queued turn is still queued")
}

// beforeANewTranscriber has alice say "book a table" in utterance 1, and a new transcriber take
// over while the flow controller is ruling on it.
func (s *CadenceSuite) beforeANewTranscriber() (stt.Participant, candidate) {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table"})
	ruling := s.ready()
	s.cadence.Renumbered(alice.ID)
	return alice, ruling
}

// A ruling that comes back after the transcriber was replaced does not bring the old
// transcriber's number back: the new transcriber's first utterance is still a turn.
func (s *CadenceSuite) TestARulingMadeAcrossANewTranscriberDoesNotSilenceItsFirstUtterance() {
	alice, ruling := s.beforeANewTranscriber()
	s.Require().True(s.cadence.Resolve(ruling.ID, false))

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what name did I tell you"})

	s.Equal("what name did I tell you", s.ready().Text)
}

// Nor does a ruling that queues the turn: the new transcriber's first utterance is not taken
// for a revision of the queued turn.
func (s *CadenceSuite) TestATurnQueuedByARulingMadeAcrossANewTranscriberIsNotRevisedByItsFirstUtterance() {
	alice, ruling := s.beforeANewTranscriber()
	s.Require().True(s.cadence.Hold(&ruling))

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what name did I tell you"})

	s.Equal("what name did I tell you", s.ready().Text)
	s.True(s.cadence.CommitHeld(ruling.ID), "the queued turn is still queued")
}

// Words not ruled on yet are still owed an answer when the new transcriber's first utterance
// has their number, so the turn is both.
func (s *CadenceSuite) TestWordsNotRuledOnAreNotReplacedByANewTranscribersFirstUtterance() {
	alice, ruling := s.beforeANewTranscriber()

	superseded, _ := s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "for two people"})

	s.Equal(ruling.ID, superseded)
	s.Equal("book a table for two people", s.ready().Text)
}

// Words of a transcriber that numbers nothing are restated, not carried, as they were before it
// was replaced.
func (s *CadenceSuite) TestUnnumberedWordsRestatedByANewTranscriberAreSaidOnce() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Text: "book a tab"})
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Text: "Book a table."})

	s.Equal("Book a table.", s.ready().Text)
}

// afterAnAnswer has alice say words the agent answers, and go on in the same utterance, so
// that the transcriber sends then, the answered words included.
func (s *CadenceSuite) afterAnAnswer(utterance int64, answered, then string) stt.Participant {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: utterance, Text: answered})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: utterance, Text: then})
	return alice
}

// An utterance that goes on after its start was answered is carried without that start, so the
// agent does not answer it again in front of what the new transcriber hears.
func (s *CadenceSuite) TestWordsAlreadyAnsweredAreNotCarriedInFrontOfANewTranscribersFirstUtterance() {
	alice := s.afterAnAnswer(1, "cancel my order", "cancel my order and then")
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "book a table"})

	s.Equal("and then book a table", s.ready().Said())
}

func (s *CadenceSuite) TestWordsAlreadyAnsweredAreNotCarriedIntoAnotherUtteranceNumber() {
	alice := s.afterAnAnswer(3, "What's the weather in Porto?", "what's the weather in porto, oh and")
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Do I need a coat?"})

	s.Equal("oh and Do I need a coat?", s.ready().Said())
}

func (s *CadenceSuite) TestWordsAlreadyAnsweredAreNotCarriedWhenTheRestIsBeingRuledOn() {
	alice := s.afterAnAnswer(1, "Play some jazz.", "play some jazz but not")
	s.Equal("but not", s.ready().Said())
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "too loud"})

	s.Equal("but not too loud", s.ready().Said())
}

// Nor are they put again when the new transcriber hears nothing more.
func (s *CadenceSuite) TestWordsAlreadyAnsweredAreNotPutAgainAfterANewTranscriberTookOver() {
	alice := s.afterAnAnswer(2, "cancel my order", "cancel my order and book a table")
	s.cadence.Renumbered(alice.ID)

	s.Equal("and book a table", s.ready().Said())
}

// Words the agent answered in an earlier utterance are the caller's own when they say them
// again in a later one.
func (s *CadenceSuite) TestWordsSaidAgainInALaterUtteranceAreStillCarried() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "call Dana"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "call Dana at home"})
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "not at work"})

	s.Equal("call Dana at home not at work", s.ready().Said())
}

// A transcriber that numbers nothing cannot say which words it goes on from, so they are put
// whole, with a new transcriber or without one.
func (s *CadenceSuite) TestUnnumberedWordsAnsweredBeforeAreStillPutWholeAfterANewTranscriberTookOver() {
	alice := s.afterAnAnswer(0, "cancel my order", "cancel my order and book a table")
	s.cadence.Renumbered(alice.ID)

	s.Equal("cancel my order and book a table", s.ready().Said())
}

// Words let go of are neither put again nor carried into what is said next, and the voice they
// were heard in goes with them.
func (s *CadenceSuite) TestWordsLetGoOfAreNotPartOfWhatIsSaidNext() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table", Speaker: "A"})
	dropped := s.ready()
	s.cadence.Drop(dropped.ID)
	s.False(s.cadence.Resolve(dropped.ID, true), "the words are not put again")

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "what time is it"})

	next := s.ready()
	s.Equal("what time is it", next.Text)
	s.Empty(next.Speaker)
}

// Nor are the words that were carried in front of them.
func (s *CadenceSuite) TestWordsCarriedInFrontOfWordsLetGoOfAreLetGoOfToo() {
	alice, _ := s.beforeANewTranscriber()
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "for two people"})
	dropped := s.ready()
	s.Equal("book a table for two people", dropped.Text)
	s.cadence.Drop(dropped.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what time is it"})

	s.Equal("what time is it", s.ready().Text)
}

// Words said since stay: they are another candidate's.
func (s *CadenceSuite) TestWordsSaidSinceTheOnesLetGoOfAreStillPut() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table"})
	moved := s.ready()
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table for two"})

	s.cadence.Drop(moved.ID)

	s.Equal("book a table for two", s.ready().Text)
}

// A new transcriber that hears the words being ruled on too has its own number for them. Queued,
// they are known by it: its utterance with the old transcriber's number is another turn.
func (s *CadenceSuite) TestAQueuedTurnHasTheNumberOfTheTranscriberThatHeardItLast() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 3, Text: "book a table"})
	ruling := s.ready()
	s.cadence.Renumbered(alice.ID)
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "book a table"})
	s.Require().True(s.cadence.Hold(&ruling))
	s.Equal(int64(1), ruling.Utterance)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 3, Text: "what name did I tell you"})

	s.Equal("what name did I tell you", s.ready().Text)
	s.True(s.cadence.CommitHeld(ruling.ID), "the queued turn is still queued")
}

func (s *CadenceSuite) TestWordsAlreadyAnsweredAreNotPutAgainInFrontOfANewTranscribersDeltas() {
	alice := s.afterAnAnswer(1, "cancel my order", "cancel my order and then")
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeDelta, Utterance: 1, Text: " book a table"})

	s.Equal("and then book a table", s.ready().Said())
}

// The same transcriber's next utterance is no new transcriber's: what came before is carried whole.
func (s *CadenceSuite) TestWordsOfTheSameTranscribersLastUtteranceAreCarriedWhole() {
	alice := s.afterAnAnswer(1, "cancel my order", "cancel my order and then")

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "book a table"})

	s.Equal("cancel my order and then book a table", s.ready().Said())
}

// The numbers of the transcriber before the last are still not the newest one's.
func (s *CadenceSuite) TestAThirdTranscribersFirstUtteranceIsATurn() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "my name is dana"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Renumbered(alice.ID)
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what name did I tell you"})

	s.Equal("what name did I tell you", s.ready().Text)
}

// The queued words heard again by the new transcriber at once are a restatement, as they are
// when neither transcriber numbers anything.
func (s *CadenceSuite) TestQueuedWordsRestatedByANewTranscriberAreNotASecondTurn() {
	alice, ruling := s.beforeANewTranscriber()
	s.Require().True(s.cadence.Hold(&ruling))

	_, saying := s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Book a table."})

	s.Empty(saying)
	s.quiet()
}

// A replaced transcriber's late final of words the agent already answered is not part of what
// the new transcriber is hearing.
func (s *CadenceSuite) TestALateFinalOfAnsweredWordsIsNotPartOfTheNextUtterance() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "order one two three"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what time"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: -1, Text: "Order 1 2 3."})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what time is it"})

	s.Equal("what time is it", s.ready().Said())
}

// The caller may have gone on after the answer, in the same utterance. A late final of it has
// words nobody answered, so it is not dropped.
func (s *CadenceSuite) TestALateFinalOfAnAnsweredUtteranceThatWentOnIsKept() {
	alice := s.afterAnAnswer(1, "order one two three", "order one two three and a cola")
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what time"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: -1, Text: "Order 1 2 3 and a cola and fries."})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what time is it"})

	s.Contains(s.ready().Said(), "and fries")
}

// The same when the words that went on are queued: the final takes the queued turn's place.
func (s *CadenceSuite) TestALateFinalOfAQueuedTurnInAnAnsweredUtteranceIsKept() {
	alice := s.afterAnAnswer(1, "order one two three", "order one two three and a cola")
	queued := s.ready()
	s.Require().True(s.cadence.Hold(&queued))
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what time"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: -1, Text: "Order 1 2 3 and a cola please."})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "what time is it"})

	s.Contains(s.ready().Said(), "and a cola please")
}

// Only a replaced transcriber's late final is dropped: one of the transcriber still in use is
// carried as before, whichever of its utterances it is of.
func (s *CadenceSuite) TestALateFinalOfTheSameTranscriberIsStillCarried() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "book a table"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "what time"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Book the table for two."})

	s.Equal("what time Book the table for two.", s.ready().Text)
}

// A late final that grew past what was answered has words nobody answered.
func (s *CadenceSuite) TestALateFinalThatGrewPastTheAnswerIsKept() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "order a pizza"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what time"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: -1, Text: "order a pizza and a cola"})

	s.Contains(s.ready().Said(), "and a cola")
}

// Dropping the late final leaves the new transcriber's words in hand.
func (s *CadenceSuite) TestADroppedLateFinalLeavesTheNewWordsInHand() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "order one two three"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what time"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: -1, Text: "Order 1 2 3."})

	s.Equal("what time", s.ready().Said())
}

// Dropping the late final leaves the decision about the new transcriber's words standing.
func (s *CadenceSuite) TestADroppedLateFinalLeavesTheNewWordsDecision() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "order one two three"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Renumbered(alice.ID)

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what time"})
	asked := s.ready()
	superseded, _ := s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: -1, Text: "Order 1 2 3."})

	s.Empty(superseded)
	s.True(s.cadence.Resolve(asked.ID, false))
}

func (s *CadenceSuite) TestRevisesTranscriptAndCarriedPrefixAreCaseInsensitive() {
	s.True(revisesTranscript("wait make it", "Wait, make it seven"), "capitalization change must stay the same revision")

	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "what about"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "What about tomorrow?"})
	s.Equal("What about tomorrow?", s.ready().Text, "case-only prefix change must not duplicate carried words")
}

func (s *CadenceSuite) TestCommitHeldRecordsOwnWordsWithoutCarriedPrefix() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "is this all working"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "wow okay"})
	held := s.ready()
	s.Equal("is this all working wow okay", held.Text)
	s.Require().True(s.cadence.Hold(&held))
	s.Require().True(s.cadence.CommitHeld(held.ID))

	// A late restatement of utterance 2's own words must be recognized as restating.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "Wow. Okay."})
	select {
	case dup := <-s.cadence.Ready():
		s.Require().Failf("restated held utterance was emitted a second time", "text=%q", dup.Text)
	case <-time.After(4 * testGap):
	}
}

// Put lets go of the words ruled on so far. Words answered later from behind a reply are not among them, so a
// corrected text of those is judged as usual.
func (s *CadenceSuite) TestWordsAnsweredFromBehindAReplyEndTheRuleForSetAsideWords() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: inAMeeting})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))
	s.cadence.Put(nil)
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "is the table free"})
	held := s.ready()
	s.Require().True(s.cadence.Hold(&held))
	s.Require().True(s.cadence.CommitHeld(held.ID))

	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "was the table free"})

	s.Equal("was the table free", s.ready().Text)
}

func (s *CadenceSuite) TestSameWordsNewUtteranceDoesNotOverwriteInFlightCandidateUtterance() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "No."})
	first := s.ready()

	// Utterance 2 opens with the same word while utterance 1 is still in flight.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "No"})
	s.Require().True(s.cadence.Resolve(first.ID, false))

	// When utterance 2 continues, "No" must NOT be stripped as already-answered prefix of utterance 2.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "No, actually Tuesday"})
	second := s.ready()
	s.Equal("No, actually Tuesday", second.Said())
}

func (s *CadenceSuite) TestRestatementDoesNotClearGlimpsedAt() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "book Friday"})
	s.Require().True(s.cadence.Resolve(s.ready().ID, false))

	s.cadence.Speaking(alice, 2)
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Book Friday."})

	_, _, active := s.cadence.Active()
	s.True(active, "late restatement of utterance 1 must not clear glimpsedAt while caller speaks utterance 2")
}

func (s *CadenceSuite) TestNewUtteranceCarriesSamePrefixAndRepeatedDigits() {
	alice := stt.Participant{ID: "alice"}

	// Utterance 2 starts with the same word ("I") as utterance 1 ("I need to reschedule...").
	// That prefix must carry rather than erasing utterance 1.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "I need to reschedule my appointment"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 2, Text: "I"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "I'm free Thursday"})
	first := s.ready()
	s.Equal("I need to reschedule my appointment I'm free Thursday", first.Said())
	s.Require().True(s.cadence.Resolve(first.ID, false))

	// Utterance 4 repeats a leading digit ("4") from utterance 3 ("4 1").
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 3, Text: "4 1"})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 4, Text: "4"})
	second := s.ready()
	s.Equal("4 1 4", second.Said())
	s.Require().True(s.cadence.Resolve(second.ID, false))

	// Consecutive finalized numbered utterances with the same digit ("5." then "5.") must both carry.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 5, Text: "5."})
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 6, Text: "5."})
	third := s.ready()
	s.Equal("5. 5.", third.Said())
	s.Require().True(s.cadence.Resolve(third.ID, false))

	// Whole-word and finalized-utterance carry must preserve partial-word overlaps ("No."+"Nothing",
	// "5."+"5 2", "5."+"50", "A."+"As in apple") rather than erasing the first utterance.
	for i, tc := range []struct{ a, b, want string }{
		{"No.", "Nothing else", "No. Nothing else"},
		{"5.", "5 2", "5. 5 2"},
		{"5.", "50", "5. 50"},
		{"A.", "As in apple", "A. As in apple"},
	} {
		base := int64(10 + i*2)
		s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: base, Text: tc.a})
		s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: base + 1, Text: tc.b})
		got := s.ready()
		s.Equal(tc.want, got.Said())
		s.Require().True(s.cadence.Resolve(got.ID, false))
	}
}

func (s *CadenceSuite) TestQuietClearsPhantomGlimpsedAt() {
	alice := stt.Participant{ID: "alice"}
	s.cadence.Speaking(alice, 1)
	_, _, active := s.cadence.Active()
	s.Require().True(active)

	// A newer numbered utterance's glimpse (even followed by an unnumbered audio-floor glimpse)
	// must survive a late echo-only final for utterance 1.
	s.cadence.Speaking(alice, 2)
	s.cadence.Speaking(alice, 0)
	s.cadence.Quiet(alice.ID, 1)
	_, _, active = s.cadence.Active()
	s.True(active, "Quiet for an older echo utterance must preserve a newer real glimpse")

	s.cadence.Quiet(alice.ID, 2)
	_, _, active = s.cadence.Active()
	s.False(active, "Quiet must clear phantom glimpsedAt for the matching echo-only final transcript")
}

func (s *CadenceSuite) TestHoldUpdatesFloorAfterTranscriberRenumbering() {
	alice := stt.Participant{ID: "alice"}

	// Floor interims carry Floor:true on the wire but are not floor-ended turns.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeReplacement, Utterance: 1, Text: "Hello there", Floor: true})
	interim := s.ready()
	s.False(interim.Floor, "an interim floor transcript must not be marked Floor")
	s.Require().True(s.cadence.Resolve(interim.ID, false))

	// A floor-ended final marks ready.Floor = true. If the floor then steps aside (Renumbered)
	// and an external transcriber restates the same words under its own utterance number before
	// Hold runs, Hold must update ready.Utterance and clear ready.Floor.
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 2, Text: "Check my order", Floor: true})
	ready := s.ready()
	s.Require().True(ready.Floor)
	s.Require().Equal(int64(2), ready.Utterance)

	s.cadence.Renumbered(alice.ID)
	s.cadence.Observe(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Utterance: 1, Text: "Check my order", Floor: false})
	s.Require().True(s.cadence.Hold(&ready))
	s.Equal(int64(1), ready.Utterance)
	s.False(ready.Floor, "Hold must clear ready.Floor when an external transcriber replaced the utterance")
}

func TestWhatIsAnotherReadingOfTheSameWords(t *testing.T) {
	for _, c := range []struct {
		text, said string
		again      bool
	}{
		{"I'm in a meeting", "I am in a meeting", true},
		{"I am in a meeting", "I'm in a meeting", true},
		{"No, I said no", "No", false},
		{"Meeting", "I am in a meeting", true},
		{"I'm in a meeting call me later", "I am in a meeting", false},
		{"I am in a meeting", "I am in a meet", false},
		{"Hello", "...", false},
		{"いま会議中です", "今は会議中です", true},
		{"いま会議中です。でも同僚が電話に出ます", "今は会議中です", false},
	} {
		if got := readAgain(c.text, c.said); got != c.again {
			t.Errorf("readAgain(%q, %q) = %v, want %v", c.text, c.said, got, c.again)
		}
	}
}
