package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Guarding a Codex goal's own continuation (docs/integrations/agent-goal.md "Stopping continuations while an Agent
// waits"). With a thread goal active, Codex starts another turn by itself each time one ends (task_started with
// turn_attribution.turn_trigger "goal"). An Agent that has just reported it is blocked, or waiting on something outside
// (an observation window, CI, an approval, a quota reset), gains nothing from those turns: each re-reads the whole
// context to report the same wait again, and Codex lets the model mark its goal blocked only after three of them and
// never pause it on its own.
//
// So the node pauses the goal with Codex's own `/goal pause` when the last finished turn's Persona work report says
// `Status: blocked` or names what it waits on (`Waiting:`), or when the last codexGoalSameTurnLimit continuations all
// reported not_done with the same Missing and Waiting lines. The wake the Agent waits for (the hub's wait_state wake,
// supervision, a message) starts its next turn as for an Agent without a goal. A goal the guard paused is resumed with
// `/goal resume` once a turn that was not a continuation ends not_done and waits on nothing: the work moves again, and
// continuations go on as before. A turn without a Persona work report never pauses anything, so a goal typed by hand
// in one's own Codex is left alone, and a goal paused by the user or by Codex is never resumed here.

// codexGoalSameTurnLimit is how many continuations in a row may report the same not_done before the goal is paused.
var codexGoalSameTurnLimit = 3

// codexGoalPauseMinVersion is the first Codex checked to take `/goal pause` and `/goal resume` (its usage line is
// "/goal [<objective>|clear|edit|pause|resume]"); an older one is left alone.
var codexGoalPauseMinVersion = [3]int{0, 172, 0}

// codexGoalTurnTail bounds how much of a rollout's end is read for its last turns.
const codexGoalTurnTail = 4 << 20

const codexGoalWaitRefresh = 5 * time.Second

const (
	goalGuardNone   = ""
	goalGuardPause  = "pause"
	goalGuardResume = "resume"
)

var (
	goalReportStatusRE = lazyre.New(`(?m)^[ \t]*-[ \t]*Status:[ \t]*(done|not_done|blocked)\b`)
	goalReportLineRE   = lazyre.New(`(?m)^[ \t]*-[ \t]*(Missing|Waiting):[ \t]*(.*?)[ \t]*$`)
	goalDigitsRE       = lazyre.New(`[0-9]+`)
)

// codexGoalTurn is one finished Codex turn as the guard reads it.
type codexGoalTurn struct {
	id      string
	trigger string // "goal" for Codex's own continuation; "user" and the rest are turns something else started
	status  string // done, not_done or blocked from the turn's Persona work report; "" without one
	waiting bool   // the report names what it waits on
	same    string // status with the Missing and Waiting lines, digits dropped: equal for a turn that only repeats
}

func (t codexGoalTurn) continuation() bool { return t.trigger == "goal" }

// readGoalReport reads a turn's last agent message: its Persona work report's status, whether it waits on something,
// and what an unchanged repeat of it has in common with this one.
func readGoalReport(message string) (status string, waiting bool, same string) {
	if m := goalReportStatusRE.FindAllStringSubmatch(message, -1); len(m) > 0 {
		status = m[len(m)-1][1]
	}
	var lines []string
	for _, m := range goalReportLineRE.FindAllStringSubmatch(message, -1) {
		value := strings.TrimSpace(m[2])
		if m[1] == "Waiting" && !noWait(value) {
			waiting = true
		}
		lines = append(lines, m[1]+":"+goalDigitsRE.Regexp().ReplaceAllString(value, "#"))
	}
	return status, waiting, status + "|" + strings.Join(lines, "|")
}

// noWait: a Waiting line that waits on nothing.
func noWait(value string) bool {
	switch strings.ToLower(strings.Trim(value, " .。")) {
	case "", "-", "—", "none", "n/a", "无", "没有", "不等待": // i18n-ignore: matches Agent reports.
		return true
	}
	return false
}

