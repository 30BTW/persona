package uiplacementshttp

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

const webView = "?view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1&resolved=web"

// templateFixture is a Manager wired as in production: the real catalog and the profile's fold in the same store.
type templateFixture struct {
	t      *testing.T
	mux    *http.ServeMux
	store  *platformtest.MemStore
	events []w.UIPlacementInvalidation
}

func newTemplateFixture(t *testing.T) *templateFixture {
	t.Helper()
	f := &templateFixture{t: t, mux: http.NewServeMux(), store: &platformtest.MemStore{}}
	store := func() Store { return f.store }
	Routes(muxBinder(f.mux), "carrier", store, func(_ context.Context, event w.UIPlacementInvalidation) { f.events = append(f.events, event) },
		UpgradeBaseline, WithReleasedCatalog(uiplacementscatalog.DefaultReleasedSource()),
		WithBackgroundActivityBridge(NewStoreBackgroundActivityBridge(store, func(context.Context) {})))
	return f
}

func (f *templateFixture) get(query string) w.UIPlacementState {
	f.t.Helper()
	return response[w.UIPlacementState](f.t, uiPlacementRequest(f.mux, http.MethodGet, w.UIPlacementsPath+query, "home-hub", "full", nil), http.StatusOK)
}

func (f *templateFixture) read() w.UIPlacementState {
	f.t.Helper()
	state := f.get(webView + "&templates=1")
	if state.WebTemplate == nil {
		f.t.Fatal("the negotiated read has no web_template")
	}
	return state
}

func (f *templateFixture) patchAt(query string, status int, state w.UIPlacementState, ops ...w.UIPlacementOp) []byte {
	f.t.Helper()
	body := encode(f.t, w.UIPlacementPatch{Owner: state.Layout.Owner, Revision: state.Layout.Revision, Operations: ops})
	answer := uiPlacementRequest(f.mux, http.MethodPatch, w.UIPlacementsPath+query, "home-hub", "full", body)
	if answer.Code != status {
		f.t.Fatalf("PATCH %+v = %d, want %d: %s", ops, answer.Code, status, answer.Body)
	}
	return answer.Body.Bytes()
}

func (f *templateFixture) patch(state w.UIPlacementState, ops ...w.UIPlacementOp) w.UIPlacementReceipt {
	f.t.Helper()
	var receipt w.UIPlacementReceipt
	if err := json.Unmarshal(f.patchAt("?view="+w.CapabilityUIPlacementsEntryPresentationV1+"&composer_slots=1", http.StatusOK, state, ops...), &receipt); err != nil {
		f.t.Fatal(err)
	}
	return receipt
}

func (f *templateFixture) switchTo(template w.UIPlacementTemplate) w.UIPlacementState {
	f.t.Helper()
	state := f.read()
	f.patch(state, w.UIPlacementOp{Op: w.UIPlacementOpSwitchTemplate, Revision: state.Layout.Revision, Template: template})
	return f.read()
}

func (f *templateFixture) raw() json.RawMessage {
	f.t.Helper()
	var raw json.RawMessage
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "home-hub", ManagerID: "carrier"}
	if _, err := f.store.Setting(f.t.Context(), settingKey(owner), &raw); err != nil {
		f.t.Fatal(err)
	}
	return raw
}

func setVisibility(scope w.UIPlacementScope, region w.UIPlacementRegionID, id w.UIPlacementID, visibility w.UIPlacementVisibility) w.UIPlacementOp {
	return w.UIPlacementOp{Op: w.UIPlacementOpSetVisibility, Target: &w.UIPlacementTarget{Scope: scope, RegionID: region, ID: id}, Visibility: visibility}
}

func adoptLeaves(state w.UIPlacementState, target w.UIPlacementTarget, leaves ...w.UIPlacementLeaf) w.UIPlacementOp {
	op := w.UIPlacementOp{Op: w.UIPlacementOpAdoptRecommendation, Revision: state.Layout.Revision, RecommendationDigest: state.Recommendation.Digest}
	for _, leaf := range leaves {
		op.Confirmed = append(op.Confirmed, w.UIPlacementConfirmation{Target: target, Leaf: leaf})
	}
	return op
}

