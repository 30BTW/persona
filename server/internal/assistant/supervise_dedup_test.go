//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestSupervisionPRConflictDedupPersistsAcrossHeadsAndRestart(t *testing.T) {
	st := &memStore{}
	ctx := context.Background()
	now := time.Now()
	url := "https://github.com/example/app/pull/12"
	for i, tc := range []struct {
		todo, url, head string
		want            int
	}{
		{"todo_example", url, "head-a", 1},
		{"todo_example", url, "head-a", 0},
		{"todo_example", url, "head-b", 1},
		{"todo_example", url, "head-a", 0},
		{"todo_other", url, "head-a", 1},
		{"todo_example", "https://github.com/example/app/pull/13", "head-a", 1},
	} {
		// Each pass is a manager restart, beyond the ordinary deduplication window.
		s, _ := newQuietServiceOn(t, st)
		e := prompts.SuperviseEntry{ID: tc.todo, Kind: sigPRConflict, AgentID: fmt.Sprintf("agent-%d", i),
			Last: fmt.Sprintf("Unrelated agent update %d.", i), Ask: "A new question."}
		g := superviseSignal{Todo: tc.todo, Kind: sigPRConflict, Key: tc.url + "@" + tc.head,
			Machine: fmt.Sprintf("machine-%d", i), Session: e.AgentID, To: fmt.Sprintf("conversation-%d", i)}
		out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Duration(i)*time.Hour))
		if err != nil || len(out) != tc.want {
			t.Fatalf("pass %d (%+v): %d entries, %v; want %d", i, tc, len(out), err, tc.want)
		}
	}
	var history map[string]superviseFingerprint
	if ok, err := st.Setting(ctx, superviseDedupKey, &history); err != nil || !ok || len(history) != 4 {
		t.Fatalf("per-head history = %+v, %v, %v", history, ok, err)
	}
	for key, seen := range history {
		if !seen.Permanent {
			t.Fatalf("conflict fingerprint expires: %s = %+v", key, seen)
		}
	}
}

func TestSupervisionDraftPRDedupRetriesUndeliveredBeforeGoingPermanent(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx, now := context.Background(), time.Now()
	url := "https://github.com/example/app/pull/12"
	e := prompts.SuperviseEntry{ID: "todo_example", Kind: sigDraftPR}
	g := superviseSignal{Todo: e.ID, Kind: sigDraftPR, Key: url + "@head-a", PRURL: url}
	stopSupervisionTimers(s)
	s.signal(g) // durable delivery obligation, still unacknowledged after the reservation below
	out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
	if err != nil || len(out) != 1 {
		t.Fatalf("first reservation = %v, %v", out, err)
	}
	if pending := storedSupervisePending(t, s); pending[g.id()].Key != g.Key {
		t.Fatalf("delivery obligation was not retained before restart: %+v", pending)
	}

	// A restart loses rollback but not the dedup reservation or the pending obligation. The permanent head must not
	// suppress this retry: no delivery or queue admission happened between those two durable writes.
	simulateSupervisionRestart(t, s)
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("undelivered permanent draft was suppressed: %d entries, %v; pending=%+v", len(out), err, storedSupervisePending(t, s))
	}
	s.ackSupervisePending([]superviseSignal{g}) // the retry really went out
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, []superviseSignal{g})
	s.supervise.dedupMu.Unlock()
	simulateSupervisionRestart(t, s)
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(2*time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("an acknowledged draft head repeated permanently: %v, %v", out, err)
	}
}

func TestSupervisionPRConflictDedupKeepsPermanentEntriesDuringOrdinaryExpiry(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx, now := context.Background(), time.Now()
	e := prompts.SuperviseEntry{ID: "todo_example", Last: "No task delivery yet."}
	conflict := superviseSignal{Todo: e.ID, Kind: sigPRConflict, Key: "https://github.com/example/app/pull/12@head-a"}
	idle := superviseSignal{Todo: e.ID, Kind: sigNeedsYou, Key: "turn-a"} // a kind that keeps the short window (keptUntilChange)
	for _, g := range []superviseSignal{conflict, idle} {
		if _, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now); err != nil {
			t.Fatal(err)
		}
	}
	out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{idle}, now.Add(time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("ordinary fingerprint stopped expiring: %v, %v", out, err)
	}
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{conflict}, now.Add(2*time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("ordinary cleanup expired a permanent conflict: %v, %v", out, err)
	}
}

