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
	broken := false
	look := func(n int, recovered time.Time, seen bool) error {
		return runtime.NewOutbox(store).TellActivity(ctx, "told", at(n), recovered, seen, func(since time.Time) error {
			if broken {
				return errors.New("interrupted")
			}
			told = append(told, since)
			return nil
		})
	}
	broken = true
	if look(1, time.Time{}, false) == nil {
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
		if err := look(step.look, recovered, step.look > 1); err != nil {
			t.Fatal(err)
		}
		if len(told) != len(step.want) || !told[len(told)-1].Equal(at(step.want[len(told)-1])) {
			t.Fatalf("look %d: told of %v, want %v", step.look, told, step.want)
		}
	}
	store.rows, told = map[string]json.RawMessage{}, nil
	if err := look(1, time.Time{}, true); err != nil || len(told) != 0 {
		t.Fatalf("told of a failure met before: %v, %v", told, err)
	}
}
