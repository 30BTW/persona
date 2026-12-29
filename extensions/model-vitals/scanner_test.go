package main

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"os"
	"path/filepath"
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
