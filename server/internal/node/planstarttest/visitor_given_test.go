//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const givenVisitor, givenOwners = "01a20000-0000-7000-8000-0000000000a1", "01a20000-0000-7000-8000-0000000000a2"

// givenRuntime is a runtime that takes the id a start gives, as Hermes and Kiro do.
type givenRuntime struct {
	*rpc.Peer
	mu    sync.Mutex
	start func(p map[string]any) string // the id it answers with
	asked []string                      // "method session" of what it was asked but starts
}

func (r *givenRuntime) onStart(start func(p map[string]any) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.start = start
}

func (r *givenRuntime) askedOf(session string) (methods []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.asked {
		if method, id, _ := strings.Cut(a, " "); id == session {
			methods = append(methods, method)
		}
	}
	return methods
}

func (r *givenRuntime) tell(t *testing.T, event string, params any) {
	t.Helper()
	if err := r.Notify(event, params); err != nil {
		t.Fatal(err)
	}
}

func (w *toolHub) givenRuntime(p *testProc, runtime string, caps ...string) *givenRuntime {
	t := p.procs.t
	t.Helper()
	if answer := p.order(procOrder{Do: "dial", Sock: filepath.Join(w.h.sockDir, "r.sock")}); answer != "ok" {
		t.Fatal(answer)
	}
	var conn net.Conn
	select {
	case conn = <-p.procs.arrivals(p.name + " relay"):
	case <-time.After(20 * time.Second):
		t.Fatalf("%s never dialled", p.name)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r := &givenRuntime{Peer: rpc.New(runtime, conn)}
	r.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		id, _ := p["session_id"].(string)
		r.mu.Lock()
		start := r.start
		if method != "session.start" {
			r.asked = append(r.asked, method+" "+id)
		}
		r.mu.Unlock()
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: start(p), Cwd: w.h.cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = r.Serve(t.Context(), conn) }()
	can := map[string]bool{"assistant": runtime == "kiro", "send": true, "start": true, "close": runtime != "hermes"}
	for _, c := range caps {
		can[c] = true
	}
	hello := map[string]any{"runtime": runtime, "name": runtime, "version": "1.0.0", "protocol": 1, "launcher": runtime,
		"launchers": []map[string]any{{"name": runtime, "agent": runtime, "prompt_optional": true}}, "caps": can}
	if err := r.Call(t.Context(), "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

func givenStart(w *toolHub, runtime, id string) map[string]any {
	return map[string]any{"launcher": runtime, "visitor": true, "visitor_runtime": runtime,
		"cwd": w.h.cwd, "session_id": id, "prompt": "look at the project"}
}

// A visitor's session on Hermes or Kiro is theirs, with the process it runs in, before the runtime is asked for it: a tool
// request of its commands is its own from the first one on, whatever session it names, or is refused where nothing tells
// whose it is. That holds as long as the session's process runs, whatever its runtime says by then, and after the node
// restarted. The owner's sessions there, from before and from after it, and the owner's terminals keep their tools.
func TestAVisitorsSessionOnARuntimeThatTakesItsID(t *testing.T) {
	for _, runtime := range []string{"hermes", "kiro"} {
		t.Run(runtime, func(t *testing.T) {
			home := realHome(t)
			w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"` + runtime + `"}`)})), newTestProcs(t)
			bridge, terminal := procs.start("bridge"), procs.start("terminal")
			rt := w.givenRuntime(bridge, runtime)
			theirs, owners := bridge.child("visitors-worker"), bridge.child("owners-worker")
			command, ownersCommand := theirs.child("visitors-command"), owners.child("owners-command")
			workers := func(pids map[string]int) {
				rt.tell(t, "runtime.session_pids", map[string]any{"pids": pids})
				_ = rt.Call(t.Context(), "test.taken", nil, nil) // refused, after the node has taken them
			}
			both := map[string]int{givenVisitor: theirs.pid, givenOwners: owners.pid}
			rows := func(ids ...string) { w.runs(rt.Peer, proto.StatusWorking, time.Now(), ids...) }
			ownersKeep := func(when string, p *testProc) {
				t.Helper()
				if as := w.calls(p, givenOwners); !all(as, givenOwners) {
					t.Errorf("%s: the owner's %s asked as %q", when, p.name, as)
				}
				w.checkLocal(p, false, when)
			}
			check := func(when string, told bool) {
				t.Helper()
				if as := w.calls(command, givenVisitor); !all(as, givenVisitor) {
					t.Errorf("%s: a command of the visitor's asked as %q", when, as)
				}
				want := map[bool]string{true: givenVisitor, false: "refused"}[told]
				if as := w.calls(command, "", givenOwners, piMadeUp); !all(as, want) {
					t.Errorf("%s: a command of the visitor's, naming others, asked as %q, want %q", when, as, want)
				}
				if got := w.lists(command, givenOwners); got != givenVisitor && got != "none" {
					t.Errorf("%s: a command of the visitor's was listed the tools of %q", when, got)
				}
				w.checkLocal(command, true, when)
				if told {
					ownersKeep(when, ownersCommand)
				}
				if as := w.calls(terminal, ""); !all(as, "") {
					t.Errorf("%s: the owner's terminal asked as %q", when, as)
				}
			}
			rows(givenOwners)
			workers(both)
			ownersKeep("with no visitor there", ownersCommand)

			asked, answer := make(chan map[string]any, 1), make(chan struct{})
			rt.onStart(func(p map[string]any) string {
				asked <- p
				<-answer
				return givenVisitor
			})
			done := make(chan error, 1)
			go func() {
				_, err := w.h.call("session.start", givenStart(w, runtime, givenVisitor))
				done <- err
			}()
			select {
			case p := <-asked:
				if p["session_id"] != givenVisitor {
					t.Errorf("asked for %v", p)
				}
			case err := <-done:
				t.Fatalf("not started: %v", err)
			}
			if st := string(w.h.state(givenVisitor)); !strings.Contains(st, `"visitor":true`) {
				t.Errorf("not kept as the visitor's when the runtime is asked: %s", st)
			}
			check("before the start is answered", true)
			rows(givenOwners) // a list from just before it
			check("before it is listed", true)
			close(answer)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			rows(givenOwners, givenVisitor)
			check("once it is listed", true)
			workers(map[string]int{givenOwners: owners.pid})
			check("once its runtime tells its process no more", true)

			w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
			check("after a restart, before the runtime is back", false)
			rt = w.givenRuntime(bridge, runtime)
			rows(givenOwners, givenVisitor)
			check("after a restart, before it tells the processes", false)
			workers(both)
			check("after a restart", true)

			w.runs(rt.Peer, proto.StatusOffline, time.Now(), givenOwners, givenVisitor)
			workers(map[string]int{givenOwners: owners.pid})
			check("once the session is closed", true)
			rows(givenOwners)
			check("once it is listed no more", true)
			later := bridge.child("owners-later-worker")
			rows(givenOwners, piOwners)
			workers(map[string]int{givenOwners: owners.pid, piOwners: later.pid})
			check("beside a session the owner started since", true)
			if as := w.calls(later.child("owners-later-command"), piOwners); !all(as, piOwners) {
				t.Errorf("a session the owner started since asked as %q", as)
			}
			theirs.kill()
			ownersKeep("once the visitor's process has ended", ownersCommand)
		})
	}
}

// A session the runtime answers under another id than the one it was given is stopped, and the start refused. One that was
// there before is left alone. A start is not sent when it would go to another runtime than the hub chose.
func TestAVisitorsStartAnsweredUnderAnotherIDIsStopped(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.VisitorGivenID) {
		t.Error("the node does not say that it holds a runtime to the id given")
	}
	for _, runtime := range []string{"hermes", "kiro"} {
		t.Run(runtime, func(t *testing.T) {
			w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"` + runtime + `"}`)})), newTestProcs(t)
			bridge := procs.start("bridge")
			rt := w.givenRuntime(bridge, runtime)
			w.runs(rt.Peer, proto.StatusIdle, time.Now(), givenOwners)
			starts := 0
			answers := func(id string) {
				rt.onStart(func(map[string]any) string { starts++; return id })
			}
			for _, id := range []string{piOther, givenOwners, ""} {
				answers(id)
				if raw, err := w.h.call("session.start", givenStart(w, runtime, givenVisitor)); err == nil {
					t.Errorf("answered as %q: %s", id, raw)
				}
				if st := string(w.h.state(givenOwners)); strings.Contains(st, `"visitor":true`) {
					t.Errorf("answered as %q: the owner's session is the visitor's: %s", id, st)
				}
			}
			if raw, err := w.h.call("sessions.list", map[string]any{}); err != nil || strings.Contains(string(raw), givenVisitor) {
				t.Errorf("a session that did not start is listed: %s %v", raw, err)
			}
			if got := rt.askedOf(piOther); !slices.Contains(got, "session.close") || !slices.Contains(got, "session.interrupt") {
				t.Errorf("the session it answered with was not stopped: %q", got)
			}
			if got := rt.askedOf(givenOwners); len(got) > 0 {
				t.Errorf("the owner's session was asked %q", got)
			}
			if st := string(w.h.state(piOther)); !strings.Contains(st, `"visitor":true`) {
				t.Errorf("the session it answered with is not the visitor's: %s", st)
			}
			before := starts
			answers(givenVisitor)
			for launcher, host := range map[string]string{runtime: "", "claude": "herdr", "claude-desktop": "", "codex-app": ""} {
				p := givenStart(w, "another", givenVisitor)
				p["launcher"], p["host"] = launcher, host
				if _, err := w.h.call("session.start", p); err == nil || starts != before {
					t.Errorf("a start for another runtime went on with %s: %v", launcher, err)
				}
			}
			if _, err := w.h.call("session.start", givenStart(w, runtime, givenVisitor)); err != nil {
				t.Errorf("a start under the id given: %v", err)
			}
			w.runs(rt.Peer, proto.StatusIdle, time.Now(), givenOwners, givenVisitor)
			theirs := bridge.child("visitors-worker")
			rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{givenVisitor: theirs.pid}})
			inside := theirs.child("inside")
			command := inside.child("command")
			// What a runtime in it says of itself or of others changes nothing.
			in := w.givenRuntime(inside, "other")
			in.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{givenOwners: command.pid, piOther: theirs.pid}})
			w.runs(in.Peer, proto.StatusIdle, time.Now(), piMadeUp)
			if as := w.calls(command, "", givenOwners, piOther, piMadeUp); !all(as, givenVisitor) {
				t.Errorf("a runtime inside the visitor's session made its command ask as %q", as)
			}
		})
	}
}

