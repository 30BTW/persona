package assistant

import (
	"context"
	"sort"
	"strings"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/wakemarks"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Deterministic parent to-do closeout wake (#13100).
// When every real part_of child of an open parent to-do (with no active Agent) reaches a terminal state (done,
// cancelled, or start_failed), emit one durable, idempotent parent_closeout wake to the parent's owning conversation
// (Main chat or Leader, never the background supervisor), reporting each child's actual outcome. Plain personal to-dos
// are never silently auto-completed.

type concernClosedChildren struct {
	Key      string                        `json:"key"`
	Children []prompts.ParentCloseoutChild `json:"children"`
}

func isOutsideDecisionTodo(id string) bool { return strings.HasPrefix(id, "todo_od_") }

// isPlainPersonalTodo reports whether t has no owning conversation, plan, or supervision ledger (made by hand).
func isPlainPersonalTodo(t Todo) bool {
	return strings.TrimSpace(t.Origin) == "" && strings.TrimSpace(t.PlanID) == "" && t.Supervision == nil
}

func parentCloseoutKey(parent Todo, children []Todo) string {
	return taskapp.ParentCloseoutKey(parent.ReopenedAt, len(children), func(i int) (string, bool, bool, *time.Time) {
		c := children[i]
		return c.ID, c.Cancelled(), c.StartError != "" && !c.FollowUpStartFailed(), c.ReopenedAt
	})
}

// childDeliveryPRs returns the deduplicated merged/delivery PR URLs for a child to-do.
func (s *Service) childDeliveryPRs(ctx context.Context, child Todo) ([]string, error) {
	delivery, err := s.todoDeliveryPRs(ctx, child)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, u := range append(s.observedMergedPRs(ctx, child, delivery), delivery...) {
		u = strings.TrimSpace(u)
		if k := taskapp.NormalizePRURL(u); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, u)
		}
	}
	return out, nil
}

func parentCloseoutChildOutcome(c Todo) (string, string) {
	cancelNote := ""
	if c.Supervision != nil {
		for i := len(c.Supervision.Reviews) - 1; i >= 0; i-- {
			if r := c.Supervision.Reviews[i]; r.Verdict == todobook.ReviewCancelled && strings.TrimSpace(r.Note) != "" {
				cancelNote = r.Note
				break
			}
		}
	}
	startErr := c.StartError
	if c.FollowUpStartFailed() {
		startErr = ""
	}
	return taskapp.ParentCloseoutChildOutcome(c.Cancelled(), c.CancelledReason, c.DoneReason, cancelNote, startErr,
		prompts.ParentCloseoutOutcomeCancelled, prompts.ParentCloseoutOutcomeStartFailed, prompts.ParentCloseoutOutcomeDone)
}

func (s *Service) checkParentCloseoutReady(ctx context.Context, parent Todo) ([]Todo, []prompts.ParentCloseoutChild, bool, error) {
	openParent := parent.DoneAt == nil && !parent.Cancelled() && parent.StartError == "" &&
		!isAskTodo(parent.ID) && !isOutsideDecisionTodo(parent.ID) && !todobook.TodoHasActiveAgent(parent)
	children := s.realPartOfChildren(parent)
	if !taskapp.ParentCloseoutReady(openParent, len(children), func(i int) bool {
		c := children[i]
		return c.DoneAt == nil && !c.Cancelled() && c.StartError == "" || c.FollowUpStartFailed()
	}) {
		return nil, nil, false, nil
	}
	out := make([]prompts.ParentCloseoutChild, 0, len(children))
	for _, c := range children {
		prs, err := s.childDeliveryPRs(ctx, c)
		if err != nil {
			return nil, nil, false, err
		}
		outcome, summary := parentCloseoutChildOutcome(c)
		out = append(out, prompts.ParentCloseoutChild{
			ID: c.ID, Title: c.Title, PRs: prs, Outcome: outcome, Summary: summary,
		})
	}
	return children, out, true, nil
}

