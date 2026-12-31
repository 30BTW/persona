package agy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeRegularAgyTranscript(t *testing.T, rootDir, conv, rel string, modTime time.Time) string {
	t.Helper()
	path := filepath.Join(rootDir, "brain", conv, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"step_index":0,"type":"USER_INPUT","content":"hi"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatalf("chtimes transcript: %v", err)
	}
	return path
}

type mapInfoSink map[string]any

func (s mapInfoSink) Has(k string) bool                                { _, ok := s[k]; return ok }
func (s mapInfoSink) String(k string) string                           { v, _ := s[k].(string); return v }
func (s mapInfoSink) SetString(k, v string)                            { s[k] = v }
func (s mapInfoSink) SetInt(k string, v int)                           { s[k] = v }
func (s mapInfoSink) SetBool(k string, v bool)                         { s[k] = v }
func (s mapInfoSink) SetTime(k string, v time.Time)                    { s[k] = v }
func (s mapInfoSink) SetBreakdown(k string, v *proto.ContextBreakdown) { s[k] = v }
func (s mapInfoSink) Delete(k string)                                  { delete(s, k) }

func testSessionInfoUUID(s string) bool {
	return len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-'
}

func TestApplyUnlistedSessionInfoEnrichesVerifiedHistory(t *testing.T) {
	const (
		conv = "11111111-2222-4333-8444-555555555555"
		sid  = "agy-" + conv
	)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	oldMod := now.Add(-6 * 24 * time.Hour)
	rootDir := t.TempDir()
	wantPath := writeRegularAgyTranscript(t, rootDir, conv, panebind.TranscriptPath, oldMod)

	store := record.New(func(string) bool { return true }, func(string) bool { return true })
	recordtest.Put(store, sid, recordtest.Row{
		Launcher:       "agy",
		Cwd:            "/work/demo",
		StartedAt:      oldMod,
		TaskID:         "task-1",
		WorkspaceID:    "ws-1",
		WorkspaceLabel: "main",
	})
	bd := &proto.ContextBreakdown{Source: proto.ContextBreakdownExact}
	deps := NewUnlistedInfoDeps(
		false, false, true, 30*time.Second,
		func() time.Time { return now },
		testSessionInfoUUID,
		func(string) bool { return false },
		func(string, string) bool { return true },
		nil,
		func(string, string) bool { return false },
		store.Get,
		func(string) panebind.LockState { return panebind.LockMissing },
		nil,
		func(gotRoot, gotConv, gotRel, gotID, stateModel, stateLauncher string) (UnlistedMeta, bool) {
			if gotRoot != rootDir || gotConv != conv || gotRel != panebind.TranscriptPath || gotID != sid {
				t.Fatalf("unexpected ReadMeta args: %q %q %q %q", gotRoot, gotConv, gotRel, gotID)
			}
			return NewUnlistedMeta(oldMod, "/fallback", "Investigate sync", "gemini-3-pro", 2, 3, 1200, 340, true, bd), true
		},
		func(s string) string { return strings.TrimSpace(s) },
		func(string) bool { return false },
		func(string) string { return "auto" },
	)

	info := mapInfoSink{
		"session_id": sid, "agent": "agy", "context_tokens": 0, "output_tokens": 0,
		"compactions": 0, "turns": 0, "usage_unknown": true,
	}
	ApplyUnlistedSessionInfo(deps, sid, conv, rootDir, nil, info)

	if info["transcript_path"] != wantPath {
		t.Fatalf("transcript_path = %v, want %q", info["transcript_path"], wantPath)
	}
	if info["history_unavailable"] != false {
		t.Fatalf("history_unavailable = %v, want false", info["history_unavailable"])
	}
	if got, _ := info["last_activity"].(time.Time); !got.Equal(oldMod) {
		t.Fatalf("last_activity = %v, want %v", info["last_activity"], oldMod)
	}
	if info["cwd"] != "/work/demo" || info["launcher"] != "agy" || info["title"] != "Investigate sync" || info["model"] != "gemini-3-pro" {
		t.Fatalf("unexpected metadata: %v", info)
	}
	if info["task_id"] != "task-1" || info["task_workspace_id"] != "ws-1" || info["workspace_label"] != "main" {
		t.Fatalf("unexpected task metadata: %v", info)
	}
	if info["compactions"] != 2 || info["turns"] != 3 || info["context_tokens"] != 1200 || info["output_tokens"] != 340 {
		t.Fatalf("unexpected usage: %v", info)
	}
	if _, hasUnknown := info["usage_unknown"]; hasUnknown {
		t.Fatalf("expected usage_unknown cleared when transcript has usage: %v", info)
	}
	if info["context_breakdown"] != bd {
		t.Fatalf("context_breakdown = %v, want %v", info["context_breakdown"], bd)
	}
	if _, hasStatus := info["status"]; hasStatus {
		t.Fatalf("node unlisted info must not set status: %v", info)
	}
	if _, hasCaps := info["capabilities"]; hasCaps {
		t.Fatalf("node unlisted info must not set capabilities: %v", info)
	}
}

