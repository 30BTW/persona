package assistantwire

import (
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
