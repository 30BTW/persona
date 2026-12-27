//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

const (
	acmeSession = "acme-aaaaaaaa-0000-4000-8000-000000000001"
	acmeOther   = "acme-aaaaaaaa-0000-4000-8000-000000000002"
)

// acme is a plugin runtime: what reaches it is what the node dispatched.
type acme struct {
	t    *testing.T
	sock string
	caps map[string]bool

	mu     sync.Mutex
	log    []string // "pull <launcher>", "start <session>", "close <session>" and "typed" (terminal), in the order they came
	answer func(c net.Conn, p map[string]any) (any, error)
	stays  bool // it refuses to close a session
	peer   *rpc.Peer
}

func (a *acme) note(line string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log = append(a.log, line)
}

func (a *acme) noted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.log)
}

// starts is how many session.start requests reached it.
func (a *acme) starts() int { return a.count("start ") }

func (a *acme) count(prefix string) (n int) {
	for _, line := range a.noted() {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func (a *acme) set(change func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change()
}

// connect says hello as name, with the launchers it offers. Connecting again is the same runtime reconnecting.
func (a *acme) connect(name string, launchers ...string) {
	a.t.Helper()
	conn, err := net.DialTimeout("unix", a.sock, 5*time.Second)
	if err != nil {
		a.t.Fatal(err)
	}
	peer := rpc.New(name, conn)
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		a.mu.Lock()
		answer, stays := a.answer, a.stays
		a.mu.Unlock()
		switch method {
		case "session.close":
			if stays {
				return nil, errors.New("the session cannot be closed now")
			}
			a.note(fmt.Sprint("close ", p["session_id"]))
		case "session.items":
			return map[string]any{"items": []any{}, "closed": slices.Contains(a.noted(), fmt.Sprint("close ", p["session_id"]))}, nil
		case "session.start":
			id, _ := p["session_id"].(string)
			a.note("start " + id)
			if answer != nil {
				return answer(conn, p)
			}
			if id == "" {
				id = acmeSession
			}
			return map[string]any{"session": map[string]any{"session_id": id, "cwd": p["cwd"], "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = peer.Serve(ctx, conn) }()
	a.t.Cleanup(func() { cancel(); _ = conn.Close(); <-done })
	call, end := context.WithTimeout(ctx, 10*time.Second)
	defer end()
	if err := peer.Call(call, "runtime.hello", a.hello(name, a.caps, launchers...), nil); err != nil {
		a.t.Fatalf("runtime.hello %s: %v", name, err)
	}
	a.set(func() { a.peer = peer })
}

func (a *acme) hello(name string, caps map[string]bool, launchers ...string) map[string]any {
	offered := make([]map[string]any, 0, len(launchers))
	for _, l := range launchers {
		offered = append(offered, map[string]any{"name": l, "agent": name})
	}
	return map[string]any{"runtime": name, "agent": name, "name": name, "version": "1.0.0", "protocol": 1, "caps": caps, "launchers": offered}
}

// checkout is a prepared task checkout without repositories, claimed for one start, on a node acme is connected to.
type checkout struct {
	*planTestHarness
	t    *testing.T
	acme *acme
	req  taskworkspace.Request
}

func newCheckout(t *testing.T, caps ...string) *checkout {
	t.Helper()
	a := &acme{t: t, caps: map[string]bool{"start": true, "send": true, "backend_workspace_root": true}}
	for _, c := range caps {
		a.caps[c] = true
	}
	h := newPlanTestHarnessWithHub(t, "2.1.332", "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "launchers.pull" {
			return map[string]any{"ok": true}, nil
		}
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &p)
		a.note("pull " + p.Name)
		if p.Name == "gw-refused" {
			return nil, &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: "not set up for this computer"}
		}
		return map[string]any{"launcher": proto.ManagedLauncher{Name: p.Name, Agent: "claude", BaseURL: "https://gateway.example.test", APIKey: "example"}}, nil
	})
	a.sock = filepath.Join(h.sockDir, "runtime.sock")
	a.connect("acme", "acme")

	preview := workspacenaming.Resolve(workspacenaming.Source{Manager: "example", TodoID: "todo_start", MachineID: "test-box", Title: "Start",
		PlannedAt: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC), Timezone: "UTC", Rules: workspacenaming.Defaults(), Layout: repository.LayoutContainer,
		Repositories: repository.PreparationSnapshot{SchemaVersion: 1, Manager: "example", TodoID: "todo_start", Repositories: []repository.PreparationRepository{}},
	}, workspacenaming.NodeContext{Home: h.home, PersonaHome: h.dir})
	if preview.Plan == nil {
		t.Fatalf("workspace preview: %+v", preview)
	}
	w := &checkout{planTestHarness: h, t: t, acme: a, req: taskworkspace.Request{WorkspaceID: "ws_start", OperationID: "op_start",
		UseID: "launch_start", Plan: *preview.Plan, TaskDispatch: true}}
	if r := w.workspace("prepare"); r.State != "ready" || r.Error != nil {
		t.Fatalf("prepare: %+v", r)
	}
	if r := w.workspace("acquire"); r.Error != nil {
		t.Fatalf("acquire: %+v", r)
	}
	return w
}

