package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A runtime that takes the id it is given runs a visitor's session under that id and no other.
func TestVisitorStartsOnRuntimesThatTakeAnID(t *testing.T) {
	ctx, send, start := t.Context(), assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionStart
	world := func() (*Service, *stopHost) {
		h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
		s := &Service{}
		s.Bind(h, WithWorkspaceHost(h))
		return s, h
	}
	able := true
	runs := func(_ context.Context, _, launcher string) (string, string, bool) {
		if able && slices.Contains([]string{"hermes", "kiro", "opencode"}, launcher) {
			return launcher, "", false
		}
		return launcher, "", launcher != "claude"
	}
	type look = func(string) (bool, error)
	before := func(context.Context, string) (look, error) {
		return func(id string) (bool, error) { return id == "owner", nil }, nil
	}
	answer := func(method, id string) json.RawMessage {
		if method == start {
			return json.RawMessage(`{"session":{"session_id":"` + id + `"}}`)
		}
		return json.RawMessage(`{"session_id":"` + id + `"}`)
	}
	for _, c := range []struct {
		name, method, runtime string
		p                     map[string]any
	}{
		{"an Agent on Hermes", start, "hermes", map[string]any{"launcher": "hermes"}},
		{"an Agent on Kiro", start, "kiro", map[string]any{"launcher": "kiro", "visitor_runtime": "said by the caller"}},
		{"a conversation on Kiro", send, "kiro", map[string]any{"launcher": "kiro"}},
		{"a conversation on OpenCode", send, "opencode", map[string]any{"launcher": "opencode"}},
	} {
		s, h := world()
		key, _ := startIDField(c.method)
		ask := func() (string, func(string) (json.RawMessage, error)) {
			t.Helper()
			p := maps.Clone(c.p)
			root, known, err := s.KeepStart(ctx, "root", "", "box", c.method, p, runs, before)
			given, _ := p[key].(string)
			if err != nil || root != "root" || given == "" || p["visitor_runtime"] != c.runtime {
				t.Fatalf("%s: %v kept under %q: %v", c.name, p, root, err)
			}
			if r, err := s.VisitorKept(ctx, given); r != "root" || err != nil {
				t.Fatalf("%s: %s is not the visitor's before the computer is asked: %q %v", c.name, given, r, err)
			}
			return given, func(id string) (json.RawMessage, error) {
				return s.KeepAnswer(ctx, root, "box", c.method, p, answer(c.method, id), nil, known)
			}
		}
		given, answered := ask()
		if (c.method == send) != strings.HasPrefix(given, c.runtime+"-") {
			t.Errorf("%s: under %s", c.name, given)
		}
		if res, err := answered(given); err != nil || res == nil {
			t.Errorf("%s: refused under the id it was given: %v", c.name, err)
		}
		for _, id := range []string{"another", "owner", ""} {
			_, answered = ask()
			if res, err := answered(id); err == nil || res != nil {
				t.Errorf("%s: took the answer %q", c.name, id)
			}
			if r, err := s.VisitorKept(ctx, id); r != "" || err != nil {
				t.Errorf("%s: kept %q as %q: %v", c.name, id, r, err)
			}
		}
		if !slices.Equal(*h.stopped, []string{"box/another"}) {
			t.Errorf("%s: stopped %v, not only the session it did not ask for", c.name, *h.stopped)
		}
	}

	s, _ := world()
	refused := func(name, root, method string, p map[string]any, before func(context.Context, string) (look, error)) {
		t.Helper()
		if _, _, err := s.KeepStart(ctx, root, "parent", "box", method, p, runs, before); err == nil {
			t.Errorf("%s was sent: %v", name, p)
		}
	}
	unread := func(context.Context, string) (look, error) {
		return func(string) (bool, error) { return false, errors.New("unreadable") }, nil
	}
	refused("a start whose conversation cannot be told", Unsure, start, map[string]any{"launcher": "hermes"}, before)
	refused("a start beside sessions that cannot be read", "root", start, map[string]any{"launcher": "hermes"}, unread)
	refused("a start under an id already known", "root", start, map[string]any{"launcher": "hermes", "session_id": "owner"}, before)
	refused("a conversation on a runtime that has none", "root", send, map[string]any{"launcher": "hermes"}, before)
	refused("an Agent on OpenCode, whose Agents share a process", "root", start, map[string]any{"launcher": "opencode"}, before)
	refused("a start in a terminal", "root", start, map[string]any{"launcher": "kiro", "in_pane": "p1"}, before)
	refused("a start in another engine", "root", start, map[string]any{"launcher": "hermes", "host": "paseo"}, before)
	able = false
	if _, _, err := s.KeepStart(ctx, "root", "parent", "box", send, map[string]any{"launcher": "opencode"}, runs, before); !errors.Is(err, ErrNodeNeedsVisitorUpdate) {
		t.Errorf("a conversation on OpenCode on a computer that cannot hold it to its id: %v", err)
	}
	for _, p := range []map[string]any{{"launcher": "hermes"}, {"launcher": "kiro"}} {
		if _, _, err := s.KeepStart(ctx, "root", "parent", "box", start, p, runs, before); !errors.Is(err, ErrNodeNeedsVisitorUpdate) {
			t.Errorf("%v on a computer that cannot hold it to its id: %v", p, err)
		}
	}
}

// A computer whose system does not tell a session's process refuses the start. The visitor's Agent or conversation is told
// why in the reader's language, and so is the visitor in their chat.
func TestAVisitorsStartThatTheSystemRefusesSaysWhy(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for method, launcher := range map[string]string{assistantwire.DeviceSessionStart: "hermes", assistantwire.DeviceAssistantSend: "kiro"} {
			h := &stopHost{testHost: &testHost{store: &testStore{}, lang: lang}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))
			p := map[string]any{"launcher": launcher}
			root, known, err := s.KeepStart(t.Context(), "root", "", "box", method, p,
				func(context.Context, string, string) (string, string, bool) { return launcher, "", false },
				func(context.Context, string) (func(string) (bool, error), error) {
					return func(string) (bool, error) { return false, nil }, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.KeepAnswer(t.Context(), root, "box", method, p, nil, &rpc.Error{Code: codeVisitorSystem, Message: "in English"}, known)
			want := i18n.T(lang, "rpc-errors.visitor_system_unsupported", i18n.Args{"launcher": launcher})
			if re := told(t, err); res != nil || re.Code != codeVisitorSystem || re.Message != want || strings.Contains(want, "rpc-errors") {
				t.Errorf("%s in %s is answered %+v, want %q", method, lang, re, want)
			}
			if key := startRefusalKey(refusalCode(err)); i18n.T(lang, key) == key || key == "" {
				t.Errorf("the visitor is told %q in %s", key, lang)
			}
		}
	}
}

