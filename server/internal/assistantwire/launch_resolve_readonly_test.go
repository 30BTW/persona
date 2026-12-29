package assistantwire

import (
	"maps"
	"testing"

	"pgregory.net/rapid"
)

func TestResolvedLaunchReadonlyModeMatrix(t *testing.T) {
	if !TaskEnforcesReadonly(true, nil) || TaskEnforcesReadonly(false, nil) {
		t.Fatal("missing resolved launch must keep an explicit readonly task enforced")
	}
	for _, capability := range []string{"readonly", "workspace"} {
		for _, runtime := range []struct {
			name         string
			allowsPrompt bool
		}{
			{"claude", true},
			{"codex", true},
			{"agy", false},
			{"pi", false},
			{"paseo", false},
		} {
			for _, mode := range []string{"", "sandbox", "prompt", "unknown"} {
				t.Run(capability+"/"+runtime.name+"/"+mode, func(t *testing.T) {
					r := (ResolvedLaunchWire{Runtime: runtime.name, Capability: capability}).WithReadonlyMode(mode)
					promptOnly := capability == "readonly" && mode == "prompt" && runtime.allowsPrompt
					if got := r.PromptOnlyReadonly(); got != promptOnly {
						t.Fatalf("PromptOnlyReadonly() = %v, want %v", got, promptOnly)
					}
					want := capability == "readonly" && !promptOnly
					if got := r.EnforcesReadonly(); got != want {
						t.Fatalf("EnforcesReadonly() = %v, want %v", got, want)
					}
					if got := TaskEnforcesReadonly(capability == "readonly", &r); got != want {
						t.Fatalf("TaskEnforcesReadonly() = %v, want %v", got, want)
					}
					for _, resumeID := range []string{"", "old-session"} {
						params := map[string]any{"enforce_readonly": true}
						if resumeID != "" {
							params["resume_session_id"] = resumeID
						}
						r.ApplyToParams(params, true)
						if flag, sent := params["enforce_readonly"]; sent != want || (sent && flag != true) {
							t.Fatalf("resume %q: enforce_readonly = %v (present: %t), want enforcement %t", resumeID, flag, sent, want)
						}
					}
				})
			}
		}
	}
}

// An Agent that takes over from another stays on instructions only if that one ran on them and the owner still allows
// it (#46122). An unknown or enforced past stays enforced, whatever the setting says now.
func TestFollowReadonlyMode(t *testing.T) {
	readonly := ResolvedLaunchWire{Runtime: "claude", Capability: "readonly"}
	prompt, sandbox := readonly.WithReadonlyMode("prompt"), readonly.WithReadonlyMode("sandbox")
	writable := ResolvedLaunchWire{Runtime: "claude", Capability: "full"}
	for _, tc := range []struct {
		name       string
		next       ResolvedLaunchWire
		prior      ResolvedLaunchWire
		setting    string
		promptOnly bool
	}{
		{name: "both on instructions", next: readonly, prior: prompt, setting: "prompt", promptOnly: true},
		{name: "protection turned on since", next: readonly, prior: prompt, setting: "sandbox"},
		{name: "protection turned off since", next: readonly, prior: sandbox, setting: "prompt"},
		{name: "dispatched before the setting existed", next: readonly, prior: readonly, setting: "prompt"},
		{name: "no record of the prior Agent", next: readonly, setting: "prompt"},
		{name: "the prior Agent could write", next: readonly, prior: writable, setting: "prompt"},
		{name: "a runtime without the choice takes over", next: ResolvedLaunchWire{Runtime: "agy", Capability: "readonly"}, prior: prompt, setting: "prompt"},
	} {
		got := tc.next.FollowReadonlyMode(tc.prior, tc.setting)
		if got.PromptOnlyReadonly() != tc.promptOnly || got.EnforcesReadonly() == tc.promptOnly {
			t.Errorf("%s: instructions only %t, enforced %t, want instructions only %t", tc.name, got.PromptOnlyReadonly(), got.EnforcesReadonly(), tc.promptOnly)
		}
	}
	if got := writable.FollowReadonlyMode(prompt, "prompt"); got.EnforcesReadonly() || got.PromptOnlyReadonly() {
		t.Errorf("a writable continuation became read-only: %+v", got)
	}

	// A session also resumes when its launcher is unusable and its launch cannot be resolved again.
	unresolved := ResolvedLaunchWire{Machine: "box"}
	for _, tc := range []struct {
		name     string
		prior    ResolvedLaunchWire
		setting  string
		enforced bool
	}{
		{name: "on instructions", prior: prompt, setting: "prompt"},
		{name: "on instructions, protection turned on since", prior: prompt, setting: "sandbox", enforced: true},
		{name: "protected", prior: sandbox, setting: "prompt", enforced: true},
		{name: "protected on a runtime without the choice", prior: ResolvedLaunchWire{Runtime: "agy", Capability: "readonly", ReadonlyMode: "prompt"}, setting: "prompt", enforced: true},
		{name: "writable", prior: writable, setting: "sandbox"},
		{name: "nothing recorded", setting: "sandbox"},
	} {
		params := map[string]any{"resume_session_id": "old-session", "prompt": "Go on"}
		unresolved.FollowReadonlyMode(tc.prior, tc.setting).ApplyToParams(params, true)
		want := map[string]any{"resume_session_id": "old-session", "prompt": "Go on"}
		if tc.enforced {
			want["enforce_readonly"] = true
		}
		if !maps.Equal(params, want) {
			t.Errorf("unresolved, %s: sent %v, want %v", tc.name, params, want)
		}
	}
}

