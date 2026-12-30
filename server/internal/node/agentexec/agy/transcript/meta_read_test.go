package transcript_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

func TestReadMetaExportMatchesFullParseAcrossMutations(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "brain", benchConvID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logsDir, "transcript.jsonl")
	line := func(idx int, typ, status, created, content string, out int) string {
		return fmt.Sprintf(`{"step_index":%d,"type":%q,"status":%q,"created_at":%q,"output_tokens":%d,"content":%q}`+"\n",
			idx, typ, status, created, out, content)
	}

	// Start with > AppendAnchor bytes so head and tail anchors are distinct.
	pad := strings.Repeat("meta-anchor-padding-", 300)
	initial := line(0, "USER_INPUT", "DONE", "2026-12-20T00:00:00Z", "hello", 0) +
		line(1, "PLANNER_RESPONSE", "RUNNING", "2026-12-20T00:00:01Z", pad, 10)
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	var fold *agytranscript.MetaFold
	check := func(name string, now time.Time) {
		t.Helper()
		info, err := root.Stat(agytranscript.TranscriptPath)
		if err != nil {
			t.Fatal(err)
		}
		got, next, complete, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, fold, nil, now)
		if err != nil {
			t.Fatalf("%s: ReadMetaExport: %v", name, err)
		}
		fold = next
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		end := bytes.LastIndexByte(raw, '\n') + 1
		wantComplete := end > 0 && end == len(raw) && int64(end) == info.Size()
		if complete != wantComplete {
			t.Fatalf("%s: completeRead=%v, want %v", name, complete, wantComplete)
		}
		want := agytranscript.ParseStepsMeta(raw[:end], benchConvID)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: incremental meta steps differ from full parse (got %d, want %d)", name, len(got), len(want))
		}
	}

	now := time.Now()
	check("initial", now)

	appendBytes := func(s string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Normal append completing running step + adding a new step.
	appendBytes(line(1, "PLANNER_RESPONSE", "DONE", "2026-12-20T00:00:01Z", pad+" done", 25))
	check("append-update-running", now.Add(time.Second))

	// Partial trailing line without newline, then completion.
	partial := line(2, "GENERIC", "DONE", "2026-12-20T00:00:02Z", "tool output", 0)
	appendBytes(partial[:len(partial)/2])
	check("append-partial", now.Add(2*time.Second))
	appendBytes(partial[len(partial)/2:])
	check("append-complete-partial", now.Add(3*time.Second))

	// Rewind appended to the log.
	appendBytes(line(1, "PLANNER_RESPONSE", "DONE", "2026-12-20T00:00:09Z", "rewound reply", 40))
	check("append-rewind", now.Add(4*time.Second))

	// Same-size in-place rewrite in the middle within the same second.
	cur, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rewritten := bytes.Replace(cur, []byte("rewound reply"), []byte("changed reply"), 1)
	if len(rewritten) != len(cur) {
		t.Fatal("expected equal length rewrite")
	}
	if err := os.WriteFile(path, rewritten, 0o600); err != nil {
		t.Fatal(err)
	}
	check("same-size-rewrite", now.Add(4*time.Second+100*time.Millisecond))

	// Truncation / file replacement (shorter file).
	if err := os.WriteFile(path, []byte(line(0, "USER_INPUT", "DONE", "2026-12-20T01:00:00Z", "fresh", 0)), 0o600); err != nil {
		t.Fatal(err)
	}
	check("truncate", now.Add(5*time.Second))
}

func TestRestoreTurnInputFromFullIncrementalAndRewind(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "brain", benchConvID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	created := "2026-12-20T10:00:00Z"
	middle := strings.Repeat("context-data-", 400)
	fullPrompt := "HEAD\n" + middle + "\nTAIL"
	preview := fmt.Sprintf("HEAD\n<truncated %d bytes>\nTAIL", len(middle)+2)

	compactPath := filepath.Join(logsDir, "transcript.jsonl")
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
	compactLine := fmt.Sprintf(
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m1","content":%q,"truncated_fields":["content"]}`+"\n",
		created, preview,
	)
	// Put step_index after content containing a decoy "step_index":999 to verify top-level JSON parsing.
	fullLine := fmt.Sprintf(
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m1","content":%q,"step_index":0}`+"\n",
		created, fullPrompt,
	)
	filler := fmt.Sprintf(
		`{"step_index":1,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n",
		created, strings.Repeat(`{"step_index":0,"type":"USER_INPUT"} `, 200),
	)
	if err := os.WriteFile(compactPath, []byte(compactLine+filler), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(fullLine+filler), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	parseTarget := func() agytranscript.AgyStep {
		raw, err := os.ReadFile(compactPath)
		if err != nil {
			t.Fatal(err)
		}
		steps := agytranscript.ParseStepsMeta(raw, benchConvID)
		idx := agytranscript.TruncatedTurnInput(steps)
		if idx < 0 {
			t.Fatal("missing truncated turn input")
		}
		return steps[idx]
	}

	now := time.Now()
	fullInfo, err := root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	target := parseTarget()
	state, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, nil, now)
	if !ok || state == nil || target.Content() != fullPrompt {
		t.Fatalf("cold restore failed: ok=%v len=%d want=%d", ok, len(target.Content()), len(fullPrompt))
	}

	// Append subsequent steps (step_index > 0) to transcript_full.jsonl: incremental extend must reuse cached prompt.
	f, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(f, `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"reply"}`+"\n", created)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	fullInfo, err = root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	target = parseTarget()
	state2, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state, now.Add(time.Second))
	if !ok || state2 == nil || target.Content() != fullPrompt {
		t.Fatalf("incremental restore failed: ok=%v len=%d", ok, len(target.Content()))
	}

	// Append a rewind to step_index=0 with a different prompt: must detect rewind and reject stale cached prompt.
	f, err = os.OpenFile(fullPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(f, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-12-20T10:09:00Z","client_msg_id":"m2","content":"rewound"}`+"\n")
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	fullInfo, err = root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	target = parseTarget()
	_, ok = agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state2, now.Add(2*time.Second))
	if ok {
		t.Fatalf("rewound full export must not restore stale full prompt: got %q", target.Content())
	}
}

