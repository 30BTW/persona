package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Run advances one durable batch. It is safe to call after a restart: a step left running by a previous process is
// marked uncertain, and only explicitly idempotent steps can be retried. Every mutation is followed by a durable
// result before the next unrelated step begins.
func (s *Service) Run(ctx context.Context, id string) error {
	if err := s.interruptRunning(ctx, id); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		b, err := s.loadBatch(ctx, id)
		if err != nil {
			return err
		}
		if b.UndoRequested && !b.UndoReady {
			pending, err := s.reconcileForwardConversations(ctx, id)
			if err != nil {
				return err
			}
			if pending {
				if err := s.waitForConversationPoll(ctx); err != nil {
					return err
				}
				continue
			}
			converged, err := s.prepareUndo(ctx, id)
			if err != nil {
				return err
			}
			if !converged {
				if err := s.waitForConversationPoll(ctx); err != nil {
					return err
				}
				continue
			}
			continue
		}
		if b.UndoRequested {
			pending, err := s.reconcileUndoConversations(ctx, id)
			if err != nil {
				return err
			}
			b, err = s.loadBatch(ctx, id)
			if err != nil {
				return err
			}
			if pending {
				if err := s.waitForConversationPoll(ctx); err != nil {
					return err
				}
				continue
			}
			st := nextUndoStep(b)
			if st == nil {
				return s.finalize(ctx, id)
			}
			if err := s.runUndoStep(ctx, b, st); err != nil {
				return err
			}
			continue
		}
		pending, err := s.reconcileForwardConversations(ctx, id)
		if err != nil {
			return err
		}
		b, err = s.loadBatch(ctx, id)
		if err != nil {
			return err
		}
		if pending {
			if err := s.waitForConversationPoll(ctx); err != nil {
				return err
			}
			continue
		}
		st := nextForwardStep(b)
		if st == nil {
			return s.finalize(ctx, id)
		}
		if st.Kind == assistantwire.AssistantMigrationDefaultMachine && requiredConversationFailed(b) {
			if err := s.blockDefault(ctx, id, st.ID); err != nil {
				return err
			}
			continue
		}
		if err := s.runForwardStep(ctx, b, st); err != nil {
			return err
		}
	}
}

func nextForwardStep(b *batch) *step {
	for _, st := range b.Steps {
		if st.Status == assistantwire.AssistantMigrationPending {
			return st
		}
	}
	return nil
}

func requiredConversationFailed(b *batch) bool {
	for _, st := range b.Steps {
		if st.Kind == assistantwire.AssistantMigrationConversation && st.Required {
			switch st.Status {
			case assistantwire.AssistantMigrationFailed, assistantwire.AssistantMigrationInDoubt,
				assistantwire.AssistantMigrationBlocked:
				return true
			}
		}
	}
	return false
}

