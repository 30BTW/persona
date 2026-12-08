package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Blocked Codex home directories per machine (#24650): parallel to devices/claudedirs.go for hub-owned
// codex_inventory/<machine>. Patterns stored under codex_dirs_blocked/<machine> in hub_settings keep matching
// ephemeral CODEX_HOME directories out of discovery, hooks, SQLite scans, codex_inventory persistence and session
// lists. The machine's default ~/.codex / legacy_home is never blocked.

func codexDirsBlockedKey(machine string) string { return "codex_dirs_blocked/" + machine }

var errBadCodexDirPattern = errors.New("bad pattern")

func (m *Machine) nodeHome() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Home
}

func (m *Machine) readBlockedCodexDirs(ctx context.Context) ([]string, error) {
	if m.hub.store == nil {
		return nil, nil
	}
	var out []string
	_, err := m.hub.store.Setting(ctx, codexDirsBlockedKey(m.cfg.ID), &out)
	return proto.CleanCodexDirPatterns(out), err
}

func (m *Machine) blockedCodexDirs(ctx context.Context) []string {
	out, _ := m.readBlockedCodexDirs(ctx)
	return out
}

// blockedCodexDirsParam is node.configure's codex_dirs_blocked: always a JSON array ([] when empty, never null),
// so lifting the last pattern clears the blocklist on the node.
func (m *Machine) blockedCodexDirsParam(ctx context.Context) []string {
	if out := m.blockedCodexDirs(ctx); out != nil {
		return out
	}
	return []string{}
}

func codexPathIsDefault(dir, legacyHome, nodeHome string) bool {
	if dir == "" {
		return false
	}
	clean := filepath.Clean(proto.ExpandHome(dir, nodeHome))
	if legacyHome != "" && clean == filepath.Clean(proto.ExpandHome(legacyHome, nodeHome)) {
		return true
	}
	if nodeHome != "" && clean == filepath.Clean(filepath.Join(nodeHome, ".codex")) {
		return true
	}
	return clean == filepath.Clean("~/.codex")
}

func pruneCodexConfigForBlocked(cfg proto.CodexConfig, nodeHome string, blocked []string) proto.CodexConfig {
	if len(blocked) == 0 {
		return cfg
	}
	isBlocked := func(dir string) bool {
		if dir == "" || codexPathIsDefault(dir, cfg.LegacyHome, nodeHome) {
			return false
		}
		return proto.CodexDirBlocked(dir, nodeHome, blocked)
	}
	if len(cfg.Homes) > 0 {
		cfg.Homes = slices.DeleteFunc(slices.Clone(cfg.Homes), isBlocked)
	}
	if len(cfg.Servers) > 0 {
		prunedServers := map[string]bool{}
		cfg.Servers = slices.DeleteFunc(slices.Clone(cfg.Servers), func(s proto.CodexServer) bool {
			if isBlocked(s.Home) {
				prunedServers[s.ID] = true
				return true
			}
			return false
		})
		if len(prunedServers) > 0 && len(cfg.Joined) > 0 {
			joined := make(map[string]string, len(cfg.Joined))
			for sid, inst := range cfg.Joined {
				if !prunedServers[inst] {
					joined[sid] = inst
				}
			}
			cfg.Joined = joined
		}
	}
	return cfg
}

// setBlockedCodexDirs persists the machine's blocked Codex directory patterns, prunes matching homes and servers
// from codex_inventory/<machine>, and pushes the update to the online node immediately.
func (m *Machine) setBlockedCodexDirs(ctx context.Context, patterns []string) error {
	if m.hub.store == nil {
		return errors.New("no database")
	}
	patterns = proto.CleanCodexDirPatterns(patterns)
	for _, p := range patterns {
		if !proto.ValidCodexDirPattern(p) {
			return fmt.Errorf("%w %q: a path or glob starting with /, ~/ or *", errBadCodexDirPattern, p)
		}
	}
	if err := m.storeBlockedCodexDirs(ctx, patterns); err != nil {
		return err
	}
	m.hub.logf("[%s] blocked codex dirs: %v", m.cfg.ID, patterns)
	m.reconfigureCodexDirs(ctx)
	return nil
}

// storeBlockedCodexDirs writes codex_dirs_blocked/<machine> and prunes blocked homes/servers from
// codex_inventory/<machine> under the machine's codexSaveEntry lock so a concurrent codex.inventory flush
// cannot overwrite the pruned inventory.
func (m *Machine) storeBlockedCodexDirs(ctx context.Context, patterns []string) error {
	h := m.hub
	e := h.codexSaveEntryOf(m.cfg.ID)
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := h.store.PutSetting(ctx, codexDirsBlockedKey(m.cfg.ID), patterns); err != nil {
		return err
	}
	home := m.nodeHome()

	// Prune any queued-but-unflushed inventory update in memory as well.
	h.codexPendingMu.Lock()
	if e.pending {
		e.cfg = pruneCodexConfigForBlocked(e.cfg, home, patterns)
	}
	h.codexPendingMu.Unlock()

	var stored proto.CodexConfig
	ok, err := h.store.Setting(ctx, codexInventoryKey(m.cfg.ID), &stored)
	if err != nil {
		h.logf("[%s] blocked codex dirs: read inventory for prune: %v", m.cfg.ID, err)
		return nil
	}
	if !ok {
		return nil
	}
	pruned := pruneCodexConfigForBlocked(stored, home, patterns)
	if slices.Equal(stored.Homes, pruned.Homes) && len(stored.Servers) == len(pruned.Servers) && len(stored.Joined) == len(pruned.Joined) {
		return nil
	}
	return h.store.PutSetting(ctx, codexInventoryKey(m.cfg.ID), pruned)
}

