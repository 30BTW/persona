package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Store is the small database surface used by reconcile. Production *db.DB satisfies it directly; tests can keep every
// observable write in one fake. No root Service interface is widened.
type Store interface {
	GetTodo(ctx context.Context, id string) (*db.TodoRow, error)
	ListTodoBlockersByTodo(ctx context.Context, todoID string) ([]db.TodoBlockerRow, error)
	ListTodoPRMergeObservations(ctx context.Context, todoID string) ([]db.TodoPRMergeObservation, error)
	TodoReconcileProposalByFingerprint(ctx context.Context, todoID, fingerprint string) (*db.TodoReconcileProposal, error)
	TodoReconcileProposalByID(ctx context.Context, todoID, id string) (*db.TodoReconcileProposal, error)
	CreateTodoReconcileProposal(ctx context.Context, p db.TodoReconcileProposal) (bool, error)
	LockTodoReconcileDecision(ctx context.Context, todoID, id string) (func(), error)
	DecideTodoReconcileProposal(ctx context.Context, todoID, id, from, to string, at time.Time) (*db.TodoReconcileProposal, bool, error)
	DecideTodoReconcileProposalPayload(ctx context.Context, todoID, id, from, to string, at time.Time, payload json.RawMessage) (*db.TodoReconcileProposal, bool, error)
	UpdateTodoReconcileProposalPayload(ctx context.Context, todoID, id, state string, fromPayload, toPayload json.RawMessage) (*db.TodoReconcileProposal, bool, error)
	ListTodoReconcileProposals(ctx context.Context, todoID, state string) ([]db.TodoReconcileProposal, error)
	MarkTodoRecipientInvalid(ctx context.Context, id string, at time.Time) (bool, error)
}

// config connects a thin root snapshot and the existing auto-close behavior. Nil Snapshot or Close fails closed.
type config struct {
	Snapshot SnapshotProbe
	Close    CloseFunc
	Now      func() time.Time
}

var errReconcileCloseSuppressed = errors.New("reconcile close suppressed by live protection")

type Reconciler struct {
	store    Store
	snapshot SnapshotProbe
	close    CloseFunc
	clock    func() time.Time
	machines machineResources
}

func newReconciler(store Store, cfg config) *Reconciler {
	clock := cfg.Now
	if clock == nil {
		clock = time.Now
	}
	return &Reconciler{store: store, snapshot: cfg.Snapshot, close: cfg.Close, clock: clock}
}

// NewRoot is the one-call adapter used by the existing lifecycle startup line.
func NewRoot(store any, snapshot SnapshotProbe, close CloseFunc, machines ...machineResources) *Reconciler {
	st, _ := store.(Store)
	r := newReconciler(st, config{Snapshot: snapshot, Close: close})
	if len(machines) != 0 {
		r.machines = machines[0]
	}
	return r
}

func (r *Reconciler) now() time.Time {
	if r == nil || r.clock == nil {
		return time.Now().UTC()
	}
	return r.clock().UTC()
}

// Reconcile is installed into the lifecycle runner. Probe failures are intentionally swallowed after becoming C-level;
// durable proposal/close failures are returned for lifecycle diagnostics. No path here sets done_at directly.
func (r *Reconciler) Reconcile(ctx context.Context, row db.TodoRow, mode string, autoCloseGradeA bool) error {
	if r == nil || r.store == nil || mode != ModeRepair && mode != ModeAuto || row.DoneAt != nil || row.Kind == db.KindConcern {
		return nil
	}
	if _, err := r.EvaluateCondition(ctx, row.ID); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	evidence, ok := r.probe(probeCtx, row)
	cancel()
	if !ok || !actionableEvidence(evidence, row, r.now(), false) {
		return nil
	}
	_, err := r.apply(ctx, row, evidence, mode, autoCloseGradeA, false)
	return err
}

