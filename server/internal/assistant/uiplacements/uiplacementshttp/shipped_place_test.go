package uiplacementshttp

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// shippedControl is a control its client released visible while the catalog recommends it hidden.
type shippedControl struct {
	region w.UIPlacementRegionID
	id     w.UIPlacementID
}

// shippedControls has two controls of one region per client, in released order. Every client offers them at both sizes.
var shippedControls = map[w.UIPlacementHost][2]shippedControl{
	"web":     {{"core/tasks.detail-toolbar", "core/tasks.split"}, {"core/tasks.detail-toolbar", "core/tasks.merge"}},
	"android": {{"core/agents.row-menu", "core/agents.row-share"}, {"core/agents.row-menu", "core/agents.row-fork"}},
	"ios":     {{"core/composer.actions", "core/composer.camera"}, {"core/composer.actions", "core/composer.scan-document"}},
	"harmony": {{"core/tasks.board-toolbar", "core/tasks.create"}, {"core/tasks.board-toolbar", "core/tasks.board-refresh"}},
}

func eachShippedScope(t *testing.T, run func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost)) {
	for _, host := range []w.UIPlacementHost{"web", "android", "ios", "harmony"} {
		for _, form := range []string{"compact", "regular"} {
			scope := w.UIPlacementScope(string(host) + ":" + form)
			t.Run(scope.String(), func(t *testing.T) { run(t, scope, host) })
		}
	}
}

const shippedView = "?view=" + w.CapabilityUIPlacementsEntryPresentationV1 + "&composer_slots=1"

func (f *templateFixture) readFor(host w.UIPlacementHost) w.UIPlacementState {
	f.t.Helper()
	return f.get(shippedView + "&resolved=" + string(host))
}

// places lists what every mount of a scope shows for one control.
func places(t *testing.T, state w.UIPlacementState, scope w.UIPlacementScope, control shippedControl) map[w.UIPlacementMountID]w.UIPlacementVisibility {
	t.Helper()
	shown := map[w.UIPlacementMountID]w.UIPlacementVisibility{}
	for _, bucket := range state.Resolved {
		if bucket.Scope != scope || bucket.RegionID != control.region {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == control.id {
				shown[bucket.Mount] = entry.Visibility
			}
		}
	}
	if len(shown) == 0 {
		t.Fatalf("%s does not resolve %s", scope, control.id)
	}
	return shown
}

func (f *templateFixture) recommendationPlan(scope w.UIPlacementScope) w.UIPlacementPlan {
	f.t.Helper()
	return response[w.UIPlacementPlan](f.t, uiPlacementRequest(f.mux, "GET",
		w.UIPlacementsPlanPath+"?scope="+scope.String()+"&source=recommendation&"+strings.TrimPrefix(shippedView, "?"), "home-hub", "full", nil), 200)
}

func planned(plan w.UIPlacementPlan, id w.UIPlacementID) []w.UIPlacementPlanChange {
	return slices.DeleteFunc(slices.Clone(plan.Changes), func(change w.UIPlacementPlanChange) bool { return change.ID != id })
}

func (f *templateFixture) applyAll(plan w.UIPlacementPlan) {
	f.t.Helper()
	op := w.UIPlacementOp{Op: w.UIPlacementOpApplyPlan, Revision: plan.Revision, PlanDigest: plan.PlanDigest, Scope: plan.Scope, Source: &plan.Source}
	for _, change := range plan.Changes {
		op.Selected = append(op.Selected, change.Key)
	}
	for _, change := range plan.TimelineChanges {
		op.Selected = append(op.Selected, change.Key)
	}
	f.patch(f.get(shippedView), op)
}

func targetOf(scope w.UIPlacementScope, control shippedControl) w.UIPlacementTarget {
	return w.UIPlacementTarget{Scope: scope, RegionID: control.region, ID: control.id}
}

// hide sends what every client sends for the first Hide: Web saveDisplayEdits and buildEntryDestinationOps, Android
// UIPlacementVisibilityEdit(adoptBinding), Apple UIPlacementReader.edit and HarmonyOS placementVisibilityPatch.
func (f *templateFixture) hide(host w.UIPlacementHost, target w.UIPlacementTarget) {
	f.t.Helper()
	state := f.readFor(host)
	f.patch(state, adoptLeaves(state, target, w.UIPlacementLeafBinding), setVisibility(target.Scope, target.RegionID, target.ID, hidden))
}

