package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestConfirmFailureAfterRecordBlocksDismissAndAvoidsDuplicateRecord(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
	if err != nil || proposal == nil {
		t.Fatalf("proposal=%+v err=%v", proposal, err)
	}
	var recordCalls, closeCalls atomic.Int32
	failClose := true
	confirm := ConfirmHandler(h.store, fullTestCredentials, func(context.Context, db.TodoDecisionRow) error {
		recordCalls.Add(1)
		return nil
	}, func(_ context.Context, id, reason string) error {
		closeCalls.Add(1)
		if failClose {
			return errors.New("close failed after record")
		}
		h.store.mu.Lock()
		row := h.store.todos[id]
		row.DoneAt, row.DoneReason = &now, reason
		h.store.todos[id] = row
		h.store.mu.Unlock()
		return nil
	})
	w, req := proposalRequestForTest("todo_1", "confirm", proposal.ID, "full")
	confirm.ServeHTTP(w, req)
	if w.Code != http.StatusInternalServerError || recordCalls.Load() != 1 || closeCalls.Load() != 1 {
		t.Fatalf("first confirm status=%d record=%d close=%d", w.Code, recordCalls.Load(), closeCalls.Load())
	}

	// After owner decision recording, a concurrent or subsequent dismiss must never turn the proposal into dismissed.
	w, req = proposalRequestForTest("todo_1", "dismiss", proposal.ID, "full")
	DismissHandler(h.store, fullTestCredentials).ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("dismiss succeeded after confirm side effect: status=%d body=%s state=%s",
			w.Code, w.Body.String(), h.store.proposal(t).State)
	}

	// Retrying confirm recovers the close without invoking record a second time.
	failClose = false
	w, req = proposalRequestForTest("todo_1", "confirm", proposal.ID, "full")
	confirm.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm retry status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "_settlement") {
		t.Fatalf("internal settlement metadata leaked onto HTTP wire: %s", w.Body.String())
	}
	var retry proposalAction
	if err := json.Unmarshal(w.Body.Bytes(), &retry); err != nil || !retry.Changed || retry.Proposal.State != db.TodoReconcileProposalConfirmed {
		t.Fatalf("retry=%+v err=%v", retry, err)
	}
	if recordCalls.Load() != 1 || closeCalls.Load() != 2 || h.store.todos["todo_1"].DoneAt == nil {
		t.Fatalf("record=%d close=%d done=%v", recordCalls.Load(), closeCalls.Load(), h.store.todos["todo_1"].DoneAt)
	}
	// Lost-response replay after settlement returns changed=false with zero additional effects.
	w, req = proposalRequestForTest("todo_1", "confirm", proposal.ID, "full")
	confirm.ServeHTTP(w, req)
	var replay proposalAction
	if err := json.Unmarshal(w.Body.Bytes(), &replay); err != nil || replay.Changed || recordCalls.Load() != 1 || closeCalls.Load() != 2 {
		t.Fatalf("replay=%+v err=%v record=%d close=%d", replay, err, recordCalls.Load(), closeCalls.Load())
	}
}

func TestAutoCloseTransientFailureRecoversOnNextSweep(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	h.closeErr = errors.New("transient store failure")
	proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1"))
	if err == nil || proposal == nil || len(h.closes) != 1 || h.store.todos["todo_1"].DoneAt != nil {
		t.Fatalf("first auto close proposal=%+v err=%v closes=%d", proposal, err, len(h.closes))
	}

	// Dismiss cannot override a confirmed-pending automatic close.
	w, req := proposalRequestForTest("todo_1", "dismiss", proposal.ID, "full")
	DismissHandler(h.store, fullTestCredentials).ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("dismiss after auto-close CAS status=%d body=%s", w.Code, w.Body.String())
	}

	// A later sweep after recovery closes the todo once and settles the proposal.
	h.closeErr = nil
	if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err != nil {
		t.Fatalf("recovery sweep err=%v", err)
	}
	if h.store.todos["todo_1"].DoneAt == nil || len(h.closes) != 2 {
		t.Fatalf("recovery did not close todo: done=%v closes=%d", h.store.todos["todo_1"].DoneAt, len(h.closes))
	}
	// Another sweep after settlement is a no-op.
	if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err != nil || len(h.closes) != 2 {
		t.Fatalf("post-settlement sweep err=%v closes=%d", err, len(h.closes))
	}
}

