package light

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLineItemsMapsMessageAndTool(t *testing.T) {
	fallback := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	line := []byte(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"hello"},` +
		`{"type":"toolCall","id":"call-1","name":"bash","arguments":{"command":"ls"}}]}}`)
	items := lineItems(line, 3, fallback)
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d: %+v", len(items), items)
	}
	if items[0].Role != "assistant" || items[0].Kind != "text" || items[0].Text != "hello" {
		t.Fatalf("text item wrong: %+v", items[0])
	}
	if items[0].ID != "3#0" || items[0].Seq != 3 {
		t.Fatalf("id/seq wrong: %+v", items[0])
	}
	tool := items[1]
	if tool.Kind != "tool_use" || tool.ToolName != "Bash" || tool.ToolUseID != "call-1" {
		t.Fatalf("tool item wrong: %+v", tool)
	}
	if !strings.Contains(string(tool.ToolInput), `"command":"ls"`) {
		t.Fatalf("tool input not preserved: %s", tool.ToolInput)
	}
}

func TestLightInputGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	cache := NewTranscriptCache()
	write := func(contents string, mod int64) []proto.Item {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(mod, 0)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		items, _, _, err := cache.Read(path)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	native := `{"type":"message","id":"one","message":{"role":"user","content":"Repeat"}}` + "\n"
	anonymous := `{"type":"message","message":{"role":"user","content":"Repeat"}}` + "\n"
	replacement := strings.Replace(native, "one", "two", 1)
	first := write(native+anonymous, 100)
	more := write(native+anonymous+replacement, 150)
	for i, item := range first {
		if item.InputGeneration == "" || item.InputGeneration != more[i].InputGeneration || more[i].TS.Equal(item.TS) {
			t.Fatal("a verified append lost an earlier record")
		}
	}
	cold, _, _, err := NewTranscriptCache().Read(path)
	if err != nil || cold[0].InputGeneration != first[0].InputGeneration || cold[1].InputGeneration == first[1].InputGeneration {
		t.Fatal("a cold read must retain only the native identity across an unobserved append")
	}
	reordered := write(replacement+anonymous+native, 200)
	for i, item := range first {
		if reordered[i].ID != item.ID || reordered[i].Text != item.Text || reordered[i].InputGeneration == item.InputGeneration {
			t.Fatal("a reused slot inherited the old record")
		}
	}
}

func TestLineItemsTimestampForms(t *testing.T) {
	fallback := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		raw  string
		want string
	}{
		{`1762704000000`, "2025-11-09T16:00:00Z"}, // millis
		{`1762704000`, "2025-11-09T16:00:00Z"},    // seconds
		{`"1762704000"`, "2025-11-09T16:00:00Z"},  // numeric string seconds
		{`"2026-11-09T12:00:00Z"`, "2026-11-09T12:00:00Z"},
		{`null`, fallback.Format(time.RFC3339)},
	}
	for _, c := range cases {
		got := timestamp([]byte(c.raw), fallback)
		if got.Format(time.RFC3339) != c.want {
			t.Errorf("timestamp(%s) = %s, want %s", c.raw, got.Format(time.RFC3339), c.want)
		}
	}
}

func TestToolNameTable(t *testing.T) {
	if toolName("execute_command") != "Bash" || toolName("read_file") != "Read" {
		t.Fatal("tool aliases not mapped")
	}
	if toolName("my_custom_tool") != "my_custom_tool" {
		t.Fatal("unknown tool should pass through")
	}
}

func TestResumePathGuard(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	root := filepath.Join(AgentDir(home), "sessions")
	good := filepath.Join(root, "-w", "t_uuid.jsonl")
	if !ResumePath(home, good) {
		t.Fatal("expected a session file under the sessions root to be allowed")
	}
	for _, bad := range []string{
		filepath.Join(root, "..", "x.jsonl"),
		filepath.Join(root, "a'b.jsonl"),
		filepath.Join(root, "-w", "x'quote.jsonl"),
		filepath.Join(root, "a.txt"),
		filepath.Join(root, "-w", "x.txt"),
		filepath.Join(home, "other", "x.jsonl"),
		"/etc/passwd",
	} {
		if ResumePath(home, bad) {
			t.Errorf("%s was taken as a resume", bad)
		}
	}
}

func TestBuildResumeParamsTyped(t *testing.T) {
	if got := BuildResumeParams("id", "", ResumeSend{}); got != nil {
		t.Fatalf("empty prompt without extras should be nil: %s", got)
	}
	got := BuildResumeParams("id", "go", ResumeSend{ClientMsgID: "m-1"})
	s := string(got)
	for _, want := range []string{`"session_id":"id"`, `"text":"go"`, `"client_msg_id":"m-1"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("payload %s missing %s", s, want)
		}
	}
}

