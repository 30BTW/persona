package larkxdm

import (
	"context"
	"encoding/json"
	"testing"
)

func boundAgy(context.Context, string, string) (string, string, bool) { return "agy", "", false }

func noSessions(context.Context, string) (func(string) (bool, error), error) {
	return func(string) (bool, error) { return false, nil }, nil
}

func TestVisitorAgyRequiresBinding(t *testing.T) {
	for _, method := range []string{"assistant.send", "session.start"} {
		t.Run(method, func(t *testing.T) {
			ctx := t.Context()
			s, _, _ := newTestService("auto")
			p := map[string]any{"launcher": "agy"}
			root, known, err := s.KeepStart(ctx, "visitor", "", "mac", method, p, boundAgy, noSessions)
			if err != nil {
				t.Fatal(err)
			}
			if root != "visitor" || p["visitor_bind"] == nil {
				t.Fatalf("missing visitor start: %q, %v", root, p)
			}
			if method == "session.start" && p["host"] != "agy" {
				t.Fatal("Agent could run in a terminal")
			}
			if out, err := s.KeepAnswer(ctx, root, "mac", method, p, json.RawMessage(`{"session_id":"agy-other"}`), nil, known); err == nil || out != nil {
				t.Errorf("accepted unbound ID: %s %v", out, err)
			}
		})
	}
}

// A visitor can only claim the fresh ID that its own node attests while the
// start is pending, even if two answers race or one is never received.
func TestVisitorAgyBinding(t *testing.T) {
	for _, tc := range []string{"success", "pending owner", "owner answered during lookup", "known owner", "other visitor", "unknown", "write failure", "lost answer", "different answer", "duplicate"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			s, h, rec := newTestService("auto")
			rec.FullSession = true
			store := &flakyStore{testStore: h.store}
			stopped := []string{}
			s.host = storeHost{stopHost{h, &stopped}, store}
			const id = "agy-fresh"
			var finish func(string) (bool, error)
			before := func(context.Context, string) (func(string) (bool, error), error) {
				return func(v string) (bool, error) {
					if v == id {
						switch tc {
						case "owner answered during lookup":
							_, _ = finish(v)
						case "known owner":
							return true, nil
						case "unknown":
							return false, errLost
						}
					}
					return false, nil
				}, nil
			}
			root := rec.SessionID
			p := map[string]any{"launcher": "agy", "new_session_id": root}
			_, known, err := s.KeepStart(ctx, root, "", "mac", "assistant.send", p, boundAgy, before)
			if err != nil {
				t.Fatal(err)
			}
			defer s.EndBinding(p)
			switch tc {
			case "pending owner", "owner answered during lookup":
				_, finish, _ = s.KeepStart(ctx, "", "", "mac", "session.start", map[string]any{}, nil, nil)
			case "other visitor":
				if err := s.keepStart(ctx, "other", id); err != nil {
					t.Fatal(err)
				}
			case "write failure":
				store.unsaved = true
			}
			bind := func(machine string) bool {
				raw, _ := json.Marshal(map[string]any{"start": p["visitor_bind"], "runtime_id": id})
				ok, err := s.BindVisitor(ctx, machine, raw)
				return ok && err == nil
			}
			if bind("elsewhere") {
				t.Fatal("wrong node claimed the session")
			}
			if tc == "duplicate" {
				results := make(chan bool, 2)
				for range 2 {
					go func() { results <- bind("mac") }()
				}
				if <-results == <-results {
					t.Fatal("one and only one callback must succeed")
				}
			} else {
				ok := bind("mac")
				if tc != "success" && tc != "lost answer" && tc != "different answer" {
					want := ""
					if tc == "other visitor" {
						want = "other"
					}
					if got, err := s.VisitorKept(ctx, id); ok || err != nil || got != want || rec.SessionID != root || len(stopped) != 0 {
						t.Fatalf("unsafe claim: ok=%v got=%q err=%v session=%q stops=%v", ok, got, err, rec.SessionID, stopped)
					}
					return
				}
				if !ok {
					t.Fatal("fresh ID refused")
				}
			}
			if rec.SessionID != id || !s.HasFullSession(ctx, id) || bind("mac") {
				t.Fatal("missing or repeatable first-turn binding")
			}
			answer := json.RawMessage(`{"session_id":"agy-fresh"}`)
			var sentErr error
			if tc == "lost answer" {
				answer, sentErr = nil, errLost
			}
			if tc == "different answer" {
				answer = json.RawMessage(`{"session_id":"agy-other"}`)
			}
			out, err := s.KeepAnswer(ctx, root, "mac", "assistant.send", p, answer, sentErr, known)
			if tc == "lost answer" || tc == "different answer" {
				if err == nil || out != nil {
					t.Fatalf("unexpected answer: %s, %v", out, err)
				}
			} else if err != nil || string(out) != string(answer) {
				t.Fatalf("missing answer: %s %v", out, err)
			}
			s.EndBinding(p)
			reloaded := &Service{host: s.host}
			if kept, err := reloaded.VisitorKept(ctx, id); err != nil || kept == "" || bind("mac") {
				t.Fatalf("lost visitor ownership after restart: %q, %v", kept, err)
			}
		})
	}
}