func TestSharedDecisionConcurrentConfirmDismissAndDuplicateLinearizable(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for trial := range 20 {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		if err != nil || proposal == nil {
			t.Fatalf("trial %d proposal=%+v err=%v", trial, proposal, err)
		}
		var recordCalls, closeCalls, confirmChanged, dismissChanged, confirmConflicts, dismissConflicts atomic.Int32
		start := make(chan struct{})
		var wg sync.WaitGroup
		const callersPerSide = 4
		for range callersPerSide {
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				p, changed, err := Confirm(context.Background(), h.store, "todo_1", string(proposal.ID),
					func(context.Context, db.TodoDecisionRow) error {
						recordCalls.Add(1)
						return nil
					},
					func(_ context.Context, id, reason string) error {
						closeCalls.Add(1)
						h.store.mu.Lock()
						row := h.store.todos[id]
						row.DoneAt, row.DoneReason = &now, reason
						h.store.todos[id] = row
						h.store.mu.Unlock()
						return nil
					})
				if errors.Is(err, ErrProposalConflict) {
					confirmConflicts.Add(1)
					return
				}
				if err != nil || p.State != db.TodoReconcileProposalConfirmed {
					t.Errorf("trial %d confirm p=%+v err=%v", trial, p, err)
					return
				}
				if changed {
					confirmChanged.Add(1)
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				p, changed, err := Dismiss(context.Background(), h.store, "todo_1", string(proposal.ID))
				if errors.Is(err, ErrProposalConflict) {
					dismissConflicts.Add(1)
					return
				}
				if err != nil || p.State != db.TodoReconcileProposalDismissed {
					t.Errorf("trial %d dismiss p=%+v err=%v", trial, p, err)
					return
				}
				if changed {
					dismissChanged.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		finalState := h.store.proposal(t).State
		switch finalState {
		case db.TodoReconcileProposalConfirmed:
			if confirmChanged.Load() != 1 || dismissChanged.Load() != 0 || dismissConflicts.Load() != callersPerSide ||
				confirmConflicts.Load() != 0 || recordCalls.Load() != 1 || closeCalls.Load() != 1 || h.store.todos["todo_1"].DoneAt == nil {
				t.Fatalf("trial %d confirmed invariants violated: confirmChanged=%d dismissChanged=%d confirmConflicts=%d dismissConflicts=%d record=%d close=%d done=%v",
					trial, confirmChanged.Load(), dismissChanged.Load(), confirmConflicts.Load(), dismissConflicts.Load(),
					recordCalls.Load(), closeCalls.Load(), h.store.todos["todo_1"].DoneAt)
			}
		case db.TodoReconcileProposalDismissed:
			if dismissChanged.Load() != 1 || confirmChanged.Load() != 0 || confirmConflicts.Load() != callersPerSide ||
				dismissConflicts.Load() != 0 || recordCalls.Load() != 0 || closeCalls.Load() != 0 || h.store.todos["todo_1"].DoneAt != nil {
				t.Fatalf("trial %d dismissed invariants violated: confirmChanged=%d dismissChanged=%d confirmConflicts=%d dismissConflicts=%d record=%d close=%d done=%v",
					trial, confirmChanged.Load(), dismissChanged.Load(), confirmConflicts.Load(), dismissConflicts.Load(),
					recordCalls.Load(), closeCalls.Load(), h.store.todos["todo_1"].DoneAt)
			}
		default:
			t.Fatalf("trial %d unexpected final state: %s", trial, finalState)
		}
	}
}

type noopLockStore struct {
	*fakeStore
}

func (s *noopLockStore) LockTodoReconcileDecision(context.Context, string, string) (func(), error) {
	return func() {}, nil
}

func TestCASFirstLinearizesConfirmVsDismissEvenWithoutLockSerialization(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for trial := range 20 {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		if err != nil || proposal == nil {
			t.Fatalf("trial %d proposal=%+v err=%v", trial, proposal, err)
		}
		store := &noopLockStore{fakeStore: h.store}
		var recordCalls, closeCalls atomic.Int32
		start := make(chan struct{})
		var confirmErr, dismissErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _, confirmErr = Confirm(context.Background(), store, "todo_1", string(proposal.ID),
				func(context.Context, db.TodoDecisionRow) error {
					recordCalls.Add(1)
					return nil
				},
				func(_ context.Context, id, reason string) error {
					closeCalls.Add(1)
					h.store.mu.Lock()
					row := h.store.todos[id]
					row.DoneAt, row.DoneReason = &now, reason
					h.store.todos[id] = row
					h.store.mu.Unlock()
					return nil
				})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _, dismissErr = Dismiss(context.Background(), store, "todo_1", string(proposal.ID))
		}()
		close(start)
		wg.Wait()

		finalState := h.store.proposal(t).State
		if finalState == db.TodoReconcileProposalDismissed {
			if !errors.Is(confirmErr, ErrProposalConflict) || dismissErr != nil || recordCalls.Load() != 0 || closeCalls.Load() != 0 || h.store.todos["todo_1"].DoneAt != nil {
				t.Fatalf("trial %d dismiss won with confirm effects: confirmErr=%v dismissErr=%v record=%d close=%d done=%v",
					trial, confirmErr, dismissErr, recordCalls.Load(), closeCalls.Load(), h.store.todos["todo_1"].DoneAt)
			}
		} else if finalState == db.TodoReconcileProposalConfirmed {
			if !errors.Is(dismissErr, ErrProposalConflict) || confirmErr != nil || recordCalls.Load() != 1 || closeCalls.Load() != 1 || h.store.todos["todo_1"].DoneAt == nil {
				t.Fatalf("trial %d confirm won with dismiss leak: confirmErr=%v dismissErr=%v record=%d close=%d done=%v",
					trial, confirmErr, dismissErr, recordCalls.Load(), closeCalls.Load(), h.store.todos["todo_1"].DoneAt)
			}
		} else {
			t.Fatalf("trial %d unexpected final state: %s", trial, finalState)
		}
	}
}

func TestConfirmCrashPointsAndRestartRecovery(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	t.Run("failure before CAS leaves proposal proposed with zero effects", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		h.store.decideErr = errors.New("db unavailable before CAS")
		recordCalls, closeCalls := 0, 0
		record := func(context.Context, db.TodoDecisionRow) error { recordCalls++; return nil }
		closeOwner := func(_ context.Context, id, reason string) error {
			closeCalls++
			row := h.store.todos[id]
			row.DoneAt, row.DoneReason = &now, reason
			h.store.todos[id] = row
			return nil
		}
		if _, _, err := confirmAt(context.Background(), h.store, "todo_1", string(proposal.ID), record, closeOwner, func() time.Time { return now }); err == nil {
			t.Fatal("expected CAS error")
		}
		if recordCalls != 0 || closeCalls != 0 || h.store.proposal(t).State != db.TodoReconcileProposalProposed {
			t.Fatalf("record=%d close=%d state=%s", recordCalls, closeCalls, h.store.proposal(t).State)
		}
		h.store.decideErr = nil
		got, changed, err := confirmAt(context.Background(), h.store, "todo_1", string(proposal.ID), record, closeOwner, func() time.Time { return now.Add(time.Second) })
		if err != nil || !changed || got.State != db.TodoReconcileProposalConfirmed || recordCalls != 1 || closeCalls != 1 {
			t.Fatalf("retry got=%+v changed=%v err=%v record=%d close=%d", got, changed, err, recordCalls, closeCalls)
		}
	})

	t.Run("crash after close before settlement followed by reopen does not reclose new round", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		h.store.onUpdatePayload = func(toPayload json.RawMessage) error {
			if strings.Contains(string(toPayload), `"settled"`) {
				return errors.New("crash before final settlement")
			}
			return nil
		}
		recordCalls, closeCalls := 0, 0
		record := func(context.Context, db.TodoDecisionRow) error { recordCalls++; return nil }
		closeOwner := func(_ context.Context, id, reason string) error {
			closeCalls++
			row := h.store.todos[id]
			row.DoneAt, row.DoneReason = &now, reason
			h.store.todos[id] = row
			return nil
		}
		if _, _, err := confirmAt(context.Background(), h.store, "todo_1", string(proposal.ID), record, closeOwner, func() time.Time { return now }); err == nil {
			t.Fatal("expected settlement error")
		}
		if recordCalls != 1 || closeCalls != 1 || h.store.todos["todo_1"].DoneAt == nil {
			t.Fatalf("first attempt record=%d close=%d done=%v", recordCalls, closeCalls, h.store.todos["todo_1"].DoneAt)
		}
		// Dismiss is rejected even before settlement completes.
		if _, _, err := dismissAt(context.Background(), h.store, "todo_1", string(proposal.ID), func() time.Time { return now.Add(time.Second) }); !errors.Is(err, ErrProposalConflict) {
			t.Fatalf("dismiss before settle err=%v, want conflict", err)
		}
		// Owner reopens the todo before the confirm retry lands.
		reopenedAt := now.Add(2 * time.Second)
		row := h.store.todos["todo_1"]
		row.DoneAt, row.ReopenedAt = nil, &reopenedAt
		h.store.todos["todo_1"] = row
		h.store.onUpdatePayload = nil

		got, changed, err := confirmAt(context.Background(), h.store, "todo_1", string(proposal.ID), record, closeOwner, func() time.Time { return now.Add(3 * time.Second) })
		if err != nil || changed || got.State != db.TodoReconcileProposalConfirmed || recordCalls != 1 || closeCalls != 1 || h.store.todos["todo_1"].DoneAt != nil {
			t.Fatalf("post-reopen recovery closed new round: got=%+v changed=%v err=%v record=%d close=%d done=%v",
				got, changed, err, recordCalls, closeCalls, h.store.todos["todo_1"].DoneAt)
		}
	})

	t.Run("ask todo confirms without calling closeOwner and recovers settle failure", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_ask_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_ask_1"))
		h.store.onUpdatePayload = func(json.RawMessage) error { return errors.New("settle failed") }
		recordCalls := 0
		record := func(context.Context, db.TodoDecisionRow) error { recordCalls++; return nil }
		if _, _, err := confirmAt(context.Background(), h.store, "todo_ask_1", string(proposal.ID), record, nil, func() time.Time { return now }); err == nil {
			t.Fatal("expected settle failure")
		}
		h.store.onUpdatePayload = nil
		got, changed, err := confirmAt(context.Background(), h.store, "todo_ask_1", string(proposal.ID), record, nil, func() time.Time { return now.Add(time.Second) })
		if err != nil || !changed || got.State != db.TodoReconcileProposalConfirmed || h.store.todos["todo_ask_1"].DoneAt != nil {
			t.Fatalf("ask confirm recovery got=%+v changed=%v err=%v", got, changed, err)
		}
		// Replay after settlement makes no further record calls.
		beforeReplay := recordCalls
		got, changed, err = confirmAt(context.Background(), h.store, "todo_ask_1", string(proposal.ID), record, nil, func() time.Time { return now.Add(2 * time.Second) })
		if err != nil || changed || got.State != db.TodoReconcileProposalConfirmed || recordCalls != beforeReplay {
			t.Fatalf("ask replay got=%+v changed=%v err=%v record=%d/%d", got, changed, err, recordCalls, beforeReplay)
		}
	})

	t.Run("owner confirm recovers interrupted automatic close", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.closeErr = errors.New("auto close crashed")
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1"))
		if err == nil || proposal == nil || h.store.todos["todo_1"].DoneAt != nil {
			t.Fatalf("proposal=%+v err=%v", proposal, err)
		}
		recordCalls, closeCalls := 0, 0
		got, changed, err := confirmAt(context.Background(), h.store, "todo_1", string(proposal.ID),
			func(context.Context, db.TodoDecisionRow) error { recordCalls++; return nil },
			func(_ context.Context, id, reason string) error {
				closeCalls++
				row := h.store.todos[id]
				row.DoneAt, row.DoneReason = &now, reason
				h.store.todos[id] = row
				return nil
			}, func() time.Time { return now.Add(time.Second) })
		if err != nil || !changed || got.State != db.TodoReconcileProposalConfirmed || recordCalls != 1 || closeCalls != 1 || h.store.todos["todo_1"].DoneAt == nil {
			t.Fatalf("owner recovery of auto-close got=%+v changed=%v err=%v record=%d close=%d done=%v",
				got, changed, err, recordCalls, closeCalls, h.store.todos["todo_1"].DoneAt)
		}
	})
}

