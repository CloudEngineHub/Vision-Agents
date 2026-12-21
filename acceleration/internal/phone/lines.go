package phone

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// lineCallTemplate names the call a leg arriving on a number's rule lands in: the one the
// vendor named in the call id header, or, for a caller with none, a fresh call of their own.
// Stream refuses the leg when the template is written as {{#if}}…{{else}}{{uuid}}{{/if}}.
const lineCallTemplate = "{{x_stream_call_id}}{{#unless x_stream_call_id}}{{uuid}}{{/unless}}"

// callTemplate returns the rule template that takes the call id from header. Stream writes a
// header name in a template in lower case, with "_" for "-". An empty header gives lineCallTemplate.
func callTemplate(header string) string {
	if header == "" {
		return lineCallTemplate
	}
	name := strings.ReplaceAll(strings.ToLower(header), "-", "_")
	return "{{" + name + "}}{{#unless " + name + "}}{{uuid}}{{/unless}}"
}

// newCallIDHeader returns a random header name. A carrier that holds the line's password cannot
// guess it, so it cannot choose which call its leg joins.
func newCallIDHeader() string {
	return "X-Line-" + rand.Text()
}

// trunkCapacity is how many numbers Stream lets one trunk have.
const trunkCapacity = 50

// errLinedElsewhere is line's error for a number on a trunk in another app.
var errLinedElsewhere = errors.New("lined in another app")

// errRoutedElsewhere is line's error for a number whose stored rule or trunk Stream no longer
// has while another rule or trunk there still routes it, made by hand or by another router
// on the app. A second one of ours would take its calls from whoever made that one.
var errRoutedElsewhere = errors.New("its rule or trunk is gone at Stream, and Stream routes it through another one")

// errTrunkLost is adopt's error for a number whose own trunk Stream no longer has.
var errTrunkLost = errors.New("its trunk is gone at Stream")

// errTrunkChanged is adopt's error for a number whose rule Stream no longer has and whose own
// trunk there no longer lists it. Whoever took it off may have put other numbers on it.
var errTrunkChanged = errors.New("its rule is gone at Stream, and its trunk there no longer lists it")

// TrunkLine is the trunk and rule a number's calls reach Stream through.
type TrunkLine struct {
	TrunkID string
	RouteID string
	// Bridge is the trunk's address for the number, with its password opened.
	Bridge Bridge
}

// LogValue logs the bridge without its password, as Bridge.LogValue does.
func (l TrunkLine) LogValue() slog.Value {
	return slog.GroupValue(slog.String("trunk", l.TrunkID), slog.String("route", l.RouteID), slog.Any("bridge", l.Bridge))
}

// line puts a held number on a trunk it shares with the customer's other numbers of the
// vendor in the app, with a rule of its own, and answers it. A number already on one is
// answered as it is. A failure leaves Stream as it found it and stores nothing, save the call id
// header of a group of own-trunk numbers, whose rules a later line finishes updating.
func (s *Service) line(ctx context.Context, stream *Stream, pin int64, held store.PhoneNumber, attaching bool) (TrunkLine, error) {
	var line TrunkLine
	err := s.pastForgottenLines(ctx, stream, pin, held.E164, func() (err error) {
		line, err = s.lineOnce(ctx, stream, pin, held, attaching)
		return err
	})
	return line, err
}

