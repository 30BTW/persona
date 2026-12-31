package fullclient

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

func TestInputIsActivity(t *testing.T) {
	for _, c := range []struct {
		name string
		in   string
		want bool
	}{
		{"a letter", "a", true},
		{"an arrow key", "\x1b[A", true},
		{"a click", "\x1b[<0;10;5M", true},
		{"a release", "\x1b[<0;10;5m", true},
		{"a drag", "\x1b[<32;10;5M", true},
		{"the wheel", "\x1b[<64;10;5M", true},
		{"the mouse passing over", "\x1b[<35;10;5M", false},
		{"several passes", "\x1b[<35;10;5M\x1b[<35;11;5M", false},
		{"a pass with shift held", "\x1b[<39;10;5M", false},
		{"a drag with the right button", "\x1b[<34;10;5M", true},
		{"a pass and a key", "\x1b[<35;10;5M\r", true},
		{"focus in", "\x1b[I", false},
		{"focus out", "\x1b[O", false},
		{"the scheme answer", "\x1b[?997;1n", false},
		{"the scheme mode answer", "\x1b[?2031;2$y", false},
		{"a colour answer", "\x1b]11;rgb:1010/1010/1010\x1b\\", false},
		{"a colour answer ended by bel", "\x1b]10;rgb:ffff/ffff/ffff\x07", false},
		{"the size answer", "\x1b[6;18;9t", false},
		{"device attributes", "\x1b[?62;4c", false},
		{"kitty keyboard answer", "\x1b[?0u", false},
		{"an answer and a key", "\x1b[?997;1ny", true},
		{"nothing", "", false},
	} {
		if got := inputIsActivity([]byte(c.in)); got != c.want {
			t.Errorf("%s: inputIsActivity(%q) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
}

// focusViews are the views of a computer whose herdr shows focus (set with show) and has an agent session in w1:p1, a
// shell in w1:p2 (another tab of the same workspace) and one in w2:p3; hub pushes come back on the channel.
func focusViews(t *testing.T) (m *Manager, f *fakeHerdr, show func(ws, tab, pane string), pushes <-chan json.RawMessage) {
	t.Helper()
	f = newFakeHerdr(t)
	show = func(ws, tab, pane string) {
		f.reply("session.snapshot", map[string]any{"snapshot": map[string]any{"workspaces": []any{}, "tabs": []any{}, "agents": []any{}, "panes": []any{},
			"focused_workspace_id": ws, "focused_tab_id": tab, "focused_pane_id": pane}})
	}
	show("w1", "w1:t1", "w1:p1")
	out := make(chan json.RawMessage, 16)
	site := testSite{sidA: "w1:p1", "pane:w1:p2": "w1:p2", "pane:w2:p3": "w2:p3"}
	m = connect(t, herdrHosts(&herdr.Client{Socket: f.sock}), site, scrub.NewSecretScrubber(), func(event string, params json.RawMessage) {
		if event == "herdr.focus.changed" {
			out <- params
		}
	})
	return m, f, show, out
}

func herdrHosts(c *herdr.Client) *host.Registry { return host.NewRegistry(classic.NewHost(c, nil)) }

func focuserOf(t *testing.T, m *Manager) host.Focuser {
	t.Helper()
	fo, ok := m.link.hosts.Get(host.Herdr).(host.Focuser)
	if !ok {
		t.Fatal("the herdr host cannot report focus")
	}
	return fo
}

func nextFocus(t *testing.T, ch <-chan json.RawMessage) map[string]any {
	t.Helper()
	select {
	case m := <-ch:
		var p map[string]any
		if err := json.Unmarshal(m, &p); err != nil {
			t.Fatal(err)
		}
		return p
	case <-time.After(3 * time.Second):
		t.Fatal("no herdr.focus.changed")
		return nil
	}
}

func noFocus(t *testing.T, ch <-chan json.RawMessage) {
	t.Helper()
	select {
	case m := <-ch:
		t.Fatalf("unexpected herdr.focus.changed %s", m)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestFocusReportCarriesItsSource(t *testing.T) {
	m, _, show, pushes := focusViews(t)
	fo := focuserOf(t, m)
	ctx := context.Background()

	// The first read is the baseline, not a change; the same focus again is not one either.
	m.reportFocus(ctx, fo)
	m.reportFocus(ctx, fo)
	noFocus(t, pushes)

	// Moved with nobody typing in a full client: the computer's own window, or another tool.
	show("w1", "w1:t2", "w1:p2")
	m.reportFocus(ctx, fo)
	p := nextFocus(t, pushes)
	if p["pane_id"] != "w1:p2" || p["tab_id"] != "w1:t2" || p["workspace_id"] != "w1" || p["source"] != "other" || p["client_id"] != nil || p["session_id"] != nil {
		t.Fatalf("a change nobody made here = %v", p)
	}
	m.reportFocus(ctx, fo)
	noFocus(t, pushes)

	// The user just acted in a full client of this node: the change is that client's, and an agent's pane names its session.
	view := &client{id: "hc_1", activeAt: time.Now()}
	m.views.show(view)
	show("w1", "w1:t1", "w1:p1")
	m.reportFocus(ctx, fo)
	p = nextFocus(t, pushes)
	if p["source"] != "client" || p["client_id"] != "hc_1" || p["pane_id"] != "w1:p1" || p["session_id"] != sidA {
		t.Fatalf("a change after input = %v", p)
	}

	// Input older than the window is not the cause.
	view.mu.Lock()
	view.activeAt = time.Now().Add(-2 * focusWindow)
	view.mu.Unlock()
	show("w2", "w2:t1", "w2:p3")
	m.reportFocus(ctx, fo)
	if p = nextFocus(t, pushes); p["source"] != "other" {
		t.Fatalf("a change long after input = %v", p)
	}

	// With two views the one acted in last gets it.
	older := &client{id: "hc_2", activeAt: time.Now().Add(-focusWindow / 2)}
	view.mu.Lock()
	view.activeAt = time.Now()
	view.mu.Unlock()
	m.views.show(view, older)
	show("w1", "w1:t1", "w1:p1")
	m.reportFocus(ctx, fo)
	if p = nextFocus(t, pushes); p["client_id"] != "hc_1" {
		t.Fatalf("two views, the latest input = %v", p)
	}
}

func TestMouseMotionIsNotTheCauseOfAChange(t *testing.T) {
	m, _, show, pushes := focusViews(t)
	fo := focuserOf(t, m)
	ctx := context.Background()
	m.reportFocus(ctx, fo)
	view := &client{id: "hc_1"}
	m.views.show(view)
	view.markActive([]byte("\x1b[<35;4;4M\x1b[I"))
	show("w1", "w1:t2", "w1:p2")
	m.reportFocus(ctx, fo)
	if p := nextFocus(t, pushes); p["source"] != "other" {
		t.Fatalf("the mouse passing over a view was taken for the user acting: %v", p)
	}
	view.markActive([]byte("\x1b[<0;4;4M"))
	show("w1", "w1:t1", "w1:p1")
	m.reportFocus(ctx, fo)
	if p := nextFocus(t, pushes); p["source"] != "client" {
		t.Fatalf("a click = %v", p)
	}
}

// A full herdr view shows one herdr server: asked to show a pane of another session it ends (opening it again
// attaches to that session) instead of moving a focus it does not show.
func TestFullViewEndsForAPaneOfAnotherSession(t *testing.T) {
	f, build := newFakeHerdr(t), newFakeHerdr(t)
	c := &herdr.Client{Socket: f.sock}
	h := classic.NewHost(c, &classic.Sessions{Own: c, List: func(context.Context) ([]herdr.SessionInfo, error) {
		return []herdr.SessionInfo{{Name: "default", Default: true, Running: true, Socket: f.sock}, {Name: "build", Running: true, Socket: build.sock}}, nil
	}})
	m := connect(t, host.NewRegistry(h), testSite{sidB: "@build:w4:p1"}, scrub.NewSecretScrubber(), nil)
	open := func(id, session string) *client {
		ctx, cancel := context.WithCancel(context.Background())
		return &client{views: m.views, link: m.link, id: id, ctx: ctx, end: cancel, gone: make(chan struct{}), session: session}
	}
	own, named := open("own-view", ""), open("build-view", "build")
	m.views.show(own, named)
	m.focusSession("own-view", sidB) // build's agent in a view of the own server
	select {
	case <-own.gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the own server's view was not ended for a pane of build")
	}
	if tr := build.trace("pane.focus"); len(tr) != 0 {
		t.Errorf("focus moved in build for a view that does not show it: %v", tr)
	}
	m.focusSession("build-view", sidB) // the view of build shows it
	if tr := build.trace("pane.focus"); len(tr) != 1 {
		t.Errorf("build focus %v", tr)
	}
	select {
	case <-named.gone:
		t.Error("the view of build ended for one of its own panes")
	default:
	}
	named.stop("", false)
}
