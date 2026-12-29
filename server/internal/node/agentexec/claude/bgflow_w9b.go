package claude

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/proto"
)

// BgPluginCaps is the snapshot of ccplugin capabilities for one outside Claude
// process. Fields stay unexported to keep this package free of exported records.
type BgPluginCaps struct {
	input             bool
	settings          bool
	permissions       bool
	classicPassedOver bool
	interrupt         bool
}

// NewBgPluginCaps builds a plugin capability snapshot.
func NewBgPluginCaps(input, settings, permissions, classicPassedOver, interrupt bool) BgPluginCaps {
	return BgPluginCaps{
		input:             input,
		settings:          settings,
		permissions:       permissions,
		classicPassedOver: classicPassedOver,
		interrupt:         interrupt,
	}
}

// ReplyAnswers reports whether a message to blocked row s can answer the
// question it asks: no pane and no permission bridge of the plugin owns it.
func (p BgPluginCaps) ReplyAnswers(s proto.Session) bool {
	return !p.permissions && s.Capabilities.Send && s.PaneID == ""
}

// Apply adds what the plugin in claude c takes to row s, which has c's own
// capabilities (OutsideCapabilities).
func (p BgPluginCaps) Apply(s proto.Session, c BgProc) proto.Session {
	if p.input {
		s.Capabilities.Send = true
		s.Capabilities.PluginInput = true // the owner's messages go in as their input
		s.ReadOnlyReason = ""
		if p.settings {
			s.Capabilities.Model = proto.Bool(true)
			s.Efforts = slices.Clone(proto.EffortLevels)
		}
	}
	if c.status == "busy" && p.interrupt {
		s.Capabilities.Interrupt = true
	}
	if p.permissions {
		s.Capabilities.Approve = true
	}
	return s
}

// ComputerAttention is why a blocked session from source, whose dialog no card
// shows, needs its owner at the computer.
func (p BgPluginCaps) ComputerAttention(source string) string {
	switch {
	case p.classicPassedOver:
		return proto.AttentionClaudePluginPassedOver
	case source == proto.SourceClaudeDesktop && p.permissions:
		return proto.AttentionClaudeDesktopComputer
	}
	return proto.AttentionClaudeComputer
}

// BgProc is the execution-package view of a live Claude process that runs
// outside Persona's panes. The node builds it from its process registry; every
// field stays unexported so this package never grows an exported-field record.
type BgProc struct {
	pid                 int
	sessionID           string
	entrypoint          string
	cwd                 string
	name                string
	nameSource          string
	kind                string
	status              string
	statusUpdatedAt     int64
	parkedJobID         string
	jobID               string
	spare               bool
	startedAt           int64
	procStart           string
	messagingSocketPath string
	peerProtocol        int
	tmux                string
	dir                 string
}

// NewBgProc builds a BgProc from the process fields the outside/bg flows need.
func NewBgProc(
	pid int,
	sessionID, entrypoint, cwd, name, nameSource, kind, status string,
	statusUpdatedAt int64,
	parkedJobID, jobID string,
	spare bool,
	startedAt int64,
	procStart, messagingSocketPath string,
	peerProtocol int,
	tmux, dir string,
) BgProc {
	return BgProc{
		pid:                 pid,
		sessionID:           sessionID,
		entrypoint:          entrypoint,
		cwd:                 cwd,
		name:                name,
		nameSource:          nameSource,
		kind:                kind,
		status:              status,
		statusUpdatedAt:     statusUpdatedAt,
		parkedJobID:         parkedJobID,
		jobID:               jobID,
		spare:               spare,
		startedAt:           startedAt,
		procStart:           procStart,
		messagingSocketPath: messagingSocketPath,
		peerProtocol:        peerProtocol,
		tmux:                tmux,
		dir:                 dir,
	}
}

