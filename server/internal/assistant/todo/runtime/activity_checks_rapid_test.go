package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"pgregory.net/rapid"
)

// SettingsPrefix lets the ledger read what earlier versions left.
func (s *settingRows) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	for k, v := range s.rows {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

// The checks of one commit fail, run again and pass in any order, several tasks look at them, and any step can fail and
// be done again later. A task may start to wait on its owner, whose supervisor is told instead, and the outbox may drop a
// message unsent. Nothing is announced whose checks all were since the last pass, and once a task that can hear it looks
// undisturbed, everything that fails has been.
func TestRapidChecksAreAnnouncedOncePerPass(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx, start := t.Context(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		store := &settingRows{rows: map[string]json.RawMessage{}}
		names := []string{"a", "b", "c"}
		checks := map[string]string{"a": "runs", "b": "runs", "c": "runs"}
		var passed time.Time
		filed, sent := map[string]time.Time{}, map[string]time.Time{}  // check: its last item, its last message
		seen := map[string]bool{}                                      // messages, by task and notice
		heard := map[string]map[string]time.Time{"one": {}, "two": {}} // task: what its Agent was told
		own := map[string]map[string]time.Time{"one": {}, "two": {}}   // task: what its supervisor was told while it asked
		busy := map[string]bool{}                                      // tasks with a message to finish: the others leave it alone for a while
		fresh := func(what string, last map[string]time.Time, n runtime.Notice) {
			var failing []string
			if err := json.Unmarshal(n.Detail(), &failing); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(failing, func(c string) bool { return !last[c].After(passed) }) {
				t.Fatalf("%s for %v again, with no pass since", what, failing)
			}
			for _, c := range failing {
				last[c] = n.At()
			}
		}
		look := func(task string, able bool, at time.Time, failing []string, faults int) error {
			step := func() error {
				if faults--; faults == 0 {
					return errors.New("interrupted")
				}
				return nil
			}
			detail, _ := json.Marshal(failing)
			owner := ""
			if able {
				owner = task
			}
			return runtime.NewOutbox(store).RouteActivity(ctx, runtime.NewFailure("commit", at, failing).Row("", detail).By(task), owner, true, nil, nil,
				func(n runtime.Notice) (bool, error) {
					if err := step(); err != nil {
						return false, err
					}
					fresh("an item", filed, n)
					return false, nil
				},
				func(n runtime.Notice) error {
					if !able {
						if !seen[task+n.At().String()] {
							return runtime.ErrNotSent
						}
						return nil
					}
					if id := task + n.At().String(); !seen[id] { // the outbox drops a message it has
						fresh("a message", sent, n)
						seen[id] = true
						var failing []string
						_ = json.Unmarshal(n.Detail(), &failing)
						for _, c := range failing {
							heard[task][c] = n.At()
						}
					}
					return step() // it went out, and the answer was lost
				})
		}
		knows := func(task, c string) bool {
			return own[task][c].After(passed) || heard[task][c].After(passed)
		}
		ask := func(task string, at time.Time, failing []string, lost bool) error {
			detail, _ := json.Marshal(failing)
			return runtime.NewOutbox(store).TellActivity(ctx, runtime.NewFailure("told/"+task, at, failing).Row("", detail), "commit", task,
				func(time.Time) bool { return false }, func(n runtime.Notice) error {
					var told []string
					_ = json.Unmarshal(n.Detail(), &told)
					if id := "ask/" + task + n.At().String(); !seen[id] {
						if !slices.ContainsFunc(told, func(c string) bool { return !knows(task, c) }) {
							t.Fatalf("the supervisor of %s hears of %v again", task, told)
						}
						for _, c := range told {
							own[task][c] = n.At()
						}
						seen[id] = true
					}
					if lost {
						return errors.New("no answer")
					}
					return nil
				})
		}
		// drop takes back the last message to task's Agent or supervisor, whose ledger is key.
		drop := func(key, task, id string, told map[string]time.Time) {
			var at time.Time
			for _, last := range told {
				if last.After(at) {
					at = last
				}
			}
			if !seen[id+at.String()] {
				return
			}
			if err := runtime.NewOutbox(store).ForgetActivity(ctx, runtime.NewTelling(key, at, task)); err != nil {
				t.Fatal(err)
			}
			delete(seen, id+at.String())
			maps.DeleteFunc(told, func(_ string, last time.Time) bool { return last.Equal(at) })
			sent = map[string]time.Time{}
			for _, told := range heard {
				for c, at := range told {
					if at.After(sent[c]) {
						sent[c] = at
					}
				}
			}
		}
		for i := range rapid.IntRange(1, 40).Draw(t, "moves") {
			at := start.Add(time.Duration(i+1) * time.Second)
			if rapid.Bool().Draw(t, "a check changes") {
				c := rapid.SampledFrom(names).Draw(t, "check")
				checks[c] = rapid.SampledFrom([]string{"runs", "fails", "passes"}).Draw(t, "to")
				continue
			}
			if len(busy) == 0 && rapid.IntRange(0, 5).Draw(t, "the outbox drops one") == 0 {
				task := rapid.SampledFrom([]string{"one", "two"}).Draw(t, "of task")
				if rapid.Bool().Draw(t, "to its supervisor") {
					drop("told/"+task, "", "ask/"+task, own[task])
				} else {
					drop("commit", task, task, heard[task])
				}
				continue
			}
			var failing []string
			runs := false
			for _, c := range names {
				if checks[c] == "fails" {
					failing = append(failing, c)
				}
				runs = runs || checks[c] == "runs"
			}
			switch {
			case failing != nil:
				task := rapid.SampledFrom([]string{"one", "two"}).Draw(t, "task")
				able := rapid.IntRange(0, 2).Draw(t, "asks its owner") > 0
				faults := rapid.IntRange(0, 2).Draw(t, "failed step")
				store.fail = rapid.Bool().Draw(t, "lost write")
				err := look(task, able, at, failing, faults)
				store.fail = false
				if err != nil && rapid.Bool().Draw(t, "left to the next look") {
					if able {
						busy[task] = true
					}
					continue
				}
				delete(busy, task)
				if err != nil && look(task, able, at, failing, 0) != nil {
					t.Fatal("the replay failed too")
				}
				if len(busy) == 0 && slices.ContainsFunc(failing, func(c string) bool { return !filed[c].After(passed) || able && !sent[c].After(passed) }) {
					t.Fatalf("%v fail: items %v, messages %v, last pass %v", failing, filed, sent, passed)
				}
				if !able {
					if ask(task, at, failing, rapid.Bool().Draw(t, "the supervisor's answer is lost")) != nil && ask(task, at.Add(time.Millisecond), failing, false) != nil {
						t.Fatal("the supervisor could not be told")
					}
					if slices.ContainsFunc(failing, func(c string) bool { return !knows(task, c) }) {
						t.Fatalf("the supervisor of %s was not told of %v: %v", task, failing, own[task])
					}
				}
			case !runs:
				if err := runtime.NewOutbox(store).PassActivity(ctx, "commit", at, true, false); err != nil {
					t.Fatal(err)
				}
				passed = at
			}
		}
	})
}

