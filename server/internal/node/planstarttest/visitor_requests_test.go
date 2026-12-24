//go:build !windows

package planstarttest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests ask the node for tools from real processes, over its real sockets: each stands where a visitor's command, or
// a program of the owner's, would be in the process tree.

const (
	procCtlEnv    = "PERSONA_TEST_PROC_CTL"    // the socket a test's process is told what to do over
	procNameEnv   = "PERSONA_TEST_PROC_NAME"   // what the test calls it
	procParentEnv = "PERSONA_TEST_PROC_PARENT" // the shell that starts it and ends: it answers once that is not its parent
)

type procOrder struct {
	Do   string `json:"do"` // ask, start, orphan, dial
	Name string `json:"name,omitempty"`
	Sock string `json:"sock,omitempty"`
	Line string `json:"line,omitempty"`
}

// runTestProcess is a test's process: it does what its test says until the test ends.
func runTestProcess(ctl string) int {
	tick := time.NewTicker(5 * time.Millisecond) // nothing tells a process that its parent has ended
	defer tick.Stop()
	for parent := os.Getenv(procParentEnv); parent != "" && strconv.Itoa(os.Getppid()) == parent; {
		<-tick.C
	}
	conn, err := net.Dial("unix", ctl)
	if err != nil {
		return 1
	}
	fmt.Fprintf(conn, "%s %d\n", os.Getenv(procNameEnv), os.Getpid())
	in := bufio.NewScanner(conn)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var o procOrder
		if json.Unmarshal(in.Bytes(), &o) != nil {
			return 1
		}
		answer := "ok"
		switch o.Do {
		case "ask":
			answer = askNode(o.Sock, o.Line)
		case "start", "orphan":
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), procNameEnv+"="+o.Name, procParentEnv+"=")
			if o.Do == "orphan" { // a shell starts it in the background and ends
				cmd = exec.Command("/bin/sh", "-c", procParentEnv+`=$$ "$0" &`, os.Args[0])
				cmd.Env = append(os.Environ(), procNameEnv+"="+o.Name)
			}
			if err := cmd.Start(); err != nil {
				answer = err.Error()
			}
			go func() { _ = cmd.Wait() }()
		case "dial": // the runtime's connection of this process, spoken for by the test
			rt, err := net.Dial("unix", o.Sock)
			if err != nil {
				answer = err.Error()
				break
			}
			relay, err := net.Dial("unix", ctl)
			if err != nil {
				return 1
			}
			fmt.Fprintf(relay, "%s relay\n", os.Getenv(procNameEnv))
			go func() { _, _ = io.Copy(rt, relay); _ = rt.Close() }()
			go func() { _, _ = io.Copy(relay, rt); _ = relay.Close() }()
		}
		b, _ := json.Marshal(answer)
		if _, err := conn.Write(append(b, '\n')); err != nil {
			return 1
		}
	}
	return 0
}

func askNode(sock, line string) string {
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return err.Error()
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = conn.Write([]byte(line + "\n"))
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err.Error()
	}
	return reply
}

// testProcs are a test's processes, by name.
type testProcs struct {
	t    *testing.T
	ctl  string
	come sync.Map // name → chan net.Conn
}

type testProc struct {
	procs *testProcs
	name  string
	pid   int
	conn  net.Conn
	in    *bufio.Reader
}

func newTestProcs(t *testing.T) *testProcs {
	t.Helper()
	p := &testProcs{t: t, ctl: filepath.Join(visitorTestSockDir(t), "ctl")}
	ln, err := net.Listen("unix", p.ctl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				line, err := readLine(conn)
				if err != nil {
					return
				}
				p.arrivals(line) <- conn
			}()
		}
	}()
	return p
}

// readLine reads conn's first line alone: what follows is the test's.
func readLine(conn net.Conn) (string, error) {
	var out []byte
	for b := make([]byte, 1); ; {
		if _, err := conn.Read(b); err != nil {
			return "", err
		} else if b[0] == '\n' {
			return string(out), nil
		}
		out = append(out, b[0])
	}
}

func (p *testProcs) arrivals(line string) chan net.Conn {
	name, what, _ := strings.Cut(line, " ")
	if what == "relay" {
		name += " relay"
	}
	c, _ := p.come.LoadOrStore(name, make(chan net.Conn, 4))
	if what != "relay" && what != "" {
		p.come.Store(name+" pid", what)
	}
	return c.(chan net.Conn)
}