func resolvedAt(t *testing.T, buckets []w.UIPlacementResolvedBucket, scope w.UIPlacementScope, region w.UIPlacementRegionID, id w.UIPlacementID) w.UIPlacementResolvedEntry {
	t.Helper()
	for _, bucket := range buckets {
		if bucket.Scope == scope && bucket.RegionID == region {
			for _, entry := range bucket.Entries {
				if entry.ID == id {
					return entry
				}
			}
		}
	}
	t.Fatalf("%s %s %s is not resolved", scope, region, id)
	return w.UIPlacementResolvedEntry{}
}

func TestTemplateModeOfExistingData(t *testing.T) {
	files := w.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles}
	for _, tc := range []struct {
		name   string
		seed   func(*templateFixture)
		mode   w.UIPlacementTemplate
		custom bool
	}{
		{"no stored row", func(*templateFixture) {}, w.UIPlacementTemplateStandard, false},
		{"automatic baseline only", func(f *templateFixture) { f.get("") }, w.UIPlacementTemplateStandard, false},
		{"adopted recommendation", func(f *templateFixture) {
			// Accepting the whole recommendation took it to be hidden, unlike what Web released.
			closeEntry := w.UIPlacementTarget{Scope: "global", RegionID: "core/conversation.header-overflow", ID: "core/conversation.close"}
			state := f.get(webView)
			f.patch(state, adoptLeaves(state, closeEntry, w.UIPlacementLeafBinding, w.UIPlacementLeafVisibility))
		}, w.UIPlacementTemplateCustom, true},
		{"one changed control", func(f *templateFixture) {
			state := f.get(webView)
			f.patch(state, adoptLeaves(state, files, w.UIPlacementLeafBinding), setVisibility(files.Scope, files.RegionID, files.ID, hidden))
		}, w.UIPlacementTemplateCustom, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTemplateFixture(t)
			tc.seed(f)
			before := f.raw()
			state := f.read()
			if state.WebTemplate.Mode != tc.mode || state.WebTemplate.HasCustom != tc.custom {
				t.Fatalf("web_template = %+v, want mode %s, custom %v", *state.WebTemplate, tc.mode, tc.custom)
			}
			if len(before) != 0 && string(f.raw()) != string(before) {
				t.Fatal("reading the mode wrote the row")
			}
		})
	}
}

