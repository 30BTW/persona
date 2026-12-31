package fullclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

const (
	sidA = "0d000000-0000-4000-8000-00000000000a"
	sidB = "0d000000-0000-4000-8000-00000000000b"
)

// testSite is a computer with these panes, by the address a call names them with: "pane:<id>" for a shell, else the id
// of the agent session in the pane.
type testSite map[string]string

func (s testSite) Pane(_ context.Context, id string) (string, error) {
	if pane, ok := s[id]; ok {
		return pane, nil
	}
	return "", fmt.Errorf("%s is not running", id)
}

func (s testSite) SessionOfPane(pane string) string {
	for id, p := range s {
		if p == pane && id != "pane:"+pane {
			return id
		}
	}
	return ""
}

// connect gives a manager of views on hosts a hub connection, and passes on what it pushes there.
func connect(t *testing.T, hosts *host.Registry, site Site, hide *scrub.SecretScrubber, onEvent func(event string, params json.RawMessage)) *Manager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	peer, hub := rpc.New("n", n2hW), rpc.New("h", h2nW)
	hub.OnEvent = onEvent
	m := NewManager(&Views{}, NewLink(peer, hosts, hide), site)
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { m.CloseAll(); cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return m
}

// show makes these the running clients: views with no process behind them, which can still be stopped.
func (v *Views) show(clients ...*client) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.byID = map[string]*client{}
	for _, f := range clients {
		if f.gone == nil {
			f.views, f.end, f.gone = v, func() {}, make(chan struct{})
		}
		v.byID[f.id] = f
	}
}

func fullWait(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	tick, late := time.NewTicker(10*time.Millisecond), time.NewTimer(d)
	defer tick.Stop()
	defer late.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-late.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type herdrFail struct{ Code, Message string }

// fakeHerdr is a herdr server: it notes each call, "method params", and answers what it was told to.
type fakeHerdr struct {
	sock string

	mu  sync.Mutex
	log [][2]string
	on  map[string]any
}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	t.Helper()
	dir, err := os.MkdirTemp("", "fv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeHerdr{sock: filepath.Join(dir, "herdr.sock"), on: map[string]any{}}
	ln, err := herdr.Listen(f.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeHerdr) serve(c net.Conn) {
	defer c.Close()
	line, _ := bufio.NewReader(c).ReadBytes('\n')
	var req struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	f.mu.Lock()
	f.log = append(f.log, [2]string{req.Method, string(req.Params)})
	res, ok := f.on[req.Method]
	f.mu.Unlock()
	if !ok {
		res = map[string]any{"type": "ok"}
	}
	resp := map[string]any{"id": req.ID, "result": res}
	if e, failed := res.(herdrFail); failed {
		resp = map[string]any{"id": req.ID, "error": map[string]any{"code": e.Code, "message": e.Message}}
	}
	b, _ := json.Marshal(resp)
	_, _ = c.Write(append(b, '\n'))
}

func (f *fakeHerdr) reply(method string, res any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on[method] = res
}

func (f *fakeHerdr) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = nil
}

func (f *fakeHerdr) trace(methods ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.log {
		if slices.Contains(methods, c[0]) {
			out = append(out, c[0]+" "+c[1])
		}
	}
	return out
}
