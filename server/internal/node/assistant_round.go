package node

import (
	"cmp"
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// The background supervisor's rounds (#7315, docs/assistant/unified-entry.md "Each round starts clean"). The manager
// marks a supervision message to the background supervisor as a round (assistant.send supervise_round). The node then
// stops the conversation's idle process and resumes it at the end of its first turn, `claude -p --resume <id>
// --resume-session-at <uuid>`, so the model reads the start brief and this round, not every round before it. The
// conversation id, its file and its row stay the same: Claude Code appends the round to the same file as a branch from
// that line, which the transcript reader keeps in view (transcript/branch.go), and a later plain --resume (the owner
// writing there) continues the latest round. The round's process gets only the tools supervision uses: Persona's own
// MCP server, told PERSONA_TOOL_SET=supervise (the manager narrows the list it gives), and the built-ins
// roundBuiltinTools.
//
// Every assistant.send says which tool set it needs: supervise_round asks for the round's, and its absence (the owner's
// message, a supervision message once assistant.background_supervisor_keeps_context is on, a manager from before
// #7315) for every tool. A round's process that has settled (not working, workingLocked, and silent for
// assistantSettle) when a message needing every tool comes is replaced by a plain --resume with every tool and no round
// state, so it is compacted when idle again (stopSettled; a fresh round stops the process the same way). Replacing one
// still working (a turn, one Claude Code started, background tasks, a compaction, a message it queued or has not
// reported on yet) would lose that work, so there is no second queue at the node: a round's process reports itself
// working until it settled (assistantSessionsIn), and the manager keeps its supervision messages in its persisted relay
// queue meanwhile. A message that needs every tool and comes anyway (the owner's, a relay racing the row) while the
// process runs a turn waits for that turn, up to roundTurnWait (30 s), inside its send and holding the conversation's
// locks, then goes into a plain resume with every tool (awaitRoundTurn); a Stop meanwhile ends the round at once and the
// message goes in once that process exited (stopAwaited). Past the wait, with only background tasks running, or as Claude Code begins a turn of
// its own after the wait looked, the message goes into the working process as Claude Code queues it (the owner's
// preempting a background round, as assistant/owner_preempt.go says) and runs once on the round's tools; the process is
// then marked to retire and is let go once it settled (roundSettled), so the next message starts a process with every
// tool.
//
// --resume-session-at is a print-mode flag Claude Code does not document. It is used only where it was measured: Claude
// Code (not Codex, an agent runtime or a guest), roundMinClaude or later, an idle
// process with no background tasks, and an anchor found on the transcript's latest chain (roundAnchor). Anything else
// sends as before and says why in the answer (context "kept"); a round whose process does not start is sent once more
// as before. A round's process has started when it prints its init (readAssistant): one that refuses the anchor prints
// only a result with no turn and exits 1.

// The answer's context: the round started from the first turn (fresh), or went in as before (kept), and why.
const (
	roundFresh          = nodeassistant.W123RoundFresh
	roundKept           = nodeassistant.W123RoundKept
	roundWhyBusy        = nodeassistant.W123RoundWhyBusy
	roundWhyUnsupported = nodeassistant.W123RoundWhyUnsupported
	roundWhyNoAnchor    = nodeassistant.W123RoundWhyNoAnchor
	roundWhyStartFailed = nodeassistant.W123RoundWhyStartFailed
)

// roundMinClaude is the first Claude Code --resume-session-at was measured on (2.1.322); older ones keep the context.
var roundMinClaude = nodeassistant.W123RoundMinClaude

// roundBuiltinTools are a round's built-in tools: what supervision uses (reading evidence, gh in Bash, a skill), none of
// the others the assistant gets (assistantBuiltinTools), and ToolSearch, which --tools filters too: with nothing
// deferred Claude Code lists no ToolSearch (measured on 2.1.322, where leaving it out added a DeferredToolPlaceholder
// tool instead), and a Persona tool the manager defers can still be loaded (#5839).
const roundBuiltinTools = nodeassistant.W123RoundBuiltinTools

// roundToolSet names the round's tool set to the manager (PERSONA_TOOL_SET, mcp.tools tool_set).
const roundToolSet = nodeassistant.W123RoundToolSet

// spawnRound is how a process starts for a round or a pending assistant rewind: resumed at anchor, with tool set
// toolSet. When rewind is true, the process is a normal full-tool conversation resuming at a rewind anchor (fail-closed
// on anchor rejection, never a supervision round). The zero value is an ordinary start, with every tool.
type spawnRound struct {
	anchor, toolSet string
	rewind          bool
}

// roundResult is what became of a round asked for by one assistant.send, for its answer.
type roundResult struct {
	mu      sync.Mutex
	context string // roundFresh or roundKept
	why     string
	bytes   int64 // the transcript's size when the round was decided (the manager replaces an outgrown one)
	decided bool  // false while nothing was decided (the send did not run)
}

type roundKey struct{}

// withSuperviseRound marks ctx as an assistant.send of a round, with what becomes of it.
func withSuperviseRound(ctx context.Context) (context.Context, *roundResult) {
	r := &roundResult{}
	return context.WithValue(ctx, roundKey{}, r), r
}

// superviseRoundFrom is the round ctx's send was asked for, nil for any other send.
func superviseRoundFrom(ctx context.Context) *roundResult {
	r, _ := ctx.Value(roundKey{}).(*roundResult)
	return r
}

func (r *roundResult) set(context, why string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.context, r.why, r.decided = context, why, true
	r.mu.Unlock()
}

// keptBusy: the round goes in as before because the conversation's process works (roundWhyBusy), so it joins that
// process (assistantSend).
func (r *roundResult) keptBusy() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.decided && r.context == roundKept && r.why == roundWhyBusy
}

