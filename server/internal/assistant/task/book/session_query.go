package book

import (
	"cmp"
)

const OwnerResponseNotAsked = "not_what_i_asked"

// SessionWork returns the to-do session works for and the conversation or agent it reports to: the row's supervisor,
// else its origin. bound tells that the session has a binding at all.
func SessionWork(rows map[string]*Todo, active map[[2]string]string, machine, session string) (todoID, parent string, bound bool) {
	todoID, bound = active[[2]string{machine, session}]
	if row := rows[todoID]; row != nil {
		parent = row.Origin
		if row.Supervision != nil {
			parent = cmp.Or(row.Supervision.Supervisor, row.Origin)
		}
	}
	return todoID, parent, bound
}

// OpenTask reports whether row exists and has not completed.
func OpenTask(row *Todo) bool {
	return row != nil && row.DoneAt == nil
}

// OpenSessionTask copies the open row bound to the session.
func OpenSessionTask(rows map[string]*Todo, active map[[2]string]string, machine, session string) (Todo, bool) {
	row := rows[active[[2]string{machine, session}]]
	if !OpenTask(row) {
		return Todo{}, false
	}
	return CopyTodo(row), true
}

// OpenParked reports whether the open row is currently parked.
func OpenParked(row *Todo) bool {
	return row != nil && row.DoneAt == nil && row.Supervision.Parking() != nil
}

// OwnerHeld reports whether the ledger's latest review held follow-ups after an owner rejection.
func OwnerHeld(v *Supervision) bool {
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return r.OwnerResponse == OwnerResponseNotAsked && !r.HoldReleased
}