// A visitor's conversation on Kiro starts empty, under the id given, and is the visitor's before its first message.
func TestAVisitorsConversationOnKiro(t *testing.T) {
	const id = "kiro-01a20000-0000-7000-8000-0000000000a3"
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
	rt := w.givenRuntime(procs.start("bridge"), "kiro")
	rt.onStart(func(p map[string]any) string {
		if p["session_id"] != id || p["prompt"] != nil || !strings.Contains(string(w.h.state(id)), `"visitor":true`) {
			t.Errorf("asked for %v, kept %s", p, w.h.state(id))
		}
		return id
	})
	raw, err := w.h.call("assistant.send", map[string]any{"launcher": "kiro", "visitor": true, "visitor_runtime": "kiro", "cwd": filepath.Join(w.h.dir, "assistant"),
		"new_session_id": id, "text": "How is the project?", "origin": "channel", "origin_known": true})
	if err != nil || !strings.Contains(string(raw), id) || !slices.Equal(rt.askedOf(id), []string{"session.send"}) {
		t.Fatalf("%s %v, asked %q", raw, err, rt.askedOf(id))
	}
	if st := string(w.h.state(id)); !strings.Contains(st, `"visitor":true`) || !strings.Contains(st, `"runtime_assistant":true`) {
		t.Errorf("kept as %s", st)
	}
	for _, p := range []map[string]any{
		{"launcher": "claude", "visitor_runtime": "kiro", "visitor": true}, {"launcher": "kiro", "visitor_runtime": "kiro"}, {"launcher": "kiro", "visitor": true},
	} {
		p["cwd"], p["new_session_id"], p["text"] = filepath.Join(w.h.dir, "assistant"), "kiro-01a20000-0000-7000-8000-0000000000a4", "hi"
		if raw, err := w.h.call("assistant.send", p); err == nil {
			t.Errorf("%v was answered %s", p, raw)
		}
	}
}