func (r *roundResult) sized(n int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.bytes = n
	r.mu.Unlock()
}

// answer puts the round's outcome on the send's answer: context, why when it was kept, the transcript's size. Nothing
// when no round was asked for or the send did not run (the same once_id asked again).
func (r *roundResult) answer(out map[string]any) map[string]any {
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.decided {
		return out
	}
	out["context"] = r.context
	if r.why != "" {
		out["why"] = r.why
	}
	if r.bytes > 0 {
		out["transcript_bytes"] = r.bytes
	}
	return out
}

// superviseRound decides how the round r for conversation id goes in: from its first turn (a spawnRound with the anchor,
// after which the caller stops p, if any, once it settled, and starts anew) or as before (the zero spawnRound, r says why). p is the
// conversation's process (nil for none), agent the launcher's kind and guest whether it is a guest conversation.
func (n *Node) superviseRound(ctx context.Context, r *roundResult, id string, p *nodeassistant.Process, agent string, guest bool) spawnRound {
	kept := func(why string) spawnRound {
		r.set(nodeassistant.W123RoundKept, why)
		n.logf("assistant %s: supervision round goes in as before (%s)", id, why)
		return spawnRound{}
	}
	if id == "" || agent != "claude" || guest {
		return kept(nodeassistant.W123RoundWhyUnsupported)
	}
	version := ""
	if p != nil && p.Alive() {
		subagentBusy := p.StartedWith().Agent == "claude" && n.hasRunningSubagent(id)
		working, other, running := p.RoundFit()
		if other {
			return kept(nodeassistant.W123RoundWhyUnsupported)
		}
		if working || subagentBusy {
			return kept(nodeassistant.W123RoundWhyBusy)
		}
		version = running
	}
	path := n.transcriptPath(id)
	if path == "" {
		return kept(nodeassistant.W123RoundWhyNoAnchor)
	}
	tr, err := nodeassistant.ParseRoundAnchor(path)
	if err != nil {
		n.logf("assistant %s: read its transcript for the round: %v", id, err)
		return kept(nodeassistant.W123RoundWhyNoAnchor)
	}
	r.sized(tr.Size())
	if version = cmp.Or(version, tr.Version()); version == "" {
		version = n.claudeV.get(ctx)
	}
	if !termhost.VersionAtLeast(version, nodeassistant.W123RoundMinClaude) {
		return kept(nodeassistant.W123RoundWhyUnsupported)
	}
	if tr.Anchor() == "" {
		return kept(nodeassistant.W123RoundWhyNoAnchor)
	}
	r.set(nodeassistant.W123RoundFresh, "")
	return spawnRound{anchor: tr.Anchor(), toolSet: nodeassistant.W123RoundToolSet}
}

