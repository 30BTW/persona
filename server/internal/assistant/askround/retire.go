package askround

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround/askroundwire"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/db"
)

// SupersededPending is an assessment, not an answer. A protected question
// stays in the owner's review group even when the original request is stale.
const SupersededPending = "Source check recorded; superseded, left open for owner review."

// retirement reports whether this exact report can retire the original ask.
// A scheduler-proven successor can retire only an old question of the same
// routine under the asker's protections. No generic completion authority.
func (a AskTodo) retirement(machine, self string, at time.Time) bool {
	c := a.latestCheck()
	if c == nil || !c.At.Equal(at) || c.Outcome != askroundwire.RecheckSuperseded ||
		machine != string(a.MachineID) || self == "" || a.HardProtected() || a.ByDefault ||
		!a.AnsweredAt.IsZero() || !a.DroppedAt.IsZero() || !a.AskerClosedAt.IsZero() {
		return false
	}
	if a.asker(machine, self) {
		if c != a.Recheck {
			return false
		}
	} else if c != a.RoutineCheck || string(c.Reporter) != self {
		return false
	}
	return DirectAskerClose(a, at, c.Basis) == nil
}

// RetireSuperseded runs after the report is durable and the todo writer has
// been released. FinishAskerClose owns serialization with late owner answers.
func RetireSuperseded(ctx context.Context, h AskerCloseHost, machine, self, id, title string, at, updated time.Time, reason string, gate *outboundonce.Gate,
	apply func(context.Context, db.TodoEdit) error) (string, error) {
	a, ok, err := h.LookupAskTodo(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok || !a.retirement(machine, self, at) {
		return SupersededPending, nil
	}
	if _, pending, err := LastUndeliveredDecision(ctx, h, id); err != nil || pending {
		return SupersededPending, err
	}
	closeArgs, _ := json.Marshal(map[string]string{"id": id, "reason": reason})
	if ok, _, err := gate.Confirm(ctx, machine, self, "todo_complete", "", title, closeArgs); err != nil || !ok {
		return SupersededPending, err
	}
	edit := DoneEdit(true, reason, true)
	edit.ExpectedUpdatedAt = &updated
	note, claimed, err := FinishAskerClose(ctx, h, id, title, nil, func(ectx context.Context) (bool, error) {
		cur, found, err := h.LookupAskTodo(ectx, id)
		if err != nil {
			return false, err
		}
		if !found || !cur.AskedAt.Equal(a.AskedAt) || cur.SessionID != a.SessionID || !cur.retirement(machine, self, at) {
			return false, errors.New("question changed before retirement")
		}
		err = apply(ectx, edit)
		return err == nil, err
	})
	if err != nil {
		return "", err
	}
	if claimed && note == AskerCloseNote {
		return "Source check recorded; superseded question moved to history without an answer.", nil
	}
	return "Source check recorded; no retirement confirmed." + note, nil
}
