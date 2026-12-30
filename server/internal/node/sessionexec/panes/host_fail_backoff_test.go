package panes

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

func TestHostFailBackoff(t *testing.T) {
	b := NewHostFailBackoff()
	t0 := time.Date(2026, 11, 21, 16, 0, 0, 0, time.UTC)

	if b.Skip(host.Herdr, t0, false) {
		t.Fatal("fresh host must not be skipped")
	}
	wantGaps := []time.Duration{
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	now := t0
	for i, want := range wantGaps {
		b.Record(host.Herdr, true, now)
		if !b.Skip(host.Herdr, now.Add(want-time.Millisecond), false) {
			t.Fatalf("step %d: expected skip before %s", i, want)
		}
		if b.Skip(host.HerdrCore, now.Add(time.Millisecond), false) {
			t.Fatalf("step %d: failing herdr must not back off herdr-core", i)
		}
		if b.Skip(host.Herdr, now.Add(want), false) {
			t.Fatalf("step %d: expected due at %s", i, want)
		}
		now = now.Add(want)
	}

	// A watcher kick bypasses and clears backoff immediately.
	b.Record(host.Herdr, true, now)
	if !b.Skip(host.Herdr, now.Add(time.Second), false) {
		t.Fatal("expected skip before kick")
	}
	if b.Skip(host.Herdr, now.Add(time.Second), true) {
		t.Fatal("watcher kick must bypass backoff immediately")
	}
	if b.Skip(host.Herdr, now.Add(2*time.Second), false) {
		t.Fatal("watcher kick must reset backoff")
	}

	// A successful refresh resets backoff so the next failure starts at pollFailBackoffFirst again.
	b.Record(host.Herdr, true, now)
	b.Record(host.Herdr, true, now.Add(2*time.Second))
	b.Record(host.Herdr, false, now.Add(6*time.Second))
	b.Record(host.Herdr, true, now.Add(7*time.Second))
	if b.Skip(host.Herdr, now.Add(9*time.Second), false) {
		t.Fatal("backoff after reset must start at 2s")
	}
}
