package assistant

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// Deterministic todo.after dependency auto-advance (#12606).
//
// When a prerequisite to-do completes (todo_complete / task_review accepted / autoDoneTodo) or its bound delivery PRs
// transition to MERGED (applyPRStatus), the hub deterministically checks open, unstarted dependent to-dos whose after
// list names that prerequisite. When every prerequisite in a dependent's after list is satisfied, the hub emits one
// durable, idempotent todo_ready supervision signal to the dependent's owning supervisor conversation (Main chat or
// Leader). It never auto-starts unapproved work silently.

const todoReadyWakesKey = "assistant.todo_ready_wakes"

func (s *Service) observeWorkspaceMerge(ctx context.Context, todo string, status TodoPRStatus) {
	proof := status.mergeProof
	if status.State != "merged" || proof == nil || (status.URL != proof.PRURL && !(ciPRURL.MatchString(status.URL) && normalizePRKey(status.URL) == proof.PRURL)) {
		return
	}
	if st, ok := s.store().(interface {
		SaveWorkspaceDeliveryMerge(context.Context, string, string, taskworkspace.MergeProof) (bool, error)
	}); ok {
		changed, err := st.SaveWorkspaceDeliveryMerge(ctx, s.managerIdentity(), todo, *proof)
		if err != nil {
			s.logf("task %s: save workspace merge evidence: %v", todo, err)
		} else if changed {
			s.todos.reclaimWake.Notify()
		}
	}
}

// todoReadyWakeMarker records that dependent to-do TodoID was already woken for canonical prerequisite set Key.
type todoReadyWakeMarker struct {
	Key    string    `json:"key"`
	Target string    `json:"target,omitempty"`
	At     time.Time `json:"at"`
}

// todoHasActiveAgent reports whether any Agent is currently active on to-do t.
func todoHasActiveAgent(t Todo) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.active() })
}

// normalizePRKey returns a canonical comparison key for a PR URL across stage records and repository bindings.
func normalizePRKey(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if ciPRURL.MatchString(u) {
		return triageNormalizePRURL(u)
	}
	return strings.ToLower(strings.TrimRight(u, "/"))
}

func nonDeliveryPRKeys(rows []repository.TaskRepository) map[string]bool {
	keys := map[string]bool{}
	for _, row := range rows {
		for _, link := range row.Links {
			if role, _ := repository.NormalizeLinkRole(link.Role); link.Kind == "pull_request" && role != repository.LinkRoleDelivery {
				keys[normalizePRKey(link.CanonicalURL)] = true
			}
		}
	}
	return keys
}

// prExclusions combines explicit non-delivery roles with removal receipts. Receipts and saved URLs use the same
// normalized comparison so case and trailing slashes cannot turn a retained delivery into a removal. A previously seen
// URL that is no longer saved must not re-enter through the legacy stage fallback.
func (s *Service) prExclusions(ctx context.Context, todoID string, bound []repository.TaskRepository) (map[string]bool, error) {
	excluded := nonDeliveryPRKeys(bound)
	st, ok := s.store().(todoRepositoryLinkReceiptStore)
	if !ok {
		return excluded, nil
	}
	seen, err := st.TodoRepositoryLinkReceipts(ctx, todoID)
	if errors.Is(err, db.ErrTodoNotFound) {
		return excluded, nil
	}
	if err != nil {
		return nil, err
	}
	saved := map[string]bool{}
	for _, row := range bound {
		for _, link := range row.Links {
			if key := normalizePRKey(link.CanonicalURL); key != "" {
				saved[key] = true
			}
		}
	}
	for _, raw := range seen {
		if key := normalizePRKey(raw); key != "" && !saved[key] {
			excluded[key] = true
		}
	}
	return excluded, nil
}

// todoRepositoryBindings treats absent bindings as legacy data. Other errors must not become delivery evidence.
func (s *Service) todoRepositoryBindings(ctx context.Context, todoID string) ([]repository.TaskRepository, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil
	}
	set, err := st.TodoRepositories(ctx, todoID)
	var problem repository.Problem
	if errors.Is(err, db.ErrTodoNotFound) || errors.As(err, &problem) && problem == "not_found" {
		return nil, nil
	}
	return set.Repositories, err
}

