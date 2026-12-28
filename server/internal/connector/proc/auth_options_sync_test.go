package proc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newCloseablePeer(answer rpc.Handler) (*rpc.Peer, func()) {
	toProg, fromHub := io.Pipe()
	toHub, fromProg := io.Pipe()
	hub := rpc.New("h", fromHub)
	prog := rpc.New("p", fromProg)
	prog.OnRequest = answer
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = hub.Serve(ctx, toHub) }()
	go func() { _ = prog.Serve(ctx, toProg) }()
	return hub, func() {
		cancel()
		_ = toProg.Close()
		_ = toHub.Close()
		hub.Close(rpc.ErrClosed)
		prog.Close(rpc.ErrClosed)
	}
}

type authOptsMemory struct {
	mu      sync.Mutex
	auth    serve.AuthSource
	hasAuth bool
	opts    json.RawMessage
}

func (m *authOptsMemory) reset() {
	m.mu.Lock()
	m.auth = serve.AuthSource{}
	m.hasAuth = false
	m.opts = nil
	m.mu.Unlock()
}

func (m *authOptsMemory) snapshot() (serve.AuthSource, bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.auth, m.hasAuth, string(m.opts)
}

func (m *authOptsMemory) handle(_ context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case serve.MAuthSet:
		var a serve.AuthSource
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.auth, m.hasAuth = a, true
		m.mu.Unlock()
		return serve.AuthView{Source: a.Source, Machine: a.Machine}, nil
	case serve.MOptionsSet:
		var in serve.OptionsParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.opts = append(json.RawMessage(nil), in.Options...)
		m.mu.Unlock()
		return struct{}{}, nil
	case serve.MOptionsGet:
		m.mu.Lock()
		out := append(json.RawMessage(nil), m.opts...)
		m.mu.Unlock()
		return serve.OptionsResult{Options: out}, nil
	case serve.MStatus:
		return connector.Status{State: connector.StateOK}, nil
	case serve.MTools:
		return serve.ToolsResult{}, nil
	}
	return struct{}{}, nil
}

// TestOptionsEditWhileAuthPendingDoesNotSkipAuthReplay verifies that calling
// SetOptions, StageOptions(publish), or StageOptions(discard) while a pending
// SetAuth has not yet been replayed onto the current program generation does
// not mark c.sent=true and cause syncOptions to permanently skip auth.set.
func TestOptionsEditWhileAuthPendingDoesNotSkipAuthReplay(t *testing.T) {
	ctx := context.Background()
	wantAuth := serve.AuthSource{Source: "machine", Machine: "m-pending"}

	for _, op := range []string{"set_options", "stage_publish", "stage_discard"} {
		t.Run("standalone/"+op, func(t *testing.T) {
			mem := &authOptsMemory{}
			peer := pipedProgram(t, mem.handle)

			c := New(Config{
				ID:       "github",
				Name:     "GitHub",
				Manifest: (&settingsProgram{}).Manifest(),
			})
			// Configure auth while stopped (or before the restarted child runs syncOptions).
			if _, err := c.SetAuth(ctx, wantAuth); err != nil {
				t.Fatalf("SetAuth while stopped: %v", err)
			}
			if op == "stage_discard" {
				if err := c.SetOptions(json.RawMessage(`{"ci":"before"}`)); err != nil {
					t.Fatalf("SetOptions while stopped: %v", err)
				}
			}

			// Simulate child startup before its initial refresh/syncOptions runs.
			_, stop := c.hold(ctx)
			defer stop()
			c.mu.Lock()
			c.gen++
			c.peer = peer
			c.sent = false
			c.mu.Unlock()

			switch op {
			case "set_options":
				if err := c.SetOptions(json.RawMessage(`{"ci":"all"}`)); err != nil {
					t.Fatalf("SetOptions: %v", err)
				}
			case "stage_publish":
				_, publish, _, err := c.StageOptions(json.RawMessage(`{"ci":"staged"}`))
				if err != nil {
					t.Fatalf("StageOptions: %v", err)
				}
				publish()
			case "stage_discard":
				_, _, discard, err := c.StageOptions(json.RawMessage(`{"ci":"staged"}`))
				if err != nil {
					t.Fatalf("StageOptions: %v", err)
				}
				if err := discard(); err != nil {
					t.Fatalf("discard: %v", err)
				}
			}

			// Subsequent startup refresh / syncOptions must still deliver auth.set.
			c.syncOptions(ctx, func(method string, params, out any) error {
				return peer.Call(ctx, method, params, out)
			})

			gotAuth, hasAuth, gotOpts := mem.snapshot()
			if !hasAuth || gotAuth != wantAuth {
				t.Fatalf("program auth = (%+v, ok=%v), want (%+v, true); options=%s",
					gotAuth, hasAuth, wantAuth, gotOpts)
			}
			wantOpts := `{"ci":"all"}`
			if op == "stage_publish" {
				wantOpts = `{"ci":"staged"}`
			} else if op == "stage_discard" {
				wantOpts = `{"ci":"before"}`
			}
			if gotOpts != wantOpts {
				t.Fatalf("program options = %s, want %s", gotOpts, wantOpts)
			}
		})
	}

	t.Run("linked/set_options_before_sync", func(t *testing.T) {
		mem := &authOptsMemory{}
		sockDir, err := os.MkdirTemp("", "proc-auth-opts-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sock := filepath.Join(sockDir, "ext.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		serveCtx, stopServe := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				wg.Add(1)
				go func(nc net.Conn) {
					defer wg.Done()
					defer nc.Close()
					_ = pserve.Serve(serveCtx, nc, nc, pserve.Program{
						ID:      "auth-opts-ext",
						Version: "1.0.0",
						Namespaces: map[string]pserve.Handler{
							"connector": mem.handle,
						},
					})
				}(conn)
			}
		}()
		t.Cleanup(func() {
			stopServe()
			_ = ln.Close()
			wg.Wait()
		})

		p := host.Start(serveCtx, host.Spec{
			ID:        "auth-opts-ext",
			Name:      "AuthOpts",
			RPC:       true,
			RPCSocket: sock,
			Startup:   true,
			Logf:      t.Logf,
			Init: func(context.Context) (extension.InitializeParams, error) {
				return extension.InitializeParams{
					Protocol:  extension.Protocol,
					Extension: extension.ExtensionInfo{ID: "auth-opts-ext", Version: "1.0.0"},
					Active:    map[string][]string{"connectors": {"github"}},
				}, nil
			},
		})
		t.Cleanup(p.Stop)
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := p.Wait(wctx); err != nil {
			t.Fatalf("p.Wait: %v", err)
		}

		c := New(Config{
			ID:       "github",
			Name:     "GitHub",
			Manifest: (&settingsProgram{}).Manifest(),
			Link:     &Link{Proc: p, ID: "github"},
			Logf:     t.Logf,
		})
		// Queue pending auth as after a linked plugin generation restart.
		a := wantAuth
		c.mu.Lock()
		c.auth = &a
		c.sent, c.sentLinkGen = false, 0
		c.mu.Unlock()

		// Options update runs before the new generation's first refresh/syncOptions.
		if err := c.SetOptions(json.RawMessage(`{"ci":"linked"}`)); err != nil {
			t.Fatalf("linked SetOptions: %v", err)
		}

		// Now refresh runs syncOptions on the linked plugin.
		c.refresh(ctx)

		gotAuth, hasAuth, gotOpts := mem.snapshot()
		if !hasAuth || gotAuth != wantAuth {
			t.Fatalf("linked program auth = (%+v, ok=%v), want (%+v, true); options=%s",
				gotAuth, hasAuth, wantAuth, gotOpts)
		}
		if gotOpts != `{"ci":"linked"}` {
			t.Fatalf("linked program options = %s, want {\"ci\":\"linked\"}", gotOpts)
		}
	})
}

