package pricing

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// key is the item an entry prices, without the attributes that choose between its entries.
type key struct {
	modality, provider, model, region string
	byok                              bool
}

func keyOf(item Item) key {
	return key{item.Modality, item.Provider, item.Model, item.Region, item.BYOK}
}

func keyOfEntry(entry Entry) key {
	return key{entry.Modality, entry.Provider, entry.Model, entry.Region, entry.BYOK}
}

// List is a price list: one version of the entries every item is priced by.
type List struct {
	version string
	entries map[key][]Entry
	logger  *slog.Logger
	// unpriced is when each unpriced item was last logged. Lists read one after another
	// share it (Active), so a list read again does not log the same item again.
	unpriced *unpricedLog
}

// WithLogger returns a shallow copy of l that logs to logger with its own unpriced-item
// throttle, sharing l's immutable entry table.
func (l *List) WithLogger(logger *slog.Logger) *List {
	if logger == nil {
		logger = slog.Default()
	}
	return &List{
		version:  l.version,
		entries:  l.entries,
		logger:   logger,
		unpriced: newUnpricedLog(),
	}
}

// unpricedLog is when each unpriced item was last logged, so a busy one is not logged on
// every row. It is logged again once every has passed, by now.
type unpricedLog struct {
	warned sync.Map
	every  time.Duration
	now    func() time.Time
}

func newUnpricedLog() *unpricedLog {
	return &unpricedLog{every: 10 * time.Minute, now: time.Now}
}

// NewList checks the entries and returns the list they make. version names it on every
// quote. An entry with no SKU, as a price file may leave it, is given its BaseSKU, numbered
// past any SKU another entry of the list has.
func NewList(version string, entries []Entry, logger *slog.Logger) (*List, error) {
	if logger == nil {
		logger = slog.Default()
	}
	list := &List{version: version, entries: map[key][]Entry{}, logger: logger, unpriced: newUnpricedLog()}
	skus := map[string]string{}
	for _, entry := range entries {
		if err := Validate(entry); err != nil {
			return nil, err
		}
		item := keyOfEntry(entry)
		if entry.SKU != "" {
			if other, ok := skus[entry.SKU]; ok {
				return nil, fmt.Errorf("the entries %q and %q have the same SKU %q", other, nameWithWhen(entry), entry.SKU)
			}
			skus[entry.SKU] = nameWithWhen(entry)
		}
		list.entries[item] = append(list.entries[item], entry)
	}
	for _, item := range slices.SortedFunc(maps.Keys(list.entries), compareKeys) {
		group := list.entries[item]
		for i := range group {
			for j := i + 1; j < len(group); j++ {
				if unresolvedAmbiguity(group[i].When, group[j].When, func(k int) map[string]string { return group[k].When }, len(group)) {
					return nil, fmt.Errorf("the entries %q and %q can match the same work with the same number of conditions",
						nameWithWhen(group[i]), nameWithWhen(group[j]))
				}
			}
		}
	}
	for _, item := range slices.SortedFunc(maps.Keys(list.entries), compareKeys) {
		for i, entry := range list.entries[item] {
			if entry.SKU != "" {
				continue
			}
			base := skuOf(entry)
			sku := base
			for n := 2; skus[sku] != ""; n++ {
				sku = NumberedSKU(base, n)
			}
			skus[sku] = nameWithWhen(entry)
			list.entries[item][i].SKU = sku
		}
	}
	return list, nil
}

func compareKeys(a, b key) int {
	return cmp.Or(strings.Compare(a.modality, b.modality), strings.Compare(a.provider, b.provider), strings.Compare(a.model, b.model),
		strings.Compare(a.region, b.region), compareBYOK(a.byok, b.byok))
}