// todoDeliveryPRs returns the deduplicated set of bound and legacy delivery PR URLs using local state only.
func (s *Service) todoDeliveryPRs(ctx context.Context, t Todo) ([]string, error) {
	bound, err := s.todoRepositoryBindings(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	excluded, err := s.prExclusions(ctx, t.ID, bound)
	if err != nil {
		return nil, err
	}
	return deliveryPRURLsExcept(t, bound, excluded), nil
}

func deliveryPRURLs(t Todo, bound []repository.TaskRepository) []string {
	return deliveryPRURLsExcept(t, bound, nonDeliveryPRKeys(bound))
}

func deliveryPRURLsExcept(t Todo, bound []repository.TaskRepository, excluded map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		key := normalizePRKey(u)
		if key == "" || excluded[key] || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, u)
	}
	for _, row := range bound {
		for _, link := range row.Links {
			if link.Kind == "pull_request" {
				add(link.CanonicalURL)
			}
		}
	}
	for _, u := range append([]string{t.PRURL}, t.PRs...) {
		u = strings.TrimSpace(u)
		if ciPRURL.MatchString(u) || otherReviewLink(u) {
			add(u)
		}
	}
	return out
}

// todoPrerequisiteMergedPRs uses the same repository membership and PR observations as repo_gate.
// Tasks predating repository bindings fall back to their legacy delivery PRs.
func (s *Service) todoPrerequisiteMergedPRs(ctx context.Context, t Todo, v2 bool) ([]string, error) {
	bound, err := s.todoRepositoryBindings(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	excluded, err := s.prExclusions(ctx, t.ID, bound)
	if err != nil {
		return nil, err
	}
	return prerequisiteMergedPRsExcept(t, bound, v2, excluded), nil
}

func prerequisiteMergedPRs(t Todo, bound []repository.TaskRepository, v2 bool) []string {
	return prerequisiteMergedPRsExcept(t, bound, v2, nonDeliveryPRKeys(bound))
}

func prerequisiteMergedPRsExcept(t Todo, bound []repository.TaskRepository, v2 bool, excluded map[string]bool) []string {
	if v2 && len(bound) > 0 {
		_, merged := assessRepoDelivery(buildRepoGateInputs(t, bound))
		return merged
	}
	delivery := deliveryPRURLsExcept(t, bound, excluded)
	for _, u := range delivery {
		f, ok := todoObservedPRState(t, u)
		if !ok || !strings.EqualFold(f.State, "merged") {
			return nil
		}
	}
	return delivery
}

// todoObservedPRState finds the latest observed PR status for url on to-do t, matching exact or normalized URLs.
func todoObservedPRState(t Todo, url string) (TodoPRStatus, bool) {
	if f := prFacts(t, url); f != nil {
		return *f, true
	}
	want := normalizePRKey(url)
	if want == "" {
		return TodoPRStatus{}, false
	}
	if t.PRStatus != nil && normalizePRKey(t.PRStatus.URL) == want {
		return *t.PRStatus, true
	}
	for _, f := range t.OtherPRs {
		if normalizePRKey(f.URL) == want {
			return f, true
		}
	}
	return TodoPRStatus{}, false
}

// todoObservedMergedPRs collects historical delivery evidence for display after a prerequisite is otherwise satisfied.
func todoObservedMergedPRs(t Todo, delivery []string, excluded map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(u string) {
		key := normalizePRKey(u)
		if key == "" || excluded[key] || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, u)
	}

	for _, u := range delivery {
		if f, ok := todoObservedPRState(t, u); ok && strings.EqualFold(f.State, "merged") {
			add(u)
		}
	}
	if t.PRStatus != nil && strings.EqualFold(t.PRStatus.State, "merged") {
		add(t.PRStatus.URL)
	}
	for _, f := range t.OtherPRs {
		if strings.EqualFold(f.State, "merged") {
			add(f.URL)
		}
	}
	return out
}

func (s *Service) observedMergedPRs(ctx context.Context, t Todo, delivery []string) []string {
	excluded, err := s.stagePRExclusions(ctx, t.ID)
	if err != nil {
		return nil // unavailable role evidence must not turn historical references into delivery display
	}
	return todoObservedMergedPRs(t, delivery, excluded)
}