// ExternalAttestation accepts a server-called, explicitly bound generic receipt. B/C, malformed, old, or unverifiable
// attestations return no proposal and no error because they are ordinary inconclusive evidence, not retryable failures.
func (r *Reconciler) ExternalAttestation(ctx context.Context, mode string, autoCloseGradeA bool, in ExternalAttestation) (*Proposal, error) {
	if r == nil || r.store == nil || strings.TrimSpace(string(in.TodoID)) == "" {
		return nil, errInvalidAttestation
	}
	if mode == ModeObserve || mode == ModeOff {
		return nil, nil
	}
	if mode != ModeRepair && mode != ModeAuto {
		return nil, errInvalidAttestation
	}
	if in.Grade != GradeA || in.Kind != "" && in.Kind != KindExternalComplete {
		return nil, nil
	}
	row, err := r.store.GetTodo(ctx, strings.TrimSpace(string(in.TodoID)))
	if errors.Is(err, db.ErrTodoNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	evidence := attestationEvidence(in)
	if row == nil || !actionableEvidence(evidence, *row, r.now(), true) {
		return nil, nil
	}
	return r.apply(ctx, *row, evidence, mode, autoCloseGradeA, true)
}

// RecipientInvalid is the event-driven Lark loop. It is valid only in repair/auto and only for the exact permanent
// person-recipient codes; 230002/232009 are chat-wide refusals, and transient 429/5xx never reach this method.
func (r *Reconciler) RecipientInvalid(ctx context.Context, todoID, mode string, code int) error {
	if r == nil || r.store == nil || mode != ModeRepair && mode != ModeAuto || !permanentRecipientCode(code) {
		return nil
	}
	row, err := r.store.GetTodo(ctx, strings.TrimSpace(todoID))
	if errors.Is(err, db.ErrTodoNotFound) {
		return nil
	}
	if err != nil || row == nil || row.DoneAt != nil {
		return err
	}
	_, err = r.store.MarkTodoRecipientInvalid(ctx, row.ID, r.now())
	return err
}

// Proposal aliases the contract read model. Fingerprint and Evidence stay out of JSON; the envelope persists identity.
type Proposal = assistantwire.ReconcileProposal

func newProposal(row db.TodoRow, evidence Evidence, at time.Time) Proposal {
	evidence = normalizeEvidence(evidence)
	fingerprint := evidenceFingerprint(evidence, row.ID)
	return Proposal{ID: assistantwire.ReconcileProposalID("rcp_" + fingerprint[:24]), TodoID: wireids.TodoID(row.ID),
		EvidenceFingerprint: fingerprint, EvidenceGrade: evidence.Grade, EvidenceKind: evidence.Kind, Source: evidence.Source,
		ExternalRef: evidence.ExternalRef, Summary: evidence.Summary, ProofRef: evidenceProofRef(evidence), ObservedAt: evidence.ObservedAt,
		CreatedAt: at.UTC(), State: assistantwire.ReconcileProposalProposed, Evidence: evidence}
}

func proposalFromRow(row *db.TodoReconcileProposal) (*Proposal, error) {
	if row == nil {
		return nil, nil
	}
	var p Proposal
	if err := json.Unmarshal(row.Payload, &p); err != nil {
		return nil, fmt.Errorf("decode reconcile proposal: %w", err)
	}
	if string(p.ID) != row.ID || string(p.TodoID) != row.TodoID {
		return nil, errors.New("reconcile proposal payload identity mismatch")
	}
	p.EvidenceFingerprint = row.EvidenceFingerprint
	p.Evidence = Evidence{Grade: p.EvidenceGrade, Kind: p.EvidenceKind, Source: p.Source, ExternalRef: p.ExternalRef,
		Summary: p.Summary, ObservedAt: p.ObservedAt}
	if validHTTPSProof(p.ProofRef) {
		p.Evidence.ProofURL = p.ProofRef
	}
	p.State, p.CreatedAt = assistantwire.ReconcileProposalState(row.State), row.CreatedAt.UTC()
	if row.DecidedAt != nil {
		p.DecidedAt = row.DecidedAt.UTC()
	}
	return &p, nil
}

func proposalRow(p Proposal) (db.TodoReconcileProposal, error) {
	payload, err := json.Marshal(p)
	if err != nil {
		return db.TodoReconcileProposal{}, err
	}
	return db.TodoReconcileProposal{ID: string(p.ID), TodoID: string(p.TodoID), EvidenceFingerprint: p.EvidenceFingerprint,
		Payload: payload, State: db.TodoReconcileProposalProposed, CreatedAt: p.CreatedAt}, nil
}

func (r *Reconciler) apply(ctx context.Context, row db.TodoRow, evidence Evidence, mode string, autoCloseGradeA, external bool) (*Proposal, error) {
	if !actionableEvidence(evidence, row, r.now(), external) {
		return nil, nil
	}
	fingerprint := evidenceFingerprint(evidence, row.ID)
	protection := Protection{Protected: true}
	if mode == ModeAuto && autoCloseGradeA && evidence.Grade == GradeA {
		protection = r.autoProtection(ctx, row)
	}
	existing, err := r.store.TodoReconcileProposalByFingerprint(ctx, row.ID, fingerprint)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		p, settlement, err := decodeStoredProposal(existing)
		if err != nil {
			return nil, err
		}
		if p.State == db.TodoReconcileProposalDismissed {
			return nil, nil
		}
		if p.State == db.TodoReconcileProposalConfirmed {
			if isProposalSettled(existing.State, settlement) {
				return nil, nil
			}
			// Recover an interrupted automatic close under the same reopen and dynamic-protection gates.
			if settlement != nil && settlement.Actor == settlementActorAuto {
				if err := r.maybeAutoClose(ctx, row, p, mode, autoCloseGradeA, protection); err != nil {
					return p, err
				}
			}
			return nil, nil
		}
		// A proposal from an earlier open round remains visible for owner review, but can never auto-close that round.
		if row.ReopenedAt != nil && !row.ReopenedAt.Before(p.CreatedAt) {
			return p, nil
		}
		if err := r.maybeAutoClose(ctx, row, p, mode, autoCloseGradeA, protection); err != nil {
			return p, err
		}
		return p, nil
	}
	p := newProposal(row, evidence, r.now())
	stored, err := proposalRow(p)
	if err != nil {
		return nil, err
	}
	created, err := r.store.CreateTodoReconcileProposal(ctx, stored)
	if err != nil || !created {
		return nil, err
	}
	if err := r.maybeAutoClose(ctx, row, &p, mode, autoCloseGradeA, protection); err != nil {
		return &p, err
	}
	return &p, nil
}

