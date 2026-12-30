package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var (
	// ErrProposalConflict reports a decision rejected by the proposal's state, grade/kind, or todo kind.
	ErrProposalConflict = errors.New("reconcile proposal conflict")
	// ErrDecisionUnavailable reports missing storage or owner-close wiring required to execute a decision.
	ErrDecisionUnavailable = errors.New("reconcile decision unavailable")
)

const (
	settlementPending  = "pending"
	settlementRecorded = "recorded"
	settlementSettled  = "settled"

	settlementActorOwner = "owner"
	settlementActorAuto  = "auto"
)

// proposalSettlement tracks crash-recoverable confirmation progress inside todo_reconcile_proposals.payload.
// Older rows without _settlement are treated as already settled for rolling-upgrade compatibility, and wire
// responses serialize only assistantwire.ReconcileProposal so this metadata never leaves storage.
type proposalSettlement struct {
	Status     string     `json:"status"`
	Actor      string     `json:"actor,omitempty"`
	ReopenedAt *time.Time `json:"reopened_at,omitempty"`
	SettledAt  *time.Time `json:"settled_at,omitempty"`
}

type storedProposalPayload struct {
	Proposal
	Settlement *proposalSettlement `json:"_settlement,omitempty"`
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC().Truncate(time.Microsecond)
	return &v
}

func decodeStoredProposal(row *db.TodoReconcileProposal) (*Proposal, *proposalSettlement, error) {
	proposal, err := proposalFromRow(row)
	if err != nil || proposal == nil {
		return proposal, nil, err
	}
	var envelope struct {
		Settlement *proposalSettlement `json:"_settlement"`
	}
	if err := json.Unmarshal(row.Payload, &envelope); err != nil {
		return nil, nil, fmt.Errorf("decode reconcile settlement: %w", err)
	}
	return proposal, envelope.Settlement, nil
}

func encodeProposalWithSettlement(p Proposal, state string, decidedAt time.Time, settlement proposalSettlement) (json.RawMessage, error) {
	p.State = assistantwire.ReconcileProposalState(state)
	p.DecidedAt = decidedAt.UTC().Truncate(time.Microsecond)
	p.CreatedAt = p.CreatedAt.UTC()
	return json.Marshal(storedProposalPayload{Proposal: p, Settlement: &settlement})
}

func isProposalSettled(state string, settlement *proposalSettlement) bool {
	if state == db.TodoReconcileProposalDismissed {
		return true
	}
	if state != db.TodoReconcileProposalConfirmed {
		return false
	}
	if settlement == nil {
		return true
	}
	return settlement.Status != settlementPending && settlement.Status != settlementRecorded
}

func settlementReopenedAt(settlement *proposalSettlement) *time.Time {
	if settlement == nil {
		return nil
	}
	return cloneTimePtr(settlement.ReopenedAt)
}

func settlementActorOr(settlement *proposalSettlement, fallback string) string {
	if settlement != nil && settlement.Actor != "" {
		return settlement.Actor
	}
	return fallback
}

func reopenedAfterConfirm(row *db.TodoRow, decidedAt time.Time, settlement *proposalSettlement) bool {
	if row == nil || row.ReopenedAt == nil {
		return false
	}
	live := row.ReopenedAt.UTC().Truncate(time.Microsecond)
	if settlement != nil {
		if settlement.ReopenedAt == nil {
			return true
		}
		return !live.Equal(settlement.ReopenedAt.UTC().Truncate(time.Microsecond))
	}
	return !live.Before(decidedAt.UTC().Truncate(time.Microsecond))
}