func TestReopenMatrixSameNewAndOldStillProposedRounds(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	t.Run("new evidence after reopen creates fresh proposal and can auto-close", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		first, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1"))
		if err != nil || first == nil || h.store.todos["todo_1"].DoneAt == nil {
			t.Fatalf("first=%+v err=%v", first, err)
		}
		reopened := now.Add(time.Minute)
		row := h.store.todos["todo_1"]
		row.DoneAt, row.DoneBy, row.DoneReason, row.ReopenedAt = nil, "", "", &reopened
		h.store.todos["todo_1"] = row
		h.reconciler.clock = func() time.Time { return reopened.Add(2 * time.Minute) }

		// Same evidence after reopen cannot create a proposal or re-close.
		same := h.attestation("todo_1")
		same.ObservedAt = reopened.Add(time.Minute)
		if got, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, same); err != nil || got != nil || h.store.todos["todo_1"].DoneAt != nil {
			t.Fatalf("same evidence after reopen got=%+v err=%v done=%v", got, err, h.store.todos["todo_1"].DoneAt)
		}

		// New evidence observed after reopen gets a new proposal and closes the reopened round.
		fresh := h.attestation("todo_1")
		fresh.ExternalRef, fresh.ProofURL, fresh.ObservedAt = "run-2", "https://proof.example/run-2", reopened.Add(time.Minute)
		second, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, fresh)
		if err != nil || second == nil || second.ID == first.ID || h.store.todos["todo_1"].DoneAt == nil || len(h.closes) != 2 {
			t.Fatalf("new evidence after reopen second=%+v err=%v done=%v closes=%d", second, err, h.store.todos["todo_1"].DoneAt, len(h.closes))
		}
	})

	t.Run("old still-proposed round stays visible for owner review and never auto-closes new round", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		oldProposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		if err != nil || oldProposal == nil || oldProposal.State != db.TodoReconcileProposalProposed {
			t.Fatalf("oldProposal=%+v err=%v", oldProposal, err)
		}
		reopened := now.Add(time.Minute)
		row := h.store.todos["todo_1"]
		row.ReopenedAt = &reopened
		h.store.todos["todo_1"] = row
		h.reconciler.clock = func() time.Time { return reopened.Add(time.Minute) }

		// Re-observing the same evidence in ModeAuto must not auto-close the reopened round.
		again := h.attestation("todo_1")
		again.ObservedAt = reopened.Add(30 * time.Second)
		got, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, again)
		if err != nil || got == nil || got.ID != oldProposal.ID || got.State != db.TodoReconcileProposalProposed || len(h.closes) != 0 || h.store.todos["todo_1"].DoneAt != nil {
			t.Fatalf("old still-proposed auto-closed reopened round: got=%+v err=%v closes=%d done=%v", got, err, len(h.closes), h.store.todos["todo_1"].DoneAt)
		}
		// Manual owner confirmation in the reopened round still works and recovers cleanly if interrupted before close.
		failClose := true
		recordCalls, closeCalls := 0, 0
		record := func(context.Context, db.TodoDecisionRow) error { recordCalls++; return nil }
		closeOwner := func(_ context.Context, id, reason string) error {
			closeCalls++
			if failClose {
				return errors.New("interrupted owner close")
			}
			r := h.store.todos[id]
			closedAt := reopened.Add(2 * time.Minute)
			r.DoneAt, r.DoneReason = &closedAt, reason
			h.store.todos[id] = r
			return nil
		}
		if _, _, err := confirmAt(context.Background(), h.store, "todo_1", string(oldProposal.ID), record, closeOwner, func() time.Time { return reopened.Add(time.Minute) }); err == nil {
			t.Fatal("expected first close failure")
		}
		failClose = false
		confirmed, changed, err := confirmAt(context.Background(), h.store, "todo_1", string(oldProposal.ID), record, closeOwner, func() time.Time { return reopened.Add(2 * time.Minute) })
		if err != nil || !changed || confirmed.State != db.TodoReconcileProposalConfirmed || recordCalls != 1 || closeCalls != 2 || h.store.todos["todo_1"].DoneAt == nil {
			t.Fatalf("manual confirm recovery in reopened round: confirmed=%+v changed=%v err=%v record=%d close=%d done=%v",
				confirmed, changed, err, recordCalls, closeCalls, h.store.todos["todo_1"].DoneAt)
		}
	})

	t.Run("interrupted auto-close does not close todo reopened before recovery sweep", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.closeErr = errors.New("interrupted auto close")
		if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err == nil {
			t.Fatal("expected auto-close error")
		}
		reopened := now.Add(time.Minute)
		row := h.store.todos["todo_1"]
		row.ReopenedAt = &reopened
		h.store.todos["todo_1"] = row
		h.closeErr = nil
		h.reconciler.clock = func() time.Time { return reopened.Add(time.Minute) }

		in := h.attestation("todo_1")
		in.ObservedAt = reopened.Add(30 * time.Second)
		if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, in); err != nil {
			t.Fatalf("recovery after reopen err=%v", err)
		}
		if len(h.closes) != 1 || h.store.todos["todo_1"].DoneAt != nil {
			t.Fatalf("interrupted auto-close closed reopened round: closes=%d done=%v", len(h.closes), h.store.todos["todo_1"].DoneAt)
		}
	})
}

