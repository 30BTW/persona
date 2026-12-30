package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// inboxTaskLinkResult keeps operational outcomes distinct from a model that found no matching task.
type inboxTaskLinkResult struct {
	Status string           `json:"status"`
	Method string           `json:"method,omitempty"`
	Item   record.InboxItem `json:"item"`
}

func (s *Service) inboxTaskLinkRoutes() {
	s.handle("POST /api/v1/inbox/{id}/task-link/recheck", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		out, code, err := s.recheckInboxTask(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, code, err)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		apierr.WriteJSON(w, out)
	})
}

func (s *Service) recheckInboxTask(ctx context.Context, id string) (inboxTaskLinkResult, int, error) {
	r, err := s.inboxLinks().Recheck(id)
	if err != nil {
		return inboxTaskLinkResult{}, http.StatusNotFound, err
	}
	out := inboxTaskLinkResult{Item: r.Listed(), Status: r.Status()}
	// ended is where the item stops the recheck: it moved on, or has a task meanwhile.
	ended := func(r inboxlink.Recheck) (inboxTaskLinkResult, int, error) {
		out.Status, out.Item = r.Status(), r.Listed()
		if r.Status() == inboxlink.RecheckChanged {
			return out, http.StatusConflict, nil
		}
		return out, http.StatusOK, nil
	}
	switch out.Status {
	case inboxlink.RecheckClosed:
		return out, http.StatusConflict, nil
	case inboxlink.RecheckExcluded:
		out.Method = "policy"
		return out, http.StatusOK, nil
	case inboxlink.RecheckCleared:
		out.Method = "policy"
		if s.inbox.SaveWrites(ctx, []*ledger.Write{r.Write()}, "its excluded task link")[id] {
			out.Status = inboxlink.RecheckExcluded
			return out, http.StatusServiceUnavailable, ledger.ErrNotPersisted
		}
		return ended(s.inboxLinks().Relisted(r))
	case inboxlink.RecheckExisting:
		return out, http.StatusOK, nil
	}
	snapshot := r.Snap()
	allowed, visibilityErr := s.inboxItemModelAllowed(ctx, id)
	if visibilityErr != nil {
		return out, http.StatusServiceUnavailable, visibilityErr
	}
	if !allowed {
		out.Status, out.Method, out.Item = inboxlink.RecheckExcluded, "visibility", s.inboxLinks().Relisted(r).Listed()
		return out, http.StatusOK, nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return out, http.StatusServiceUnavailable, err
	}
	chosen, conf, srcKind := s.matchInboxTaskURL(ctx, snapshot), "", links.SourceKindURL()
	out.Method = "url"
	if chosen == "" {
		if !s.inboxConfig(ctx).Agent.Enabled {
			out.Status = "disabled"
			return out, http.StatusConflict, nil
		}
		tasks := s.activeTasks(ctx)
		out.Status, out.Method = "unmatched", ""
		if len(tasks) == 0 {
			return out, http.StatusOK, nil
		}
		var err error
		chosen, conf, _, err = s.judgeInboxAssociation(ctx, ledger.Ref{}, snapshot, tasks, false, "link_manual")
		if err != nil {
			return out, http.StatusBadGateway, err
		}
		out.Method, srcKind = "judge", links.SourceKindJudge()
		if chosen == "" {
			return out, http.StatusOK, nil
		}
	}
	if t, ok := s.todoNow(chosen); !ok || t.DoneAt != nil || t.Cancelled() {
		out.Status = "task_closed"
		return out, http.StatusConflict, nil
	}
	if r = s.inboxLinks().Resume(r); r.Status() != "" {
		return ended(r)
	}
	src, title, rawURL, prov := inboxlink.RefOf(snapshot).Parts()
	_, blocked, preserved, persistErr := taskapp.PersistGovernedInboxLink(ctx, s.store(), chosen, snapshot.ID, src, title, rawURL, prov,
		srcKind, links.AuthorityAutomatic(), linksadapt.ConfidenceFromRaw(conf), time.Now().UTC())
	if persistErr != nil {
		return out, http.StatusServiceUnavailable, ledger.ErrNotPersisted
	}
	if blocked {
		out.Status = "rejected"
		return out, http.StatusOK, nil
	}
	r, told := s.inboxLinks().Settle(r, chosen, srcKind != links.SourceKindJudge() || preserved)
	if r.Status() != inboxlink.RecheckLinked {
		if len(told) > 0 {
			s.inboxChanged(ctx, told)
		}
		return ended(r)
	}
	if s.inbox.SaveWrites(ctx, []*ledger.Write{r.Write()}, "its task link recheck")[id] {
		return out, http.StatusServiceUnavailable, ledger.ErrNotPersisted
	}
	ref := r.Ref()
	now := s.inbox.CopyOf(ref)
	out.Status, out.Item = r.Status(), now.Listed()
	if card := messageCardOf(&now); card != nil {
		s.messageCard(ctx, id, *card)
	}
	s.superviseInbox(ctx, []ledger.Ref{ref}, map[ledger.Ref]bool{ref: true})
	return out, http.StatusOK, nil
}