func settleConfirmedProposal(ctx context.Context, store Store, stored *db.TodoReconcileProposal, proposal Proposal, settlement *proposalSettlement, at time.Time) (*Proposal, error) {
	settledAt := at.UTC().Truncate(time.Microsecond)
	next := proposalSettlement{
		Status:     settlementSettled,
		Actor:      settlementActorOr(settlement, settlementActorOwner),
		ReopenedAt: settlementReopenedAt(settlement),
		SettledAt:  &settledAt,
	}
	payload, err := encodeProposalWithSettlement(proposal, db.TodoReconcileProposalConfirmed, proposal.DecidedAt, next)
	if err != nil {
		return nil, err
	}
	updated, _, err := store.UpdateTodoReconcileProposalPayload(ctx, string(proposal.TodoID), string(proposal.ID),
		db.TodoReconcileProposalConfirmed, stored.Payload, payload)
	if err != nil {
		return nil, err
	}
	resolved, _, err := decodeStoredProposal(updated)
	return resolved, err
}

// Confirm linearly commits proposed -> confirmed before executing owner decision recording and todo closure.
// A failure or crash after CAS keeps the proposal confirmed with durable settlement progress so concurrent dismissals
// fail with ErrProposalConflict and retries (including after restart) complete remaining effects at most once without
// re-closing a reopened round.
func Confirm(ctx context.Context, store Store, todoID, proposalID string, record RecordDecisionFunc, closeOwner CloseOwnerFunc) (Proposal, bool, error) {
	return confirmAt(ctx, store, todoID, proposalID, record, closeOwner, time.Now)
}

