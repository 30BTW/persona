package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

func TestWorkspaceManifest(t *testing.T) {
	for name, raw := range map[string][]byte{"source": authorManifest, "runtime": manifest} {
		t.Run(name, func(t *testing.T) {
			if err := wire.ValidateJSON("Manifest", raw); err != nil {
				t.Fatal(err)
			}
			var m wire.Manifest
			if err := json.Unmarshal(raw, &m); err != nil || len(m.ConversationScopes) != 1 {
				t.Fatalf("conversation scopes: %+v, %v", m.ConversationScopes, err)
			}
			scope := m.ConversationScopes[0]
			if scope.ID != "health" || !slices.Equal(scope.UI, []wire.WorkspaceUIID{homeUI}) ||
				!slices.Equal(scope.Operations, []wire.WorkspaceOperation{wire.WorkspaceOperationRead}) || len(scope.Prompts) != 0 {
				t.Fatalf("unexpected scope: %+v", scope)
			}
			var fields struct {
				Contributes map[string]json.RawMessage `json:"contributes"`
			}
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, exists := fields.Contributes["mcp_tools"]; exists {
				t.Fatal("Health tools belong to the host")
			}
		})
	}
}

func workspaceRequest(lang, state string) *ext.UIRequest {
	req := uiRequest(lang, state, "")
	req.ConversationPresentations = []wire.WorkspacePresentation{wire.WorkspacePresentationPanel}
	return req
}

func workspaceButton(t *testing.T, view *wire.View) *wire.Component {
	t.Helper()
	var button *wire.Component
	for _, section := range view.Sections {
		for _, item := range section.Items {
			if item.Action == nil || item.Action.ID != workspaceAction {
				continue
			}
			if button != nil {
				t.Fatalf("duplicate workspace action in %q", view.Title)
			}
			button = &item
		}
	}
	return button
}

func TestWorkspaceOpensSameConversationFromEachOverview(t *testing.T) {
	env := newX4Env(t)
	env.svc.registry.Replace(env.svc.currentStrength().Feature())
	host := exttest.Start(t, manifest, exttest.Serve(t, env.svc.program()))
	panel, sheet := wire.WorkspacePresentationPanel, wire.WorkspacePresentationSheet
	presentations := []struct {
		name    string
		offered []wire.WorkspacePresentation
		want    wire.WorkspacePresentation
	}{
		{"panel", []wire.WorkspacePresentation{panel}, panel},
		{"sheet", []wire.WorkspacePresentation{sheet}, sheet},
		{"panel-preferred", []wire.WorkspacePresentation{sheet, panel}, panel},
	}
	for _, tc := range []struct {
		area                healthapi.AreaID
		locale, buttonTitle string
	}{
		{healthapi.AreaHome, "en-US", "Chat about health"},
		{healthapi.AreaIntake, "zh-Hans", "聊聊健康"},
		{healthapi.AreaStrength, "ja", "健康について話す"},
	} {
		for _, mode := range presentations {
			t.Run(string(tc.area)+"/"+mode.name, func(t *testing.T) {
				req := uiRequest(tc.locale, healthapi.StateForArea(tc.area), "")
				req.ConversationPresentations = mode.offered
				var view wire.View
				if err := host.Call("ui.render", req.UIParams, &view); err != nil {
					t.Fatal(err)
				}
				button := workspaceButton(t, &view)
				if !view.NoCache || button == nil || button.Type != "button" || button.Title != tc.buttonTitle ||
					button.Action.Submit || button.Action.Push != nil || len(button.Action.Values) != 0 {
					t.Fatalf("expected a standalone workspace button and a private view, got %+v", button)
				}
				if err := wire.CheckView(&view); err != nil {
					t.Fatal(err)
				}
				req.State, req.Action = view.State, button.Action.ID
				var result json.RawMessage
				if err := host.Call("ui.action", req.UIParams, &result); err != nil {
					t.Fatal(err)
				}
				if err := wire.ValidateJSON("ActionResult", result); err != nil {
					t.Fatal(err)
				}
				var fields map[string]map[string]string
				if err := json.Unmarshal(result, &fields); err != nil || len(fields) != 1 {
					t.Fatalf("expected only a conversation intent: %s, %v", result, err)
				}
				want := map[string]string{"scope": "health", "object_ref": string(workspaceObject), "presentation": string(mode.want)}
				if !maps.Equal(fields["conversation"], want) {
					t.Fatalf("expected workspace intent %v, got %s", want, result)
				}
			})
		}
	}
	x4AssertHomeInvalidations(t, host, "opening the workspace", 0)
}