// prerequisiteSatisfied checks completion or genuine delivery for legacy after edges and acceptance-gated requests.
func (s *Service) prerequisiteSatisfied(ctx context.Context, dep Todo, requireAccepted, v2 bool) (prompts.SupervisePrerequisite, bool, error) {
	if dep.Cancelled() || dep.StartError != "" || requireAccepted && !todoPrerequisiteAccepted(dep) {
		return prompts.SupervisePrerequisite{}, false, nil
	}
	p := prompts.SupervisePrerequisite{ID: dep.ID, Title: dep.Title}
	if dep.DoneAt != nil {
		p.Reason = "done"
		p.MergedPRs = s.observedMergedPRs(ctx, dep, nil)
		return p, true, nil
	}
	merged, err := s.todoPrerequisiteMergedPRs(ctx, dep, v2)
	if err != nil || len(merged) == 0 {
		return prompts.SupervisePrerequisite{}, false, err
	}
	p.Reason, p.MergedPRs = "pr_merged", merged
	return p, true, nil
}

func todoPrerequisiteAccepted(t Todo) bool {
	return t.DoneAt != nil && t.DoneBy == db.DoneByReview && t.Supervision != nil && t.Supervision.state(t) == reviewAccepted
}

// checkTodoAfterReady checks whether candidate is an open, unstarted dependent to-do whose after prerequisites are
// all satisfied, distinguishing a transient store read failure (err != nil) from a genuinely unready/ineligible to-do.
func (s *Service) checkTodoAfterReady(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, bool, error) {
	prereqs, key, err := s.checkTodoAfterReadyRound(ctx, candidate)
	return prereqs, key != "", err
}

func (s *Service) checkTodoAfterReadyRound(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, string, error) {
	if candidate.DoneAt != nil || candidate.Cancelled() || candidate.StartError != "" ||
		candidate.isConcern() || isAskTodo(candidate.ID) {
		return nil, "", nil
	}
	if todoHasActiveAgent(candidate) {
		return nil, "", nil
	}
	task, err := s.readinessPlan(ctx, candidate)
	if err != nil || task.Queue != nil && (task.RequestGate != "" || task.Queue.Workspace != nil) {
		return nil, "", err
	}
	result, err := s.readTodoReadiness(ctx, candidate, task, false)
	if err != nil || !result.ready() || len(result.prerequisites) == 0 {
		return nil, "", err
	}
	if s.todoBlockerDB() != nil {
		candidate.After = make([]string, 0, len(result.prerequisites))
		for _, prerequisite := range result.prerequisites {
			candidate.After = append(candidate.After, prerequisite.ID)
		}
	}
	return result.prerequisites, s.todoReadyRound(candidate, result.blockerRound), nil
}

// todoAfterReadyState is checkTodoAfterReady when callers only need a boolean readiness verdict.
func (s *Service) todoAfterReadyState(ctx context.Context, candidate Todo) ([]prompts.SupervisePrerequisite, bool) {
	prereqs, ready, err := s.checkTodoAfterReady(ctx, candidate)
	return prereqs, ready && err == nil
}

// clearSentTodoReady removes in-memory sent markers for sigTodoReady signals that were dropped before delivery, so a
// later recovery or re-completion is never permanently suppressed until restart. Delivered wakes remain deduplicated
// by assistant.todo_ready_wakes and assistant.supervision_dedup.
func (s *Service) clearSentTodoReady(list []superviseSignal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.Kind == sigTodoReady && b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
	}
}

// resetTodoReadyWake clears pending/sent in-memory todo_ready signals, the durable assistant.todo_ready_wakes marker,
// and the task-bound todo_ready supervision dedup fingerprint for todoID when that to-do is reopened, so a subsequent
// readiness transition can wake its owner once.
func (s *Service) resetTodoReadyWake(ctx context.Context, todoID string) {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" {
		return
	}
	sigID := superviseSignal{Todo: todoID, Kind: sigTodoReady}.id()
	b := &s.supervise
	b.mu.Lock()
	delete(b.pending, sigID)
	delete(b.sent, sigID)
	b.mu.Unlock()

	tb := &s.todos
	tb.readyWakeMu.Lock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		s.logf("todo_ready: load wake markers for reset (%s): %v", todoID, err)
	} else if _, ok := tb.readyWakes[todoID]; ok {
		next := maps.Clone(tb.readyWakes)
		delete(next, todoID)
		if st := s.store(); st != nil {
			if err := st.PutSetting(ctx, todoReadyWakesKey, next); err != nil {
				s.logf("todo_ready: clear wake marker for %s: %v", todoID, err)
			} else {
				tb.readyWakes = next
			}
		} else {
			tb.readyWakes = next
		}
	}
	tb.readyWakeMu.Unlock()

	s.clearTodoReadyDedup(ctx, todoID)
}

