package main

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func syntheticLine(t *testing.T, id int, atMs int64, tools int64) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"id":    id,
		"at":    atMs,
		"tools": tools,
		"text":  "confidential-payload",
	})
	if err != nil {
		t.Fatalf("marshal synthetic line: %v", err)
	}
	return append(b, '\n')
}

func syntheticParsers() map[string]ParserFunc {
	p := func(rec map[string]any, state map[string]any, emit EmitFunc) {
		id, _ := StrictInt(rec["id"])
		at, _ := StrictInt(rec["at"])
		tools, _ := StrictInt(rec["tools"])
		emit(intToStr(id), at, "sample", "medium", Counters{
			Steps:     1,
			ToolN:     1,
			ToolSteps: boolToInt64(tools > 0),
			Tools:     tools,
			Multi:     boolToInt64(tools >= 2),
			Peak:      tools,
		})
	}
	return map[string]ParserFunc{
		RuntimeCodex:       p,
		RuntimeClaudeCode:  p,
		RuntimeAntigravity: p,
	}
}

func TestScannerResumePartialRotateCopyOverwriteAndRetention(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "r.jsonl")
	if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	atMs := now.UnixMilli()
	parsers := syntheticParsers()

	lineA := syntheticLine(t, 1, atMs, 1)
	lineB := syntheticLine(t, 2, atMs, 2)

	// Partial trailing line not committed yet
	if err := os.WriteFile(tracePath, append(append([]byte{}, lineA...), lineB[:7]...), 0o600); err != nil {
		t.Fatalf("write partial: %v", err)
	}
	res, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("scan 1: %v", err)
	}
	if res.Steps != 1 {
		t.Fatalf("expected 1 step, got %d", res.Steps)
	}

	// Second scan reads 0 new bytes
	res, err = RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil || res.Bytes != 0 {
		t.Fatalf("expected 0 new bytes, got %d (err=%v)", res.Bytes, err)
	}

	// Append remainder of lineB
	f, err := os.OpenFile(tracePath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := f.Write(lineB[7:]); err != nil {
		f.Close()
		t.Fatalf("append: %v", err)
	}
	f.Close()

	res, err = RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil || res.Bytes != int64(len(lineB)) || res.Steps != 2 {
		t.Fatalf("expected bytes=%d steps=2, got bytes=%d steps=%d err=%v", len(lineB), res.Bytes, res.Steps, err)
	}

	// Rotate to archived_sessions and recreate original with copied history + line 3
	archived := filepath.Join(home, ".codex", "archived_sessions", "r.jsonl")
	if err := os.MkdirAll(filepath.Dir(archived), 0o700); err != nil {
		t.Fatalf("mkdir archived: %v", err)
	}
	if err := os.Rename(tracePath, archived); err != nil {
		t.Fatalf("rename: %v", err)
	}
	lineC := syntheticLine(t, 3, atMs, 3)
	if err := os.WriteFile(tracePath, bytes.Join([][]byte{lineA, lineB, lineC}, nil), 0o600); err != nil {
		t.Fatalf("write recreated: %v", err)
	}
	res, err = RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil || res.Steps != 3 {
		t.Fatalf("expected 3 deduplicated steps, got %d (err=%v)", res.Steps, err)
	}

	// Overwrite file twice with new facts
	if err := os.WriteFile(tracePath, syntheticLine(t, 4, atMs, 4), 0o600); err != nil {
		t.Fatalf("overwrite 4: %v", err)
	}
	res, err = RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil || res.Steps != 4 {
		t.Fatalf("expected 4 steps, got %d (err=%v)", res.Steps, err)
	}

	if err := os.WriteFile(tracePath, syntheticLine(t, 5, atMs, 5), 0o600); err != nil {
		t.Fatalf("overwrite 5: %v", err)
	}
	res, err = RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil || res.Steps != 5 {
		t.Fatalf("expected 5 steps, got %d (err=%v)", res.Steps, err)
	}
	row := res.Snapshot.Rows[0]
	if row.Tools != 15 || row.Peak != 5 {
		t.Fatalf("expected tools=15 peak=5, got tools=%d peak=%d", row.Tools, row.Peak)
	}

	// Verify confidential text never entered state.gob or snapshot JSON
	gobBytes, err := os.ReadFile(filepath.Join(stateDir, "state.gob"))
	if err != nil {
		t.Fatalf("read state.gob: %v", err)
	}
	snapBytes, _ := json.Marshal(res.Snapshot)
	if bytes.Contains(gobBytes, []byte("confidential")) || bytes.Contains(snapBytes, []byte("confidential")) {
		t.Fatalf("confidential prompt text leaked into stored state or snapshot")
	}

	// Verify 0700 state directory permissions
	info, err := os.Stat(stateDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 state dir mode, got %v (err=%v)", info.Mode().Perm(), err)
	}

	// Verify 30-day retention expiration
	res, err = RunLocalScan(home, stateDir, parsers, now.AddDate(0, 0, 30), "UTC", DefaultChunk)
	if err != nil || res.Steps != 0 {
		t.Fatalf("expected 0 steps after 30 days, got %d (err=%v)", res.Steps, err)
	}
}

func TestScannerBadLinesBudgetAndSymlinkSafety(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "r.jsonl")
	if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	atMs := now.UnixMilli()
	content := bytes.Join([][]byte{syntheticLine(t, 1, atMs, 1), []byte("bad\n"), syntheticLine(t, 2, atMs, 2)}, nil)
	if err := os.WriteFile(tracePath, content, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Symlink inside trace root must be ignored
	if err := os.Symlink(tracePath, filepath.Join(filepath.Dir(tracePath), "linked.jsonl")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	parsers := syntheticParsers()
	first, err := RunLocalScan(home, stateDir, parsers, now, "UTC", 5)
	if err != nil {
		t.Fatalf("scan with small budget: %v", err)
	}
	if first.Files != 1 || !first.Partial || first.Steps != 1 {
		t.Fatalf("expected files=1 partial=true steps=1, got %+v", first)
	}

	second, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("second scan: %v", err)
	}
	if second.Partial || second.Steps != 2 || second.Errors != 1 {
		t.Fatalf("expected partial=false steps=2 errors=1, got %+v", second)
	}
}

