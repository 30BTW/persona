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

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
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
		got, next, complete, _, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, fold, nil, now)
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

func TestReadMetaExportUnsettledSameSizeReuseAndRewriteDetection(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "brain", benchConvID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logsDir, "transcript.jsonl")
	created := "2026-12-20T10:00:00Z"
	headPad := strings.Repeat("h", agytranscript.AppendAnchor+512)
	midPad1 := strings.Repeat("m", agytranscript.AppendAnchor+512)
	midPad2 := strings.Repeat("M", agytranscript.AppendAnchor+512)
	tailPad := strings.Repeat("t", agytranscript.AppendAnchor+512)

	build := func(midContent, extra string) []byte {
		var b strings.Builder
		fmt.Fprintf(&b, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"content":%q}`+"\n", created, headPad)
		fmt.Fprintf(&b, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":1000,"output_tokens":10,"content":%q}`+"\n", created, midContent)
		fmt.Fprintf(&b, `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":2000,"output_tokens":20,"content":%q}`+"\n", created, tailPad)
		b.WriteString(extra)
		return []byte(b.String())
	}
	if err := os.WriteFile(path, build(midPad1, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	info, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	unsettledNow := info.ModTime().Add(200 * time.Millisecond)

	steps1, fold1, complete1, unchanged1, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, nil, nil, unsettledNow)
	if err != nil || fold1 == nil || !complete1 || unchanged1 {
		t.Fatalf("cold read: err=%v fold=%v complete=%v unchanged=%v", err, fold1 != nil, complete1, unchanged1)
	}

	// 1. Unsettled poll with unchanged size == last.length must reuse fold1 directly (unchanged == true).
	steps2, fold2, complete2, unchanged2, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, fold1, nil, unsettledNow.Add(100*time.Millisecond))
	if err != nil || fold2 != fold1 || !complete2 || !unchanged2 || len(steps2) != len(steps1) {
		t.Fatalf("unsettled same-size poll should reuse fold: err=%v sameFold=%v complete=%v unchanged=%v", err, fold2 == fold1, complete2, unchanged2)
	}

	// 2. Same-size in-place rewrite with restored mtime: ctime change fails SameExport and triggers full re-read.
	origMtime := info.ModTime()
	if err := os.WriteFile(path, build(midPad2, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, origMtime, origMtime); err != nil {
		t.Fatal(err)
	}
	infoRewrite, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	steps3, fold3, complete3, unchanged3, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, infoRewrite, benchConvID, fold2, nil, origMtime.Add(300*time.Millisecond))
	if err != nil || fold3 == fold2 || !complete3 || unchanged3 {
		t.Fatalf("same-size rewrite with restored mtime must not report unchanged: err=%v sameFold=%v complete=%v unchanged=%v", err, fold3 == fold2, complete3, unchanged3)
	}
	if steps3[1].Content() != midPad2 {
		t.Fatalf("same-size rewrite did not observe updated middle step")
	}

	// 3. Mid-file rewrite + appended line (keeping head and tail 4 KiB anchors identical): mid anchor catches it immediately.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	extra := fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":3000,"output_tokens":30,"content":"appended"}`+"\n", created)
	if _, err := f.WriteAt(build(midPad1, extra), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	infoMid, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	steps4, fold4, _, unchanged4, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, infoMid, benchConvID, fold3, nil, infoMid.ModTime().Add(100*time.Millisecond))
	if err != nil || unchanged4 || steps4[1].Content() != midPad1 {
		t.Fatalf("mid-file rewrite with append must be caught by mid anchor: err=%v unchanged=%v gotLen=%d", err, unchanged4, len(steps4))
	}

	// 4. Atomic replacement (new inode, larger size): os.SameFile fails and falls back to full read.
	tmpPath := path + ".tmp"
	extra2 := extra + fmt.Sprintf(`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":4000,"output_tokens":40,"content":"replaced"}`+"\n", created)
	if err := os.WriteFile(tmpPath, build(midPad2, extra2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatal(err)
	}
	infoReplaced, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	steps5, _, _, unchanged5, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, infoReplaced, benchConvID, fold4, nil, infoReplaced.ModTime().Add(100*time.Millisecond))
	if err != nil || unchanged5 || len(steps5) != 5 || steps5[1].Content() != midPad2 {
		t.Fatalf("inode replacement must fall back to full read: err=%v unchanged=%v len=%d", err, unchanged5, len(steps5))
	}
}