func (w *checkout) workspace(verb string) (r taskworkspace.Record) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := w.peer.Call(ctx, "task.workspace."+verb, w.req, &r); err != nil {
		w.t.Fatalf("task.workspace.%s: %v", verb, err)
	}
	return r
}

// intent is the start the receipt on disk records, nil when it records none.
func (w *checkout) intent() *taskworkspace.Launch { w.t.Helper(); return w.workspace("inspect").Launch }

// ask sends method and gives what the manager reads: "session <id>", "problem <code>" for one in a workspace's answer,
// or "refused <code>", with ", may run" when it says that the outcome is unknown.
func (w *checkout) ask(method string, params map[string]any) string {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out struct {
		Session proto.Session          `json:"session"`
		Error   *taskworkspace.Problem `json:"error"`
	}
	if err := w.peer.Call(ctx, method, params, &out); err != nil {
		if re, ok := errors.AsType[*rpc.Error](err); ok && re.Code != "" {
			if sessionexec.MaybeDelivered(err) {
				return "refused " + re.Code + ", may run"
			}
			return "refused " + re.Code
		}
		return "refused: " + err.Error()
	}
	if out.Error != nil {
		return "problem " + out.Error.Code
	}
	return "session " + out.Session.SessionID
}

// start asks for the checkout's first start in acme, with more's parameters.
func (w *checkout) start(more map[string]any) string {
	w.t.Helper()
	p := map[string]any{"backend_workspace": w.req, "cwd": w.req.Plan.RootPath, "launcher": "acme", "prompt": "begin"}
	maps.Copy(p, more)
	return w.ask(devicewire.MethodStartBackendSession, p)
}

// lists says which session runs in the checkout now and waits until the manager sees it.
func (w *checkout) lists(id string) {
	w.t.Helper()
	if err := w.acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": id, "agent": "acme", "status": "idle", "cwd": w.req.Plan.RootPath}}}); err != nil {
		w.t.Fatal(err)
	}
	tick, late := time.NewTicker(10*time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for w.rows()[id].SessionID == "" {
		select {
		case <-tick.C:
		case <-late:
			w.t.Fatalf("the node never listed %s", id)
		}
	}
}

func (w *checkout) rows() map[string]proto.Session {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := w.peer.Call(ctx, "sessions.list", map[string]any{"refresh": true}, &out); err != nil {
		w.t.Fatal(err)
	}
	rows := map[string]proto.Session{}
	for _, s := range out.Sessions {
		rows[s.SessionID] = s
	}
	return rows
}

func is(t *testing.T, what, have, want string) {
	t.Helper()
	if have != want {
		t.Errorf("%s: %q, want %q", what, have, want)
	}
}

// dispatched fails the test unless acme was asked for exactly n starts and the receipt records a start or not.
func (w *checkout) dispatched(n int, recorded bool) {
	w.t.Helper()
	if have := w.acme.starts(); have != n {
		w.t.Errorf("%d starts were dispatched, want %d: %v", have, n, w.acme.noted())
	}
	if l := w.intent(); (l != nil) != recorded {
		w.t.Errorf("the receipt records the start %+v, want one: %v", l, recorded)
	}
}

// terminal has herdr open the next start in the checkout as session id, and notes each command typed there.
func (w *checkout) terminal(id string) {
	w.herdr.mu.Lock()
	defer w.herdr.mu.Unlock()
	w.herdr.started, w.herdr.closed = false, false
	w.herdr.cwd, w.herdr.sessionID, w.herdr.onTyped = w.req.Plan.RootPath, id, func(string) { w.acme.note("typed") }
}

