package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

func (n *Node) adoptSpareFor(cwd, launcher, mode string, options ...modelExecution) *nodeassistant.Process {
	if mode == proto.ModeBypass { // a Codex spare is fine: its policy goes with each turn
		n.mu.Lock()
		sp := n.processes.Spare()
		n.mu.Unlock()
		if sp == nil || sp.StartedWith().Agent != "codex" {
			return nil
		}
	}
	return n.adoptSpare(cwd, launcher, options...)
}

// adoptSpare hands the warm spare process to a new conversation when it fits (same directory and launcher, fresh).
func (n *Node) adoptSpare(cwd, launcher string, options ...modelExecution) *nodeassistant.Process {
	p := n.adoptSpareProc(cwd, launcher, options...)
	if p != nil { // now the conversation's: recorded as its start (write_boundary_starts.go)
		execution := executionOption(options)
		n.recordWriteBoundaryStart(p.ID(), execution.IsMain, execution.Origin == originInbox, p.StartedWith().WritePolicy)
	}
	return p
}

func (n *Node) adoptSpareProc(cwd, launcher string, options ...modelExecution) *nodeassistant.Process {
	writePolicy := n.assistantWriteLaunchPolicy(context.Background(), executionOption(options))
	n.mu.Lock()
	p := n.processes.Spare()
	n.mu.Unlock()
	if p == nil {
		return nil
	}
	stale, _ := n.staleCatalog(context.Background(), p, nil)
	n.mu.Lock()
	if n.processes.Spare() != p {
		n.mu.Unlock()
		return nil
	}
	if stale {
		n.processes.TakeSpare()
		n.mu.Unlock()
		p.Stop()
		return nil
	}
	defer n.mu.Unlock()
	execution, with := executionOption(options), p.StartedWith()
	if !p.Fits(n.spareNeedLocked(p, cmp.Or(cwd, with.Cwd), cmp.Or(launcher, with.Launcher), execution, writePolicy), nodeassistant.SpareMaxAge) {
		return nil
	}
	// A warm spare was started with the ordinary built-in list and shared auto-memory. Inbox must start cold with its
	// restricted tools and without shared auto-memory (#21454).
	if execution.Origin == originInbox || execution.Visitor || with.Visitor || with.Agent == traexAgent {
		return nil
	}
	n.processes.AdoptSpare()
	n.seat().Keep(p)
	return p
}

// spareNeedLocked is what a conversation started now in cwd, on launcher for execution, needs of the warm process p.
func (n *Node) spareNeedLocked(p *nodeassistant.Process, cwd, launcher string, execution modelExecution, writePolicy proto.AssistantWriteBoundary) agentexec.SpareNeed {
	with := p.StartedWith()
	return agentexec.SpareNeed{Launcher: launcher, Cwd: cwd, Fingerprint: n.executionFingerprint(with.Launcher, execution), WritePolicy: writePolicy,
		SameProfile: sameAssistantProfile(p.ConfigDir(), execution.ConfigDir), MCPRevision: n.assistantPrepared[assistantPrepareDir(with.Cwd)].mcpMounts.Revision,
		Categories: n.processCategoriesLocked(with.Cwd, ""), ToolSearchRefused: n.toolSearchRefused(with.Launcher, p.RunningModel(), with.Endpoint)}
}

// assistantWarm makes sure a fresh spare process is waiting for the next new conversation.
func (n *Node) assistantWarm(cwd, launcher string, options ...modelExecution) error {
	if executionOption(options).Visitor {
		return nodekit.ErrVisitorWarm
	}
	if proto.IsExternalLauncher(launcher) {
		return nodeassistant.ExternalRefusal(context.Background(), "adapter_purpose_unsupported")
	}
	if n.assistantRuntime(launcher) != nil { // a runtime is running already: nothing to start ahead
		if executionOption(options).ConfigDir != "" {
			return errors.New(assistantwire.ConfigDirClaudeOnly)
		}
		return nil
	}
	execution := executionOption(options)
	if err := execution.checkModel(); err != nil {
		return err
	}
	if launcher == "" || !shellcmd.NameRe.MatchString(launcher) {
		return fmt.Errorf("invalid launcher %q", launcher)
	}
	if err := n.validAssistantModes(context.Background(), launcher, "", execution.Effort); err != nil {
		return err
	}
	if err := n.ensureManaged(context.Background(), launcher); err != nil {
		return err
	}
	// The main chat's spare starts with its window as the main conversation's start carries it (admitAssistant, #7314).
	execution.MainCompactWindow = n.mainWindowOn(launcher, execution.MainCompactWindow)
	agent, err := n.assistantAgent(context.Background(), launcher)
	if err != nil {
		return err
	}
	if agent == traexAgent || (agent == "claude" && execution.Interactive) {
		// TRAE requires the origin at startup. Interactive Claude needs the mode: it would start before its mode is
		// known, and one in print mode would be adopted by a conversation that asked for interactive.
		n.mu.Lock()
		old := n.processes.TakeSpare()
		n.mu.Unlock()
		if old != nil {
			old.Stop()
		}
		return nil
	} else if agent == "claude" {
		execution.ConfigDir, err = n.assistantProfileSelection(context.Background(), "", launcher, execution.ConfigDir, false)
		if err != nil {
			return err
		}
	} else if execution.ConfigDir != "" {
		return errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	if execution.FixedInstructions == "" {
		execution.FixedInstructions, _ = nodeassistant.ReadPreparedInstructions(cwd, agent != "claude")
	}
	writePolicy := n.assistantWriteLaunchPolicy(context.Background(), execution)
	n.mu.Lock()
	old := n.processes.Spare()
	if old != nil && old.Fits(n.spareNeedLocked(old, cwd, launcher, execution, writePolicy), nodeassistant.SpareMaxAge/2) {
		n.mu.Unlock()
		return nil
	}
	n.processes.TakeSpare()
	n.mu.Unlock()
	if old != nil {
		old.Stop()
	}
	p, err := n.spawnAssistant("", cwd, launcher, false, true, execution)
	if err != nil {
		return err
	}
	n.mu.Lock()
	kept := n.processes.KeepSpare(p)
	n.mu.Unlock()
	if !kept { // a concurrent warm won, or it exited already
		p.Stop()
	}
	return nil
}
