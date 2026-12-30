// Package turns owns the ledger of the turns task completion handling took up: the turn, its judgment and its
// supervision notice, inbox events, close declines, resumed/unconfirmed marks, round closes, directives and handled
// signal marks, plus the recovery proof cache and the transient placeholder-failure counts. The assistant root keeps
// the orchestration across the task lock, node reads and delivery; it reaches the ledger only through the named
// operations here and value snapshots. The ledger mutex is held across its setting reads and writes; the judging count
// lock is a leaf and the recovery gate is its own type.
//
//persona:layer library
package turns
