package ledger

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// TierPlanSuite compares tier files with tier rows, as a start and `usage tiers sync --dry-run` both do.
type TierPlanSuite struct {
	suite.Suite
}

func TestTierPlanSuite(t *testing.T) {
	suite.Run(t, new(TierPlanSuite))
}

func ptr[T any](v T) *T { return &v }

// plan returns the result of planTiers for the file's tiers and the rows, and fails the test on an error. Each row
// whose updated_by starts with usage holds what its newest seed_tier audit recorded, so only updated_by decides
// whether a start wrote it last.
func (s *TierPlanSuite) plan(file []usage.Tier, rows ...Tier) (TierSync, []tierWrite) {
	seeded := map[string]Tier{}
	for _, row := range rows {
		if strings.HasPrefix(row.UpdatedBy, "usage") {
			seeded[row.Name] = row
		}
	}
	return s.planSeeded(file, rows, seeded)
}

// planSeeded is plan with the rows the seed_tier audits recorded given by the test.
func (s *TierPlanSuite) planSeeded(file []usage.Tier, rows []Tier, seeded map[string]Tier) (TierSync, []tierWrite) {
	plan, writes, err := planTiers(&TierFile{Tiers: file}, rows, seeded, unreadableState{})
	s.Require().NoError(err)
	return plan, writes
}

// row is the tier as a row last written by actor.
func row(tier usage.Tier, actor string) Tier {
	return Tier{Name: tier.Name, FailMode: tier.FailMode, Limits: tier.Limits.Compact(), UpdatedBy: actor}
}

var (
	defaultTier = usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailClosed, Limits: usage.Limits{LowBalanceMicros: ptr(int64(10))}}
	tierA       = usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		SpendHardLimit: &usage.SpendHardLimit{DailyMicros: ptr(int64(30))},
		Channels:       map[string]usage.ChannelLimits{"sms": {PerDay: ptr(4), Countries: []string{"NL"}}, "voice": {Concurrent: ptr(2)}},
	}}
)

func (s *TierPlanSuite) TestTiersWithNoRowAreAddedInTheFilesOrder() {
	plan, writes := s.plan([]usage.Tier{tierA, defaultTier})

	s.Equal(TierSync{Added: []string{"tier-a", "default"}}, plan)
	s.Equal([]tierWrite{{tier: tierA}, {tier: defaultTier}}, writes)
}

func (s *TierPlanSuite) TestTheBuiltInDefaultIsAddedOnlyWhenNeitherTheFileNorTheDatabaseHasADefault() {
	plan, writes := s.plan([]usage.Tier{tierA})
	s.Equal(TierSync{Added: []string{"tier-a", "default"}}, plan)
	s.Equal([]tierWrite{{tier: tierA}, {tier: usage.BuiltInDefaultTier()}}, writes)

	noFile, writes, err := planTiers(nil, nil, nil, unreadableState{})
	s.Require().NoError(err)
	s.Equal(TierSync{Added: []string{"default"}}, noFile)
	s.Equal([]tierWrite{{tier: usage.BuiltInDefaultTier()}}, writes)

	seeded := row(defaultTier, "usage v1")
	plan, writes = s.plan([]usage.Tier{tierA}, seeded)
	s.Equal(TierSync{Added: []string{"tier-a"}}, plan, "a default row the file does not name stays as it is")
	s.Equal([]tierWrite{{tier: tierA}}, writes)

	noFile, writes, err = planTiers(nil, []Tier{seeded}, map[string]Tier{usage.DefaultTier: seeded}, unreadableState{})
	s.Require().NoError(err)
	s.Equal(TierSync{}, noFile, "with no file the default row stays as it is")
	s.Empty(writes)
}

func (s *TierPlanSuite) TestARowEqualToTheFileIsNeitherWrittenNorReported() {
	// The file writes out settings that limit nothing, and SetTier drops them before it stores the row.
	spelled := tierA
	spelled.Limits.Sandbox = &usage.SandboxLimits{}
	spelled.Limits.AllowedModels = []string{}
	spelled.Limits.Channels = map[string]usage.ChannelLimits{"sms": {PerDay: ptr(4), Countries: []string{"NL"}}, "voice": {Concurrent: ptr(2)}, "rcs": {}}

	plan, writes := s.plan([]usage.Tier{spelled, defaultTier}, row(tierA, "usage v1"), row(defaultTier, "usage v1"))

	s.Equal(TierSync{}, plan)
	s.Empty(writes)
}

