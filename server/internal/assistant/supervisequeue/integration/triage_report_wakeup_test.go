package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
)

// triageDecisionStore wraps keptStore to supply deterministic supervision_triage verdicts in synctest without network IO.
type triageDecisionStore struct {
	keptStore
	mu       sync.Mutex
	decision string
	onQuery  func()
	queried  []string
	saved    []db.SupervisionTriageRow
}

func (s *triageDecisionStore) SupervisionTriage(_ context.Context, ids []string) (map[string]string, error) {
	s.mu.Lock()
	s.queried = append(s.queried, ids...)
	decision := s.decision
	onQuery := s.onQuery
	s.mu.Unlock()
	if onQuery != nil {
		onQuery()
	}
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if decision != "" {
			out[id] = decision
		}
	}
	return out, nil
}

func (s *triageDecisionStore) SaveSupervisionTriage(_ context.Context, rows []db.SupervisionTriageRow) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved = append(s.saved, rows...)
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Decision
	}
	return out, nil
}

func (s *triageDecisionStore) DeferredSupervision(context.Context, time.Time, time.Time) ([]db.SupervisionTriageRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.SupervisionTriageRow(nil), s.saved...), nil
}

func (s *triageDecisionStore) SupervisionBriefed(context.Context, []string, time.Time) error {
	return nil
}

func (s *triageDecisionStore) queriedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queried)
}

func enableSupervisionTriage(w *stopWorld, decision string) *triageDecisionStore {
	var cfg map[string]any
	_ = json.Unmarshal(w.st.rawSetting("assistant"), &cfg)
	cfg["supervision_triage"] = true
	w.st.seedSetting("assistant", cfg)
	ts := &triageDecisionStore{
		keptStore: keptStore{failingStore{w.st, w.fails, w.links}},
		decision:  decision,
	}
	w.with = func(opts assistant.Options) assistant.Options {
		opts.Store = func() assistant.Store { return ts }
		return opts
	}
	return ts
}

func seedReworkExternalWait(w *stopWorld, at time.Time) {
	w.st.mu.Lock()
	for i := range w.st.supervision {
		if w.st.supervision[i].TodoID == stopTask {
			w.st.supervision[i].State = "rework"
			w.st.supervision[i].Round = 3
		}
	}
	w.st.mu.Unlock()
	w.st.seedSetting("assistant.report_stages", map[string]any{
		stopTask: map[string]any{
			"phase":         "waiting",
			"observed_wait": true,
			"runtime_at":    at,
			"pr":            "https://github.com/example/repo/pull/42",
			"wait_state": map[string]any{
				"waiting_on": "external",
				"wait_target": map[string]any{
					"kind": "pr",
					"ref":  "https://github.com/example/repo/pull/42",
				},
				"reason": "Waiting for PR review and merge",
			},
		},
	})
}

func reportDoneSignal(at time.Time, detail string) map[string]any {
	return map[string]any{
		"Todo":    stopTask,
		"Kind":    "report",
		"Report":  "done",
		"Key":     at.UTC().Format(time.RFC3339Nano),
		"At":      at.UTC(),
		"Machine": "server",
		"Session": stopAgent,
		"Detail":  detail,
	}
}

func idleStopSignal(work, at time.Time, detail string) map[string]any {
	return map[string]any{
		"Todo":       stopTask,
		"Kind":       "idle",
		"Key":        work.UTC().Format(time.RFC3339Nano),
		"At":         at.UTC(),
		"Detail":     detail,
		"Unfinished": true,
	}
}

