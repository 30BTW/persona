package taskworkspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// errMergeEventWindowClosed marks a delivery whose merge time is outside the
// active cycle window. It still satisfies ErrScheduleNotEligible, but callers
// use the sentinel to settle admissions left by the previous cycle.
var errMergeEventWindowClosed = fmt.Errorf("merge is outside the active cycle window: %w", modapi.ErrScheduleNotEligible)

// Merge event admission is the event-triggered counterpart of the manual
// request state machine. It lives in okr_state so its compare-and-swap revision
// and the artifact ledger batch commit atomically. The key derives only from
// the canonical change link and the exact landing revision; check times, wake
// ids and observations never enter it.
const (
	okrMergeEventPrefix  = "e/"
	mergeEventBusyReason = "already_running"
	// mergeEventCycleClosedReason settles an interrupted admission whose
	// original OKR cycle rolled over before the event was dispatched.
	mergeEventCycleClosedReason = "cycle_closed"
)

type mergeEventAdmission struct {
	DirectionID string                     `json:"direction_id"`
	TenureID    string                     `json:"tenure_id"`
	CycleID     string                     `json:"cycle_id,omitempty"`
	TodoID      string                     `json:"todo_id"`
	EventKey    string                     `json:"event_key"`
	Proof       modapi.WorkspaceMergeProof `json:"proof"`
	State       string                     `json:"state"`
	RunID       string                     `json:"run_id,omitempty"`
	Reason      string                     `json:"reason,omitempty"`
	UpdatedAt   time.Time                  `json:"updated_at"`
}

func okrMergeEventKey(direction, tenure, eventKey string) string {
	return okrMergeEventPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(eventKey)
}

