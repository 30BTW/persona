package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
)

// Activity is what p does right now, read at one moment.
func (p *Process) Activity() (busy, compacting, manual bool, tasks int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy, p.compacting, p.manual, len(p.tasks)
}

// CompactionView is what the rules about compacting before an input read of p.
func (p *Process) CompactionView() compactbeforeinput.View {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := compactbeforeinput.NewView(p.start.Agent).WithContext(p.context, p.start.DeclaredWindow).
		WithProcess(p.busy, p.compacting, p.manual, p.releaseCompaction, slices.ContainsFunc(p.written, p.holdsLocked))
	if p.cx != nil {
		p.cx.mu.Lock()
		defer p.cx.mu.Unlock()
		v = v.WithTurn(p.cx.turnID, len(p.cx.asks))
	}
	return v
}

// compactionIsOf: the compaction p runs is the one the record says started at startedAt.
func (p *Process) compactionIsOf(startedAt time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return W122CompactGenerationMatches(startedAt, p.compactionStartedAt)
}

// CompactionAsked marks p as running a compaction someone asked for, whose end is reported in lang.
func (p *Process) CompactionAsked(lang i18n.Lang, startedAt time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.compacting, p.compacted, p.manual = true, true, true
	p.compactLang, p.compactCanceled = lang, false
	p.compactionStartedAt = startedAt
	p.lastActive = startedAt
}

// BeginIdleCompaction marks p as compacting before it is let go, unless it ended or works by now; tokens is what it has
// in its context.
func (p *Process) BeginIdleCompaction(startedAt time.Time) (tokens int, begun bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.Alive() || p.workingLocked() || len(p.controls) > 0 {
		return 0, false
	}
	p.compacting, p.compacted = true, true
	p.releaseCompaction = true
	p.compactionStartedAt = startedAt
	p.compactLang, p.compactCanceled = "", false
	p.lastActive = startedAt
	return p.context, true
}

// compactInput is the /compact user message, its fields in the order the map it once was encoded them.
type compactInput struct {
	Message struct {
		Content string `json:"content"`
		Role    string `json:"role"`
	} `json:"message"`
	Type string `json:"type"`
}

// Compact has p compact what it has in its context now: over its app-server, or as the user's command, which is made only
// for a CLI that reads one.
func (p *Process) Compact(ctx context.Context, command func() string) error {
	if p.cx != nil {
		return p.cx.Compact(ctx)
	}
	return p.WriteCompact(command())
}

// KeepsRefusedTurn: p goes on from the turns it has in memory, so one that is cut from its transcript is gone only for the
// next process.
func (p *Process) KeepsRefusedTurn() bool { return p.start.Agent == "claude" }

// WriteCompact sends p the compaction command.
func (p *Process) WriteCompact(command string) error {
	line := compactInput{Type: "user"}
	line.Message.Role, line.Message.Content = "user", command
	b, _ := json.Marshal(line)
	return p.Write(b)
}

// CompactionNotSent takes compactionAsked back: the command did not reach the agent.
func (p *Process) CompactionNotSent() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.compacting, p.manual = false, false
	p.compactionStartedAt = time.Time{}
}

// CompactionInProgress reports whether the process is itself running a compaction: an idle compaction
// (p.compacting), an explicit /compact (p.manual, whose end is reported on the turn result/boundary), or the
// compaction before an idle release (p.releaseCompaction). Callers need not hold p.mu; the flags are
// read under the lock.
func (p *Process) CompactionInProgress() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.compacting || p.manual || p.releaseCompaction
}