// The same start asked again under its id goes on: whether the computer refused it before anything ran, or it runs there and
// only its answer was lost, also once the manager started again. Under that id nothing else is started: not another
// visitor's, not one whose session was stopped, nor one of an id that was given to the owner's start or is known already.
func TestAVisitorsStartIsAskedAgain(t *testing.T) {
	ctx, send, start := t.Context(), assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionStart
	runs := func(_ context.Context, _, launcher string) (string, string, bool) { return launcher, "", false }
	for _, c := range []struct {
		name, method, launcher, id string // id: as the caller names it ("" none)
	}{
		{"an Agent on Hermes", start, "hermes", "chosen-1"}, {"an Agent on Kiro", start, "kiro", "chosen-1"}, {"an Agent under the hub's id", start, "hermes", ""},
		{"a conversation on Kiro", send, "kiro", "chosen-1"}, {"a conversation under the hub's id", send, "kiro", ""},
	} {
		h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
		s := &Service{}
		s.Bind(h, WithWorkspaceHost(h))
		there := map[string]bool{"owner": true}
		before := func(context.Context, string) (func(string) (bool, error), error) {
			return func(id string) (bool, error) { return there[id], nil }, nil
		}
		key, _ := startIDField(c.method)
		request := func(id string) map[string]any {
			p := map[string]any{"launcher": c.launcher}
			if id != "" {
				p[key] = id
			}
			return p
		}
		keep := func(s *Service, root string, p map[string]any) (func(string) (bool, error), error) {
			got, known, err := s.KeepStart(ctx, root, "", "box", c.method, p, runs, before)
			if err == nil && got != root {
				t.Fatalf("%s: kept under %q", c.name, got)
			}
			return known, err
		}
		p := request(c.id)
		if _, err := keep(s, "root", p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		given, _ := p[key].(string)
		again := func(when string, s *Service, id string) {
			t.Helper()
			p := request(id)
			known, err := keep(s, "root", p)
			if err != nil || p[key] != given {
				t.Errorf("%s, %s: under %v, %v", c.name, when, p[key], err)
				return
			}
			answer := map[string]string{start: `{"session":{"session_id":"` + given + `"}}`, send: `{"session_id":"` + given + `","existed":true}`}[c.method]
			if res, err := s.KeepAnswer(ctx, "root", "box", c.method, p, json.RawMessage(answer), nil, known); err != nil || res == nil {
				t.Errorf("%s, %s: its answer was refused: %v", c.name, when, err)
			}
		}
		again("refused before it ran", s, given)
		if c.id != "" {
			again("named as at first", s, c.id)
		}
		there[given] = true
		again("its answer was lost", s, given)
		later := &Service{}
		later.Bind(h, WithWorkspaceHost(h))
		again("after the manager started again", later, given)
		if _, err := keep(s, "another", request(given)); err == nil {
			t.Errorf("%s: another visitor's start went on under its id", c.name)
		}
		if len(*h.stopped) > 0 {
			t.Errorf("%s: stopped %v", c.name, *h.stopped)
		}
		s.starts.owners(h, func(now time.Time) bool { made(&s.starts.Stopped)[given] = now; return true })
		if _, err := keep(s, "root", request(given)); err == nil {
			t.Errorf("%s: went on under the id of a session that was stopped", c.name)
		}
		if _, _, err := s.KeepStart(ctx, "", "", "box", c.method, request("kiro-owners"), runs, before); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"kiro-owners", "owner"} {
			if there["kiro-owner"] = true; c.method == send && id == "owner" {
				id = "kiro-owner"
			}
			if _, err := keep(s, "root", request(id)); err == nil {
				t.Errorf("%s: went on under %s, which is the owner's", c.name, id)
			}
		}
	}
}

// A visitor's start that certainly reached no computer can be made again under the same id.
// Once KeepStart hands a start out on a launcher that picks its own id (Codex, Antigravity, Pi),
// retrying under that same id must be refused even while the outcome is unknown.
func TestVisitorStartRefusedBeforeDispatchCanRetryUnderSameID(t *testing.T) {
	ctx := t.Context()
	send, start := assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string, ownID bool) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			if launcher == "pi" || launcher == "pi-web" {
				return "pi", "", true
			}
			return launcher, "", ownID
		}
	}
	unreadRuns := func(context.Context, string, string) (string, string, bool) {
		return models.UnreadLauncher, "", false
	}
	beforeErr := func(context.Context, string) (func(string) (bool, error), error) {
		return nil, errLost
	}
	knownNil := func(context.Context, string) (func(string) (bool, error), error) {
		return nil, nil
	}
	knownErr := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, errLost }, nil
	}

	type launcherCase struct {
		name      string
		method    string
		launcher  string
		id        string
		picksOwn  bool
		retrySame bool // true for runtimes that take the hub's id
	}
	cases := []launcherCase{
		{name: "codex agent", method: start, launcher: "codex", id: "codex-a1", picksOwn: true},
		{name: "codex conversation", method: send, launcher: "codex", id: "codex-c1", picksOwn: true},
		{name: "agy agent", method: start, launcher: "agy", id: "agy-a1", picksOwn: true},
		{name: "pi agent", method: start, launcher: "pi", id: "pi-a1", picksOwn: true},
		{name: "kiro agent", method: start, launcher: "kiro", id: "kiro-a1", retrySame: true},
		{name: "kiro conversation unprefixed", method: send, launcher: "kiro", id: "chosen-1", retrySame: true},
		{name: "opencode conversation unprefixed", method: send, launcher: "opencode", id: "chosen-oc-1", retrySame: true},
		{name: "hermes agent", method: start, launcher: "hermes", id: "hermes-a1", retrySame: true},
		{name: "claude agent", method: start, launcher: "claude", id: "claude-a1", retrySame: true},
	}

	refusals := []string{
		"unread launcher",
		"before error",
		"unsupported host",
		"unsure from nowhere",
		"store write failure",
		"known error",
		"known nil",
		"outdated node",
		"owner starting during agy bind",
	}

	for _, lc := range cases {
		for _, refusal := range refusals {
			if (refusal == "known error" || refusal == "known nil") && lc.launcher == "claude" {
				continue
			}
			if refusal == "outdated node" && lc.launcher != "kiro" && lc.launcher != "hermes" && lc.launcher != "codex" && lc.launcher != "opencode" {
				continue
			}
			if refusal == "owner starting during agy bind" && lc.launcher != "agy" {
				continue
			}
			if refusal == "unsupported host" && lc.method == send {
				continue
			}
			t.Run(lc.name+"/"+refusal, func(t *testing.T) {
				st := &flakyStore{testStore: &testStore{}}
				h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
				s := &Service{newID: h.allocSessionID}
				s.Bind(h, WithWorkspaceHost(h))

				key, _ := startIDField(lc.method)
				mkParams := func() map[string]any {
					return map[string]any{"launcher": lc.launcher, key: lc.id}
				}
				root := "root"
				runs := runsFor(lc.launcher, false)
				before := noKnown
				p := mkParams()
				var finishOwner func(string) (bool, error)

				switch refusal {
				case "unread launcher":
					runs = unreadRuns
				case "before error":
					before = beforeErr
				case "unsupported host":
					p["host"] = "paseo"
				case "unsure from nowhere":
					root = Unsure
				case "store write failure":
					st.unsaved = true
				case "known error":
					before = knownErr
				case "known nil":
					before = knownNil
				case "outdated node":
					runs = runsFor(lc.launcher, true)
				case "owner starting during agy bind":
					_, finishOwner, _ = s.KeepStart(ctx, "", "", "mac", start, map[string]any{}, nil, nil)
				}

				if _, _, err := s.KeepStart(ctx, root, "", "mac", lc.method, p, runs, before); err == nil {
					t.Fatalf("expected pre-dispatch refusal (%s), got nil", refusal)
				}
				effectiveID := lc.id
				if lc.method == send && (lc.launcher == "kiro" || lc.launcher == "opencode") && !strings.HasPrefix(lc.id, lc.launcher+"-") {
					effectiveID = lc.launcher + "-" + lc.id
				}
				for _, checkID := range []string{lc.id, effectiveID} {
					if gave, err := s.starts.gave(s.host, checkID); err != nil || gave {
						t.Fatalf("refused start poisoned Given[%q]: gave=%v err=%v", checkID, gave, err)
					}
					if kept, err := s.VisitorKept(ctx, checkID); err != nil || kept != "" {
						t.Fatalf("refused start kept %q as %q (err=%v)", checkID, kept, err)
					}
				}

				// Clear the refusal condition and retry under the exact same id.
				st.unsaved = false
				if finishOwner != nil {
					_, _ = finishOwner("")
				}
				retryP := mkParams()
				gotRoot, _, err := s.KeepStart(ctx, "root", "", "mac", lc.method, retryP, runsFor(lc.launcher, false), noKnown)
				if err != nil || gotRoot != "root" {
					t.Fatalf("retry after %s failed under same id %q: root=%q err=%v", refusal, lc.id, gotRoot, err)
				}
				if lc.launcher == "agy" {
					s.EndBinding(retryP)
				}

				// Now the start was accepted by KeepStart (dispatched / unknown outcome).
				// Launchers that pick their own id must reject a second start under the same id,
				// both immediately and after a manager restart.
				if lc.picksOwn {
					if _, _, err := s.KeepStart(ctx, "root", "", "mac", lc.method, mkParams(), runsFor(lc.launcher, false), noKnown); err == nil {
						t.Fatalf("launcher %s allowed reusing id %q after KeepStart committed", lc.launcher, lc.id)
					}
					restarted := &Service{newID: h.allocSessionID}
					restarted.Bind(h, WithWorkspaceHost(h))
					if _, _, err := restarted.KeepStart(ctx, "root", "", "mac", lc.method, mkParams(), runsFor(lc.launcher, false), noKnown); err == nil {
						t.Fatalf("launcher %s allowed reusing id %q after restart", lc.launcher, lc.id)
					}
				} else if lc.retrySame {
					if _, _, err := s.KeepStart(ctx, "root", "", "mac", lc.method, mkParams(), runsFor(lc.launcher, false), noKnown); err != nil {
						t.Fatalf("given/claude launcher %s refused same-root retry under %q: %v", lc.launcher, lc.id, err)
					}
				}
			})
		}
	}

	// Also verify hub-allocated IDs on launchers that pick their own id cannot be reused after commit.
	for _, launcher := range []string{"codex", "agy", "pi"} {
		t.Run("allocated id cannot be reused/"+launcher, func(t *testing.T) {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))
			p := map[string]any{"launcher": launcher}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor(launcher, false), noKnown); err != nil {
				t.Fatal(err)
			}
			allocated, _ := p["session_id"].(string)
			if allocated == "" {
				t.Fatal("expected allocated session_id")
			}
			if launcher == "agy" {
				s.EndBinding(p)
			}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": allocated}, runsFor(launcher, false), noKnown); err == nil {
				t.Fatalf("%s reused hub-allocated id %q after commit", launcher, allocated)
			}
		})
	}
}

