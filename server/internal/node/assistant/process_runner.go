package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/resident"
)

// OnConnection has p follow router to the connection it is on (nil: a router of its own, unless it has one). first is
// the first one.
func (p *Process) OnConnection(first Connection, router *resident.Router[Connection]) {
	if router != nil {
		p.owner.Share(first, router)
	} else if p.owner.Router() == nil {
		p.owner.Bind(first, nil)
	}
}

// Connection is the one p is on, nil before it has one.
func (p *Process) Connection() Connection { return p.owner.Load() }

// UnfinishedText is the live text of the turn p runs, "" when it runs none.
func (p *Process) UnfinishedText() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.busy {
		return ""
	}
	return p.partial.String()
}

// StillHosted: p runs in a runner this node process still reads, whose CLI runs.
func (p *Process) StillHosted() bool {
	r := p.runner
	if r == nil || !r.Launched() || r.HandedOff() || r.ChildFinished() || p.stopFlag.Load() || !p.Attributable() {
		return false
	}
	select {
	case <-r.Done():
		return false
	default:
		return true
	}
}

// Stands is p as it is now: what it would have to be started with to be the same but for its command and input, which stay
// p's, where it stands, and what it runs.
func (p *Process) Stands() (agentexec.ProcessStart, agentexec.ProcessRun, modelswitch.Execution) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := ownStart(p.start)
	s.ID, s.LastActive, s.Origin = agentexec.SessionID(p.id), p.lastActive, p.from
	s.Mode, s.Effort, s.Fingerprint, s.CatalogDigest, s.CompactIdleAt = p.mode, p.effort, p.fingerprint, p.catalogDigest, p.compactIdleAt
	s.Categories, s.CategoriesKnown, s.TUINote = p.categories.Value, p.categories.Known, p.tuiNote
	return s, agentexec.ProcessRun{Busy: p.busy, Interrupted: p.turnInterrupted, FinalMessage: p.finalMessage, Context: p.context,
		ParentTextAt: p.parentTextAt, Partial: p.partial.String(), Tasks: slices.Clone(p.tasks), TasksObserved: p.tasksObserved,
		InitSeen: p.initSeen, Lifecycle: p.lifecycle, CategoriesLive: p.categoriesLive, ClaudeVersion: p.claudeVersion, ReplyModel: p.replyModel}, p.model
}
