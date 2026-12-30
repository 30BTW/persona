//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/db"
)

func inboxWakeSlotsListedCompatFixture(withDeferredAt, withWakeSlot, withDeferredPending bool) *record.InboxItem {
	at := time.Date(2026, time.November, 14, 10, 30, 0, 123000000, time.UTC)
	retryAfter := at.Add(5 * time.Minute)
	item := &record.InboxItem{
		ID:        "listed-compat",
		Source:    "example",
		Kind:      KindDM,
		Title:     "A public title",
		Preview:   "A public preview",
		Count:     3,
		Tier:      record.TierAction,
		Last:      "position-1",
		UpdatedAt: at,
		Agent: &record.InboxAgent{
			State:      record.AgentRunning,
			Task:       "Review the update",
			Reason:     "A reply is needed",
			MachineID:  "server",
			SessionID:  "session-1",
			Draft:      "A public draft",
			Note:       "A public note",
			Changes:    []DocChange{{Ref: "row-listed", Field: "status", Value: "done"}},
			Error:      "A public agent error",
			Of:         "position-1",
			Attempts:   2,
			RetryAfter: &retryAfter,
		},
	}
	if withDeferredAt {
		item.Agent.DeferredAt = &at
	}
	item.Agent.WakeSlot = withWakeSlot
	if withDeferredPending {
		item.Agent.Pending = []record.InboxNote{{
			Name:     "agent_stopped",
			Text:     "The agent result",
			Machine:  "server",
			Session:  "session-1",
			Deferred: true,
		}}
	}
	return item
}

func TestInboxWakeSlotsListedCompatibilityPersistence(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	service := newServiceOn(t, newFakeHub().withMachine(), database)
	if err := service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	item := inboxWakeSlotsListedCompatFixture(true, true, true)
	deferredAt := *item.Agent.DeferredAt
	wantNote := item.Agent.Pending[0]
	service.inbox.Hold()
	service.inbox.look().Items()[item.ID] = item
	service.inbox.Release()

	listed := item.Listed()
	if _, err := json.Marshal(listed); err != nil {
		t.Fatal(err)
	}
	if failed := service.inbox.Save(ctx, service.inbox.inboxRefs([]*record.InboxItem{item})); len(failed) != 0 {
		t.Fatalf("save after listed sanitization failed: %v", failed)
	}

	reloaded := newServiceOn(t, newFakeHub().withMachine(), database)
	if err := reloaded.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	reloaded.inbox.Hold()
	got := reloaded.inbox.look().Items()[item.ID]
	reloaded.inbox.Release()
	if got == nil || got.Agent == nil {
		t.Fatalf("reload lost the item or its Agent: %+v", got)
	}
	if got.Agent.DeferredAt == nil || !got.Agent.DeferredAt.Equal(deferredAt) {
		t.Fatalf("reload lost deferred_at: want %v, got %v", deferredAt, got.Agent.DeferredAt)
	}
	if !got.Agent.WakeSlot {
		t.Fatal("reload lost wake_slot")
	}
	if len(got.Agent.Pending) != 1 || got.Agent.Pending[0] != wantNote || !got.Agent.Pending[0].Deferred {
		t.Fatalf("reload lost the deferred pending note: want %+v, got %+v", wantNote, got.Agent.Pending)
	}
}
