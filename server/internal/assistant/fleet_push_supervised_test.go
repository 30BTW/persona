//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
)

// A turn of an Agent on a supervised task sends neither the phone's "finished" push nor the Lark card, whoever
// supervises it (#8270): its supervisor follows the stop up and tells the owner what is theirs. The to-dos are not
// quiet, so before the fix every one of these posted a card and pushed.
func TestSupervisedAgentFinishIsNotPushed(t *testing.T) {
	for _, tc := range []struct {
		name       string
		background bool
		supervise  func(e *supervisedEnv)
	}{
		{"a leader conversation's task", true, func(e *supervisedEnv) { e.task("lead1", "lead1") }},
		{"the main conversation's task handed to a leader", true, func(e *supervisedEnv) { e.task("conv1", "lead1") }},
		{"the main conversation's task, followed up by the background supervisor", true, func(e *supervisedEnv) { e.task("conv1", "conv1") }},
		{"the main conversation's task, followed up by the main conversation", false, func(e *supervisedEnv) { e.task("conv1", "conv1") }},
		{"a side conversation's own task", true, func(e *supervisedEnv) { e.task("side1", "side1") }},
		{"a task leader's worker", true, func(e *supervisedEnv) { e.task(leaderRef("mac", "lead-agent"), leaderRef("mac", "lead-agent")) }},
		{"an Agent taken in with agent_supervise", true, func(e *supervisedEnv) {
			raw, _ := json.Marshal(map[string]any{"machine": "mac", "session_id": supAgent, "done_when": []string{"PR 合并到 main"}})
			if _, err := e.s.runTool(context.Background(), "server", "conv1", "agent_supervise", raw); err != nil {
				e.t.Fatal(err)
			}
			if todo := onlyTodo(e.s); todo.Supervision == nil || todo.Supervision.Supervisor != "conv1" || todo.Quiet {
				e.t.Fatalf("not a supervised, unquiet task: %+v", todo)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSupervisedEnv(t, tc.background)
			tc.supervise(e)
			if e.s.quietSession("mac", supAgent) {
				t.Fatal("the Agent is quiet: the test would not show supervision keeps the push")
			}
			e.holdDone()
			for _, last := range []string{"改好了", "又改了一处"} { // every turn, not only the first
				sess := supAgentSession()
				sess.LastText = last
				driveAgentDone(e.fleetTest, sess)
				e.finishNow()
			}
			if got := e.agentDoneCards(); len(got) != 0 {
				t.Fatalf("posted %d finished cards, want none: %+v", len(got), got)
			}
			if got := e.donePushes(); len(got) != 0 {
				t.Fatalf("pushed %d finished pushes, want none: %+v", len(got), got)
			}
			if got := e.logged("kind=agent_done"); len(got) != 0 {
				t.Fatalf("logged a finished card sent: %q", got)
			}
		})
	}
}

// An Agent nobody supervises (on no to-do, or on a to-do the user made, which has no ledger) is pushed and gets its
// Lark card as before, and the card that lands is logged with its kind, computer and session.
func TestUnsupervisedAgentFinishStillPushed(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, tc := range []struct {
		name  string
		setup func(e *supervisedEnv)
	}{
		{"no to-do", func(*supervisedEnv) {}},
		{"the user's own to-do", func(e *supervisedEnv) { e.task("", "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSupervisedEnv(t, true)
			tc.setup(e)
			driveAgentDone(e.fleetTest, supAgentSession())
			waitFor(t, "the finished card", func() bool { return len(e.agentDoneCards()) == 1 })
			e.oneDonePush(t)
			waitFor(t, "the line saying it was sent", func() bool {
				return len(e.logged("bots: card sent: kind=agent_done machine=mac session="+supAgent+" message=om_done")) == 1
			})
		})
	}
}

// A supervised task closed while its Agent's last turn waited for the push's delay (accepted, as the done judge or the
// supervisor may do at once, or cancelled) is that turn's all the same: no card and no push for the turn that ended it.
// A cancelled task stays closed when its Agent works again, so the Agent's next turn, started after the close, is its
// own again and is pushed.
func TestSupervisedTaskClosedWhileThePushWaits(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, accepted := range []bool{true, false} {
		t.Run(fmt.Sprintf("accepted=%v", accepted), func(t *testing.T) {
			e := newSupervisedEnv(t, true)
			e.holdDone() // the turn's push waits; the task is closed meanwhile, then the wait ends (finishNow)
			todo := e.task("conv1", "conv1")
			driveAgentDone(e.fleetTest, supAgentSession())
			if ok, err := e.s.reviewDoneTodo(context.Background(), todo.ID, "验收通过", accepted); err != nil || !ok {
				t.Fatalf("close: %v %v", ok, err)
			}
			if e.s.activeTodoOf("mac", supAgent) != "" {
				t.Fatal("the Agent still works on an open to-do")
			}
			e.finishNow()
			if got := e.agentDoneCards(); len(got) != 0 {
				t.Fatalf("posted %d finished cards, want none: %+v", len(got), got)
			}
			if got := e.donePushes(); len(got) != 0 {
				t.Fatalf("pushed %d finished pushes, want none: %+v", len(got), got)
			}
			if accepted {
				return // an accepted task reopens when its Agent works again (closedTaskOf): its next turn is supervised
			}
			fastDone(e.fleetTest)
			sess := supAgentSession()
			sess.LastText = "后来又问了它一句"
			driveAgentDone(e.fleetTest, sess)
			waitFor(t, "the later turn's card", func() bool { return len(e.agentDoneCards()) == 1 })
			e.oneDonePush(t)
		})
	}
}

// notify_user's Lark copy is not a finished turn's: the supervisor's notice reaches the phone and Lark as before while
// its task's Agent finishes unpushed, and the copy that lands is logged as a push of that conversation.
func TestSupervisorNotifyUserStillCopiedToLark(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	e := newSupervisedEnv(t, true)
	e.task("conv1", "conv1")
	e.holdDone()
	driveAgentDone(e.fleetTest, supAgentSession())
	e.finishNow() // the Agent's turn ends unpushed before the supervisor's notice
	raw, _ := json.Marshal(map[string]any{"title": "登录修好了", "body": "PR 已合并，等你看一眼。"})
	if _, err := e.s.runTool(context.Background(), "server", "conv1", "notify_user", raw); err != nil {
		t.Fatal(err)
	}
	var push []map[string]any
	waitFor(t, "the notice's Lark card", func() bool {
		push = nil
		for _, p := range e.f.appParams(AppFeishu, FeishuPost) {
			if card, _ := p["card"].(string); strings.Contains(card, `"content":"通知"`) && strings.Contains(card, "登录修好了") {
				push = append(push, p)
			}
		}
		return len(push) == 1
	})
	if got := e.pushesOf(assistantwire.NotifyPush, 1, time.Second); len(got) != 1 || got[0].Title != "登录修好了" {
		t.Fatalf("phone push: %+v", got)
	}
	waitFor(t, "the line saying it was sent", func() bool {
		return len(e.logged("bots: card sent: kind=push machine=server session=conv1 message=om_done")) == 1
	})
	if got := e.agentDoneCards(); len(got) != 0 {
		t.Fatalf("posted %d finished cards, want none: %+v", len(got), got)
	}
	if got := e.donePushes(); len(got) != 0 {
		t.Fatalf("pushed %d finished pushes, want none: %+v", len(got), got)
	}
}

// A card that does not land is not logged as sent (its sender logs the error, as before); one posted with no label is
// logged as kind "other", with no computer or session.
func TestCardSentLogLine(t *testing.T) {
	e := newSupervisedEnv(t, true)
	ctx := context.Background()
	e.f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return nil, errors.New("feishu down") })
	if _, err := e.s.botPost(ctx, "", botcard.NewCard("", "", "测试"), ""); err == nil {
		t.Fatal("the post did not fail")
	}
	if got := e.logged("bots: card sent"); len(got) != 0 {
		t.Fatalf("logged a card that did not land: %q", got)
	}
	e.f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return map[string]any{"message_id": "om_x"}, nil })
	if _, err := e.s.botPost(ctx, "", botcard.NewCard("", "", "测试"), ""); err != nil {
		t.Fatal(err)
	}
	if got := e.logged("bots: card sent: kind=other machine=- session=- message=om_x"); len(got) != 1 {
		t.Fatalf("logged %q", e.logged("bots: card sent"))
	}
}