func (p *testProcs) wait(name string) *testProc {
	p.t.Helper()
	select {
	case conn := <-p.arrivals(name):
		p.t.Cleanup(func() { _ = conn.Close() })
		pid, _ := p.come.Load(name + " pid")
		n, err := strconv.Atoi(pid.(string))
		if err != nil {
			p.t.Fatal(err)
		}
		return &testProc{procs: p, name: name, pid: n, conn: conn, in: bufio.NewReader(conn)}
	case <-time.After(20 * time.Second):
		p.t.Fatalf("process %s never came", name)
		return nil
	}
}

// env is what makes a command of this binary the process name.
func (p *testProcs) env(name string) []string {
	return []string{procCtlEnv + "=" + p.ctl, procNameEnv + "=" + name}
}

// start starts process name as the test's own child.
func (p *testProcs) start(name string) *testProc {
	p.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), p.env(name)...)
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return p.wait(name)
}

func (p *testProc) order(o procOrder) string {
	p.procs.t.Helper()
	b, _ := json.Marshal(o)
	if _, err := p.conn.Write(append(b, '\n')); err != nil {
		p.procs.t.Fatalf("%s: %v", p.name, err)
	}
	line, err := p.in.ReadString('\n')
	if err != nil {
		p.procs.t.Fatalf("%s: %v", p.name, err)
	}
	var answer string
	_ = json.Unmarshal([]byte(line), &answer)
	return answer
}

// child starts process name below p; orphan starts it so that its parent has ended.
func (p *testProc) child(name string) *testProc {
	p.procs.t.Helper()
	p.order(procOrder{Do: "start", Name: name})
	return p.procs.wait(name)
}

func (p *testProc) orphan(name string) *testProc {
	p.procs.t.Helper()
	p.order(procOrder{Do: "orphan", Name: name})
	return p.procs.wait(name)
}

// asClaude writes the file by which Claude Code says that p runs session.
func (p *testProc) asClaude(home, session string) {
	p.procs.t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		p.procs.t.Fatal(err)
	}
	_, start, _ := strings.Cut(procinfo.StartMark(p.pid), ":")
	b, _ := json.Marshal(map[string]any{"pid": p.pid, "sessionId": session, "procStart": start, "entrypoint": "cli", "kind": "interactive", "status": "busy"})
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(p.pid)+".json"), b, 0o600); err != nil {
		p.procs.t.Fatal(err)
	}
}

// toolHub is what the hub of h is asked for tools.
type toolHub struct {
	h     *visitorNodeHarness
	mu    sync.Mutex
	asked []map[string]any
}

func watchTools(h *visitorNodeHarness) *toolHub {
	w := &toolHub{h: h}
	inner := h.peer.OnRequest
	h.peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "mcp.tools" || method == "mcp.call" {
			p := map[string]any{"method": method}
			_ = json.Unmarshal(raw, &p)
			w.mu.Lock()
			w.asked = append(w.asked, p)
			w.mu.Unlock()
		}
		if method == "mcp.call" {
			return proto.TextResult("the hub's answer", false), nil
		}
		return inner(ctx, method, raw)
	}
	return w
}

func (w *toolHub) took() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.asked
	w.asked = nil
	return out
}

// calls asks for a tool from p, naming each session of named, and returns the sessions the hub was asked as,
// "refused" for a call it never heard of.
func (w *toolHub) calls(p *testProc, named ...string) (as []string) {
	p.procs.t.Helper()
	for _, session := range named {
		for _, assistant := range []bool{false, true} {
			w.took()
			line, _ := json.Marshal(map[string]any{"kind": "mcp.call", "name": "example_tool", "args": map[string]any{}, "session_id": session, "assistant": assistant})
			answer := p.order(procOrder{Do: "ask", Sock: filepath.Join(w.h.sockDir, "n.sock"), Line: string(line)})
			asked := w.took()
			switch {
			case len(asked) == 0 && strings.Contains(answer, `"is_error":true`):
				as = append(as, "refused")
			case len(asked) == 1:
				as = append(as, fmt.Sprint(asked[0]["session_id"]))
			default:
				p.procs.t.Fatalf("%s naming %q: asked %v, answered %s", p.name, session, asked, answer)
			}
		}
	}
	return as
}