// Reproduces the production swallow: when a worker calls report_to_supervisor(done) during a rework round with open
// delivery PRs, done_auto judges not_done and releases the held sigReport(done) alongside sigIdle. When
// supervision_triage defers sigIdle, settling sigIdle must not stamp TurnHandled and swallow sigReport(done) in the
// subsequent reserveBatch call.
func TestDeferredTriageIdleDoesNotSwallowCoBatchedReportDone(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		const reportText = "Updated open PR and pushed fixes, ready for review"
		ts := enableSupervisionTriage(w, "defer")
		now := time.Now().UTC()
		seedReworkExternalWait(w, now.Add(-2*time.Minute))

		reportAt := w.work.Add(2 * time.Minute)
		w.raise(
			reportDoneSignal(reportAt, reportText),
			idleStopSignal(w.work, now, stopReason),
		)

		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})

		if ts.queriedCount() != 1 {
			t.Fatalf("supervision_triage queried %d signal(s), want 1 (only sigIdle)", ts.queriedCount())
		}
		sent := w.sentSince(0)
		if len(sent) != 1 || !strings.Contains(sent[0], reportText) {
			t.Fatalf("expected supervisor wake carrying report_to_supervisor(done), got %d message(s): %q", len(sent), sent)
		}
		if sig := w.noted(); sig.Told == nil || sig.TakenBack {
			t.Fatalf("deferred sigIdle receipt = %+v, want Told != nil and TakenBack == false", sig)
		}

		// A restarted manager must not replay either the deferred idle or the delivered report.
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		if again := w.sentSince(len(sent)); len(again) != 0 {
			t.Fatalf("restarted manager replayed unexpected wakes: %q", again)
		}
	})
}

// Even across separate digest batches, a sigIdle deferred to the briefing never woke the supervisor and must not
// suppress an explicit sigReport from the same turn arriving afterwards.
func TestDeferredTriageIdleDoesNotSwallowSubsequentSameTurnReport(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		const reportText = "Pushed review fixes and awaiting merge decision"
		ts := enableSupervisionTriage(w, "defer")
		now := time.Now().UTC()
		seedReworkExternalWait(w, now.Add(-2*time.Minute))

		// Batch 1: only sigIdle is screened and deferred to the briefing.
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		if ts.queriedCount() != 1 {
			t.Fatalf("supervision_triage queried %d signal(s), want 1", ts.queriedCount())
		}
		if sent := w.sentSince(0); len(sent) != 0 {
			t.Fatalf("pure deferred sigIdle unexpectedly woke supervisor: %q", sent)
		}

		// Batch 2: explicit report_to_supervisor(done) from the same turn arrives after deferral.
		reportAt := w.work.Add(2 * time.Minute)
		w.raise(reportDoneSignal(reportAt, reportText))
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		sent := w.sentSince(0)
		if len(sent) != 1 || !strings.Contains(sent[0], reportText) {
			t.Fatalf("same-turn sigReport after deferred sigIdle was swallowed: %q", sent)
		}
	})
}

// When a task becomes routine-suppressed while supervision_triage is deciding, screenModelSupervision classifies
// sigIdle as obsolete. Settling obsolete must mark sigIdle taken back without writing TurnHandled so a co-batched
// explicit sigReport(done) still wakes the supervisor.
func TestObsoleteTriageIdleDoesNotSwallowCoBatchedReport(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		const reportText = "Finished rework while owner input arrived mid-triage"
		ts := enableSupervisionTriage(w, "wake")
		now := time.Now().UTC()
		seedReworkExternalWait(w, now.Add(-2*time.Minute))
		// Place the owner instruction 10ms after stopGather so sigIdle passes screenMechanicalSignals and
		// digestEntryRecheck into supervision_triage at t=stopGather (after startup's superviseWatch has settled),
		// then advance the synctest virtual clock by 11ms inside SupervisionTriage so routineSignalSuppressed
		// classifies sigIdle as obsolete.
		ownerInputAt := now.Add(stopGather + 10*time.Millisecond)
		ownerWork, err := json.Marshal([]map[string]any{{
			"machine_id": "server",
			"session_id": stopAgent,
			"instruction": map[string]any{
				"at":      ownerInputAt,
				"source":  "app",
				"excerpt": "Checking the PR status now",
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		w.st.mu.Lock()
		for i := range w.st.supervision {
			if w.st.supervision[i].TodoID == stopTask {
				w.st.supervision[i].State = "rework"
				w.st.supervision[i].OwnerWork = ownerWork
			}
		}
		w.st.mu.Unlock()
		ts.onQuery = func() {
			if wait := time.Until(ownerInputAt.Add(time.Millisecond)); wait > 0 {
				time.Sleep(wait) // sleep-ok: advances only the synctest virtual clock
			}
		}

		reportAt := w.work.Add(2 * time.Minute)
		rep := reportDoneSignal(reportAt, reportText)
		rep["At"] = now // gather with sigIdle at t=stopGather while preserving same-turn Key
		w.raise(
			rep,
			idleStopSignal(w.work, now, stopReason),
		)

		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})

		if ts.queriedCount() != 1 {
			t.Fatalf("supervision_triage queried %d signal(s), want 1 (only sigIdle)", ts.queriedCount())
		}
		sent := w.sentSince(0)
		if len(sent) != 1 || !strings.Contains(sent[0], reportText) || strings.Contains(sent[0], stopReason) {
			t.Fatalf("expected wake carrying only sigReport(done) after obsolete sigIdle, got %d message(s): %q", len(sent), sent)
		}
		if sig := w.noted(); sig.Told == nil || !sig.TakenBack {
			t.Fatalf("obsolete sigIdle receipt = %+v, want Told != nil and TakenBack == true (sent=%q)", sig, sent)
		}
	})
}

