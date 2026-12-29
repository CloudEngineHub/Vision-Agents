package options

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voiceid"
)

type OptionsSuite struct {
	suite.Suite
}

func TestOptionsSuite(t *testing.T) {
	suite.Run(t, new(OptionsSuite))
}

func yes() *bool { flag := true; return &flag }
func no() *bool  { flag := false; return &flag }

func (s *OptionsSuite) TestRetentionReadsADurationInDays() {
	window, ok := Retention("30d").Window()

	s.True(ok)
	s.EqualValues(720, window.Hours())
}

func (s *OptionsSuite) TestRetentionReadsADurationInHours() {
	window, ok := Retention("24h").Window()

	s.True(ok)
	s.EqualValues(24, window.Hours())
}

func (s *OptionsSuite) TestRetentionOfNoneIsAWindowOfZero() {
	window, ok := Retention(RetentionNone).Window()

	s.True(ok)
	s.Zero(window)
}

func (s *OptionsSuite) TestAnUndeclaredRetentionHasNoWindow() {
	for _, retention := range []Retention{"", RetentionUnspecified, RetentionUnknown, "a while", "-1d", "106752d", "213505d", "99999999999999999999d"} {
		_, ok := retention.Window()
		s.Falsef(ok, "%q should say nothing about how long anything is kept", retention)
	}
}

func (s *OptionsSuite) TestAPolicyAskingNothingIsSatisfiedByAnyone() {
	s.False(DataPolicy{}.Asks())
	s.True(DataPolicy{}.SatisfiedBy(DataHandling{TrainsOnData: ClaimYes, Retention: RetentionUnknown}))
}

func (s *OptionsSuite) TestRefusingTrainingNeedsAProviderThatSaidNo() {
	policy := DataPolicy{AllowTraining: no()}

	s.True(policy.SatisfiedBy(DataHandling{TrainsOnData: ClaimNo, Retention: RetentionNone}))
	s.False(policy.SatisfiedBy(DataHandling{TrainsOnData: ClaimYes, Retention: RetentionNone}))
	s.False(policy.SatisfiedBy(DataHandling{TrainsOnData: ClaimUnknown, Retention: RetentionNone}),
		"a vendor who has said nothing is not a vendor who has said no")
}

func (s *OptionsSuite) TestPermittingTrainingRulesNobodyOut() {
	policy := DataPolicy{AllowTraining: yes()}

	s.True(policy.SatisfiedBy(DataHandling{TrainsOnData: ClaimYes, Retention: RetentionNone}))
	s.True(policy.SatisfiedBy(DataHandling{TrainsOnData: ClaimUnknown, Retention: RetentionNone}))
}

func (s *OptionsSuite) TestARetentionCeilingComparesWindows() {
	policy := DataPolicy{Retention: "30d"}

	s.True(policy.SatisfiedBy(DataHandling{Retention: "30d"}))
	s.True(policy.SatisfiedBy(DataHandling{Retention: "24h"}))
	s.True(policy.SatisfiedBy(DataHandling{Retention: RetentionNone}))
	s.False(policy.SatisfiedBy(DataHandling{Retention: "90d"}))
}

func (s *OptionsSuite) TestAnUnstatedRetentionMeetsNoCeiling() {
	policy := DataPolicy{Retention: "30d"}

	s.False(policy.SatisfiedBy(DataHandling{Retention: RetentionUnspecified}))
	s.False(policy.SatisfiedBy(DataHandling{Retention: RetentionUnknown}))
	s.False(policy.SatisfiedBy(DataHandling{}))
}

func (s *OptionsSuite) TestAskingForNoRetentionOnlyAcceptsNone() {
	policy := DataPolicy{Retention: RetentionNone}

	s.True(policy.SatisfiedBy(DataHandling{Retention: RetentionNone}))
	s.False(policy.SatisfiedBy(DataHandling{Retention: "1h"}))
}

func (s *OptionsSuite) TestAPolicyCannotRequireWhatItCannotMeasure() {
	s.False(DataPolicy{Retention: RetentionUnknown}.Valid())
	s.False(DataPolicy{Retention: RetentionUnspecified}.Valid())
	s.False(DataPolicy{Retention: "soon"}.Valid())
	s.True(DataPolicy{Retention: RetentionNone}.Valid())
	s.True(DataPolicy{}.Valid())
}

