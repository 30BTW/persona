package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// Read the launch snapshot under the same lock as runner handover.
// offerTools is the list p's conversation advertises (nodeassistant.ListedTools.Offer) and the catalog p was started on.
func (p *Process) OfferTools(stored *record.OpeningRecord, awaiting bool, offered string) (list, digest string, pinned bool) {
	p.mu.Lock()
	starting, digest := p.opening, p.catalogDigest
	p.mu.Unlock()
	list, pinned = p.toolLists.Offer("", stored, starting, awaiting, offered)
	return list, digest, pinned
}

// OpenedOn is the opening record p was started on, nil for none.
func (p *Process) OpenedOn() *record.OpeningRecord { return p.opening }

// ListedIn is opening with the tool list p runs with.
func (p *Process) ListedIn(opening *record.OpeningRecord) *record.OpeningRecord {
	return opening.WithToolList(p.toolLists.List(""), p.StartupCatalog())
}

// ToolsReady waits until Claude Code connected Persona's tools at its start (mcpcatalog.ClaudeStartup).
func (p *Process) ToolsReady(ctx context.Context, space bool) error {
	return p.mcpStartup.EnsureReady(ctx, space, p.ControlAnswer)
}

// AwaitsTools has toolsReady watch for them.
func (p *Process) AwaitsTools(logf func(string, ...any)) { p.mcpStartup.Arm(logf) }

// ToolsNoted keeps what is to be said about the tools p started with.
func (p *Process) ToolsNoted(notice string) { p.startNotice.Set(notice) }

func (p *Process) CatalogTold(digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.catalogDigest = digest
}

func (p *Process) StartupCatalog() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.catalogDigest
}
