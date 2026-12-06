package ternhost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modules/engines-extra/terncli"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeTern answers the Tern host's tern commands from canned layouts (by window) and processes (by block), and
// records every call.
type fakeTern struct {
	mu      sync.Mutex
	inspect map[string]string
	procs   map[string]string
	capture string
	errs    map[string]error // by the command's first word
	calls   [][]string
}

func (f *fakeTern) client() *terncli.Client {
	return terncli.NewWith(func() string { return "tern" }, f.run)
}

func (f *fakeTern) run(_ context.Context, _ string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, args)
	if args[0] == "--version" {
		return []byte("tern 0.9.13 (8c6dfbd)\n"), nil
	}
	if err := f.errs[args[0]]; err != nil {
		return nil, err
	}
	window, rest := args[2], args[3:]
	switch args[0] {
	case "inspect":
		return []byte(f.inspect[window]), nil
	case "process":
		if p, ok := f.procs[rest[0]]; ok {
			return []byte(p), nil
		}
		return nil, fmt.Errorf("exit status 1: tern process: no block is called `%s`", rest[0])
	case "capture":
		return []byte(f.capture), nil
	case "new":
		return []byte(`{"session":7,"tab":8,"block":9}`), nil
	}
	return nil, nil
}

// called are the calls whose first word is cmd.
func (f *fakeTern) called(cmd string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]string
	for _, c := range f.calls {
		if c[0] == cmd {
			out = append(out, c)
		}
	}
	return out
}

// ternLayout: the first window's session with a claude, a browser block, a shell, a codex behind node, classic
// herdr's client and a dead block; a second window's own session, and the first one again.
var ternLayout = map[string]string{
	"": `{"sessions":[{"id":4,"name":"Default","shown":true,"tabs":[
		{"id":10,"name":null,"number":1,"blocks":[
			{"id":11,"program":"/bin/zsh","cwd":"/home/me/app","title":"✳ Fix the build","live":true,"browser":null},
			{"id":12,"program":"","live":false,"browser":"https://example.com"}]},
		{"id":20,"name":"api","number":2,"blocks":[
			{"id":21,"program":"/bin/zsh","cwd":"/home/me/api","title":"zsh","live":true,"browser":null},
			{"id":22,"program":"/bin/zsh","cwd":"/home/me/api","title":"codex","live":true,"browser":null},
			{"id":23,"program":"/bin/zsh","cwd":"/home/me","title":"herdr","live":true,"browser":null},
			{"id":24,"program":"/bin/zsh","cwd":"/home/me","live":false,"browser":null}]}]}],
		"clients":[{"kind":"window","window":""},{"kind":"window","window":"w2"},{"kind":"cli","window":""}]}`,
	"w2": `{"sessions":[{"id":5,"name":"notes","tabs":[{"id":30,"number":1,"blocks":[
			{"id":31,"program":"/bin/zsh","cwd":"/home/me/notes","live":true,"browser":null}]}]},
		{"id":4,"name":"Default","tabs":[]}],"clients":[]}`,
}

var ternProcs = map[string]string{
	"11": `{"pane":11,"child":{"pid":100,"name":"zsh","argv":["/bin/zsh","-l"]},
		"foreground":{"pid":101,"name":"2.1.316","argv":["claude","--model","x"],"cwd":"/home/me/app"}}`,
	"21": `{"pane":21,"child":{"pid":200,"name":"zsh","argv":["/bin/zsh","-l"]},"foreground":{"pid":200,"name":"zsh","argv":["/bin/zsh","-l"]}}`,
	"22": `{"pane":22,"foreground":{"pid":301,"name":"node","argv":["node","/usr/lib/node_modules/@openai/codex/bin/codex.js"]}}`,
	"23": `{"pane":23,"foreground":{"pid":401,"name":"herdr","argv":["herdr"]}}`,
	"31": `{"pane":31,"foreground":{"pid":501,"name":"codex","argv":["codex"]}}`,
}

