package taskapp

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// TerminalEvent carries a task's terminal or non-terminal progress transition snapshot to Inbox re-evaluation.
// Fields remain unexported so application packages do not declare exported data records.
type TerminalEvent struct {
	taskID          string
	title           string
	summary         string
	legacyInboxItem string
	eventAt         time.Time
	eventKind       inboxfollow.TaskEventKind
	personal        bool
	progress        bool
	progressKind    inboxfollow.TaskProgressKind
	transitionKey   string
}

// NewTerminalEvent constructs a TerminalEvent from a task's terminal state.
func NewTerminalEvent(taskID, title, summary, legacyInboxItem string, eventAt time.Time, cancelled bool, startError string) TerminalEvent {
	if eventAt.IsZero() {
		eventAt = time.Now().UTC()
	}
	return TerminalEvent{
		taskID:          strings.TrimSpace(taskID),
		title:           title,
		summary:         summary,
		legacyInboxItem: strings.TrimSpace(legacyInboxItem),
		eventAt:         eventAt.UTC(),
		eventKind:       inboxfollowadapt.TaskEventKindOf(cancelled, startError),
	}
}

// NewProgressEvent constructs a non-terminal task progress event (blocked or needs_owner)
// serialized through TerminalQueue with lower coalescing priority than terminal events.
func NewProgressEvent(taskID, title, summary, legacyInboxItem, transitionKey string, eventAt time.Time, kind inboxfollow.TaskProgressKind) TerminalEvent {
	if eventAt.IsZero() {
		eventAt = time.Now().UTC()
	}
	return TerminalEvent{
		taskID:          strings.TrimSpace(taskID),
		title:           title,
		summary:         summary,
		legacyInboxItem: strings.TrimSpace(legacyInboxItem),
		eventAt:         eventAt.UTC(),
		progress:        true,
		progressKind:    kind,
		transitionKey:   strings.TrimSpace(transitionKey),
	}
}

// IsTaskProgressToken reports whether token names a non-terminal progress signal ("blocked" or "needs_owner").
func IsTaskProgressToken(token string) bool {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "blocked", "needs_owner":
		return true
	default:
		return false
	}
}

// NewTodoTerminalEvent builds a TerminalEvent directly from raw Todo fields, picking the canonical
// terminal timestamp and summary consistently across live hooks and handPass recovery.
func NewTodoTerminalEvent(
	taskID, title, legacyInboxItem, doneReason, cancelledReason, startError string,
	cancelled bool,
	doneAt, cancelledAt *time.Time,
	updatedAt time.Time,
) TerminalEvent {
	at, summary := updatedAt, doneReason
	if cancelled {
		if strings.TrimSpace(cancelledReason) != "" {
			summary = cancelledReason
		}
		if cancelledAt != nil {
			at = *cancelledAt
		} else if doneAt != nil {
			at = *doneAt
		}
	} else {
		if doneAt != nil {
			at = *doneAt
		}
		if strings.TrimSpace(startError) != "" {
			summary = startError
		}
	}
	return NewTerminalEvent(taskID, title, summary, legacyInboxItem, at, cancelled, startError)
}

// Valid reports whether e identifies a valid terminal or progress event.
func (e TerminalEvent) Valid() bool {
	if e.taskID == "" {
		return false
	}
	if e.progress {
		var zero inboxfollow.TaskProgressKind
		return e.progressKind != zero
	}
	return true
}

// IsProgress reports whether e is a non-terminal progress event rather than a terminal transition.
func (e TerminalEvent) IsProgress() bool { return e.progress }

// ProgressKind returns the closed core TaskProgressKind for a progress event.
func (e TerminalEvent) ProgressKind() inboxfollow.TaskProgressKind { return e.progressKind }

// TransitionKey returns the edge-debounced transition fingerprint for a progress event.
func (e TerminalEvent) TransitionKey() string { return e.transitionKey }

// TaskID returns the transitioned task's identifier.
func (e TerminalEvent) TaskID() string { return e.taskID }

// LegacyInboxItem returns the task's legacy todos.inbox_item backlink, if any.
func (e TerminalEvent) LegacyInboxItem() string { return e.legacyInboxItem }

// EventAt returns the normalized UTC transition timestamp.
func (e TerminalEvent) EventAt() time.Time { return e.eventAt }

// EventKind returns the closed core TaskEventKind for this transition.
func (e TerminalEvent) EventKind() inboxfollow.TaskEventKind { return e.eventKind }

