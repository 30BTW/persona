package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// TestHerdrCoreCodexForceCloseDraftAndQuestionDeadlock exercises #47087 on a real node with a HerdrCore Codex terminal:
//   - Residual composer draft blocks codex.answer with input_draft.
//   - session.close(force=true, interaction_id=cxq_...) on a resting Codex with a draft closes safely using only
//     Ctrl+C and terminal.kill (never Enter or text input).
//   - A stale unlisted (>24h) cxq_ interaction_id still closes safely when the composer holds a draft.
//   - An empty composer (no draft), a draft with no cxq_ reference, or a working Codex (host working or open rollout
//     turn) all refuse with agent_busy and touch nothing.
func TestHerdrCoreCodexForceCloseDraftAndQuestionDeadlock(t *testing.T) {
	const (
		question      = "Which color should the banner be?"
		emptyComposer = "• Done.\n\n› Ask Codex to do anything\n\n  gpt-6 low · project\n"
		draftComposer = "• Done.\n\n› unsent residual draft\n\n  gpt-6 low · project\n"
	)

	for _, tc := range []struct {
		name           string
		hostState      string // herdr-core status: idle / working
		rolloutOpenQ   bool   // append open request_user_input_async to rollout
		rolloutWorking bool   // append task_started without task_complete
		screenText     string
		closeParams    func(cardID string) map[string]any
		wantRefusal    string
		checkAnswer    bool
	}{
		{
			name:         "draft_plus_live_cxq_closes_without_enter",
			hostState:    "idle",
			rolloutOpenQ: true,
			screenText:   draftComposer,
			closeParams:  func(cardID string) map[string]any { return map[string]any{"force": true, "interaction_id": cardID} },
			checkAnswer:  true,
		},
		{
			name:         "draft_plus_stale_unlisted_cxq_id_closes_without_enter",
			hostState:    "idle",
			rolloutOpenQ: false,
			screenText:   draftComposer,
			closeParams: func(string) map[string]any {
				return map[string]any{"force": true, "interaction_id": "cxq_stale_restored_card"}
			},
		},
		{
			name:         "empty_composer_with_live_cxq_refuses",
			hostState:    "idle",
			rolloutOpenQ: true,
			screenText:   emptyComposer,
			closeParams:  func(cardID string) map[string]any { return map[string]any{"force": true, "interaction_id": cardID} },
			wantRefusal:  "agent_busy",
		},
		{
			name:         "draft_without_any_cxq_ref_refuses",
			hostState:    "idle",
			rolloutOpenQ: false,
			screenText:   draftComposer,
			closeParams:  func(string) map[string]any { return map[string]any{"force": true} },
			wantRefusal:  "agent_busy",
		},
		{
			name:         "working_host_codex_with_draft_and_cxq_refuses",
			hostState:    "working",
			rolloutOpenQ: true,
			screenText:   draftComposer,
			closeParams:  func(cardID string) map[string]any { return map[string]any{"force": true, "interaction_id": cardID} },
			wantRefusal:  "agent_busy",
		},
		{
			name:           "open_rollout_turn_with_draft_and_cxq_refuses",
			hostState:      "idle",
			rolloutOpenQ:   true,
			rolloutWorking: true,
			screenText:     draftComposer,
			closeParams:    func(cardID string) map[string]any { return map[string]any{"force": true, "interaction_id": cardID} },
			wantRefusal:    "agent_busy",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.engine = proto.EngineHerdrCore
			n.writeHistory()
			if err := os.WriteFile(filepath.Join(n.codexHome, "session_index.jsonl"), []byte(`{"id":"`+thread+`","thread_name":"Deadlock repro"}`+"\n"), 0o600); err != nil {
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
					t.Fatal(err)
				}
				defer f.Close()
				if err := json.NewEncoder(f).Encode(event); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC()
			if tc.rolloutWorking {
				appendEvent(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": "turn_open"}})
			}
			if tc.rolloutOpenQ {
				appendEvent(map[string]any{"timestamp": now, "type": "response_item", "payload": map[string]any{"type": "function_call", "name": "request_user_input_async", "call_id": "call_a1", "arguments": `{"questions":[{"title":"` + question + `","options":["Red","Green"]}]}`}})
				appendEvent(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{"type": "AgentMessage", "id": "call_a1", "content": []any{map[string]any{"type": "Text", "text": question}}, "phase": "final_answer", "delivery": "async", "questions": []any{map[string]any{"title": question, "options": []string{"Red", "Green"}}}}}})
				appendEvent(map[string]any{"timestamp": now, "type": "response_item", "payload": map[string]any{"type": "function_call_output", "call_id": "call_a1", "output": `{"accepted":true}`}})
			}

			var mu sync.Mutex
			term := herdrcore.Terminal{
				Address: "t1", Argv: []string{"zsh"}, Cwd: n.codexHome, State: "live", Pid: 4241, Cols: 120, Rows: 40,
				Title: "Deadlock repro | .codex", Status: &herdrcore.Status{App: "codex", State: tc.hostState},
				Foreground: &herdrcore.Foreground{Pid: 4242, Name: "codex", Argv: []string{"codex", "resume", thread}, Cwd: n.codexHome},
			}
			var actions []string
			killed := false
			listenQuestionCore(t, filepath.Join(filepath.Dir(n.codexHome), "hc.sock"), func(method string, p map[string]any) (any, string) {
				mu.Lock()
				defer mu.Unlock()
				switch method {
				case "terminal.list":
					if killed {
						return map[string]any{"terminals": []herdrcore.Terminal{}}, ""
					}
					return map[string]any{"terminals": []herdrcore.Terminal{term}}, ""
				case "terminal.get":
					if killed {
						return nil, "not_found"
					}
					return term, ""
				case "terminal.read":
					return map[string]any{"text": tc.screenText, "complete": true, "how": "screen"}, ""
				case "terminal.send":
					actions = append(actions, "send:"+anyString(p["text"]))
					return map[string]any{}, ""
				case "terminal.keys":
					rawKeys, _ := json.Marshal(p["keys"])
					actions = append(actions, "keys:"+string(rawKeys))
					return map[string]any{}, ""
				case "terminal.kill":
					actions = append(actions, "kill")
					killed = true
					closed := term
					closed.State = "exited"
					return closed, ""
				}
				return map[string]any{}, ""
			})
			n.configure()
			n.untilRow("Codex in Core pane", thread, func(row proto.Session) bool { return row.PaneID == "herdr-core:t1" })

			var card proto.Interaction
			if tc.rolloutOpenQ {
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
			}

			if tc.checkAnswer {
				ans := n.ask("codex.answer", thread, map[string]any{
					"id": card.ID, "created_at": card.CreatedAt, "wait_until_idle": true,
					"resolution": proto.Resolution{Answers: map[string]string{question: "Green"}},
				})
				if ans.code != screen.InputDraft {
					t.Fatalf("codex.answer with draft = %+v, want %s", ans, screen.InputDraft)
				}
			}

			got := n.ask("session.close", thread, tc.closeParams(card.ID))
			mu.Lock()
			gotActions := append([]string(nil), actions...)
			mu.Unlock()

			if tc.wantRefusal != "" {
				if got.code != tc.wantRefusal {
					t.Fatalf("session.close(force=true) = %+v, want refusal %q", got, tc.wantRefusal)
				}
				if len(gotActions) != 0 {
					t.Fatalf("refused force close touched terminal: %v", gotActions)
				}
				return
			}
			if got.code != "" || got.result == "" {
				t.Fatalf("session.close(force=true) failed: %+v", got)
			}
			wantActions := []string{`keys:["ctrl+c"]`, `keys:["ctrl+c"]`, "kill"}
			if !slices.Equal(gotActions, wantActions) {
				t.Fatalf("force close actions = %v, want %v", gotActions, wantActions)
			}
			for _, act := range gotActions {
				if strings.Contains(strings.ToLower(act), "enter") || strings.HasPrefix(act, "send:") {
					t.Fatalf("force close pressed Enter or typed text: %v", gotActions)
				}
			}
		})
	}
}

func anyString(v any) string {
	s, _ := v.(string)
	return s
}
