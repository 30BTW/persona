package uiplacementshttp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

func (f *templateFixture) customizeBothWidths() w.UIPlacementState {
	f.t.Helper()
	state := f.read()
	var ops []w.UIPlacementOp
	for _, scope := range []w.UIPlacementScope{"web:regular", "web:compact"} {
		files := w.UIPlacementTarget{Scope: scope, RegionID: ConversationHeader, ID: conversationFiles}
		ops = append(ops, adoptLeaves(state, files, w.UIPlacementLeafBinding), setVisibility(scope, files.RegionID, files.ID, hidden))
	}
	f.patch(state, ops...)
	return f.read()
}

func swapCustom(state w.UIPlacementState) w.UIPlacementOp {
	return w.UIPlacementOp{Op: w.UIPlacementOpSwapCustom, Revision: state.Layout.Revision}
}

func TestSwapCustomAfterSeveralEdits(t *testing.T) {
	for _, template := range []w.UIPlacementTemplate{w.UIPlacementTemplateStandard, w.UIPlacementTemplateCompact} {
		t.Run(string(template), func(t *testing.T) {
			f := newTemplateFixture(t)
			original := f.customizeBothWidths()
			state := f.switchTo(template)
			if !state.WebTemplate.HasCustom || state.WebTemplate.HasPreviousCustom {
				t.Fatal("switching alone must leave Custom in place")
			}
			for _, scope := range []w.UIPlacementScope{"web:regular", "web:compact"} {
				tasks := w.UIPlacementTarget{Scope: scope, RegionID: ConversationHeader, ID: ConversationTasks}
				f.patch(state, adoptLeaves(state, tasks, w.UIPlacementLeafBinding), setVisibility(scope, tasks.RegionID, tasks.ID, hidden))
				state = f.read()
			}
			edited := state
			if !state.WebTemplate.HasPreviousCustom || !f.get(webView+"&templates=layouts").WebTemplate.HasPreviousCustom {
				t.Fatal("the original Web layout is gone after two edits")
			}
			if f.get(webView).WebTemplate != nil || bytes.Contains(encode(t, state), []byte(`"previous_web_custom"`)) {
				t.Fatal("a read exposed the stored layout or offered recovery without negotiation")
			}
			if difference(arrangement(edited.Resolved), arrangement(original.Resolved)) == "" {
				t.Fatal("the two test layouts must differ")
			}
			for _, want := range []w.UIPlacementState{original, edited} {
				f.patch(state, swapCustom(state))
				state = f.read()
				if state.WebTemplate.Mode != w.UIPlacementTemplateCustom || !state.WebTemplate.HasPreviousCustom || state.ProtectedUndo != nil {
					t.Fatalf("after swap: %+v, undo %+v", state.WebTemplate, state.ProtectedUndo)
				}
				if scopes := f.events[len(f.events)-1].Scopes; !slices.Equal(scopes, []w.UIPlacementScope{"web:regular", "web:compact"}) {
					t.Fatalf("swap invalidated %v", scopes)
				}
				if diff := difference(arrangement(state.Resolved), arrangement(want.Resolved)); diff != "" {
					t.Fatalf("swap changed the arrangement:\n%s", diff)
				}
			}
		})
	}
}

func TestSwapCustomAfterLegacyWebWrites(t *testing.T) {
	f := newTemplateFixture(t)
	original := f.customizeBothWidths()
	f.switchTo(w.UIPlacementTemplateCompact)
	for _, scope := range []w.UIPlacementScope{"web:regular", "web:compact"} {
		f.patchAt("", http.StatusOK, f.get(""), setVisibility(scope, "core/navigation.sidebar-agents", "core/navigation.sidebar-terminal", pinned))
	}
	state := f.read()
	f.patch(state, swapCustom(state))
	if diff := difference(arrangement(f.read().Resolved), arrangement(original.Resolved)); diff != "" {
		t.Fatalf("legacy edits lost the custom layout:\n%s", diff)
	}
}

// The previous binary read and wrote the row through Preserving. Model the fields
// it rewrites, leaving the recovery member undeclared as it was in that version.
func TestPreviousCustomSurvivesOlderServerWrite(t *testing.T) {
	f := newTemplateFixture(t)
	original := f.customizeBothWidths()
	f.patch(f.switchTo(w.UIPlacementTemplateCompact), setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", pinned))

	var old settingshape.Preserving[struct {
		Revision      w.UIPlacementRevision `json:"revision"`
		ProtectedUndo json.RawMessage       `json:"protected_undo,omitempty"`
	}]
	if err := json.Unmarshal(f.raw(), &old); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(old.UnknownNames(), "previous_web_custom") {
		t.Fatal("the saved layout must be independent of the undo marker")
	}
	row := old.Value()
	row.Revision, row.ProtectedUndo = "older-write", nil
	f.store.SetRaw(settingKey(original.Layout.Owner), encode(t, old.With(row)))
	state := f.read()
	if state.Layout.Revision != "older-write" || state.ProtectedUndo != nil || !state.WebTemplate.HasPreviousCustom {
		t.Fatal("the older write lost the saved layout")
	}
	f.patch(state, swapCustom(state))
	if diff := difference(arrangement(f.read().Resolved), arrangement(original.Resolved)); diff != "" {
		t.Fatalf("after upgrading again:\n%s", diff)
	}
}

func TestNextReplacementAndProtectedUndo(t *testing.T) {
	f := newTemplateFixture(t)
	original := f.customizeBothWidths()
	edit := setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", pinned)
	state := f.switchTo(w.UIPlacementTemplateCompact)
	undo := func() {
		t.Helper()
		s := f.read()
		f.patch(s, w.UIPlacementOp{Op: w.UIPlacementOpUndoGroupedAdoption, Revision: s.Layout.Revision})
	}
	f.patch(state, edit)
	undo()
	if s := f.read(); s.WebTemplate.HasPreviousCustom || !s.WebTemplate.HasCustom || s.WebTemplate.Mode != w.UIPlacementTemplateCompact {
		t.Fatalf("undo of the first replacement: %+v", s.WebTemplate)
	}
	f.patch(f.read(), edit)
	second := f.read()
	before := f.switchTo(w.UIPlacementTemplateStandard)
	image := withoutRevision(t, f.raw())
	replace := func(s w.UIPlacementState) {
		t.Helper()
		target := w.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: ConversationTasks}
		f.patch(s, adoptLeaves(s, target, w.UIPlacementLeafBinding), setVisibility(target.Scope, target.RegionID, target.ID, hidden))
	}
	replace(before)
	undo()
	if !reflect.DeepEqual(withoutRevision(t, f.raw()), image) {
		t.Fatal("undo must restore both the displaced layout and the preceding recovery slot")
	}
	s := f.read()
	f.patch(s, swapCustom(s))
	if diff := difference(arrangement(f.read().Resolved), arrangement(original.Resolved)); diff != "" {
		t.Fatalf("recovering while on a template:\n%s", diff)
	}
	s = f.read()
	f.patch(s, swapCustom(s))
	replace(f.switchTo(w.UIPlacementTemplateStandard))
	s = f.read()
	f.patch(s, swapCustom(s))
	if diff := difference(arrangement(f.read().Resolved), arrangement(second.Resolved)); diff != "" {
		t.Fatalf("the next replacement kept the wrong layout:\n%s", diff)
	}
}