func (m *Machine) reconfigureCodexDirs(ctx context.Context) {
	m.mu.Lock()
	online := m.connected || m.peer != nil
	m.mu.Unlock()
	if !online {
		return
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := m.call(callCtx, "node.configure", map[string]any{
		"codex_dirs_blocked": m.blockedCodexDirsParam(callCtx),
		"codex":              m.codexConfig(callCtx),
	}, nil); err != nil {
		m.hub.logf("[%s] configure codex dirs: %v", m.cfg.ID, err)
	}
}

// codexDirsState is what GET /api/v1/machines/{mid}/codex-dirs answers: the machine's Codex home directories
// (blocked ones marked) and the blocked patterns.
type codexDirsState struct {
	Dirs    []proto.CodexDir `json:"dirs"`
	Blocked []string         `json:"blocked"`
	Home    string           `json:"home,omitempty"`
	Live    bool             `json:"live"`
}

func (m *Machine) codexDirsState(ctx context.Context) codexDirsState {
	blocked, home := m.blockedCodexDirs(ctx), m.nodeHome()
	blockedJSON := blocked
	if blockedJSON == nil {
		blockedJSON = []string{}
	}
	st := codexDirsState{Blocked: blockedJSON, Home: home, Dirs: []proto.CodexDir{}}
	var res struct {
		Dirs []proto.CodexDir `json:"dirs"`
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := m.call(cctx, "codex.dirs.list", map[string]any{}, &res); err == nil && res.Dirs != nil {
		st.Dirs, st.Live = res.Dirs, true
	}
	has := func(d string) bool {
		clean := filepath.Clean(proto.ExpandHome(d, home))
		return slices.ContainsFunc(st.Dirs, func(c proto.CodexDir) bool {
			return c.Path == d || filepath.Clean(proto.ExpandHome(c.Path, home)) == clean
		})
	}
	var stored proto.CodexConfig
	if m.hub.store != nil {
		_, _ = m.hub.store.Setting(ctx, codexInventoryKey(m.cfg.ID), &stored)
	}
	add := func(d, source string, isDef bool) {
		if d != "" && !has(d) {
			st.Dirs = append(st.Dirs, proto.CodexDir{
				Path:    d,
				Default: isDef,
				Source:  source,
				Blocked: !isDef && proto.CodexDirBlocked(d, home, blocked),
			})
		}
	}
	if !st.Live && stored.LegacyHome != "" {
		add(stored.LegacyHome, "default", true)
	}
	for _, d := range m.cfg.CodexHomes {
		add(d, "config", codexPathIsDefault(d, stored.LegacyHome, home))
	}
	if !st.Live {
		for _, d := range stored.Homes {
			add(d, "found", codexPathIsDefault(d, stored.LegacyHome, home))
		}
	}
	for i := range st.Dirs {
		d := &st.Dirs[i]
		if slices.ContainsFunc(m.cfg.CodexHomes, func(ch string) bool {
			return ch == d.Path || filepath.Clean(proto.ExpandHome(ch, home)) == filepath.Clean(proto.ExpandHome(d.Path, home))
		}) && !d.Default {
			d.Source = "config"
		}
		if d.Default || codexPathIsDefault(d.Path, stored.LegacyHome, home) {
			d.Default, d.Blocked, d.BlockedBy = true, false, ""
			continue
		}
		d.BlockedBy = proto.CodexDirBlockedBy(d.Path, home, blocked)
		d.Blocked = d.BlockedBy != "" || (st.Live && d.Blocked)
	}
	return st
}

func (h *Hub) codexDirsRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/machines/{mid}/codex-dirs", h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		if principalOf(r.Context()).Role != roleFull {
			writeErr(w, http.StatusForbidden, errors.New("reading a computer's Codex directories requires a full device"))
			return
		}
		writeJSON(w, m.codexDirsState(r.Context()))
	}))
	api.HandleFunc("PUT /api/v1/machines/{mid}/codex-dirs/blocked", h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		if principalOf(r.Context()).Role != roleFull {
			writeErr(w, http.StatusForbidden, errors.New("changing blocked Codex directories requires a full device"))
			return
		}
		var in struct {
			Blocked []string `json:"blocked"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("bad body: %w", err))
			return
		}
		if err := m.setBlockedCodexDirs(r.Context(), in.Blocked); err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, errBadCodexDirPattern) {
				code = http.StatusBadRequest
			}
			writeErr(w, code, err)
			return
		}
		writeJSON(w, m.codexDirsState(r.Context()))
	}))
}
