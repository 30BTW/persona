package book

import (
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/db"
)

// The functions here answer what a conversation or an Agent session has to do with the to-dos. They run while the root
// owner holds the book's lock: rows are the book's to-dos and active its (machine, session) index of the open to-do each
// session works for. No result keeps a row or an index.

// ActiveSupervision is whether the open to-do session key works for has a supervisor. loadedState repeats loaded: a book
// that was not read answers false and says so.
func ActiveSupervision(loaded bool, active map[[2]string]string, rows map[string]*Todo, key [2]string) (supervised bool, loadedState bool) {
	if !loaded {
		return false, false
	}
	t := rows[active[key]]
	return t != nil && t.DoneAt == nil && t.LedBy() != "", true
}

// names says a is the link of session key, released and dismissed ones included.
func (a TodoAgent) names(key [2]string) bool { return a.MachineID == key[0] && a.SessionID == key[1] }

func (t *Todo) linked(key [2]string) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.names(key) })
}

func (t *Todo) worksIn(key [2]string) bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.names(key) && a.Active() })
}

// TurnSupervised is whether the turn session key started at start was work on a supervised to-do: the open one it works
// for, else one that closed since the turn started. Both are read from one state of the book, or a to-do closing between
// them would be neither.
func TurnSupervised(active map[[2]string]string, rows map[string]*Todo, key [2]string, start time.Time) bool {
	if t := rows[active[key]]; t != nil && t.DoneAt == nil {
		return t.LedBy() != ""
	}
	if start.IsZero() {
		return false
	}
	for _, t := range rows {
		if t.DoneAt != nil && !t.DoneAt.Before(start) && t.LedBy() != "" && t.worksIn(key) {
			return true
		}
	}
	return false
}

// ClosedWork is what session key works for now or, when that is nothing, the closed to-dos it still belongs to. bound
// says it works for an open to-do, whose review state is state ("" also when that to-do is gone). rounds has one identity
// per closed to-do, its id with when it closed and was last reopened, and latest is when the last of them closed.
func ClosedWork(active map[[2]string]string, rows map[string]*Todo, key [2]string) (bound bool, state string, rounds []string, latest time.Time) {
	if id, ok := active[key]; ok {
		if t := rows[id]; t != nil {
			state = t.Supervision.StateOf(*t)
		}
		return true, state, nil, latest
	}
	for _, t := range rows {
		if t.DoneAt == nil || !t.worksIn(key) {
			continue
		}
		reopened := ""
		if t.ReopenedAt != nil {
			reopened = t.ReopenedAt.UTC().Format(time.RFC3339Nano)
		}
		rounds = append(rounds, fmt.Sprintf("%q:%s:%s", t.ID, t.DoneAt.UTC().Format(time.RFC3339Nano), reopened))
		if t.DoneAt.After(latest) {
			latest = *t.DoneAt
		}
	}
	return false, "", rounds, latest
}

// LastClosedTask is the id of the assistant task that closed last among those session key was ever linked to.
func LastClosedTask(rows map[string]*Todo, key [2]string) string {
	var best *Todo
	for _, t := range rows {
		if t.DoneAt == nil || t.Origin == "" || !t.linked(key) {
			continue
		}
		if best == nil || t.DoneAt.After(*best.DoneAt) || t.DoneAt.Equal(*best.DoneAt) && t.UpdatedAt.After(best.UpdatedAt) {
			best = t
		}
	}
	return best.id()
}

// LastFinishedWork is the id of the to-do that closed last among those session key still belongs to.
func LastFinishedWork(rows map[string]*Todo, key [2]string) string {
	var best *Todo
	for _, t := range rows {
		if t.DoneAt != nil && (best == nil || t.DoneAt.After(*best.DoneAt)) && t.worksIn(key) {
			best = t
		}
	}
	return best.id()
}

func (t *Todo) id() string {
	if t == nil {
		return ""
	}
	return t.ID
}

// WorkOwner is the id of the to-do session key's requests belong to: the one it works for, else the one it was linked to
// last, for a completed to-do still owns its Agent's requests until the Agent is assigned again.
func WorkOwner(active map[[2]string]string, rows map[string]*Todo, key [2]string) string {
	if id := active[key]; id != "" {
		return id
	}
	var at time.Time
	found := ""
	for _, t := range rows {
		for _, a := range t.Agents {
			if a.names(key) && (found == "" || a.LinkedAt.After(at) || a.LinkedAt.Equal(at) && t.ID > found) {
				found, at = t.ID, a.LinkedAt
			}
		}
	}
	return found
}

// KnownSessions are the (machine, session) pairs of every link and of the active index, repeats included.
func KnownSessions(active map[[2]string]string, rows map[string]*Todo) [][2]string {
	out := make([][2]string, 0, len(active))
	for key := range active {
		out = append(out, key)
	}
	for _, t := range rows {
		for _, a := range t.Agents {
			if a.SessionID != "" {
				out = append(out, [2]string{a.MachineID, a.SessionID})
			}
		}
	}
	return out
}

