package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
)

func TestVisitorCodexStarts(t *testing.T) {
	ctx := t.Context()
	runs := func(context.Context, string, string) (string, string, bool) { return "codex", "", false }
	for _, method := range []string{"assistant.send", "session.start"} {
		t.Run(method, func(t *testing.T) {
			store := &flakyStore{testStore: &testStore{}}
			h := storeHost{stopHost{&testHost{store: store.testStore}, &[]string{}}, store}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h)
			var unread error
			before := func(context.Context, string) (func(string) (bool, error), error) {
				return func(id string) (bool, error) { return id == "existing", unread }, nil
			}
			key := map[string]string{"assistant.send": "new_session_id", "session.start": "session_id"}[method]
			start := func(id string) func(string) error {
				t.Helper()
				p := map[string]any{"launcher": "codex", key: id}
				root, known, err := s.KeepStart(ctx, "root", "", "mac", method, p, runs, before)
				if err != nil || root != "root" {
					t.Fatalf("Codex not admitted: %q %v", root, err)
				}
				if got, err := s.VisitorKept(ctx, id); got != "root" || err != nil {
					t.Fatalf("before dispatch: %q %v", got, err)
				}
				return func(thread string) error {
					answer := map[string]any{"session_id": thread}
					if method == "session.start" {
						answer = map[string]any{"session": answer}
					}
					raw, _ := json.Marshal(answer)
					out, err := s.KeepAnswer(ctx, root, "mac", method, p, raw, nil, known)
					if err != nil && out != nil {
						t.Errorf("refusal returned a session")
					}
					return err
				}
			}
			if err := start("first")("thread"); err != nil {
				t.Fatal(err)
			}
			if err := start("second")("existing"); err == nil || len(*h.stopped) != 0 {
				t.Fatal("took or stopped an existing session")
			}
			if err := start("third")(""); err == nil {
				t.Error("accepted missing thread id")
			}
			if err := start("blank-padded")(" thread "); err == nil {
				t.Fatal("accepted a noncanonical thread id")
			}
			p := map[string]any{"launcher": "codex", key: "preexisting"}
			root, known, err := s.KeepStart(ctx, "root", "", "mac", method, p, runs, before)
			if err != nil {
				t.Fatal(err)
			}
			raw := json.RawMessage(`{"existed":true,"session_id":"not-new"}`)
			if out, err := s.KeepAnswer(ctx, root, "mac", method, p, raw, nil, known); err == nil || out != nil || len(*h.stopped) != 0 {
				t.Fatal("accepted or stopped a thread reported as existing")
			}
			late := start("late")
			_, owner, _ := s.KeepStart(ctx, "", "", "mac", method, map[string]any{}, nil, nil)
			if err := late("ambiguous"); err == nil {
				t.Fatal("took an owner's pending start")
			}
			if stopped, _ := owner("ambiguous"); !stopped {
				t.Error("late owner missed stop")
			}
			unsaved := start("unsaved")
			store.unsaved = true
			if err := unsaved("unrecorded"); err == nil {
				t.Error("accepted unrecorded thread")
			}
			store.unsaved = false
			if !slices.Equal(*h.stopped, []string{"mac/ambiguous", "mac/unrecorded"}) {
				t.Fatalf("stopped %v", *h.stopped)
			}
			reboot := &Service{}
			reboot.Bind(h)
			for id, want := range map[string]string{"thread": "root", "existing": "", "ambiguous": "", "unrecorded": ""} {
				if got, err := reboot.VisitorKept(ctx, id); got != want || err != nil {
					t.Errorf("%s kept as %q after restart: %v", id, got, err)
				}
			}
			unread = errLost
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", method, map[string]any{"launcher": "codex"}, runs, before); err == nil {
				t.Error("sent without complete ownership history")
			}
		})
	}
}

// Make both snapshots finish before either visitor can settle the same answer.
func TestCodexConcurrentVisitorAnswers(t *testing.T) {
	h := &stopHost{&testHost{store: &testStore{}}, &[]string{}}
	s := &Service{}
	s.Bind(h)
	var gate, done sync.WaitGroup
	gate.Add(2)
	known := func(string) (bool, error) { gate.Done(); gate.Wait(); return false, nil }
	var errs [2]error
	for i, root := range []string{"a", "b"} {
		done.Go(func() {
			_, errs[i] = s.KeepAnswer(t.Context(), root, "mac", "assistant.send", map[string]any{"launcher": "codex", "new_session_id": root}, json.RawMessage(`{"session_id":"thread"}`), nil, known)
		})
	}
	done.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || len(*h.stopped) != 0 {
		t.Fatalf("wanted exactly one binding, got %v, stopped %v", errs, *h.stopped)
	}
}

func TestCodexBindingSaveFailure(t *testing.T) {
	store := &flakyStore{testStore: &testStore{}}
	h := storeHost{stopHost{&testHost{store: store.testStore}, &[]string{}}, store}
	h.startReturnID = func(testStartCall) string { store.unsaved = true; return "codex-thread" }
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	turn := basePhase1Turn()
	turn.FullSession = true
	if err := s.Start(t.Context(), turn); !errors.Is(err, errLost) || s.HasFullSession(t.Context(), "codex-thread") || !slices.Equal(*h.stopped, []string{"mac/codex-thread"}) {
		t.Fatalf("uncommitted binding: err=%v stopped=%v", err, *h.stopped)
	}
}

func TestVisitorCodexRefusesBeforeDispatch(t *testing.T) {
	h := &stopHost{&testHost{store: &testStore{}}, &[]string{}}
	s := &Service{}
	s.Bind(h)
	before := func(context.Context, string) (func(string) (bool, error), error) {
		return func(id string) (bool, error) { return id == "owner", nil }, nil
	}
	for _, tc := range []struct {
		root, launcher, agent, id string
		unbound                   bool
	}{
		{"root", "codex", "codex", "owner", false},
		{"root", "codex", "codex", "old-node", true},
		{"root", "codex", "claude", "wrong-agent", false},
		{"root", "custom", "codex", "other-launcher", false},
		{Unsure, "codex", "codex", "unknown", false},
	} {
		runs := func(context.Context, string, string) (string, string, bool) { return tc.agent, "", tc.unbound }
		_, _, err := s.KeepStart(t.Context(), tc.root, "origin", "mac", "assistant.send", map[string]any{"launcher": tc.launcher, "new_session_id": tc.id}, runs, before)
		if err == nil {
			t.Errorf("%s should have been refused", tc.id)
		}
		if got, _ := s.VisitorKept(t.Context(), tc.id); got != "" {
			t.Errorf("claimed %s", tc.id)
		}
	}
}