// Rows written before Standard became the default. What somebody changed or accepted stays, everything else follows
// Standard, and no native client is told anything new.
func TestAnOldChoiceStaysAndTheRestFollowsStandard(t *testing.T) {
	const conversations, statusBar, footer w.UIPlacementRegionID = "core/navigation.sidebar-conversations", "core/composer.status-bar", "core/message.footer"
	accepted := func(region w.UIPlacementRegionID, entries ...w.UIPlacementEntry) []w.UIPlacementBucket {
		return []w.UIPlacementBucket{{Scope: "web:regular", RegionID: region, Entries: entries}}
	}
	for _, tc := range []struct {
		name                string
		baseline, overrides []w.UIPlacementBucket
		region              w.UIPlacementRegionID
		id                  w.UIPlacementID
		want                shownLeaf
	}{
		{"hidden by hand", accepted(ConversationHeader, web("core/conversation.find", more)),
			accepted(ConversationHeader, w.UIPlacementEntry{ID: "core/conversation.find", Visibility: hidden}),
			ConversationHeader, "core/conversation.find", shownLeaf{Visibility: hidden}},
		{"accepted at its old default", accepted(conversations, web("core/navigation.conversation-status-counts", pinned)), nil,
			conversations, "core/navigation.conversation-status-counts", shownLeaf{Visibility: pinned}},
		{"moved, in the old style", accepted(footer, web("core/message.turn-usage", pinned)),
			accepted(footer, w.UIPlacementEntry{ID: "core/message.turn-usage", Visibility: more, Variant: "summary"}),
			footer, "core/message.turn-usage", shownLeaf{Visibility: more, Variant: "summary"}},
		{"moved, no style chosen", accepted(footer, web("core/message.turn-usage", pinned)),
			accepted(footer, w.UIPlacementEntry{ID: "core/message.turn-usage", Visibility: more}),
			footer, "core/message.turn-usage", shownLeaf{Visibility: more, Variant: "compact"}},
		{"status accepted at its old default", accepted(statusBar, web(sourceID, pinned)), nil,
			statusBar, sourceID, shownLeaf{Visibility: pinned, Slot: "bottom-bar", Variant: "label"}},
		{"branch kept in the bottom bar", accepted(statusBar, web(workspaceID, pinned)),
			[]w.UIPlacementBucket{{Scope: "web:regular", RegionID: actionsRegion, Entries: []w.UIPlacementEntry{{ID: workspaceID, Slot: "bottom-bar", Variant: "workspace-branch"}}}},
			statusBar, workspaceID, shownLeaf{Visibility: pinned, Slot: "bottom-bar", Variant: "workspace-branch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTemplateFixture(t)
			fresh := map[w.UIPlacementHost]map[string]any{}
			native := func(host w.UIPlacementHost) map[string]any {
				return arrangement(f.get("?view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&resolved=" + string(host)).Resolved)
			}
			for _, host := range nativeHosts {
				fresh[host] = native(host)
			}
			layout := f.read().Layout
			layout.Revision, layout.Baseline, layout.Overrides = "old", append(UpgradeBaseline(), tc.baseline...), tc.overrides
			f.store.SetRaw(settingKey(layout.Owner), encode(t, layout))
			before := f.raw()

			state := f.read()
			if state.WebTemplate.Mode != w.UIPlacementTemplateCustom || !state.WebTemplate.HasCustom {
				t.Fatalf("web_template = %+v, want the custom arrangement", *state.WebTemplate)
			}
			shown := templateArrangement(w.UIPlacementTemplateStandard)
			key := "web:regular " + tc.region.String() + "  " + tc.id.String()
			if shown[key] == nil {
				t.Fatalf("no %q in Standard", key)
			}
			shown[key] = tc.want
			got, want := leavesOf(arrangement(state.Resolved)), leavesOf(shown)
			if tc.region == statusBar || tc.region == actionsRegion {
				// Its place among the others is its own test; here only which side it is on counts.
				for _, sides := range []map[string]any{got, want} {
					for side := range sides {
						if strings.Contains(side, "web:regular core/composer.actions side ") {
							delete(sides, side)
						}
					}
				}
			}
			if diff := difference(got, want); diff != "" {
				t.Errorf("Web shows something else than the choice and Standard:\n%s", diff)
			}
			for _, host := range nativeHosts {
				if diff := difference(native(host), fresh[host]); diff != "" {
					t.Errorf("%s changed:\n%s", host, diff)
				}
			}
			if string(f.raw()) != string(before) {
				t.Error("reading rewrote the row")
			}
		})
	}
}