func TestTernSnapshot(t *testing.T) {
	f := &fakeTern{inspect: ternLayout, procs: ternProcs}
	h := New(f.client())
	l, err := h.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var spaces, slots, panes []string
	for _, s := range l.Spaces {
		spaces = append(spaces, fmt.Sprintf("%s:%s:%d", s.ID, s.Label, s.Number))
	}
	for _, s := range l.Slots {
		slots = append(slots, fmt.Sprintf("%s/%s:%s:%d", s.SpaceID, s.ID, s.Label, s.Number))
	}
	for _, p := range l.Panes {
		panes = append(panes, p.PaneID+"="+p.Agent)
	}
	// Session 4 counts once (the second window shows it too); the browser and the dead block are no panes; a shell
	// and herdr's client run no agent of Tern's.
	if !slices.Equal(spaces, []string{"4:Default:1", "5:notes:2"}) ||
		!slices.Equal(slots, []string{"4/10:1:1", "4/20:api:2", "5/30:1:1"}) ||
		!slices.Equal(panes, []string{"tern:11=claude", "tern:21=", "tern:22=codex", "tern:23=", "tern:31=codex"}) {
		t.Fatalf("spaces %q\nslots %q\npanes %q", spaces, slots, panes)
	}
	if len(l.Agents) != 3 {
		t.Fatalf("agents %+v", l.Agents)
	}
	a := l.Agents[0]
	if a.Title != "Fix the build" || a.RawTitle != "✳ Fix the build" || a.WorkspaceID != "4" || a.TabID != "10" ||
		a.Cwd != "/home/me/app" || a.ForegroundCwd != "/home/me/app" || a.AgentStatus != proto.StatusUnknown {
		t.Errorf("claude pane %+v", a)
	}
	// A block of the second window is addressed in it.
	if err := h.SendKeys(context.Background(), host.PaneRef{Kind: host.Tern, ID: "31"}, "enter"); err != nil {
		t.Fatal(err)
	}
	if got := f.called("send"); len(got) != 1 || !slices.Equal(got[0], []string{"send", "--window", "w2", "31", "keys", "enter"}) {
		t.Errorf("send %q", got)
	}
	if pids, err := h.PaneProcesses(context.Background(), host.PaneRef{Kind: host.Tern, ID: "11"}); err != nil || !slices.Equal(pids, []int{101, 100}) {
		t.Errorf("processes %v %v", pids, err)
	}
}

func TestTernNotRunning(t *testing.T) {
	f := &fakeTern{errs: map[string]error{"inspect": fmt.Errorf("exit status 1: tern inspect: no Tern is running (no session daemon)")}}
	if _, err := New(f.client()).Snapshot(context.Background()); !errors.Is(err, host.ErrNotRunning) {
		t.Errorf("snapshot: %v", err)
	}
}

func TestTernRead(t *testing.T) {
	f := &fakeTern{capture: "one\n\x1b[31mred\x1b[0m\n\n  \n\x1b[0m\n"}
	h := New(f.client())
	pane := host.PaneRef{Kind: host.Tern, ID: "11"}
	// Colors: rows end in \r\n; the blank rows at the bottom are dropped.
	got, err := h.Read(context.Background(), pane, host.ReadOpts{Source: "visible", ANSI: true})
	if err != nil || got != "one\r\n\x1b[31mred\x1b[0m\r\n" {
		t.Errorf("ansi read %q %v", got, err)
	}
	got, _ = h.Read(context.Background(), pane, host.ReadOpts{Source: "recent", Lines: 1})
	if got != "\x1b[31mred\x1b[0m\n" {
		t.Errorf("last line %q", got)
	}
	c := f.called("capture")
	if len(c) != 2 || !slices.Contains(c[0], "--ansi") || slices.Contains(c[0], "--scrollback") ||
		slices.Contains(c[1], "--ansi") || !slices.Contains(c[1], "--scrollback") {
		t.Errorf("captures %q", c)
	}
}

