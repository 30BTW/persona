package stages

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NewKindEvidence is the evidence of a task whose brief works in mode for goal and criteria.
func NewKindEvidence(mode assistantwire.WorkMode, goal string, criteria []string) KindEvidence {
	return KindEvidence{mode: mode, goal: goal, criteria: criteria}
}

// Repositories is e with whether a repository is bound to the task; unread says that could not be read.
func (e KindEvidence) Repositories(bound, unread bool) KindEvidence {
	e.bound, e.unread = bound, unread
	return e
}

// Mark is what a start or a reply says of the task's kind. The zero Mark says nothing new.
type Mark struct{ apply func(*TodoStage) }

// ReportChannel marks whether session on machine was checked at dispatch to have a way to report.
func ReportChannel(machine, session string, verified bool) Mark {
	return Mark{func(st *TodoStage) {
		st.NoReportChannelSessions = taskapp.RecordNoReportChannel(st.NoReportChannelSessions, machine, session, verified)
		st.VerifiedReportChannelSessions = taskapp.RecordVerifiedReportChannel(st.VerifiedReportChannelSessions, machine, session, verified)
	}}
}

// Launched marks a start of session on machine at since: read-only or not, and its way to report.
func Launched(readonly bool, since time.Time, machine, session string, verified bool) Mark {
	return Mark{func(st *TodoStage) {
		st.Readonly = readonly
		if readonly {
			st.ReadonlyOrigin, st.ReadonlyAt = true, since.UTC()
		}
		ReportChannel(machine, session, verified).apply(st)
	}}
}

// ChangeShown marks that a reply showed a change made without its PR's link.
func ChangeShown() Mark {
	return Mark{func(st *TodoStage) {
		if !st.HasRuntime() {
			st.Change = true
		}
	}}
}