// TestAuthOptionsSyncStateMachineProperty uses rapid to execute randomized
// interleavings of SetAuth, SetOptions, StageOptions (publish/discard),
// restarts, and syncOptions (including transient options.set failures) and
// checks that c.sent=true never masks an unsynced c.auth on the live peer.
func TestAuthOptionsSyncStateMachineProperty(t *testing.T) {
	var exercisedOptionsWhileAuthPending int
	var exercisedSyncAfterOptionsFail int

	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		mem := &authOptsMemory{}
		var failOptsMu sync.Mutex
		failNextOpts := false

		makePeer := func() *authOptsMemory {
			return &authOptsMemory{}
		}
		newPiped := func(m *authOptsMemory) func(context.Context, string, json.RawMessage) (any, error) {
			return func(callCtx context.Context, method string, raw json.RawMessage) (any, error) {
				if method == serve.MOptionsSet {
					failOptsMu.Lock()
					fail := failNextOpts
					failNextOpts = false
					failOptsMu.Unlock()
					if fail {
						return nil, errors.New("transient options failure")
					}
				}
				return m.handle(callCtx, method, raw)
			}
		}

		c := New(Config{
			ID:       "github",
			Name:     "GitHub",
			Manifest: (&settingsProgram{}).Manifest(),
		})

		running := false
		var stopRun func()
		var closePeer func()
		teardownPeer := func() {
			if stopRun != nil {
				stopRun()
				stopRun = nil
			}
			if closePeer != nil {
				closePeer()
				closePeer = nil
			}
		}
		defer teardownPeer()

		authChoices := []serve.AuthSource{
			{Source: "machine", Machine: "m1"},
			{Source: "machine", Machine: "m2"},
			{Source: "oauth"},
		}
		optChoices := []string{
			`{"ci":"all"}`,
			`{"ci":"mine"}`,
			`{"ci":"none"}`,
		}

		steps := rapid.IntRange(4, 14).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0: // Start or restart child process
				teardownPeer()
				c.setDown("restarting")
				mem = makePeer()
				var p *rpc.Peer
				p, closePeer = newCloseablePeer(newPiped(mem))
				_, stopRun = c.hold(ctx)
				c.mu.Lock()
				c.peer, c.sent = p, false
				c.mu.Unlock()
				running = true
			case 1: // Stop child process
				teardownPeer()
				c.setDown("stopped")
				running = false
			case 2: // SetAuth
				a := rapid.SampledFrom(authChoices).Draw(rt, "auth")
				if _, err := c.SetAuth(ctx, a); err != nil {
					rt.Fatalf("SetAuth(%+v): %v", a, err)
				}
			case 3: // SetOptions
				raw := json.RawMessage(rapid.SampledFrom(optChoices).Draw(rt, "opts"))
				c.mu.Lock()
				authPendingBefore := running && c.auth != nil && !c.sent
				c.mu.Unlock()
				if err := c.SetOptions(raw); err != nil {
					rt.Fatalf("SetOptions(%s): %v", raw, err)
				}
				if authPendingBefore {
					exercisedOptionsWhileAuthPending++
				}
			case 4: // StageOptions + publish or discard
				raw := json.RawMessage(rapid.SampledFrom(optChoices).Draw(rt, "stage_opts"))
				doPublish := rapid.Bool().Draw(rt, "publish")
				c.mu.Lock()
				authPendingBefore := running && c.auth != nil && !c.sent
				c.mu.Unlock()
				_, publish, discard, err := c.StageOptions(raw)
				if err != nil {
					rt.Fatalf("StageOptions(%s): %v", raw, err)
				}
				if doPublish {
					publish()
				} else if err := discard(); err != nil {
					rt.Fatalf("discard(%s): %v", raw, err)
				}
				if authPendingBefore {
					exercisedOptionsWhileAuthPending++
				}
			case 5: // syncOptions (healthy)
				if !running {
					continue
				}
				c.mu.Lock()
				p := c.peer
				c.mu.Unlock()
				c.syncOptions(ctx, func(method string, params, out any) error {
					return p.Call(ctx, method, params, out)
				})
			case 6: // syncOptions with transient options.set failure (tests partial sync: auth ok, options failed)
				if !running {
					continue
				}
				c.mu.Lock()
				p := c.peer
				hasOpts := len(c.options) > 0 && !c.sent
				c.mu.Unlock()
				if hasOpts {
					failOptsMu.Lock()
					failNextOpts = true
					failOptsMu.Unlock()
					c.syncOptions(ctx, func(method string, params, out any) error {
						return p.Call(ctx, method, params, out)
					})
					failOptsMu.Lock()
					failNextOpts = false
					failOptsMu.Unlock()
					exercisedSyncAfterOptionsFail++
				}
			}

			// Invariant: whenever running and c.sent is true, the live peer MUST hold
			// the hub's current c.auth (if any) and current c.options (if any).
			if running {
				c.mu.Lock()
				sent := c.sent
				var wantAuth *serve.AuthSource
				if c.auth != nil {
					cp := *c.auth
					wantAuth = &cp
				}
				wantOpts := string(c.options)
				c.mu.Unlock()

				if sent {
					gotAuth, hasAuth, gotOpts := mem.snapshot()
					if wantAuth != nil && (!hasAuth || gotAuth != *wantAuth) {
						rt.Fatalf("step %d: c.sent=true but peer auth=(%+v, ok=%v), want %+v",
							step, gotAuth, hasAuth, *wantAuth)
					}
					if wantOpts != "" && gotOpts != wantOpts {
						rt.Fatalf("step %d: c.sent=true but peer opts=%s, want %s",
							step, gotOpts, wantOpts)
					}
				}
			}
		}

		// Final convergence check: if running, a healthy syncOptions MUST synchronize both auth and options.
		if running {
			c.mu.Lock()
			p := c.peer
			c.mu.Unlock()
			c.syncOptions(ctx, func(method string, params, out any) error {
				return p.Call(ctx, method, params, out)
			})
			c.mu.Lock()
			sent := c.sent
			var wantAuth *serve.AuthSource
			if c.auth != nil {
				cp := *c.auth
				wantAuth = &cp
			}
			wantOpts := string(c.options)
			c.mu.Unlock()

			gotAuth, hasAuth, gotOpts := mem.snapshot()
			if !sent {
				rt.Fatalf("final syncOptions left c.sent=false")
			}
			if wantAuth != nil && (!hasAuth || gotAuth != *wantAuth) {
				rt.Fatalf("after final syncOptions: peer auth=(%+v, ok=%v), want %+v",
					gotAuth, hasAuth, *wantAuth)
			}
			if wantOpts != "" && gotOpts != wantOpts {
				rt.Fatalf("after final syncOptions: peer opts=%s, want %s", gotOpts, wantOpts)
			}
		}
	})

	if exercisedOptionsWhileAuthPending == 0 {
		t.Fatal("anti-vacuity: never exercised options edit while auth was pending")
	}
	if exercisedSyncAfterOptionsFail == 0 {
		t.Fatal("anti-vacuity: never exercised partial syncOptions after options.set failure")
	}
}
