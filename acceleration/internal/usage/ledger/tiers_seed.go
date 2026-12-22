package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// TierFile is an operator's list of tiers. Each start adds the tiers that have no row and updates the rows a start wrote
// last (see TierSync).
// Amounts are micros; a setting left out is no limit.
type TierFile struct {
	Tiers []usage.Tier `json:"tiers"`
}

// ReadTierFile reads and checks the tier file at path. A file that does not parse, names a
// tier twice, or holds a tier SetTier would refuse is an error naming the file and the tier.
func ReadTierFile(path string) (*TierFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ledger: tier file %s: %w", path, err)
	}
	file, err := ParseTierFile(data)
	if err != nil {
		return nil, fmt.Errorf("ledger: tier file %s: %w", path, err)
	}
	return file, nil
}

// ParseTierFile parses and checks a tier file. A field it does not know is an error: a
// setting misspelt would otherwise be no limit.
func ParseTierFile(data []byte) (*TierFile, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file TierFile
	if err := decoder.Decode(&file); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file holds more than one JSON value")
	}
	seen := make(map[string]bool, len(file.Tiers))
	for i, tier := range file.Tiers {
		if problem := tier.Problem(); problem != "" {
			return nil, fmt.Errorf("tier %q (tiers[%d]): %s", tier.Name, i, problem)
		}
		if seen[tier.Name] {
			return nil, fmt.Errorf("tier %q is named twice", tier.Name)
		}
		seen[tier.Name] = true
	}
	return &file, nil
}

// seedActorID is the updated_by of a tier row that a start wrote. A release adds its name after a space.
const seedActorID = "usage"

// seedActor is who a seeded tier is written by: the release that seeded it.
func seedActor(release string) Actor {
	if release == "" {
		return Actor{ID: seedActorID}
	}
	return Actor{ID: seedActorID + " " + release}
}

// seededBy reports whether updated_by names a start.
func seededBy(actor string) bool {
	return actor == seedActorID || strings.HasPrefix(actor, seedActorID+" ")
}

// TierSync is what a start does with the tier file. It adds the tiers that have no row and updates the rows a start
// wrote. It keeps a row that someone changed through the management API and reports it, since a restart must not undo
// that change. A row edited in the database directly is kept the same way. A kept row that equals the file again is
// taken back, so the file manages it from then on.
type TierSync struct {
	// Added lists the names of the tiers that were added.
	Added []string
	// Updated lists the tiers that were updated to match the tier file.
	Updated []TierChange
	// TakenBack lists the names of the tiers that a start did not write last but that equal the tier file.
	TakenBack []string
	// Kept lists the tiers left unchanged: those that differ from the tier file and that a start did not write last,
	// and those whose stored settings are unreadable. An unreadable seed record counts as not written last.
	Kept []TierChange
}

// TierChange is a tier whose row differs from the tier file, or that the start could not read.
type TierChange struct {
	Name string
	// Settings lists the names of the settings that differ, such as fail_mode or limits.channels, without their values.
	Settings []string
	// UpdatedBy is the row's updated_by.
	UpdatedBy string
	// Unreadable names what the start could not read for a kept tier: its stored settings, or its seed record. It is
	// empty when the start read both.
	Unreadable Unreadable
}

// Unreadable is what a start could not read about a tier, as the end of a sentence that begins with "since".
type Unreadable string

const (
	// UnreadableSeedRecord is for a row that names a start, whose newest seed_tier audit does not decode, so the start
	// cannot tell whether it wrote the row.
	UnreadableSeedRecord Unreadable = "its seed record could not be read"
	// UnreadableStoredSettings is for a row whose stored limits do not decode, so there is nothing to compare.
	UnreadableStoredSettings Unreadable = "its stored settings could not be read"
)

// tierWrite is a row the start writes: a new tier when before is nil, else an update of before.
type tierWrite struct {
	tier   usage.Tier
	before *Tier
}

