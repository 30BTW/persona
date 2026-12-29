//go:build !windows

package runtime

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "test"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type fakeCompanionEvent struct {
	Event    string `json:"event"`
	PID      int    `json:"pid"`
	Instance string `json:"instance"`
	Socket   string `json:"socket"`
}

func readCompanionEvents(path string) []fakeCompanionEvent {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []fakeCompanionEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var ev fakeCompanionEvent
		if json.Unmarshal([]byte(line), &ev) == nil {
			out = append(out, ev)
		}
	}
	return out
}

func readCompanionSocketRecords(dataDir string) []agy.CompanionState {
	dir := filepath.Join(dataDir, "run", "runner-handover", "companions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []agy.CompanionState
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var rec struct {
			State json.RawMessage `json:"state"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		if st, err := agy.DecodeCompanionState(rec.State); err == nil {
			out = append(out, st)
		}
	}
	return out
}

const fakeAgyCompanionJS = `
import { appendFileSync, readFileSync } from 'node:fs'
import { createConnection } from 'node:net'
import { parseArgs } from 'node:util'

const { values } = parseArgs({
  args: process.argv.slice(2),
  options: { socket: { type: 'string' }, instance: { type: 'string' } },
  strict: false,
})
const logFile = process.env.TEST_AGY_EVENTS_FILE
const endpointFile = process.env.TEST_AGY_ENDPOINT_FILE || ''
const instance = values.instance || ''
let target = values.socket || ''
const record = (event, socket = target) => {
  appendFileSync(logFile, JSON.stringify({ event, pid: process.pid, instance, socket }) + '\n')
}
record('start', target)

let stopped = false
let conn
let timer
const stop = () => {
  if (stopped) return
  stopped = true
  clearTimeout(timer)
  conn?.destroy()
  record('stop', target)
  process.exit(0)
}
process.on('SIGTERM', stop)
process.on('SIGINT', stop)

function dial() {
  if (stopped) return
  if (endpointFile) {
    try {
      const next = readFileSync(endpointFile, 'utf8').trim()
      if (next) target = next
    } catch {}
  }
  const s = createConnection(target)
  conn = s
  let buf = ''
  s.setEncoding('utf8')
  s.on('connect', () => {
    s.write(JSON.stringify({
      id: 'd1',
      method: 'runtime.hello',
      params: {
        runtime: 'agy',
        name: 'Antigravity',
        instance,
        caps: { start: true, send: true },
      },
    }) + '\n')
  })
  s.on('data', (chunk) => {
    buf += chunk
    for (;;) {
      const nl = buf.indexOf('\n')
      if (nl < 0) break
      const line = buf.slice(0, nl)
      buf = buf.slice(nl + 1)
      try {
        const msg = JSON.parse(line)
        if (msg.id === 'd1' && msg.result) record('hello', target)
      } catch {}
    }
  })
  s.on('error', () => {})
  s.on('close', () => {
    if (!stopped) timer = setTimeout(dial, 25)
  })
}
dial()
`

func startAgyHandoverResident(t *testing.T, cfg node.LocalConfig) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatalf("OpenResidentTransport: %v", err)
	}
	rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	rh.EnableAutoCompanions()
	hubs := make(chan net.Conn, 2)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") }, hubs, rh, transport)
	}()
	hubEnd, nodeEnd := net.Pipe()
	hub := rpc.New("hub", hubEnd)
	hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return map[string]any{}, nil
	}
	go func() { _ = hub.Serve(ctx, hubEnd) }()
	hubs <- nodeEnd
	go func() {
		var info map[string]any
		_ = hub.Call(ctx, "node.info", map[string]any{}, &info)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			_ = hubEnd.Close()
			<-ended
			transport.Close()
		})
	}
	t.Cleanup(stop)
	return stop
}

func setupAgyHandoverFixture(t *testing.T, endpointFile string) (home string, cfg1, cfg2 node.LocalConfig, eventsFile string) {
	t.Helper()
	home, err := os.MkdirTemp("", "ah")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))

	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeAgy := filepath.Join(binDir, "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	pkgRoot := filepath.Join(home, "pkgs")
	agyDir := filepath.Join(pkgRoot, "persona-antigravity-runtime", "antigravity")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, "package.json"), []byte(`{"type":"module","version":"0.1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, "companion.mjs"), []byte(fakeAgyCompanionJS), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, pkgRoot)

	eventsFile = filepath.Join(home, "events.jsonl")
	t.Setenv("TEST_AGY_EVENTS_FILE", eventsFile)
	t.Setenv("TEST_AGY_ENDPOINT_FILE", endpointFile)

	base := node.DefaultLocalConfig()
	if err := os.MkdirAll(base.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg1 = base
	cfg1.RuntimePath = filepath.Join(base.DataDir, "r1.sock")
	cfg2 = base
	cfg2.RuntimePath = filepath.Join(base.DataDir, "r2.sock")
	return home, cfg1, cfg2, eventsFile
}

func waitEvents(t *testing.T, desc string, timeout time.Duration, pred func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for !pred() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-tick.C:
		}
	}
}

func TestAgyHandoverStalePinnedSocketRestartsCompanion(t *testing.T) {
	oldGrace := agy.StaleSocketGrace
	agy.StaleSocketGrace = 150 * time.Millisecond
	t.Cleanup(func() { agy.StaleSocketGrace = oldGrace })

	_, cfg1, cfg2, eventsFile := setupAgyHandoverFixture(t, "")
	node.AdoptOrReclaimRunners(t.Context(), "test", t.Logf)

	stop1 := startAgyHandoverResident(t, cfg1)
	waitEvents(t, "initial companion hello on r1.sock", 10*time.Second, func() bool {
		for _, ev := range readCompanionEvents(eventsFile) {
			if ev.Event == "hello" && ev.Socket == cfg1.RuntimePath {
				return true
			}
		}
		return false
	})
	var firstPID int
	for _, ev := range readCompanionEvents(eventsFile) {
		if ev.Event == "start" {
			firstPID = ev.PID
			break
		}
	}
	if firstPID == 0 {
		t.Fatal("missing initial companion PID")
	}

	// Hand over the companion across a node restart that rotates the runtime endpoint (r1 -> r2).
	node.ArmRunnerHandover("")
	stop1()
	_ = os.Remove(cfg1.RuntimePath)

	node.AdoptOrReclaimRunners(t.Context(), "test", t.Logf)
	stop2 := startAgyHandoverResident(t, cfg2)
	defer stop2()

	// The pinned companion cannot reach r2.sock; after StaleSocketGrace the bridge stops it and
	// launches a replacement bound to r2.sock.
	waitEvents(t, "replacement companion hello on r2.sock", 10*time.Second, func() bool {
		var stoppedFirst, helloSecond bool
		for _, ev := range readCompanionEvents(eventsFile) {
			if ev.Event == "stop" && ev.PID == firstPID {
				stoppedFirst = true
			}
			if ev.Event == "hello" && ev.PID != firstPID && ev.Socket == cfg2.RuntimePath {
				helloSecond = true
			}
		}
		return stoppedFirst && helloSecond
	})
}

func TestAgyHandoverReconnectingCompanionIsKeptAndUpdatesSocket(t *testing.T) {
	oldGrace := agy.StaleSocketGrace
	agy.StaleSocketGrace = 400 * time.Millisecond
	t.Cleanup(func() { agy.StaleSocketGrace = oldGrace })

	endpointDir := t.TempDir()
	endpointFile := filepath.Join(endpointDir, "endpoint.txt")
	_, cfg1, cfg2, eventsFile := setupAgyHandoverFixture(t, endpointFile)
	if err := os.WriteFile(endpointFile, []byte(cfg1.RuntimePath), 0o600); err != nil {
		t.Fatal(err)
	}
	node.AdoptOrReclaimRunners(t.Context(), "test", t.Logf)

	stop1 := startAgyHandoverResident(t, cfg1)
	waitEvents(t, "initial companion hello on r1.sock", 10*time.Second, func() bool {
		for _, ev := range readCompanionEvents(eventsFile) {
			if ev.Event == "hello" && ev.Socket == cfg1.RuntimePath {
				return true
			}
		}
		return false
	})
	var firstPID int
	for _, ev := range readCompanionEvents(eventsFile) {
		if ev.Event == "start" {
			firstPID = ev.PID
			break
		}
	}

	// Simulate Windows runtime.pipe rotating to r2.sock shortly after Node 2 takes over: the
	// surviving companion initially sees ENOENT on r1.sock while SocketWatch is armed, then
	// rereads the updated endpoint file and reconnects to r2.sock before StaleSocketGrace.
	node.ArmRunnerHandover("")
	stop1()
	_ = os.Remove(cfg1.RuntimePath)

	node.AdoptOrReclaimRunners(t.Context(), "test", t.Logf)
	stop2 := startAgyHandoverResident(t, cfg2)
	defer stop2()

	waitEvents(t, "node 2 listening on r2.sock", 5*time.Second, func() bool {
		_, err := os.Stat(cfg2.RuntimePath)
		return err == nil
	})
	midGrace := time.NewTimer(100 * time.Millisecond)
	<-midGrace.C
	midGrace.Stop()
	if err := os.WriteFile(endpointFile, []byte(cfg2.RuntimePath), 0o600); err != nil {
		t.Fatal(err)
	}

	waitEvents(t, "adopted companion reconnect hello on r2.sock", 10*time.Second, func() bool {
		for _, ev := range readCompanionEvents(eventsFile) {
			if ev.Event == "hello" && ev.PID == firstPID && ev.Socket == cfg2.RuntimePath {
				return true
			}
		}
		return false
	})

	// Wait past StaleSocketGrace and verify the adopted companion stayed running (never replaced)
	// and its handover record updated to r2.sock.
	pastGrace := time.NewTimer(600 * time.Millisecond)
	<-pastGrace.C
	pastGrace.Stop()
	var starts, stops int
	for _, ev := range readCompanionEvents(eventsFile) {
		switch ev.Event {
		case "start":
			starts++
		case "stop":
			stops++
		}
	}
	if starts != 1 || stops != 0 {
		t.Fatalf("adopted reconnecting companion was restarted: starts=%d stops=%d events=%+v", starts, stops, readCompanionEvents(eventsFile))
	}
	waitEvents(t, "handover record updated to r2.sock", 3*time.Second, func() bool {
		for _, st := range readCompanionSocketRecords(cfg2.DataDir) {
			if st.Socket == cfg2.RuntimePath {
				return true
			}
		}
		return false
	})
}
