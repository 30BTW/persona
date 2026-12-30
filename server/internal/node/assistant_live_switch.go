package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// liveSwitch is the L0 switch (docs/assistant/execution-spec.md, "Switch levels"): a send whose process key is the
// running process's own and whose model or effort is another goes into that process, with no restart, no compaction
// and no new segment. Claude Code takes the model by set_model (measured on 2.1.325: the same process; it checks the
// new model with one request and answers check_rejected, keeping the old one, when that fails) and the effort by
// apply_flag_settings, which Process.SyncSettings sends before the message from the effort recorded here. Codex's
// app-server takes both with each turn/start (assistant_codex_thread.go), so recording them is the switch.
//
// It reports whether it switched; when not, nothing changed and the send's restart check replaces the process as
// before: another process key, a busy or interactive process, another agent, a model the launcher can only name by
// its default, a refused or unanswered set_model.
func (n *Node) liveSwitch(ctx context.Context, p *nodeassistant.Process, launcher string, execution modelExecution) bool {
	if p == nil || p.StartedWith().Launcher != launcher || !p.Alive() || p.StartedWith().Visitor || execution.Visitor {
		return false
	}
	before, key, fp, working := p.Execution()
	claude := p.StartedWith().Agent == "claude" && !p.StartedWith().TUI && p.Codex() == nil
	codex := p.StartedWith().Agent == "codex" && p.Codex() != nil
	if modelswitch.SameTurn(before, execution.Execution) && (fp == "" || fp == n.executionFingerprint(launcher, execution)) {
		return false
	}
	if working {
		n.logf("assistant %s: live switch skipped (working): %s/%s -> %s/%s", short(p.ID()), before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if !claude && !codex {
		reason := "set_model unsupported"
		if p.StartedWith().Agent == "claude" && p.StartedWith().TUI {
			reason = "interactive tui"
		}
		n.logf("assistant %s: live switch skipped (%s): %s/%s -> %s/%s", short(p.ID()), reason, before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if key == "" {
		n.logf("assistant %s: live switch skipped (empty procKey): %s/%s -> %s/%s", short(p.ID()), before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if key != n.processKey(launcher, execution) {
		n.logf("assistant %s: live switch skipped (procKey mismatch: %s): %s/%s -> %s/%s", short(p.ID()), n.processKeyDiff(launcher, executionOf(p, before), execution), before.Model, before.Effort, execution.Model, execution.Effort)
		return false
	}
	if claude && before.Model != execution.Model {
		targetModel := execution.Model
		if targetModel == "" {
			if l, ok := n.managed.Launcher(launcher); ok && l.Model != "" {
				targetModel = l.Model
			}
		}
		wire, err := n.resolveClaudeModelArg(ctx, launcher, targetModel)
		if err != nil || wire == "" {
			n.logf("assistant %s: live switch skipped (wire empty for %q: %v)", short(p.ID()), execution.Model, err)
			return false // the launcher's default has no name to switch to: a new process starts on it
		}
		if err := p.Control(ctx, map[string]any{"subtype": "set_model", "model": wire}); err != nil {
			n.logf("assistant %s: live model switch to %s refused: %v; restarting instead", short(p.ID()), execution.Model, err)
			return false
		}
	}
	p.Fingerprinted(n.executionFingerprint(launcher, executionOf(p, p.SwitchedTo(execution.Execution))))
	n.logf("assistant %s: live switch to %s/%s", short(p.ID()), execution.Model, execution.Effort)
	return true
}

func sameTurn(a, b modelExecution) bool { return modelswitch.SameTurn(a.Execution, b.Execution) }
