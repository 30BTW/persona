package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What the extensions are told of the todos (#5279, docs/extensions/extensions.md "Events"): todo.changed when a todo is created,
// deleted, or its title, whether it is done, its supervisor (#3484) or its chat thread changes (each carries its kind:
// concern for one of the owner's concerns, #3561), and todo.decision for every decision written on
// one. The hub hands them only to the extensions that subscribed and were granted todos.read (extmgr/todo_events.go);
// this side only says what happened, and nothing is sent while the hub carries no extensions (todoEventPublisher), nor
// of a todo an extension is not shown (todoChangedFlush, todoSendEvents, #10941). One whose verdict cannot be told yet
// (todoUntold) is not dropped: it is judged again a while later (todoRetryAfter), and told once it can be.

// todoChangedSettle is how long a change waits for the rest: what happens to todos within it is told once, as the
// todos are at its end.
const todoChangedSettle = time.Second

// todoEventLimit bounds what waits to be handed to the hub and the todo.decision events that wait for their verdict
// (past it the oldest is dropped), and the todos whose todo.changed waits for its verdict (past it, by id, the rest is
// told nothing of what changed so far).
const todoEventLimit = 512

// todoRetryAfter is how long what waits for its verdict waits before it is judged again, doubled each time it still
// cannot be told, up to todoRetryMost.
const (
	todoRetryAfter = 30 * time.Second
	todoRetryMost  = 10 * time.Minute

	// todoChangedHeldKey and todoNoticesHeldKey persist waiting extension events across manager restarts (#12216).
	todoChangedHeldKey = "assistant.todo_changed_held"
	todoNoticesHeldKey = "assistant.todo_notices_held"
)

// todoRetryDelay is the wait before the tries-th judgement again (tries from 0).
func todoRetryDelay(tries int) time.Duration {
	d := todoRetryAfter
	for range min(tries, 8) {
		d *= 2
	}
	return min(d, todoRetryMost)
}

// todoEventPublisher is optional for in-process embedders. Production's BusHub publishes these two typed events; they
// never enter the public ws.broadcast path.
type todoEventPublisher interface {
	TodoEvent(event string, params any) error
}

func (b *BusHub) TodoEvent(event string, params any) error { return b.notifyHub(event, params) }

// todoMark is what a change of a todo is told by: what todo.changed carries and whether it is done.
type todoMark struct {
	title          string
	done           bool
	failed         bool
	bound          bool
	thread         TodoThread
	supervisor     string
	kind           string
	hasResponsible bool
	responsible    TodoResponsible
	hasExternalRun bool
	externalRun    assistantwire.TodoExternalRun
}

func markOf(t *Todo) todoMark {
	m := todoMark{title: t.Title, done: t.DoneAt != nil, failed: t.StartError != "", kind: t.Kind}
	if t.Supervision != nil {
		m.supervisor = t.Supervision.Supervisor
	}
	if t.Thread != nil {
		m.bound, m.thread = true, *t.Thread
	}
	if t.Responsible != nil {
		m.hasResponsible, m.responsible = true, *t.Responsible
	}
	if t.ExternalRun != nil {
		m.hasExternalRun, m.externalRun = true, *t.ExternalRun
	}
	return m
}

func (m todoMark) eventThread() *assistantwire.TodoEventThread {
	if !m.bound {
		return nil
	}
	return &assistantwire.TodoEventThread{
		Channel:  m.thread.Channel,
		ChatID:   assistantwire.TodoEventChatID(m.thread.ChatID),
		ThreadID: assistantwire.TodoEventThreadID(m.thread.ThreadID),
		Title:    m.thread.Title,
	}
}

func (m todoMark) eventResponsible() *assistantwire.TodoEventResponsible {
	if !m.hasResponsible {
		return nil
	}
	return &assistantwire.TodoEventResponsible{
		Kind:      assistantwire.TodoEventResponsibleKind(m.responsible.Kind),
		Name:      m.responsible.Name,
		MachineID: wireids.MachineID(m.responsible.MachineID),
		SessionID: wireids.SessionID(m.responsible.SessionID),
	}
}

func (m todoMark) eventExternalRun() *assistantwire.TodoEventExternalRun {
	if !m.hasExternalRun {
		return nil
	}
	return &assistantwire.TodoEventExternalRun{
		Source: m.externalRun.Source, RunID: m.externalRun.RunID, Status: m.externalRun.Status,
		Summary: m.externalRun.Summary, URL: m.externalRun.URL, UpdatedAt: m.externalRun.UpdatedAt,
	}
}

type savedTodoMark struct {
	Title          string                        `json:"title"`
	Done           bool                          `json:"done,omitempty"`
	Failed         bool                          `json:"failed,omitempty"`
	Bound          bool                          `json:"bound,omitempty"`
	Thread         TodoThread                    `json:"thread,omitzero"`
	Supervisor     string                        `json:"supervisor,omitempty"`
	Kind           string                        `json:"kind,omitempty"`
	HasResponsible bool                          `json:"has_responsible,omitempty"`
	Responsible    TodoResponsible               `json:"responsible,omitzero"`
	HasExternalRun bool                          `json:"has_external_run,omitempty"`
	ExternalRun    assistantwire.TodoExternalRun `json:"external_run,omitzero"`
}

func saveTodoMark(m todoMark) savedTodoMark {
	return savedTodoMark{
		Title:          m.title,
		Done:           m.done,
		Failed:         m.failed,
		Bound:          m.bound,
		Thread:         m.thread,
		Supervisor:     m.supervisor,
		Kind:           m.kind,
		HasResponsible: m.hasResponsible,
		Responsible:    m.responsible,
		HasExternalRun: m.hasExternalRun,
		ExternalRun:    m.externalRun,
	}
}

func (m savedTodoMark) mark() todoMark {
	return todoMark{
		title:          m.Title,
		done:           m.Done,
		failed:         m.Failed,
		bound:          m.Bound,
		thread:         m.Thread,
		supervisor:     m.Supervisor,
		kind:           m.Kind,
		hasResponsible: m.HasResponsible,
		responsible:    m.Responsible,
		hasExternalRun: m.HasExternalRun,
		externalRun:    m.ExternalRun,
	}
}

type savedTodoChanged struct {
	ID    string         `json:"id"`
	Known bool           `json:"known,omitempty"`
	Was   *savedTodoMark `json:"was,omitempty"`
	Gone  *Todo          `json:"gone,omitempty"`
}

type savedTodoNotice struct {
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

type todoNotice struct {
	event  string
	params any
}

type queuedTodoNotice struct {
	todoNotice
	held bool // true while backed by todoNoticesHeldKey; cleared once resolved
}

// todoEvents is what the todos have waiting to be told to the hub. marks is the todos as the extensions were last told
// of them (nil until the todos are loaded: nothing is told of the todos as they were found).
type todoEvents struct {
	mu       sync.Mutex // marks, armed, gone, retryArmed, retries, changedSaved, changedRetryPending
	marks    map[string]todoMark
	armed    bool            // a flush is scheduled
	gone     map[string]Todo // the todos deleted since the last flush read the todos, as they last were (todoGone)
	flushing sync.Mutex
	after    func(d time.Duration, f func()) // tests replace the timer

	// retryArmed: a flush is scheduled for the todos left untold (todoRetried), retries the ones in a row so far
	// (todoRetryDelay); a change in between is still told after todoChangedSettle.
	retryArmed          bool
	retries             int
	changedSaved        bool                        // todoChangedHeldKey holds waiting entries to clear once resolved
	changedRetryPending bool                        // held todo.changed entries were restored and need arming once s.todos.mu unlocks
	heldChanged         map[string]savedTodoChanged // currently held todo.changed entries by todo ID
	changedSaveMu       sync.Mutex                  // serializes PutSetting writes to todoChangedHeldKey

	qmu     sync.Mutex // pending, running, dropped, held, heldArmed, heldTries, heldLoaded
	pending []queuedTodoNotice
	running bool
	dropped bool // the log has said events are dropped, and the queue has not been empty since
	// held are the todo.decision / leader.report events whose verdict could not be told, in order, judged again once
	// heldArmed's wait is over (todoHold); heldTries how many times in a row they were (todoRetryDelay).
	held       []todoNotice
	heldArmed  bool
	heldTries  int
	heldLoaded bool
	heldSaveMu sync.Mutex // serializes PutSetting writes to todoNoticesHeldKey
}

func (e *todoEvents) later(d time.Duration, f func()) {
	if e.after != nil {
		e.after(d, f)
		return
	}
	time.AfterFunc(d, f)
}

func (s *Service) todoEventsOn() bool {
	_, ok := s.hub.(todoEventPublisher)
	return ok
}

// todoMarksBaseline takes the todos as they were loaded for what the extensions are told of them; the loader holds the
// todos' lock. Any todo.changed entries held across a manager restart are overlaid here so no flush runs before they
// are in place; armRecoveredTodoChanged schedules their retry once the todos' lock is released.
func (s *Service) todoMarksBaseline(todos map[string]*Todo) {
	marks := make(map[string]todoMark, len(todos))
	for id, t := range todos {
		marks[id] = markOf(t)
	}
	var (
		gone         map[string]Todo
		heldChanged  map[string]savedTodoChanged
		changedSaved bool
		retryPending bool
	)
	if s.todoEventsOn() {
		if saved := s.loadHeldTodoChanged(); len(saved) > 0 {
			changedSaved = true
			for _, h := range saved {
				if h.ID == "" {
					continue
				}
				retryPending = true
				if h.Known && h.Was != nil {
					marks[h.ID] = h.Was.mark()
				} else {
					delete(marks, h.ID)
				}
				if _, stillThere := todos[h.ID]; stillThere {
					h.Gone = nil
				} else if h.Gone != nil {
					if gone == nil {
						gone = map[string]Todo{}
					}
					gone[h.ID] = *h.Gone
				}
				if heldChanged == nil {
					heldChanged = map[string]savedTodoChanged{}
				}
				heldChanged[h.ID] = h
			}
		}
	}
	e := &s.tevents
	e.mu.Lock()
	e.marks = marks
	if len(gone) > 0 {
		if e.gone == nil {
			e.gone = gone
		} else {
			for id, t := range gone {
				if _, exists := e.gone[id]; !exists {
					e.gone[id] = t
				}
			}
		}
	}
	if len(heldChanged) > 0 {
		e.heldChanged = heldChanged
	}
	if changedSaved {
		e.changedSaved = true
	}
	if retryPending {
		e.changedRetryPending = true
	}
	e.mu.Unlock()
}

func (s *Service) armRecoveredTodoChanged() {
	if !s.todoEventsOn() {
		return
	}
	e := &s.tevents
	e.mu.Lock()
	arm := e.changedRetryPending
	e.changedRetryPending = false
	e.mu.Unlock()
	if arm {
		s.todoRetried(true)
	}
}

func (s *Service) loadHeldTodoChanged() []savedTodoChanged {
	st := s.store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	var saved []savedTodoChanged
	ok, err := st.Setting(ctx, todoChangedHeldKey, &saved)
	if err != nil {
		s.logf("todos: load held todo.changed: %v", err)
		return nil
	}
	if !ok || len(saved) == 0 {
		return nil
	}
	if len(saved) > todoEventLimit {
		saved = saved[len(saved)-todoEventLimit:]
	}
	return saved
}

func sortedHeldTodoChangedLocked(held map[string]savedTodoChanged) []savedTodoChanged {
	if len(held) == 0 {
		return []savedTodoChanged{}
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]savedTodoChanged, 0, len(ids))
	for _, id := range ids {
		out = append(out, held[id])
	}
	return out
}

// saveHeldTodoChanged writes the currently held todo.changed entries; a clean flush with no prior saved entries skips
// storage altogether.
func (s *Service) saveHeldTodoChanged(held []savedTodoChanged) {
	st := s.store()
	if st == nil {
		return
	}
	e := &s.tevents
	e.changedSaveMu.Lock()
	defer e.changedSaveMu.Unlock()
	e.mu.Lock()
	if len(held) == 0 {
		e.heldChanged = nil
	} else {
		next := make(map[string]savedTodoChanged, len(held))
		for _, item := range held {
			if item.Gone == nil {
				if t, ok := e.gone[item.ID]; ok {
					cp := t
					item.Gone = &cp
				}
			}
			next[item.ID] = item
		}
		e.heldChanged = next
	}
	needWrite := len(e.heldChanged) > 0 || e.changedSaved
	snap := sortedHeldTodoChangedLocked(e.heldChanged)
	e.mu.Unlock()
	if !needWrite {
		return
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, todoChangedHeldKey, snap); err != nil {
		s.logf("todos: save held todo.changed: %v", err)
		return
	}
	e.mu.Lock()
	e.changedSaved = len(snap) > 0
	e.mu.Unlock()
}

// todoGonePersist attaches a deleted todo's snapshot to any already-held todo.changed entry immediately so a restart
// before the next flush still has evidence to judge the deletion.
func (s *Service) todoGonePersist(gone *Todo) {
	if !s.todoEventsOn() || gone == nil {
		return
	}
	st := s.store()
	if st == nil {
		return
	}
	e := &s.tevents
	e.changedSaveMu.Lock()
	defer e.changedSaveMu.Unlock()
	e.mu.Lock()
	item, ok := e.heldChanged[gone.ID]
	if !ok || item.Gone != nil {
		e.mu.Unlock()
		return
	}
	cp := *gone
	item.Gone = &cp
	e.heldChanged[gone.ID] = item
	snap := sortedHeldTodoChangedLocked(e.heldChanged)
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, todoChangedHeldKey, snap); err != nil {
		s.logf("todos: save held todo.changed: %v", err)
		return
	}
	e.mu.Lock()
	e.changedSaved = len(snap) > 0
	e.mu.Unlock()
}