func TestTernPrompt(t *testing.T) {
	f := &fakeTern{inspect: ternLayout, procs: ternProcs}
	h := New(f.client())
	ctx := context.Background()
	// A shell in front: the text would run as a command, so nothing is typed.
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Tern, ID: "21"}, "fix it"); !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("prompt to a shell: %v", err)
	}
	if got := f.called("send"); len(got) != 0 {
		t.Fatalf("typed into a shell: %q", got)
	}
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Tern, ID: "11"}, "fix it\x1b[201~"); err != nil {
		t.Fatal(err)
	}
	got := f.called("send")
	if len(got) != 2 || got[0][4] != "paste" || strings.Contains(got[0][5], "\x1b") || !strings.HasPrefix(got[0][5], "fix it") ||
		!slices.Equal(got[1], []string{"send", "--window", "", "11", "keys", "enter"}) {
		t.Errorf("sends %q", got)
	}
}

func TestTernStartRenameClose(t *testing.T) {
	f := &fakeTern{inspect: ternLayout, procs: ternProcs}
	h := New(f.client())
	ctx := context.Background()
	cr, err := h.CreateSpace(ctx, "/home/me/app", "")
	if err != nil || cr.SpaceID != "7" || cr.SlotID != "8" || cr.Pane != (host.PaneRef{Kind: host.Tern, ID: "9"}) {
		t.Fatalf("space %+v %v", cr, err)
	}
	if _, err := h.CreateSlot(ctx, "4", "/home/me", "build"); err != nil {
		t.Fatal(err)
	}
	if err := h.RenameSlot(ctx, "20", "backend"); err != nil { // through the tab's first block
		t.Fatal(err)
	}
	if err := h.RenameSpace(ctx, "4", "work"); err != nil {
		t.Fatal(err)
	}
	if got := f.called("new"); len(got) != 2 ||
		!slices.Equal(got[0], []string{"new", "--window", "", "session", "app", "--cwd", "/home/me/app", "--json"}) ||
		!slices.Equal(got[1], []string{"new", "--window", "", "tab", "4", "--cwd", "/home/me", "--json"}) {
		t.Errorf("new %q", got)
	}
	if got := f.called("rename"); len(got) != 3 || !slices.Equal(got[0][3:], []string{"9", "build"}) ||
		!slices.Equal(got[1][3:], []string{"21", "backend"}) || !slices.Equal(got[2][3:], []string{"4", "work"}) {
		t.Errorf("renames %q", got)
	}
	// Closing the last block of a session no window shows ends the session; one a window shows stays.
	for _, shown := range []bool{false, true} {
		f.inspect = map[string]string{"": fmt.Sprintf(`{"sessions":[{"id":7,"name":"app","shown":%v,"tabs":[]}],"clients":[]}`, shown)}
		f.calls = nil
		if err := h.Close(ctx, host.PaneRef{Kind: host.Tern, ID: "9"}, "7", "8"); err != nil {
			t.Fatal(err)
		}
		kills := f.called("kill")
		if shown && len(kills) != 0 || !shown && (len(kills) != 1 || !slices.Equal(kills[0], []string{"kill", "--window", "", "session", "7"})) {
			t.Errorf("shown=%v: kills %q", shown, kills)
		}
	}
}

// node.info: Tern is available when its binary is there and its daemon answers; the version is the binary's.
func TestTernProbe(t *testing.T) {
	ctx := context.Background()
	if e := Probe(ctx, terncli.NewWith(func() string { return "" }, nil)); e != (proto.Engine{ID: "tern", Name: "Tern"}) {
		t.Errorf("not installed: %+v", e)
	}
	running := &fakeTern{inspect: map[string]string{"": `{"sessions":[]}`}}
	if e := Probe(ctx, running.client()); !e.Available || e.Version != "0.9.13" {
		t.Errorf("running: %+v", e)
	}
	stopped := &fakeTern{errs: map[string]error{"inspect": fmt.Errorf("exit status 1: no Tern is running")}}
	if e := Probe(ctx, stopped.client()); e.Available || e.Version != "0.9.13" {
		t.Errorf("stopped: %+v", e)
	}
}

