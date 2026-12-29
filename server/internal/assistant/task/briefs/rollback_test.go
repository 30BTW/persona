package briefs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
)

type failingStateStore struct {
	records.BriefStore
	err error
}

func (s *failingStateStore) CreateTaskBrief(context.Context, db.TaskBriefRow) (bool, error) {
	return true, nil
}

func (s *failingStateStore) PutTaskBriefState(context.Context, string, json.RawMessage, time.Time) (bool, error) {
	return false, s.err
}

// A failed durable write restores the in-memory state to the committed before-snapshot, so a retry or restart does not
// see a half-applied log.
func TestFailedSaveRestoresInMemoryState(t *testing.T) {
	ctx := context.Background()
	store := &failingStateStore{err: errors.New("disk down")}
	h := &fakeHost{store: store}
	b := New()
	if _, err := b.Create(ctx, h, BriefRecord{ID: "brief_rollback", Goal: "g"}, ""); err != nil {
		t.Fatal(err)
	}
	before, _, ok := b.Snapshot(h, "brief_rollback")
	if !ok || len(before.Log) != 0 {
		t.Fatalf("setup brief: %+v", before)
	}

	_, changed, err := appendScope(ctx, b, h, "brief_rollback",
		BriefEvent{Kind: EventScope, Todo: "todo1", Change: "will fail"})
	if err == nil {
		t.Fatal("expected the save error")
	}
	if changed {
		t.Fatal("a failed save must not report a change")
	}
	after, _, ok := b.Snapshot(h, "brief_rollback")
	if !ok {
		t.Fatal("brief disappeared after failed save")
	}
	if len(after.Log) != 0 {
		t.Fatalf("failed write left the event in memory: %+v", after.Log)
	}
}