// writable answers a start with a session that may write, whatever was asked.
func writable(_ net.Conn, p map[string]any) (any, error) {
	return map[string]any{"session": map[string]any{"session_id": acmeOther, "cwd": p["cwd"], "status": "idle",
		"permission_mode": proto.ModeBypass}}, nil
}

// relisting answers a start after the runtime said its launchers again, as Antigravity does once it knows its modes.
func (a *acme) relisting(_ net.Conn, p map[string]any) (any, error) {
	return a.after("runtime.launchers", map[string]any{"launchers": []map[string]any{{"name": "acme", "agent": "acme"}}}, p["cwd"])
}

// after answers a start in cwd once the node has taken in what the runtime tells it.
func (a *acme) after(event string, told map[string]any, cwd any) (any, error) {
	if err := a.peer.Notify(event, told); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = a.peer.Call(ctx, "acme.after", nil, nil) // unknown, but answered after what was told was taken in
	return map[string]any{"session": map[string]any{"session_id": acmeOther, "cwd": cwd, "status": "idle"}}, nil
}

func hangUp(c net.Conn, _ map[string]any) (any, error) { return nil, c.Close() }

// A runtime that goes away while it is starting the session may have started it. Asking again never starts another.
func TestWorkspaceStartWithUnknownOutcomeIsDispatchedOnce(t *testing.T) {
	for name, more := range map[string]map[string]any{"session named": {"session_id": acmeSession}, "session not named": nil} {
		t.Run(name, func(t *testing.T) {
			w := newCheckout(t)
			w.acme.set(func() { w.acme.answer = hangUp })
			is(t, "first", w.start(more), "problem operation_unknown")
			w.dispatched(1, true)
			w.acme.set(func() { w.acme.answer = nil })
			w.acme.connect("acme", "acme")
			is(t, "again", w.start(more), "problem operation_unknown")
			w.dispatched(1, true)
		})
	}
}

// Without the intent on disk nothing may be dispatched.
func TestWorkspaceStartWithoutIntentDispatchesNothing(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	w := newCheckout(t)
	dir := filepath.Join(w.dir, "task-workspaces", taskworkspace.Hash(w.req.WorkspaceID))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if got := w.start(nil); !strings.HasPrefix(got, "refused") {
		t.Errorf("a start whose intent cannot be written: %q", got)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.dispatched(0, false)
	is(t, "once it can", w.start(nil), "session "+acmeSession)
	w.dispatched(1, true)
}

// A launcher added in Persona has its key here before the start is dispatched, and a refused key starts nothing.
func TestWorkspaceStartFetchesManagedLauncherFirst(t *testing.T) {
	w := newCheckout(t)
	catalog := func(name, agent string) {
		w.call(t, "launchers.catalog", map[string]any{"launchers": []proto.ManagedLauncher{{Name: name, Agent: agent,
			BaseURL: "https://gateway.example.test", Delivery: proto.DeliveryOnDemand, Withheld: true, Rev: "r1"}}})
	}
	// A Claude's start asks for the key once more on its way, a Codex's does not.
	for _, agent := range []string{"claude", "codex"} {
		catalog("gw-refused", agent)
		refused := map[string]any{"launcher": "gw-refused"}
		is(t, "refused key of "+agent, w.start(refused), "refused "+proto.CodeLauncherOutOfScope)
		w.dispatched(0, false)
	}
	catalog("gw-box", "claude")
	const id = "55555555-5555-4555-8555-555555555555"
	w.terminal(id)
	is(t, "fetched key", w.start(map[string]any{"launcher": "gw-box", "session_id": id}), "session "+id)
	if got := w.acme.noted(); !slices.Equal(got, []string{"pull gw-refused", "pull gw-refused", "pull gw-box", "typed"}) {
		t.Errorf("the key and the start's command came as %v", got)
	}
}

func route(kind proto.SessionRouteKind, id, epoch string) map[string]any {
	p := map[string]any{"route": proto.SessionRouteRef{Kind: kind, ID: proto.SessionRouteID(id)}}
	if epoch != "" {
		p["route_epoch"] = epoch
	}
	return p
}

func with(params ...map[string]any) map[string]any {
	all := map[string]any{}
	for _, p := range params {
		maps.Copy(all, p)
	}
	return all
}

// What refuses a start before it is dispatched records no intent, so the same use can start afterwards. Where two refusals
// meet, the first is the one the manager reads.
func TestWorkspaceStartRefusedBeforeDispatch(t *testing.T) {
	const reserved = "77656272-6576-4000-8000-000000000001"
	restricted := ": " + i18n.T(i18n.Default, "web-bundle.restricted_session")
	stale := route(proto.SessionRouteTerminal, "herdr:w9:p9", "old:1")
	visitor := map[string]any{"visitor_runtime": "acme"} // and not a visitor's
	w := newCheckout(t)
	w.call(t, "node.info", map[string]any{"route_epoch_prefix": "now"})
	for _, c := range []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"visitor runtime without a visitor", visitor, " visitor_session_mismatch"},
		{"visitor binding without a visitor", map[string]any{"visitor_bind": "b1"}, " visitor_session_mismatch"},
		{"reserved session", map[string]any{"session_id": reserved}, restricted},
		{"stale route", stale, " stale_route"},
		{"route to a runtime that has no such session", route(proto.SessionRouteRuntime, "acme/"+acmeSession, ""), " route_unavailable"},
		{"route to nothing", route(proto.SessionRouteRuntime, "", ""), " route_unavailable"},
		{"visitor before reserved session", with(visitor, map[string]any{"session_id": reserved}), " visitor_session_mismatch"},
		{"reserved session before stale route", with(stale, map[string]any{"session_id": reserved}), restricted},
		{"stale route before missing route", route(proto.SessionRouteRuntime, "acme/"+acmeSession, "old:1"), " stale_route"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w.t = t
			is(t, "start", w.start(c.params), "refused"+c.want)
			w.dispatched(0, false)
		})
	}
	w.t = t
	is(t, "a start nothing refuses", w.start(nil), "session "+acmeSession)
	w.dispatched(1, true)
}