func TestMetaFoldCacheMultiLongConversationsNoThrashAndLosslessMeta(t *testing.T) {
	dir := t.TempDir()
	created := "2026-12-20T10:00:00Z"
	subUUID := "11111111-2222-4333-8444-555555555555"

	// Build a transcript containing every metadata-relevant feature plus bulky non-metadata payloads.
	var buf bytes.Buffer
	fmt.Fprintf(&buf, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"u0","content":"<persona-context>workspace: /tmp/ws</persona-context>\nfix perf"}`+"\n", created)
	fmt.Fprintf(&buf, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":1500,"output_tokens":50,"cache_read_tokens":500,"thinking":%q,"media":[{"mime_type":"image/png","data":"%s"}],"content":"planning","tool_calls":[{"name":"default_api:update_steps","args":{"steps":[{"title":"Step 1","status":"in_progress"}]}}]}`+"\n",
		created, strings.Repeat("deep-thought ", 200), strings.Repeat("A", 4096))
	fmt.Fprintf(&buf, `{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"OK"}`+"\n", created)
	fmt.Fprintf(&buf, `{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":2000,"output_tokens":60,"thinking":"spawn","content":"","tool_calls":[{"name":"default_api:invoke_subagent","args":{"Role":"Researcher","TypeName":"research","Prompt":"check logs"}}]}`+"\n", created)
	fmt.Fprintf(&buf, `{"step_index":4,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Subagent started with conversationId %s %s"}`+"\n", created, subUUID, strings.Repeat("detail ", 100))
	fmt.Fprintf(&buf, `{"step_index":5,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":2500,"output_tokens":70,"thinking":%q,"content":"","tool_calls":[{"name":"default_api:write_file","args":{"Path":"/tmp/ws/a.go","Content":%q}}]}`+"\n",
		created, strings.Repeat("reasoning ", 200), strings.Repeat("package main\nfunc f() {}\n", 400))
	fmt.Fprintf(&buf, `{"step_index":6,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n", created, strings.Repeat("ordinary-file-output\n", 400))
	fmt.Fprintf(&buf, `{"step_index":7,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":3000,"output_tokens":80,"content":"","tool_calls":[{"name":"default_api:edit_file","args":{"Path":"/tmp/ws/b.go","Target":%q,"Replacement":%q}}]}`+"\n",
		created, strings.Repeat("old-code\n", 300), strings.Repeat("new-code\n", 300))
	fmt.Fprintf(&buf, `{"step_index":8,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n", created, strings.Repeat("edit-ok-verbose-diff\n", 300))
	fmt.Fprintf(&buf, `{"step_index":9,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":3200,"output_tokens":90,"content":"","tool_calls":[{"name":"default_api:write_file","args":{"Path":"/tmp/ws/plan.md","Content":%q,"ArtifactMetadata":{"RequestFeedback":true,"Summary":"plan","UserFacing":true}}}]}`+"\n",
		created, strings.Repeat("plan body\n", 100))

	raw := buf.Bytes()
	fullSteps, _ := agytranscript.ParseSteps(raw, benchConvID)
	metaSteps := agytranscript.ParseStepsMeta(raw, benchConvID)

	uFull := agytranscript.ExtractUsage(fullSteps)
	uMeta := agytranscript.ExtractUsage(metaSteps)
	if !reflect.DeepEqual(uFull, uMeta) {
		t.Fatalf("ExtractUsage diverged after metaOnly slimming:\nfull=%+v\nmeta=%+v", uFull, uMeta)
	}
	tFull := agytranscript.SummarizeTurn(fullSteps)
	tMeta := agytranscript.SummarizeTurn(metaSteps)
	if !reflect.DeepEqual(tFull, tMeta) {
		t.Fatalf("SummarizeTurn diverged after metaOnly slimming:\nfull=%+v\nmeta=%+v", tFull, tMeta)
	}
	if tMeta.Activity() != "在等你批准计划" {
		t.Fatalf("ArtifactMetadata RequestFeedback activity lost: got %q", tMeta.Activity())
	}
	// Verify subagent GENERIC output was retained while ordinary write/edit GENERIC outputs were slimmed.
	if !strings.Contains(metaSteps[4].Content(), subUUID) {
		t.Fatalf("subagent GENERIC output must be retained, got %q", metaSteps[4].Content())
	}
	if metaSteps[6].Content() != "" || metaSteps[8].Content() != "" {
		t.Fatalf("bulky ordinary GENERIC outputs should be slimmed, got len=%d and len=%d", len(metaSteps[6].Content()), len(metaSteps[8].Content()))
	}
	if len(metaSteps[5].ToolCalls()[0].Args()) >= 512 {
		t.Fatalf("bulky write_file args should be slimmed, got %d bytes", len(metaSteps[5].ToolCalls()[0].Args()))
	}

	// Verify 16 active long conversations coexist in MetaFoldCache without any LRU eviction.
	cache := agytranscript.NewMetaFoldCache(agytranscript.MetaFoldCacheMaxEntries, agytranscript.MetaFoldCacheMaxBytes)
	now := time.Now()
	const numConvs = 16
	for i := range numConvs {
		id := fmt.Sprintf("bbbbbbbb-cccc-4ddd-8eee-%012d", i+1)
		_, sz := writeRealisticLongAgyTranscript(t, dir, id, 2000)
		root, err := agytranscript.Brain(dir, id)
		if err != nil {
			t.Fatal(err)
		}
		info, err := root.Stat(agytranscript.TranscriptPath)
		if err != nil {
			root.Close()
			t.Fatal(err)
		}
		_, fold, _, _, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, id, nil, nil, now)
		root.Close()
		if err != nil {
			t.Fatal(err)
		}
		if fold.Weight() >= sz/2 {
			t.Fatalf("slimmed MetaFold weight (%d) should be < half of raw disk bytes (%d)", fold.Weight(), sz)
		}
		cache.Put(id, fold)
	}
	if cache.Len() != numConvs {
		t.Fatalf("MetaFoldCache evicted active conversations: len=%d, want %d (bytes=%d max=%d)",
			cache.Len(), numConvs, cache.Bytes(), agytranscript.MetaFoldCacheMaxBytes)
	}
}

