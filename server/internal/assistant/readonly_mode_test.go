//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReadonlyModeTaskPlan(t *testing.T) {
	for _, mode := range []string{"", permissions.ReadonlySandbox, permissions.ReadonlyPrompt, "unknown"} {
		for _, launcher := range []proto.Launcher{
			{Name: "task-runtime", Agent: "codex"},
			{Name: "task-runtime", Agent: "claude"},
			{Name: "task-runtime", Agent: "paseo", Source: "paseo", AutoAccept: true},
		} {
			for _, permission := range []string{"", "plan", "bypassPermissions"} {
				t.Run(mode+"/"+launcher.Agent+"/"+permission, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						s, f := readonlyTaskService(t)
						f.launcherList = []proto.Launcher{launcher}
						setSettings(t, s, func(v *Settings) {
							v.Permissions = savedtest.With(v.Permissions, "readonly_mode", mode, "default_permission_mode", "plan")
						})
						task := readonlyTestTask(permission)
						task.Launcher = launcher.Name
						if _, err := s.toolTaskPlan(context.Background(), "readonly-chat", readonlyTaskArgs(t, task)); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
						want, wantEnforcement := "plan", mode != permissions.ReadonlyPrompt || launcher.Agent == "paseo"
						if launcher.Agent == "claude" || launcher.AutoAccept {
							want = "bypassPermissions"
						} else if mode == permissions.ReadonlyPrompt {
							want = "default"
						}
						p := readonlyFeedPlan(t, s, "readonly-chat")
						if p.State != planStarted || !p.Tasks[0].Readonly || p.Tasks[0].Permission != want || p.Tasks[0].Resolved == nil ||
							p.Tasks[0].Resolved.EnforcesReadonly() != wantEnforcement || len(f.starts) != 1 || f.starts[0]["permission_mode"] != want {
							t.Fatalf("plan=%+v starts=%v, want mode %s and hard enforcement %t", p.Tasks, f.starts, want, wantEnforcement)
						}
						if flag, sent := f.starts[0]["enforce_readonly"]; sent != wantEnforcement || (sent && flag != true) {
							t.Fatalf("enforce_readonly = %v (present: %t), want enforcement %t", flag, sent, wantEnforcement)
						}
						prompt, _ := f.starts[0]["prompt"].(string)
						if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
							t.Fatalf("missing or repeated read-only instruction: %q", prompt)
						}
					})
				})
			}
		}
	}
}

func TestReadonlyModeKeepsUnsupportedLaunchersRefused(t *testing.T) {
	for _, mode := range []string{permissions.ReadonlySandbox, permissions.ReadonlyPrompt} {
		for _, launcher := range []string{"pi", "agy"} {
			t.Run(mode+"/"+launcher, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := readonlyTaskService(t)
					f.launcherList = readonlyEngineLaunchers()
					setSettings(t, s, func(v *Settings) { v.Permissions = savedtest.With(v.Permissions, "readonly_mode", mode) })
					task := readonlyTestTask("")
					task.Launcher = launcher
					ctx := context.Background()
					_, err := s.toolTaskPlan(ctx, "readonly-chat", readonlyTaskArgs(t, task))
					var refusal *rpc.Error
					if !errors.As(err, &refusal) || refusal.Code != "readonly_unsupported" {
						t.Fatalf("mode %s, launcher %s: got %v, want readonly_unsupported", mode, launcher, err)
					}
					synctest.Wait()
					if _, plans, err := s.feed(ctx, "readonly-chat", time.Time{}); err != nil || len(plans) != 0 {
						t.Fatalf("refused task was saved: %v, error = %v", plans, err)
					}
					f.mu.Lock()
					defer f.mu.Unlock()
					if len(f.starts) != 0 {
						t.Fatalf("refused task started: %v", f.starts)
					}
				})
			})
		}
	}
}

func TestReadonlyModeStartAndRetryRecheckSetting(t *testing.T) {
	for _, mode := range []string{permissions.ReadonlyPrompt, permissions.ReadonlySandbox} {
		for _, retry := range []bool{false, true} {
			t.Run(mode+"/"+map[bool]string{false: "start", true: "retry"}[retry], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := readonlyTaskService(t)
					f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
					ctx := context.Background()
					savedMode, want := "plan", "default"
					if mode == permissions.ReadonlySandbox {
						savedMode, want = "default", "plan"
					}
					task := readonlyTestTask(savedMode)
					task.Launcher = "codex"
					p := &TaskPlan{ID: "plan_readonly_mode", Conversation: "readonly-chat", State: planOpen, Tasks: []PlanTask{task}}
					if retry {
						todo, err := s.createTodo(ctx, task.Title, task.Prompt, p.Conversation, p.ID)
						if err != nil {
							t.Fatal(err)
						}
						if err := s.failTodo(ctx, todo.ID, "Start failed"); err != nil {
							t.Fatal(err)
						}
						p.State, p.Tasks[0].TodoID = planStarted, todo.ID
					}
					if err := s.savePlan(ctx, p); err != nil {
						t.Fatal(err)
					}
					setSettings(t, s, func(v *Settings) { v.Permissions = savedtest.With(v.Permissions, "readonly_mode", mode) })
					if retry {
						if _, err := s.retryTask(ctx, p.Tasks[0].TodoID); err != nil {
							t.Fatal(err)
						}
					} else if _, err := s.startPlan(ctx, p.ID, nil, false); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if len(f.starts) != 1 || f.starts[0]["permission_mode"] != want ||
						(f.starts[0]["enforce_readonly"] == true) != (mode == permissions.ReadonlySandbox) {
						t.Fatalf("starts=%v, want mode %s and hard enforcement %t", f.starts, want, mode == permissions.ReadonlySandbox)
					}
					prompt, _ := f.starts[0]["prompt"].(string)
					if strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("")) != 1 {
						t.Fatalf("retry lost the instruction: %q", prompt)
					}
				})
			})
		}
	}
}

func TestReadonlyModeLeavesExplicitPlanAndSpawnPermissionsAlone(t *testing.T) {
	for _, spawned := range []bool{false, true} {
		s, f := readonlyTaskService(t)
		f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
		setSettings(t, s, func(v *Settings) {
			v.Permissions = savedtest.With(v.Permissions, "readonly_mode", permissions.ReadonlyPrompt)
		})
		task := readonlyTestTask("plan")
		task.Readonly, task.preservePermission, task.Launcher = spawned, spawned, "codex"
		if _, _, err := s.startTaskAgent(context.Background(), &task, false); err != nil {
			t.Fatal(err)
		}
		if len(f.starts) != 1 || f.starts[0]["permission_mode"] != "plan" {
			t.Fatalf("spawned=%v: ordinary plan permissions changed: %v", spawned, f.starts)
		}
	}
}
