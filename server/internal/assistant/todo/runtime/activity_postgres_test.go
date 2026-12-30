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
	look := func(at, passed time.Time) runtime.Failure {
		return runtime.NewFailure("inbox.ci_ledger.test", at, []string{"unit"}).PassedAt(passed)
	}
	file := func(runtime.Notice) (bool, error) { rows++; return false, nil }
	deliver := func(runtime.Notice) error { sends++; return nil }
	interrupted := errors.New("interrupted")
	if err := box.RouteActivity(ctx, look(now, time.Time{}), "task", true, nil, nil, file, func(runtime.Notice) error { return interrupted }); !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	// A second task cannot take over a saved handoff while the original
	// observation is replayed. A setting change uses the same receipt.
	for _, task := range []string{"other", "task", "other", "task"} {
		restarted := runtime.NewOutbox(store)
		if err := restarted.RouteActivity(ctx, look(now.Add(time.Second), time.Time{}), task, false, nil, nil, file, func(runtime.Notice) error {
			if task != "task" {
				t.Fatal("second task took over")
			}
			return deliver(runtime.Notice{})
		}); err != nil {
			t.Fatal(err)
		}
	}
	if rows != 1 || sends != 1 {
		t.Fatalf("rows=%d sends=%d", rows, sends)
	}
	if err := box.RouteActivity(ctx, look(now.Add(3*time.Second), now.Add(2*time.Second)), "task", true, nil, nil, file, deliver); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || sends != 2 {
		t.Fatalf("after recovery rows=%d sends=%d", rows, sends)
	}
}