func TestVisitorAgyInvalidStarts(t *testing.T) {
	s, _, _ := newTestService("auto")
	for _, tc := range []struct {
		root, agent, host string
		unverified        bool
	}{
		{Unsure, "agy", "", false}, {"root", "agy", "", true}, {"root", "agy", "paseo", false}, {"root", "agy", "herdr", false}, {"root", "codex", "", false}, {"root", "claude", "", false},
	} {
		p := map[string]any{"launcher": "agy", "host": tc.host, "agent_type": tc.agent}
		runs := func(context.Context, string, string) (string, string, bool) { return "agy", "", tc.unverified }
		if _, _, err := s.KeepStart(t.Context(), tc.root, "from", "mac", "session.start", p, runs, noSessions); err == nil || p["visitor_bind"] != nil {
			t.Errorf("unexpectedly admitted %+v", tc)
		}
	}
}

// Two visitor starts can overlap on one machine. Only one tree may ever own
// a native ID, even if both nodes have already completed their lookups.
func TestVisitorAgyCompetingStarts(t *testing.T) {
	s, _, _ := newTestService("auto")
	ctx := t.Context()
	type claim struct {
		root string
		p    map[string]any
	}
	claims := make(chan claim, 2)
	ready, release := make(chan bool, 2), make(chan struct{})
	before := func(context.Context, string) (func(string) (bool, error), error) {
		return func(id string) (bool, error) {
			if id == "agy-shared" {
				ready <- true
				<-release
			}
			return false, nil
		}, nil
	}
	for _, root := range []string{"first", "second"} {
		p := map[string]any{"launcher": "agy", "session_id": "given-" + root}
		if _, _, err := s.KeepStart(ctx, root, "", "mac", "session.start", p, boundAgy, before); err != nil {
			t.Fatal(err)
		}
		defer s.EndBinding(p)
		go func() {
			raw, _ := json.Marshal(map[string]any{"start": p["visitor_bind"], "runtime_id": "agy-shared"})
			ok, _ := s.BindVisitor(ctx, "mac", raw)
			if !ok {
				root = ""
			}
			claims <- claim{root, p}
		}()
	}
	<-ready
	<-ready
	close(release)
	winner, other := <-claims, <-claims
	if winner.root == "" {
		winner, other = other, winner
	}
	kept, err := s.VisitorKept(ctx, "agy-shared")
	if err != nil || winner.root == "" || other.root != "" || kept != winner.root {
		t.Fatalf("competing claims: %q, %q, kept %q (%v)", winner.root, other.root, kept, err)
	}
	for _, bad := range []string{`{"session_id":"agy-shared"}`, `{"session":{"session_id":"agy-shared"},"session_id":"other"}`, `{"session":{"session_id":"agy-shared"},"existed":true}`} {
		if out, err := s.KeepAnswer(ctx, kept, "mac", "session.start", winner.p, json.RawMessage(bad), nil, nil); err == nil || out != nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

type failDMSave struct{ *testStore }

func (f failDMSave) PutSetting(ctx context.Context, key string, v any) error {
	if key == sessionsKey {
		return errLost
	}
	return f.testStore.PutSetting(ctx, key, v)
}

func TestVisitorAgyBindingInterrupted(t *testing.T) {
	for _, tc := range []string{"superseded DM", "DM save failure", "call ended", "manager restart"} {
		t.Run(tc, func(t *testing.T) {
			s, h, rec := newTestService("auto")
			ctx := t.Context()
			rec.FullSession = true
			given := rec.SessionID
			p := map[string]any{"launcher": "agy", "new_session_id": given}
			if _, _, err := s.KeepStart(ctx, given, "", "mac", "assistant.send", p, boundAgy, noSessions); err != nil {
				t.Fatal(err)
			}
			defer s.EndBinding(p)
			want := ""
			switch tc {
			case "superseded DM":
				rec.RequestID = "new-request"
			case "DM save failure":
				s.host = storeHost{stopHost{h, new([]string)}, failDMSave{h.store}}
				want = given // keep the isolation mark, grant no reply authority
			case "call ended":
				s.EndBinding(p)
			case "manager restart":
				s = &Service{host: h}
			}
			raw, _ := json.Marshal(map[string]any{"start": p["visitor_bind"], "runtime_id": "agy-interrupted"})
			if ok, err := s.BindVisitor(ctx, "mac", raw); ok || err == nil {
				t.Fatal("accepted stale or unpersisted DM")
			}
			reloaded := &Service{host: h}
			if got, err := reloaded.VisitorKept(ctx, "agy-interrupted"); err != nil || got != want || rec.SessionID != given || s.HasFullSession(ctx, "agy-interrupted") {
				t.Fatalf("unexpected ownership %q, want %q (%v)", got, want, err)
			}
		})
	}
}