func autoCloseAllowed(row db.TodoRow, current *Proposal, protection Protection, now time.Time) bool {
	if !actionableEvidence(current.Evidence, row, now, false) {
		return false
	}
	why := strings.TrimSpace(protection.WhyOwner)
	return !row.LifecycleProtected && !protection.Protected && why != "irreversible" && why != "visible_to_others" &&
		(row.ReopenedAt == nil || row.ReopenedAt.Before(current.ObservedAt) && row.ReopenedAt.Before(current.CreatedAt))
}

func (r *Reconciler) autoCloseLiveChecked(ctx context.Context, current *Proposal) (*db.TodoRow, bool, error) {
	live, err := r.store.GetTodo(ctx, string(current.TodoID))
	if errors.Is(err, db.ErrTodoNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if live == nil || live.DoneAt != nil || live.Kind == db.KindConcern {
		return nil, false, nil
	}
	if !actionableEvidence(current.Evidence, *live, r.now(), false) {
		return nil, false, nil
	}
	protection, err := r.autoProtectionChecked(ctx, *live)
	if err != nil {
		return nil, false, err
	}
	if !autoCloseAllowed(*live, current, protection, r.now()) {
		return nil, false, nil
	}
	return live, true, nil
}

func (r *Reconciler) maybeAutoClose(ctx context.Context, row db.TodoRow, p *Proposal, mode string, subSwitch bool, protection Protection) error {
	if p == nil || mode != ModeAuto || !subSwitch || p.EvidenceGrade != GradeA || !closeEvidenceKind(p.EvidenceKind) || r.close == nil {
		return nil
	}
	why := strings.TrimSpace(protection.WhyOwner)
	if row.LifecycleProtected || protection.Protected || why == "irreversible" || why == "visible_to_others" ||
		row.Kind == db.KindConcern || row.ReopenedAt != nil && !row.ReopenedAt.Before(p.ObservedAt) {
		return nil
	}
	unlock, err := r.store.LockTodoReconcileDecision(ctx, row.ID, string(p.ID))
	if err != nil {
		return err
	}
	defer unlock()
	stored, err := r.store.TodoReconcileProposalByID(ctx, row.ID, string(p.ID))
	if errors.Is(err, db.ErrTodoReconcileProposalNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	current, settlement, err := decodeStoredProposal(stored)
	if err != nil || current == nil {
		return err
	}
	if current.State == db.TodoReconcileProposalDismissed {
		return nil
	}
	if current.State == db.TodoReconcileProposalConfirmed {
		if isProposalSettled(stored.State, settlement) || settlement == nil || settlement.Actor != settlementActorAuto {
			return nil
		}
	}
	live, err := r.store.GetTodo(ctx, row.ID)
	if errors.Is(err, db.ErrTodoNotFound) {
		return nil
	}
	if err != nil || live == nil {
		return err
	}
	now := r.now().Truncate(time.Microsecond)
	if current.State == db.TodoReconcileProposalProposed {
		// Preserve terminal settlement when the todo completed before this automatic pass; close is then a no-op.
		if live.DoneAt != nil {
			settledAt := now
			payload, err := encodeProposalWithSettlement(*current, db.TodoReconcileProposalConfirmed, now, proposalSettlement{
				Status:     settlementSettled,
				Actor:      settlementActorAuto,
				ReopenedAt: cloneTimePtr(live.ReopenedAt),
				SettledAt:  &settledAt,
			})
			if err != nil {
				return err
			}
			_, _, err = r.store.DecideTodoReconcileProposalPayload(ctx, live.ID, string(current.ID),
				db.TodoReconcileProposalProposed, db.TodoReconcileProposalConfirmed, now, payload)
			return err
		}
		var ok bool
		live, ok, err = r.autoCloseLiveChecked(ctx, current)
		if err != nil || !ok {
			return nil
		}
		pending := proposalSettlement{
			Status:     settlementPending,
			Actor:      settlementActorAuto,
			ReopenedAt: cloneTimePtr(live.ReopenedAt),
		}
		pendingPayload, err := encodeProposalWithSettlement(*current, db.TodoReconcileProposalConfirmed, now, pending)
		if err != nil {
			return err
		}
		// Linearize proposed -> confirmed with pending auto-settlement before invoking close.
		updated, changed, err := r.store.DecideTodoReconcileProposalPayload(ctx, live.ID, string(current.ID),
			db.TodoReconcileProposalProposed, db.TodoReconcileProposalConfirmed, now, pendingPayload)
		if err != nil || !changed {
			return err
		}
		stored = updated
		current, settlement, err = decodeStoredProposal(stored)
		if err != nil {
			return err
		}
	} else {
		// Recover an interrupted automatic confirmation, never closing a completed, reopened, or newly protected round.
		if live.DoneAt != nil || reopenedAfterConfirm(live, current.DecidedAt, settlement) {
			_, err = settleConfirmedProposal(ctx, r.store, stored, *current, settlement, now)
			return err
		}
		var ok bool
		live, ok, err = r.autoCloseLiveChecked(ctx, current)
		if err != nil {
			// Preserve pending settlement on transient read/probe failures so later sweeps can retry.
			return err
		}
		if !ok {
			_, err = settleConfirmedProposal(ctx, r.store, stored, *current, settlement, now)
			return err
		}
	}
	_, err = r.close(ctx, live.ID, evidenceDoneReason(current.Evidence, now), current.ObservedAt, db.TodoProtectionGuard(func(ctx context.Context, tx pgx.Tx, row db.TodoRow) error {
		if tx == nil {
			_, ok, err := r.autoCloseLiveChecked(ctx, current)
			if err != nil {
				return err
			}
			if !ok {
				return errReconcileCloseSuppressed
			}
			return nil
		}
		reader, ok := r.store.(db.TodoProtectionReader)
		if !ok {
			return errors.New("reconcile store lacks transaction-scoped protection reads")
		}
		snapshot, blockers, err := reader.ReadTodoReconcileProtectionTx(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		protection := autoProtectionFromParts(row, snapshot, blockers)
		if !autoCloseAllowed(row, current, protection, r.now()) {
			return errReconcileCloseSuppressed
		}
		return nil
	}))
	if err != nil && !errors.Is(err, errReconcileCloseSuppressed) {
		return err
	}
	_, err = settleConfirmedProposal(ctx, r.store, stored, *current, settlement, r.now().Truncate(time.Microsecond))
	return err
}

// ListProposals is the read-only detail projection source. Settled confirmations and dismissed rows never reappear;
// unsettled owner-confirmed rows stay discoverable while the todo remains open in the same round so failed
// confirmations can be retried after a refresh. Merging by proposal ID keeps concurrent proposed -> confirmed
// transitions free of duplicate entries.
func ListProposals(ctx context.Context, store Store, todoID string) ([]Proposal, error) {
	if store == nil {
		return []Proposal{}, nil
	}
	proposedRows, err := store.ListTodoReconcileProposals(ctx, todoID, db.TodoReconcileProposalProposed)
	if err != nil {
		return nil, err
	}
	confirmedRows, err := store.ListTodoReconcileProposals(ctx, todoID, db.TodoReconcileProposalConfirmed)
	if err != nil {
		return nil, err
	}
	byID := make(map[assistantwire.ReconcileProposalID]Proposal, len(proposedRows))
	for i := range proposedRows {
		p, err := proposalFromRow(&proposedRows[i])
		if err != nil {
			return nil, err
		}
		byID[p.ID] = *p
	}
	type pendingOwnerProposal struct {
		proposal   Proposal
		settlement *proposalSettlement
	}
	var pendingOwner []pendingOwnerProposal
	for i := range confirmedRows {
		p, settlement, err := decodeStoredProposal(&confirmedRows[i])
		if err != nil {
			return nil, err
		}
		// Any row observed in confirmed supersedes an earlier proposed snapshot of the same proposal.
		delete(byID, p.ID)
		if settlement == nil || settlement.Actor != settlementActorOwner || isProposalSettled(confirmedRows[i].State, settlement) {
			continue
		}
		pendingOwner = append(pendingOwner, pendingOwnerProposal{proposal: *p, settlement: settlement})
	}
	if len(pendingOwner) > 0 {
		row, err := store.GetTodo(ctx, todoID)
		if err != nil && !errors.Is(err, db.ErrTodoNotFound) {
			return nil, err
		}
		if err == nil && row != nil && row.DoneAt == nil {
			for _, item := range pendingOwner {
				if reopenedAfterConfirm(row, item.proposal.DecidedAt, item.settlement) {
					continue
				}
				byID[item.proposal.ID] = item.proposal
			}
		}
	}
	out := make([]Proposal, 0, len(byID))
	for _, p := range byID {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Proposal) int {
		if cmp := a.CreatedAt.Compare(b.CreatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out, nil
}

// OwnerDecision converts an explicit full-credential confirmation into the existing manual-decision payload.
func OwnerDecision(p Proposal, id string, at time.Time) db.TodoDecisionRow {
	return db.TodoDecisionRow{ID: id, TodoID: string(p.TodoID), Question: "Reconcile evidence confirms completion", Choice: "Close",
		Reason: fmt.Sprintf("%s; evidence=%s source=%s ref=%s proof=%s", p.Summary, p.EvidenceKind, p.Source, p.ExternalRef, p.ProofRef),
		Source: db.DecisionManual, SourceMessage: "reconcile:" + string(p.ID), CreatedAt: at}
}
