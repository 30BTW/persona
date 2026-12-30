package agentdelivery

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Actions returned by ExecuteWakeGate.Admit. Plain strings avoid introducing
// named primitive types in an application-layer package.
const (
	ExecWakeAllowWorker      = "allow_worker"
	ExecWakeRouteCoordinator = "route_coordinator"
	ExecWakeQueue            = "queue"

	execWakeKindWorker      = "worker"
	execWakeKindCoordinator = "coordinator"

	defaultExecWakeTTL = 30 * time.Minute
)

type execWakeTodoBinding struct {
	askedAt time.Time
	targets []string
}

type execWakeHolder struct {
	kind       string // execWakeKindWorker or execWakeKindCoordinator
	actor      string // todoID for worker; supervisor conversation ID for coordinator
	targets    map[string]struct{}
	todos      map[string]execWakeTodoBinding
	acquiredAt time.Time
	expiresAt  time.Time
}

type execWakeWaiter struct {
	todoID      string
	askedAt     time.Time
	supervisor  string
	targets     []string
	preferCoord bool
	enqueuedAt  time.Time
}

type execWakePromoted struct {
	todoID  string
	askedAt time.Time
}

// ExecuteWakeGate serializes grants_execute decision wakes per shared target
// (repository, deployment resource lock, or shared checkout directory) and
// routes overlapping sibling grants_execute cards to their single supervising
// coordinator. At most one active executor (either one worker or one
// coordinator) may hold any shared target at a time.
type ExecuteWakeGate struct {
	mu              sync.Mutex
	ttl             time.Duration
	holdersByTarget map[string]*execWakeHolder
	holdersByTodo   map[string]*execWakeHolder
	coordByActor    map[string]*execWakeHolder
	waiters         []execWakeWaiter
}

func (g *ExecuteWakeGate) initLocked() {
	if g.holdersByTarget == nil {
		g.holdersByTarget = map[string]*execWakeHolder{}
		g.holdersByTodo = map[string]*execWakeHolder{}
		g.coordByActor = map[string]*execWakeHolder{}
	}
}

func (g *ExecuteWakeGate) ttlLocked() time.Duration {
	if g.ttl > 0 {
		return g.ttl
	}
	return defaultExecWakeTTL
}

// SetTTL overrides the bounded lease duration used to auto-expire stale holders.
func (g *ExecuteWakeGate) SetTTL(d time.Duration) {
	g.mu.Lock()
	g.ttl = d
	g.mu.Unlock()
}

// Admit evaluates a grants_execute decision wake for (todoID, askedAt) against
// shared targets. When all targets are free:
//   - If supervisor != "" and (coordinatorOnly || hasSiblingOverlap), it claims
//     targets under the single supervising coordinator and returns ExecWakeRouteCoordinator.
//   - Otherwise it claims targets exclusively for todoID's worker and returns ExecWakeAllowWorker.
//
// When any target is held by the same supervising coordinator (and no target is
// held by any other actor), the wake coalesces into that coordinator and returns
// ExecWakeRouteCoordinator. When any target is held by a different actor, the
// wake is deduplicated and queued in FIFO order and returns ExecWakeQueue.
//
// Callbacks in onPromoted are always invoked after releasing g.mu.
func (g *ExecuteWakeGate) Admit(now time.Time, todoID string, askedAt time.Time, supervisor string,
	targets []string, hasSiblingOverlap, coordinatorOnly bool,
	onPromoted func(todoID string, askedAt time.Time),
) (action, holder string) {
	supervisor = strings.TrimSpace(supervisor)
	cleanTargets := cleanTargetKeys(targets)

	g.mu.Lock()
	g.initLocked()
	var promoted []execWakePromoted
	if g.expireLocked(now) {
		promoted = g.promoteLocked(now)
	}
	action, holder = g.admitLocked(now, todoID, askedAt, supervisor, cleanTargets, hasSiblingOverlap, coordinatorOnly)
	g.mu.Unlock()

	runPromoted(promoted, onPromoted)
	return action, holder
}

