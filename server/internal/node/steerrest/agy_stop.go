package steerrest

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgyStopAllow reports whether stop_background may be forwarded for one
// Antigravity session row. It is the Node-side adapter over the pure turnfsm
// StopGate: this leaf owns only the proto -> typed-evidence mapping; the
// fail-closed decision matrix lives in internal/agentexec/agy/turnfsm.
//
// turnActive is n.runtimes.agyTurnActive for the connection: an in-flight or
// unsettled driving call. It is deliberately conservative (the settle window
// still counts), so a positive value fails closed.
func AgyStopAllow(row proto.Session, turnActive bool) bool {
	return decideAgyStop(row, turnActive).Allowed()
}

// decideAgyStop returns the typed kernel decision for one row.
func decideAgyStop(row proto.Session, turnActive bool) turnfsm.StopDecision {
	return turnfsm.DecideStopBackground(agyStopEvidence(row, turnActive))
}

// agyStopEvidence maps one pushed Antigravity session row plus the registry's
// foreground-driving predicate into the kernel's strongly typed evidence.
func agyStopEvidence(row proto.Session, turnActive bool) turnfsm.StopEvidence {
	return turnfsm.NewStopEvidence(
		agyStopStatus(row.Status),
		row.PendingInteractions > 0,
		turnActive,
		// Either positive background projection means the Working state is held
		// by background work rather than a live foreground step (#32423).
		row.BackgroundWorking || row.BackgroundWaiting,
	)
}

func agyStopStatus(s string) turnfsm.StopStatus {
	switch s {
	case proto.StatusWorking:
		return turnfsm.StopStatusWorking
	case proto.StatusBlocked:
		return turnfsm.StopStatusBlocked
	case proto.StatusDone:
		return turnfsm.StopStatusDone
	case proto.StatusIdle:
		return turnfsm.StopStatusIdle
	default:
		return turnfsm.StopStatusOther
	}
}
