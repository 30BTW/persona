package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// acceptanceRecheckStatus is a read projection of the review ledger, not separate state.
type acceptanceRecheckStatus struct {
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
	Queued      bool      `json:"queued"`
}

// deliveryRecheck belongs to the accepted review in the existing durable ledger.
// A subsequent accepted review supersedes it; ordinary reads never create a request.
type deliveryRecheck struct {
	Key      string          `json:"key"`
	At       time.Time       `json:"at"`
	Reason   string          `json:"reason"`
	Delivery *reviewDelivery `json:"delivery"`
	QueuedAt *time.Time      `json:"queued_at,omitempty"`
}

func ownerDeliveryReview(v *Supervision) *TaskReview {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if v.Reviews[i].Verdict == reviewAccepted {
			if v.Reviews[i].UserCheck {
				return &v.Reviews[i]
			}
			return nil
		}
	}
	return nil
}

func pendingDeliveryRecheck(v *Supervision) *deliveryRecheck {
	if r := ownerDeliveryReview(v); r != nil {
		return r.DeliveryRecheck
	}
	return nil
}

func deliveryRecheckKey(at time.Time, delivery *reviewDelivery) string {
	raw, _ := json.Marshal(struct {
		At       time.Time
		Delivery *reviewDelivery
	}{at.UTC(), delivery})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func deliveryChangeReason(before, after *reviewDelivery) string {
	if before == nil || before.Stage == nil {
		return "delivery"
	}
	if (before.RepoRevision == nil) != (after.RepoRevision == nil) || before.RepoRevision != nil && *before.RepoRevision != *after.RepoRevision {
		return "repository"
	}
	if before.Stage.PR != after.Stage.PR || !slices.Equal(before.Stage.PRs, after.Stage.PRs) {
		return "links"
	}
	if before.CompletionMode != after.CompletionMode || !taskapp.DeliveryGateCovers(before.Gate, after.Gate) {
		return "completion"
	}
	return ""
}

func (s *Service) currentRecheckDelivery(ctx context.Context, t Todo) (*reviewDelivery, error) {
	brief, _ := s.committedBriefOfTodo(t.ID)
	_, _, _, revision, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL)
	if err != nil {
		return nil, err
	}
	return s.deliveryProof(ctx, t, brief.CompletionModeNow, revision)
}

func (s *Service) checkLocalDelivery(ctx context.Context, id string, proof *reviewDelivery) error {
	if s.todoDB() != nil {
		return nil
	}
	t, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	if deliveryChangeReason(proof, current) != "" {
		return db.ErrTodoDeliveryChanged
	}
	return nil
}

func (s *Service) requestAcceptanceRecheck(ctx context.Context, id string) error {
	t, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	review := ownerDeliveryReview(t.Supervision)
	if review == nil || t.DoneAt != nil {
		return nil
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	at := review.At
	key := deliveryRecheckKey(at, current)
	proofGuard := current.guard(db.TodoReviewGuard{})
	_, _, err = s.updateSupervisionGuarded(ctx, id, func(cur Todo) bool {
		r := ownerDeliveryReview(cur.Supervision)
		return cur.DoneAt == nil && r != nil && r.At.Equal(at)
	}, func(v *Supervision) bool {
		r := ownerDeliveryReview(v)
		if r.DeliveryRecheck != nil && r.DeliveryRecheck.Key == key {
			return false
		}
		r.DeliveryRecheck = &deliveryRecheck{Key: key, At: time.Now().UTC(), Reason: deliveryChangeReason(r.VerifiedDelivery, current), Delivery: current}
		return true
	}, db.TodoSupervisionGuard{Delivery: &proofGuard})
	if err != nil {
		return err
	}
	return s.enqueueAcceptanceRecheck(ctx, id)
}

const sigAcceptanceRecheck = "acceptance_recheck"

func (s *Service) enqueueAcceptanceRecheck(ctx context.Context, id string) error {
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil {
		return nil
	}
	pending := pendingDeliveryRecheck(t.Supervision)
	if pending == nil || t.Supervision.Supervisor == "" {
		return nil
	}
	if !s.signalReplacing(nil, superviseSignal{Todo: id, Kind: sigAcceptanceRecheck, Key: pending.Key, At: pending.At, To: t.Supervision.Supervisor}) {
		return nil
	}
	key := pending.Key
	_, _, err := s.updateSupervisionGuarded(ctx, id, func(cur Todo) bool {
		p := pendingDeliveryRecheck(cur.Supervision)
		return cur.DoneAt == nil && p != nil && p.Key == key
	}, func(v *Supervision) bool {
		r := ownerDeliveryReview(v)
		if r.DeliveryRecheck.QueuedAt != nil {
			return false
		}
		next := *r.DeliveryRecheck
		at := time.Now().UTC()
		next.QueuedAt = &at
		r.DeliveryRecheck = &next
		return true
	})
	return err
}

// A ledger write can precede its outbox write across a crash or a temporary refusal.
// Reconciliation resumes that request; the existing durable signal fingerprint prevents a second delivery.
func (s *Service) sweepAcceptanceRechecks(ctx context.Context) {
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil && pendingDeliveryRecheck(t.Supervision) != nil }) {
		if err := s.requestAcceptanceRecheck(ctx, t.ID); err != nil {
			s.logf("task %s: retry acceptance recheck: %v", t.ID, err)
		}
	}
}

func (s *Service) acceptanceRecheckDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil {
		return prompts.SuperviseEntry{}, false
	}
	p := pendingDeliveryRecheck(t.Supervision)
	if p == nil || p.Key != g.Key {
		return prompts.SuperviseEntry{}, false
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: sigReview, Link: todoLink(web, t.ID), DoneWhen: t.Supervision.DoneWhen,
		Detail: prompts.RenderAcceptanceRecheck(prompts.AcceptanceRecheck{Language: answerLanguage(string(s.botLang(ctx))), TodoID: t.ID, Key: p.Key, Reason: p.Reason})}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true
}

func (s *Service) confirmAcceptanceRecheck(ctx context.Context, t Todo, key string) error {
	p := pendingDeliveryRecheck(t.Supervision)
	stale := errors.New(i18n.T(s.lang(ctx), "assistant-reports.acceptance_recheck_stale", nil))
	if p == nil || key == "" || key != p.Key {
		return stale
	}
	current, err := s.currentRecheckDelivery(ctx, t)
	if err != nil {
		return err
	}
	review := ownerDeliveryReview(t.Supervision)
	if deliveryRecheckKey(review.At, current) != p.Key {
		if err := s.requestAcceptanceRecheck(ctx, t.ID); err != nil {
			return err
		}
		return stale
	}
	return nil
}