func okrMergeEventPrefixFor(direction, tenure string) []byte {
	return []byte(okrMergeEventPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

func okrMergeEventSortKey(direction, tenure, eventKey string, at time.Time) []byte {
	return append(okrMergeEventPrefixFor(direction, tenure),
		[]byte(okrTimeKey(at)+"/"+okrIDHash(eventKey))...)
}

// HandleEvent is the kernel EventConsumer for workspace.delivery.merged. The
// manager has already re-read the persisted proof and authenticated the work
// lineage; the module independently requires exactly one unambiguous
// candidate and every collection authority before touching the scheduler.
func (s *okrStore) HandleEvent(ctx context.Context, event modapi.Event) error {
	if event.Name != modapi.WorkspaceDeliveryMergedEvent || event.WorkspaceMerge == nil {
		return nil
	}
	delivery := *event.WorkspaceMerge
	if delivery.TodoID == "" || !delivery.Proof.CanonicalDelivery() {
		return nil
	}
	candidates := make([]mergeCollectionCandidate, 0, len(delivery.Lineage))
	for _, lineage := range delivery.Lineage {
		candidates = append(candidates, mergeCollectionCandidate{
			direction: lineage.Direction,
			tenure:    lineage.Tenure,
			proof:     delivery.Proof,
		})
	}
	prepared, err := s.prepareMergeCollection(ctx, candidates)
	if err != nil {
		// Missing or ambiguous lineage, stale window, revoked grant or disabled
		// module: no scheduler call, no reminder and no schedule creation.
		if errors.Is(err, modapi.ErrScheduleNotEligible) {
			if errors.Is(err, errMergeEventWindowClosed) {
				if settleErr := s.settleStaleMergeAdmissions(ctx, candidates); settleErr != nil {
					return settleErr
				}
			}
			return nil
		}
		return err
	}
	return s.runMergeCollection(ctx, delivery, prepared)
}

// settleStaleMergeAdmissions terminates an interrupted admission that belongs
// to a cycle the arriving delivery no longer fits. It never invokes the
// scheduler: the cycle gate inside driveMergeEvent only settles stale rows.
func (s *okrStore) settleStaleMergeAdmissions(ctx context.Context, candidates []mergeCollectionCandidate) error {
	match, ok := uniqueMergeCandidate(candidates)
	if !ok {
		return nil
	}
	direction := string(match.direction)
	scopeTenure, err := s.resolveTenure(ctx, direction, "")
	if err != nil {
		return err
	}
	active, err := s.latestActiveMergeEvent(ctx, direction, scopeTenure)
	if err != nil || active == nil {
		return err
	}
	_, current, err := s.mergeEventCycleCurrent(ctx, *active)
	if err != nil {
		return err
	}
	if current {
		return nil
	}
	_, err = s.driveMergeEvent(ctx, *active)
	return err
}

// runMergeCollection durably admits one delivery identity and drives the
// owned task synchronously. Duplicate observations of the same identity and
// concurrent in-flight admissions coalesce; a lost node outcome closes as
// unknown and the same key is never executed again.
func (s *okrStore) runMergeCollection(ctx context.Context, delivery modapi.WorkspaceMergeDelivery, prepared mergeCollectionRequest) error {
	direction := prepared.ticket.binding.Direction
	tenure := prepared.ticket.scopeTenure
	eventKey := prepared.key

	existing, err := s.loadMergeEvent(ctx, direction, tenure, eventKey)
	if err != nil {
		return err
	}
	if existing != nil {
		if mergeEventActive(existing.State) {
			// An accepted/execution row left by a manager exit is resumed under
			// its stable run id. The same key never creates a second admission.
			if _, err := s.driveMergeEvent(ctx, *existing); err != nil {
				return err
			}
		}
		// Terminal records are immutable dedupe authority; an active resume
		// that is busy in this process is owned by the live occurrence.
		return nil
	}

	if active, err := s.latestActiveMergeEvent(ctx, direction, tenure); err != nil {
		return err
	} else if active != nil {
		// Converge an interrupted admission blocking this tenure before
		// admitting the new delivery. A busy result means a live occurrence
		// owns the task in this process, so coalesce without touching its row.
		busy, driveErr := s.driveMergeEvent(ctx, *active)
		if driveErr != nil {
			return driveErr
		}
		if busy {
			return nil
		}
		if current, loadErr := s.loadMergeEvent(ctx, direction, tenure, active.EventKey); loadErr != nil {
			return loadErr
		} else if current != nil && mergeEventActive(current.State) {
			// The resume could not settle the row (for example the task is
			// held by another occurrence); keep coalescing this delivery.
			return nil
		}
	}

	admission := mergeEventAdmission{
		DirectionID: direction,
		TenureID:    tenure,
		CycleID:     prepared.ticket.cycle,
		TodoID:      string(delivery.TodoID),
		EventKey:    eventKey,
		Proof:       delivery.Proof,
		State:       modapi.ManualStateAccepted,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putMergeEvent(ctx, admission, 0); err != nil {
		if !errors.Is(err, errOKRConflict) {
			return err
		}
		// A racing observation with the same delivery identity won; its
		// admission is the single authority for this key.
		return nil
	}

	busy, err := s.driveMergeEvent(ctx, admission)
	if err != nil {
		return err
	}
	if busy {
		// Another occurrence currently owns the task. This fresh admission has
		// no run of its own, so close it instead of blocking later deliveries.
		if terminalErr := s.terminalizeMergeEvent(ctx, direction, tenure, eventKey,
			modapi.ManualStateFailed, mergeEventBusyReason); terminalErr != nil {
			return terminalErr
		}
	}
	return nil
}

// mergeEventActive reports the non-terminal admission states.
func mergeEventActive(state string) bool {
	return state == modapi.ManualStateAccepted || state == modapi.ManualStateExecution
}

// mergeEventCycleCurrent reports the active cycle that admits an event and
// whether its proof time remains inside that cycle's window. Records written
// before cycle binding carry an empty cycle id; recover them against the
// current active cycle when the same proof still belongs to its window.
func (s *okrStore) mergeEventCycleCurrent(ctx context.Context, admission mergeEventAdmission) (string, bool, error) {
	view, err := s.activeCollectionCycle(ctx, admission.DirectionID, admission.TenureID)
	if err != nil {
		return "", false, err
	}
	cycleID := admission.CycleID
	if cycleID != "" && cycleID != view.cycle {
		return "", false, nil
	}
	when := admission.Proof.MergedAt
	if when.Before(view.snapshot.Cycle.PeriodStart) || !when.Before(view.snapshot.Cycle.PeriodEnd) {
		return "", false, nil
	}
	return view.cycle, true, nil
}

// driveMergeEvent invokes the owned event run for one persisted admission and
// maps the outcome onto its durable state. busy means an occurrence already
// owns the task in this process; the admission is left untouched so the live
// run can commit it. A nil error after the run means the artifact batch (and
// therefore the committed state) is durable.
func (s *okrStore) driveMergeEvent(ctx context.Context, admission mergeEventAdmission) (busy bool, err error) {
	direction := admission.DirectionID
	tenure := admission.TenureID
	eventKey := admission.EventKey
	cycleID, current, cycleErr := s.mergeEventCycleCurrent(ctx, admission)
	if cycleErr != nil {
		if errors.Is(cycleErr, errOKRForbidden) || errors.Is(cycleErr, modapi.ErrScheduleUnavailable) {
			err = s.terminalizeMergeEvent(ctx, direction, tenure, eventKey,
				modapi.ManualStateFailed, "not_eligible")
			return false, err
		}
		return false, cycleErr
	}
	if !current {
		// The original cycle rolled over or closed while the run was
		// interrupted. Settle it without dispatching into the new period so a
		// later delivery in the active cycle is not blocked.
		err = s.terminalizeMergeEvent(ctx, direction, tenure, eventKey,
			modapi.ManualStateFailed, mergeEventCycleClosedReason)
		return false, err
	}
	admission.CycleID = cycleID
	run, runErr := s.owned.RunOwnedEvent(ctx, directionCollectionKey(direction), eventKey,
		mergeCollectionEvent, admission.Proof.MergedAt)
	if runErr != nil {
		switch {
		case errors.Is(runErr, modapi.ErrOwnedRunBusy):
			return true, nil
		case run.Unknown || isUnknownRunError(runErr):
			// The node outcome was lost. The admission stays terminal-unknown
			// and the same delivery identity is never replayed.
			err = s.terminalizeMergeEvent(ctx, direction, tenure, eventKey,
				modapi.ManualStateUnknown, manualFailureReason(runErr))
		case errors.Is(runErr, modapi.ErrScheduleNotEligible) || errors.Is(runErr, errOKRForbidden):
			err = s.terminalizeMergeEvent(ctx, direction, tenure, eventKey,
				modapi.ManualStateFailed, "not_eligible")
		default:
			err = s.terminalizeMergeEvent(ctx, direction, tenure, eventKey,
				modapi.ManualStateFailed, manualFailureReason(runErr))
		}
		return false, err
	}
	// The artifact consumer commits the admission as committed in the same
	// ledger batch. A missing terminal record means the commit is uncertain;
	// leave the admission execution so a retry under the same run id is
	// idempotent and a fresh event key is never invented.
	tctx, cancel := okrTerminalizeContext(ctx)
	defer cancel()
	committed, loadErr := s.loadMergeEvent(tctx, direction, tenure, eventKey)
	if loadErr != nil {
		return false, loadErr
	}
	if committed == nil {
		return false, errOKRUnavailable
	}
	return false, nil
}

func (s *okrStore) loadMergeEventRecord(ctx context.Context, direction, tenure, eventKey string) (*mergeEventAdmission, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, okrStateCollection, okrMergeEventKey(direction, tenure, eventKey))
	if err != nil || record == nil {
		return nil, nil, err
	}
	admission, err := okrDecode[mergeEventAdmission](record)
	if err != nil {
		return nil, nil, err
	}
	if admission.DirectionID != direction || admission.TenureID != tenure || admission.EventKey != eventKey {
		return nil, nil, errOKRForbidden
	}
	return &admission, record, nil
}

func (s *okrStore) loadMergeEvent(ctx context.Context, direction, tenure, eventKey string) (*mergeEventAdmission, error) {
	admission, _, err := s.loadMergeEventRecord(ctx, direction, tenure, eventKey)
	return admission, err
}

func (s *okrStore) putMergeEvent(ctx context.Context, admission mergeEventAdmission, expected modapi.RecordRevision) error {
	op, err := okrPut(okrStateCollection, okrMergeEventKey(admission.DirectionID, admission.TenureID, admission.EventKey),
		expected, okrMergeEventSortKey(admission.DirectionID, admission.TenureID, admission.EventKey, admission.UpdatedAt), admission)
	if err != nil {
		return err
	}
	return s.commit(ctx, []modapi.RecordOperation{op})
}

// latestActiveMergeEvent returns the newest non-terminal admission for one
// tenure. The bounded descending scan is the coalescing point for concurrent
// observations of different deliveries.
func (s *okrStore) latestActiveMergeEvent(ctx context.Context, direction, tenure string) (*mergeEventAdmission, error) {
	prefix := okrMergeEventPrefixFor(direction, tenure)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection),
		Order:      modapi.RecordScanSortDesc,
		Lower:      prefix,
		Upper:      okrPrefixEnd(prefix),
		Limit:      20,
	})
	if err != nil {
		return nil, err
	}
	for i := range page.Records {
		admission, err := okrDecode[mergeEventAdmission](&page.Records[i])
		if err != nil {
			return nil, err
		}
		if admission.DirectionID != direction || admission.TenureID != tenure {
			continue
		}
		if admission.State == modapi.ManualStateAccepted || admission.State == modapi.ManualStateExecution {
			copy := admission
			return &copy, nil
		}
	}
	return nil, nil
}

