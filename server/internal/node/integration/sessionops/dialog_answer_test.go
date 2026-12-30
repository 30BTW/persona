package sessionops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const dialogRule = "────────────────────────────────────────────────────────────"

// permission is Claude Code's prompt for a shell command.
func permission(command string) string {
	box := strings.Repeat("╌", 60)
	return dialogRule + "\n Bash command\n Example command\n" + box + "\n │ " + command + "\n" + box +
		"\n\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n"
}

const notice = dialogRule + "\n  We're changing auto mode\n\n  Example notice.\n\n  Enter to continue · Esc to cancel\n"

// question is an AskUserQuestion of one multi-select question on a terminal, as Claude Code 2.1.316 draws it.
type question struct {
	checked [2]bool
	row     int    // the cursor: the options, the free-text field, Submit
	page    string // "", "review" or "done"
}

func (q *question) screen() string {
	mark := func(on bool, yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	switch q.page {
	case "review":
		return dialogRule + "\n←  ☒ Platform  ✔ Submit  →\n\nReview your answers\n\n ● Which platforms ship?\n   → …\n\n" +
			"Ready to submit your answers?\n\n❯ 1. Submit answers\n  2. Cancel\n"
	case "done":
		return "────────────\n❯ \n────────────\n  ? for shortcuts\n"
	}
	var b strings.Builder
	b.WriteString(dialogRule + "\n←  ☐ Platform  ✔ Submit  →\n\nWhich platforms ship?\n\n")
	for i, label := range []string{"Phone", "Watch"} {
		fmt.Fprintf(&b, "%s %d. [%s] %s\n", mark(q.row == i, "❯", " "), i+1, mark(q.checked[i], "✔", " "), label)
	}
	fmt.Fprintf(&b, "%s 3. [ ] Type something\n%s    Submit\n", mark(q.row == 2, "❯", " "), mark(q.row == 3, "❯", " "))
	b.WriteString(dialogRule + "\n  4. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel\n")
	return b.String()
}

func (q *question) press(key string) {
	switch {
	case q.page == "review" && key == "1", q.page == "review" && key == "enter":
		q.page = "done"
	case q.page != "":
	case key == "down":
		q.row = min(q.row+1, 3)
	case key == "up":
		q.row = max(q.row-1, 0)
	case key == "enter" && q.row == 3:
		q.page = "review"
	case (key == "1" || key == "2") && q.row < 2:
		q.checked[key[0]-'1'] = !q.checked[key[0]-'1']
	}
}

// played is a pane whose program takes every key at once, while a read of its screen gives the picture from before a
// history read that began with the key number from, for as long as that lasts (#45688).
type played struct {
	mu    sync.Mutex
	keys  []string
	stale bool
}

func (h *terminal) play(screen func() string, press func(key string), from int, lasts time.Duration) *played {
	p := &played{}
	h.setScreen(screen(), screen())
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		var sent struct {
			Keys []string `json:"keys"`
		}
		if method != "pane.send_keys" || json.Unmarshal(params, &sent) != nil {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, key := range sent.Keys {
			p.keys = append(p.keys, key)
			if len(p.keys) == from {
				p.stale = true
				time.AfterFunc(lasts, func() {
					p.mu.Lock()
					defer p.mu.Unlock()
					p.stale = false
					h.setScreen(screen(), screen())
				})
			}
			press(key)
		}
		if !p.stale {
			h.setScreen(screen(), screen())
		}
	})
	return p
}

func (p *played) pressed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.keys)
}