func TestScannerReadsManagedClaudeProfiles(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	atMs := now.UnixMilli()
	parsers := syntheticParsers()
	writeTrace := func(path string, line []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, line, 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	// Default PERSONA_HOME: <home>/.persona/profiles/<launcher>/projects, read without an explicit profiles root.
	home := t.TempDir()
	profileSession := filepath.Join(home, ".persona", "profiles", "work", "projects", "-repo", "s1.jsonl")
	profileSubagent := filepath.Join(home, ".persona", "profiles", "work", "projects", "-repo", "s1", "subagents", "a1.jsonl")
	writeTrace(profileSession, syntheticLine(t, 1, atMs, 1))
	writeTrace(profileSubagent, syntheticLine(t, 2, atMs, 1))
	// A symlink below a profile trace root is ignored, like under ~/.claude.
	if err := os.Symlink(profileSession, filepath.Join(filepath.Dir(profileSession), "linked.jsonl")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	// A stale profile transcript outside the 30-day window is ignored.
	stale := filepath.Join(home, ".persona", "profiles", "work", "projects", "-repo", "stale.jsonl")
	writeTrace(stale, syntheticLine(t, 3, atMs, 1))
	staleAt := now.AddDate(0, 0, -40)
	if err := os.Chtimes(stale, staleAt, staleAt); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	res, err := RunLocalScan(home, filepath.Join(home, "state"), parsers, now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("RunLocalScan: %v", err)
	}
	if res.Steps != 2 || res.Files != 2 {
		t.Fatalf("expected 2 profile steps and files, got steps=%d files=%d", res.Steps, res.Files)
	}
	if len(res.Snapshot.Rows) != 1 || res.Snapshot.Rows[0].Runtime != RuntimeClaudeCode || res.Snapshot.Rows[0].Steps != 2 {
		t.Fatalf("expected one Claude Code row with 2 steps, got %+v", res.Snapshot.Rows)
	}

	// A custom PERSONA_HOME: the node worker derives <persona home>/profiles from its node-plugins data directory.
	personaHome := t.TempDir()
	customSession := filepath.Join(personaHome, "profiles", "claude-max", "projects", "-repo", "s2.jsonl")
	writeTrace(customSession, syntheticLine(t, 4, atMs, 1))
	dataDir := filepath.Join(personaHome, "node-plugins", "model-vitals", "data")
	worker := newNodeWorker(t.TempDir(), dataDir, configSpec{Timezone: "UTC"})
	worker.now = func() time.Time { return now }
	worker.parsers = parsers
	snap, err := worker.sync(nodeSyncParams{Timezone: "UTC"})
	if err != nil {
		t.Fatalf("worker sync: %v", err)
	}
	if len(snap.Rows) != 1 || snap.Rows[0].Runtime != RuntimeClaudeCode || snap.Rows[0].Steps != 1 {
		t.Fatalf("expected one Claude Code step from the managed profile, got %+v", snap.Rows)
	}
}

func TestScannerDayCutAndSafeLabels(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "r.jsonl")
	if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC).UnixMilli()
	content := append(syntheticLine(t, 1, midnight, 1), syntheticLine(t, 2, midnight-1, 1)...)
	if err := os.WriteFile(tracePath, content, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	res, err := RunLocalScan(home, stateDir, syntheticParsers(), now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("scan day cut: %v", err)
	}
	if res.Groups != 2 {
		t.Fatalf("expected 2 daily groups across midnight boundary, got %d", res.Groups)
	}

	if got := SafeLabel("High", true); got != "high" {
		t.Fatalf("expected effort high, got %q", got)
	}
	if got := SafeLabel("claude@20261220", false); got != "claude@20261220" {
		t.Fatalf("expected version-dated model preserved, got %q", got)
	}
	if got := SafeLabel("user@example.com", false); got != UnknownLabel {
		t.Fatalf("expected email rejected, got %q", got)
	}
	if got := SafeLabel("sk-secret12345", false); got != UnknownLabel {
		t.Fatalf("expected key-prefixed label rejected, got %q", got)
	}
}

func TestScannerOversizedLineRecoversWithoutSwallowingNextRecord(t *testing.T) {
	for _, extra := range []int{1, 100000} {
		t.Run("extra="+strconv.Itoa(extra), func(t *testing.T) {
			home := t.TempDir()
			stateDir := filepath.Join(home, "state")
			tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "r.jsonl")
			if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}

			now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
			atMs := now.UnixMilli()

			// Build one JSONL record whose total byte length (including '\n') is MaxLineBytes+extra.
			prefix := `{"id":1,"pad":"`
			suffix := "\"}\n"
			pad := MaxLineBytes + extra - len(prefix) - len(suffix)
			if pad <= 0 {
				t.Fatalf("bad pad length %d", pad)
			}
			oversized := prefix + strings.Repeat("x", pad) + suffix
			if len(oversized) != MaxLineBytes+extra {
				t.Fatalf("oversized line length = %d, want %d", len(oversized), MaxLineBytes+extra)
			}
			valid := syntheticLine(t, 2, atMs, 1)
			if err := os.WriteFile(tracePath, append([]byte(oversized), valid...), 0o600); err != nil {
				t.Fatalf("write trace: %v", err)
			}

			res, err := RunLocalScan(home, stateDir, syntheticParsers(), now, "UTC", DefaultChunk)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if res.Steps != 1 {
				t.Fatalf("expected the valid record after the oversized line to be parsed (steps=1), got steps=%d groups=%d errors=%d",
					res.Steps, res.Groups, res.Errors)
			}
			if res.Errors < 1 {
				t.Fatalf("expected at least one bad-line error, got errors=%d", res.Errors)
			}
		})
	}
}

func TestScannerOversizedUnterminatedLineRespectsBudget(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "giant.jsonl")
	if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

	const fileSize = MaxLineBytes + (4 << 20)
	buf := bytes.Repeat([]byte("x"), fileSize)
	if err := os.WriteFile(tracePath, buf, 0o600); err != nil {
		t.Fatalf("write giant file: %v", err)
	}
	_ = os.Chtimes(tracePath, now, now)

	const tightBudget = MaxLineBytes + (512 << 10)
	res, err := RunLocalScan(home, stateDir, syntheticParsers(), now, "UTC", tightBudget)
	if err != nil {
		t.Fatalf("RunLocalScan: %v", err)
	}
	if !res.Partial {
		t.Fatalf("oversized unterminated line exceeding budget must set Partial=true, got %+v", res)
	}
	if res.Bytes < tightBudget {
		t.Fatalf("oversized unterminated line must account for read bytes against budget: bytes=%d want>=%d", res.Bytes, tightBudget)
	}
}