// restore sends what every client sends for Restore default.
func (f *templateFixture) restore(host w.UIPlacementHost, target w.UIPlacementTarget) {
	f.t.Helper()
	f.patch(f.readFor(host), w.UIPlacementOp{Op: w.UIPlacementOpClearOverride, Target: &target, Leaf: w.UIPlacementLeafVisibility})
}

func TestRestoringAHiddenControlReturnsItToItsShippedPlace(t *testing.T) {
	check := func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost, control shippedControl) {
		f := newTemplateFixture(t)
		target := targetOf(scope, control)
		shipped := places(t, f.readFor(host), scope, control)
		before := f.recommendationPlan(scope)

		f.hide(host, target)
		for mount, visibility := range places(t, f.readFor(host), scope, control) {
			if visibility != hidden {
				t.Fatalf("hidden control shows as %q at mount %q", visibility, mount)
			}
		}
		f.restore(host, target)
		restored := f.readFor(host)
		if got := places(t, restored, scope, control); !reflect.DeepEqual(got, shipped) {
			t.Fatalf("restored to %v, shipped as %v", got, shipped)
		}

		plan := f.recommendationPlan(scope)
		if changes := planned(plan, control.id); len(changes) != 0 {
			t.Fatalf("the plan offers to change the restored control: %+v", changes)
		}
		if !reflect.DeepEqual(plan.Changes, before.Changes) {
			t.Fatalf("the plan offers\n%+v\nbefore the control was touched\n%+v", plan.Changes, before.Changes)
		}
		f.applyAll(plan)
		if got := places(t, f.readFor(host), scope, control); !reflect.DeepEqual(got, shipped) {
			t.Fatalf("adopting everything offered left %v, shipped as %v", got, shipped)
		}
	}
	eachShippedScope(t, func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost) {
		for _, control := range shippedControls[host] {
			t.Run(control.id.String(), func(t *testing.T) { check(t, scope, host, control) })
		}
	})
	// Web releases this one pinned on the desktop toolbar and hidden at the other two mounts.
	for _, scope := range webScopesForTest {
		t.Run(scope.String()+" per mount", func(t *testing.T) {
			check(t, scope, "web", shippedControl{"core/message.more", "core/message.promote-side-question"})
		})
	}
}

var webScopesForTest = []w.UIPlacementScope{"web:compact", "web:regular"}

// A move accepts the bindings it needs and says nothing about visibility.
func TestMovingAShippedControlKeepsItVisible(t *testing.T) {
	eachShippedScope(t, func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost) {
		f := newTemplateFixture(t)
		first, second := shippedControls[host][0], shippedControls[host][1]
		state := f.readFor(host)
		wantFirst, wantSecond := places(t, state, scope, first), places(t, state, scope, second)
		moved, anchor := targetOf(scope, second), targetOf(scope, first)
		adopt := adoptLeaves(state, moved, w.UIPlacementLeafBinding)
		adopt.Confirmed = append(adopt.Confirmed, w.UIPlacementConfirmation{Target: anchor, Leaf: w.UIPlacementLeafBinding})
		f.patch(state, adopt, w.UIPlacementOp{Op: w.UIPlacementOpMoveBefore, Target: &moved, BeforeID: anchor.ID})

		state = f.readFor(host)
		if got := places(t, state, scope, first); !reflect.DeepEqual(got, wantFirst) {
			t.Fatalf("the anchor shows as %v, want %v", got, wantFirst)
		}
		if got := places(t, state, scope, second); !reflect.DeepEqual(got, wantSecond) {
			t.Fatalf("the moved control shows as %v, want %v", got, wantSecond)
		}
		// Clients that read effective instead of resolved must see the same order and places.
		check := func(from string, ids []w.UIPlacementID) {
			if slices.Index(ids, second.id) < 0 || slices.Index(ids, second.id) > slices.Index(ids, first.id) {
				t.Fatalf("%s orders %v, want %s before %s", from, ids, second.id, first.id)
			}
		}
		for _, bucket := range state.Resolved {
			if bucket.Scope == scope && bucket.RegionID == first.region {
				var ids []w.UIPlacementID
				for _, entry := range bucket.Entries {
					ids = append(ids, entry.ID)
				}
				check("resolved", ids)
			}
		}
		effective := composerBucket(state.Effective, scope, first.region)
		var ids []w.UIPlacementID
		for _, entry := range effective.Entries {
			ids = append(ids, entry.ID)
		}
		check("effective", ids)
		if got := composerEntry(effective, second.id).Visibility; got != wantSecond[""] {
			t.Fatalf("effective shows the moved control as %q, want %q", got, wantSecond[""])
		}
		if changes := append(planned(f.recommendationPlan(scope), first.id), planned(f.recommendationPlan(scope), second.id)...); len(changes) != 0 {
			t.Fatalf("the plan offers to hide a moved control: %+v", changes)
		}
	})
}