// waitingAsk has a PermissionRequest hook of the session wait for its answer at the manager until the test ends.
func (n *testNode) waitingAsk(tool string, input map[string]any) {
	asked, over := make(chan struct{}), make(chan struct{})
	n.mu.Lock()
	n.asked = func(method string) {
		if method == "interaction.create" {
			close(asked)
			<-over
		}
	}
	n.mu.Unlock()
	ctx, cancel := context.WithCancel(n.ctx)
	n.t.Cleanup(func() { cancel(); close(over) })
	event, _ := json.Marshal(map[string]any{"session_id": claudeID, "hook_event_name": "PermissionRequest", "tool_name": tool, "tool_input": input})
	go func() {
		_, _ = nodeclient.DialAt(ctx, filepath.Join(filepath.Dir(n.socket), "hook.sock"),
			nodeclient.Request{Kind: "hook", Input: event, Pane: pane, Attempt: nodeclient.NewAttempt()})
	}()
	select {
	case <-asked:
	case <-time.After(patience):
		n.t.Error("the hook's ask did not reach the manager")
	}
}

// card is what the manager answers the dialog on the pane with: the revision the node read it with.
func (n *testNode) card(more map[string]any) map[string]any {
	n.t.Helper()
	read := n.ask("session.screen", claudeID, map[string]any{"lines": 40})
	var shown struct {
		Rev string `json:"dialog_rev"`
	}
	if json.Unmarshal([]byte(read.result), &shown) != nil || shown.Rev == "" {
		n.t.Fatalf("no dialog on the screen: %+v", read)
	}
	answer := map[string]any{"rev": shown.Rev}
	maps.Copy(answer, more)
	return answer
}

var yes = map[string]any{"option": "1", "keys": []string{"1"}}

// The visible screen can still show dialog A although it was answered at the computer and B took its place. B's hook
// waits, so the node knows: the answer to A is refused as changed, with nothing pressed, and the manager makes a new card.
func TestAnswerRefusedWhileAnotherQuestionWaits(t *testing.T) {
	ask := func(question, label string) map[string]any {
		return map[string]any{"questions": []any{map[string]any{"question": question, "header": "Platform", "multiSelect": true,
			"options": []any{map[string]any{"label": label}, map[string]any{"label": "Watch"}}}}}
	}
	for _, c := range []struct {
		name, screen, tool string
		input, answer      map[string]any
		changed            bool
	}{
		{"another command", permission("make test"), "Bash", map[string]any{"command": "make deploy"}, yes, true},
		{"a question", permission("make test"), "AskUserQuestion", ask("Which platforms ship?", "Phone"), yes, true},
		{"another tool", permission("make test"), "Write", map[string]any{"file_path": "/tmp/a", "content": "make test"}, yes, true},
		{"another question, several choices", (&question{}).screen(), "AskUserQuestion", ask("Which ones go?", "Phone"), map[string]any{"multi": true, "options": []string{"1"}}, true},
		{"the same question, other choices", (&question{}).screen(), "AskUserQuestion", ask("Which platforms ship?", "Car"), map[string]any{"multi": true, "options": []string{"1"}}, true},
		{"the same letters, spaced otherwise", permission("rm -r f/"), "Bash", map[string]any{"command": "rm -rf /"}, yes, true},
		{"the command on the screen", permission("make test"), "Bash", map[string]any{"command": "make  test"}, yes, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, h, _ := claudeTerminal(t, proto.StatusBlocked)
			h.setScreen(c.screen, c.screen)
			answer := n.card(c.answer)
			n.waitingAsk(c.tool, c.input)
			got := n.ask("session.keys", claudeID, answer)
			if keys := h.typedMethods("pane.send_keys"); c.changed && (got.code != "prompt_changed" || !strings.Contains(got.data, `"delivered":"none"`) || len(keys) != 0) ||
				!c.changed && (got != delivered || len(keys) != 1) {
				t.Fatalf("answered %+v, pressed %v", got, keys)
			}
		})
	}
}