func TestSupervisionPRConflictAndAllStoppedDedupHaveIndependentLifetimes(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	task, agents := stoppedFixture(now)
	stopped, ok := allStoppedSignal(task, nil, agents, now)
	if !ok {
		t.Fatal("fixture did not produce an all-stopped signal")
	}
	conflict := superviseSignal{Todo: task.ID, Kind: sigPRConflict, Key: "https://github.com/example/app/pull/12@head-a"}
	entries := []prompts.SuperviseEntry{{ID: task.ID, Kind: stopped.Kind}, {ID: task.ID, Kind: conflict.Kind}}
	signals := []superviseSignal{stopped, conflict}
	if out, _, _, err := s.reserveSupervision(ctx, entries, signals, now); err != nil || len(out) != 2 {
		t.Fatalf("initial reservation = %d, %v", len(out), err)
	}
	if !stopped.immediate() || !conflict.immediate() {
		t.Fatal("both actionable signals must remain urgent")
	}

	restarted, _ := newQuietServiceOn(t, st)
	if out, _, _, err := restarted.reserveSupervision(ctx, entries, signals, now.Add(time.Hour)); err != nil || len(out) != 0 {
		t.Fatalf("restart or ordinary expiry repeated durable signals: %d, %v", len(out), err)
	}
	if err := restarted.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	task.DoneAt = &now
	restarted.todos.mu.Lock()
	restarted.todos.todos[task.ID] = &task
	restarted.todos.mu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)

	var history map[string]superviseFingerprint
	if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil {
		t.Fatal(err)
	}
	stoppedKey, _ := digestFingerprint(entries[0], stopped)
	conflictKey, _ := digestFingerprint(entries[1], conflict)
	if _, exists := history[stoppedKey]; exists {
		t.Fatal("closed task retained its all-stopped fingerprint")
	}
	if seen, exists := history[conflictKey]; !exists || !seen.Permanent || seen.Todo != "" {
		t.Fatalf("all-stopped pruning removed or changed conflict history: %+v", history)
	}
}

func TestSupervisionAutomaticSummaryDedupPrunesClosedTasks(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	task, _ := stoppedFixture(now)
	open := task
	open.ID += "_open"
	signals := []superviseSignal{
		{Todo: task.ID, Kind: sigParkedSummary, Key: now.Format(time.DateOnly) + "|dependency", To: "supervisor"},
		{Todo: open.ID, Kind: sigParkedSummary, Key: now.Format(time.DateOnly) + "|dependency", To: "supervisor"},
	}
	entries := []prompts.SuperviseEntry{{ID: task.ID, Kind: sigParkedSummary}, {ID: open.ID, Kind: sigParkedSummary}}
	if out, _, _, err := s.reserveSupervision(ctx, entries, signals, now); err != nil || len(out) != 2 {
		t.Fatalf("initial summary reservation = %d, %v", len(out), err)
	}
	restarted, _ := newQuietServiceOn(t, st)
	if out, _, _, err := restarted.reserveSupervision(ctx, entries, signals, now.Add(time.Hour)); err != nil || len(out) != 0 {
		t.Fatalf("restart or ordinary expiry repeated daily summaries: %d, %v", len(out), err)
	}
	if err := restarted.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	restarted.todos.mu.Lock()
	restarted.todos.todos[task.ID] = &task
	restarted.todos.todos[open.ID] = &open
	restarted.todos.mu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)
	restarted.todos.mu.Lock()
	task.DoneAt = &now
	restarted.todos.mu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)

	var history map[string]superviseFingerprint
	if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil {
		t.Fatal(err)
	}
	closedKey, _ := digestFingerprint(entries[0], signals[0])
	openKey, _ := digestFingerprint(entries[1], signals[1])
	if _, exists := history[closedKey]; exists {
		t.Fatal("closed task retained its automatic-summary fingerprint")
	}
	if seen, exists := history[openKey]; !exists || !seen.Permanent || seen.Todo != open.ID {
		t.Fatalf("pruning removed or unbound the open task's daily summary: %+v", history)
	}
	// Re-read a legacy receipt that predates task binding; it must not leak forever after closure either.
	history[closedKey] = superviseFingerprint{Hash: now.Format(time.DateOnly), At: now, Permanent: true}
	if err := st.PutSetting(ctx, superviseDedupKey, history); err != nil {
		t.Fatal(err)
	}
	restarted.supervise.dedupMu.Lock()
	restarted.supervise.dedup = nil
	restarted.supervise.dedupMu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)
	history = nil
	if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil {
		t.Fatal(err)
	}
	if _, exists := history[closedKey]; exists {
		t.Fatal("closed task retained its legacy automatic-summary fingerprint")
	}
	if _, exists := history[openKey]; !exists {
		t.Fatal("legacy cleanup removed an open task's summary")
	}
}