// Confirming the visibility is a choice of the recommendation itself. It is also exactly the row an older build stored
// for a binding alone, so this pins what Restore default does for controls hidden before this rule.
func TestConfirmedRecommendedVisibilityStaysHidden(t *testing.T) {
	eachShippedScope(t, func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost) {
		control := shippedControls[host][0]
		target := targetOf(scope, control)
		for name, leaves := range map[string][]w.UIPlacementLeaf{
			"binding first":    {w.UIPlacementLeafBinding, w.UIPlacementLeafVisibility},
			"binding repeated": {w.UIPlacementLeafBinding, w.UIPlacementLeafVisibility, w.UIPlacementLeafBinding},
		} {
			t.Run(name, func(t *testing.T) {
				f := newTemplateFixture(t)
				state := f.readFor(host)
				f.patch(state, adoptLeaves(state, target, leaves...))
				expect := func(when string, want w.UIPlacementVisibility) {
					t.Helper()
					if got := resolvedAt(t, f.readFor(host).Resolved, scope, control.region, control.id).Visibility; got != want {
						t.Fatalf("%s: %q, want %q", when, got, want)
					}
				}
				expect("confirmed", hidden)
				// Accepting the binding again, as an edit from a stale screen does, keeps the confirmed value.
				state = f.readFor(host)
				f.patch(state, adoptLeaves(state, target, w.UIPlacementLeafBinding), setVisibility(scope, control.region, control.id, pinned))
				expect("shown by hand", pinned)
				changes := planned(f.recommendationPlan(scope), control.id)
				if len(changes) != 1 || changes[0].State != w.UIPlacementPlanChangeStateOverrides || changes[0].Target.Visibility != hidden {
					t.Fatalf("a control shown by hand must still be offered the recommendation: %+v", changes)
				}
				f.restore(host, target)
				expect("restored", hidden)
			})
		}
	})
}

func TestUndoOfABindingAdoptionPutsTheRowBack(t *testing.T) {
	eachShippedScope(t, func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost) {
		f := newTemplateFixture(t)
		before := f.readFor(host)
		f.hide(host, targetOf(scope, shippedControls[host][0]))
		state := f.readFor(host)
		f.patch(state, w.UIPlacementOp{Op: w.UIPlacementOpUndoGroupedAdoption, Revision: state.Layout.Revision})
		after := f.readFor(host)
		after.Layout.Revision = before.Layout.Revision
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("undo left\n%s\nwant\n%s", encode(t, after), encode(t, before))
		}
	})
}

func TestRestoringOnATemplateReturnsToTheTemplate(t *testing.T) {
	for _, template := range []w.UIPlacementTemplate{w.UIPlacementTemplateStandard, w.UIPlacementTemplateCompact} {
		for _, scope := range webScopesForTest {
			t.Run(string(template)+" "+scope.String(), func(t *testing.T) {
				f := newTemplateFixture(t)
				target := targetOf(scope, shippedControls["web"][0])
				want := arrangement(f.switchTo(template).Resolved)
				f.hide("web", target)
				if state := f.read(); state.WebTemplate.Mode != w.UIPlacementTemplateCustom {
					t.Fatalf("hiding a control stayed on %q", state.WebTemplate.Mode)
				}
				f.restore("web", target)
				if diff := difference(arrangement(f.read().Resolved), want); diff != "" {
					t.Fatalf("restoring the control:\n%s", diff)
				}
				f.switchTo(w.UIPlacementTemplateCompact)
				if diff := difference(arrangement(f.switchTo(template).Resolved), want); diff != "" {
					t.Fatalf("coming back to the template:\n%s", diff)
				}
			})
		}
	}
}