// compareBYOK puts an entry that is not BYOK before its BYOK twin.
func compareBYOK(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// Errors Validate returns for an entry whose price is not in the shape of its vendor cost.
var (
	// ErrPriceMeters is a price whose meters are not the vendor rates' meters.
	ErrPriceMeters = errors.New("the prices of an entry must have the same meters as its rates")
	// ErrPriceTiers is a price whose tiers are not the vendor rates' tiers.
	ErrPriceTiers = errors.New("the price tiers of an entry must be the same as its rate tiers")
	// ErrRegion is an entry that names no region, or one that is not a region.
	ErrRegion = errors.New("each entry must have a valid region")
)

// Validate checks one entry: an item in a region, an SKU of the right form, rates and prices
// within bounds, and a price with the meters of the vendor rates and a price tier for each of
// their tiers, at the same threshold and with the same meters. A free entry carries no price.
func Validate(entry Entry) error {
	if entry.Modality == "" || entry.Provider == "" || entry.Model == "" {
		return errors.New("each entry must have a modality, a provider and a model")
	}
	switch {
	case entry.Region == "":
		return fmt.Errorf("%w: the entry %q has no region", ErrRegion, name(entry))
	case !ValidRegion(entry.Region):
		return fmt.Errorf("%w: the region %q of the entry %q must start with a-z and have 1 to 32 characters of a-z, 0-9 and -",
			ErrRegion, quote.Value(entry.Region), name(entry))
	}
	if entry.SKU != "" && !ValidSKU(entry.SKU) {
		return fmt.Errorf("the SKU %q of the entry %q must have 1 to %d characters, in groups of a-z and 0-9 with one - between two groups",
			quote.Value(entry.SKU), name(entry), MaxSKULength)
	}
	for _, rates := range [][]Tier{{{Rates: entry.Rates}}, entry.Tiers, {{Rates: entry.Prices}}, entry.PriceTiers} {
		for _, tier := range rates {
			if err := validateRates(entry, tier.Rates); err != nil {
				return err
			}
		}
	}
	if err := validateTiers(entry, entry.Rates, entry.Tiers); err != nil {
		return err
	}
	if err := validateTiers(entry, entry.Prices, entry.PriceTiers); err != nil {
		return err
	}
	if entry.Free {
		if len(entry.Prices) > 0 || len(entry.PriceTiers) > 0 {
			return fmt.Errorf("the free entry %q must not have prices or price_tiers", name(entry))
		}
		return nil
	}
	if !sameMeters(entry.Rates, entry.Prices) {
		return fmt.Errorf("%w: the entry %q has rates for %s and prices for %s", ErrPriceMeters, name(entry),
			meterNames(entry.Rates), meterNames(entry.Prices))
	}
	if len(entry.Tiers) != len(entry.PriceTiers) {
		return fmt.Errorf("%w: the entry %q has %d rate tiers and %d price tiers", ErrPriceTiers, name(entry),
			len(entry.Tiers), len(entry.PriceTiers))
	}
	for i, tier := range entry.Tiers {
		price := entry.PriceTiers[i]
		if price.AboveInputTokens != tier.AboveInputTokens {
			return fmt.Errorf("%w: the entry %q has a rate tier above %d input tokens, and the price tier is above %d input tokens",
				ErrPriceTiers, name(entry), tier.AboveInputTokens, price.AboveInputTokens)
		}
		if !sameMeters(tier.Rates, price.Rates) {
			return fmt.Errorf("%w: above %d input tokens, the entry %q has rates for %s and prices for %s",
				ErrPriceTiers, tier.AboveInputTokens, name(entry), meterNames(tier.Rates), meterNames(price.Rates))
		}
	}
	return nil
}

// validateTiers checks that each tier is above the one before it and rates every meter the
// entry does.
func validateTiers(entry Entry, rates map[Meter]Rate, tiers []Tier) error {
	var above int64
	for _, tier := range tiers {
		if tier.AboveInputTokens <= above {
			return fmt.Errorf("the tier above %d input tokens of the entry %q must be above 0 and above the tier before it",
				tier.AboveInputTokens, name(entry))
		}
		above = tier.AboveInputTokens
		for meter := range rates {
			if _, ok := tier.Rates[meter]; !ok {
				return fmt.Errorf("the tier above %d input tokens of the entry %q has no %s rate or price", tier.AboveInputTokens, name(entry), meter)
			}
		}
	}
	return nil
}

func sameMeters(a, b map[Meter]Rate) bool {
	if len(a) != len(b) {
		return false
	}
	for meter := range a {
		if _, ok := b[meter]; !ok {
			return false
		}
	}
	return true
}

func meterNames(rates map[Meter]Rate) string {
	if len(rates) == 0 {
		return "nothing"
	}
	names := make([]string, 0, len(rates))
	for _, meter := range slices.Sorted(maps.Keys(rates)) {
		names = append(names, string(meter))
	}
	return strings.Join(names, ", ")
}

func validateRates(entry Entry, rates map[Meter]Rate) error {
	for _, meter := range slices.Sorted(maps.Keys(rates)) {
		rate := rates[meter]
		switch {
		case !slices.Contains(meters, meter):
			return fmt.Errorf("the entry %q has a rate or price for the unknown meter %q", name(entry), quote.Value(string(meter)))
		case rate.Per <= 0:
			return fmt.Errorf("the field per of the %s rate or price of the entry %q must be 1 or higher", meter, name(entry))
		case rate.USD < 0 || rate.Increment < 0 || rate.Minimum < 0:
			return fmt.Errorf("the fields usd, increment and minimum of the %s rate or price of the entry %q must be 0 or higher", meter, name(entry))
		case math.IsNaN(rate.USD) || math.IsInf(rate.USD, 0) || rate.USD/float64(rate.Per) > MaxUSDPerUnit:
			return fmt.Errorf("the %s rate or price of the entry %q must be $%d a unit or lower", meter, name(entry), MaxUSDPerUnit)
		}
	}
	return nil
}

// ambiguous reports whether some item could match both conditions with as many pairs.
func ambiguous(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for attribute, value := range a {
		if other, ok := b[attribute]; ok && other != value {
			return false
		}
	}
	return true
}

// unresolvedAmbiguity reports whether two entries with equal condition counts can tie on
// some item without a stricter combined entry (their union) resolving the tie. Duplicate
// when maps are always unresolved.
func unresolvedAmbiguity(a, b map[string]string, whenAt func(int) map[string]string, n int) bool {
	if !ambiguous(a, b) {
		return false
	}
	if maps.Equal(a, b) {
		return true
	}
	union := make(map[string]string, len(a)+len(b))
	maps.Copy(union, a)
	maps.Copy(union, b)
	for k := range n {
		if maps.Equal(whenAt(k), union) {
			return false
		}
	}
	return true
}

// name is the item an entry prices: modality/provider/model, then its region and byok for a
// BYOK entry, as in llm/openai/m (us, byok).
func name(entry Entry) string {
	var qualifiers []string
	if entry.Region != "" {
		qualifiers = append(qualifiers, entry.Region)
	}
	if entry.BYOK {
		qualifiers = append(qualifiers, "byok")
	}
	written := entry.Modality + "/" + entry.Provider + "/" + entry.Model
	if len(qualifiers) > 0 {
		written += " (" + strings.Join(qualifiers, ", ") + ")"
	}
	return written
}

// nameWithWhen is the item an entry prices, its When included.
func nameWithWhen(entry Entry) string {
	if len(entry.When) == 0 {
		return name(entry)
	}
	pairs := make([]string, 0, len(entry.When))
	for _, attribute := range slices.Sorted(maps.Keys(entry.When)) {
		pairs = append(pairs, attribute+"="+entry.When[attribute])
	}
	return name(entry) + " when " + strings.Join(pairs, ",")
}

// match is the item's entry whose conditions all hold in its attributes, with the most of
// them, among the entries of its own region and BYOK state.
func (l *List) match(item Item) (Entry, bool) {
	var found Entry
	ok := false
	for _, entry := range l.entries[keyOf(item)] {
		if !holds(entry.When, item.Attributes) {
			continue
		}
		if !ok || len(entry.When) > len(found.When) {
			found, ok = entry, true
		}
	}
	return found, ok
}

func holds(when, attributes map[string]string) bool {
	for attribute, value := range when {
		if attributes[attribute] != value {
			return false
		}
	}
	return true
}

// Quote prices used at the item's entry. Billable work with no rate costs nothing and is
// logged, at most once per item every ten minutes.
func (l *List) Quote(item Item, used Quantities) Quote {
	entry, ok := l.match(item)
	if !ok {
		entry = Entry{Modality: item.Modality, Provider: item.Provider, Model: item.Model, Region: item.Region, BYOK: item.BYOK}
	}
	quote := entry.quote(used)
	quote.Version = l.versionOf(entry, ok)
	if quote.Unpriced {
		l.warn(item)
	}
	return quote
}

// Quoted resells an amount the vendor quoted outright for the item, such as a number's
// monthly rental, which no price prices: the amount times PriceFactorBps, under the SKU of the
// item's entry when it has one. A BYOK item's vendor bills the customer the amount, so it is
// charged BYOKFeeBps of it and costs the operator nothing.
func (l *List) Quoted(item Item, micros int64) Quote {
	entry, _ := l.match(item)
	bps, base := float64(PriceFactorBps), micros
	if item.BYOK {
		bps, base = BYOKFeeBps, 0
	}
	return Quote{
		CostMicros:     roundHalfUp(float64(micros) * bps / 10_000),
		BaseCostMicros: base,
		SKU:            entry.SKU,
		Version:        QuotedVersion,
		Billable:       micros > 0,
	}
}

// versionOf is what a quote at the entry names as its price: the change that wrote the
// entry, else the list's own version. Work no entry matched, and a local entry with no rate,
// were priced by nothing, so they name nothing.
func (l *List) versionOf(entry Entry, matched bool) string {
	switch {
	case !matched, entry.Local && !entry.priced():
		return ""
	case entry.Version != "":
		return entry.Version
	default:
		return l.version
	}
}

// warn logs an unpriced item unless it was logged within the log's interval. Rows are priced
// from many goroutines, so the time is swapped in rather than read and then written.
func (l *List) warn(item Item) {
	log := l.unpriced
	now := log.now()
	k := keyOf(item)
	for {
		last, seen := log.warned.LoadOrStore(k, now)
		if !seen {
			break
		}
		if now.Sub(last.(time.Time)) < log.every {
			return
		}
		if log.warned.CompareAndSwap(k, last, now) {
			break
		}
	}
	l.logger.Error("billable work has no price", "modality", item.Modality, "provider", item.Provider, "model", item.Model,
		"region", item.Region, "byok", item.BYOK)
}

// Billable reports whether work on the item counts toward spend.
func (l *List) Billable(item Item) bool {
	entry, ok := l.match(item)
	return !ok || entry.Billable()
}

// Entry is a copy of the item's entry: the list's own rates are read by concurrent quotes.
func (l *List) Entry(item Item) (Entry, bool) {
	entry, ok := l.match(item)
	if !ok {
		return Entry{}, false
	}
	return Clone(entry), true
}

// Clone is a copy of the entry that shares nothing with it.
func Clone(entry Entry) Entry {
	entry.When = maps.Clone(entry.When)
	entry.Rates = maps.Clone(entry.Rates)
	entry.Tiers = clonedTiers(entry.Tiers)
	entry.Prices = maps.Clone(entry.Prices)
	entry.PriceTiers = clonedTiers(entry.PriceTiers)
	return entry
}

func clonedTiers(tiers []Tier) []Tier {
	tiers = slices.Clone(tiers)
	for i := range tiers {
		tiers[i].Rates = maps.Clone(tiers[i].Rates)
	}
	return tiers
}

// Entries is a copy of every entry of the list, by modality, provider, model, region, the entry
// that is not BYOK before its twin, and then the fewest conditions.
func (l *List) Entries() []Entry {
	var entries []Entry
	for _, item := range l.entries {
		for _, entry := range item {
			entries = append(entries, Clone(entry))
		}
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		return cmp.Or(compareKeys(keyOfEntry(a), keyOfEntry(b)), cmp.Compare(len(a.When), len(b.When)),
			strings.Compare(fmt.Sprint(a.When), fmt.Sprint(b.When)))
	})
	return entries
}

// Unpriced is the items that are billable and have no price: what a deployment should
// price, or mark free or local.
//
// An item with no attributes stands for all of its work, whatever conditions it runs under: it
// is priced by the entry with none when there is one, else by any of its entries, so an item
// priced only per class or per country is not listed as unpriced.
func (l *List) Unpriced(items []Item) []Item {
	var unpriced []Item
	for _, item := range items {
		if !l.Covers(item) {
			unpriced = append(unpriced, item)
		}
	}
	return unpriced
}

// Covers reports whether the list prices the item's work, or marks it free or local.
func (l *List) Covers(item Item) bool {
	entries := l.entries[keyOf(item)]
	if len(item.Attributes) == 0 && !slices.ContainsFunc(entries, func(entry Entry) bool { return len(entry.When) == 0 }) {
		return slices.ContainsFunc(entries, Entry.settled)
	}
	entry, ok := l.match(item)
	return ok && entry.settled()
}

// settled reports whether work at the entry is priced, or is neither billed nor unpriced.
func (e Entry) settled() bool {
	return e.priced() || !e.Billable()
}
