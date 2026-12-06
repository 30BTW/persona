//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPromptWorkerSlim(t *testing.T) {
	const repeated = "Explain the regression."
	const distinct = "Include the test result."
	for _, locale := range []struct {
		id, reply, filePointer, fileRequest string
	}{
		{"en", "Reply in English.", "file: <absolute path>", "Export the results as a CSV."},
		{"zh-Hans", "请用简体中文回复。", "file: <绝对路径>", "导出结果为 CSV 文件。"},
		{"ja", "日本語で回答してください。", "file: <絶対パス>", "結果を CSV ファイルで提出してください。"},
	} {
		for _, mode := range []struct {
			name     string
			readonly bool
		}{{"readonly", true}, {"writable", false}} {
			t.Run(locale.id+"/"+mode.name, func(t *testing.T) {
				render := func(slim *bool, fileRequest string) string {
					t.Helper()
					s, f, _ := taskHandoffTestFixture(t, "codex")
					f.hello.Locale = locale.id
					if slim != nil {
						setSettings(t, s, func(v *Settings) { v.PromptWorkerSlim = slim })
					}
					task := PlanTask{Title: "Inspect", Machine: "box", Cwd: "/code/app", Role: "worker", UserRequested: true,
						Readonly: mode.readonly, Prompt: "Investigate the example.\n\n1. " + repeated,
						DoneWhen: []string{repeated, distinct}}
					if !mode.readonly {
						task.Permission = "bypassPermissions"
					}
					if fileRequest != "" {
						task.DoneWhen = append(task.DoneWhen, fileRequest)
					}
					input := struct {
						PlanTask
						WorkMode string `json:"work_mode,omitempty"`
					}{PlanTask: task}
					if task.Readonly {
						input.WorkMode = "research"
					}
					args, err := json.Marshal(map[string]any{"tasks": []any{input}})
					if err != nil {
						t.Fatal(err)
					}
					return taskHandoffTestCall(t, s, f, "task_plan", args)
				}
				language := answerLanguage(locale.id)
				legacy := render(nil, "")
				off := false
				if disabled := render(&off, ""); disabled != legacy {
					t.Fatalf("explicit false differs from the default:\ndefault: %s\nfalse: %s", legacy, disabled)
				}
				assertScopedHandoff(t, legacy)
				fullFileGuide := strings.TrimSpace(prompts.RenderTaskFiles(language))
				if !strings.Contains(legacy, fullFileGuide) || strings.Count(legacy, repeated) != 1 || !strings.Contains(legacy, distinct) {
					t.Fatal("legacy prompt lost its file guide or misrendered the acceptance criteria")
				}
				if strings.Contains(legacy, "delivery_pr") == mode.readonly {
					t.Errorf("legacy %s prompt has incorrect PR delivery guidance", mode.name)
				}
				if mode.readonly {
					assertTerminalOwnTools(t, legacy)
					golden(t, "prompt_worker_legacy.readonly."+locale.id, legacy)
				}

				on := true
				slim := render(&on, "")
				t.Logf("rendered prompt bytes: disabled=%d enabled=%d", len(legacy), len(slim))
				if len(slim)*2 > len(legacy) {
					t.Fatal("expected the slim prompt to be at most half the size of the legacy prompt")
				}
				for _, forbidden := range []string{"hub.json", "/api/v1", fullFileGuide} {
					if strings.Contains(slim, forbidden) {
						t.Errorf("slim prompt contains %q", forbidden)
					}
				}
				for _, required := range []string{locale.reply, locale.filePointer, "report_to_supervisor", "todo_decisions", "wait_state", "/opt/task tools/persona-node", distinct} {
					if !strings.Contains(slim, required) {
						t.Errorf("slim prompt lacks %q", required)
					}
				}
				for _, writable := range []string{"task_spawn", "delivery_pr"} {
					if strings.Contains(slim, writable) == mode.readonly {
						t.Errorf("slim %s prompt has incorrect %s guidance", mode.name, writable)
					}
				}
				if mode.readonly {
					constraint := prompts.RenderReadonlyTaskConstraint(language)
					if !strings.Contains(legacy, constraint) || !strings.Contains(slim, constraint) {
						t.Error("read-only prompt lost the read-only constraint")
					}
				}
				if strings.Count(slim, repeated) != 1 {
					t.Error("slim prompt duplicated or removed the original criterion")
				}
				golden(t, "prompt_worker_slim."+mode.name+"."+locale.id, slim)

				if !mode.readonly {
					file := render(&on, locale.fileRequest)
					if !strings.Contains(file, fullFileGuide) {
						t.Error("explicit file delivery lost the full file guide")
					}
				}
			})
		}
	}
}

