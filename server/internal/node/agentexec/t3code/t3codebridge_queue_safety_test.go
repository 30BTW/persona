package t3code

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/sqlitecli"
	"pgregory.net/rapid"
)

// stubHeldRunsSQLite installs a tiny fake sqlite3 script on PATH so held-queue send_now tests
// run deterministically even on hosts without the sqlite3 CLI binary.
func stubHeldRunsSQLite(t *testing.T, rows []t3codeQueuedRun) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub for sqlite3")
	}
	db := filepath.Join(os.Getenv("T3CODE_HOME"), "userdata", StateDB)
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	dataFile := filepath.Join(binDir, "runs.json")
	if err := os.WriteFile(dataFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *orchestration_v2_projection_runs*) cat " + "'" + dataFile + "'" + " ;;\n" +
		"  *) printf '[]\\n' ;;\n" +
		"esac\n"
	sqliteBin := filepath.Join(binDir, "sqlite3")
	if err := os.WriteFile(sqliteBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t3SQLiteResolver = sqlitecli.Resolver{}
	t.Cleanup(func() { t3SQLiteResolver = sqlitecli.Resolver{} })
}

func TestT3CodeSendNowContinuesPastNotQueuedAndPreservesOrder(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{
		"thr-3": {{"run-q1", "first"}, {"run-q2", "second"}, {"run-q3", "third"}},
	}
	// After run-q1 is cancelled, simulate run-q2 disappearing concurrently in T3 Code
	// while run-q3 remains held in the queue.
	removedQ2 := false
	f.onCancel = func(tid, run string, _ bool) {
		if tid == "thr-3" && run == "run-q2" && !removedQ2 {
			removedQ2 = true
			f.queue["thr-3"] = slices.DeleteFunc(slices.Clone(f.queue["thr-3"]), func(q t3codeFakeQueued) bool {
				return q.run == "run-q2"
			})
		}
	}
	h := startT3CodeQueue(t, f)
	stubHeldRunsSQLite(t, []t3codeQueuedRun{
		{RunID: "run-q1", Held: 1},
		{RunID: "run-q2", Held: 1},
		{RunID: "run-q3", Held: 1},
	})

	raw, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
	if err != nil || !strings.Contains(string(raw), `"sent":true`) {
		t.Fatalf("send now = %s, %v", raw, err)
	}
	// run-q3 must be cancelled before re-sending so first does not land behind a still-held third,
	// and only the actually cancelled messages (first, third) are re-sent in order.
	want := []string{
		"cancel full thr-3 run-q1",
		"cancel full thr-3 run-q3",
		"send thr-3 first",
		"send thr-3 third",
	}
	if !slices.Equal(f.ops(), want) {
		t.Fatalf("T3 Code got\n%q\nwant\n%q", f.ops(), want)
	}
	f.mu.Lock()
	remaining := len(f.queue["thr-3"])
	f.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("held tail remained in queue after send_now: %d item(s)", remaining)
	}
}

func TestT3CodeSendNowMidCancelEscalationDoesNotDropCanceledHead(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{
		"thr-4": {{"run-q1", "first"}, {"run-q2", "second"}},
	}
	// thr-4 begins at approval-required so run-q1 cancels on the bridge's MCP session;
	// before run-q2 is cancelled, thr-4 escalates to full-access on the server.
	escalated := false
	f.onCancel = func(tid, run string, fullAccess bool) {
		if tid == "thr-4" && run == "run-q2" && !fullAccess && !escalated {
			escalated = true
			for _, th := range f.threads {
				if th["threadId"] == "thr-4" {
					th["runtimeMode"] = "full-access"
				}
			}
		}
	}
	h := startT3CodeQueue(t, f)
	stubHeldRunsSQLite(t, []t3codeQueuedRun{
		{RunID: "run-q1", Held: 1},
		{RunID: "run-q2", Held: 1},
	})

	raw, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-4"})
	if err != nil || !strings.Contains(string(raw), `"sent":true`) {
		t.Fatalf("send now = %s, %v", raw, err)
	}
	want := []string{
		"cancel mcp thr-4 run-q1",
		"cancel full thr-4 run-q2",
		"send thr-4 first",
		"send thr-4 second",
	}
	if !slices.Equal(f.ops(), want) {
		t.Fatalf("T3 Code got\n%q\nwant\n%q", f.ops(), want)
	}
}