func (g *ExecuteWakeGate) admitLocked(now time.Time, todoID string, askedAt time.Time, supervisor string,
	targets []string, hasSiblingOverlap, coordinatorOnly bool,
) (action, holder string) {
	if len(targets) == 0 {
		if supervisor != "" && (coordinatorOnly || hasSiblingOverlap) {
			return ExecWakeRouteCoordinator, supervisor
		}
		return ExecWakeAllowWorker, todoID
	}

	// Idempotent check for a todo already bound to an active holder.
	if existing := g.holdersByTodo[todoID]; existing != nil {
		b := existing.todos[todoID]
		if existing.kind == execWakeKindWorker && existing.actor == todoID {
			if b.askedAt.Equal(askedAt) || b.askedAt.IsZero() {
				// Expand only if any additional targets are free; otherwise reuse current grant.
				if g.canClaimForLocked(existing, targets) {
					g.bindTodoLocked(existing, todoID, askedAt, targets, now)
					return ExecWakeAllowWorker, todoID
				}
			} else {
				// A newer round superseded an unreleased older worker round for the same todo.
				g.releaseTodoFromHolderLocked(todoID)
			}
		} else if existing.kind == execWakeKindCoordinator && existing.actor == supervisor {
			if g.canClaimForLocked(existing, targets) {
				g.bindTodoLocked(existing, todoID, askedAt, targets, now)
				return ExecWakeRouteCoordinator, supervisor
			}
		}
	}

	// Idempotent check if this exact round is already waiting in the FIFO queue.
	for i := range g.waiters {
		if g.waiters[i].todoID == todoID && g.waiters[i].askedAt.Equal(askedAt) {
			g.waiters[i].preferCoord = g.waiters[i].preferCoord || hasSiblingOverlap || coordinatorOnly
			if blocker := g.firstBlockerLocked(targets, ""); blocker != nil {
				return ExecWakeQueue, blocker.actor
			}
			// Targets became free; fall through after removing the old waiter entry.
			g.waiters = slices.Delete(g.waiters, i, i+1)
			break
		}
	}

	// Inspect current target holders.
	var sameCoord *execWakeHolder
	var blocker *execWakeHolder
	for _, k := range targets {
		h := g.holdersByTarget[k]
		if h == nil {
			continue
		}
		if h.kind == execWakeKindCoordinator && supervisor != "" && h.actor == supervisor {
			sameCoord = h
			continue
		}
		if blocker == nil {
			blocker = h
		}
	}

	if blocker != nil {
		g.enqueueWaiterLocked(execWakeWaiter{
			todoID:      todoID,
			askedAt:     askedAt,
			supervisor:  supervisor,
			targets:     targets,
			preferCoord: hasSiblingOverlap || coordinatorOnly,
			enqueuedAt:  now,
		})
		return ExecWakeQueue, blocker.actor
	}

	// Same supervising coordinator already holds overlapping targets and all other targets are free.
	if sameCoord != nil {
		g.removeWaiterLocked(todoID)
		g.bindTodoLocked(sameCoord, todoID, askedAt, targets, now)
		return ExecWakeRouteCoordinator, supervisor
	}

	// All targets are free: decide between single-point coordinator routing and single-worker execution.
	if supervisor != "" && (coordinatorOnly || hasSiblingOverlap) {
		g.removeWaiterLocked(todoID)
		coord := g.getOrCreateCoordinatorLocked(supervisor, now)
		g.bindTodoLocked(coord, todoID, askedAt, targets, now)
		return ExecWakeRouteCoordinator, supervisor
	}

	g.removeWaiterLocked(todoID)
	worker := &execWakeHolder{
		kind:       execWakeKindWorker,
		actor:      todoID,
		targets:    map[string]struct{}{},
		todos:      map[string]execWakeTodoBinding{},
		acquiredAt: now,
		expiresAt:  now.Add(g.ttlLocked()),
	}
	g.bindTodoLocked(worker, todoID, askedAt, targets, now)
	return ExecWakeAllowWorker, todoID
}