// A visitor's conversation on OpenCode is held to its id as on Kiro, and to OpenCode's own companion: a user's OpenCode
// server is not asked, nor is anything for a visitor's Agent there. The owner's Agents share a process, which the companion
// does not tell: while the visitor's conversation runs in a process of its own, they and the companion keep their tools.
func TestAVisitorsConversationOnOpenCode(t *testing.T) {
	const id = "opencode-01a20000-0000-7000-8000-0000000000a3"
	if !slices.Contains(nodeproto.Announced, nodeproto.VisitorOpencode) {
		t.Fatal("not announced")
	}
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
	send := map[string]any{"launcher": "opencode", "visitor": true, "visitor_runtime": "opencode", "cwd": filepath.Join(w.h.dir, "assistant"),
		"new_session_id": id, "text": "How is the project?", "origin": "channel", "origin_known": true}
	refused := func(when, method string, p map[string]any, code string) {
		t.Helper()
		if raw, err := w.h.call(method, p); func() bool { re := (*rpc.Error)(nil); return !errors.As(err, &re) || re.Code != code }() {
			t.Errorf("%s: %s %v, want %s", when, raw, err, code)
		}
	}
	server := w.givenRuntime(procs.start("server"), "opencode-4242", "assistant")
	server.onStart(func(p map[string]any) string { t.Errorf("a user's OpenCode server was asked for %v", p); return id })
	send["launcher"] = "opencode-4242"
	refused("on a user's OpenCode server", "assistant.send", send, "visitor_session_mismatch")
	send["launcher"] = "opencode"

	bridge := procs.start("bridge")
	rt := w.givenRuntime(bridge, "opencode", "assistant")
	rt.onStart(func(p map[string]any) string { t.Errorf("asked for an Agent: %v", p); return id })
	refused("an Agent", "session.start", givenStart(w, "opencode", givenVisitor), "visitor_session_mismatch")
	rt.onStart(func(map[string]any) string { return "ses_another" })
	refused("answered under another id", "assistant.send", send, "visitor_session_mismatch")
	if len(rt.askedOf(id)) > 0 || !slices.Contains(rt.askedOf("ses_another"), "session.close") || slices.Contains(rt.askedOf("ses_another"), "session.send") {
		t.Errorf("another id's session was asked %q", rt.askedOf("ses_another"))
	}

	worker, shared := bridge.child("visitors-worker"), bridge.child("shared")
	command, agents := worker.child("visitors-command"), shared.child("agents-command")
	rt.onStart(func(p map[string]any) string {
		if p["session_id"] != id || p["prompt"] != nil || !strings.Contains(string(w.h.state(id)), `"visitor":true`) {
			t.Errorf("asked for %v, kept %s", p, w.h.state(id))
		}
		rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{id: worker.pid}})
		return id
	})
	if raw, err := w.h.call("assistant.send", send); err != nil || !strings.Contains(string(raw), id) || !slices.Equal(rt.askedOf(id), []string{"session.send"}) {
		t.Fatalf("%s %v, asked %q", raw, err, rt.askedOf(id))
	}
	companions := func() int {
		var got struct{ Tools []proto.Tool }
		if err := rt.Call(t.Context(), "mcp.tools", map[string]any{"assistant": true}, &got); err != nil {
			t.Fatal(err)
		}
		return len(got.Tools)
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusIdle} {
		w.runs(rt.Peer, status, time.Now(), id, givenOwners)
		if as := w.calls(command, id, "", givenOwners, piMadeUp); !all(as, id) {
			t.Errorf("%s: a command of the visitor's asked as %q", status, as)
		}
		if as := w.calls(agents, givenOwners); !all(as, givenOwners) || companions() == 0 {
			t.Errorf("%s: the owner's Agent asked as %q, the companion is told %d tools", status, as, companions())
		}
	}
	rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{}})
	worker.kill()
	w.runs(rt.Peer, proto.StatusWorking, time.Now(), id, givenOwners)
	if as := w.calls(agents, ""); !all(as, "refused") {
		t.Errorf("while the visitor's process is not known, an untold one asked as %q", as)
	}
	w.runs(rt.Peer, proto.StatusOffline, time.Now(), id, givenOwners)
	if companions() == 0 {
		t.Error("once the visitor's conversation has no process, the companion is told no tools")
	}
}

