package assistant

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// BlockerCode names one reason a manager is not idle. The set is closed (docs/assistant/manager-handover.md, "Blocker
// codes"): a new code is added there first, and a client shows an unknown one as "other".
type BlockerCode string

// The manager-layer codes that idle reports today.
const (
	BlockerConversationTurn       BlockerCode = "conversation_turn"
	BlockerConversationCompaction BlockerCode = "conversation_compaction"
	BlockerMachineUnreachable     BlockerCode = "machine_unreachable"
	BlockerHubRequest             BlockerCode = "hub_request"
	BlockerNodeRequest            BlockerCode = "node_request"
	BlockerHubEventBacklog        BlockerCode = "hub_event_backlog"
	BlockerExtensionRequest       BlockerCode = "extension_request"
	BlockerTaskStarting           BlockerCode = "task_starting"
	BlockerScheduleSending        BlockerCode = "schedule_sending"
	BlockerChannelAnswer          BlockerCode = "channel_answer"
	BlockerWorkTriage             BlockerCode = "work_triage"
)

// MaxBlockerRefs caps the refs one blocker carries: Count is the whole number, refs are examples.
const MaxBlockerRefs = 5

// BlockerRef points at one thing that holds the manager back: a conversation, for example.
type BlockerRef struct {
	Kind  string
	ID    string
	Title string
}

// Blocker is one reason the manager is not idle, with how many things hold it there.
type Blocker struct {
	Code  BlockerCode
	Count int
	Refs  []BlockerRef // at most MaxBlockerRefs
	// Message is the human sentence for logs. Clients never read it: they use Code.
	Message string
}

// IdleReport lists every blocker that holds the manager back, in the order they are checked. An empty report is idle.
type IdleReport struct {
	Blockers []Blocker
}

// Idle says whether the manager has no blocker.
func (r IdleReport) Idle() bool { return len(r.Blockers) == 0 }

// Reason is the first blocker's sentence (or "" when idle). It keeps the single-reason form callers had before.
func (r IdleReport) Reason() string {
	if r.Idle() {
		return ""
	}
	return r.Blockers[0].Message
}

// add records a blocker when count is positive; refs beyond MaxBlockerRefs are dropped.
func (r *IdleReport) add(code BlockerCode, count int, message string, refs ...BlockerRef) {
	if count <= 0 {
		return
	}
	if len(refs) > MaxBlockerRefs {
		refs = refs[:MaxBlockerRefs]
	}
	r.Blockers = append(r.Blockers, Blocker{Code: code, Count: count, Refs: refs, Message: message})
}

// merge appends the blockers of o after r's.
func (r *IdleReport) merge(o IdleReport) IdleReport {
	r.Blockers = append(r.Blockers, o.Blockers...)
	return *r
}

// Idle says whether the manager can stop now without cutting its own work off, and what holds it when not:
// manager.RunBuiltin asks before the built-in manager's service starts again on a new binary. Its outbox holds
// nothing back: what it keeps for the hub waits in its database and goes once it runs again.
type Idle func(ctx context.Context) IdleReport

// extServing is what idle needs of the extensions (extmgr.Manager): the requests relayed to them being served.
type extServing interface{ Serving() int64 }

// managerIdle is a running manager's Idle: no request being answered (the hub's: an app's call, an extension's; the
// computers': an agent's tool call, a write the gate forwarded), no hub event waiting to be handled, no request or
// stream of the extensions' going (a voice call), and its service idle. A computer's card or question waits on a
// person, and is taken up again after a restart: it holds nothing back. Every blocker is reported, not only the first.
func managerIdle(ctx context.Context, b *BusHub, s *Service, ext extServing) IdleReport {
	// Each counter is read once: the count and the sentence built from it must agree.
	var r IdleReport
	answering := b.answering.Load()
	r.add(BlockerHubRequest, int(answering),
		fmt.Sprintf("answering %d request(s) of the hub's (an app's call, an extension's)", answering))
	nodeAnswering := s.nodeAnswering.Load()
	r.add(BlockerNodeRequest, int(nodeAnswering),
		fmt.Sprintf("answering %d request(s) of the computers' (an agent's tool call)", nodeAnswering))
	pending := b.pending.Load()
	r.add(BlockerHubEventBacklog, int(pending),
		fmt.Sprintf("%d event(s) of the hub's not handled yet", pending))
	if ext != nil {
		n := ext.Serving()
		r.add(BlockerExtensionRequest, int(n),
			fmt.Sprintf("%d request(s) or stream(s) of the extensions' open (a voice call, a live view)", n))
	}
	return r.merge(s.idle(ctx))
}

// waitsOnPerson: a computer's request that waits on a person (a hook's card, an elicitation), however long: it is
// taken up again after a restart, so idle does not wait for it.
func waitsOnPerson(method string) bool {
	return method == "interaction.create" || method == "computer.elicit"
}

// idle: none of its own conversations on a turn (when their machine does not answer it cannot tell, so not idle),
// no turn of an agent's being looked at (agents_work.go), no scheduled task's message and no channel's answer going
// out, and no task agent being started (including its failure bookkeeping).
func (s *Service) idle(ctx context.Context) IdleReport {
	var r IdleReport
	starting := s.taskStarting.Load()
	r.add(BlockerTaskStarting, int(starting), "a task's agent is starting")
	sending := s.schedule().SendingCount()
	r.add(BlockerScheduleSending, sending, "a scheduled task's message is going out")
	s.chans.mu.Lock()
	answering := len(s.chans.answering)
	s.chans.mu.Unlock()
	r.add(BlockerChannelAnswer, answering, "a channel's answer is going out")
	s.work.mu.Lock()
	triaging := len(s.work.triaging)
	s.work.mu.Unlock()
	r.add(BlockerWorkTriage, triaging, "an agent's finished turn is being looked at")
	machine := s.settings(ctx).MachineID
	if machine == "" {
		return r // no machine: none of its conversations can run
	}
	all, err := s.sessions(ctx, machine)
	if err != nil {
		r.add(BlockerMachineUnreachable, 1, "its conversations' machine does not answer: "+err.Error())
		return r
	}
	// A conversation can be on a turn and compacting at once (a node reports both for an explicit compaction), so the
	// two checks are independent: it is counted under each code it holds.
	var turns, compacting []BlockerRef
	var nTurns, nCompacting int
	for _, c := range all {
		if !c.Assistant {
			continue
		}
		ref := BlockerRef{Kind: "conversation", ID: c.SessionID, Title: c.Title}
		if working(c) {
			nTurns++
			if len(turns) < MaxBlockerRefs {
				turns = append(turns, ref)
			}
		}
		if c.Compaction != nil && c.Compaction.State == proto.CompactionRunning {
			nCompacting++
			if len(compacting) < MaxBlockerRefs {
				compacting = append(compacting, ref)
			}
		}
	}
	if nTurns > 0 {
		r.add(BlockerConversationTurn, nTurns, fmt.Sprintf("its conversation %s is on a turn", turns[0].ID), turns...)
	}
	if nCompacting > 0 {
		r.add(BlockerConversationCompaction, nCompacting,
			fmt.Sprintf("its conversation %s is compacting", compacting[0].ID), compacting...)
	}
	return r
}