// lineOnce is line as Stream's trunks stand.
func (s *Service) lineOnce(ctx context.Context, stream *Stream, pin int64, held store.PhoneNumber, attaching bool) (TrunkLine, error) {
	if s.sealer == nil {
		return TrunkLine{}, stack.Wrap(ErrNoSealer)
	}
	group := store.TrunkGroup{CustomerID: held.CustomerID, StreamAppPK: pin, Vendor: held.Vendor}
	// The header is stored before any rule reads it, so a hide that fails partway is finished by
	// the next line, instead of leaving rules on a header nothing stores.
	if held.Vendor == SIPTrunkVendor {
		if err := s.storeCallIDHeaders(ctx, group, attaching); err != nil {
			return TrunkLine{}, err
		}
	}

	var line TrunkLine
	var joined *joining
	err := s.inTrunkGroup(ctx, group, func(ctx context.Context, tx *store.TrunkGroupTx) error {
		// Read again under the lock: a concurrent line() for the same number may have just
		// put it on a trunk, and joining again would list it twice.
		held, err := tx.Number(held.E164)
		if err != nil {
			return err
		}
		// Lined in another app since the caller read it: joining here would point its row
		// away from the trunk the vendor still sends its callers to.
		if held.StreamTrunkID != "" && held.StreamAppPK != pin {
			return stack.Wrap(fmt.Errorf("phone: line %s: %w", held.E164, errLinedElsewhere))
		}
		trunks, err := tx.Trunks()
		if err != nil {
			return err
		}
		// Once a number of the group is attached, its carrier holds the line's password, so no rule
		// may let the sender name the call. A group never attached keeps X-Stream-Call-Id, which an
		// older router sends.
		hide := held.Vendor == SIPTrunkVendor &&
			(attaching || slices.ContainsFunc(trunks, func(t store.StreamTrunk) bool { return t.CallIDHeader != "" }))
		if hide {
			if err := s.hideCallIDHeaders(ctx, stream, tx, trunks); err != nil {
				return err
			}
		}
		joined = &joining{e164: held.E164}
		if held.StreamTrunkID != "" {
			i := slices.IndexFunc(trunks, func(t store.StreamTrunk) bool { return t.ID == held.StreamTrunkID })
			if i < 0 {
				// Left on a shared trunk forgetLostTrunk dropped, or on a trunk of its own
				// whose credentials were never kept.
				rules, others, holds, err := stream.answering(ctx, held.E164, held.StreamTrunkID)
				if err != nil {
					return err
				}
				if holds {
					return stack.Wrap(fmt.Errorf("phone: line %s: %w", held.E164, store.ErrNoStoredBridge))
				}
				if len(rules) > 0 || len(others) > 0 {
					return s.routedElsewhere(held, rules, others)
				}
				line, err = s.join(ctx, stream, tx, trunks, held, joined, hide)
				return err
			}
			if !trunks[i].Own {
				trunk, password, err := s.repairPassword(ctx, stream, tx, trunks[i], held.Vendor)
				if !notFound(err) && !errors.Is(err, errNoSIPTrunk) {
					if err != nil {
						return err
					}
					line, err = s.lineWith(ctx, trunk, password, held.E164, held.StreamRouteID)
					return err
				}
				// Stream no longer has the trunk, so the number goes on another one, as a join does.
				if err := s.forgetLostTrunk(ctx, stream, tx, held, trunks[i].ID, err); err != nil {
					return err
				}
				trunks = slices.Delete(slices.Clone(trunks), i, i+1)
			} else {
				line, err = s.adopt(ctx, stream, tx, held, trunks[i], joined)
				if !errors.Is(err, errTrunkLost) {
					return err
				}
				// Nothing at Stream answers the number any more, so it joins as a new one would.
				if err := tx.DeleteTrunk(trunks[i].ID); err != nil {
					return err
				}
				trunks = slices.Delete(slices.Clone(trunks), i, i+1)
			}
		}
		line, err = s.join(ctx, stream, tx, trunks, held, joined, hide)
		return err
	})
	if err != nil {
		if joined != nil {
			// The join may have failed because ctx was cancelled; the undo still has to run.
			s.leave(context.WithoutCancel(ctx), stream, group, joined)
		}
		return TrunkLine{}, err
	}
	return line, nil
}

// joining is what join changed at Stream for a number, for leave to undo.
type joining struct {
	e164    string
	trunkID string
	routeID string
}