// OutsideCapabilities decides the capability set and read-only reason for a
// Claude outside Persona's panes. Read is always granted; send is granted only
// when the peer inbox is one the node can reach. It is the pure decision core
// of the outside capability projection.
func OutsideCapabilities(c BgProc) (*proto.SessionCapabilities, string) {
	caps := &proto.SessionCapabilities{
		Read:         true,
		Modes:        proto.CanModes(false),
		QueueEdit:    proto.Bool(false),
		QueueSendNow: proto.Bool(false),
	}
	p, has := peer.NewPeer(c.pid, c.messagingSocketPath, c.peerProtocol, c.dir)
	switch {
	case has && peer.Reachable(p):
		caps.Send = true
		// A turn it runs, or a question it waits on, stops at a message of priority now.
		caps.Interrupt = TurnHeld(c.status)
		return caps, ""
	case c.kind == "bg":
		return caps, proto.ReadOnlyClaudeBg
	case !has:
		return caps, proto.ReadOnlyClaudeNoInbox
	}
	return caps, proto.ReadOnlyClaudeInbox
}

// EngineEnvNames are the process-environment variable names that name each
// engine's pane. The node supplies its own constants so test overrides keep
// working.
type EngineEnvNames struct {
	herdrCore  string
	orca       string
	orcaLegacy string
	botmux     string
	tern       string
	rex        string
}

// NewEngineEnvNames builds the pane-variable name binding.
func NewEngineEnvNames(herdrCore, orca, orcaLegacy, botmux, tern, rex string) EngineEnvNames {
	return EngineEnvNames{
		herdrCore:  herdrCore,
		orca:       orca,
		orcaLegacy: orcaLegacy,
		botmux:     botmux,
		tern:       tern,
		rex:        rex,
	}
}

// EnginePaneRefs are the panes a process's engine pane variables name, rendered
// as the hosts write PaneIDs. envPane resolves the herdr session-qualified pane
// through the node host; the remaining bindings are the qualified host refs.
func EnginePaneRefs(env map[string]string, envPane func(func(string) string) string, names EngineEnvNames) []string {
	var out []string
	add := func(kind, id string) {
		if id != "" {
			out = append(out, host.PaneRef{Kind: kind, ID: id}.String())
		}
	}
	if p := envPane(func(name string) string { return env[name] }); p != "" {
		out = append(out, p) // herdr's pane ids are stored as they are, a named session's qualified
	}
	add(host.HerdrCore, env[names.herdrCore])
	add(host.Orca, env[names.orca])
	add(host.Orca, env[names.orcaLegacy])
	add(host.Botmux, env[names.botmux])
	add(host.Tern, env[names.tern])
	add(host.Rex, env[names.rex])
	return out
}

// PaneGraceSeen records when the outside-claude list first and last saw a
// claude process, with its start token so a reused pid is told apart.
type PaneGraceSeen struct {
	start string
	first time.Time
	last  time.Time
}

// newPaneGraceSeen records the first sight of a process.
func newPaneGraceSeen(start string, now time.Time) PaneGraceSeen {
	return PaneGraceSeen{start: start, first: now}
}

// ObservePaneGrace applies one claude-in-pane sighting to the per-pid book and
// reports whether the first sight is still inside grace. Entries not looked at
// for forget are pruned; a changed start token (pid reuse) restarts the clock.
// The map is owned by the node (its mutex stays there); this is the pure state
// transition.
func ObservePaneGrace(m map[int]PaneGraceSeen, pid int, procStart string, now time.Time, grace, forget time.Duration) bool {
	for p, e := range m { // gone (the list is rebuilt every second): forget it
		if now.Sub(e.last) > forget {
			delete(m, p)
		}
	}
	e, ok := m[pid]
	if !ok || e.start != procStart { // first seen, or the pid now belongs to another process
		e = newPaneGraceSeen(procStart, now)
	}
	e.last = now
	m[pid] = e
	return now.Sub(e.first) < grace
}