func confirmAt(ctx context.Context, store Store, todoID, proposalID string, record RecordDecisionFunc, closeOwner CloseOwnerFunc, now func() time.Time) (Proposal, bool, error) {
	todoID = strings.TrimSpace(todoID)
	proposalID = strings.TrimSpace(proposalID)
	if store == nil {
		return Proposal{}, false, fmt.Errorf("%w: reconcile proposals are unavailable", ErrDecisionUnavailable)
	}
	if proposalID == "" {
		return Proposal{}, false, errors.New("proposal_id is required")
	}
	if now == nil {
		now = time.Now
	}
	stored, err := store.TodoReconcileProposalByID(ctx, todoID, proposalID)
	if err != nil {
		return Proposal{}, false, err
	}
	proposal, settlement, err := decodeStoredProposal(stored)
	if err != nil {
		return Proposal{}, false, err
	}
	if proposal.State == db.TodoReconcileProposalConfirmed && isProposalSettled(stored.State, settlement) {
		return *proposal, false, nil
	}
	if proposal.State == db.TodoReconcileProposalDismissed {
		return Proposal{}, false, fmt.Errorf("%w: only proposed grade-A completion evidence can be confirmed", ErrProposalConflict)
	}
	if proposal.State == db.TodoReconcileProposalProposed && (proposal.EvidenceGrade != GradeA || !closeEvidenceKind(proposal.EvidenceKind)) {
		return Proposal{}, false, fmt.Errorf("%w: only proposed grade-A completion evidence can be confirmed", ErrProposalConflict)
	}

	unlock, err := store.LockTodoReconcileDecision(ctx, todoID, proposalID)
	if err != nil {
		return Proposal{}, false, err
	}
	defer unlock()

	stored, err = store.TodoReconcileProposalByID(ctx, todoID, proposalID)
	if err != nil {
		return Proposal{}, false, err
	}
	proposal, settlement, err = decodeStoredProposal(stored)
	if err != nil {
		return Proposal{}, false, err
	}
	if proposal.State == db.TodoReconcileProposalConfirmed && isProposalSettled(stored.State, settlement) {
		return *proposal, false, nil
	}
	if proposal.State == db.TodoReconcileProposalDismissed {
		return Proposal{}, false, fmt.Errorf("%w: only proposed grade-A completion evidence can be confirmed", ErrProposalConflict)
	}
	if proposal.EvidenceGrade != GradeA || !closeEvidenceKind(proposal.EvidenceKind) {
		return Proposal{}, false, fmt.Errorf("%w: only proposed grade-A completion evidence can be confirmed", ErrProposalConflict)
	}

	row, err := store.GetTodo(ctx, todoID)
	if err != nil {
		return Proposal{}, false, err
	}
	if row == nil || row.Kind == db.KindConcern {
		return Proposal{}, false, fmt.Errorf("%w: this todo cannot be closed through reconciliation", ErrProposalConflict)
	}

	isAsk := strings.HasPrefix(todoID, "todo_ask_")
	alreadyReopened := proposal.State == db.TodoReconcileProposalConfirmed && reopenedAfterConfirm(row, proposal.DecidedAt, settlement)
	if row.DoneAt == nil && !alreadyReopened {
		needsRecord := settlement == nil || settlement.Status == settlementPending
		needsClose := !isAsk
		if (needsRecord && record == nil) || (needsClose && closeOwner == nil) {
			return Proposal{}, false, fmt.Errorf("%w: owner confirmation is unavailable", ErrDecisionUnavailable)
		}
	}

	casChanged := false
	if proposal.State == db.TodoReconcileProposalProposed {
		decidedAt := now().UTC().Truncate(time.Microsecond)
		initial := proposalSettlement{
			Status:     settlementPending,
			Actor:      settlementActorOwner,
			ReopenedAt: cloneTimePtr(row.ReopenedAt),
		}
		if row.DoneAt != nil {
			settledAt := decidedAt
			initial.Status = settlementSettled
			initial.SettledAt = &settledAt
		}
		pendingPayload, err := encodeProposalWithSettlement(*proposal, db.TodoReconcileProposalConfirmed, decidedAt, initial)
		if err != nil {
			return Proposal{}, false, err
		}
		updated, changed, err := store.DecideTodoReconcileProposalPayload(ctx, todoID, proposalID,
			db.TodoReconcileProposalProposed, db.TodoReconcileProposalConfirmed, decidedAt, pendingPayload)
		if err != nil {
			return Proposal{}, false, err
		}
		stored = updated
		proposal, settlement, err = decodeStoredProposal(stored)
		if err != nil {
			return Proposal{}, false, err
		}
		if !changed {
			if proposal.State == db.TodoReconcileProposalDismissed {
				return Proposal{}, false, fmt.Errorf("%w: only proposed grade-A completion evidence can be confirmed", ErrProposalConflict)
			}
			if isProposalSettled(stored.State, settlement) {
				return *proposal, false, nil
			}
		} else {
			casChanged = true
			if initial.Status == settlementSettled {
				return *proposal, true, nil
			}
		}
	}

	if row.DoneAt != nil || reopenedAfterConfirm(row, proposal.DecidedAt, settlement) {
		settled, err := settleConfirmedProposal(ctx, store, stored, *proposal, settlement, now().UTC())
		if err != nil {
			return Proposal{}, false, err
		}
		return *settled, casChanged, nil
	}

	didEffect := false
	decisionAt := proposal.DecidedAt
	if decisionAt.IsZero() {
		decisionAt = now().UTC().Truncate(time.Microsecond)
	}
	decision := OwnerDecision(*proposal, "dec_"+proposalID, decisionAt)

	if settlement == nil || settlement.Status == settlementPending {
		if record == nil {
			return Proposal{}, false, fmt.Errorf("%w: owner confirmation is unavailable", ErrDecisionUnavailable)
		}
		if err := record(ctx, decision); err != nil {
			return Proposal{}, false, err
		}
		didEffect = true
		if isAsk {
			settled, err := settleConfirmedProposal(ctx, store, stored, *proposal, settlement, now().UTC())
			if err != nil {
				return Proposal{}, false, err
			}
			return *settled, casChanged || didEffect, nil
		}
		recorded := proposalSettlement{
			Status:     settlementRecorded,
			Actor:      settlementActorOwner,
			ReopenedAt: settlementReopenedAt(settlement),
		}
		recordedPayload, err := encodeProposalWithSettlement(*proposal, db.TodoReconcileProposalConfirmed, proposal.DecidedAt, recorded)
		if err != nil {
			return Proposal{}, false, err
		}
		updated, ok, err := store.UpdateTodoReconcileProposalPayload(ctx, todoID, proposalID,
			db.TodoReconcileProposalConfirmed, stored.Payload, recordedPayload)
		if err != nil {
			return Proposal{}, false, err
		}
		stored = updated
		proposal, settlement, err = decodeStoredProposal(stored)
		if err != nil {
			return Proposal{}, false, err
		}
		if !ok && isProposalSettled(stored.State, settlement) {
			return *proposal, casChanged || didEffect, nil
		}
	}

	if !isAsk {
		if closeOwner == nil {
			return Proposal{}, false, fmt.Errorf("%w: owner confirmation is unavailable", ErrDecisionUnavailable)
		}
		if err := closeOwner(ctx, todoID, decision.Reason); err != nil {
			return Proposal{}, false, err
		}
		didEffect = true
	}

	settled, err := settleConfirmedProposal(ctx, store, stored, *proposal, settlement, now().UTC())
	if err != nil {
		return Proposal{}, false, err
	}
	return *settled, casChanged || didEffect, nil
}