// IsDone reports whether the task transitioned to normal completion (not cancelled or failed_start).
func (e TerminalEvent) IsDone() bool { return !e.progress && e.eventKind.IsDone() }

// WithPersonal returns a copy of e marked as originating from an ItemTypePersonal todo.
func (e TerminalEvent) WithPersonal(personal bool) TerminalEvent {
	e.personal = personal
	return e
}

// IsPersonal reports whether e originated from an ItemTypePersonal todo.
func (e TerminalEvent) IsPersonal() bool { return e.personal }

// ForItemType marks e with personal-task semantics and clears e to the zero (invalid)
// TerminalEvent when the task is not eligible for Inbox terminal reconciliation.
func (e TerminalEvent) ForItemType(itemType string, doneAt *time.Time, cancelled bool, startError string, isConcern, isAsk bool) TerminalEvent {
	if !TerminalReconcileEligible(itemType, doneAt, cancelled, startError, isConcern, isAsk) {
		return TerminalEvent{}
	}
	e.personal = itemType == db.ItemTypePersonal
	return e
}

// TerminalReconcileEligible reports whether a task's terminal state may trigger Inbox reconciliation.
// Concerns and ask-todos are always excluded; ItemTypePersonal todos only qualify on normal completion
// (never cancelled or failed_start) and only reconcile explicitly bound Inbox items.
func TerminalReconcileEligible(itemType string, doneAt *time.Time, cancelled bool, startError string, isConcern, isAsk bool) bool {
	if doneAt == nil || isConcern || isAsk {
		return false
	}
	if itemType == db.ItemTypePersonal {
		return !cancelled && strings.TrimSpace(startError) == ""
	}
	return true
}

// Sanitized returns prompt-safe metadata, chain copy key/detail, and idempotency dedup key for terminal events.
func (e TerminalEvent) Sanitized() inboxfollowadapt.Record {
	return inboxfollowadapt.SanitizeTaskTerminal(
		wire.TaskID(e.taskID),
		e.eventKind,
		instant.At(e.eventAt),
		e.title,
		e.summary,
	)
}

// SanitizedProgress returns prompt-safe metadata, chain copy key/detail, and idempotency dedup key for progress events.
func (e TerminalEvent) SanitizedProgress() inboxfollowadapt.Record {
	return inboxfollowadapt.SanitizeTaskProgress(
		wire.TaskID(e.taskID),
		e.progressKind,
		e.transitionKey,
		e.title,
		e.summary,
	)
}

const maxTerminalQueueDepth = 256

// TerminalQueue serializes asynchronous task-terminal re-evaluation workers with bounded depth,
// per-task coalescing, and clean shutdown draining without leaking goroutines or slice backing arrays.
type TerminalQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []TerminalEvent
	busy   bool
	closed bool
}

func (q *TerminalQueue) condLocked() *sync.Cond {
	if q.cond == nil {
		q.cond = sync.NewCond(&q.mu)
	}
	return q.cond
}

// Enqueue schedules ev for serialized processing via run unless CloseAndWait has begun.
// Pending entries for the same task ID coalesce in place to the latest event; when full,
// the oldest entry is dropped (handPass reconciles any overflowed terminal transition).
func (q *TerminalQueue) Enqueue(ev TerminalEvent, run func(TerminalEvent)) {
	if !ev.Valid() || run == nil {
		return
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	coalesced := false
	for i := range q.queue {
		if q.queue[i].taskID == ev.taskID {
			// Terminal events strictly outrank non-terminal progress events for the same task:
			// a stale progress signal must never overwrite an already-queued terminal transition.
			if !q.queue[i].progress && ev.progress {
				coalesced = true
				break
			}
			q.queue[i] = ev
			coalesced = true
			break
		}
	}
	if !coalesced {
		if len(q.queue) >= maxTerminalQueueDepth {
			dropIdx := -1
			for i := range q.queue {
				if q.queue[i].progress {
					dropIdx = i
					break
				}
			}
			if dropIdx < 0 && ev.progress {
				// Queue is saturated with higher-priority terminal events; drop incoming progress signal.
				q.mu.Unlock()
				return
			}
			if dropIdx < 0 {
				dropIdx = 0
			}
			copy(q.queue[dropIdx:], q.queue[dropIdx+1:])
			q.queue[len(q.queue)-1] = ev
		} else {
			q.queue = append(q.queue, ev)
		}
	}
	if q.busy {
		q.mu.Unlock()
		return
	}
	q.busy = true
	q.mu.Unlock()
	go func() {
		normalExit := false
		defer func() {
			if normalExit {
				return
			}
			q.mu.Lock()
			clear(q.queue)
			q.queue = nil
			q.busy = false
			q.condLocked().Broadcast()
			q.mu.Unlock()
		}()
		for {
			q.mu.Lock()
			if len(q.queue) == 0 || q.closed {
				clear(q.queue)
				q.queue = nil
				q.busy = false
				q.condLocked().Broadcast()
				normalExit = true
				q.mu.Unlock()
				return
			}
			next := q.queue[0]
			copy(q.queue, q.queue[1:])
			q.queue[len(q.queue)-1] = TerminalEvent{}
			q.queue = q.queue[:len(q.queue)-1]
			if len(q.queue) == 0 {
				q.queue = nil
			}
			q.mu.Unlock()
			run(next)
		}
	}()
}

// Wait blocks until all currently queued events finish processing without closing the queue.
func (q *TerminalQueue) Wait() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.busy || len(q.queue) > 0 {
		q.condLocked().Wait()
	}
}