// Concurrent KeepStart calls under the exact same id must serialize cleanly:
// two valid calls on own-id launchers produce at most one winner, and a refused caller
// never clears a reservation owned by a concurrent valid or owner start.
func TestVisitorStartConcurrentSameID(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			if launcher == "pi" {
				return "pi", "", true
			}
			return launcher, "", false
		}
	}

	for _, launcher := range []string{"codex", "agy", "pi"} {
		for _, sameRoot := range []bool{true, false} {
			name := launcher + "/different-root"
			if sameRoot {
				name = launcher + "/same-root"
			}
			t.Run("two valid race/"+name, func(t *testing.T) {
				h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
				s := &Service{}
				s.Bind(h, WithWorkspaceHost(h))

				var barrier sync.WaitGroup
				barrier.Add(2)
				before := func(context.Context, string) (func(string) (bool, error), error) {
					barrier.Done()
					barrier.Wait()
					return func(string) (bool, error) { return false, nil }, nil
				}
				roots := [2]string{"root-a", "root-b"}
				if sameRoot {
					roots = [2]string{"root-a", "root-a"}
				}
				var errs [2]error
				var wg sync.WaitGroup
				for i := range 2 {
					wg.Go(func() {
						p := map[string]any{"launcher": launcher, "session_id": "race-id"}
						_, _, errs[i] = s.KeepStart(ctx, roots[i], "", "mac", start, p, runsFor(launcher), before)
						if errs[i] == nil && launcher == "agy" {
							s.EndBinding(p)
						}
					})
				}
				wg.Wait()
				if (errs[0] == nil) == (errs[1] == nil) {
					t.Fatalf("expected exactly one winner for %s, got errs=%v", name, errs)
				}
				if _, _, err := s.KeepStart(ctx, "root-a", "", "mac", start, map[string]any{"launcher": launcher, "session_id": "race-id"}, runsFor(launcher), noKnown); err == nil {
					t.Fatalf("third start succeeded after %s race already committed", name)
				}
			})
		}
	}

	t.Run("refused call racing valid call never clears reservation", func(t *testing.T) {
		for _, launcher := range []string{"codex", "agy"} {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))

			// Enter the refused call BEFORE the valid call starts, hold it inside runs()
			// until the valid call has committed, then let the refused call return UnreadLauncher.
			refuseEntered := make(chan struct{})
			validCommitted := make(chan struct{})
			refuseDone := make(chan error, 1)
			go func() {
				_, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": "shared-id"},
					func(context.Context, string, string) (string, string, bool) {
						close(refuseEntered)
						<-validCommitted
						return models.UnreadLauncher, "", false
					}, noKnown)
				refuseDone <- err
			}()
			<-refuseEntered
			p := map[string]any{"launcher": launcher, "session_id": "shared-id"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor(launcher), noKnown); err != nil {
				t.Fatalf("%s valid start failed: %v", launcher, err)
			}
			close(validCommitted)
			if err := <-refuseDone; err == nil {
				t.Fatalf("%s refused start unexpectedly succeeded", launcher)
			}
			if launcher == "agy" {
				s.EndBinding(p)
			}
			if gave, err := s.starts.gave(s.host, "shared-id"); err != nil || !gave {
				t.Fatalf("%s refused call cleared Given: gave=%v err=%v", launcher, gave, err)
			}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": "shared-id"}, runsFor(launcher), noKnown); err == nil {
				t.Fatalf("%s allowed reuse after concurrent refusal", launcher)
			}
		}
	})

	t.Run("refused visitor racing owner start never clears owner reservation", func(t *testing.T) {
		h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
		s := &Service{}
		s.Bind(h, WithWorkspaceHost(h))

		refuseEntered := make(chan struct{})
		ownerCommitted := make(chan struct{})
		var wg sync.WaitGroup
		var ownerErr, visitorErr error
		wg.Go(func() {
			_, _, visitorErr = s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "owner-race-id"},
				func(context.Context, string, string) (string, string, bool) {
					close(refuseEntered)
					<-ownerCommitted
					return models.UnreadLauncher, "", false
				}, noKnown)
		})
		wg.Go(func() {
			<-refuseEntered
			_, finish, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "owner-race-id"}, runsFor("codex"), noKnown)
			ownerErr = err
			close(ownerCommitted)
			if finish != nil {
				_, _ = finish("")
			}
		})
		wg.Wait()
		if ownerErr != nil || visitorErr == nil {
			t.Fatalf("unexpected outcomes: ownerErr=%v visitorErr=%v", ownerErr, visitorErr)
		}
		if gave, err := s.starts.gave(s.host, "owner-race-id"); err != nil || !gave {
			t.Fatalf("owner reservation lost: gave=%v err=%v", gave, err)
		}
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "owner-race-id"}, runsFor("codex"), noKnown); err == nil {
			t.Fatal("visitor start reused owner-reserved id")
		}
	})

	t.Run("valid visitor and owner with same explicit id are mutually exclusive", func(t *testing.T) {
		for _, order := range []string{"owner-first", "visitor-first"} {
			t.Run(order, func(t *testing.T) {
				h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
				s := &Service{}
				s.Bind(h, WithWorkspaceHost(h))

				const id = "owner-vs-visitor"
				if order == "owner-first" {
					// Hold visitor inside before() until owner commits, then let visitor attempt commit.
					visitorEntered := make(chan struct{})
					ownerCommitted := make(chan struct{})
					var visitorErr error
					var wg sync.WaitGroup
					wg.Go(func() {
						_, _, visitorErr = s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": id},
							runsFor("codex"), func(context.Context, string) (func(string) (bool, error), error) {
								close(visitorEntered)
								<-ownerCommitted
								return func(string) (bool, error) { return false, nil }, nil
							})
					})
					<-visitorEntered
					_, ownerFinish, ownerErr := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex", "session_id": id}, runsFor("codex"), noKnown)
					close(ownerCommitted)
					wg.Wait()
					if ownerErr != nil || visitorErr == nil {
						t.Fatalf("owner-first expected owner ok + visitor refused, got ownerErr=%v visitorErr=%v", ownerErr, visitorErr)
					}
					// Owner answering under a distinct native thread id succeeds cleanly.
					if res, err := s.KeepAnswer(ctx, "", "mac", start, map[string]any{"session_id": id},
						json.RawMessage(`{"session":{"session_id":"native-owner-t1"}}`), nil, ownerFinish); err != nil || res == nil {
						t.Fatalf("owner answer under distinct native thread failed: %v", err)
					}
					if kept, err := s.VisitorKept(ctx, id); err != nil || kept != "" {
						t.Fatalf("refused visitor start kept id: %q %v", kept, err)
					}
				} else {
					// Visitor commits first, then owner tries to start with the same explicit id.
					visitorP := map[string]any{"launcher": "codex", "session_id": id}
					if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, visitorP, runsFor("codex"), noKnown); err != nil {
						t.Fatalf("visitor-first start failed: %v", err)
					}
					if _, _, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex", "session_id": id}, runsFor("codex"), noKnown); err == nil {
						t.Fatal("owner start unexpectedly succeeded for an explicit id already owned by a visitor")
					}
					// Owner starts without an explicit id remain unaffected.
					if _, finish, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex"}, runsFor("codex"), noKnown); err != nil {
						t.Fatalf("unkeyed owner start failed: %v", err)
					} else if finish != nil {
						_, _ = finish("")
					}
				}
			})
		}
	})
}

