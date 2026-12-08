package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type codexDirsTestStore struct {
	tokenStore
	settings settingsStore
}

func (s *codexDirsTestStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.settings.Setting(ctx, key, out)
}

func (s *codexDirsTestStore) PutSetting(ctx context.Context, key string, v any) error {
	return s.settings.PutSetting(ctx, key, v)
}

func TestCodexDirsRoutesPruneConfigureAndGuardInventory(t *testing.T) {
	h := newTestHub(t)
	h.store = &codexDirsTestStore{
		tokenStore: tokenStore{memStore: *newMemStore(), rows: map[string]db.DeviceToken{}, rev: map[string]bool{}},
		settings:   settingsStore{vals: map[string][]byte{}},
	}

	var mu sync.Mutex
	var configures []map[string]json.RawMessage
	const home = "/home/user"
	defaultCodex := "/home/user/.codex"
	ephemeralA := "/home/user/multica_workspaces_1/ws1/issue-10/codex-home"
	ephemeralB := "/home/user/multica_workspaces_2/ws2/issue-11/codex-home"
	workCodex := "/home/user/.codex-work"

	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", CodexHomes: []string{workCodex}})
	m.info.Home = home
	m.connected = true
	h.byID["box"] = m
	h.machines = []*Machine{m}

	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "node.configure":
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(params, &fields)
			mu.Lock()
			configures = append(configures, fields)
			mu.Unlock()
			return map[string]any{}, nil
		case "codex.dirs.list":
			return map[string]any{"dirs": []proto.CodexDir{
				{Path: defaultCodex, Default: true, Source: "default", Sessions: 2},
				{Path: workCodex, Source: "found", Sessions: 1, Running: 1},
				{Path: ephemeralA, Source: "found", Blocked: true, Running: 1},
			}}, nil
		}
		return map[string]any{}, nil
	})

	doRaw := func(method, path, token, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.routes().ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	// Mint an answer-only (watch) token to verify full-credentials enforcement.
	code, watchResp := call(t, h.routes(), http.MethodPost, "/api/v1/auth/tokens", h.cfg.Token, `{"name":"Watch","kind":"watch"}`)
	if code != http.StatusOK {
		t.Fatalf("mint watch token = %d %v", code, watchResp)
	}
	watchToken := watchResp["token"].(string)

	// Seed codex_inventory with default + work + ephemeral homes and servers.
	seed := proto.CodexConfig{
		LegacyHome: defaultCodex,
		Homes:      []string{defaultCodex, workCodex, ephemeralA, ephemeralB},
		Servers: []proto.CodexServer{
			{ID: "srv-work", Home: workCodex, Endpoint: "unix:///home/user/.codex-work/srv.sock"},
			{ID: "srv-eph", Home: ephemeralA, Endpoint: "unix://" + ephemeralA + "/srv.sock"},
		},
		Joined: map[string]string{
			"c0de-11111111111111111111111111111111": "srv-work",
			"c0de-22222222222222222222222222222222": "srv-eph",
		},
	}
	rawSeed, _ := json.Marshal(seed)
	m.rememberCodexInventory(rawSeed)

	// 1. Empty blocklist returns JSON array [] (never null), and answer-only role is refused 403.
	code, body := doRaw(http.MethodGet, "/api/v1/machines/box/codex-dirs", h.cfg.Token, "")
	if code != http.StatusOK || !strings.Contains(body, `"blocked":[]`) {
		t.Fatalf("GET initial codex-dirs = %d %s", code, body)
	}
	if code, _ := doRaw(http.MethodGet, "/api/v1/machines/box/codex-dirs", watchToken, ""); code != http.StatusForbidden {
		t.Fatalf("answer-only GET codex-dirs = %d, want 403", code)
	}
	if code, _ := doRaw(http.MethodPut, "/api/v1/machines/box/codex-dirs/blocked", watchToken, `{"blocked":[]}`); code != http.StatusForbidden {
		t.Fatalf("answer-only PUT codex-dirs/blocked = %d, want 403", code)
	}

	// 2. Invalid patterns return 400.
	for _, bad := range []string{`{"blocked":["relative/dir"]}`, `{"blocked":["~/["]}`, `not-json`} {
		if code, _ := doRaw(http.MethodPut, "/api/v1/machines/box/codex-dirs/blocked", h.cfg.Token, bad); code != http.StatusBadRequest {
			t.Fatalf("bad PUT %s = %d, want 400", bad, code)
		}
	}

	// 3. Blocking ephemeral workspace pattern prunes codex_inventory, keeps default/work, and pushes node.configure.
	code, body = doRaw(http.MethodPut, "/api/v1/machines/box/codex-dirs/blocked", h.cfg.Token,
		`{"blocked":[" ~/multica_workspaces_*/**/codex-home/ ","","~/.codex"]}`)
	if code != http.StatusOK {
		t.Fatalf("PUT blocked = %d %s", code, body)
	}
	var st codexDirsState
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Live || !slices.Equal(st.Blocked, []string{"~/multica_workspaces_*/**/codex-home", "~/.codex"}) {
		t.Fatalf("unexpected state: %+v", st)
	}
	for _, d := range st.Dirs {
		if d.Path == defaultCodex && d.Blocked {
			t.Fatalf("default home must never be marked blocked: %+v", d)
		}
		if d.Path == ephemeralA && (!d.Blocked || d.BlockedBy != "~/multica_workspaces_*/**/codex-home") {
			t.Fatalf("ephemeral dir not marked with blocked_by: %+v", d)
		}
	}

	cfg := m.codexConfig(context.Background())
	if slices.Contains(cfg.Homes, ephemeralA) || slices.Contains(cfg.Homes, ephemeralB) {
		t.Fatalf("pruned inventory still contains ephemeral homes: %v", cfg.Homes)
	}
	if !slices.Contains(cfg.Homes, defaultCodex) || !slices.Contains(cfg.Homes, workCodex) {
		t.Fatalf("default or work home lost from inventory: %v", cfg.Homes)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].ID != "srv-work" || len(cfg.Joined) != 1 {
		t.Fatalf("servers/joined not pruned cleanly: servers=%+v joined=%+v", cfg.Servers, cfg.Joined)
	}

	// 4. An older node reporting blocked homes in codex.inventory cannot re-introduce them.
	m.rememberCodexInventory(rawSeed)
	cfg = m.codexConfig(context.Background())
	if slices.Contains(cfg.Homes, ephemeralA) || slices.Contains(cfg.Homes, ephemeralB) {
		t.Fatalf("rememberCodexInventory re-added blocked homes: %v", cfg.Homes)
	}

	// 5. machineConnected hands both codex_dirs_blocked and pruned codex on reconnect.
	reply := h.machineConnected(context.Background(), m, time.Now())
	if string(reply.Configure["codex_dirs_blocked"]) != `["~/multica_workspaces_*/**/codex-home","~/.codex"]` {
		t.Fatalf("machineConnected codex_dirs_blocked = %s", reply.Configure["codex_dirs_blocked"])
	}
	if strings.Contains(string(reply.Configure["codex"]), "multica_workspaces") {
		t.Fatalf("machineConnected codex leaked blocked home: %s", reply.Configure["codex"])
	}

	// 6. Lifting the last pattern sends explicit empty [] (never null) on both reconfigure and reconnect.
	if code, body = doRaw(http.MethodPut, "/api/v1/machines/box/codex-dirs/blocked", h.cfg.Token, `{"blocked":[]}`); code != http.StatusOK {
		t.Fatalf("PUT clear blocked = %d %s", code, body)
	}
	mu.Lock()
	lastCfg := configures[len(configures)-1]
	mu.Unlock()
	if string(lastCfg["codex_dirs_blocked"]) != `[]` {
		t.Fatalf("reconfigure after clear sent %s, want []", lastCfg["codex_dirs_blocked"])
	}
	reply = h.machineConnected(context.Background(), m, time.Now())
	if string(reply.Configure["codex_dirs_blocked"]) != `[]` {
		t.Fatalf("machineConnected after clear sent %s, want []", reply.Configure["codex_dirs_blocked"])
	}
}

