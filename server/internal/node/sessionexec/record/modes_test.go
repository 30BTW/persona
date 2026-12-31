package record

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReadonlyWriteMode(t *testing.T) {
	tests := []struct {
		name     string
		dispatch bool
		enforced bool
		mode     string
		want     string
	}{
		{name: "not bound keeps mode", mode: proto.ModeBypass, want: proto.ModeBypass},
		{name: "dispatch default allowed", dispatch: true, mode: proto.ModeDefault, want: proto.ModeDefault},
		{name: "enforced plan allowed", enforced: true, mode: proto.ModePlan, want: proto.ModePlan},
		{name: "dispatch bypass dropped", dispatch: true, mode: proto.ModeBypass, want: ""},
		{name: "enforced accept edits dropped", enforced: true, mode: "acceptEdits", want: ""},
		{name: "empty stays empty", dispatch: true, mode: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadonlyWriteMode(tc.dispatch, tc.enforced, tc.mode); got != tc.want {
				t.Fatalf("ReadonlyWriteMode(%q) = %q, want %q", tc.mode, got, tc.want)
			}
		})
	}
}

func TestPreserveOrClearPlanThen(t *testing.T) {
	t.Run("preserve_on_plan_and_clear_on_nonplan", func(t *testing.T) {
		got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, false)
		if !changed || got != proto.ModeBypass {
			t.Fatalf("PreserveOrClearPlanThen(bypass->plan) = (%q, %v), want (%q, true)", got, changed, proto.ModeBypass)
		}
		got, changed = PreserveOrClearPlanThen("", "", "acceptEdits", proto.ModePlan, false)
		if !changed || got != "acceptEdits" {
			t.Fatalf("PreserveOrClearPlanThen(fallback acceptEdits->plan) = (%q, %v)", got, changed)
		}
		got, changed = PreserveOrClearPlanThen(proto.ModePlan, proto.ModeBypass, "", "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
		got, changed = PreserveOrClearPlanThen("", proto.ModeBypass, proto.ModePlan, "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(fallback plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
	})

	t.Run("readonly", func(t *testing.T) {
		if got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, true); changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(readonly) = (%q, %v)", got, changed)
		}
	})
}

func TestEnterPlanState(t *testing.T) {
	then, self, changed := EnterPlanState(proto.ModeBypass, "", "", false, false)
	if !changed || !self || then != proto.ModeBypass {
		t.Fatalf("EnterPlanState(bypass) = (%q, %v, %v), want (%q, true, true)", then, self, changed, proto.ModeBypass)
	}
	then, self, changed = EnterPlanState(proto.ModePlan, "", proto.ModePlan, false, false)
	if changed || self || then != "" {
		t.Fatalf("EnterPlanState(already plan) = (%q, %v, %v), want (\"\", false, false)", then, self, changed)
	}
}

func TestClaudeStartModeAndBackfill(t *testing.T) {
	for _, in := range []string{"", "plan", "default", "acceptEdits", "auto", "bypassPermissions"} {
		if got := ClaudeStartMode(in, true); got != "default" {
			t.Fatalf("ClaudeStartMode(%q, true) = %q, want default", in, got)
		}
		if got := StoredClaudeMode(in, true); got != "plan" {
			t.Fatalf("StoredClaudeMode(%q, true) = %q, want plan", in, got)
		}
	}
	if got := ClaudeStartMode("plan", false); got != "plan" {
		t.Fatalf("ClaudeStartMode(plan, false) = %q, want plan", got)
	}
	if got := BackfillClaudeMode("plan", true, true, true); got != "default" {
		t.Fatalf("BackfillClaudeMode(plan, explicit, ro) = %q, want default", got)
	}
	if got := BackfillClaudeMode("", false, true, true); got != "default" {
		t.Fatalf("BackfillClaudeMode('', !explicit, ro) = %q, want default", got)
	}
	if got := BackfillClaudeMode("plan", true, false, true); got != "plan" {
		t.Fatalf("BackfillClaudeMode(plan, explicit, !ro) = %q, want plan", got)
	}
	if got := BackfillClaudeMode("bad", true, true, false); got != "" {
		t.Fatalf("BackfillClaudeMode(bad, explicit, ro, invalid) = %q, want empty", got)
	}
}

// A write changes what it asks for and nothing else, and says whether it did. The session may be bound read-only, either
// way, after a runtime was asked for more: that late answer keeps the mode and still records the effort.
func TestSaveModesProperty(t *testing.T) {
	type written struct {
		mode                     string
		explicit                 bool
		effort, model, then, cwd string
		self                     bool
	}
	modes := []string{"", proto.ModeDefault, proto.ModePlan, "acceptEdits", proto.ModeBypass}
	rapid.Check(t, func(t *rapid.T) {
		word := func(name string, of ...string) string { return rapid.SampledFrom(of).Draw(t, name) }
		was := written{
			mode: word("mode", modes...), explicit: rapid.Bool().Draw(t, "explicit"), effort: word("effort", "", "low", "high"),
			model: word("model effort", "", "low", "high"), then: word("then", "", "acceptEdits"), cwd: word("cwd", "", "/was"),
			self: rapid.Bool().Draw(t, "self"),
		}
		dispatch, runtime := rapid.Bool().Draw(t, "dispatch"), word("runtime", "", "bound")
		mode, effort, cwd := word("asked mode", modes...), word("asked effort", "", "low", "high"), word("asked cwd", "", "/asked")
		explicit, model := rapid.Bool().Draw(t, "asked explicit"), rapid.Bool().Draw(t, "asked model effort")

		s, changed := testStore(map[string]wireRow{"s": {Launcher: "cl", AppMode: was.mode, AppModeExplicit: was.explicit, AppEffort: was.effort, ModelEffort: was.model,
			PlanThen: was.then, PlanSelfEntered: was.self, Cwd: was.cwd, DispatchReadonly: dispatch, EnforceReadonlyRuntime: runtime}}), false
		s.Connect(func(string, Saved) { changed = true }, nil)
		s.SaveModes("s", cwd, mode, effort, "", explicit, model)
		now, _ := s.stored("s")
		got := written{mode: now.AppMode, explicit: now.AppModeExplicit, effort: now.AppEffort, model: now.ModelEffort, then: now.PlanThen, cwd: now.Cwd, self: now.PlanSelfEntered}

		want := was
		refused := (dispatch || runtime != "") && mode != "" && mode != proto.ModeDefault && mode != proto.ModePlan
		if mode != "" && !refused {
			want.mode, want.explicit, want.self = mode, was.explicit || explicit, false
			want.then, _ = PreserveOrClearPlanThen(was.mode, was.then, "", mode, dispatch)
		}
		if effort != "" {
			want.effort = effort
			if model {
				want.model = effort
			}
		}
		if was.cwd == "" && (mode != "" || effort != "") {
			want.cwd = cwd
		}
		if got != want || changed != (got != was) {
			t.Fatalf("asked for %q %q of %+v: %+v, changed %v, want %+v", mode, effort, was, got, changed, want)
		}
	})
}
