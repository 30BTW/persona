//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Explicit assistant.prompt_direct=true turns on the direct pointer for the main conversation (never a leader) and
// supervision still works through it; default unset and stored false keep the complete policy in every tier.
func TestDirectPromptProfileMainSupervisionFlow(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MachineID, v.Permissions = "conv1", "server", savedtest.Autonomous(v.Permissions)
		v.Prompt.Turn(promptprofile.DirectKey, true)
	})
	cfg, pointer := s.settings(ctx), sendMainPolicy(t, s, f)
	leader := cfg.supervisionParts(supervisionrole.RoleLeader())
	if pointer != prompts.RenderSupervisionPointer(cfg.supervisionParts(supervisionrole.RoleMain())) || len(pointer) > 600 || leader.Direct {
		t.Fatalf("direct main policy = %q, leader direct %v", pointer, leader.Direct)
	}
	_, _, _ = s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = todobook.ReviewPending; return true })
	g := superviseSignal{Todo: todo.ID, Kind: supervisequeue.SigReview, Key: "review-" + todo.ID, Detail: "Needs supervisor review", To: "conv1", At: time.Now().UTC()}
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[g.id()] = g })
	if !s.deliverDigest(ctx, cfg, "conv1", []superviseSignal{g}, "", time.Now(), time.Time{}) || f.lastSend(t)["supervision_instructions"] != pointer {
		t.Fatal("the supervision wake did not reach the direct main conversation with its pointer")
	}
	args, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "verdict": todobook.ReviewAccepted, "note": "Verified the merged PR and both screenshots."})
	if _, err := s.toolTaskReview(ctx, "conv1", args); err != nil {
		t.Fatalf("task_review under the direct profile: %v", err)
	}
	if receipt, err := s.toolSupervisionFinish(ctx, "conv1", json.RawMessage(`{"visibility":"silent","summary":"Accepted."}`)); err != nil || !strings.Contains(receipt, `"visibility":"silent"`) {
		t.Fatalf("supervision_finish under the direct profile: %q %v", receipt, err)
	}
	off := false
	for _, step := range []struct {
		policy string
		direct *bool
	}{
		{permissions.OrchestrationAutonomous, nil},
		{permissions.OrchestrationAutonomous, &off},
		{permissions.OrchestrationGuided, nil},
		{permissions.OrchestrationGuided, &off},
	} {
		setSettings(t, s, func(v *Settings) {
			v.Permissions, v.Prompt = savedtest.With(v.Permissions, "orchestration_policy", step.policy), savedtest.Prompt(map[string]*bool{promptprofile.DirectKey: step.direct})
		})
		if got := sendMainPolicy(t, s, f); got != (Settings{Permissions: savedtest.With(permissions.Settings{}, "orchestration_policy", step.policy), Prompt: savedtest.Prompt(map[string]*bool{promptprofile.DirectKey: step.direct})}).supervisionPolicyFor(supervisionrole.RoleMain()) ||
			strings.Contains(got, prompts.SupervisionReferenceFile) {
			t.Fatalf("%s with prompt_direct %v did not restore the complete main policy", step.policy, step.direct)
		}
	}
}

