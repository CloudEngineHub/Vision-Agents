package phone

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Move is what MoveToCallHook did, or would do, with one number.
type Move string

const (
	// Moved is a number now pointed at the router's call webhook.
	Moved Move = "moved"
	// WouldMove is a number a run with Apply points at the router's call webhook.
	WouldMove Move = "would move"
	// AlreadyMoved is a number already pointed at the router's call webhook, left as it is.
	AlreadyMoved Move = "already moved"
	// NoStoredBridge is a number whose trunk credentials were not kept, left as it is: the
	// webhook would hang up its calls. Detaching and attaching it again keeps them.
	NoStoredBridge Move = "no stored bridge, needs a re-attach"
)

// Allowlist is what MoveToCallHook did, or would do, with the addresses of a number's trunk.
type Allowlist string

const (
	// AllowlistSet is a trunk that now takes calls from the vendor's declared addresses only.
	AllowlistSet Allowlist = "allowlist set"
	// WouldSetAllowlist is a trunk a run with Apply gives the vendor's declared addresses.
	WouldSetAllowlist Allowlist = "would set allowlist"
	// AllowlistAlreadySet is a trunk that has exactly the vendor's declared addresses, left as it is.
	AllowlistAlreadySet Allowlist = "allowlist already set"
)

// MovedNumber is one number MoveToCallHook went through.
type MovedNumber struct {
	E164 string
	// App is the Stream app the number is lined in. Zero is the deployment's own.
	App  int64
	Move Move
	// Allowlist is what was done with its trunk's addresses, empty for a number left as it is.
	Allowlist Allowlist
}

// CallHookMove picks the numbers MoveToCallHook points at the router's call webhook.
type CallHookMove struct {
	Vendor string
	// App, when set, keeps the numbers made in that Stream app. Zero is the deployment's own.
	App *int64
	// E164, when set, keeps that one number.
	E164 string
	// Apply writes at the vendor and at Stream. Without it nothing is written at either, and
	// each number is reported with what a run with it would do.
	Apply bool
}

// callHookMovePage is how many numbers MoveToCallHook reads from the store at a time.
const callHookMovePage = 100

// MoveToCallHook points the attached numbers of a vendor whose numbers ask the router's call
// webhook (CallHooked) at that webhook, as Attach does for a number it attaches, gives the
// trunk each is on the vendor's declared signalling addresses, as a trunk made now has, and
// reports each number as it goes. It refuses before anything is read at the vendor when the
// router could not answer the webhook. Running it again moves nothing already moved. It stops at the
// first number it could not read, move or set.
func (s *Service) MoveToCallHook(ctx context.Context, move CallHookMove, report func(MovedNumber)) error {
	if s.store == nil {
		return stack.Wrap(errors.New("phone: moving numbers needs a database to know which are attached"))
	}
	if s.sealer == nil {
		return stack.Wrap(fmt.Errorf("phone: %s numbers are answered with their stored trunk: %w", move.Vendor, ErrNoSealer))
	}
	provider, err := s.registry.Open(move.Vendor)
	if err != nil {
		return stack.Wrap(err)
	}
	hooked, ok := provider.(CallHooked)
	if !ok {
		return stack.Wrap(Invalid(fmt.Errorf("phone: %s numbers do not ask a webhook of the router's", move.Vendor)))
	}
	if err := hooked.CallHookReady(s.callbackURL); err != nil {
		return err
	}

	filter := store.AttachedFilter{Vendor: move.Vendor, App: move.App, E164: move.E164, Limit: callHookMovePage}
	for {
		numbers, err := s.store.PhoneNumbers.Attached(ctx, filter)
		if err != nil {
			return err
		}
		for _, number := range numbers {
			moved, err := s.moveToCallHook(ctx, provider, hooked, number, move.Apply)
			var allowed Allowlist
			if err == nil && moved != NoStoredBridge {
				allowed, err = s.allowTrunk(ctx, number, move.Apply)
			}
			if err != nil {
				return fmt.Errorf("phone: move %s: %w", number.E164, err)
			}
			report(MovedNumber{E164: number.E164, App: number.StreamAppPK, Move: moved, Allowlist: allowed})
		}
		if len(numbers) < filter.Limit {
			return nil
		}
		filter.After = numbers[len(numbers)-1].ID
	}
}