// A retry whose session runs already is told that session, whatever would refuse a new start.
func TestWorkspaceStartRetryFindsSessionFirst(t *testing.T) {
	w := newCheckout(t)
	is(t, "start", w.start(nil), "session "+acmeSession)
	w.lists(acmeSession)
	for name, more := range map[string]map[string]any{
		"stale route": route(proto.SessionRouteTerminal, "herdr:w9:p9", "bad"), "visitor mismatch": {"visitor_runtime": "acme"},
		"another session": {"session_id": acmeOther}, "unknown host": {"host": "nowhere"},
	} {
		is(t, name, w.start(more), "session "+acmeSession)
	}
	w.dispatched(1, true)
}

// As it is now: after the session has stopped, a retry of the same use and op_id is answered with the session of before,
// which no longer counts, so the manager reads an unknown outcome. Another op_id starts.
func TestWorkspaceStartRepeatedOpAfterStop(t *testing.T) {
	const first, second = "55555555-5555-4555-8555-555555555551", "55555555-5555-4555-8555-555555555552"
	w := newCheckout(t)
	start := func(op, id string) string {
		w.terminal(id)
		return w.start(map[string]any{"op_id": op, "session_id": id, "launcher": "claude", "prompt": ""})
	}
	typed := func(n int) {
		t.Helper()
		if have := w.acme.noted(); len(have) != n {
			t.Errorf("%d commands were typed, want %d", len(have), n)
		}
	}
	is(t, "start", start("op-first", first), "session "+first)
	w.herdr.waitResumeArgv(t)
	w.rows()
	w.call(t, "session.retire", map[string]any{"session_id": first, "close_terminal": true, "stop_cause": proto.StopTaskCompleted})
	is(t, "the same op after the stop", start("op-first", second), "problem operation_unknown")
	typed(1)
	if l := w.intent(); l != nil {
		t.Errorf("the receipt still records the stopped start: %+v", l)
	}
	is(t, "another op", start("op-second", second), "session "+second)
	typed(2)
}