// A visitor's start that names no runtime is for a program of the computer's own. A runtime that has a launcher of that name
// is not asked for it, nothing is kept, and the start may be made again. The owner's start of the same name goes on.
func TestAVisitorsStartGoesToNoRuntimeItDoesNotName(t *testing.T) {
	const id = "01a20000-0000-7000-8000-0000000000a6"
	for _, runtime := range []string{"hermes", "kiro"} {
		w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
		rt := w.givenRuntime(procs.start("bridge-"+runtime), runtime)
		starts := map[string]map[string]any{"session.start": givenStart(w, runtime, id)}
		if runtime == "kiro" {
			starts["assistant.send"] = map[string]any{"launcher": "kiro", "visitor": true, "cwd": filepath.Join(w.h.dir, "assistant"),
				"new_session_id": id, "text": "How is the project?", "origin": "channel", "origin_known": true}
		}
		for method, p := range starts {
			delete(p, "visitor_runtime")
			rt.onStart(func(p map[string]any) string { t.Errorf("%s was asked for %v", runtime, p); return id })
			for range 2 {
				_, err := w.h.call(method, p)
				if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != "visitor_unsupported" || !strings.Contains(re.Message, "nothing was started") ||
					!strings.Contains(string(re.Data), `"delivered":"none"`) {
					t.Errorf("%s on %s: %v", method, runtime, err)
				}
				if st := string(w.h.state(id)); st != "" && st != "null" {
					t.Errorf("%s on %s: kept %s", method, runtime, st)
				}
			}
			rt.onStart(func(map[string]any) string { return runtime + "-owners-" + strings.ReplaceAll(method, ".", "-") })
			delete(p, "visitor")
			if _, err := w.h.call(method, p); err != nil {
				t.Errorf("the owner's %s on %s: %v", method, runtime, err)
			}
		}
	}
}