// What a version with one receipt per list of checks announced stays announced. What it only threw away does not.
func TestActivityTakesOverEarlierReceipts(t *testing.T) {
	const url, head = "https://github.com/example/app/pull/12", "one"
	at := time.Now().UTC()
	receipt := func(id string) string { return "old/" + id }
	for _, tc := range []struct {
		name          string
		sent          []string // identities with a message in the outbox
		receipts      map[string]string
		now           string
		items, handed int
	}{
		{"both were sent, one is left", []string{"checks:gate,unit"}, map[string]string{"checks:gate,unit": `"Filed":true,"HandedOff":true,"Owner":"a"`}, "checks:unit", 0, 0},
		{"sent before items were filed", []string{"checks:unit"}, nil, "checks:unit", 1, 0},
		{"thrown away and ticked off", nil, map[string]string{"checks:unit": `"Filed":true,"HandedOff":true,"Owner":"a"`}, "checks:unit", 0, 1},
		{"muted", nil, map[string]string{"checks:unit": `"Filed":true,"HandedOff":true,"Muted":true`}, "checks:unit", 0, 0},
		{"another check", []string{"checks:gate"}, map[string]string{"checks:gate": `"Filed":true,"HandedOff":true,"Owner":"a"`}, "checks:gate,unit", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &settingRows{rows: map[string]json.RawMessage{}}
			box, ctx := runtime.NewOutbox(store), t.Context()
			for _, id := range tc.sent {
				round, _ := json.Marshal([]string{"task", url, head, "ci_failure", id + "#" + at.Format(time.RFC3339Nano)})
				if _, _, err := box.Enqueue(ctx, runtime.NewKey("task", string(round), runtime.PREvent()), "{}"); err != nil {
					t.Fatal(err)
				}
			}
			for id, fields := range tc.receipts {
				store.rows[receipt(id)] = json.RawMessage(`{"First":"` + at.Format(time.RFC3339Nano) + `",` + fields + `}`)
			}
			items, handed := 0, 0
			for i := range 2 {
				f := runtime.NewFailure("commit", at.Add(time.Duration(i+1)*time.Second), runtime.ActivityChecks(tc.now))
				if err := box.RouteActivity(ctx, f, "a", true, nil,
					func() (runtime.Takeover, error) {
						return box.EarlierActivity(ctx, url, head, tc.now, receipt, func(key string, _ time.Time) string { return key })
					},
					func(runtime.Notice) (bool, error) { items++; return false, nil }, func(runtime.Notice) error { handed++; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if items != tc.items || handed != tc.handed {
				t.Fatalf("%d items and %d messages, want %d and %d", items, handed, tc.items, tc.handed)
			}
		})
	}
}

// A task that began to hand a failure over and is gone does not keep it from the others.
func TestActivityPassesOnFromATaskThatIsGone(t *testing.T) {
	store := &settingRows{rows: map[string]json.RawMessage{}}
	at, heard := time.Now().UTC(), ""
	for _, look := range []struct {
		task  string
		after time.Duration
		want  string
	}{{"gone", 0, ""}, {"other", time.Minute, ""}, {"other", 20 * time.Minute, "other"}, {"other", 21 * time.Minute, "other"}} {
		err := runtime.NewOutbox(store).RouteActivity(t.Context(), runtime.NewFailure("commit", at.Add(look.after), []string{"unit"}), look.task, true, nil, nil,
			func(runtime.Notice) (bool, error) { return false, nil },
			func(runtime.Notice) error {
				if look.task == "gone" {
					return errors.New("interrupted")
				}
				heard += look.task
				return nil
			})
		if (err != nil) != (look.task == "gone") || heard != look.want {
			t.Fatalf("after %s: heard by %q, want %q: %v", look.after, heard, look.want, err)
		}
	}
}

// A message whose answer was lost is finished before anything else is said, by the task that sent it. "!" loses the
// answer, and a look of "asks" can hear nothing.
func TestActivityFinishesTheMessageItBegan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		looks []string
		want  int
	}{
		{"the same failure", []string{"one:a!", "one:a"}, 1},
		{"another check, then both", []string{"one:a!", "one:b", "one:a,b"}, 2},
		{"another task looks in between", []string{"one:a!", "asks:b", "one:b", "one:a,b"}, 2},
		{"another task has more to say", []string{"one:a!", "two:a,b", "one:a", "two:a,b"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &settingRows{rows: map[string]json.RawMessage{}}
			at, sent := time.Now().UTC(), map[string]bool{}
			for i, look := range tc.looks {
				look, lost := strings.CutSuffix(look, "!")
				task, list, _ := strings.Cut(look, ":")
				owner := task
				if task == "asks" {
					owner = ""
				}
				err := runtime.NewOutbox(store).RouteActivity(t.Context(), runtime.NewFailure("commit", at.Add(time.Duration(i)*time.Second), strings.Split(list, ",")), owner, true, nil, nil,
					func(runtime.Notice) (bool, error) { return false, nil },
					func(n runtime.Notice) error {
						sent[task+n.At().String()] = true
						if lost {
							return errors.New("no answer")
						}
						return nil
					})
				if (err != nil) != lost {
					t.Fatalf("look %d: %v", i, err)
				}
			}
			if len(sent) != tc.want {
				t.Fatalf("%d messages, want %d", len(sent), tc.want)
			}
		})
	}
}

