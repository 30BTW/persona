package node

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// readCodex handles everything the app-server writes: responses, notifications, and requests to us (approvals…).
func (n *Node) readCodex(c *nodeassistant.CodexConn, r io.Reader) {
	n.readCodexWithLimit(c, r, nodeassistant.DefaultCodexLineMax)
}

func (n *Node) readCodexWithLimit(c *nodeassistant.CodexConn, r io.Reader, maxLine int) {
	err := nodeassistant.ScanCodexJSONLines(r, maxLine, func(line []byte) {
		var m agentexec.CodexMessage
		if json.Unmarshal(line, &m) != nil {
			return
		}
		c.Receive(m)
	})
	c.Process().StopUnread(ownerOf(c.Process(), n).logger, "codex "+c.StartedWith().Key, err) // the exit goroutine in spawnCodex cleans up
}

// handleCodex answers a request of the app-server's own and takes in what it notified.
func (n *Node) handleCodex(c *nodeassistant.CodexConn, m agentexec.CodexMessage) {
	switch {
	case m.Method != "" && len(m.ID) > 0:
		ctx, cancel := context.WithCancel(context.Background())
		c.Serve(ctx, cancel, m, nil, n.codexDecider(c))
	case m.Method != "":
		n.codexNotified(c, m.Method, json.RawMessage(m.Params))
	}
}

func (n *Node) codexNotified(c *nodeassistant.CodexConn, method string, params json.RawMessage) {
	if method == "deprecationNotice" {
		return
	}
	c.Noticed(method, params)
	n, p := ownerOf(c.Process(), n), c.Process()
	ev, ok := nodeassistant.ParseW123CodexNotification(params)
	if !ok {
		return
	}
	thread := c.Heard(ev.ThreadID(), nodeassistant.CodexNotificationActivityTurn(method, ev))
	if !nodeassistant.CodexThreadMatches(ev.ThreadID(), thread) {
		return // a subagent's thread: its items are in the main rollout's events anyway
	}
	switch method {
	case "thread/queue/changed":
		// The persistent queue changed out of band (TUI, another client, auto-drain). Refresh the
		// projection cache so the next session list shows the new queue without a wire read on it.
		if ev.ThreadID() == "" || ev.ThreadID() == thread {
			n.refreshAssistantCodexQueue(c, thread)
		}
	case "turn/plan/updated":
		if c.PlanUpdated(ev.ThreadID(), ev.TurnID(), params) {
			n.notifyCodex()
		}
	case "thread/reverted":
		c.PlanGone()
		n.notifyCodex()
	case "thread/closed", "thread/archived":
		c.ThreadGone(ev.ThreadID())
		n.notifyCodex()
	case "thread/settings/updated":
		c.SettingsChanged(ev)
		n.notifyCodex()
	case "turn/started":
		if !c.TurnStarted(ev.ThreadID(), ev.TurnObjectID()) {
			return // a duplicate notification after turn/completed cannot make the same turn active again
		}
		n.suggests.DropNative(p.ID())
		n.ttft.armIfUnarmed(p.ID(), time.Now(), ev.TurnObjectID())
		had, resumed := p.CodexTurnStarted()
		n.clearExitErrorBy(p)
		if resumed {
			n.notifySessions()
		}
		if had {
			n.emitLive(p, "")
		}
	case "item/started":
		if ev.ItemType() == "fileChange" {
			c.ChangesFiles(ev.ItemID(), ev.ItemChangePaths())
		}
		if ev.ItemType() != "agentMessage" {
			return
		}
		// A new message: the last one is in the rollout by now; clear the live copy so it is not shown twice.
		if p.CodexMessageStarted() {
			n.emitLive(p, "")
		}
	case "item/agentMessage/delta":
		if ev.Delta() != "" {
			n.ttft.firstToken(p.ID(), time.Now(), ev.TurnID())
		}
		n.showText(p, ev.Delta(), true)
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		if ev.Delta() != "" {
			n.ttft.firstToken(p.ID(), time.Now(), ev.TurnID())
		}
	case "thread/tokenUsage/updated":
		if model := c.TurnModel(); c.NoteRequest(ev.InputTokens(), ev.ContextWindow(), model) {
			go n.stopCodexLoop(c, ev.InputTokens(), ev.ContextWindow(), model)
		}
	case "thread/compacted":
		if !n.successorCompacts(p) {
			n.codexCompacted(c)
		}
	case "item/completed":
		c.ItemEnded(ev.ItemID())
		if ev.ItemType() == "commandExecution" {
			requestTaskSync(c.Process())
		}
		if ev.ItemType() == "contextCompaction" && !n.successorCompacts(p) {
			n.codexCompacted(c)
		}
		if ev.ItemType() == "agentMessage" {
			p.CodexMessageEnded(ev.ItemText())
			n.emitLive(p, ev.ItemText()) // until the item arrives from the rollout
		}
		if f, err := n.file(p.ID()); err == nil {
			n.refresh(p.ID(), f)
		}
	case "turn/completed":
		n.ttft.clearPending(p.ID())
		c.TurnEnded(ev.TurnObjectID())
		var failure, failureKind string
		modelServiceFailure := false
		failure, failureKind, modelServiceFailure = nodeassistant.W123CodexTurnFailure(ev.TurnStatus(), ev.TurnError())
		if stop, model := c.EndTurnLoop(); stop != "" {
			// The loop's interrupt (assistant_codex_compaction_loop.go): the user's to act on, never a "Continue".
			if failure == "" {
				failure, failureKind, modelServiceFailure = stop, proto.TurnErrorUser, false
			}
			n.leaveLoopingFallback(p.ID(), model)
		}
		if failure != "" {
			n.logger.Printf("assistant codex %s: turn %s: %s", short(p.ID()), ev.TurnStatus(), failure)
		}
		failureKinds, failureKind := nodeassistant.W123CodexFailureKinds(failureKind, modelServiceFailure, assistantModelServiceFailure)
		recovering := n.recoverAssistantResult(p, failure != "", failure, failureKinds...)
		if !recovering {
			n.clearAssistantRecovery(p, failure == "")
			if failure != "" {
				n.handleModelRouteFailure(p, failure)
			}
		}
		manual, turnOK := p.CodexTurnEnded(recovering, ev.TurnStatus() == "completed", failure, failureKind)
		n.clearExitErrorBy(p)
		if manual && !n.successorCompacts(p) { // the turn the compaction ran in ended before its item came: done, unless it failed
			n.compactionEnded(p.ID(), snippet(failure))
		}
		if f, err := n.file(p.ID()); err == nil {
			n.refresh(p.ID(), f)
		}
		n.emitLive(p, "")
		if !recovering {
			if !manual {
				n.maybeSampleCodexAssistant(p, c, thread, ev.TurnObjectID(), turnOK)
			}
			n.notifySessions()
			if p.Retiring() {
				n.settleSoon(p)
			}
		}
		requestTaskSync(c.Process())
	case "error":
		if !ev.WillRetry() {
			n.logger.Printf("assistant codex %s: %s", short(p.ID()), ev.ErrorMessage())
		}
	case "serverRequest/resolved":
		// Answered some other way (the turn was interrupted): drop the phone's question.
		c.AnsweredElsewhere(string(ev.RequestID()))
	}
}
