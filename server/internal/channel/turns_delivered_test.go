package channel

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestRunWaitFromUsesDeliveredAtAfterLongCompaction(t *testing.T) {
	started := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	delivered := started.Add(15 * time.Minute) // longer than QueuedMost (10m)

	r := &Run{
		ID:          "fb_om_1",
		Channel:     Feishu,
		Started:     started,
		DeliveredAt: delivered,
	}
	if got := r.WaitFrom(); !got.Equal(delivered) {
		t.Fatalf("WaitFrom() = %v, want DeliveredAt %v", got, delivered)
	}
	// Right after delivery, QuietGrace and QueuedMost count from DeliveredAt, not Started.
	if !r.Queued(delivered.Add(5 * time.Minute)) {
		t.Fatal("Queued should remain true within QueuedMost of DeliveredAt")
	}
	step := r.Check(Look{Exists: true, Online: true, Now: delivered.Add(5 * time.Second), Lang: i18n.En})
	if step.Do != Wait {
		t.Fatalf("Check 5s after DeliveredAt = %+v, want Wait (within QuietGrace)", step)
	}

	// HeldAt and Again after DeliveredAt take precedence as usual.
	r.Held = true
	r.HeldAt = delivered.Add(2 * time.Minute)
	if got := r.WaitFrom(); !got.Equal(r.HeldAt) {
		t.Fatalf("WaitFrom() with later HeldAt = %v, want %v", got, r.HeldAt)
	}
	r.Again = delivered.Add(4 * time.Minute)
	if got := r.WaitFrom(); !got.Equal(r.Again) {
		t.Fatalf("WaitFrom() with later Again = %v, want %v", got, r.Again)
	}
}

func TestRunFoldPreservesLatestDeliveredAt(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	older := &Run{ID: "fb_1", ReplyTo: "om_1", MsgIDs: []string{"feishu-om_1"}, Started: t0, DeliveredAt: t0.Add(2 * time.Minute)}
	newer := &Run{ID: "fb_2", ReplyTo: "om_2", MsgIDs: []string{"feishu-om_2"}, Started: t0.Add(30 * time.Second)}
	newer.Fold(older)
	if !newer.DeliveredAt.Equal(older.DeliveredAt) {
		t.Fatalf("Fold lost older DeliveredAt: got %v, want %v", newer.DeliveredAt, older.DeliveredAt)
	}
}
