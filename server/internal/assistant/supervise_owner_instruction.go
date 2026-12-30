package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
)

// updateOwnerWork writes only the private owner-work evidence. It deliberately leaves Supervision.UpdatedAt and the
// pending-review clock alone: an owner's message or a delivered assignment is not a review.
func (s *Service) updateOwnerWork(ctx context.Context, id string, change func(*Supervision) bool) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	// Only the ledger lock: this writes the private owner-work evidence, not a to-do row (as noteTaskFollowup).
	b := &s.supervise
	b.writeMu.Lock()
	defer b.writeMu.Unlock()

	if err := s.todos.warm(ctx, id); err != nil {
		return err
	}
	t, ok := s.todoNow(id)
	if !ok || t.Supervision == nil {
		return nil
	}
	v := t.Supervision.Clone()
	if !change(v) {
		return nil
	}
	if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		if err := records.SaveReviews(ctx, st, v.Row(id), &v.Reviews); err != nil {
			return err
		}
	}
	s.todos.mu.Lock()
	if cur := s.todos.todos[id]; cur != nil {
		next := v.Clone()
		if cur.Supervision != nil {
			next.Progress = cur.Supervision.Clone().Progress
		}
		cur.Supervision = next
	}
	s.todos.unlockMutated(id)
	s.todosChanged(ctx)
	return nil
}

func (s *Service) noteOwnerInstruction(ctx context.Context, ref SessionRef, text, source, clientMsgID string, at time.Time) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t, ok := s.taskOf(ctx, ref.MachineID, ref.SessionID)
	if !ok || t.Supervision == nil {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if err := s.updateOwnerWork(ctx, t.ID, func(v *Supervision) bool {
		return v.RecordOwnerInstruction(ref.MachineID, ref.SessionID, source, clientMsgID, text, at)
	}); err != nil {
		s.logf("task %s: owner instruction: %v", t.ID, err)
	}
}

func (s *Service) notePersonaAssignment(ctx context.Context, machine, session string, at time.Time) {
	t, ok := s.taskOf(ctx, machine, session)
	if !ok || t.Supervision == nil {
		return
	}
	if err := s.updateOwnerWork(ctx, t.ID, func(v *Supervision) bool {
		return v.RecordAssignment(machine, session, at)
	}); err != nil {
		s.logf("task %s: Persona assignment: %v", t.ID, err)
	}
}
