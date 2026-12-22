package phone

import (
	"context"
	"errors"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// LineOptions describes the call an agent is on.
type LineOptions struct {
	Owner routing.Owner
	// From is the customer's number this call is on. A transfer is dialled from it, so
	// the human sees the same number the caller rang.
	From string
	// CallID is the Stream call the agent is in, and the one a transferred human joins.
	CallID string
	// CallType is the Stream call type. Empty means "default".
	CallType string
	// StreamApp is the app the call is in, the session's pin.
	StreamApp int64
	// Vendor is the carrier of the leg that digits are pressed on. Leave it empty to take it from the leg.
	Vendor string
	// VendorCallID is that leg. It is set for a call the agent placed and empty for one
	// that came to it, which is why an agent that was rung cannot press anything.
	VendorCallID string
}

// Line is one call as the agent sees it: somewhere to bring a human, and a leg to press
// digits at.
//
// It exists so the agent can act on a call without knowing what a trunk is. The agent holds
// this as an interface of two methods; everything about numbers, vendors and SIP stays on
// this side of it.
type Line struct {
	service *Service
	options LineOptions
	// placed is true when Line found the customer's leg that VendorCallID names, or could not read the legs.
	placed bool
}

// Line returns the call operations for one conversation. It looks up the leg VendorCallID
// names once, so an agent is not offered press on a call that has no such leg.
func (s *Service) Line(ctx context.Context, options LineOptions) *Line {
	line := &Line{service: s, options: options}
	if options.VendorCallID == "" || s.store == nil {
		return line
	}
	vendor, err := s.store.CallLegs.Placed(ctx, options.Owner.CustomerID, options.Vendor, options.VendorCallID)
	if err != nil {
		// A failed lookup keeps the press tool, because SendDigits looks the leg up again when
		// the agent presses. A cancelled context means the caller left, so it is not logged.
		if !errors.Is(err, context.Canceled) {
			s.logger.WarnContext(ctx, "could not look up the leg of a placed call; it is looked up again when the agent presses",
				"app_id", options.Owner.CustomerID, "vendor_call_id", options.VendorCallID, "error", err)
		}
		line.placed = true
		return line
	}
	line.options.Vendor, line.placed = vendor, vendor != ""
	return line
}

// Transfer brings a human onto the call. ring is TransferRequest.RingTimeout.
func (l *Line) Transfer(ctx context.Context, to string, ring time.Duration) error {
	_, err := l.service.Transfer(ctx, TransferRequest{
		Owner:       l.options.Owner,
		From:        l.options.From,
		To:          to,
		CallID:      l.options.CallID,
		CallType:    l.options.CallType,
		StreamApp:   l.options.StreamApp,
		RingTimeout: ring,
	})
	return err
}

// Placed reports whether the call has a leg that the agent can press digits on.
func (l *Line) Placed() bool { return l.placed }

// SendDigits presses digits on the leg this call was placed over.
func (l *Line) SendDigits(ctx context.Context, digits string) error {
	if !l.placed {
		return errors.New("phone: this call was not placed from here, so there is no " +
			"leg to press digits on")
	}
	return l.service.SendDigits(ctx, l.options.Owner.CustomerID, l.options.Vendor, l.options.VendorCallID, digits)
}