func TestPromptWorkerSlimSettings(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			f.hello.Locale = string(lang)
			store := &memStore{}
			s := newServiceOn(t, f, store)
			tool := func(args string) proto.ToolResult {
				return s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
			}
			check := func(want bool) {
				t.Helper()
				response, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", s.managerIdentity(), "full", "")
				if response.Code != http.StatusOK || view.PromptWorkerSlim != want {
					t.Fatalf("profile: status=%d prompt_worker_slim=%t, want %t", response.Code, view.PromptWorkerSlim, want)
				}
				out := tool(`{"action":"get","key":"assistant.prompt_worker_slim"}`)
				if out.IsError || out.Content[0].Text != map[bool]string{false: "false", true: "true"}[want] {
					t.Fatalf("read setting: %+v", out)
				}
			}
			check(false)
			if out := tool(`{"action":"set","key":"assistant.prompt_worker_slim","value":null}`); !out.IsError {
				t.Fatal("accepted null for a boolean setting")
			}
			for _, allow := range []bool{false, true} {
				done := make(chan proto.ToolResult, 1)
				go func() {
					done <- tool(`{"action":"set","key":"assistant.prompt_worker_slim","value":true}`)
				}()
				card, ok := awaitCard(s)
				if !ok {
					t.Fatal("missing settings approval")
				}
				title := i18n.T(lang, "assistant-settings_tool.title_prompt_worker_slim")
				change := i18n.T(lang, "assistant-settings_tool.change_prompt_worker_slim", i18n.Args{
					"before": i18n.T(lang, "assistant-settings_tool.off"), "after": i18n.T(lang, "assistant-settings_tool.on"),
				})
				if !strings.Contains(card.Summary, title) || cardChange(card.Summary) != change {
					t.Fatalf("unexpected approval summary: %q", card.Summary)
				}
				check(false)
				answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
				if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
					t.Fatal(err)
				}
				select {
				case out := <-done:
					if out.IsError {
						t.Fatalf("settings tool failed: %+v", out)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("settings tool did not return after the approval was answered")
				}
				check(allow)
			}
			if reloaded := newServiceOn(t, f, store); !reloaded.promptWorkerSlimOn(ctx) {
				t.Fatal("approved setting was not persisted")
			}
			response, view := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"prompt_worker_slim":false}`)
			if response.Code != http.StatusOK || view.PromptWorkerSlim {
				t.Fatalf("could not disable the setting through the profile: %d %s", response.Code, response.Body)
			}
			check(false)
		})
	}
}

func TestPromptWorkerSlimAgentStart(t *testing.T) {
	for _, mode := range []string{"readonly", "full"} {
		t.Run(mode, func(t *testing.T) {
			render := func(on bool) string {
				t.Helper()
				s, f, _ := taskHandoffTestFixture(t, "codex")
				f.hello.Locale = "en"
				setSettings(t, s, func(v *Settings) { v.PromptWorkerSlim = &on })
				args, _ := json.Marshal(map[string]string{
					"machine": "box", "cwd": "/code/app", "prompt": "Inspect the example.", "capability": mode,
				})
				return taskHandoffTestCall(t, s, f, "agent_start", args)
			}
			legacy := render(false)
			assertScopedHandoff(t, legacy)
			assertTerminalOwnTools(t, legacy)
			if strings.Contains(legacy, "delivery_pr") != (mode == "full") {
				t.Errorf("legacy agent_start capability %s has incorrect PR delivery guidance", mode)
			}
			got := render(true)
			if strings.Contains(got, "hub.json") || strings.Contains(got, "/api/v1") || !strings.Contains(got, "report_to_supervisor") {
				t.Fatalf("agent_start did not use scoped reporting: %s", got)
			}
			for _, instruction := range []string{"task_spawn", "delivery_pr"} {
				if strings.Contains(got, instruction) != (mode == "full") {
					t.Errorf("agent_start capability %s has incorrect %s guidance", mode, instruction)
				}
			}
		})
	}
}