// todoReadyKey is the canonical idempotency key for candidate's current after prerequisite set and reopen generation.
// It is independent of prerequisite order and of whether a prerequisite was satisfied first via PR merge and later
// marked done. Truncating ReopenedAt to microsecond precision keeps keys stable across Postgres round-trips.
func todoReadyKey(candidate Todo) string {
	ids := cleanIDs(candidate.After)
	sort.Strings(ids)
	key := "after:" + strings.Join(ids, ",")
	if candidate.ReopenedAt != nil && !candidate.ReopenedAt.IsZero() {
		key += "@reopen:" + candidate.ReopenedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	return key
}

// A new prerequisite completion or reopen starts a new readiness round.
func (s *Service) todoReadyRound(candidate Todo, blockerRound string) string {
	key := todoReadyKey(candidate)
	ids := cleanIDs(candidate.After)
	slices.Sort(ids)
	s.todos.mu.RLock()
	for _, id := range ids {
		if dep := s.todos.todos[id]; dep != nil && dep.ReopenedAt != nil {
			key += "@" + id + ":" + dep.ReopenedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
		}
	}
	s.todos.mu.RUnlock()
	if blockerRound != "" {
		key += "@blocker:" + blockerRound
	}
	return key
}

// todoReadySupervisor resolves the owning supervisor conversation (Leader or Main chat) for an unstarted dependent
// to-do. A to-do owned by a task leader agent returns "" so leaderRoute delivers to that agent; otherwise Main-owned
// to-dos go directly to cfg.Main (never to the background supervisor).
func (s *Service) todoReadySupervisor(ctx context.Context, cfg Settings, candidate Todo) string {
	isLiveConversation := func(id string) bool {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || s.isLeaderRef(id) {
			return false
		}
		if s.isLeader(ctx, id) {
			return true
		}
		if m := s.directionMachine(ctx, cfg, id); m != "" {
			if c, ok := s.session(ctx, m, id); ok && c.Assistant {
				return true
			}
		}
		return false
	}

	if sup := supervisorOf(candidate); sup != "" {
		if s.isLeaderRef(sup) {
			return ""
		}
		if isLiveConversation(sup) {
			return sup
		}
		if sup == cfg.Main {
			return cfg.Main
		}
	}
	if orig := candidate.Origin; orig != "" {
		if isLiveConversation(orig) {
			return orig
		}
		if orig == cfg.Main {
			return cfg.Main
		}
	}
	if candidate.PartOf != "" {
		if root, ok := s.todoNow(candidate.PartOf); ok {
			if sup := supervisorOf(root); s.isLeader(ctx, sup) {
				return sup
			}
			if s.isLeader(ctx, root.Origin) {
				return root.Origin
			}
		}
	}
	// If all prerequisites belong to one leader conversation, wake that leader.
	var sharedLeader string
	ambiguous := false
	for _, depID := range cleanIDs(candidate.After) {
		dep, ok := s.todoNow(depID)
		if !ok {
			continue
		}
		lead := ""
		if sup := supervisorOf(dep); s.isLeader(ctx, sup) {
			lead = sup
		} else if s.isLeader(ctx, dep.Origin) {
			lead = dep.Origin
		}
		if lead == "" {
			continue
		}
		if sharedLeader == "" {
			sharedLeader = lead
		} else if sharedLeader != lead {
			ambiguous = true
			break
		}
	}
	if sharedLeader != "" && !ambiguous {
		return sharedLeader
	}
	return cfg.Main
}

// loadTodoReadyWakesLocked loads durable wake markers from the settings store once per Service lifetime.
// s.todos.readyWakeMu must be held.
func (s *Service) loadTodoReadyWakesLocked(ctx context.Context) error {
	b := &s.todos
	if b.readyWakesLoaded {
		if b.readyWakes == nil {
			b.readyWakes = map[string]todoReadyWakeMarker{}
		}
		return nil
	}
	if st := s.store(); st != nil {
		loaded := map[string]todoReadyWakeMarker{}
		if _, err := st.Setting(ctx, todoReadyWakesKey, &loaded); err != nil {
			return err
		}
		b.readyWakes = loaded
	} else if b.readyWakes == nil {
		b.readyWakes = map[string]todoReadyWakeMarker{}
	}
	b.readyWakesLoaded = true
	return nil
}

// todoReadyWakeRecorded reports whether dependent todoID already has a persisted wake marker for key.
func (s *Service) todoReadyWakeRecorded(ctx context.Context, todoID, key string) (bool, error) {
	b := &s.todos
	b.readyWakeMu.Lock()
	defer b.readyWakeMu.Unlock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		return false, err
	}
	m, ok := b.readyWakes[todoID]
	return ok && m.Key == key, nil
}