func TestTernLookCancellationDoesNotPoisonCacheOrReturnPartial(t *testing.T) {
	t.Run("first call canceled does not cache failErr", func(t *testing.T) {
		f := &fakeTern{inspect: ternLayout, procs: ternProcs}
		var cancelInFirst sync.Once
		cctx, cancel := context.WithCancel(context.Background())
		client := terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if args[0] == "inspect" && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Cancel caller ctx during the first inspect to mimic exec.CommandContext aborting a command.
			if args[0] == "inspect" {
				hit := false
				cancelInFirst.Do(func() {
					hit = true
					cancel()
				})
				if hit {
					return nil, errors.New("signal: killed")
				}
			}
			return f.run(ctx, bin, args...)
		})
		h := New(client)

		// Pre-canceled context returns context.Canceled without caching failErr.
		preCanceled, preCancel := context.WithCancel(context.Background())
		preCancel()
		if _, err := h.Snapshot(preCanceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled Snapshot = %v, want context.Canceled", err)
		}

		// Mid-first-inspect cancellation returns context.Canceled without caching failErr.
		if _, err := h.Snapshot(cctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled first inspect Snapshot = %v, want context.Canceled", err)
		}

		// Immediate healthy call must succeed (failErr was not cached).
		l, err := h.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("healthy Snapshot after canceled call failed: %v", err)
		}
		if len(l.Agents) != 3 {
			t.Fatalf("agents = %d, want 3", len(l.Agents))
		}
	})

	t.Run("mid-window cancel preserves existing view and remembered mappings", func(t *testing.T) {
		f := &fakeTern{inspect: ternLayout, procs: ternProcs}
		cctx, cancel := context.WithCancel(context.Background())
		var armed bool
		var armMu sync.Mutex
		h := New(terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			armMu.Lock()
			isArmed := armed
			armMu.Unlock()
			if isArmed && args[0] == "inspect" && len(args) > 2 && args[2] == "w2" {
				cancel()
				return nil, context.Canceled
			}
			return f.run(ctx, bin, args...)
		}))
		if _, err := h.Snapshot(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.remember("w2", "5", "32", "33")
		h.mu.Lock()
		prevView := h.view
		prevViewAt := time.Now()
		h.viewAt = prevViewAt
		h.mu.Unlock()

		armMu.Lock()
		armed = true
		armMu.Unlock()
		if v, err := h.Snapshot(cctx); !errors.Is(err, context.Canceled) || v != nil {
			t.Fatalf("mid-window canceled Snapshot = (%v, %v), want (nil, context.Canceled)", v, err)
		}

		// Existing cached view, remembered mapping, and healthy subsequent calls remain intact.
		h.mu.Lock()
		gotView := h.view
		gotViewAt := h.viewAt
		gotRem := h.remembered["33"]
		gotFail := h.failErr
		h.mu.Unlock()
		if gotView != prevView || !gotViewAt.Equal(prevViewAt) {
			t.Fatalf("existing cached view was overwritten by canceled Snapshot")
		}
		if gotRem != "w2" {
			t.Fatalf("remembered[33] = %q, want w2", gotRem)
		}
		if gotFail != nil {
			t.Fatalf("failErr = %v, want nil", gotFail)
		}
		armMu.Lock()
		armed = false
		armMu.Unlock()
		agents, err := h.Agents(context.Background())
		if err != nil || len(agents) != 3 {
			t.Fatalf("Agents after canceled Snapshot = (%d, %v), want (3, nil)", len(agents), err)
		}
	})

	t.Run("mid-process-query cancel returns ctx.Err and preserves cache", func(t *testing.T) {
		f := &fakeTern{inspect: ternLayout, procs: ternProcs}
		cctx, cancel := context.WithCancel(context.Background())
		var armMu sync.Mutex
		var armed bool
		var cancelOnce sync.Once
		h := New(terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			armMu.Lock()
			isArmed := armed
			armMu.Unlock()
			if isArmed && args[0] == "process" {
				cancelOnce.Do(cancel)
				return nil, context.Canceled
			}
			return f.run(ctx, bin, args...)
		}))
		if _, err := h.Snapshot(context.Background()); err != nil {
			t.Fatal(err)
		}
		h.remember("w2", "5", "32", "33")
		h.mu.Lock()
		prevView := h.view
		h.viewAt = time.Now()
		h.mu.Unlock()

		armMu.Lock()
		armed = true
		armMu.Unlock()
		if l, err := h.Snapshot(cctx); !errors.Is(err, context.Canceled) || l != nil {
			t.Fatalf("mid-process canceled Snapshot = (%v, %v), want (nil, context.Canceled)", l, err)
		}
		h.mu.Lock()
		gotView := h.view
		gotRem := h.remembered["33"]
		gotFail := h.failErr
		h.mu.Unlock()
		if gotView != prevView || gotRem != "w2" || gotFail != nil {
			t.Fatalf("cache mutated after mid-process cancel: sameView=%v rem=%q failErr=%v", gotView == prevView, gotRem, gotFail)
		}
	})
}