// An answer takes its turn behind a message on its way in: its key does not land in the middle of the typing.
func TestAnswerWaitsForTheMessageBeingTyped(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	home := filepath.Dir(cwd)
	writeClaudeTranscript(t, home, cwd, claudeID, claudeUserLine(cwd, "earlier"))
	h.setScreen(permission("make test"), permission("make test"))
	answer := n.card(yes)
	h.setScreen((&question{page: "done"}).screen(), (&question{page: "done"}).screen())
	typing, typed, pressed := make(chan struct{}), make(chan struct{}), make(chan struct{}, 8)
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_keys" {
			pressed <- struct{}{}
		}
		if method != "agent.prompt" {
			return
		}
		h.setScreen(permission("make test"), permission("make test"))
		close(typing)
		<-typed
		if err := appendClaudeTranscriptE(home, cwd, claudeID, claudeUserLine(cwd, "hi")); err != nil {
			t.Error(err)
		}
	})
	sent, answered := make(chan reply, 1), make(chan reply, 1)
	go func() { sent <- n.ask(send, claudeID, message("m-1")) }()
	<-typing
	go func() { answered <- n.ask("session.keys", claudeID, answer) }()
	select {
	case <-pressed:
		t.Errorf("pressed %v while the message was being typed", h.typedMethods("pane.send_keys"))
	case <-time.After(500 * time.Millisecond):
	}
	close(typed)
	read(t, <-sent, delivered)
	read(t, <-answered, delivered)
	if keys := h.typedMethods("pane.send_keys"); len(keys) != 1 {
		t.Errorf("pressed %v, want the answer once", keys)
	}
}

// A question the node knows of from its hook refuses a message, whatever the screen shows: an input box, or a notice
// the message was to close first. One that comes up while the screen is being read refuses it too.
func TestSendRefusedWhileAQuestionWaits(t *testing.T) {
	box := (&question{page: "done"}).screen()
	for _, c := range []struct {
		name, screen string
		late         bool
	}{{"input box", box, false}, {"notice", notice, false}, {"while the screen is read", box, true}} {
		t.Run(c.name, func(t *testing.T) {
			n, h, _ := claudeTerminal(t, proto.StatusIdle)
			h.setScreen(c.screen, c.screen)
			var once sync.Once
			ask := func() { once.Do(func() { n.waitingAsk("Bash", map[string]any{"command": "make deploy"}) }) }
			if c.late {
				h.setBeforeAnswer(func(method string, _ json.RawMessage) {
					if method == "pane.read" {
						ask()
					}
				})
			} else {
				ask()
			}
			more := message("m-1")
			more["dismiss_notice"] = true
			got := n.ask(send, claudeID, more)
			if got.code != "dialog_open" || !strings.Contains(got.data, `"delivered":"none"`) || len(h.got()) != 0 {
				t.Fatalf("answered %+v, the terminal got %v", got, h.got())
			}
		})
	}
}

// Each key of a multi-select answer goes in once, the next only after its effect was seen, and the review page that
// follows is submitted once.
func TestMultiAnswerWaitsOutAHistoryRead(t *testing.T) {
	want := []string{"1", "2", "down", "down", "down", "enter", "1"}
	for from := range len(want) + 1 { // 0: nobody reads history
		t.Run(fmt.Sprintf("from key %d", from), func(t *testing.T) {
			n, h, _ := claudeTerminal(t, proto.StatusBlocked)
			q := &question{}
			p := h.play(q.screen, q.press, from, 1500*time.Millisecond)
			got := n.ask("session.keys", claudeID, n.card(map[string]any{"multi": true, "options": []string{"1", "2"}}))
			if keys := p.pressed(); got != delivered || !slices.Equal(keys, want) || q.checked != [2]bool{true, true} || q.page != "done" {
				t.Fatalf("answered %+v, pressed %v, left %+v", got, keys, *q)
			}
		})
	}
}

// The review page submits the answers: while it was not seen, the answer is not reported as given.
func TestMultiAnswerWithoutItsReviewPageIsUnknown(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusBlocked)
	q := &question{row: 3}
	q.checked[0] = true
	p := h.play(q.screen, q.press, 1, time.Hour)
	got := n.ask("session.keys", claudeID, n.card(map[string]any{"multi": true, "options": []string{"1"}}))
	if keys := p.pressed(); !strings.Contains(got.data, `"delivered":"unknown"`) || !slices.Equal(keys, []string{"enter"}) {
		t.Fatalf("answered %+v, pressed %v", got, keys)
	}
}

