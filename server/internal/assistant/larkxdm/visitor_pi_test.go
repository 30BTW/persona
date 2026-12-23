package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPiVisitorStarts(t *testing.T) {
	ctx := t.Context()
	h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
	s := &Service{}
	s.Bind(h)
	runs := func(_ context.Context, _, launcher string) (string, string, bool) {
		return map[string]string{"pi": "pi", "pi-web": "pi", "other": "pi", "codex": "codex"}[launcher], "", true
	}
	before := func(context.Context, string) (func(string) (bool, error), error) {
		return func(id string) (bool, error) { return id == "owner", nil }, nil
	}
	for _, tc := range []struct{ method, launcher, key, answer, id string }{
		{"assistant.send", "pi-web", "new_session_id", `{"session_id":"web"}`, "web"},
		{"session.start", "pi", "session_id", `{"session":{"session_id":"terminal"}}`, "terminal"},
		{"session.start", "pi-web", "session_id", `{"session":{"session_id":"child"}}`, "child"},
	} {
		p := map[string]any{"launcher": tc.launcher}
		root, k, err := s.KeepStart(ctx, "root", "", "box", tc.method, p, runs, before)
		given, _ := p[tc.key].(string)
		if err != nil || root != "root" || given == "" {
			t.Errorf("%s %s was not prepared: %v %v", tc.method, tc.launcher, p, err)
			continue
		}
		if r, e := s.VisitorKept(ctx, given); r != root || e != nil {
			t.Fatalf("pre-registration: %q %v", r, e)
		}
		if _, e := s.KeepAnswer(ctx, root, "box", tc.method, p, json.RawMessage(tc.answer), nil, k); e != nil {
			t.Fatal(e)
		}
		restarted := &Service{}
		restarted.Bind(h)
		if r, e := restarted.VisitorKept(ctx, tc.id); r != root || e != nil {
			t.Fatalf("after restart: %q %v", r, e)
		}
	}
	for _, p := range []map[string]any{
		{"launcher": "pi", "host": "paseo"}, {"launcher": "pi", "agent_type": "claude"}, {"launcher": "pi", "agent_type": "codex"}, {"launcher": "codex", "agent_type": "pi"},
		{"launcher": "other", "agent_type": "pi"}, {"agent_type": "pi"}, {"launcher": "pi", "session_id": "owner"},
	} {
		if _, _, e := s.KeepStart(ctx, "root", "", "box", "session.start", p, runs, before); e == nil {
			t.Errorf("accepted %v", p)
		}
	}
	if _, _, e := s.KeepStart(ctx, Unsure, "parent", "box", "session.start", map[string]any{"launcher": "pi"}, runs, before); e == nil {
		t.Error("accepted uncertain origin")
	}
	unread := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, errors.New("unreadable") }, nil
	}
	if _, _, e := s.KeepStart(ctx, "root", "", "box", "session.start", map[string]any{"launcher": "pi"}, runs, unread); e == nil {
		t.Error("started without a complete snapshot")
	}
}

