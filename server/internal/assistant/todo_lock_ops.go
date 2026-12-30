package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The to-do book's operations for the features outside the work domain: Agents and computers, conversations and
// directions, channels, code hosts and the self-check. Each takes mu itself, once, and answers with values of its own:
// no row, index or lock leaves it, and no code of the feature that asks runs under it.

// ---- One session's to-dos.

func (b *todoBook) supervisionStatus(key [2]string) (supervised, loaded bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.ActiveSupervision(b.loaded, b.activeBySession, b.todos, key)
}

func (b *todoBook) turnSupervised(key [2]string, start time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.TurnSupervised(b.activeBySession, b.todos, key, start)
}

// closedWork: see todobook.ClosedWork.
func (b *todoBook) closedWork(key [2]string) (bound bool, state string, rounds []string, latest time.Time) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.ClosedWork(b.activeBySession, b.todos, key)
}

// activeTodoID is the open to-do session key works for, "" when there is none.
func (b *todoBook) activeTodoID(key [2]string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.activeBySession[key]
}

// workOwnerID: see todobook.WorkOwner.
func (b *todoBook) workOwnerID(key [2]string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.WorkOwner(b.activeBySession, b.todos, key)
}

// activeTodo is the open to-do session key works for, or the one whose follow-up did not start.
func (b *todoBook) activeTodo(key [2]string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.todos[b.activeBySession[key]]
	if t == nil || t.DoneAt != nil && !t.FollowUpStartFailed() {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// lastClosedTask: see todobook.LastClosedTask.
func (b *todoBook) lastClosedTask(key [2]string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.copyLocked(todobook.LastClosedTask(b.todos, key))
}

// lastFinishedWork: see todobook.LastFinishedWork.
func (b *todoBook) lastFinishedWork(key [2]string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.copyLocked(todobook.LastFinishedWork(b.todos, key))
}

func (b *todoBook) copyLocked(id string) (Todo, bool) {
	t := b.todos[id]
	if t == nil {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// paneClaims: see todobook.PaneClaims.
func (b *todoBook) paneClaims(id string, key [2]string, linkedAt time.Time) (cwd string, linked bool, held []SessionRef) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.PaneClaims(b.todos, id, key, linkedAt)
}

// ---- Links and parties across the book.

func (b *todoBook) knownSessions() [][2]string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.KnownSessions(b.activeBySession, b.todos)
}

// agentLink is one Agent's link, with the to-do it is of and where that is filed.
type agentLink struct {
	TodoAgent
	todo, direction string
	directionStored bool
}

// agentLinks are every Agent link, and whether the book was loaded: one that was not may still hold rows.
func (b *todoBook) agentLinks() (links []agentLink, loaded bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.todos {
		for _, a := range t.Agents {
			a.ReleasedAt, a.DismissedAt = todobook.OwnCopy(a.ReleasedAt), todobook.OwnCopy(a.DismissedAt)
			links = append(links, agentLink{TodoAgent: a, todo: t.ID, direction: t.DirectionID, directionStored: t.DirectionStored})
		}
	}
	return links, b.loaded
}

// todoParties are the conversations a to-do names: the one that opened it and the one that supervises it ("" none).
type todoParties struct {
	todo, origin, supervisor string
	open, cancelled          bool
}

func (b *todoBook) parties() []todoParties {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]todoParties, 0, len(b.todos))
	for id, t := range b.todos {
		out = append(out, todoParties{todo: id, origin: t.Origin, supervisor: t.LedBy(), open: t.DoneAt == nil, cancelled: t.Cancelled()})
	}
	return out
}

func (b *todoBook) responsibleSessions() []SessionRef {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.ResponsibleSessions(b.todos)
}

// archiveInputs are the archive's to-do facts and the sessions that work for an open to-do, of one state of the book.
func (b *todoBook) archiveInputs() ([]archiveread.TodoLinkInput, map[[2]string]bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	active := make(map[[2]string]bool, len(b.activeBySession))
	for key := range b.activeBySession {
		active[key] = true
	}
	return todobook.ArchiveInputs(b.todos), active
}

func (b *todoBook) worktreeOccupied(machine, path string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.WorktreeOccupied(b.todos, machine, path)
}

func (b *todoBook) reviewsIn(machine, cwd string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.ReviewsIn(b.todos, machine, cwd)
}

// highlights are the open to-dos that are not quiet, and which of them each session works for.
func (b *todoBook) highlights(now time.Time) (map[string]highlightsTodoInfo, map[[2]string]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	byID := make(map[string]highlightsTodoInfo, len(b.todos))
	for id, t := range b.todos {
		if t == nil || t.DoneAt != nil || t.Quiet {
			continue
		}
		byID[id] = highlightsTodoInfo{
			title:       strings.TrimSpace(t.Title),
			urgent:      t.Urgent(now),
			directionID: strings.TrimSpace(t.DirectionID),
		}
	}
	bySession := make(map[[2]string]string, len(b.activeBySession))
	for key, id := range b.activeBySession {
		if _, ok := byID[id]; ok {
			bySession[key] = id
		}
	}
	return byID, bySession
}