var assistantSettle atomic.Int64 // ns; 0 means time.Second (tests only: shortSettle; atomic as timers outlive a test)

// settleFor is the quiet period before a non-working process settles (1s default; Claude Code starts notification turns 7–26 ms after result).
func settleFor() time.Duration { return cmp.Or(time.Duration(assistantSettle.Load()), time.Second) }

// stopSettled stops p, the conversation's process, once it settled, waiting up to assistantSettle for it; the caller
// holds the conversation's assistantLife lock, so no send starts a turn meanwhile. The last look and removal from
// the process directory are taken under n.mu and p.mu, which the reader takes to mark a turn Claude Code starts on its own
// (readAssistant), and both locks are released before p.stop() runs. True when p is stopped or had exited; false,
// with p left running, when it works by then, printed all along, is no longer the conversation's process, or ctx ended.
func (n *Node) stopSettled(ctx context.Context, p *nodeassistant.Process) bool {
	deadline := time.Now().Add(settleFor())
	for {
		subagentActive := p.StartedWith().Agent == "claude" && p.Alive() && n.hasRunningSubagent(p.ID())
		n.mu.Lock()
		held := subagentActive || n.hookFlights.active(p.ID()) || n.recoveryReg().Lookup(p.ID()) != nil
		look, current := n.processes.LetGoAndTake(p, held, settleFor())
		if look.Stop && current {
			keepLaunch(&n.policy, p)
			n.retireAuthority(true, p, false) // p released: n->k, not p->k (#33387)
		}
		n.mu.Unlock()
		if look.Stop && look.Alive {
			p.Stop()
		}
		wait := min(look.Wait, time.Until(deadline))
		if look.Stop || !current || look.Working || wait <= 0 {
			return look.Stop
		}
		select {
		case <-time.After(wait):
		case <-p.Exited():
		case <-ctx.Done():
			return false
		}
	}
}

// settleSoon has p, a round's process that just printed a line, looked at once it may have settled (roundSettled).
func (n *Node) settleSoon(p *nodeassistant.Process) {
	if p.ArmSettle() {
		n.lookSettled(p, settleFor())
	}
}

// lookSettled has the connection p is on by then look at it after wait.
func (n *Node) lookSettled(p *nodeassistant.Process, wait time.Duration) {
	time.AfterFunc(wait, func() { ownerOf(p, n).roundSettled(p) })
}

// roundSettled looks at p, a round's process, until it settled: then its row goes to the manager as no longer working
// (assistantSessionsIn), so a supervision message it kept back goes in now, and p, marked to retire, is let go, so the
// conversation's next message starts a process with every tool (assistantSend). Under the conversation's assistantLife
// lock, as a send replaces a process; stopSettled looks again.
func (n *Node) roundSettled(p *nodeassistant.Process) {
	subagentActive := p.StartedWith().Agent == "claude" && p.Alive() && n.hasRunningSubagent(p.ID())
	again, terminalsOnly, retire, gone, wait := p.SettledNow(subagentActive, settleFor())
	if gone {
		return
	}
	if again {
		if terminalsOnly {
			n.settleConversationEdit(p)
		}
		n.lookSettled(p, wait)
		return
	}
	n.settleConversationEdit(p)
	if retire {
		n.letRetiredGo(p)
	}
	n.notifySessionsSoon()
}

