package node

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/focusbox"
	"github.com/nwverse/persona/server/internal/node/codexapptest"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func resetCodexPipeSeen() { codexdesktop.CodexPipeUp = new(codexdesktop.PipeProbe).Up }

func TestCodexDesktopAvailableNeedsThePipeAndTheAppsHome(t *testing.T) {
	home, _ := startFakeCodexBus(t, "thread-a")
	if !codexdesktop.CodexDesktopAvailable(home) {
		t.Fatal("the App's home is not seen")
	}
	if codexdesktop.CodexDesktopAvailable(t.TempDir()) {
		t.Fatal("a home without the App's state is the App's")
	}
	noFakeCodexBus(t)
	if codexdesktop.CodexDesktopAvailable(home) {
		t.Fatal("no bus, yet the App is seen")
	}
}

// A thread the App has not loaded: the App is asked to open it; once the open fails (no codex:// handler), nothing
// is waited for and nothing is sent.
func TestSendCodexDesktopRefusesAtOnceWhenTheLinkCannotOpen(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	defer func(f func(string) error) { codexdesktop.OpenCodexThread = f }(codexdesktop.OpenCodexThread)
	codexdesktop.OpenCodexThread = func(string) error { return fmt.Errorf("codex:// is not registered") }
	n := &Node{dir: t.TempDir()}
	start := time.Now()
	err := n.sendCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-b"}, "hello", nil)
	if code, data := refusalOf(t, err); code != "codex_desktop_not_loaded" || data["delivered"] != deliveredNone {
		t.Fatalf("refusal = %s %v", code, data)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("waited %s for an App that was never asked", time.Since(start))
	}
	select {
	case p := <-bus.turns:
		t.Fatalf("a turn was started: %v", p)
	default:
	}
}

// An image goes to the App as a local file the node saved, next to the text.
func TestSendCodexDesktopSendsImagesAsLocalFiles(t *testing.T) {
	home, bus := startFakeCodexBus(t, "thread-a")
	n := &Node{dir: t.TempDir()}
	img := proto.Image{Mime: "image/png", Data: "iVBORw0KGgo="}
	if err := n.sendCodexDesktop(context.Background(), codexSource{home: home, thread: "thread-a"}, "look", []proto.Image{img}); err != nil {
		t.Fatal(err)
	}
	p := <-bus.turns
	in := p["turnStart"].(map[string]any)["request"].(map[string]any)["input"].([]any)
	if len(in) != 2 || in[1].(map[string]any)["type"] != "localImage" {
		t.Fatalf("input = %v", in)
	}
	path, _ := in[1].(map[string]any)["path"].(string)
	if !strings.HasPrefix(path, n.dir) || !strings.HasSuffix(path, ".png") {
		t.Fatalf("image path %q not under %s", path, n.dir)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// The App's chat lists with the App's sidebar on Windows paths too: a project's root and a thread's directory in
// another case are the same place.
func TestCodexDesktopProjectRootIgnoresCase(t *testing.T) {
	a := &codexAppState{projects: map[string]appdb.CodexAppProject{"p1": appdb.NewCodexAppProject("Alpha", []string{`C:\Work\Alpha`})}}
	if id, name := a.project("t", `c:\work\alpha\sub`); id != "p1" || name != "Alpha" {
		t.Fatalf("project = %q %q", id, name)
	}
	if id, _ := a.project("t", `C:\Work\AlphaBeta`); id != "" {
		t.Fatalf("a sibling with the same prefix is in the project: %q", id)
	}
}

// TestCodexHolderHelper is the child the open-rollout scan reads: it holds a file open (as Codex holds its rollout)
// until killed.
func TestCodexHolderHelper(t *testing.T) {
	path := os.Getenv("PERSONA_CODEX_HOLD")
	if path == "" {
		t.Skip("helper process only")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		exitNodeTest(3)
	}
	defer f.Close()
	os.WriteFile(path+".ready", nil, 0o600)
	time.Sleep(time.Minute)
}

// holdOpenPID's holder on Windows, where a child gets no extra files.
func init() {
	windowsHoldOpen = func(t *testing.T, path string) int { return holdOpen(t, path).Process.Pid }
}

// holdOpen starts a child that holds path open and waits until it does.
func holdOpen(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCodexHolderHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_CODEX_HOLD="+path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(path + ".ready"); err == nil {
			return cmd
		}
		if time.Now().After(deadline) {
			t.Fatal("the holder did not open the file")
		}
	}
}