// Control: a task parked in waiting(external) with no new report_to_supervisor stays deferred and never false-wakes,
// including across manager restarts.
func TestPureExternalWaitDeferredIdleDoesNotFalseWake(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		ts := enableSupervisionTriage(w, "defer")
		now := time.Now().UTC()
		seedReworkExternalWait(w, now.Add(-2*time.Minute))

		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		if ts.queriedCount() != 1 {
			t.Fatalf("supervision_triage queried %d signal(s), want 1", ts.queriedCount())
		}
		if sent := w.sentSince(0); len(sent) != 0 {
			t.Fatalf("pure external wait sigIdle woke supervisor: %q", sent)
		}
		if sig := w.noted(); sig.Told == nil || sig.TakenBack {
			t.Fatalf("deferred sigIdle receipt = %+v, want Told != nil and TakenBack == false", sig)
		}

		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		if sent := w.sentSince(0); len(sent) != 0 {
			t.Fatalf("restarted manager false-woke on pure external wait: %q", sent)
		}
	})
}

// When routineSignalSuppressed drops sigIdle (for example, while an owner wait is present on the task), turnsOutdated
// settles sigIdle as taken back without waking the supervisor; that must not record TurnHandled and swallow a
// co-batched explicit sigReport(done) from the same turn.
func TestSuppressedRoutineIdleDoesNotSwallowCoBatchedReport(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		const reportText = "Finished rework and reported done while prior owner wait existed"
		now := time.Now().UTC()
		w.st.mu.Lock()
		for i := range w.st.supervision {
			if w.st.supervision[i].TodoID == stopTask {
				w.st.supervision[i].State = "rework"
				w.st.supervision[i].Waits = []byte(`{"work":"` + w.work.Add(-time.Hour).Format(time.RFC3339Nano) + `","at":"` + now.Add(-10*time.Second).Format(time.RFC3339Nano) + `","reason":"earlier wait"}`)
			}
		}
		w.st.mu.Unlock()

		reportAt := w.work.Add(2 * time.Minute)
		w.raise(
			reportDoneSignal(reportAt, reportText),
			idleStopSignal(w.work, now, stopReason),
		)

		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})

		sent := w.sentSince(0)
		if len(sent) != 1 || !strings.Contains(sent[0], reportText) {
			t.Fatalf("expected co-batched sigReport(done) to survive routine-suppressed sigIdle, got %d message(s): %q", len(sent), sent)
		}
		if sig := w.noted(); sig.Told == nil || !sig.TakenBack {
			t.Fatalf("routine-suppressed sigIdle receipt = %+v, want Told != nil and TakenBack == true", sig)
		}
	})
}

// Regression control: once sigIdle IS actually delivered to the supervisor (triage returns wake), a late duplicate
// sigReport from the same turn is still suppressed by TurnHandled.
func TestDeliveredTriageWakeIdleStillSuppressesLateSameTurnReport(t *testing.T) {
	stopTest(t, func(t *testing.T, w *stopWorld) {
		enableSupervisionTriage(w, "wake")

		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		if sent := w.sentSince(0); len(sent) != 1 {
			t.Fatalf("expected 1 wake for delivered sigIdle, got %d: %q", len(sent), sent)
		}

		reportAt := w.work.Add(2 * time.Minute)
		w.raise(reportDoneSignal(reportAt, "Late duplicate report from already-woken turn"))
		w.life(func(svc *assistant.Service) {
			w.passes(svc)
		})
		if sent := w.sentSince(0); len(sent) != 1 {
			t.Fatalf("late same-turn sigReport after delivered sigIdle re-woke supervisor: %q", sent)
		}
	})
}
