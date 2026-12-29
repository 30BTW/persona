package proc

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/rpc"
)

func startLinkedManifestHarness(
	t *testing.T,
	handler func(ctx context.Context, method string, raw json.RawMessage) (any, error),
	logf func(string, ...any),
) (*host.Proc, *Conn) {
	t.Helper()

	sockDir, err := os.MkdirTemp("", "proc-manifest-cache-*")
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
					ID:      "manifest-cache-ext",
					Version: "1.0.0",
					Namespaces: map[string]pserve.Handler{
						"connector": handler,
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
		ID:        "manifest-cache-ext",
		Name:      "ManifestCache",
		RPC:       true,
		RPCSocket: sock,
		Startup:   true,
		Logf:      t.Logf,
		Init: func(context.Context) (extension.InitializeParams, error) {
			return extension.InitializeParams{
				Protocol:  extension.Protocol,
				Extension: extension.ExtensionInfo{ID: "manifest-cache-ext", Version: "1.0.0"},
				Active:    map[string][]string{"connectors": {"example"}},
			}, nil
		},
	})
	t.Cleanup(p.Stop)

	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Wait(wctx); err != nil {
		t.Fatalf("p.Wait: %v", err)
	}

	if logf == nil {
		logf = t.Logf
	}
	c := New(Config{
		ID:   "example",
		Name: "ManifestCache",
		Manifest: connector.Manifest{
			Capabilities: []connector.Capability{
				connector.CapStatus,
				connector.CapTools,
				connector.CapHistory,
			},
		},
		Logf: logf,
		Link: &Link{Proc: p, ID: "example"},
	})
	return p, c
}

func TestLinkedRefreshCachesUnsupportedManifestPerGeneration(t *testing.T) {
	for _, code := range []string{serve.CodeUnknownMethod, serve.CodeNoCapability} {
		t.Run(code, func(t *testing.T) {
			var (
				manifestCalls atomic.Int32
				statusCalls   atomic.Int32
				toolsCalls    atomic.Int32
				supported     atomic.Bool

				logMu sync.Mutex
				logs  []string
			)
			logf := func(format string, args ...any) {
				logMu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				logMu.Unlock()
			}

			p, c := startLinkedManifestHarness(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case serve.MStatus:
					statusCalls.Add(1)
					return connector.Status{State: connector.StateOK, Account: "ok"}, nil
				case serve.MManifest:
					manifestCalls.Add(1)
					if !supported.Load() {
						return nil, &rpc.Error{Code: code, Message: "manifest unsupported"}
					}
					return serve.Manifest{
						HistoryFill:      "local",
						HistoryPageLimit: 75,
					}, nil
				case serve.MTools:
					toolsCalls.Add(1)
					return serve.ToolsResult{}, nil
				}
				return struct{}{}, nil
			}, logf)

			gen1 := p.Generation()
			if gen1 == 0 {
				t.Fatal("initial generation is 0")
			}

			// First refresh probes connector.manifest and caches unsupported for gen1.
			c.refresh(context.Background())
			if got := manifestCalls.Load(); got != 1 {
				t.Fatalf("first refresh manifest calls = %d, want 1", got)
			}
			if st := c.Status(context.Background()); st.State != connector.StateOK {
				t.Fatalf("status after first refresh = %+v, want StateOK", st)
			}

			// Subsequent refreshes on the same linkGen skip connector.manifest, while status and tools continue.
			c.refresh(context.Background())
			c.refresh(context.Background())
			if got := manifestCalls.Load(); got != 1 {
				t.Fatalf("manifest calls after repeat refreshes on gen %d = %d, want 1", gen1, got)
			}
			if got := statusCalls.Load(); got != 3 {
				t.Fatalf("status calls = %d, want 3", got)
			}
			if got := toolsCalls.Load(); got != 3 {
				t.Fatalf("tools calls = %d, want 3", got)
			}

			logMu.Lock()
			for _, line := range logs {
				if strings.Contains(line, "manifest:") {
					logMu.Unlock()
					t.Fatalf("unexpected manifest error log for %s: %q", code, line)
				}
			}
			logMu.Unlock()

			// Restarting the linked plugin produces a new linkGen, which probes connector.manifest again.
			// First test a new generation that still returns unsupported (probed once, then cached for gen2).
			p.Restart()
			waitUntil(t, "linked plugin advances to gen2", func() bool {
				return p.Generation() > gen1
			})
			gen2 := p.Generation()

			c.refresh(context.Background())
			if got := manifestCalls.Load(); got != 2 {
				t.Fatalf("manifest calls after restart to gen %d = %d, want 2", gen2, got)
			}
			c.refresh(context.Background())
			if got := manifestCalls.Load(); got != 2 {
				t.Fatalf("manifest calls after second refresh on gen %d = %d, want 2", gen2, got)
			}

			// Restarting again to an upgraded generation that implements connector.manifest probes and applies it.
			supported.Store(true)
			p.Restart()
			waitUntil(t, "linked plugin advances to gen3", func() bool {
				return p.Generation() > gen2
			})

			c.refresh(context.Background())
			if got := manifestCalls.Load(); got != 3 {
				t.Fatalf("manifest calls after upgrade restart = %d, want 3", got)
			}
			m := c.Manifest()
			if m.HistoryFill != "local" || m.HistoryPageLimit != 75 {
				t.Fatalf("manifest after upgrade = (HistoryFill=%q, HistoryPageLimit=%d), want (\"local\", 75)",
					m.HistoryFill, m.HistoryPageLimit)
			}

			// A supported generation continues refreshing its manifest on subsequent refreshes.
			c.refresh(context.Background())
			if got := manifestCalls.Load(); got != 4 {
				t.Fatalf("manifest calls on supported generation = %d, want 4", got)
			}
		})
	}
}