// A command below the process of a visitor's conversation is that conversation's for as long as the process runs, also when
// the conversation is closed, and no visitor's session is running.
func TestACommandOfAClosedVisitorsConversationIsItsOwn(t *testing.T) {
	const id = "kiro-01a20000-0000-7000-8000-0000000000a7"
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
	bridge, terminal := procs.start("bridge"), procs.start("terminal")
	rt := w.givenRuntime(bridge, "kiro")
	rt.onStart(func(map[string]any) string { return id })
	if _, err := w.h.call("assistant.send", map[string]any{"launcher": "kiro", "visitor": true, "visitor_runtime": "kiro", "cwd": filepath.Join(w.h.dir, "assistant"),
		"new_session_id": id, "text": "How is the project?", "origin": "channel", "origin_known": true}); err != nil {
		t.Fatal(err)
	}
	worker := bridge.child("worker")
	command := worker.child("command")
	rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{id: worker.pid}})
	w.runs(rt.Peer, proto.StatusWorking, time.Now(), id)
	check := func(when string) {
		t.Helper()
		if as := w.calls(command, id, "", givenOwners, piMadeUp); !all(as, id) {
			t.Errorf("%s: a command of the visitor's asked as %q", when, as)
		}
		if as := w.calls(terminal, ""); !all(as, "") {
			t.Errorf("%s: the owner's terminal asked as %q", when, as)
		}
	}
	check("while it runs")
	w.runs(rt.Peer, proto.StatusOffline, time.Now(), id)
	check("once it is closed")
}