func (s *Service) runForwardStep(ctx context.Context, b *batch, st *step) error {
	attempt, ok, err := s.claimForward(ctx, b.ID, st.ID)
	if err != nil || !ok {
		return err
	}
	var after []byte
	var results []assistantwire.AssistantMigrationItem
	var nativeBatches []string
	var remaining []string
	replaceResources := false
	var execErr error
	switch st.Kind {
	case assistantwire.AssistantMigrationFile:
		exists, _, statErr := s.ports.StatAssistantFile(ctx, b.TargetMachineID, st.Resource)
		if statErr != nil {
			execErr = statErr
			break
		}
		if exists {
			err = s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
				status: assistantwire.AssistantMigrationSkippedExist, reason: "target_exists",
			})
			return err
		}
		execErr = s.ports.CopyAssistantFile(ctx, b.SourceMachineID, b.TargetMachineID, st.Resource)
		if errors.Is(execErr, ErrTargetExists) {
			err = s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
				status: assistantwire.AssistantMigrationSkippedExist, reason: "target_exists",
			})
			return err
		}
	case assistantwire.AssistantMigrationTask:
		after, execErr = s.ports.RebindTask(ctx, st.Resource, b.TargetMachineID, st.Before)
	case assistantwire.AssistantMigrationInboxTwin:
		after, execErr = s.ports.RebindInboxTwin(ctx, b.TargetMachineID, st.Before)
	case assistantwire.AssistantMigrationDefaultMachine:
		var previous string
		previous, execErr = decodeMachineSnapshot(st.Before)
		if execErr == nil {
			execErr = s.ports.CompareSwapDefaultMachine(ctx, previous, b.TargetMachineID)
		}
	case assistantwire.AssistantMigrationConversation:
		nativeBatches, results, execErr = s.ports.StartConversations(ctx, b.SourceMachineID,
			b.TargetMachineID, b.Plan.Target.LauncherName, append([]string(nil), st.Resources...))
		if execErr != nil && len(nativeBatches) > 0 {
			return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
				status: assistantwire.AssistantMigrationInDoubt, reason: "outcome_unknown", err: execErr,
				nativeBatches: nativeBatches, results: results,
			})
		}
		if execErr == nil {
			pending, failed := conversationStartDisposition(st.Resources, results)
			switch {
			case pending:
				return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
					status: assistantwire.AssistantMigrationRunning, reason: "settlement_pending",
					nativeBatches: nativeBatches, results: results,
				})
			case failed:
				return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
					status: assistantwire.AssistantMigrationFailed, retryable: true, reason: "conversation_busy",
					err: errors.New("one or more conversations did not switch"), nativeBatches: nativeBatches, results: results,
				})
			default:
				return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
					status: assistantwire.AssistantMigrationSucceeded, nativeBatches: nativeBatches, results: results,
				})
			}
		}
	default:
		execErr = errors.New("unknown migration step kind")
	}
	if execErr != nil {
		status, retryable, reason := classifyExecutionError(execErr, st.Kind != assistantwire.AssistantMigrationConversation)
		if errors.Is(execErr, ErrTargetExists) && st.Kind == assistantwire.AssistantMigrationFile {
			status, retryable, reason = assistantwire.AssistantMigrationSkippedExist, false, "target_exists"
		}
		return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
			status: status, retryable: retryable, reason: reason, err: execErr,
			after: after, nativeBatches: nativeBatches, remaining: remaining,
			replaceResources: replaceResources, results: results,
		})
	}
	if replaceResources && len(remaining) > 0 {
		return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
			status: assistantwire.AssistantMigrationFailed, retryable: true, reason: "conversation_busy",
			err: errors.New("one or more conversations did not switch"), nativeBatches: nativeBatches,
			remaining: remaining, replaceResources: true,
		})
	}
	return s.finishForward(ctx, b.ID, st.ID, attempt, finishValues{
		status: assistantwire.AssistantMigrationSucceeded, after: after, nativeBatches: nativeBatches,
		remaining: remaining, replaceResources: replaceResources, results: results,
	})
}

func unfinishedConversationIDs(requested []string, results []assistantwire.AssistantMigrationItem) []string {
	byID := make(map[string]assistantwire.AssistantMigrationItem, len(results))
	for _, result := range results {
		byID[string(result.ID)] = result
	}
	remaining := make([]string, 0)
	for _, id := range requested {
		result, ok := byID[id]
		if !ok {
			// A missing per-conversation result is unknown, never proof that the switch succeeded.
			remaining = append(remaining, id)
			continue
		}
		switch result.Status {
		case assistantwire.AssistantMigrationSucceeded, assistantwire.AssistantMigrationSkipped,
			assistantwire.AssistantMigrationSkippedExist, assistantwire.AssistantMigrationUndone:
			continue
		default:
			remaining = append(remaining, id)
		}
	}
	return remaining
}

func classifyExecutionError(err error, idempotent bool) (
	assistantwire.AssistantMigrationItemStatus, bool, string) {
	if errors.Is(err, ErrConflict) {
		return assistantwire.AssistantMigrationFailed, false, "cas_conflict"
	}
	var classified *classifiedError
	if errors.As(err, &classified) {
		if classified.uncertain {
			return assistantwire.AssistantMigrationInDoubt, idempotent, "outcome_unknown"
		}
		return assistantwire.AssistantMigrationFailed, classified.retryable, "operation_failed"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return assistantwire.AssistantMigrationInDoubt, idempotent, "outcome_unknown"
	}
	return assistantwire.AssistantMigrationFailed, idempotent, "operation_failed"
}