// CloseAndWait prevents new dispatches, clears pending backlog, and waits for any active worker.
func (q *TerminalQueue) CloseAndWait() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	clear(q.queue)
	q.queue = nil
	for q.busy {
		q.condLocked().Wait()
	}
}

// CollectConfirmedTerminalTargets resolves deduplicated, sorted Inbox item IDs confirmed for taskID:
// authoritative confirmed task_links + unsuppressed legacy backlink + extra in-memory candidates that pass
// InboxLinkAllowsAutomation (strictly excluding suggested and rejected links).
func CollectConfirmedTerminalTargets(
	ctx context.Context,
	store platform.Store,
	taskID, legacyBacklinkItemID string,
	extraItemIDs []string,
) ([]string, error) {
	ids, err := ConfirmedInboxItemsForTask(ctx, store, taskID, legacyBacklinkItemID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(ids)+len(extraItemIDs))
	for _, id := range ids {
		seen[id] = true
	}
	for _, raw := range extraItemIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		if InboxLinkAllowsAutomation(ctx, store, taskID, id, "") {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// UnresolvedOtherTasksForItems computes the set of candidate Inbox items that still have another
// unresolved confirmed task besides excludeTaskID across both task_links and unsuppressed legacy backlinks.
func UnresolvedOtherTasksForItems(
	ctx context.Context,
	store platform.Store,
	reader func(context.Context, []string) ([]db.InboxTodoLink, error),
	candidateIDs []string,
	excludeTaskID string,
	unresolved func(taskID string) bool,
	legacyBacklinks map[string][]string,
) (map[string]bool, error) {
	otherOpen, err := OtherOpenConfirmedTasksByInboxItem(ctx, reader, candidateIDs, excludeTaskID, unresolved)
	if err != nil {
		return nil, err
	}
	if otherOpen == nil {
		otherOpen = map[string]bool{}
	}
	for _, itemID := range candidateIDs {
		if otherOpen[itemID] {
			continue
		}
		for _, otherTaskID := range legacyBacklinks[itemID] {
			if otherTaskID == "" || otherTaskID == excludeTaskID || !unresolved(otherTaskID) {
				continue
			}
			if InboxTaskLinkConfirmedForFollow(ctx, store, otherTaskID, itemID, true) {
				otherOpen[itemID] = true
				break
			}
		}
	}
	return otherOpen, nil
}

// MergeTaskCandidateMap merges extra task->items pairs into dst while enforcing InboxLinkAllowsAutomation.
func MergeTaskCandidateMap(
	ctx context.Context,
	store platform.Store,
	dst map[string][]string,
	taskID, itemID string,
) {
	taskID, itemID = strings.TrimSpace(taskID), strings.TrimSpace(itemID)
	if taskID == "" || itemID == "" {
		return
	}
	if slices.Contains(dst[taskID], itemID) {
		return
	}
	if InboxLinkAllowsAutomation(ctx, store, taskID, itemID, "") {
		dst[taskID] = append(dst[taskID], itemID)
	}
}

// ReconcileTaskTerminal resolves confirmed Inbox targets and unresolved sibling tasks for one terminal task,
// then passes the sanitized metadata and target sets to apply.
func ReconcileTaskTerminal(
	ctx context.Context,
	store platform.Store,
	reader func(context.Context, []string) ([]db.InboxTodoLink, error),
	logf func(string, ...any),
	ev TerminalEvent,
	extraItemIDs []string,
	unresolved func(taskID string) bool,
	legacyBacklinks map[string][]string,
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool),
) {
	if !ev.Valid() || ev.IsProgress() || apply == nil || (ev.IsPersonal() && !ev.IsDone()) {
		return
	}
	legacyBacklink := ev.LegacyInboxItem()
	if ev.IsPersonal() {
		legacyBacklink = ""
	}
	ids, err := CollectConfirmedTerminalTargets(ctx, store, ev.TaskID(), legacyBacklink, extraItemIDs)
	if err != nil {
		if logf != nil {
			logf("inbox: resolve confirmed items for terminal task %s: %v", ev.TaskID(), err)
		}
		return
	}
	if len(ids) == 0 {
		return
	}
	otherOpen, err := UnresolvedOtherTasksForItems(ctx, store, reader, ids, ev.TaskID(), unresolved, legacyBacklinks)
	if err != nil {
		if logf != nil {
			logf("inbox: check other open tasks for %s: %v", ev.TaskID(), err)
		}
		return
	}
	apply(ev, ev.Sanitized(), ids, otherOpen)
}

// ReconcileTaskProgress resolves confirmed Inbox targets for one open task progress event
// (strictly excluding suggested and rejected links) and passes sanitized metadata to apply.
func ReconcileTaskProgress(
	ctx context.Context,
	store platform.Store,
	logf func(string, ...any),
	ev TerminalEvent,
	extraItemIDs []string,
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string),
) {
	if !ev.Valid() || !ev.IsProgress() || apply == nil {
		return
	}
	ids, err := CollectConfirmedTerminalTargets(ctx, store, ev.TaskID(), ev.LegacyInboxItem(), extraItemIDs)
	if err != nil {
		if logf != nil {
			logf("inbox: resolve confirmed items for task progress %s: %v", ev.TaskID(), err)
		}
		return
	}
	if len(ids) == 0 {
		return
	}
	apply(ev, ev.SanitizedProgress(), ids)
}

