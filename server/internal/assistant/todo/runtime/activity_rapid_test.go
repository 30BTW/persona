package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"pgregory.net/rapid"
)

// settingRows is the settings store in memory; fail makes the next write be lost.
type settingRows struct {
	runtime.Settings
	rows map[string]json.RawMessage
	fail bool
}

func (s *settingRows) Setting(_ context.Context, key string, into any) (bool, error) {
	raw, ok := s.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, into)
}

func (s *settingRows) UpdateSetting(_ context.Context, key string, change func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if s.fail {
		s.fail = false
		return nil, errors.New("lost write")
	}
	raw, err := change(s.rows[key])
	if err == nil {
		s.rows[key] = raw
	}
	return raw, err
}

// Several tasks poll one pull request, each remembering only its own last look. However their polls, lost writes,
// failed steps, restarts and replays fall, a stretch of failures has at most one Inbox row and one handoff, under an
// identity new to its task. It gets the
// row once a task looks that saw the recovery or can read of it, and the handoff once a task that can take it looks.
func TestRapidActivityHandsEachFailureOverOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		type look struct {
			failed    bool
			recovered time.Time
			episode   time.Time // when its failure began as the task saw it, zero when it saw no other state before
		}
		ctx, start := t.Context(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		store := &settingRows{rows: map[string]json.RawMessage{}}
		tasks := []string{"a", "b", "c"}
		able := map[string]bool{}
		for _, task := range tasks {
			able[task] = rapid.Bool().Draw(t, "able-"+task)
		}
		was := map[string]look{}
		type identity struct {
			task    string
			episode int64
		}
		sent := map[identity]bool{}                  // the outbox drops an identity it has delivered
		rows, handed := map[int]int{}, map[int]int{} // by stretch
		var lastFailure, recovery time.Time          // of any task
		stretch, passed := 0, true
		route := func(task string, at, own, episode time.Time, faults int) error {
			box := runtime.NewOutbox(store) // nothing is kept in memory
			step := func() error {
				if faults--; faults == 0 {
					return errors.New("interrupted")
				}
				return nil
			}
			owner := ""
			if able[task] {
				owner = task
			}
			recovered, err := box.RecoveredActivity(ctx, "recovery", own, at)
			if err != nil {
				return err
			}
			return box.RouteActivity(ctx, "failure", at, recovered, owner, true,
				func() (bool, error) { return true, nil },
				func(time.Time) (bool, error) {
					if err := step(); err != nil {
						return false, err
					}
					rows[stretch]++
					return false, nil
				},
				func(again time.Time) error {
					if err := step(); err != nil {
						return err
					}
					if again.After(episode) {
						episode = again
					}
					id := identity{task, episode.UnixNano()}
					if sent[id] {
						t.Fatalf("stretch %d reaches %s as the failure it was sent before", stretch, task)
					}
					sent[id] = true
					handed[stretch]++
					return nil
				})
		}
		for i := range rapid.IntRange(1, 40).Draw(t, "polls") {
			at, task := start.Add(time.Duration(i+1)*time.Second), rapid.SampledFrom(tasks).Draw(t, "task")
			prev := was[task]
			if !rapid.Bool().Draw(t, "failing") {
				if prev.failed {
					if err := runtime.NewOutbox(store).RecoverActivity(ctx, "recovery", at); err != nil {
						t.Fatal(err)
					}
					recovery = at
				}
				was[task], passed = look{recovered: at}, true
				continue
			}
			known := lastFailure.IsZero() || recovery.After(lastFailure) || prev.recovered.After(lastFailure)
			if lastFailure = at; passed {
				stretch, passed = stretch+1, false
			}
			episode := prev.episode
			if !prev.recovered.IsZero() {
				episode = at
			}
			faults := rapid.IntRange(0, 2).Draw(t, "failed step")
			store.fail = rapid.Bool().Draw(t, "lost write")
			if err := route(task, at, prev.recovered, episode, faults); err != nil {
				store.fail = false
				if err := route(task, at, prev.recovered, episode, 0); err != nil { // the observation's claim replays it
					t.Fatal(err)
				}
			}
			store.fail = false
			if rapid.Bool().Draw(t, "replayed") {
				if err := route(task, at, prev.recovered, episode, 0); err != nil {
					t.Fatal(err)
				}
			}
			was[task] = look{failed: true, episode: episode}
			filed, gone := rows[stretch], handed[stretch]
			if filed > 1 || gone > 1 || known && filed == 0 || filed == 1 && able[task] && gone == 0 {
				t.Fatalf("poll %d by %s: stretch %d has %d rows and %d handoffs, known %t", i, task, stretch, filed, gone, known)
			}
		}
	})
}

// Task a saw the checks pass in between; task b saw only the failures on both sides.
func TestActivityRecoverySeenByAnotherTask(t *testing.T) {
	store := &settingRows{rows: map[string]json.RawMessage{}}
	box, ctx, at := runtime.NewOutbox(store), t.Context(), time.Now().UTC()
	handed := 0
	fail := func(task string, at time.Time) {
		recovered, err := box.RecoveredActivity(ctx, "recovery", time.Time{}, at)
		if err == nil {
			err = box.RouteActivity(ctx, "failure", at, recovered, task, true, func() (bool, error) { return true, nil },
				func(time.Time) (bool, error) { return false, nil }, func(time.Time) error { handed++; return nil })
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	fail("a", at)
	fail("b", at.Add(time.Second))
	if err := box.RecoverActivity(ctx, "recovery", at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	fail("b", at.Add(2*time.Second)) // looked before the recovery
	if handed != 1 {
		t.Fatalf("one stretch handed over %d times", handed)
	}
	fail("b", at.Add(4*time.Second))
	fail("b", at.Add(5*time.Second))
	if handed != 2 {
		t.Fatalf("handed over %d times, want the failure after the recovery once", handed)
	}
}