// AcquireCoordinator claims shared targets under supervisor when the owner
// confirms execution directly in the supervising conversation (e.g. main chat),
// preventing concurrent worker wakes from overlapping pending cards. Returns
// false without mutating locks if any requested target is currently held by a
// different active executor.
func (g *ExecuteWakeGate) AcquireCoordinator(now time.Time, supervisor string,
	bind func(add func(todoID string, targets []string)),
	onPromoted func(todoID string, askedAt time.Time),
) bool {
	supervisor = strings.TrimSpace(supervisor)
	if supervisor == "" || bind == nil {
		return false
	}
	type todoBind struct {
		todoID  string
		targets []string
	}
	var items []todoBind
	var allTargets []string
	bind(func(todoID string, targets []string) {
		clean := cleanTargetKeys(targets)
		if todoID == "" || len(clean) == 0 {
			return
		}
		items = append(items, todoBind{todoID: todoID, targets: clean})
		allTargets = append(allTargets, clean...)
	})
	allTargets = cleanTargetKeys(allTargets)
	if len(allTargets) == 0 {
		return false
	}

	g.mu.Lock()
	g.initLocked()
	var promoted []execWakePromoted
	if g.expireLocked(now) {
		promoted = g.promoteLocked(now)
	}
	acquired := false
	conflict := false
	for _, k := range allTargets {
		if h := g.holdersByTarget[k]; h != nil && !(h.kind == execWakeKindCoordinator && h.actor == supervisor) {
			conflict = true
			break
		}
	}
	if !conflict {
		coord := g.getOrCreateCoordinatorLocked(supervisor, now)
		for _, it := range items {
			g.removeWaiterLocked(it.todoID)
			askedAt := time.Time{}
			if prev, ok := coord.todos[it.todoID]; ok {
				askedAt = prev.askedAt
			}
			g.bindTodoLocked(coord, it.todoID, askedAt, it.targets, now)
		}
		acquired = true
	}
	g.mu.Unlock()

	runPromoted(promoted, onPromoted)
	return acquired
}

// ReleaseTodo releases any active or queued grants_execute reservation bound to
// todoID and promotes eligible FIFO waiters whose targets are now free.
func (g *ExecuteWakeGate) ReleaseTodo(now time.Time, todoID string, onPromoted func(todoID string, askedAt time.Time)) {
	if todoID == "" {
		return
	}
	g.mu.Lock()
	g.initLocked()
	g.expireLocked(now)
	g.removeWaiterLocked(todoID)
	g.releaseTodoFromHolderLocked(todoID)
	promoted := g.promoteLocked(now)
	g.mu.Unlock()

	runPromoted(promoted, onPromoted)
}

// ReleaseCoordinator releases all target locks currently held by supervisor and
// promotes eligible FIFO waiters.
func (g *ExecuteWakeGate) ReleaseCoordinator(now time.Time, supervisor string, onPromoted func(todoID string, askedAt time.Time)) {
	supervisor = strings.TrimSpace(supervisor)
	if supervisor == "" {
		return
	}
	g.mu.Lock()
	g.initLocked()
	g.expireLocked(now)
	if h := g.coordByActor[supervisor]; h != nil {
		g.dropHolderLocked(h)
	}
	promoted := g.promoteLocked(now)
	g.mu.Unlock()

	runPromoted(promoted, onPromoted)
}

// Expire drops any leases past their TTL and promotes eligible FIFO waiters.
func (g *ExecuteWakeGate) Expire(now time.Time, onPromoted func(todoID string, askedAt time.Time)) {
	g.mu.Lock()
	g.initLocked()
	var promoted []execWakePromoted
	if g.expireLocked(now) {
		promoted = g.promoteLocked(now)
	}
	g.mu.Unlock()

	runPromoted(promoted, onPromoted)
}