// letRetiredGo ends p, marked to retire, if it is still its conversation's process and settled.
func (n *Node) letRetiredGo(p *nodeassistant.Process) {
	defer n.assistantExec().Life().Take(p.ID())()
	n.mu.Lock()
	current := n.processes.Session(p.ID()) == p
	n.mu.Unlock()
	if !current || !n.stopSettled(context.Background(), p) {
		return
	}
	n.clearTasks(p.ID())
	if p.StartedWith().Round {
		n.logf("assistant %s: the supervision round's process that took a message needing every tool settled: let go, the next message starts with every tool", p.ID())
	} else {
		n.logf("assistant %s: the process with a revised supervision policy settled: let go, the next message starts with the updated policy", p.ID())
	}
}

// roundTurnWait bounds how long a message that needs every tool waits for a round's process to end its turn
// (awaitRoundTurn) before it joins that process on the round's tools, as it did without the wait. The node's RPC carries
// no deadline: the hub waits 90 s for an app's message to a working row (hub/send.go sendWait) and the manager's drain
// 90 s (assistant/conversations.go drainRelays); after the wait come the settle second and the start (assistantStartWait),
// and a message sent right behind this one waits for all of it on the typing lock. A variable so tests can shorten it.
var roundTurnWait = 30 * time.Second

// awaitRoundTurn: a message that needs every tool came for p, a round's process: wait while p runs a turn (busy, a
// compaction, a message Claude Code holds), up to roundTurnWait, so the message goes into a plain resume with every tool
// once p settled (assistantSend, stopSettled) rather than into p on the round's tools. The caller holds the
// conversation's typing and assistantLife locks: messages sent after it wait behind it, in their order, and nothing
// starts a turn in p meanwhile. Not for background tasks alone (they may run for hours), nor once an earlier message
// went into p (retire): this one joins it behind that one. A recovery of p's turn that begins meanwhile is cancelled,
// as the message would have cancelled it had it come a moment later (assistantSend); a Stop ends p at once
// (assistantInterrupt), and the message goes in once p exited. A wait says in one log line how it ended and how long it
// took.
func (n *Node) awaitRoundTurn(ctx context.Context, p *nodeassistant.Process) {
	start := time.Now()
	if !p.AwaitTurn() {
		return
	}
	waited, outcome := false, ""
	defer func() {
		p.AwaitedTurn()
		if waited {
			n.logf("assistant %s: a message that needs every tool waited %s for a supervision round's turn: %s", p.ID(),
				time.Since(start).Round(time.Millisecond), outcome)
		}
	}()
	exitBy := sync.OnceValue(func() time.Time { return time.Now().Add(nodeassistant.W123RoundStopExitWait) })
	tick := time.NewTicker(nodeassistant.W123RoundPoll)
	defer tick.Stop()
	for {
		n.mu.Lock()
		current, recovering := n.processes.Session(p.ID()) == p, n.recoveryReg().Lookup(p.ID()) != nil
		n.mu.Unlock()
		if recovering {
			n.cancelAssistantRecovery(p.ID())
		}
		if outcome = p.AwaitOver(current, start.Add(roundTurnWait), exitBy); outcome != "" {
			return
		}
		waited = true
		select {
		case <-tick.C:
		case <-p.Exited():
		case <-ctx.Done():
			outcome = "ctx"
			return
		}
	}
}

// stopAwaited marks the round as stopping under the process lock so awaitRoundTurn waits for its exit.
// It releases the lock before calling stop, which takes the same lock to read the exit snapshot.
// If no message is waiting, false leaves the request to the normal Stop path.
func (n *Node) stopAwaited(id string) bool {
	p := n.localSessionProc(id)
	return p != nil && p.StopForAwaiter()
}

// roundTranscript is what roundAnchor read in a transcript: the anchor ("" for none), the Claude Code version that wrote
// its last line, and its size.
type roundTranscript struct {
	anchor, version string
	size            int64
}

