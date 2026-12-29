package acceptance

import "sync"

// turns serializes answering, dismissing, putting off, withdrawing and accepting per task, the network send of an
// answer included. A turn is taken before the acceptance book's lock and the to-do lock, never under either.
type turns struct {
	mu     sync.Mutex
	byTask map[string]*line
}

// line is a task's lock and how many hold or wait for it (under turns.mu). It is kept only while somebody does, and
// the count lets a caller that comes while another waits share it instead of starting a second line.
type line struct {
	mu sync.Mutex
	n  int
}

// Turn is one caller's turn on a task. End gives it back; ending it again does nothing.
type Turn struct {
	turns *turns
	task  string
}

// Begin waits for task's turn.
func (t *turns) Begin(task string) *Turn {
	turn, _ := t.begin(task, true)
	return turn
}

// TryBegin takes task's turn unless somebody has it: an action that must not queue behind the send of the same answer.
func (t *turns) TryBegin(task string) (*Turn, bool) { return t.begin(task, false) }

func (t *turns) begin(task string, wait bool) (*Turn, bool) {
	t.mu.Lock()
	l := t.byTask[task]
	if l != nil && !wait {
		t.mu.Unlock()
		return nil, false
	}
	if l == nil {
		if t.byTask == nil {
			t.byTask = map[string]*line{}
		}
		l = &line{}
		t.byTask[task] = l
	}
	l.n++
	t.mu.Unlock()
	l.mu.Lock()
	return &Turn{turns: t, task: task}, true
}

// End lets the task's next caller in.
func (t *Turn) End() {
	if t == nil || t.turns == nil {
		return
	}
	turns := t.turns
	t.turns = nil
	turns.mu.Lock()
	defer turns.mu.Unlock()
	l := turns.byTask[t.task]
	l.mu.Unlock()
	if l.n--; l.n == 0 {
		delete(turns.byTask, t.task)
	}
}