func (s *OptionsSuite) TestABAAIsRequiredWhenEitherPolicyRequiresOne() {
	s.True(DataPolicy{HIPAA: yes()}.Asks())
	s.False(DataPolicy{HIPAA: no()}.Asks())
	s.True(DataPolicy{HIPAA: no()}.Stricter(DataPolicy{HIPAA: yes()}).NeedsBAA())
	s.True(DataPolicy{HIPAA: yes()}.Stricter(DataPolicy{HIPAA: no()}).NeedsBAA())
	s.False(DataPolicy{}.Stricter(DataPolicy{HIPAA: no()}).NeedsBAA())
}

func (s *OptionsSuite) TestAHandlingOnACustomersKeyHasItsOwnRetention() {
	granted := DataHandling{TrainsOnData: ClaimNo, Retention: RetentionNone, OwnKeyRetention: "30d"}

	s.Equal(Retention("30d"), granted.OnOwnKey().Retention)
	s.Equal(RetentionNone, DataHandling{Retention: RetentionNone}.OnOwnKey().Retention)
	s.False(DataHandling{TrainsOnData: ClaimNo, Retention: RetentionNone, OwnKeyRetention: "soon"}.Valid())
}

func (s *OptionsSuite) TestAHandlingIsOnlyDeclaredWhenBothHalvesAre() {
	s.True(DataHandling{TrainsOnData: ClaimNo, Retention: RetentionNone}.Declared())
	s.False(DataHandling{TrainsOnData: ClaimNo}.Declared())
	s.False(DataHandling{Retention: RetentionNone}.Declared())
	s.False(DataHandling{}.Declared())
}

func (s *OptionsSuite) TestModeAsksForOneOfTwoTerms() {
	s.Contains(STT{Mode: ModeVerbatim}.Terms(), Verbatim)
	s.NotContains(STT{Mode: ModeVerbatim}.Terms(), Smart)
	s.Contains(STT{Mode: ModeSmart}.Terms(), Smart)
	s.NotContains(STT{Mode: ModeSmart}.Terms(), Verbatim,
		"keeping the fillers and rewriting the sentence are different requests")
	s.Empty(STT{}.Terms())
}

func (s *OptionsSuite) TestAProfanityFilterIsOnlyATermWhenItIsOn() {
	s.Contains(STT{ProfanityFilter: yes()}.Terms(), ProfanityFilter)
	s.NotContains(STT{ProfanityFilter: no()}.Terms(), ProfanityFilter,
		"asking not to be filtered rules nothing out")
}

func (s *OptionsSuite) TestValidateRejectsAModeNobodyRecognises() {
	s.ErrorContains(STT{Mode: "clean"}.Validate(), `mode "clean" must be`)
}

func (s *OptionsSuite) TestValidateRefusesSmartWithDiarization() {
	s.ErrorContains(STT{Mode: ModeSmart, Diarize: yes()}.Validate(), "diarize must not be true")
	s.ErrorContains(STT{Mode: ModeSmart, MaxSpeakers: intOf(2)}.Validate(), "max_speakers must not be set")
	s.NoError(STT{Mode: ModeVerbatim, Diarize: yes()}.Validate())
}

func (s *OptionsSuite) TestValidateRefusesSmartWithWordTimings() {
	s.ErrorContains(STT{Mode: ModeSmart, Words: yes()}.Validate(), "words must not be true")
}

func (s *OptionsSuite) TestValidateRejectsARetentionItCannotCompare() {
	s.ErrorContains(STT{DataPolicy: DataPolicy{Retention: "ages"}}.Validate(), "retention \"ages\"")
	s.NoError(STT{DataPolicy: DataPolicy{Retention: "30d"}}.Validate())
}

func (s *OptionsSuite) TestValidateRejectsAnOverwriteWithNoProvider() {
	s.ErrorContains(
		STT{Overwrites: map[string]json.RawMessage{"": json.RawMessage(`{}`)}}.Validate(),
		"each key of overwrites must be the name of a provider",
	)
}

func (s *OptionsSuite) TestMergeWritesAPriorityListOverTheStoredOne() {
	stored := STT{Providers: []string{"deepgram", "grok"}}

	s.Equal([]string{"muse"}, stored.Merge(STT{Providers: []string{"muse"}}).Providers)
	s.Equal([]string{"deepgram", "grok"}, stored.Merge(STT{}).Providers,
		"a call that says nothing about where to go keeps the config's list")
}