func TestRestoreTurnInputFromFullUnsettledSameSizeAndSettledReverify(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	created := "2026-12-20T10:00:00Z"
	// Place USER_INPUT at ~25% of the file so neither head, mid, nor tail covers it,
	// verifying both unsettled same-size reuse AND settled re-verification.
	seg := strings.Repeat("p", agytranscript.AppendAnchor+1024)
	mid1 := strings.Repeat("1", 512)
	mid2 := strings.Repeat("2", 512)
	promptV1 := "HEAD\n" + mid1 + "\nTAIL"
	promptV2 := "HEAD\n" + mid2 + "\nTAIL"
	preview := fmt.Sprintf("HEAD\n<truncated %d bytes>\nTAIL", len(mid1)+2)
	compactJSON := fmt.Sprintf(`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m1","content":%q,"truncated_fields":["content"]}`+"\n", created, preview)

	parseTarget := func() agytranscript.AgyStep {
		return agytranscript.ParseStepsMeta([]byte(compactJSON), benchConvID)[0]
	}

	fullPath := filepath.Join(dir, agytranscript.FullTranscriptPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	buildFull := func(prompt, extra string) []byte {
		var b strings.Builder
		fmt.Fprintf(&b, `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`+"\n", created, seg)
		fmt.Fprintf(&b, `{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m1","content":%q}`+"\n", created, prompt)
		fmt.Fprintf(&b, `{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`+"\n", created, seg+seg+seg)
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
	tUnsettled := fullInfo.ModTime().Add(200 * time.Millisecond)
	target := parseTarget()
	state1, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, nil, tUnsettled)
	if !ok || state1 == nil || target.Content() != promptV1 {
		t.Fatalf("cold restore failed: ok=%v", ok)
	}

	// Unsettled poll with unchanged size == scannedEnd must reuse state1 directly.
	target = parseTarget()
	state2, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state1, tUnsettled.Add(100*time.Millisecond))
	if !ok || state2 != state1 || target.Content() != promptV1 {
		t.Fatalf("unsettled same-size full restore should reuse state1: ok=%v same=%v", ok, state2 == state1)
	}
	if !state2.Unchanged(root, fullInfo, tUnsettled.Add(150*time.Millisecond)) {
		t.Fatal("Unchanged should report true on unsettled unchanged full export")
	}

	// Rewrite the 25%-offset USER_INPUT in place and append a new line.
	f, err := os.OpenFile(fullPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	extra := fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"tail"}`+"\n", created)
	if _, err := f.WriteAt(buildFull(promptV2, extra), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	fullInfo, err = root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		t.Fatal(err)
	}

	t1 := fullInfo.ModTime().Add(100 * time.Millisecond)
	target = parseTarget()
	state3, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state2, t1)
	if !ok || state3 == nil {
		t.Fatalf("incremental extend failed: ok=%v", ok)
	}
	// While still unsettled, Unchanged is true; once settled, Unchanged MUST become false so settled re-verification runs.
	if !state3.Unchanged(root, fullInfo, fullInfo.ModTime().Add(200*time.Millisecond)) {
		t.Fatal("expected Unchanged=true while unsettled after append")
	}
	tSettled := fullInfo.ModTime().Add(2 * time.Second)
	if state3.Unchanged(root, fullInfo, tSettled) {
		t.Fatal("expected Unchanged=false once settled on unverified append")
	}
	target = parseTarget()
	state4, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, state3, tSettled)
	if !ok || state4 == nil || target.Content() != promptV2 {
		t.Fatalf("settled re-verification must pick up 25%%-offset rewrite: ok=%v got=%q", ok, target.Content())
	}
}

func TestReadMetaExportRetriedWarningPreservesThinkingAndToolBytes(t *testing.T) {
	dir := t.TempDir()
	brainDir := filepath.Join(dir, "brain", benchConvID)
	logsDir := filepath.Join(brainDir, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Second)
	thinking := strings.Repeat("deep reasoning trace ", 80) // > 1.6 KiB, slimmed to "x" in meta mode
	fileBody := strings.Repeat("generated code line\n", 100)
	var b strings.Builder
	fmt.Fprintf(&b, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"content":"Retry me."}`+"\n", t0.Format(time.RFC3339Nano))
	fmt.Fprintf(&b, `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":500,"output_tokens":40,"thinking":%q,"content":"⚠ NOT_FOUND (code 404): Requested entity was not found.","tool_calls":[{"name":"write_file","args":{"Path":"/tmp/a.go","Content":%q}}]}`+"\n",
		t1.Format(time.RFC3339Nano), thinking, fileBody)
	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(transcriptPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	retryJSON := fmt.Sprintf(`{"version":1,"retries":[{"recovery":"continue","base":-1,"inputCount":1,"text":"Retry me.","startedAt":%d,"retriedAt":%d,"endedAt":null}]}`,
		t0.UnixMilli(), t1.Add(time.Second).UnixMilli())
	if err := os.WriteFile(filepath.Join(brainDir, agyinput.RetryFileName), []byte(retryJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	retries := agyinput.ReadRetries(root)
	if retries == nil || len(retries.Markers()) != 1 {
		t.Fatalf("ReadRetries = %+v, want 1 marker", retries)
	}

	metaSteps, _, _, _, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, nil, nil, info.ModTime().Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	fullSteps, _ := agytranscript.ParseSteps([]byte(b.String()), benchConvID)

	metaPrepared := agytranscript.PrepareInputs(metaSteps, nil, retries)
	fullPrepared := agytranscript.PrepareInputs(fullSteps, nil, retries)
	if metaPrepared[1].Content() != "" || fullPrepared[1].Content() != "" {
		t.Fatalf("expected warning planner content to be cleared: meta=%q full=%q", metaPrepared[1].Content(), fullPrepared[1].Content())
	}

	metaUsage := agytranscript.ExtractUsage(metaPrepared)
	fullUsage := agytranscript.ExtractUsage(fullPrepared)
	if metaUsage.ContextStats() != fullUsage.ContextStats() {
		t.Fatalf("warning planner context stats diverged after slimming:\nmeta=%+v\nfull=%+v", metaUsage.ContextStats(), fullUsage.ContextStats())
	}
	if metaUsage.ContextStats().ConversationBytes < int64(len(thinking)) {
		t.Fatalf("ConversationBytes=%d lost real thinking bytes (thinking len=%d)", metaUsage.ContextStats().ConversationBytes, len(thinking))
	}
}
