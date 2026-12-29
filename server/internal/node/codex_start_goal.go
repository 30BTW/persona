package node

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// codexGoalWait bounds how long the rollout has to show the goal after /goal went in; tests shorten it.
var codexGoalWait = 15 * time.Second

// codexGoalMinVersion is the first Codex whose TUI has /goal on by default (goals stable).
var codexGoalMinVersion = [3]int{0, 169, 0}

// codexGoalOutcome carries the native /goal step's result into codexTextGoal.
type codexGoalOutcome struct {
	set      bool
	fallback bool
	path     string
	typedAt  time.Time
}

// codexGoalAfterStart sets the goal of the new Codex thread id in pane in the background.
func (n *Node) codexGoalAfterStart(id, pane, goal string) {
	if goal == "" || id == "" || pane == "" {
		return
	}
	unlock := n.execution().Writes().Take(id)
	parent := n.firstPromptParent
	if parent == nil {
		parent = context.Background()
	}
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		ctx, cancel := context.WithTimeout(parent, 2*(codexGoalWait+codexConfirm)+30*time.Second)
		defer cancel()
		out := n.codexStartGoal(ctx, id, pane, goal, unlock)
		if out.set || !out.fallback {
			return
		}
		n.codexTextGoal(ctx, id, pane, goal, out)
	}()
}

// codexGoalPrompt delivers a start-goal string to a Codex pane. On Windows (ConPTY) or when a plain-text goal targets
// an active-turn composer advertising "tab to queue message" on a text-typeable host, it pastes first and submits once
// the box shows the complete paste; otherwise it falls back to n.prompt.
func (n *Node) codexGoalPrompt(ctx context.Context, pane, text string, allowTab, tabToQueue bool) (string, error) {
	if (n.codexPaste.Waits || (allowTab && tabToQueue)) && host.ParsePane(pane).Kind != host.Botmux && n.canTypeText(pane) {
		key := codexhome.GoalActionSubmitEnter
		err := n.codexPasteSubmitKey(ctx, pane, text, func(s screen.CodexScreen) string {
			key = codexhome.StartGoalSubmitKey(allowTab, text, s)
			return key
		})
		return key, err
	}
	return codexhome.GoalActionSubmitEnter, n.prompt(ctx, pane, text)
}

func (n *Node) codexStartGoal(ctx context.Context, id, pane, goal string, unlock func()) codexGoalOutcome {
	out := codexhome.StartGoal(ctx, id, pane, goal, unlock, codexhome.NewStartPorts(
		n.logf,
		n.codexPath,
		codexRolloutVersion,
		codexGoalMinVersion,
		func(ctx context.Context, pane string) error { return n.checkPane(ctx, pane, "codex", "") },
		n.codexScreen,
		func(ctx context.Context, pane, cmd string) error {
			_, err := n.codexGoalPrompt(ctx, pane, cmd, false, false)
			return err
		},
		deliveryRefusal,
		n.codexGoalSubmitted,
		n.codexGoalRecorded,
		func(pane, cmd string) { n.execution().Input().Typed(pane, cmd) },
		n.logGoalSet,
		codexGoalWait,
		goalVerdictPoll,
	))
	return codexGoalOutcome{set: out.Set(), fallback: out.Fallback(), path: out.Path(), typedAt: out.TypedAt()}
}

func (n *Node) codexGoalSubmitted(ctx context.Context, pane, path, cmd string, typedAt time.Time, preEmpty bool) (bool, *proto.GoalInfo, bool, error) {
	return codexhome.ConfirmSubmitted(ctx, pane, path, cmd, typedAt, preEmpty, codexhome.NewConfirmPorts(
		n.codexGoalRecorded,
		n.codexScreen,
		n.sendKeys,
		func(err error) bool { return errors.Is(err, errTerminalFinished) },
		n.refreshFinishedHerdrPane,
		uncertain,
		codexConfirm,
		codexStep,
	))
}

func (n *Node) codexGoalRecorded(path string, typedAt time.Time) *proto.GoalInfo {
	_, _, g, _ := n.backgroundTasks(path)
	if g == nil || g.UpdatedAt.Before(typedAt.Add(-time.Second)) {
		return nil
	}
	return g
}

func (n *Node) logGoalSet(id, goal string, g *proto.GoalInfo) {
	n.logf("start %s: goal %s", id, codexhome.GoalLogState(goal, g))
}

func (n *Node) codexTextGoal(ctx context.Context, id, pane, goal string, native codexGoalOutcome) {
	nativeCore := codexhome.NewStartOutcome(native.set, native.fallback, native.path, native.typedAt)
	codexhome.TextGoal(ctx, id, pane, goal, nativeCore, codexhome.NewTextPorts(
		n.logf,
		func(id string) func() { return n.execution().Writes().Take(id) },
		n.sessionOfPane,
		func(ctx context.Context, pane string) error { return n.checkPane(ctx, pane, "codex", "") },
		n.codexScreen,
		func(ctx context.Context, pane, text string, tabToQueue bool) (string, error) {
			return n.codexGoalPrompt(ctx, pane, text, true, tabToQueue)
		},
		n.sendKeys,
		func(err error) bool { return errors.Is(err, errTerminalFinished) },
		n.refreshFinishedHerdrPane,
		uncertain,
		func(pane, goal string) { n.execution().Input().Typed(pane, goal) },
		codexConfirm,
		codexStep,
		codexGoalWait,
		goalVerdictPoll,
	))
}

func codexRolloutUserMessage(path, text string, since time.Time) bool {
	return codexhome.UserMessage(path, text, since)
}

func codexRolloutGoalSet(path string, since time.Time) bool {
	return codexhome.GoalSet(path, since)
}

func codexRolloutVersion(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	reader, closeReader, err := codexRolloutReader(f)
	if err != nil {
		return ""
	}
	defer closeReader()
	return codexhome.RolloutVersion(reader)
}