// When readOwners or startsKey load fails transiently and then recovers, a genuinely fresh id
// refused during the outage can be retried, while ids already persisted in saved Given, Stopped,
// or visitorStarts on disk remain rejected once readable.
func TestVisitorStartReadOwnersFailureAndRecovery(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			if launcher == "pi" {
				return "pi", "", true
			}
			return launcher, "", false
		}
	}

	t.Run("ownersKey outage and recovery", func(t *testing.T) {
		store := &ownerBookDown{testStore: &testStore{}}
		boot := func() *Service {
			h := storeHost{stopHost{testHost: &testHost{store: store.testStore}, stopped: &[]string{}}, store}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))
			return s
		}
		seed := boot()
		if _, finish, err := seed.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "saved-owner"}, runsFor("codex"), noKnown); err != nil {
			t.Fatal(err)
		} else if finish != nil {
			_, _ = finish("")
		}
		seed.starts.owners(seed.host, func(now time.Time) bool {
			made(&seed.starts.Stopped)["saved-stopped"] = now
			return true
		})

		// Restart with ownersKey unreadable: every launcher (including Claude with an explicit id)
		// must reject rather than claim an id that may be in persisted Given/Stopped.
		store.down = true
		s := boot()
		for _, launcher := range []string{"codex", "agy", "kiro", "pi", "claude"} {
			for _, id := range []string{"fresh-" + launcher, "saved-owner", "saved-stopped"} {
				if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": id}, runsFor(launcher), noKnown); err == nil {
					t.Fatalf("%s/%s unexpectedly succeeded while ownersKey was unreadable", launcher, id)
				}
			}
		}
		// A fresh hub-allocated Claude id (no caller-supplied id) keeps existing degradation behavior.
		autoClaude := map[string]any{"launcher": "claude"}
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, autoClaude, runsFor("claude"), noKnown); err != nil {
			t.Fatalf("claude with fresh hub-allocated id failed while ownersKey was down: %v", err)
		}

		// Recover ownersKey readability.
		store.down = false
		for _, launcher := range []string{"codex", "agy", "kiro", "pi", "claude"} {
			for _, blocked := range []string{"saved-owner", "saved-stopped"} {
				if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": blocked}, runsFor(launcher), noKnown); err == nil {
					t.Fatalf("%s reused persisted %s after readOwners recovered", launcher, blocked)
				}
			}
		}
		for _, launcher := range []string{"codex", "agy", "kiro", "pi", "claude"} {
			id := "fresh-" + launcher
			p := map[string]any{"launcher": launcher, "session_id": id}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor(launcher), noKnown); err != nil {
				t.Fatalf("%s could not retry fresh id %q after readOwners recovered: %v", launcher, id, err)
			}
			if launcher == "agy" {
				s.EndBinding(p)
			}
			if launcher == "codex" || launcher == "agy" || launcher == "pi" {
				if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": id}, runsFor(launcher), noKnown); err == nil {
					t.Fatalf("%s allowed reusing %q after it committed", launcher, id)
				}
			}
		}
	})

	t.Run("startsKey only outage and recovery", func(t *testing.T) {
		// Seed ONLY startsKey (no ownersKey/Given entry) so Given cannot mask a startsKey read failure.
		base := &testStore{}
		if err := base.PutSetting(ctx, startsKey, map[string]string{"already-kept": "root"}); err != nil {
			t.Fatal(err)
		}
		st := &startsBookDown{testStore: base, down: true}
		boot := func() *Service {
			h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))
			return s
		}
		s := boot()
		for _, id := range []string{"fresh-after-starts-down", "already-kept"} {
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": id}, runsFor("codex"), noKnown); err == nil {
				t.Fatalf("codex/%s succeeded while startsKey was down", id)
			}
		}
		st.down = false
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "already-kept"}, runsFor("codex"), noKnown); err == nil {
			t.Fatal("codex reused already-kept id from startsKey after recovery")
		}
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "fresh-after-starts-down"}, runsFor("codex"), noKnown); err != nil {
			t.Fatalf("codex could not retry fresh id after startsKey recovered: %v", err)
		}
	})

	t.Run("owner start during readOwners outage flushes on recovery before restart", func(t *testing.T) {
		store := &ownerBookDown{testStore: &testStore{}, down: true}
		boot := func() *Service {
			h := storeHost{stopHost{testHost: &testHost{store: store.testStore}, stopped: &[]string{}}, store}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))
			return s
		}
		s := boot()
		// Unkeyed owner start while ownersKey is unreadable: kept in memory & marked dirty.
		if _, finish, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex"}, runsFor("codex"), noKnown); err != nil || finish == nil {
			t.Fatalf("unkeyed owner start failed during ownersKey outage: %v", err)
		}
		// Explicit-id owner start while ownersKey is unreadable must fail closed (cannot verify RawAlias).
		if _, _, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "codex", "session_id": "owner-explicit-outage"}, runsFor("codex"), noKnown); err == nil {
			t.Fatal("explicit-id owner start succeeded while ownersKey was unreadable")
		}
		// Storage recovers. A visitor check triggers readOwners, flushing dirty ownerBook even if agy is refused.
		store.down = false
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "agy", "session_id": "blocked-before-restart"}, runsFor("agy"), noKnown); err == nil {
			t.Fatal("agy binding allowed while in-memory owner start on mac was under way")
		}
		// Manager restarts before owner answers: persisted Owners must survive.
		restarted := boot()
		if _, _, err := restarted.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "agy", "session_id": "another-fresh"}, runsFor("agy"), noKnown); err == nil {
			t.Fatal("agy binding allowed while persisted owner start on mac was still under way after restart")
		}
	})

	t.Run("owner explicit raw id refused during ownersKey outage after restart", func(t *testing.T) {
		store := &ownerBookDown{testStore: &testStore{}}
		boot := func() *Service {
			h := storeHost{stopHost{testHost: &testHost{store: store.testStore}, stopped: &[]string{}}, store}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))
			return s
		}
		s := boot()
		// Visitor commits Kiro conversation with raw caller ID -> persists startsKey["kiro-raw-outage"] and RawAlias["raw-outage"].
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", assistantwire.DeviceAssistantSend, map[string]any{"launcher": "kiro", "new_session_id": "raw-outage"}, runsFor("kiro"), noKnown); err != nil {
			t.Fatalf("visitor kiro start failed: %v", err)
		}
		// Restart with ONLY ownersKey unreadable: explicit-id owner start for "raw-outage" must fail closed.
		store.down = true
		restarted := boot()
		if _, _, err := restarted.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "claude", "session_id": "raw-outage"}, runsFor("claude"), noKnown); err == nil {
			t.Fatal("owner explicit raw id bypassed persisted RawAlias while ownersKey was unreadable after restart")
		}
		// Once ownersKey recovers, RawAlias explicitly blocks the owner from claiming "raw-outage".
		store.down = false
		if _, _, err := restarted.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "claude", "session_id": "raw-outage"}, runsFor("claude"), noKnown); err == nil {
			t.Fatal("owner explicit raw id bypassed persisted RawAlias after ownersKey recovered")
		}
	})
}

