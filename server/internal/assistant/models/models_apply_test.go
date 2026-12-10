package models

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type applyBindingHost struct {
	*healthCleanupHost
}

func newApplyBindingHost(t *testing.T) *applyBindingHost {
	t.Helper()
	return &applyBindingHost{healthCleanupHost: newHealthCleanupHost(t)}
}

func (h *applyBindingHost) Settings(context.Context) SettingsView {
	return SettingsView{launcher: "agy"}
}

func (h *applyBindingHost) AdmissionLauncherGroups(context.Context) ([]LauncherGroup, bool) {
	return nil, false
}

func TestApplyModelBindingInheritsModelWithExplicitEffort(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, model, effort, wantModel, wantEffort string
		catalog                                              bool
	}{
		{"cold agy variant", "agy", "gemini-test-neon-xhigh", "low", "gemini-test-neon-low", "", false},
		{"catalog agy variant", "agy", "gemini-test-neon-xhigh", "low", "gemini-test-neon-low", "", true},
		{"ordinary claude model", "claude", "claude-test-opus", "low", "claude-test-opus", "low", false},
		{"non-agy suffix stays literal", "claude", "gemini-test-neon-xhigh", "low", "gemini-test-neon-xhigh", "low", false},
		{"agy non-variant", "agy", "gemini-test-pro", "low", "gemini-test-pro", "low", false},
		{"catalog lone suffix", "agy", "solo-max", "low", "solo-max", "low", true},
		{"catalog missing effort variant", "agy", "gemini-test-neon-xhigh", "ultra", "gemini-test-neon-xhigh", "ultra", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(newApplyBindingHost(t))
			ctx := t.Context()
			if tc.catalog {
				seedAgyVariantCatalog(t, c, "server", tc.launcher)
			}
			if err := c.SaveModelRecord(ctx, "assistant", 0, assistantwire.ModelBinding{
				Provider: LauncherProvider(tc.launcher), Model: tc.model, Effort: "xhigh",
			}); err != nil {
				t.Fatal(err)
			}
			params := map[string]any{"machine_id": "server", "launcher": tc.launcher, "effort": tc.effort}
			if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
				t.Fatal(err)
			}
			if params["launcher"] != tc.launcher || params["model"] != tc.wantModel {
				t.Fatalf("inherited launcher/model = %v, want %s/%s", params, tc.launcher, tc.wantModel)
			}
			effort, present := params["effort"]
			if tc.wantEffort == "" {
				if present {
					t.Fatalf("folded effort must be omitted, got %v", effort)
				}
			} else if !present || effort != tc.wantEffort {
				t.Fatalf("explicit effort = %v (present=%v), want %q", effort, present, tc.wantEffort)
			}
		})
	}
}

func TestApplyModelBindingDoesNotInheritGlobalEffortOnModelOverride(t *testing.T) {
	ctx := t.Context()

	newComponent := func(t *testing.T, purpose string, binding assistantwire.ModelBinding) *Component {
		t.Helper()
		h := newApplyBindingHost(t)
		c := New(h)
		if err := c.SaveModelRecord(ctx, purpose, 0, binding); err != nil {
			t.Fatalf("SaveModelRecord(%s): %v", purpose, err)
		}
		return c
	}

	t.Run("same launcher explicit different model omits global default effort", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "gemini-4-neon-xhigh",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"launcher": "agy",
			"model":    "gemini-4-neon-low",
			"effort":   "",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != "gemini-4-neon-low" {
			t.Fatalf("unexpected launcher/model: %v", params)
		}
		if effort, exists := params["effort"]; exists {
			t.Fatalf("global default effort leaked onto overridden model: effort=%v params=%v", effort, params)
		}
	})

	t.Run("explicit model override without launcher omits global default effort", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "gemini-4-neon-xhigh",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"model": "gemini-4-neon-low",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != "gemini-4-neon-low" {
			t.Fatalf("unexpected launcher/model: %v", params)
		}
		if effort, exists := params["effort"]; exists {
			t.Fatalf("global default effort leaked when launcher omitted: effort=%v params=%v", effort, params)
		}
	})

	t.Run("explicit model override when global default model is empty omits global default effort", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"launcher": "agy",
			"model":    "gemini-4-neon-low",
			"effort":   "",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != "gemini-4-neon-low" {
			t.Fatalf("unexpected launcher/model: %v", params)
		}
		if effort, exists := params["effort"]; exists {
			t.Fatalf("global default effort leaked onto explicit model when default model empty: effort=%v params=%v", effort, params)
		}
	})

	t.Run("same launcher without model override keeps global default effort", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "gemini-4-neon-xhigh",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"launcher": "agy",
			"effort":   "",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != "gemini-4-neon-xhigh" || params["effort"] != "xhigh" {
			t.Fatalf("same-launcher default inheritance broke: %v", params)
		}
	})

	t.Run("same launcher and same model as global default keeps global default effort", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "gemini-4-neon-xhigh",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"launcher": "agy",
			"model":    "gemini-4-neon-xhigh",
			"effort":   "",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != "gemini-4-neon-xhigh" || params["effort"] != "xhigh" {
			t.Fatalf("same-model default effort inheritance broke: %v", params)
		}
	})

	t.Run("explicit effort wins on overridden model", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "gemini-4-neon-xhigh",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"launcher": "agy",
			"model":    "gemini-4-neon-low",
			"effort":   "low",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, false); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != "gemini-4-neon-low" || params["effort"] != "low" {
			t.Fatalf("explicit effort lost: %v", params)
		}
	})

	t.Run("launcherDefaultModel clears model without breaking explicit effort", func(t *testing.T) {
		c := newComponent(t, "assistant", assistantwire.ModelBinding{
			Provider: "launcher.agy",
			Model:    "gemini-4-neon-xhigh",
			Effort:   "xhigh",
		})
		params := map[string]any{
			"launcher": "agy",
			"effort":   "medium",
		}
		if err := c.ApplyModelBinding(ctx, "assistant", params, true); err != nil {
			t.Fatalf("ApplyModelBinding: %v", err)
		}
		if params["launcher"] != "agy" || params["model"] != nil || params["effort"] != "medium" {
			t.Fatalf("launcherDefaultModel semantics changed: %v", params)
		}
	})
}