func TestAutoCloseRecoveryStaysPendingAfterTransientReadFailures(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	t.Run("transient snapshot error during recovery keeps pending until store recovers", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.closeErr = errors.New("interrupted auto close")
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1"))
		if err == nil || proposal == nil {
			t.Fatalf("initial auto-close proposal=%+v err=%v", proposal, err)
		}
		h.closeErr = nil

		// Sweep 2: initial pre-lock probe succeeds, then post-lock recovery snapshot probe fails transiently.
		var snapCalls int
		h.reconciler.snapshot = func(context.Context, db.TodoRow) (Snapshot, error) {
			snapCalls++
			if snapCalls == 2 {
				return Snapshot{}, errors.New("transient snapshot store timeout")
			}
			return Snapshot{}, nil
		}
		if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err == nil {
			t.Fatal("expected transient snapshot error during recovery")
		}
		if h.store.todos["todo_1"].DoneAt != nil || len(h.closes) != 1 {
			t.Fatalf("unexpected close on transient snapshot error: done=%v closes=%d", h.store.todos["todo_1"].DoneAt, len(h.closes))
		}
		stored, err := h.store.TodoReconcileProposalByID(context.Background(), "todo_1", string(proposal.ID))
		if err != nil {
			t.Fatal(err)
		}
		_, settlement, err := decodeStoredProposal(stored)
		if err != nil || isProposalSettled(stored.State, settlement) {
			t.Fatalf("transient snapshot failure settled proposal prematurely: state=%s settlement=%+v err=%v", stored.State, settlement, err)
		}
		// Dismissal remains rejected while settlement is pending.
		if _, _, err := Dismiss(context.Background(), h.store, "todo_1", string(proposal.ID)); !errors.Is(err, ErrProposalConflict) {
			t.Fatalf("dismiss err=%v, want conflict", err)
		}

		// Sweep 3: once snapshot reads succeed again, recovery closes the todo and settles.
		h.reconciler.snapshot = func(context.Context, db.TodoRow) (Snapshot, error) { return Snapshot{}, nil }
		if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err != nil {
			t.Fatalf("recovered sweep err=%v", err)
		}
		if h.store.todos["todo_1"].DoneAt == nil || len(h.closes) != 2 {
			t.Fatalf("recovered sweep did not close todo: done=%v closes=%d", h.store.todos["todo_1"].DoneAt, len(h.closes))
		}
		stored, _ = h.store.TodoReconcileProposalByID(context.Background(), "todo_1", string(proposal.ID))
		_, settlement, _ = decodeStoredProposal(stored)
		if !isProposalSettled(stored.State, settlement) {
			t.Fatalf("expected settled after successful recovery: settlement=%+v", settlement)
		}
	})

	t.Run("transient blocker and todo read errors during recovery and closeGuard stay retryable", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			setup func(h *harness)
			clear func(h *harness)
		}{
			{
				name: "post-lock blocker read error",
				setup: func(h *harness) {
					var calls int
					h.store.onListBlockers = func() error {
						calls++
						if calls == 2 {
							return errors.New("transient blockers query failure")
						}
						return nil
					}
				},
				clear: func(h *harness) { h.store.onListBlockers = nil },
			},
			{
				name: "post-lock GetTodo error inside autoCloseLiveChecked",
				setup: func(h *harness) {
					var calls int
					h.store.onGetTodo = func() error {
						calls++
						// Call 1: apply's GetTodo; Call 2: maybeAutoClose's initial GetTodo; Call 3: autoCloseLiveChecked.
						if calls == 3 {
							return errors.New("transient todo read failure")
						}
						return nil
					}
				},
				clear: func(h *harness) { h.store.onGetTodo = nil },
			},
			{
				name: "transient snapshot error inside nil-tx closeGuard",
				setup: func(h *harness) {
					var calls int
					h.reconciler.snapshot = func(context.Context, db.TodoRow) (Snapshot, error) {
						calls++
						// Call 1: apply; Call 2: post-lock recovery; Call 3: inside closeGuard(tx=nil).
						if calls == 3 {
							return Snapshot{}, errors.New("transient closeGuard snapshot failure")
						}
						return Snapshot{}, nil
					}
				},
				clear: func(h *harness) {
					h.reconciler.snapshot = func(context.Context, db.TodoRow) (Snapshot, error) { return Snapshot{}, nil }
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
				h.closeErr = errors.New("interrupted auto close")
				proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1"))
				if err == nil || proposal == nil {
					t.Fatalf("initial auto-close proposal=%+v err=%v", proposal, err)
				}
				h.closeErr = nil

				tc.setup(h)
				if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err == nil {
					t.Fatal("expected transient read failure error")
				}
				stored, _ := h.store.TodoReconcileProposalByID(context.Background(), "todo_1", string(proposal.ID))
				_, settlement, _ := decodeStoredProposal(stored)
				if isProposalSettled(stored.State, settlement) || h.store.todos["todo_1"].DoneAt != nil {
					t.Fatalf("transient error settled or closed prematurely: settlement=%+v done=%v", settlement, h.store.todos["todo_1"].DoneAt)
				}

				tc.clear(h)
				if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err != nil {
					t.Fatalf("recovery after transient failure cleared err=%v", err)
				}
				if h.store.todos["todo_1"].DoneAt == nil {
					t.Fatal("expected todo closed once transient failure cleared")
				}
			})
		}
	})

	t.Run("definitive dynamic protection during recovery settles without closing", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.closeErr = errors.New("interrupted auto close")
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1"))
		if err == nil || proposal == nil {
			t.Fatalf("initial auto-close proposal=%+v err=%v", proposal, err)
		}
		h.closeErr = nil

		// Sweep 2: pre-lock check sees unprotected, post-lock check definitively detects an open child.
		var snapCalls int
		h.reconciler.snapshot = func(context.Context, db.TodoRow) (Snapshot, error) {
			snapCalls++
			if snapCalls >= 2 {
				return Snapshot{OpenChildren: true}, nil
			}
			return Snapshot{}, nil
		}
		if _, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, h.attestation("todo_1")); err != nil {
			t.Fatalf("definitive protection suppression err=%v", err)
		}
		stored, _ := h.store.TodoReconcileProposalByID(context.Background(), "todo_1", string(proposal.ID))
		_, settlement, _ := decodeStoredProposal(stored)
		if !isProposalSettled(stored.State, settlement) || h.store.todos["todo_1"].DoneAt != nil {
			t.Fatalf("definitive suppression should settle without closing: settlement=%+v done=%v", settlement, h.store.todos["todo_1"].DoneAt)
		}
	})
}