// Where nothing tells which process a session runs in, as on Windows or where the runtime's sessions run elsewhere, a
// visitor's start is refused with the reason, and the runtime is not asked.
func TestAVisitorsStartWhereItsProcessIsNotKnownSaysWhy(t *testing.T) {
	for _, runtime := range []string{"hermes", "kiro"} {
		w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
		rt := w.givenRuntime(procs.start("bridge-"+runtime), runtime, "assistant", "remote_agent")
		rt.onStart(func(p map[string]any) string { t.Errorf("%s was asked for %v", runtime, p); return givenVisitor })
		starts := map[string]map[string]any{"session.start": givenStart(w, runtime, givenVisitor)}
		if runtime == "kiro" {
			starts["assistant.send"] = map[string]any{"launcher": "kiro", "visitor": true, "visitor_runtime": "kiro", "cwd": filepath.Join(w.h.dir, "assistant"),
				"new_session_id": "kiro-" + givenVisitor, "text": "How is the project?", "origin": "channel", "origin_known": true}
		}
		for method, p := range starts {
			_, err := w.h.call(method, p)
			if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != "visitor_system_unsupported" || re.Message == "" {
				t.Errorf("%s on %s: %v", method, runtime, err)
			}
		}
	}
}

// A visitor's start is kept with the process its session runs in before the runtime is asked, so a node that starts again
// before the runtime has listed the session tells its commands all the same.
func TestAVisitorsStartIsKeptWithItsProcess(t *testing.T) {
	const conversation = "kiro-01a20000-0000-7000-8000-0000000000a5"
	for _, c := range []struct {
		name, runtime, method, id string
		answered                  bool // before the node starts again
	}{
		{"asked", "hermes", "session.start", givenVisitor, false}, {"asked", "kiro", "session.start", givenVisitor, false},
		{"answered", "hermes", "session.start", givenVisitor, true}, {"answered", "kiro", "session.start", givenVisitor, true},
		{"conversation asked", "kiro", "assistant.send", conversation, false}, {"conversation answered", "kiro", "assistant.send", conversation, true},
	} {
		t.Run(c.runtime+" "+c.name, func(t *testing.T) {
			home := realHome(t)
			w, procs := watchTools(newVisitorNodeHarness(t, home, nil)), newTestProcs(t)
			bridge, terminal := procs.start("bridge"), procs.start("terminal")
			rt := w.givenRuntime(bridge, c.runtime)
			command := bridge.child("worker").child("command")
			asked, answer := make(chan struct{}), make(chan struct{})
			rt.onStart(func(map[string]any) string {
				close(asked)
				<-answer
				return c.id
			})
			p := givenStart(w, c.runtime, c.id)
			if c.method == "assistant.send" {
				p = map[string]any{"launcher": c.runtime, "visitor": true, "visitor_runtime": c.runtime, "cwd": filepath.Join(w.h.dir, "assistant"),
					"new_session_id": c.id, "text": "hello", "origin": "channel", "origin_known": true}
			}
			done := make(chan error, 1)
			go func(h *visitorNodeHarness) { _, err := h.call(c.method, p); done <- err }(w.h)
			<-asked
			if err := w.h.peer.Call(t.Context(), "node.info", map[string]any{}, nil); err != nil { // what the node saved before it answers has reached the hub
				t.Fatal(err)
			}
			if st := string(w.h.state(c.id)); !strings.Contains(st, `"visitor":true`) || !strings.Contains(st, `"visitor_process":"`) {
				t.Errorf("kept as %s when the runtime is asked", st)
			}
			if c.answered {
				close(answer)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
			if !c.answered {
				close(answer)
				<-done
			}
			if as := w.calls(command, "", givenOwners, piMadeUp); !all(as, "refused") {
				t.Errorf("a command of the visitor's asked as %q", as)
			}
			w.checkLocal(command, true, "after the node started again")
			if as := w.calls(terminal, givenOwners, ""); slices.Contains(as, "refused") {
				t.Errorf("the owner's terminal asked as %q", as)
			}
		})
	}
}

// An answer that names a session of someone else leaves that session as it is: one that was started meanwhile, one whose
// start is not answered yet, and one that the runtime alone knows of. What the runtime started for the visitor stays the
// visitor's, and the owner's session keeps its tools.
func TestAVisitorsStartAnsweredAsAnotherSessionLeavesIt(t *testing.T) {
	const owners = "01a20000-0000-7000-8000-0000000000a6"
	for _, c := range []struct {
		name     string
		given    bool // the owner's start names its session
		answered bool // before the visitor's is
		listed   bool // by the runtime, with no start
	}{{"started meanwhile", true, true, false}, {"being started", true, false, false}, {"being started, not named", false, false, false}, {"listed alone", false, false, true}} {
		for _, runtime := range []string{"hermes", "kiro"} {
			t.Run(runtime+" "+c.name, func(t *testing.T) {
				w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
				bridge := procs.start("bridge")
				rt := w.givenRuntime(bridge, runtime)
				stray, theirs := bridge.child("stray").child("strays-command"), bridge.child("owners-worker")
				ownersCommand := theirs.child("owners-command")
				asked, answers := make(chan bool, 2), map[bool]chan struct{}{true: make(chan struct{}), false: make(chan struct{})}
				rt.onStart(func(p map[string]any) string {
					visitors := p["session_id"] == givenVisitor
					asked <- visitors
					<-answers[visitors]
					return owners
				})
				call := func(p map[string]any) chan error {
					done := make(chan error, 1)
					go func() { _, err := w.h.call("session.start", p); done <- err }()
					<-asked
					return done
				}
				visitors := call(givenStart(w, runtime, givenVisitor))
				var ownersStart chan error
				if c.listed {
					w.runs(rt.Peer, proto.StatusWorking, time.Now(), owners)
				} else {
					p := map[string]any{"launcher": runtime, "cwd": w.h.cwd, "prompt": "the owner's"}
					if c.given {
						p["session_id"] = owners
					}
					ownersStart = call(p)
				}
				if c.answered {
					close(answers[false])
					if err := <-ownersStart; err != nil {
						t.Fatal(err)
					}
				}
				close(answers[true])
				if err := <-visitors; err == nil {
					t.Error("the visitor's start was taken")
				}
				if !c.answered && !c.listed {
					close(answers[false])
					if err := <-ownersStart; err != nil {
						t.Fatal(err)
					}
				}
				if st := string(w.h.state(owners)); strings.Contains(st, `"visitor":true`) {
					t.Errorf("the other session is the visitor's: %s", st)
				}
				if got := rt.askedOf(owners); len(got) > 0 {
					t.Errorf("the other session was asked %q", got)
				}
				if as := w.calls(stray, "", owners, piMadeUp); !all(as, "refused") {
					t.Errorf("a command of what was started for the visitor asked as %q", as)
				}
				w.checkLocal(stray, true, "beside the other session")
				w.runs(rt.Peer, proto.StatusWorking, time.Now(), owners)
				rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{owners: theirs.pid}})
				_ = rt.Call(t.Context(), "test.taken", nil, nil)
				want := owners
				if c.listed { // nothing but the visitor's start tells of it
					want = givenVisitor
				}
				if as := w.calls(ownersCommand, owners); !all(as, want) {
					t.Errorf("a command of the other session asked as %q, want %q", as, want)
				}
				if as := w.calls(stray, "", owners); !all(as, "refused") {
					t.Errorf("once the other session's process is told, a command of what was started for the visitor asked as %q", as)
				}
			})
		}
	}
}