// realPartOfChildren returns parent's real children, excluding synthetic ask and outside-decision rows.
func (s *Service) realPartOfChildren(parent Todo) []Todo {
	s.todos.mu.RLock()
	var children []Todo
	for _, t := range s.todos.todos {
		if t.PartOf != parent.ID || t.ID == parent.ID || isAskTodo(t.ID) || isOutsideDecisionTodo(t.ID) {
			continue
		}
		children = append(children, copyTodoLocked(t))
	}
	s.todos.mu.RUnlock()
	sort.Slice(children, func(i, j int) bool {
		if !children[i].CreatedAt.Equal(children[j].CreatedAt) {
			return children[i].CreatedAt.Before(children[j].CreatedAt)
		}
		return children[i].ID < children[j].ID
	})
	return children
}

func (s *Service) parentCloseoutSupervisor(ctx context.Context, cfg Settings, parent Todo, children []Todo) string {
	isLive := func(id string) bool {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || s.isLeaderRef(id) {
			return false
		}
		if s.supervisionRoleOf(ctx, id).IsLeader() {
			return true
		}
		if m := s.directionMachine(ctx, cfg, id); m != "" {
			if c, ok := s.session(ctx, m, id); ok && c.Assistant {
				return true
			}
		}
		return false
	}
	return taskapp.ResolveParentCloseoutSupervisor(parent.IsConcern(), cfg.Main, supervisorOf(parent), parent.Origin, s.isLeaderRef, isLive, func() string {
		return taskapp.SharedChildLeader(len(children), func(i int) (string, string) {
			c, sup, orig := children[i], "", ""
			if s.supervisionRoleOf(ctx, supervisorOf(c)).IsLeader() {
				sup = supervisorOf(c)
			}
			if s.supervisionRoleOf(ctx, c.Origin).IsLeader() {
				orig = c.Origin
			}
			return sup, orig
		})
	})
}

// pendingConcernCloseout reports whether a pending signal carries the evidence being queued.
func (s *Service) pendingConcernCloseout(todoID string, covers func(superviseSignal) bool) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range b.pending {
		if g.Todo == todoID && covers(g) {
			return true
		}
	}
	return false
}

// parentCloseoutTold persists idempotent wake markers for delivered or durably queued sigParentCloseout signals.
func (s *Service) parentCloseoutTold(ctx context.Context, list []superviseSignal) {
	var wakes []wakemarks.Delivered
	for _, g := range legacyTodoSignals(list) {
		if g.Kind == sigParentCloseout && g.Todo != "" && g.Key != "" {
			wakes = append(wakes, wakemarks.NewDelivered(g.Todo, g.Key, g.To))
		}
	}
	s.todos.markers.RememberParents(ctx, wakes)
}

// clearSentParentCloseout removes in-memory sent markers for sigParentCloseout signals dropped before delivery.
func (s *Service) clearSentParentCloseout(list []superviseSignal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.Kind == sigParentCloseout && b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
	}
}

// resetParentCloseoutWake clears pending/sent in-memory parent_closeout signals, durable markers, and
// task-bound supervision dedup fingerprints when todoID (or a part_of child of a parent) is reopened.
func (s *Service) resetParentCloseoutWake(ctx context.Context, todoID string) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return
	}
	ids := []string{todoID}
	if t, ok := s.todoNow(todoID); ok && strings.TrimSpace(t.PartOf) != "" && t.PartOf != todoID {
		ids = append(ids, strings.TrimSpace(t.PartOf))
	}
	b := &s.supervise
	b.mu.Lock()
	for _, id := range ids {
		sigID := superviseSignal{Todo: id, Kind: sigParentCloseout}.id()
		delete(b.pending, sigID)
		delete(b.sent, sigID)
	}
	b.mu.Unlock()

	s.todos.markers.ResetParents(ctx, todoID, ids)

	for _, id := range ids {
		s.clearParentCloseoutDedup(ctx, id)
	}
}