// roundLine is what roundAnchor reads of a line. The JSON DTO stays in the
// node package for the white-box tests that unmarshal transcript lines; the
// classification and ancestor walk live in node/assistant.
type roundLine struct {
	Type      string  `json:"type"`
	UUID      string  `json:"uuid"`
	Parent    *string `json:"parentUuid"`
	Sidechain bool    `json:"isSidechain"`
	Meta      bool    `json:"isMeta"`
	Summary   bool    `json:"isCompactSummary"`
	Version   string  `json:"version"`
	Message   *struct {
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

// prompt says the line is a message someone wrote to the conversation: a user line that is no tool result, meta line
// or compaction summary.
func (l roundLine) prompt() bool {
	var content json.RawMessage
	if l.Message != nil {
		content = l.Message.Content
	}
	return nodeassistant.RoundLinePrompt(l.Type, l.Sidechain, l.Meta, l.Summary, l.Message != nil, content)
}

// roundAnchor finds where a round resumes in the transcript at path; the pure
// parser and ancestor walk are in node/assistant.
func roundAnchor(path string) (roundTranscript, error) {
	parsed, err := nodeassistant.ParseRoundAnchor(path)
	if err != nil {
		return roundTranscript{}, err
	}
	return roundTranscript{anchor: parsed.Anchor(), version: parsed.Version(), size: parsed.Size()}, nil
}

// noteRoundFork records that a background supervision round for baseID produced a forked Claude session id forkID.
// The forked branch inherits the base session's assistant state so hooks and MCP calls retain assistant identity,
// and stays hidden from the ordinary Agents list.
func (n *Node) noteRoundFork(forkID, baseID string) {
	if forkID == "" || baseID == "" || forkID == baseID || !validID(forkID) {
		return
	}
	n.mu.Lock()
	if n.assistantState.roundForks == nil {
		n.assistantState.roundForks = map[string]string{}
	}
	already := n.assistantState.roundForks[forkID] == baseID
	n.assistantState.roundForks[forkID] = baseID
	p := n.processes.Session(baseID)
	n.mu.Unlock()
	if n.state != nil {
		cur, hasCur := n.state.get(forkID)
		if !hasCur || cur.RoundForkOf != baseID {
			st, _ := n.state.get(baseID)
			if p != nil && st.Cwd == "" {
				st.Cwd = p.StartedWith().Cwd
			}
			if p != nil && st.Launcher == "" {
				st.Launcher = p.StartedWith().Launcher
			}
			n.state.put(forkID, sessionState{
				Launcher:                st.Launcher,
				Cwd:                     st.Cwd,
				Model:                   st.Model,
				ModelFingerprint:        st.ModelFingerprint,
				ModelEffort:             st.ModelEffort,
				Origin:                  st.Origin,
				OriginKnown:             st.OriginKnown,
				ConfigDir:               st.ConfigDir,
				SupervisionInstructions: st.SupervisionInstructions,
				SupervisionRole:         st.SupervisionRole,
				StyleInstructions:       st.StyleInstructions,
				Opening:                 st.Opening.Clone(),
				FollowsSetting:          st.FollowsSetting,
				AppMode:                 st.AppMode,
				AppModeExplicit:         st.AppModeExplicit,
				AppEffort:               st.AppEffort,
				StartedAt:               time.Now().UTC(),
				RoundForkOf:             baseID,
			})
		}
	}
	if !already {
		forgetOfflineScan()
		n.notifySessionsSoon()
	}
}

// roundForkParent returns the base background supervisor session id when id is a forked supervision round branch.
func (n *Node) roundForkParent(id string) string {
	if id == "" {
		return ""
	}
	n.mu.Lock()
	base := n.assistantState.roundForks[id]
	n.mu.Unlock()
	if base != "" {
		return base
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.RoundForkOf != "" {
			return st.RoundForkOf
		}
	}
	return ""
}

// isRoundFork reports whether id is a forked background supervision round branch that should stay hidden from the
// ordinary session/Agents list.
func (n *Node) isRoundFork(id string) bool {
	return n.roundForkParent(id) != ""
}

// canonicalAssistantSession maps a forked background supervision round id back to its base supervisor id.
func (n *Node) canonicalAssistantSession(id string) string {
	if base := n.roundForkParent(id); base != "" {
		return base
	}
	return id
}