func (s *OptionsSuite) TestMergeKeepsTheDataPolicyHalvesApart() {
	stored := STT{DataPolicy: DataPolicy{AllowTraining: no(), Retention: "30d"}}

	merged := stored.Merge(STT{DataPolicy: DataPolicy{Retention: RetentionNone}})

	s.Equal(RetentionNone, merged.DataPolicy.Retention)
	s.False(*merged.DataPolicy.AllowTraining, "tightening the retention should not forget the rest")
}

func (s *OptionsSuite) TestMergeOverwritesOneProviderAtATime() {
	stored := STT{Overwrites: map[string]json.RawMessage{
		"deepgram": json.RawMessage(`{"eot_threshold":0.6}`),
		"grok":     json.RawMessage(`{"filler_words":true}`),
	}}

	merged := stored.Merge(STT{Overwrites: map[string]json.RawMessage{
		"deepgram": json.RawMessage(`{"eot_threshold":0.9}`),
	}})

	s.JSONEq(`{"eot_threshold":0.9}`, string(merged.Overwrites["deepgram"]))
	s.JSONEq(`{"filler_words":true}`, string(merged.Overwrites["grok"]),
		"changing one vendor's setting should not drop what was said about the others")
	s.JSONEq(`{"eot_threshold":0.6}`, string(stored.Overwrites["deepgram"]),
		"merging should not edit what was stored")
}

func (s *OptionsSuite) TestAVoiceMergeWritesAPriorityListOverTheStoredOne() {
	stored := TTS{Providers: []string{"elevenlabs", "cartesia"}}

	s.Equal([]string{"inworld"}, stored.Merge(TTS{Providers: []string{"inworld"}}).Providers)
	s.Equal([]string{"elevenlabs", "cartesia"}, stored.Merge(TTS{}).Providers,
		"a call that says nothing about where to go keeps the config's list")
}

func (s *OptionsSuite) TestAVoiceMergeKeepsTheDataPolicyHalvesApart() {
	stored := TTS{DataPolicy: DataPolicy{AllowTraining: no(), Retention: "30d"}}

	merged := stored.Merge(TTS{DataPolicy: DataPolicy{Retention: RetentionNone}})

	s.Equal(RetentionNone, merged.DataPolicy.Retention)
	s.False(*merged.DataPolicy.AllowTraining, "tightening the retention should not forget the rest")
}

func (s *OptionsSuite) TestAVoiceMergeOverwritesOneProviderAtATime() {
	stored := TTS{Overwrites: map[string]json.RawMessage{
		"elevenlabs": json.RawMessage(`{"voice_id":"el-1"}`),
		"inworld":    json.RawMessage(`{"delivery_mode":"STABLE"}`),
	}}

	merged := stored.Merge(TTS{Overwrites: map[string]json.RawMessage{
		"elevenlabs": json.RawMessage(`{"voice_id":"el-2"}`),
	}})

	s.JSONEq(`{"voice_id":"el-2"}`, string(merged.Overwrites["elevenlabs"]))
	s.JSONEq(`{"delivery_mode":"STABLE"}`, string(merged.Overwrites["inworld"]),
		"changing one vendor's setting should not drop what was said about the others")
	s.JSONEq(`{"voice_id":"el-1"}`, string(stored.Overwrites["elevenlabs"]),
		"merging should not edit what was stored")
}

func (s *OptionsSuite) TestAVoiceValidateRejectsARetentionItCannotCompare() {
	s.ErrorContains(TTS{DataPolicy: DataPolicy{Retention: "ages"}}.Validate(), "retention \"ages\"")
	s.NoError(TTS{DataPolicy: DataPolicy{Retention: "30d"}}.Validate())
}

func (s *OptionsSuite) TestAVoiceValidateRejectsAnOverwriteWithNoProvider() {
	s.ErrorContains(
		TTS{Overwrites: map[string]json.RawMessage{"": json.RawMessage(`{}`)}}.Validate(),
		"each key of overwrites must be the name of a provider",
	)
}