func TestSelfSettingBlockedCodexDirs(t *testing.T) {
	h := newTestHub(t)
	h.store = &settingsStore{vals: map[string][]byte{}}
	ctx := context.Background()

	m := newMachine(h, MachineConfig{ID: "box", Name: "Box", CodexHomes: []string{"/home/user/.codex-work"}})
	m.info.Home = "/home/user"
	h.byID["box"] = m
	h.machines = []*Machine{m}

	seed, _ := json.Marshal(proto.CodexConfig{
		LegacyHome: "/home/user/.codex",
		Homes:      []string{"/home/user/.codex", "/home/user/multica_workspaces_1/w/i/codex-home"},
	})
	m.rememberCodexInventory(seed)

	var seenClasses []proto.DecisionClass
	h.askVia = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		seenClasses = append(seenClasses, ix.DecisionClass)
		allow := true
		return proto.Resolution{Allow: &allow}, nil
	}

	run := func(args string) (string, error) {
		return h.toolPersonaSettings(ctx, assistantwire.AssistantID, m, "s1", json.RawMessage(args), nil)
	}

	// get lists directories and current blocklist.
	out, err := run(`{"action":"get","key":"agents.blocked_codex_dirs"}`)
	if err != nil || !strings.Contains(out, "/home/user/multica_workspaces_1/w/i/codex-home (listed") {
		t.Fatalf("get: err=%v out=%s", err, out)
	}

	// add rejects catch-all and relative patterns.
	for _, bad := range []string{`~/**`, `relative/path`, `~/`} {
		if _, err := run(`{"action":"add","key":"agents.blocked_codex_dirs","value":{"machine":"box","pattern":"` + bad + `"}}`); err == nil {
			t.Fatalf("add accepted bad pattern %q", bad)
		}
	}

	// add blocks pattern with DecisionOwnerKnows and prunes stored inventory.
	out, err = run(`{"action":"add","key":"agents.blocked_codex_dirs","value":{"machine":"box","pattern":"~/multica_workspaces_*/**/codex-home"}}`)
	if err != nil || !strings.HasPrefix(out, "Blocked ~/multica_workspaces_*/**/codex-home on box.") {
		t.Fatalf("add: err=%v out=%s", err, out)
	}
	if len(seenClasses) != 1 || seenClasses[0] != proto.DecisionOwnerKnows {
		t.Fatalf("add decision classes = %v, want [%s]", seenClasses, proto.DecisionOwnerKnows)
	}
	if got := m.codexDirsState(ctx).Blocked; !slices.Equal(got, []string{"~/multica_workspaces_*/**/codex-home"}) {
		t.Fatalf("blocked = %v", got)
	}
	if cfg := m.codexConfig(ctx); slices.Contains(cfg.Homes, "/home/user/multica_workspaces_1/w/i/codex-home") {
		t.Fatalf("ephemeral home not pruned after add: %v", cfg.Homes)
	}

	// remove unblocks pattern.
	out, err = run(`{"action":"remove","key":"agents.blocked_codex_dirs","id":"box:~/multica_workspaces_*/**/codex-home"}`)
	if err != nil || !strings.HasPrefix(out, "Unblocked ~/multica_workspaces_*/**/codex-home on box.") {
		t.Fatalf("remove: err=%v out=%s", err, out)
	}
	if got := m.codexDirsState(ctx).Blocked; len(got) != 0 {
		t.Fatalf("still blocked after remove: %v", got)
	}

	// Verify route_scopes.txt contains full-credentials-only entries for both routes.
	data, err := os.ReadFile(filepath.Join("testdata", "route_scopes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"-                    GET /api/v1/machines/{mid}/codex-dirs",
		"-                    PUT /api/v1/machines/{mid}/codex-dirs/blocked",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("route_scopes.txt missing full-credentials-only row %q", want)
		}
	}
}