// ---- To-dos picked by one feature's rule, each a copy.

// copyTodos copies the rows keep picks, so a row that is not asked for costs nothing. keep is a rule of the row alone.
func copyTodos(rows map[string]*Todo, keep func(*Todo) bool) []Todo {
	var out []Todo
	for _, t := range rows {
		if t != nil && keep(t) {
			out = append(out, copyTodoLocked(t))
		}
	}
	return out
}

func followsClubRun(t *Todo) bool {
	return t != nil && t.DoneAt == nil && t.ExternalRun != nil && t.ExternalRun.Source == clubAgentRunSource
}

// clubRun is the open to-do that follows personal Agent session key.
func (b *todoBook) clubRun(key string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.todos {
		if followsClubRun(t) && string(t.ExternalRun.RunID) == key {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

// clubRunIDs are the open to-dos that follow a personal Agent run.
func (b *todoBook) clubRunIDs() (ids []string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.todos {
		if followsClubRun(t) {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// todoInThread is the to-do bound to th, open or done.
func (b *todoBook) todoInThread(th TodoThread) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, t := range b.todos {
		if t.Thread != nil && sameThread(*t.Thread, th) {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

func (b *todoBook) topicTasks() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.todos, func(t *Todo) bool { return t.FollowsTopic() })
}

func (b *todoBook) linkedPRTasks(now time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.todos, func(t *Todo) bool { return t.FollowsLinkedPRs(now) })
}

func (b *todoBook) polledPRTasks(now time.Time) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.todos, func(t *Todo) bool { return t.PollsPRs(now) })
}

// recoveryTasks are what a compacted conversation is reminded of: a worker's own to-do, else those in session's scope.
func (b *todoBook) recoveryTasks(session string, main bool, worker string, isWorker bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.todos, func(t *Todo) bool { return isWorker && t.ID == worker || !isWorker && t.InScope(session, main) })
}

// segmentTasks are the to-dos in session's scope that no hidden conversation is a party to.
func (b *todoBook) segmentTasks(session string, hidden map[string]bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.todos, func(t *Todo) bool { return t.InSegmentScope(session, hidden) })
}

// handoffTasks: see todobook.Todo.HandedOverWith.
func (b *todoBook) handoffTasks(id string) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return copyTodos(b.todos, func(t *Todo) bool { return t.HandedOverWith(id) })
}

// unsupervisedIn are the ids of direction's to-dos still going on that nobody supervises.
func (b *todoBook) unsupervisedIn(direction string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []string
	for _, t := range b.todos {
		if t != nil && t.UnsupervisedIn(direction) {
			out = append(out, t.ID)
		}
	}
	return out
}

// leaderTasks are the tasks leads supervise that were reviewed at or after from, or all of them, and the generation
// they were read at. With canSkip a book still at skipGen is skipped: a review is put in and the generation moved in
// one turn of the lock, so a generation read under it cannot miss one half put in.
func (b *todoBook) leaderTasks(leads []string, all bool, from time.Time, canSkip bool, skipGen uint64) (tasks []Todo, gen uint64, skipped bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if gen = b.gen.Load(); canSkip && gen == skipGen {
		return nil, gen, true
	}
	return copyTodos(b.todos, func(t *Todo) bool { return t.ReviewedFor(leads, all, from) }), gen, false
}

// ---- The self-check and the counts.

func (b *todoBook) mergeRecords() []prfacts.MergedRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.MergeRecords(b.todos)
}

type stalledTask struct {
	id, title, state string // state is the ledger's: parked, needs_user or pending_review
	since            time.Time
}

func (b *todoBook) stalledTasks() []stalledTask {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []stalledTask
	for _, t := range b.todos {
		if t == nil {
			continue
		}
		if since, ok := t.StalledSince(); ok {
			out = append(out, stalledTask{id: t.ID, title: t.Title, state: t.Supervision.State, since: since})
		}
	}
	return out
}

func (b *todoBook) reviewsEndedIn(since, until time.Time) []AutoReview {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.ReviewsEndedIn(b.todos, since, until)
}

type efficiencySample struct {
	todoID  string
	sample  selfcheck.TodoSample
	readPRs bool // it finished or was reviewed within the window, so its repositories count
}

