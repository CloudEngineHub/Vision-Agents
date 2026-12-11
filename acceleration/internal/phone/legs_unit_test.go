package phone

import (
	"testing"
	"time"
)

func TestEventAtCapsBackdatingAtEventLateness(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	svc := &Service{clock: func() time.Time { return now }}

	// Recent delivery jitter within eventLateness is trusted.
	recent := now.Add(-5 * time.Minute)
	if got := svc.eventAt(recent); !got.Equal(recent) {
		t.Fatalf("expected recent timestamp %v to be preserved, got %v", recent, got)
	}

	// Backdated timestamps beyond eventLateness (15m) fall back to router receipt time.
	stale := now.Add(-20 * time.Minute)
	if got := svc.eventAt(stale); !got.Equal(now) {
		t.Fatalf("expected stale timestamp %v to clamp to now %v, got %v", stale, now, got)
	}

	// Future or zero timestamps also fall back to router receipt time.
	if got := svc.eventAt(now.Add(time.Minute)); !got.Equal(now) {
		t.Fatalf("expected future timestamp to clamp to now, got %v", got)
	}
	if got := svc.eventAt(time.Time{}); !got.Equal(now) {
		t.Fatalf("expected zero timestamp to clamp to now, got %v", got)
	}
}