// join puts a number on the group's emptiest trunk with room, or a new one, and makes it a
// rule of its own.
func (s *Service) join(ctx context.Context, stream *Stream, tx *store.TrunkGroupTx, trunks []store.StreamTrunk, held store.PhoneNumber, joined *joining, hide bool) (TrunkLine, error) {
	allowedIPs, err := s.allowlistFor(held.Vendor)
	if err != nil {
		return TrunkLine{}, err
	}
	name := sharedTrunkName(held.Vendor, held.CustomerID)

	var trunk store.StreamTrunk
	var password string
	for joined.trunkID == "" {
		roomiest := -1
		for i, candidate := range trunks {
			if !candidate.Own && len(candidate.Numbers) < trunkCapacity && (roomiest < 0 || len(candidate.Numbers) < len(trunks[roomiest].Numbers)) {
				roomiest = i
			}
		}
		if roomiest < 0 {
			break
		}
		trunk = trunks[roomiest]
		if password, err = s.trunkPassword(ctx, trunk); err != nil {
			return TrunkLine{}, err
		}
		// Send a new password in the update below when the trunk has none, as repairPassword does.
		var fresh string
		if password == "" && sendsPassword(s.registry, held.Vendor) {
			fresh = rand.Text()
		}
		// The join saves the trunk below, so a reseal goes into that save rather than a write of its own.
		if sealed, ok := s.resealTrunkPassword(ctx, trunk.CustomerID, trunk.ID, password, trunk.BridgePasswordKEKVersion,
			trunk.BridgePasswordDataKeyVersion, trunkAAD(trunk.CustomerID, trunk.ID)); ok {
			trunk.BridgePasswordSealed, trunk.BridgePasswordKEKVersion = sealed.Blob, 0
			trunk.BridgePasswordDataKeyVersion = sealed.DataKeyVersion
		}
		trunk.Numbers = append(slices.Clone(trunk.Numbers), held.E164)
		kept, err := s.keptAddresses(ctx, stream, held.Vendor, trunk.ID)
		if err == nil {
			err = stream.UpdateTrunk(ctx, trunk.ID, Trunk{Name: name, Numbers: trunk.Numbers, AllowedIPs: kept, Password: fresh})
		}
		if err == nil && fresh != "" {
			if trunk, err = s.withPassword(ctx, trunk, fresh); err != nil {
				return TrunkLine{}, err
			}
			password = fresh
			s.logger.InfoContext(ctx, "gave a trunk stored with no password a new one", "app_id", trunk.CustomerID, "trunk", trunk.ID)
		}
		switch {
		case notFound(err) || errors.Is(err, errNoSIPTrunk):
			if err := s.forgetLostTrunk(ctx, stream, tx, held, trunk.ID, err); err != nil {
				return TrunkLine{}, err
			}
			// The next roomiest takes the number, or a new trunk when none has room.
			trunks = slices.Delete(slices.Clone(trunks), roomiest, roomiest+1)
		case err != nil:
			return TrunkLine{}, err
		default:
			joined.trunkID = trunk.ID
		}
	}
	if joined.trunkID == "" {
		id, bridge, err := stream.CreateTrunk(ctx, Trunk{
			Name: name, Numbers: []string{held.E164}, AllowedIPs: allowedIPs,
			AddressOnly: !sendsPassword(s.registry, held.Vendor),
		})
		if err != nil {
			return TrunkLine{}, err
		}
		joined.trunkID = id
		var header string
		if hide {
			header = newCallIDHeader()
		}
		sealed, err := s.sealTrunkPassword(ctx, held.CustomerID, id, bridge.Password, trunkAAD(held.CustomerID, id))
		if err != nil {
			return TrunkLine{}, stack.Wrap(fmt.Errorf("phone: seal the password of trunk %s: %w", id, err))
		}
		password = bridge.Password
		trunk = store.StreamTrunk{
			ID: id, Numbers: []string{held.E164}, BridgeURI: bridge.URI, BridgeUsername: bridge.Username,
			BridgePasswordSealed: sealed.Blob, BridgePasswordKEKVersion: sealed.KEKVersion,
			BridgePasswordDataKeyVersion: sealed.DataKeyVersion, CallIDHeader: header,
		}
	}

	routeID, err := stream.CreateRoute(ctx, Route{
		Name:          "phone-" + held.E164,
		TrunkIDs:      []string{trunk.ID},
		CalledNumbers: []string{held.E164},
		CallID:        callTemplate(trunk.CallIDHeader),
		CallType:      defaultCallType,
		Custom:        map[string]string{NumberKey: held.E164},
	})
	if err != nil {
		return TrunkLine{}, err
	}
	joined.routeID = routeID

	bridge, err := Bridge{URI: trunk.BridgeURI, Username: trunk.BridgeUsername, Password: password,
		CallIDHeader: trunk.CallIDHeader}.WithNumber(held.E164)
	if err != nil {
		return TrunkLine{}, err
	}
	if err := tx.UpsertTrunk(trunk); err != nil {
		return TrunkLine{}, err
	}
	if err := tx.SetLine(held.E164, trunk.ID, routeID); err != nil {
		return TrunkLine{}, err
	}
	if trunk.CallIDHeader != "" {
		if err := tx.SetHiddenRoute(held.E164, routeID); err != nil {
			return TrunkLine{}, err
		}
	}
	return TrunkLine{TrunkID: trunk.ID, RouteID: routeID, Bridge: bridge}, nil
}