func TestT3CodeSendNowMidCancelEscalationFailureReturnsInDoubt(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.noPairing = true // full-access fallback cannot sign in
	f.queue = map[string][]t3codeFakeQueued{
		"thr-4": {{"run-q1", "first"}, {"run-q2", "second"}},
	}
	f.onCancel = func(tid, run string, fullAccess bool) {
		if tid == "thr-4" && run == "run-q2" && !fullAccess {
			for _, th := range f.threads {
				if th["threadId"] == "thr-4" {
					th["runtimeMode"] = "full-access"
				}
			}
		}
	}
	h := startT3CodeQueue(t, f)
	stubHeldRunsSQLite(t, []t3codeQueuedRun{
		{RunID: "run-q1", Held: 1},
		{RunID: "run-q2", Held: 1},
	})

	_, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-4"})
	// run-q1 was already cancelled on T3 Code before the full-access fallback failed,
	// so send_now must report send_now_in_doubt (delivered: "unknown"), never delivered: "none".
	if code, data := refusalOf(t, err); code != "send_now_in_doubt" || data["delivered"] != "unknown" {
		t.Fatalf("err = %s %v, want send_now_in_doubt with delivered=unknown", code, data)
	}
}

func TestT3CodeSendNowAllNotQueuedReturnsNothingQueued(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQueueThreads()
	f.queue = map[string][]t3codeFakeQueued{
		"thr-3": {{"run-q1", "first"}},
	}
	f.onCancel = func(tid, run string, _ bool) {
		if tid == "thr-3" && run == "run-q1" {
			f.queue["thr-3"] = nil
		}
	}
	h := startT3CodeQueue(t, f)
	stubHeldRunsSQLite(t, []t3codeQueuedRun{
		{RunID: "run-q1", Held: 1},
	})

	_, err := h.call(t, "session.queue.send_now", map[string]any{"session_id": "t3code-thr-3"})
	if code, data := refusalOf(t, err); code != "nothing_queued" || data["delivered"] != "none" {
		t.Fatalf("err = %s %v, want nothing_queued with delivered=none", code, data)
	}
}

func TestRapidCancelHeldRunsInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 12).Draw(rt, "n")
		queue := make([]t3codeQueued, n)
		texts := make([]string, n)
		present := make(map[string]bool, n)
		for i := range n {
			id := fmt.Sprintf("run-%d", i)
			queue[i] = t3codeQueued{RunID: id, Text: fmt.Sprintf("msg-%d", i)}
			texts[i] = queue[i].Text
			present[id] = rapid.Bool().Draw(rt, fmt.Sprintf("present_%d", i))
		}
		escalateAt := rapid.IntRange(-1, n-1).Draw(rt, "escalate_at")
		fullAccessOK := rapid.Bool().Draw(rt, "full_access_ok")
		transientAt := rapid.IntRange(-1, n-1).Draw(rt, "transient_at")

		var serverCanceled []string
		serverCanceledSet := map[string]bool{}
		escalated := false

		runOnThread := func(do func(cancel func(string) error) error) error {
			execPass := func(fullAccess bool) error {
				return do(func(runID string) error {
					idx := slices.IndexFunc(queue, func(q t3codeQueued) bool { return q.RunID == runID })
					if idx < 0 {
						rt.Fatalf("unexpected runID %q", runID)
					}
					if !fullAccess && escalateAt >= 0 && idx >= escalateAt {
						escalated = true
						return &t3codeToolError{Code: "runtime_mode_escalation_denied", Message: "escalated"}
					}
					if transientAt >= 0 && idx == transientAt && present[runID] {
						return errors.New("transient transport failure")
					}
					if !present[runID] {
						return &t3codeToolError{Code: "orchestration_error", Message: "The run is no longer queued."}
					}
					if serverCanceledSet[runID] {
						rt.Fatalf("run %q cancelled more than once", runID)
					}
					present[runID] = false
					serverCanceledSet[runID] = true
					serverCanceled = append(serverCanceled, texts[idx])
					return nil
				})
			}
			err := execPass(false)
			if t3codeEscalationDenied(err) {
				if !fullAccessOK {
					return &t3codeSignInError{err: errors.New("pairing unavailable")}
				}
				return execPass(true)
			}
			return err
		}

		gotTexts, failedAt, err := cancelHeldRuns(queue, texts, runOnThread)
		_ = escalated
		// Invariant 1: returned canceledTexts matches every server-cancelled message in exact FIFO order.
		if !slices.Equal(gotTexts, serverCanceled) {
			rt.Fatalf("canceledTexts = %q, serverCanceled = %q (err=%v)", gotTexts, serverCanceled, err)
		}
		// Invariant 2: on success, zero originally present held runs remain un-cancelled.
		if err == nil {
			for id, stillHeld := range present {
				if stillHeld {
					rt.Fatalf("run %q remained held after cancelHeldRuns succeeded", id)
				}
			}
			if failedAt != n {
				rt.Fatalf("failedAt = %d on success, want %d", failedAt, n)
			}
		} else {
			if failedAt < 0 || failedAt >= n {
				rt.Fatalf("failedAt = %d out of range [0,%d) on err=%v", failedAt, n, err)
			}
		}
	})
}