func TestLinkedRefreshTransientManifestErrorDoesNotCacheUnsupported(t *testing.T) {
	var (
		manifestCalls atomic.Int32
		failManifest  atomic.Bool
		logMu         sync.Mutex
		logs          []string
	)
	failManifest.Store(true)
	logf := func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	p, c := startLinkedManifestHarness(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case serve.MStatus:
			return connector.Status{State: connector.StateOK, Account: "ok"}, nil
		case serve.MManifest:
			manifestCalls.Add(1)
			if failManifest.Load() {
				return nil, &rpc.Error{Code: "internal_error", Message: "transient failure"}
			}
			return serve.Manifest{
				HistoryFill:      "local",
				HistoryPageLimit: 60,
			}, nil
		case serve.MTools:
			return serve.ToolsResult{}, nil
		}
		return struct{}{}, nil
	}, logf)

	gen1 := p.Generation()

	// First refresh hits a transient error: it must log and must NOT cache unsupported for gen1.
	c.refresh(context.Background())
	if got := manifestCalls.Load(); got != 1 {
		t.Fatalf("first refresh manifest calls = %d, want 1", got)
	}
	logMu.Lock()
	sawManifestLog := false
	for _, line := range logs {
		if strings.Contains(line, "manifest:") {
			sawManifestLog = true
			break
		}
	}
	logMu.Unlock()
	if !sawManifestLog {
		t.Fatalf("expected transient manifest error to be logged, got logs=%v", logs)
	}

	// On the same linkGen, the next refresh must retry connector.manifest and apply the recovered manifest.
	failManifest.Store(false)
	c.refresh(context.Background())
	if p.Generation() != gen1 {
		t.Fatalf("generation changed unexpectedly: got %d, want %d", p.Generation(), gen1)
	}
	if got := manifestCalls.Load(); got != 2 {
		t.Fatalf("second refresh manifest calls after transient error = %d, want 2", got)
	}
	m := c.Manifest()
	if m.HistoryFill != "local" || m.HistoryPageLimit != 60 {
		t.Fatalf("manifest after recovery = (HistoryFill=%q, HistoryPageLimit=%d), want (\"local\", 60)",
			m.HistoryFill, m.HistoryPageLimit)
	}
}
