package devices

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// opGuardCalls lists what each node.configure said about the 1Password CLI guard (#25340), and whether that call also carried the
// config directories (a call without them would make the node forget the ones it has).
func opGuardCalls(seen []map[string]any) (said []bool, withDirs []bool) {
	for _, c := range seen {
		if c["method"] != "node.configure" {
			continue
		}
		if v, ok := c["op_guard"].(bool); ok {
			said = append(said, v)
			_, dirs := c["claude_dirs"]
			withDirs = append(withDirs, dirs)
		}
	}
	return said, withDirs
}

// Never set (a hub upgraded without anyone touching the switch), the guard is on: the #17679 protection stays the
// default.
func TestOpGuardDefaultOn(t *testing.T) {
	h := newTestDevices(t)
	m, _ := herdrMac(t, h, "mac", false)
	mux := h.Handler(http.NotFoundHandler())
	if code, out := call(t, mux, "GET", "/api/v1/machines/mac/op-guard", ""); code != 200 || out["on"] != true {
		t.Fatalf("default: %d %v", code, out)
	}
	if !m.opGuard(context.Background()) {
		t.Fatal("configureNode would send off")
	}
}

// The switch is per machine, kept in the hub's settings table (Postgres on a real hub), told to the node at once,
// and the next connection's node.configure carries it.
func TestOpGuardSwitch(t *testing.T) {
	h := newTestDevices(t)
	m, seen := herdrMac(t, h, "mac", false)
	other, _ := herdrMac(t, h, "box", false)
	mux := h.Handler(http.NotFoundHandler())

	if code, _ := call(t, mux, "PUT", "/api/v1/machines/mac/op-guard", `{}`); code != 400 {
		t.Fatalf("a body without on: %d", code)
	}
	if code, out := call(t, mux, "PUT", "/api/v1/machines/mac/op-guard", `{"on": false}`); code != 200 || out["on"] != false {
		t.Fatalf("turned off: %d %v", code, out)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		said, withDirs := opGuardCalls(seen())
		if len(said) > 0 && !said[len(said)-1] {
			if !withDirs[len(withDirs)-1] {
				t.Fatalf("node.configure without claude_dirs: %v", seen())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node was not told: %v", said)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var stored bool
	if ok, err := h.opts.Store.Setting(context.Background(), opGuardKey("mac"), &stored); !ok || err != nil || stored {
		t.Fatalf("kept in settings: ok=%v err=%v value=%v", ok, err, stored)
	}
	if code, out := call(t, mux, "GET", "/api/v1/machines/mac/op-guard", ""); code != 200 || out["on"] != false {
		t.Fatalf("read back: %d %v", code, out)
	}
	if m.opGuard(context.Background()) || !other.opGuard(context.Background()) {
		t.Fatal("per machine: the other one is still on")
	}
	if code, out := call(t, mux, "PUT", "/api/v1/machines/mac/op-guard", `{"on": true}`); code != 200 || out["on"] != true {
		t.Fatalf("turned on: %d %v", code, out)
	}
	if code, _ := call(t, mux, "GET", "/api/v1/machines/nope/op-guard", ""); code != 404 {
		t.Fatalf("an unknown machine: %d", code)
	}
	for _, want := range []string{"GET /api/v1/machines/{mid}/op-guard", "PUT /api/v1/machines/{mid}/op-guard"} {
		if !slices.Contains(devicewire.Routes, want) {
			t.Errorf("%s is not relayed by the hub", want)
		}
	}
}

// Connecting tells the node whether the sessions it starts get the 1Password CLI guard: on unless the user turned it
// off.
func TestConfigureNodeSaysOpGuard(t *testing.T) {
	_, _, m, _ := dirsHub(t)
	f := connectDirsNode(t, m)
	ctx := context.Background()
	m.configureNode(ctx, m.peer, nil, true)
	if err := m.d.opts.Store.PutSetting(ctx, opGuardKey(m.cfg.ID), false); err != nil {
		t.Fatal(err)
	}
	m.configureNode(ctx, m.peer, nil, true)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.configure) != 2 || string(f.configure[0]["op_guard"]) != "true" || string(f.configure[1]["op_guard"]) != "false" {
		t.Fatalf("op_guard in node.configure: %v", f.configure)
	}
}
