package node

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// Conversations whose agy CLI exited outside Persona are offline history (#21257), and those held by an unreachable
// external terminal are view only (#22517). The pure projection and process classification live in
// node/agentexec/agy (exited.go); this file supplies Node's runtime rows, presence lock sweep, pane map, and
// transcript metadata reads.

func (n *Node) markAgyExitedIn(list []proto.Session, pass *listRound) {
	n.projectAgyExits(list, true, pass)
}

func (n *Node) projectAgyExits(list []proto.Session, terminalCapabilities bool, pass *listRound) {
	companionRaw := n.runtimes.agyCompanionRows()
	if len(companionRaw) == 0 {
		return
	}
	companion := make(map[string]agy.ExitRowSource, len(companionRaw))
	for id, src := range companionRaw {
		companion[id] = agy.NewExitRowSource(src.native, src.acpActive, src.acpKnown, src.paneBackground)
	}
	var panes map[string]agyLivePane // read once, and only when a lock is held
	now := agyPresenceNow()
	agy.ProjectExits(
		list,
		companion,
		n.agyDataRoot(),
		terminalCapabilities,
		func(sessionID string) bool { return n.runtimeAssistantIn(sessionID, pass) },
		agyConversationID,
		n.agyRootKnownFor,
		agyPresenceLockSweep,
		func(s *proto.Session, conversation string) { n.agyRuntimeTaskLogs(s, conversation, pass.agyFacts()) },
		func(conversation string) bool {
			if panes == nil {
				panes = n.agyLivePanes()
			}
			_, ok := panes[conversation]
			return ok
		},
		func(conversation string) bool { return n.runtimes.agyCompanionOwnsWrite(conversation, now, now) },
		n.agyOutsideReachable,
		agyExitProcesses,
		func(root, conversation string) agy.ExitTranscriptCheck {
			meta, ok := n.agyTranscriptMetaIn(root, conversation, now, agyFullTranscriptPath)
			return agy.NewExitTranscriptCheck(ok, meta.completeRead, meta.Turn().FinalSeq(), len(meta.background.Running()))
		},
	)
}

// agyRuntimeReadRow gives per-session reads the same projection as the session list.
func (n *Node) agyRuntimeReadRow(h *runtimeConn, row proto.Session) proto.Session {
	if h.id() != agyRuntimeID || !n.runtimes.owns(h, row.SessionID) {
		return row
	}
	rows := [1]proto.Session{row}
	n.projectAgyExits(rows[:], false, nil)
	return rows[0]
}

// agyExitProcesses checks for a CLI that might still own work without a presence lock.
func agyExitProcesses() agy.ExitProcessSnapshot {
	ctx, cancel := context.WithTimeout(context.Background(), panebind.ProbeTimeout)
	defer cancel()
	procs, err := agyListProcs(ctx)
	if err != nil {
		return agy.ExitProcessSnapshot{}
	}
	self := os.Getpid()
	entries := make([]agy.ExitProcess, 0, len(procs))
	for pid, proc := range procs {
		entries = append(entries, agy.NewExitProcess(pid, proc.cmd, procUnder(procs, pid, self)))
	}
	return agy.ClassifyExitProcesses(ctx, entries, nil, agyIsACP)
}