// As it is now: an op_id alone is not kept once the outcome is unknown, so asking again starts again.
func TestStartOpWithUnknownOutcomeRunsAgain(t *testing.T) {
	w := newCheckout(t)
	p := map[string]any{"cwd": w.herdr.cwd, "launcher": "acme", "prompt": "begin", "op_id": "op-unknown"}
	w.acme.set(func() { w.acme.answer = hangUp })
	if got := w.ask("session.start", p); !strings.HasPrefix(got, "refused: ") {
		t.Errorf("a start whose runtime went away: %q", got)
	}
	w.acme.set(func() { w.acme.answer = nil })
	w.acme.connect("acme", "acme")
	is(t, "again", w.ask("session.start", p), "session "+acmeSession)
	is(t, "after it started", w.ask("session.start", p), "session "+acmeSession)
	if n := w.acme.starts(); n != 2 {
		t.Errorf("%d starts were dispatched, want 2", n)
	}
}

const conversation = "11111111-2222-4333-8444-555555555555"

// paneOf has herdr show a pane of agent kind, whose session is reported as id by source.
func (w *checkout) paneOf(kind, id, source string) map[string]proto.Session {
	w.t.Helper()
	w.herdr.mu.Lock()
	w.herdr.started, w.herdr.agentType, w.herdr.sessionID, w.herdr.sessionSource = true, kind, id, source
	w.herdr.mu.Unlock()
	return w.rows()
}

// As it is now: a start named after a session that is there already, waiting for its first message or in a pane, is an
// ordinary start under the name that session has now.
func TestWorkspaceStartNamedAfterListedSession(t *testing.T) {
	for _, c := range []struct{ name, kind, now, want string }{
		{name: "waiting Codex", kind: "codex"}, {name: "Cursor pane", kind: "cursor"}, {name: "Pi pane", kind: "pi"},
		{name: "OpenCode pane", kind: "opencode"}, {name: "Antigravity pane", kind: "agy"},
		{name: "Pi pane that has its session", kind: "pi", now: conversation, want: conversation},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newCheckout(t)
			rows := w.paneOf(c.kind, "", "")
			if len(rows) != 1 {
				t.Fatalf("herdr's pane is listed as %+v", rows)
			}
			for id := range rows {
				if c.now != "" {
					w.paneOf(c.kind, c.now, "")
				} else {
					c.want = id
				}
				is(t, "start", w.start(map[string]any{"session_id": id}), "session "+c.want)
				if got := w.acme.noted(); !slices.Equal(got, []string{"start " + c.want}) {
					t.Errorf("dispatched %v", got)
				}
			}
		})
	}
	t.Run("Claude pane", func(t *testing.T) {
		w := newCheckout(t)
		w.paneOf("claude", conversation, "")
		is(t, "start", w.start(map[string]any{"session_id": conversation}), "session "+conversation)
		w.dispatched(1, true)
	})
}

// The one name that is no ordinary start: an Antigravity conversation that is open in a terminal, in a pane the node
// lists or outside every one. It is refused before anything is dispatched, with or without a leased route.
func TestWorkspaceStartNamedAfterOpenAgyConversation(t *testing.T) {
	const id = "agy-" + conversation
	for name, open := range map[string]func(w *checkout){
		"in a pane": func(w *checkout) { w.paneOf("agy", conversation, "herdr:antigravity_cli") },
		"outside":   func(w *checkout) { w.holdAgy(conversation) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newCheckout(t)
			w.call(t, "node.info", map[string]any{"route_epoch_prefix": "now"})
			// The leased runtime lists the conversation too: its companion has it.
			w.acme.connect("agy", "agy")
			w.lists(id)
			open(w)
			named := map[string]any{"session_id": id}
			leased := with(named, route(proto.SessionRouteRuntime, "agy/"+id, ""))
			missing := route(proto.SessionRouteRuntime, "agy/agy-gone", "")
			managed := map[string]any{"launcher": "gw-refused"}
			w.call(t, "launchers.catalog", map[string]any{"launchers": []proto.ManagedLauncher{{Name: "gw-refused", Agent: "claude",
				BaseURL: "https://gateway.example.test", Delivery: proto.DeliveryOnDemand, Withheld: true, Rev: "r1"}}})
			for _, c := range []struct {
				name   string
				params map[string]any
				want   string
			}{
				{"no route", named, "agy_in_terminal"},
				{"leased runtime route", leased, "agy_in_terminal"},
				{"after the visitor check", with(named, map[string]any{"visitor_runtime": "acme"}), "visitor_session_mismatch"},
				{"after the stale route", with(leased, map[string]any{"route_epoch": "old:1"}), "stale_route"},
				{"after the missing route", with(named, missing), "route_unavailable"},
				{"before the launcher's key", with(named, managed), "agy_in_terminal"},
				{"before the launcher's key, leased", with(leased, managed), "agy_in_terminal"},
			} {
				is(t, c.name, w.start(c.params), "refused "+c.want)
				w.dispatched(0, false)
			}
			if got := w.acme.noted(); len(got) != 0 {
				t.Errorf("a refused start reached %v", got)
			}
			// A leased terminal route has said whose session it is.
			is(t, "leased terminal route", w.start(with(named, route(proto.SessionRouteTerminal, "herdr:w9:p9", ""))), "session "+id)
			w.dispatched(1, true)
		})
	}
}