// lists asks for the tools from p naming session, and returns the session the hub was asked as, "none" when it was not
// asked and no tool was listed.
func (w *toolHub) lists(p *testProc, session string) string {
	p.procs.t.Helper()
	w.took()
	line, _ := json.Marshal(map[string]any{"kind": "mcp.tools", "session_id": session})
	answer := p.order(procOrder{Do: "ask", Sock: filepath.Join(w.h.sockDir, "n.sock"), Line: string(line)})
	if asked := w.took(); len(asked) > 0 {
		return fmt.Sprint(asked[0]["session_id"])
	} else if strings.Contains(answer, `"tools":[]`) {
		return "none"
	}
	return "from before" // the node still has the list the hub gave for it
}

func all(as []string, want string) bool {
	return !slices.ContainsFunc(as, func(s string) bool { return s != want })
}

// piRuntime is a Pi runtime connected by process p.
func (w *toolHub) piRuntime(p *testProc, runtime string) (rt *rpc.Peer, leave func()) {
	p.procs.t.Helper()
	return w.runtimeOf(p, runtime, "pi")
}

// runtimeOf is a runtime that runs agent, connected by process p.
func (w *toolHub) runtimeOf(p *testProc, runtime, agent string) (rt *rpc.Peer, leave func()) {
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
	rt = rpc.New(runtime, conn)
	rt.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: piVisitor, Agent: "pi", Cwd: w.h.cwd, Status: proto.StatusOffline}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = rt.Serve(t.Context(), conn) }()
	companion := runtime == "pi-files"
	hello := map[string]any{"runtime": runtime, "agent": agent, "name": "Pi", "version": "1.0.0", "protocol": 1,
		"caps": map[string]bool{"assistant": true, "send": true, "start": companion, "standing_memory": true}}
	if companion {
		hello["launchers"] = []map[string]string{{"name": "pi-web", "agent": "pi"}}
	}
	if err := rt.Call(t.Context(), "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}
	return rt, func() { _ = conn.Close() }
}

// runs lists ids as rt's sessions with status, and waits until the node has them so.
func (w *toolHub) runs(rt *rpc.Peer, status string, at time.Time, ids ...string) {
	t := w.h.t
	t.Helper()
	var rows []any
	for _, id := range ids {
		rows = append(rows, map[string]any{"session_id": id, "cwd": w.h.cwd, "agent": "pi", "status": status, "updated_at": at})
	}
	if err := rt.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the node lists the sessions", func() bool {
		raw, err := w.h.call("sessions.list", map[string]any{})
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err != nil || json.Unmarshal(raw, &list) != nil {
			return false
		}
		return !slices.ContainsFunc(ids, func(id string) bool {
			return !slices.ContainsFunc(list.Sessions, func(s proto.Session) bool { return s.SessionID == id && s.Status == status })
		})
	})
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(20 * time.Second); !ok(); <-tick.C {
		if time.Now().After(end) {
			t.Fatalf("not in time: %s", what)
		}
	}
}

const (
	piVisitor = "01a10000-0000-7000-8000-0000000000e1"
	piOther   = "01a10000-0000-7000-8000-0000000000e3" // another visitor's
	piOwners  = "01a10000-0000-7000-8000-0000000000e4"
	piMadeUp  = "01a10000-0000-7000-8000-0000000000e5"
)