// The rollouts a process holds open come from its handle table: what another process holds is seen (with its path
// as Windows resolves it), a file it does not hold is not, and a process that has gone is no failure.
func TestScanOpenRolloutsReadsTheHandleTable(t *testing.T) {
	dir := t.TempDir()
	held := filepath.Join(dir, "rollout-2026-11-07T10-00-00-0e000000-0000-4000-8000-000000000001.jsonl")
	other := filepath.Join(dir, "rollout-2026-11-07T10-00-00-0e000000-0000-4000-8000-000000000002.jsonl")
	for _, p := range []string{held, other} {
		if err := os.WriteFile(p, []byte(`{"type":"session_meta","payload":{}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := holdOpen(t, held)
	open, ok := scanOpenRollouts([]codexProcess{{pid: cmd.Process.Pid}})
	if !ok {
		t.Fatal("the holder could not be read")
	}
	paths := open[cmd.Process.Pid]
	if len(paths) != 1 || !sameDir(paths[0], held) || filepath.Base(paths[0]) != filepath.Base(held) {
		t.Fatalf("held open: %v, want %s", paths, held)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	open, ok = scanOpenRollouts([]codexProcess{{pid: cmd.Process.Pid}})
	if !ok || len(open) != 0 {
		t.Fatalf("after the holder exited: %v %v", open, ok)
	}
}

// A Codex CLI running in a plain terminal holds its rollout open: the node sees it as running, so it is not offered
// for a resume (a second `codex resume` would write the same thread), and its state comes from the rollout.
func TestCodexHeldByARunningCLIIsNotResumable(t *testing.T) {
	n, _, _ := codexHistoryNode(t)
	path := rolloutPath(n.codexHome(), startThread)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(event("task_started") + "\n")
	f.Close()
	cmd := holdOpen(t, path)
	n.codices.scan = func() []codexProcess { return []codexProcess{{pid: cmd.Process.Pid}} } // a CLI: no endpoint
	n.codices.checked = func() ([]codexProcess, bool) { return n.codices.scan(), true }
	n.discoverCodex()
	s := byID(listSessions(t, n))[startThread]
	if s.Capabilities == nil || s.Capabilities.Send || s.Status != proto.StatusWorking || !strings.HasPrefix(s.ReadOnlyReason, codexHolderCLI) {
		t.Fatalf("running CLI's thread: status %q reason %q caps %+v", s.Status, s.ReadOnlyReason, s.Capabilities)
	}
	if n.codexResumableIn(t.Context(), startThread, nil) {
		t.Fatal("resumable while a Codex holds its rollout")
	}
	// The list's scan may be up to 30 seconds old: a resume looks again.
	n.codices.mu.Lock()
	n.codices.liveRollouts = nil
	n.codices.mu.Unlock()
	if !n.codexHeldNow(path) {
		t.Fatal("a resume does not see the CLI holding the rollout")
	}
}

// The process scan finds codex.exe, reads CODEX_HOME and the herdr pane from its environment, and app-server's
// --listen from its command line. A child named codex.exe (this test binary copied) plays it.
func TestScanCodexProcessesOSReadsCodexExe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex.exe")
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, b, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "codex home")
	cmd := exec.Command(exe, "-test.run=^TestProcHelper$", "app-server", "--listen", "ws://127.0.0.1:4500")
	cmd.Env = append(os.Environ(), "PERSONA_PROC_HELPER=1", "CODEX_HOME="+home, "HERDR_PANE_ID=w1:p1", "OPENAI_API_KEY=never-kept")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var got *codexProcess
	for deadline := time.Now().Add(10 * time.Second); got == nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		procs, ok := scanCodexProcessesOS()
		if !ok {
			t.Fatal("the scan could not read a codex.exe of this session")
		}
		if i := slices.IndexFunc(procs, func(p codexProcess) bool { return p.pid == cmd.Process.Pid && p.home != "" }); i >= 0 {
			got = &procs[i]
		}
	}
	if got == nil {
		t.Fatal("codex.exe not found")
	}
	if got.home != home || got.pane != "w1:p1" || got.endpoint != "ws://127.0.0.1:4500" {
		t.Fatalf("got %+v", *got)
	}
}

// A control socket Codex serves on Windows is an AF_UNIX file: private when its owner is this user and its access
// list lets nobody else in; a socket others may use is refused.
func TestPrivateSocketOnWindows(t *testing.T) {
	dir, err := os.MkdirTemp("", "cxs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := restrictToMe(dir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := codexdaemon.PrivateSocket(socket); err != nil {
		t.Fatalf("a socket only this user may use: %v", err)
	}
	if err := grantEveryone(socket); err != nil {
		t.Fatal(err)
	}
	if codexdaemon.PrivateSocket(socket) == nil {
		t.Fatal("a socket everyone may use is private")
	}
	if _, _, err := codexdaemon.ValidateEndpoint("unix://" + socket); err == nil {
		t.Fatal("an endpoint everyone may use is accepted")
	}
}

// A drive path is a Unix endpoint, not a URL with a host and a port.
func TestValidateCodexEndpointTakesADrivePath(t *testing.T) {
	dir, err := os.MkdirTemp("", "cxs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := restrictToMe(dir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, _, err := codexdaemon.ValidateEndpoint("unix://" + socket); err != nil {
		t.Fatalf("unix://%s: %v", socket, err)
	}
	if _, _, err := codexdaemon.ValidateEndpoint("unix://" + socket + "?x=1"); err == nil {
		t.Fatal("a query is accepted")
	}
}

// restrictToMe gives path an access list of this user alone (as Codex makes its control directory).
func restrictToMe(path string) error {
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(me.User.Sid)},
	}}, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// grantEveryone adds read and write for Everyone to path's access list.
func grantEveryone(path string) error {
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, _, _ := sd.DACL()
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ | windows.GENERIC_WRITE, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(everyone)},
	}}, old)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

func TestWindowsQueueWithoutFollower(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	profile := filepath.Join(home, ".codex")
	noFakeCodexBus(t)
	oldCLI := codexdesktop.CodexDesktopQueueCLI
	t.Cleanup(func() { codexdesktop.CodexDesktopQueueCLI = oldCLI })
	probes := 0
	codexdesktop.CodexDesktopQueueCLI = func(h string) string {
		probes++
		if h == profile {
			return "codex.exe"
		}
		return ""
	}
	if !codexdesktop.CodexDesktopAvailable(profile) || codexdesktop.CodexDesktopBusAvailable(profile) || codexdesktop.CodexDesktopAvailable("") {
		t.Fatal("queue availability must not imply a follower pipe")
	}
	const id = "11111111-2222-4333-8444-555555555555"
	codexdesktop.OpenCodexThread = func(got string) error {
		if got != id {
			t.Fatal(got)
		}
		return nil
	}
	if cli, queue, err := codexAppStartCLI(profile); err != nil || !queue || cli != "codex.exe" {
		t.Fatalf("start CLI = %q, queue = %t, err = %v", cli, queue, err)
	}
	if _, _, err := codexAppStartCLI(home); err == nil {
		t.Fatal("selected a CLI for a different profile")
	}
	src := codexSource{home: profile, thread: id}
	pass := newListRound()
	probes = 0
	if !pass.codex.desktopQueueAvailable(src) || !pass.codex.desktopQueueAvailable(src) || probes != 1 {
		t.Fatalf("expected one queue probe per home, got %d", probes)
	}
	if pass.codex.desktopQueueAvailable(codexSource{home: profile, thread: "invalid"}) {
		t.Fatal("advertised send for an invalid thread")
	}
	if err := codexdesktop.OpenCodexQueueThread(t.Context(), "other.exe", toCdxSource(src)); err == nil {
		t.Fatal("accepted a different installation")
	}
	if err := codexdesktop.OpenCodexQueueThread(t.Context(), "codex.exe", toCdxSource(src)); err != nil {
		t.Fatal(err)
	}
}

// useCodexPipe points the App bus at name for the test (and forgets whether the last one was up). The App is never
// asked to open a thread either: codex:// would reach the user's App.
func useCodexPipe(t *testing.T, name string) {
	t.Helper()
	old, open := codexdesktop.CodexPipeName, codexdesktop.OpenCodexThread
	codexdesktop.CodexPipeName = func() string { return name }
	codexdesktop.OpenCodexThread = func(string) error { return fmt.Errorf("tests do not open codex:// links") }
	resetCodexPipeSeen()
	t.Cleanup(func() { codexdesktop.CodexPipeName, codexdesktop.OpenCodexThread = old, open; resetCodexPipeSeen() })
}

func listenFakeCodexBus(t *testing.T) (string, net.Listener) {
	return codexapptest.ListenBus(t, useCodexPipe)
}

// noFakeCodexBus: the App bus is a pipe nobody serves.
func noFakeCodexBus(t *testing.T) { useCodexPipe(t, codexapptest.PipeName()) }

func TestFocusLabGate(t *testing.T) {
	codexapptest.CheckPrivateGate(t, newUUID, func(t *testing.T, kind, id, other string) codexapptest.PrivateGate {
		owner := "other"
		if kind == "loaded" {
			owner = id
		}
		home, bus := startFakeCodexBus(t, owner)
		if kind == "absent" {
			noFakeCodexBus(t)
		}
		codexdesktop.OpenCodexThread = func(string) error { t.Fatal("unexpected wake"); return nil }
		useCodexQueueCLI(t, func(string) string { t.Fatal("automatic queue fallback"); return "" })
		path := writeCodexAppRollout(t, home, id, codexAppClient, t.TempDir())
		n, _ := testNode(t)
		n.codices = newCodexRegistry()
		n.codices.threads[id] = codexSource{home, id, path}

		n.codices.threads[other] = codexSource{home, other, writeCodexAppRollout(t, home, other, codexAppClient, t.TempDir())}
		return codexapptest.PrivateGate{
			Home: home, Send: func(method string, p map[string]any) (map[string]any, error) { return request(t, n, method, p) },
			Quiet:  func() bool { return len(bus.turns) == 0 && len(bus.stops) == 0 && len(bus.asked) == 0 },
			Mark:   func() { n.applySessionContentTaint(id, &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}, false) },
			Marked: func() bool { return n.hasSessionContentTaint(id) },
		}
	})
}
func TestFocusLabDefaultPipe(t *testing.T) {
	if !focusbox.Available {
		t.Skip("requires focuslab")
	}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", "")
	id := newUUID()
	home, bus := startFakeCodexBus(t, id)
	codexdesktop.OpenCodexThread = func(string) error { t.Fatal("unneeded wake"); return nil }
	n := &Node{dir: t.TempDir()}
	if _, h, _ := n.focusHold("session.send", id, "ok", sendOpts{}, false, nil); h {
		t.Fatal("normal mode intercepted")
	}
	ctx := sessionexec.WithSendTrace(t.Context(), "stable")
	if e := n.sendCodexDesktop(ctx, codexSource{home: home, thread: id}, "ok", nil); e != nil {
		t.Fatal(e)
	}
	r := (<-bus.turns)["turnStart"].(map[string]any)["request"].(map[string]any)
	if r["clientUserMessageId"] != "stable" || r["threadId"] != id {
		t.Fatal("identity changed")
	}
}

func TestFocusLabNative(t *testing.T) {
	codexapptest.CheckPrivateNative(t, newUUID, rolloutUUID, querySQLite, maybeDelivered,
		func(ctx context.Context, cli, home, base string) (focusbox.Call, func()) {
			s, err := startCodexStdio(ctx, cli, home, base)
			if err != nil {
				t.Fatal(err)
			}
			return s.call, func() { s.close() }
		}, func(home, cli string) {
			noFakeCodexBus(t)
			codexdesktop.OpenCodexThread = func(string) error { t.Fatal("URI invoked"); return nil }
			useCodexQueueCLI(t, func(h string) string {
				if h == home {
					return cli
				}
				return ""
			})
		}, func(home, id string) (codexapptest.PrivateRequest, focusbox.Client) {
			n, _ := testNode(t)
			n.codices = newCodexRegistry()
			n.codices.threads[id] = codexSource{home, id, rolloutPath(home, id)}
			return func(method string, p map[string]any) (map[string]any, error) { return request(t, n, method, p) }, n.privateChat(id)
		})
}
