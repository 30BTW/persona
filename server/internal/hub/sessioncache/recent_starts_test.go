package sessioncache

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecentStartsLifecycleAndBounds(t *testing.T) {
	var book RecentStarts
	base := time.Date(2026, 12, 24, 12, 45, 0, 0, time.UTC)

	book.Record("devbox", proto.Session{
		SessionID: "conv-1",
		Assistant: true,
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
		Cwd:       "/home/user/.persona/assistant",
	}, base)

	got, ok := book.Lookup("devbox", "conv-1", base.Add(time.Minute))
	if !ok || got.MachineID != "devbox" || got.SessionID != "conv-1" || !got.Assistant {
		t.Fatalf("Lookup before expiry = (%+v, %v), want live assistant row", got, ok)
	}
	if _, ok := book.Lookup("other", "conv-1", base.Add(time.Minute)); ok {
		t.Fatal("Lookup on another machine must not match")
	}

	// Authoritative list arrival clears the fallback.
	book.ReconcileListed("devbox", []proto.Session{{SessionID: "conv-1", Status: proto.StatusIdle}})
	if _, ok := book.Lookup("devbox", "conv-1", base.Add(time.Minute)); ok {
		t.Fatal("ReconcileListed must clear listed session")
	}

	// Expiry evicts stale rows.
	book.Record("devbox", proto.Session{SessionID: "conv-2", Status: proto.StatusWorking}, base)
	if _, ok := book.Lookup("devbox", "conv-2", base.Add(RecentStartTTL)); ok {
		t.Fatal("Lookup at exact TTL expiry must return false")
	}

	// Deleted rows are never retained, and Forget clears existing ones.
	deleted := proto.Session{SessionID: "conv-del"}
	deleted.SetDeleted(true)
	book.Record("devbox", deleted, base)
	if _, ok := book.Lookup("devbox", "conv-del", base.Add(time.Second)); ok {
		t.Fatal("deleted row must not be recorded")
	}
	book.Record("devbox", proto.Session{SessionID: "conv-3"}, base)
	book.Forget("devbox", "conv-3")
	if _, ok := book.Lookup("devbox", "conv-3", base.Add(time.Second)); ok {
		t.Fatal("Forget must remove session")
	}

	// Capacity bound evicts oldest entry.
	for i := 0; i < recentStartCap+5; i++ {
		book.Record("devbox", proto.Session{SessionID: fmt.Sprintf("s-%03d", i)}, base.Add(time.Duration(i)*time.Millisecond))
	}
	if _, ok := book.Lookup("devbox", "s-000", base.Add(time.Second)); ok {
		t.Fatal("oldest entry should be evicted once cap is exceeded")
	}
	if _, ok := book.Lookup("devbox", fmt.Sprintf("s-%03d", recentStartCap+4), base.Add(time.Second)); !ok {
		t.Fatal("newest entry should remain retained within cap")
	}
}