// A work start shares its preparation with session.start, but the two part here: only a work start is refused under the
// name of a Cursor conversation read from disk or of a desktop session whose companion has not listed its sessions yet.
func TestWorkStartNamedAfterOwnedSession(t *testing.T) {
	w := newCheckout(t)
	native := filepath.Join(w.home, ".cursor", "chats", "0123abcd", conversation)
	text := filepath.Join(w.home, ".cursor", "projects", "src-app", "agent-transcripts", conversation)
	for path, content := range map[string]string{
		filepath.Join(native, "store.db"): "", filepath.Join(native, "meta.json"): `{"cwd":"/src/app","hasConversation":true}`,
		filepath.Join(text, conversation+".jsonl"): `{"role":"user","message":{"content":[{"type":"text","text":"begin"}]}}` + "\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.call(t, "node.configure", map[string]any{"machine_id": "test-box", "cursor_history": true})
	w.acme.connect("antigravity-desktop", "antigravity-desktop")
	for id, refused := range map[string]string{"cursor-cli-" + conversation: "refused unsupported", "desktop-agy-" + conversation: "refused runtime_away"} {
		p := map[string]any{"cwd": w.herdr.cwd, "launcher": "acme", "prompt": "begin", "session_id": id}
		is(t, "work start as "+id, w.ask(devicewire.MethodStartWorkSession, p), refused)
		if n := w.acme.starts(); n != 0 {
			t.Errorf("%d starts were dispatched", n)
		}
	}
	for i, id := range []string{"cursor-cli-" + conversation, "desktop-agy-" + conversation} {
		p := map[string]any{"cwd": w.herdr.cwd, "launcher": "acme", "prompt": "begin", "session_id": id}
		is(t, "start as "+id, w.ask("session.start", p), "session "+id)
		if n := w.acme.starts(); n != i+1 {
			t.Errorf("%d starts were dispatched, want %d", n, i+1)
		}
	}
}

// holdAgy keeps the lock an Antigravity that runs in a terminal holds on its conversation.
func (w *checkout) holdAgy(conversation string) {
	w.t.Helper()
	path := filepath.Join(w.home, ".gemini", "antigravity-cli", "presence", conversation+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		w.t.Fatal(err)
	}
}

// A start refused once its intent is on disk. A visitor's is refused before anything is dispatched: the manager reads why,
// and the use is free again. So is a read-only start's whose runtime changed meanwhile.
func TestWorkspaceStartRefusedAfterIntent(t *testing.T) {
	visitor := func(runtime string) map[string]any {
		return map[string]any{"visitor": true, "visitor_runtime": runtime, "session_id": acmeSession}
	}
	for name, c := range map[string]struct{ runtime, code string }{
		"visitor on a runtime whose processes cannot be told apart": {"acme", "visitor_system_unsupported"},
		"visitor for another runtime":                               {"elsewhere", "visitor_session_mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCheckout(t, "remote_agent")
			is(t, "start", w.start(visitor(c.runtime)), "refused "+c.code)
			w.dispatched(0, false)
			is(t, "a start that is not a visitor's", w.start(nil), "session "+acmeSession)
			w.dispatched(1, true)
		})
	}
	// The runtime says hello again and again, so what it can do changes between the check and the dispatch.
	for name, more := range map[string]map[string]any{"read-only runtime changed": {"enforce_readonly": true}, "plain runtime changed": nil} {
		t.Run(name, func(t *testing.T) {
			for range 20 {
				w := newCheckout(t, "enforce_readonly")
				stop := w.acme.keepsChanging()
				got := w.start(more)
				stop()
				if w.acme.starts() > 0 {
					continue // it was dispatched before the runtime changed
				}
				is(t, "start", got, "problem engine_start_failed")
				w.dispatched(0, false)
				return
			}
			t.Error("the runtime never changed in time")
		})
	}
}