// ActiveHolder reports the current active executor holding target, if any.
func (g *ExecuteWakeGate) ActiveHolder(target string) (kind, actor string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h := g.holdersByTarget[target]; h != nil {
		return h.kind, h.actor, true
	}
	return "", "", false
}

// WaitingCount reports how many grants_execute decision wakes are currently queued.
func (g *ExecuteWakeGate) WaitingCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.waiters)
}

// IsWaiting reports whether (todoID, askedAt) is currently queued behind another holder.
func (g *ExecuteWakeGate) IsWaiting(todoID string, askedAt time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, w := range g.waiters {
		if w.todoID == todoID && (askedAt.IsZero() || w.askedAt.Equal(askedAt)) {
			return true
		}
	}
	return false
}

// HasActiveOrQueuedOverlap reports whether any different todo or coordinator
// currently holds or is waiting on any target in targets.
func (g *ExecuteWakeGate) HasActiveOrQueuedOverlap(todoID string, targets []string) bool {
	clean := cleanTargetKeys(targets)
	if len(clean) == 0 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range clean {
		if h := g.holdersByTarget[k]; h != nil {
			if h.kind != execWakeKindWorker || h.actor != todoID {
				return true
			}
		}
	}
	for _, w := range g.waiters {
		if w.todoID != todoID && TargetsOverlap(w.targets, clean) {
			return true
		}
	}
	return false
}

func (g *ExecuteWakeGate) canClaimForLocked(h *execWakeHolder, targets []string) bool {
	for _, k := range targets {
		if cur := g.holdersByTarget[k]; cur != nil && cur != h {
			return false
		}
	}
	return true
}

func (g *ExecuteWakeGate) firstBlockerLocked(targets []string, allowCoord string) *execWakeHolder {
	for _, k := range targets {
		h := g.holdersByTarget[k]
		if h == nil {
			continue
		}
		if allowCoord != "" && h.kind == execWakeKindCoordinator && h.actor == allowCoord {
			continue
		}
		return h
	}
	return nil
}

func (g *ExecuteWakeGate) getOrCreateCoordinatorLocked(supervisor string, now time.Time) *execWakeHolder {
	if h := g.coordByActor[supervisor]; h != nil {
		return h
	}
	h := &execWakeHolder{
		kind:       execWakeKindCoordinator,
		actor:      supervisor,
		targets:    map[string]struct{}{},
		todos:      map[string]execWakeTodoBinding{},
		acquiredAt: now,
		expiresAt:  now.Add(g.ttlLocked()),
	}
	g.coordByActor[supervisor] = h
	return h
}

func (g *ExecuteWakeGate) bindTodoLocked(h *execWakeHolder, todoID string, askedAt time.Time, targets []string, now time.Time) {
	if prev := g.holdersByTodo[todoID]; prev != nil && prev != h {
		g.releaseTodoFromHolderLocked(todoID)
	}
	mergedTargets := targets
	if prev, ok := h.todos[todoID]; ok {
		mergedTargets = cleanTargetKeys(slices.Concat(prev.targets, targets))
		if askedAt.IsZero() {
			askedAt = prev.askedAt
		}
	}
	h.todos[todoID] = execWakeTodoBinding{askedAt: askedAt, targets: mergedTargets}
	g.holdersByTodo[todoID] = h
	for _, k := range mergedTargets {
		h.targets[k] = struct{}{}
		g.holdersByTarget[k] = h
	}
	if exp := now.Add(g.ttlLocked()); exp.After(h.expiresAt) {
		h.expiresAt = exp
	}
}

func (g *ExecuteWakeGate) releaseTodoFromHolderLocked(todoID string) {
	h := g.holdersByTodo[todoID]
	if h == nil {
		return
	}
	delete(h.todos, todoID)
	delete(g.holdersByTodo, todoID)
	if h.kind == execWakeKindWorker || len(h.todos) == 0 {
		g.dropHolderLocked(h)
		return
	}
	// Coordinator still tracks other todos: keep only targets still referenced by them.
	stillNeeded := map[string]struct{}{}
	for _, b := range h.todos {
		for _, k := range b.targets {
			stillNeeded[k] = struct{}{}
		}
	}
	for k := range h.targets {
		if _, keep := stillNeeded[k]; !keep {
			delete(h.targets, k)
			if g.holdersByTarget[k] == h {
				delete(g.holdersByTarget, k)
			}
		}
	}
}