type startsBookDown struct {
	*testStore
	down bool
}

func (s *startsBookDown) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.down && key == startsKey {
		return false, errLost
	}
	return s.testStore.Setting(ctx, key, out)
}

func (s *startsBookDown) PutSetting(ctx context.Context, key string, v any) error {
	if s.down && key == startsKey {
		return errLost
	}
	return s.testStore.PutSetting(ctx, key, v)
}

type writeThenErrStore struct {
	*testStore
	errOnPut bool
}

func (w *writeThenErrStore) PutSetting(ctx context.Context, key string, v any) error {
	err := w.testStore.PutSetting(ctx, key, v)
	if err != nil {
		return err
	}
	if w.errOnPut && key == startsKey {
		return errLost
	}
	return nil
}

// atomicTestStore implements batchStore (PutSettings) atomically like *db.DB, with hooks to simulate
// ambiguous write-then-error (mutation landed) and definite cross-manager lease loss (another manager
// committed the same id -> root with a different nonce).
type atomicTestStore struct {
	*testStore
	errAfterCommit bool
	onPutSettings  func(values map[string]any) error
}

func (a *atomicTestStore) PutSettings(_ context.Context, values map[string]any) error {
	if a.onPutSettings != nil {
		if err := a.onPutSettings(values); err != nil {
			return err
		}
	}
	encoded := make(map[string]json.RawMessage, len(values))
	for k, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		encoded[k] = raw
	}
	a.testStore.mu.Lock()
	if a.testStore.settings == nil {
		a.testStore.settings = map[string]json.RawMessage{}
	}
	for k, raw := range encoded {
		a.testStore.settings[k] = raw
	}
	a.testStore.mu.Unlock()
	if a.errAfterCommit {
		return errLost
	}
	return nil
}