func TestTernCrossWindowCreateAndGenGuard(t *testing.T) {
	ctx := context.Background()

	t.Run("CreateSlot in secondary window routes Run/Read/SendKeys and invalidates view for Agent", func(t *testing.T) {
		inspectCopy := map[string]string{"": ternLayout[""], "w2": ternLayout["w2"]}
		procsCopy := map[string]string{}
		for k, v := range ternProcs {
			procsCopy[k] = v
		}
		f := &fakeTern{inspect: inspectCopy, procs: procsCopy, capture: "hello\n"}
		client := terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if args[0] == "new" && len(args) > 4 && args[3] == "tab" && args[2] == "w2" {
				f.mu.Lock()
				f.calls = append(f.calls, args)
				f.mu.Unlock()
				return []byte(`{"session":5,"tab":32,"block":33}`), nil
			}
			return f.run(ctx, bin, args...)
		})
		h := New(client)
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}

		// After CreateSlot opens tab 32 / block 33 in session 5 (window w2), Tern reports it in w2.
		f.mu.Lock()
		f.inspect["w2"] = `{"sessions":[{"id":5,"name":"notes","tabs":[
			{"id":30,"number":1,"blocks":[{"id":31,"program":"/bin/zsh","cwd":"/home/me/notes","live":true,"browser":null}]},
			{"id":32,"name":"agent","number":2,"blocks":[{"id":33,"program":"/bin/zsh","cwd":"/home/me/notes","title":"claude","live":true,"browser":null}]}
		]},{"id":4,"name":"Default","tabs":[]}],"clients":[]}`
		f.procs["33"] = `{"pane":33,"foreground":{"pid":601,"name":"claude","argv":["claude"],"cwd":"/home/me/notes"}}`
		f.mu.Unlock()

		cr, err := h.CreateSlot(ctx, "5", "/home/me/notes", "agent")
		if err != nil {
			t.Fatal(err)
		}
		if cr.SpaceID != "5" || cr.SlotID != "32" || cr.Pane != (host.PaneRef{Kind: host.Tern, ID: "33"}) {
			t.Fatalf("CreateSlot = %+v", cr)
		}

		// Immediate Run, Read, SendKeys must address --window w2 without a prior Snapshot.
		if err := h.Run(ctx, cr.Pane, "claude"); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got, err := h.Read(ctx, cr.Pane, host.ReadOpts{Source: "visible"}); err != nil || got != "hello\n" {
			t.Fatalf("Read = (%q, %v)", got, err)
		}
		if err := h.SendKeys(ctx, cr.Pane, "enter"); err != nil {
			t.Fatalf("SendKeys: %v", err)
		}
		if got := f.called("run"); len(got) != 1 || !slices.Equal(got[0], []string{"run", "--window", "w2", "33", "claude"}) {
			t.Fatalf("run calls = %q", got)
		}
		if got := f.called("capture"); len(got) != 1 || !slices.Equal(got[0], []string{"capture", "--window", "w2", "33"}) {
			t.Fatalf("capture calls = %q", got)
		}
		if got := f.called("send"); len(got) != 1 || !slices.Equal(got[0], []string{"send", "--window", "w2", "33", "keys", "enter"}) {
			t.Fatalf("send calls = %q", got)
		}

		// Immediate Agent within ternViewReuse must refresh (viewAt invalidated) and find block 33 in w2.
		a, err := h.Agent(ctx, cr.Pane)
		if err != nil {
			t.Fatalf("Agent right after CreateSlot failed: %v", err)
		}
		if a.PaneID != "tern:33" || a.Agent != "claude" || a.WorkspaceID != "5" || a.TabID != "32" {
			t.Fatalf("Agent = %+v", a)
		}
	})

	t.Run("CreateSpace invalidates cached failErr and viewAt for immediate Agent", func(t *testing.T) {
		inspectCopy := map[string]string{
			"": `{"sessions":[{"id":7,"name":"app","shown":false,"tabs":[
				{"id":8,"number":1,"blocks":[{"id":9,"program":"/bin/zsh","cwd":"/home/me/app","title":"claude","live":true,"browser":null}]}
			]}],"clients":[{"kind":"window","window":""}]}`,
		}
		procsCopy := map[string]string{
			"9": `{"pane":9,"foreground":{"pid":701,"name":"claude","argv":["claude"],"cwd":"/home/me/app"}}`,
		}
		f := &fakeTern{inspect: inspectCopy, procs: procsCopy, errs: map[string]error{"inspect": errors.New("exit status 1: no Tern is running")}}
		h := New(f.client())
		if _, err := h.Snapshot(ctx); !errors.Is(err, host.ErrNotRunning) {
			t.Fatalf("initial failed Snapshot = %v", err)
		}
		// Daemon recovers before CreateSpace.
		f.mu.Lock()
		delete(f.errs, "inspect")
		f.mu.Unlock()

		cr, err := h.CreateSpace(ctx, "/home/me/app", "")
		if err != nil {
			t.Fatal(err)
		}
		a, err := h.Agent(ctx, cr.Pane)
		if err != nil {
			t.Fatalf("Agent right after CreateSpace failed: %v", err)
		}
		if a.PaneID != "tern:9" || a.Agent != "claude" {
			t.Fatalf("Agent = %+v", a)
		}
	})

	t.Run("CreateSpace primary window empty string overrides stale secondary window mapping", func(t *testing.T) {
		f := &fakeTern{inspect: ternLayout, procs: ternProcs}
		h := New(f.client())
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		// Simulate a cached view that previously mapped block "9" to secondary window "w2".
		h.mu.Lock()
		h.view.window["9"] = "w2"
		h.mu.Unlock()

		cr, err := h.CreateSpace(ctx, "/home/me/app", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := h.windowOf(cr.Pane.ID); got != "" {
			t.Fatalf("windowOf(%s) = %q, want primary window \"\"", cr.Pane.ID, got)
		}
		if err := h.Run(ctx, cr.Pane, "echo ok"); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := f.called("run"); len(got) != 1 || !slices.Equal(got[0], []string{"run", "--window", "", "9", "echo ok"}) {
			t.Fatalf("run calls = %q, want --window \"\"", got)
		}
	})

	t.Run("inflight stale look does not discard newer cross-window remembered mapping", func(t *testing.T) {
		inspectCopy := map[string]string{"": ternLayout[""], "w2": ternLayout["w2"]}
		procsCopy := map[string]string{}
		for k, v := range ternProcs {
			procsCopy[k] = v
		}
		f := &fakeTern{inspect: inspectCopy, procs: procsCopy, capture: "ok\n"}
		inLook := make(chan struct{})
		releaseLook := make(chan struct{})
		var gateArmed bool
		var gateMu sync.Mutex
		var gateOnce sync.Once
		client := terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if args[0] == "new" && len(args) > 4 && args[3] == "tab" && args[2] == "w2" {
				f.mu.Lock()
				f.calls = append(f.calls, args)
				f.mu.Unlock()
				return []byte(`{"session":5,"tab":32,"block":33}`), nil
			}
			if args[0] == "inspect" && len(args) > 2 && args[2] == "w2" {
				gateMu.Lock()
				armed := gateArmed
				gateMu.Unlock()
				if armed {
					gateOnce.Do(func() {
						close(inLook)
						<-releaseLook
					})
				}
			}
			return f.run(ctx, bin, args...)
		})
		h := New(client)
		// Initial Snapshot populates session 5 -> w2.
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}

		// Start a second Snapshot and pause it mid-flight before CreateSlot.
		gateMu.Lock()
		gateArmed = true
		gateMu.Unlock()
		snapDone := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(ctx)
			snapDone <- err
		}()
		<-inLook

		cr, err := h.CreateSlot(ctx, "5", "/home/me/notes", "agent")
		if err != nil {
			t.Fatal(err)
		}
		// Release the stale Snapshot while w2 still lacks block 33.
		close(releaseLook)
		if err := <-snapDone; err != nil {
			t.Fatal(err)
		}

		// Update Tern state so subsequent fresh look sees block 33.
		f.mu.Lock()
		f.inspect["w2"] = `{"sessions":[{"id":5,"name":"notes","tabs":[
			{"id":30,"number":1,"blocks":[{"id":31,"program":"/bin/zsh","cwd":"/home/me/notes","live":true,"browser":null}]},
			{"id":32,"name":"agent","number":2,"blocks":[{"id":33,"program":"/bin/zsh","cwd":"/home/me/notes","title":"claude","live":true,"browser":null}]}
		]},{"id":4,"name":"Default","tabs":[]}],"clients":[]}`
		f.procs["33"] = `{"pane":33,"foreground":{"pid":601,"name":"claude","argv":["claude"],"cwd":"/home/me/notes"}}`
		f.mu.Unlock()

		// Remembered mapping for block 33 -> w2 must survive the stale Snapshot.
		if err := h.Run(ctx, cr.Pane, "echo hi"); err != nil {
			t.Fatalf("Run after stale Snapshot: %v", err)
		}
		if got := f.called("run"); len(got) != 1 || !slices.Equal(got[0], []string{"run", "--window", "w2", "33", "echo hi"}) {
			t.Fatalf("run calls = %q, want --window w2", got)
		}
		// Agent must not reuse the stale Snapshot's view.
		a, err := h.Agent(ctx, cr.Pane)
		if err != nil {
			t.Fatalf("Agent after stale Snapshot: %v", err)
		}
		if a.PaneID != "tern:33" || a.Agent != "claude" {
			t.Fatalf("Agent = %+v", a)
		}
	})

	t.Run("inflight stale look does not clear newer generation failErr", func(t *testing.T) {
		f := &fakeTern{inspect: ternLayout, procs: ternProcs}
		inLook := make(chan struct{})
		releaseLook := make(chan struct{})
		var gateOnce sync.Once
		client := terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if args[0] == "inspect" && len(args) > 2 && args[2] == "w2" {
				gateOnce.Do(func() {
					close(inLook)
					<-releaseLook
				})
			}
			return f.run(ctx, bin, args...)
		})
		h := New(client)

		snapDone := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(ctx)
			snapDone <- err
		}()
		<-inLook

		// Advance generation via remember, then record a newer generation failure.
		h.remember("w2", "5", "32", "33")
		f.mu.Lock()
		f.errs = map[string]error{"inspect": errors.New("exit status 1: no Tern is running")}
		f.mu.Unlock()
		if _, err := h.Snapshot(ctx); !errors.Is(err, host.ErrNotRunning) {
			t.Fatalf("newer generation Snapshot = %v, want host.ErrNotRunning", err)
		}

		// Finish stale gen-0 Snapshot; it must not clear gen-1's cached failErr.
		close(releaseLook)
		if err := <-snapDone; err != nil {
			t.Fatalf("stale Snapshot = %v", err)
		}
		h.mu.Lock()
		gotFail := h.failErr
		h.mu.Unlock()
		if !errors.Is(gotFail, host.ErrNotRunning) {
			t.Fatalf("failErr = %v, want host.ErrNotRunning preserved", gotFail)
		}
	})
}

func TestTernHostRememberWindowOfConcurrentRace(t *testing.T) {
	f := &fakeTern{inspect: ternLayout, procs: ternProcs}
	h := New(f.client())
	ctx := context.Background()

	done := make(chan struct{})
	var writers sync.WaitGroup
	for w := range 4 {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
					h.remember("w2", fmt.Sprintf("s-%d-%d", w, i%32), fmt.Sprintf("t-%d-%d", w, i%32), fmt.Sprintf("b-%d-%d", w, i%32))
				}
			}
		}(w)
	}

	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for range 100 {
				_ = h.windowOf("b-0-1")
				_, _ = h.Agents(ctx)
			}
		}()
	}
	readers.Wait()
	close(done)
	writers.Wait()
}