func TestWorkspaceRequiresSupportedPresentationAndPage(t *testing.T) {
	env := newX4Env(t)
	env.svc.registry.Replace(env.svc.currentStrength().Feature())
	exerciseState := fmt.Sprintf(`{"page":"strength.exercise","exercise":%q}`, x4CreateExercise(t, env))
	draft, err := env.svc.currentStrength().CreateDraft(t.Context(), strength.DraftWorkout, nil)
	if err != nil {
		t.Fatal(err)
	}
	draftState := fmt.Sprintf(`{"page":"strength.draft","draft":%q}`, draft.ID)
	panel := []wire.WorkspacePresentation{wire.WorkspacePresentationPanel}
	sheet := []wire.WorkspacePresentation{wire.WorkspacePresentationSheet}
	for _, tc := range []struct {
		name, contribution, state string
		presentations             []wire.WorkspacePresentation
	}{
		{name: "legacy", contribution: homeUI},
		{name: "legacy intake", contribution: homeUI, state: healthapi.StateForArea(healthapi.AreaIntake)},
		{name: "legacy strength", contribution: homeUI, state: healthapi.StateForArea(healthapi.AreaStrength)},
		{name: "empty", contribution: homeUI, presentations: []wire.WorkspacePresentation{}},
		{name: "unknown", contribution: homeUI, presentations: []wire.WorkspacePresentation{"future"}},
		{name: "page only", contribution: homeUI, presentations: []wire.WorkspacePresentation{wire.WorkspacePresentationPage}},
		{name: "other UI", contribution: "other", presentations: panel},
		{name: "other UI with sheet", contribution: "other", presentations: sheet},
		{name: "invalid state", contribution: homeUI, state: "invalid", presentations: panel},
		{name: "intake editor", contribution: homeUI, state: `{"page":"intake","edit":true}`, presentations: panel},
		{name: "intake import", contribution: homeUI, state: `{"page":"intake","panel":"import"}`, presentations: panel},
		{name: "intake editor with sheet", contribution: homeUI, state: `{"page":"intake","edit":true}`, presentations: sheet},
		{name: "strength subpage", contribution: homeUI, state: healthapi.StateForPage("strength.exercises"), presentations: panel},
		{name: "strength exercise with sheet", contribution: homeUI, state: exerciseState, presentations: sheet},
		{name: "strength draft with sheet", contribution: homeUI, state: draftState, presentations: sheet},
		{name: "archive", contribution: homeUI, state: healthapi.StateForArea(healthapi.AreaArchive), presentations: panel},
		{name: "devices", contribution: homeUI, state: healthapi.StateForArea(healthapi.AreaDevices), presentations: panel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := uiRequest("en", tc.state, "")
			req.Contribution, req.ConversationPresentations = tc.contribution, tc.presentations
			view, err := env.svc.render(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if button := workspaceButton(t, view); button != nil {
				t.Fatalf("unexpected workspace button: %+v", button)
			}
			req.Action = workspaceAction
			result, err := env.svc.action(t.Context(), req)
			if err != nil || result == nil || result.Conversation != nil || result.Toast == "" {
				t.Fatalf("unexpected action from %s: %+v, %v", tc.name, result, err)
			}
		})
	}
}

func TestWorkspaceButtonFollowsIntakeNavigation(t *testing.T) {
	env := newX4Env(t)
	req := workspaceRequest("en", "")
	for _, step := range []struct {
		action string
		button bool
	}{
		{"open:intake", true},
		{"settings", false},
		{"back", true},
		{"back", true},
	} {
		req.Action = step.action
		result, err := env.svc.action(t.Context(), req)
		if err != nil || result == nil || result.View == nil || result.Conversation != nil || result.Toast != "" {
			t.Fatalf("navigation %q: %+v, %v", step.action, result, err)
		}
		if hasButton := workspaceButton(t, result.View) != nil; hasButton != step.button {
			t.Fatalf("after %q, workspace button = %v, want %v", step.action, hasButton, step.button)
		}
		req.State = result.View.State
	}
	if req.State != "" {
		t.Fatalf("expected to return home, got %s", req.State)
	}
}

func TestWorkspaceToolWritesRedrawDashboard(t *testing.T) {
	env := newX4Env(t)
	env.svc.registry.Replace(env.svc.currentStrength().Feature())
	exerciseID := x4CreateExercise(t, env)
	host := exttest.Start(t, manifest, exttest.Serve(t, env.svc.program()))
	view := drawWorkspaceDashboard(t, host)
	assertWorkspaceDashboard(t, &view, "Water 0 /", "Protein 0 /", "0 sets")

	for i, step := range []struct {
		path                 string
		args                 map[string]any
		water, protein, sets string
	}{
		{compatToolsIntakePath, map[string]any{"kind": "water", "amount": 275}, "Water 275 /", "Protein 0 /", "0 sets"},
		{compatToolsIntakePath, map[string]any{"kind": "protein", "amount": 20}, "Water 275 /", "Protein 20 /", "0 sets"},
		{
			compatToolsStrengthPath, map[string]any{"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 5}}},
			"Water 275 /", "Protein 20 /", "1 set",
		},
	} {
		code, _, raw := x4Post(t, env.svc, step.path, x4ToolBody("log", step.args, "workspace-thread"))
		if code != http.StatusOK {
			t.Fatalf("tool write %d: %d %s", i+1, code, raw)
		}
		x4AssertHomeInvalidations(t, host, step.path, i+1)
		view := drawWorkspaceDashboard(t, host)
		assertWorkspaceDashboard(t, &view, step.water, step.protein, step.sets)
	}
}

func drawWorkspaceDashboard(t *testing.T, host *exttest.Host) wire.View {
	t.Helper()
	var view wire.View
	if err := host.Call("ui.render", workspaceRequest("en", "").UIParams, &view); err != nil {
		t.Fatal(err)
	}
	if workspaceButton(t, &view) == nil {
		t.Fatal("dashboard lost its conversation button")
	}
	return view
}

func assertWorkspaceDashboard(t *testing.T, view *wire.View, water, protein, sets string) {
	t.Helper()
	intake := rowByKey(t, view, "intake")
	strength := rowByKey(t, view, "strength")
	if !strings.HasPrefix(intake.Value, water) || !strings.HasPrefix(intake.Subtitle, protein) || strength.Value != sets {
		t.Fatalf("dashboard: got %q, %q, %q; want %q, %q, %q", intake.Value, intake.Subtitle, strength.Value, water, protein, sets)
	}
}