// efficiencySamples are the throughput samples of every to-do but the concerns; the window is [since, until).
func (b *todoBook) efficiencySamples(since, until time.Time) []efficiencySample {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]efficiencySample, 0, len(b.todos))
	for _, t := range b.todos {
		if t != nil && !t.IsConcern() {
			out = append(out, efficiencySampleOf(t, since, until))
		}
	}
	return out
}

func efficiencySampleOf(t *Todo, since, until time.Time) efficiencySample {
	probe := t.IsProbe()
	sample := selfcheck.NewTodoSample(probe)
	readPRs := false
	if t.DoneAt != nil && !t.DoneAt.IsZero() && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "" {
		sample = sample.WithCompleted(*t.DoneAt)
		readPRs = !probe && !t.DoneAt.Before(since) && t.DoneAt.Before(until)
	}
	if t.Supervision != nil && t.Supervision.AutoReview != nil {
		ar := t.Supervision.AutoReview
		at := ar.StartedAt
		if ar.EndedAt != nil && !ar.EndedAt.IsZero() {
			at = *ar.EndedAt
		}
		rProbe := probeDir(ar.Cwd) || probeDir(ar.RepoRoot)
		rState := assistantwire.AutoReviewRunState(ar.State)
		sample = sample.WithAutoReview(at, rProbe, rState, ar.Outcome, ar.Blocking)
		if !readPRs && !probe && !rProbe && !at.IsZero() && !at.Before(since) && at.Before(until) && selfcheck.IsValidTerminalReview(rState, ar.Outcome, ar.Blocking) {
			readPRs = true
		}
	}
	if readPRs {
		urls := make([]string, 0, 2+len(t.PRs)+len(t.OtherPRs))
		urls = append(urls, t.PRURL)
		urls = append(urls, t.PRs...)
		if t.PRStatus != nil {
			urls = append(urls, t.PRStatus.URL)
		}
		for _, p := range t.OtherPRs {
			urls = append(urls, p.URL)
		}
		for _, a := range registeredDeliverables(*t) {
			urls = append(urls, a.URL)
		}
		texts := []string{t.Notes, t.DoneReason}
		if t.Check != nil {
			texts = append(texts, t.Check.Reason)
		}
		if t.Supervision != nil && t.Supervision.Progress != nil {
			p := t.Supervision.Progress
			texts = append(texts, p.Text, p.Detail)
			texts = append(texts, p.Evidence...)
		}
		sample = sample.WithURLs(urls...).WithTexts(texts...)
	}
	return efficiencySample{todoID: t.ID, sample: sample, readPRs: readPRs}
}

// coldCandidates are the to-dos whose lifecycle the light count asks the store for.
func (b *todoBook) coldCandidates(now time.Time) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return traytell.ColdLifecycleCandidates(len(b.todos), now, func(yield func(string, bool, *time.Time)) {
		for _, t := range b.todos {
			if t != nil {
				yield(t.ID, t.ClosedForGood(), t.DoneAt)
			}
		}
	})
}

// liveTodos is what the light count reads of one state of the book: the rows it lists, their ids, how many closed ones
// it leaves out, and the count, asked after the lock is gone, of those the book does not keep.
type liveTodos struct {
	rows        []listedTodo
	ids         map[string]bool
	coldDone    int
	countAbsent func(context.Context) (int, error)
}

func (b *todoBook) liveTodos(now time.Time, nonClosed map[string]string) liveTodos {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := liveTodos{countAbsent: b.window.ColdCountLocked()}
	out.ids, out.coldDone = traytell.SelectLiveIDs(len(b.todos), now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		for _, t := range b.todos {
			if t != nil {
				yield(t.ID, traytell.CanonicalClosed(nonClosed[t.ID], t.ClosedForGood()), t.DoneAt, t.Origin, len(t.Agents) > 0, t.PartOf, t.After)
			}
		}
	})
	out.rows = make([]listedTodo, 0, len(out.ids))
	for id := range out.ids {
		if t := b.todos[id]; t != nil {
			out.rows = append(out.rows, listedTodo{Todo: formatOwnedTodo(copyTodoLocked(t)), hasChildren: len(b.childrenByTodo[id]) > 0})
		}
	}
	return out
}

// ---- The book's own caches: what they keep is read again, under mu, only when the generation moved.

// supersededCutoffs maps the book to fleetstate's cutoff rule. Every reader of a generation shares the map.
func (b *todoBook) supersededCutoffs(now time.Time) map[[2]string]time.Time {
	return b.cutoffs.Read(b.gen.Load(), now, func(read func(uint64, map[string]*Todo)) {
		b.mu.RLock()
		defer b.mu.RUnlock()
		read(b.gen.Load(), b.todos)
	}, func(t *Todo) fleetstate.OwnedTask {
		agents := make([]fleetstate.OwnedAgent, len(t.Agents))
		for i, a := range t.Agents {
			agents[i] = fleetstate.NewOwnedAgentAt(a.MachineID, a.SessionID, a.ReleasedAt, a.DismissedAt)
		}
		return fleetstate.NewOwnedTaskAt(t.ClosedForGood(), t.DoneAt, agents)
	})
}

