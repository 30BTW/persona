package transcript_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

const benchConvID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

func writeActiveAgyBenchFixture(tb testing.TB, compactSteps, fullPadBytes int) (string, string, string, int) {
	tb.Helper()
	dir := tb.TempDir()
	logsDir := filepath.Join(dir, "brain", benchConvID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		tb.Fatal(err)
	}
	created := "2026-12-20T10:00:00Z"
	middle := strings.Repeat("detailed-context-payload-segment-", 200)
	fullPrompt := "Prompt head\n" + middle + "\nPrompt tail"
	preview := fmt.Sprintf("Prompt head\n<truncated %d bytes>\nPrompt tail", len(middle)+2)

	compactPath := filepath.Join(logsDir, "transcript.jsonl")
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")

	var compactBuf, fullBuf bytes.Buffer
	compactBody := strings.Repeat("compact-output-line ", 120)
	fullBody := strings.Repeat("full-tool-output-payload-bytes ", max(1, fullPadBytes/31))

	userSeq := compactSteps / 2
	for i := range compactSteps {
		if i == userSeq {
			fmt.Fprintf(&compactBuf,
				`{"step_index":%d,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"msg-turn","content":%q,"truncated_fields":["content"]}`+"\n",
				i, created, preview,
			)
			fmt.Fprintf(&fullBuf,
				`{"step_index":%d,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"msg-turn","content":%q}`+"\n",
				i, created, fullPrompt,
			)
			continue
		}
		if i%2 == 0 {
			fmt.Fprintf(&compactBuf,
				`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":%d,"output_tokens":15,"cache_read_tokens":200,"content":%q}`+"\n",
				i, created, 2000+i, compactBody,
			)
			fmt.Fprintf(&fullBuf,
				`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":%d,"output_tokens":15,"cache_read_tokens":200,"content":%q}`+"\n",
				i, created, 2000+i, compactBody,
			)
		} else {
			fmt.Fprintf(&compactBuf,
				`{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n",
				i, created, compactBody,
			)
			fmt.Fprintf(&fullBuf,
				`{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n",
				i, created, fullBody,
			)
		}
	}
	if err := os.WriteFile(compactPath, compactBuf.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(fullPath, fullBuf.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	return dir, compactPath, fullPath, compactSteps
}

// BenchmarkAgyMetaActiveAppendBaseline measures the legacy full-file read path on an active
// transcript (~4 MB compact, ~12 MB full) with a truncated latest USER_INPUT on each append poll.
func BenchmarkAgyMetaActiveAppendBaseline(b *testing.B) {
	dir, compactPath, fullPath, nextStep := writeActiveAgyBenchFixture(b, 1500, 12000)
	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	compactF, err := os.OpenFile(compactPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer compactF.Close()
	fullF, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer fullF.Close()

	b.ReportAllocs()
	b.ResetTimer()
	var totalBytesRead int64
	step := nextStep
	for b.Loop() {
		line := fmt.Sprintf(
			`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T10:05:00Z","model":"gemini-3-pro","input_tokens":5000,"output_tokens":20,"content":"appended planner reply %d"}`+"\n",
			step, step,
		)
		step++
		if _, err := compactF.WriteString(line); err != nil {
			b.Fatal(err)
		}
		if _, err := fullF.WriteString(line); err != nil {
			b.Fatal(err)
		}
		raw, err := root.ReadFile(agytranscript.TranscriptPath)
		if err != nil {
			b.Fatal(err)
		}
		totalBytesRead += int64(len(raw))
		end := bytes.LastIndexByte(raw, '\n') + 1
		steps := agytranscript.ParseStepsMeta(raw[:end], benchConvID)
		idx := agytranscript.TruncatedTurnInput(steps)
		if idx < 0 {
			b.Fatal("expected truncated turn input")
		}
		fullInfo, err := root.Lstat(agytranscript.FullTranscriptPath)
		if err != nil {
			b.Fatal(err)
		}
		full, _, _, err := agytranscript.ReadExport(root, agytranscript.FullTranscriptPath, fullInfo, benchConvID, nil, *agytranscript.NewAgyRevision(), time.Now(), false)
		if err != nil {
			b.Fatal(err)
		}
		totalBytesRead += fullInfo.Size()
		if !agytranscript.RestoreFullText(steps[idx:idx+1], full.Fold().Steps(), nil) {
			b.Fatal("expected full text restore")
		}
	}
	b.ReportMetric(float64(totalBytesRead)/float64(b.N), "read-B/op")
}

// BenchmarkAgyMetaActiveAppendIncremental measures the optimized incremental metadata reader
// and cached/streaming full-input restoration on the exact same active append workload.
func BenchmarkAgyMetaActiveAppendIncremental(b *testing.B) {
	dir, compactPath, fullPath, nextStep := writeActiveAgyBenchFixture(b, 1500, 12000)
	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	compactF, err := os.OpenFile(compactPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer compactF.Close()
	fullF, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer fullF.Close()

	// Warm initial fold & full-input cache (first poll of an active conversation).
	now := time.Now()
	compactInfo, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		b.Fatal(err)
	}
	steps, metaFold, _, _, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, compactInfo, benchConvID, nil, nil, now)
	if err != nil {
		b.Fatal(err)
	}
	idx := agytranscript.TruncatedTurnInput(steps)
	if idx < 0 {
		b.Fatal("expected truncated turn input")
	}
	fullInfo, err := root.Lstat(agytranscript.FullTranscriptPath)
	if err != nil {
		b.Fatal(err)
	}
	target := steps[idx]
	fullState, ok := agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, nil, now)
	if !ok || fullState == nil {
		b.Fatal("warmup full restore failed")
	}

	b.ReportAllocs()
	b.ResetTimer()
	var totalBytesRead int64
	step := nextStep
	for b.Loop() {
		line := fmt.Sprintf(
			`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T10:05:00Z","model":"gemini-3-pro","input_tokens":5000,"output_tokens":20,"content":"appended planner reply %d"}`+"\n",
			step, step,
		)
		step++
		if _, err := compactF.WriteString(line); err != nil {
			b.Fatal(err)
		}
		if _, err := fullF.WriteString(line); err != nil {
			b.Fatal(err)
		}
		compactInfo, err = root.Stat(agytranscript.TranscriptPath)
		if err != nil {
			b.Fatal(err)
		}
		steps, metaFold, _, _, err = agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, compactInfo, benchConvID, metaFold, nil, now)
		if err != nil {
			b.Fatal(err)
		}
		// Head anchor + tail anchor + appended line.
		totalBytesRead += int64(2*agytranscript.AppendAnchor + len(line))
		idx = agytranscript.TruncatedTurnInput(steps)
		if idx < 0 {
			b.Fatal("expected truncated turn input")
		}
		fullInfo, err = root.Lstat(agytranscript.FullTranscriptPath)
		if err != nil {
			b.Fatal(err)
		}
		target = steps[idx]
		fullState, ok = agytranscript.RestoreTurnInputFromFull(root, fullInfo, benchConvID, &target, nil, fullState, now)
		if !ok || fullState == nil {
			b.Fatal("incremental full restore failed")
		}
		totalBytesRead += int64(3*agytranscript.AppendAnchor + len(line))
	}
	b.ReportMetric(float64(totalBytesRead)/float64(b.N), "read-B/op")
}

func writeRealisticLongAgyTranscript(tb testing.TB, dir, convID string, steps int) (string, int64) {
	tb.Helper()
	logsDir := filepath.Join(dir, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		tb.Fatal(err)
	}
	created := "2026-12-20T10:00:00Z"
	thinkingPad := strings.Repeat("reasoning-trace-token ", 40) // ~880 B
	codePad := strings.Repeat("func step() { return }\n", 80)   // ~1840 B
	toolOutPad := strings.Repeat("file-content-line-output\n", 90)
	var buf bytes.Buffer
	buf.Grow(steps * 2400)
	fmt.Fprintf(&buf, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":%q,"client_msg_id":"m0","content":"investigate performance"}`+"\n", created)
	for i := 1; i < steps; i++ {
		if i%2 == 1 {
			fmt.Fprintf(&buf,
				`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-3-pro","input_tokens":%d,"output_tokens":40,"cache_read_tokens":1000,"thinking":%q,"content":"updating file","tool_calls":[{"name":"default_api:write_file","args":{"Path":"/workspace/file_%d.go","Content":%q}}]}`+"\n",
				i, created, 2000+i, thinkingPad, i, codePad,
			)
		} else {
			fmt.Fprintf(&buf,
				`{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n",
				i, created, toolOutPad,
			)
		}
	}
	path := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	return path, int64(buf.Len())
}

// BenchmarkAgyMetaUnsettledSameSizePoll measures polling a ~39 MB / 14k-step transcript
// during the unsettled window when file size has not grown (size == last.length).
func BenchmarkAgyMetaUnsettledSameSizePoll(b *testing.B) {
	dir := b.TempDir()
	_, fileSize := writeRealisticLongAgyTranscript(b, dir, benchConvID, 14000)
	root, err := agytranscript.Brain(dir, benchConvID)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	info, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		b.Fatal(err)
	}
	now := info.ModTime().Add(200 * time.Millisecond)
	_, fold, _, _, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, nil, nil, now)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	var totalBytesRead int64
	for b.Loop() {
		_, next, _, unchanged, err := agytranscript.ReadMetaExport(root, agytranscript.TranscriptPath, info, benchConvID, fold, nil, now)
		if err != nil {
			b.Fatal(err)
		}
		if unchanged {
			totalBytesRead += int64(3 * agytranscript.AppendAnchor)
		} else {
			totalBytesRead += fileSize
		}
		fold = next
	}
	b.ReportMetric(float64(fileSize), "file-B")
	b.ReportMetric(float64(totalBytesRead)/float64(b.N), "read-B/op")
}

func benchmarkAgyMetaMultiLongConversations(b *testing.B, numConvs int) {
	dir := b.TempDir()
	type convState struct {
		id   string
		root *os.Root
		f    *os.File
		step int
	}
	convs := make([]convState, numConvs)
	var totalFileBytes int64
	for i := range numConvs {
		id := fmt.Sprintf("aaaaaaaa-bbbb-4ccc-8ddd-%012d", i+1)
		path, sz := writeRealisticLongAgyTranscript(b, dir, id, 14000)
		totalFileBytes += sz
		root, err := agytranscript.Brain(dir, id)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { root.Close() })
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { f.Close() })
		convs[i] = convState{id: id, root: root, f: f, step: 14000}
	}

	cache := agytranscript.NewMetaFoldCache(agytranscript.MetaFoldCacheMaxEntries, agytranscript.MetaFoldCacheMaxBytes)
	now := time.Now()
	for i := range convs {
		info, err := convs[i].root.Stat(agytranscript.TranscriptPath)
		if err != nil {
			b.Fatal(err)
		}
		_, fold, _, _, err := agytranscript.ReadMetaExport(convs[i].root, agytranscript.TranscriptPath, info, convs[i].id, cache.Get(convs[i].id), nil, now)
		if err != nil {
			b.Fatal(err)
		}
		cache.Put(convs[i].id, fold)
	}
	runtime.GC()

	b.ReportAllocs()
	b.ResetTimer()
	var totalBytesRead int64
	idx := 0
	for b.Loop() {
		c := &convs[idx%numConvs]
		idx++
		line := fmt.Sprintf(`{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T10:05:00Z","model":"gemini-3-pro","input_tokens":5000,"output_tokens":20,"content":"reply %d"}`+"\n", c.step, c.step)
		c.step++
		if _, err := c.f.WriteString(line); err != nil {
			b.Fatal(err)
		}
		info, err := c.root.Stat(agytranscript.TranscriptPath)
		if err != nil {
			b.Fatal(err)
		}
		hadCached := cache.Get(c.id) != nil
		_, fold, _, _, err := agytranscript.ReadMetaExport(c.root, agytranscript.TranscriptPath, info, c.id, cache.Get(c.id), nil, info.ModTime().Add(100*time.Millisecond))
		if err != nil {
			b.Fatal(err)
		}
		if hadCached {
			totalBytesRead += int64(3*agytranscript.AppendAnchor + len(line))
		} else {
			totalBytesRead += info.Size()
		}
		cache.Put(c.id, fold)
	}
	b.StopTimer()
	runtime.GC()
	var mAfter runtime.MemStats
	runtime.ReadMemStats(&mAfter)
	b.ReportMetric(float64(totalFileBytes)/float64(numConvs), "avg-file-B")
	b.ReportMetric(float64(totalBytesRead)/float64(b.N), "read-B/op")
	b.ReportMetric(float64(cache.Bytes())/(1024*1024), "cache-MB")
	b.ReportMetric(float64(cache.Len()), "cache-entries")
	b.ReportMetric(float64(mAfter.HeapAlloc)/(1024*1024), "heap-MB")
}

// BenchmarkAgyMetaMultiLongConversations8 measures rotating 8 active ~39 MB / 14k-step
// conversations through MetaFoldCache with small streaming appends on each poll.
func BenchmarkAgyMetaMultiLongConversations8(b *testing.B) {
	benchmarkAgyMetaMultiLongConversations(b, 8)
}

// BenchmarkAgyMetaMultiLongConversations16 measures rotating 16 active ~39 MB / 14k-step
// conversations through MetaFoldCache with small streaming appends on each poll.
func BenchmarkAgyMetaMultiLongConversations16(b *testing.B) {
	benchmarkAgyMetaMultiLongConversations(b, 16)
}
