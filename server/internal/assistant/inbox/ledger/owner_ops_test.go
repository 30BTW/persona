package ledger

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Policy twin-first items start ahead of the rest, then newest first.
func TestSortQueuedByPolicyTwin(t *testing.T) {
	now := time.Now().UTC()
	fyi := &item{ID: "lark:f2:2", Source: "lark", Kind: "group", Tier: record.TierFYI, UpdatedAt: now,
		Lark: &assistantwire.InboxLark{FeedID: "f2", IsGroup: true, SenderID: "u2"}}
	plain := &item{ID: "lark:f3:12", Source: "lark", Kind: "dm", Tier: record.TierAction, UpdatedAt: now.Add(time.Minute),
		Lark: &assistantwire.InboxLark{FeedID: "f3"}}
	b, _, _ := loaded(t, fyi, plain)
	b.mu.Lock()
	b.policies = []InboxPolicy{
		{Source: "lark", Tag: "chat", Value: "f2", Twin: TwinFirst},
		{Source: "lark", Tag: "chat", Value: "f3", Twin: TwinNever},
	}
	queued := []*record.InboxItem{plain, fyi}
	b.sortQueuedLocked(queued)
	b.mu.Unlock()
	if queued[0].ID != fyi.ID {
		t.Fatalf("queue first = %q, want %q", queued[0].ID, fyi.ID)
	}
}

// A conversation finishing to the point its close is held still occupies a start slot, as a running Agent does.
func TestRunningLockedCountsCloseHeldPlaceholder(t *testing.T) {
	closing := &item{ID: "close", Source: "chat", Last: "1"}
	b, _, _ := loaded(t, closing)
	b.mu.Lock()
	if n := b.runningLocked(); n != 0 {
		t.Fatalf("running count before close = %d, want 0", n)
	}
	// An unfinished close still holds a start slot even though no Agent is running.
	b.closing.Begin(closing, true)
	if n := b.runningLocked(); n != 1 {
		t.Fatalf("running count with an unfinished close placeholder = %d, want 1", n)
	}
	b.mu.Unlock()
}

// Staged keeps the round's unpublished items as identity credentials, and Step.Of resolves the same objects the
// stage held; a same-id replacement is not handed back as the staged one.
func TestRoundStagedAreRefs(t *testing.T) {
	a := &item{ID: "a", Source: "chat", Title: "a", UpdatedAt: time.Now()}
	b, _, _ := loaded(t, a)
	b.mu.Lock()
	r := b.BeginRound(false)
	r.Stage(a, "")
	got := r.Staged()
	if len(got) != 1 || got[0].ID() != "a" || b.original(got[0]) != a {
		b.mu.Unlock()
		t.Fatalf("staged ref did not name the staged object: %+v", got)
	}
	b.mu.Unlock()

	// Replace under the same id; the staged credential still names the original.
	replacement := &item{ID: "a", Source: "chat", Title: "replaced", UpdatedAt: time.Now().Add(time.Minute)}
	b.mu.Lock()
	b.Publish("a", replacement)
	if b.original(got[0]) != a {
		b.mu.Unlock()
		t.Fatal("staged ref followed the same-id replacement")
	}
	if b.current(got[0]) {
		b.mu.Unlock()
		t.Fatal("replaced object reported current")
	}
	b.mu.Unlock()

	if len(r.Staged()) != 1 {
		t.Fatal("Staged must keep length and order")
	}
}