// ReconcileAllTerminalTasks resolves confirmed links from openIDs and extraPairs pointing to tasks in
// terminalEvents and settles each terminal task in deterministic task-ID order.
func ReconcileAllTerminalTasks(
	ctx context.Context,
	store platform.Store,
	reader func(context.Context, []string) ([]db.InboxTodoLink, error),
	logf func(string, ...any),
	openIDs []string,
	extraPairs [][2]string,
	terminalEvents map[string]TerminalEvent,
	unresolved func(excludeTaskID string) (func(string) bool, map[string][]string),
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool),
) {
	if len(terminalEvents) == 0 || (len(openIDs) == 0 && len(extraPairs) == 0) {
		return
	}
	byTask, err := confirmedTasksByInboxItems(ctx, reader, openIDs,
		func(id string) bool {
			ev, ok := terminalEvents[id]
			return ok && (!ev.IsPersonal() || ev.IsDone())
		},
		func(id string) bool { return !terminalEvents[id].IsPersonal() },
	)
	if err != nil {
		if logf != nil {
			logf("inbox: read confirmed links for terminal tasks: %v", err)
		}
		return
	}
	if byTask == nil {
		byTask = map[string][]string{}
	}
	for _, pair := range extraPairs {
		if ev, ok := terminalEvents[pair[0]]; ok && (!ev.IsPersonal() || ev.IsDone()) {
			MergeTaskCandidateMap(ctx, store, byTask, pair[0], pair[1])
		}
	}
	for _, taskID := range slices.Sorted(maps.Keys(byTask)) {
		ev := terminalEvents[taskID]
		if ev.IsPersonal() && !ev.IsDone() {
			continue
		}
		ids := byTask[taskID]
		slices.Sort(ids)
		unresFn, backlinks := unresolved(taskID)
		otherOpen, err := UnresolvedOtherTasksForItems(ctx, store, reader, ids, taskID, unresFn, backlinks)
		if err != nil {
			if logf != nil {
				logf("inbox: check other open tasks for %s: %v", taskID, err)
			}
			continue
		}
		apply(ev, ev.Sanitized(), ids, otherOpen)
	}
}
