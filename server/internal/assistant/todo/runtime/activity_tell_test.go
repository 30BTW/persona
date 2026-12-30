package runtime_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
)

func TestActivityToldOncePerStretch(t *testing.T) {
	store := &settingRows{rows: map[string]json.RawMessage{}}
	ctx, start := t.Context(), time.Now().UTC()
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	var told []time.Time
	broken, inbox := false, at(0)
	look := func(n int, recovered time.Time, checks ...string) error {
		f := runtime.NewFailure("told", at(n), append(checks, "unit")).PassedAt(recovered)
		return runtime.NewOutbox(store).TellActivity(ctx, f, "ledger", "task", func(row time.Time) bool { return row.Equal(inbox) }, func(n runtime.Notice) error {
			if broken {
				return errors.New("interrupted")
			}
			told = append(told, n.At())
			return nil
		})
	}
	broken = true
	if look(1, time.Time{}) == nil {
		t.Fatal("a failed telling counted")
	}
	broken = false
	for _, step := range []struct {
		look, recovered int // recovered 0: none
		want            []int
	}{
		{2, 0, []int{1}}, // the same telling goes on, under the time it began
		{3, 0, []int{1}},
		{5, 4, []int{1, 5}},
		{6, 4, []int{1, 5}},
		{5, 4, []int{1, 5}}, // a replay
	} {
		var recovered time.Time
		if step.recovered > 0 {
			recovered = at(step.recovered)
		}
		if err := look(step.look, recovered); err != nil {
			t.Fatal(err)
		}
		if len(told) != len(step.want) || !told[len(told)-1].Equal(at(step.want[len(told)-1])) {
			t.Fatalf("look %d: told of %v, want %v", step.look, told, step.want)
		}
	}
	// What the task was told before it asked its owner is known. That a failure was seen, or told to another task, is not
	// enough, nor is a message the outbox dropped, or a record of an earlier version, which names no checks.
	file := func(runtime.Notice) (bool, error) { return false, nil }
	sent := func(err error) func(runtime.Notice) error { return func(runtime.Notice) error { return err } }
	for _, tc := range []struct {
		name  string
		owner string
		sent  error
		then  func()
		want  int
	}{
		{"its Agent was told", "task", nil, func() {}, 0},
		{"no one could hear it", "", nil, func() {}, 1},
		{"another task was told", "other", nil, func() {}, 1},
		{"not sent", "task", runtime.ErrNotSent, func() {}, 1},
		{"dropped by the outbox", "task", nil, func() {
			if err := runtime.NewOutbox(store).ForgetActivity(ctx, runtime.NewTelling("ledger", at(1), "task")); err != nil {
				t.Fatal(err)
			}
		}, 1},
		{"another task's message was dropped", "task", nil, func() {
			if err := runtime.NewOutbox(store).ForgetActivity(ctx, runtime.NewTelling("ledger", at(1), "other")); err != nil {
				t.Fatal(err)
			}
		}, 0},
		{"the Inbox told it", "", nil, func() { inbox = at(1) }, 0},
		{"an earlier version told of something", "", nil, func() {
			raw, _ := json.Marshal(map[string]any{"Since": at(1), "Done": true})
			store.rows["told"] = raw
		}, 1},
	} {
		store.rows, told, inbox = map[string]json.RawMessage{}, nil, at(0)
		f := runtime.NewFailure("ledger", at(1), []string{"unit"})
		if err := runtime.NewOutbox(store).RouteActivity(ctx, f, tc.owner, false, nil, nil, file, sent(tc.sent)); err != nil {
			t.Fatal(err)
		}
		tc.then()
		for _, n := range []int{2, 3} {
			if err := look(n, time.Time{}); err != nil || len(told) != tc.want {
				t.Fatalf("%s: told of %v, want %d: %v", tc.name, told, tc.want, err)
			}
		}
		if err := look(4, time.Time{}, "added"); err != nil || len(told) != tc.want+1 {
			t.Fatalf("%s: a new check told of %v: %v", tc.name, told, err)
		}
	}
	// The outbox drops the message to its Agent only after a look that counted on it, then the one to the supervisor.
	store.rows, told, inbox = map[string]json.RawMessage{}, nil, at(0)
	route := func(n int) error {
		return runtime.NewOutbox(store).RouteActivity(ctx, runtime.NewFailure("ledger", at(n), []string{"unit"}), "task", false, nil, nil, file, sent(nil))
	}
	forget := func(key string, n int, to string) error {
		return runtime.NewOutbox(store).ForgetActivity(ctx, runtime.NewTelling(key, at(n), to))
	}
	if err := errors.Join(route(1), look(2, time.Time{})); err != nil || len(told) != 0 {
		t.Fatalf("told of %v, though its Agent was: %v", told, err)
	}
	if err := errors.Join(forget("ledger", 1, "task"), look(3, time.Time{})); err != nil || len(told) != 1 {
		t.Fatalf("told of %v after the Agent's message was dropped: %v", told, err)
	}
	if err := errors.Join(forget("told", 3, ""), route(4), look(5, time.Time{})); err != nil || len(told) != 1 {
		t.Fatalf("told of %v again, though its Agent was meanwhile: %v", told, err)
	}
}
