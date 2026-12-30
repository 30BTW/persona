package book

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

var (
	sessionsAt = time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	worker     = [2]string{"box", "s1"}
)

func minutes(n int) *time.Time {
	at := sessionsAt.Add(time.Duration(n) * time.Minute)
	return &at
}

func linkOf(key [2]string) TodoAgent { return TodoAgent{MachineID: key[0], SessionID: key[1]} }

func rowsOf(todos ...*Todo) map[string]*Todo {
	out := map[string]*Todo{}
	for _, t := range todos {
		out[t.ID] = t
	}
	return out
}

func TestTurnSupervised(t *testing.T) {
	lead := &Supervision{Supervisor: "lead"}
	released := linkOf(worker)
	released.ReleasedAt = minutes(1)
	bound := map[[2]string]string{worker: "t"}
	for _, c := range []struct {
		name   string
		active map[[2]string]string
		todo   Todo
		start  time.Time
		want   bool
	}{
		{"open and supervised", bound, Todo{Supervision: lead}, sessionsAt, true},
		{"open, nobody supervises", bound, Todo{}, sessionsAt, false},
		{"closed since the turn started", nil, Todo{DoneAt: minutes(5), Supervision: lead, Agents: []TodoAgent{linkOf(worker)}}, sessionsAt, true},
		{"closed, still bound", bound, Todo{DoneAt: minutes(5), Supervision: lead, Agents: []TodoAgent{linkOf(worker)}}, sessionsAt, true},
		{"closed before the turn", nil, Todo{DoneAt: minutes(-5), Supervision: lead, Agents: []TodoAgent{linkOf(worker)}}, sessionsAt, false},
		{"closed, start unknown", nil, Todo{DoneAt: minutes(5), Supervision: lead, Agents: []TodoAgent{linkOf(worker)}}, time.Time{}, false},
		{"closed after it was released", nil, Todo{DoneAt: minutes(5), Supervision: lead, Agents: []TodoAgent{released}}, sessionsAt, false},
	} {
		c.todo.ID = "t"
		if got := TurnSupervised(c.active, rowsOf(&c.todo), worker, c.start); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestClosedWork(t *testing.T) {
	first := &Todo{ID: "a", DoneAt: minutes(1), Agents: []TodoAgent{linkOf(worker)}}
	second := &Todo{ID: "b", DoneAt: minutes(3), ReopenedAt: minutes(2), Agents: []TodoAgent{linkOf(worker)}}
	open := &Todo{ID: "c", Supervision: &Supervision{State: ReviewNeedsUser}, Agents: []TodoAgent{linkOf(worker)}}
	rows := rowsOf(first, second, open)
	bound, _, rounds, latest := ClosedWork(nil, rows, worker)
	slices.Sort(rounds)
	want := []string{`"a":2026-05-04T09:01:00Z:`, `"b":2026-05-04T09:03:00Z:2026-05-04T09:02:00Z`}
	if bound || !slices.Equal(rounds, want) || !latest.Equal(*second.DoneAt) {
		t.Fatalf("closed work: %v %q %v", bound, rounds, latest)
	}
	for id, want := range map[string]string{"c": ReviewNeedsUser, "gone": ""} {
		if bound, state, rounds, _ := ClosedWork(map[[2]string]string{worker: id}, rows, worker); !bound || state != want || rounds != nil {
			t.Fatalf("bound to %s: %v %q %q", id, bound, state, rounds)
		}
	}
}

// The three answers differ in which links count and in what orders the to-dos.
func TestWhoseWorkASessionDid(t *testing.T) {
	released, later := linkOf(worker), linkOf(worker)
	released.ReleasedAt = minutes(9)
	released.LinkedAt, later.LinkedAt = *minutes(0), *minutes(5)
	held := &Todo{ID: "held", DoneAt: minutes(1), Agents: []TodoAgent{later}} // opened by hand: no origin
	left := &Todo{ID: "left", Origin: "conv1", DoneAt: minutes(7), UpdatedAt: *minutes(7), Agents: []TodoAgent{released}}
	tie := &Todo{ID: "tie", Origin: "conv1", DoneAt: minutes(7), UpdatedAt: *minutes(8), Agents: []TodoAgent{released}}
	rows := rowsOf(held, left, tie, &Todo{ID: "open", Origin: "conv1", Agents: []TodoAgent{released}})
	if got := LastClosedTask(rows, worker); got != "tie" {
		t.Errorf("last closed task %q", got)
	}
	if got := LastFinishedWork(rows, worker); got != "held" {
		t.Errorf("last finished work %q", got)
	}
	if got := WorkOwner(nil, rows, worker); got != "held" {
		t.Errorf("owner by the latest link %q", got)
	}
	if got := WorkOwner(map[[2]string]string{worker: "open"}, rows, worker); got != "open" {
		t.Errorf("owner by the binding %q", got)
	}
	other := [2]string{"box", "nobody"}
	if a, b, c := LastClosedTask(rows, other), LastFinishedWork(rows, other), WorkOwner(nil, rows, other); a+b+c != "" {
		t.Errorf("a session without links has %q %q %q", a, b, c)
	}
}

func TestPaneClaims(t *testing.T) {
	pane := linkOf(worker)
	pane.Cwd, pane.LinkedAt = "/work/app", sessionsAt.Add(300*time.Nanosecond)
	gone := linkOf([2]string{"box", "s3"})
	gone.DismissedAt = minutes(1)
	rows := rowsOf(
		&Todo{ID: "t", Agents: []TodoAgent{pane}, Responsible: &TodoResponsible{Kind: db.ResponsibleSession, SessionID: "own"}},
		&Todo{ID: "closed", DoneAt: minutes(1), Agents: []TodoAgent{linkOf([2]string{"box", "s2"}), gone, linkOf([2]string{"far", "s4"})},
			Responsible: &TodoResponsible{Kind: db.ResponsibleSession, SessionID: "s5"}},
		&Todo{ID: "asked", Responsible: &TodoResponsible{Kind: db.ResponsibleSession, MachineID: "far", SessionID: "s6"}})
	cwd, linked, held := PaneClaims(rows, "t", worker, sessionsAt) // the store keeps microseconds
	slices.SortFunc(held, func(a, b SessionRef) int { return strings.Compare(string(a.SessionID), string(b.SessionID)) })
	if !linked || cwd != "/work/app" || !slices.Equal(held, []SessionRef{{MachineID: "box", SessionID: "s2"}, {MachineID: "far", SessionID: "s6"}}) {
		t.Fatalf("claims: %v %q %+v", linked, cwd, held)
	}
	if _, linked, held := PaneClaims(rows, "t", worker, *minutes(1)); linked || held != nil {
		t.Fatalf("a pane linked again: %v %+v", linked, held)
	}
}

func TestHandedOverWith(t *testing.T) {
	sup := func(id string) *Supervision { return &Supervision{Supervisor: id} }
	for _, c := range []struct {
		name string
		todo Todo
		want bool
	}{
		{"supervised by it", Todo{Supervision: sup("old")}, true},
		{"opened by it, unsupervised", Todo{Origin: "old"}, true},
		{"opened by it, supervised by another", Todo{Origin: "old", Supervision: sup("other")}, false},
		{"in its direction, supervised by another", Todo{DirectionID: "old", Supervision: sup("other")}, true},
		{"in its conversation", Todo{ConversationID: "old"}, true},
		{"closed", Todo{Origin: "old", DoneAt: minutes(1)}, false},
		{"another's", Todo{Origin: "other"}, false},
	} {
		if got := c.todo.HandedOverWith("old"); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
