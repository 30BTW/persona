package node

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// A spare process started when the app opens the "Chat" tab, so the first message skips claude's startup.
// It is only adopted while fresh (what it loaded at start — CLAUDE.md, memory, tools — may have changed since).
const assistantSpareMaxAge = 10 * time.Minute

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
	if !p.Alive() || time.Since(p.StartedWith().Born) > assistantSpareMaxAge ||
		((p.StartedWith().Agent == "claude" || p.StartedWith().Agent == "codex") && !p.StartedWith().WritePolicy.Equal(writePolicy)) ||
		(launcher != "" && p.StartedWith().Launcher != launcher) || (cwd != "" && p.StartedWith().Cwd != cwd) || !p.MadeFor(n.executionFingerprint(p.StartedWith().Launcher, executionOption(options))) ||
		n.toolSearchStale(p) || n.categoriesStaleSpareLocked(p) { // its endpoint refused tool search (#10365) or its directory's categories changed (#13246)
		return nil
	}
	// A warm spare was started with the ordinary built-in list and shared auto-memory. Inbox must start cold with its
	// restricted tools and without shared auto-memory (#21454).
	if executionOption(options).Origin == originInbox || executionOption(options).Visitor || p.StartedWith().Visitor || p.StartedWith().Agent == traexAgent {
		return nil
	}
	if p.StartedWith().Agent == "claude" && (!sameAssistantProfile(p.ConfigDir(), executionOption(options).ConfigDir) ||
		p.StartedWith().MCPRevision != n.assistantPrepared[assistantPrepareDir(p.StartedWith().Cwd)].mcpMounts.Revision || p.NoAskStale()) {
		return nil
	}
	n.processes.TakeSpare()
	n.processes.Register(p.ID(), "", p)
	n.keeper().registerSession(p) // n.mu held: n.mu -> k.mu
	return p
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
	// The main chat's spare starts with its window as the main conversation's start carries it (assistantSend, #7314).
	execution.MainCompactWindow = n.mainWindowOn(launcher, execution.MainCompactWindow)
	agent, err := n.assistantAgent(context.Background(), launcher)
	if err != nil {
		return err
	}
	if agent == traexAgent || (agent == "claude" && execution.Interactive) {
		// TRAE requires the origin at startup. Interactive Claude needs the mode: it would start before its mode is
		// known, and one in print mode would be adopted by a conversation that asked for interactive.
		n.mu.Lock()
		old := n.processes.Spare()
		n.processes.TakeSpare()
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
	if old != nil && old.Alive() && old.StartedWith().Launcher == launcher && old.StartedWith().Cwd == cwd &&
		((old.StartedWith().Agent != "claude" && old.StartedWith().Agent != "codex") || old.StartedWith().WritePolicy.Equal(writePolicy)) &&
		(old.StartedWith().Agent != "claude" || sameAssistantProfile(old.ConfigDir(), execution.ConfigDir) &&
			old.StartedWith().MCPRevision == n.assistantPrepared[assistantPrepareDir(cwd)].mcpMounts.Revision && !old.NoAskStale()) &&
		old.MadeFor(n.executionFingerprint(launcher, execution)) && time.Since(old.StartedWith().Born) < assistantSpareMaxAge/2 &&
		!n.toolSearchStale(old) && !n.categoriesStaleSpareLocked(old) { // one adoptSpare would refuse: replaced (#10365, #13246)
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
	if n.processes.Spare() != nil { // a concurrent warm won
		n.mu.Unlock()
		p.Stop()
		return nil
	}
	n.processes.KeepSpare(p)
	n.mu.Unlock()
	return nil
}
