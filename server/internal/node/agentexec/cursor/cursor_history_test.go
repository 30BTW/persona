package cursor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	testHistCLI    = "11111111-1111-4111-8111-111111111111"
	testHistEditor = "22222222-2222-4222-8222-222222222222"
	testHistNoConv = "33333333-3333-4333-8333-333333333333"
	testHistOld    = "44444444-4444-4444-8444-444444444444"
)

func writeTestHistoryChat(t *testing.T, root, native string, meta map[string]any, lines ...string) string {
	t.Helper()
	chat := filepath.Join(root, "chats", "0123abcd", native)
	if err := os.MkdirAll(chat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chat, "store.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(chat, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "projects", "src-app", "agent-transcripts", native)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testCursorHistoryFixture(t *testing.T, home string) (root, cli string) {
	t.Helper()
	t.Setenv("PERSONA_CURSOR_HOME", "")
	root = filepath.Join(home, ".cursor")
	wrapped := "<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\nCLI prompt\n</user_query>"
	cli = writeTestHistoryChat(t, root, testHistCLI, map[string]any{"cwd": "/src/app", "hasConversation": true, "createdAtMs": 1000, "title": "Project Review"},
		testCursorLine("user", wrapped), testCursorLine("assistant", "first answer"))
	_ = os.Chtimes(cli, time.Now().Add(-time.Second), time.Now().Add(-time.Second))
	editor := filepath.Join(root, "projects", "src-app", "agent-transcripts", testHistEditor+".jsonl")
	if err := os.WriteFile(editor, []byte(testCursorLine("user", "editor only")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestHistoryChat(t, root, testHistNoConv, map[string]any{"cwd": "/src/app", "hasConversation": false}, testCursorLine("user", "nothing"))
	old := writeTestHistoryChat(t, root, testHistOld, map[string]any{"cwd": "/src/old", "hasConversation": true},
		testCursorLine("user", "<user_query>\nan old question\n</user_query>"))
	at := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	return root, cli
}

// OfflineRows lists only recent CLI conversations (excluding editor-only transcripts, chats without a
// conversation, and rows older than RecentDays), skips seen ids, and falls back to the unwrapped first prompt.
func TestCursorHistoryOfflineRowsAndFallbackTitle(t *testing.T) {
	home := t.TempDir()
	_, cli := testCursorHistoryFixture(t, home)
	var store HistoryStore
	id := IDPrefix + testHistCLI

	rows := map[string]proto.Session{}
	for _, r := range OfflineRows(store.Chats(home), map[string]bool{}, time.Now()) {
		rows[r.SessionID] = r
	}
	if len(rows) != 1 {
		t.Fatalf("one recent CLI conversation, got %+v", rows)
	}
	r, ok := rows[id]
	if !ok {
		t.Fatalf("row id is the companion's: %+v", rows)
	}
	st, _ := os.Stat(cli)
	if r.Agent != cursorAgent || r.Title != "Project Review" || r.Cwd != "/src/app" || r.Status != proto.StatusIdle ||
		!r.UpdatedAt.Equal(st.ModTime()) || r.Capabilities == nil || !r.Capabilities.Read || r.Capabilities.Send {
		t.Fatalf("row: %+v caps %+v", r, r.Capabilities)
	}
	if got := OfflineRows(store.Chats(home), map[string]bool{id: true}, time.Now()); got != nil {
		t.Fatalf("a row the live list has already is not listed again: %+v", got)
	}

	// Without a title in the metadata, the first prompt is the title, without Cursor's envelope.
	if err := os.WriteFile(filepath.Join(home, ".cursor", "chats", "0123abcd", testHistCLI, "meta.json"),
		[]byte(`{"cwd":"/src/app","hasConversation":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store.resetScanTime()
	refreshed := OfflineRows(store.Chats(home), nil, time.Now())
	if len(refreshed) != 1 || refreshed[0].Title != "CLI prompt" {
		t.Fatalf("title from the first prompt: %+v", refreshed)
	}
}

func TestCursorInputGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	var snap *cursorSnapshot
	write := func(contents string, mod int64) proto.Item {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(mod, 0)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		var err error
		snap, err = readCursorSnapshot("chat", path, snap)
		if err != nil {
			t.Fatal(err)
		}
		return snap.items[1]
	}
	a := testCursorLine("assistant", "First") + "\n"
	b := testCursorLine("assistant", "Later") + "\n"
	user := testCursorLine("user", "Repeat") + "\n"
	first := write(a+user, 100)
	appended := write(a+user+b, 150)
	reordered := write(b+user+a, 200)
	if first.InputGeneration == "" || first.InputGeneration != appended.InputGeneration ||
		appended.ID != reordered.ID || appended.Text != reordered.Text || reordered.InputGeneration == appended.InputGeneration {
		t.Fatal("append or replacement lost the source generation")
	}
}

// Items are the committed text records: the prompt without its envelope and with the envelope's time, a partial line
// not shown until its newline, appended records continuing the same history, a rewrite replacing it.
func TestCursorHistoryItems(t *testing.T) {
	home := t.TempDir()
	_, cli := testCursorHistoryFixture(t, home)
	var store HistoryStore
	id := IDPrefix + testHistCLI

	readItems := func(raw json.RawMessage) (map[string]any, error) {
		s, err := store.SnapshotLookup(home, id, true)
		if err != nil {
			return nil, err
		}
		return ItemsOf(s, raw), nil
	}

	first, err := readItems(json.RawMessage(`{"limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	items := first["items"].([]proto.Item)
	if len(items) != 2 || items[0].Text != "CLI prompt" || items[0].Role != "user" || items[1].Text != "first answer" || items[1].Role != "assistant" {
		t.Fatalf("items: %+v", items)
	}
	if want := time.Date(2026, 12, 2, 9, 47, 0, 0, time.UTC); !items[0].TS.Equal(want) {
		t.Fatalf("the envelope's time: %v, want %v", items[0].TS, want)
	}
	if items[1].TS.IsZero() {
		t.Fatal("a record without a time keeps the file's time")
	}
	history := first["history"].(string)
	if first["to_seq"] != 2 || len(history) <= len("cursor-") || history[:len("cursor-")] != "cursor-" {
		t.Fatalf("page: %+v", first)
	}

	f, err := os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(testCursorLine("assistant", "partial"))
	_ = f.Close()
	if page, _ := readItems(json.RawMessage(`{"after_seq":2}`)); len(page["items"].([]proto.Item)) != 0 || page["to_seq"] != 2 {
		t.Fatalf("a record without its newline is not shown: %+v", page)
	}
	f, _ = os.OpenFile(cli, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("\n" + `{"type":"turn_ended","status":"success"}` + "\n")
	_ = f.Close()
	delta, _ := readItems(json.RawMessage(`{"after_seq":2}`))
	if got := delta["items"].([]proto.Item); len(got) != 1 || got[0].Text != "partial" || got[0].Seq != 3 ||
		delta["history"] != history || delta["from_seq"] != 2 || delta["to_seq"] != 3 {
		t.Fatalf("appended: %+v", delta)
	}
	if rng, _ := readItems(json.RawMessage(`{"from_seq":2,"through_seq":4}`)); len(rng["items"].([]proto.Item)) != 2 || rng["more"] != false || rng["to_seq"] != 4 {
		t.Fatalf("a seq range for chat navigation: %+v", rng)
	}

	if err := os.WriteFile(cli, []byte(testCursorLine("user", "replacement")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	replaced, _ := readItems(json.RawMessage(`{}`))
	if replaced["history"] == history || replaced["to_seq"] != 1 || replaced["items"].([]proto.Item)[0].Text != "replacement" {
		t.Fatalf("a rewrite is a new history: %+v", replaced)
	}

	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	_, err = readItems(nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNotFound {
		t.Fatalf("a deleted transcript: %v", err)
	}
}