// maybeEmitParentCloseout evaluates parent and, if all part_of children are terminal and not already woken for this
// child-outcome set, queues one sigParentCloseout supervision signal for its owning conversation.
func (s *Service) maybeEmitParentCloseout(ctx context.Context, parent Todo) {
	children, _, ready, err := s.checkParentCloseoutReady(ctx, parent)
	if err != nil || !ready {
		return
	}
	key := parentCloseoutKey(parent, children)
	if recorded, err := s.todos.markers.ParentRecorded(ctx, parent.ID, key); err != nil || recorded {
		if err != nil {
			s.logf("parent_closeout: check wake marker for %s: %v", parent.ID, err)
		}
		return
	}
	cfg := s.settings(ctx)
	g := superviseSignal{Todo: parent.ID, Kind: sigParentCloseout, Key: key, To: s.parentCloseoutSupervisor(ctx, cfg, parent, children)}
	if parent.IsConcern() {
		g.GenerationKey = concernGeneration(parent)
		if delivery, err := s.todoDeliveryPRs(ctx, parent); err == nil {
			for _, u := range delivery {
				if facts, ok := todobook.TodoObservedPRState(parent, u); ok && strings.EqualFold(facts.State, "merged") {
					g.MergedPRs = append(g.MergedPRs, u)
				}
			}
		}
	}
	if err := s.enqueueTodoWake(ctx, g); err != nil {
		s.logf("parent_closeout: queue wake for %s: %v", parent.ID, err)
	}
}

// evaluateParentCloseoutForChild checks the part_of parent of terminal childID.
func (s *Service) evaluateParentCloseoutForChild(ctx context.Context, childID string) {
	childID = strings.TrimSpace(childID)
	if childID == "" || isAskTodo(childID) || isOutsideDecisionTodo(childID) {
		return
	}
	// The same terminal transition may be the covering task of a covered-by relation (#31238): emit its look-back.
	s.evaluateCoveredByForTarget(ctx, childID)
	child, ok := s.todoNow(childID)
	if !ok || strings.TrimSpace(child.PartOf) == "" || child.PartOf == child.ID {
		return
	}
	if parent, ok := s.todoNow(child.PartOf); ok {
		s.maybeEmitParentCloseout(ctx, parent)
	}
}

// sweepParentCloseout reconciles open parent to-dos on startup / supervision sweeps so wakes lost before delivery
// are recovered while already-delivered wakes stay suppressed by their persisted markers.
func (s *Service) sweepParentCloseout(ctx context.Context) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.todos.markers.PruneParents(ctx, s.todos.closedWakeIDs)
	s.todos.mu.RLock()
	parentIDs := map[string]bool{}
	for _, t := range s.todos.todos {
		if t.PartOf != "" && t.PartOf != t.ID && !isAskTodo(t.ID) && !isOutsideDecisionTodo(t.ID) {
			parentIDs[t.PartOf] = true
		}
	}
	var parents []Todo
	for id := range parentIDs {
		if p := s.todos.todos[id]; p != nil && p.DoneAt == nil {
			parents = append(parents, copyTodoLocked(p))
		}
	}
	s.todos.mu.RUnlock()
	sort.Slice(parents, func(i, j int) bool { return parents[i].ID < parents[j].ID })
	for _, p := range parents {
		s.maybeEmitParentCloseout(ctx, p)
	}
}

// parentCloseoutDigestEntry builds and revalidates a sigParentCloseout supervision entry at delivery time.
func (s *Service) parentCloseoutDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil || len(g.MergedPRs) > 0 && !t.IsConcern() {
		return prompts.SuperviseEntry{}, false, false
	}
	children, promptChildren, ready, err := s.checkParentCloseoutReady(ctx, t)
	if err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	if !ready || parentCloseoutKey(t, children) != g.Key {
		return prompts.SuperviseEntry{}, false, false
	}
	var doneWhen []string
	if t.Supervision != nil {
		doneWhen = t.Supervision.DoneWhen
	}
	lang := answerLanguage(string(s.botLang(ctx)))
	if g.To == "" && t.Supervision != nil && s.isLeaderRef(t.Supervision.Supervisor) {
		lang = "English"
	}
	e := prompts.SuperviseEntry{
		ID: t.ID, Title: t.Title, Kind: sigParentCloseout, DoneWhen: doneWhen,
		Link: todoLink(web, t.ID), Quiet: t.Quiet,
		ParentCloseout: prompts.RenderParentCloseoutWake(prompts.ParentCloseoutWake{
			Language: lang, Personal: isPlainPersonalTodo(t), Concern: t.IsConcern(),
			Children: promptChildren, MergedPRs: g.MergedPRs, Notes: clip(strings.TrimSpace(t.Notes), 1000),
		}),
	}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}
