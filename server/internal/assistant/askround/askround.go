package askround

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ErrInteractionIDReused means an interaction ID names a different occurrence.
var ErrInteractionIDReused = errors.New("interaction id belongs to a different occurrence")

// Recorder reads durable interaction occurrences.
type Recorder interface {
	InteractionRecord(context.Context, string) (*db.InteractionRecord, error)
}

// SameOccurrence distinguishes a resumed card from a later operation whose runtime reused its ID.
func SameOccurrence(a, b proto.Interaction) bool {
	if a.ID != b.ID || a.MachineID != b.MachineID || a.SessionID != b.SessionID {
		return false
	}
	if a.Detachable || b.Detachable {
		if !a.Detachable || !b.Detachable {
			return false
		}
		af, aerr := commandgate.Fingerprint(a)
		bf, berr := commandgate.Fingerprint(b)
		return aerr == nil && berr == nil && af == bf
	}
	return !a.CreatedAt.IsZero() && a.CreatedAt.Equal(b.CreatedAt)
}

// SameDurableOccurrence is the strict-finalization counterpart. Zero timestamps are equal for legacy tombstones.
func SameDurableOccurrence(a, b proto.Interaction) bool {
	if a.ID != b.ID || a.MachineID != b.MachineID || a.SessionID != b.SessionID {
		return false
	}
	if a.Detachable || b.Detachable {
		if !a.Detachable || !b.Detachable {
			return false
		}
		af, aerr := commandgate.Fingerprint(a)
		bf, berr := commandgate.Fingerprint(b)
		return aerr == nil && berr == nil && af == bf
	}
	return a.CreatedAt.Equal(b.CreatedAt)
}

// RecordedInteraction reads the durable copy of ix only when it is the same occurrence.
func RecordedInteraction(ctx context.Context, recorder Recorder, ix proto.Interaction, timeout time.Duration) (*db.InteractionRecord, error) {
	if recorder == nil || !ix.Detachable && ix.CreatedAt.IsZero() {
		return nil, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rec, err := recorder.InteractionRecord(readCtx, ix.ID)
	if err != nil {
		return nil, err
	}
	if rec != nil && !SameOccurrence(ix, rec.Interaction) {
		return nil, fmt.Errorf("%w: %s", ErrInteractionIDReused, ix.ID)
	}
	return rec, nil
}

// BindInteraction fixes a new question to its agent's current todo, or restores the todo recorded with the same
// occurrence. An unreadable or unknown durable legacy occurrence stays unbound instead of guessing from a later assignment.
func BindInteraction(ctx context.Context, recorder Recorder, ix proto.Interaction, timeout time.Duration,
	active func(context.Context) (wireids.TodoID, error), logf func(string, ...any)) proto.Interaction {
	ix.TodoID = ""
	if ix.Kind != proto.IxQuestion {
		return ix
	}
	if recorder != nil {
		rec, err := RecordedInteraction(ctx, recorder, ix, timeout)
		if err != nil && !errors.Is(err, ErrInteractionIDReused) {
			if logf != nil {
				logf("decisions: card %s: read its original todo binding: %v", ix.ID, err)
			}
			return ix
		}
		if rec != nil {
			ix.TodoID = rec.Interaction.TodoID
			return ix
		}
		if ix.CreatedAt.IsZero() {
			return ix
		}
	}
	if active == nil {
		return ix
	}
	todoID, err := active(ctx)
	if err != nil {
		if logf != nil {
			logf("decisions: card %s: todos not loaded at creation: %v", ix.ID, err)
		}
		return ix
	}
	ix.TodoID = todoID
	return ix
}

// DecisionTodo returns the creation-bound todo for an owner's resolved question answer. Every other outcome and every
// legacy unbound interaction has no decision target.
func DecisionTodo(ix proto.Interaction, r proto.Resolution, status string) (wireids.TodoID, bool) {
	if status != "resolved" || r.Dismiss || ix.Kind != proto.IxQuestion || len(r.Answers) == 0 ||
		r.AnsweredBy != "" || r.Late || ix.TodoID == "" {
		return "", false
	}
	return ix.TodoID, true
}

// OwnerDoneEdit constructs an owner close bound to the run observed before an asynchronous boundary.
func OwnerDoneEdit(reason string, run *db.TodoRun) db.TodoEdit {
	done := true
	return db.TodoEdit{Done: &done, ExpectedRun: run, DoneReason: &reason}
}

// FinishAnswer records an answer, closes its observed round, and only then settles its delivery claim. A refused close
// leaves the claim unsettled so a fresh round can answer again.
func FinishAnswer(record func(), close func() error, settle func()) error {
	record()
	if err := close(); err != nil {
		return err
	}
	settle()
	return nil
}