// todoReadyTold persists idempotent wake markers for every sigTodoReady signal that was delivered or durably queued,
// so restarts and repeated sweeps never re-emit duplicate wakes.
func (s *Service) todoReadyTold(ctx context.Context, list []superviseSignal) {
	list = legacyTodoSignals(list)
	var ready []superviseSignal
	for _, g := range list {
		if g.Kind == sigTodoReady && g.Todo != "" && g.Key != "" {
			ready = append(ready, g)
		}
	}
	if len(ready) == 0 {
		return
	}
	b := &s.todos
	b.readyWakeMu.Lock()
	defer b.readyWakeMu.Unlock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		s.logf("todo_ready: load wake markers: %v", err)
		return
	}
	next := maps.Clone(b.readyWakes)
	if next == nil {
		next = map[string]todoReadyWakeMarker{}
	}
	now := time.Now().UTC()
	changed := false
	for _, g := range ready {
		if cur, ok := next[g.Todo]; ok && cur.Key == g.Key {
			continue
		}
		next[g.Todo] = todoReadyWakeMarker{Key: g.Key, Target: g.To, At: now}
		changed = true
	}
	if !changed {
		return
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, todoReadyWakesKey, next); err != nil {
			s.logf("todo_ready: persist wake markers: %v", err)
			return
		}
	}
	b.readyWakes = next
}

// pruneTodoReadyWakes removes wake markers for to-dos that have been completed or deleted so the stored map stays
// bounded by open dependent to-dos.
func (s *Service) pruneTodoReadyWakes(ctx context.Context) {
	b := &s.todos
	b.readyWakeMu.Lock()
	defer b.readyWakeMu.Unlock()
	if err := s.loadTodoReadyWakesLocked(ctx); err != nil {
		s.logf("todo_ready: load wake markers for prune: %v", err)
		return
	}
	if len(b.readyWakes) == 0 {
		return
	}
	var remove []string
	b.mu.RLock()
	if b.loaded {
		for id := range b.readyWakes {
			if t := b.todos[id]; t == nil || t.DoneAt != nil {
				remove = append(remove, id)
			}
		}
	}
	b.mu.RUnlock()
	if len(remove) == 0 {
		return
	}
	next := maps.Clone(b.readyWakes)
	for _, id := range remove {
		delete(next, id)
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, todoReadyWakesKey, next); err != nil {
			s.logf("todo_ready: prune wake markers: %v", err)
			return
		}
	}
	b.readyWakes = next
}

// maybeEmitTodoReady evaluates candidate and, if ready and not already woken for its current after set, queues a
// todo_ready supervision signal for its owning supervisor conversation.
func (s *Service) maybeEmitTodoReady(ctx context.Context, candidate Todo) {
	g, recorded, err := s.todoReadySignal(ctx, candidate)
	if err != nil {
		s.logf("todo_ready: check wake for %s: %v", candidate.ID, err)
		return
	}
	if g.Kind != "" && !recorded {
		if err := s.enqueueTodoWake(ctx, g); err != nil {
			s.logf("todo_ready: queue wake for %s: %v", candidate.ID, err)
		}
	}
}

