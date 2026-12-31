package classic

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testSIDA = "00000000-0000-4000-8000-00000000000a"
	testSIDB = "00000000-0000-4000-8000-00000000000b"
)

func seedFailedRestore(f *fakeHerdr, home string) {
	ghost := claudeAgent(testSIDA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", filepath.Join(home, "removed")+" (deleted)", "")
	broken := maps.Clone(ghost)
	broken["restore_error"] = "Saved directory is unavailable."
	broken["tokens"] = map[string]string{"persona_tab": testSIDA}
	live := claudeAgent(testSIDB, proto.StatusIdle, "w1:p2", "w1:t1", "w1", home, "")
	f.reply("agent.list", map[string]any{"agents": []any{ghost, live}})
	f.reply("pane.list", map[string]any{"panes": []any{broken, live}})
	f.handle("agent.get", func(p map[string]any) any {
		if p["target"] == "w1:p1" {
			return map[string]any{"agent": ghost}
		}
		return map[string]any{"agent": live}
	})
	f.handle("pane.get", func(p map[string]any) any {
		if p["pane_id"] == "w1:p1" {
			return map[string]any{"pane": broken}
		}
		return map[string]any{"pane": live}
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{ghost, live}, []any{broken, live}))
}

func TestHerdrAgentQueriesCheckPaneRestoreError(t *testing.T) {
	f := newFakeHerdr(t)
	seedFailedRestore(f, t.TempDir())
	h := NewHost(&herdr.Client{Socket: f.sock}, nil)
	ctx := context.Background()

	agents, err := h.Agents(ctx)
	if err != nil || len(agents) != 1 || agents[0].SessionID() != testSIDB {
		t.Fatalf("agent list = %+v, %v", agents, err)
	}
	if a, err := h.Agent(ctx, host.ParsePane("w1:p1")); a != nil || !errors.Is(err, errTerminalFinished) {
		t.Fatalf("broken agent lookup = %+v, %v", a, err)
	}
	if a, err := h.Agent(ctx, host.ParsePane("w1:p2")); err != nil || a == nil || a.SessionID() != testSIDB {
		t.Fatalf("healthy agent lookup = %+v, %v", a, err)
	}
}

func TestHerdrAgentSessionWithoutAgentChecksPaneRestoreError(t *testing.T) {
	f := newFakeHerdr(t)
	ghost := claudeAgent(testSIDA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", t.TempDir(), "")
	delete(ghost, "agent")
	f.reply("agent.get", map[string]any{"agent": ghost})
	broken := maps.Clone(ghost)
	broken["restore_error"] = "Saved directory is unavailable."
	f.reply("pane.get", map[string]any{"pane": broken})
	h := NewHost(&herdr.Client{Socket: f.sock}, nil)
	if a, err := h.Agent(t.Context(), host.ParsePane("w1:p1")); a != nil || !errors.Is(err, errTerminalFinished) {
		t.Fatalf("agent lookup = %+v, %v, want a finished terminal", a, err)
	}
}

func TestHerdrStrictSnapshotFiltersFailedRestorePane(t *testing.T) {
	f := newFakeHerdr(t)
	home := t.TempDir()
	missing := filepath.Join(home, "missing-dir")
	ghost := map[string]any{
		"pane_id":      "wGH:p2",
		"tab_id":       "wGH:t1",
		"workspace_id": "wGH",
		"agent":        "",
		"agent_status": "unknown",
		"agent_session": map[string]any{
			"source": "herdr:claude",
			"agent":  "claude",
			"kind":   "id",
			"value":  testSIDA,
		},
		"name": "task-dead",
		"cwd":  missing,
	}
	broken := maps.Clone(ghost)
	broken["restore_error"] = "Saved directory is unavailable. Restore the directory and restart this session."
	live := claudeAgent(testSIDB, proto.StatusIdle, "wGH:p3", "wGH:t1", "wGH", home, "")
	f.reply("session.snapshot", snapshot(nil, nil, []any{ghost, live}, []any{broken, live}))

	h := NewHost(&herdr.Client{Socket: f.sock}, nil)
	layout, err := h.SnapshotStrictAll(context.Background())
	if err != nil {
		t.Fatalf("SnapshotStrictAll failed with dead restore_error pane: %v", err)
	}
	if len(layout.Agents) != 1 || layout.Agents[0].SessionID() != testSIDB || layout.Agents[0].RestoreFailed {
		t.Fatalf("strict snapshot live agents = %+v, want only healthy %s", layout.Agents, testSIDB)
	}
	if len(layout.Panes) != 2 || !layout.Panes[0].RestoreFailed || layout.Panes[0].PaneID != "wGH:p2" || layout.Panes[1].RestoreFailed {
		t.Fatalf("strict snapshot panes = %+v", layout.Panes)
	}
}

func TestHerdrAgentListChecksIndividualPanesWhenPaneListIsTruncated(t *testing.T) {
	f := newFakeHerdr(t)
	seedFailedRestore(f, t.TempDir())
	f.limitReplies(8192)
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"padding": strings.Repeat("x", 9000)}}})
	h := NewHost(&herdr.Client{Socket: f.sock}, nil)
	agents, err := h.Agents(context.Background())
	if err != nil || len(agents) != 1 || agents[0].SessionID() != testSIDB {
		t.Fatalf("truncated pane list fallback = %+v, %v", agents, err)
	}
}