// storeCallIDHeaders gives each shared trunk of a group of own-trunk numbers a random call id
// header, when the group is being attached or one of its trunks already has one.
func (s *Service) storeCallIDHeaders(ctx context.Context, group store.TrunkGroup, attaching bool) error {
	return s.inTrunkGroup(ctx, group, func(_ context.Context, tx *store.TrunkGroupTx) error {
		trunks, err := tx.Trunks()
		if err != nil {
			return err
		}
		if !attaching && !slices.ContainsFunc(trunks, func(t store.StreamTrunk) bool { return t.CallIDHeader != "" }) {
			return nil
		}
		for _, trunk := range trunks {
			if trunk.CallIDHeader != "" || trunk.Own {
				continue
			}
			trunk.CallIDHeader = newCallIDHeader()
			if err := tx.UpsertTrunk(trunk); err != nil {
				return err
			}
		}
		return nil
	})
}

// errHeaderlessTrunk is hideCallIDHeaders' error for a shared trunk of a hidden group that has no
// call id header.
var errHeaderlessTrunk = errors.New("a shared trunk of the group has no call id header")

// hideCallIDHeaders updates every rule of the group that is not recorded as reading its trunk's
// call id header, such as one an older router made. A missing rule is skipped: nothing in a line
// makes it again.
func (s *Service) hideCallIDHeaders(ctx context.Context, stream *Stream, tx *store.TrunkGroupTx, trunks []store.StreamTrunk) error {
	headers := make(map[string]string, len(trunks))
	for _, trunk := range trunks {
		if trunk.Own {
			continue
		}
		// A trunk made since storeCallIDHeaders ran has no header: an older router made it, or a
		// call out of another number of the group made the group's first trunk while this attach
		// ran. Storing one here, beside the rule updates, would roll back with them, so the line
		// fails and the next line stores it first.
		if trunk.CallIDHeader == "" {
			return stack.Wrap(fmt.Errorf("phone: trunk %s has no call id header yet: %w", trunk.ID, errHeaderlessTrunk))
		}
		headers[trunk.ID] = trunk.CallIDHeader
	}
	open, err := tx.OpenRules()
	if err != nil {
		return err
	}
	for _, number := range open {
		header, shared := headers[number.StreamTrunkID]
		if !shared {
			continue
		}
		err := stream.UpdateRoute(ctx, number.StreamRouteID, Route{
			Name:          "phone-" + number.E164,
			TrunkIDs:      []string{number.StreamTrunkID},
			CalledNumbers: []string{number.E164},
			CallID:        callTemplate(header),
			CallType:      cmp.Or(number.StreamCallType, defaultCallType),
			Custom:        map[string]string{NumberKey: number.E164},
		})
		if notFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := tx.SetHiddenRoute(number.E164, number.StreamRouteID); err != nil {
			return err
		}
	}
	return nil
}

