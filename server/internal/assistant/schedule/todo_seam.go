package schedule

import "time"

// ScheduledTodo is the narrow read view of a linked to-do the progress evidence, validation and escalation rules
// need. The root to-do book stays the owner; the root adapter implements this interface over its row. The seam switches
// to book.Book when that owner lands. Interfaces keep the snapshot out of the application exported-record ratchet.
type ScheduledTodo interface {
	ID() string
	Origin() string
	Title() string
	WaitingKind() string
	DoneAt() *time.Time
	CancelledAt() *time.Time
	Agents() []ScheduledTodoAgent
	Lineage() []ScheduledTodoLineage
	Supervision() ScheduledTodoSupervision
}

// ScheduledTodoAgent is one agent link on a to-do.
type ScheduledTodoAgent interface {
	MachineID() string
	SessionID() string
	ReleasedAt() *time.Time
	DismissedAt() *time.Time
}

// ScheduledTodoLineage is one link in a to-do's supersession lineage.
type ScheduledTodoLineage interface {
	TodoID() string
	SupersededBy() string
}

// ScheduledTodoSupervision is the supervision ledger fields the check reads.
type ScheduledTodoSupervision interface {
	Supervisor() string
	State() string
	ExpectMinutes() int
	Criteria() []ScheduledCriterion
	Progress() ScheduledProgressReport
	Reviews() []ScheduledReview
	Parking() ScheduledParking
}

// ScheduledCriterion is one supervision criterion's state.
type ScheduledCriterion interface {
	Criterion() string
	State() string
}

// ScheduledProgressReport is the latest structured progress report.
type ScheduledProgressReport interface {
	Kind() string
	Text() string
	Detail() string
	Step() int
	Steps() int
}

// ScheduledReview is one committed supervision review.
type ScheduledReview interface {
	At() time.Time
	Verdict() string
	By() string
	Note() string
}

// ScheduledParking is an active external park of the supervisor's wait.
type ScheduledParking interface {
	Until() time.Time
	NextActor() string
	InteractionID() string
}
