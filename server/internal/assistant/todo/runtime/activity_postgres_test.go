package runtime_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
)

func TestInboxFailurePostgresHandoff(t *testing.T) {
	store, box := openOutbox(t)
	ctx := t.Context()
	now := time.Now().UTC()
	var rows, sends int
	confirm := func() (bool, error) { return true, nil }
	file := func(at time.Time) (bool, error) { rows++; return false, nil }
	deliver := func(time.Time) error { sends++; return nil }
	const key = "inbox.ci_failed.test"
	interrupted := errors.New("interrupted")
	if err := box.RouteActivity(ctx, key, now, time.Time{}, "task", true, confirm, file, func(time.Time) error { return interrupted }); !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	// A second task cannot take over a saved handoff while the original
	// observation is replayed. A setting change uses the same receipt.
	for _, task := range []string{"other", "task", "other", "task"} {
		restarted := runtime.NewOutbox(store)
		if err := restarted.RouteActivity(ctx, key, now.Add(time.Second), time.Time{}, task, false, confirm, file, func(time.Time) error {
			if task != "task" {
				t.Fatal("second task took over")
			}
			return deliver(time.Time{})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if rows != 1 || sends != 1 {
		t.Fatalf("rows=%d sends=%d", rows, sends)
	}
	if err := box.RouteActivity(ctx, key, now.Add(3*time.Second), now.Add(2*time.Second), "task", true, confirm, file, deliver); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || sends != 2 {
		t.Fatalf("after recovery rows=%d sends=%d", rows, sends)
	}
}
