package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskObservation is what a process or its connection just learned about its background tasks: a list read, a list it
// reported or an event of one task. applyLocked puts it into p's inventory and says whether the conversation's record
// takes the list. current: p is its conversation's process; kept: p waits for the next connection. p.mu is held.
type TaskNews interface {
	applyLocked(p *Process, current, kept bool) (save bool)
}

// Observe has p take in o, and returns its list after it and whether the conversation's record takes that.
func (p *Process) Observe(o TaskNews, current, kept bool) (tasks []string, save bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	save = o.applyLocked(p, current, kept)
	return slices.Clone(p.tasks), save
}

// ToldTasks is p's list; told: p has reported one, or a Stop ended what it ran.
func (p *Process) ToldTasks() (tasks []string, told bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.tasks), p.tasksObserved || p.tasks != nil || p.turnInterrupted
}

// TasksStopped: the Stop that was to end p's tasks (stopsTasks) is over. ended: they and p's turn went with it.
func (p *Process) TasksStopped(ended bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.taskStopPending.Store(false)
	if ended {
		p.turnInterrupted = true
		p.forgetTaskInventoryLocked()
	}
}

func (p *Process) ForgetTaskInventory() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forgetTaskInventoryLocked()
}

func (p *Process) forgetTaskInventoryLocked() {
	p.tasks, p.taskDetails = nil, nil
	p.taskTracker.Reset()
	p.invalidateUpdateTasksLocked()
}

// InvalidateUpdateTasks has the next look read the inventory again, whatever was reported.
func (p *Process) InvalidateUpdateTasks() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.invalidateUpdateTasksLocked()
}

func (p *Process) invalidateUpdateTasksLocked() {
	p.tasksObserved = false
	p.tasksRevision++
}

// tasksEmptyLocked: p said that nothing runs, and no read is on its way.
func (p *Process) tasksEmptyLocked() bool {
	return p.tasksObserved && len(p.tasks) == 0 && p.tasksSyncDone == nil
}

// ObservedTasks is p's list and its revision once p reported one.
func (p *Process) ObservedTasks() (tasks []string, revision uint64, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.tasksObserved {
		return nil, p.tasksRevision, errors.New("runtime background inventory has not been explicitly observed")
	}
	return slices.Clone(p.tasks), p.tasksRevision, nil
}

// backgroundTaskDetailsLocked is what is known of each task of p's list; one known by its description alone is a shell.
func (p *Process) backgroundTaskDetailsLocked() []proto.BackgroundTask {
	if len(p.tasks) == 0 {
		return nil
	}
	if slices.EqualFunc(p.taskDetails, p.tasks, func(d proto.BackgroundTask, task string) bool { return d.Description == task }) {
		return slices.Clone(p.taskDetails)
	}
	out := make([]proto.BackgroundTask, len(p.tasks))
	for i, task := range p.tasks {
		out[i] = proto.BackgroundTask{Kind: proto.BackgroundTaskKindShell, Description: task}
	}
	return out
}

// BeginTaskSync asks for a read of p's inventory; start: no reader runs, the caller starts one (nextTaskRead). done closes
// once no read is asked for any more, nil for a stopped process. supersede: a read under way does not count.
func (p *Process) BeginTaskSync(supersede bool) (done <-chan struct{}, start bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopFlag.Load() {
		return nil, false
	}
	if p.tasksSyncDone == nil {
		p.tasksSyncDone = make(chan struct{})
		return p.tasksSyncDone, true
	}
	p.tasksSyncAgain = true
	if supersede {
		p.tasksRevision++
	}
	return p.tasksSyncDone, false
}

// NextTaskRead is the revision p's reader reads at. False ends the reader: it was the first or asked for again no more,
// and whoever waits goes on.
func (p *Process) NextTaskRead(first bool) (revision uint64, more bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.stopFlag.Load() && (first || p.tasksSyncAgain) {
		p.tasksSyncAgain = false
		return p.tasksRevision, true
	}
	close(p.tasksSyncDone)
	p.tasksSyncDone, p.tasksSyncAgain = nil, false
	return 0, false
}

// AwaitTaskSync waits for done and says whether p's inventory is known then, with no other read on its way.
func (p *Process) AwaitTaskSync(ctx context.Context, done <-chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		p.mu.Lock()
		defer p.mu.Unlock()
		return ctx.Err() == nil && p.tasksObserved && p.tasksSyncDone == nil
	case <-ctx.Done():
		return false
	}
}

// StaleInventory: p is an idle Codex process whose background terminals may have ended unnoticed (the app-server does not
// say so). done is the read already on its way. retiring: before its conversation's segment ends, where an empty list
// must have been read; else observe says whether one is wanted.
func (p *Process) StaleInventory(retiring, observe bool) (done <-chan struct{}, stale bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cx == nil || p.busy || p.compacting || !p.Alive() {
		return nil, false
	}
	if retiring {
		return p.tasksSyncDone, !p.manual && !p.tasksEmptyLocked()
	}
	return p.tasksSyncDone, p.tasksSyncDone != nil || len(p.tasks) > 0 || observe && !p.tasksObserved
}

// taskListRead is a completed read of the background terminals, asked for at revision.
type taskListRead struct {
	revision           uint64
	tasks              []string
	err                error
	committed, changed bool
}

func NewTaskListRead(revision uint64, tasks []string, err error) *taskListRead {
	return &taskListRead{revision: revision, tasks: slices.Clone(tasks), err: err}
}

// Outcome is whether the read counted, and whether other tasks run than were known.
func (r *taskListRead) Outcome() (committed, changed bool) { return r.committed, r.changed }

