//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Codex pane on a shared app-server (docs/integrations/codex.md "Sessions on the daemon"): joined on its own, then its messages, async
// answers and approvals go through the protocol; against the synthetic app-server of codex_remote_test.go.

func TestCodexDaemonPaneJoinsAndSendsThroughTheProtocol(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	if route, note := n.codexRoute(remoteRaw); route != codexdaemon.RouteTerminal || note == "" {
		t.Fatalf("before joining: %q %q", route, note)
	}
	n.joinCodexPanes(context.Background())
	// A join marks the thread joined before its thread/resume goes out, so approvals sent during the resume are taken:
	// the route alone can say app_server before the app-server has the call (#19483).
	waitFor(t, "joined, its thread/resume at the app-server", func() bool {
		route, _ := n.codexRoute(remoteRaw)
		return route == codexdaemon.RouteAppServer && f.count("thread/resume") > 0
	})
	resume := f.sent("thread/resume")
	if len(resume) != 1 || resume[0]["threadId"] != remoteRaw {
		t.Fatalf("resume %v", resume)
	}
	for k := range resume[0] {
		if k != "threadId" && k != "excludeTurns" {
			t.Errorf("join overrides the session: %s", k) // no model, cwd, sandbox, instructions
		}
	}
	n.joinCodexPanes(context.Background()) // joined: not again
	time.Sleep(50 * time.Millisecond)
	if f.count("thread/resume") != 1 {
		t.Errorf("joined twice")
	}
	// A message is a turn on the app-server: nothing goes near the terminal (this node has no host to type into).
	if err := n.send(context.Background(), remoteRaw, "hello from the phone", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	if starts := f.sent("turn/start"); len(starts) != 1 || inputText(starts[0]) != "hello from the phone" {
		t.Fatalf("turn/start %v", starts)
	}
}

func TestCodexDaemonJoinsActiveThreadsOutsidePanes(t *testing.T) {
	n := remoteTestNode(t)
	withFakeHub(t, n)
	_, first := connectRemoteFixture(t, n, t.TempDir(), "first", remoteRaw)
	f, second := connectRemoteFixture(t, n, t.TempDir(), "second", remoteRaw, remoteOther)
	first.message(agentexec.CodexMessage{Method: "thread/status/changed", Params: agentexec.CodexPayload(json.RawMessage(`{"threadId":"` + remoteRaw + `","status":{"type":"active"}}`))})
	external := threadOf(first, remoteRaw).publicID
	second.mu.Lock()
	child := second.threads[remoteRaw]
	child.status, child.parent = proto.StatusBlocked, remoteOther
	second.threads[remoteRaw] = child
	second.mu.Unlock()
	f.mu.Lock()
	f.resumeRequest = true
	f.mu.Unlock()
	n.joinCodexPanes(context.Background())
	waitFor(t, "external thread subscribed and child approval replayed", func() bool {
		return n.codexJoined(external) && f.replyCount() == 1
	})
	if n.codexJoined(threadOf(second, remoteOther).publicID) || len(n.codexInventory().Joined) != 0 {
		t.Fatal("automatic join subscribed to the idle thread or persisted a join")
	}
	if err := n.attachCodex(context.Background(), child.publicID); err == nil {
		t.Fatal("explicit join of a subagent succeeded")
	}
}

// A join the app-server refuses leaves the pane on the terminal, with the reason, and is tried again only later.
func TestCodexDaemonJoinFailure(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	f.mu.Lock()
	f.reject = "thread/resume"
	f.mu.Unlock()
	n.joinCodexPanes(context.Background())
	waitFor(t, "the failure noted", func() bool {
		_, note := n.codexRoute(remoteRaw)
		return strings.Contains(note, "接入 app-server 失败")
	})
	n.joinCodexPanes(context.Background())
	time.Sleep(50 * time.Millisecond)
	if f.count("thread/resume") != 1 {
		t.Errorf("retried at once: %d", f.count("thread/resume"))
	}
}

// Approvals come as Codex cards with the reason and what "always" allows; a refusal with words declines, and the words go
// into the turn after.
func TestCodexDaemonApprovalCardsAndRefusal(t *testing.T) {
	n, f, _, fh := daemonPane(t)
	no := false
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: &no, Message: "use the cache"}
	}
	fh.mu.Unlock()
	n.joinCodexPanes(context.Background())
	waitFor(t, "joined", func() bool { return n.codexJoined(remoteRaw) })
	f.push(map[string]any{"id": 9, "method": "item/commandExecution/requestApproval", "params": map[string]any{
		"threadId": remoteRaw, "itemId": "cmd-9", "command": "/bin/zsh -lc 'curl -sI https://example.com'", "reason": "needs network"}})
	waitFor(t, "the card", func() bool { return len(fh.interactions()) == 1 })
	ix := fh.interactions()[0]
	if ix.Agent != "codex" || ix.ToolName != "Bash" || ix.Summary != "curl -sI https://example.com" || ix.Reason != "needs network" ||
		ix.AlwaysLabel != "本会话不再问这个命令" {
		t.Errorf("card %+v", ix)
	}
	waitFor(t, "declined", func() bool { return f.replyCount() == 1 })
	f.mu.Lock()
	var decision struct {
		Decision string `json:"decision"`
	}
	_ = json.Unmarshal(f.replies[0].Result, &decision)
	f.mu.Unlock()
	if decision.Decision != "decline" {
		t.Errorf("decision %q", decision.Decision)
	}
	waitFor(t, "the reason passed on", func() bool { return len(f.sent("turn/start")) == 1 })
	if text := inputText(f.sent("turn/start")[0]); !strings.Contains(text, "use the cache") {
		t.Errorf("reason sent as %q", text)
	}
}