func TestPiVisitorConflictingAnswers(t *testing.T) {
	ctx := t.Context()
	h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
	s := &Service{}
	s.Bind(h)
	known := func(id string) (bool, error) { return id == "owner", nil }
	visitor := func(raw string) error {
		res, e := s.KeepAnswer(ctx, "root", "box", assistantwire.DeviceSessionStart, map[string]any{"launcher": "pi", "session_id": "given"}, json.RawMessage(raw), nil, known)
		if e != nil && res != nil {
			t.Fatal("refusal returned an id")
		}
		return e
	}
	for _, raw := range []string{`{}`, `null`, `{"session":{"session_id":"owner"}}`, `{"session_id":"one","session":{"session_id":"two"}}`, `{"session":{"session_id":"given"},"existed":true}`} {
		if visitor(raw) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	startOwner := func() func(string) (bool, error) {
		_, end, err := s.KeepStart(ctx, "", "", "box", "session.start", map[string]any{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return end
	}
	end := startOwner()
	_, _ = end("first")
	if visitor(`{"session":{"session_id":"first"}}`) == nil || len(*h.stopped) != 0 {
		t.Fatalf("took or stopped an existing session: %v", *h.stopped)
	}
	end = startOwner()
	const late = `{"session":{"session_id":"late"}}`
	if visitor(late) == nil || !slices.Equal(*h.stopped, []string{"box/late"}) {
		t.Fatal("ambiguous new session escaped containment")
	}
	if out, e := s.KeepAnswer(ctx, "", "box", "session.start", nil, json.RawMessage(late), nil, end); e == nil || out != nil {
		t.Fatal("late owner answer was accepted")
	}
	if r, e := s.VisitorKept(ctx, "late"); r != "" || e != nil {
		t.Fatalf("took late session as %q: %v", r, e)
	}
}

// Settle a second start after the first read the visitor book, while the
// snapshot is being checked. Only the first completed claim may keep the ID.
func TestPiVisitorInterleavedClaims(t *testing.T) {
	h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
	s := &Service{}
	s.Bind(h)
	answer := func(root string, known func(string) (bool, error)) error {
		_, err := s.KeepAnswer(t.Context(), root, "box", "session.start", map[string]any{"launcher": "pi", "session_id": "given-" + root}, json.RawMessage(`{"session":{"session_id":"shared"}}`), nil, known)
		return err
	}
	err := answer("second", func(string) (bool, error) {
		if e := answer("first", func(string) (bool, error) { return false, nil }); e != nil {
			t.Fatal(e)
		}
		return false, nil
	})
	if root, e := s.VisitorKept(t.Context(), "shared"); err == nil || root != "first" || e != nil || len(*h.stopped) != 0 {
		t.Fatalf("reassigned a settled session: %s %v %v", root, err, e)
	}
}

func TestPiVisitorFailureContainment(t *testing.T) {
	for _, failure := range []string{"reservation", "claim", "send", "lost answer"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			st := &flakyStore{testStore: &testStore{}}
			h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
			s := &Service{}
			s.Bind(h)
			if err := st.PutSetting(ctx, sessionsKey, map[string]*record{"dm": {
				FullSession: true, MachineID: "box", SessionID: "given", State: stateAsked,
			}}); err != nil {
				t.Fatal(err)
			}
			p := map[string]any{"launcher": "pi-web", "new_session_id": "given", "text": "first turn"}
			st.unsaved = failure == "reservation"
			root, known, err := s.KeepStart(ctx, "given", "", "box", "assistant.send", p,
				func(context.Context, string, string) (string, string, bool) { return "pi", "", true },
				func(context.Context, string) (func(string) (bool, error), error) {
					return func(id string) (bool, error) { return id == "given", nil }, nil
				})
			if failure == "reservation" {
				if err == nil || root != "" || len(h.starts) != 0 {
					t.Fatal("allowed an unsaved reservation")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			start := s.PrepareVisitorStart(root, p).(map[string]any)
			if start["text"] != nil || p["text"] != "first turn" {
				t.Fatal("first input exposed or discarded")
			}
			st.unsaved = failure == "claim"
			h.sendErr = errLost
			var callErr error
			if failure == "lost answer" {
				callErr = context.DeadlineExceeded
			}
			out, err := s.KeepAnswer(ctx, root, "box", "assistant.send", p, json.RawMessage(`{"session_id":"actual"}`), callErr, known)
			if err == nil || out != nil || (len(h.starts) == 1) != (failure == "send") {
				t.Fatalf("failure returned an answer or delivered input: %v %v %v", out, err, h.starts)
			}
			if failure == "lost answer" && len(*h.stopped) != 0 || failure != "lost answer" && !slices.Equal(*h.stopped, []string{"box/actual"}) {
				t.Fatalf("stopped wrong session: %v", *h.stopped)
			}
			st.unsaved = false
			after := &Service{}
			after.Bind(h)
			if s.HasFullSession(ctx, "actual") || after.HasFullSession(ctx, "actual") || !after.HasFullSession(ctx, "given") {
				t.Fatal("failed launch retained the DM reply target")
			}
			if kept, e := after.VisitorKept(ctx, "actual"); e != nil || (kept == "given") != (failure == "send") {
				t.Fatalf("visitor containment after restart: %q %v", kept, e)
			}
		})
	}
}
