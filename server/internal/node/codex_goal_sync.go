package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Goal parking used to infer waiting from rollout reports and poll the manager every few seconds.
// A failed terminal command was not remembered, so an unchanged active goal was retyped on every
// pass. This file is the event-driven replacement: the manager names the wait generation, and the
// node attempts that transition once. Only a pause this node owns is resumed.

const codexGoalSyncTimeout = 30 * time.Second

// Codex 0.172 added status-only /goal pause and /goal resume to the TUI.
var codexGoalPauseMinVersion = [3]int{0, 172, 0}

// codexGoalPauseOwnership is the durable subset needed after a node restart. It stores no goal text.
// Offset/Digest identify the exact rollout update that proved the guard's pause; older records with
// no digest predate that proof and are not enough to resume a goal.
type codexGoalPauseOwnership struct {
	Turn       string `json:"turn,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Generation string `json:"generation,omitempty"`
}

type codexGoalSyncState struct {
	// attempted is the last wait generation tried, with its desired direction. A failure stays
	// recorded until a new generation or an explicit reconnect reconciliation.
	attempted    string
	attemptWait  bool
	pauseOwned   bool
	pauseGen     string
	lastFailure  string
	failureSent  bool
	reconciledAt time.Time
}

type codexGoalSyncBook struct {
	mu       sync.Mutex
	sessions map[string]*codexGoalSyncState
}

func (b *codexGoalSyncBook) get(id string) codexGoalSyncState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *b.stateLocked(id)
}

func (b *codexGoalSyncBook) stateLocked(id string) *codexGoalSyncState {
	if b.sessions == nil {
		b.sessions = map[string]*codexGoalSyncState{}
	}
	s := b.sessions[id]
	if s == nil {
		s = &codexGoalSyncState{}
		b.sessions[id] = s
	}
	return s
}

func (b *codexGoalSyncBook) update(id string, change func(*codexGoalSyncState)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b.stateLocked(id))
}

func (n *Node) codexGoalSync(ctx context.Context, p assistantwire.GoalSyncParams) (assistantwire.GoalSyncReply, error) {
	id := p.SessionID.String()
	if id == "" {
		return assistantwire.GoalSyncReply{}, errors.New("session_id is required")
	}
	ctx, cancel := context.WithTimeout(ctx, codexGoalSyncTimeout)
	defer cancel()

	state := n.goalSync.get(id)
	if saved, _ := n.state.get(id); saved.CodexGoalPause != nil && (saved.CodexGoalPause.Generation != "" || saved.CodexGoalPause.Digest != "") {
		state.pauseOwned = true
	}
	generation := p.Generation
	if generation == "" {
		// An older manager or a reconnect asks for a state comparison, not a retry of a known failure.
		generation = fmt.Sprintf("reconcile:%t:%d", p.Waiting, time.Now().UnixMilli())
	}
	if !p.Reconcile && state.attempted == generation && state.attemptWait == p.Waiting {
		return goalSyncReply(state), nil
	}

	action, err := n.syncCodexGoal(ctx, id, p.Waiting, state.pauseOwned)
	now := time.Now()
	n.goalSync.update(id, func(s *codexGoalSyncState) {
		s.attempted, s.attemptWait = generation, p.Waiting
		s.reconciledAt = now
		if err != nil {
			s.lastFailure = err.Error()
			return
		}
		s.lastFailure = ""
		s.failureSent = false
		switch action {
		case assistantwire.GoalSyncPaused:
			s.pauseOwned, s.pauseGen = true, generation
		case assistantwire.GoalSyncResumed:
			s.pauseOwned, s.pauseGen = false, ""
		}
	})
	if err == nil && (action == assistantwire.GoalSyncPaused || action == assistantwire.GoalSyncResumed) {
		next := codexGoalPauseOwnership{}
		if action == assistantwire.GoalSyncPaused {
			next.Generation = generation
			if latest, readErr := latestCodexGoalUpdate(n.codexPath(id), 0); readErr == nil {
				next.Digest = latest.digest
			}
		}
		n.saveCodexGoalPauseOwnership(id, next)
	}
	if err != nil {
		n.logf("session %s: Codex goal sync (%s) failed once for generation %s: %v", id, goalDirection(p.Waiting), generation, err)
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(err.Error())}, nil
	}
	if action == assistantwire.GoalSyncPaused || action == assistantwire.GoalSyncResumed {
		n.logf("session %s: Codex goal %sd for task wait generation %s", id, action, generation)
	}
	return assistantwire.GoalSyncReply{Action: action}, nil
}

func goalDirection(waiting bool) string {
	if waiting {
		return "pause"
	}
	return "resume"
}

func goalSyncReply(s codexGoalSyncState) assistantwire.GoalSyncReply {
	if s.lastFailure != "" {
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(s.lastFailure)}
	}
	if s.pauseOwned {
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncPaused}
	}
	return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged}
}

// syncCodexGoal reads the goal before mutating it. It deliberately returns unchanged for a missing
// goal and for every status this guard does not own.
func (n *Node) saveCodexGoalPauseOwnership(id string, next codexGoalPauseOwnership) {
	change := func(st *sessionState) bool {
		if next.Generation == "" && next.Digest == "" {
			st.CodexGoalPause = nil
		} else {
			st.CodexGoalPause = &next
		}
		return true
	}
	if next.Digest != "" || next.Generation != "" {
		n.state.updateOrCreate(id, sessionState{Launcher: "codex"}, change)
	} else {
		n.state.update(id, change)
	}
}

func (n *Node) syncCodexGoal(ctx context.Context, id string, waiting, pauseOwned bool) (string, error) {
	if c, t, err := n.codexOwnerCtx(ctx, id); err == nil {
		return n.syncCodexGoalRPC(ctx, c, t.id, waiting, pauseOwned)
	} else if !errors.Is(err, errCodexNoOwner) && !errors.Is(err, errCodexMultipleOwners) {
		return "", err
	}
	path := n.codexPath(id)
	if path == "" {
		return assistantwire.GoalSyncUnchanged, nil
	}
	latest, err := latestCodexGoalUpdate(path, 0)
	if err != nil {
		return "", err
	}
	return n.syncCodexGoalTerminal(ctx, id, path, latest.status, waiting, pauseOwned)
}

type codexGoalGetResponse struct {
	Goal *struct {
		Status string `json:"status"`
	} `json:"goal"`
}

func (n *Node) syncCodexGoalRPC(ctx context.Context, c *codexRemote, thread string, waiting, pauseOwned bool) (string, error) {
	var got codexGoalGetResponse
	if err := c.wire.call(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &got); err != nil {
		return "", err
	}
	status := ""
	if got.Goal != nil {
		status = normalizeCodexGoalStatus(got.Goal.Status)
	}
	action, ok := codexGoalDesiredTransition(status, waiting, pauseOwned)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	params := map[string]any{"threadId": thread, "status": proto.GoalPaused}
	if action == "resume" {
		params["status"] = proto.GoalActive
	}
	// Status-only mutation: objective and budget are absent so Codex preserves them.
	if err := c.wire.call(ctx, "thread/goal/set", params, nil); err != nil {
		return "", err
	}
	if action == "pause" {
		return assistantwire.GoalSyncPaused, nil
	}
	return assistantwire.GoalSyncResumed, nil
}

func normalizeCodexGoalStatus(status string) string {
	switch status {
	case "usageLimited":
		return proto.GoalUsageLimited
	case "budgetLimited":
		return proto.GoalBudgetLimited
	default:
		return status
	}
}

// codexGoalDesiredTransition is the whole ownership rule. A resume requires pauseOwned; a pause
// never replaces a user's paused goal or a terminal/blocked/limited one.
func codexGoalDesiredTransition(status string, waiting, pauseOwned bool) (action string, ok bool) {
	if waiting {
		if status == proto.GoalActive {
			return "pause", true
		}
		return "", false
	}
	if pauseOwned && status == proto.GoalPaused {
		return "resume", true
	}
	return "", false
}

func (n *Node) syncCodexGoalTerminal(ctx context.Context, id, path, status string, waiting, pauseOwned bool) (string, error) {
	action, ok := codexGoalDesiredTransition(status, waiting, pauseOwned)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	pane := n.paneOf(id)
	if pane == "" {
		return assistantwire.GoalSyncUnchanged, nil
	}
	if v := codexRolloutVersion(path); !versionAtLeast(v, codexGoalPauseMinVersion) {
		return assistantwire.GoalSyncUnchanged, nil
	}
	cmd := "/goal " + action
	want := proto.GoalPaused
	result := assistantwire.GoalSyncPaused
	if action == "resume" {
		want, result = proto.GoalActive, assistantwire.GoalSyncResumed
	}
	if _, err := n.typeCodexGoalCommand(ctx, id, pane, path, cmd, want); err != nil {
		return "", err
	}
	return result, nil
}

// typeCodexGoalCommand is the terminal fallback for a Codex session with no app-server owner. It is
// called at most once per wait generation now, unlike the old list-driven guard.
func (n *Node) typeCodexGoalCommand(ctx context.Context, id, pane, path, cmd, status string) (codexGoalPauseOwnership, error) {
	if host.ParsePane(pane).Kind == host.Botmux {
		return codexGoalPauseOwnership{}, errors.New("the terminal cannot be read or typed into")
	}
	unlock, ok := n.typing.tryLock(id)
	if !ok {
		return codexGoalPauseOwnership{}, errors.New("another message is being typed")
	}
	defer unlock()
	if err := n.checkPane(ctx, pane, "codex", ""); err != nil {
		return codexGoalPauseOwnership{}, err
	}
	before, err := os.Stat(path)
	if err != nil {
		return codexGoalPauseOwnership{}, err
	}
	typedAt := time.Now()
	if err := n.prompt(ctx, pane, cmd); err != nil {
		return codexGoalPauseOwnership{}, err
	}
	wait, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexStep)
	defer tick.Stop()
	for {
		update, err := latestCodexGoalUpdate(path, before.Size())
		if err == nil && update.status == status && update.updatedAt >= typedAt.Add(-time.Second).Unix() {
			n.typing.typed(pane, cmd)
			return codexGoalPauseOwnership{Offset: before.Size(), Digest: update.digest}, nil
		}
		if wait.Err() != nil {
			return codexGoalPauseOwnership{}, uncertain(wait.Err())
		}
		select {
		case <-wait.Done():
		case <-tick.C:
		}
	}
}

func init() {
	nodeRPC(methodName(assistantwire.NodeGoalSync), (*Node).codexGoalSync)
}