type finishValues struct {
	status           assistantwire.AssistantMigrationItemStatus
	retryable        bool
	reason           string
	err              error
	after            json.RawMessage
	nativeBatches    []string
	remaining        []string
	replaceResources bool
	results          []assistantwire.AssistantMigrationItem
}

func (s *Service) claimForward(ctx context.Context, batchID, stepID string) (int, bool, error) {
	attempt := 0
	claimed := false
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok || b.UndoRequested {
			return nil, nil
		}
		st := findStep(b, stepID)
		if st == nil || st.Status != assistantwire.AssistantMigrationPending {
			return nil, nil
		}
		st.Status = assistantwire.AssistantMigrationRunning
		st.Error = ""
		st.Attempts++
		attempt = st.Attempts
		b.UpdatedAt = s.now().UTC()
		claimed = true
		return l.marshal()
	})
	return attempt, claimed, err
}

func (s *Service) finishForward(ctx context.Context, batchID, stepID string, attempt int, values finishValues) error {
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok {
			return nil, ErrNotFound
		}
		st := findStep(b, stepID)
		if st == nil || st.Status != assistantwire.AssistantMigrationRunning || st.Attempts != attempt {
			return nil, nil
		}
		st.Status = values.status
		st.Retryable = values.retryable
		st.ReasonCode = values.reason
		if values.err != nil {
			st.Error = values.err.Error()
		}
		if len(values.after) > 0 {
			st.After = append(json.RawMessage(nil), values.after...)
		}
		st.NativeBatches = appendUnique(st.NativeBatches, values.nativeBatches...)
		if st.Kind == assistantwire.AssistantMigrationConversation && len(values.results) > 0 {
			mergeConversationResults(st, values.results)
		}
		if values.replaceResources {
			st.Resources = append([]string(nil), values.remaining...)
		}
		b.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return err
}

func (s *Service) blockDefault(ctx context.Context, batchID, stepID string) error {
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok {
			return nil, ErrNotFound
		}
		st := findStep(b, stepID)
		if st == nil || st.Status != assistantwire.AssistantMigrationPending {
			return nil, nil
		}
		st.Status = assistantwire.AssistantMigrationBlocked
		st.Required = true
		st.ReasonCode = "dependent_conversation_failed"
		st.Retryable = false
		b.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return err
}

func nextUndoStep(b *batch) *step {
	candidates := make([]*step, 0, len(b.Steps))
	for _, st := range b.Steps {
		if stepHasApplied(st) && !st.UndoDone && st.UndoStatus == assistantwire.AssistantMigrationPending {
			candidates = append(candidates, st)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		pi, pj := undoPriority(candidates[i].Kind), undoPriority(candidates[j].Kind)
		if pi != pj {
			return pi < pj
		}
		return stepIndex(b, candidates[i]) > stepIndex(b, candidates[j])
	})
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}

func undoPriority(kind assistantwire.AssistantMigrationItemKind) int {
	switch kind {
	case assistantwire.AssistantMigrationDefaultMachine:
		return 0
	case assistantwire.AssistantMigrationInboxTwin:
		return 1
	case assistantwire.AssistantMigrationTask:
		return 2
	case assistantwire.AssistantMigrationConversation:
		return 3
	default:
		return 4
	}
}

func stepIndex(b *batch, want *step) int {
	for i, st := range b.Steps {
		if st == want {
			return i
		}
	}
	return -1
}

func (s *Service) runUndoStep(ctx context.Context, b *batch, st *step) error {
	attempt, ok, err := s.claimUndo(ctx, b.ID, st.ID)
	if err != nil || !ok {
		return err
	}
	switch st.Kind {
	case assistantwire.AssistantMigrationDefaultMachine:
		var previous string
		previous, err = decodeMachineSnapshot(st.Before)
		if err == nil {
			err = s.ports.CompareSwapDefaultMachine(ctx, b.TargetMachineID, previous)
		}
	case assistantwire.AssistantMigrationInboxTwin:
		err = s.ports.RestoreInboxTwin(ctx, st.Before, st.After)
	case assistantwire.AssistantMigrationTask:
		err = s.ports.RestoreTask(ctx, st.Resource, st.Before, st.After)
	case assistantwire.AssistantMigrationConversation:
		return s.startConversationUndo(ctx, b, st)
	default:
		err = ErrUndoUnavailable
	}
	operationErr := err
	_, updateErr := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		current, ok := l.find(b.ID)
		if !ok {
			return nil, ErrNotFound
		}
		target := findStep(current, st.ID)
		if target == nil || target.UndoStatus != assistantwire.AssistantMigrationRunning || target.UndoAttempts != attempt {
			return nil, nil
		}
		if operationErr != nil {
			target.UndoStatus = assistantwire.AssistantMigrationRestoreFailed
			target.UndoError = operationErr.Error()
		} else {
			target.UndoDone = true
			target.UndoStatus = assistantwire.AssistantMigrationUndone
			target.UndoError = ""
		}
		current.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return updateErr
}