// todoGone keeps todo t, which is being deleted, for the todo.changed that tells of it: todoChangedFlush judges it as
// it last was. The caller holds the todos' lock.
func (s *Service) todoGone(t *Todo) {
	if !s.todoEventsOn() {
		return
	}
	e := &s.tevents
	e.mu.Lock()
	if e.marks != nil {
		if e.gone == nil {
			e.gone = map[string]Todo{}
		}
		e.gone[t.ID] = copyTodoLocked(t)
	}
	e.mu.Unlock()
}

// todoChangedSoon is called whenever the todos changed ({"type":"todos"}): it schedules telling the extensions what
// differs from what they were told, once the changes of the next todoChangedSettle are in. Reading the differences from
// the todos themselves means no writer of a todo has to remember it.
func (s *Service) todoChangedSoon() {
	if !s.todoEventsOn() {
		return
	}
	e := &s.tevents
	e.mu.Lock()
	if e.armed || e.marks == nil {
		e.mu.Unlock()
		return
	}
	e.armed = true
	e.mu.Unlock()
	e.later(todoChangedSettle, s.todoChangedFlush)
}

func (s *Service) todoChangedFlush() {
	e := &s.tevents
	e.mu.Lock()
	e.armed = false // before the todos are read: a change from here on schedules the next flush
	e.mu.Unlock()
	s.todoFlush()
}