// writeTranscriptFile writes an omp session file with the title/session headers and the given JSONL entry lines,
// setting the file mtime to mod. All content is synthetic.
func writeTranscriptFile(t *testing.T, sessionsDir, dir, id string, mod time.Time, entries []string) string {
	t.Helper()
	d := filepath.Join(sessionsDir, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	body := `{"type":"title","v":1,"title":"synthetic session"}` + "\n" +
		`{"type":"session","version":3,"id":"` + id + `","cwd":` + q("/synthetic/work") + `,"title":"synthetic session"}` + "\n" +
		strings.Join(entries, "\n") + "\n"
	p := filepath.Join(d, "2026-01-01T00-00-00-000Z_"+id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

// Migrated from server/internal/node/omp_transcript_test.go: pure JSONL mapping, timestamp fallback, and paging.
func TestOmpTranscriptMappingAndTimestamps(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	sessions := filepath.Join(AgentDir(home), "sessions")
	const ompTestID = "01a10000-0000-7000-8000-000000000071"
	fileMod := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	entries := []string{
		`{"type":"message","timestamp":1704067200000,"message":{"role":"user","content":[{"type":"text","text":"synthetic first prompt"}]}}`,
		`{"type":"message","timestamp":"2024-01-02T03:04:05Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"synthetic reasoning"},{"type":"text","text":"synthetic answer"},{"type":"toolCall","id":"call-1","name":"read","arguments":{"path":"/synthetic/a.go"}}]}}`,
		`{"type":"message","timestamp":1704164645,"message":{"role":"toolResult","toolCallId":"call-1","isError":false,"content":[{"type":"text","text":"synthetic file contents"}]}}`,
		`{"type":"message","message":{"role":"bashExecution","id":"e1","command":"go test ./...","output":"ok","exitCode":0}}`,
		`{"type":"compaction"}`,
		`not json at all`,
	}
	writeTranscriptFile(t, sessions, "-w-transcript", ompTestID, fileMod, entries)

	s, ok := NewFullIndex().Find(sessions, ompTestID)
	if !ok || s.Path == "" {
		t.Fatalf("FullIndex.Find did not resolve the fixture: %+v ok=%v", s, ok)
	}
	items, lines, mtime, err := NewTranscriptCache().Read(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !mtime.Equal(fileMod) || lines != 8 { // 2 header lines + 6 entry lines (the corrupt line counts)
		t.Fatalf("lines=%d mtime=%v want 8 / %v", lines, mtime, fileMod)
	}
	if len(items) < 8 {
		t.Fatalf("mapped %d items: %+v", len(items), items)
	}
	byID := map[string]proto.Item{}
	for _, it := range items {
		if it.TS.IsZero() {
			t.Fatalf("item %s has zero timestamp", it.ID)
		}
		byID[it.ID] = it
	}
	// First user text keeps the millisecond event time.
	var userText *proto.Item
	for i := range items {
		if items[i].Role == "user" && items[i].Kind == "text" && strings.Contains(items[i].Text, "first prompt") {
			userText = &items[i]
		}
	}
	if userText == nil || !userText.TS.Equal(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("user text timestamp not preserved: %+v", userText)
	}
	// ISO event time on the assistant line; thinking/text/tool_use share the line seq.
	var toolUse *proto.Item
	for i := range items {
		if items[i].Kind == "tool_use" && items[i].ToolUseID == "call-1" {
			toolUse = &items[i]
		}
	}
	if toolUse == nil || toolUse.ToolName != "Read" || toolUse.ToolUseID != "call-1" {
		t.Fatalf("tool call mapping wrong: %+v", toolUse)
	}
	if string(toolUse.ToolInput) != `{"path":"/synthetic/a.go"}` {
		t.Fatalf("tool input not preserved: %s", toolUse.ToolInput)
	}
	if toolUse.TS.Format(time.RFC3339) != "2024-01-02T03:04:05Z" {
		t.Fatalf("tool use timestamp %v", toolUse.TS)
	}
	// The tool result keeps its second-resolution event time.
	var result *proto.Item
	for i := range items {
		if items[i].Kind == "tool_result" && items[i].ToolUseID == "call-1" {
			result = &items[i]
		}
	}
	if result == nil || result.Text != "synthetic file contents" || result.TS.Unix() != 1704164645 {
		t.Fatalf("tool result mapping wrong: %+v", result)
	}
	// bashExecution becomes a Bash call plus its result.
	var bash *proto.Item
	for i := range items {
		if items[i].Kind == "tool_use" && items[i].ToolName == "Bash" {
			bash = &items[i]
		}
	}
	if bash == nil || !strings.Contains(string(bash.ToolInput), "go test ./...") {
		t.Fatalf("bash synthesis wrong: %+v", bash)
	}
	// The line without any timestamp inherits the stable file mtime.
	var bashResult *proto.Item
	for i := range items {
		if items[i].Kind == "tool_result" && strings.HasPrefix(items[i].ToolUseID, "bash-") {
			bashResult = &items[i]
		}
	}
	if bashResult == nil || !bashResult.TS.Equal(fileMod) {
		t.Fatalf("undated bash result should fall back to file mtime: %+v", bashResult)
	}
	// Compaction marker becomes a system notice.
	var compact *proto.Item
	for i := range items {
		if items[i].Kind == "notice" && strings.Contains(items[i].Text, "compact") {
			compact = &items[i]
		}
	}
	if compact == nil {
		t.Fatalf("compaction notice missing: %+v", items)
	}
	// Positional item id is unique and addressable.
	got, ok := byID[toolUse.ID]
	if !ok || got.ID != toolUse.ID {
		t.Fatalf("positional item %s missing from mapped items", toolUse.ID)
	}
}

// Forward paging with after_seq reads the whole transcript in 500-item pages with more_after, and the default
// tail page returns the newest limit items with has_more.
func TestOmpTranscriptPaging(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	sessions := filepath.Join(AgentDir(home), "sessions")
	id := "01a10000-0000-7000-8000-000000000072"
	var entries []string
	for i := 0; i < 600; i++ {
		entries = append(entries, fmt.Sprintf(
			`{"type":"message","timestamp":"2026-06-01T00:00:%02dZ","message":{"role":"user","content":[{"type":"text","text":"synthetic message %d"}]}}`,
			i%60, i))
	}
	path := writeTranscriptFile(t, sessions, "-w-page", id, time.Now(), entries)
	items, lines, _, err := NewTranscriptCache().Read(path)
	if err != nil {
		t.Fatal(err)
	}
	mustRaw := func(v any) json.RawMessage {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	first := DiskItemsPage(items, lines, "omp-disk:"+id, mustRaw(map[string]any{"after_seq": 0}))
	firstItems := first["items"].([]proto.Item)
	if len(firstItems) != 500 || first["more_after"] != true {
		t.Fatalf("first forward page: %d items more_after=%v", len(firstItems), first["more_after"])
	}
	lastSeq := firstItems[len(firstItems)-1].Seq
	second := DiskItemsPage(items, lines, "omp-disk:"+id, mustRaw(map[string]any{"after_seq": lastSeq}))
	secondItems := second["items"].([]proto.Item)
	if len(secondItems) != 100 || second["more_after"] != false {
		t.Fatalf("second forward page: %d items more_after=%v", len(secondItems), second["more_after"])
	}
	// No overlap and ascending seqs across the two pages.
	if secondItems[0].Seq <= lastSeq {
		t.Fatalf("second page did not advance after %d: first seq %d", lastSeq, secondItems[0].Seq)
	}

	// Default tail page: newest 80 items, has_more true.
	tail := DiskItemsPage(items, lines, "omp-disk:"+id, mustRaw(map[string]any{}))
	tailItems := tail["items"].([]proto.Item)
	if len(tailItems) != 80 || tail["has_more"] != true {
		t.Fatalf("tail page: %d items has_more=%v", len(tailItems), tail["has_more"])
	}
	if tailItems[len(tailItems)-1].Text != "synthetic message 599" {
		t.Fatalf("tail page does not end at the newest message: %q", tailItems[len(tailItems)-1].Text)
	}
}