// planTiers compares the tier file (nil means no file) with the rows. It adds the built-in default tier only when
// neither has a default, so the built-in tier never changes a row. seeded holds, by tier, the row the newest
// seed_tier audit recorded. state holds the tiers whose newest seed_tier audit does not decode (audits) and the rows
// whose stored limits do not decode (rows); a row of the second kind is in rows too, and
// planTiers never reads its limits.
func planTiers(file *TierFile, rows []Tier, seeded map[string]Tier, state unreadableState) (TierSync, []tierWrite, error) {
	have := make(map[string]Tier, len(rows))
	for _, row := range rows {
		have[row.Name] = row
	}
	var tiers []usage.Tier
	if file != nil {
		tiers = file.Tiers
	}
	_, hasDefault := have[usage.DefaultTier]
	if !hasDefault && !slices.ContainsFunc(tiers, func(tier usage.Tier) bool { return tier.Name == usage.DefaultTier }) {
		tiers = slices.Concat(tiers, []usage.Tier{usage.BuiltInDefaultTier()})
	}
	var plan TierSync
	var writes []tierWrite
	for _, tier := range tiers {
		row, found := have[tier.Name]
		if !found {
			plan.Added = append(plan.Added, tier.Name)
			writes = append(writes, tierWrite{tier: tier})
			continue
		}
		if state.rows[tier.Name] {
			plan.Kept = append(plan.Kept, TierChange{Name: tier.Name, UpdatedBy: row.UpdatedBy, Unreadable: UnreadableStoredSettings})
			continue
		}
		settings, err := differingSettings(tier, row.Contract())
		if err != nil {
			return TierSync{}, nil, err
		}
		owned, err := startWroteLast(row, seeded)
		if err != nil {
			return TierSync{}, nil, err
		}
		switch {
		case len(settings) == 0 && owned:
		case len(settings) == 0:
			plan.TakenBack = append(plan.TakenBack, tier.Name)
			writes = append(writes, tierWrite{tier: row.Contract(), before: &row})
		case owned:
			plan.Updated = append(plan.Updated, TierChange{Name: tier.Name, Settings: settings, UpdatedBy: row.UpdatedBy})
			writes = append(writes, tierWrite{tier: tier, before: &row})
		default:
			change := TierChange{Name: tier.Name, Settings: settings, UpdatedBy: row.UpdatedBy}
			if state.audits[tier.Name] && seededBy(row.UpdatedBy) {
				change.Unreadable = UnreadableSeedRecord
			}
			plan.Kept = append(plan.Kept, change)
		}
	}
	return plan, writes, nil
}

// startWroteLast reports whether a start wrote the row last. updated_by alone cannot tell, since an edit made in the
// database directly keeps it, so the row must also hold what the newest seed_tier audit of the tier recorded.
func startWroteLast(row Tier, seeded map[string]Tier) (bool, error) {
	if !seededBy(row.UpdatedBy) {
		return false, nil
	}
	last, found := seeded[row.Name]
	if !found {
		return false, nil
	}
	settings, err := differingSettings(last.Contract(), row.Contract())
	return len(settings) == 0, err
}