// readCodexGoalTurns reads the finished turns in the last codexGoalTurnTail bytes of a Codex rollout, oldest first. A
// turn whose start is before the tail keeps an empty trigger, which never counts as a continuation.
func readCodexGoalTurns(path string) []codexGoalTurn {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	off := max(st.Size()-codexGoalTurnTail, 0)
	buf := make([]byte, st.Size()-off)
	if n, _ := f.ReadAt(buf, off); n != len(buf) {
		return nil
	}
	if off > 0 { // the first line is cut off
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			return nil
		}
	}
	return parseCodexGoalTurns(buf)
}

// parseCodexGoalTurns reads task_started and its task_complete or turn_aborted from rollout lines.
func parseCodexGoalTurns(data []byte) []codexGoalTurn {
	triggers := map[string]string{}
	var turns []codexGoalTurn
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"task_started"`)) && !bytes.Contains(line, []byte(`"task_complete"`)) &&
			!bytes.Contains(line, []byte(`"turn_aborted"`)) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type             string `json:"type"`
				TurnID           string `json:"turn_id"`
				LastAgentMessage string `json:"last_agent_message"`
				Attribution      struct {
					Trigger string `json:"turn_trigger"`
				} `json:"turn_attribution"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || l.Payload.TurnID == "" {
			continue
		}
		p := l.Payload
		switch p.Type {
		case "task_started":
			triggers[p.TurnID] = p.Attribution.Trigger
		case "task_complete", "turn_aborted":
			t := codexGoalTurn{id: p.TurnID, trigger: triggers[p.TurnID]}
			t.status, t.waiting, t.same = readGoalReport(p.LastAgentMessage)
			turns = append(turns, t)
		}
	}
	return turns
}

// codexGoalVerdict says what the guard does after the last finished turn: pause an active goal, resume one it paused
// itself (pausedByGuard), or nothing; reason says why, for the log.
func codexGoalVerdict(turns []codexGoalTurn, goalStatus string, pausedByGuard bool, limit int) (action, reason string) {
	if len(turns) == 0 {
		return goalGuardNone, ""
	}
	last := turns[len(turns)-1]
	switch {
	case goalStatus == proto.GoalActive:
		if last.status == "blocked" {
			return goalGuardPause, "the last turn reported blocked"
		}
		if last.waiting {
			return goalGuardPause, "the last turn waits on something outside"
		}
		if last.status != "not_done" || limit <= 0 || len(turns) < limit {
			return goalGuardNone, ""
		}
		for _, t := range turns[len(turns)-limit:] {
			if !t.continuation() || t.same != last.same {
				return goalGuardNone, ""
			}
		}
		return goalGuardPause, "the last continuations reported the same not_done"
	case goalStatus == proto.GoalPaused && pausedByGuard:
		if !last.continuation() && last.status == "not_done" && !last.waiting {
			return goalGuardResume, "a woken turn moved the work again"
		}
	}
	return goalGuardNone, ""
}

// codexGoalGuards is the guard's memory per Codex session; the zero value is ready.
type codexGoalGuards struct {
	mu       sync.Mutex
	sessions map[string]*codexGoalGuard
}

type codexGoalGuard struct {
	size          int64
	mtime         time.Time
	running       bool
	checkedAt     time.Time
	actedTurn     string // the finished turn the last step was typed for: one step per turn
	actedAction   string
	pausedAfter   string // the turn after which the guard paused the goal; "" when it did not
	pausedForWait bool
}

