package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// writeAssistantTranscript writes the transcript Claude starts with its first turn.
func writeAssistantTranscript(t *testing.T, home, id string) string {
	t.Helper()
	p := filepath.Join(home, ".claude", "projects", "-home-me--persona-assistant", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"type":"user","sessionId":"`+id+`"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRenameHerdrTabIfCurrentRejectsStaleInventory(t *testing.T) {
	n, f, cwd := herdrNode(t)
	ctx := context.Background()
	const tab = "w1:t1"
	setLabel := func(label string) {
		f.reply("session.snapshot", snapshot(nil,
			[]any{map[string]any{"tab_id": tab, "workspace_id": "w1", "label": label, "number": 1}},
			[]any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", tab, "w1", cwd, "CLI title")}, nil))
	}
	setLabel("agent-1")
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatal(err)
	}
	f.reply("tab.rename", map[string]any{})
	params, _ := json.Marshal(map[string]string{"session_id": sidA, "tab_id": tab, "expected_tab_name": "agent-1", "tab_name": "Fix export"})
	if _, err := n.handle(ctx, assistantwire.DeviceSessionRenameTabIfCurrent, params); err != nil {
		t.Fatalf("current name was refused: %v", err)
	}
	setLabel("Owner's new name")
	if _, err := n.handle(ctx, assistantwire.DeviceSessionRenameTabIfCurrent, params); err == nil {
		t.Fatal("stale name was accepted after the owner renamed it")
	}
	count := 0
	for _, request := range f.trace() {
		if strings.Contains(request, "tab.rename") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one tab rename, got %v", f.trace())
	}
}

// TestRenameCodexUsesItsAppServer drives the Codex rename source; the same-session identity rechecks are covered
// through the session.rename entry in integration/sessionops.
func TestRenameCodexUsesItsAppServer(t *testing.T) {
	n, f, _ := effortPane(t)
	title := "  Review  the build "
	if err := n.renameSession(context.Background(), remoteRaw, nil, &title); err != nil {
		t.Fatal(err)
	}
	got := f.sent("thread/name/set")
	st, _ := recordtest.Get(n.state, remoteRaw) // it carries no title, so the rename gives it none
	if len(got) != 1 || got[0]["threadId"] != remoteRaw || got[0]["name"] != "Review the build" || len(got[0]) != 2 || st.InheritedTitle != "" {
		t.Fatalf("rename params %v, inherited title %q", got, st.InheritedTitle)
	}
	f.mu.Lock()
	f.reject = "thread/name/set"
	f.mu.Unlock()
	if err := n.renameSession(context.Background(), remoteRaw, nil, &title); err == nil {
		t.Fatal("a refused rename reported success")
	}
}
