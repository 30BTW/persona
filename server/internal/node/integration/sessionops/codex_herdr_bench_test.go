package sessionops_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type benchHerdr struct {
	mu         sync.Mutex
	workspaces []map[string]any
}

func (h *benchHerdr) setWorkspaces(ws []map[string]any) {
	h.mu.Lock()
	h.workspaces = ws
	h.mu.Unlock()
}

func (h *benchHerdr) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var req struct {
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	h.mu.Lock()
	ws := h.workspaces
	h.mu.Unlock()
	var res any = map[string]any{}
	if req.Method == "session.snapshot" {
		res = map[string]any{"snapshot": map[string]any{
			"workspaces": ws, "tabs": []any{}, "panes": []any{}, "agents": []any{},
		}}
	}
	b, _ := json.Marshal(map[string]any{"id": req.ID, "result": res})
	_, _ = conn.Write(append(b, '\n'))
}

type benchAppServer struct {
	codexHome string
	threads   map[string]multiCodexThread
}

func (s *benchAppServer) serve(w http.ResponseWriter, r *http.Request) {
	sock, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer sock.CloseNow()
	for {
		_, line, err := sock.Read(r.Context())
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 {
			continue
		}
		var p struct {
			ThreadID string `json:"threadId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		res := map[string]any{}
		switch m.Method {
		case "initialize":
			res["codexHome"] = s.codexHome
		case "thread/loaded/list":
			ids := make([]string, 0, len(s.threads))
			for id := range s.threads {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			res["data"] = ids
		case "thread/read":
			th := s.threads[p.ThreadID]
			status := map[string]any{"type": "idle"}
			if th.turn != "" {
				status = map[string]any{"type": "active", "activeFlags": []string{}}
			}
			res["thread"] = map[string]any{"id": th.id, "name": th.name, "cwd": th.cwd, "status": status}
		case "thread/queue/list", "skills/list":
			res["data"] = []any{}
		}
		write(sock, map[string]any{"id": m.ID, "result": res})
	}
}

func startBenchEnv(b *testing.B, runningCodex bool) (context.Context, *rpc.Peer, *benchHerdr, string, []string) {
	b.Helper()
	if runtime.GOOS == "windows" {
		b.Skip("unix socket benchmark")
	}
	home := b.TempDir()
	data := filepath.Join(home, ".persona")
	codexHome := filepath.Join(home, ".codex")
	for _, d := range []string{data, codexHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	sockPath := filepath.Join(home, "herdr.sock")
	for k, v := range map[string]string{
		"HOME": home, "PATH": b.TempDir(), "CODEX_HOME": codexHome, "CLAUDE_CONFIG_DIR": "",
		"HERDR_SOCKET_PATH": sockPath, "TMUX": "", "TMUX_PANE": "",
		"PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES": "1",
	} {
		b.Setenv(k, v)
	}
	wsDirs := make([]string, 16)
	wsRows := make([]map[string]any, 0, len(wsDirs))
	for i := range wsDirs {
		dir := filepath.Join(home, fmt.Sprintf("ws-%02d", i))
		sub := filepath.Join(dir, "pkg", "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			b.Fatal(err)
		}
		wsDirs[i] = dir
		wsRows = append(wsRows, map[string]any{
			"workspace_id": fmt.Sprintf("w%d", i+1),
			"label":        fmt.Sprintf("Workspace %d", i+1),
			"number":       i + 1,
			"cwd":          dir,
		})
	}
	ln, err := herdr.Listen(sockPath)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = ln.Close() })
	bh := &benchHerdr{workspaces: wsRows}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go bh.serve(c)
		}
	}()

	threads := map[string]multiCodexThread{}
	var servers []proto.CodexServer
	if runningCodex {
		for i := range 32 {
			id := fmt.Sprintf("01900000-0000-7000-8000-%012d", i+1)
			threads[id] = multiCodexThread{
				id:   id,
				name: fmt.Sprintf("bench thread %d", i+1),
				cwd:  filepath.Join(wsDirs[i%len(wsDirs)], "pkg", "sub"),
				turn: fmt.Sprintf("turn-%d", i+1),
			}
		}
		as := &benchAppServer{codexHome: codexHome, threads: threads}
		srv := httptest.NewServer(http.HandlerFunc(as.serve))
		b.Cleanup(srv.Close)
		servers = append(servers, proto.CodexServer{
			ID:       "daemon",
			Home:     codexHome,
			Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	nodeEnd, hubEnd := net.Pipe()
	hub := rpc.New("hub", hubEnd)
	hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return map[string]any{}, nil
	}
	hub.OnEvent = func(string, json.RawMessage) {}
	nd, err := node.New("bench")
	if err != nil {
		b.Fatal(err)
	}
	cfg := node.LocalConfig{
		DataDir:     data,
		AttachPath:  filepath.Join(data, "attach.sock"),
		HookPath:    filepath.Join(data, "hook.sock"),
		RuntimePath: filepath.Join(data, "runtime.sock"),
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = node.ServeStandalone(ctx, nd, cfg, nodeEnd, nodeEnd) })
	wg.Go(func() { _ = hub.Serve(ctx, hubEnd) })
	b.Cleanup(func() {
		cancel()
		_ = hubEnd.Close()
		_ = nodeEnd.Close()
		wg.Wait()
	})
	var dummy any
	if err := hub.Call(ctx, "node.configure", map[string]any{
		"engine":     "none",
		"machine_id": "bench-box",
		"codex": map[string]any{
			"homes":       []string{codexHome},
			"legacy_home": codexHome,
			"discovery":   false,
			"servers":     servers,
		},
	}, &dummy); err != nil {
		b.Fatal(err)
	}
	if err := hub.Call(ctx, "engine.use", map[string]any{"engine": "herdr"}, &dummy); err != nil {
		b.Fatal(err)
	}
	// Wait until daemon threads (if any) are loaded and associated at least once.
	deadline := time.Now().Add(10 * time.Second)
	pollTick := time.NewTicker(25 * time.Millisecond)
	defer pollTick.Stop()
	for {
		var listRes struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := hub.Call(ctx, "sessions.list", map[string]any{}, &listRes); err != nil {
			b.Fatal(err)
		}
		if !runningCodex {
			break
		}
		associated := 0
		for _, s := range listRes.Sessions {
			if s.SpaceKind == "herdr" && s.SpaceID != "" {
				associated++
			}
		}
		if associated == len(threads) {
			break
		}
		if time.Now().After(deadline) {
			b.Fatalf("timed out waiting for %d associated Codex sessions, got %d", len(threads), associated)
		}
		<-pollTick.C
	}
	return ctx, hub, bh, home, wsDirs
}

// BenchmarkSessionsListCodexHerdrSpaces measures the production sessions.list
// -> joinFolderSpaces -> AssociateHerdrSpaces hot path across three cases:
// no eligible Codex roots (early-return fast path), warm workspace directory
// cache, and cold workspace directory cache (uncached symlink paths per pass).
func BenchmarkSessionsListCodexHerdrSpaces(b *testing.B) {
	b.Run("no_eligible_codex_roots", func(b *testing.B) {
		ctx, hub, _, _, _ := startBenchEnv(b, false)
		var out struct {
			Sessions []proto.Session `json:"sessions"`
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if err := hub.Call(ctx, "sessions.list", map[string]any{}, &out); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("warm_workspace_cache", func(b *testing.B) {
		ctx, hub, _, _, _ := startBenchEnv(b, true)
		var out struct {
			Sessions []proto.Session `json:"sessions"`
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if err := hub.Call(ctx, "sessions.list", map[string]any{}, &out); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cold_workspace_cache", func(b *testing.B) {
		ctx, hub, bh, home, wsDirs := startBenchEnv(b, true)
		linkBase := filepath.Join(home, "cold-links")
		if err := os.MkdirAll(linkBase, 0o755); err != nil {
			b.Fatal(err)
		}
		var out struct {
			Sessions []proto.Session `json:"sessions"`
		}
		b.ReportAllocs()
		b.ResetTimer()
		for iter := range b.N {
			b.StopTimer()
			wsRows := make([]map[string]any, 0, len(wsDirs))
			for i, target := range wsDirs {
				link := filepath.Join(linkBase, fmt.Sprintf("it-%d-ws-%d", iter, i))
				if err := os.Symlink(target, link); err != nil {
					b.Fatal(err)
				}
				wsRows = append(wsRows, map[string]any{
					"workspace_id": fmt.Sprintf("w%d", i+1),
					"label":        fmt.Sprintf("Workspace %d", i+1),
					"number":       i + 1,
					"cwd":          link,
				})
			}
			bh.setWorkspaces(wsRows)
			b.StartTimer()
			if err := hub.Call(ctx, "sessions.list", map[string]any{}, &out); err != nil {
				b.Fatal(err)
			}
		}
	})
}
