package assistant

// TaskChange is one thing learned about a process's background tasks: a list read, a list or an event it reported
// (TaskNews), how a Stop ended (TurnInterrupted), or what it knew as a connection took it over (TasksTakenOver).
type TaskChange interface {
	// change applies it once, and says whether p's list, tasks, goes to its conversation's record.
	change(p *Process, at taskPlace) (tasks []string, save bool)
}

// taskPlace is who has p's conversation as a change applies.
type taskPlace struct {
	Seat
	id       string
	current  bool // p is the conversation's process on this connection
	kept     bool // p waits for the next connection
	recorded bool // the conversation has a record here
	over     bool // this connection handed its conversations over
}

// ChangeTasks applies c to p, unless p is on another connection by now: here is false then, and nothing was done.
// recorded: the conversation has a record on this one. over: this one handed its conversations over. The Node's mutex is
// held.
func (s Seat) ChangeTasks(p *Process, c TaskChange, recorded, over bool) (tasks []string, save, here bool) {
	id, _ := ExitSnapshot(p)
	at := taskPlace{Seat: s, id: id, current: s.owner.Session(id) == p, recorded: recorded, over: over}
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
		at.kept = !at.current && s.at.kept.Has(id, p)
	}
	if on := p.Connection(); on != nil && on != s.on {
		return nil, false, false
	}
	tasks, save = c.change(p, at)
	return tasks, save, true
}

type observedTasks struct{ news TaskNews }

// TasksObserved is what p's lines or its connection told.
func TasksObserved(news TaskNews) TaskChange { return observedTasks{news} }

func (c observedTasks) change(p *Process, at taskPlace) ([]string, bool) {
	return p.Observe(c.news, at.current, at.kept)
}

type tasksTakenOver struct{ by Connection }

// TasksTakenOver is what a process taken over by a connection had learned. One that reported no list yet is left out: that
// says nothing about what the record still has to tell the conversation.
func TasksTakenOver(by Connection) TaskChange { return tasksTakenOver{by} }

func (c tasksTakenOver) change(p *Process, at taskPlace) ([]string, bool) {
	tasks, told := p.ToldTasks()
	return tasks, told && at.current && at.on == c.by && !p.Stopped() && !p.StoppingTasks()
}

type turnInterrupted struct{ failed bool }

// TurnInterrupted is the end of a Codex Stop; failed: its thread did not take it, so the process is let go.
func TurnInterrupted(failed bool) TaskChange { return turnInterrupted{failed} }

func (c turnInterrupted) change(p *Process, at taskPlace) (tasks []string, save bool) {
	left := !at.current && !at.kept && (at.owner.Session(at.id) != nil || at.over)
	p.TasksStopped(!left)
	if left {
		return nil, false
	}
	if c.failed {
		if at.kept {
			p.KeepLaunch(&at.at.launches)
			at.at.kept.Delete(at.id)
		} else if at.current {
			p.KeepLaunch(at.policy)
			at.owner.Take(at.id)
		}
	}
	if at.at != nil && (at.kept || !at.recorded) {
		at.at.stopLocked(at.id, p)
	}
	return nil, !at.kept || c.failed
}