func (s *TierPlanSuite) TestListOrderAndAZeroThatMeansNoLimitAreNoDifference() {
	file := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels:      map[string]usage.ChannelLimits{"sms": {Countries: []string{"NL", "IT", "DE"}}},
		AllowedModels: []string{"openai/model-a", "openai/model-b"},
	}}
	stored := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels:             map[string]usage.ChannelLimits{"sms": {Countries: []string{"DE", "IT", "NL"}}},
		AllowedModels:        []string{"openai/model-b", "openai/model-a"},
		MaxRequestCostMicros: ptr(int64(0)),
		SpendHardLimit:       &usage.SpendHardLimit{DailyMicros: ptr(int64(0)), MonthlyMicros: ptr(int64(0))},
	}}

	plan, writes := s.plan([]usage.Tier{file, defaultTier}, row(stored, "usage v1"), row(defaultTier, "usage v1"))

	s.Equal(TierSync{}, plan)
	s.Empty(writes)
	s.Equal([]string{"NL", "IT", "DE"}, file.Limits.Channels["sms"].Countries, "the comparison leaves the file as it is")
	s.Equal([]string{"openai/model-a", "openai/model-b"}, file.Limits.AllowedModels)
}

func (s *TierPlanSuite) TestTheOrderOfCountriesIsIgnoredOnEveryChannel() {
	limits := usage.Limits{Channels: map[string]usage.ChannelLimits{
		"sms":   {Countries: []string{"NL", "IT"}},
		"voice": {Countries: []string{"FR", "DE"}, Concurrent: ptr(2)},
	}}

	s.Equal(usage.Limits{Channels: map[string]usage.ChannelLimits{
		"sms":   {Countries: []string{"IT", "NL"}},
		"voice": {Countries: []string{"DE", "FR"}, Concurrent: ptr(2)},
	}}, compared(limits))
}

func (s *TierPlanSuite) TestASettingThatChangesWhatIsAllowedStillDiffers() {
	file := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels:      map[string]usage.ChannelLimits{"sms": {Countries: []string{"NL", "IT"}}},
		AllowedModels: []string{"openai/model-a", "openai/model-b"},
	}}
	stored := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels:             map[string]usage.ChannelLimits{"sms": {Countries: []string{"NL"}}},
		AllowedModels:        []string{"openai/model-a"},
		MaxRequestCostMicros: ptr(int64(5)),
		SpendHardLimit:       &usage.SpendHardLimit{DailyMicros: ptr(int64(6))},
	}}
	monthly := usage.Tier{Name: "tier-b", FailMode: usage.FailOpen, Limits: usage.Limits{SpendHardLimit: &usage.SpendHardLimit{MonthlyMicros: ptr(int64(7))}}}

	plan, writes := s.plan([]usage.Tier{file, defaultTier, {Name: "tier-b", FailMode: usage.FailOpen}},
		row(stored, "staff-1"), row(defaultTier, "usage v1"), row(monthly, "staff-1"))

	s.Equal(TierSync{Kept: []TierChange{
		{Name: "tier-a", UpdatedBy: "staff-1", Settings: []string{
			"limits.allowed_models", "limits.channels", "limits.max_request_cost_micros", "limits.spend_hard_limit",
		}},
		{Name: "tier-b", UpdatedBy: "staff-1", Settings: []string{"limits.spend_hard_limit"}},
	}}, plan, "a row that differs is not taken back")
	s.Empty(writes)
}

func (s *TierPlanSuite) TestARowSomeoneElseSetToTheFileIsTakenBack() {
	staffRow := row(tierA, "staff-1")
	// A start's updated_by on values that no seed_tier audit recorded: an edit made in the database.
	editedRow := row(defaultTier, "usage v1")
	audited := row(usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailOpen}, "usage v1")
	// The row lists the countries in another order than the file, which the comparison ignores.
	stored := usage.Tier{Name: "tier-c", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels: map[string]usage.ChannelLimits{"sms": {Countries: []string{"IT", "NL"}}},
	}}
	file := usage.Tier{Name: "tier-c", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels: map[string]usage.ChannelLimits{"sms": {Countries: []string{"NL", "IT"}}},
	}}
	reordered := row(stored, "staff-1")

	plan, writes := s.planSeeded([]usage.Tier{tierA, defaultTier, file}, []Tier{staffRow, editedRow, reordered},
		map[string]Tier{usage.DefaultTier: audited})

	s.Equal(TierSync{TakenBack: []string{"tier-a", "default", "tier-c"}}, plan)
	s.Equal([]tierWrite{{tier: tierA, before: &staffRow}, {tier: defaultTier, before: &editedRow}, {tier: stored, before: &reordered}}, writes,
		"taking a row back writes the values it holds")
}