// forgetLostTrunk drops the row of a shared trunk Stream no longer has, so the number
// joining goes on another trunk and each number left on the row, no longer finding it, lines
// again on its next call. The number must not be routed at Stream some other way. A trunk
// Stream still lists answered the update with lost, which is returned and drops nothing.
func (s *Service) forgetLostTrunk(ctx context.Context, stream *Stream, tx *store.TrunkGroupTx, held store.PhoneNumber, trunkID string, lost error) error {
	rules, trunks, holds, err := stream.answering(ctx, held.E164, trunkID)
	if err != nil {
		return err
	}
	if holds {
		return lost
	}
	if len(rules) > 0 || len(trunks) > 0 {
		return s.routedElsewhere(held, rules, trunks)
	}
	return tx.DeleteTrunk(trunkID)
}

// routedElsewhere is errRoutedElsewhere for the number, with what Stream routes it through
// logged: the answer to the client does not name another's rule or trunk.
func (s *Service) routedElsewhere(held store.PhoneNumber, rules, trunks []string) error {
	s.logger.Warn("a number's line is gone at Stream and another routes it", "number", held.E164,
		"stored_trunk", held.StreamTrunkID, "stored_route", held.StreamRouteID, "rules", rules, "trunks", trunks)
	return stack.Wrap(fmt.Errorf("phone: line %s: %w", held.E164, errRoutedElsewhere))
}

// leave undoes a join that failed. Its transaction rolled back, so the stored trunk, read
// again under the group's lock, is what Stream should have: without the number, or not
// there at all for a trunk the join made. Best-effort: a failure is logged, never returned,
// so it cannot mask the join's own.
func (s *Service) leave(ctx context.Context, stream *Stream, group store.TrunkGroup, joined *joining) {
	if joined.routeID != "" {
		if err := stream.DeleteRoute(ctx, joined.routeID); err != nil {
			s.logger.Error("could not delete a routing rule", "why", "rolling back a failed line",
				"route", joined.routeID, "error", err)
		}
	}
	if joined.trunkID == "" {
		return
	}
	err := s.inTrunkGroup(ctx, group, func(ctx context.Context, tx *store.TrunkGroupTx) error {
		trunks, err := tx.Trunks()
		if err != nil {
			return err
		}
		i := slices.IndexFunc(trunks, func(t store.StreamTrunk) bool { return t.ID == joined.trunkID })
		if i < 0 {
			return stream.deleteTrunkWithRules(ctx, joined.trunkID, joined.e164)
		}
		kept, err := s.keptAddresses(ctx, stream, group.Vendor, joined.trunkID)
		if err != nil {
			return err
		}
		return stream.UpdateTrunk(ctx, joined.trunkID, Trunk{
			Name: sharedTrunkName(group.Vendor, group.CustomerID), Numbers: trunks[i].Numbers, AllowedIPs: kept,
		})
	})
	if err != nil {
		s.logger.Error("could not take a number back off a trunk", "why", "rolling back a failed line",
			"trunk", joined.trunkID, "error", err)
	}
}