// Putting every changed value back by hand is the template again, with nothing left to switch back to.
func TestChoicesEqualToATemplateAreThatTemplate(t *testing.T) {
	f := newTemplateFixture(t)
	f.switchTo(w.UIPlacementTemplateCompact)
	state := f.read()
	f.patch(state, setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", pinned))
	if state = f.read(); state.WebTemplate.Mode != w.UIPlacementTemplateCustom || !state.WebTemplate.HasCustom {
		t.Fatalf("after an edit: %+v", *state.WebTemplate)
	}
	f.patch(state, setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", hidden))
	if state = f.read(); state.WebTemplate.Mode != w.UIPlacementTemplateCompact || state.WebTemplate.HasCustom {
		t.Fatalf("after putting it back: %+v", *state.WebTemplate)
	}
}

// Writing the value a template already shows is no change: the template stays on and the custom arrangement is kept.
func TestWritingTheShownValueKeepsTheTemplate(t *testing.T) {
	f := newTemplateFixture(t)
	files := w.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles}
	own := f.read()
	f.patch(own, adoptLeaves(own, files, w.UIPlacementLeafBinding), setVisibility(files.Scope, files.RegionID, files.ID, hidden))
	custom := arrangement(f.read().Resolved)
	state := f.switchTo(w.UIPlacementTemplateCompact)
	same := setVisibility("web:regular", "core/navigation.sidebar-header", "core/navigation.open-split", hidden)
	receipt := f.patch(state, same)
	if receipt.ProtectedUndo != nil || f.read().WebTemplate.HasPreviousCustom {
		t.Fatal("a write that changed nothing offered undo or recovery")
	}
	if state = f.read(); state.WebTemplate.Mode != w.UIPlacementTemplateCompact || !state.WebTemplate.HasCustom {
		t.Fatalf("after writing the shown value: %+v", *state.WebTemplate)
	}
	// What the same batch does elsewhere still counts, and can still be undone.
	menu := w.UIPlacementTarget{Scope: "ios:compact", RegionID: ConversationHeader, ID: conversationShare}
	receipt = f.patch(state, same, adoptLeaves(state, menu, w.UIPlacementLeafBinding), setVisibility(menu.Scope, menu.RegionID, menu.ID, hidden))
	if state = f.read(); state.WebTemplate.Mode != w.UIPlacementTemplateCompact || !state.WebTemplate.HasCustom || receipt.ProtectedUndo == nil {
		t.Fatalf("mixed batch: %+v, undo %+v", *state.WebTemplate, receipt.ProtectedUndo)
	}
	if got := resolvedAt(t, f.get("?view="+w.CapabilityUIPlacementsEntryPresentationV1+"&resolved=ios").Resolved, menu.Scope, menu.RegionID, menu.ID); got.Visibility != hidden {
		t.Fatalf("the iOS write was lost: %+v", got)
	}
	if diff := difference(arrangement(f.switchTo(w.UIPlacementTemplateCustom).Resolved), custom); diff != "" {
		t.Fatalf("the custom arrangement changed:\n%s", diff)
	}
}

// A newer build may store more on a region, an entry, a binding or an indent than this one declares. Leaving a template
// replaces the choices there and must keep those members, and they must not change what Web shows.
func TestLeavingATemplateKeepsWhatANewerBuildStored(t *testing.T) {
	const tray, conversations = "core/conversation.task-tray", "core/navigation.sidebar-conversations"
	// One member in each place. Every one stands alone somewhere, so none survives only because of another.
	row := func(future bool) (baseline, overrides string) {
		at := func(name string) string {
			if future {
				return `"future_` + name + `":{"kept":"` + name + `"},`
			}
			return ""
		}
		return `[
			{` + at("region") + `"scope":"web:regular","region_id":"core/navigation.sidebar-footer","entries":[{"id":"core/navigation.sidebar-usage","binding":{"hosts":["web"]},"visibility":"pinned"}]},
			{"scope":"web:regular","region_id":"` + tray + `","entries":[
				{` + at("entry_in_template") + `"id":"core/conversation.task-tray-review","binding":{"hosts":["web"]},"visibility":"pinned"},
				{` + at("entry") + `"id":"core/conversation.task-tray-verify","binding":{"hosts":["web"]},"visibility":"pinned"}]},
			{"scope":"web:compact","region_id":"` + tray + `","entries":[
				{"id":"core/conversation.task-tray-review","binding":{` + at("binding_in_template") + `"hosts":["web"]},"visibility":"pinned"},
				{"id":"core/conversation.task-tray-verify","binding":{` + at("binding") + `"hosts":["web"]},"visibility":"pinned"}]},
			{"scope":"web:regular","region_id":"core/composer.status-bar","entries":[
				{"id":"core/composer.status-quota","binding":{` + at("status_binding") + `"hosts":["web"]},"visibility":"pinned"}]}]`,
			`[
			{"scope":"web:regular","region_id":"` + conversations + `","indent":{` + at("indent") + `"row_units":1}},
			{"scope":"web:compact","region_id":"` + tray + `","entries":[{` + at("override_entry") + `"id":"core/conversation.task-tray-verify","visibility":"hidden"}]},
			{` + at("override_region") + `"scope":"web:compact","region_id":"core/message.footer","order":["core/message.quote","core/message.copy"]}]`
	}
	names := []string{"region", "entry_in_template", "entry", "binding_in_template", "binding", "status_binding", "indent", "override_entry", "override_region"}
	for _, template := range []w.UIPlacementTemplate{w.UIPlacementTemplateStandard, w.UIPlacementTemplateCompact} {
		for _, edit := range []w.UIPlacementTarget{
			{Scope: "web:regular", RegionID: tray, ID: "core/conversation.task-tray-verify"},
			{Scope: "web:compact", RegionID: tray, ID: "core/conversation.task-tray-verify"},
			{Scope: "web:regular", RegionID: tray, ID: "core/conversation.task-tray-needs"},
		} {
			t.Run(string(template)+" "+edit.Scope.String()+" "+edit.ID.String(), func(t *testing.T) {
				var shown [2]map[string]any
				for i, future := range []bool{true, false} {
					f := newTemplateFixture(t)
					layout := f.read().Layout
					baseline, overrides := row(future)
					f.store.SetRaw(settingKey(layout.Owner), json.RawMessage(`{"owner":`+string(encode(t, layout.Owner))+`,"revision":"newer","baseline":`+baseline+`,"overrides":`+overrides+`}`))
					want := templateArrangement(template)
					check := func(step string) {
						t.Helper()
						shown[i] = leavesOf(arrangement(f.read().Resolved))
						if diff := difference(shown[i], leavesOf(want)); diff != "" {
							t.Fatalf("future %v, %s: Web shows something else than the template and the edits:\n%s", future, step, diff)
						}
						if !future {
							return
						}
						var stored map[string]json.RawMessage
						if err := json.Unmarshal(f.raw(), &stored); err != nil {
							t.Fatal(err)
						}
						now := string(stored["baseline"]) + string(stored["overrides"]) // not the copy inside the undo
						for _, name := range names {
							if strings.Count(now, `"future_`+name+`":{"kept":"`+name+`"}`) != 1 {
								t.Errorf("%s: future_%s is lost", step, name)
							}
						}
					}
					f.switchTo(template)
					check("switched")
					for step, visibility := range []w.UIPlacementVisibility{hidden, more} {
						state := f.read()
						f.patch(state, adoptLeaves(state, edit, w.UIPlacementLeafBinding), setVisibility(edit.Scope, edit.RegionID, edit.ID, visibility))
						want[edit.Scope.String()+" "+edit.RegionID.String()+"  "+edit.ID.String()] = shownLeaf{Visibility: visibility}
						check([]string{"first edit", "second edit"}[step])
					}
				}
			})
		}
	}
}

// Compact sets one task tray entry. Editing another one must not make the two trade places.
func TestEditingATemplateKeepsEveryPlace(t *testing.T) {
	f := newTemplateFixture(t)
	state := f.switchTo(w.UIPlacementTemplateCompact)
	needs := w.UIPlacementTarget{Scope: "web:regular", RegionID: "core/conversation.task-tray", ID: "core/conversation.task-tray-needs"}
	want := arrangement(state.Resolved)
	want["web:regular core/conversation.task-tray  "+needs.ID.String()] = shownLeaf{Visibility: hidden}
	f.patch(state, adoptLeaves(state, needs, w.UIPlacementLeafBinding), setVisibility(needs.Scope, needs.RegionID, needs.ID, hidden))
	if diff := difference(arrangement(f.read().Resolved), want); diff != "" {
		t.Fatalf("the edit changed more than its leaf:\n%s", diff)
	}
}

func TestSwitchTemplateRejections(t *testing.T) {
	f := newTemplateFixture(t)
	state := f.read()
	revision := state.Layout.Revision
	switchOp := func(revision w.UIPlacementRevision, template w.UIPlacementTemplate) w.UIPlacementOp {
		return w.UIPlacementOp{Op: w.UIPlacementOpSwitchTemplate, Revision: revision, Template: template}
	}
	before := f.raw()
	for _, tc := range []struct {
		name   string
		status int
		code   w.UIPlacementRejectCode
		ops    []w.UIPlacementOp
	}{
		{"no custom arrangement", http.StatusBadRequest, w.UIPlacementRejectCodeInvalidOperation, []w.UIPlacementOp{switchOp(revision, w.UIPlacementTemplateCustom)}},
		{"unknown template", http.StatusBadRequest, w.UIPlacementRejectCodeInvalidOperation, []w.UIPlacementOp{switchOp(revision, "focus")}},
		{"stale revision", http.StatusConflict, w.UIPlacementRejectCodeRevisionConflict, []w.UIPlacementOp{switchOp("stale", w.UIPlacementTemplateCompact)}},
		{"mixed with another write", http.StatusBadRequest, w.UIPlacementRejectCodeInvalidOperation, []w.UIPlacementOp{
			switchOp(revision, w.UIPlacementTemplateCompact), setVisibility("web:regular", ConversationHeader, ConversationTasks, hidden)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rejection w.UIPlacementRejection
			if err := json.Unmarshal(f.patchAt("", tc.status, state, tc.ops...), &rejection); err != nil || rejection.Code != tc.code || rejection.Reread != (tc.status == http.StatusConflict) {
				t.Fatalf("rejection = %+v, %v", rejection, err)
			}
			if string(f.raw()) != string(before) {
				t.Fatal("a rejected switch wrote the row")
			}
		})
	}

	// A private owner's prompts have no Web arrangement.
	private := "/api/v1/managers/carrier/navigation/placements"
	own := response[w.UIPlacementState](t, uiPlacementRequest(f.mux, http.MethodGet, private, "home-hub", "full", nil), http.StatusOK)
	body := encode(t, w.UIPlacementPatch{Owner: own.Layout.Owner, Revision: own.Layout.Revision, Operations: []w.UIPlacementOp{switchOp(own.Layout.Revision, w.UIPlacementTemplateCompact)}})
	if answer := uiPlacementRequest(f.mux, http.MethodPatch, private, "home-hub", "full", body); answer.Code != http.StatusBadRequest {
		t.Fatalf("private switch = %d: %s", answer.Code, answer.Body)
	}
}

func TestSwitchTemplateAnnouncesBothWebWidths(t *testing.T) {
	f := newTemplateFixture(t)
	state := f.switchTo(w.UIPlacementTemplateCompact)
	if len(f.events) != 1 || !slices.Equal(f.events[0].Scopes, []w.UIPlacementScope{"web:regular", "web:compact"}) || f.events[0].Revision != state.Layout.Revision {
		t.Fatalf("events = %+v", f.events)
	}
	if state.ProtectedUndo != nil {
		t.Fatal("a switch offers an undo; switching back is the undo")
	}
}

func TestTemplatesQueryIsNegotiated(t *testing.T) {
	f := newTemplateFixture(t)
	if state := f.get(webView); state.WebTemplate != nil {
		t.Fatal("an old request got web_template")
	}
	if state := f.read(); state.WebTemplate.Standard != nil || state.WebTemplate.Compact != nil {
		t.Fatal("templates=1 returned the layouts")
	}
	state := f.get(webView + "&templates=layouts")
	for template, got := range map[w.UIPlacementTemplate][]w.UIPlacementResolvedBucket{
		w.UIPlacementTemplateStandard: state.WebTemplate.Standard, w.UIPlacementTemplateCompact: state.WebTemplate.Compact,
	} {
		if diff := difference(arrangement(got), templateArrangement(template)); diff != "" {
			t.Errorf("%s layout:\n%s", template, diff)
		}
	}
	for _, query := range []string{webView + "&templates=0", webView + "&templates=1&templates=1", "?templates=1"} {
		if answer := uiPlacementRequest(f.mux, http.MethodGet, w.UIPlacementsPath+query, "home-hub", "full", nil); answer.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", query, answer.Code)
		}
	}
	if answer := uiPlacementRequest(f.mux, http.MethodPatch, w.UIPlacementsPath+webView+"&templates=1", "home-hub", "full", []byte("{}")); answer.Code != http.StatusBadRequest {
		t.Errorf("PATCH with templates = %d, want 400", answer.Code)
	}
}