func (s *TierPlanSuite) TestADifferingRowTheStartWroteIsUpdatedToTheFile() {
	old := row(tierA, "usage v1")
	changed := tierA
	changed.FailMode = usage.FailClosed
	changed.Limits.LowBalanceMicros = ptr(int64(5))
	changed.Limits.AllowedModels = []string{"openai/model-b", "openai/model-a"}
	unversioned := row(defaultTier, "usage")
	newDefault := defaultTier
	newDefault.Limits.LowBalanceMicros = ptr(int64(11))

	plan, writes := s.plan([]usage.Tier{changed, newDefault}, old, unversioned)

	s.Equal(TierSync{Updated: []TierChange{
		{Name: "tier-a", Settings: []string{"fail_mode", "limits.allowed_models", "limits.low_balance_micros"}, UpdatedBy: "usage v1"},
		{Name: "default", Settings: []string{"limits.low_balance_micros"}, UpdatedBy: "usage"},
	}}, plan)
	s.Equal([]tierWrite{{tier: changed, before: &old}, {tier: newDefault, before: &unversioned}}, writes)
	s.Equal([]string{"openai/model-b", "openai/model-a"}, writes[0].tier.Limits.AllowedModels, "the row gets the file's order")
}

func (s *TierPlanSuite) TestARowWithAStartsNameIsKeptWhenNoSeedAuditRecordedItsValues() {
	changed := tierA
	changed.FailMode = usage.FailClosed
	edited := row(tierA, "usage v1")
	audited := edited
	audited.Limits.LowBalanceMicros = ptr(int64(1))
	unaudited := row(defaultTier, "usage v1")
	newDefault := defaultTier
	newDefault.Limits.LowBalanceMicros = ptr(int64(11))

	plan, writes := s.planSeeded([]usage.Tier{changed, newDefault}, []Tier{edited, unaudited}, map[string]Tier{"tier-a": audited})

	s.Equal(TierSync{Kept: []TierChange{
		{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1"},
		{Name: "default", Settings: []string{"limits.low_balance_micros"}, UpdatedBy: "usage v1"},
	}}, plan, "an edit made in the database, and a row no start audited, stay")
	s.Empty(writes)
}

func (s *TierPlanSuite) TestARowSomeoneElseSetToWhatTheStartWroteIsKept() {
	changed := tierA
	changed.FailMode = usage.FailClosed
	staffRow := row(tierA, "staff-1")

	plan, writes := s.planSeeded([]usage.Tier{changed, defaultTier}, []Tier{staffRow, row(defaultTier, "usage v1")},
		map[string]Tier{"tier-a": row(tierA, "usage v1"), usage.DefaultTier: row(defaultTier, "usage v1")})

	s.Equal(TierSync{Kept: []TierChange{{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "staff-1"}}}, plan)
	s.Empty(writes)
}

func (s *TierPlanSuite) TestADifferingRowSomeoneElseWroteIsKeptAndReported() {
	changed := tierA
	changed.FailMode = usage.FailClosed
	newDefault := defaultTier
	newDefault.Limits.LowBalanceMicros = ptr(int64(11))
	other := usage.Tier{Name: "tier-b", FailMode: usage.FailOpen}
	newOther := usage.Tier{Name: "tier-b", FailMode: usage.FailClosed}

	plan, writes := s.plan([]usage.Tier{changed, newDefault, newOther},
		row(tierA, "staff-1"), row(defaultTier, "usage-bot"), row(other, "usagev1"))

	s.Equal(TierSync{Kept: []TierChange{
		{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "staff-1"},
		{Name: "default", Settings: []string{"limits.low_balance_micros"}, UpdatedBy: "usage-bot"},
		{Name: "tier-b", Settings: []string{"fail_mode"}, UpdatedBy: "usagev1"},
	}}, plan, "only usage, or usage and a space, is the start")
	s.Empty(writes)
}

func (s *TierPlanSuite) TestTheReportNamesEachDifferingSettingAndNoValue() {
	// The file has a setting the row lacks, the row has a setting the file lacks, and one setting has another value.
	file := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		Sandbox:        &usage.SandboxLimits{MaxCPU: ptr(2)},
		Channels:       map[string]usage.ChannelLimits{"sms": {PerDay: ptr(5)}},
		AllowedModels:  []string{"openai/model-a"},
		SpendHardLimit: &usage.SpendHardLimit{DailyMicros: ptr(int64(30))},
	}}
	stored := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: usage.Limits{
		Channels:             map[string]usage.ChannelLimits{"sms": {PerDay: ptr(4)}},
		MaxRequestCostMicros: ptr(int64(7)),
		SpendHardLimit:       &usage.SpendHardLimit{DailyMicros: ptr(int64(30))},
	}}

	plan, _ := s.plan([]usage.Tier{file, defaultTier}, row(stored, "staff-1"), row(defaultTier, "usage v1"))

	s.Equal(TierSync{Kept: []TierChange{{Name: "tier-a", UpdatedBy: "staff-1", Settings: []string{
		"limits.allowed_models", "limits.channels", "limits.max_request_cost_micros", "limits.sandbox",
	}}}}, plan)
}