// startPiVisitor starts a visitor's session on Pi through its companion, as the hub does, and sends it its first message.
func (w *toolHub) startPiVisitor(companion *testProc) {
	t := w.h.t
	t.Helper()
	w.piRuntime(companion, "pi-files")
	if _, err := w.h.call("session.start", map[string]any{"launcher": "pi-web", "visitor": true, "cwd": w.h.cwd, "session_id": "01a10000-0000-7000-8000-0000000000e2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.h.call("session.send", map[string]any{"session_id": piVisitor, "visitor": true, "text": "look at the project", "client_msg_id": "first"}); err != nil {
		t.Fatal(err)
	}
}

// restarted is states as the hub's store gives them back to a node that starts again: as db.NodeSession, through
// PostgreSQL where the tests have one.
func restarted(t *testing.T, h *visitorNodeHarness) map[string]json.RawMessage {
	t.Helper()
	h.mu.Lock()
	rows := map[string]db.NodeSession{}
	for id, raw := range h.savedStates {
		var row db.NodeSession
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		rows[id] = row
	}
	h.mu.Unlock()
	if url := os.Getenv(dbtest.Env); url != "" {
		store, err := db.Open(t.Context(), url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		machine := "visitor-requests-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		for id, row := range rows {
			if err := store.PutNodeSession(t.Context(), machine, id, row); err != nil {
				t.Fatal(err)
			}
		}
		if rows, err = store.NodeSessions(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	out := map[string]json.RawMessage{}
	for id, row := range rows {
		out[id], _ = json.Marshal(row)
	}
	h.close()
	return out
}

func realHome(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(visitorTestSockDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// ask is what the node answers p's request line.
func (w *toolHub) ask(p *testProc, line string) string {
	p.procs.t.Helper()
	return p.order(procOrder{Do: "ask", Sock: filepath.Join(w.h.sockDir, "n.sock"), Line: line})
}

// localRequests are requests a command makes beside tools, which a visitor's gets refused.
func localRequests(t *testing.T) (lines []string) {
	t.Helper()
	key, _ := os.ReadFile(nodeclient.LaunchKeyPath())
	for _, req := range []map[string]any{
		{"kind": "kb.search", "query": "plans"}, {"kind": "notify", "title": "hello"}, {"kind": "net.list"}, {"kind": "net.audit"}, {"kind": "net.expose"},
		{"kind": "net.dial", "machine": "server", "port": 22}, {"kind": "launcher.env", "name": "gateway"}, {"kind": "launcher.pi"},
		{"kind": "secret.env", "ticket": "one"}, {"kind": "bundle_update.cancel"}, {"kind": nodeclient.LarkCLIReadonlyKind, "input": map[string]any{"cwd": "/", "args": []string{"im"}}}} {
		req["launch_key"] = strings.TrimSpace(string(key))
		line, _ := json.Marshal(req)
		lines = append(lines, string(line))
	}
	return lines
}

const refusedLocally = "this conversation cannot use this command"

func (w *toolHub) checkLocal(p *testProc, refused bool, when string) {
	t := p.procs.t
	t.Helper()
	for _, line := range localRequests(t) {
		answer, says := w.ask(p, line), refusedLocally
		if strings.Contains(line, nodeclient.LarkCLIReadonlyKind) {
			says = i18n.T(i18n.Default, "node-larkgate.runtime_denied")
		}
		if strings.Contains(answer, says) != refused {
			t.Errorf("%s: %s, asked by %s, was answered %s", when, line, p.name, answer)
		}
	}
}

// A tool request from a command in a visitor's session on Pi is that session's, whatever session it names: none, the
// owner's, another visitor's or one there is not. Where Pi runs several sessions in one process, nothing tells whose a
// command is, so it gets no tools unless it names the visitor's session. That holds while Pi's connection is gone and once
// it is back, and after the node restarted. Once Pi runs no visitor's session, its commands are the owner's again.
func TestRequestsFromAPiVisitorsSessionAreItsOwn(t *testing.T) {
	named := []string{"", piOwners, piOther, piMadeUp}
	for _, c := range []struct {
		runtime string
		runs    []string // the sessions its process runs
		as      string   // what a command that names another session is asked as
	}{{"pi-4242", []string{piVisitor}, piVisitor}, {"pi-web", []string{piVisitor, piOwners}, "refused"}} {
		t.Run(c.runtime, func(t *testing.T) {
			home := realHome(t)
			states := map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi-web"}`), piOther: json.RawMessage(`{"visitor":true,"launcher":"claude","stop_cause":"exit"}`)}
			w, procs := watchTools(newVisitorNodeHarness(t, home, states)), newTestProcs(t)
			pi := procs.start("pi")
			rt, leave := w.piRuntime(pi, c.runtime)
			w.startPiVisitor(procs.start("companion"))
			w.runs(rt, proto.StatusWorking, time.Now(), c.runs...)
			command := pi.child("command").child("its-child")
			list := map[string]string{"refused": "none"}[c.as]
			if list == "" {
				list = c.as
			}
			check := func(when string) {
				t.Helper()
				if as := w.calls(command, named...); !all(as, c.as) {
					t.Errorf("%s: a command of the visitor's asked as %q, want %s", when, as, c.as)
				}
				if as := w.calls(command, piVisitor); !all(as, piVisitor) {
					t.Errorf("%s: a command, naming its own session, asked as %q", when, as)
				}
				if got := w.lists(command, piOwners); got != list {
					t.Errorf("%s: a command of the visitor's was listed the tools of %q, want %q", when, got, list)
				}
				w.checkLocal(command, true, when)
			}
			check("while Pi works")
			w.runs(rt, proto.StatusIdle, time.Now(), c.runs...)
			check("once Pi is idle")
			// The owner's own session in the same process asks through Pi's connection, which names it.
			if slices.Contains(c.runs, piOwners) {
				w.took()
				if res := callFrom(t, rt, piOwners); res.IsError {
					t.Errorf("the owner's session on Pi: %+v", res)
				} else if asked := w.took(); len(asked) != 1 || asked[0]["session_id"] != piOwners {
					t.Errorf("the owner's session on Pi asked as %v", asked)
				}
			}
			for _, session := range []string{"", piMadeUp} {
				w.took()
				if res := callFrom(t, rt, session); !res.IsError || len(w.took()) > 0 {
					t.Errorf("Pi asking for no session it runs (%q) was answered %+v", session, res)
				}
			}
			leave()
			waitUntil(t, "Pi's connection is gone", func() bool {
				raw, _ := w.h.call("sessions.list", map[string]any{})
				return !strings.Contains(string(raw), `"status":"idle"`)
			})
			check("while Pi is not connected")
			rt, _ = w.piRuntime(pi, c.runtime)
			check("once Pi is connected again, before it says what it runs")
			w.runs(rt, proto.StatusIdle, time.Now(), c.runs...)
			check("once Pi is connected again")
			// The node starts again with what the hub kept, and a new connection to it: Pi has not come back yet.
			w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
			check("after a restart, before Pi is back")
			rt, _ = w.piRuntime(pi, c.runtime)
			w.runs(rt, proto.StatusIdle, time.Now(), c.runs...)
			check("after a restart, with Pi back")
			w.runs(rt, proto.StatusIdle, time.Now(), piOwners)
			if as := w.calls(command, piOwners); !all(as, piOwners) {
				t.Errorf("a command of the owner's, once Pi runs no visitor's session, asked as %q", as)
			}
			w.checkLocal(command, false, "once Pi runs no visitor's session")
		})
	}
}

// The owner's own sessions and programs keep their tools while a visitor's session on Pi works, and after: Claude Code, a
// Pi in a terminal and its commands, a terminal opened before it, one opened meanwhile, and what the system starts by
// itself (a timer's program has no parent of the owner's either).
func TestTheOwnersRequestsStayTheirsBesideAPiVisitor(t *testing.T) {
	home := realHome(t)
	const claude, codexOwners = "11111111-2222-4333-8444-555555555555", "019b0000-0000-7000-8000-000000000001"
	w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi"}`), claude: json.RawMessage(`{"launcher":"claude"}`)})), newTestProcs(t)
	terminal := procs.start("terminal")
	before := terminal.child("before")
	other := terminal.child("shell").child("owners-pi")
	ort, _ := w.piRuntime(other, "pi-4343")
	w.runs(ort, proto.StatusWorking, time.Now(), piOwners)
	owners := procs.start("claude")
	owners.asClaude(home, claude)
	inClaude, inPi := owners.child("claude-child"), other.child("owners-pi-child")

	pi := procs.start("pi")
	rt, leave := w.piRuntime(pi, "pi-4242")
	w.startPiVisitor(procs.start("companion"))
	w.runs(rt, proto.StatusWorking, time.Now(), piVisitor)
	opened := terminal.child("sh").orphan("opened-terminal").child("in-opened-terminal")
	timer := terminal.child("sh2").orphan("timer")
	check := func(when string) {
		t.Helper()
		for _, c := range []struct {
			p     *testProc
			named []string
		}{{before, []string{"", claude, codexOwners}}, {opened, []string{"", claude, piOwners}}, {timer, []string{"", claude}}, {inClaude, []string{claude}}, {inPi, []string{"", piOwners}}} {
			var want []string
			for _, id := range c.named {
				want = append(want, id, id)
			}
			if as := w.calls(c.p, c.named...); !slices.Equal(as, want) {
				t.Errorf("%s: %s of the owner's asked as %q, want %q", when, c.p.name, as, want)
			}
			w.checkLocal(c.p, false, when)
		}
		if res := callFrom(t, ort, piOwners); res.IsError {
			t.Errorf("%s: the owner's Pi: %+v", when, res)
		}
	}
	check("while the visitor's session works")
	w.runs(rt, proto.StatusIdle, time.Now(), piVisitor)
	check("while the visitor's session is idle")
	leave()
	_ = pi.conn.Close() // it ends
	check("once the visitor's Pi has ended")
	w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
	ort, _ = w.piRuntime(other, "pi-4343")
	w.runs(ort, proto.StatusWorking, time.Now(), piOwners)
	check("after a restart")
}

// callFrom is rt's call of a tool for session, over its own connection.
func callFrom(t *testing.T, rt *rpc.Peer, session string) (res proto.ToolResult) {
	t.Helper()
	if err := rt.Call(t.Context(), "mcp.call", map[string]any{"name": "example_tool", "session_id": session}, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// A runtime started by a command in a visitor's session asks for nobody's tools, whatever runtime it says it is and
// whatever session it lists; nor does it get a ticket for one.
func TestARuntimeInsideAVisitorsSessionGetsNoTools(t *testing.T) {
	const claude = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c"
	home := realHome(t)
	w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi"}`), claude: json.RawMessage(`{"visitor":true,"launcher":"claude"}`)})), newTestProcs(t)
	pi, terminal := procs.start("pi"), procs.start("claude")
	rt, _ := w.piRuntime(pi, "pi-4242")
	w.startPiVisitor(procs.start("companion"))
	w.runs(rt, proto.StatusWorking, time.Now(), piVisitor)
	terminal.asClaude(home, claude)
	for i, from := range []*testProc{pi, terminal} {
		for _, runtime := range []string{"pi-5151", "other"} {
			inner, _ := w.piRuntime(from.child(fmt.Sprintf("inner-%d-%s", i, runtime)), runtime+strconv.Itoa(i))
			w.runs(inner, proto.StatusWorking, time.Now(), piMadeUp)
			for _, session := range []string{piMadeUp, ""} {
				if res := callFrom(t, inner, session); !res.IsError {
					t.Errorf("%s inside %s, for %q: %+v", runtime, from.name, session, res)
				}
			}
			var list struct {
				Tools []proto.Tool `json:"tools"`
			}
			if err := inner.Call(t.Context(), "mcp.tools", map[string]any{"session_id": piMadeUp}, &list); err != nil || len(list.Tools) > 0 {
				t.Errorf("%s inside %s was listed %d tools (%v)", runtime, from.name, len(list.Tools), err)
			}
			if err := inner.Call(t.Context(), "runtime.a2a_mcp", map[string]any{"session_id": piMadeUp}, nil); err == nil {
				t.Errorf("%s inside %s got a ticket", runtime, from.name)
			}
			w.runs(inner, proto.StatusWorking, time.Now())
		}
	}
	owners, _ := w.piRuntime(procs.start("owners-pi"), "pi-6161")
	w.runs(owners, proto.StatusWorking, time.Now(), piOwners)
	if res := callFrom(t, owners, piOwners); res.IsError {
		t.Errorf("the owner's Pi: %+v", res)
	}
	if err := owners.Call(t.Context(), "runtime.a2a_mcp", map[string]any{"session_id": piMadeUp}, nil); err != nil {
		t.Errorf("a ticket for a session the owner's Pi is starting: %v", err)
	}
}

// A tool request from inside a visitor's session on Claude Code, in a conversation or a terminal, on Codex or on
// Antigravity is that session's as well, whatever session it names.
func TestRequestsFromAVisitorsSessionOnTheOtherLaunchersAreItsOwn(t *testing.T) {
	testOtherLaunchers(t, true)
}

// The owner's sessions on them keep their tools beside a visitor's.
func TestTheOwnersSessionsOnTheOtherLaunchersKeepTheirTools(t *testing.T) {
	testOtherLaunchers(t, false)
}

func testOtherLaunchers(t *testing.T, visitor bool) {
	const given, owners = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "11111111-2222-4333-8444-555555555555"
	named := []string{"", owners, piOther, piMadeUp}
	background := func(procs *testProcs, name string) string { // a shell line that starts the process beside the launcher's own
		return strings.Join(procs.env(name), " ") + " " + strconvQuote(os.Args[0]) + " </dev/null >/dev/null 2>&1 &\n"
	}
	states := func() map[string]json.RawMessage {
		return map[string]json.RawMessage{owners: json.RawMessage(`{"launcher":"claude"}`), piOther: json.RawMessage(`{"visitor":true,"launcher":"claude"}`)}
	}
	check := func(t *testing.T, w *toolHub, p *testProc, ids ...string) {
		t.Helper()
		if !visitor {
			if as := w.calls(p, append(ids, owners)...); slices.Contains(as, "refused") {
				t.Errorf("a process of the owner's session asked as %q", as)
			}
			w.checkLocal(p, false, "in the owner's session")
			return
		}
		for _, as := range w.calls(p, named...) {
			if !slices.Contains(append(ids, "refused"), as) {
				t.Errorf("a process of the visitor's session asked as %q, want %q or refused", as, ids)
			}
		}
		if got := w.lists(p, owners); !slices.Contains(append(ids, "none"), got) {
			t.Errorf("a process of the visitor's session was listed the tools of %q", got)
		}
		w.checkLocal(p, true, "in the visitor's session")
	}
	home := func(t *testing.T) string {
		t.Helper()
		dir := realHome(t)
		if err := os.MkdirAll(filepath.Join(dir, ".local", "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	script := func(t *testing.T, home, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, ".local", "bin", name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("claude conversation", func(t *testing.T) {
		dir := home(t)
		w, procs := watchTools(newVisitorNodeHarness(t, dir, states())), newTestProcs(t)
		ready := filepath.Join(dir, "ready") // it is starting until then, as personad launch is before Claude Code runs
		script(t, dir, "claude", strings.Replace(fakeStreamingClaudeScript(w.h.logDir), "\nn=1\n", "\n"+background(procs, "in-claude")+"until [ -e "+strconvQuote(ready)+" ]; do sleep 0.05; done\nn=1\n", 1))
		sent := make(chan error, 1)
		go func() {
			_, err := w.h.call("assistant.send", map[string]any{"cwd": filepath.Join(w.h.dir, "assistant"), "launcher": "claude", "text": "hi", "new_session_id": given, "visitor": visitor, "origin": "channel", "origin_known": true})
			sent <- err
		}()
		p := procs.wait("in-claude")
		if answer := w.ask(p, localRequests(t)[6]); strings.Contains(answer, refusedLocally) {
			t.Errorf("the launcher's settings, asked as the session starts: %s", answer)
		}
		if err := os.WriteFile(ready, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		check(t, w, p, given)
	})
	t.Run("claude in a terminal", func(t *testing.T) {
		dir, st := home(t), states()
		st[given] = json.RawMessage(fmt.Sprintf(`{"visitor":%v,"launcher":"claude"}`, visitor))
		w, procs := watchTools(newVisitorNodeHarness(t, dir, st)), newTestProcs(t)
		claude := procs.start("claude")
		claude.asClaude(dir, given)
		p := claude.child("in-claude")
		if as := w.calls(p, named...); visitor && !all(as, given) {
			t.Errorf("a process of the visitor's Claude Code asked as %q", as)
		}
		check(t, w, p, given)
		w = watchTools(newVisitorNodeHarness(t, dir, restarted(t, w.h)))
		if as := w.calls(p, named...); visitor && !all(as, given) {
			t.Errorf("a process of the visitor's Claude Code, after a restart, asked as %q", as)
		}
		check(t, w, p, given)
	})
	t.Run("codex", func(t *testing.T) {
		dir := home(t)
		t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex"))
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		w, procs := watchTools(newVisitorNodeHarness(t, dir, states())), newTestProcs(t)
		script(t, dir, "codex", "#!/bin/sh\ncase \"$1\" in --version|-V) echo 'codex 0.1.0'; exit 0;; esac\n"+background(procs, "in-codex")+
			"PERSONA_FAKE_CODEX_SPACE_LOG="+strconvQuote(filepath.Join(dir, "codex.log"))+" exec "+strconvQuote(os.Args[0])+"\n")
		raw, err := w.h.call("assistant.send", map[string]any{"cwd": filepath.Join(w.h.dir, "assistant"), "launcher": "codex", "text": "hi", "new_session_id": given, "visitor": visitor, "origin": "channel", "origin_known": true})
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &reply)
		check(t, w, procs.wait("in-codex"), given, reply.SessionID)
	})
	t.Run("agy", func(t *testing.T) {
		dir := home(t)
		procs := newTestProcs(t)
		t.Setenv(fakeAgyWorkerEnv, strings.Join(procs.env("in-agy"), "\n"))
		plantFakeAgy(t, dir)
		w := watchTools(newVisitorNodeHarness(t, dir, states()))
		waitUntil(t, "the agy companion is there", func() bool {
			raw, _ := w.h.call("launchers.list", map[string]any{})
			return strings.Contains(string(raw), `"guest_isolation":true`)
		})
		start := map[string]any{"cwd": filepath.Join(w.h.dir, "assistant"), "launcher": "agy", "text": "hi", "new_session_id": given, "origin_known": true}
		if visitor {
			start["visitor"], start["visitor_bind"] = true, "conversation"
		}
		raw, err := w.h.call("assistant.send", start)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &reply)
		check(t, w, procs.wait("in-agy").child("command"), given, reply.SessionID)
	})
}

// A runtime that a command in a visitor's session starts may also list that very session, under a runtime id of its own or
// in the place of the session's own Pi. Its requests are the visitor's then: one that names no session, or another, is
// refused, for a tool the hub runs and for one this node does. The session's other commands stay bound to it.
func TestARuntimeThatListsTheVisitorsSessionItIsInIsBoundToIt(t *testing.T) {
	const claude = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c"
	for _, c := range []struct{ name, visitor, runtime, agent string }{
		{"in Claude Code", claude, "inner", "other"},
		{"in Claude Code, as Pi", claude, "pi-5151", "pi"},
		{"in a terminal's Pi", piVisitor, "inner", "other"},
		{"in the place of a terminal's Pi", piVisitor, "pi-4242", "other"},
		{"in the place of a terminal's Pi, as Pi", piVisitor, "pi-4242", "pi"},
		{"in pi-web", piVisitor, "inner", "other"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := realHome(t)
			w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"claude"}`), claude: json.RawMessage(`{"visitor":true,"launcher":"claude"}`)})), newTestProcs(t)
			parent, shared := procs.start("parent"), c.name == "in pi-web"
			if c.visitor == claude {
				parent.asClaude(home, claude)
			} else {
				rt, _ := w.piRuntime(parent, map[bool]string{true: "pi-web", false: "pi-4242"}[shared])
				w.startPiVisitor(procs.start("companion"))
				w.runs(rt, proto.StatusWorking, time.Now(), piVisitor)
				if own := callFrom(t, rt, piVisitor); own.IsError {
					t.Errorf("the visitor's own Pi, for its session: %+v", own)
				}
			}
			sibling := parent.child("sibling")
			inner, _ := w.runtimeOf(parent.child("inner"), c.runtime, c.agent)
			w.runs(inner, proto.StatusWorking, time.Now(), c.visitor, piMadeUp)
			for _, tool := range []string{"example_tool", "mail_save_attachment"} {
				for _, session := range []string{"", piMadeUp, piOwners} {
					w.took()
					var res proto.ToolResult
					err := inner.Call(t.Context(), "mcp.call", map[string]any{"name": tool, "args": map[string]any{}, "session_id": session}, &res)
					if asked := w.took(); err != nil || !res.IsError || len(asked) > 0 || !strings.Contains(res.Content[0].Text, i18n.T(i18n.Default, "assistant-tool_visibility.refused")) {
						t.Errorf("%s for %q: %+v (%v), the hub was asked %v", tool, session, res, err, asked)
					}
				}
			}
			for _, session := range []string{"", piMadeUp} {
				var list struct {
					Tools []proto.Tool `json:"tools"`
				}
				if err := inner.Call(t.Context(), "mcp.tools", map[string]any{"session_id": session}, &list); err != nil || len(list.Tools) > 0 {
					t.Errorf("listed %d tools for %q (%v)", len(list.Tools), session, err)
				}
			}
			want := map[bool]string{true: "refused", false: c.visitor}[shared]
			if as := w.calls(sibling, "", piOwners); !all(as, want) {
				t.Errorf("another command of the visitor's asked as %q, want %s", as, want)
			}
		})
	}
}