// adopt takes a number attached on a trunk of its own (StreamTrunk.Own) into the group as it
// is: its trunk becomes one the customer's next numbers can join, and its rule reads the call
// id header. A rule Stream no longer has is made again; a trunk it no longer has is
// errTrunkLost, and one that no longer lists the number errTrunkChanged.
func (s *Service) adopt(ctx context.Context, stream *Stream, tx *store.TrunkGroupTx, held store.PhoneNumber, own store.StreamTrunk, joined *joining) (TrunkLine, error) {
	if len(own.BridgePasswordSealed) == 0 {
		return TrunkLine{}, stack.Wrap(fmt.Errorf("phone: adopt the trunk of %s: %w", held.E164, store.ErrNoStoredBridge))
	}
	password, err := s.openTrunkPassword(ctx, held.CustomerID, own.ID, own.BridgePasswordSealed, own.BridgePasswordKEKVersion,
		own.BridgePasswordDataKeyVersion, bridgeAAD(held.CustomerID, held.E164))
	if err != nil {
		return TrunkLine{}, stack.Wrap(fmt.Errorf("phone: open the trunk password of %s: %w", held.E164, err))
	}
	sealed, err := s.sealTrunkPassword(ctx, held.CustomerID, held.StreamTrunkID, password,
		trunkAAD(held.CustomerID, held.StreamTrunkID))
	if err != nil {
		return TrunkLine{}, stack.Wrap(fmt.Errorf("phone: seal the password of trunk %s: %w", held.StreamTrunkID, err))
	}

	// An update resends every field, so the rule is given again all it was made with.
	route := Route{
		Name:          "phone-" + held.E164,
		TrunkIDs:      []string{held.StreamTrunkID},
		CalledNumbers: []string{held.E164},
		CallID:        lineCallTemplate,
		CallType:      cmp.Or(held.StreamCallType, defaultCallType),
		Custom:        map[string]string{NumberKey: held.E164},
	}
	routeID := held.StreamRouteID
	err = stream.UpdateRoute(ctx, routeID, route)
	if notFound(err) {
		routeID, err = s.routeAgain(ctx, stream, tx, held, route, joined)
	}
	if err != nil {
		return TrunkLine{}, err
	}
	trunk := store.StreamTrunk{
		ID: held.StreamTrunkID, CustomerID: held.CustomerID, Numbers: own.Numbers,
		BridgeURI: own.BridgeURI, BridgeUsername: own.BridgeUsername,
		BridgePasswordSealed: sealed.Blob, BridgePasswordKEKVersion: sealed.KEKVersion,
		BridgePasswordDataKeyVersion: sealed.DataKeyVersion,
	}
	if err := tx.UpsertTrunk(trunk); err != nil {
		return TrunkLine{}, err
	}
	// A trunk of its own can hold the empty password the router once took from Stream's answer.
	// The trunk is shared now, so repairPassword gives it a new password.
	if password == "" {
		_, password, err = s.repairPassword(ctx, stream, tx, trunk, held.Vendor)
		if notFound(err) || errors.Is(err, errNoSIPTrunk) {
			return TrunkLine{}, stack.Wrap(fmt.Errorf("phone: line %s: %w", held.E164, errTrunkLost))
		}
		if err != nil {
			return TrunkLine{}, err
		}
	}
	bridge, err := Bridge{URI: own.BridgeURI, Username: own.BridgeUsername, Password: password}.WithNumber(held.E164)
	if err != nil {
		return TrunkLine{}, err
	}
	return TrunkLine{TrunkID: held.StreamTrunkID, RouteID: routeID, Bridge: bridge}, nil
}