func TestApplyUnlistedSessionInfoVetoesLiveUnverifiedAndSymlink(t *testing.T) {
	const (
		conv = "22222222-3333-4444-8555-666666666666"
		sid  = "agy-" + conv
	)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	oldMod := now.Add(-6 * 24 * time.Hour)
	rootDir := t.TempDir()
	writeRegularAgyTranscript(t, rootDir, conv, panebind.TranscriptPath, oldMod)

	baseMeta := func(string, string, string, string, string, string) (UnlistedMeta, bool) {
		return NewUnlistedMeta(oldMod, "/work/demo", "Hello", "gemini-3-pro", 0, 1, 100, 20, true, nil), true
	}

	assertVetoed := func(t *testing.T, name string, deps UnlistedInfoDeps, summary *proto.SwarmSummary, dir string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			info := mapInfoSink{"session_id": sid, "agent": "agy", "usage_unknown": true}
			ApplyUnlistedSessionInfo(deps, sid, conv, dir, summary, info)
			if _, ok := info["transcript_path"]; ok {
				t.Fatalf("unexpected transcript_path: %v", info)
			}
			if _, ok := info["history_unavailable"]; ok {
				t.Fatalf("unexpected history_unavailable: %v", info)
			}
		})
	}

	makeDeps := func(scoped, hasDir, listed, active bool, st *record.Store, lock panebind.LockState) UnlistedInfoDeps {
		var getState func(string) (record.View, bool)
		if st != nil {
			getState = st.Get
		}
		return NewUnlistedInfoDeps(
			scoped, hasDir, listed, 30*time.Second,
			func() time.Time { return now },
			testSessionInfoUUID, nil, nil, nil,
			func(string, string) bool { return active },
			getState,
			func(string) panebind.LockState { return lock },
			nil, baseMeta, nil, nil, nil,
		)
	}

	assertVetoed(t, "runtime not yet listed", makeDeps(false, false, false, false, nil, panebind.LockMissing), nil, rootDir)
	assertVetoed(t, "session active", makeDeps(false, false, true, true, nil, panebind.LockMissing), nil, rootDir)
	assertVetoed(t, "session scoped without data dir", makeDeps(true, false, true, false, nil, panebind.LockMissing), nil, rootDir)
	assertVetoed(t, "lock held", makeDeps(false, false, true, false, nil, panebind.LockHeld), nil, rootDir)
	assertVetoed(t, "lock unknown", makeDeps(false, false, true, false, nil, panebind.LockUnknown), nil, rootDir)
	assertVetoed(t, "working swarm", makeDeps(false, false, true, false, nil, panebind.LockMissing), &proto.SwarmSummary{WorkingCount: 1}, rootDir)

	awaitingStore := record.New(func(string) bool { return true }, func(string) bool { return true })
	recordtest.Put(awaitingStore, sid, recordtest.Row{Launcher: "agy", AwaitingFirstMessage: true})
	assertVetoed(t, "awaiting first message", makeDeps(false, false, true, false, awaitingStore, panebind.LockMissing), nil, rootDir)

	recentStore := record.New(func(string) bool { return true }, func(string) bool { return true })
	recordtest.Put(recentStore, sid, recordtest.Row{Launcher: "agy", StartedAt: now.Add(-5 * time.Second)})
	assertVetoed(t, "started within startWait", makeDeps(false, false, true, false, recentStore, panebind.LockMissing), nil, rootDir)

	symlinkRoot := t.TempDir()
	outside := filepath.Join(symlinkRoot, "outside.jsonl")
	if err := os.WriteFile(outside, []byte(`{"step_index":0}`+"\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	linkPath := filepath.Join(symlinkRoot, "brain", conv, filepath.FromSlash(panebind.TranscriptPath))
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatalf("mkdir symlink dir: %v", err)
	}
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	assertVetoed(t, "symlink transcript rejected", makeDeps(false, false, true, false, nil, panebind.LockMissing), nil, symlinkRoot)
}