// moveToCallHook points one attached number at the router's call webhook, unless it is there
// already, or its trunk was not kept for the webhook to answer with, or apply is false.
func (s *Service) moveToCallHook(ctx context.Context, provider Provider, hooked CallHooked, number store.PhoneNumber,
	apply bool) (Move, error) {
	stored, err := s.store.PhoneNumbers.AttachedBridge(ctx, number.Vendor, number.E164)
	if errors.Is(err, store.ErrNoStoredBridge) {
		return NoStoredBridge, nil
	}
	if err != nil {
		return "", err
	}
	// Opened here as the webhook opens it, so a number is not moved to answer calls with a
	// password that does not open. Only a run with apply moves the password to the app's data
	// key, since a dry run must leave every row as it found it.
	bridge, err := s.openBridge(ctx, stored, number.E164, apply)
	if err != nil {
		return "", err
	}
	on, err := hooked.OnCallHook(ctx, number.E164, s.callbackURL)
	if err != nil {
		return "", err
	}
	if on {
		return AlreadyMoved, nil
	}
	if !apply {
		return WouldMove, nil
	}
	err = provider.ConfigureInbound(ctx, Inbound{E164: number.E164, Bridge: bridge, PublicURL: s.callbackURL})
	if err != nil {
		return "", stack.Wrap(err)
	}
	return Moved, nil
}

// repointAttached points a number that is attached already at the router's call webhook, as
// moveToCallHook does, unless the number asks that webhook on the public URL. Such a number
// stays there: a router of the release before checks Twilio's signature over the public URL only,
// so a rollback would refuse its calls. Only `router phone move-twilio` moves it to this region.
// A public URL the router could not give Twilio (not https) holds no number.
func (s *Service) repointAttached(ctx context.Context, provider Provider, hooked CallHooked, number store.PhoneNumber) error {
	if s.callbackURL != s.publicURL && hooked.CallHookReady(s.publicURL) == nil {
		on, err := hooked.OnCallHook(ctx, number.E164, s.publicURL)
		if err != nil || on {
			return err
		}
	}
	_, err := s.moveToCallHook(ctx, provider, hooked, number, true)
	return err
}

// allowTrunk gives the trunk an attached number is on exactly the vendor's declared signalling
// addresses, keeping its name, numbers and password, unless it has them already or apply is
// false. A trunk shared by several numbers is written for the first of them only. It reads and
// writes the trunk under its group's lock, as a join or a leave does, so neither is undone.
func (s *Service) allowTrunk(ctx context.Context, number store.PhoneNumber, apply bool) (Allowlist, error) {
	allowed, err := s.allowlistFor(number.Vendor)
	if err != nil {
		return "", err
	}
	// Found before the lock: reaching the app may read the database.
	stream, err := s.streamForApp(ctx, number.CustomerID, number.StreamAppPK)
	if err != nil {
		return "", err
	}
	var done Allowlist
	group := store.TrunkGroup{CustomerID: number.CustomerID, StreamAppPK: number.StreamAppPK, Vendor: number.Vendor}
	err = s.inTrunkGroup(ctx, group, func(ctx context.Context, _ *store.TrunkGroupTx) error {
		trunk, err := stream.trunk(ctx, number.StreamTrunkID)
		if err != nil {
			return err
		}
		if slices.Equal(slices.Sorted(slices.Values(trunk.AllowedIPs)), slices.Sorted(slices.Values(allowed))) {
			done = AllowlistAlreadySet
			return nil
		}
		if !apply {
			done = WouldSetAllowlist
			return nil
		}
		trunk.AllowedIPs = allowed
		if err := stream.UpdateTrunk(ctx, number.StreamTrunkID, trunk); err != nil {
			return err
		}
		done = AllowlistSet
		return nil
	})
	if err != nil {
		return "", err
	}
	return done, nil
}