func TestTemplatesNeedTheCatalog(t *testing.T) {
	store := &platformtest.MemStore{}
	if caps := WithCapabilities(nil, store, uiplacementscatalog.DefaultReleasedSource()); !slices.Contains(caps, w.CapabilityUIPlacementsTemplatesV1) {
		t.Fatalf("capabilities = %v", caps)
	}
	if caps := WithCapabilities(nil, store, releasedOnlySource{}); slices.Contains(caps, w.CapabilityUIPlacementsTemplatesV1) {
		t.Fatalf("capabilities without templates = %v", caps)
	}
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return store }, func(context.Context, w.UIPlacementInvalidation) {}, UpgradeBaseline, WithReleasedCatalog(releasedOnlySource{}))
	if answer := uiPlacementRequest(mux, http.MethodGet, w.UIPlacementsPath+webView+"&templates=1", "home-hub", "full", nil); answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("templates without a catalog = %d, want 503", answer.Code)
	}
}

// The oldest Web client knows neither the entry-presentation view nor resolved layouts.
func TestFirstEditFromTheOldestWebClient(t *testing.T) {
	f := newTemplateFixture(t)
	f.switchTo(w.UIPlacementTemplateCompact)
	old := f.get("")
	target := w.UIPlacementTarget{Scope: "web:regular", RegionID: "core/navigation.sidebar-agents", ID: "core/navigation.sidebar-terminal"}
	f.patchAt("", http.StatusOK, old, setVisibility(target.Scope, target.RegionID, target.ID, pinned))
	want := templateArrangement(w.UIPlacementTemplateCompact)
	want["web:regular core/navigation.sidebar-agents  core/navigation.sidebar-terminal"] = shownLeaf{Visibility: pinned}
	state := f.read()
	if diff := difference(arrangement(state.Resolved), want); diff != "" {
		t.Fatalf("the edit changed more than its leaf:\n%s", diff)
	}
	if state.WebTemplate.Mode != w.UIPlacementTemplateCustom || state.ProtectedUndo == nil {
		t.Fatalf("mode %s, undo %+v", state.WebTemplate.Mode, state.ProtectedUndo)
	}
}

