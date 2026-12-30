package sessionops_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A real node's card reply must use the same Core pane once, including when
// the host cannot say whether a write reached the terminal.
func TestHerdrCoreCodexAnswerAsync(t *testing.T) {
	const question = "Which color should the banner be?"
	const composer = "• Done.\n\n› Ask Codex to do anything\n\n  gpt-6 low · project\n"
	expected := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: question, Answer: "Green"}})
	for _, tc := range []struct {
		name, draft, refusal, failure string
		wait                          bool
	}{
		{name: "reply"},
		{name: "wait for receipt", wait: true},
		{name: "draft", draft: "unsent text", refusal: screen.InputDraft},
		{name: "new dialog", refusal: screen.DialogOpen, failure: "blocked"},
		{name: "unknown delivery", failure: "internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.engine = proto.EngineHerdrCore
			n.writeHistory()
			if err := os.WriteFile(filepath.Join(n.codexHome, "session_index.jsonl"), []byte(`{"id":"`+thread+`","thread_name":"Synthetic question"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			paths, err := filepath.Glob(filepath.Join(n.codexHome, "sessions", "*", "*", "*", "*"+thread+".jsonl"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("rollout: %v, %v", paths, err)
			}
			appendEvent := func(event any) {
				t.Helper()
				f, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Error(err)
					return
				}
				defer f.Close()
				if err := json.NewEncoder(f).Encode(event); err != nil {
					t.Error(err)
				}
			}
			now := time.Now().UTC()
			// The async question item and accepted function call form the actual Codex card source.
			appendEvent(map[string]any{"timestamp": now, "type": "response_item", "payload": map[string]any{"type": "function_call", "name": "request_user_input_async", "call_id": "call_a1", "arguments": `{"questions":[{"title":"Which color should the banner be?","options":["Red","Green","Blue"]}]}`}})
			appendEvent(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{"type": "AgentMessage", "id": "call_a1", "content": []any{map[string]any{"type": "Text", "text": question}}, "phase": "final_answer", "delivery": "async", "questions": []any{map[string]any{"title": question, "options": []string{"Red", "Green", "Blue"}}}}}})
			appendEvent(map[string]any{"timestamp": now, "type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": "call_a1", "output": `{"accepted":true}`}})
			term := herdrcore.Terminal{Address: "t1", Argv: []string{"zsh"}, Cwd: n.codexHome, State: "live", Pid: 4241, Cols: 120, Rows: 40, Title: "Synthetic question | .codex", Status: &herdrcore.Status{App: "codex", State: "idle"}, Foreground: &herdrcore.Foreground{Pid: 4242, Name: "codex", Argv: []string{"codex", "resume", thread}, Cwd: n.codexHome}}
			var mu sync.Mutex
			var writes []string
			text := composer
			if tc.draft != "" {
				text = "• Done.\n\n› " + tc.draft + "\n\n  gpt-6 low · project\n"
			}
			listenQuestionCore(t, filepath.Join(filepath.Dir(n.codexHome), "hc.sock"), func(method string, p map[string]any) (any, string) {
				switch method {
				case "terminal.list":
					return map[string]any{"terminals": []herdrcore.Terminal{term}}, ""
				case "terminal.get":
					return term, ""
				case "terminal.read":
					return map[string]any{"text": text, "complete": true, "how": "screen"}, ""
				case "terminal.send", "terminal.keys":
					mu.Lock()
					defer mu.Unlock()
					if method == "terminal.keys" {
						writes = append(writes, method)
						return nil, ""
					}
					if p["terminal"] != "t1" {
						t.Errorf("wrong terminal: %v", p)
					}
					msg, _ := p["text"].(string)
					writes = append(writes, msg)
					if tc.failure != "" {
						return nil, tc.failure
					}
					appendEvent(map[string]any{"timestamp": time.Now().UTC(), "type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": msg}}}}})
				}
				return map[string]any{}, ""
			})
			n.configure()
			n.untilRow("Codex in Core pane", thread, func(row proto.Session) bool { return row.PaneID == "herdr-core:t1" })
			currentCard := func() (proto.Interaction, bool) {
				events := n.events("codex.interactions")
				if len(events) != 0 {
					var p proto.CodexInteractions
					if json.Unmarshal([]byte(events[len(events)-1]), &p) == nil {
						for _, c := range p.Interactions {
							if c.Kind == proto.IxQuestion {
								return c, true
							}
						}
					}
				}
				return proto.Interaction{}, false
			}
			var card proto.Interaction
			n.until("async question card", func() bool {
				var ok bool
				card, ok = currentCard()
				return ok
			})
			got := n.ask("codex.answer", thread, map[string]any{"id": card.ID, "created_at": card.CreatedAt, "wait_until_idle": tc.wait, "resolution": proto.Resolution{Answers: map[string]string{question: "Green"}}})
			if tc.failure == "internal" {
				var data map[string]any
				_ = json.Unmarshal([]byte(got.data), &data)
				if data["delivered"] != "unknown" {
					t.Fatalf("expected uncertain delivery: %+v", got)
				}
			} else if got.code != tc.refusal || (tc.refusal == "" && got.result == "") {
				t.Fatalf("answer: %+v, want refusal %q", got, tc.refusal)
			}
			if tc.failure != "internal" {
				n.until("card receipt state", func() bool {
					current, open := currentCard()
					return tc.refusal == "" && !open || tc.refusal != "" && open && current.ID == card.ID
				})
			}
			mu.Lock()
			defer mu.Unlock()
			var want []string
			if tc.draft == "" {
				want = []string{expected}
			}
			if !slices.Equal(writes, want) {
				t.Fatalf("writes %q, want %q", writes, want)
			}
		})
	}
}

// Regression tests for #50435: an unsent composer draft while Codex is working
// or busy must report the structured "draft" wait reason rather than falling
// into native picker matching and hanging on "native_unavailable", and must
// leave the terminal draft untouched until the user clears it.
func TestHerdrCoreCodexNativeBusyDraftWait(t *testing.T) {
	const question = "Which color should the banner be?"
	const answer = "Green"
	expected := transcript.CodexReplyMessage([]transcript.CodexReply{{QuestionItemID: transcript.QuestionItemID("call_a1", 0), Question: question, Answer: answer}})
	composerWith := func(asyncReady bool, draft string) string {
		box := "Ask Codex to do anything"
		if draft != "" {
			box = draft
		}
		header := "• Working (10s • esc to interrupt)\n"
		if asyncReady {
			header += "• Queued follow-up inputs\n  ? 1 question\n    ⇧← to answer\n"
		}
		return header + "\n› " + box + "\n\n  GPT-6 low · /private/tmp/project\n"
	}
	nativePane := func(selected int) string {
		labels := []string{"Red", "Green", "Blue", "Other"}
		out := "• Queued follow-up inputs\n\n  " + question + "\n\n"
		for i, label := range labels {
			cursor := "  "
			if i == selected {
				cursor = "› "
			}
			out += "  " + cursor + string(rune('1'+i)) + ". " + label + "\n"
		}
		return out + "\n  enter submit   ⌃] skip   ⇧→ main prompt\n"
	}
	for _, tc := range []struct {
		name           string
		rolloutWorking bool
		asyncReady     bool
		draft          string
		toctouBefore   bool // first read empty+AsyncReady, second read (deliverNativeCodexQuestion) shows draft
		toctouAfter    bool // first two reads empty+AsyncReady, read after shift+left shows draft
		recoverAfter   bool // clear draft and verify subsequent delivery succeeds
	}{
		{name: "working rollout with async ready and draft", rolloutWorking: true, asyncReady: true, draft: "unsent local draft", recoverAfter: true},
		{name: "busy without rollout task_started with async ready and draft", rolloutWorking: false, asyncReady: true, draft: "residual draft"},
		{name: "busy without rollout task_started or async ready with draft", rolloutWorking: false, asyncReady: false, draft: "residual draft"},
		{name: "toctou draft appears before shift+left", rolloutWorking: true, asyncReady: true, draft: "typed during preflight", toctouBefore: true},
		{name: "toctou draft appears after shift+left", rolloutWorking: true, asyncReady: true, draft: "typed mid-shift", toctouAfter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.engine = proto.EngineHerdrCore
			n.writeHistory()
			if err := os.WriteFile(filepath.Join(n.codexHome, "session_index.jsonl"), []byte(`{"id":"`+thread+`","thread_name":"Synthetic question"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			paths, err := filepath.Glob(filepath.Join(n.codexHome, "sessions", "*", "*", "*", "*"+thread+".jsonl"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("rollout: %v, %v", paths, err)
			}
			appendEvent := func(event any) {
				t.Helper()
				f, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Error(err)
					return
				}
				defer f.Close()
				if err := json.NewEncoder(f).Encode(event); err != nil {
					t.Error(err)
				}
			}
			now := time.Now().UTC()
			appendEvent(map[string]any{"timestamp": now, "type": "response_item", "payload": map[string]any{"type": "function_call", "name": "request_user_input_async", "call_id": "call_a1", "arguments": `{"questions":[{"title":"Which color should the banner be?","options":["Red","Green","Blue"]}]}`}})
			appendEvent(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{"type": "AgentMessage", "id": "call_a1", "content": []any{map[string]any{"type": "Text", "text": question}}, "phase": "final_answer", "delivery": "async", "questions": []any{map[string]any{"title": question, "options": []string{"Red", "Green", "Blue"}}}}}})
			appendEvent(map[string]any{"timestamp": now, "type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": "call_a1", "output": `{"accepted":true}`}})
			if tc.rolloutWorking {
				appendEvent(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "busy"}})
			}
			term := herdrcore.Terminal{Address: "t1", Argv: []string{"zsh"}, Cwd: n.codexHome, State: "live", Pid: 4241, Cols: 120, Rows: 40, Title: "Synthetic question | .codex", Status: &herdrcore.Status{App: "codex", State: "working"}, Foreground: &herdrcore.Foreground{Pid: 4242, Name: "codex", Argv: []string{"codex", "resume", thread}, Cwd: n.codexHome}}

			var mu sync.Mutex
			var keysSent []string
			var textsSent []string
			answerStarted := false
			reads := 0
			selected := 0
			screenText := composerWith(tc.asyncReady, tc.draft)
			if tc.toctouBefore || tc.toctouAfter {
				screenText = composerWith(true, "")
			}
			listenQuestionCore(t, filepath.Join(filepath.Dir(n.codexHome), "hc.sock"), func(method string, p map[string]any) (any, string) {
				mu.Lock()
				defer mu.Unlock()
				switch method {
				case "terminal.list":
					return map[string]any{"terminals": []herdrcore.Terminal{term}}, ""
				case "terminal.get":
					return term, ""
				case "terminal.read":
					if answerStarted {
						reads++
						if tc.toctouBefore && reads >= 2 {
							return map[string]any{"text": composerWith(true, tc.draft), "complete": true, "how": "screen"}, ""
						}
					}
					return map[string]any{"text": screenText, "complete": true, "how": "screen"}, ""
				case "terminal.keys":
					rawKeys, _ := p["keys"].([]any)
					for _, k := range rawKeys {
						ks, _ := k.(string)
						keysSent = append(keysSent, ks)
						switch ks {
						case "shift+left":
							if tc.toctouAfter {
								screenText = composerWith(true, tc.draft)
							} else {
								screenText = nativePane(selected)
							}
						case "down":
							selected++
							screenText = nativePane(selected)
						case "enter":
							screenText = composerWith(true, "")
							appendEvent(map[string]any{"timestamp": time.Now().UTC(), "type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": expected}}}}})
						}
					}
					return nil, ""
				case "terminal.send":
					msg, _ := p["text"].(string)
					textsSent = append(textsSent, msg)
					return nil, ""
				}
				return map[string]any{}, ""
			})
			n.configure()
			n.untilRow("Codex in Core pane", thread, func(row proto.Session) bool { return row.PaneID == "herdr-core:t1" })
			var card proto.Interaction
			n.until("async question card", func() bool {
				events := n.events("codex.interactions")
				if len(events) == 0 {
					return false
				}
				var p proto.CodexInteractions
				if json.Unmarshal([]byte(events[len(events)-1]), &p) != nil {
					return false
				}
				for _, c := range p.Interactions {
					if c.Kind == proto.IxQuestion {
						card = c
						return true
					}
				}
				return false
			})

			mu.Lock()
			answerStarted = true
			mu.Unlock()
			got := n.ask("codex.answer", thread, map[string]any{
				"id":                    card.ID,
				"created_at":            card.CreatedAt,
				"wait_until_idle":       true,
				"allow_native_question": true,
				"resolution":            proto.Resolution{Answers: map[string]string{question: answer}},
			})
			var data map[string]any
			_ = json.Unmarshal([]byte(got.data), &data)
			if got.code != proto.CodexAnswerBusy || data["reason"] != "draft" || data["delivered"] != "none" {
				t.Fatalf("got code=%q data=%s msg=%q, want code=%q reason=draft delivered=none", got.code, got.data, got.message, proto.CodexAnswerBusy)
			}
			if wantMsg := codexask.DraftMessage(tc.draft); got.message != wantMsg {
				t.Fatalf("message = %q, want %q", got.message, wantMsg)
			}
			mu.Lock()
			gotKeys := slices.Clone(keysSent)
			gotTexts := slices.Clone(textsSent)
			mu.Unlock()
			var wantKeys []string
			if tc.toctouAfter {
				wantKeys = []string{"shift+left"}
			}
			if !slices.Equal(gotKeys, wantKeys) || len(gotTexts) != 0 {
				t.Fatalf("terminal input during draft wait: keys=%v (want %v), texts=%v", gotKeys, wantKeys, gotTexts)
			}

			if tc.recoverAfter {
				// Clearing the draft on the computer unblocks the next queued retry.
				mu.Lock()
				screenText = composerWith(true, "")
				keysSent, textsSent = nil, nil
				mu.Unlock()
				retry := n.ask("codex.answer", thread, map[string]any{
					"id":                    card.ID,
					"created_at":            card.CreatedAt,
					"wait_until_idle":       true,
					"allow_native_question": true,
					"resolution":            proto.Resolution{Answers: map[string]string{question: answer}},
				})
				if retry.code != "" || retry.result == "" {
					t.Fatalf("retry after clearing draft failed: %+v", retry)
				}
				mu.Lock()
				gotKeys = slices.Clone(keysSent)
				mu.Unlock()
				if !slices.Equal(gotKeys, []string{"shift+left", "down", "enter"}) {
					t.Fatalf("recovery keys = %v, want [shift+left down enter]", gotKeys)
				}
			}
		})
	}
}

// listenQuestionCore is a private synthetic JSON-RPC socket, not a real terminal.
func listenQuestionCore(t *testing.T, path string, answer func(string, map[string]any) (any, string)) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HC_SOCKET", path)
	var mu sync.Mutex
	active := map[net.Conn]bool{}
	var wg sync.WaitGroup
	acceptDone := make(chan struct{})
	t.Cleanup(func() {
		_ = ln.Close()
		<-acceptDone
		mu.Lock()
		for c := range active {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	go func() {
		defer close(acceptDone)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			active[c] = true
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = c.Close(); mu.Lock(); delete(active, c); mu.Unlock() }()
				r := bufio.NewScanner(c)
				for r.Scan() {
					var req struct {
						ID     json.RawMessage `json:"id"`
						Method string          `json:"method"`
						Params map[string]any  `json:"params"`
					}
					if json.Unmarshal(r.Bytes(), &req) != nil {
						return
					}
					result, kind := answer(req.Method, req.Params)
					out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
					if kind != "" {
						out["error"] = map[string]any{"code": -32000, "message": kind, "data": map[string]any{"kind": kind}}
					} else {
						out["result"] = result
					}
					if json.NewEncoder(c).Encode(out) != nil {
						return
					}
				}
			}()
		}
	}()
}