func TestListProposalsExposesUnsettledOwnerConfirmationUntilSettledOrClosed(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	t.Run("failed record and failed close stay discoverable until retry settles", func(t *testing.T) {
		for _, failStage := range []string{"record", "close"} {
			t.Run(failStage, func(t *testing.T) {
				h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
				proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
				if err != nil || proposal == nil {
					t.Fatalf("create proposal=%+v err=%v", proposal, err)
				}
				recordCalls, closeCalls := 0, 0
				failRecord := failStage == "record"
				failClose := failStage == "close"
				record := func(context.Context, db.TodoDecisionRow) error {
					recordCalls++
					if failRecord {
						return errors.New("record failed")
					}
					return nil
				}
				closeOwner := func(_ context.Context, todoID, reason string) error {
					closeCalls++
					if failClose {
						return errors.New("close failed")
					}
					row := h.store.todos[todoID]
					row.DoneAt, row.DoneReason = &now, reason
					h.store.todos[todoID] = row
					return nil
				}
				if _, _, err := Confirm(context.Background(), h.store, "todo_1", string(proposal.ID), record, closeOwner); err == nil {
					t.Fatalf("expected %s failure", failStage)
				}
				// Client refresh via ListProposals rediscovers the unsettled owner confirmation.
				listed, err := ListProposals(context.Background(), h.store, "todo_1")
				if err != nil || len(listed) != 1 || listed[0].ID != proposal.ID || listed[0].State != db.TodoReconcileProposalConfirmed {
					t.Fatalf("list after failed %s=%+v err=%v", failStage, listed, err)
				}
				// Dismiss remains blocked with conflict.
				if _, _, err := Dismiss(context.Background(), h.store, "todo_1", string(proposal.ID)); !errors.Is(err, ErrProposalConflict) {
					t.Fatalf("dismiss err=%v, want conflict", err)
				}

				failRecord, failClose = false, false
				got, changed, err := Confirm(context.Background(), h.store, "todo_1", string(listed[0].ID), record, closeOwner)
				if err != nil || !changed || got.State != db.TodoReconcileProposalConfirmed || h.store.todos["todo_1"].DoneAt == nil {
					t.Fatalf("retry confirm got=%+v changed=%v err=%v done=%v", got, changed, err, h.store.todos["todo_1"].DoneAt)
				}
				if failStage == "close" && recordCalls != 1 {
					t.Fatalf("close-stage retry repeated record: recordCalls=%d", recordCalls)
				}
				// Once settled, the proposal disappears from ListProposals.
				listed, err = ListProposals(context.Background(), h.store, "todo_1")
				if err != nil || len(listed) != 0 {
					t.Fatalf("list after settlement=%+v err=%v", listed, err)
				}
			})
		}
	})

	t.Run("hides unsettled owner confirmation once todo is already closed or reopened, and hides auto-pending and legacy confirmed rows", func(t *testing.T) {
		// Case 1: failed only at final settled write (todo already closed).
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		h.store.onUpdatePayload = func(toPayload json.RawMessage) error {
			if strings.Contains(string(toPayload), `"settled"`) {
				return errors.New("final settle failed")
			}
			return nil
		}
		if _, _, err := Confirm(context.Background(), h.store, "todo_1", string(proposal.ID),
			func(context.Context, db.TodoDecisionRow) error { return nil },
			func(_ context.Context, todoID, reason string) error {
				row := h.store.todos[todoID]
				row.DoneAt, row.DoneReason = &now, reason
				h.store.todos[todoID] = row
				return nil
			}); err == nil {
			t.Fatal("expected final settle error")
		}
		if listed, err := ListProposals(context.Background(), h.store, "todo_1"); err != nil || len(listed) != 0 {
			t.Fatalf("closed todo should hide unsettled confirmation: %+v err=%v", listed, err)
		}

		// Case 2: todo reopened after failed owner confirm before settlement.
		reopened := now.Add(time.Minute)
		row := h.store.todos["todo_1"]
		row.DoneAt, row.ReopenedAt = nil, &reopened
		h.store.todos["todo_1"] = row
		if listed, err := ListProposals(context.Background(), h.store, "todo_1"); err != nil || len(listed) != 0 {
			t.Fatalf("reopened todo should hide prior-round unsettled confirmation: %+v err=%v", listed, err)
		}

		// Case 3: unsettled auto-close confirmation is retried by sweeps, not shown in owner ListProposals.
		hAuto := newHarness(db.TodoRow{ID: "todo_2", CreatedAt: now.Add(-2 * time.Hour)}, now)
		hAuto.closeErr = errors.New("interrupted auto close")
		if _, err := hAuto.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, hAuto.attestation("todo_2")); err == nil {
			t.Fatal("expected auto-close error")
		}
		if listed, err := ListProposals(context.Background(), hAuto.store, "todo_2"); err != nil || len(listed) != 0 {
			t.Fatalf("auto-pending confirmation should not appear in ListProposals: %+v err=%v", listed, err)
		}

		// Case 4: legacy confirmed row without _settlement is treated as settled and hidden.
		hLegacy := newHarness(db.TodoRow{ID: "todo_3", CreatedAt: now.Add(-2 * time.Hour)}, now)
		legacy, _ := hLegacy.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, hLegacy.attestation("todo_3"))
		if _, _, err := hLegacy.store.DecideTodoReconcileProposal(context.Background(), "todo_3", string(legacy.ID),
			db.TodoReconcileProposalProposed, db.TodoReconcileProposalConfirmed, now); err != nil {
			t.Fatal(err)
		}
		if listed, err := ListProposals(context.Background(), hLegacy.store, "todo_3"); err != nil || len(listed) != 0 {
			t.Fatalf("legacy confirmed row should stay hidden: %+v err=%v", listed, err)
		}
	})
}