// Dismiss durably suppresses (todo_id, evidence_fingerprint) via a linearizable proposed -> dismissed CAS.
// Replaying an already-dismissed proposal returns changed=false without dialing a lock backend; dismissing a
// confirmed proposal fails with ErrProposalConflict.
func Dismiss(ctx context.Context, store Store, todoID, proposalID string) (Proposal, bool, error) {
	return dismissAt(ctx, store, todoID, proposalID, time.Now)
}

func dismissAt(ctx context.Context, store Store, todoID, proposalID string, now func() time.Time) (Proposal, bool, error) {
	todoID = strings.TrimSpace(todoID)
	proposalID = strings.TrimSpace(proposalID)
	if store == nil {
		return Proposal{}, false, fmt.Errorf("%w: reconcile proposals are unavailable", ErrDecisionUnavailable)
	}
	if proposalID == "" {
		return Proposal{}, false, errors.New("proposal_id is required")
	}
	if now == nil {
		now = time.Now
	}
	stored, err := store.TodoReconcileProposalByID(ctx, todoID, proposalID)
	if err != nil {
		return Proposal{}, false, err
	}
	proposal, err := proposalFromRow(stored)
	if err != nil {
		return Proposal{}, false, err
	}
	if proposal.State == db.TodoReconcileProposalDismissed {
		return *proposal, false, nil
	}
	if proposal.State != db.TodoReconcileProposalProposed {
		return Proposal{}, false, fmt.Errorf("%w: a confirmed reconciliation cannot be dismissed", ErrProposalConflict)
	}
	unlock, err := store.LockTodoReconcileDecision(ctx, todoID, proposalID)
	if err != nil {
		return Proposal{}, false, err
	}
	defer unlock()
	stored, err = store.TodoReconcileProposalByID(ctx, todoID, proposalID)
	if err != nil {
		return Proposal{}, false, err
	}
	proposal, err = proposalFromRow(stored)
	if err != nil {
		return Proposal{}, false, err
	}
	if proposal.State == db.TodoReconcileProposalDismissed {
		return *proposal, false, nil
	}
	if proposal.State != db.TodoReconcileProposalProposed {
		return Proposal{}, false, fmt.Errorf("%w: a confirmed reconciliation cannot be dismissed", ErrProposalConflict)
	}
	stored, changed, err := store.DecideTodoReconcileProposal(ctx, todoID, proposalID,
		db.TodoReconcileProposalProposed, db.TodoReconcileProposalDismissed, now().UTC().Truncate(time.Microsecond))
	if err != nil {
		return Proposal{}, false, err
	}
	proposal, err = proposalFromRow(stored)
	if err != nil {
		return Proposal{}, false, err
	}
	if !changed && proposal.State != db.TodoReconcileProposalDismissed {
		return Proposal{}, false, fmt.Errorf("%w: a confirmed reconciliation cannot be dismissed", ErrProposalConflict)
	}
	return *proposal, changed, nil
}