// markEventExecution accepts an event admission into execution after the
// scheduler passed its immutable grant and enabled-period checks. The
// persisted proof is re-read through the manager adapter and must match the
// admission and the authoritative lineage exactly. A retry carrying the same
// stable run id is idempotent; any terminal or mismatched admission refuses.
func (s *okrStore) markEventExecution(ctx context.Context, b collectionBinding, scopeTenure string, occurrence modapi.ScheduleOccurrence) error {
	eventKey := occurrence.EventKey
	proofConfirmed := false
	for attempt := 0; attempt < 3; attempt++ {
		admission, record, err := s.loadMergeEventRecord(ctx, b.Direction, scopeTenure, eventKey)
		if err != nil {
			return err
		}
		if admission == nil {
			return modapi.ErrScheduleNotEligible
		}
		switch admission.State {
		case modapi.ManualStateExecution:
			if admission.RunID != string(occurrence.RunID) {
				return errOKRConflict
			}
			if proofConfirmed {
				return nil
			}
		case modapi.ManualStateAccepted:
		default:
			return modapi.ErrScheduleNotEligible
		}
		cycleID, current, err := s.mergeEventCycleCurrent(ctx, *admission)
		if err != nil {
			return err
		}
		if !current {
			return modapi.ErrScheduleNotEligible
		}
		admission.CycleID = cycleID
		if !proofConfirmed {
			if err := s.confirmEventProof(ctx, b, admission); err != nil {
				return err
			}
			proofConfirmed = true
		}

		admission.State = modapi.ManualStateExecution
		admission.RunID = string(occurrence.RunID)
		admission.UpdatedAt = s.now().UTC()
		expected := revisionOf(record)
		op, err := okrPut(okrStateCollection, okrMergeEventKey(b.Direction, scopeTenure, eventKey), expected,
			okrMergeEventSortKey(b.Direction, scopeTenure, eventKey, admission.UpdatedAt), admission)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return err
		}
		return nil
	}
	current, err := s.loadMergeEvent(ctx, b.Direction, scopeTenure, eventKey)
	if err != nil {
		return err
	}
	if current == nil {
		return modapi.ErrScheduleNotEligible
	}
	if proofConfirmed && current.State == modapi.ManualStateExecution && current.RunID == string(occurrence.RunID) {
		return nil
	}
	if current.State != modapi.ManualStateAccepted && current.State != modapi.ManualStateExecution {
		return modapi.ErrScheduleNotEligible
	}
	return errOKRConflict
}