func TestApplyUnlistedSubagentSessionInfo(t *testing.T) {
	const (
		parentConv = "44444444-5555-4666-8777-888888888888"
		subConv    = "55555555-6666-4777-8888-999999999999"
		parentSID  = "agy-" + parentConv
		subSID     = parentSID + "@" + subConv
	)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	oldMod := now.Add(-2 * time.Hour)
	rootDir := t.TempDir()
	wantSubPath := writeRegularAgyTranscript(t, rootDir, subConv, panebind.TranscriptPath, oldMod)

	deps := NewUnlistedInfoDeps(
		false, false, true, 30*time.Second,
		func() time.Time { return now },
		testSessionInfoUUID, nil, nil, nil,
		func(string, string) bool { return false },
		nil,
		func(string) panebind.LockState { return panebind.LockMissing },
		nil,
		func(string, string, string, string, string, string) (UnlistedMeta, bool) {
			return NewUnlistedMeta(oldMod, "", "Check logs", "gemini-3-flash", 1, 2, 400, 120, true, nil), true
		},
		func(s string) string { return s },
		nil, nil,
	)

	info := mapInfoSink{"session_id": subSID, "agent": "agy", "is_subagent": true, "parent_session_id": parentSID}
	ApplyUnlistedSubagentSessionInfo(deps, deps, false, subSID, parentSID, parentConv, rootDir, subConv, rootDir, info)
	if info["transcript_path"] != wantSubPath || info["history_unavailable"] != false || info["title"] != "Check logs" {
		t.Fatalf("expected offline subagent enrichment, got %v", info)
	}
	if info["model"] != "gemini-3-flash" || info["turns"] != 2 || info["context_tokens"] != 400 || info["output_tokens"] != 120 {
		t.Fatalf("unexpected subagent usage: %v", info)
	}

	infoLive := mapInfoSink{"session_id": subSID, "agent": "agy", "is_subagent": true, "parent_session_id": parentSID}
	ApplyUnlistedSubagentSessionInfo(deps, deps, true, subSID, parentSID, parentConv, rootDir, subConv, rootDir, infoLive)
	if _, ok := infoLive["transcript_path"]; ok {
		t.Fatalf("live parent must not emit transcript_path: %v", infoLive)
	}
	if _, ok := infoLive["history_unavailable"]; ok {
		t.Fatalf("live parent must not emit history_unavailable: %v", infoLive)
	}
	if infoLive["model"] != "gemini-3-flash" || infoLive["turns"] != 2 {
		t.Fatalf("live parent subagent should still keep usage/model: %v", infoLive)
	}
}