func TestShouldSaveCheckpoint(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if !agytranscript.ShouldSaveCheckpoint(time.Time{}, 0, 1000, true, now) {
		t.Fatal("cold read must save checkpoint")
	}
	if !agytranscript.ShouldSaveCheckpoint(now.Add(-time.Second), 1000, 1500, false, now) {
		t.Fatal("settled export must save checkpoint")
	}
	if agytranscript.ShouldSaveCheckpoint(now.Add(-time.Second), 1000, 2000, true, now) {
		t.Fatal("rapid unverified small append should debounce checkpoint save")
	}
	if !agytranscript.ShouldSaveCheckpoint(now.Add(-agytranscript.CheckpointSaveInterval), 1000, 2000, true, now) {
		t.Fatal("unverified append after interval must save checkpoint")
	}
	if !agytranscript.ShouldSaveCheckpoint(now.Add(-time.Second), 1000, 1000+agytranscript.CheckpointSaveDelta, true, now) {
		t.Fatal("unverified append after large growth must save checkpoint")
	}
}

func TestRestoreTurnInputFromFullReverifiesMidFileRewrite(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	created := "2026-12-20T10:00:00Z"
	prefix := strings.Repeat("a", agytranscript.AppendAnchor+256)
	suffix := strings.Repeat("z", agytranscript.AppendAnchor+256)
	mid1 := strings.Repeat("1", 512)
	mid2 := strings.Repeat("2", 512)
	promptV1 := "HEAD\n" + mid1 + "\nTAIL"
	promptV2 := "HEAD\n" + mid2 + "\nTAIL"
	preview := fmt.Sprintf("HEAD\n<truncated %d bytes>\nTAIL", len(mid1)+2)
	compactJSON := fmt.Sprintf(`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m1","content":%q,"truncated_fields":["content"]}`+"\n", created, preview)

	parseTarget := func() agytranscript.AgyStep {
		steps := agytranscript.ParseStepsMeta([]byte(compactJSON), benchConvID)
		if len(steps) != 1 {
			t.Fatalf("compact steps = %d, want 1", len(steps))
		}
		return steps[0]
	}

	fullPath := filepath.Join(dir, agytranscript.FullTranscriptPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	buildFull := func(prompt, extra string) []byte {
		var b strings.Builder
		fmt.Fprintf(&b, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`+"\n", created, prefix)
		fmt.Fprintf(&b, `{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m1","content":%q}`+"\n", created, prompt)
		fmt.Fprintf(&b, `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`+"\n", created, suffix)
		b.WriteString(extra)
		return []byte(b.String())
	}

	if err := os.WriteFile(fullPath, buildFull(promptV1, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	fullInfo, err := root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	t0 := fullInfo.ModTime().Add(2 * time.Second)
	target := parseTarget()
	state1, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, nil, t0)
	if !ok || state1 == nil || target.Content() != promptV1 {
		t.Fatalf("initial restore failed: ok=%v got=%q", ok, target.Content())
	}

	// Rewrite the middle USER_INPUT in place (keeping head/tail 4 KiB anchors identical) and append a new step.
	f, err := os.OpenFile(fullPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	extra1 := fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"step3"}`+"\n", created)
	if _, err := f.WriteAt(buildFull(promptV2, extra1), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	fullInfo, err = root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	// Immediately after the append (within MetaAppendVerifyInterval), fast incremental path runs and marks state unverified.
	t1 := fullInfo.ModTime().Add(100 * time.Millisecond)
	target = parseTarget()
	state2, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state1, t1)
	if !ok || state2 == nil {
		t.Fatalf("incremental append restore failed: ok=%v", ok)
	}

	// Case 1: Once the file settles (ExportReusable), the unverified state must perform one full rescan and pick up promptV2.
	tSettled := fullInfo.ModTime().Add(2 * time.Second)
	target = parseTarget()
	stateSettled, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state2, tSettled)
	if !ok || stateSettled == nil || target.Content() != promptV2 {
		t.Fatalf("settled re-verification did not pick up mid-file rewrite: ok=%v got=%q", ok, target.Content())
	}

	// Case 2: Under continuous appends past MetaAppendVerifyInterval, periodic full verification must pick up promptV2.
	extra2 := extra1 + fmt.Sprintf(`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"step4"}`+"\n", created)
	f, err = os.OpenFile(fullPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(buildFull(promptV2, extra2), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	fullInfo, err = root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	tExpired := t0.Add(agytranscript.MetaAppendVerifyInterval + time.Second)
	target = parseTarget()
	stateExpired, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state2, tExpired)
	if !ok || stateExpired == nil || target.Content() != promptV2 {
		t.Fatalf("interval re-verification did not pick up mid-file rewrite: ok=%v got=%q", ok, target.Content())
	}
}
