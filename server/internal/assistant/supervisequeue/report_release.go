package supervisequeue

import "time"

// ReportReleaseScope captures a task's agent-ownership context when deciding whether a
// turn-end signal may release a held report ahead of its fallback hold deadline.
type ReportReleaseScope struct {
	todoKnown   bool
	agents      int
	soleMachine string
	soleSession string
}

// NewReportReleaseScope constructs a ReportReleaseScope from a task lookup and optional sole agent.
// Callers must pass canonical machine IDs.
func NewReportReleaseScope(todoKnown bool, agents int, soleMachine, soleSession string) ReportReleaseScope {
	if !todoKnown || agents != 1 {
		soleMachine, soleSession = "", ""
	}
	return ReportReleaseScope{
		todoKnown:   todoKnown,
		agents:      agents,
		soleMachine: soleMachine,
		soleSession: soleSession,
	}
}

// ShouldReleaseHeldReport reports whether a turn-end signal from (stopMachine, stopSession)
// may release a held report from (reportMachine, reportSession) within scope.
// Callers must pass canonical machine IDs.
func (sc ReportReleaseScope) ShouldReleaseHeldReport(stopMachine, stopSession, reportMachine, reportSession string) bool {
	stopComplete := stopMachine != "" && stopSession != ""
	reportComplete := reportMachine != "" && reportSession != ""
	if stopComplete && reportComplete {
		return stopMachine == reportMachine && stopSession == reportSession
	}
	stopEmpty := stopMachine == "" && stopSession == ""
	reportEmpty := reportMachine == "" && reportSession == ""
	if (!stopComplete && !stopEmpty) || (!reportComplete && !reportEmpty) {
		return false
	}
	if !sc.todoKnown || sc.agents > 1 {
		return false
	}
	if stopEmpty && reportEmpty {
		return true
	}
	if sc.agents == 0 || sc.soleMachine == "" || sc.soleSession == "" {
		return false
	}
	if stopComplete {
		return stopMachine == sc.soleMachine && stopSession == sc.soleSession
	}
	return reportMachine == sc.soleMachine && reportSession == sc.soleSession
}

// ReleaseHeldReports clears the hold on every pending report of todo whose source matches
// the stopping agent, returning the released signal IDs for durable outbox persistence.
func ReleaseHeldReports[S any](
	pending map[string]S,
	todo string,
	turnEnd bool,
	scope ReportReleaseScope,
	stopMachine, stopSession string,
	inspect func(S) (isReport bool, sigTodo, machine, session string, notBefore time.Time),
	clear func(S) S,
) []string {
	if !turnEnd || todo == "" {
		return nil
	}
	var ids []string
	for id, cur := range pending {
		isReport, sigTodo, repMachine, repSession, notBefore := inspect(cur)
		if !isReport || sigTodo != todo || notBefore.IsZero() {
			continue
		}
		if scope.ShouldReleaseHeldReport(stopMachine, stopSession, repMachine, repSession) {
			pending[id] = clear(cur)
			ids = append(ids, id)
		}
	}
	return ids
}