// codexGoalPause identifies the exact rollout update confirmed for a guard pause.
// A resume record has no digest and remembers the report already handled.
type codexGoalPause struct {
	ResumedTurn string `json:"resumed_turn,omitempty"`
	Turn        string `json:"turn,omitempty"`
	Offset      int64  `json:"offset,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Structured  bool   `json:"structured,omitempty"`
}

// begin claims a look at session id's rollout: false when it has not changed since the last look or a look is running.
func (g *codexGoalGuards) begin(id string, st os.FileInfo, goalStatus string, canQuery bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = map[string]*codexGoalGuard{}
	}
	s := g.sessions[id]
	if s == nil {
		s = &codexGoalGuard{}
		g.sessions[id] = s
	}
	now := time.Now()
	refresh := canQuery && (goalStatus == proto.GoalActive || s.pausedForWait) && now.Sub(s.checkedAt) >= codexGoalWaitRefresh
	if s.running || !refresh && s.size == st.Size() && s.mtime.Equal(st.ModTime()) {
		return false
	}
	s.running, s.size, s.mtime = true, st.Size(), st.ModTime()
	s.checkedAt = now
	return true
}

func (g *codexGoalGuards) update(id string, f func(*codexGoalGuard)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = map[string]*codexGoalGuard{}
	}
	s := g.sessions[id]
	if s == nil {
		s = &codexGoalGuard{}
		g.sessions[id] = s
	}
	f(s)
}

// guardCodexGoal looks at a listed Codex session with a goal, in the background, when its rollout has grown.
func (n *Node) guardCodexGoal(id, pane string, goal *proto.GoalInfo, pass *codexListPass) {
	if goal == nil || id == "" || pane == "" || goal.Status != proto.GoalActive && goal.Status != proto.GoalPaused {
		return
	}
	path := n.codexPathIn(id, pass)
	if path == "" || strings.HasSuffix(path, ".zst") {
		return
	}
	st, err := os.Stat(path)
	if err != nil || !n.goalGuard.begin(id, st, goal.Status, n.managerGoalWait.Load()) {
		return
	}
	parent := n.firstPromptParent
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(parent, codexConfirm+30*time.Second)
		defer cancel()
		defer n.goalGuard.update(id, func(s *codexGoalGuard) { s.running = false })
		n.stepCodexGoalGuard(ctx, id, pane, path, goal.Status)
	}()
}

// stepCodexGoalGuard reads the rollout's last turns and types /goal pause or /goal resume when codexGoalVerdict asks.
func (n *Node) stepCodexGoalGuard(ctx context.Context, id, pane, path, goalStatus string) {
	if err := n.state.loaded(ctx); err != nil {
		return
	}
	var wait assistantwire.GoalWaitReply
	knownWait := false
	if n.peer != nil && n.managerGoalWait.Load() {
		queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		knownWait = n.peer.Call(queryCtx, assistantwire.NodeGoalWait, assistantwire.GoalWaitQuery{
			SessionID: wireids.SessionID(id),
		}, &wait) == nil
		cancel()
	}
	turns := readCodexGoalTurns(path)
	if len(turns) == 0 {
		return
	}
	last := turns[len(turns)-1].id
	state, _ := n.state.get(id)
	pause := state.CodexGoalPause
	if pause != nil && pause.Digest != "" {
		update, err := latestCodexGoalUpdate(path, pause.Offset)
		if err != nil {
			return
		}
		if update.digest != pause.Digest {
			n.saveCodexGoalPause(id, codexGoalPause{})
			pause = nil
		}
	}
	var actedTurn, actedAction, pausedAfter string
	var pausedForWait bool
	n.goalGuard.update(id, func(s *codexGoalGuard) {
		s.pausedAfter, s.pausedForWait = "", false
		if pause != nil && pause.Digest != "" {
			s.pausedAfter, s.pausedForWait = pause.Turn, pause.Structured
		}
		actedTurn, actedAction, pausedAfter, pausedForWait = s.actedTurn, s.actedAction, s.pausedAfter, s.pausedForWait
	})
	action, reason := codexGoalVerdict(turns, goalStatus, pausedAfter != "", codexGoalSameTurnLimit)
	switch {
	case knownWait && wait.Waiting:
		if goalStatus != proto.GoalActive {
			return
		}
		action, reason = goalGuardPause, "the task has a scheduled wait"
	case goalStatus == proto.GoalPaused && pausedForWait:
		if !knownWait {
			return // A failed lookup is not evidence that a structured wait cleared.
		}
		action, reason = goalGuardResume, "the task wait cleared"
	case actedTurn == last && actedAction == goalGuardResume,
		pause != nil && pause.ResumedTurn == last:
		return // The resumed turn's old report cannot pause the goal again.
	}
	if action == goalGuardNone || actedTurn == last && actedAction == action {
		return
	}
	if v := codexRolloutVersion(path); !versionAtLeast(v, codexGoalPauseMinVersion) {
		n.goalGuard.update(id, func(s *codexGoalGuard) { s.actedTurn, s.actedAction = last, action })
		n.logf("session %s: goal not %sd (%s): Codex %q has no /goal %s (0.172 or later has)", id, action, reason, v, action)
		return
	}
	cmd := "/goal " + action
	status := proto.GoalPaused
	if action == goalGuardResume {
		status = proto.GoalActive
	}
	update, err := n.typeCodexGoalCommand(ctx, id, pane, path, cmd, status)
	if err != nil {
		n.logf("session %s: goal not %sd (%s): %v", id, action, reason, err)
		return
	}
	if action == goalGuardPause {
		update.Turn, update.Structured = last, knownWait && wait.Waiting
		n.saveCodexGoalPause(id, update)
	} else {
		n.saveCodexGoalPause(id, codexGoalPause{ResumedTurn: last})
	}
	n.goalGuard.update(id, func(s *codexGoalGuard) {
		s.actedTurn, s.actedAction = last, action
		if action == goalGuardPause {
			s.pausedAfter = last
			s.pausedForWait = knownWait && wait.Waiting
		} else {
			s.pausedAfter = ""
			s.pausedForWait = false
		}
	})
	n.logf("session %s: goal %sd: %s", id, action, reason)
}

func (n *Node) saveCodexGoalPause(id string, next codexGoalPause) {
	change := func(st *sessionState) bool {
		st.CodexGoalPause = &next
		return true
	}
	if next.Digest != "" {
		n.state.updateOrCreate(id, sessionState{Launcher: "codex"}, change)
	} else {
		n.state.update(id, change)
	}
}

// typeCodexGoalCommand types a /goal command into the Codex in pane the way a start's goal goes in: under the
// session's typing lock (skipped, not waited for, when a send holds it), never onto a draft or into an open approval,
// and confirmed submitted.
func (n *Node) typeCodexGoalCommand(ctx context.Context, id, pane, path, cmd, status string) (codexGoalPause, error) {
	if host.ParsePane(pane).Kind == host.Botmux {
		return codexGoalPause{}, errGoalGuardScreen
	}
	unlock, ok := n.typing.tryLock(id)
	if !ok {
		return codexGoalPause{}, errGoalGuardBusy
	}
	defer unlock()
	if err := n.checkPane(ctx, pane, "codex", ""); err != nil {
		return codexGoalPause{}, err
	}
	before, err := os.Stat(path)
	if err != nil {
		return codexGoalPause{}, err
	}
	typedAt := time.Now()
	if err := n.prompt(ctx, pane, cmd); err != nil {
		return codexGoalPause{}, err
	}
	wait, cancel := context.WithTimeout(ctx, codexConfirm)
	defer cancel()
	tick := time.NewTicker(codexStep)
	defer tick.Stop()
	for {
		update, err := latestCodexGoalUpdate(path, before.Size())
		if err == nil && update.status == status && update.updatedAt >= typedAt.Add(-time.Second).Unix() {
			n.typing.typed(pane, cmd)
			return codexGoalPause{Offset: before.Size(), Digest: update.digest}, nil
		}
		if wait.Err() != nil {
			return codexGoalPause{}, uncertain(wait.Err())
		}
		select {
		case <-wait.Done():
		case <-tick.C:
		}
	}
}

var (
	errGoalGuardScreen = errors.New("the terminal cannot be read or typed into")
	errGoalGuardBusy   = errors.New("another message is being typed")
)