// A template covers neither the background fold nor the timeline: switching, editing on a template and undoing that
// edit leave both settings alone, and writing them leaves the template on.
func TestTemplatesLeaveFoldAndTimelineAlone(t *testing.T) {
	f := newTemplateFixture(t)
	fold := func() w.UIPlacementVisibility {
		return resolvedAt(t, f.read().Resolved, "web:regular", messageProcessBlocks, messageBackgroundActivity).Visibility
	}
	state := f.read()
	f.patch(state, adoptLeaves(state, w.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity}, w.UIPlacementLeafBinding),
		setVisibility("global", messageProcessBlocks, messageBackgroundActivity, pinned))
	// Older clients could also write the fold at a Web scope. That choice belongs to the same setting.
	f.patch(f.read(), setVisibility("web:regular", messageProcessBlocks, messageBackgroundActivity, pinned))
	webFold := func() (found bool) {
		for _, bucket := range f.read().Layout.Overrides {
			found = found || bucket.Scope == "web:regular" && slices.ContainsFunc(bucket.Entries, func(e w.UIPlacementEntry) bool {
				return e.ID == messageBackgroundActivity && e.Visibility == pinned
			})
		}
		return found
	}
	profile := func() string {
		var raw json.RawMessage
		if _, err := f.store.Setting(t.Context(), backgroundActivityProfileKey, &raw); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	expanded := profile()
	if fold() != pinned {
		t.Fatal("the fold was not expanded")
	}
	f.switchTo(w.UIPlacementTemplateCompact)
	if fold() != pinned || profile() != expanded {
		t.Fatal("switching changed the fold")
	}

	state = f.get(webView + "&timeline=1")
	f.patch(state, timelinePositionOp("web:regular", w.UIPlacementTimelineClassIDSupervision, w.UIPlacementTimelinePositionOutside))
	if got := f.read().WebTemplate.Mode; got != w.UIPlacementTemplateCompact {
		t.Fatalf("a timeline write turned the template into %s", got)
	}
	timeline := f.get(webView + "&timeline=1").Layout.Timeline

	receipt := f.patch(f.read(), setVisibility("web:compact", "core/navigation.sidebar-header", "core/navigation.open-split", pinned))
	if fold() != pinned || !webFold() || profile() != expanded || !reflect.DeepEqual(f.get(webView+"&timeline=1").Layout.Timeline, timeline) {
		t.Fatal("the first edit changed the fold or the timeline")
	}
	f.patch(f.read(), w.UIPlacementOp{Op: w.UIPlacementOpUndoGroupedAdoption, Revision: receipt.Layout.Revision})
	if state = f.read(); state.WebTemplate.Mode != w.UIPlacementTemplateCompact || fold() != pinned || profile() != expanded {
		t.Fatalf("undo: mode %s, fold %s", state.WebTemplate.Mode, fold())
	}
}

