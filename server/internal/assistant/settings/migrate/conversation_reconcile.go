package migrate

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (s *Service) waitForConversationPoll(ctx context.Context) error {
	if s.pollInterval <= 0 {
		return nil
	}
	timer := time.NewTimer(s.pollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// prepareUndo is the barrier between an in-flight forward call and rollback. The caller re-reads the ledger, so a
// running step is never undone concurrently; unstarted steps are skipped rather than replayed after the request.
func (s *Service) prepareUndo(ctx context.Context, batchID string) (bool, error) {
	converged := false
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok {
			return nil, ErrNotFound
		}
		for _, st := range b.Steps {
			if st.Status == assistantwire.AssistantMigrationRunning ||
				st.UndoStatus == assistantwire.AssistantMigrationRunning {
				return nil, nil
			}
		}
		converged = true
		b.UndoReady = true
		b.State = assistantwire.AssistantMigrationBatchUndoing
		for _, st := range b.Steps {
			if stepHasApplied(st) && !st.UndoDone {
				st.UndoStatus = assistantwire.AssistantMigrationPending
			} else if st.Status == assistantwire.AssistantMigrationPending {
				st.Status = assistantwire.AssistantMigrationSkipped
				st.ReasonCode = "undo_before_start"
				st.Retryable = false
			}
		}
		b.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return converged, err
}

func (s *Service) reconcileForwardConversations(ctx context.Context, batchID string) (bool, error) {
	b, err := s.loadBatch(ctx, batchID)
	if err != nil {
		return false, err
	}
	pendingAny := false
	for _, st := range b.Steps {
		if st.Kind != assistantwire.AssistantMigrationConversation || len(st.NativeBatches) == 0 ||
			(st.Status != assistantwire.AssistantMigrationRunning && st.Status != assistantwire.AssistantMigrationInDoubt) {
			continue
		}
		pending, err := s.reconcileForwardStep(ctx, batchID, st)
		if err != nil {
			return false, err
		}
		pendingAny = pendingAny || pending
	}
	return pendingAny, nil
}

func (s *Service) reconcileForwardStep(ctx context.Context, batchID string, st *step) (bool, error) {
	type batchStatus struct {
		status  assistantwire.AssistantMigrationItemStatus
		reason  string
		results []assistantwire.AssistantMigrationItem
	}
	statuses := make([]batchStatus, 0, len(st.NativeBatches))
	for _, nativeID := range st.NativeBatches {
		status, reason, results, err := s.ports.ConversationStatus(ctx, nativeID)
		if err != nil {
			return false, err
		}
		statuses = append(statuses, batchStatus{status: status, reason: reason, results: results})
	}
	results := make([]assistantwire.AssistantMigrationItem, 0)
	aggregate := assistantwire.AssistantMigrationSucceeded
	reason := ""
	for _, status := range statuses {
		results = append(results, status.results...)
		if status.status == assistantwire.AssistantMigrationRunning || status.status == assistantwire.AssistantMigrationInDoubt {
			aggregate = assistantwire.AssistantMigrationRunning
		} else if status.status == assistantwire.AssistantMigrationFailed && aggregate != assistantwire.AssistantMigrationRunning {
			aggregate = assistantwire.AssistantMigrationFailed
			reason = status.reason
		}
	}
	pending := false
	if aggregate == assistantwire.AssistantMigrationSucceeded && len(results) == 0 {
		for _, id := range st.Resources {
			results = append(results, assistantwire.AssistantMigrationItem{
				ID: assistantwire.AssistantMigrationItemID(id), Status: assistantwire.AssistantMigrationSucceeded,
				BatchID: assistantwire.AssistantMigrationBatchID(first(st.NativeBatches)),
			})
		}
	}
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok {
			return nil, ErrNotFound
		}
		target := findStep(b, st.ID)
		if target == nil || (target.Status != assistantwire.AssistantMigrationRunning &&
			target.Status != assistantwire.AssistantMigrationInDoubt) {
			return nil, nil
		}
		mergeConversationResults(target, results)
		switch {
		case aggregate == assistantwire.AssistantMigrationRunning:
			target.Status = assistantwire.AssistantMigrationRunning
			target.ReasonCode = "settlement_pending"
			pending = true
		case len(target.Resources) == 0:
			target.Status = assistantwire.AssistantMigrationSucceeded
			target.ReasonCode = "reconciled"
			target.Retryable = false
		case aggregate == assistantwire.AssistantMigrationFailed:
			target.Status = assistantwire.AssistantMigrationFailed
			target.Retryable = conversationResultsRetryable(results, reason)
			target.ReasonCode = "conversation_status_failed"
		default:
			// Item-level pending wins even when the aggregate omitted a settled flag.
			for _, id := range target.Resources {
				if op, ok := latestConversationOperation(target, id); ok &&
					(op.Status == string(assistantwire.AssistantMigrationRunning) || op.Status == string(assistantwire.AssistantMigrationInDoubt)) {
					target.Status = assistantwire.AssistantMigrationRunning
					pending = true
					break
				}
			}
			if !pending {
				target.Status = assistantwire.AssistantMigrationFailed
				target.Retryable = conversationResultsRetryable(results, reason)
			}
		}
		b.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return pending, err
}

func conversationStartDisposition(requested []string, results []assistantwire.AssistantMigrationItem) (pending, failed bool) {
	byID := make(map[string]assistantwire.AssistantMigrationItem, len(results))
	for _, result := range results {
		byID[string(result.ID)] = result
	}
	for _, id := range requested {
		result, ok := byID[id]
		if !ok {
			pending = true
			continue
		}
		switch result.Status {
		case assistantwire.AssistantMigrationSucceeded, assistantwire.AssistantMigrationSkipped,
			assistantwire.AssistantMigrationSkippedExist, assistantwire.AssistantMigrationUndone:
		case assistantwire.AssistantMigrationFailed:
			failed = true
		default:
			pending = true
		}
	}
	return pending, failed
}

func mergeConversationResults(target *step, results []assistantwire.AssistantMigrationItem) {
	byID := make(map[string]assistantwire.AssistantMigrationItem, len(results))
	for _, result := range results {
		byID[string(result.ID)] = result
	}
	for _, result := range results {
		id := string(result.ID)
		op := conversationOperation{
			ConversationID: id, OperationID: string(result.OperationID), NativeBatchID: string(result.BatchID),
			Status: string(result.Status),
		}
		replaced := false
		for i := range target.Operations {
			if target.Operations[i].ConversationID == id {
				if op.OperationID == "" {
					op.OperationID = target.Operations[i].OperationID
				}
				if op.NativeBatchID == "" {
					op.NativeBatchID = target.Operations[i].NativeBatchID
				}
				target.Operations[i] = op
				replaced = true
				break
			}
		}
		if !replaced {
			target.Operations = append(target.Operations, op)
		}
		if result.Status == assistantwire.AssistantMigrationSucceeded {
			target.AppliedIDs = appendUnique(target.AppliedIDs, id)
		}
	}
	if len(target.Resources) > 0 {
		remaining := target.Resources[:0]
		for _, id := range target.Resources {
			result, ok := byID[id]
			if ok && result.Status == assistantwire.AssistantMigrationSucceeded {
				continue
			}
			remaining = append(remaining, id)
		}
		target.Resources = append([]string(nil), remaining...)
	}
}

func latestConversationOperation(target *step, id string) (conversationOperation, bool) {
	for _, op := range target.Operations {
		if op.ConversationID == id {
			return op, true
		}
	}
	return conversationOperation{}, false
}

func conversationResultsRetryable(results []assistantwire.AssistantMigrationItem, reason string) bool {
	if reason == "retryable" {
		return true
	}
	for _, result := range results {
		if result.Status == assistantwire.AssistantMigrationFailed && result.Retryable {
			return true
		}
	}
	return len(results) == 0
}

func restoreBatchIDs(target *step) []string {
	if len(target.Operations) == 0 {
		return append([]string(nil), target.NativeBatches...)
	}
	applied := map[string]bool{}
	for _, op := range target.Operations {
		if op.Status == string(assistantwire.AssistantMigrationSucceeded) && op.NativeBatchID != "" {
			applied[op.NativeBatchID] = true
		}
	}
	if len(applied) == 0 && len(target.AppliedIDs) > 0 {
		return append([]string(nil), target.NativeBatches...)
	}
	out := make([]string, 0, len(applied))
	for _, id := range target.NativeBatches {
		if applied[id] {
			out = append(out, id)
		}
	}
	return out
}

func (s *Service) startConversationUndo(ctx context.Context, b *batch, st *step) error {
	batchIDs := restoreBatchIDs(st)
	reverseIDs, restoreResults, restoreErr := s.ports.RestoreConversations(ctx, b.SourceMachineID, batchIDs)
	appliedIDs := effectiveAppliedIDs(st)
	restorePending, restoreFailed := verifyAppliedRestore(restoreResults, appliedIDs)
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		current, ok := l.find(b.ID)
		if !ok {
			return nil, ErrNotFound
		}
		target := findStep(current, st.ID)
		if target == nil || target.UndoStatus != assistantwire.AssistantMigrationRunning {
			return nil, nil
		}
		target.UndoBatches = appendUnique(target.UndoBatches, reverseIDs...)
		if len(reverseIDs) > 0 {
			target.UndoStatus = assistantwire.AssistantMigrationRunning
		} else if restoreErr != nil {
			target.UndoStatus = assistantwire.AssistantMigrationRestoreFailed
			target.UndoError = restoreErr.Error()
		} else if restorePending || restoreFailed {
			target.UndoStatus = assistantwire.AssistantMigrationRestoreFailed
			target.UndoError = "native restore has no successful proof for every applied conversation"
		} else {
			target.UndoDone = true
			target.UndoStatus = assistantwire.AssistantMigrationUndone
		}
		current.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return err
}

func (s *Service) reconcileUndoConversations(ctx context.Context, batchID string) (bool, error) {
	b, err := s.loadBatch(ctx, batchID)
	if err != nil || !b.UndoReady {
		return false, err
	}
	pendingAny := false
	for _, st := range b.Steps {
		if st.Kind != assistantwire.AssistantMigrationConversation ||
			st.UndoStatus != assistantwire.AssistantMigrationRunning || len(st.UndoBatches) == 0 {
			continue
		}
		results := make([]assistantwire.AssistantMigrationItem, 0)
		for _, nativeID := range st.UndoBatches {
			_, _, items, statusErr := s.ports.ConversationStatus(ctx, nativeID)
			if statusErr != nil {
				return false, statusErr
			}
			results = append(results, items...)
		}
		pending, failed := verifyAppliedRestore(results, effectiveAppliedIDs(st))
		_, err = s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
			l, err := decodeLedger(raw)
			if err != nil {
				return nil, err
			}
			current, ok := l.find(batchID)
			if !ok {
				return nil, ErrNotFound
			}
			target := findStep(current, st.ID)
			if target == nil || target.UndoStatus != assistantwire.AssistantMigrationRunning {
				return nil, nil
			}
			switch {
			case pending:
				pendingAny = true
			case failed:
				target.UndoStatus = assistantwire.AssistantMigrationRestoreFailed
				target.UndoError = "native conversation restore did not settle"
			default:
				target.UndoDone = true
				target.UndoStatus = assistantwire.AssistantMigrationUndone
				target.UndoError = ""
			}
			current.recomputeState(s.now().UTC())
			return l.marshal()
		})
		if err != nil {
			return false, err
		}
	}
	return pendingAny, nil
}

