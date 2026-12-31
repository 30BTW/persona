package node

import (
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

// ---- staying on the fallback that answered (#3788) ----
//
// The holds are the owner's (nodeassistant.Holds). After a cold restart only the marker in the session's state is left.

// heldFallbackWithExpiry is the execution conversation id's message runs on: its fallback while the hold lasts and the
// message asks for the model the switch moved away from, else what it asks for. It also reports whether an existing hold
// for this exact request expired naturally. A missing hold after a restart is not expiry, and another model choice is not
// expiry either: that one ends the old chain only once its input is delivered (commitModelChoice).
func (n *Node) heldFallbackWithExpiry(id, launcher string, asked modelExecution) (modelExecution, bool) {
	n.mu.Lock() // a release drops the hold and the marker under it: both or neither are seen
	defer n.mu.Unlock()
	held := n.processes.Held(id, launcher, asked.Execution)
	execution, opening, fallback := held.Execution()
	if fallback {
		return modelExecution{Execution: execution, opening: opening}, held.Expired()
	}
	asked.Execution = execution
	if held.Known() {
		return asked, held.Expired()
	}
	s, ok := n.state.Get(id)
	asked.Execution = nodeassistant.AfterRestart(asked.Execution, launcher, n.processes.MarkOf(markRecords{n}, id),
		assistantrecovery.NewColdState(s.Launcher(), s.Model(), s.ModelEffort(), s.ModelFingerprint(), ok))
	return asked, false
}

// commitModelChoice ends the old recovery chain after the new choice's input was actually delivered. A rejected
// preflight or an active process that retains its old execution never reaches this commit.
func (n *Node) commitModelChoice(id string, execution modelExecution) {
	if execution.NewModelChoice {
		n.processes.ModelChosen(id)
		n.processes.ClearMark(markRecords{n}, id)
	}
}