// The settings tool adopts bindings on its own (setting_ops.go) and reports only what the effective layout shows.
func TestSettingsToolKeepsShippedControls(t *testing.T) {
	eachShippedScope(t, func(t *testing.T, scope w.UIPlacementScope, host w.UIPlacementHost) {
		f := newTemplateFixture(t)
		setting := f.settingsTool()
		apply := func(action string, value any) {
			t.Helper()
			applySetting(t, setting, action, value)
		}
		first, second := shippedControls[host][0], shippedControls[host][1]
		state := f.readFor(host)
		wantFirst, wantSecond := places(t, state, scope, first), places(t, state, scope, second)
		expect := func(when string) {
			t.Helper()
			state := f.readFor(host)
			if a, b := places(t, state, scope, first), places(t, state, scope, second); !reflect.DeepEqual(a, wantFirst) || !reflect.DeepEqual(b, wantSecond) {
				t.Fatalf("%s: %v and %v, want %v and %v", when, a, b, wantFirst, wantSecond)
			}
		}
		moved := targetOf(scope, second)
		apply("set", map[string]any{"operations": []w.UIPlacementOp{{Op: w.UIPlacementOpMoveBefore, Target: &moved, BeforeID: first.id}}})
		expect("moved")
		apply("set", map[string]any{"operations": []w.UIPlacementOp{setVisibility(scope, first.region, first.id, hidden)}})
		if got := resolvedAt(t, f.readFor(host).Resolved, scope, first.region, first.id).Visibility; got != hidden {
			t.Fatalf("hidden by the tool, shows as %q", got)
		}
		apply("reset", targetOf(scope, first))
		expect("reset")
	})
}

// Hiding everywhere and resetting goes back to what each client released.
func TestSharedScopeRestoreFollowsEveryClient(t *testing.T) {
	f := newTemplateFixture(t)
	control := shippedControl{"core/conversation.header-overflow", "core/conversation.review-session"}
	hosts := []w.UIPlacementHost{"web", "android", "harmony"}
	want := map[w.UIPlacementHost][]w.UIPlacementResolvedBucket{}
	for _, host := range hosts {
		want[host] = f.readFor(host).Resolved
	}
	f.hide("web", targetOf("global", control))
	if got := places(t, f.readFor("web"), "web:regular", control)[""]; got != hidden {
		t.Fatalf("hidden everywhere, Web shows %q", got)
	}
	f.restore("web", targetOf("global", control))
	for _, host := range hosts {
		if diff := difference(arrangement(f.readFor(host).Resolved), arrangement(want[host])); diff != "" {
			t.Fatalf("%s:\n%s", host, diff)
		}
	}
	for _, scope := range slices.Concat(sharedScopes, []w.UIPlacementScope{"web:regular", "android:regular", "harmony:compact"}) {
		if got := composerEntry(composerBucket(f.get(shippedView).Effective, scope, control.region), control.id).Visibility; got != more {
			t.Errorf("effective at %s shows the restored control as %q, want %q", scope, got, more)
		}
	}
}

// The settings tool reads and compares effective, so a control it moves, hides or resets in a shared scope must stay there.
func TestSettingsToolMovesShippedControlsInASharedScope(t *testing.T) {
	for _, scope := range sharedScopes {
		t.Run(scope.String(), func(t *testing.T) {
			f := newTemplateFixture(t)
			setting := f.settingsTool()
			region := w.UIPlacementRegionID("core/conversation.header-overflow")
			moved, anchor := w.UIPlacementID("core/conversation.review-session"), w.UIPlacementID("core/conversation.mark-seen")
			target := w.UIPlacementTarget{Scope: scope, RegionID: region, ID: moved}
			want := map[w.UIPlacementHost]map[string]any{}
			for _, host := range []w.UIPlacementHost{"web", "android", "harmony"} {
				want[host] = visibilities(f.readFor(host).Resolved)
			}
			expect := func(when string, visibility w.UIPlacementVisibility) {
				t.Helper()
				bucket := composerBucket(f.get(shippedView).Effective, scope, region)
				at := func(id w.UIPlacementID) int {
					return slices.IndexFunc(bucket.Entries, func(entry w.UIPlacementEntry) bool { return entry.ID == id })
				}
				if at(moved) < 0 || at(anchor) < 0 || at(moved) > at(anchor) || composerEntry(bucket, moved).Visibility != visibility {
					t.Fatalf("%s: effective at %s is %+v, want %s as %q before %s", when, scope, bucket.Entries, moved, visibility, anchor)
				}
			}
			applySetting(t, setting, "set", map[string]any{"operations": []w.UIPlacementOp{{Op: w.UIPlacementOpMoveBefore, Target: &target, BeforeID: anchor}}})
			expect("moved", more)
			for host, shown := range want {
				if diff := difference(visibilities(f.readFor(host).Resolved), shown); diff != "" {
					t.Fatalf("the move changed what %s shows:\n%s", host, diff)
				}
			}
			applySetting(t, setting, "set", map[string]any{"operations": []w.UIPlacementOp{setVisibility(scope, region, moved, hidden)}})
			expect("hidden", hidden)
			applySetting(t, setting, "reset", target)
			if got := composerEntry(composerBucket(f.get(shippedView).Effective, scope, region), moved).Visibility; got != more {
				t.Fatalf("reset: effective at %s shows %q, want %q", scope, got, more)
			}
			for host, shown := range want {
				if diff := difference(visibilities(f.readFor(host).Resolved), shown); diff != "" {
					t.Fatalf("the reset changed what %s shows:\n%s", host, diff)
				}
			}
		})
	}
}