// assistant.prompt_direct is decoupled from orchestration_policy: unset or false prepares the standard profile in both
// guided and autonomous tiers, and explicit true prepares the direct instructions, policy reference and main context in
// both tiers. The model still cannot raise orchestration_policy itself.
func TestDirectPromptProfilePrepareAndContext(t *testing.T) {
	f := claudeMDHub(Device{ID: "server", Name: "Server", Kind: "local"})
	s, ctx, call := newTestService(t, f), t.Context(), ToolCall{MachineID: "server", SessionID: "main-1"}
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: t.TempDir()})
	f.setSessions("server", proto.Session{SessionID: "main-1", MachineID: "server", Assistant: true}, proto.Session{SessionID: "side-1", MachineID: "server", Assistant: true})
	setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main-1", "server" })
	prepared := func(policy string, direct *bool) (map[string]any, string) {
		setSettings(t, s, func(v *Settings) {
			v.Permissions, v.Prompt = savedtest.With(v.Permissions, "orchestration_policy", policy), savedtest.Prompt(map[string]*bool{promptprofile.DirectKey: direct})
		})
		if _, err := s.prepare(ctx, "server"); err != nil {
			t.Fatal(err)
		}
		last := f.prepared[len(f.prepared)-1]
		return last, last["claude_md"].(string)
	}
	on, off := true, false
	p0, guided := prepared(permissions.OrchestrationGuided, nil)
	guidedRef := prompts.RenderSupervisionReference(s.settings(ctx).supervisionParts(supervisionrole.RoleMain()))
	if p0["prompt_profile"] != nil || p0["supervision_reference"] != guidedRef {
		t.Fatalf("guided with prompt_direct unset did not prepare the standard slim profile: profile=%v", p0["prompt_profile"])
	}
	// Explicit prompt_direct=true takes effect under guided too.
	if p, md := prepared(permissions.OrchestrationGuided, &on); md == guided || !strings.HasPrefix(md, "# Persona\n") || len(md) > 3*1024 ||
		p["prompt_profile"] != promptprofile.ProfileDirect || p["supervision_reference"] != guidedRef {
		t.Fatalf("guided with prompt_direct=true did not prepare direct profile: %d bytes, profile=%v", len(md), p["prompt_profile"])
	}
	setSettings(t, s, func(v *Settings) {
		v.Permissions, v.Prompt = savedtest.Guided(v.Permissions), promptprofile.Settings{}
	})
	escCtx, cancelEsc := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelEsc()
	if s.toolPersonaSettings(escCtx, call, json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)); s.settings(ctx).Permissions.Autonomous() || s.settings(ctx).directPromptOn() {
		t.Fatal("the model raised the tier without owner confirmation")
	}
	sideBefore := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "side-1"}).Text
	// Under autonomous with prompt_direct unset, standard instructions stay active (never implicitly direct).
	pAutoUnset, slim := prepared(permissions.OrchestrationAutonomous, nil)
	ref := prompts.RenderSupervisionReference(s.settings(ctx).supervisionParts(supervisionrole.RoleMain()))
	if pAutoUnset["prompt_profile"] != promptprofile.ProfileStandard || pAutoUnset["supervision_reference"] != ref || s.settings(ctx).directPromptOn() {
		t.Fatalf("autonomous with prompt_direct unset unexpectedly enabled direct profile: profile=%v direct=%v", pAutoUnset["prompt_profile"], s.settings(ctx).directPromptOn())
	}
	// Explicit prompt_direct=true under autonomous enables the direct profile.
	p, md := prepared(permissions.OrchestrationAutonomous, &on)
	if md == guided || md == slim || !strings.HasPrefix(md, "# Persona\n") || len(md) > 3*1024 || p["work_guide_md"] != md || p["views_guide_md"] != md ||
		p["prompt_profile"] != promptprofile.ProfileDirect || p["supervision_reference"] != ref || strings.Contains(ref, prompts.SupervisionReferenceFile) {
		t.Fatalf("autonomous with prompt_direct=true prepare = %d bytes, profile %v", len(md), p["prompt_profile"])
	}
	main := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main-1"}).Text
	if !strings.Contains(main, "这是主对话") || strings.Contains(main, "模型档位") || !strings.Contains(main, "需要时用工具查") ||
		s.Context(ctx, ContextParams{MachineID: "server", SessionID: "side-1"}).Text != sideBefore {
		t.Fatalf("direct main context or side chat changed:\n%s", main)
	}
	if logged, _ := s.live.profiles.Load("main-1"); logged != "direct main" {
		t.Fatalf("logged prompt profile %v", logged)
	}
	if p, md := prepared(permissions.OrchestrationAutonomous, &off); md != slim || p["prompt_profile"] != promptprofile.ProfileStandard || p["supervision_reference"] != ref {
		t.Fatalf("prompt_direct = false under autonomous did not prepare standard profile with reference: profile=%v ref=%v", p["prompt_profile"], p["supervision_reference"] != nil)
	}
	if p, md := prepared(permissions.OrchestrationGuided, nil); md != guided || p["prompt_profile"] != nil || p["supervision_reference"] != guidedRef {
		t.Fatal("stepping down to guided did not restore the standard instructions")
	}
}

// persona_settings reads and stores assistant.prompt_direct independently of orchestration_policy.
func TestPromptDirectSetting(t *testing.T) {
	f := claudeMDHub(Device{ID: "server", Name: "Server", Kind: "local"})
	s, ctx, call := newTestService(t, f), t.Context(), ToolCall{MachineID: "server", SessionID: "main-1"}
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MachineID, v.Permissions = "main-1", "server", savedtest.Autonomous(v.Permissions)
	})
	get := func() string {
		t.Helper()
		res := s.toolPersonaSettings(ctx, call, json.RawMessage(`{"action":"get","key":"assistant.prompt_direct"}`))
		if res.IsError {
			t.Fatalf("get: %+v", res)
		}
		return res.Content[0].Text
	}
	if got := get(); !strings.Contains(got, "false (effective: false, source: default, stored: unset)") {
		t.Fatalf("autonomous unset get = %s", got)
	}
	if res := s.toolPersonaSettings(ctx, call, json.RawMessage(`{"action":"set","key":"assistant.prompt_direct","value":true}`)); res.IsError {
		t.Fatalf("set true: %+v", res)
	}
	if !s.settings(ctx).directPromptOn() || !strings.Contains(get(), "true (effective: true, source: setting, stored: true)") {
		t.Fatalf("stored true did not turn the direct profile on: %s", get())
	}
	// Stepping down to guided preserves the explicit stored true value.
	setSettings(t, s, func(v *Settings) { v.Permissions = savedtest.Guided(v.Permissions) })
	if !s.settings(ctx).directPromptOn() || !strings.Contains(get(), "true (effective: true, source: setting, stored: true)") {
		t.Fatalf("guided get with stored true = %s", get())
	}
	// Turning it back off under guided persists false cleanly.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.toolPersonaSettings(ctx, call, json.RawMessage(`{"action":"set","key":"assistant.prompt_direct","value":false}`))
	}()
	if card, ok := awaitCard(s); !ok {
		t.Fatal("expected approval card for prompt_direct set under guided")
	} else if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
		t.Fatal(err)
	}
	if res := <-done; res.IsError || strings.Contains(res.Content[0].Text, "has no effect") {
		t.Fatalf("set false under guided: %+v", res)
	}
	if s.settings(ctx).directPromptOn() || !strings.Contains(get(), "false (effective: false, source: setting, stored: false)") {
		t.Fatalf("stored false did not turn the direct profile off: %s", get())
	}
}

// sendMainPolicy sends an owner's message to conv1 through the real dispatch and returns the policy it carried.
func sendMainPolicy(t *testing.T, s *Service, f *fakeHub) string {
	t.Helper()
	if err := s.call(context.Background(), "server", DeviceAssistantSend, map[string]any{"session_id": "conv1", "text": "status check"}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := f.lastSend(t)["supervision_instructions"].(string)
	return got
}
