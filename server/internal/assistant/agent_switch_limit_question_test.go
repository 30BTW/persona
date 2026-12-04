//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Code's usage-limit question (#21797): an agent that stopped on its limit and shows the question is blocked,
// and the assistant makes a screen card of it. A launcher switch goes on to the node, which answers the question with
// stop and wait (#6242), only when that card, with that choice selected, is all the agent waits on.

// limitQuestionScreen is the question's screen, its selected choice moved to choice (1: stop and wait).
func limitQuestionScreen(t *testing.T, choice int) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "screen", "testdata", "claude-limit-question.txt"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if choice != 1 {
		text = strings.Replace(text, "❯ 1.", "  1.", 1)
		text = strings.Replace(text, "  "+string(rune('0'+choice))+".", "❯ "+string(rune('0'+choice))+".", 1)
	}
	return text
}

// limitQuestionRow is a Claude Code agent on launcher sub that the question blocks (no usage-limit turn error read
// yet: the question alone says so).
func limitQuestionRow(id string) proto.Session {
	c := agentRow(id, "sub", proto.StatusBlocked)
	c.State = proto.StateNeedsYou
	return c
}

func limitScreenCard(id, session, text string) *pending {
	at := time.Now().UTC()
	return &pending{ix: proto.Interaction{ID: "scr_mac_" + session + "_" + id, MachineID: "mac", SessionID: session,
		Kind: proto.IxScreen, Screen: text, CreatedAt: at, ExpiresAt: at.Add(time.Hour)}}
}

func limitPermissionCard(id, session string) *pending {
	at := time.Now().UTC()
	return &pending{ix: proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxPermission,
		ToolName: "Bash", CreatedAt: at, ExpiresAt: at.Add(time.Hour)}}
}

// limitQuestionCases are the cards beside a blocked agent: only the first lets a switch go on.
func limitQuestionCases(t *testing.T, session string) []struct {
	name  string
	cards []*pending
	goes  bool
} {
	stop := limitQuestionScreen(t, 1)
	return []struct {
		name  string
		cards []*pending
		goes  bool
	}{
		{"stop and wait selected", []*pending{limitScreenCard("a", session, stop)}, true},
		{"wait in the terminal selected", []*pending{limitScreenCard("a", session, limitQuestionScreen(t, 2))}, false},
		{"usage credits selected", []*pending{limitScreenCard("a", session, limitQuestionScreen(t, 3))}, false},
		{"another terminal dialog", []*pending{limitScreenCard("a", session, "Do you trust the files in this folder?\n\n ❯ 1. Yes, proceed\n   2. No, exit\n")}, false},
		{"a permission card beside the question", []*pending{limitScreenCard("a", session, stop), limitPermissionCard("perm1", session)}, false},
		{"a permission card", []*pending{limitPermissionCard("perm1", session)}, false},
		{"blocked with no card yet", nil, false},
	}
}

func TestAgentSwitchPastTheUsageLimitQuestion(t *testing.T) {
	for _, tc := range limitQuestionCases(t, "s1limitq01") {
		t.Run(tc.name, func(t *testing.T) {
			ft, _ := switchRig(t)
			for _, p := range tc.cards {
				putPending(ft.s, p)
			}
			ft.sessions("mac", limitQuestionRow("s1limitq01"))
			res, err := switchTool(ft, map[string]any{"machine": "mac", "session_id": "s1limitq01", "launcher": "work"})
			calls := nodeCalls(ft.f)
			if !tc.goes {
				if err == nil || !strings.Contains(err.Error(), "unresolved approval") || len(calls) != 0 {
					t.Fatalf("not refused: %v %q, calls %+v", err, res, calls)
				}
				return
			}
			if err != nil || !strings.Contains(res, "Moved") {
				t.Fatalf("not moved: %v %q", err, res)
			}
			// The pick, then the continuation with switch_now: the node answers the question as it switches.
			if len(calls) != 2 || calls[0].Method != DeviceSessionModes || calls[1].Method != DeviceSessionSend {
				t.Fatalf("calls: %+v", calls)
			}
			p := callParams(t, calls[1])
			if p["switch_now"] != true || !strings.Contains(p["text"].(string), prompts.RenderAgentLimitContinue("")) {
				t.Errorf("send: %v", p)
			}
			requireAutoContinueSource(t, p)
		})
	}
}

func TestAgentsSwitchPastTheUsageLimitQuestion(t *testing.T) {
	for _, tc := range limitQuestionCases(t, "s1limitq02") {
		t.Run(tc.name, func(t *testing.T) {
			ft, _ := switchRig(t)
			for _, p := range tc.cards {
				putPending(ft.s, p)
			}
			ft.sessions("mac", limitQuestionRow("s1limitq02"))
			res, err := batchSwitch(ft, map[string]any{"launcher": "work", "agents": []map[string]any{{"machine": "mac", "session_id": "s1limitq02"}}})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.goes {
				if !strings.Contains(res, "unresolved approval") || len(nodeCalls(ft.f)) != 0 || ft.s.queuedSwitchOf("mac", "s1limitq02") != "" {
					t.Fatalf("not refused: %q, calls %+v", res, nodeCalls(ft.f))
				}
				return
			}
			if !strings.Contains(res, "1 switched_and_continued") {
				t.Fatalf("answer:\n%s", res)
			}
			if got := callsFor(ft.f, "s1limitq02"); strings.Join(got, ",") != "session.modes,session.send" {
				t.Fatalf("calls: %v", got)
			}
		})
	}
}

// A switch queued while the agent worked meets the question at the end of its turn: it goes on to the node with the
// continuation, rather than being dropped (or waiting for good); next to anything else it is dropped as before.
func TestQueuedAgentsSwitchPastTheUsageLimitQuestion(t *testing.T) {
	for _, tc := range limitQuestionCases(t, "s1limitq03") {
		t.Run(tc.name, func(t *testing.T) {
			ft, _ := switchRig(t)
			for _, p := range tc.cards {
				putPending(ft.s, p)
			}
			ft.sessions("mac", limitQuestionRow("s1limitq03"))
			k := switchKey("mac", "s1limitq03")
			ft.s.switchQ.mu.Lock()
			ft.s.switchQ.loaded = true
			ft.s.switchQ.items = map[string]queuedSwitch{k: {Machine: "mac", Session: "s1limitq03", From: "sub", Launcher: "work", At: time.Now().UTC()}}
			ft.s.switchQ.mu.Unlock()

			ft.s.runSwitchQueue(context.Background(), "mac")
			if !tc.goes {
				ft.s.switchQ.mu.Lock()
				_, still := ft.s.switchQ.items[k]
				ft.s.switchQ.mu.Unlock()
				if still || len(nodeCalls(ft.f)) != 0 {
					t.Fatalf("not dropped: queued %v, calls %+v", still, nodeCalls(ft.f))
				}
				return
			}
			if got := waitCallsFor(t, ft.f, "s1limitq03", 2); strings.Join(got, ",") != "session.modes,session.send" {
				t.Fatalf("calls: %v", got)
			}
			for _, c := range nodeCalls(ft.f) {
				if p := callParams(t, c); c.Method == DeviceSessionSend && !strings.Contains(p["text"].(string), prompts.RenderAgentLimitContinue("")) {
					t.Errorf("continuation: %v", p)
				}
			}
			waitFor(t, "the queued switch to finish", func() bool { return ft.s.queuedSwitchOf("mac", "s1limitq03") == "" })
		})
	}
}
