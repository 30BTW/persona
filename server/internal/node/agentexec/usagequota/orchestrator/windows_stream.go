package orchestrator

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// AcceptClaudeStream keeps a rate_limit_event line as its launcher's usage source, the way a local runtime's
// usage.windows report is kept (AcceptRuntimeReport): nothing while collection is off, the newest sample wins, and the
// next polls keep it like any quiet source.
func (w *Windows) AcceptClaudeStream(launcher, configDir string, line []byte, now time.Time) {
	a, ok := usagequota.ParseClaudeRateLimitEvent(line, now)
	if !ok {
		return
	}
	local := w.sources.claudeStreamPlan(launcher, configDir)
	usagequota.ApplyClaudeLocalPlan(&a, local.Plan(), local.FromDisplayName(), local.AccountKey())
	source := usagequota.ClaudeStreamUsageKey(launcher, configDir)
	w.Restore(now)
	w.mu.Lock()
	if w.off || a.SampledAt.Before(w.accounts[source].SampledAt) {
		w.mu.Unlock()
		return
	}
	accounts := w.copyAccounts()
	accounts[source] = proto.UsageNodeAccount{UsageAccount: a, AccountKey: local.AccountKey(), SourceKey: source}
	w.setAccounts(accounts, now)
	w.mu.Unlock()
	w.persist()
}

// ManualRefresh runs one manual polling round (usage.windows.refresh) and returns the snapshot afterwards.
func (w *Windows) ManualRefresh(ctx context.Context) (proto.UsageSnapshot, error) {
	w.mu.Lock()
	off := w.off
	w.mu.Unlock()
	if off {
		return w.Snapshot(), nil
	}
	w.Refresh(ctx, Manual)
	if err := ctx.Err(); err != nil {
		return proto.UsageSnapshot{}, fmt.Errorf("usage windows refresh: %w", err)
	}
	return w.Snapshot(), nil
}
