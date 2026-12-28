package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// fakeWriterPort is a scripted TakeoverWriterPort for deterministic state tests.
type fakeWriterPort struct {
	stopSupported bool
	alive         map[int]bool
	aliveMine     map[int]bool
	marks         map[int]string
	gone          map[int]bool
	argv          map[int][]string
	claudeCmd     map[int]bool
	same          map[int]bool
}

func newFakeWriterPort() *fakeWriterPort {
	return &fakeWriterPort{
		stopSupported: true,
		alive:         map[int]bool{},
		aliveMine:     map[int]bool{},
		marks:         map[int]string{},
		gone:          map[int]bool{},
		argv:          map[int][]string{},
		claudeCmd:     map[int]bool{},
		same:          map[int]bool{},
	}
}

func (f *fakeWriterPort) StopSupported() bool { return f.stopSupported }
func (f *fakeWriterPort) Alive(pid int) bool  { return f.alive[pid] }
func (f *fakeWriterPort) AliveMine(pid int) bool {
	return f.aliveMine[pid]
}

func (f *fakeWriterPort) ReadProcess(path string) (TakeoverProcess, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return TakeoverProcess{}, err
	}
	var c struct {
		SessionID   string `json:"sessionId"`
		Entrypoint  string `json:"entrypoint"`
		Spare       bool   `json:"spare"`
		ParkedJobID string `json:"parkedJobId"`
		Kind        string `json:"kind"`
		ProcStart   string `json:"procStart"`
		StartedAt   int64  `json:"startedAt"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return TakeoverProcess{}, err
	}
	return NewTakeoverProcess(c.SessionID, c.Entrypoint, c.Spare, c.ParkedJobID,
		c.Kind, c.ProcStart, c.StartedAt), nil
}

func (f *fakeWriterPort) StartMark(pid int) string { return f.marks[pid] }
func (f *fakeWriterPort) ProcGone(pid int, _ string) bool {
	return f.gone[pid]
}
func (f *fakeWriterPort) FileStart(procStart string) string     { return procStart }
func (f *fakeWriterPort) ProcessArgv(pid int) ([]string, error) { return f.argv[pid], nil }
func (f *fakeWriterPort) IsClaudeCmd(argv []string) bool {
	_ = argv
	return f.claudeCmd[0]
}
func (f *fakeWriterPort) SameProcess(pid int, _ string) bool        { return f.same[pid] }
func (f *fakeWriterPort) Sleep(context.Context, time.Duration) bool { return true }

// TestTakeoverWriterCanStopDecision is a rapid property over the identity
// conjunction: CanStop is true exactly when every gate passes.
func TestTakeoverWriterCanStopDecision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		port := newFakeWriterPort()
		port.stopSupported = rapid.Bool().Draw(rt, "stopSupported")
		pid := rapid.IntRange(2, 1<<20).Draw(rt, "pid")
		port.aliveMine[pid] = rapid.Bool().Draw(rt, "aliveMine")
		port.claudeCmd[0] = rapid.Bool().Draw(rt, "claudeCmd")
		port.same[pid] = rapid.Bool().Draw(rt, "same")

		w := NewTakeoverWriter(
			pid,
			rapid.StringMatching(`[0-9a-z:.]+`).Draw(rt, "start"),
			"cli",
			rapid.Bool().Draw(rt, "interactive"),
			rapid.Bool().Draw(rt, "matches"),
		)
		// The self-PID gate cannot be modelled with a random pid unless it equals
		// os.Getpid; draw pid away from it for the conjunction property.
		if pid == int(os.Getpid()) {
			t.Skip("pid collided with self")
		}
		got := w.CanStop(port)
		want := port.stopSupported && w.Interactive() && w.Matches() &&
			w.Entrypoint() == "cli" && port.AliveMine(pid) &&
			port.claudeCmd[0] && port.same[pid]
		if got != want {
			t.Fatalf("CanStop = %v, want %v (w=%+v)", got, want, w)
		}
	})
}

// TestTakeoverWriterGoneMarkTransition exercises the two gone signals: a kernel
// gone report, or a changed start mark.
func TestTakeoverWriterGoneMarkTransition(t *testing.T) {
	port := newFakeWriterPort()
	w := NewTakeoverWriter(4242, "mark-a", "cli", true, true)

	// Alive and no mark change: not gone.
	port.alive[4242] = true
	port.marks[4242] = "mark-a"
	if w.Gone(port) {
		t.Fatal("writer with same mark and alive must not be gone")
	}
	// A different mark means the PID was reused.
	port.marks[4242] = "mark-b"
	if !w.Gone(port) {
		t.Fatal("changed start mark must report gone")
	}
	// A platform gone report also ends it. On macOS ProcGone is !AliveMine and Gone also needs Alive false.
	port.marks[4242] = "mark-a"
	port.alive[4242] = false
	port.gone[4242] = true
	if !w.Gone(port) {
		t.Fatal("ProcGone must report gone")
	}
}

func writeRegistry(t *testing.T, dir, name string, rec map[string]any) {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// closeOutside runs CloseOutsideCLI on the first of procs that lists as an outside claude, as the node finds it.
func closeOutside(ctx context.Context, id string, procs []BgProc, port TakeoverWriterPort, agentLive bool) (bool, error) {
	outside := func(id string) (BgProc, bool) {
		i := slices.IndexFunc(procs, func(p BgProc) bool { return p.sessionID == id && OutsideSource(p) != "" })
		if i < 0 {
			return BgProc{}, false
		}
		return procs[i], true
	}
	return CloseOutsideCLI(ctx, id, outside, OutsideSource, port, time.Second, func(string) bool { return agentLive },
		func(id string) (pids []int) {
			for _, p := range procs {
				if p.sessionID == id {
					pids = append(pids, p.pid)
				}
			}
			return pids
		})
}

// TestCanStopOutsideProcRapid verifies the full CanStopOutsideProc conjunction
// over stop support, PID, entrypoint, spare/parked/kind, start mark matching,
// and underlying TakeoverWriter.CanStop gates.
func TestCanStopOutsideProcRapid(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	selfPID := os.Getpid()
	rapid.Check(t, func(rt *rapid.T) {
		port := newFakeWriterPort()
		port.stopSupported = rapid.Bool().Draw(rt, "stopSupported")
		pidKind := rapid.SampledFrom([]string{"invalid", "init", "self", "other"}).Draw(rt, "pidKind")
		var pid int
		switch pidKind {
		case "invalid":
			pid = rapid.IntRange(-5, 0).Draw(rt, "invalidPid")
		case "init":
			pid = 1
		case "self":
			pid = selfPID
		default:
			pid = rapid.IntRange(2, 1<<20).Filter(func(v int) bool { return v != selfPID }).Draw(rt, "otherPid")
		}
		entrypoint := rapid.SampledFrom([]string{"cli", "", "claude-desktop", "sdk"}).Draw(rt, "entrypoint")
		spare := rapid.Bool().Draw(rt, "spare")
		parkedJobID := rapid.SampledFrom([]string{"", "job-1"}).Draw(rt, "parkedJobID")
		kind := rapid.SampledFrom([]string{"", "interactive", "bg", "other"}).Draw(rt, "kind")

		markMode := rapid.SampledFrom([]string{"match", "mismatch", "darwin_ok", "darwin_future", "empty"}).Draw(rt, "markMode")
		var kernelMark, fileMark string
		var startedAt int64
		switch markMode {
		case "match":
			kernelMark, fileMark, startedAt = "linux:100", "linux:100", 1000
		case "mismatch":
			kernelMark, fileMark, startedAt = "linux:100", "linux:200", 1000
		case "darwin_ok":
			kernelMark, fileMark, startedAt = "darwin:100.0", "", 100_000
		case "darwin_future":
			kernelMark, fileMark, startedAt = "darwin:200.0", "", 100_000
		case "empty":
			kernelMark, fileMark, startedAt = "", "", 0
		}

		port.marks[pid] = kernelMark
		port.aliveMine[pid] = rapid.Bool().Draw(rt, "aliveMine")
		port.claudeCmd[0] = rapid.Bool().Draw(rt, "claudeCmd")
		port.same[pid] = rapid.Bool().Draw(rt, "same")

		proc := NewBgProc(pid, id, entrypoint, "/w", "", "", kind, "waiting", 0, parkedJobID, "", spare, startedAt, fileMark, "", 0, "", "/profile/sessions")
		got := CanStopOutsideProc(proc, port)
		want := port.stopSupported &&
			pid > 1 &&
			pid != selfPID &&
			entrypoint == "cli" &&
			!spare &&
			parkedJobID == "" &&
			(kind == "" || kind == "interactive") &&
			WriterStartMatches(kernelMark, fileMark, startedAt) &&
			port.aliveMine[pid] &&
			port.claudeCmd[0] &&
			port.same[pid]
		if got != want {
			rt.Fatalf("CanStopOutsideProc = %v, want %v (pid=%d ep=%q spare=%v parked=%q kind=%q markMode=%s aliveMine=%v claude=%v same=%v)",
				got, want, pid, entrypoint, spare, parkedJobID, kind, markMode, port.aliveMine[pid], port.claudeCmd[0], port.same[pid])
		}
	})
}

// TestCloseOutsideCLIGatesRapid verifies CloseOutsideCLI gate precedence and
// error mapping across outside-session presence, source classification,
// profile directory validity, registry writer count/identity, live-agent
// takeover race, duplicate live host PIDs, and Stop entry (cancelled ctx).
func TestCloseOutsideCLIGatesRapid(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	selfPID := os.Getpid()
	rapid.Check(t, func(rt *rapid.T) {
		profile := t.TempDir()
		sessDir := filepath.Join(profile, "sessions")
		if err := os.MkdirAll(sessDir, 0o755); err != nil {
			rt.Fatal(err)
		}

		pid := rapid.IntRange(2, 1<<20).Filter(func(v int) bool { return v != selfPID }).Draw(rt, "pid")
		secondPID := rapid.IntRange(2, 1<<20).Filter(func(v int) bool { return v != selfPID && v != pid }).Draw(rt, "secondPid")

		sourceMode := rapid.SampledFrom([]string{"none", "claude_cli", "claude_bg", "claude_desktop", "spare"}).Draw(rt, "sourceMode")
		dirMode := rapid.SampledFrom([]string{"valid", "empty", "dot"}).Draw(rt, "dirMode")
		regMode := rapid.SampledFrom([]string{"missing", "verified", "unverified", "duplicate"}).Draw(rt, "regMode")
		agentLive := rapid.Bool().Draw(rt, "agentLive")
		duplicateHostPID := rapid.Bool().Draw(rt, "duplicateHostPID")
		stopSupported := rapid.Bool().Draw(rt, "stopSupported")
		aliveMine := rapid.Bool().Draw(rt, "aliveMine")
		claudeCmd := rapid.Bool().Draw(rt, "claudeCmd")
		same := rapid.Bool().Draw(rt, "same")

		port := newFakeWriterPort()
		port.stopSupported = stopSupported
		port.alive[pid] = true
		port.aliveMine[pid] = aliveMine
		port.marks[pid] = "mark-1"
		port.claudeCmd[0] = claudeCmd
		port.same[pid] = same

		dir := sessDir
		switch dirMode {
		case "empty":
			dir = ""
		case "dot":
			dir = "sessions"
		}

		var procs []BgProc
		switch sourceMode {
		case "claude_cli":
			procs = append(procs, NewBgProc(pid, id, "cli", "/w", "", "", "interactive", "waiting", 0, "", "", false, 7, "mark-1", "", 0, "", dir))
		case "claude_bg":
			procs = append(procs, NewBgProc(pid, id, "cli", "/w", "", "", "bg", "waiting", 0, "", "", false, 7, "mark-1", "", 0, "", dir))
		case "claude_desktop":
			procs = append(procs, NewBgProc(pid, id, "claude-desktop", "/w", "", "", "interactive", "waiting", 0, "", "", false, 7, "mark-1", "", 0, "", dir))
		case "spare":
			procs = append(procs, NewBgProc(pid, id, "cli", "/w", "", "", "interactive", "waiting", 0, "", "", true, 7, "mark-1", "", 0, "", dir))
		}
		if duplicateHostPID && sourceMode != "none" && sourceMode != "spare" {
			procs = append(procs, NewBgProc(secondPID, id, "cli", "/w", "", "", "interactive", "waiting", 0, "", "", false, 7, "mark-2", "", 0, "", dir))
		}

		switch regMode {
		case "verified":
			writeRegistry(t, sessDir, fmt.Sprintf("%d.json", pid), map[string]any{
				"sessionId": id, "entrypoint": "cli", "kind": "interactive", "procStart": "mark-1",
			})
		case "unverified":
			writeRegistry(t, sessDir, fmt.Sprintf("%d.json", pid), map[string]any{
				"sessionId": id, "entrypoint": "cli", "kind": "interactive",
			})
		case "duplicate":
			port.alive[secondPID] = true
			port.marks[secondPID] = "mark-2"
			writeRegistry(t, sessDir, fmt.Sprintf("%d.json", pid), map[string]any{
				"sessionId": id, "entrypoint": "cli", "kind": "interactive", "procStart": "mark-1",
			})
			writeRegistry(t, sessDir, fmt.Sprintf("%d.json", secondPID), map[string]any{
				"sessionId": id, "entrypoint": "cli", "kind": "interactive", "procStart": "mark-2",
			})
		}

		// Use an already-cancelled context so any case that passes every gate and
		// reaches writer.Stop returns context.Canceled without sending SIGTERM to
		// an arbitrary OS PID.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		handled, err := closeOutside(ctx, id, procs, port, agentLive)

		// Compute expected outcome from the gate specification.
		var wantHandled bool
		var wantErr error
		switch {
		case sourceMode == "none" || sourceMode == "spare":
			wantHandled, wantErr = false, nil
		case sourceMode != "claude_cli":
			wantHandled, wantErr = true, ErrOutsideCloseNotInTerminal
		case dirMode != "valid":
			wantHandled, wantErr = true, ErrOutsideCloseNotInTerminal
		case regMode == "duplicate":
			wantHandled, wantErr = true, ErrTakeoverForkOnly
		case agentLive:
			wantHandled, wantErr = true, ErrTakeoverChanged
		case regMode == "missing":
			// No live registry writer -> writer.PID() == 0. Any live host entry
			// with pid != 0 triggers the duplicate-writer check first.
			wantHandled, wantErr = true, ErrTakeoverForkOnly
		case duplicateHostPID:
			wantHandled, wantErr = true, ErrTakeoverForkOnly
		case regMode == "unverified":
			wantHandled, wantErr = true, ErrOutsideCloseNotInTerminal
		case !(stopSupported && aliveMine && claudeCmd && same):
			wantHandled, wantErr = true, ErrOutsideCloseNotInTerminal
		default:
			wantHandled, wantErr = true, context.Canceled
		}

		if handled != wantHandled || !errors.Is(err, wantErr) {
			rt.Fatalf("CloseOutsideCLI = (%v, %v), want (%v, %v) [source=%s dir=%s reg=%s live=%v dupHost=%v stop=%v mine=%v cmd=%v same=%v]",
				handled, err, wantHandled, wantErr, sourceMode, dirMode, regMode, agentLive, duplicateHostPID, stopSupported, aliveMine, claudeCmd, same)
		}
	})
}

// TestCloseOutsideCLI verifies process-only SIGTERM close rules for outside
// claude_cli sessions, and refusal for non-cli / unverified / multi-writer cases.
func TestCloseOutsideCLI(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	profile := t.TempDir()
	sessDir := filepath.Join(profile, "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	port := newFakeWriterPort()
	port.alive[4200] = true
	port.aliveMine[4200] = true
	port.marks[4200] = "mark-4200"
	port.claudeCmd[0] = true
	port.same[4200] = true
	cliProc := NewBgProc(4200, id, "cli", "/w", "", "", "interactive", "waiting", 0, "", "", false, 7, "mark-4200", "", 0, "", sessDir)
	bgProc := NewBgProc(4200, id, "cli", "/w", "", "", "bg", "waiting", 0, "", "", false, 7, "mark-4200", "", 0, "", sessDir)
	desktopProc := NewBgProc(4200, id, "claude-desktop", "/w", "", "", "interactive", "waiting", 0, "", "", false, 7, "mark-4200", "", 0, "", sessDir)

	if !CanStopOutsideProc(cliProc, port) {
		t.Fatal("verified interactive cli proc must be stoppable")
	}
	if CanStopOutsideProc(bgProc, port) || CanStopOutsideProc(desktopProc, port) {
		t.Fatal("claude_bg and claude_desktop must not be stoppable")
	}
	port.marks[4200] = "other-mark"
	if CanStopOutsideProc(cliProc, port) {
		t.Fatal("mismatched start mark must not be stoppable")
	}
	port.marks[4200] = "mark-4200"

	if handled, err := closeOutside(context.Background(), id, nil, port, false); handled || err != nil {
		t.Fatalf("non-outside = (%v, %v), want (false, nil)", handled, err)
	}
	for _, proc := range []BgProc{bgProc, desktopProc} {
		if handled, err := closeOutside(context.Background(), id, []BgProc{proc}, port, false); !handled || err != ErrOutsideCloseNotInTerminal {
			t.Fatalf("non-cli %s = (%v, %v), want (true, ErrOutsideCloseNotInTerminal)", proc.kind+"/"+proc.entrypoint, handled, err)
		}
	}
	writeRegistry(t, sessDir, "4200.json", map[string]any{"sessionId": id, "entrypoint": "cli", "kind": "interactive"})
	if handled, err := closeOutside(context.Background(), id, []BgProc{cliProc}, port, false); !handled || err != ErrOutsideCloseNotInTerminal {
		t.Fatalf("unverified cli = (%v, %v), want (true, ErrOutsideCloseNotInTerminal)", handled, err)
	}
	writeRegistry(t, sessDir, "4200.json", map[string]any{"sessionId": id, "entrypoint": "cli", "kind": "interactive", "procStart": "mark-4200"})
	secondProc := NewBgProc(4201, id, "cli", "/w", "", "", "interactive", "waiting", 0, "", "", false, 7, "mark-4201", "", 0, "", sessDir)
	if handled, err := closeOutside(context.Background(), id, []BgProc{cliProc, secondProc}, port, false); !handled || err != ErrTakeoverForkOnly {
		t.Fatalf("duplicate live pid = (%v, %v), want (true, ErrTakeoverForkOnly)", handled, err)
	}
	if handled, err := closeOutside(context.Background(), id, []BgProc{cliProc}, port, true); !handled || err != ErrTakeoverChanged {
		t.Fatalf("live pane agent = (%v, %v), want (true, ErrTakeoverChanged)", handled, err)
	}
}

// TestScanTakeoverWritersSelection drives the scan state machine through a
// temp profile with a scripted port, covering session filter, start-mark
// mismatch, the duplicate-writer refusal and the single happy writer.
func TestScanTakeoverWritersSelection(t *testing.T) {
	profile := t.TempDir()
	sess := filepath.Join(profile, "sessions")
	if err := os.MkdirAll(sess, 0o755); err != nil {
		t.Fatal(err)
	}
	port := newFakeWriterPort()
	port.alive[1001] = true
	port.alive[1002] = true
	port.alive[1003] = true
	port.marks[1001] = "mark-1"
	port.marks[1002] = "mark-2"
	port.marks[1003] = "mark-3"

	base := map[string]any{"entrypoint": "cli", "kind": "interactive"}
	// Wrong session: ignored.
	writeRegistry(t, sess, "1001.json", mergeRec(base, map[string]any{"sessionId": "other", "procStart": "mark-1"}))
	// Same session but a mismatched file/kernel start: skipped.
	writeRegistry(t, sess, "1002.json", mergeRec(base, map[string]any{"sessionId": "sid", "procStart": "file-2"}))
	// The one matching writer (file mark equals the kernel mark).
	writeRegistry(t, sess, "1003.json", mergeRec(base, map[string]any{"sessionId": "sid", "procStart": "mark-3", "startedAt": 7}))

	w, err := ScanTakeoverWriters("sid", profile, port)
	if err != nil {
		t.Fatalf("ScanTakeoverWriters: %v", err)
	}
	if w.PID() != 1003 || !w.Interactive() || !w.Matches() {
		t.Fatalf("unexpected writer %+v", w)
	}

	// A second matching live writer is a fork-only refusal.
	port.alive[1004] = true
	port.marks[1004] = "mark-4"
	writeRegistry(t, sess, "1004.json", mergeRec(base, map[string]any{"sessionId": "sid", "procStart": "mark-4"}))
	if _, err := ScanTakeoverWriters("sid", profile, port); err != ErrTakeoverForkOnly {
		t.Fatalf("second writer err = %v, want ErrTakeoverForkOnly", err)
	}
}

func mergeRec(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
