package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
)

// checkTurnUsage runs after a claude turn ended (AssistantLine's result): it repairs replies whose reported usage is
// impossible, lets an idle process go that holds the inflated count, and sends a message that was refused as too long
// because of it again, at most once per UsageRetryEvery unless a Stop, a close or a newer message comes first. It takes
// the process in its turn at the conversation, after whatever is being sent or stopped there, and waits for its exit outside it.
// again was registered before the refused turn was over; nil when it was not refused as too long.
func (n *Node) checkTurnUsage(p *nodeassistant.Process, again *nodeassistant.Again) {
	id := p.ID()
	path := n.transcriptPath(id)
	if path == "" {
		return
	}
	lines, largest, backup, err := p.RepairUsage(path)
	if err != nil {
		n.logger.Printf("assistant %s: repair the transcript's usage: %v", id[:8], err)
		return
	}
	if lines == 0 {
		return
	}
	n.logger.Printf("assistant %s: %d replies reported an impossible usage (up to %d tokens), set to 0 (copy: %s)", id[:8], lines, largest, backup)
	if again == nil {
		if n.stopIdleForUsage(id, p) {
			p.AwaitExit(nodeassistant.UsageStopWaitTimeout)
		}
		return
	}
	release := n.execution().Writes().Take(id)
	n.mu.Lock()
	var taken *nodeassistant.Process // nil: a message went in since, or another process has the conversation
	if n.processes.Session(id) == p {
		taken, _ = n.takeUnlessTurningLocked(id)
	}
	now := time.Now()
	retries := taken != nil && nodeassistant.UsageRetryCooldownDue(n.usageRetried[id], now)
	if retries {
		if n.usageRetried == nil {
			n.usageRetried = map[string]time.Time{}
		}
		n.usageRetried[id] = now
	}
	n.mu.Unlock()
	release()
	if taken == nil {
		return
	}
	n.forgetCacheWarm(id)
	p.Stop()
	p.AwaitExit(nodeassistant.UsageStopWaitTimeout)
	if !retries {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), nodeassistant.UsageResendTimeout)
	defer cancel()
	_, cwd, ran, _ := p.StartedAs()
	execution := executionOf(p, ran)
	execution.OriginDecisionRequired = true
	if _, err := n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: p.StartedWith().Launcher, text: prompts.RenderUsageRetry(), again: again}, execution); err != nil {
		n.logger.Printf("assistant %s: send the refused message again: %v", id[:8], err)
		return
	}
	n.logger.Printf("assistant %s: refused as too long because of it, sent again", id[:8])
}

func (n *Node) stopIdleForUsage(id string, p *nodeassistant.Process) bool {
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return false
	}
	defer unlock()
	if !n.stopIdleAssistant(id, p) {
		return false
	}
	n.forgetCacheWarm(id)
	n.cancelAssistantRecovery(id)
	return true
}