func TestRapidReadonlyModePromptAllowlist(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		runtime := rapid.SampledFrom([]string{"", "claude", "codex", "agy", "pi", "Claude", "claude ", "Codex", "codex "}).Draw(rt, "runtime")
		mode := rapid.SampledFrom([]string{"", "sandbox", "prompt", "unknown", "Prompt", "prompt "}).Draw(rt, "mode")
		capability := rapid.SampledFrom([]string{"", "readonly", "workspace", "full", "unknown"}).Draw(rt, "capability")
		r := ResolvedLaunchWire{Runtime: runtime, Capability: capability, ReadonlyMode: mode}

		promptOnly := capability == "readonly" && mode == "prompt" && (runtime == "claude" || runtime == "codex")
		if got := r.PromptOnlyReadonly(); got != promptOnly {
			rt.Fatalf("PromptOnlyReadonly() = %v, want %v for %+v", got, promptOnly, r)
		}
		want := capability == "readonly" && !promptOnly
		if got := r.EnforcesReadonly(); got != want {
			rt.Fatalf("EnforcesReadonly() = %v, want %v for %+v", got, want, r)
		}
		if got := TaskEnforcesReadonly(capability == "readonly", &r); got != want {
			rt.Fatalf("TaskEnforcesReadonly() = %v, want %v for %+v", got, want, r)
		}
		params := map[string]any{"enforce_readonly": true}
		if capability == "readonly" {
			params["resume_session_id"] = "old-session"
		}
		r.ApplyToParams(params, true)
		if flag, sent := params["enforce_readonly"]; sent != want || (sent && flag != true) {
			rt.Fatalf("enforce_readonly = %v (present: %t), want enforcement %t for %+v", flag, sent, want, r)
		}
	})
}

// However often the owner changes the setting between follow-ups, an Agent is on instructions only while every Agent
// before it was and the setting still allows it. Once one was enforced, all after it are, also when a session resumes
// although its launch could not be resolved again (#46122).
func TestRapidFollowUpsNeverLoseTheGuard(t *testing.T) {
	runtimes := rapid.SampledFrom([]string{"claude", "codex", "claude", "codex", "agy", "pi", ""})
	settings := rapid.SampledFrom([]string{"prompt", "prompt", "prompt", "sandbox", "", "unknown"})
	rapid.Check(t, func(rt *rapid.T) {
		launch := ResolvedLaunchWire{Runtime: runtimes.Draw(rt, "runtime"), Capability: "readonly", ReadonlyMode: settings.Draw(rt, "setting")}
		guarded := false
		for n := range rapid.IntRange(1, 6).Draw(rt, "follow-ups") + 1 {
			if n > 0 {
				setting := settings.Draw(rt, "setting")
				guarded = guarded || setting != "prompt"
				if rapid.Bool().Draw(rt, "resumed unresolved") {
					resumed := ResolvedLaunchWire{}.FollowReadonlyMode(launch, setting)
					if resumed.EnforcesReadonly() != guarded {
						rt.Fatalf("resumed Agent %d enforced = %t, want %t after %+v", n, resumed.EnforcesReadonly(), guarded, launch)
					}
					if guarded {
						launch = launch.WithReadonlyMode(resumed.ReadonlyMode) // as its record keeps it
					}
				} else {
					launch = ResolvedLaunchWire{Runtime: runtimes.Draw(rt, "runtime"), Capability: "readonly"}.FollowReadonlyMode(launch, setting)
				}
			} else {
				guarded = launch.ReadonlyMode != "prompt"
			}
			guarded = guarded || launch.Runtime != "claude" && launch.Runtime != "codex"
			if launch.EnforcesReadonly() != guarded || launch.PromptOnlyReadonly() == guarded {
				rt.Fatalf("Agent %d enforced = %t, want %t: %+v", n+1, launch.EnforcesReadonly(), guarded, launch)
			}
		}
	})
}