func TestListProposalsDeduplicatesConcurrentProposedToConfirmedTransition(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	t.Run("proposed then unsettled owner-confirmed between state queries returns one confirmed entry", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		if err != nil || proposal == nil {
			t.Fatalf("create proposal=%+v err=%v", proposal, err)
		}
		var transitioned bool
		h.store.onListProposals = func(state string) {
			// Commit proposed -> confirmed (pending owner) after the proposed query and before the confirmed query.
			if state == db.TodoReconcileProposalConfirmed && !transitioned {
				transitioned = true
				_, _, _ = Confirm(context.Background(), h.store, "todo_1", string(proposal.ID),
					func(context.Context, db.TodoDecisionRow) error { return errors.New("transient record failure") },
					func(context.Context, string, string) error { return nil })
			}
		}
		listed, err := ListProposals(context.Background(), h.store, "todo_1")
		if err != nil {
			t.Fatalf("ListProposals err=%v", err)
		}
		if len(listed) != 1 || listed[0].ID != proposal.ID || listed[0].State != db.TodoReconcileProposalConfirmed {
			t.Fatalf("expected single deduplicated confirmed proposal, got=%+v", listed)
		}
	})

	t.Run("proposed then settled confirmed between state queries omits stale proposed entry", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
		if err != nil || proposal == nil {
			t.Fatalf("create proposal=%+v err=%v", proposal, err)
		}
		var transitioned bool
		h.store.onListProposals = func(state string) {
			if state == db.TodoReconcileProposalConfirmed && !transitioned {
				transitioned = true
				_, _, _ = Confirm(context.Background(), h.store, "todo_1", string(proposal.ID),
					func(context.Context, db.TodoDecisionRow) error { return nil },
					func(_ context.Context, todoID, reason string) error {
						h.store.mu.Lock()
						defer h.store.mu.Unlock()
						row := h.store.todos[todoID]
						row.DoneAt, row.DoneReason = &now, reason
						h.store.todos[todoID] = row
						return nil
					})
			}
		}
		listed, err := ListProposals(context.Background(), h.store, "todo_1")
		if err != nil {
			t.Fatalf("ListProposals err=%v", err)
		}
		if len(listed) != 0 {
			t.Fatalf("expected settled proposal to be omitted without stale duplicate, got=%+v", listed)
		}
	})
}