func TestStateFilesRejectSymlinksAndHealCorruptedFacts(t *testing.T) {
	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		validHub := hubState{
			Version: 1,
			Machines: map[string]machineRecord{
				"m-secret": {ID: "m-secret", Name: "Secret"},
			},
		}
		raw, _ := json.Marshal(validHub)
		if err := os.WriteFile(target, raw, 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		hubDir := filepath.Join(dir, "hub")
		if err := os.MkdirAll(hubDir, 0o700); err != nil {
			t.Fatalf("mkdir hub: %v", err)
		}
		if err := os.Symlink(target, filepath.Join(hubDir, hubStateFileName)); err != nil {
			t.Fatalf("symlink hub-state: %v", err)
		}
		loadedHub := loadHubState(hubDir)
		if len(loadedHub.Machines) != 0 {
			t.Fatalf("loadHubState followed symlink and loaded external state: %+v", loadedHub.Machines)
		}

		gobTarget := filepath.Join(dir, "external.gob")
		var gobBuf bytes.Buffer
		_ = gob.NewEncoder(&gobBuf).Encode(&NodeStore{
			Version: 1,
			Cursors: map[string]Cursor{},
			Facts: map[string]Fact{
				"ext": {Runtime: RuntimeCodex, Model: "leaked", Effort: "high", AtMs: time.Now().UnixMilli(), Counters: Counters{Steps: 1}},
			},
		})
		if err := os.WriteFile(gobTarget, gobBuf.Bytes(), 0o600); err != nil {
			t.Fatalf("write gobTarget: %v", err)
		}
		nodeDir := filepath.Join(dir, "node")
		if err := os.MkdirAll(nodeDir, 0o700); err != nil {
			t.Fatalf("mkdir node: %v", err)
		}
		if err := os.Symlink(gobTarget, filepath.Join(nodeDir, "state.gob")); err != nil {
			t.Fatalf("symlink state.gob: %v", err)
		}
		if st, err := loadNodeStore(filepath.Join(nodeDir, "state.gob")); err == nil && len(st.Facts) > 0 {
			t.Fatalf("loadNodeStore followed symlink and loaded external facts: %+v", st.Facts)
		}

		outside := filepath.Join(dir, "outside.txt")
		if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		lockDir := filepath.Join(dir, "lockdir")
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			t.Fatalf("mkdir lockdir: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(lockDir, "scan.lock")); err != nil {
			t.Fatalf("symlink scan.lock: %v", err)
		}
		if f, err := acquireScanLock(lockDir); err == nil {
			releaseScanLock(f)
			t.Fatalf("acquireScanLock followed symlinked scan.lock")
		}
	}

	home := t.TempDir()
	stateDir := filepath.Join(home, "state-heal")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "heal.jsonl")
	if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
		t.Fatalf("mkdir trace: %v", err)
	}
	if err := os.WriteFile(tracePath, syntheticLine(t, 1, now.UnixMilli(), 1), 0o600); err != nil {
		t.Fatalf("write trace: %v", err)
	}
	_ = os.Chtimes(tracePath, now, now)

	resolvedTrace, err := filepath.EvalSymlinks(tracePath)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	info, err := os.Stat(resolvedTrace)
	if err != nil {
		t.Fatalf("stat trace: %v", err)
	}
	inode, _ := fileInodeKey(resolvedTrace, info)
	emptyFP, _ := fileFingerprint(nil, 0)

	corrupt := &NodeStore{
		Version: 1,
		Cursors: map[string]Cursor{
			UID(RuntimeCodex, resolvedTrace): {
				Inode:       inode,
				Pos:         -10,
				Fingerprint: emptyFP,
				SeenUnix:    now.Unix(),
				Bad:         -5,
			},
		},
		Facts: map[string]Fact{
			"poison": {
				Runtime:  RuntimeCodex,
				Model:    "sample",
				Effort:   "medium",
				AtMs:     now.UnixMilli(),
				Counters: Counters{Steps: 1, TTFTN: 1, TTFTMs: 0},
			},
		},
	}
	if err := saveNodeStore(stateDir, corrupt); err != nil {
		t.Fatalf("save corrupt store: %v", err)
	}

	res, err := RunLocalScan(home, stateDir, syntheticParsers(), now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("RunLocalScan with corrupted store: %v", err)
	}
	if res.Errors != 0 {
		t.Fatalf("corrupted negative cursor should self-heal without scan error, got errors=%d", res.Errors)
	}
	if len(res.Snapshot.Rows) != 1 || res.Snapshot.Rows[0].Steps != 1 || !countersConsistent(res.Snapshot.Rows[0].Counters) {
		t.Fatalf("corrupted cached fact poisoned scan output: %+v", res.Snapshot.Rows)
	}
}