// todoFlush tells the extensions what differs from what they were told (todoChangedFlush, and todoRetried's retry).
func (s *Service) todoFlush() {
	e := &s.tevents
	e.flushing.Lock()
	defer e.flushing.Unlock()
	s.todos.mu.RLock()
	cur := make(map[string]todoMark, len(s.todos.todos))
	for id, t := range s.todos.todos {
		cur[id] = markOf(t)
	}
	s.todos.mu.RUnlock()
	e.mu.Lock()
	prev := e.marks
	e.marks = cur
	gone := map[string]Todo{}
	for id, t := range e.gone {
		if _, there := cur[id]; !there { // deleted before the todos were read: told now (or never known)
			gone[id] = t
			delete(e.gone, id)
		}
	}
	e.mu.Unlock()
	if prev == nil {
		return
	}
	ids := make([]string, 0, len(cur)+len(prev))
	for id := range cur {
		ids = append(ids, id)
	}
	for id := range prev {
		if _, ok := cur[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	// What is told is judged once, a deleted todo as it last was: nothing of a todo an extension is not shown. One whose
	// verdict cannot be told yet keeps what it was last told as its mark (a deleted one is kept to be judged as it last
	// was), so the next flush, which a retry brings, tells what changed since.
	var tell []string
	for _, id := range ids {
		if now, there := cur[id]; !there || now != prev[id] {
			tell = append(tell, id)
		}
	}
	if len(tell) == 0 {
		s.saveHeldTodoChanged(nil)
		s.todoRetried(false)
		return
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	verdicts := s.todoVerdicts(ctx, tell, gone, nil)
	cancel()
	untold, dropped, shown := 0, 0, []string(nil) // shown: of the deleted
	var heldChanged []savedTodoChanged
	for _, id := range ids {
		now, there := cur[id]
		was, known := prev[id]
		switch verdicts[id] {
		case todoHidden:
			continue
		case todoUntold:
			if untold++; untold > todoEventLimit {
				dropped++ // its mark is what it is now: nothing waits of it
				continue
			}
			item := savedTodoChanged{ID: id, Known: known}
			e.mu.Lock()
			if known {
				e.marks[id] = was
				m := saveTodoMark(was)
				item.Was = &m
			} else {
				delete(e.marks, id)
			}
			if t, ok := gone[id]; ok && !there {
				e.gone = fleetinventory.HoldGone(e.gone, gone, id, func(t *Todo) *string { return &t.PartOf })
				t = e.gone[id]
				item.Gone = &t
			} else if t, ok := e.gone[id]; ok {
				cp := t
				item.Gone = &cp
			}
			e.mu.Unlock()
			heldChanged = append(heldChanged, item)
			continue
		}
		switch {
		case there && !known:
			s.todoQueue(todoNotice{event: assistantwire.EventTodoChanged, params: assistantwire.TodoChangedEvent{
				ID: wireids.TodoID(id), Title: now.title, Thread: now.eventThread(), Done: now.done, Supervisor: now.supervisor, Kind: assistantwire.TodoChangedEventKind(now.kind),
				Responsible: now.eventResponsible(), ExternalRun: now.eventExternalRun(), What: assistantwire.TodoCreated}})
		case there && now != was:
			s.todoQueue(todoNotice{event: assistantwire.EventTodoChanged, params: assistantwire.TodoChangedEvent{
				ID: wireids.TodoID(id), Title: now.title, Thread: now.eventThread(), Done: now.done, Supervisor: now.supervisor, Kind: assistantwire.TodoChangedEventKind(now.kind),
				Responsible: now.eventResponsible(), ExternalRun: now.eventExternalRun(), What: assistantwire.TodoUpdated}})
		case !there:
			s.todoQueue(todoNotice{event: assistantwire.EventTodoChanged, params: assistantwire.TodoChangedEvent{
				ID: wireids.TodoID(id), Title: was.title, Thread: was.eventThread(), Done: was.done, Supervisor: was.supervisor, Kind: assistantwire.TodoChangedEventKind(was.kind),
				Responsible: was.eventResponsible(), ExternalRun: was.eventExternalRun(), What: assistantwire.TodoDeleted}})
			shown = append(shown, id)
		}
	}
	e.mu.Lock()
	for id := range gone { // one that was never told waits too, with a deleted one that waits for it
		if _, told := prev[id]; !told && len(e.gone) > 0 && verdicts[id] == todoUntold {
			e.gone = fleetinventory.HoldGone(e.gone, gone, id, func(t *Todo) *string { return &t.PartOf })
		}
	}
	e.mu.Unlock()
	ctx, cancel = context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	if err := s.todos.deleted.Told(ctx, s.store(), shown); err != nil {
		s.logf("todos: what names %d deleted todos stays untold: %v", len(shown), err)
	}
	if dropped > 0 {
		s.logf("todos: %d todos wait for their verdict: what changed of %d more is dropped", todoEventLimit, dropped)
	}
	s.saveHeldTodoChanged(heldChanged)
	s.todoRetried(untold > 0)
}

// todoRetried says whether a flush left a todo untold: if so, another flush judges it again after todoRetryDelay
// (a change's flush in between judges it too); if not, the next wait starts from todoRetryAfter again.
func (s *Service) todoRetried(untold bool) {
	e := &s.tevents
	e.mu.Lock()
	if !untold {
		e.retries = 0
		e.mu.Unlock()
		return
	}
	if e.retryArmed {
		e.mu.Unlock()
		return
	}
	delay := todoRetryDelay(e.retries)
	e.retries++
	e.retryArmed = true
	e.mu.Unlock()
	e.later(delay, func() {
		e.mu.Lock()
		e.retryArmed = false
		e.mu.Unlock()
		if s.runCtx().Err() == nil { // a manager that stopped judges nothing again
			s.todoFlush()
		}
	})
}

// todoDecisionEvent tells the extensions of a decision just written (every source: one that came from the todo's own
// thread carries source "thread", for an extension that would otherwise post it back to where it was said).
func (s *Service) todoDecisionEvent(row db.TodoDecisionRow) {
	if !s.todoEventsOn() {
		return
	}
	var m todoMark
	t, ok := s.todos.rowSnapshot(row.TodoID)
	if ok {
		m = markOf(&t)
	}
	if !ok {
		return
	}
	s.todoQueue(todoNotice{event: assistantwire.EventTodoDecision, params: assistantwire.TodoDecisionEvent{
		ID: wireids.TodoID(row.TodoID), Title: m.title, Thread: m.eventThread(),
		Decision: assistantwire.TodoEventDecision{
			ID: assistantwire.TodoEventDecisionID(row.ID), Question: row.Question, Choice: row.Choice, Reason: row.Reason,
			Source: row.Source, SupersedesID: assistantwire.TodoEventDecisionID(row.SupersedesID),
		}}})
}

func (b *todoBook) rowSnapshot(id string) (Todo, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.RowSnapshot(b.todos, id)
}

// todoQueue keeps the todos' writes independent of a slow or disconnected bus: one worker hands the hub what waits, in
// order. A todo.changed for a todo that has one waiting is merged into it (assistantwire.MergeTodoChanged), so a backlog
// is at most one a todo; past todoEventLimit the oldest is dropped, and the log says so (once, until the queue is empty
// again). Like the other extension events these are best effort.
func (s *Service) todoQueue(n todoNotice) {
	e := &s.tevents
	e.qmu.Lock()
	defer e.qmu.Unlock()
	if c, ok := n.params.(assistantwire.TodoChangedEvent); ok {
		for i, old := range e.pending {
			o, isChange := old.params.(assistantwire.TodoChangedEvent)
			if !isChange || o.ID != c.ID {
				continue
			}
			if merged, keep := assistantwire.MergeTodoChanged(o, c); keep {
				e.pending[i].params = merged
			} else {
				e.pending = slices.Delete(e.pending, i, i+1)
			}
			return
		}
	}
	if len(e.pending) >= todoEventLimit {
		e.pending = e.pending[1:]
		if !e.dropped {
			e.dropped = true
			s.logf("todos: the extensions are behind: the oldest of %d waiting todo events is dropped", todoEventLimit)
		}
	}
	e.pending = append(e.pending, queuedTodoNotice{todoNotice: n})
	if !e.running {
		e.running = true
		go s.todoSendEvents()
	}
}

func (s *Service) todoSendEvents() {
	publisher := s.hub.(todoEventPublisher)
	e := &s.tevents
	for {
		e.qmu.Lock()
		if len(e.pending) == 0 {
			e.running = false
			e.dropped = false
			e.qmu.Unlock()
			return
		}
		q := e.pending[0]
		e.pending = e.pending[1:]
		e.qmu.Unlock()
		n := q.todoNotice
		switch s.todoDecisionVerdict(n) {
		case todoHidden:
			if q.held {
				s.saveHeldTodoNotices()
			}
			continue
		case todoUntold:
			s.todoHold(n)
			continue
		}
		switch n.params.(type) {
		case assistantwire.TodoDecisionEvent, assistantwire.LeaderReportEvent:
			e.qmu.Lock()
			if len(e.held) == 0 {
				e.heldTries = 0 // told: the next one held waits from todoRetryAfter again
			}
			e.qmu.Unlock()
			n.params = s.toldEvent(n.params)
		}
		if publisher.TodoEvent(n.event, n.params) != nil {
			s.logf("todos: %s could not be told to the extensions", n.event)
		}
		if q.held {
			s.saveHeldTodoNotices()
		}
	}
}

// todoHold keeps todo.decision / leader.report n, whose verdict could not be told, to be judged again after
// todoRetryDelay: back at the head of the queue, in the order they were held. Past todoEventLimit the oldest held is
// dropped.
func (s *Service) todoHold(n todoNotice) {
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	s.loadHeldTodoNotices(ctx)
	cancel()
	e := &s.tevents
	e.qmu.Lock()
	if len(e.held) >= todoEventLimit {
		e.held = e.held[1:]
		s.logf("todos: %d todo events wait for their verdict: the oldest is dropped", todoEventLimit)
	}
	e.held = append(e.held, n)
	arm := !e.heldArmed
	e.heldArmed = true
	delay := todoRetryDelay(e.heldTries)
	e.qmu.Unlock()
	s.saveHeldTodoNotices()
	if arm {
		e.later(delay, s.todoReleaseHeld)
	}
}

// todoReleaseHeld puts the held todo.decision / leader.report events back at the head of the queue, to be judged again.
func (s *Service) todoReleaseHeld() {
	e := &s.tevents
	e.qmu.Lock()
	e.heldArmed = false
	if len(e.held) == 0 || s.runCtx().Err() != nil {
		e.qmu.Unlock()
		return
	}
	released := make([]queuedTodoNotice, len(e.held))
	for i, n := range e.held {
		released[i] = queuedTodoNotice{todoNotice: n, held: true}
	}
	e.pending = append(released, e.pending...)
	e.held = nil
	e.heldTries++
	start := !e.running
	e.running = true
	e.qmu.Unlock()
	if start {
		go s.todoSendEvents()
	}
}

func marshalTodoNotice(n todoNotice) (savedTodoNotice, bool) {
	switch n.event {
	case assistantwire.EventTodoDecision, assistantwire.EventLeaderReport:
	default:
		return savedTodoNotice{}, false
	}
	raw, err := json.Marshal(n.params)
	if err != nil {
		return savedTodoNotice{}, false
	}
	return savedTodoNotice{Event: n.event, Params: raw}, true
}

func unmarshalTodoNotice(sn savedTodoNotice) (todoNotice, bool) {
	switch sn.Event {
	case assistantwire.EventTodoDecision:
		var p assistantwire.TodoDecisionEvent
		if err := json.Unmarshal(sn.Params, &p); err != nil || p.ID == "" {
			return todoNotice{}, false
		}
		return todoNotice{event: sn.Event, params: p}, true
	case assistantwire.EventLeaderReport:
		var p assistantwire.LeaderReportEvent
		if err := json.Unmarshal(sn.Params, &p); err != nil {
			return todoNotice{}, false
		}
		return todoNotice{event: sn.Event, params: p}, true
	default:
		return todoNotice{}, false
	}
}

func (s *Service) saveHeldTodoNotices() {
	st := s.store()
	if st == nil {
		return
	}
	e := &s.tevents
	e.heldSaveMu.Lock()
	defer e.heldSaveMu.Unlock()
	e.qmu.Lock()
	snap := make([]savedTodoNotice, 0, len(e.held))
	for _, n := range e.held {
		if sn, ok := marshalTodoNotice(n); ok {
			snap = append(snap, sn)
		}
	}
	for _, q := range e.pending {
		if q.held {
			if sn, ok := marshalTodoNotice(q.todoNotice); ok {
				snap = append(snap, sn)
			}
		}
	}
	e.qmu.Unlock()
	if len(snap) > todoEventLimit {
		snap = snap[len(snap)-todoEventLimit:]
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	if err := st.PutSetting(ctx, todoNoticesHeldKey, snap); err != nil {
		s.logf("todos: save held todo notices: %v", err)
	}
}

func (s *Service) loadHeldTodoNotices(ctx context.Context) bool {
	st := s.store()
	if st == nil || !s.todoEventsOn() {
		return false
	}
	e := &s.tevents
	e.qmu.Lock()
	if e.heldLoaded {
		e.qmu.Unlock()
		return false
	}
	e.qmu.Unlock()

	e.heldSaveMu.Lock()
	defer e.heldSaveMu.Unlock()
	e.qmu.Lock()
	if e.heldLoaded {
		e.qmu.Unlock()
		return false
	}
	e.qmu.Unlock()

	var saved []savedTodoNotice
	ok, err := st.Setting(ctx, todoNoticesHeldKey, &saved)
	if err != nil {
		s.logf("todos: load held todo notices: %v", err)
		return false
	}
	var restored []todoNotice
	if ok && len(saved) > 0 {
		restored = make([]todoNotice, 0, len(saved))
		for _, sn := range saved {
			if n, valid := unmarshalTodoNotice(sn); valid {
				restored = append(restored, n)
			}
		}
	}
	e.qmu.Lock()
	e.heldLoaded = true
	if len(restored) > 0 {
		combined := append(restored, e.held...)
		if len(combined) > todoEventLimit {
			combined = combined[len(combined)-todoEventLimit:]
		}
		e.held = combined
	}
	hasHeld := len(e.held) > 0
	e.qmu.Unlock()
	return hasHeld
}

func (s *Service) recoverHeldTodoNotices(ctx context.Context) {
	if !s.loadHeldTodoNotices(ctx) {
		return
	}
	e := &s.tevents
	e.qmu.Lock()
	arm := len(e.held) > 0 && !e.heldArmed
	if arm {
		e.heldArmed = true
	}
	delay := todoRetryDelay(e.heldTries)
	e.qmu.Unlock()
	if arm {
		e.later(delay, s.todoReleaseHeld)
	}
}

// recoverHeldTodoWork restores held extension events and held outcome lines saved by the manager before this one
// (#12216) and schedules their retries.
func (s *Service) recoverHeldTodoWork(ctx context.Context) {
	s.recoverHeldOutcomeLines(ctx)
	if !s.todoEventsOn() {
		return
	}
	s.recoverHeldTodoNotices(ctx)
	if len(s.loadHeldTodoChanged()) > 0 {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			s.logf("todos: load for held todo.changed: %v", err)
		}
		s.armRecoveredTodoChanged()
	}
}