func (g *ExecuteWakeGate) dropHolderLocked(h *execWakeHolder) {
	for k := range h.targets {
		if g.holdersByTarget[k] == h {
			delete(g.holdersByTarget, k)
		}
	}
	for tid := range h.todos {
		if g.holdersByTodo[tid] == h {
			delete(g.holdersByTodo, tid)
		}
	}
	if h.kind == execWakeKindCoordinator && g.coordByActor[h.actor] == h {
		delete(g.coordByActor, h.actor)
	}
}

func (g *ExecuteWakeGate) enqueueWaiterLocked(w execWakeWaiter) {
	for i := range g.waiters {
		if g.waiters[i].todoID == w.todoID {
			if g.waiters[i].askedAt.Equal(w.askedAt) {
				g.waiters[i].preferCoord = g.waiters[i].preferCoord || w.preferCoord
				g.waiters[i].targets = cleanTargetKeys(slices.Concat(g.waiters[i].targets, w.targets))
				return
			}
			g.waiters[i] = w
			return
		}
	}
	g.waiters = append(g.waiters, w)
}

func (g *ExecuteWakeGate) removeWaiterLocked(todoID string) {
	g.waiters = slices.DeleteFunc(g.waiters, func(w execWakeWaiter) bool { return w.todoID == todoID })
}

func (g *ExecuteWakeGate) expireLocked(now time.Time) bool {
	if now.IsZero() {
		return false
	}
	seen := map[*execWakeHolder]struct{}{}
	var expired []*execWakeHolder
	for _, h := range g.holdersByTarget {
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		if !h.expiresAt.IsZero() && !now.Before(h.expiresAt) {
			expired = append(expired, h)
		}
	}
	for _, h := range expired {
		g.dropHolderLocked(h)
	}
	return len(expired) > 0
}

func (g *ExecuteWakeGate) promoteLocked(now time.Time) []execWakePromoted {
	if len(g.waiters) == 0 {
		return nil
	}
	var promoted []execWakePromoted
	kept := g.waiters[:0]
	for _, w := range g.waiters {
		allowCoord := ""
		if w.preferCoord && w.supervisor != "" {
			allowCoord = w.supervisor
		}
		if g.firstBlockerLocked(w.targets, allowCoord) != nil {
			kept = append(kept, w)
			continue
		}
		if allowCoord != "" {
			coord := g.getOrCreateCoordinatorLocked(w.supervisor, now)
			g.bindTodoLocked(coord, w.todoID, w.askedAt, w.targets, now)
		} else {
			worker := &execWakeHolder{
				kind:       execWakeKindWorker,
				actor:      w.todoID,
				targets:    map[string]struct{}{},
				todos:      map[string]execWakeTodoBinding{},
				acquiredAt: now,
				expiresAt:  now.Add(g.ttlLocked()),
			}
			g.bindTodoLocked(worker, w.todoID, w.askedAt, w.targets, now)
		}
		promoted = append(promoted, execWakePromoted{todoID: w.todoID, askedAt: w.askedAt})
	}
	g.waiters = kept
	return promoted
}

func runPromoted(promoted []execWakePromoted, fn func(todoID string, askedAt time.Time)) {
	if fn == nil {
		return
	}
	for _, p := range promoted {
		fn(p.todoID, p.askedAt)
	}
}

// OptionGrantsExecute reports whether label selects an option marked grants_execute: true.
func OptionGrantsExecute(options []assistantwire.TodoDecisionOption, label string) bool {
	label = strings.TrimSpace(label)
	if label == "" {
		return false
	}
	for _, o := range options {
		if o.GrantsExecute && strings.TrimSpace(o.Label) == label {
			return true
		}
	}
	return false
}

