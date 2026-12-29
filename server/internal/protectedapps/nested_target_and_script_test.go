package protectedapps

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestNestedRunScriptInsideRunStepsRefused(t *testing.T) {
	// Nested run_script steps inside run_steps must enforce the same ScriptApps and
	// open-System-Settings checks as top-level run_script, even when System Settings is
	// minimized or not running at all.
	for _, state := range []struct {
		name     string
		settings bool
		gone     bool
	}{
		{"visible", true, false},
		{"minimized", false, false},
		{"gone", false, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			m := behindEdge()
			m.settings = state.settings
			m.gone = state.gone
			runChecks(t, m, []checkCase{
				{
					"flat run_script naming System Settings",
					"run_steps",
					`{"steps": [{"run_script": {"script": "await cua.launch(\"System Settings\")"}}]}`,
					"named",
				},
				{
					"tool-form run_script naming localized System Settings",
					"run_steps",
					`{"app": "Notes", "steps": [{"tool": "run_script", "args": {"script": "await cua.getApp(\"系统设置\")"}}]}`,
					"named",
				},
				{
					"flat run_script with expression app",
					"run_steps",
					`{"app": "Notes", "steps": [{"run_script": {"script": "await cua.getApp(targetName)"}}]}`,
					"script",
				},
				{
					"tool-form run_script with empty script",
					"run_steps",
					`{"app": "Notes", "steps": [{"tool": "run_script", "args": {"script": ""}}]}`,
					"script",
				},
				{
					"flat run_script missing script field",
					"run_steps",
					`{"app": "Notes", "steps": [{"run_script": {}}]}`,
					"script",
				},
			})

			// Benign nested run_script must still be refused while System Settings is open on
			// screen, and allowed only when System Settings has no visible window.
			wantBenign := ""
			if state.settings && !state.gone {
				wantBenign = "script"
			}
			runChecks(t, m, []checkCase{
				{
					"benign nested run_script",
					"run_steps",
					`{"app": "Notes", "steps": [{"run_script": {"script": "await cua.getApp(\"Notes\")"}}]}`,
					wantBenign,
				},
			})
		})
	}

	// StepsApps must extract apps from nested run_script and report all=false when unreadable.
	apps, all := StepsApps("Notes", json.RawMessage(`[{"run_script": {"script": "await cua.launch(\"System Settings\")"}}]`))
	if !all || !slices.Contains(apps, "System Settings") {
		t.Fatalf("StepsApps(nested named run_script) = %v, all=%v; want System Settings with all=true", apps, all)
	}
	apps, all = StepsApps("Notes", json.RawMessage(`[{"run_script": {"script": "await cua.getApp(dynamicName)"}}]`))
	if all {
		t.Fatalf("StepsApps(nested unreadable run_script) = %v, all=%v; want all=false", apps, all)
	}
	if !UnnamedSteps("Notes", json.RawMessage(`[{"run_script": {"script": "await cua.getApp(\"Notes\")"}}]`)) {
		t.Fatal("UnnamedSteps returned false for run_steps containing run_script")
	}
}

