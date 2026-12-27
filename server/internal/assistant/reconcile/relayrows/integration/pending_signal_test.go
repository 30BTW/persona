package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// signalSaved is what is stored of one signal: its key while it is pending, and the texts that wait for mainConv.
func signalSaved(t *testing.T, database *db.DB) (pending, queued string) {
	t.Helper()
	var doc struct {
		document
		Pending map[string]struct{ Key string } `json:"supervise_pending"`
	}
	if _, err := database.Setting(t.Context(), relayKey, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Pending["todo_1|review"].Key, texts(append(doc.Queue[mainConv], rows(t, database)[mainConv].Queue...))
}

// A signal is pending until the save that queues its message, and only that save takes it off. A manager that lost the
// writer lease does neither, and its successor finds the signal and queues it once.
func TestPendingSignalLeavesWithItsMessageAcrossALeaseHandover(t *testing.T) {
	layouts(t, func(t *testing.T) {
		at := time.Now().UTC()
		signal := map[string]any{"Todo": "todo_1", "Kind": "review", "Key": "round-1", "At": at}
		signals, err := json.Marshal([]any{signal})
		if err != nil {
			t.Fatal(err)
		}
		wake := func(s *assistant.Service) error {
			_, err := s.QueueWake(context.Background(), mainConv, "", "Persona", "supervise", "", "review it", at, string(signals))
			return err
		}
		stored := func(database *db.DB, when, pending, queued string) {
			t.Helper()
			if p, q := signalSaved(t, database); p != pending || q != queued {
				t.Fatalf("%s: pending %q and queued %q, want %q and %q", when, p, q, pending, queued)
			}
		}

		old := open(t)
		useMain(t, old)
		if err := old.PutSetting(t.Context(), relayKey, map[string]any{"supervise_pending": map[string]any{"todo_1|review": signal}}); err != nil {
			t.Fatal(err)
		}
		lease, err := old.AcquireManagerWriterLease(t.Context(), "mgr-1", time.Minute)
		if err != nil || lease == nil {
			t.Fatalf("acquire = %+v, %v", lease, err)
		}
		old.SetWriterLease(lease)
		s := start(t, old)

		next, err := db.Open(t.Context(), os.Getenv(dbtest.Env), db.AllSets)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(next.Close)
		if lease, err = next.TakeoverManagerWriterLease(t.Context(), "mgr-2", time.Minute); err != nil || lease == nil {
			t.Fatalf("take over = %+v, %v", lease, err)
		}
		next.SetWriterLease(lease)
		for range 2 {
			if err := wake(s); !errors.Is(err, db.ErrWriterLeaseLost) {
				t.Fatalf("the replaced manager queued: %v", err)
			}
			stored(next, "after the replaced manager", "round-1", "")
		}
		if err := wake(start(t, next)); err != nil {
			t.Fatal(err)
		}
		stored(next, "after its successor", "", "review it")
	})
}
