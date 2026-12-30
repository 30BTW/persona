package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
)

// A request in pieces (docs/assistant/todos.md "Requests in pieces"): each piece of one request is a to-do with
// `part_of`, the to-do that stands for the request (its root). `after` is what a to-do waits for: any to-dos, with or
// without `part_of` (#26743: one task waits for another directly). A to-do that cannot start yet has no Agent; when its
// turn comes, task_plan's todo_id runs an Agent on that same to-do, so its id, and every `after` naming it, stay.
//
// The links are the manager's, checked whenever they are written (todo_create, todo_update, task_plan, the apps'
// PATCH): the to-dos named exist, a to-do names neither itself nor a to-do that is itself a piece (one level), a piece
// does not wait for its own request, and no `after` closes a cycle. Neither is a foreign key: a deleted to-do leaves an
// id behind, which the readers skip and the next write of that list drops.
//
// Each writer checks a change first, to answer with what is wrong before asking or writing anything, and the write
// itself checks it again while holding todoBook.writing (editTodo, insertTodo), against the to-dos as every earlier
// write left them: two writes that each pass against the graph the other is about to change (A after B and B after A at
// once) can't both be stored.
//
// Nothing here decides when work is split or started: that is the conversation's (its instructions, an extension).

// pieceEdit is a change to a to-do's place in a request or to what it waits for; nil leaves that part as it is.
type pieceEdit struct {
	PartOf *string
	After  *[]string
}

func (p pieceEdit) empty() bool { return p.PartOf == nil && p.After == nil }

// set reports whether the edit names a request or prerequisites (an edit that only clears them is not "set").
func (p pieceEdit) set() bool {
	return p.PartOf != nil && strings.TrimSpace(*p.PartOf) != "" || p.After != nil && len(*p.After) > 0
}

// pieceError is a change to part_of or after the manager refuses (checkPieces): the caller's to fix, not the store's.
type pieceError struct{ error }

// checkPieces checks edit p of to-do id (id "" for a to-do not made yet, which nothing can name yet) against the to-dos
// as they are, and returns the change to write: trimmed, without repeats, nil fields left as they are. The error, a
// *pieceError, says what is wrong in words a model and a person can act on.
func (s *Service) checkPieces(id string, p pieceEdit) (db.TodoEdit, error) {
	if p.empty() {
		return db.TodoEdit{}, nil
	}
	out, err := s.checkPiecesNow(id, p, nil)
	if errors.Is(err, db.ErrTodoNotFound) {
		return out, err // deleted since the caller read it: not a refusal of the links
	}
	if err != nil {
		return out, &pieceError{err}
	}
	return out, nil
}

func (b *todoBook) pieceRefs(id string, p pieceEdit) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.PieceRefs(b.todos, id, p.PartOf, p.After)
}

// checkPiecesForExtension is checkPieces for an extension's PATCH /api/v1/todos/{id} (#12216 item 6): a target to-do
// the extension is not shown is treated as unknown ("no to-do …"), indistinguishable from one that does not exist, and
// errors never name a hidden parent, child or waiter. When a named target's verdict cannot be told yet (todoUntold), it
// writes 503 (todo_not_told_yet with Retry-After, or store error) to w and returns handled=true.
func (s *Service) checkPiecesForExtension(ctx context.Context, w http.ResponseWriter, id string, p pieceEdit) (links db.TodoEdit, err error, handled bool) {
	if p.empty() {
		return db.TodoEdit{}, nil, false
	}
	if err := s.todos.window.EnsureLinks(ctx, id, p.PartOf, p.After); err != nil {
		return links, err, false
	}
	refs := s.todos.pieceRefs(id, p)

	var verdicts map[string]todoVerdict
	var storeErr error
	if len(refs) > 0 {
		verdicts, storeErr = s.todoVerdictsReadFor(ctx, refs, nil, nil, func(tp sceneuse.TrackPolicy) bool { return tp.HidesFromExtensions() })
	}
	out, err := s.checkPiecesNow(id, p, verdicts)
	if errors.Is(err, todobook.ErrPieceTargetUntold) {
		todoRefusal().Refuse(w, false, true, storeErr)
		return db.TodoEdit{}, nil, true
	}
	if errors.Is(err, db.ErrTodoNotFound) {
		return out, err, false
	}
	if err != nil {
		return out, &pieceError{err}, false
	}
	return out, nil, false
}

func (s *Service) checkPiecesNow(id string, p pieceEdit, extVerdicts map[string]todoVerdict) (db.TodoEdit, error) {
	var out db.TodoEdit
	if err := s.todos.window.EnsureLinks(context.Background(), id, p.PartOf, p.After); err != nil {
		return out, err
	}
	var extVerdictFacts map[string]uint8
	if extVerdicts != nil {
		extVerdictFacts = make(map[string]uint8, len(extVerdicts))
		for ref, verdict := range extVerdicts {
			extVerdictFacts[ref] = uint8(verdict)
		}
	}
	return s.todos.checkPiecesNow(id, p, extVerdictFacts)
}