// The item is in the Inbox and only its record was lost: the next look files the same item, not another.
func TestActivityFilesTheSameItemAgain(t *testing.T) {
	store := &settingRows{rows: map[string]json.RawMessage{}}
	at, items := time.Now().UTC(), map[string]bool{}
	for i, lost := range []bool{true, false, false} {
		err := runtime.NewOutbox(store).RouteActivity(t.Context(), runtime.NewFailure("commit", at.Add(time.Duration(i)*time.Second), []string{"unit"}).Row(at.Add(time.Duration(i)).String(), nil), "one", true, nil, nil,
			func(n runtime.Notice) (bool, error) {
				items[n.Row()], store.fail = true, lost
				return false, nil
			},
			func(runtime.Notice) error { return nil })
		if (err != nil) != lost {
			t.Fatalf("look %d: %v", i, err)
		}
	}
	if len(items) != 1 {
		t.Fatalf("%d items, want one", len(items))
	}
}

// A message a later one took over may not go out, but the one that took it over may: what is dropped is not dropped
// again at every look.
func TestActivityTakenOverIsSentWithTheLaterOne(t *testing.T) {
	box := runtime.NewOutbox(&settingRows{rows: map[string]json.RawMessage{}})
	start, sent := time.Now().UTC(), 0
	look := func(n int, checks ...string) error {
		return box.RouteActivity(t.Context(), runtime.NewFailure("commit", start.Add(time.Duration(n)*time.Second), checks), "task", true, nil, nil,
			func(runtime.Notice) (bool, error) { return false, nil },
			func(n runtime.Notice) error {
				if stands, _, err := box.ActivityStands(t.Context(), "commit", n.At(), checks); err != nil || !stands {
					t.Fatalf("the message of this look may not go out: %v", err)
				}
				if sent++; sent == 1 {
					return runtime.ErrNotSent
				}
				return nil
			})
	}
	if err := errors.Join(look(0, "a"), look(1, "a", "b"), look(2, "a", "b"), look(3, "b")); err != nil || sent != 2 {
		t.Fatalf("%d attempts, want the dropped one and one more: %v", sent, err)
	}
	if stands, _, err := box.ActivityStands(t.Context(), "commit", start, []string{"a"}); err != nil || stands {
		t.Fatalf("the message that was taken over may still go out: %v", err)
	}
}
