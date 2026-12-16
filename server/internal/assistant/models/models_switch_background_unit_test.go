package models

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestSwitchSkipBackgroundKeptLocalized(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := Mc(lang, "switch_skip_"+string(assistantwire.ModelSwitchSkipCodeBackgroundKept))
		if got == "" || got == "assistant-models.switch_skip_background_kept" {
			t.Fatalf("missing switch_skip_background_kept translation for %q: %q", lang, got)
		}
	}
}

// Every built-in direct-API background purpose (outside independent review.plan) must sit under the kb inheritance
// root so Switch all models keeps all high-frequency background calls unchanged by default.
func TestAllBuiltinBackgroundAPIPurposesShareKbRoot(t *testing.T) {
	for _, p := range ModelPurposes {
		if p.Kind != "api" || p.ID == PurposeReviewPlan {
			continue
		}
		if root := modelInheritanceRoot(p); root != assistantwire.ModelInheritanceRootKb {
			t.Errorf("API purpose %q has inheritance root %q, want %q", p.ID, root, assistantwire.ModelInheritanceRootKb)
		}
	}
	if root := modelInheritanceRoot(extensionModelPurpose("extension.example")); root != assistantwire.ModelInheritanceRootKb {
		t.Errorf("extension purpose root = %q, want %q", root, assistantwire.ModelInheritanceRootKb)
	}
}

func TestSwitchAllPlanPurposesKeepsBackgroundDefaultAndOverridesByDefault(t *testing.T) {
	out := assistantwire.ModelSwitchAllResult{
		DryRun: true, Changes: []assistantwire.ModelSwitchChange{}, Skipped: []assistantwire.ModelSwitchSkipped{},
	}
	kbRow := ModelPurpose{ID: "kb", Name: "Background processing", Inheritance: &assistantwire.ModelPurposeInheritance{
		RootID: assistantwire.ModelInheritanceRootKb, Kind: assistantwire.ModelInheritanceKindRoot,
	}}
	triageRow := ModelPurpose{ID: "inbox.triage", Name: "Information screening", Inheritance: &assistantwire.ModelPurposeInheritance{
		RootID: assistantwire.ModelInheritanceRootKb, ParentID: "kb", Kind: assistantwire.ModelInheritanceKindChild,
		OverriddenFields: []assistantwire.ModelOverrideField{assistantwire.ModelOverrideFieldProvider},
	}}
	translateRow := ModelPurpose{ID: PurposeTranslate, Name: "Translation", Inheritance: &assistantwire.ModelPurposeInheritance{
		RootID: assistantwire.ModelInheritanceRootKb, ParentID: "inbox.triage", Kind: assistantwire.ModelInheritanceKindChild,
		OverriddenFields: []assistantwire.ModelOverrideField{assistantwire.ModelOverrideFieldModel},
	}}
	sw := &switchAllPlan{
		catalog: inheritanceCatalog{Purposes: []ModelPurpose{kbRow, triageRow, translateRow}},
		in:      assistantwire.ModelSwitchAllRequest{IncludeOverrides: true, DryRun: true},
		lang:    i18n.En,
		out:     &out,
	}
	if err := sw.planPurposes(); err != nil {
		t.Fatalf("planPurposes: %v", err)
	}
	if len(out.Changes) != 0 {
		t.Fatalf("expected 0 changes when only kb subtree is present and include_background is false, got %+v", out.Changes)
	}
	wantIDs := []assistantwire.ModelSwitchTargetID{"kb", "inbox.triage", PurposeTranslate}
	gotIDs := make([]assistantwire.ModelSwitchTargetID, 0, len(out.Skipped))
	for _, s := range out.Skipped {
		if s.Code != assistantwire.ModelSwitchSkipCodeBackgroundKept {
			t.Fatalf("skip %+v has code %q, want %q", s, s.Code, assistantwire.ModelSwitchSkipCodeBackgroundKept)
		}
		if s.Reason == "" {
			t.Fatalf("skip %+v missing localized reason", s)
		}
		gotIDs = append(gotIDs, s.ID)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("skipped IDs = %v, want %v", gotIDs, wantIDs)
	}
}