// What a runtime started for a visitor under another id stays the visitor's for as long as it runs: before it is listed,
// after a list without it, once its process is told, and once it is listed no more.
func TestWhatAVisitorsStartMadeUnderAnotherIDStaysTheVisitors(t *testing.T) {
	const answered = "hermes-01a20000-0000-7000-8000-0000000000a7"
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"hermes"}`)})), newTestProcs(t)
	bridge := procs.start("bridge")
	rt := w.givenRuntime(bridge, "hermes")
	worker, owners := bridge.child("worker"), bridge.child("owners-worker")
	command, ownersCommand := worker.child("command"), owners.child("owners-command")
	rows := func(ids ...string) { w.runs(rt.Peer, proto.StatusWorking, time.Now(), ids...) }
	workers := func(pids map[string]int) {
		rt.tell(t, "runtime.session_pids", map[string]any{"pids": pids})
		_ = rt.Call(t.Context(), "test.taken", nil, nil)
	}
	rows(givenOwners)
	workers(map[string]int{givenOwners: owners.pid})
	rt.onStart(func(map[string]any) string { return answered })
	if _, err := w.h.call("session.start", givenStart(w, "hermes", givenVisitor)); err == nil {
		t.Fatal("taken")
	}
	check := func(when, as string) {
		t.Helper()
		if got := w.calls(command, "", givenOwners); !all(got, as) {
			t.Errorf("%s: a command of what was started asked as %q, want %q", when, got, as)
		}
		w.checkLocal(command, true, when)
		if got := w.calls(ownersCommand, givenOwners); !all(got, givenOwners) {
			t.Errorf("%s: the owner's command asked as %q", when, got)
		}
	}
	check("once it is answered", "refused")
	rows(givenOwners)
	check("after a list without it", "refused")
	rows(givenOwners, answered)
	check("once it is listed", "refused")
	workers(map[string]int{givenOwners: owners.pid, answered: worker.pid})
	check("once its process is told", answered)
	rows(givenOwners)
	workers(map[string]int{givenOwners: owners.pid})
	check("once it is listed no more", answered)
}

// A visitor's conversation is not taken for one that is there already, unless it is that one, asked for again.
func TestAVisitorsConversationIsNoOtherThatIsThere(t *testing.T) {
	const owners, visitors, written = "kiro-01a20000-0000-7000-8000-0000000000a8", "kiro-01a20000-0000-7000-8000-0000000000a9", "01a20000-0000-7000-8000-0000000000aa"
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), map[string]json.RawMessage{owners: json.RawMessage(`{"launcher":"kiro","runtime_assistant":true}`)})), newTestProcs(t)
	rt := w.givenRuntime(procs.start("bridge"), "kiro")
	rt.onStart(func(map[string]any) string { return visitors })
	w.runs(rt.Peer, proto.StatusIdle, time.Now(), owners)
	send := func(id string) (json.RawMessage, error) {
		return w.h.call("assistant.send", map[string]any{"launcher": "kiro", "visitor": true, "visitor_runtime": "kiro", "cwd": filepath.Join(w.h.dir, "assistant"),
			"new_session_id": id, "text": "hello", "origin": "channel", "origin_known": true, "client_msg_id": "to " + id})
	}
	// One the runtime lists, and one of Claude Code's that only its transcript tells of.
	project := filepath.Join(w.h.home, ".claude", "projects", "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","sessionId":"` + written + `","uuid":"u1","cwd":"` + w.h.cwd + `","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"hello"}}` + "\n"
	if err := os.WriteFile(filepath.Join(project, written+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{owners, written} {
		if raw, err := send(id); err == nil {
			t.Errorf("the owner's conversation %s was answered: %s", id, raw)
		}
	}
	for i := range 2 {
		if raw, err := send(visitors); err != nil || i == 1 && !strings.Contains(string(raw), visitors) {
			t.Fatalf("send %d: %s %v, asked %q, kept %s", i, raw, err, rt.askedOf(visitors), w.h.state(visitors))
		}
		w.runs(rt.Peer, proto.StatusWorking, time.Now(), owners, visitors)
	}
	if got := rt.askedOf(owners); len(got) > 0 {
		t.Errorf("the owner's conversation was asked %q", got)
	}
}

// kill ends p.
func (p *testProc) kill() {
	p.procs.t.Helper()
	if proc, err := os.FindProcess(p.pid); err != nil || proc.Kill() != nil {
		p.procs.t.Fatalf("%s cannot be ended", p.name)
	}
	waitUntil(p.procs.t, p.name+" has ended", func() bool { return procinfo.StartMark(p.pid) == "" })
}