// confirmEventProof performs the post-commit proof read and live-direction
// lineage check at execution time. Missing evidence, a conflicting later sample,
// an ended direction or a lineage mismatch is ineligible and writes nothing.
func (s *okrStore) confirmEventProof(ctx context.Context, b collectionBinding, admission *mergeEventAdmission) error {
	if s.delivery == nil || s.directions == nil || admission.TodoID == "" {
		return modapi.ErrScheduleNotEligible
	}
	dir, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(b.Direction))
	if err != nil || string(dir.ID) != b.Direction || !dir.EndedAt.IsZero() || dir.TenureID == "" {
		return modapi.ErrScheduleNotEligible
	}
	delivery, found, err := s.delivery.ConfirmWorkspaceMerge(ctx,
		modapi.WorkspaceTaskID(admission.TodoID), admission.Proof)
	if err != nil {
		return err
	}
	if !found {
		return modapi.ErrScheduleNotEligible
	}
	candidates := make([]mergeCollectionCandidate, 0, len(delivery.Lineage))
	for _, lineage := range delivery.Lineage {
		candidates = append(candidates, mergeCollectionCandidate{
			direction: lineage.Direction,
			tenure:    lineage.Tenure,
			proof:     delivery.Proof,
		})
	}
	match, ok := uniqueMergeCandidate(candidates)
	if !ok || match.direction != modapi.WorkspaceDirectionID(b.Direction) ||
		match.tenure != dir.TenureID ||
		!mergeProofEqual(match.proof, admission.Proof) {
		return modapi.ErrScheduleNotEligible
	}
	return nil
}