func effectiveAppliedIDs(st *step) []string {
	if len(st.AppliedIDs) > 0 {
		return st.AppliedIDs
	}
	ids := make([]string, 0)
	for _, op := range st.Operations {
		if op.Status == string(assistantwire.AssistantMigrationSucceeded) {
			ids = append(ids, op.ConversationID)
		}
	}
	return ids
}

// verifyAppliedRestore ignores refusals for items that were not switched by the original mixed batch. Missing proof
// for an applied conversation is failure, never success.
func verifyAppliedRestore(results []assistantwire.AssistantMigrationItem, appliedIDs []string) (pending, failed bool) {
	byID := make(map[string]assistantwire.AssistantMigrationItem, len(results))
	for _, result := range results {
		byID[string(result.ID)] = result
	}
	if len(appliedIDs) == 0 {
		return false, true
	}
	for _, id := range appliedIDs {
		result, ok := byID[id]
		if !ok {
			failed = true
			continue
		}
		switch result.Status {
		case assistantwire.AssistantMigrationSucceeded, assistantwire.AssistantMigrationSkipped,
			assistantwire.AssistantMigrationUndone:
		case assistantwire.AssistantMigrationRunning, assistantwire.AssistantMigrationInDoubt,
			assistantwire.AssistantMigrationPending:
			pending = true
		default:
			failed = true
		}
	}
	return pending, failed
}