func (s *OptionsSuite) TestAVoiceValidateRejectsAnOverwriteVoiceIdThatIsNotTheVendors() {
	for provider, block := range map[string]string{
		"elevenlabs": `{"voice_id":"a/../../v1/user"}`,
		"cartesia":   `{"voice_id":"a0e99841438c4a64b679ae501e7d6091"}`,
	} {
		err := TTS{Overwrites: map[string]json.RawMessage{provider: json.RawMessage(block)}}.Validate()
		s.ErrorIs(err, voiceid.ErrInvalid, provider)
		s.ErrorContains(err, "overwrites."+provider+".voice_id", "it names the field")
	}
	for provider, block := range map[string]string{
		"elevenlabs": `{"voice_id":"21m00Tcm4TlvDq8ikWAM"}`,
		"cartesia":   `{"voice_id":"A0E99841-438C-4A64-B679-AE501E7D6091"}`,
		// A vendor with no rule, a block with no voice and a voice_id of another type are
		// left as the base left them.
		"inworld":   `{"voice_id":"a/b"}`,
		"gemini":    `{"temperature":1}`,
		"speechify": `{"voice_id":7}`,
	} {
		s.NoError(TTS{Overwrites: map[string]json.RawMessage{provider: json.RawMessage(block)}}.Validate(), provider)
	}
	s.NoError(TTS{Overwrites: map[string]json.RawMessage{"elevenlabs": json.RawMessage(`{"voice_id":""}`)}}.Validate(),
		"an empty voice_id names no voice")
}

func (s *OptionsSuite) TestADataPolicyIsNotSomethingAVoiceHasToExpress() {
	asked := TTS{DataPolicy: DataPolicy{AllowTraining: no()}}.Terms()

	s.Empty(asked, "a policy narrows which voices may answer, it is not a term one declares")
}

func (s *OptionsSuite) TestTheStricterPolicyForbidsTrainingIfEitherDoes() {
	yes := true
	merged := DataPolicy{AllowTraining: &yes}.Stricter(DataPolicy{AllowTraining: no()})

	s.Require().NotNil(merged.AllowTraining)
	s.False(*merged.AllowTraining)
	s.Nil(DataPolicy{}.Stricter(DataPolicy{}).AllowTraining, "two policies asking nothing still ask nothing")
}

func (s *OptionsSuite) TestTheStricterPolicyKeepsTheShorterRetention() {
	s.Equal(Retention("24h"), DataPolicy{Retention: "30d"}.Stricter(DataPolicy{Retention: "24h"}).Retention)
	s.Equal(RetentionNone, DataPolicy{Retention: RetentionNone}.Stricter(DataPolicy{Retention: "30d"}).Retention)
	s.Equal(Retention("30d"), DataPolicy{}.Stricter(DataPolicy{Retention: "30d"}).Retention)
	s.Equal(Retention("30d"), DataPolicy{Retention: "30d"}.Stricter(DataPolicy{}).Retention)
}

func (s *OptionsSuite) TestTheStricterPolicyKeepsTheRequestsRegionAndTakesNoneFromAFloor() {
	s.Equal("eu", DataPolicy{Region: "eu"}.Stricter(DataPolicy{}).Region)
	s.Empty(DataPolicy{}.Stricter(DataPolicy{Region: "eu"}).Region, "a policy's floor says nothing of where work is done")
}

func (s *OptionsSuite) TestARegionCountsAsAsking() {
	s.True(DataPolicy{Region: "eu"}.Asks())
}

func (s *OptionsSuite) TestARegionOfAnotherFormIsRefused() {
	s.ErrorContains(STT{DataPolicy: DataPolicy{Region: "EU West"}}.Validate(), `region "EU West" must start with a-z`)
	s.NoError(TTS{DataPolicy: DataPolicy{Region: "eu"}}.Validate())
}

func (s *OptionsSuite) TestAConfigsRegionIsKeptUnlessTheRequestNamesOne() {
	config := STT{DataPolicy: DataPolicy{Region: "eu"}}

	s.Equal("eu", config.Merge(STT{}).DataPolicy.Region)
	s.Equal("us", config.Merge(STT{DataPolicy: DataPolicy{Region: "us"}}).DataPolicy.Region)
}

func intOf(value int) *int { return &value }

func (s *OptionsSuite) TestTheShorterRetentionIsTheOneThatKeepsLess() {
	s.Equal(Retention("24h"), Retention("30d").Shorter("24h"))
	s.Equal(RetentionNone, Retention("1h").Shorter(RetentionNone))
	s.Equal(Retention("30d"), Retention("").Shorter("30d"), "no opinion gives way")
	s.Equal(Retention("30d"), Retention("30d").Shorter(""))
	s.Equal(Retention(""), Retention("").Shorter(""))
}