func mergeProofEqual(a, b modapi.WorkspaceMergeProof) bool {
	return a.Repository == b.Repository && a.PRURL == b.PRURL && a.HeadOID == b.HeadOID &&
		a.ResultOID == b.ResultOID && a.MergedAt.Equal(b.MergedAt)
}

// commitMergeEvent validates the execution admission and encodes its
// committed state for the shared ledger batch using the record revision from
// the same read.
func (s *okrStore) commitMergeEvent(ctx context.Context, direction, scopeTenure string, occurrence modapi.ScheduleOccurrence, ticket collectionAdmission, admission *mergeEventAdmission, record *modapi.StorageRecord) (*boundAdmissionCommit, error) {
	eventKey := occurrence.EventKey
	if admission == nil || record == nil || admission.State != modapi.ManualStateExecution || admission.RunID != string(occurrence.RunID) {
		return nil, modapi.ErrScheduleNotEligible
	}
	if admission.CycleID != ticket.cycle {
		// The cycle rolled over during execution. Do not book the artifact into
		// the new period; settle the interrupted admission so it cannot block
		// later deliveries.
		if terminalErr := s.terminalizeMergeEvent(ctx, direction, scopeTenure, eventKey,
			modapi.ManualStateFailed, mergeEventCycleClosedReason); terminalErr != nil {
			return nil, terminalErr
		}
		return nil, modapi.ErrScheduleNotEligible
	}
	committed := *admission
	committed.State = modapi.ManualStateCommitted
	committed.Reason = ""
	committed.UpdatedAt = s.now().UTC()
	data, err := okrEncode(committed)
	if err != nil {
		return nil, err
	}
	return &boundAdmissionCommit{
		key:     okrMergeEventKey(direction, scopeTenure, eventKey),
		rev:     revisionOf(record),
		sortKey: okrMergeEventSortKey(direction, scopeTenure, eventKey, committed.UpdatedAt),
		data:    data,
	}, nil
}

// terminalizeMergeEvent closes an admission only while it is accepted or
// execution. A committed admission is never downgraded.
func (s *okrStore) terminalizeMergeEvent(ctx context.Context, direction, tenure, eventKey, state, reason string) error {
	tctx, cancel := okrTerminalizeContext(ctx)
	defer cancel()
	for attempt := 0; attempt < 3; attempt++ {
		admission, record, err := s.loadMergeEventRecord(tctx, direction, tenure, eventKey)
		if err != nil || admission == nil {
			return err
		}
		if admission.State == modapi.ManualStateCommitted ||
			admission.State == modapi.ManualStateFailed ||
			admission.State == modapi.ManualStateUnknown {
			return nil
		}
		admission.State = state
		admission.Reason = reason
		admission.UpdatedAt = s.now().UTC()
		expected := revisionOf(record)
		op, err := okrPut(okrStateCollection, okrMergeEventKey(direction, tenure, eventKey), expected,
			okrMergeEventSortKey(direction, tenure, eventKey, admission.UpdatedAt), admission)
		if err != nil {
			return err
		}
		if err := s.commit(tctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return errOKRConflict
}
