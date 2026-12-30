package codexapptest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func WriteFinishedRollout(t *testing.T, codexHome, threadID, cwd string, age time.Duration, extraLines ...string) string {
	t.Helper()
	at := time.Now().Add(-age).UTC()
	dir := filepath.Join(codexHome, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{
		"timestamp": at.Add(-2 * time.Minute).Format(time.RFC3339Nano),
		"type":      "session_meta",
		"payload": map[string]any{
			"id":            threadID,
			"cwd":           cwd,
			"originator":    "Codex Desktop",
			"source":        "vscode",
			"thread_source": "user",
		},
	})
	userMsg, _ := json.Marshal(map[string]any{
		"timestamp": at.Add(-90 * time.Second).Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload": map[string]any{
			"type": "item_completed",
			"item": map[string]any{
				"type":    "UserMessage",
				"id":      "u1",
				"content": []any{map[string]any{"type": "text", "text": "Open a draft MR for the sync fix."}},
			},
		},
	})
	assistantMsg, _ := json.Marshal(map[string]any{
		"timestamp": at.Add(-30 * time.Second).Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload": map[string]any{
			"type": "item_completed",
			"item": map[string]any{
				"type":    "AgentMessage",
				"id":      "a1",
				"phase":   "final_answer",
				"content": []any{map[string]any{"type": "text", "text": "Draft MR is ready for follow-up."}},
			},
		},
	})
	lines := []string{
		string(meta),
		`{"timestamp":"` + at.Add(-95*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started"}}`,
		string(userMsg),
		string(assistantMsg),
	}
	if len(extraLines) == 0 {
		lines = append(lines, `{"timestamp":"`+at.Format(time.RFC3339Nano)+`","type":"event_msg","payload":{"type":"task_complete"}}`)
	} else {
		lines = append(lines, extraLines...)
	}
	path := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

// WriteArchiveRollout writes thread's rollout in today's directory of home and returns its path.
func WriteArchiveRollout(t *testing.T, home, thread string) string {
	t.Helper()
	now := time.Now()
	dir := filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + thread + `","cwd":"` + filepath.ToSlash(home) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// MoveRollout plays Codex's archive (to archived_sessions) or unarchive (back to its day directory).
func MoveRollout(t *testing.T, home, from string, archive bool) {
	t.Helper()
	var to string
	if archive {
		to = filepath.Join(home, "archived_sessions", filepath.Base(from))
	} else {
		now := time.Now()
		to = filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"), filepath.Base(from))
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Error(err)
		return
	}
	if err := os.Rename(from, to); err != nil {
		t.Error(err)
	}
}

// CheckArchivePaths exercises cold and warm archive directories with independent
// list passes. Existing day directories should never require a symlink walk.
func CheckArchivePaths(t *testing.T, home string, newProbe func(func(string) (string, error)) func(string) bool) {
	t.Helper()
	days := []string{filepath.Join(home, "sessions", "2026", "09", "01"), filepath.Join(home, "sessions", "2026", "09", "02")}
	for _, d := range days {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(home, "archived_sessions")
	for _, exists := range []bool{false, true} {
		if exists {
			if err := os.MkdirAll(archive, 0700); err != nil {
				t.Fatal(err)
			}
		}
		evalCalls := 0
		archived := newProbe(func(path string) (string, error) {
			evalCalls++
			return filepath.EvalSymlinks(path)
		})
		for _, day := range days {
			if archived(filepath.Join(day, "rollout.jsonl")) {
				t.Fatalf("active day %q classified as archived", day)
			}
		}
		if exists {
			if !archived(filepath.Join(archive, "rollout.jsonl")) {
				t.Fatal("direct archive missed")
			}
			if runtime.GOOS != "windows" {
				alias := filepath.Join(t.TempDir(), "codex-alias")
				linkedDay := filepath.Join(home, "sessions", "2026", "09", "03")
				if err := os.Symlink(home, alias); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(archive, linkedDay); err != nil {
					t.Fatal(err)
				}
				for _, dir := range []string{filepath.Join(alias, "archived_sessions"), linkedDay} {
					if !archived(filepath.Join(dir, "rollout.jsonl")) {
						t.Fatalf("archive through %q missed", dir)
					}
				}
			}
		}
		if evalCalls != 0 {
			t.Fatalf("archive present=%v: %d unnecessary symlink walks", exists, evalCalls)
		}
	}
}

// CheckNativeQuestionArchive exercises the two independent pollers. A missing file can
// make a question unreadable before the next inventory drops the chat altogether.
func CheckNativeQuestionArchive(t *testing.T, home, id, path, other string, block func([]string),
	inventory func(), syncCards func(string, int) proto.CodexInteractions) {
	t.Helper()
	index := 0
	check := func(step string, count int, archived ...proto.CodexSessionID) proto.Interaction {
		t.Helper()
		p := syncCards(step, index)
		index++
		if !p.NativeEvidence || p.Interactions == nil || len(p.Interactions) != count || !slices.Equal(p.ArchivedSessions, archived) {
			t.Fatalf("%s: got %+v, want %d interactions and archives %v", step, p, count, archived)
		}
		if count == 0 {
			return proto.Interaction{}
		}
		ix := p.Interactions[0]
		if !ix.IsNativeCodexQuestion() || ix.SessionID != id {
			t.Fatalf("%s: expected a native question for %s, got %+v", step, id, ix)
		}
		return ix
	}

	// An unrelated archived thread that never published a card stays out of the snapshot.
	MoveRollout(t, home, WriteArchiveRollout(t, home, other), true)
	inventory()
	first := check("initial question", 1)
	block([]string{first.Cwd})
	check("blocked directory", 0)
	block(nil)
	check("visible directory", 1)

	missing := filepath.Join(home, "detached.jsonl")
	if err := os.Rename(path, missing); err != nil {
		t.Fatal(err)
	}
	if !check("unreadable source", 1).QuestionSourceUnavailable {
		t.Fatal("expected the cached question to become unavailable")
	}
	inventory()
	check("missing rollout", 0)
	if err := os.Rename(missing, path); err != nil {
		t.Fatal(err)
	}
	// Both lists are empty. The archive evidence alone must trigger another publication.
	MoveRollout(t, home, path, true)
	inventory()
	check("archived thread", 0, proto.CodexSessionID(id))
	MoveRollout(t, home, filepath.Join(home, "archived_sessions", filepath.Base(path)), false)
	inventory()
	if restored := check("unarchived thread", 1); restored.ID != first.ID || !restored.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("unarchive changed the question occurrence: %+v", restored)
	}
}

// CheckArchiveRestore follows a rollout through an archive, a fresh scan, restoration and deletion.
func CheckArchiveRestore(t *testing.T, home, id, other string, rolloutPath func(string, string) string,
	expireRollouts func(string, bool), list func() []proto.Session) {
	t.Helper()
	active := rolloutPath(home, id)
	archived := filepath.Join(home, "archived_sessions", filepath.Base(active))
	if err := os.MkdirAll(filepath.Dir(archived), 0o700); err != nil {
		t.Fatal(err)
	}
	assertIDs := func(want ...string) {
		t.Helper()
		rows := list()
		got := map[string]bool{}
		for _, row := range rows {
			got[row.SourceThreadID] = true
		}
		if len(rows) != len(want) {
			t.Fatalf("inventory=%v, want %v", got, want)
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("missing %s: %v", id, got)
			}
		}
	}
	assertIDs(id, other)
	MoveRollout(t, home, active, true)
	// Both the rollout scan and the registry still remember the old path.
	assertIDs(other)
	expireRollouts(home, true)
	assertIDs(other)
	if got := rolloutPath(home, id); got != archived {
		t.Fatalf("archive must remain readable: %s", got)
	}
	if err := os.Rename(archived, active); err != nil {
		t.Fatal(err)
	}
	assertIDs(id, other)
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	assertIDs(other)
}

// ArchiveQuestionRollout moves a Desktop question and an unrelated thread before the first inventory.
func ArchiveQuestionRollout(t *testing.T, home, id, other, question string) time.Time {
	t.Helper()
	path := WriteFinishedRollout(t, home, id, t.TempDir(), time.Hour-time.Minute, question)
	MoveRollout(t, home, path, true)
	MoveRollout(t, home, WriteArchiveRollout(t, home, other), true)
	info, err := os.Stat(filepath.Join(home, "archived_sessions", filepath.Base(path)))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

// CheckColdQuestionArchive starts with an empty inventory and no local publication history.
// A manager can restore the pending card after this first empty snapshot has already been sent.
func CheckColdQuestionArchive(t *testing.T, id, raw, unrelated string, through time.Time, pending func([]string),
	inventory func(), publish func(string, int) proto.CodexInteractions) {
	t.Helper()
	check := func(step string, index int, archived bool) {
		t.Helper()
		inventory()
		p := publish(step, index)
		if !p.NativeEvidence || p.Interactions == nil || len(p.Interactions) != 0 {
			t.Fatalf("%s: expected an empty native snapshot, got %+v", step, p)
		}
		if !archived {
			if len(p.ArchivedSessions) != 0 || len(p.ArchivedThrough) != 0 {
				t.Fatalf("%s: unexpected archive evidence %+v", step, p)
			}
			return
		}
		sid := proto.CodexSessionID(id)
		if !slices.Equal(p.ArchivedSessions, []proto.CodexSessionID{sid}) || len(p.ArchivedThrough) != 1 || !p.ArchivedThrough[sid].Equal(through) {
			t.Fatalf("%s: expected only %s archived through %v, got %+v", step, id, through, p)
		}
	}
	if id == raw {
		check("before manager restore", 0, false)
		pending([]string{id, unrelated})
		check("late pending questions", 1, true)
		pending(nil)
		check("manager cleared pending questions", 2, false)
		return
	}
	// The same raw thread ID in the default home must not match a different home's archive.
	pending([]string{id, raw, unrelated})
	check("pending at startup", 0, true)
	pending([]string{raw, unrelated})
	check("other home only", 1, false)
}