func TestSupervisionPRConflictReservationRollbackAndFailure(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx, now := context.Background(), time.Now()
	e := prompts.SuperviseEntry{ID: "todo_example", Kind: sigPRConflict}
	g := superviseSignal{Todo: e.ID, Kind: sigPRConflict, Key: "https://github.com/example/app/pull/12@head-a"}
	out, _, rollback, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
	if err != nil || len(out) != 1 {
		t.Fatalf("first reservation = %v, %v", out, err)
	}
	rollback()
	restarted, _ := newQuietServiceOn(t, st)
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("rolled-back conflict was lost after restart: %v, %v", out, err)
	}
	st.FailPuts(errors.New("synthetic dedup write failure"))
	g.Key = "https://github.com/example/app/pull/12@head-b"
	_, kept, _, err := restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(2*time.Hour))
	if err == nil || len(kept) != 1 {
		t.Fatalf("unpersisted reservation was accepted: %v, %v", kept, err)
	}
	st.FailPuts(nil)
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(3*time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("failed reservation poisoned the new head: %v, %v", out, err)
	}
}

func TestSupervisionPRConflictFailedDispatchReleasesReservation(t *testing.T) {
	st := &memStore{}
	st.FailKey(relayKey, errors.New("synthetic relay queue read failure"))
	s, f, task := newPRConflictTask(t, st)
	ctx := context.Background()
	if err := s.applyPRStatus(ctx, task, TodoPRStatus{
		URL: task.PRURL, State: "open", HeadOID: "head-a", Conflicts: true, CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	g, ok := pendingPRConflict(s, task.ID)
	if !ok {
		t.Fatal("no conflict signal")
	}
	f.mu.Lock()
	f.failAssistant = errors.New("synthetic dispatch failure")
	f.mu.Unlock()
	if s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{}) {
		t.Fatal("failed dispatch and queue admission were accepted")
	}
	st.FailKey(relayKey, nil)
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	// Recovery goes through the real digest path: it must persist the restored outbox entry before direct delivery.
	// Calling deliverDigest directly here would bypass the durable prerequisite added with #5732.
	s.superviseTimes = superviseTimings{gather: 1, every: 1, urgent: 1}
	s.sendDigest(ctx)
	waitFor(t, "the recovered conflict after its durable outbox write", func() bool { return len(f.notices()) == 1 })
}

// A park-watch hit opens a new review round even when the worker's answer is the one the supervisor already received:
// the park wake's round Key is part of the fingerprint, so the earlier round's receipt cannot swallow the wake and
// leave the task to the ten-minute cardless fallback (#26188). An ordinary review whose sweep moved its Key stays
// deduplicated (#11614), and so does the park wake's own repeat in the same round.
func TestParkWakeReviewNewRoundBypassesIdenticalAnswerDedup(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	now := time.Now()
	entry := prompts.SuperviseEntry{ID: "todo_watch", Kind: sigReview, AgentID: "worker1", Machine: "box",
		Last: "MR review complete: no blocking findings, ready to approve."}
	g := superviseSignal{Todo: "todo_watch", Kind: sigReview, Machine: "box", Session: "worker1", To: "conv1"}
	for i, tc := range []struct {
		key      string
		parkWake bool
		at       time.Duration
		want     int
	}{
		{"review@2026-12-09T09:35:54Z", false, 0, 1},
		{"review@2026-12-09T09:36:00Z", false, time.Minute, 0},
		{"review@2026-12-09T11:22:28Z", true, 47 * time.Minute, 1},
		{"review@2026-12-09T11:22:28Z", true, 48 * time.Minute, 0},
	} {
		g.Key, g.ParkWake = tc.key, tc.parkWake
		out, kept, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(tc.at))
		if err != nil || len(out) != tc.want || tc.want == 1 && len(kept) != 1 {
			t.Fatalf("pass %d (%+v): out=%d kept=%d err=%v, want %d", i, tc, len(out), len(kept), err, tc.want)
		}
	}
}
