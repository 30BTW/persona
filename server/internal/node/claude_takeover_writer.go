package node

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

// claudeWriterIn reads the selected profile's registry afresh through the sink
// scan. A duplicate writer is the node's fork_only refusal.
func claudeWriterIn(id, profile string) (claude.TakeoverWriter, error) {
	writer, err := claude.ScanTakeoverWriters(id, profile, claude.NewSystemWriterPort(processArgv))
	if errors.Is(err, claude.ErrTakeoverForkOnly) {
		return writer, claudeTakeoverRefusal("fork_only")
	}
	return writer, err
}

// fillClaudeTakeoverResume carries the approved writer's launch model/mode into
// the resume plan, matching the first-non-empty composition.
func fillClaudeTakeoverResume(w claude.TakeoverWriter, r *resumed) {
	if model, mode, ok := w.ResumeOverrides(claude.NewSystemWriterPort(processArgv)); ok {
		r.execution.Model = firstNonEmpty(r.execution.Model, model)
		r.mode = firstNonEmpty(r.mode, mode)
	}
}

func mapClaudeStopErr(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, claude.ErrOutsideCloseNotInTerminal):
		return failure("close_not_in_terminal", i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal"), nil)
	case errors.Is(err, claude.ErrTakeoverForkOnly):
		return claudeTakeoverRefusal("fork_only")
	case errors.Is(err, claude.ErrTakeoverChanged):
		return claudeTakeoverRefusal("changed")
	default:
		return err
	}
}

func (n *Node) closeOutsideClaudeCLI(ctx context.Context, id string) (bool, error) {
	var found claudeProc
	outside := func(sid string) (claude.BgProc, bool) {
		c, ok := n.outsideClaude(sid)
		found = c
		return claudeEvidence(c), ok
	}
	source := func(claude.BgProc) string { return n.outsideSource(found) }
	handled, err := claude.CloseOutsideCLI(ctx, id, outside, source, claude.NewSystemWriterPort(processArgv), takeoverExitWait,
		func(sid string) bool { _, ok := n.agent(sid); return ok },
		func(sid string) (pids []int) {
			for _, c := range n.liveClaudes() {
				if c.SessionID == sid {
					pids = append(pids, c.pid)
				}
			}
			return pids
		})
	if handled && err == nil {
		n.readonlyReports.Make().RevokeSession(id)
	}
	return handled, mapClaudeStopErr(ctx, err)
}
