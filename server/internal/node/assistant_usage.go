package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
)

// The impossible-usage repair's pure scanning and in-place rewriting core lives in
// internal/node/assistantrecovery/usage.go, and the turn-end repair/retry cadence lives in
// internal/node/assistant/usage_resend.go. This file keeps only the *Node/*nodeassistant.Process adapter.

type usageResendFunc func(ctx context.Context, n *Node, id, cwd, launcher, text string, execution modelExecution) error

func sendAssistantUsageRetry(ctx context.Context, n *Node, id, cwd, launcher, text string, execution modelExecution) error {
	execution.OriginDecisionRequired = true
	_, err := n.assistantSend(ctx, id, cwd, launcher, text, nil, "", "", execution)
	return err
}

// promptTooLong delegates to assistantrecovery.PromptTooLong for root call sites.
func promptTooLong(result string) bool { return assistantrecovery.PromptTooLong(result) }

// checkTurnUsage runs after a claude turn ended (readAssistant's result).
func (n *Node) checkTurnUsage(p *nodeassistant.Process, tooLong bool) {
	n.checkTurnUsageWith(p, tooLong, sendAssistantUsageRetry)
}

func (n *Node) checkTurnUsageWith(p *nodeassistant.Process, tooLong bool, resend usageResendFunc) {
	if resend == nil {
		resend = sendAssistantUsageRetry
	}
	nodeassistant.CheckTurnUsage(nodeUsageTurnDeps{n: n, p: p, resend: resend}, tooLong)
}

type nodeUsageTurnDeps struct {
	n      *Node
	p      *nodeassistant.Process
	resend usageResendFunc
}

func (d nodeUsageTurnDeps) TranscriptPath() string    { return d.n.transcriptPath(d.p.ID()) }
func (d nodeUsageTurnDeps) UsageChecked() int64       { return d.p.UsageCheckedTo() }
func (d nodeUsageTurnDeps) SetUsageChecked(end int64) { d.p.UsageCheckedUpTo(end) }
func (d nodeUsageTurnDeps) IsBusy() bool              { busy, _, _, _ := d.p.Activity(); return busy }
func (d nodeUsageTurnDeps) StopProcess()              { d.n.stopAssistant(d.p.ID()) }
func (d nodeUsageTurnDeps) LogRepairError(err error) {
	d.n.logger.Printf("assistant %s: repair the transcript's usage: %v", d.p.ID()[:8], err)
}
func (d nodeUsageTurnDeps) LogResendError(err error) {
	d.n.logger.Printf("assistant %s: send the refused message again: %v", d.p.ID()[:8], err)
}
func (d nodeUsageTurnDeps) LogResent() {
	d.n.logger.Printf("assistant %s: refused as too long because of it, sent again", d.p.ID()[:8])
}
func (d nodeUsageTurnDeps) LogRepaired(lines, largest int, backup string) {
	d.n.logger.Printf("assistant %s: %d replies reported an impossible usage (up to %d tokens), set to 0 (copy: %s)", d.p.ID()[:8], lines, largest, backup)
}
func (d nodeUsageTurnDeps) TryStopIdleAndCleanup() bool {
	unlock, ok := d.n.assistantExec().Life().TryTake(d.p.ID())
	if !ok {
		return false
	}
	if !d.n.stopIdleAssistant(d.p.ID(), d.p) {
		unlock()
		return false
	}
	d.n.forgetCacheWarm(d.p.ID())
	d.n.cancelAssistantRecovery(d.p.ID())
	unlock()
	return true
}
func (d nodeUsageTurnDeps) WaitExited(timeout time.Duration) {
	select {
	case <-d.p.Exited():
	case <-time.After(timeout):
	}
}
func (d nodeUsageTurnDeps) ClaimTooLongRetry(now time.Time) (bool, bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	mine := d.n.processes.Session(d.p.ID()) == d.p
	retry := mine && nodeassistant.UsageRetryCooldownDue(d.n.usageRetried[d.p.ID()], now)
	if retry {
		if d.n.usageRetried == nil {
			d.n.usageRetried = map[string]time.Time{}
		}
		d.n.usageRetried[d.p.ID()] = now
	}
	return mine, retry
}
func (d nodeUsageTurnDeps) SendRetry(ctx context.Context, text string) error {
	id, cwd, execution, _ := d.p.StartedAs()
	return d.resend(ctx, d.n, id, cwd, d.p.StartedWith().Launcher, text, executionOf(d.p, execution))
}