func TestScannerOversizedLineResumesAcrossScanBudgets(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	atMs := now.UnixMilli()
	parsers := syntheticParsers()

	t.Run("multi_round_skip_and_unblock_other_files", func(t *testing.T) {
		home := t.TempDir()
		stateDir := filepath.Join(home, "state")
		dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "27")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		// File A (newer): valid record 1, oversized line (~19 MiB) whose tail contains
		// a decoy valid JSON object right before '\n', followed by valid record 2.
		// File B (older): valid record 3 that must not be permanently starved by File A.
		fileA := filepath.Join(dir, "a-giant.jsonl")
		fileB := filepath.Join(dir, "b-other.jsonl")

		line1 := syntheticLine(t, 1, atMs, 1)
		decoyTail := syntheticLine(t, 999, atMs, 9) // must be discarded as part of oversized line
		prefix := `{"id":500,"pad":"`
		padLen := MaxLineBytes + (3 << 20) - len(prefix) - len(decoyTail)
		var contentA bytes.Buffer
		contentA.Write(line1)
		contentA.WriteString(prefix)
		contentA.Write(bytes.Repeat([]byte("x"), padLen))
		contentA.Write(decoyTail) // ends with '\n'
		contentA.Write(syntheticLine(t, 2, atMs, 2))

		if err := os.WriteFile(fileA, contentA.Bytes(), 0o600); err != nil {
			t.Fatalf("write fileA: %v", err)
		}
		if err := os.WriteFile(fileB, syntheticLine(t, 3, atMs, 3), 0o600); err != nil {
			t.Fatalf("write fileB: %v", err)
		}
		_ = os.Chtimes(fileA, now, now)
		_ = os.Chtimes(fileB, now.Add(-time.Minute), now.Add(-time.Minute))

		const tightBudget = MaxLineBytes + (512 << 10)
		var last *ScanSummary
		for round := 1; round <= 6; round++ {
			res, err := RunLocalScan(home, stateDir, parsers, now, "UTC", tightBudget)
			if err != nil {
				t.Fatalf("round %d: RunLocalScan: %v", round, err)
			}
			last = res
			if !res.Partial {
				break
			}
		}
		if last == nil || last.Partial {
			t.Fatalf("expected scan to complete across bounded rounds without livelock, got %+v", last)
		}
		if last.Steps != 3 {
			t.Fatalf("expected 3 valid steps (id 1, 2, 3; decoy tail 999 discarded), got steps=%d rows=%+v", last.Steps, last.Snapshot.Rows)
		}
		if last.Errors != 1 {
			t.Fatalf("expected oversized line counted exactly once as bad error, got errors=%d", last.Errors)
		}
		if len(last.Snapshot.Rows) != 1 || last.Snapshot.Rows[0].Tools != 6 || last.Snapshot.Rows[0].Peak != 3 {
			t.Fatalf("unexpected aggregated counters (decoy tail may have leaked): %+v", last.Snapshot.Rows)
		}
	})

	t.Run("truncate_and_rotate_reset_skip_state", func(t *testing.T) {
		home := t.TempDir()
		stateDir := filepath.Join(home, "state")
		dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "27")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		tracePath := filepath.Join(dir, "reset.jsonl")

		// Write an unterminated oversized line larger than tightBudget so scan 1 stops mid-skip.
		if err := os.WriteFile(tracePath, bytes.Repeat([]byte("z"), MaxLineBytes+(3<<20)), 0o600); err != nil {
			t.Fatalf("write oversized: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)

		const tightBudget = MaxLineBytes + (512 << 10)
		res1, err := RunLocalScan(home, stateDir, parsers, now, "UTC", tightBudget)
		if err != nil {
			t.Fatalf("scan 1: %v", err)
		}
		if !res1.Partial {
			t.Fatalf("expected scan 1 Partial=true, got %+v", res1)
		}

		// Truncate in place with a short valid record: must reset skip state and parse id=10.
		if err := os.WriteFile(tracePath, syntheticLine(t, 10, atMs, 4), 0o600); err != nil {
			t.Fatalf("truncate overwrite: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)
		res2, err := RunLocalScan(home, stateDir, parsers, now, "UTC", tightBudget)
		if err != nil {
			t.Fatalf("scan 2 after truncate: %v", err)
		}
		if res2.Partial || res2.Steps != 1 || res2.Errors != 0 {
			t.Fatalf("expected clean reset after truncate (partial=false steps=1 errors=0), got %+v", res2)
		}

		// Re-enter mid-skip state, then rotate (remove + recreate) with a valid file.
		if err := os.WriteFile(tracePath, bytes.Repeat([]byte("q"), MaxLineBytes+(3<<20)), 0o600); err != nil {
			t.Fatalf("write oversized 2: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)
		res3, err := RunLocalScan(home, stateDir, parsers, now, "UTC", tightBudget)
		if err != nil || !res3.Partial {
			t.Fatalf("scan 3 expected Partial=true, got %+v (err=%v)", res3, err)
		}
		if err := os.Remove(tracePath); err != nil {
			t.Fatalf("remove for rotate: %v", err)
		}
		if err := os.WriteFile(tracePath, syntheticLine(t, 11, atMs, 5), 0o600); err != nil {
			t.Fatalf("write rotated: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)
		res4, err := RunLocalScan(home, stateDir, parsers, now, "UTC", tightBudget)
		if err != nil {
			t.Fatalf("scan 4 after rotate: %v", err)
		}
		if res4.Partial || res4.Steps != 2 || res4.Errors != 0 {
			t.Fatalf("expected clean reset after rotate (partial=false steps=2 errors=0), got %+v", res4)
		}
	})

	t.Run("legacy_gob_cursor_backward_compat", func(t *testing.T) {
		type legacyCursor struct {
			Inode       string
			Pos         int64
			Fingerprint string
			StateJSON   []byte
			SeenUnix    int64
			Bad         int64
		}
		type legacyNodeStore struct {
			Version int
			Cursors map[string]legacyCursor
			Facts   map[string]Fact
		}

		home := t.TempDir()
		stateDir := filepath.Join(home, "state")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatalf("mkdir stateDir: %v", err)
		}
		tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "legacy.jsonl")
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
			t.Fatalf("mkdir trace: %v", err)
		}
		line1 := syntheticLine(t, 21, atMs, 1)
		line2 := syntheticLine(t, 22, atMs, 2)
		if err := os.WriteFile(tracePath, append(append([]byte{}, line1...), line2...), 0o600); err != nil {
			t.Fatalf("write trace: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)
		resolved, err := filepath.EvalSymlinks(tracePath)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		f, err := os.Open(resolved)
		if err != nil {
			t.Fatalf("open trace: %v", err)
		}
		info, _ := f.Stat()
		inode, _ := fileInodeKey(resolved, info)
		fp, err := fileFingerprint(f, int64(len(line1)))
		f.Close()
		if err != nil {
			t.Fatalf("fingerprint: %v", err)
		}

		legacy := legacyNodeStore{
			Version: 1,
			Cursors: map[string]legacyCursor{
				UID(RuntimeCodex, resolved): {
					Inode:       inode,
					Pos:         int64(len(line1)),
					Fingerprint: fp,
					StateJSON:   []byte(`{}`),
					SeenUnix:    now.Unix(),
					Bad:         0,
				},
			},
			Facts: map[string]Fact{
				UID(RuntimeCodex, "21"): {
					Runtime:  RuntimeCodex,
					Model:    "sample",
					Effort:   "medium",
					AtMs:     atMs,
					Counters: Counters{Steps: 1, ToolN: 1, ToolSteps: 1, Tools: 1, Peak: 1},
				},
			},
		}
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(&legacy); err != nil {
			t.Fatalf("encode legacy store: %v", err)
		}
		if err := writeAtomicFile(filepath.Join(stateDir, "state.gob"), buf.Bytes(), 0o600); err != nil {
			t.Fatalf("write legacy state.gob: %v", err)
		}

		res, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
		if err != nil {
			t.Fatalf("RunLocalScan with legacy state.gob: %v", err)
		}
		if res.Bytes != int64(len(line2)) || res.Steps != 2 {
			t.Fatalf("expected legacy cursor to resume at line2 (bytes=%d steps=2), got bytes=%d steps=%d",
				len(line2), res.Bytes, res.Steps)
		}
	})

	t.Run("unterminated_oversized_append_later", func(t *testing.T) {
		home := t.TempDir()
		stateDir := filepath.Join(home, "state")
		tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "append.jsonl")
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		// Write an unterminated oversized line smaller than budget so scan 1 reaches EOF mid-line.
		if err := os.WriteFile(tracePath, bytes.Repeat([]byte("a"), MaxLineBytes+1024), 0o600); err != nil {
			t.Fatalf("write initial oversized: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)

		res1, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
		if err != nil {
			t.Fatalf("scan 1: %v", err)
		}
		if res1.Partial || res1.Steps != 0 || res1.Errors != 1 {
			t.Fatalf("scan 1 expected partial=false steps=0 errors=1, got %+v", res1)
		}

		// Rescan with no new bytes must read 0 bytes and keep error count stable.
		res2, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
		if err != nil {
			t.Fatalf("scan 2: %v", err)
		}
		if res2.Bytes != 0 || res2.Partial || res2.Errors != 1 {
			t.Fatalf("scan 2 expected bytes=0 partial=false errors=1, got %+v", res2)
		}

		// Producer appends decoy JSON completing the oversized line, then a real record.
		f, err := os.OpenFile(tracePath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatalf("open append: %v", err)
		}
		_, err = f.Write(append(syntheticLine(t, 888, atMs, 8), syntheticLine(t, 31, atMs, 2)...))
		f.Close()
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)

		res3, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
		if err != nil {
			t.Fatalf("scan 3: %v", err)
		}
		if res3.Partial || res3.Steps != 1 || res3.Errors != 1 {
			t.Fatalf("scan 3 expected decoy discarded and id=31 parsed (steps=1 errors=1), got %+v", res3)
		}
		if len(res3.Snapshot.Rows) != 1 || res3.Snapshot.Rows[0].Tools != 2 {
			t.Fatalf("unexpected rows after resumed skip: %+v", res3.Snapshot.Rows)
		}
	})

	t.Run("corrupted_zero_pos_discarding_cursor_healed", func(t *testing.T) {
		home := t.TempDir()
		stateDir := filepath.Join(home, "state")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatalf("mkdir stateDir: %v", err)
		}
		tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "heal-skip.jsonl")
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
			t.Fatalf("mkdir trace: %v", err)
		}
		if err := os.WriteFile(tracePath, syntheticLine(t, 41, atMs, 3), 0o600); err != nil {
			t.Fatalf("write trace: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)
		resolved, err := filepath.EvalSymlinks(tracePath)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		info, _ := os.Stat(resolved)
		inode, _ := fileInodeKey(resolved, info)
		emptyFP, _ := fileFingerprint(nil, 0)

		corrupt := &NodeStore{
			Version: 1,
			Cursors: map[string]Cursor{
				UID(RuntimeCodex, resolved): {
					Inode:          inode,
					Pos:            0,
					Fingerprint:    emptyFP,
					SeenUnix:       now.Unix(),
					Bad:            0,
					DiscardingLine: true,
				},
			},
			Facts: map[string]Fact{},
		}
		if err := saveNodeStore(stateDir, corrupt); err != nil {
			t.Fatalf("save corrupt store: %v", err)
		}

		res, err := RunLocalScan(home, stateDir, parsers, now, "UTC", DefaultChunk)
		if err != nil {
			t.Fatalf("RunLocalScan: %v", err)
		}
		if res.Steps != 1 || res.Errors != 0 {
			t.Fatalf("corrupted Pos=0 DiscardingLine=true cursor must self-heal and parse first line, got %+v", res)
		}
	})

	t.Run("parser_state_preserved_across_multi_round_skip", func(t *testing.T) {
		home := t.TempDir()
		stateDir := filepath.Join(home, "state")
		tracePath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "codex-state.jsonl")
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		var buf bytes.Buffer
		writeJSONL(&buf, map[string]any{
			"type":      "session_meta",
			"timestamp": now.Add(-2 * time.Minute).Format(time.RFC3339Nano),
			"payload":   map[string]any{"id": "sess-node-a"},
		})
		writeJSONL(&buf, map[string]any{
			"type":      "turn_context",
			"timestamp": now.Add(-time.Minute).Format(time.RFC3339Nano),
			"payload":   map[string]any{"turn_id": "turn-1", "model": "gpt-5-codex", "effort": "high"},
		})
		buf.Write(bytes.Repeat([]byte("p"), MaxLineBytes+(3<<20)))
		buf.WriteByte('\n')
		writeJSONL(&buf, map[string]any{
			"type":      "event_msg",
			"timestamp": now.Format(time.RFC3339Nano),
			"payload": map[string]any{
				"type":    "token_count",
				"turn_id": "turn-1",
				"info": map[string]any{
					"last_token_usage":  map[string]any{"output_tokens": 120},
					"total_token_usage": map[string]any{"output_tokens": 120},
				},
			},
		})
		if err := os.WriteFile(tracePath, buf.Bytes(), 0o600); err != nil {
			t.Fatalf("write trace: %v", err)
		}
		_ = os.Chtimes(tracePath, now, now)

		const tightBudget = MaxLineBytes + (512 << 10)
		var last *ScanSummary
		for round := 1; round <= 6; round++ {
			res, err := RunLocalScan(home, stateDir, DefaultParsers(), now, "UTC", tightBudget)
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			last = res
			if !res.Partial {
				break
			}
		}
		if last == nil || last.Partial || last.Steps != 1 || last.Errors != 1 {
			t.Fatalf("expected completed scan with 1 step and 1 error, got %+v", last)
		}
		if len(last.Snapshot.Rows) != 1 || last.Snapshot.Rows[0].Model != "gpt-5-codex" || last.Snapshot.Rows[0].Effort != "high" {
			t.Fatalf("parser state lost across multi-round oversized skip: %+v", last.Snapshot.Rows)
		}
	})
}

func TestNodeStoreSaveEnforcesMaxBytesAndPreservesCursors(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

	t.Run("real_64mib_cap_evicts_oldest_facts_keeps_cursors", func(t *testing.T) {
		stateDir := t.TempDir()
		st := newNodeStore()
		for i := 0; i < 5; i++ {
			st.Cursors["cur-"+strconv.Itoa(i)] = Cursor{
				Inode:       "1:" + strconv.Itoa(100+i),
				Pos:         int64(1024 * (i + 1)),
				Fingerprint: strings.Repeat("a", 64),
				StateJSON:   []byte(`{"file":"cur"}`),
				SeenUnix:    now.Unix() - int64(i*60),
				Bad:         int64(i),
			}
		}

		// Build 90 facts of ~800 KiB each (~72 MiB total > maxNodeStoreBytes=64 MiB) with strictly increasing timestamps.
		pad := strings.Repeat("m", 800<<10)
		const totalFacts = 90
		for i := 0; i < totalFacts; i++ {
			id := "fact-" + strconv.Itoa(1000+i)
			st.Facts[id] = Fact{
				Runtime:  RuntimeCodex,
				Model:    "m-" + strconv.Itoa(i) + "-" + pad,
				Effort:   "high",
				AtMs:     now.UnixMilli() + int64(i*1000),
				Counters: Counters{Steps: 1},
			}
		}

		if err := saveNodeStore(stateDir, st); err != nil {
			t.Fatalf("saveNodeStore: %v", err)
		}

		storePath := filepath.Join(stateDir, "state.gob")
		info, err := os.Stat(storePath)
		if err != nil {
			t.Fatalf("stat state.gob: %v", err)
		}
		if info.Size() > maxNodeStoreBytes {
			t.Fatalf("state.gob size %d exceeds maxNodeStoreBytes %d", info.Size(), maxNodeStoreBytes)
		}

		loaded, err := loadNodeStore(storePath)
		if err != nil {
			t.Fatalf("loadNodeStore: %v", err)
		}
		if len(loaded.Cursors) != 5 {
			t.Fatalf("expected all 5 cursors preserved after eviction, got %d", len(loaded.Cursors))
		}
		if len(loaded.Facts) == 0 || len(loaded.Facts) >= totalFacts {
			t.Fatalf("expected oldest facts evicted while keeping newest facts, got %d of %d", len(loaded.Facts), totalFacts)
		}
		if len(loaded.Facts) != len(st.Facts) {
			t.Fatalf("in-memory store (%d facts) diverged from persisted store (%d facts)", len(st.Facts), len(loaded.Facts))
		}

		// Verify strict oldest-first eviction: every kept fact is strictly newer than every evicted fact.
		keptCount := len(loaded.Facts)
		for i := 0; i < totalFacts; i++ {
			id := "fact-" + strconv.Itoa(1000+i)
			_, inMem := st.Facts[id]
			_, onDisk := loaded.Facts[id]
			wantKept := i >= totalFacts-keptCount
			if inMem != wantKept || onDisk != wantKept {
				t.Fatalf("fact %s (idx=%d): inMem=%v onDisk=%v want=%v (keptCount=%d)", id, i, inMem, onDisk, wantKept, keptCount)
			}
		}

		// Re-saving an already-bounded store must not evict additional facts.
		if err := saveNodeStore(stateDir, st); err != nil {
			t.Fatalf("second saveNodeStore: %v", err)
		}
		if len(st.Facts) != keptCount {
			t.Fatalf("re-save evicted facts unnecessarily: got %d, want %d", len(st.Facts), keptCount)
		}
	})

	t.Run("cursors_exceed_limit_evicts_oldest_cursors_safely", func(t *testing.T) {
		stateDir := t.TempDir()
		st := newNodeStore()
		for i := 0; i < 12; i++ {
			st.Cursors["cur-"+strconv.Itoa(10+i)] = Cursor{
				Inode:          "1:" + strconv.Itoa(200+i),
				Pos:            int64(512 * (i + 1)),
				Fingerprint:    strings.Repeat("b", 64),
				StateJSON:      bytes.Repeat([]byte("s"), 256),
				SeenUnix:       now.Unix() + int64(i*60),
				Bad:            1,
				DiscardingLine: i%2 == 0,
			}
		}
		for i := 0; i < 5; i++ {
			st.Facts["f-"+strconv.Itoa(i)] = Fact{
				Runtime:  RuntimeCodex,
				Model:    "gpt-5-codex",
				Effort:   "medium",
				AtMs:     now.UnixMilli() + int64(i*1000),
				Counters: Counters{Steps: 1},
			}
		}

		emptyRaw, err := encodeNodeStore(newNodeStore())
		if err != nil {
			t.Fatalf("encode empty: %v", err)
		}
		cursorsRaw, err := encodeNodeStore(&NodeStore{Version: 1, Cursors: st.Cursors, Facts: map[string]Fact{}})
		if err != nil {
			t.Fatalf("encode cursors: %v", err)
		}
		// Pick a cap strictly between empty store and all 12 cursors.
		tightCap := int64(len(emptyRaw) + (len(cursorsRaw)-len(emptyRaw))/2)
		if err := saveNodeStoreWithLimit(stateDir, st, tightCap); err != nil {
			t.Fatalf("saveNodeStoreWithLimit: %v", err)
		}
		storePath := filepath.Join(stateDir, "state.gob")
		info, err := os.Stat(storePath)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if info.Size() > tightCap {
			t.Fatalf("persisted size %d > tightCap %d", info.Size(), tightCap)
		}
		if len(st.Facts) != 0 {
			t.Fatalf("expected all facts evicted when cursors exceed cap, got %d", len(st.Facts))
		}
		if len(st.Cursors) == 0 || len(st.Cursors) >= 12 {
			t.Fatalf("expected partial cursor retention, got %d of 12", len(st.Cursors))
		}

		loaded, err := loadNodeStoreWithLimit(storePath, tightCap)
		if err != nil {
			t.Fatalf("loadNodeStoreWithLimit: %v", err)
		}
		if !reflect.DeepEqual(loaded, st) {
			t.Fatalf("loaded store diverges from in-memory store:\nloaded: %+v\nin-mem: %+v", loaded, st)
		}

		// Verify strict oldest-SeenUnix-first cursor eviction.
		keptCursors := len(st.Cursors)
		for i := 0; i < 12; i++ {
			k := "cur-" + strconv.Itoa(10+i)
			_, ok := st.Cursors[k]
			want := i >= 12-keptCursors
			if ok != want {
				t.Fatalf("cursor %s (idx=%d): kept=%v want=%v (keptCursors=%d)", k, i, ok, want, keptCursors)
			}
		}
	})

	t.Run("limit_smaller_than_empty_store_errors_without_mutation", func(t *testing.T) {
		stateDir := t.TempDir()
		st := newNodeStore()
		st.Cursors["c1"] = Cursor{Inode: "1:1", Pos: 10, SeenUnix: now.Unix()}
		st.Facts["f1"] = Fact{Runtime: RuntimeCodex, Model: "sample", Effort: "high", AtMs: now.UnixMilli(), Counters: Counters{Steps: 1}}

		if err := saveNodeStoreWithLimit(stateDir, st, 16); err == nil {
			t.Fatalf("expected error when limit is smaller than empty gob store")
		}
		if _, err := os.Stat(filepath.Join(stateDir, "state.gob")); !os.IsNotExist(err) {
			t.Fatalf("expected no unreadable state.gob written on error, got err=%v", err)
		}
		if len(st.Cursors) != 1 || len(st.Facts) != 1 {
			t.Fatalf("store mutated on failed save: cursors=%d facts=%d", len(st.Cursors), len(st.Facts))
		}
	})

	t.Run("equal_timestamp_tie_breaking_deterministic", func(t *testing.T) {
		makeStore := func() *NodeStore {
			st := newNodeStore()
			st.Cursors["c1"] = Cursor{Inode: "1:1", Pos: 100, Fingerprint: strings.Repeat("c", 64), SeenUnix: now.Unix()}
			for i := 0; i < 10; i++ {
				id := "fact-" + strconv.Itoa(10+i)
				st.Facts[id] = Fact{
					Runtime:  RuntimeCodex,
					Model:    strings.Repeat("x", 200),
					Effort:   "high",
					AtMs:     now.UnixMilli(), // identical timestamp for all facts
					Counters: Counters{Steps: 1},
				}
			}
			return st
		}

		base := makeStore()
		fullRaw, _ := encodeNodeStore(base)
		cursorsRaw, _ := encodeNodeStore(&NodeStore{Version: 1, Cursors: base.Cursors, Facts: map[string]Fact{}})
		midCap := int64(len(cursorsRaw) + (len(fullRaw)-len(cursorsRaw))/2)

		var firstKept map[string]Fact
		for trial := 0; trial < 5; trial++ {
			st := makeStore()
			dir := t.TempDir()
			if err := saveNodeStoreWithLimit(dir, st, midCap); err != nil {
				t.Fatalf("trial %d: saveNodeStoreWithLimit: %v", trial, err)
			}
			if len(st.Facts) == 0 || len(st.Facts) >= 10 {
				t.Fatalf("trial %d: expected partial fact retention, got %d", trial, len(st.Facts))
			}
			if trial == 0 {
				firstKept = st.Facts
			} else if !reflect.DeepEqual(st.Facts, firstKept) {
				t.Fatalf("trial %d: nondeterministic tie-breaking eviction", trial)
			}
		}
		// Smaller lexicographical IDs ("fact-10", ...) must be evicted before larger ones ("fact-19").
		keptCount := len(firstKept)
		for i := 0; i < 10; i++ {
			id := "fact-" + strconv.Itoa(10+i)
			_, ok := firstKept[id]
			want := i >= 10-keptCount
			if ok != want {
				t.Fatalf("tie-break fact %s: kept=%v want=%v", id, ok, want)
			}
		}
	})
}

func TestScannerSkipContinuationStateMachineProperty(t *testing.T) {
	const numSeeds = 24
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	startMs := now.AddDate(0, 0, -(RetentionDays - 1)).UnixMilli()
	endMs := now.AddDate(0, 0, 1).UnixMilli()
	parsers := syntheticParsers()
	parser := parsers[RuntimeCodex]

	var (
		seedsRun                  int
		multiRoundSkips           int
		adversarialDecoysBlocked  int
		validAfterSkip            int
		unterminatedAppendResumes int
		midSkipTruncations        int
		midSkipRotations          int
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+31))
		dir := t.TempDir()
		stateDir := filepath.Join(dir, "state")
		tracePath := filepath.Join(dir, "prop.jsonl")

		maxLine := 128 + rng.IntN(256)
		budget := int64(64 + rng.IntN(256))
		st := newNodeStore()
		key := UID(RuntimeCodex, tracePath)

		var (
			streamBuf   bytes.Buffer
			wantValid   = map[string]int64{}
			decoyIDs    = map[string]bool{}
			wantBad     int64
			nextID      = 1
			nextDecoyID = 100000
		)

		appendValid := func() {
			id := nextID
			nextID++
			tools := int64(1 + rng.IntN(4))
			streamBuf.Write(syntheticLine(t, id, now.UnixMilli(), tools))
			wantValid[UID(RuntimeCodex, strconv.Itoa(id))] = tools
		}
		appendOversized := func(terminate bool) {
			decoyID := nextDecoyID
			nextDecoyID++
			decoyIDs[UID(RuntimeCodex, strconv.Itoa(decoyID))] = true
			decoy := syntheticLine(t, decoyID, now.UnixMilli(), 7)
			// Guarantee the oversized line spans multiple budgets.
			targetLen := max(int(budget)*3+maxLine+64, maxLine*2+128)
			bodyLen := max(targetLen-len(decoy), maxLine+64)
			streamBuf.WriteString(`{"id":999999,"pad":"`)
			streamBuf.Write(bytes.Repeat([]byte("x"), bodyLen))
			if terminate {
				streamBuf.Write(decoy) // ends with '\n'
			}
			wantBad++
		}

		// Phase 1: Valid + multi-round oversized (with decoy tail) + malformed + valid.
		appendValid()
		appendOversized(true)
		streamBuf.WriteString("{broken-json\n")
		wantBad++
		appendValid()

		if err := os.WriteFile(tracePath, streamBuf.Bytes(), 0o600); err != nil {
			t.Fatalf("seed %d write phase 1: %v", seed, err)
		}

		scanUntilIdle := func(maxRounds int) int {
			rounds := 0
			for rounds < maxRounds {
				rounds++
				prevPos := st.Cursors[key].Pos
				used, pending, err := scanOneFileWithLineLimit(st, tracePath, RuntimeCodex, parser, startMs, endMs, budget, maxLine)
				if err != nil {
					t.Fatalf("seed %d scan round %d: %v", seed, rounds, err)
				}
				// Round-trip cursor state through gob on every step to verify persistence fidelity.
				if err := saveNodeStore(stateDir, st); err != nil {
					t.Fatalf("seed %d saveNodeStore: %v", seed, err)
				}
				loaded, err := loadNodeStore(filepath.Join(stateDir, "state.gob"))
				if err != nil {
					t.Fatalf("seed %d loadNodeStore: %v", seed, err)
				}
				st = loaded
				cur := st.Cursors[key]
				if pending && cur.Pos <= prevPos {
					t.Fatalf("seed %d livelock detected: pending=true but pos did not advance (%d -> %d, used=%d)", seed, prevPos, cur.Pos, used)
				}
				if !pending {
					return rounds
				}
			}
			t.Fatalf("seed %d exceeded %d rounds without finishing", seed, maxRounds)
			return rounds
		}

		rounds1 := scanUntilIdle(64)
		if rounds1 >= 2 {
			multiRoundSkips++
		}
		if st.Cursors[key].DiscardingLine {
			t.Fatalf("seed %d phase 1 left DiscardingLine=true at clean EOF", seed)
		}
		if st.Cursors[key].Bad != wantBad {
			t.Fatalf("seed %d phase 1 bad=%d want=%d", seed, st.Cursors[key].Bad, wantBad)
		}
		for decoyKey := range decoyIDs {
			if _, leaked := st.Facts[decoyKey]; leaked {
				t.Fatalf("seed %d decoy fact %s leaked from oversized tail", seed, decoyKey)
			}
			adversarialDecoysBlocked++
		}
		for id, wantTools := range wantValid {
			fact, ok := st.Facts[id]
			if !ok || fact.Counters.Tools != wantTools {
				t.Fatalf("seed %d phase 1 missing/wrong valid fact %s: ok=%v fact=%+v", seed, id, ok, fact)
			}
		}
		validAfterSkip++

		// Phase 2: Unterminated oversized line -> reach EOF mid-line -> later append decoy + '\n' + valid.
		appendOversized(false)
		if err := os.WriteFile(tracePath, streamBuf.Bytes(), 0o600); err != nil {
			t.Fatalf("seed %d write phase 2a: %v", seed, err)
		}
		_ = scanUntilIdle(64)
		if !st.Cursors[key].DiscardingLine {
			t.Fatalf("seed %d phase 2a expected DiscardingLine=true at unterminated oversized EOF", seed)
		}
		decoyID := nextDecoyID
		nextDecoyID++
		decoyIDs[UID(RuntimeCodex, strconv.Itoa(decoyID))] = true
		streamBuf.Write(syntheticLine(t, decoyID, now.UnixMilli(), 9))
		appendValid()
		if err := os.WriteFile(tracePath, streamBuf.Bytes(), 0o600); err != nil {
			t.Fatalf("seed %d write phase 2b: %v", seed, err)
		}
		_ = scanUntilIdle(64)
		if st.Cursors[key].DiscardingLine {
			t.Fatalf("seed %d phase 2b left DiscardingLine=true after completing line", seed)
		}
		if st.Cursors[key].Bad != wantBad {
			t.Fatalf("seed %d phase 2b bad=%d want=%d (double-counted?)", seed, st.Cursors[key].Bad, wantBad)
		}
		for decoyKey := range decoyIDs {
			if _, leaked := st.Facts[decoyKey]; leaked {
				t.Fatalf("seed %d phase 2b decoy fact %s leaked", seed, decoyKey)
			}
		}
		for id, wantTools := range wantValid {
			if fact, ok := st.Facts[id]; !ok || fact.Counters.Tools != wantTools {
				t.Fatalf("seed %d phase 2b missing/wrong fact %s", seed, id)
			}
		}
		unterminatedAppendResumes++

		// Phase 3: Stop mid-skip on a new oversized line, then either truncate or rotate.
		appendOversized(false)
		if err := os.WriteFile(tracePath, streamBuf.Bytes(), 0o600); err != nil {
			t.Fatalf("seed %d write phase 3a: %v", seed, err)
		}
		_, pending3, err := scanOneFileWithLineLimit(st, tracePath, RuntimeCodex, parser, startMs, endMs, budget, maxLine)
		if err != nil {
			t.Fatalf("seed %d phase 3a scan: %v", seed, err)
		}
		if !pending3 || !st.Cursors[key].DiscardingLine {
			t.Fatalf("seed %d phase 3a expected pending=true and DiscardingLine=true, got pending=%v cur=%+v", seed, pending3, st.Cursors[key])
		}

		resetID := nextID
		nextID++
		freshLine := syntheticLine(t, resetID, now.UnixMilli(), 5)
		if seed%2 == 0 {
			// Truncate in place.
			if err := os.WriteFile(tracePath, freshLine, 0o600); err != nil {
				t.Fatalf("seed %d truncate: %v", seed, err)
			}
			midSkipTruncations++
		} else {
			// Rotate (remove + recreate).
			if err := os.Remove(tracePath); err != nil {
				t.Fatalf("seed %d remove for rotate: %v", seed, err)
			}
			if err := os.WriteFile(tracePath, freshLine, 0o600); err != nil {
				t.Fatalf("seed %d recreate after rotate: %v", seed, err)
			}
			midSkipRotations++
		}
		_ = scanUntilIdle(16)
		if st.Cursors[key].DiscardingLine || st.Cursors[key].Bad != 0 {
			t.Fatalf("seed %d phase 3 reset failed: cur=%+v", seed, st.Cursors[key])
		}
		resetKey := UID(RuntimeCodex, strconv.Itoa(resetID))
		if fact, ok := st.Facts[resetKey]; !ok || fact.Counters.Tools != 5 {
			t.Fatalf("seed %d phase 3 missed fresh record after reset: ok=%v fact=%+v", seed, ok, fact)
		}

		seedsRun++
	}

	if seedsRun != numSeeds || multiRoundSkips == 0 || adversarialDecoysBlocked == 0 || validAfterSkip == 0 ||
		unterminatedAppendResumes == 0 || midSkipTruncations == 0 || midSkipRotations == 0 {
		t.Fatalf("anti-vacuity gate failed: seeds=%d multiRound=%d decoys=%d validAfterSkip=%d appendResumes=%d trunc=%d rot=%d",
			seedsRun, multiRoundSkips, adversarialDecoysBlocked, validAfterSkip, unterminatedAppendResumes, midSkipTruncations, midSkipRotations)
	}
	t.Logf("skip-state property coverage: seeds=%d multiRound=%d decoysBlocked=%d validAfterSkip=%d appendResumes=%d trunc=%d rot=%d",
		seedsRun, multiRoundSkips, adversarialDecoysBlocked, validAfterSkip, unterminatedAppendResumes, midSkipTruncations, midSkipRotations)
}

func TestNodeStoreSizeCapEvictionProperty(t *testing.T) {
	const numSeeds = 24
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

	cloneStore := func(src *NodeStore) *NodeStore {
		dst := newNodeStore()
		dst.Version = src.Version
		for k, v := range src.Cursors {
			cp := v
			cp.StateJSON = append([]byte(nil), v.StateJSON...)
			dst.Cursors[k] = cp
		}
		for k, v := range src.Facts {
			dst.Facts[k] = v
		}
		return dst
	}

	var (
		seedsRun         int
		noEvictCases     int
		factEvictCases   int
		tieBreakChecks   int
		cursorEvictCases int
		idempotentChecks int
	)

	emptyRaw, err := encodeNodeStore(newNodeStore())
	if err != nil {
		t.Fatalf("encode empty store: %v", err)
	}

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+73))
		orig := newNodeStore()

		numCursors := 3 + rng.IntN(8)
		for i := 0; i < numCursors; i++ {
			k := "cur-" + strconv.Itoa(100+i)
			orig.Cursors[k] = Cursor{
				Inode:          "1:" + strconv.Itoa(i+1),
				Pos:            int64(100 + rng.IntN(4096)),
				Fingerprint:    strings.Repeat(strconv.Itoa(i%10), 64),
				StateJSON:      bytes.Repeat([]byte("s"), 64+rng.IntN(192)),
				SeenUnix:       now.Unix() - int64(rng.IntN(4)*3600), // deliberate ties
				Bad:            int64(rng.IntN(5)),
				DiscardingLine: rng.IntN(3) == 0,
			}
		}

		numFacts := 8 + rng.IntN(25)
		for i := 0; i < numFacts; i++ {
			id := "fact-" + strconv.Itoa(1000+i)
			// Deliberately reuse timestamps across groups to exercise deterministic tie-breaking.
			tsBucket := int64(rng.IntN(5)) * 1000
			orig.Facts[id] = Fact{
				Runtime:  RuntimeCodex,
				Model:    "model-" + strings.Repeat("m", 64+rng.IntN(192)),
				Effort:   "high",
				AtMs:     now.UnixMilli() + tsBucket,
				Counters: Counters{Steps: 1, Tools: int64(rng.IntN(4)), ToolN: 1},
			}
		}

		fullRaw, err := encodeNodeStore(orig)
		if err != nil {
			t.Fatalf("seed %d encode full: %v", seed, err)
		}
		cursorsRaw, err := encodeNodeStore(&NodeStore{Version: 1, Cursors: orig.Cursors, Facts: map[string]Fact{}})
		if err != nil {
			t.Fatalf("seed %d encode cursors: %v", seed, err)
		}

		// Regime 1: Generous cap, zero evictions.
		{
			dir := t.TempDir()
			st := cloneStore(orig)
			capBytes := int64(len(fullRaw) + 64)
			if err := saveNodeStoreWithLimit(dir, st, capBytes); err != nil {
				t.Fatalf("seed %d regime 1 save: %v", seed, err)
			}
			loaded, err := loadNodeStoreWithLimit(filepath.Join(dir, "state.gob"), capBytes)
			if err != nil {
				t.Fatalf("seed %d regime 1 load: %v", seed, err)
			}
			if !reflect.DeepEqual(loaded, orig) || !reflect.DeepEqual(st, orig) {
				t.Fatalf("seed %d regime 1 mutated or failed round-trip within cap", seed)
			}
			noEvictCases++
		}

		// Regime 2: Fact-eviction cap, all cursors preserved and oldest facts evicted first.
		if len(fullRaw) > len(cursorsRaw)+32 {
			capBytes := int64(len(cursorsRaw) + 1 + rng.IntN(len(fullRaw)-len(cursorsRaw)-1))
			dirA := t.TempDir()
			dirB := t.TempDir()
			stA := cloneStore(orig)
			stB := cloneStore(orig)
			if err := saveNodeStoreWithLimit(dirA, stA, capBytes); err != nil {
				t.Fatalf("seed %d regime 2 save A: %v", seed, err)
			}
			if err := saveNodeStoreWithLimit(dirB, stB, capBytes); err != nil {
				t.Fatalf("seed %d regime 2 save B: %v", seed, err)
			}
			if !reflect.DeepEqual(stA, stB) {
				t.Fatalf("seed %d regime 2 nondeterministic eviction", seed)
			}
			info, err := os.Stat(filepath.Join(dirA, "state.gob"))
			if err != nil || info.Size() > capBytes {
				t.Fatalf("seed %d regime 2 file size %v exceeds cap %d (err=%v)", seed, info, capBytes, err)
			}
			loaded, err := loadNodeStoreWithLimit(filepath.Join(dirA, "state.gob"), capBytes)
			if err != nil {
				t.Fatalf("seed %d regime 2 load: %v", seed, err)
			}
			if !reflect.DeepEqual(loaded, stA) {
				t.Fatalf("seed %d regime 2 disk/memory mismatch", seed)
			}
			if !reflect.DeepEqual(stA.Cursors, orig.Cursors) {
				t.Fatalf("seed %d regime 2 altered cursors during fact eviction", seed)
			}
			if len(stA.Facts) >= len(orig.Facts) {
				t.Fatalf("seed %d regime 2 failed to evict any fact", seed)
			}
			// Every kept fact must strictly dominate every evicted fact by (AtMs, id).
			for keptID, keptFact := range stA.Facts {
				for origID, origFact := range orig.Facts {
					if _, stillKept := stA.Facts[origID]; stillKept {
						continue
					}
					if keptFact.AtMs < origFact.AtMs || (keptFact.AtMs == origFact.AtMs && keptID < origID) {
						t.Fatalf("seed %d regime 2 violated oldest-first order: kept (%d,%s) < evicted (%d,%s)",
							seed, keptFact.AtMs, keptID, origFact.AtMs, origID)
					}
					if keptFact.AtMs == origFact.AtMs {
						tieBreakChecks++
					}
				}
			}
			// Idempotence: re-saving stA under the same cap must keep identical entries.
			beforeResave := cloneStore(stA)
			if err := saveNodeStoreWithLimit(dirA, stA, capBytes); err != nil {
				t.Fatalf("seed %d regime 2 resave: %v", seed, err)
			}
			if !reflect.DeepEqual(stA, beforeResave) {
				t.Fatalf("seed %d regime 2 resave was not idempotent", seed)
			}
			idempotentChecks++
			factEvictCases++
		}

		// Regime 3: Cursor-eviction cap, facts cleared and oldest cursors evicted first.
		if len(cursorsRaw) > len(emptyRaw)+32 {
			capBytes := int64(len(emptyRaw) + rng.IntN(len(cursorsRaw)-len(emptyRaw)))
			dir := t.TempDir()
			st := cloneStore(orig)
			if err := saveNodeStoreWithLimit(dir, st, capBytes); err != nil {
				t.Fatalf("seed %d regime 3 save: %v", seed, err)
			}
			info, err := os.Stat(filepath.Join(dir, "state.gob"))
			if err != nil || info.Size() > capBytes {
				t.Fatalf("seed %d regime 3 size exceeds cap %d (err=%v)", seed, capBytes, err)
			}
			loaded, err := loadNodeStoreWithLimit(filepath.Join(dir, "state.gob"), capBytes)
			if err != nil {
				t.Fatalf("seed %d regime 3 load: %v", seed, err)
			}
			if !reflect.DeepEqual(loaded, st) {
				t.Fatalf("seed %d regime 3 disk/memory mismatch", seed)
			}
			if len(st.Facts) != 0 {
				t.Fatalf("seed %d regime 3 left %d facts when cursors exceeded cap", seed, len(st.Facts))
			}
			if len(st.Cursors) >= len(orig.Cursors) {
				t.Fatalf("seed %d regime 3 failed to evict any cursor", seed)
			}
			for keptKey, keptCur := range st.Cursors {
				for origKey, origCur := range orig.Cursors {
					if _, stillKept := st.Cursors[origKey]; stillKept {
						continue
					}
					if keptCur.SeenUnix < origCur.SeenUnix || (keptCur.SeenUnix == origCur.SeenUnix && keptKey < origKey) {
						t.Fatalf("seed %d regime 3 violated oldest-cursor-first order: kept (%d,%s) < evicted (%d,%s)",
							seed, keptCur.SeenUnix, keptKey, origCur.SeenUnix, origKey)
					}
				}
			}
			cursorEvictCases++
		}

		seedsRun++
	}

	if seedsRun != numSeeds || noEvictCases != numSeeds || factEvictCases == 0 ||
		tieBreakChecks == 0 || cursorEvictCases == 0 || idempotentChecks == 0 {
		t.Fatalf("anti-vacuity gate failed: seeds=%d noEvict=%d factEvict=%d tieBreaks=%d cursorEvict=%d idempotent=%d",
			seedsRun, noEvictCases, factEvictCases, tieBreakChecks, cursorEvictCases, idempotentChecks)
	}
	t.Logf("store-cap property coverage: seeds=%d noEvict=%d factEvict=%d tieBreaks=%d cursorEvict=%d idempotent=%d",
		seedsRun, noEvictCases, factEvictCases, tieBreakChecks, cursorEvictCases, idempotentChecks)
}
