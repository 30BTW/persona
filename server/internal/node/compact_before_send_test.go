package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/compactliveness"
	"github.com/nwverse/persona/server/internal/proto"
)

// compactTestHost is a host whose Read returns one scripted screen or error for every pane.
type compactTestHost struct {
	bareHost
	screen string
	err    error
}

func (h *compactTestHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	if h.err != nil {
		return "", h.err
	}
	return h.screen, nil
}

func newCompactTestNode(h host.Host) *Node {
	return &Node{hosts: host.NewRegistry(h), agents: map[string]host.Agent{}, paths: map[string]string{}}
}

// classify through the same debounce tracker the compaction wait uses, so the node adapter is judged by behaviour
// rather than the subpackage's unexported observation fields.
func compactObservationGone(t *testing.T, n *Node, id, pane string, registered bool, ticks int) bool {
	t.Helper()
	tr := compactliveness.NewTracker(ticks)
	obs := n.compactLivenessObservation(context.Background(), id, pane, registered)
	return tr.Observe(obs)
}

// A live Codex TUI (composer or an active turn) is live evidence even when the inventory map briefly lacks the
// session: one missing entry must not confirm the Agent gone (#33691).
func TestCompactLivenessLiveScreenNotQuit(t *testing.T) {
	n := newCompactTestNode(&compactTestHost{bareHost: bareHost{kind: host.Herdr}, screen: cxReady})
	if compactObservationGone(t, n, "s1", "w1:p1", false, 1) {
		t.Fatal("a readable composer TUI must be live evidence, not a terminal exit")
	}

	working := "• Working (3s • esc to interrupt)\n\n› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"
	n = newCompactTestNode(&compactTestHost{bareHost: bareHost{kind: host.Herdr}, screen: working})
	if compactObservationGone(t, n, "s1", "w1:p1", false, 1) {
		t.Fatal("a working TUI must be live evidence, not a terminal exit")
	}
}

// A definite pane-not-found / terminal-finished read confirms the exit immediately; an unrelated read error says
// neither live nor dead and leaves the debounce in charge.
func TestCompactLivenessTerminalConfirmed(t *testing.T) {
	for _, err := range []error{
		&herdr.Error{Code: "pane_not_found", Message: "pane gone"},
		host.ErrNotRunning,
		errTerminalFinished,
	} {
		n := newCompactTestNode(&compactTestHost{bareHost: bareHost{kind: host.Herdr}, err: err})
		if !compactObservationGone(t, n, "s1", "w1:p1", false, 4) {
			t.Fatalf("err %v must confirm the terminal gone immediately", err)
		}
	}
	n := newCompactTestNode(&compactTestHost{bareHost: bareHost{kind: host.Herdr}, err: errors.New("socket busy")})
	if compactObservationGone(t, n, "s1", "w1:p1", false, 4) {
		t.Fatal("an unrelated read error must not be treated as a confirmed exit")
	}
}

// A fresh open Codex rollout turn is live evidence for the gone decision and a collision for the pre-/compact gate;
// an old open turn is not fresh enough to collide.
func TestCompactTurnCollisionFromRollout(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rollout-2026-12-16T20-17-39-01a27e94-08c4-7ed0-8d1c-a8b600a187dc.jsonl")
	now := time.Now().UTC().Format(time.RFC3339Nano)
	meta := `{"timestamp":"` + now + `","type":"session_meta","payload":{"id":"s1","cwd":"` + dir + `","originator":"codex-tui"}}` + "\n"
	start := `{"timestamp":"` + now + `","type":"event_msg","payload":{"type":"task_started","turn_id":"t1","turn_attribution":{"turn_trigger":"goal"}}}` + "\n"
	if err := os.WriteFile(p, []byte(meta+start), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: dir, paths: map[string]string{"s1": p}, pathsAt: map[string]time.Time{"s1": time.Now()},
		metas: map[string]quickMeta{}, bgScans: map[string]*bgScan{}, agents: map[string]host.Agent{}}
	if !n.compactRolloutFresh(context.Background(), "s1") {
		t.Fatal("fresh open goal turn must be live evidence")
	}
	if !n.compactTurnCollisionNow(context.Background(), "s1", "") {
		t.Fatal("a fresh goal turn must collide with /compact")
	}

	old := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano)
	oldStart := strings.Replace(start, now, old, 1)
	if err := os.WriteFile(p, []byte(meta+oldStart), 0o600); err != nil {
		t.Fatal(err)
	}
	delete(n.metas, p)
	if n.compactRolloutFresh(context.Background(), "s1") {
		t.Fatal("a stale open turn must not be fresh evidence")
	}
	if n.compactTurnCollisionNow(context.Background(), "s1", "") {
		t.Fatal("a stale open turn without working signs must not collide")
	}
}

// compactLocked must refuse to type /compact when the session is already in a working turn (a goal resume can start
// in the same wake instant): it returns errCompactTurnActive before any send, so the caller holds the message instead
// of forcing the command into the turn and later misreading the missing record as a quit (#33691).
func TestCompactLockedDefersActiveTurnWithoutTyping(t *testing.T) {
	h := &compactTestHost{bareHost: bareHost{kind: host.Herdr}, screen: cxReady}
	n := newCompactTestNode(h)
	n.agents["s1"] = host.Agent{Agent: "codex", PaneID: "w1:p1", AgentStatus: proto.StatusWorking}
	err := n.compactLocked(context.Background(), "s1")
	if !errors.Is(err, errCompactTurnActive) {
		t.Fatalf("compactLocked with an active turn = %v, want errCompactTurnActive", err)
	}
}

func TestClassifyCompactFailure(t *testing.T) {
	if got := classifyCompactFailure(errCompactTurnActive); got != compactFailureHoldTurn {
		t.Fatalf("turn-active class = %v, want hold", got)
	}
	quit := &compactConfirmedQuitError{cause: errors.New("the agent quit")}
	if got := classifyCompactFailure(quit); got != compactFailureQuit {
		t.Fatalf("confirmed-quit class = %v, want quit", got)
	}
	if got := classifyCompactFailure(errors.New("no compaction record within 10m0s")); got != compactFailureOther {
		t.Fatalf("ordinary failure class = %v, want other", got)
	}
	if compactliveness.Classify(true, false) != compactliveness.ClassHoldTurn {
		t.Fatal("pure classification mismatch")
	}
}