func TestSwapCustomIsExclusiveAndRevisionBound(t *testing.T) {
	f := newTemplateFixture(t)
	state := f.switchTo(w.UIPlacementTemplateCompact)
	edit := setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", pinned)
	f.patch(state, edit)
	state = f.read()
	if state.WebTemplate.HasPreviousCustom || withoutRevision(t, f.raw())["previous_web_custom"] != nil {
		t.Fatal("an automatic baseline produced a recovery slot")
	}
	f.patchAt("", http.StatusBadRequest, state, swapCustom(state))
	f.switchTo(w.UIPlacementTemplateCompact)
	f.patch(f.read(), setVisibility("web:compact", "core/navigation.sidebar-agents", "core/navigation.sidebar-terminal", pinned))
	current := f.read()
	before := f.raw()
	for _, pair := range [][2]w.UIPlacementState{{state, current}, {current, state}} {
		var rejection w.UIPlacementRejection
		if err := json.Unmarshal(f.patchAt("", http.StatusConflict, pair[0], swapCustom(pair[1])), &rejection); err != nil || rejection.Code != w.UIPlacementRejectCodeRevisionConflict || !rejection.Reread {
			t.Fatalf("stale swap: %+v, %v", rejection, err)
		}
	}
	f.patchAt("", http.StatusBadRequest, current, edit, swapCustom(current))
	if !bytes.Equal(before, f.raw()) {
		t.Fatal("rejected swap changed the row")
	}
}

func TestRecreatingTheSameCustomKeepsThePreviousOne(t *testing.T) {
	f := newTemplateFixture(t)
	original := f.customizeBothWidths()
	for range 2 {
		f.patch(f.switchTo(w.UIPlacementTemplateCompact), setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", pinned))
	}
	s := f.read()
	f.patch(s, swapCustom(s))
	if diff := difference(arrangement(f.read().Resolved), arrangement(original.Resolved)); diff != "" {
		t.Fatalf("recreating Custom replaced the earlier layout with a duplicate:\n%s", diff)
	}
}

func TestSwapCustomPreservesIndependentSettings(t *testing.T) {
	f := newTemplateFixture(t)
	f.customizeBothWidths()
	f.patch(f.switchTo(w.UIPlacementTemplateCompact), setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", pinned))
	s := f.read()
	menu := w.UIPlacementTarget{Scope: "ios:compact", RegionID: ConversationHeader, ID: conversationShare}
	f.patch(s, adoptLeaves(s, menu, w.UIPlacementLeafBinding), setVisibility(menu.Scope, menu.RegionID, menu.ID, hidden),
		adoptLeaves(s, w.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity}, w.UIPlacementLeafBinding),
		setVisibility("global", messageProcessBlocks, messageBackgroundActivity, pinned))
	f.patch(f.read(), setVisibility("web:regular", messageProcessBlocks, messageBackgroundActivity, pinned))
	f.patch(f.get(webView+"&timeline=1"), timelinePositionOp("web:regular", w.UIPlacementTimelineClassIDSupervision, w.UIPlacementTimelinePositionOutside))
	iosView := "?view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=ios"
	ios, timeline := f.get(iosView).Resolved, f.get(webView+"&timeline=1").Layout.Timeline
	for range 2 {
		s := f.read()
		f.patch(s, swapCustom(s))
		if !reflect.DeepEqual(f.get(iosView).Resolved, ios) || !reflect.DeepEqual(f.get(webView+"&timeline=1").Layout.Timeline, timeline) {
			t.Fatal("swapping Web layouts changed iOS or the timeline")
		}
		found := false
		for _, b := range f.read().Layout.Overrides {
			if b.Scope == "web:regular" && b.RegionID == messageProcessBlocks {
				found = slices.ContainsFunc(b.Entries, func(e w.UIPlacementEntry) bool { return e.ID == messageBackgroundActivity && e.Visibility == pinned })
			}
		}
		if !found {
			t.Fatal("swap rolled back the Web background activity fold")
		}
	}
}
