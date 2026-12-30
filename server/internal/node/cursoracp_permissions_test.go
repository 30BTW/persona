//go:build !node_shard || node_cursoracp

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestCursorProbeWireConnectsNodeInboxPolicy verifies that cursor_probe_wire.go wires the
// read-only path and command probes to the node inbox policy without importing node in cursor.
func TestCursorProbeWireConnectsNodeInboxPolicy(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(workDir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !cursor.PathAllowedProbe(home, filepath.Join(workDir, "pkg", "main.go"), workDir, false) {
		t.Fatal("PathAllowedProbe rejected normal workspace path")
	}
	if !cursor.LocalBashProbe(home, "git status --short", workDir, workDir) {
		t.Fatal("LocalBashProbe rejected read-only git status")
	}
	if cursor.LocalBashProbe(home, "rm -rf pkg", workDir, workDir) {
		t.Fatal("LocalBashProbe allowed mutating bash command")
	}
	if !cursor.LocalCommandProbe(home, "pwd", nil, workDir, false) {
		t.Fatal("LocalCommandProbe rejected read-only pwd")
	}
	if cursor.LocalCommandProbe(home, "rm", []string{"-rf", "pkg"}, workDir, false) {
		t.Fatal("LocalCommandProbe allowed mutating rm")
	}
}

// TestCursorDefaultPermissionModeConfigurePreservesClaudeDirs verifies that a partial
// node.configure update for cursor_default_permission_mode sets the default mode on the node
// without wiping knownClaudeDirs. Bridge-level persistence and resume preservation live in
// agentexec/cursor/cursoracp_permissions_test.go.
func TestCursorDefaultPermissionModeConfigurePreservesClaudeDirs(t *testing.T) {
	n, _ := testNode(t)
	keep := filepath.Join(t.TempDir(), "keep")
	if err := os.MkdirAll(keep, 0o755); err != nil {
		t.Fatal(err)
	}
	testSetKnown(n, []string{keep}, nil)
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_default_permission_mode": proto.ModeBypass}); err != nil {
		t.Fatalf("node.configure: %v", err)
	}

	gotKnown := n.claudeDirsOwner().ConfigDirs()

	if !slices.Contains(gotKnown, keep) {
		t.Fatalf("knownClaudeDirs wiped on partial node.configure: got %v, want %q", gotKnown, keep)
	}
	if got := n.cursorDefaultPermissionMode(); got != proto.ModeBypass {
		t.Fatalf("cursorDefaultPermissionMode = %q, want %q", got, proto.ModeBypass)
	}
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_default_permission_mode": "acceptEdits"}); err != nil {
		t.Fatalf("node.configure acceptEdits: %v", err)
	}
	if got := n.cursorDefaultPermissionMode(); got != "acceptEdits" {
		t.Fatalf("cursorDefaultPermissionMode after update = %q, want acceptEdits", got)
	}
}