// Kiro and OpenCode conversations prefix caller-supplied ids with "<agent>-". Both the raw caller id
// and the prefixed runtime id must be checked for conflicts and recorded together on commit, and
// neither may be written on refusal.
func TestVisitorStartPrefixedRawIDProtection(t *testing.T) {
	ctx := t.Context()
	send, start := assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			return launcher, "", false
		}
	}

	for _, rt := range []string{"kiro", "opencode"} {
		t.Run(rt+"/owner raw blocks prefixed visitor", func(t *testing.T) {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))

			if _, finish, err := s.KeepStart(ctx, "", "", "mac", send, map[string]any{"launcher": "claude", "new_session_id": "raw-1"}, runsFor("claude"), noKnown); err != nil {
				t.Fatal(err)
			} else if finish != nil {
				_, _ = finish("")
			}
			p := map[string]any{"launcher": rt, "new_session_id": "raw-1"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", send, p, runsFor(rt), noKnown); err == nil {
				t.Fatalf("%s accepted raw-1 already given to owner", rt)
			}
			if kept, err := s.VisitorKept(ctx, rt+"-raw-1"); err != nil || kept != "" {
				t.Fatalf("refused %s kept %s-raw-1 as %q", rt, rt, kept)
			}
		})

		t.Run(rt+"/stopped raw blocks prefixed visitor", func(t *testing.T) {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))

			s.starts.owners(h, func(now time.Time) bool {
				made(&s.starts.Stopped)["raw-stopped"] = now
				return true
			})
			p := map[string]any{"launcher": rt, "new_session_id": "raw-stopped"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", send, p, runsFor(rt), noKnown); err == nil {
				t.Fatalf("%s accepted stopped raw id", rt)
			}
		})

		t.Run(rt+"/prefixed visitor blocks subsequent raw owner and visitor", func(t *testing.T) {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))

			p := map[string]any{"launcher": rt, "new_session_id": "chosen-raw"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", send, p, runsFor(rt), noKnown); err != nil {
				t.Fatalf("%s initial start failed: %v", rt, err)
			}
			if p["new_session_id"] != rt+"-chosen-raw" {
				t.Fatalf("expected prefixed id, got %v", p["new_session_id"])
			}
			for _, id := range []string{"chosen-raw", rt + "-chosen-raw"} {
				if gave, err := s.starts.gave(s.host, id); err != nil || !gave {
					t.Fatalf("expected Given[%q] to be recorded after %s commit", id, rt)
				}
			}
			// Another visitor or Codex/Claude trying raw or prefixed id must be refused.
			for _, other := range []string{"codex", "claude"} {
				if _, _, err := s.KeepStart(ctx, "other-root", "", "mac", start, map[string]any{"launcher": other, "session_id": "chosen-raw"}, runsFor(other), noKnown); err == nil {
					t.Fatalf("%s reused raw id committed by %s", other, rt)
				}
			}
			// Owner trying raw id or prefixed id must also be refused.
			for _, id := range []string{"chosen-raw", rt + "-chosen-raw"} {
				if _, _, err := s.KeepStart(ctx, "", "", "mac", send, map[string]any{"launcher": "claude", "new_session_id": id}, runsFor("claude"), noKnown); err == nil {
					t.Fatalf("owner reused %q already owned by %s visitor", id, rt)
				}
			}
			// Same-root idempotent retry with either raw or prefixed id still works.
			for _, id := range []string{"chosen-raw", rt + "-chosen-raw"} {
				retryP := map[string]any{"launcher": rt, "new_session_id": id}
				if _, _, err := s.KeepStart(ctx, "root", "", "mac", send, retryP, runsFor(rt), noKnown); err != nil {
					t.Fatalf("same-root %s retry under %q failed: %v", rt, id, err)
				}
			}
		})

		t.Run(rt+"/prefixed direct commit does not grant raw again bypass over owner raw id", func(t *testing.T) {
			h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h, WithWorkspaceHost(h))

			// 1. Owner reserves raw id "shared-raw".
			if _, finish, err := s.KeepStart(ctx, "", "", "mac", send, map[string]any{"launcher": "claude", "new_session_id": "shared-raw"}, runsFor("claude"), noKnown); err != nil {
				t.Fatal(err)
			} else if finish != nil {
				_, _ = finish("")
			}
			// 2. Visitor directly commits already-prefixed "<rt>-shared-raw" (does NOT establish RawAlias["shared-raw"]).
			directP := map[string]any{"launcher": rt, "new_session_id": rt + "-shared-raw"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", send, directP, runsFor(rt), noKnown); err != nil {
				t.Fatalf("direct prefixed %s start failed: %v", rt, err)
			}
			// 3. Same-root request with raw "shared-raw" must NOT bypass owner's Given["shared-raw"].
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", send, map[string]any{"launcher": rt, "new_session_id": "shared-raw"}, runsFor(rt), noKnown); err == nil {
				t.Fatalf("%s bypassed owner reservation on raw id via already-prefixed book entry", rt)
			}
		})
	}

	t.Run("hermes agent with hermes-X does not block unrelated owner raw id X", func(t *testing.T) {
		h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
		s := &Service{}
		s.Bind(h, WithWorkspaceHost(h))

		// Hermes agent explicitly starts under "hermes-unrelated" (never mapped from "unrelated").
		if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "hermes", "session_id": "hermes-unrelated"}, runsFor("hermes"), noKnown); err != nil {
			t.Fatalf("hermes agent start failed: %v", err)
		}
		// Owner starting with independent explicit id "unrelated" must succeed.
		if _, finish, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "claude", "session_id": "unrelated"}, runsFor("claude"), noKnown); err != nil {
			t.Fatalf("owner start under unrelated id was falsely rejected: %v", err)
		} else if finish != nil {
			_, _ = finish("")
		}
	})
}

// Once a self-ID launcher (Codex, Antigravity, Pi) commits a session id, even the same visitor root
// must not reuse that id by switching to a retryable launcher (Hermes, Kiro, Claude), including
// across manager restarts and after Given expires.
func TestVisitorStartSelfIDLauncherNoCrossLauncherReuse(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			if launcher == "pi" {
				return "pi", "", true
			}
			return launcher, "", false
		}
	}

	for _, selfLauncher := range []string{"codex", "agy", "pi"} {
		t.Run(selfLauncher+" blocks same-root hermes/claude reuse", func(t *testing.T) {
			st := &testStore{}
			boot := func() *Service {
				h := &stopHost{testHost: &testHost{store: st}, stopped: &[]string{}}
				s := &Service{}
				s.Bind(h, WithWorkspaceHost(h))
				return s
			}
			s := boot()
			const id = "self-id-committed"
			p := map[string]any{"launcher": selfLauncher, "session_id": id}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor(selfLauncher), noKnown); err != nil {
				t.Fatalf("%s initial start failed: %v", selfLauncher, err)
			}
			if selfLauncher == "agy" {
				s.EndBinding(p)
			}
			for _, target := range []string{"hermes", "claude"} {
				if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": target, "session_id": id}, runsFor(target), noKnown); err == nil {
					t.Fatalf("%s bypassed non-retryable %s commit for same root (in-memory)", target, selfLauncher)
				}
			}
			// Simulate restart AND Given TTL expiry (> givenFor ago): NoRetry must still block reuse.
			var saved ownerBook
			if _, err := st.Setting(ctx, ownersKey, &saved); err != nil {
				t.Fatal(err)
			}
			saved.Given[id] = time.Now().Add(-2 * givenFor)
			if err := st.PutSetting(ctx, ownersKey, saved); err != nil {
				t.Fatal(err)
			}
			restarted := boot()
			for _, target := range []string{"hermes", "claude"} {
				if _, _, err := restarted.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": target, "session_id": id}, runsFor(target), noKnown); err == nil {
					t.Fatalf("%s bypassed non-retryable %s commit after restart and Given expiry", target, selfLauncher)
				}
			}
		})

		t.Run(selfLauncher+" fails closed when ownersKey write fails", func(t *testing.T) {
			st := &flakyStore{testStore: &testStore{}, unsavedKey: ownersKey}
			boot := func() *Service {
				h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
				s := &Service{newID: h.allocSessionID}
				s.Bind(h, WithWorkspaceHost(h))
				return s
			}
			s := boot()
			const id = "owners-write-fail-id"
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": selfLauncher, "session_id": id}, runsFor(selfLauncher), noKnown); err == nil {
				t.Fatalf("%s succeeded even though ownersKey (NoRetry) failed to persist", selfLauncher)
			}
			// Neither startsKey nor ownersKey may have been partially committed.
			st.unsaved, st.unsavedKey = false, ""
			restarted := boot()
			if kept, err := restarted.VisitorKept(ctx, id); err != nil || kept != "" {
				t.Fatalf("partial startsKey commit leaked after ownersKey write failure: kept=%q err=%v", kept, err)
			}
			// Since nothing was sent, retrying the same id after store recovery succeeds and enforces NoRetry.
			p := map[string]any{"launcher": selfLauncher, "session_id": id}
			if _, _, err := restarted.KeepStart(ctx, "root", "", "mac", start, p, runsFor(selfLauncher), noKnown); err != nil {
				t.Fatalf("%s retry after ownersKey write failure recovery failed: %v", selfLauncher, err)
			}
			if selfLauncher == "agy" {
				restarted.EndBinding(p)
			}
			restarted2 := boot()
			for _, target := range []string{"hermes", "claude"} {
				if _, _, err := restarted2.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": target, "session_id": id}, runsFor(target), noKnown); err == nil {
					t.Fatalf("%s reused %s id after recovery commit and restart", target, selfLauncher)
				}
			}
		})
	}
}