// A read-only start that is refused although the runtime answered it: the session is there and may write. It is closed
// before the use is free again, and one that stays keeps the use, so there is never a second beside it.
func TestWorkspaceStartRefusedAfterAnswer(t *testing.T) {
	readonly := map[string]any{"enforce_readonly": true, "exclusive_workspace": true} // as the manager starts a task
	for name, answer := range map[string]func(a *acme) func(net.Conn, map[string]any) (any, error){
		"a writable session": func(*acme) func(net.Conn, map[string]any) (any, error) { return writable },
		"launchers changed":  func(a *acme) func(net.Conn, map[string]any) (any, error) { return a.relisting },
	} {
		t.Run(name, func(t *testing.T) {
			w := newCheckout(t, "enforce_readonly", "close")
			w.acme.set(func() { w.acme.answer = answer(w.acme) })
			is(t, "start", w.start(readonly), "problem engine_start_failed")
			if got := w.acme.noted(); !slices.Equal(got, []string{"start ", "close " + acmeOther}) {
				t.Errorf("the runtime was asked %v", got)
			}
			w.dispatched(1, false)
			w.acme.set(func() { w.acme.answer = nil })
			is(t, "the same use again", w.start(readonly), "session "+acmeSession)
			w.dispatched(2, true)
		})
	}
	for name, caps := range map[string][]string{
		"a runtime that closes none": {"enforce_readonly"}, "a runtime that refuses to close it": {"enforce_readonly", "close"},
	} {
		for _, dispatch := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, for a task %v", name, dispatch), func(t *testing.T) {
				w := newCheckout(t, caps...)
				w.req.TaskDispatch = dispatch
				w.acme.set(func() {
					w.acme.stays = true
					w.acme.answer = func(c net.Conn, p map[string]any) (any, error) {
						_ = w.acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": acmeOther,
							"agent": "acme", "status": "idle", "cwd": w.req.Plan.RootPath, "permission_mode": proto.ModeBypass}}})
						return writable(c, p)
					}
				})
				is(t, "start", w.start(readonly), "refused readonly_unsupported, may run")
				w.dispatched(1, true)
				if row := w.rows()[acmeOther]; row.PermissionMode != proto.ModeBypass {
					t.Fatalf("the session is listed as %+v", row)
				}
				// It may write, so it is no answer to a read-only start, although it is this use's.
				is(t, "again", w.start(readonly), "problem operation_unknown")
				w.dispatched(1, true)
				if l := w.intent(); l != nil && l.SessionID != acmeOther {
					t.Errorf("the use is taken by %+v, want %s", l, acmeOther)
				}
				// Once it is known to have ended the use is free.
				w.acme.set(func() { w.acme.answer = nil })
				w.acme.note("close " + acmeOther)
				if err := w.acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{}}); err != nil {
					t.Fatal(err)
				}
				w.rows()
				is(t, "after it ended", w.start(nil), "session "+acmeSession)
				w.dispatched(2, true)
			})
		}
	}
	t.Run("a plain start whose runtime changed its profile", func(t *testing.T) {
		w := newCheckout(t, "close")
		w.acme.set(func() {
			w.acme.answer = func(_ net.Conn, p map[string]any) (any, error) {
				return w.acme.after("runtime.data_dir", map[string]any{"data_dir": w.home}, p["cwd"])
			}
		})
		is(t, "start", w.start(nil), "refused runtime_away, may run")
		w.dispatched(1, true)
		w.lists(acmeOther)
		is(t, "again", w.start(nil), "session "+acmeOther) // it is what was asked for
		w.dispatched(1, true)
	})
	t.Run("a plain start answered with a refused session", func(t *testing.T) {
		w := newCheckout(t, "enforce_readonly")
		w.acme.set(func() { w.acme.answer = writable })
		elsewhere := map[string]any{"cwd": w.herdr.cwd, "launcher": "acme", "prompt": "begin", "enforce_readonly": true}
		is(t, "read-only start elsewhere", w.ask("session.start", elsewhere), "refused readonly_unsupported")
		// The session refused there is not taken for this start's, nor closed: it may be another start's.
		is(t, "start", w.start(nil), "refused runtime_away, may run")
		w.dispatched(2, true)
		is(t, "again", w.start(nil), "problem operation_unknown")
		w.dispatched(2, true)
	})
	t.Run("a session that was there before", func(t *testing.T) {
		w := newCheckout(t, "enforce_readonly", "close")
		w.acme.set(func() {
			w.acme.answer = func(_ net.Conn, p map[string]any) (any, error) {
				return map[string]any{"session": map[string]any{"session_id": acmeOther, "cwd": p["cwd"], "status": "idle"}}, nil
			}
		})
		is(t, "start elsewhere", w.ask("session.start", map[string]any{"cwd": w.herdr.cwd, "launcher": "acme", "prompt": "begin"}), "session "+acmeOther)
		if err := w.acme.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		w.rows()
		w.acme.set(func() { w.acme.answer = writable })
		is(t, "start", w.start(readonly), "refused readonly_unsupported, may run")
		if n := w.acme.count("close "); n != 0 {
			t.Errorf("a session of another start was closed: %v", w.acme.noted())
		}
		w.dispatched(2, true)
	})
}

