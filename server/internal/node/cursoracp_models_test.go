//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func findSessionRow(t *testing.T, n *Node, sid string) map[string]any {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var res struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal sessions.list: %v", err)
	}
	for _, row := range res.Sessions {
		if row["session_id"] == sid {
			return row
		}
	}
	t.Fatalf("session %q not found in sessions.list (%d rows)", sid, len(res.Sessions))
	return nil
}

// TestCursorACPNodeStateCatalogFoldingAndLegacyModelRecovery verifies the Node-layer
// integration around Cursor ACP models:
//  1. session.start and session.modes sync canonical model & effort into n.state.
//  2. session.start(resume) folds (model, effort) through cursorPaneStartModel / launcherModelsCache.
//  3. A legacy disk session without .persona-acp-state.json recovers its model & effort from n.state.
//
// Pure bridge model/effort/context-1m/multi-subprocess tests live in agentexec/cursor/cursoracp_models_test.go.
func TestCursorACPNodeStateCatalogFoldingAndLegacyModelRecovery(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	uuid := "32345678-1234-4321-8123-1234567890ab"
	useFakeCursorACP(t, cursorHome, "parameterized", uuid, traceFile)
	t.Cleanup(cursor.ESetCursorACPExternalOpen(func(string, int) (int, bool) { return 0, false }))

	n, rh, _, _ := setupCursorACPTestNode(t, home, nil)
	workDir := t.TempDir()

	// 1. Start records canonical model & effort in n.state; effort-only session.modes updates n.state too.
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "gemini-4-neon",
		"effort":   "high",
		"prompt":   "turn 1",
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var startRes struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)

	if st, ok := recordtest.Get(n.state, sid); !ok || st.Model != "gemini-4-neon-high" || st.ModelEffort != "high" {
		t.Fatalf("node state after start = (%+v, ok=%v), want Model=gemini-4-neon-high Effort=high", st, ok)
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"effort":     "low",
	}); err != nil {
		t.Fatalf("session.modes effort=low: %v", err)
	}
	if st, ok := recordtest.Get(n.state, sid); !ok || st.Model != "gemini-4-neon-low" || st.ModelEffort != "low" {
		t.Fatalf("node state after effort=low = (%+v, ok=%v), want Model=gemini-4-neon-low Effort=low", st, ok)
	}

	// 2. Close subprocess, then resume with folded (model="gemini-4-neon", effort="low") resolved via launcherModelsCache.
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close: %v", err)
	}
	waitCursorACPSessionClosed(t, n, sid)

	cacheKey := n.home + "\x00" + cursorAgent + "\x00" + cursorAgent + "\x00" + n.catalogFingerprint(cursorAgent)
	launcherModelsCache.Lock()
	launcherModelsCache.got[cacheKey] = proto.LauncherModels{
		Agent:      cursorAgent,
		EffortRule: proto.EffortRuleListed,
		Models: []proto.AgentModel{
			{
				ID: "gemini-4-neon",
				EffortModels: map[string]string{
					"low":    "gemini-4-neon-low",
					"medium": "gemini-4-neon-medium",
					"high":   "gemini-4-neon-high",
					"xhigh":  "gemini-4-neon-xhigh",
				},
				DefaultEffort: "high",
			},
		},
	}
	launcherModelsCache.Unlock()
	t.Cleanup(func() {
		launcherModelsCache.Lock()
		delete(launcherModelsCache.got, cacheKey)
		launcherModelsCache.Unlock()
	})
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"resume":   sid,
		"model":    "gemini-4-neon",
		"effort":   "low",
		"prompt":   "turn 2 resumed with catalog fold",
	}); err != nil {
		t.Fatalf("session.start resume: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 2)

	var spawnFlags []string
	for _, e := range readCursorACPTrace(t, traceFile) {
		if e["event"] == "spawn" {
			f, _ := e["model_flag"].(string)
			spawnFlags = append(spawnFlags, f)
		}
	}
	if len(spawnFlags) < 2 || spawnFlags[1] != "gemini-4-neon-low" {
		t.Fatalf("resume spawn model_flag = %v, want gemini-4-neon-low", spawnFlags)
	}

	// 3. Legacy session with NO .persona-acp-state.json on disk recovers model & effort from n.state.
	legacyUUID := "42345678-1234-4321-8123-1234567890ab"
	legacySID := cursor.IDPrefix + legacyUUID
	legacyDir := filepath.Join(cursorHome, "acp-sessions", legacyUUID)
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	metaRaw, _ := json.Marshal(cursor.ECursorACPMeta{SchemaVersion: 1, Cwd: workDir, Title: "Legacy Cursor Session"})
	if err := os.WriteFile(filepath.Join(legacyDir, "meta.json"), metaRaw, 0o600); err != nil {
		t.Fatalf("write legacy meta: %v", err)
	}
	storeRaw, _ := json.Marshal(fakeACPState{UUID: legacyUUID, Cwd: workDir, Model: "auto-smart", Mode: "agent"})
	if err := os.WriteFile(filepath.Join(legacyDir, "store.db"), storeRaw, 0o600); err != nil {
		t.Fatalf("write legacy store.db: %v", err)
	}
	recordtest.Put(n.state, legacySID, recordtest.Row{
		Launcher:    "cursor",
		Cwd:         workDir,
		Model:       "gemini-4-neon-high",
		ModelEffort: "high",
	})
	rh.cursorACP().mu.Lock()
	bridge := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if bridge == nil {
		t.Fatal("cursorACPBridge not active")
	}
	bridge.RefreshForTest(true)
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": legacySID, "text": "hello legacy"}); err != nil {
		t.Fatalf("session.send legacy: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 3)

	row := findSessionRow(t, n, legacySID)
	if row["model"] != "gemini-4-neon-high" || row["effort"] != "high" {
		t.Fatalf("legacy session after send = (model=%v, effort=%v), want (gemini-4-neon-high, high)", row["model"], row["effort"])
	}
}