// If PutSetting/PutSettings writes the reservation to storage and then returns an error (ack loss),
// commitBooksLocked reads back both books and accepts ONLY if startsKey has session -> root AND
// ownersKey.Commits[session] matches this call's unique random nonce. A write refused after another
// manager already committed the same (session, root) with a different nonce MUST remain rejected.
func TestVisitorStartWriteThenErrorStartsKey(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			if launcher == "pi" {
				return "pi", "", true
			}
			return launcher, "", false
		}
	}

	for _, launcher := range []string{"codex", "agy", "pi"} {
		t.Run(launcher+"/single-key write-then-error completes commit", func(t *testing.T) {
			st := &writeThenErrStore{testStore: &testStore{}, errOnPut: true}
			h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))

			p := map[string]any{"launcher": launcher, "session_id": "ack-lost-id"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor(launcher), noKnown); err != nil {
				t.Fatalf("%s failed despite committed startsKey write: %v", launcher, err)
			}
			if launcher == "agy" {
				s.EndBinding(p)
			}
			st.errOnPut = false
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": "ack-lost-id"}, runsFor(launcher), noKnown); err == nil {
				t.Fatalf("%s allowed duplicate start after committed write-then-error", launcher)
			}
		})

		t.Run(launcher+"/atomic PutSettings write-then-error completes commit", func(t *testing.T) {
			st := &atomicTestStore{testStore: &testStore{}, errAfterCommit: true}
			h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))

			p := map[string]any{"launcher": launcher, "session_id": "atomic-ack-lost-id"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor(launcher), noKnown); err != nil {
				t.Fatalf("%s atomic write-then-error failed despite matching commit nonce: %v", launcher, err)
			}
			if launcher == "agy" {
				s.EndBinding(p)
			}
			st.errAfterCommit = false
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": "atomic-ack-lost-id"}, runsFor(launcher), noKnown); err == nil {
				t.Fatalf("%s allowed duplicate start after atomic write-then-error", launcher)
			}
		})

		t.Run(launcher+"/cross-manager lease loss with same root is NOT treated as own commit", func(t *testing.T) {
			shared := &testStore{}
			// Manager 2 (the new lease holder) commits (id -> root) with its own random nonce.
			m2Store := &atomicTestStore{testStore: shared}
			h2 := storeHost{stopHost{testHost: &testHost{store: shared}, stopped: &[]string{}}, m2Store}
			m2 := &Service{newID: h2.allocSessionID}
			m2.Bind(h2, WithWorkspaceHost(h2))

			// Manager 1 loaded empty books earlier; when it tries to write, lease is lost right after m2 commits.
			m1Store := &atomicTestStore{testStore: shared}
			h1 := storeHost{stopHost{testHost: &testHost{store: shared}, stopped: &[]string{}}, m1Store}
			m1 := &Service{newID: h1.allocSessionID}
			m1.Bind(h1, WithWorkspaceHost(h1))

			// Prime m1's in-memory books while store is empty.
			if _, err := m1.VisitorKept(ctx, "probe"); err != nil {
				t.Fatal(err)
			}
			if _, err := m1.starts.gave(m1.host, "probe"); err != nil {
				t.Fatal(err)
			}

			m1Store.onPutSettings = func(map[string]any) error {
				// Simulate manager handoff: m2 wins the lease and commits the exact same (id, root),
				// while m1's write is rejected with lease-lost error.
				p2 := map[string]any{"launcher": launcher, "session_id": "lease-race-id"}
				if _, _, err := m2.KeepStart(ctx, "root", "", "mac", start, p2, runsFor(launcher), noKnown); err != nil {
					t.Errorf("m2 commit failed: %v", err)
				}
				if launcher == "agy" {
					m2.EndBinding(p2)
				}
				return errors.New("writer lease lost")
			}

			if _, _, err := m1.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": launcher, "session_id": "lease-race-id"}, runsFor(launcher), noKnown); err == nil {
				t.Fatalf("%s old manager falsely treated new manager's commit of same root as its own", launcher)
			}
		})
	}
}

// A failed commitBooksLocked resets b.read=false so the next readOwners reloads from disk.
// That reload MUST NOT duplicate already-persisted in-flight owner starts under a new key;
// once the owner start answers, zero ghost entries may remain to block Antigravity/visitor starts.
func TestVisitorStartCommitFailureDoesNotDuplicateInFlightOwners(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			return launcher, "", launcher == "pi"
		}
	}

	for _, mode := range []string{"atomic_batch", "single_key"} {
		t.Run(mode, func(t *testing.T) {
			base := &testStore{}
			var st Store
			var failNext bool
			if mode == "atomic_batch" {
				ast := &atomicTestStore{testStore: base}
				ast.onPutSettings = func(map[string]any) error {
					if failNext {
						return errLost
					}
					return nil
				}
				st = ast
			} else {
				fst := &flakyStore{testStore: base}
				st = fst
			}
			h := storeHost{stopHost{testHost: &testHost{store: base}, stopped: &[]string{}}, st}
			s := &Service{newID: h.allocSessionID}
			s.Bind(h, WithWorkspaceHost(h))

			// 1. Start an owner session on "mac" (persisted to ownersKey).
			_, finishOwner, err := s.KeepStart(ctx, "", "", "mac", start, map[string]any{"launcher": "claude"}, runsFor("claude"), noKnown)
			if err != nil || finishOwner == nil {
				t.Fatalf("owner start failed: %v", err)
			}

			// 2. Fail a visitor commitBooksLocked so b.read resets to false.
			if mode == "atomic_batch" {
				failNext = true
			} else {
				st.(*flakyStore).unsavedKey = startsKey
			}
			if _, _, err := s.KeepStart(ctx, "root", "", "other", start, map[string]any{"launcher": "codex", "session_id": "fail-commit-id"}, runsFor("codex"), noKnown); err == nil {
				t.Fatal("visitor start unexpectedly succeeded during injected write failure")
			}

			// 3. Recover writes, trigger readOwners reload, then finish the owner start.
			if mode == "atomic_batch" {
				failNext = false
			} else {
				st.(*flakyStore).unsavedKey = ""
			}
			if _, err := s.starts.gave(s.host, "probe"); err != nil {
				t.Fatalf("readOwners reload failed: %v", err)
			}
			_, _ = finishOwner("")

			// 4. Zero ghost owner starts may remain; Antigravity on "mac" must succeed immediately.
			s.starts.mu.Lock()
			rem := len(s.starts.Owners)
			s.starts.mu.Unlock()
			if rem != 0 {
				t.Fatalf("left %d ghost in-flight owner starts after commitBooksLocked failure + reload", rem)
			}
			p := map[string]any{"launcher": "agy", "session_id": "agy-after-owner-done"}
			if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, p, runsFor("agy"), noKnown); err != nil {
				t.Fatalf("agy blocked by ghost owner start after owner finished: %v", err)
			}
			s.EndBinding(p)
		})
	}
}

