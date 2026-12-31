package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/machinecards/codexinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

func (m *Machine) codexConfig(ctx context.Context) proto.CodexConfig {
	var cfg proto.CodexConfig
	if m.hub.store != nil {
		_, _ = m.hub.store.Setting(ctx, codexinventory.InventoryKey(m.cfg.ID), &cfg)
	}
	if m.cfg.CodexDiscovery != nil {
		cfg.Discovery = m.cfg.CodexDiscovery
	}
	cfg = cfg.WithConfigured(m.cfg.CodexHomes, m.cfg.CodexServers)
	return proto.PruneCodexConfigForBlocked(cfg, m.nodeHome(), m.blockedCodexDirs(ctx))
}

// codexInventoryHanded: the node's current connection, as its manager reports it, is the one the hub handed the kept
// inventory to (devices.connected, machineConnected's codex). A node's registry starts empty on every connection and
// gets the kept inventory only then; a report from before (a node before this check waited for it, node
// codex_registry.go rememberCodex) would store that empty registry over what the hub kept: the threads the user joined,
// the other homes and the app-servers. A machine the hub connects itself (no manager reports it) is taken as handed.
func (m *Machine) codexInventoryHanded() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.managed || m.connected && !m.hookedAt.IsZero() && m.hookedAt.Equal(m.connectedAt)
}

func (m *Machine) rememberCodexInventory(raw json.RawMessage) {
	if m.hub.store == nil {
		return
	}
	var cfg proto.CodexConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return
	}
	h := m.hub
	h.codexQueue.Remember(m.cfg.ID, cfg, m.nodeHome())
	h.flushCodexInventory(m.cfg.ID)
}

// codexSave adapts the hub's settings store, write gate and local-machine home lookup to the inventory owner.
func (h *Hub) codexSave() codexinventory.Save {
	return codexinventory.NewSave(h.store, codexWriteGate{q: &h.quiesce}, h.logf, func(mid string) string {
		if m := h.localMachine(mid); m != nil {
			return m.nodeHome()
		}
		return ""
	})
}

// codexWriteGate exposes only the quiesce operations the inventory queue uses.
type codexWriteGate struct{ q *writeQuiescer }

func (g codexWriteGate) BeginOrDefer(onPaused func()) bool { return g.q.beginOrDefer(onPaused) }
func (g codexWriteGate) End()                              { g.q.end() }

func (h *Hub) flushCodexInventory(mid string) {
	if h.store == nil {
		return
	}
	h.codexQueue.Flush(mid, h.codexSave())
}

func (h *Hub) resumeCodexInventory() {
	if h.store == nil {
		return
	}
	machines := h.codexQueue.Pending()
	if len(machines) == 0 {
		return
	}
	h.nodeWorkers.Add(1)
	go func() {
		defer h.nodeWorkers.Done()
		for _, mid := range machines {
			h.flushCodexInventory(mid)
		}
	}()
}

// Blocked Codex home directories per machine (#24650) are the manager's (devices/codexdirs.go): it keeps the patterns,
// answers GET /api/v1/machines/{mid}/codex-dirs and PUT …/codex-dirs/blocked, and hands them to the node, which keeps
// matching homes out of discovery, hooks, SQLite scans, its Codex inventory and session lists. The hub keeps the
// machine's Codex inventory (codex_inventory.go) and prunes it by the same patterns, read from the same settings row,
// so a report from an older node or the inventory handed back on reconnect never brings a blocked home back. The
// machine's default ~/.codex / legacy_home is never blocked.

func (m *Machine) nodeHome() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Home
}

// blockedCodexDirs are the machine's blocked patterns as the manager keeps them (nil when there are none or the read
// failed), for pruning the hub's inventory.
func (m *Machine) blockedCodexDirs(ctx context.Context) []string {
	if m.hub.store == nil {
		return nil
	}
	var out []string
	_, _ = m.hub.store.Setting(ctx, codexinventory.BlockedDirsKey(m.cfg.ID), &out)
	return proto.CleanCodexDirPatterns(out)
}

// codexDirsState is what GET /api/v1/machines/{mid}/codex-dirs answers (the manager's, codexdirs.go there).
type codexDirsState struct {
	Dirs    []proto.CodexDir `json:"dirs"`
	Blocked []string         `json:"blocked"`
	Home    string           `json:"home,omitempty"`
	Live    bool             `json:"live"`
}

func (m *Machine) codexDirsState(ctx context.Context) codexDirsState {
	var st codexDirsState
	if err := m.hub.managerHTTP(ctx, m.hub.machineOwner(m.cfg.ID), http.MethodGet, "/api/v1/machines/"+m.cfg.ID+"/codex-dirs", nil, &st); err != nil {
		m.hub.logf("[%s] codex dirs: %v", m.cfg.ID, err)
	}
	return st
}

// readBlockedCodexDirs is codexDirsState's Blocked with the error, for changing the list: a failed read is not "none
// blocked", or the PUT that follows would replace every pattern with just the one changed.
func (m *Machine) readBlockedCodexDirs(ctx context.Context) ([]string, error) {
	var st codexDirsState
	if err := m.hub.managerHTTP(ctx, m.hub.machineOwner(m.cfg.ID), http.MethodGet, "/api/v1/machines/"+m.cfg.ID+"/codex-dirs", nil, &st); err != nil {
		return nil, fmt.Errorf("read blocked codex dirs: %w", err)
	}
	return st.Blocked, nil
}

func (m *Machine) setBlockedCodexDirs(ctx context.Context, patterns []string) error {
	return m.hub.managerHTTP(ctx, m.hub.machineOwner(m.cfg.ID), http.MethodPut, "/api/v1/machines/"+m.cfg.ID+"/codex-dirs/blocked",
		map[string]any{"blocked": patterns}, nil)
}