// routeAgain makes the rule of a number on a trunk of its own again, Stream having lost the
// stored one, and records it in place of that one.
func (s *Service) routeAgain(ctx context.Context, stream *Stream, tx *store.TrunkGroupTx, held store.PhoneNumber, route Route, joined *joining) (string, error) {
	rules, trunks, holds, err := stream.answering(ctx, held.E164, held.StreamTrunkID)
	if err != nil {
		return "", err
	}
	listsIt := slices.Contains(trunks, held.StreamTrunkID)
	others := slices.DeleteFunc(trunks, func(id string) bool { return id == held.StreamTrunkID })
	if len(rules) > 0 || len(others) > 0 {
		return "", s.routedElsewhere(held, rules, others)
	}
	if !holds {
		return "", stack.Wrap(fmt.Errorf("phone: line %s: %w", held.E164, errTrunkLost))
	}
	if !listsIt {
		return "", stack.Wrap(fmt.Errorf("phone: line %s: %w", held.E164, errTrunkChanged))
	}
	routeID, err := stream.CreateRoute(ctx, route)
	if err != nil {
		return "", err
	}
	joined.routeID = routeID
	if err := tx.SetLine(held.E164, held.StreamTrunkID, routeID); err != nil {
		return "", err
	}
	return routeID, nil
}

// keptAddresses is the addresses an update of an existing trunk sends, which Stream takes
// whole: a vendor that cannot send a password gets its declared ones, as on the trunk's
// making, and one that can keeps the ones the trunk has at Stream now. Only a new trunk and
// MoveToCallHook give a password vendor's trunk its declared ones.
func (s *Service) keptAddresses(ctx context.Context, stream *Stream, vendor, trunkID string) ([]string, error) {
	if !sendsPassword(s.registry, vendor) {
		return s.allowlistFor(vendor)
	}
	trunk, err := stream.trunk(ctx, trunkID)
	if err != nil {
		return nil, err
	}
	return trunk.AllowedIPs, nil
}

// inTrunkGroup is store.StreamTrunks.InGroup behind a lock of this process's own. A caller waiting
// on the database's lock holds a pooled connection, so a burst of calls for one group, a
// campaign starting, would otherwise take every connection and leave none for the rest of
// the router.
func (s *Service) inTrunkGroup(ctx context.Context, group store.TrunkGroup, fn func(ctx context.Context, tx *store.TrunkGroupTx) error) error {
	unlock, err := s.groups.lock(ctx, group)
	if err != nil {
		return err
	}
	defer unlock()
	return s.store.StreamTrunks.InGroup(ctx, group, fn)
}

// groupLocks are the trunk groups this process is working on, one waiter at a time each.
type groupLocks struct {
	mu   sync.Mutex
	held map[store.TrunkGroup]*groupLock
}

type groupLock struct {
	// turn holds a value while someone has the group.
	turn  chan struct{}
	users int
}

// lock waits for the group, or for ctx to end.
func (g *groupLocks) lock(ctx context.Context, group store.TrunkGroup) (func(), error) {
	g.mu.Lock()
	if g.held == nil {
		g.held = map[store.TrunkGroup]*groupLock{}
	}
	l, ok := g.held[group]
	if !ok {
		l = &groupLock{turn: make(chan struct{}, 1)}
		g.held[group] = l
	}
	l.users++
	g.mu.Unlock()

	done := func() {
		g.mu.Lock()
		if l.users--; l.users == 0 {
			delete(g.held, group)
		}
		g.mu.Unlock()
	}
	select {
	case l.turn <- struct{}{}:
		return func() { <-l.turn; done() }, nil
	case <-ctx.Done():
		done()
		return nil, stack.Wrap(fmt.Errorf("phone: wait for trunk group: %w", ctx.Err()))
	}
}

// lineOn is the line of a number already on one of the group's trunks.
func (s *Service) lineOn(ctx context.Context, trunk store.StreamTrunk, e164, routeID string) (TrunkLine, error) {
	password, err := s.trunkPassword(ctx, trunk)
	if err != nil {
		return TrunkLine{}, err
	}
	return s.lineWith(ctx, trunk, password, e164, routeID)
}