// The card of the review page itself: its answer is the last key, though the page still shows on the screen.
func TestReviewCardIsAnsweredWithOneKey(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusBlocked)
	q := &question{page: "review"}
	p := h.play(q.screen, q.press, 1, 1500*time.Millisecond)
	got := n.ask("session.keys", claudeID, n.card(yes))
	if keys := p.pressed(); got != delivered || !slices.Equal(keys, []string{"1"}) {
		t.Fatalf("answered %+v, pressed %v", got, keys)
	}
}

// A second Esc on Claude's empty box opens its rewind: a picker still on the screen after Esc gets no other one.
func TestEffortPickerIsClosedWithOneEsc(t *testing.T) {
	n, h, cwd := claudeTerminal(t, proto.StatusIdle)
	home := filepath.Dir(cwd)
	writeClaudeTranscript(t, home, cwd, claudeID, claudeUserLine(cwd, "earlier"))
	picker, err := os.ReadFile(filepath.Join("..", "..", "testdata", "claude-2.1.325-effort-picker-120.txt"))
	if err != nil {
		t.Fatal(err)
	}
	shown := string(picker)
	p := h.play(func() string { return shown }, func(string) { shown = (&question{page: "done"}).screen() }, 1, 1500*time.Millisecond)
	keys := h.beforeAnswer
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		keys(method, params)
		if method == "agent.prompt" {
			if err := appendClaudeTranscriptE(home, cwd, claudeID, claudeUserLine(cwd, "hi")); err != nil {
				t.Error(err)
			}
		}
	})
	more := message("m-1")
	more["dismiss_notice"] = true
	read(t, n.ask(send, claudeID, more), delivered)
	if got := p.pressed(); !slices.Equal(got, []string{"esc"}) || len(h.typedMethods("agent.prompt")) != 1 {
		t.Fatalf("pressed %v, typed %v", got, h.typedMethods("agent.prompt"))
	}
}

// A non-Claude plain CLI pane still refuses /rename while a script question is waiting, even when the screen shows no
// numbered chooser: plainCLI.paneReady must share the pre-type dialog wait check with Claude.
func TestPlainRenameRefusedWhileAQuestionWaits(t *testing.T) {
	const cursorID = "cursor-w1-p1"
	n := startNodeWith(t, nil, map[string]any{cursorID: map[string]any{"pane": pane}})
	h := n.listenTerminal()
	cwd := filepath.Join(os.Getenv("HOME"), "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen("ready\n", "ready\n")
	h.mu.Lock()
	h.agentKind, h.agentStatus, h.agentID, h.agentCwd = "cursor", proto.StatusIdle, cursorID, cwd
	h.mu.Unlock()
	n.configure()
	n.untilRow("the Cursor session in its pane", cursorID, func(row proto.Session) bool {
		return row.PaneID == pane && row.Agent == "cursor"
	})
	asked, over := make(chan struct{}), make(chan struct{})
	n.mu.Lock()
	n.asked = func(method string) {
		if method == "interaction.create" {
			close(asked)
			<-over
		}
	}
	n.mu.Unlock()
	ctx, cancel := context.WithCancel(n.ctx)
	t.Cleanup(func() { cancel(); close(over) })
	input, _ := json.Marshal(nodeclient.AskRequest{Question: "Approve deploy?", Cwd: cwd})
	go func() {
		_, _ = nodeclient.DialAt(ctx, filepath.Join(filepath.Dir(n.socket), "hook.sock"),
			nodeclient.Request{Kind: "ask", Input: input, Pane: pane, Attempt: nodeclient.NewAttempt()})
	}()
	select {
	case <-asked:
	case <-time.After(patience):
		t.Fatal("the script ask did not reach the manager")
	}
	got := n.ask("session.rename", cursorID, map[string]any{"title": "New name"})
	if got.code != "dialog_open" || !strings.Contains(got.data, `"delivered":"none"`) || len(h.got()) != 0 {
		t.Fatalf("answered %+v, the terminal got %v", got, h.got())
	}
}