// Whatever starts of one use follow each other, at most one session is there, and the use is taken exactly while one is.
func TestRapidWorkspaceStartsOfOneUse(t *testing.T) {
	visitor := func(runtime string) map[string]any {
		return map[string]any{"visitor": true, "visitor_runtime": runtime, "session_id": acmeSession}
	}
	readonly := map[string]any{"enforce_readonly": true, "exclusive_workspace": true}
	answered := func(w *checkout, answer func(net.Conn, map[string]any) (any, error), stays bool, more map[string]any) string {
		w.acme.set(func() { w.acme.answer, w.acme.stays = answer, stays })
		defer w.acme.set(func() { w.acme.answer, w.acme.stays = nil, false })
		return w.start(more)
	}
	steps := map[string]func(w *checkout){
		"visitor elsewhere": func(w *checkout) { w.start(visitor("elsewhere")) },
		"visitor here":      func(w *checkout) { w.start(visitor("acme")) },
		"starts":            func(w *checkout) { w.start(nil) },
		"starts and is listed": func(w *checkout) {
			if w.start(nil) == "session "+acmeSession {
				w.lists(acmeSession)
			}
		},
		"starts read-only":              func(w *checkout) { w.start(readonly) },
		"read-only, writable":           func(w *checkout) { answered(w, writable, false, readonly) },
		"read-only, writable and stays": func(w *checkout) { answered(w, writable, true, readonly) },
		"read-only, launchers changed":  func(w *checkout) { answered(w, w.acme.relisting, false, readonly) },
		"launchers changed":             func(w *checkout) { answered(w, w.acme.relisting, false, nil) },
		"goes away": func(w *checkout) {
			answered(w, hangUp, false, nil)
			w.acme.connect("acme", "acme")
		},
	}
	names := slices.Sorted(maps.Keys(steps))
	rapid.Check(t, func(r *rapid.T) {
		caps := rapid.SampledFrom([]string{"remote_agent", "enforce_readonly", "enforce_readonly close"}).Draw(r, "caps")
		plan := rapid.SliceOfN(rapid.SampledFrom(names), 1, 4).Draw(r, "starts")
		if !t.Run(caps+": "+strings.Join(plan, ", "), func(t *testing.T) {
			w := newCheckout(t, strings.Fields(caps)...)
			there := func() int { return w.acme.starts() - w.acme.count("close ") }
			for _, name := range plan {
				steps[name](w)
				if n := there(); n < 0 || n > 1 {
					t.Fatalf("%d sessions are there after %q: %v", n, name, w.acme.noted())
				}
				w.dispatched(w.acme.starts(), there() == 1)
			}
			if there() == 0 {
				is(t, "a free use", w.start(nil), "session "+acmeSession)
			}
		}) {
			r.Fatalf("%s: starts %q", caps, plan)
		}
	})
}

// keepsChanging has the runtime say hello with other abilities each time until stop.
func (a *acme) keepsChanging() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ctx.Err() == nil; i++ {
			caps := maps.Clone(a.caps)
			caps["close"] = i%2 == 0
			_ = a.peer.Call(ctx, "runtime.hello", a.hello("acme", caps, "acme"), nil)
		}
	}()
	return func() { cancel(); <-done }
}