// lineWith is lineOn for a caller that has already decrypted the trunk's password.
func (s *Service) lineWith(ctx context.Context, trunk store.StreamTrunk, password, e164, routeID string) (TrunkLine, error) {
	s.resealStoredTrunkPassword(ctx, trunk.CustomerID, trunk.ID, password, trunk.BridgePasswordSealed,
		trunk.BridgePasswordKEKVersion, trunk.BridgePasswordDataKeyVersion, trunkAAD(trunk.CustomerID, trunk.ID))
	bridge, err := Bridge{URI: trunk.BridgeURI, Username: trunk.BridgeUsername, Password: password,
		CallIDHeader: trunk.CallIDHeader}.WithNumber(e164)
	if err != nil {
		return TrunkLine{}, err
	}
	return TrunkLine{TrunkID: trunk.ID, RouteID: routeID, Bridge: bridge}, nil
}

// repairPassword sets a new password, at Stream and in the row, on a shared trunk stored with none.
// Without it Stream challenges every call on the trunk and the vendor has no password to answer.
func (s *Service) repairPassword(ctx context.Context, stream *Stream, tx *store.TrunkGroupTx, trunk store.StreamTrunk, vendor string) (store.StreamTrunk, string, error) {
	password, err := s.trunkPassword(ctx, trunk)
	if err != nil || password != "" || !sendsPassword(s.registry, vendor) {
		return trunk, password, err
	}
	password = rand.Text()
	trunk, err = s.withPassword(ctx, trunk, password)
	if err != nil {
		return store.StreamTrunk{}, "", err
	}
	// Saved before Stream is told, so a failed update rolls the row back with the transaction.
	if err := tx.UpsertTrunk(trunk); err != nil {
		return store.StreamTrunk{}, "", err
	}
	kept, err := s.keptAddresses(ctx, stream, vendor, trunk.ID)
	if err != nil {
		return store.StreamTrunk{}, "", err
	}
	err = stream.UpdateTrunk(ctx, trunk.ID, Trunk{
		Name: sharedTrunkName(vendor, trunk.CustomerID), Numbers: trunk.Numbers, AllowedIPs: kept, Password: password,
	})
	if err != nil {
		return store.StreamTrunk{}, "", err
	}
	s.logger.InfoContext(ctx, "gave a trunk stored with no password a new one", "app_id", trunk.CustomerID, "trunk", trunk.ID)
	return trunk, password, nil
}

// withPassword returns the trunk with password encrypted into its stored password fields.
func (s *Service) withPassword(ctx context.Context, trunk store.StreamTrunk, password string) (store.StreamTrunk, error) {
	sealed, err := s.sealTrunkPassword(ctx, trunk.CustomerID, trunk.ID, password, trunkAAD(trunk.CustomerID, trunk.ID))
	if err != nil {
		return store.StreamTrunk{}, stack.Wrap(fmt.Errorf("phone: seal the password of trunk %s: %w", trunk.ID, err))
	}
	trunk.BridgePasswordSealed, trunk.BridgePasswordKEKVersion = sealed.Blob, sealed.KEKVersion
	trunk.BridgePasswordDataKeyVersion = sealed.DataKeyVersion
	return trunk, nil
}

// trunkPassword opens a shared trunk's password.
func (s *Service) trunkPassword(ctx context.Context, trunk store.StreamTrunk) (string, error) {
	password, err := s.openTrunkPassword(ctx, trunk.CustomerID, trunk.ID, trunk.BridgePasswordSealed,
		trunk.BridgePasswordKEKVersion, trunk.BridgePasswordDataKeyVersion, trunkAAD(trunk.CustomerID, trunk.ID))
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("phone: open the password of trunk %s: %w", trunk.ID, err))
	}
	return password, nil
}

// sharedTrunkName is the name at Stream of a customer's trunk for a vendor's numbers.
func sharedTrunkName(vendor, customerID string) string {
	return "phone-" + vendor + "-" + customerID
}

// trunkAAD binds a shared trunk's sealed password to the customer and the trunk, so the
// ciphertext does not open on another row.
func trunkAAD(customerID, trunkID string) []byte {
	return []byte("stream_trunks/" + customerID + "/" + trunkID)
}
