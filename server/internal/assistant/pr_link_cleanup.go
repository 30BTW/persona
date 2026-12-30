package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
)

// prLinkRoles indexes normalized PR roles by their normalized URL. Historical empty roles remain delivery.
func prLinkRoles(rows []repository.TaskRepository) map[string]string {
	out := map[string]string{}
	for _, row := range rows {
		for _, link := range row.Links {
			if link.Kind != "pull_request" {
				continue
			}
			if key := taskapp.NormalizePRURL(link.CanonicalURL); key != "" {
				role, _ := repository.NormalizeLinkRole(link.Role)
				out[key] = role
			}
		}
	}
	return out
}

// prLinkEditInput keeps the repository scope of kind/number inputs, which have no canonical URL of their own.
type prLinkEditInput struct {
	repoID string
	link   repository.LinkInput
}

func prLinkEditInputs(repoID string, links []repository.LinkInput) []prLinkEditInput {
	out := make([]prLinkEditInput, 0, len(links))
	for _, link := range links {
		out = append(out, prLinkEditInput{repoID: repoID, link: link})
	}
	return out
}

// prLinkEditDelta compares the saved set before legacy import with the committed set. Explicit reference inputs are
// included even when they are new: they override an older stage mirror. An unbound legacy PR imported during the edit
// is deliberately absent from this delta and must remain untouched.
func prLinkEditDelta(before, after repository.TaskSet, explicit []prLinkEditInput) (removed, lostDelivery map[string]bool) {
	removed, lostDelivery = map[string]bool{}, map[string]bool{}
	oldRoles, newRoles := prLinkRoles(before.Repositories), prLinkRoles(after.Repositories)
	for key, oldRole := range oldRoles {
		newRole, saved := newRoles[key]
		if !saved || oldRole == repository.LinkRoleDelivery && newRole != repository.LinkRoleDelivery {
			removed[key] = true
		}
		if oldRole == repository.LinkRoleDelivery && (!saved || newRole != repository.LinkRoleDelivery) {
			lostDelivery[key] = true
		}
	}
	markReference := func(link repository.TaskLink) {
		role, _ := repository.NormalizeLinkRole(link.Role)
		if link.Kind != "pull_request" || role != repository.LinkRoleReference {
			return
		}
		if key := taskapp.NormalizePRURL(link.CanonicalURL); key != "" {
			removed[key], lostDelivery[key] = true, true
		}
	}
	for _, edit := range explicit {
		in := edit.link
		if in.Role != repository.LinkRoleReference {
			continue
		}
		if in.URL != "" || in.Resolved != nil {
			_, link, err := repository.ParseTaskLinkInput(in)
			if err == nil {
				markReference(link)
				continue
			}
		}
		// Built-in set APIs also accept kind/number, which ParseTaskLinkInput deliberately rejects. The committed set
		// supplies the canonical URL; repository scope prevents equal numbers in different repositories from colliding.
		if in.Kind != "pull_request" || in.Number == "" {
			continue
		}
		for _, row := range after.Repositories {
			if edit.repoID != "" && row.RepoID != edit.repoID {
				continue
			}
			for _, link := range row.Links {
				if link.Kind == in.Kind && link.Number == in.Number {
					markReference(link)
				}
			}
		}
	}
	return removed, lostDelivery
}

// reconcilePRLinkEdit applies the non-transactional follow-up to a committed association edit. The association itself
// stays committed if a later step fails; polling and readiness reuse the same exclusions and retry the cleanup later.
func (s *Service) reconcilePRLinkEdit(ctx context.Context, id string, before, after repository.TaskSet, explicit []prLinkEditInput) {
	removed, lostDelivery := prLinkEditDelta(before, after, explicit)
	if len(removed) == 0 && len(lostDelivery) == 0 {
		return
	}
	err := errors.Join(
		s.pruneTaskStagePRs(ctx, id, removed),
		s.deleteExcludedPRFollowups(ctx, id, removed),
		s.reopenStaleTodoDoneDependents(ctx, id, lostDelivery),
	)
	if err != nil {
		s.logf("task %s: repository-link follow-up cleanup needs retry: %v", id, err)
	}
}

// pruneTaskStagePRs removes only the explicitly removed or demoted PR mirrors (stages.Book.PrunePRs).
func (s *Service) pruneTaskStagePRs(ctx context.Context, id string, excluded map[string]bool) error {
	if len(excluded) == 0 {
		return nil
	}
	return s.stages().PrunePRs(ctx, id, excluded, func(st stages.TodoStage) { s.showChangedPRs(ctx, id, st) })
}

func (s *Service) deleteExcludedPRFollowups(ctx context.Context, id string, excluded map[string]bool) error {
	if len(excluded) == 0 {
		return nil
	}
	st := s.prFollowupDB()
	if st == nil {
		return nil
	}
	subs, err := st.ListPRFollowups(ctx)
	if err != nil {
		return err
	}
	var failures error
	for _, sub := range subs {
		if sub.TodoID == id && excluded[taskapp.NormalizePRURL(sub.PRURL)] {
			if err := st.DeletePRFollowup(ctx, sub.ID); err != nil {
				failures = errors.Join(failures, err)
			}
		}
	}
	return failures
}

// todoBlockerResetStore is the narrow production seam for reopening stale satisfied dependency rounds. The DB applies
// its own lifecycle predicates again; the returned IDs are the only rows whose wake markers may be reset.
type todoBlockerResetStore interface {
	todoBlockerStore
	TodoBlockerDependents(context.Context, string) ([]string, error)
	ReopenSatisfiedTodoDoneDependents(context.Context, string, []string, time.Time) ([]string, error)
}

func (s *Service) reopenStaleTodoDoneDependents(ctx context.Context, prerequisiteID string, lostDelivery map[string]bool) error {
	if len(lostDelivery) == 0 {
		return nil
	}
	prerequisite, ok := s.todoNow(prerequisiteID)
	if !ok || prerequisite.DoneAt != nil {
		return nil
	}
	merged, err := s.todoPrerequisiteMergedPRs(ctx, prerequisite)
	if err != nil || len(merged) > 0 {
		return err
	}
	st, ok := s.store().(todoBlockerResetStore)
	if !ok {
		return nil
	}
	dependents, err := st.TodoBlockerDependents(ctx, prerequisiteID)
	if err != nil {
		return err
	}
	var candidates []string
	for _, id := range dependents {
		candidate, ok := s.todoNow(id)
		if !ok || candidate.DoneAt != nil || candidate.Cancelled() || todobook.TodoHasActiveAgent(candidate) {
			continue
		}
		rows, err := st.ListTodoBlockersByTodo(ctx, id)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(rows, func(row db.TodoBlockerRow) bool {
			return row.Kind == topology.TodoDone && row.LegacyAfter && row.TargetRef == prerequisiteID && row.State == db.TodoBlockerStateSatisfied
		}) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	reopened, err := st.ReopenSatisfiedTodoDoneDependents(ctx, prerequisiteID, candidates, time.Now().UTC())
	if err != nil {
		return err
	}
	for _, id := range reopened {
		s.resetTodoReadyWake(ctx, id)
	}
	return nil
}