// daemonQuestion writes the thread's history: it asks an async question, and then holds more.
func daemonQuestion(t *testing.T, n *Node, more string) string {
	t.Helper()
	dir := filepath.Join(n.home, ".codex", "sessions", time.Now().Format("2006"), time.Now().Format("01"), time.Now().Format("02"))
	path := filepath.Join(dir, "rollout-2026-11-02T10-00-00-"+remoteRaw+".jsonl")
	history := cxToday(strings.Replace(cxMeta, cxID, remoteRaw, 1)+"\n"+cxAsyncCall+more) + "\n"
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(path, []byte(history), 0o600)); err != nil {
		t.Fatal(err)
	}
	n.registerCodex(filepath.Join(n.home, ".codex"), remoteRaw, path)
	return path
}

// An async question of a joined thread is answered with the reply envelope as a message on the app-server.
func TestCodexDaemonAsyncAnswer(t *testing.T) {
	n, f, _, _ := daemonPane(t)
	old := codexPoll
	codexPoll = 10 * time.Millisecond
	t.Cleanup(func() { codexPoll = old })
	path := daemonQuestion(t, n, "")
	n.joinCodexPanes(context.Background())
	waitFor(t, "joined", func() bool { return n.codexJoined(remoteRaw) })
	cards := n.codexCardsNow(context.Background(), "")
	if len(cards) != 1 || !cards[0].ask.Async {
		t.Fatalf("cards %+v", cards)
	}
	go func() { // the app-server records the reply as the user's message
		for i := 0; i < 200 && len(f.sent("turn/start")) == 0; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		if s := f.sent("turn/start"); len(s) > 0 {
			appendLine(t, path, cxUserLine(inputText(s[0])))
		}
	}()
	err := n.codexAnswer(context.Background(), remoteRaw, cards[0].ix.ID, proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}})
	if err != nil {
		t.Fatal(err)
	}
	want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: "Blue"}})
	if got := inputText(f.sent("turn/start")[0]); got != want {
		t.Errorf("sent %q, want %q", got, want)
	}
}

func TestCodexDaemonBusyAnswerSteersWithoutQueueOrTerminal(t *testing.T) {
	for _, mode := range []string{"steer", "explicit interrupt"} {
		t.Run(mode, func(t *testing.T) {
			n, f, c, _ := daemonPane(t)
			method := "turn/steer"
			if mode == "explicit interrupt" {
				method = "turn/start"
			}
			old := codexPoll
			codexPoll = 10 * time.Millisecond
			t.Cleanup(func() { codexPoll = old })
			path := daemonQuestion(t, n, "\n"+`{"type":"event_msg","payload":{"type":"task_started","turn_id":"busy-turn"}}`)
			n.joinCodexPanes(context.Background())
			waitFor(t, "joined", func() bool { return n.codexJoined(remoteRaw) })
			changeThread(c, func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "busy-turn" })
			cards := n.codexCardsNow(context.Background(), "")
			if len(cards) != 1 || !cards[0].ask.Async {
				t.Fatalf("cards %+v", cards)
			}
			if mode == "explicit interrupt" {
				f.mu.Lock()
				f.response = func(name string, _ map[string]any) (any, bool) {
					if name != "turn/interrupt" {
						return nil, false
					}
					changeThread(c, func(t *remoteThread) { t.status, t.turn = proto.StatusIdle, "" })
					appendLine(t, path, `{"type":"event_msg","payload":{"type":"turn_aborted"}}`)
					return map[string]any{}, true
				}
				f.mu.Unlock()
			}
			go func() { // the app-server records the reply as the user's message
				waitFor(t, "native answer submission", func() bool { return len(f.sent(method)) > 0 })
				if s := f.sent(method); len(s) > 0 {
					appendLine(t, path, cxUserLine(inputText(s[0])))
				}
			}()
			resolution := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
			if mode == "explicit interrupt" {
				resolution.Action = "interrupt_and_deliver"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if !cards[0].ix.CanAnswerWorking {
				t.Fatal("joined async card cannot answer while working")
			}
			err := n.codexAnswerAtDelivery(ctx, remoteRaw, cards[0].ix.ID, cards[0].ix.CreatedAt, resolution, true, true)
			if err != nil {
				t.Fatal(err)
			}
			want := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: "Which color should the banner be?", Answer: "Blue"}})
			if got := inputText(f.sent(method)[0]); got != want {
				t.Errorf("sent %q, want %q", got, want)
			}

			wantInterrupt, wantStart, wantSteer := 0, 0, 1
			if mode == "explicit interrupt" {
				wantInterrupt, wantStart, wantSteer = 1, 1, 0
			}
			if f.count("thread/queue/add") != 0 || f.count("turn/start") != wantStart || f.count("turn/interrupt") != wantInterrupt || f.count("turn/steer") != wantSteer {
				t.Fatal("answer queued, restarted or interrupted the turn")
			}
			_ = n.codexAnswerAtDelivery(ctx, remoteRaw, cards[0].ix.ID, cards[0].ix.CreatedAt, resolution, true, true)
			if f.count(method) != 1 {
				t.Fatal("duplicate answer delivery")
			}

		})
	}
}