func (s *TierPlanSuite) TestAZeroLimitDiffersFromNoLimit() {
	// A limit of 0 is not the same as no limit, so the plan updates the row to match the file.
	zero := tierA
	zero.Limits.Channels = map[string]usage.ChannelLimits{"sms": {PerDay: ptr(0), Countries: []string{"NL"}}, "voice": {Concurrent: ptr(2)}}

	plan, _ := s.plan([]usage.Tier{zero, defaultTier}, row(tierA, "usage v1"), row(defaultTier, "usage v1"))

	s.Equal(TierSync{Updated: []TierChange{{Name: "tier-a", Settings: []string{"limits.channels"}, UpdatedBy: "usage v1"}}}, plan)
}

func (s *TierPlanSuite) TestATierWhoseSeedAuditDoesNotDecodeIsKeptAndTheOtherTiersSync() {
	changed := tierA
	changed.FailMode = usage.FailClosed
	newOther := usage.Tier{Name: "tier-b", FailMode: usage.FailClosed}
	other := row(usage.Tier{Name: "tier-b", FailMode: usage.FailOpen}, "usage v1")
	edited := row(tierA, "usage v1")
	staffRow := row(usage.Tier{Name: "tier-c", FailMode: usage.FailOpen}, "staff-1")
	newStaff := usage.Tier{Name: "tier-c", FailMode: usage.FailClosed}

	plan, writes, err := planTiers(&TierFile{Tiers: []usage.Tier{changed, newOther, newStaff}}, []Tier{edited, other, staffRow, row(defaultTier, "usage v1")},
		map[string]Tier{"tier-b": other}, unreadableState{audits: map[string]bool{"tier-a": true, "tier-c": true}})

	s.Require().NoError(err)
	s.Equal(TierSync{
		Updated: []TierChange{{Name: "tier-b", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1"}},
		Kept: []TierChange{
			{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1", Unreadable: UnreadableSeedRecord},
			{Name: "tier-c", Settings: []string{"fail_mode"}, UpdatedBy: "staff-1"},
		},
	}, plan, "an unreadable record is reported only for a row that names a start")
	s.Equal([]tierWrite{{tier: newOther, before: &other}}, writes)
}

func (s *TierPlanSuite) TestATierWhoseStoredLimitsDoNotDecodeIsKeptAndTheOtherTiersSync() {
	changed := tierA
	changed.FailMode = usage.FailClosed
	newOther := usage.Tier{Name: "tier-b", FailMode: usage.FailClosed}
	other := row(usage.Tier{Name: "tier-b", FailMode: usage.FailOpen}, "usage v1")
	broken := Tier{Name: "tier-a", FailMode: usage.FailOpen, UpdatedBy: "usage v1"}
	brokenStaff := Tier{Name: "tier-c", UpdatedBy: "staff-1"}
	brokenDefault := Tier{Name: usage.DefaultTier, UpdatedBy: "staff-1"}
	added := usage.Tier{Name: "tier-d", FailMode: usage.FailOpen}

	plan, writes, err := planTiers(&TierFile{Tiers: []usage.Tier{changed, newOther, {Name: "tier-c"}, added}}, []Tier{broken, other, brokenStaff, brokenDefault},
		map[string]Tier{"tier-a": broken, "tier-b": other}, unreadableState{rows: map[string]bool{"tier-a": true, "tier-c": true, usage.DefaultTier: true}})

	s.Require().NoError(err)
	s.Equal(TierSync{
		Added:   []string{"tier-d"},
		Updated: []TierChange{{Name: "tier-b", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1"}},
		Kept: []TierChange{
			{Name: "tier-a", UpdatedBy: "usage v1", Unreadable: UnreadableStoredSettings},
			{Name: "tier-c", UpdatedBy: "staff-1", Unreadable: UnreadableStoredSettings},
		},
	}, plan, "an unreadable row is kept whoever wrote it, and it is not compared, so it names no setting")
	s.Equal([]tierWrite{{tier: newOther, before: &other}, {tier: added}}, writes, "no write for the unreadable rows, and no built-in default beside an unreadable default row")
}

// zeroDiffersFromNone checks that a 0 for a setting is a difference from leaving it out, in both directions: a reader
// of the setting limits something at 0, so the comparison must not drop it.
func (s *TierPlanSuite) zeroDiffersFromNone(none, zero usage.Limits, setting string) {
	withZero := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: zero}
	without := usage.Tier{Name: "tier-a", FailMode: usage.FailOpen, Limits: none}
	want := func(by string) TierSync {
		return TierSync{Updated: []TierChange{{Name: "tier-a", Settings: []string{setting}, UpdatedBy: by}}}
	}

	toZero, _ := s.plan([]usage.Tier{withZero, defaultTier}, row(without, "usage v1"), row(defaultTier, "usage v1"))
	toNone, _ := s.plan([]usage.Tier{without, defaultTier}, row(withZero, "usage v2"), row(defaultTier, "usage v1"))

	s.Equal(want("usage v1"), toZero, "a file with 0 and a row without")
	s.Equal(want("usage v2"), toNone, "a file without and a row with 0")
}

// smsNL is the limits of one channel that set only the countries, so the channel survives Compact.
func smsNL(limit usage.ChannelLimits) usage.Limits {
	limit.Countries = []string{"NL"}
	return usage.Limits{Channels: map[string]usage.ChannelLimits{"sms": limit}}
}

func (s *TierPlanSuite) TestAPerDayOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(smsNL(usage.ChannelLimits{}), smsNL(usage.ChannelLimits{PerDay: ptr(0)}), "limits.channels")
}

func (s *TierPlanSuite) TestRecipientsPerDayOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(smsNL(usage.ChannelLimits{}), smsNL(usage.ChannelLimits{RecipientsPerDay: ptr(0)}), "limits.channels")
}

func (s *TierPlanSuite) TestAConcurrentOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(smsNL(usage.ChannelLimits{}), smsNL(usage.ChannelLimits{Concurrent: ptr(0)}), "limits.channels")
}

func (s *TierPlanSuite) TestALowBalanceOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(usage.Limits{}, usage.Limits{LowBalanceMicros: ptr(int64(0))}, "limits.low_balance_micros")
}

func (s *TierPlanSuite) TestASandboxMaxCPUOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(usage.Limits{}, usage.Limits{Sandbox: &usage.SandboxLimits{MaxCPU: ptr(0)}}, "limits.sandbox")
}

func (s *TierPlanSuite) TestASandboxMaxMemoryOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(usage.Limits{}, usage.Limits{Sandbox: &usage.SandboxLimits{MaxMemoryGB: ptr(0)}}, "limits.sandbox")
}

func (s *TierPlanSuite) TestASandboxMaxDiskOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(usage.Limits{}, usage.Limits{Sandbox: &usage.SandboxLimits{MaxDiskGB: ptr(0)}}, "limits.sandbox")
}

func (s *TierPlanSuite) TestASandboxMaxConcurrentOfZeroDiffersFromNone() {
	s.zeroDiffersFromNone(usage.Limits{}, usage.Limits{Sandbox: &usage.SandboxLimits{MaxConcurrent: ptr(0)}}, "limits.sandbox")
}