func TestNestedRunStepsRefused(t *testing.T) {
	for _, state := range []struct {
		name     string
		settings bool
		gone     bool
	}{
		{"visible", true, false},
		{"minimized", false, false},
		{"gone", false, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			m := behindEdge()
			m.settings = state.settings
			m.gone = state.gone
			runChecks(t, m, []checkCase{
				{
					"flat nested run_steps naming System Settings",
					"run_steps",
					`{"app": "Notes", "steps": [{"run_steps": {"steps": [{"click": {"app": "System Settings"}}]}}]}`,
					"named",
				},
				{
					"tool-form nested run_steps launching bundle_id",
					"run_steps",
					`{"app": "Notes", "steps": [{"tool": "run_steps", "args": {"steps": [{"launch_app": {"bundle_id": "com.apple.systempreferences"}}]}}]}`,
					"named",
				},
				{
					"nested run_steps containing unreadable run_script",
					"run_steps",
					`{"app": "Notes", "steps": [{"run_steps": {"steps": [{"run_script": {"script": "await cua.getApp(expr)"}}]}}]}`,
					"script",
				},
				{
					"nested run_steps wrapper targeting System Settings pid",
					"run_steps",
					`{"steps": [{"run_steps": {"pid": 3341, "steps": [{"press_key": {"key": "space"}}]}}]}`,
					"named",
				},
			})
		})
	}

	// Minimized System Settings must still trace element tokens inside nested run_steps.
	m := behindEdge()
	m.settings = false
	runChecks(t, m, []checkCase{
		{
			"nested run_steps with System Settings element token",
			"run_steps",
			`{"app": "Microsoft Edge", "steps": [{"run_steps": {"steps": [{"click": {"element_token": "s00000099:3"}}]}}]}`,
			"named",
		},
	})

	// Excessive nesting depth must fail closed rather than silently allowing uninspected steps.
	deep := `{"click": {"app": "System Settings"}}`
	for range 12 {
		deep = `{"run_steps": {"steps": [` + deep + `]}}`
	}
	deepCall := `{"steps": [` + deep + `]}`
	mGone := behindEdge()
	mGone.gone = true
	if v := mGone.check("run_steps", deepCall); v.Why == "" {
		t.Fatalf("deeply nested run_steps was allowed: %+v", v)
	}
	if _, all := StepsApps("Notes", json.RawMessage(`[`+deep+`]`)); all {
		t.Fatal("StepsApps reported all=true for excessively nested run_steps")
	}

	// StepsApps must inspect nested run_steps.
	apps, all := StepsApps("Notes", json.RawMessage(`[{"run_steps": {"steps": [{"launch_app": {"bundle_id": "com.apple.systempreferences"}}]}}]`))
	if !all || !slices.Contains(apps, "com.apple.systempreferences") {
		t.Fatalf("StepsApps(nested run_steps) = %v, all=%v; want com.apple.systempreferences with all=true", apps, all)
	}
	if _, all := StepsApps("Notes", json.RawMessage(`[{"run_steps": {"steps": [{"press_key": {"key": "space"}}]}}]`)); all {
		t.Fatal("StepsApps(nested unnamed run_steps) reported all=true; want false")
	}
}

func TestNestedTargetObjectAndStepBundleIDRefused(t *testing.T) {
	for _, state := range []struct {
		name     string
		settings bool
		gone     bool
	}{
		{"visible", true, false},
		{"minimized", false, false},
		{"gone", false, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			m := behindEdge()
			m.settings = state.settings
			m.gone = state.gone
			runChecks(t, m, []checkCase{
				{
					"target.app naming System Settings",
					"click",
					`{"target": {"kind": "window", "app": "System Settings"}, "x": 10, "y": 10}`,
					"named",
				},
				{
					"target.app alongside benign top-level app",
					"click",
					`{"app": "Notes", "target": {"kind": "window", "app": "System Settings"}, "x": 10, "y": 10}`,
					"named",
				},
				{
					"target.bundle_id naming System Settings",
					"click",
					`{"target": {"bundle_id": "com.apple.systempreferences"}, "x": 10, "y": 10}`,
					"named",
				},
				{
					"target.name naming SecurityAgent",
					"click",
					`{"target": {"name": "SecurityAgent"}, "x": 10, "y": 10}`,
					"named",
				},
				{
					"target.window object with System Settings pid",
					"click",
					`{"target": {"window": {"pid": 3341, "window_id": 18640}}, "x": 10, "y": 10}`,
					"named",
				},
				{
					"target.window object with System Settings app_name",
					"click",
					`{"target": {"window": {"app_name": "System Settings"}}, "x": 10, "y": 10}`,
					"named",
				},
				{
					"step click with bundle_id",
					"run_steps",
					`{"steps": [{"click": {"bundle_id": "com.apple.systempreferences", "x": 10, "y": 10}}]}`,
					"named",
				},
				{
					"step click with target.app",
					"run_steps",
					`{"app": "Notes", "steps": [{"click": {"target": {"app": "System Settings"}, "x": 10, "y": 10}}]}`,
					"named",
				},
				{
					"top-level run_steps target.app with empty steps",
					"run_steps",
					`{"target": {"app": "System Settings"}, "steps": []}`,
					"named",
				},
			})
		})
	}

	// Window title and element_token inside target must be checked when System Settings has a window
	// (visible or minimized).
	for _, shown := range []bool{true, false} {
		m := behindEdge()
		m.settings = shown
		runChecks(t, m, []checkCase{
			{
				"target.window title matching System Settings",
				"click",
				`{"target": {"window": "audio recording"}, "role": "checkbox"}`,
				"named",
			},
			{
				"target.title matching System Settings",
				"click",
				`{"target": {"title": "Audio Recording"}, "role": "checkbox"}`,
				"named",
			},
			{
				"target.element_token belonging to System Settings",
				"click",
				`{"target": {"element_token": "s00000099:3"}}`,
				"named",
			},
			{
				"target.element_token alongside benign top-level Edge token",
				"click",
				`{"pid": 626, "window_id": 130, "element_token": "s0000024a:5", "target": {"element_token": "s00000099:3"}}`,
				"named",
			},
			{
				"step target.element_token belonging to System Settings",
				"run_steps",
				`{"app": "Microsoft Edge", "steps": [{"click": {"target": {"element_token": "s00000099:3"}}}]}`,
				"named",
			},
		})
	}

	// StepsApps must report apps named in target.app and step bundle_id.
	apps, all := StepsApps("", json.RawMessage(`[{"click": {"target": {"app": "System Settings"}}}]`))
	if !all || !slices.Contains(apps, "System Settings") {
		t.Fatalf("StepsApps(target.app) = %v, all=%v; want System Settings with all=true", apps, all)
	}
	apps, all = StepsApps("", json.RawMessage(`[{"click": {"bundle_id": "com.apple.systempreferences"}}]`))
	if !all || !slices.Contains(apps, "com.apple.systempreferences") {
		t.Fatalf("StepsApps(click bundle_id) = %v, all=%v; want com.apple.systempreferences with all=true", apps, all)
	}
}