// A plan on a template is a plan of what the person sees. Selecting only its shared items keeps the template on.
func TestPlansOnATemplate(t *testing.T) {
	f := newTemplateFixture(t)
	files := w.UIPlacementTarget{Scope: "web:regular", RegionID: ConversationHeader, ID: conversationFiles}
	own := f.read()
	f.patch(own, adoptLeaves(own, files, w.UIPlacementLeafBinding), setVisibility(files.Scope, files.RegionID, files.ID, hidden))
	f.switchTo(w.UIPlacementTemplateCompact)
	planQuery := "?scope=web:regular&source=preset&preset=compact_focus&view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"
	plan := func() w.UIPlacementPlan {
		return response[w.UIPlacementPlan](t, uiPlacementRequest(f.mux, http.MethodGet, w.UIPlacementsPlanPath+planQuery, "home-hub", "full", nil), http.StatusOK)
	}
	apply := func(plan w.UIPlacementPlan, keys ...string) {
		f.patch(f.read(), w.UIPlacementOp{Op: w.UIPlacementOpApplyPlan, Revision: plan.Revision, PlanDigest: plan.PlanDigest, Scope: plan.Scope, Source: &plan.Source, Selected: keys})
	}
	state := f.read()
	f.patch(state, adoptLeaves(state, w.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity}, w.UIPlacementLeafBinding),
		setVisibility("global", messageProcessBlocks, messageBackgroundActivity, pinned))
	first := plan()
	var shared, web []string
	for _, change := range first.Changes {
		if change.WriteScope == "web:regular" {
			web = append(web, change.Key)
		} else {
			shared = append(shared, change.Key)
		}
		if change.ID == "core/navigation.sidebar-agents-counts" {
			t.Errorf("the plan offers %s, which Compact already hides", change.Key)
		}
	}
	if len(shared) != 1 || len(web) == 0 {
		t.Fatalf("shared %v, web %v", shared, web)
	}
	apply(first, shared...)
	if diff := difference(arrangement(f.read().Resolved), templateArrangement(w.UIPlacementTemplateCompact)); diff != "" || f.read().WebTemplate.Mode != w.UIPlacementTemplateCompact {
		t.Fatalf("a shared item left the template:\n%s", diff)
	}
	if !f.read().WebTemplate.HasCustom {
		t.Fatal("a shared item lost the custom arrangement")
	}
	image := f.raw()
	apply(plan(), web...)
	state = f.read()
	if state.WebTemplate.Mode != w.UIPlacementTemplateCustom || !state.WebTemplate.HasPreviousCustom {
		t.Fatalf("after applying Web items = %+v", state.WebTemplate)
	}
	f.patch(state, w.UIPlacementOp{Op: w.UIPlacementOpUndoGroupedAdoption, Revision: state.Layout.Revision})
	got, want := withoutRevision(t, f.raw()), withoutRevision(t, image)
	delete(want, "protected_undo")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("undo restored\n%s\nwant\n%s", f.raw(), image)
	}
}

// The settings tool reads and edits the same arrangement the page shows.
func TestSettingsToolEditsWhatATemplateShows(t *testing.T) {
	f := newTemplateFixture(t)
	f.switchTo(w.UIPlacementTemplateCompact)
	setting := NewSetting("carrier", func(context.Context) w.Hello {
		return w.Hello{UIPlacementsOwner: w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "home-hub", ManagerID: "carrier"}}
	}, func() Store { return f.store }, func(context.Context, w.UIPlacementInvalidation) {})
	proposal, err := setting.Prepare(t.Context(), "set", json.RawMessage(`{"operations":[{"op":"set_visibility","target":{"scope":"web:regular","region_id":"core/conversation.chrome","id":"core/conversation.goal-bar"},"visibility":"pinned"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(proposal.changes) != 1 {
		t.Fatalf("the approval lists %d changes, want the one asked for", len(proposal.changes))
	}
	if _, err := proposal.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := templateArrangement(w.UIPlacementTemplateCompact)
	want["web:regular core/conversation.chrome  core/conversation.goal-bar"] = shownLeaf{Visibility: pinned}
	if diff := difference(arrangement(f.read().Resolved), want); diff != "" {
		t.Fatalf("the tool's edit:\n%s", diff)
	}
}