type singleKeyStartsFailStore struct {
	*testStore
	failStarts bool
	onOwners   func()
}

func (s *singleKeyStartsFailStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.failStarts && key == startsKey {
		return errLost
	}
	err := s.testStore.PutSetting(ctx, key, v)
	if err == nil && key == ownersKey && s.onOwners != nil {
		fn := s.onOwners
		s.onOwners = nil
		fn()
	}
	return err
}

// On a non-transactional single-key store, if Phase 1 writes prepare metadata to ownersKey and Phase 2
// fails writing startsKey, the unsent self-ID start MUST NOT permanently burn the ID in NoRetry (even
// after restart or when retrying with a retryable launcher like Hermes), AND failure handling MUST NOT
// overwrite ownersKey with prevOwners and clobber concurrent writes.
func TestVisitorStartSingleKeyStartsFailureLeavesNoPermanentNoRetryOrClobber(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			return launcher, "", launcher == "pi"
		}
	}

	st := &singleKeyStartsFailStore{testStore: &testStore{}, failStarts: true}
	boot := func() *Service {
		h := storeHost{stopHost{testHost: &testHost{store: st.testStore}, stopped: &[]string{}}, st}
		s := &Service{newID: h.allocSessionID}
		s.Bind(h, WithWorkspaceHost(h))
		return s
	}

	// Between Phase 1 (ownersKey write) and Phase 2 (startsKey failure), simulate a concurrent writer
	// recording an unrelated entry in ownersKey.
	st.onOwners = func() {
		var book ownerBook
		_, _ = st.testStore.Setting(ctx, ownersKey, &book)
		made(&book.Given)["concurrent-owner-id"] = time.Now()
		_ = st.testStore.PutSetting(ctx, ownersKey, book)
	}

	s := boot()
	const id = "single-key-fail-id"
	if _, _, err := s.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "codex", "session_id": id}, runsFor("codex"), noKnown); err == nil {
		t.Fatal("codex succeeded even though startsKey write failed")
	}

	// 1. Concurrent ownersKey write MUST survive (not clobbered by prevOwners overwrite).
	var saved ownerBook
	if _, err := st.testStore.Setting(ctx, ownersKey, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Given["concurrent-owner-id"].IsZero() {
		t.Fatal("single-key startsKey failure clobbered concurrent ownersKey write")
	}
	// Given[id] was not written during Phase 1.
	if !saved.Given[id].IsZero() {
		t.Fatal("Phase 1 prematurely wrote Given[id] before startsKey committed")
	}

	// 2. Recover startsKey and restart: unsent id is NOT burned; switching to Hermes succeeds AND stays retryable.
	st.failStarts = false
	restarted := boot()
	if _, _, err := restarted.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "hermes", "session_id": id}, runsFor("hermes"), noKnown); err != nil {
		t.Fatalf("hermes could not use id after uncommitted single-key codex failure: %v", err)
	}
	// Because Hermes cleared orphan NoRetry[id] on commit, same-root Hermes retry succeeds too.
	if _, _, err := restarted.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "hermes", "session_id": id}, runsFor("hermes"), noKnown); err != nil {
		t.Fatalf("same-root hermes retry blocked by stale orphan NoRetry after single-key failure: %v", err)
	}
}

// A local owner start created and ended during an ownersKey read outage allocates key 1 locally,
// colliding with a persisted in-flight owner start A on another machine stored under key 1.
// Recovering ownersKey MUST NOT delete A via key-only tombstone matching; A must continue blocking
// Antigravity visitor binding across recovery and subsequent restart until A itself ends.
func TestVisitorStartOwnerEndedDuringOutageDoesNotDeleteSavedOwner(t *testing.T) {
	ctx := t.Context()
	start := assistantwire.DeviceSessionStart
	noKnown := func(context.Context, string) (func(string) (bool, error), error) {
		return func(string) (bool, error) { return false, nil }, nil
	}
	runsFor := func(launcher string) func(context.Context, string, string) (string, string, bool) {
		return func(context.Context, string, string) (string, string, bool) {
			return launcher, "", launcher == "pi"
		}
	}

	store := &ownerBookDown{testStore: &testStore{}}
	boot := func() *Service {
		h := storeHost{stopHost{testHost: &testHost{store: store.testStore}, stopped: &[]string{}}, store}
		s := &Service{newID: h.allocSessionID}
		s.Bind(h, WithWorkspaceHost(h))
		return s
	}

	// 1. Persist an in-flight owner start A on machine "mac" (stored under key 1).
	s1 := boot()
	s1.OwnerStarting(assistantwire.AgentStartParams{MachineID: "mac", Start: "saved-a"})

	// 2. Restart with ownersKey unreadable.
	store.down = true
	s2 := boot()

	// 3. Create an unkeyed owner start B on machine "mini" (gets local key 1) and end it during the outage.
	_, finishB, err := s2.KeepStart(ctx, "", "", "mini", start, map[string]any{"launcher": "claude"}, runsFor("claude"), noKnown)
	if err != nil || finishB == nil {
		t.Fatalf("unkeyed owner start B during outage failed: %v", err)
	}
	_, _ = finishB("")

	// 4. Recover ownersKey readability: Antigravity on "mac" MUST still be refused because A is still in flight.
	store.down = false
	if _, _, err := s2.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "agy", "session_id": "agy-blocked-1"}, runsFor("agy"), noKnown); err == nil {
		t.Fatal("agy binding on mac succeeded after outage recovery; saved owner start A was wrongly deleted by B's tombstone")
	}

	// 5. Restart again to prove the recovery flush kept A persisted on disk.
	s3 := boot()
	if _, _, err := s3.KeepStart(ctx, "root", "", "mac", start, map[string]any{"launcher": "agy", "session_id": "agy-blocked-2"}, runsFor("agy"), noKnown); err == nil {
		t.Fatal("agy binding on mac succeeded after second restart; saved owner start A was lost from disk")
	}

	// 6. End A itself; Antigravity binding on "mac" must now succeed.
	s3.OwnerStartEnded(assistantwire.StartEnded{
		MachineID: "mac",
		OK:        true,
		Start:     "saved-a",
		Result:    &assistantwire.AgentStartResult{SessionID: "owner-a-sess"},
	})
	p := map[string]any{"launcher": "agy", "session_id": "agy-allowed-after-a-ended"}
	if _, _, err := s3.KeepStart(ctx, "root", "", "mac", start, p, runsFor("agy"), noKnown); err != nil {
		t.Fatalf("agy binding on mac failed even after A ended: %v", err)
	}
	s3.EndBinding(p)
}