// TestCursorACPRealLivePermissionsReadOnlyAndAlwaysAllow exercises the real `cursor-agent acp`
// binary end-to-end through Persona's Node + cursorACPBridge to verify:
//  1. A multi-tool read-only task in default mode pops 0 user cards (down from 3 before fix).
//  2. Clicking "Always allow" once on a non-read-only Bash command auto-approves a different
//     Bash command in the same session without mutating ~/.cursor/cli-config.json permissions.
func TestCursorACPRealLivePermissionsReadOnlyAndAlwaysAllow(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") == "" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run live cursor-agent acp permission verification")
	}
	realHome := userHome()
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(realHome, ".cursor"))
	home := t.TempDir()
	if cursor.FindAgentExecutable() == "" {
		t.Skip("cursor-agent not installed")
	}
	cliConfigPath := filepath.Join(realHome, ".cursor", "cli-config.json")
	beforeCfg, err := os.ReadFile(cliConfigPath)
	if err != nil {
		t.Fatalf("read cli-config.json: %v", err)
	}
	var beforeMap map[string]json.RawMessage
	if err := json.Unmarshal(beforeCfg, &beforeMap); err != nil {
		t.Fatalf("parse before cli-config.json: %v", err)
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	var cardMu sync.Mutex
	remembered := map[string]bool{}
	userCards := []proto.Interaction{}
	autoAllowed := 0

	n, _, _, _ := setupCursorACPTestNode(t, home, func(ix proto.Interaction) proto.Resolution {
		cardMu.Lock()
		defer cardMu.Unlock()
		if ix.Kind == proto.IxPermission {
			for _, k := range ix.AlwaysKeys {
				if remembered[k] {
					autoAllowed++
					yes := true
					return proto.Resolution{Allow: &yes, Remembered: true}
				}
			}
			userCards = append(userCards, ix)
			for _, k := range ix.AlwaysKeys {
				remembered[k] = true
			}
			yes := true
			return proto.Resolution{Allow: &yes, Always: true}
		}
		return proto.Resolution{Dismiss: true}
	})

	liveCall := func(method string, params any) (json.RawMessage, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		out, err := n.handle(ctx, method, raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}

	// Phase 1: Simple read-only task in default mode (same task that popped 3 cards before fix).
	rawStart, err := liveCall("session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"model":           "composer-2.5-fast",
		"permission_mode": "default",
		"prompt": "Do these read-only checks and end your reply with READONLY_DONE:\n" +
			"1. Read the first 10 lines of README.md and AGENTS.md\n" +
			"2. Find files matching *cursoracp* in server/internal/node\n" +
			"3. Search for handleACPPermission in server/internal/node\n" +
			"4. Run these read-only shell commands separately: `git status --short`, `git log -n 2 --oneline`, `git branch --show-current`, `ls server/internal/node/cursoracp*`\n" +
			"Do not modify any files.",
	})
	if err != nil {
		t.Fatalf("live session.start: %v", err)
	}
	var startRes struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(rawStart, &startRes); err != nil || startRes.Session.SessionID == "" {
		t.Fatalf("bad start response: %s (%v)", string(rawStart), err)
	}
	sid := startRes.Session.SessionID
	if uuid, ok := cursor.ECursorACPUUIDFromID(sid); ok {
		t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid)) })
	}

	waitDoneFor := func(targetSID, marker string) {
		pollCursorACPCondition(t, 90*time.Second, 400*time.Millisecond, func() bool {
			raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": targetSID, "limit": 100})
			if err != nil {
				return false
			}
			var page struct {
				Items []proto.Item `json:"items"`
			}
			if json.Unmarshal(raw, &page) != nil {
				return false
			}
			found := false
			for _, it := range page.Items {
				if it.Role != "user" && strings.Contains(it.Text, marker) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
			listRaw, _ := nodeCall(t, n, "sessions.list", map[string]any{})
			return !strings.Contains(string(listRaw), `"status":"working"`) && !strings.Contains(string(listRaw), `"status":"blocked"`)
		})
	}
	waitDone := func(marker string) { waitDoneFor(sid, marker) }

	waitDone("READONLY_DONE")
	cardMu.Lock()
	readOnlyCards := len(userCards)
	cardMu.Unlock()
	t.Logf("Phase 1 (read-only task in default mode): userCards=%d", readOnlyCards)
	if readOnlyCards != 0 {
		t.Fatalf("read-only task popped %d user cards, want 0 (cards=%+v)", readOnlyCards, userCards)
	}

	// Phase 2: Two DIFFERENT non-read-only Bash commands; first pops 1 card (Always -> tool:Bash),
	// second is auto-approved by hub AlwaysKeys (0 new cards).
	if _, err := liveCall("session.send", map[string]any{
		"session_id": sid,
		"text":       `Run the shell command: python3 -c "print('FIRST_' + 'LIVE_91')" and include its stdout in your reply.`,
	}); err != nil {
		t.Fatalf("phase 2a send: %v", err)
	}
	waitDone("FIRST_LIVE_91")
	cardMu.Lock()
	cardsAfterFirst := len(userCards)
	firstKeys := []string(nil)
	firstLabel := ""
	if len(userCards) > 0 {
		firstKeys = slices.Clone(userCards[0].AlwaysKeys)
		firstLabel = userCards[0].AlwaysLabel
	}
	cardMu.Unlock()
	t.Logf("Phase 2a (first non-readonly bash): userCards=%d keys=%v label=%q", cardsAfterFirst, firstKeys, firstLabel)
	if cardsAfterFirst != 1 || !slices.Equal(firstKeys, []string{"tool:Bash"}) || firstLabel == "" {
		t.Fatalf("Phase 2a: userCards=%d keys=%v label=%q, want 1 / [tool:Bash] / non-empty label", cardsAfterFirst, firstKeys, firstLabel)
	}

	if _, err := liveCall("session.send", map[string]any{
		"session_id": sid,
		"text":       `Now run a DIFFERENT shell command: python3 -c "print('SECOND_' + 'LIVE_92')" and include its stdout in your reply.`,
	}); err != nil {
		t.Fatalf("phase 2b send: %v", err)
	}
	waitDone("SECOND_LIVE_92")
	cardMu.Lock()
	cardsAfterSecond := len(userCards)
	auto2 := autoAllowed
	cardMu.Unlock()
	t.Logf("Phase 2b (different bash after Always): userCards=%d autoAllowed=%d", cardsAfterSecond, auto2)
	if cardsAfterSecond != 1 || auto2 < 1 {
		t.Fatalf("Phase 2b: userCards=%d autoAllowed=%d, want 1 / >=1", cardsAfterSecond, auto2)
	}

	// Verify live session.items has complete commands on every Bash tool_use (zero "Bash {}").
	itemsRaw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": sid, "limit": 200})
	if err != nil {
		t.Fatalf("live session.items: %v", err)
	}
	var livePage struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(itemsRaw, &livePage); err != nil {
		t.Fatalf("unmarshal live items: %v", err)
	}
	bashCount := 0
	for _, it := range livePage.Items {
		if it.Kind != "tool_use" || !strings.EqualFold(it.ToolName, "Bash") {
			continue
		}
		bashCount++
		var in struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(it.ToolInput, &in); err != nil || strings.TrimSpace(in.Command) == "" {
			t.Fatalf("live Bash tool_use seq=%d id=%s has empty/invalid tool_input: %s", it.Seq, it.ID, string(it.ToolInput))
		}
	}
	if bashCount < 2 {
		t.Fatalf("expected >=2 Bash tool_use items in live session.items, got %d", bashCount)
	}

	// Phase 3: Brand-new session WITHOUT permission_mode defaults to bypassPermissions,
	// runs a non-read-only command with 0 user cards (underlying allow-once only, no cli-config.json edit).
	cardMu.Lock()
	cardsBeforeBypass := len(userCards)
	cardMu.Unlock()
	rawBypassStart, err := liveCall("session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "composer-2.5-fast",
		"prompt":   `Run the shell command: python3 -c "print('BYPASS_' + 'LIVE_93')" and include its stdout in your reply.`,
	})
	if err != nil {
		t.Fatalf("live bypass session.start: %v", err)
	}
	var bypassStartRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rawBypassStart, &bypassStartRes); err != nil || bypassStartRes.Session.SessionID == "" {
		t.Fatalf("bad bypass start response: %s (%v)", string(rawBypassStart), err)
	}
	bypassSID := bypassStartRes.Session.SessionID
	if uuid, ok := cursor.ECursorACPUUIDFromID(bypassSID); ok {
		t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid)) })
	}
	if bypassStartRes.Session.PermissionMode != proto.ModeBypass {
		t.Fatalf("Phase 3 default permission_mode = %q, want %q", bypassStartRes.Session.PermissionMode, proto.ModeBypass)
	}
	waitDoneFor(bypassSID, "BYPASS_LIVE_93")
	cardMu.Lock()
	cardsAfterBypass := len(userCards)
	cardMu.Unlock()
	t.Logf("Phase 3 (default bypassPermissions): mode=%q newUserCards=%d", bypassStartRes.Session.PermissionMode, cardsAfterBypass-cardsBeforeBypass)
	if cardsAfterBypass != cardsBeforeBypass {
		t.Fatalf("Phase 3 bypassPermissions raised %d user cards, want 0", cardsAfterBypass-cardsBeforeBypass)
	}

	// Phase 4: Resuming the existing "default" session without permission_mode preserves "default"
	// even though the launcher's default permission mode is bypassPermissions.
	rawResume, err := liveCall("session.start", map[string]any{
		"cwd":               workDir,
		"launcher":          "cursor",
		"resume_session_id": sid,
	})
	if err != nil {
		t.Fatalf("live resume session.start: %v", err)
	}
	var resumeRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rawResume, &resumeRes); err != nil {
		t.Fatalf("bad resume response: %s (%v)", string(rawResume), err)
	}
	t.Logf("Phase 4 (resume existing default session): session=%s mode=%q", resumeRes.Session.SessionID, resumeRes.Session.PermissionMode)
	if resumeRes.Session.SessionID != sid || resumeRes.Session.PermissionMode != proto.ModeDefault {
		t.Fatalf("Phase 4 resume = (%q, %q), want (%q, %q)", resumeRes.Session.SessionID, resumeRes.Session.PermissionMode, sid, proto.ModeDefault)
	}

	// Verify ~/.cursor/cli-config.json permissions remained untouched.
	afterCfg, err := os.ReadFile(cliConfigPath)
	if err != nil {
		t.Fatalf("read after cli-config.json: %v", err)
	}
	var afterMap map[string]json.RawMessage
	if err := json.Unmarshal(afterCfg, &afterMap); err != nil {
		t.Fatalf("parse after cli-config.json: %v", err)
	}
	if string(beforeMap["permissions"]) != string(afterMap["permissions"]) {
		t.Fatalf("cli-config.json permissions mutated! before=%s after=%s", string(beforeMap["permissions"]), string(afterMap["permissions"]))
	}
}