func TestPropertiesNestedTargetAndScriptNeverBypass(t *testing.T) {
	checkProperty(t, func(t *rapid.T) {
		name := mangledName.Draw(t, "name")
		m := behindEdge()
		switch rapid.IntRange(0, 3).Draw(t, "screen") {
		case 1:
			m.settings = false
		case 2:
			m.gone = true
		case 3:
			m.broken = true
		}

		var tool string
		var args map[string]any
		switch rapid.IntRange(0, 5).Draw(t, "vector") {
		case 0:
			tool = "click"
			args = map[string]any{
				"app":    "Notes",
				"target": map[string]any{"kind": "window", "app": name},
				"x":      10,
				"y":      10,
			}
		case 1:
			tool = "click"
			args = map[string]any{
				"target": map[string]any{"bundle_id": name},
				"x":      10,
				"y":      10,
			}
		case 2:
			tool = "click"
			args = map[string]any{
				"target": map[string]any{"window": map[string]any{"app_name": name}},
				"x":      10,
				"y":      10,
			}
		case 3:
			tool = "run_steps"
			script := "await cua.getApp(" + strconvQuote(name) + ")"
			step := map[string]any{"run_script": map[string]any{"script": script}}
			if rapid.Bool().Draw(t, "toolForm") {
				step = map[string]any{"tool": "run_script", "args": map[string]any{"script": script}}
			}
			args = wrapNestedSteps(t, step, rapid.IntRange(0, 2).Draw(t, "nestDepth"))
		case 4:
			tool = "run_steps"
			step := map[string]any{"click": map[string]any{"target": map[string]any{"app": name}}}
			args = wrapNestedSteps(t, step, rapid.IntRange(1, 3).Draw(t, "nestDepth"))
		default:
			tool = "run_steps"
			step := map[string]any{"run_script": map[string]any{"script": "await cua.getApp(dynamicExpr)"}}
			args = wrapNestedSteps(t, step, rapid.IntRange(0, 2).Draw(t, "nestDepth"))
			v := NewLook(m.read, nil).Check("this Mac", tool, mustJSON(t, args))
			if v.Rule != "script" || v.Why != UnreadableScript {
				t.Fatalf("nested unreadable script bypassed: %s -> %+v", mustJSON(t, args), v)
			}
			return
		}

		v := NewLook(m.read, nil).Check("this Mac", tool, mustJSON(t, args))
		if v.Rule != "named" || !strings.Contains(v.Why, "Persona never operates") {
			t.Fatalf("vector bypassed check for %q: %s %s -> %+v", name, tool, mustJSON(t, args), v)
		}
	})
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func wrapNestedSteps(t *rapid.T, inner map[string]any, depth int) map[string]any {
	cur := inner
	for range depth {
		if rapid.Bool().Draw(t, "wrapToolForm") {
			cur = map[string]any{"tool": "run_steps", "args": map[string]any{"steps": []map[string]any{cur}}}
		} else {
			cur = map[string]any{"run_steps": map[string]any{"steps": []map[string]any{cur}}}
		}
	}
	return map[string]any{"app": "Notes", "steps": []map[string]any{cur}}
}
