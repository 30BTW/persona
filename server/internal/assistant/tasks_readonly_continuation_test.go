//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A read-only continuation keeps the predecessor's permission ceiling. A predecessor already using
// bypassPermissions may keep it on another allow-all provider when no explicit permission is named;
// a plan predecessor never gains a broader mode, even in prompt mode when an explicit permission is
// normalized away. The target's ordinary read-only policy still applies when it cannot run bypassPermissions.
func TestReadonlyContinuationPermissionCeiling(t *testing.T) {
	for _, tc := range []struct {
		name               string
		source             string
		sourceAgent        string
		sourcePermission   string
		target             string
		readonlyMode       string
		permission         string
		explicitPermission bool
		wantPermission     string
	}{
		{
			name: "claude_to_agy_preserves_bypass", source: "claude", sourceAgent: "claude",
			sourcePermission: "bypassPermissions", target: "agy", wantPermission: "bypassPermissions",
		},
		{
			name: "agy_to_claude_preserves_bypass", source: "agy", sourceAgent: "agy",
			sourcePermission: "bypassPermissions", target: "claude", wantPermission: "bypassPermissions",
		},
		{
			name: "plan_predecessor_does_not_escalate", source: "codex", sourceAgent: "codex",
			sourcePermission: "plan", target: "agy", wantPermission: "plan",
		},
		{
			name: "bypass_predecessor_on_codex_keeps_plan", source: "claude", sourceAgent: "claude",
			sourcePermission: "bypassPermissions", target: "codex", wantPermission: "plan",
		},
		{
			name: "bypass_predecessor_on_agy_prompt_mode", source: "claude", sourceAgent: "claude",
			sourcePermission: "bypassPermissions", target: "agy", readonlyMode: readonlyPrompt, wantPermission: "bypassPermissions",
		},
		{
			name: "plan_predecessor_on_agy_prompt_mode", source: "codex", sourceAgent: "codex",
			sourcePermission: "plan", target: "agy", readonlyMode: readonlyPrompt, wantPermission: "plan",
		},
		{
			name: "plan_predecessor_with_explicit_plan_in_prompt_mode", source: "codex", sourceAgent: "codex",
			sourcePermission: "plan", target: "agy", readonlyMode: readonlyPrompt,
			permission: "plan", explicitPermission: true, wantPermission: "plan",
		},
		{
			name: "plan_predecessor_with_explicit_default_in_prompt_mode", source: "codex", sourceAgent: "codex",
			sourcePermission: "plan", target: "agy", readonlyMode: readonlyPrompt,
			permission: "default", explicitPermission: true, wantPermission: "plan",
		},
		{
			name: "plan_predecessor_with_explicit_bypass_in_prompt_mode", source: "codex", sourceAgent: "codex",
			sourcePermission: "plan", target: "agy", readonlyMode: readonlyPrompt,
			permission: "bypassPermissions", explicitPermission: true, wantPermission: "plan",
		},
		{
			name: "plan_predecessor_claude_to_codex_with_explicit_default_in_prompt_mode", source: "claude", sourceAgent: "claude",
			sourcePermission: "plan", target: "codex", readonlyMode: readonlyPrompt,
			permission: "default", explicitPermission: true, wantPermission: "plan",
		},
		{
			name: "default_predecessor_does_not_escalate", source: "claude", sourceAgent: "claude",
			sourcePermission: "default", target: "agy", wantPermission: "plan",
		},
		{
			name: "default_predecessor_prompt_mode_does_not_escalate", source: "claude", sourceAgent: "claude",
			sourcePermission: "default", target: "agy", readonlyMode: readonlyPrompt, wantPermission: "default",
		},
		{
			name: "accept_edits_predecessor_does_not_escalate", source: "claude", sourceAgent: "claude",
			sourcePermission: "acceptEdits", target: "agy", wantPermission: "plan",
		},
		{
			name: "accept_edits_predecessor_prompt_mode_does_not_escalate", source: "claude", sourceAgent: "claude",
			sourcePermission: "acceptEdits", target: "agy", readonlyMode: readonlyPrompt, wantPermission: "default",
		},
		{
			name: "explicit_plan_is_not_replaced", source: "claude", sourceAgent: "claude",
			sourcePermission: "bypassPermissions", target: "agy", permission: "plan", explicitPermission: true, wantPermission: "plan",
		},
		{
			name: "explicit_default_in_prompt_mode_is_not_replaced", source: "claude", sourceAgent: "claude",
			sourcePermission: "bypassPermissions", target: "agy", readonlyMode: readonlyPrompt,
			permission: "default", explicitPermission: true, wantPermission: "default",
		},
		{
			name: "bypass_predecessor_on_codex_prompt_mode", source: "claude", sourceAgent: "claude",
			sourcePermission: "bypassPermissions", target: "codex", readonlyMode: readonlyPrompt, wantPermission: "default",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, todo, _ := setupHandoffFixture(t, nil, tc.source, tc.sourceAgent, tc.sourcePermission, proto.Session{
				SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
			})
			e.s.mainPlansWait = false
			e.f.launcherList = append(e.f.launcherList, proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy})
			if tc.readonlyMode != "" {
				setSettings(t, e.s, func(v *Settings) { v.ReadonlyMode = tc.readonlyMode })
			}
			continued := map[string]any{
				"title": "Continue read-only inspection", "prompt": "Inspect the remaining paths without editing.",
				"machine": "box", "cwd": "/code/app", "launcher": tc.target,
				"continues": todo.ID, "continues_why": "Switch provider while retaining read-only scope",
				"user_requested": true, "role": "worker", "readonly": true,
			}
			if tc.explicitPermission {
				continued["permission"] = tc.permission
			}
			raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{continued}})
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.s.toolTaskPlan(context.Background(), "m1", raw)
			if err != nil {
				t.Fatalf("toolTaskPlan: %v", err)
			}
			planID := planIDRe.FindString(res)
			if planID == "" {
				t.Fatalf("no plan id in response: %s", res)
			}
			waitFor(t, "read-only replacement linked", func() bool {
				return len(todoNow(e.s, todo.ID).Agents) == 2 && e.s.taskStarting.Load() == 0
			})
			plan, err := e.s.loadPlan(context.Background(), planID)
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.Tasks[0]; !got.Readonly || got.Permission != tc.wantPermission || got.Error != "" || got.HandoffID == "" {
				t.Fatalf("continued task: readonly=%v permission=%q error=%q handoff=%q; want readonly permission %q with a handoff",
					got.Readonly, got.Permission, got.Error, got.HandoffID, tc.wantPermission)
			}
			e.f.mu.Lock()
			starts := append([]map[string]any(nil), e.f.starts...)
			e.f.mu.Unlock()
			if len(starts) != 1 || starts[0]["launcher"] != tc.target || starts[0]["permission_mode"] != tc.wantPermission {
				t.Fatalf("continued start = %v, want launcher=%q permission_mode=%q", starts, tc.target, tc.wantPermission)
			}
			sentPrompt, _ := starts[0]["prompt"].(string)
			roConstraint := prompts.RenderReadonlyTaskConstraint(answerLanguage(e.s.hello(context.Background()).Locale))
			if !strings.Contains(sentPrompt, roConstraint) {
				t.Fatalf("continued start missing read-only prompt constraint:\n%s", sentPrompt)
			}
		})
	}

	t.Run("writable_explicit_escalation_above_predecessor_is_refused", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			source           string
			sourceAgent      string
			sourcePermission string
			target           string
			readonlyMode     string
			permission       string
		}{
			{
				name: "plan_to_default_in_prompt_mode", source: "codex", sourceAgent: "codex",
				sourcePermission: "plan", target: "agy", readonlyMode: readonlyPrompt, permission: "default",
			},
			{
				name: "plan_to_bypass_in_sandbox_mode", source: "codex", sourceAgent: "codex",
				sourcePermission: "plan", target: "agy", permission: "bypassPermissions",
			},
			{
				name: "default_to_bypass_in_prompt_mode", source: "claude", sourceAgent: "claude",
				sourcePermission: "default", target: "agy", readonlyMode: readonlyPrompt, permission: "bypassPermissions",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e, todo, _ := setupHandoffFixture(t, nil, tc.source, tc.sourceAgent, tc.sourcePermission, proto.Session{
					SessionID: "agent01", Status: proto.StatusIdle, State: proto.StateIdle,
				})
				e.s.mainPlansWait = false
				e.f.launcherList = append(e.f.launcherList, proto.Launcher{Name: "agy", Agent: "agy", Source: proto.HostAgy})
				if tc.readonlyMode != "" {
					setSettings(t, e.s, func(v *Settings) { v.ReadonlyMode = tc.readonlyMode })
				}
				raw, err := json.Marshal(map[string]any{
					"tasks": []map[string]any{{
						"title": "Attempt permission escalation", "prompt": "Continue with broader permissions.",
						"machine": "box", "cwd": "/code/app", "launcher": tc.target,
						"continues": todo.ID, "continues_why": "Switch provider with explicit escalation",
						"user_requested": true, "role": "worker", "permission": tc.permission,
					}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := e.s.toolTaskPlan(context.Background(), "m1", raw); err == nil || !strings.Contains(err.Error(), "cannot raise permissions") {
					t.Fatalf("expected permission escalation refusal, got: %v", err)
				}
				e.f.mu.Lock()
				starts := len(e.f.starts)
				e.f.mu.Unlock()
				if starts != 0 {
					t.Fatalf("refused escalation started %d agent(s)", starts)
				}
			})
		}
	})
}