func (s *Service) todoReadySignal(ctx context.Context, candidate Todo) (superviseSignal, bool, error) {
	prereqs, key, err := s.checkTodoAfterReadyRound(ctx, candidate)
	if err != nil || key == "" {
		return superviseSignal{}, false, err
	}
	if recorded, err := s.todoReadyWakeRecorded(ctx, candidate.ID, key); recorded || err != nil {
		return superviseSignal{}, recorded, err
	}
	// The sweep takes a snapshot before reading the plans and prerequisites. A workspace waiter can
	// finish its automatic dispatch in the meantime. Its cleared queue is no longer a request to start it.
	if s.isWorkspaceDispatching(candidate.ID) {
		return superviseSignal{}, false, nil
	}
	current, ok := s.todoNow(candidate.ID)
	if !ok || current.DoneAt != nil || current.Cancelled() || current.StartError != "" || todoHasActiveAgent(current) ||
		current.PlanID != candidate.PlanID || current.Origin != candidate.Origin ||
		!topology.SameCompletion(todoRowOf(current), todoRowOf(candidate)) {
		return superviseSignal{}, false, nil
	}
	return superviseSignal{
		Todo:   candidate.ID,
		Kind:   sigTodoReady,
		Key:    key,
		To:     s.todoReadySupervisor(ctx, s.settings(ctx), candidate),
		Detail: s.todoReadyDetail(ctx, current, prereqs),
	}, false, nil
}

func (s *Service) todoReadyDetail(ctx context.Context, candidate Todo, prereqs []prompts.SupervisePrerequisite) string {
	var merged []string
	for _, p := range prereqs {
		merged = append(merged, p.MergedPRs...)
	}
	if prs := s.collectUpstreamPRURLs(ctx, candidate.ID, merged); len(prs) > 0 {
		return "upstream PRs: " + strings.Join(prs, ", ")
	}
	return ""
}

// evaluateTodoAfterDependents deterministically checks every open dependent to-do whose after list names prereqID.
func (s *Service) evaluateTodoAfterDependents(ctx context.Context, prereqID string) {
	prereqID = strings.TrimSpace(prereqID)
	if prereqID == "" {
		return
	}
	if s.todoBlockerDB() != nil {
		if _, err := s.ReconcileTodoBlockers(ctx, prereqID); err != nil {
			s.logf("todo %s: observe upstream completion: %v", prereqID, err)
		}
		return
	}
	s.todos.mu.RLock()
	var prereq Todo
	var hasPrereq bool
	if p, ok := s.todos.todos[prereqID]; ok {
		prereq, hasPrereq = copyTodoLocked(p), true
	}
	var candidates []Todo
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && slices.Contains(t.After, prereqID) {
			candidates = append(candidates, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	if len(candidates) == 0 {
		return
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	for _, c := range candidates {
		s.maybeEmitTodoReady(ctx, c)
		if hasPrereq && needsUserWakeEligible(c) {
			s.todos.mu.RLock()
			requireAccepted := c.PartOf != "" && s.hasRequestGateLocked(c.PartOf)
			s.todos.mu.RUnlock()
			if p, ok, err := s.prerequisiteSatisfied(ctx, prereq, requireAccepted, s.settings(ctx).todosV2On()); err == nil && ok {
				summary := "Prerequisite " + p.Title + " (" + p.ID + ") is now " + p.Reason
				if len(p.MergedPRs) > 0 {
					summary += " (" + strings.Join(p.MergedPRs, ", ") + ")"
				}
				s.emitNeedsUserExternalInfo(ctx, c, "prerequisite "+p.ID, summary, "prereq:"+p.ID+":"+p.Reason)
			}
		}
	}
}

// sweepTodoAfterReady reconciles open dependent to-dos on startup / supervision sweeps so wakes lost before delivery
// are recovered while already-delivered wakes stay suppressed by their persisted markers.
func (s *Service) sweepTodoAfterReady(ctx context.Context) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	s.pruneTodoReadyWakes(ctx)
	if s.todoBlockerDB() != nil {
		return
	}
	s.todos.mu.RLock()
	var candidates []Todo
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && len(t.After) > 0 {
			candidates = append(candidates, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	if len(candidates) == 0 {
		return
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	for _, c := range candidates {
		s.maybeEmitTodoReady(ctx, c)
	}
}