// briefingHolds reads which decisions are held for a briefing, and answers by to-do id from what it read. It is asked
// before mu is taken, never under it (#39237), and only when a cached answer is out of date.
type briefingHolds func() func(todo string) (held bool, until time.Time)

func (b *todoBook) originWork(now time.Time, holds briefingHolds) map[string]proto.WorkState {
	return b.workCache.TodoWorkCached(now, b.gen.Load(), b.workSource(holds))
}

// decorateWork writes the to-do work each listed conversation opened; linked are the children the fold already counts.
func (b *todoBook) decorateWork(list []proto.Session, now time.Time, holds briefingHolds, linked map[string]proto.SessionChildren) {
	b.workCache.DecorateCached(list, now, b.gen.Load(), b.workSource(holds), linked)
}

func (b *todoBook) supervises(session string, holds briefingHolds) bool {
	return b.workCache.Supervising(session, b.gen.Load(), b.workSource(holds))
}

func (b *todoBook) workSource(holds briefingHolds) func(func(uint64, convworkapply.TodoSource)) {
	return func(fill func(uint64, convworkapply.TodoSource)) {
		held := holds()
		b.mu.RLock()
		defer b.mu.RUnlock()
		fill(b.gen.Load(), func(yield convworkapply.TodoYield) {
			for _, t := range b.todos {
				if t == nil {
					continue
				}
				h, until := held(t.ID)
				yield(supervisorOf(*t), t.Origin, t.DoneAt, t.StartError, t.WaitState, t.DoneBy, t.CancelledAt, t.Phase, t.Supervision.StateOf(*t), h, until)
			}
		})
	}
}

func (b *todoBook) sessionIndex() fleetinventory.TodoIndexSnapshot {
	return b.indexCache.Snapshot(b.gen.Load(), b.indexSource)
}

// reviewers are the review sessions linked to the to-dos and those of keys, which are the explicit reviews at rev.
func (b *todoBook) reviewers(rev uint64, keys map[[2]string]bool) map[[2]string]bool {
	return b.indexCache.Reviewers(b.gen.Load(), rev, keys, b.indexSource)
}

func (b *todoBook) reviewersOn(machine string, rev uint64, keys map[[2]string]bool) map[string]bool {
	return b.indexCache.ReviewersForMachine(b.gen.Load(), rev, machine, keys, b.indexSource)
}

func (b *todoBook) indexSource(fill func(uint64, func() fleetinventory.TodoIndexSnapshot)) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	fill(b.gen.Load(), b.buildIndexLocked)
}

func (b *todoBook) buildIndexLocked() fleetinventory.TodoIndexSnapshot {
	return todobook.TodoIndexSnapshot(b.todos)
}

// ---- Writes. The store has the row already, or the value is kept in memory only; the caller publishes the change.

// setOrigin moves to-do id to conversation origin. Every other writer that takes a stored row leaves the origin alone.
func (b *todoBook) setOrigin(id, origin string) {
	b.mu.Lock()
	defer b.unlockMutated(id)
	if t := b.todos[id]; t != nil {
		t.Origin = origin
	}
}

// setProgressLine puts line on to-do id's progress while that is still the report made at at, and says whether it was.
// The ledger is replaced, not edited: readers may hold the one before.
func (b *todoBook) setProgressLine(id string, at time.Time, line string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.todos[id]
	if t == nil || t.Supervision == nil || t.Supervision.Progress == nil || !t.Supervision.Progress.At.Equal(at) {
		return false
	}
	v := t.Supervision.Clone()
	v.Progress.Line = line
	t.Supervision = v
	return true
}

// setFollowedPRs takes the earlier PRs of the stage st, which name no session and move no lifecycle.
func (b *todoBook) setFollowedPRs(id string, st stages.TodoStage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t := b.todos[id]; t != nil {
		t.PRs, t.OtherPRs = st.PRs, st.OtherPRFacts()
	}
}

func (b *todoBook) setStage(id string, st stages.TodoStage) {
	b.mu.Lock()
	defer b.unlockMutated(id)
	if t := b.todos[id]; t != nil {
		t.Stage, t.PRURL, t.PRs, t.StageKind, t.StageVerified = st.Stage, st.PR, st.PRs, st.Kind, st.Verified
		t.PRStatus, t.OtherPRs = st.PRStatus, st.OtherPRFacts()
		t.Delivery = st.Delivery
		applyRuntime(st, t)
	}
}