// ArchiveInputs are the facts the automatic archive weighs each session's to-dos by.
func ArchiveInputs(rows map[string]*Todo) []archiveread.TodoLinkInput {
	in := make([]archiveread.TodoLinkInput, 0, len(rows))
	for _, t := range rows {
		if t == nil {
			continue
		}
		facts := make([]archiveread.PRFactInput, 0, 1+len(t.OtherPRs))
		if f := t.PRStatus; f != nil {
			facts = append(facts, archiveread.PRFactInput{URL: f.URL, State: f.State, MergedAt: OwnCopy(f.MergedAt), CheckedAt: f.CheckedAt})
		}
		for _, f := range t.OtherPRs {
			facts = append(facts, archiveread.PRFactInput{URL: f.URL, State: f.State, MergedAt: OwnCopy(f.MergedAt), CheckedAt: f.CheckedAt})
		}
		agents := make([]archiveread.TodoAgentInput, 0, len(t.Agents))
		for _, a := range t.Agents {
			agents = append(agents, archiveread.TodoAgentInput{
				MachineID: a.MachineID, SessionID: a.SessionID,
				Review: a.Source == SourceReview, Released: a.ReleasedAt != nil, Dismissed: a.DismissedAt != nil,
			})
		}
		in = append(in, archiveread.TodoLinkInput{DoneAt: OwnCopy(t.DoneAt), Facts: facts, URLs: append([]string{t.PRURL}, t.PRs...), Agents: agents})
	}
	return in
}

// WorktreeOccupied says an open to-do has an Agent at work in path or below it.
func WorktreeOccupied(rows map[string]*Todo, machine, path string) bool {
	for _, t := range rows {
		if t.DoneAt == nil && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.Active() && a.MachineID == machine && managedworkspace.PathInsideOrEqual(a.Cwd, path)
		}) {
			return true
		}
	}
	return false
}

// ReviewsIn says a running independent review works in worktree cwd on machine.
func ReviewsIn(rows map[string]*Todo, machine, cwd string) bool {
	for _, t := range rows {
		if t.Supervision == nil {
			continue
		}
		if a := t.Supervision.AutoReview; a != nil && a.State == AutoRunning && a.MachineID == machine && a.Worktree == cwd {
			return true
		}
	}
	return false
}

// ResponsibleSessions are the sessions named as the responsible party of an open to-do. A machine of "" is any machine.
func ResponsibleSessions(rows map[string]*Todo) []SessionRef {
	var out []SessionRef
	for _, t := range rows {
		if t != nil && t.answeredBySession() {
			out = append(out, SessionRef{MachineID: t.Responsible.MachineID, SessionID: t.Responsible.SessionID})
		}
	}
	return out
}

func (t *Todo) answeredBySession() bool {
	return t.DoneAt == nil && t.Responsible != nil && t.Responsible.Kind == db.ResponsibleSession
}

// PaneClaims reads to-do id's link of session key made at linkedAt, and the sessions the other to-dos hold, from one
// state of the book: read apart, a session claimed in between would be offered twice. linked says the link is still
// there, made at the same moment and neither released nor dismissed, and cwd is its directory. held are the sessions
// linked on key's machine and those responsible for an open to-do, on any machine when that is "".
func PaneClaims(rows map[string]*Todo, id string, key [2]string, linkedAt time.Time) (cwd string, linked bool, held []SessionRef) {
	if t := rows[id]; t != nil {
		for _, a := range t.Agents {
			if a.names(key) && a.Active() && a.LinkedAt.Truncate(time.Microsecond).Equal(linkedAt.Truncate(time.Microsecond)) {
				cwd, linked = a.Cwd, true
				break
			}
		}
	}
	if !linked {
		return "", false, nil
	}
	for _, t := range rows {
		if t.ID == id {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == key[0] && a.Active() {
				held = append(held, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
			}
		}
		if t.answeredBySession() {
			held = append(held, SessionRef{MachineID: t.Responsible.MachineID, SessionID: t.Responsible.SessionID})
		}
	}
	return cwd, true, held
}

// InScope says t is what a compacted conversation is reminded of: main, the main conversation, of everything.
func (t *Todo) InScope(session string, main bool) bool {
	return main || truth.InScope(session, "", t.Origin, t.DirectionID, t.ConversationID) || t.Supervision != nil && t.Supervision.Supervisor == session
}

// InSegmentScope says t belongs to session and no hidden conversation is a party to it.
func (t *Todo) InSegmentScope(session string, hidden map[string]bool) bool {
	sup := t.LedBy()
	return !hidden[sup] && !hidden[t.Origin] && !hidden[t.DirectionID] && !hidden[t.ConversationID] &&
		truth.InScope(session, sup, t.Origin, t.DirectionID, t.ConversationID)
}

// LedBy is the conversation that supervises t, "" for none.
func (t *Todo) LedBy() string {
	if t.Supervision == nil {
		return ""
	}
	return t.Supervision.Supervisor
}

func (t *Todo) goingOn() bool { return !askround.IsAskTodo(t.ID) && !t.ClosedForGood() }

// HandedOverWith says t may move when conversation id is replaced: it is going on, and id supervises it, opened it
// without a supervisor, or is its direction or conversation. Whether another supervisor of the last kind lets go is the
// caller's to say.
func (t *Todo) HandedOverWith(id string) bool {
	sup := t.LedBy()
	return t.goingOn() && !t.Cancelled() &&
		(sup == id || sup == "" && t.Origin == id || t.DirectionID == id || t.ConversationID == id)
}

// UnsupervisedIn says t is going on in direction with nobody supervising it.
func (t *Todo) UnsupervisedIn(direction string) bool {
	return t.goingOn() && t.LedBy() == "" && t.DirectionID == direction
}

// ReviewedFor says one of leads supervises t and, unless all are wanted, its latest review is from from on.
func (t *Todo) ReviewedFor(leads []string, all bool, from time.Time) bool {
	v := t.Supervision
	if v == nil || !slices.Contains(leads, v.Supervisor) {
		return false
	}
	return all || len(v.Reviews) > 0 && !v.Reviews[len(v.Reviews)-1].At.Before(from)
}