// AskHasGrantOption reports whether any option in options has grants_execute: true.
func AskHasGrantOption(options []assistantwire.TodoDecisionOption) bool {
	for _, o := range options {
		if o.GrantsExecute {
			return true
		}
	}
	return false
}

// CoordinatedExecuteDetail formats the supervisor handoff notice when a
// grants_execute card is routed to its supervising coordinator instead of
// waking an individual worker concurrently on a shared target.
func CoordinatedExecuteDetail(choice string, targets []string, coordinator string) string {
	targetSummary := "shared target"
	if len(targets) > 0 {
		targetSummary = strings.Join(targets, ", ")
	}
	choice = strings.TrimSpace(choice)
	if choice == "" {
		choice = "approved execution"
	}
	return fmt.Sprintf("Owner approved grants_execute decision (%q) on %s. "+
		"Because sibling execution decisions or an active coordinator overlap on this shared target, "+
		"the worker was NOT woken concurrently. Coordinate serialized execution (merge/build/release) "+
		"from supervisor %s and review or close the task when finished.", choice, targetSummary, coordinator)
}

// TargetsOverlap reports whether two target key slices share at least one key.
func TargetsOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for _, x := range a {
		if x == "" {
			continue
		}
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// ExtractTodoExecuteTargets derives sorted, deduplicated shared-execution
// target keys from a task's bound repositories, PR links, ask links, planned
// base repo path, resource lock, and fallback working directory.
func ExtractTodoExecuteTargets(
	repos []repositorywire.TaskRepository,
	prURL, stagePR string,
	prs []string,
	visitOtherPR func(func(string)),
	askLink string,
	askLinks []proto.TodoCardLink,
	repoPath, resourceLock, fallbackMachine, fallbackDir string,
) []string {
	var repoURLs, repoIDs, prURLs, repoPaths []string
	for _, r := range repos {
		if u := r.SourceSnapshot.Identity.CanonicalURL; u != "" {
			repoURLs = append(repoURLs, u)
		} else if u := r.SourceSnapshot.CloneURL; u != "" {
			repoURLs = append(repoURLs, u)
		} else if r.RepoID != "" {
			repoIDs = append(repoIDs, r.RepoID)
		}
		for _, l := range r.Links {
			if l.CanonicalURL != "" {
				prURLs = append(prURLs, l.CanonicalURL)
			}
		}
	}
	prURLs = append(prURLs, prURL, stagePR, askLink)
	prURLs = append(prURLs, prs...)
	if visitOtherPR != nil {
		visitOtherPR(func(u string) { prURLs = append(prURLs, u) })
	}
	for _, l := range askLinks {
		prURLs = append(prURLs, l.URL)
	}
	if repoPath != "" {
		repoPaths = append(repoPaths, repoPath)
	}
	return NormalizeExecuteTargets(repoURLs, repoIDs, prURLs, repoPaths, resourceLock, fallbackMachine, fallbackDir)
}

// ShouldReleaseWorkerGate reports whether a worker-side decision delivery did
// not wake or hand input to the worker and should release its execute gate.
func ShouldReleaseWorkerGate(delivery string, delivered string, hasUndelivered bool, err error) bool {
	return err != nil && delivered == "none" || hasUndelivered || delivery == "none" || delivery == "blocked"
}

// NormalizeExecuteTargets derives sorted, deduplicated shared-execution target
// keys for a task:
//   - repo:<host>/<path> from explicit repository URLs and PR/MR URLs
//   - repo_id:<id> for bound repository IDs without a canonical URL
//   - repo_path:<machine>:<dir> from explicit planned base repository paths
//   - lock:<name> from Todo.ResourceLock (always included)
//   - dir:<machine>:<cwd> fallback only when no explicit repository identity exists
func NormalizeExecuteTargets(repoURLs, repoIDs, prURLs, repoPaths []string, resourceLock, fallbackMachine, fallbackDir string) []string {
	var out []string
	for _, raw := range repoURLs {
		if key := RepoKeyFromURL(raw); key != "" {
			out = append(out, "repo:"+key)
		}
	}
	for _, raw := range prURLs {
		if key := RepoKeyFromPRURL(raw); key != "" {
			out = append(out, "repo:"+key)
		}
	}
	for _, id := range repoIDs {
		if id = strings.ToLower(strings.TrimSpace(id)); id != "" {
			out = append(out, "repo_id:"+id)
		}
	}
	for _, p := range repoPaths {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, "repo_path:"+p)
		}
	}
	hasRepo := len(out) > 0
	if lock := strings.ToLower(strings.TrimSpace(resourceLock)); lock != "" {
		out = append(out, "lock:"+lock)
	}
	if !hasRepo {
		if dir := cleanDirTarget(fallbackMachine, fallbackDir); dir != "" {
			out = append(out, "dir:"+dir)
		}
	}
	return cleanTargetKeys(out)
}

