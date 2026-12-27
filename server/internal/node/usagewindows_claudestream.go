package node

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// After a model reply, Claude Code's stream-json output carries a rate_limit_event with the windows of the account the
// process runs on (#12855, docs/server/usage-windows.md): rate_limit_info.unifiedWindows holds five_hour and seven_day,
// each with utilization (a fraction) and resetsAt (epoch seconds), measured on Claude Code 2.1.330. The node already
// reads that stream for its Claude assistant conversations (readAssistant), so every turn refreshes the windows with no
// process, credential or request of its own. An event without unifiedWindows (an API key or a gateway) adds nothing.

// claudeStreamLocalPlan resolves the non-secret .claude.json plan metadata for a stream conversation's launcher and
// config directory choice strictly to a single execution profile (never falling back across distinct profiles).
func (n *Node) claudeStreamLocalPlan(launcher, configDir string) orchestrator.ClaudeLocalPlan {
	if n.sessionScope != nil {
		return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, n.sessionScope.claude))
	}
	if configDir == "default" {
		return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, ""))
	}
	if configDir != "" {
		expanded := proto.ExpandHome(configDir, n.home)
		if !filepath.IsAbs(expanded) {
			return orchestrator.ClaudeLocalPlan{}
		}
		return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, expanded))
	}
	if launcher == "" {
		return orchestrator.ClaudeLocalPlan{}
	}
	profileDir := n.assistantConfigDir(launcher, "")
	if !filepath.IsAbs(profileDir) {
		return orchestrator.ClaudeLocalPlan{}
	}
	return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, profileDir))
}

// claudeStreamUsage keeps a rate_limit_event line as its launcher's usage source, the way a local runtime's
// usage.windows report is kept (runtimeUsageWindows): nothing while collection is off, the newest sample wins, and the
// next polls keep it like any quiet source.
func (n *Node) claudeStreamUsage(launcher, configDir string, line []byte, now time.Time) {
	a, ok := usagequota.ParseClaudeRateLimitEvent(line, now)
	if !ok {
		return
	}
	local := n.claudeStreamLocalPlan(launcher, configDir)
	usagequota.ApplyClaudeLocalPlan(&a, local.Plan(), local.FromDisplayName(), local.AccountKey())
	source := usagequota.ClaudeStreamUsageKey(launcher, configDir)
	n.restoreUsageWindows(now)
	st := &n.usageWin
	st.mu.Lock()
	if st.off || a.SampledAt.Before(st.accounts[source].SampledAt) {
		st.mu.Unlock()
		return
	}
	accounts := st.copyAccounts()
	accounts[source] = proto.UsageNodeAccount{UsageAccount: a, AccountKey: local.AccountKey(), SourceKey: source}
	st.setAccounts(accounts, now)
	st.mu.Unlock()
	n.persistUsageWindows()
}

// usage.windows.refresh runs one manual polling round. The mode decision lives
// in the orchestrator leaf; this RPC keeps the *Node snapshot/round wiring.
func init() { nodeRPC("usage.windows.refresh", (*Node).usageWindowsRefresh) }

func (n *Node) usageWindowsRefresh(ctx context.Context, _ struct{}) (proto.UsageSnapshot, error) {
	st := &n.usageWin
	st.mu.Lock()
	off := st.off
	st.mu.Unlock()
	if off {
		return n.usageSnapshot(), nil
	}
	n.refreshUsageWindowsMode(ctx, orchestrator.Manual)
	if err := ctx.Err(); err != nil {
		return proto.UsageSnapshot{}, fmt.Errorf("usage windows refresh: %w", err)
	}
	return n.usageSnapshot(), nil
}
