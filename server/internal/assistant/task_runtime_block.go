package assistant

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const reportedBlockRecheck = time.Hour

func newTaskRuntimeBlock(t Todo, a SessionRef, w *assistantwire.TaskWaitState, pr, reason string, now time.Time) (*stages.TaskRuntimeBlock, bool) {
	b := &stages.TaskRuntimeBlock{Agent: a, Reason: clip(oneLine(reason), 200), Since: now.UTC(), Due: now.Add(reportedBlockRecheck).UTC()}
	if w == nil {
		return b, true
	}
	b.Target, b.Reason = w.Target.Ref, clip(oneLine(w.Reason), 200)
	if !w.Until.IsZero() {
		b.Due = w.Until
		return b, false
	}
	if w.WaitingOn == assistantwire.WaitUser {
		b.Due = time.Time{}
		return b, true
	}
	if runtimeDeploymentWait(w) != nil {
		b.Due = time.Time{}
		return b, false // The existing serving-commit observer supplies the event.
	}
	ref, checksTab := runtimeWaitPR(w.Target.Ref)
	if w.WaitingOn == assistantwire.WaitExternal && (runtimeWaitSource(t, w) != "" || sameReplyPR(pr, ref)) {
		if !checksTab {
			b.Due = time.Time{}
		}
		return b, false
	}
	b.Recheck = true
	if w.WaitingOn == assistantwire.WaitExternal {
		b.Due = now.Add(stages.UnobservedWait).UTC()
	}
	return b, true // A named check or lock alone is still not a subscription.
}

func (t Todo) currentRuntimeBlock() *stages.TaskRuntimeBlock {
	b := t.runtimeBlock
	// Structured progress waits predate blocked-report receipts. Reconstruct the
	// same stable deadline signal for their one current Agent, including after
	// restart, without inventing a provider subscription or rewriting history.
	if b == nil && t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil &&
		t.WaitState.WaitingOn == assistantwire.WaitExternal && !t.runtimeAt.IsZero() {
		var agent SessionRef
		for _, a := range t.Agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			linked := taskRepositoryAgentLinkedAt(t, a.MachineID, a.SessionID)
			if linked.IsZero() || linked.After(t.runtimeAt) {
				continue
			}
			if agent.SessionID != "" {
				return nil
			}
			agent = SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
		}
		if agent.SessionID != "" {
			b, _ = newTaskRuntimeBlock(t, agent, t.WaitState, "", t.WaitState.Reason, t.runtimeAt)
			source := runtimeWaitSource(t, t.WaitState)
			b.Recheck = !ciPRURL.MatchString(source) && githubIssueURL(source) == ""
			if t.WaitState.Until.IsZero() && b.Recheck {
				b.Due = t.runtimeAt.Add(stages.UnobservedWait)
			}
		}
	}
	if b == nil || t.DoneAt != nil || t.runtimeObservedWait || t.ReopenedAt != nil && b.Since.Before(*t.ReopenedAt) {
		return nil
	}
	if linked := taskRepositoryAgentLinkedAt(t, b.Agent.MachineID, b.Agent.SessionID); linked.IsZero() || linked.After(b.Since) {
		return nil
	}
	if b.Target != "" && (t.Phase != assistantwire.TaskPhaseWaiting || t.WaitState == nil || t.WaitState.Target.Ref != b.Target) {
		return nil
	}
	return b
}

func (t Todo) stoppedRuntimeBlock(agents []proto.Session) *stages.TaskRuntimeBlock {
	b := t.currentRuntimeBlock()
	if b != nil {
		for _, c := range currentTaskAgents(agents, supersededAgents(t, agents)) {
			if c.MachineID == b.Agent.MachineID && c.SessionID == b.Agent.SessionID && c.State != proto.StateWorking &&
				!c.Starting && !c.AwaitsReply && len(c.Queued) == 0 && taskAgentSettledIn(t, agents, c) {
				return b
			}
		}
	}
	return nil
}

func blockStalledSignal(b stages.TaskRuntimeBlock, t Todo, now time.Time) superviseSignal {
	return superviseSignal{Todo: t.ID, Kind: sigStalled, Report: upReportBlocked, Machine: b.Agent.MachineID,
		Session: b.Agent.SessionID, Key: blockKey(b), Detail: b.Reason, Minutes: int(now.Sub(b.Since).Minutes())}
}

func blockKey(b stages.TaskRuntimeBlock) string {
	return b.Agent.SessionID + "@blocked:" + b.Since.UTC().Format(time.RFC3339Nano) + ":" + b.Due.UTC().Format(time.RFC3339Nano)
}

func blockHealth(b stages.TaskRuntimeBlock, now time.Time) string {
	return fmt.Sprintf("blocked, waiting for %s, since %s", b.Reason, b.Since.In(now.Location()).Format("15:04"))
}

func (g superviseSignal) reportedBlock() bool {
	return g.Kind == sigStalled && g.Report == upReportBlocked
}