func cleanDirTarget(machine, dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	cleaned := proto.NodeClean(dir)
	if cleaned == "" || cleaned == "." {
		return ""
	}
	machine = strings.ToLower(strings.TrimSpace(machine))
	if machine == "" {
		return cleaned
	}
	return machine + ":" + cleaned
}

func cleanTargetKeys(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, k := range in {
		if k = strings.TrimSpace(k); k != "" {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// RepoKeyFromPRURL extracts a canonical lowercase "host/owner/repo" key from a
// GitHub PR or GitLab MR URL, or "" if raw is not a recognized PR/MR URL.
func RepoKeyFromPRURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	host := canonicalHost(u)
	cleanPath := strings.ToLower(strings.Trim(u.Path, "/"))
	if cleanPath == "" {
		return ""
	}
	parts := strings.Split(cleanPath, "/")
	for i := len(parts) - 1; i >= 3; i-- {
		if !isPositiveInt(parts[i]) {
			continue
		}
		var repoParts []string
		switch parts[i-1] {
		case "pull":
			repoParts = parts[:i-1]
		case "merge_requests":
			if parts[i-2] == "-" {
				repoParts = parts[:i-2]
			} else {
				repoParts = parts[:i-1]
			}
		default:
			continue
		}
		if validRepoPath(repoParts) {
			return host + "/" + strings.Join(repoParts, "/")
		}
	}
	return ""
}

// RepoKeyFromURL normalizes an explicit repository HTTPS/SSH URL or canonical
// "host/owner/repo" string into a lowercase "host/path" key, or "" if invalid.
func RepoKeyFromURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if pr := RepoKeyFromPRURL(s); pr != "" {
		return pr
	}
	if strings.HasPrefix(s, "git@") && !strings.Contains(s, "://") {
		rest := strings.TrimPrefix(s, "git@")
		host, p, ok := strings.Cut(rest, ":")
		if !ok || host == "" || p == "" {
			return ""
		}
		s = "ssh://git@" + host + "/" + strings.TrimPrefix(p, "/")
	} else if !strings.Contains(s, "://") && strings.Contains(s, "/") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := canonicalHost(u)
	cleanPath := strings.ToLower(strings.Trim(u.Path, "/"))
	cleanPath = strings.TrimSuffix(cleanPath, ".git")
	cleanPath = strings.Trim(cleanPath, "/")
	if cleanPath == "" {
		return ""
	}
	parts := strings.Split(cleanPath, "/")
	if !validRepoPath(parts) {
		return ""
	}
	return host + "/" + strings.Join(parts, "/")
}

func canonicalHost(u *url.URL) string {
	hostname := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "443" && u.Scheme == "https" || port == "80" && u.Scheme == "http" || port == "22" && u.Scheme == "ssh" {
		port = ""
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return host
}

func isPositiveInt(raw string) bool {
	if raw == "" || raw[0] == '0' {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(raw)
	return err == nil && n > 0
}

func validRepoPath(parts []string) bool {
	if len(parts) < 2 {
		return false
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}