func (s *Service) claimUndo(ctx context.Context, batchID, stepID string) (int, bool, error) {
	attempt := 0
	claimed := false
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok || !b.UndoRequested {
			return nil, nil
		}
		st := findStep(b, stepID)
		if st == nil || st.UndoStatus != assistantwire.AssistantMigrationPending {
			return nil, nil
		}
		st.UndoStatus = assistantwire.AssistantMigrationRunning
		st.UndoError = ""
		st.UndoAttempts++
		attempt = st.UndoAttempts
		claimed = true
		return l.marshal()
	})
	return attempt, claimed, err
}

func (s *Service) interruptRunning(ctx context.Context, batchID string) error {
	changed := false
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
			if b.UndoRequested && st.UndoStatus == assistantwire.AssistantMigrationRunning {
				if st.Kind == assistantwire.AssistantMigrationConversation && len(st.UndoBatches) > 0 {
					// The reverse batch id is durable; status reconciliation can finish it without submitting another
					// restore. Keep the running marker and let Get/Run resume polling.
					continue
				}
				st.UndoStatus = assistantwire.AssistantMigrationRestoreFailed
				st.UndoError = "migration process restarted before rollback completed"
				changed = true
			}
			if st.Status == assistantwire.AssistantMigrationRunning && (!b.UndoRequested || !b.UndoReady) {
				if b.UndoRequested && !b.UndoReady && st.Kind == assistantwire.AssistantMigrationConversation &&
					len(st.NativeBatches) > 0 {
					continue
				}
				if !b.UndoRequested && st.Kind != assistantwire.AssistantMigrationConversation {
					// These ports are conditional and idempotent, so a process death before their result was saved can
					// safely be requeued. Conversation starts have no such blind replay guarantee.
					st.Status = assistantwire.AssistantMigrationPending
					st.ReasonCode = "restart_recovered"
					st.Retryable = false
				} else {
					st.Status = assistantwire.AssistantMigrationInDoubt
					st.ReasonCode = "interrupted"
					st.Retryable = false
				}
				changed = true
			}
		}
		if !changed {
			return nil, nil
		}
		b.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return err
}

func (s *Service) reconcileConversations(ctx context.Context, batchID string) error {
	_, err := s.reconcileForwardConversations(ctx, batchID)
	return err
}

func (s *Service) finalize(ctx context.Context, batchID string) error {
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(batchID)
		if !ok {
			return nil, ErrNotFound
		}
		b.recomputeState(s.now().UTC())
		return l.marshal()
	})
	return err
}

func (s *Service) loadBatch(ctx context.Context, id string) (*batch, error) {
	var raw json.RawMessage
	found, err := s.store.Setting(ctx, SettingKey, &raw)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	l, err := decodeLedger(raw)
	if err != nil {
		return nil, err
	}
	b, ok := l.find(id)
	if !ok {
		return nil, ErrNotFound
	}
	return b, nil
}

func findStep(b *batch, id string) *step {
	for _, st := range b.Steps {
		if st.ID == id {
			return st
		}
	}
	return nil
}

func appendUnique(existing []string, values ...string) []string {
	seen := make(map[string]bool, len(existing)+len(values))
	for _, value := range existing {
		seen[value] = true
	}
	for _, value := range values {
		if value != "" && !seen[value] {
			existing = append(existing, value)
			seen[value] = true
		}
	}
	return existing
}

func reversed(values []string) []string {
	out := append([]string(nil), values...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