// Web releases this one in the context menu only. The tool must see that hiding and resetting it is a change.
func TestSettingsToolResetsAControlShownAtOneMount(t *testing.T) {
	for _, scope := range webScopesForTest {
		t.Run(scope.String(), func(t *testing.T) {
			f := newTemplateFixture(t)
			setting := f.settingsTool()
			control := shippedControl{"core/message.more", "core/message.pick-for-forward"}
			shipped := places(t, f.readFor("web"), scope, control)
			applySetting(t, setting, "set", map[string]any{"operations": []w.UIPlacementOp{setVisibility(scope, control.region, control.id, hidden)}})
			applySetting(t, setting, "reset", targetOf(scope, control))
			if got := places(t, f.readFor("web"), scope, control); !reflect.DeepEqual(got, shipped) {
				t.Fatalf("reset to %v, shipped as %v", got, shipped)
			}
		})
	}
}

func (f *templateFixture) settingsTool() Setting {
	return NewSetting("carrier", func(context.Context) w.Hello {
		return w.Hello{UIPlacementsOwner: w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "home-hub", ManagerID: "carrier"}}
	}, func() Store { return f.store }, func(context.Context, w.UIPlacementInvalidation) {})
}

func applySetting(t *testing.T, setting Setting, action string, value any) {
	t.Helper()
	proposal, err := setting.Prepare(t.Context(), action, json.RawMessage(encode(t, value)))
	if err != nil {
		t.Fatal(err)
	}
	if proposal == nil {
		t.Fatalf("%s %s was taken for no change", action, encode(t, value))
	}
	if _, err := proposal.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func visibilities(buckets []w.UIPlacementResolvedBucket) map[string]any {
	shown := map[string]any{}
	for _, bucket := range buckets {
		for _, entry := range bucket.Entries {
			shown[bucket.Scope.String()+" "+bucket.RegionID.String()+" "+bucket.Mount.String()+" "+entry.ID.String()] = entry.Visibility
		}
	}
	return shown
}

// The background activity fold is released hidden, so accepting it still stores the recommendation the bridge syncs.
func TestBackgroundActivityAdoptionStillStoresItsValue(t *testing.T) {
	f := newTemplateFixture(t)
	target := w.UIPlacementTarget{Scope: "global", RegionID: messageProcessBlocks, ID: messageBackgroundActivity}
	folded := func() bool {
		raw, _ := f.store.Raw(backgroundActivityProfileKey)
		return BackgroundFoldedFromProfileJSON(raw)
	}
	state := f.get(shippedView)
	f.patch(state, adoptLeaves(state, target, w.UIPlacementLeafBinding), setVisibility(target.Scope, target.RegionID, target.ID, pinned))
	if folded() {
		t.Fatal("showing background activity left it folded")
	}
	stored := composerEntry(composerBucket(f.get(shippedView).Layout.Baseline, "global", messageProcessBlocks), messageBackgroundActivity)
	if stored.Visibility != hidden {
		t.Fatalf("the accepted value is %q, want %q", stored.Visibility, hidden)
	}
	f.restore("web", target)
	if !folded() {
		t.Fatal("restoring background activity left it expanded")
	}
}