func (r *taskListRead) applyLocked(p *Process, current, kept bool) bool {
	if !(current || kept) || p.stopFlag.Load() || p.tasksRevision != r.revision || p.tasksCleaning != 0 || p.taskStopPending.Load() {
		return false
	}
	r.committed = true
	p.tasksObserved = r.err == nil
	p.tasksRevision++
	if r.err == nil {
		r.changed = !slices.Equal(p.tasks, r.tasks)
		p.tasks, p.taskDetails = slices.Clone(r.tasks), subagentlife.MergeDetails(p.taskDetails, r.tasks, time.Now().UTC())
	}
	return current && r.err == nil
}

// taskSnapshot is the list a background_tasks_changed event carried. An absent, null or malformed one is no empty list:
// p keeps what it had, so it cannot erase work that is seen to run. p takes the list even when its conversation went on
// without it; only the current process's list is recorded.
type taskSnapshot struct {
	raw     json.RawMessage
	now     time.Time
	tasks   []string
	changed bool
	err     error
}

func NewTaskSnapshot(raw json.RawMessage) *taskSnapshot {
	return &taskSnapshot{raw: raw, now: time.Now().UTC()}
}

// Outcome is the list, whether it is another one than was known, and why it is none.
func (s *taskSnapshot) Outcome() (tasks []string, changed bool, err error) {
	return s.tasks, s.changed, s.err
}

func (s *taskSnapshot) applyLocked(p *Process, current, _ bool) bool {
	var incoming []proto.BackgroundTask
	s.tasks, incoming, s.err = p.taskTracker.ApplySnapshot(s.raw, p.taskDetails, s.now)
	if s.err != nil {
		p.invalidateUpdateTasksLocked()
		return false
	}
	s.changed = !slices.Equal(p.tasks, s.tasks)
	p.tasks, p.taskDetails, p.tasksObserved, p.lastActive = slices.Clone(s.tasks), incoming, true, s.now
	p.tasksRevision++
	return current
}

// taskEvent is one task_started, task_updated or task_notification line (#29494).
type taskEvent struct {
	subtype          string
	line             []byte
	now              time.Time
	handled, changed bool
}

func NewTaskEvent(subtype string, line []byte) *taskEvent {
	return &taskEvent{subtype: subtype, line: line, now: time.Now().UTC()}
}

// Outcome is whether the event was about a task, and whether other tasks run since.
func (e *taskEvent) Outcome() (handled, changed bool) { return e.handled, e.changed }

func (e *taskEvent) applyLocked(p *Process, current, _ bool) bool {
	var tasks []string
	var details []proto.BackgroundTask
	tasks, details, e.handled, e.changed = p.taskTracker.ApplyStreamEvent(e.subtype, e.line, p.backgroundTaskDetailsLocked(), e.now)
	if !e.handled {
		return false
	}
	p.tasks, p.taskDetails, p.lastActive = tasks, details, e.now
	p.tasksRevision++
	return current
}

// SyncClaudeTasks asks a running Claude process for its background tasks when it has reported none (#3495). Claude Code
// sends background_tasks_changed only when the set changes, never at start, and answers a repeated initialize control
// request with the current set right behind its success, an empty one included (its schema; 2.1.311). The node sends no
// initialize of its own, so the first one here is not a repeat: it asks twice. A CLI that predates the snapshot sends
// nothing, which leaves the set unknown.
func (p *Process) SyncClaudeTasks(ctx context.Context) { p.askClaudeTasks(ctx, false) }

// RefreshClaudeTasks is syncClaudeTasks for a list that may be stale: the event that cleared it was missed in a long-lived
// conversation (#20009). A CLI that cannot answer leaves the list as it was, so it keeps protecting the process. It
// returns how many tasks p has then.
func (p *Process) RefreshClaudeTasks(ctx context.Context) int {
	p.askClaudeTasks(ctx, true)
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tasks)
}

func (p *Process) askClaudeTasks(ctx context.Context, again bool) {
	if p.stdin == nil || !p.Alive() {
		return // no process to ask
	}
	look := func() (observed bool, revision uint64) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.tasksObserved, p.tasksRevision
	}
	for range 2 {
		observed, revision := look()
		if observed && !again {
			return
		}
		if err := p.Control(ctx, map[string]any{"subtype": "initialize"}); err != nil {
			return
		}
		deadline := time.Now().Add(ClaudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			if _, now := look(); now != revision {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// foregroundLocked reports what holds p besides background tasks: busy for a turn, a pending ask or held input, and
// compacting for a compaction. Caller holds p.mu.
func (p *Process) foregroundLocked() (busy, compacting bool) {
	busy = p.busy || slices.ContainsFunc(p.written, p.holdsLocked)
	if p.cx != nil {
		p.cx.mu.Lock()
		busy = busy || p.cx.turnID != "" || len(p.cx.asks) > 0
		p.cx.mu.Unlock()
	}
	return busy, p.compacting || p.manual || p.releaseCompaction
}

// HoldsUp is what keeps a message from p at one moment: foregroundLocked, and its background tasks.
func (p *Process) HoldsUp() (busy, compacting bool, tasks []proto.BackgroundTask) {
	p.mu.Lock()
	defer p.mu.Unlock()
	busy, compacting = p.foregroundLocked()
	return busy, compacting, p.backgroundTaskDetailsLocked()
}

// OnlyReportedTasks: all that keeps p at work is a list of tasks it reported.
func (p *Process) OnlyReportedTasks() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.busy && !p.compacting && !p.manual && !slices.ContainsFunc(p.written, p.holdsLocked) && len(p.tasks) > 0 && p.tasksObserved
}