// differingSettings names the settings that b stores differently from a. It compares what SetTier would store, so the
// order of keys in the file never counts, and it ignores the differences no reader of a setting acts on (compared).
func differingSettings(a, b usage.Tier) ([]string, error) {
	var settings []string
	if a.FailMode != b.FailMode {
		settings = append(settings, "fail_mode")
	}
	want, err := limitSettings(compared(a.Limits))
	if err != nil {
		return nil, err
	}
	have, err := limitSettings(compared(b.Limits))
	if err != nil {
		return nil, err
	}
	names := slices.Collect(maps.Keys(want))
	for name := range have {
		if _, ok := want[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if !bytes.Equal(want[name], have[name]) {
			settings = append(settings, "limits."+name)
		}
	}
	return settings, nil
}

// compared is the limits as the comparison reads them. Every reader of countries and allowed_models asks whether a
// value is in the list, so their order is sorted away. The one exception is the refusal text of a country limit, which
// lists the countries in stored order, and a changed order there changes only that text. A max_request_cost_micros or
// a spend hard limit of 0 is left out, since every reader of them takes 0 as no limit.
func compared(limits usage.Limits) usage.Limits {
	if cost := limits.MaxRequestCostMicros; cost != nil && *cost == 0 {
		limits.MaxRequestCostMicros = nil
	}
	if spend := limits.SpendHardLimit; spend != nil {
		limits.SpendHardLimit = &usage.SpendHardLimit{DailyMicros: unlessZero(spend.DailyMicros), MonthlyMicros: unlessZero(spend.MonthlyMicros)}
	}
	limits.AllowedModels = slices.Sorted(slices.Values(limits.AllowedModels))
	channels := make(map[string]usage.ChannelLimits, len(limits.Channels))
	for name, channel := range limits.Channels {
		channel.Countries = slices.Sorted(slices.Values(channel.Countries))
		channels[name] = channel
	}
	limits.Channels = channels
	return limits
}

// unlessZero is the amount, or nil when it is 0.
func unlessZero(amount *int64) *int64 {
	if amount != nil && *amount == 0 {
		return nil
	}
	return amount
}

// limitSettings returns the compacted limits as a map from each setting name to its JSON.
func limitSettings(limits usage.Limits) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(limits.Compact())
	if err != nil {
		return nil, fmt.Errorf("ledger: compare tiers: %w", err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("ledger: compare tiers: %w", err)
	}
	return settings, nil
}

// unreadableState holds what tierState could not decode, by tier name.
type unreadableState struct {
	// audits holds the tiers whose newest seed_tier audit does not decode.
	audits map[string]bool
	// rows holds the tiers whose stored limits do not decode.
	rows map[string]bool
}

// tierRecord is a tier row with its limits as stored, so one row that does not decode fails only its own tier.
type tierRecord struct {
	bun.BaseModel `bun:"table:tiers,alias:t"`

	Name      string          `bun:"name"`
	FailMode  usage.FailMode  `bun:"fail_mode"`
	Limits    json.RawMessage `bun:"limits,type:jsonb"`
	UpdatedBy string          `bun:"updated_by"`
	UpdatedAt time.Time       `bun:"updated_at"`
}

// tierState reads the tier rows and, by tier, the row that the newest seed_tier audit recorded. A tier whose newest
// audit does not decode, or whose row has limits that do not decode, is in the state instead, so one bad record stops
// no other tier. An audit that does not even name its tier belongs to none.
func tierState(ctx context.Context, db bun.IDB) (rows []Tier, seeded map[string]Tier, state unreadableState, err error) {
	var records []tierRecord
	if err := db.NewSelect().Model(&records).Scan(ctx); err != nil {
		return nil, nil, unreadableState{}, err
	}
	state = unreadableState{audits: map[string]bool{}, rows: map[string]bool{}}
	for _, record := range records {
		row := Tier{Name: record.Name, FailMode: record.FailMode, UpdatedBy: record.UpdatedBy, UpdatedAt: record.UpdatedAt}
		if json.Unmarshal(record.Limits, &row.Limits) != nil {
			state.rows[record.Name] = true
		}
		rows = append(rows, row)
	}
	var audits []ManageAudit
	if err := db.NewSelect().Model(&audits).Where("action = ?", ActionSeedTier).Order("id").Scan(ctx); err != nil {
		return nil, nil, unreadableState{}, err
	}
	seeded = make(map[string]Tier, len(audits))
	for _, audit := range audits {
		var named struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(audit.After, &named) // the name is read even when the rest of the audit does not decode
		var row Tier
		if json.Unmarshal(audit.After, &row) != nil {
			delete(seeded, named.Name)
			state.audits[named.Name] = true
			continue
		}
		seeded[row.Name] = row
		delete(state.audits, row.Name)
	}
	return rows, seeded, state, nil
}

// SyncTiers writes what planTiers decides (a nil file means no file): it adds the tiers with no row and updates the
// differing rows a start wrote. Each write is audited as seeded by the release. Replicas that start together sync
// one after another.
func (l *Ledger) SyncTiers(ctx context.Context, file *TierFile, release string) (TierSync, error) {
	actor := seedActor(release)
	var plan TierSync
	err := l.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if err := lockTiers(ctx, tx); err != nil {
			return err
		}
		rows, seeded, state, err := tierState(ctx, tx)
		if err != nil {
			return fmt.Errorf("ledger: sync tiers: %w", err)
		}
		var writes []tierWrite
		if plan, writes, err = planTiers(file, rows, seeded, state); err != nil {
			return err
		}
		for _, write := range writes {
			row := Tier{Name: write.tier.Name, FailMode: write.tier.FailMode, Limits: write.tier.Limits.Compact(), UpdatedBy: actor.ID}
			if err := writeTier(ctx, tx, &row); err != nil {
				return fmt.Errorf("ledger: sync tiers: %s: %w", write.tier.Name, err)
			}
			var before any
			if write.before != nil {
				before = *write.before
			}
			if err := audit(ctx, tx, actor, "", ActionSeedTier, "", before, row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return TierSync{}, err
	}
	return plan, nil
}

// PlanTierSync is what SyncTiers would do now, writing nothing. It takes no lock. It reads the rows and the audits in
// one snapshot, so a start that writes between the two reads cannot make a tier look kept.
func (l *Ledger) PlanTierSync(ctx context.Context, file *TierFile) (TierSync, error) {
	var plan TierSync
	err := l.db.RunInTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, func(ctx context.Context, tx bun.Tx) error {
		rows, seeded, state, err := tierState(ctx, tx)
		if err != nil {
			return err
		}
		plan, _, err = planTiers(file, rows, seeded, state)
		return err
	})
	if err != nil {
		return TierSync{}, fmt.Errorf("ledger: plan tier sync: %w", err)
	}
	return plan, nil
}
