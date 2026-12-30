package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The Codex and TRAE CLI app-server runtime adapter of the stdio session host (docs/operations/node-update.md
// "Session host handover"). With runner hosting on, spawnAssistantAppServer starts the app-server in a runner
// (prepareCodexRunner) instead of as the node's child, and a hot exit hands the conversation to the next node
// process through the one handover state machine like a headless Claude one; this file is what the runtime adds:
//
//   - The runner is named by the process key (proc-<hex>), the key the app-server's persona MCP server reports, because a
//     new conversation has no id until thread/start answers and a runner cannot be renamed. The conversation's session id
//     travels in the adapter state (codexHandover.Proc.Conv); runnerEntrySession maps a snapshot entry to it.
//   - The adapter state is the session's process record (the one a Claude conversation carries) plus the JSON-RPC state
//     the app-server shares with its client: thread and turn ids, the next request id and the ids of the requests it has
//     not answered yet, and every request of its own the node has not answered (an approval, a question) with when it
//     expires (codexProtocolLedger).
//   - The node that takes the session over numbers its requests above every id the earlier one used, so a late answer
//     to one of those is never taken for an answer to a new one, and asks each unanswered approval again under the same
//     interaction id and its original expiry (resumeCodexAsk): the hub keeps one card, and a disconnect never answers it.
//   - Inputs go on numbered above what the runner already wrote (Runner.ContinueInputs, keyed by the runner name), so nothing
//     the handover replays reaches the app-server twice.

// Runtime name of a runner-hosted Codex app-server conversation (Runner.Runtime, the runner's metadata).
const runnerRuntimeCodex = "codex"

// codexHandoverVersion is the version of codexHandover; a node refuses adapter state of a version it does not know.
const codexHandoverVersion = 1

func init() {
	runnerRuntimes[runnerRuntimeCodex] = codexRunner{agent: runnerRuntimeCodex}
	// traex: hand over old live sessions only; assistant_start.go and assistant_codex_spawn.go still refuse new starts.
	runnerRuntimes[traexAgent] = codexRunner{agent: traexAgent}
}

// codexPendingAsk is one request of the app-server's own (an approval, a question) the node has not answered yet.
type codexPendingAsk struct {
	ID        json.RawMessage `json:"id"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params,omitempty"`
	ExpiresAt time.Time       `json:"expires_at"`
}

// codexHandoverSendNowDoubt is the only Send-now state handed over: the queue
// submission whose steer or removal is unconfirmed.
// It carries opaque ids only, never message content or file paths (#44358).
type codexHandoverSendNowDoubt struct {
	// Older readers treat SubmissionID as permission to delete. Never put
	// an unacknowledged steer in that field.
	PendingSteerID string `json:"pending_steer_id,omitempty"`
	SubmissionID   string `json:"submission_id"`
	ClientMsgID    string `json:"client_message_id,omitempty"`
}

func newSendNowDoubt(l agentexec.CodexLink) *codexHandoverSendNowDoubt {
	if l.SendNowSubmission == "" {
		return nil
	}
	if l.SendNowUnknown {
		return &codexHandoverSendNowDoubt{PendingSteerID: l.SendNowSubmission, ClientMsgID: l.SendNowMessage}
	}
	return &codexHandoverSendNowDoubt{SubmissionID: l.SendNowSubmission, ClientMsgID: l.SendNowMessage}
}

func (h *codexHandoverSendNowDoubt) restore(l *agentexec.CodexLink) {
	if h != nil {
		l.SendNowSubmission, l.SendNowMessage, l.SendNowUnknown = cmp.Or(h.PendingSteerID, h.SubmissionID), h.ClientMsgID, h.PendingSteerID != ""
	}
}

// codexHandover is a runner-hosted app-server conversation's adapter state (sessionhost.Hosted.AdapterBlob). It holds no
// credentials: gate leases are keys of local proxy addresses the app-server already holds in its environment.
type codexHandover struct {
	Version int    `json:"v"`
	Agent   string `json:"agent"`
	// Proc is the session's process state, as a headless Claude conversation carries it; Proc.Conv is its session id.
	Proc runnerRecord `json:"proc"`
	// Key is the process key: the runner's name and the session its persona MCP server reports until the thread exists.
	Key          string `json:"key"`
	VisitorID    string `json:"visitor_id,omitempty"`
	MemDir       string `json:"mem_dir,omitempty"`
	ResumeHome   string `json:"resume_home,omitempty"`
	ResumeThread string `json:"resume_thread,omitempty"`
	ResumePath   string `json:"resume_path,omitempty"`
	ThreadID     string `json:"thread_id"`
	ThreadPath   string `json:"thread_path,omitempty"`
	TurnID       string `json:"turn_id,omitempty"`
	EndedTurnID  string `json:"ended_turn_id,omitempty"`
	Interrupted  bool   `json:"turn_interrupted,omitempty"`
	// NextID is the last request id the node used; Pending the ids of those the app-server has not answered.
	NextID      int64               `json:"next_id"`
	Pending     []int64             `json:"pending,omitempty"`
	Asks        []codexPendingAsk   `json:"asks,omitempty"`
	Files       map[string][]string `json:"files,omitempty"`
	SpeedModel  string              `json:"speed_model,omitempty"`
	ServiceTier string              `json:"service_tier,omitempty"`
	RefuseAsks  bool                `json:"refuse_asks,omitempty"`
	// SendNowDoubt preserves either unconfirmed stage of Send now across
	// the runner handoff; older snapshots omit it and restore without a doubt.
	SendNowDoubt *codexHandoverSendNowDoubt `json:"send_now_doubt,omitempty"`
}

// codexProtocolLedger keeps what the connection itself does not: the app-server's own requests the node has not answered.
type codexProtocolLedger struct {
	codexask.Ledger[codexPendingAsk]
}

func (l *codexProtocolLedger) asked(a codexPendingAsk)    { l.Asked(string(a.ID), a.Params, a) }
func (l *codexProtocolLedger) pending() []codexPendingAsk { return l.Pending() }

// codexLedgers is the ledger of each nodeassistant.CodexConn that has one (newCodexConn), until its process ended or was handed over.
var codexLedgers sync.Map // *nodeassistant.CodexConn -> *codexProtocolLedger

// newCodexConn connects p to its app-server and keeps the protocol ledger: requests of the app-server's own are
// noted before they are served, stale frames are skipped, and an answer written settles the request.
func (n *Node) newCodexConn(p *nodeassistant.Process, link agentexec.CodexLink, nameGates func(id string)) (*nodeassistant.CodexConn, *codexProtocolLedger) {
	l := &codexProtocolLedger{}
	writeFrame := func(b []byte) error {
		if l.Stale(b) {
			return nil
		}
		if err := p.Write(b); err != nil {
			return err
		}
		l.Wrote(b)
		return nil
	}
	c := nodeassistant.NewCodexConn(p, link, nameGates, writeFrame, func(c *nodeassistant.CodexConn, m agentexec.CodexMessage) {
		switch {
		case m.Method != "" && len(m.ID) > 0:
			l.asked(codexPendingAsk{ID: json.RawMessage(m.ID), Method: m.Method, Params: json.RawMessage(m.Params), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC()})
			n.handleCodex(c, m)
		case m.Method != "":
			if m.Method == "turn/completed" {
				c.DropAsks(l.TurnCompleted(json.RawMessage(m.Params)))
			}
			n.handleCodex(c, m)
		}
	})
	codexLedgers.Store(c, l)
	return c, l
}

// forgetCodexLedger drops c's ledger once its process ended.
func forgetCodexLedger(c *nodeassistant.CodexConn) { codexLedgers.Delete(c) }

func codexLedgerOf(c *nodeassistant.CodexConn) *codexProtocolLedger {
	if l, ok := codexLedgers.Load(c); ok {
		return l.(*codexProtocolLedger)
	}
	return nil
}

// resumeCodexAsk asks an approval or question the earlier node process had not answered again, as nodeassistant.CodexConn.serve does,
// but waiting no longer than its original expiry: the interaction id is derived from the request, so the hub sees the
// same card, and one that expired during the handover is answered the way an expired wait is. It asks only after
// replayed returns: the output since the saved state can hold the end of the request's turn.
func (n *Node) resumeCodexAsk(c *nodeassistant.CodexConn, l *codexProtocolLedger, a codexPendingAsk, replayed func(context.Context)) {
	l.asked(a)
	ctx, cancel := context.WithDeadline(context.Background(), a.ExpiresAt)
	c.Serve(ctx, cancel, agentexec.CodexMessage{ID: agentexec.CodexRequestID(a.ID), Method: a.Method, Params: agentexec.CodexPayload(a.Params)}, func(ctx context.Context) bool {
		replayed(ctx)
		return l.Open(string(a.ID))
	}, n.codexDecider(c))
}

// prepareCodexRunner starts the runner an app-server conversation runs in, named by its process key, with a gate
// forwarder: the app-server reaches the gate proxy through the runner, so its addresses survive this node process.
func (n *Node) prepareCodexRunner(key, id, agent string) (*nodeassistant.Runner, error) {
	slot := key
	if id != "" {
		slot = appServerRunnerSlot(n.dir, id)
	}
	process, err := n.prepareRunnerProcess(context.Background(), key, slot, runnerproto.Resources{}, true)
	if err != nil {
		return nil, err
	}
	process.Hosts(agent)
	return process, nil
}

// appServerRunnerSlot scopes a session's stable slot to its node data directory.
func appServerRunnerSlot(dataDir, session string) string { return dataDir + "\x00" + session }

// codexRunnerRetire is the retire hook of a runner-hosted app-server conversation: the periodic handover record of a
// runner-hosted conversation is written under its session id (recordRunners), which the conversation only gets once
// its thread exists, so the record removed is the one of the session id the process has when its runner ends.
func codexRunnerRetire(dataDir string, proc *atomic.Pointer[nodeassistant.Process]) func() {
	return func() {
		p := proc.Load()
		if p == nil {
			return
		}
		if id, _, _, _ := p.StartedAs(); id != "" {
			retireRunnerRecord(dataDir, id)
		}
	}
}

// gateProxyAddr is the gate proxy's local listener address ("" when it does not listen): the gate addresses a runner
// forwards are the ones on it (runnerGateEnv).
func (n *Node) gateProxyAddr() string {
	gp := n.gates()
	gp.mu.Lock()
	defer gp.mu.Unlock()
	if gp.ln == nil {
		return ""
	}
	return gp.ln.Addr().String()
}

// runnerEntrySession is the conversation a handover entry serves: an app-server conversation's runner is named by its
// process key, so its session id is the one in its adapter state; every other runner is named by its conversation.
func runnerEntrySession(e sessionhost.Hosted) string {
	if _, ok := runnerRuntimes[e.Runtime].(codexRunner); ok {
		var h codexHandover
		if json.Unmarshal(e.AdapterBlob, &h) == nil && h.Proc.Conv != "" {
			return h.Proc.Conv
		}
	}
	return string(e.Conv)
}

// codexRunner hands a runner-hosted Codex app-server conversation over.
type codexRunner struct {
	agent string
}

var _ runnerRuntime = codexRunner{}

// spawn starts a conversation's app-server: in a runner with runner hosting on, as the node's child otherwise
// (spawnAssistantAppServer). mode is the thread's starting permission mode ("" for the conversation's own).
func (r codexRunner) spawn(n *Node, id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*nodeassistant.Process, error) {
	return n.spawnAssistantAppServer(r.agent, id, cwd, launcher, resume, spare, mode, options...)
}

func (r codexRunner) handOff(_ string, p *nodeassistant.Process, cursor uint64, gp runnerLeases) ([]byte, error) {
	return r.checkpoint(p, cursor, gp, true)
}

func (r codexRunner) checkpoint(p *nodeassistant.Process, cursor uint64, gp runnerLeases, detach bool) ([]byte, error) {
	c := p.Codex()
	if c == nil || !p.Hosted() {
		return nil, errors.New("not an app-server conversation")
	}
	if p.StartedWith().Agent != r.agent {
		return nil, fmt.Errorf("a %s conversation in a %s runner", p.StartedWith().Agent, r.agent)
	}
	h := codexHandover{Version: codexHandoverVersion, Agent: r.agent, Proc: recordOf(p, cursor, gp)}
	if h.Proc.Conv == "" {
		return nil, errors.New("the conversation has no session id yet")
	}
	if l := codexLedgerOf(c); l != nil {
		h.Asks = l.pending()
	}
	link, pending := c.Stands()
	h.Key, h.VisitorID, h.MemDir = link.Key, string(link.VisitorID), link.MemDir
	h.ResumeHome, h.ResumeThread, h.ResumePath = link.ResumeHome, link.ResumeThread, link.ResumePath
	h.ThreadID, h.TurnID, h.EndedTurnID, h.NextID, h.Pending = link.Thread, link.Turn, link.EndedTurn, link.NextID, pending
	h.Files, h.SpeedModel, h.ServiceTier, h.RefuseAsks = link.Files, link.SpeedModel, link.ServiceTier, link.RefuseAsks
	h.SendNowDoubt = newSendNowDoubt(link)
	h.Interrupted = p.LastState().Interrupted
	if h.ThreadID == "" {
		return nil, errors.New("the conversation has no thread yet")
	}
	if o := ownerOf(p, nil); o != nil {
		o.mu.Lock()
		h.ThreadPath = o.paths[h.Proc.Conv]
		o.mu.Unlock()
	}
	// The ledger goes with the state: nothing of this process answers for the conversation any more.
	if detach {
		forgetCodexLedger(c)
	}
	return json.Marshal(h)
}

// restore listens on the runner's gate socket again at the same path, restores its gate addresses, and rebuilds the
// conversation's process and its app-server connection around the attached runner from the adapter state, then asks
// the approvals the earlier process had not answered again.
func (r codexRunner) restore(ctx context.Context, n *Node, entry sessionhost.Hosted, s *runnerHostStream) (*nodeassistant.Process, error) {
	var h codexHandover
	if err := json.Unmarshal(entry.AdapterBlob, &h); err != nil {
		return nil, fmt.Errorf("adapter state: %w", err)
	}
	switch {
	case h.Version != codexHandoverVersion:
		return nil, fmt.Errorf("adapter state version %d", h.Version)
	case h.Agent != r.agent || entry.Runtime != r.agent:
		return nil, errors.New("adapter state names another runtime")
	case h.Key == "" || string(entry.Conv) != h.Key:
		return nil, errors.New("adapter state names another runner")
	case h.Proc.Conv == "" || h.ThreadID == "":
		return nil, errors.New("adapter state names no conversation")
	}
	name, rec, id := string(entry.Conv), h.Proc, h.Proc.Conv
	runner := nodeassistant.NewRunner(name, entry.Runtime, nil)
	if err := runner.Claim(ctx, appServerRunnerSlot(n.dir, id)); err != nil {
		return nil, err
	}
	releaseGates := func() {}
	if rec.Gate {
		if err := noderunner.ReleaseGate(ctx, n.dir, name); err != nil {
			runner.Release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		_, closeGate, err := n.runnerGateSocket(name)
		if err != nil {
			runner.Release()
			return nil, fmt.Errorf("gate socket: %w", err)
		}
		runner.OnCleanup(closeGate)
		if len(rec.Leases) > 0 {
			if releaseGates, err = n.gates().restoreLeases(id, rec.Leases); err != nil {
				runner.Release()
				return nil, fmt.Errorf("gate addresses: %w", err)
			}
		}
	}
	client, meta := s.client, s.meta
	// Inputs go on numbered above what the runner already wrote to the app-server, whichever node wrote them.
	runner.ContinueInputs(max(entry.InSeq, client.InSeq()))
	var proc atomic.Pointer[nodeassistant.Process]
	runner.OnRetire(codexRunnerRetire(n.dir, &proc))
	runner.Reaches(rec.endpoints())
	cmd := &exec.Cmd{Dir: rec.Cwd}
	if meta.ChildPID > 1 && (meta.ChildStartTime != "" || procStartMark(os.Getpid()) == "") {
		cmd.Process, _ = os.FindProcess(meta.ChildPID)
	}
	rec.Model.SupervisionRole = rec.SupervisionRole
	run := rec.run()
	run.Interrupted = h.Interrupted
	p := nodeassistant.NewProcess(rec.start(r.agent, rec.Visitor, cmd, runner, meta.ChildStartTime), run, rec.Model.Execution, nil)
	p.WatchedOn(runner, nil, true)
	proc.Store(p)
	link := agentexec.CodexLink{Key: h.Key, VisitorID: agentexec.VisitorID(h.VisitorID), MemDir: h.MemDir, ResumeHome: h.ResumeHome, ResumeThread: h.ResumeThread, ResumePath: h.ResumePath,
		Thread: h.ThreadID, Turn: h.TurnID, EndedTurn: h.EndedTurnID, NextID: max(h.NextID, slices.Max(append([]int64{0}, h.Pending...))), Files: h.Files,
		SpeedModel: h.SpeedModel, ServiceTier: h.ServiceTier, RefuseAsks: h.RefuseAsks}
	h.SendNowDoubt.restore(&link)
	c, ledger := n.newCodexConn(p, link, nil)
	runner.Attach(client, meta, entry.OutSeq)
	if h.ThreadPath != "" {
		n.mu.Lock()
		n.paths[id] = h.ThreadPath
		if n.pathsAt == nil {
			n.pathsAt = map[string]time.Time{}
		}
		n.pathsAt[id] = time.Now()
		n.mu.Unlock()
	}
	// Prepare can stop an unregistered process as soon as it is visible.
	n.publishSession(p)
	p.Lives()
	for _, a := range h.Asks { // before anything is read: the end of their turn must find them
		if h.EndedTurnID == "" || codexask.AskTurn(a.Params) != h.EndedTurnID {
			n.resumeCodexAsk(c, ledger, a, func(ctx context.Context) { runner.AwaitApplied(ctx, client.OutSeq(), runnerHandoverWithin) })
		}
	}
	go n.watchCodexStderr(p, r.agent, h.Key, runner.Stderr())
	go n.readCodex(c, runner.Stdout())
	go n.watchCodexExit(p, c, h.Key, runner.Wait, releaseGates)
	if len(h.Pending) > 0 {
		n.logf("runner conv=%s: %d app-server request(s) of the earlier node unanswered: their late answers are dropped", short(id), len(h.Pending))
	}
	if r.agent == runnerRuntimeCodex {
		go n.loadCodexModels(context.Background(), c)
	}
	return p, nil
}