func (b *todoBook) checkPiecesNow(id string, p pieceEdit, extVerdicts map[string]uint8) (db.TodoEdit, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.CheckPiecesNow(b.todos, id, p.PartOf, p.After, extVerdicts)
}

// cleanIDs is ids trimmed, without empty ones or repeats, in their order; never nil.
func cleanIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// pieceArgs reads part_of and after from a tool's or a PATCH's JSON: absent leaves them, null or "" / [] clears them.
func pieceArgs(partOf, after json.RawMessage) (pieceEdit, error) {
	var p pieceEdit
	if len(partOf) > 0 {
		var v *string
		if err := json.Unmarshal(partOf, &v); err != nil {
			return p, errors.New("part_of: a to-do id, or \"\" to clear it")
		}
		s := ""
		if v != nil {
			s = *v
		}
		p.PartOf = &s
	}
	if len(after) > 0 {
		var v []string
		if err := json.Unmarshal(after, &v); err != nil {
			return p, errors.New("after: a list of to-do ids, or [] to clear it")
		}
		if v == nil {
			v = []string{}
		}
		p.After = &v
	}
	return p, nil
}

// pieceEdit is task t's links as an edit of its to-do: what it gives, nothing for what it leaves out.
func (t PlanTask) pieceEdit() pieceEdit {
	var p pieceEdit
	if strings.TrimSpace(t.PartOf) != "" {
		partOf := t.PartOf
		p.PartOf = &partOf
	}
	if len(cleanIDs(t.After)) > 0 {
		after := slices.Clone(t.After)
		p.After = &after
	}
	return p
}

// recheckPieces is checkPieces again for edit e of to-do id (id "" for a new to-do) as it is written, with
// todoBook.writing held: every earlier link write is in the book by now, and no other can land before this one. It
// returns the links to write.
func (s *Service) recheckPieces(id string, e db.TodoEdit) (db.TodoEdit, error) {
	links, err := s.checkPieces(id, pieceEdit{PartOf: e.PartOf, After: e.After})
	if err != nil {
		return links, err
	}
	cur, _ := s.todoNow(id)
	partOf, enforced := cur.PartOf, cur.RequireAcceptedAfter
	if links.PartOf != nil {
		partOf = *links.PartOf
	}
	if e.RequireAcceptedAfter != nil {
		enforced = *e.RequireAcceptedAfter
	}
	if enforced && (partOf != "" || cur.IsConcern()) {
		return links, &pieceError{errRequestGateRoot}
	}
	return links, nil
}

// planPieces checks task t's links when its plan is made, against the to-do it will run on (todo_id) or, for a new
// one, as a to-do nothing names yet, and keeps them cleaned.
func (s *Service) planPieces(t *PlanTask) error {
	p := t.pieceEdit()
	if p.empty() {
		t.PartOf, t.After = "", nil
		return nil
	}
	links, err := s.checkPieces(t.ReuseTodo, p)
	if err != nil {
		return err
	}
	if links.PartOf != nil {
		t.PartOf = *links.PartOf
	}
	if links.After != nil {
		t.After = *links.After
	}
	return nil
}

// startPieces checks the current request graph and commits the task's links with its blockers.
// An invalid link blocks an explicit wait from being approved with a different contract.
func (s *Service) startPieces(ctx context.Context, t PlanTask, todo Todo) (Todo, error) {
	p := t.pieceEdit()
	blockers := s.approvedTaskBlockerBindings(ctx, t)
	explicitWait := blockers.needed(slices.Concat(t.After, todo.After))
	if p.empty() && !explicitWait {
		return todo, nil
	}
	links, err := s.checkPieces(todo.ID, p)
	if err != nil {
		if t.RequestGate != "" || explicitWait {
			return todo, err
		}
		s.logf("task %s: part_of/after left out: %v", todo.ID, err)
		return todo, nil
	}
	out, err := s.editTodoWithBlockers(ctx, todo.ID, links, false, blockers)
	if err != nil {
		if t.RequestGate != "" || explicitWait {
			return todo, err
		}
		s.logf("task %s: part_of/after: %v", todo.ID, err) // a *pieceError when a write since changed the request
		return todo, nil
	}
	return out, nil
}

// pieceLine is how todoLine shows a to-do's place in a request and what it waits for: " (piece of todo_x, starts after
// todo_a, todo_b)"; "" for neither.
func pieceLine(t Todo) string {
	line := ""
	if t.PartOf != "" {
		line = ", piece of " + t.PartOf
	}
	if len(t.After) > 0 {
		line += ", starts after " + strings.Join(t.After, ", ")
	}
	if line == "" {
		return ""
	}
	return " (" + line[2:] + ")"
}
