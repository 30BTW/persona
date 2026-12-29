package t3code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func t3codeIdleThread(id, title string) map[string]any {
	return map[string]any{
		"threadId":               id,
		"projectId":              "proj-1",
		"title":                  title,
		"status":                 "completed",
		"providerInstanceId":     "codex",
		"model":                  "gpt-5",
		"runtimeMode":            "approval-required",
		"interactionMode":        "default",
		"itemCount":              1,
		"updatedAt":              "2026-11-20T10:00:00.000Z",
		"pendingBackgroundTasks": []any{},
	}
}

func waitRefreshCycle(t *testing.T, f *fakeT3Code, h *bridgeHost) {
	t.Helper()
	// Two wake cycles guarantee that at least one full refresh() (including map swap and
	// runtime.sessions notification) completed strictly after the caller's state change.
	f.mu.Lock()
	calls := f.listCalls
	f.mu.Unlock()
	h.bridge.wakeSoon()
	waitFor(t, "first refresh after wake", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= calls+1
	})
	h.bridge.wakeSoon()
	waitFor(t, "second refresh after wake", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= calls+2
	})
}

func checkBridgeIdle(t *testing.T, h *bridgeHost) bool {
	t.Helper()
	raw, err := h.call(t, "runtime.check_idle", map[string]any{})
	if err != nil {
		t.Fatalf("runtime.check_idle: %v", err)
	}
	var out struct {
		Idle bool `json:"idle"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode runtime.check_idle: %v", err)
	}
	return out.Idle
}

// A thread started directly with a prompt must survive stale refreshes (or T3 Code projection lag)
// until t3_thread_list actually includes it, remain routable for follow-up RPCs, and prevent
// runtime.check_idle from falsely reporting idle while it is unlisted. Once listed and later
// archived/deleted, it must be dropped normally without being resurrected.
func TestT3CodeStartedThreadSurvivesStaleRefreshAndCheckIdle(t *testing.T) {
	swap(t, &PollInterval, time.Hour)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.startID = "thr-started"
	h := startBridgeHost(t, f, nil)
	waitFor(t, "initial thread listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle before starting a new thread")
	}

	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Hello T3"})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatalf("decode session.start: %v", err)
	}
	sid := started.Session.SessionID
	if sid != "t3code-thr-started" {
		t.Fatalf("started session_id = %q, want t3code-thr-started", sid)
	}

	// Simulate an in-flight stale refresh or projection lag where t3_thread_list still omits thr-started.
	waitRefreshCycle(t, f, h)

	if row := h.sessions()[sid]; row.SessionID != sid || row.Title != "Hello T3" {
		t.Fatalf("started session dropped by stale refresh: got %+v", row)
	}
	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "follow up"}); err != nil {
		t.Fatalf("session.send after stale refresh failed: %v", err)
	}
	f.mu.Lock()
	sends := append([]string(nil), f.sends...)
	f.mu.Unlock()
	if len(sends) != 1 || sends[0] != "thr-started follow up" {
		t.Fatalf("sends = %q, want [thr-started follow up]", sends)
	}
	if checkBridgeIdle(t, h) {
		t.Fatal("runtime.check_idle returned true while newly started thread is not yet listed")
	}

	// Once T3 Code lists the thread as completed, runtime.check_idle becomes true and the pending record retires.
	f.mu.Lock()
	f.threads = []map[string]any{
		t3codeIdleThread("thr-1", "Existing done thread"),
		t3codeIdleThread("thr-started", "Hello T3"),
	}
	f.mu.Unlock()
	waitRefreshCycle(t, f, h)

	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle once started thread is listed as completed")
	}

	// Removing it from t3_thread_list afterwards (archived/deleted) must drop the session cleanly.
	f.mu.Lock()
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.mu.Unlock()
	waitRefreshCycle(t, f, h)

	if row := h.sessions()[sid]; row.SessionID != "" {
		t.Fatalf("archived thread was resurrected after being listed: %+v", row)
	}
	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "too late"}); err == nil {
		t.Fatal("expected session_gone after thread disappeared post-listing")
	} else if code, _ := refusalOf(t, err); code != "session_gone" {
		t.Fatalf("refusal code = %q, want session_gone", code)
	}
}

// Closing a directly started thread before t3_thread_list ever includes it must clear the pending
// record so subsequent refreshes do not keep advertising it and runtime.check_idle returns true.
func TestT3CodeStartedThreadCloseBeforeListed(t *testing.T) {
	swap(t, &PollInterval, time.Hour)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.startID = "thr-close-early"
	h := startBridgeHost(t, f, nil)
	waitFor(t, "initial thread listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Temp task"})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &started); err != nil {
		t.Fatalf("decode session.start: %v", err)
	}
	sid := started.Session.SessionID

	// Keep the thread unlisted through a refresh, then close it before it ever appears in t3_thread_list.
	waitRefreshCycle(t, f, h)
	if _, err := h.call(t, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close: %v", err)
	}

	waitRefreshCycle(t, f, h)
	if row := h.sessions()[sid]; row.SessionID != "" {
		t.Fatalf("closed unlisted started thread remained listed: %+v", row)
	}
	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle after closing unlisted started thread")
	}
}

func newControlledIdleMCPServer(
	t *testing.T,
	getThreads func() []map[string]any,
	onQueueList func(threadID string),
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Params struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		data := map[string]any{}
		switch req.Params.Name {
		case "t3_thread_list":
			data["threads"] = getThreads()
		case "t3_queue":
			if onQueueList != nil {
				tid, _ := req.Params.Args["threadId"].(string)
				onQueueList(tid)
			}
			data["items"] = []any{}
		default:
			t.Errorf("unexpected MCP tool %q", req.Params.Name)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"structuredContent": data},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A concurrent refresh that lists and retires a pending started thread after checkIdle's
// scanThreads returned without that thread (and before checkIdle acquires b.mu) must not let
// checkIdle report idle while the thread's status, background tasks, and queue went unchecked.
func TestT3CodeCheckIdleRejectsStartedThreadRetiredMidScan(t *testing.T) {
	var mu sync.Mutex
	listed := []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	inQueue := make(chan struct{})
	releaseQueue := make(chan struct{})
	var pauseOnce sync.Once

	srv := newControlledIdleMCPServer(t,
		func() []map[string]any {
			mu.Lock()
			defer mu.Unlock()
			out := make([]map[string]any, len(listed))
			copy(out, listed)
			return out
		},
		func(threadID string) {
			if threadID == "thr-1" {
				pauseOnce.Do(func() {
					close(inQueue)
					<-releaseQueue
				})
			}
		},
	)

	b := newT3CodeBridge(newT3CodeMCP(srv.URL, "fixture"), nil, t.Logf)
	proj := t3codeProject{ID: "proj-1", Title: "Demo App", WorkspaceRoot: "/code/demo"}
	pending := t3codeThreadListed{ThreadID: "thr-pending", ProjectID: "proj-1", Title: "New task", Status: "starting"}
	b.mu.Lock()
	b.recordStartedLocked(t3codeSessionID(pending.ThreadID), pending, proj)
	b.mu.Unlock()

	idleCh := make(chan bool, 1)
	go func() {
		idleCh <- b.checkIdle(t.Context())
	}()

	// Wait until scanThreads has returned (without thr-pending) and checkIdle is inspecting queues.
	<-inQueue

	// Simulate a concurrent refresh that now sees thr-pending running and retires it from b.started.
	b.mu.Lock()
	byID := map[string]t3codeThreadListed{
		"thr-1":       {ThreadID: "thr-1", ProjectID: "proj-1", Status: "completed"},
		"thr-pending": {ThreadID: "thr-pending", ProjectID: "proj-1", Status: "running"},
	}
	b.startedRowsLocked(map[string]string{}, byID, map[string]t3codeProject{"proj-1": proj})
	remainingStarted := len(b.started)
	b.mu.Unlock()
	if remainingStarted != 0 {
		t.Fatalf("expected concurrent refresh to retire b.started, got %d entries", remainingStarted)
	}

	close(releaseQueue)
	if idle := <-idleCh; idle {
		t.Fatal("checkIdle returned true even though thr-pending was retired mid-scan without being seen")
	}

	b.mu.Lock()
	leakedScans := len(b.idleScans)
	b.mu.Unlock()
	if leakedScans != 0 {
		t.Fatalf("leaked idleScans entries = %d, want 0", leakedScans)
	}

	// Once a subsequent idle scan actually observes thr-pending as completed with no queue/tasks, idle becomes true.
	mu.Lock()
	listed = []map[string]any{
		t3codeIdleThread("thr-1", "Existing done thread"),
		t3codeIdleThread("thr-pending", "New task"),
	}
	mu.Unlock()
	if !b.checkIdle(t.Context()) {
		t.Fatal("expected idle once subsequent scan verified thr-pending completed")
	}
}

// Even when b.started was empty at scan start, a thread that is both recorded by startThread and
// retired by a concurrent refresh before checkIdle finishes must still fail the idle check if
// scanThreads did not include it.
func TestT3CodeCheckIdleRejectsThreadStartedAndRetiredMidScan(t *testing.T) {
	inQueue := make(chan struct{})
	releaseQueue := make(chan struct{})
	var pauseOnce sync.Once

	srv := newControlledIdleMCPServer(t,
		func() []map[string]any {
			return []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
		},
		func(threadID string) {
			if threadID == "thr-1" {
				pauseOnce.Do(func() {
					close(inQueue)
					<-releaseQueue
				})
			}
		},
	)

	b := newT3CodeBridge(newT3CodeMCP(srv.URL, "fixture"), nil, t.Logf)
	proj := t3codeProject{ID: "proj-1", Title: "Demo App", WorkspaceRoot: "/code/demo"}

	idleCh := make(chan bool, 1)
	go func() {
		idleCh <- b.checkIdle(t.Context())
	}()

	<-inQueue

	// Both start registration and refresh retirement happen while checkIdle is mid-scan.
	b.mu.Lock()
	mid := t3codeThreadListed{ThreadID: "thr-mid", ProjectID: "proj-1", Title: "Mid-scan start", Status: "starting"}
	b.recordStartedLocked(t3codeSessionID(mid.ThreadID), mid, proj)
	byID := map[string]t3codeThreadListed{
		"thr-1":   {ThreadID: "thr-1", ProjectID: "proj-1", Status: "completed"},
		"thr-mid": {ThreadID: "thr-mid", ProjectID: "proj-1", Status: "running"},
	}
	b.startedRowsLocked(map[string]string{}, byID, map[string]t3codeProject{"proj-1": proj})
	remainingStarted := len(b.started)
	b.mu.Unlock()
	if remainingStarted != 0 {
		t.Fatalf("expected b.started retired mid-scan, got %d entries", remainingStarted)
	}

	close(releaseQueue)
	if idle := <-idleCh; idle {
		t.Fatal("checkIdle returned true even though thr-mid was started and retired mid-scan without being seen")
	}

	b.mu.Lock()
	leakedScans := len(b.idleScans)
	b.mu.Unlock()
	if leakedScans != 0 {
		t.Fatalf("leaked idleScans entries = %d, want 0", leakedScans)
	}
}

// When checkIdle's own scan actually sees the pending started thread as completed (with no pending
// background tasks or queued items), concurrent retirement by refresh must still allow idle=true.
func TestT3CodeCheckIdleAllowsIdleWhenPendingThreadSeenAndRetiredMidScan(t *testing.T) {
	inQueue := make(chan struct{})
	releaseQueue := make(chan struct{})
	var pauseOnce sync.Once

	srv := newControlledIdleMCPServer(t,
		func() []map[string]any {
			return []map[string]any{
				t3codeIdleThread("thr-1", "Existing done thread"),
				t3codeIdleThread("thr-done", "Fast thread"),
			}
		},
		func(threadID string) {
			if threadID == "thr-done" {
				pauseOnce.Do(func() {
					close(inQueue)
					<-releaseQueue
				})
			}
		},
	)

	b := newT3CodeBridge(newT3CodeMCP(srv.URL, "fixture"), nil, t.Logf)
	proj := t3codeProject{ID: "proj-1", Title: "Demo App", WorkspaceRoot: "/code/demo"}
	pending := t3codeThreadListed{ThreadID: "thr-done", ProjectID: "proj-1", Title: "Fast thread", Status: "starting"}
	b.mu.Lock()
	b.recordStartedLocked(t3codeSessionID(pending.ThreadID), pending, proj)
	b.mu.Unlock()

	idleCh := make(chan bool, 1)
	go func() {
		idleCh <- b.checkIdle(t.Context())
	}()

	<-inQueue

	// Retire thr-done concurrently while checkIdle already included thr-done in its scan.
	b.mu.Lock()
	byID := map[string]t3codeThreadListed{
		"thr-1":    {ThreadID: "thr-1", ProjectID: "proj-1", Status: "completed"},
		"thr-done": {ThreadID: "thr-done", ProjectID: "proj-1", Status: "completed"},
	}
	b.startedRowsLocked(map[string]string{}, byID, map[string]t3codeProject{"proj-1": proj})
	b.mu.Unlock()

	close(releaseQueue)
	if idle := <-idleCh; !idle {
		t.Fatal("checkIdle returned false even though thr-done was observed completed by this scan")
	}
}

// An in-flight startThread launch must keep checkIdle false before registration, clean up on
// launch failure, and avoid re-inserting into b.started when refresh already listed the thread
// while launch was returning (so subsequent archival never resurrects it).
func TestT3CodeStartThreadInFlightLaunchAndAlreadyListedArchive(t *testing.T) {
	swap(t, &PollInterval, time.Hour)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.startID = "thr-fast-listed"
	h := startBridgeHost(t, f, nil)
	waitFor(t, "initial thread listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	origRun := Run
	inLaunch := make(chan struct{})
	releaseLaunch := make(chan struct{})
	var launchOnce sync.Once
	var failNext bool
	var runMu sync.Mutex
	swap(t, &Run, func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "thread" && args[1] == "start" {
			runMu.Lock()
			fail := failNext
			runMu.Unlock()
			if fail {
				return nil, errors.New("synthetic launch failure")
			}
			launchOnce.Do(func() {
				close(inLaunch)
				<-releaseLaunch
			})
		}
		return origRun(ctx, stdin, args...)
	})

	type startResult struct {
		raw json.RawMessage
		err error
	}
	startCh := make(chan startResult, 1)
	go func() {
		raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Fast project"})
		startCh <- startResult{raw: raw, err: err}
	}()

	<-inLaunch
	if checkBridgeIdle(t, h) {
		t.Fatal("checkIdle returned true while startThread launch was in flight")
	}

	// Simulate T3 Code listing thr-fast-listed while startThread is still returning from launch.
	f.mu.Lock()
	f.threads = []map[string]any{
		t3codeIdleThread("thr-1", "Existing done thread"),
		t3codeIdleThread("thr-fast-listed", "Fast project"),
	}
	f.mu.Unlock()
	waitRefreshCycle(t, f, h)

	close(releaseLaunch)
	res := <-startCh
	if res.err != nil {
		t.Fatalf("session.start failed: %v", res.err)
	}

	h.bridge.mu.Lock()
	_, inStarted := h.bridge.started["thr-fast-listed"]
	launching := h.bridge.launching
	h.bridge.mu.Unlock()
	if inStarted {
		t.Fatal("already-listed thread was added to b.started")
	}
	if launching != 0 {
		t.Fatalf("launching = %d after startThread returned, want 0", launching)
	}

	// Archiving thr-fast-listed right away must drop it without resurrection.
	f.mu.Lock()
	f.threads = []map[string]any{t3codeIdleThread("thr-1", "Existing done thread")}
	f.mu.Unlock()
	waitRefreshCycle(t, f, h)
	if row := h.sessions()["t3code-thr-fast-listed"]; row.SessionID != "" {
		t.Fatalf("archived already-listed thread was resurrected: %+v", row)
	}
	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle after archiving already-listed thread")
	}

	// A failed launch must also restore launching to 0 so checkIdle can report idle.
	runMu.Lock()
	failNext = true
	runMu.Unlock()
	if _, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Will fail"}); err == nil {
		t.Fatal("expected synthetic launch failure")
	}
	if !checkBridgeIdle(t, h) {
		t.Fatal("expected idle after failed launch released launching counter")
	}
}

// Property test over arbitrary interleavings of direct thread starts, stale and fresh refreshes,
// early and post-listing archives, and overlapping checkIdle scans.
func TestRapidStartedThreadRefreshAndIdleScanInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := newT3CodeBridge(nil, nil, func(string, ...any) {})
		proj := t3codeProject{ID: "proj-1", Title: "Demo App", WorkspaceRoot: "/code/demo"}
		projects := map[string]t3codeProject{"proj-1": proj}

		type threadState struct {
			started       bool // startThread completed
			listedOnce    bool // refresh saw this thread in t3_thread_list
			closedEarly   bool // session.close cleared b.started before listing
			archived      bool // archived/deleted on the server
			projected     bool // currently present in server's t3_thread_list
			status        string
			inFlightStart bool
		}
		type openScan struct {
			scan       *t3codeIdleScan
			seen       map[string]bool
			seenAllOK  bool
			everActive map[string]bool // threads present in b.started at any instant during this scan
		}

		numThreads := rapid.IntRange(1, 6).Draw(rt, "num_threads")
		tids := make([]string, numThreads)
		model := make(map[string]*threadState, numThreads)
		for i := range numThreads {
			tid := fmt.Sprintf("thr-%d", i)
			tids[i] = tid
			model[tid] = &threadState{status: "running"}
		}

		// Keep snapshots of previous server lists to simulate stale in-flight refreshes and scans.
		// refresh() runs sequentially in run(), so refresh snapshots advance monotonically even
		// when lagging behind concurrent starts or server projection updates.
		serverHistory := []map[string]string{{}}
		lastRefreshSnapIdx := 0
		snapshotServer := func() map[string]string {
			snap := map[string]string{}
			for _, tid := range tids {
				st := model[tid]
				if st.projected {
					snap[tid] = st.status
				}
			}
			return snap
		}
		recordServerSnap := func() {
			serverHistory = append(serverHistory, snapshotServer())
		}

		var scans []*openScan
		markCurrentStartedOnOpenScans := func() {
			for _, os := range scans {
				for tid := range b.started {
					os.everActive[tid] = true
				}
			}
		}

		steps := rapid.IntRange(10, 45).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0: // start_begin
				tid := rapid.SampledFrom(tids).Draw(rt, "start_begin_tid")
				st := model[tid]
				if st.started || st.inFlightStart {
					continue
				}
				st.inFlightStart = true
				b.mu.Lock()
				b.launching++
				b.mu.Unlock()
			case 1: // start_complete
				tid := rapid.SampledFrom(tids).Draw(rt, "start_done_tid")
				st := model[tid]
				if !st.inFlightStart {
					continue
				}
				st.inFlightStart = false
				st.started = true
				th := t3codeThreadListed{ThreadID: tid, ProjectID: "proj-1", Title: "Task " + tid, Status: "starting"}
				b.mu.Lock()
				b.launching--
				b.recordStartedLocked(t3codeSessionID(tid), th, proj)
				for _, os := range scans {
					os.everActive[tid] = true
				}
				b.mu.Unlock()
			case 2: // start_fail
				tid := rapid.SampledFrom(tids).Draw(rt, "start_fail_tid")
				st := model[tid]
				if !st.inFlightStart {
					continue
				}
				st.inFlightStart = false
				b.mu.Lock()
				b.launching--
				b.mu.Unlock()
			case 3: // server_project (projection catches up for a launched or in-flight thread)
				tid := rapid.SampledFrom(tids).Draw(rt, "project_tid")
				st := model[tid]
				if (!st.started && !st.inFlightStart) || st.closedEarly || st.archived || st.projected {
					continue
				}
				st.projected = true
				st.status = rapid.SampledFrom([]string{"running", "completed"}).Draw(rt, "project_status")
				recordServerSnap()
			case 4: // server_status transition
				tid := rapid.SampledFrom(tids).Draw(rt, "status_tid")
				st := model[tid]
				if !st.projected {
					continue
				}
				st.status = rapid.SampledFrom([]string{"running", "completed"}).Draw(rt, "next_status")
				recordServerSnap()
			case 5: // archive / session.close
				tid := rapid.SampledFrom(tids).Draw(rt, "archive_tid")
				st := model[tid]
				if !st.started {
					continue
				}
				viaClose := rapid.Bool().Draw(rt, "via_close")
				if viaClose {
					b.mu.Lock()
					delete(b.started, tid)
					b.mu.Unlock()
					if !st.listedOnce {
						st.closedEarly = true
					}
				}
				st.archived = true
				st.projected = false
				recordServerSnap()
			case 6: // refresh (fresh or stale snapshot, monotonically non-decreasing)
				snapIdx := len(serverHistory) - 1
				if rapid.Bool().Draw(rt, "stale_refresh") {
					snapIdx = rapid.IntRange(lastRefreshSnapIdx, len(serverHistory)-1).Draw(rt, "stale_refresh_idx")
				}
				lastRefreshSnapIdx = snapIdx
				snap := serverHistory[snapIdx]
				threadOf := map[string]string{}
				byID := map[string]t3codeThreadListed{}
				for tid, status := range snap {
					th := t3codeThreadListed{ThreadID: tid, ProjectID: "proj-1", Title: "Listed " + tid, Status: status}
					byID[tid] = th
					threadOf[t3codeSessionID(tid)] = tid
				}
				b.mu.Lock()
				b.startedRowsLocked(threadOf, byID, projects)
				b.threadOf, b.projects, b.threads = threadOf, projects, byID
				for tid := range snap {
					model[tid].listedOnce = true
				}
				markCurrentStartedOnOpenScans()
				// Invariant 1 & 2 after every refresh:
				for _, tid := range tids {
					st := model[tid]
					sid := t3codeSessionID(tid)
					if st.started && !st.listedOnce && !st.closedEarly {
						if b.started[tid] == nil {
							rt.Fatalf("unlisted started thread %s missing from b.started after refresh", tid)
						}
						if b.threadOf[sid] != tid {
							rt.Fatalf("unlisted started thread %s dropped from b.threadOf after refresh", tid)
						}
						if _, ok := b.threads[tid]; !ok {
							rt.Fatalf("unlisted started thread %s dropped from b.threads after refresh", tid)
						}
					}
					if st.listedOnce || st.closedEarly {
						if b.started[tid] != nil {
							rt.Fatalf("retired/closed thread %s remained in b.started", tid)
						}
						if _, inSnap := snap[tid]; !inSnap {
							if _, ok := b.threads[tid]; ok {
								rt.Fatalf("archived thread %s resurrected after listing/close", tid)
							}
						}
					}
				}
				b.mu.Unlock()
			case 7: // idle_begin
				if len(scans) >= 4 {
					continue
				}
				scan := b.beginIdleScan()
				snapIdx := rapid.IntRange(0, len(serverHistory)-1).Draw(rt, "idle_snap_idx")
				snap := serverHistory[snapIdx]
				seen := map[string]bool{}
				allOK := true
				for tid, status := range snap {
					seen[tid] = true
					if status != "completed" {
						allOK = false
					}
				}
				everActive := map[string]bool{}
				b.mu.Lock()
				for tid := range b.started {
					everActive[tid] = true
				}
				b.mu.Unlock()
				scans = append(scans, &openScan{
					scan:       scan,
					seen:       seen,
					seenAllOK:  allOK,
					everActive: everActive,
				})
			case 8: // idle_finish or abort
				if len(scans) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(scans)-1).Draw(rt, "scan_idx")
				os := scans[idx]
				scans = append(scans[:idx], scans[idx+1:]...)
				if !os.seenAllOK {
					b.endIdleScan(os.scan)
					continue
				}
				b.mu.Lock()
				launchingNow := b.launching
				for tid := range b.started {
					os.everActive[tid] = true
				}
				b.mu.Unlock()
				idle := b.finishIdleScan(os.scan, os.seen)
				// Invariant 3: if finishIdleScan returned true, no launch was in flight and every
				// started thread that existed at scan start, registered mid-scan, or retired
				// mid-scan MUST have been observed (and verified idle) in os.seen.
				if idle {
					if launchingNow > 0 {
						rt.Fatalf("finishIdleScan returned true with launching=%d", launchingNow)
					}
					for tid := range os.everActive {
						if !os.seen[tid] {
							rt.Fatalf("finishIdleScan returned true without seeing started/retired thread %s (seen=%v)", tid, os.seen)
						}
					}
				}
			}
		}

		// Close all remaining open scans and verify Invariant 4 (no leaked scan observers).
		for _, os := range scans {
			b.endIdleScan(os.scan)
		}
		b.mu.Lock()
		leaked := len(b.idleScans)
		b.mu.Unlock()
		if leaked != 0 {
			rt.Fatalf("leaked idleScans = %d after closing all scans", leaked)
		}

		// Invariant 5 (Liveness): if no launch is in flight and a fresh scan sees every currently
		// pending started thread as completed, finishIdleScan must return true.
		b.mu.Lock()
		canBeIdle := b.launching == 0
		freshSeen := map[string]bool{}
		for tid := range b.started {
			freshSeen[tid] = true
		}
		b.mu.Unlock()
		if canBeIdle {
			scan := b.beginIdleScan()
			if !b.finishIdleScan(scan, freshSeen) {
				rt.Fatalf("fresh idle scan returned false even though all pending started threads were seen completed (seen=%v)", freshSeen)
			}
		}
	})
}
