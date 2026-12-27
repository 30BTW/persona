package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PublicOwner returns the public layout owner and its settings key only when manager owns the Hub's public UI
// placements record. Non-public-owner managers return ok=false and never touch the public layout row.
func PublicOwner(hello assistantwire.Hello, manager string) (assistantwire.UIPlacementOwnerRef, string, bool) {
	owner := hello.UIPlacementsOwner
	if owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || owner.HubScope == "" || owner.ManagerID.String() != manager {
		return assistantwire.UIPlacementOwnerRef{}, "", false
	}
	return owner, settingKey(owner), true
}

// ResolveLegacyFoldFor returns the effective legacy fold boolean for manager. Non-public-owner managers return
// profileFold untouched without reading the public layout row.
func ResolveLegacyFoldFor(ctx context.Context, hello assistantwire.Hello, manager string, st Store, profileFold bool) bool {
	if _, key, ok := PublicOwner(hello, manager); ok {
		return ResolveLegacyFold(ctx, st, key, profileFold)
	}
	return profileFold
}

// BackgroundFoldLoader returns the adopted-fold loader callback for settings.PrepareBackgroundFoldSetting.
func BackgroundFoldLoader[T any](
	hello assistantwire.Hello,
	manager string,
	st Store,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
	build func(adopted, unchanged, before, after bool) T,
) func(context.Context, func(string) json.RawMessage) (T, error) {
	return func(ctx context.Context, snap func(string) json.RawMessage) (T, error) {
		t, _, err := LoadAndPrepareLegacyFoldTool(ctx, hello, manager, st, snap, profileFold, raw, auto)
		return build(t.Adopted(), t.Unchanged(), t.Before(), t.After()), err
	}
}

// ResolveLegacyFold returns the effective legacy fold boolean for the public owner. Before timeline takeover,
// profileFold wins; after takeover, the boolean is derived from the adopted timeline (with mirrored_fold rollback
// reconciliation applied in memory).
func ResolveLegacyFold(ctx context.Context, st Store, layoutKey string, profileFold bool) bool {
	if st == nil || layoutKey == "" {
		return profileFold
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, layoutKey, &raw)
	if err != nil || !found || len(raw) == 0 {
		return profileFold
	}
	rec, err := uiplacementsadapt.ReconcileTimelineFold(
		uiplacementsadapt.Record{Stored: raw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
	)
	if err != nil || !rec.TimelineAdopted || rec.TargetFold == nil {
		return profileFold
	}
	return *rec.TargetFold
}

// LegacyFoldPlan is the result of applying the single legacy fold write rule to a stored public layout row.
type LegacyFoldPlan struct {
	adopted      bool
	changed      bool
	diverged     bool
	derivedFold  bool
	layoutKey    string
	stored       json.RawMessage
	invalidation assistantwire.UIPlacementInvalidation
}

func (p LegacyFoldPlan) Adopted() bool                                       { return p.adopted }
func (p LegacyFoldPlan) Changed() bool                                       { return p.changed }
func (p LegacyFoldPlan) DerivedFold() bool                                   { return p.derivedFold }
func (p LegacyFoldPlan) Stored() json.RawMessage                             { return p.stored }
func (p LegacyFoldPlan) Invalidation() assistantwire.UIPlacementInvalidation { return p.invalidation }

// PlanLegacyFoldWrite applies the unified legacy fold rule to layoutRaw: before takeover Adopted=false; after
// takeover a same-value write leaves the timeline untouched (Changed=false), while a different value moves all seven
// historical fold classes in global scope and keeps narrower scopes intact (Changed=true).
func PlanLegacyFoldWrite(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	targetFold bool,
) (LegacyFoldPlan, error) {
	nextRev := newRevision()
	updated, err := uiplacementsadapt.ApplyLegacyFold(
		uiplacementsadapt.Record{Stored: layoutRaw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
		targetFold,
		nextRev,
	)
	if err != nil {
		return LegacyFoldPlan{}, err
	}
	derived := targetFold
	if updated.TargetFold != nil {
		derived = *updated.TargetFold
	}
	plan := LegacyFoldPlan{
		adopted:     updated.TimelineAdopted,
		changed:     updated.TimelineChanged,
		diverged:    updated.TimelineDiverged,
		derivedFold: derived,
		layoutKey:   settingKey(owner),
		stored:      updated.Stored,
	}
	if updated.TimelineChanged {
		plan.invalidation = assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: nextRev, Scopes: updated.Scopes,
		}
	}
	return plan, nil
}

// LegacyFoldToolPlan describes a validated persona_settings change to assistant.main_background_folded after takeover.
type LegacyFoldToolPlan struct {
	adopted   bool
	unchanged bool
	before    bool
	after     bool
	layout    LegacyFoldPlan
	layoutRaw json.RawMessage
}

func (p LegacyFoldToolPlan) Adopted() bool              { return p.adopted }
func (p LegacyFoldToolPlan) Unchanged() bool            { return p.unchanged }
func (p LegacyFoldToolPlan) Before() bool               { return p.before }
func (p LegacyFoldToolPlan) After() bool                { return p.after }
func (p LegacyFoldToolPlan) Layout() LegacyFoldPlan     { return p.layout }
func (p LegacyFoldToolPlan) LayoutRaw() json.RawMessage { return p.layoutRaw }

// PrepareLegacyFoldTool validates a persona_settings write to assistant.main_background_folded against an adopted
// timeline row. When the timeline is unadopted, Adopted=false and the caller falls back to its legacy bool path.
func PrepareLegacyFoldTool(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, error) {
	reconciled, err := uiplacementsadapt.ReconcileTimelineFold(
		uiplacementsadapt.Record{Stored: layoutRaw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
	)
	if err != nil {
		return LegacyFoldToolPlan{}, err
	}
	if !reconciled.TimelineAdopted {
		return LegacyFoldToolPlan{adopted: false}, nil
	}
	var next *bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return LegacyFoldToolPlan{adopted: true}, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool)
	}
	after := true
	if next != nil {
		after = *next
	}
	before := profileFold
	if reconciled.TargetFold != nil {
		before = *reconciled.TargetFold
	}
	if after == before && !reconciled.TimelineDiverged {
		return LegacyFoldToolPlan{adopted: true, unchanged: true, before: before, after: after}, nil
	}
	plan, err := PlanLegacyFoldWrite(layoutRaw, owner, profileFold, after)
	if err != nil {
		return LegacyFoldToolPlan{adopted: true}, err
	}
	return LegacyFoldToolPlan{
		adopted:   true,
		before:    before,
		after:     plan.derivedFold,
		layout:    plan,
		layoutRaw: layoutRaw,
	}, nil
}

// ApplyProfileLegacyFold executes the single unified legacy fold write rule inside a profile edit transaction.
// It updates *currentPtr in place, stages the updated layout row when needed, and returns an optional post-commit
// invalidation callback.
func ApplyProfileLegacyFold(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	readGuarded func(context.Context, string, any) error,
	stage func(string, any),
	publish func(context.Context, assistantwire.UIPlacementInvalidation),
	currentPtr **bool,
	target *bool,
) (func(context.Context), error) {
	owner, key, ok := PublicOwner(hello, manager)
	if !ok || readGuarded == nil {
		*currentPtr = target
		return nil, nil
	}
	var raw json.RawMessage
	if err := readGuarded(ctx, key, &raw); err != nil {
		return nil, err
	}
	profileFold := *currentPtr == nil || **currentPtr
	wantFold := target == nil || *target
	plan, err := PlanLegacyFoldWrite(raw, owner, profileFold, wantFold)
	if err != nil {
		return nil, err
	}
	if !plan.adopted {
		*currentPtr = target
		return nil, nil
	}
	derived := plan.derivedFold
	*currentPtr = &derived
	if !plan.changed {
		return nil, nil
	}
	stage(key, plan.stored)
	return func(ctx context.Context) { publish(ctx, plan.invalidation) }, nil
}

// LoadAndPrepareLegacyFoldTool loads the public layout row (preferring a batch snapshot if present) and runs
// PrepareLegacyFoldTool for assistant.main_background_folded.
func LoadAndPrepareLegacyFoldTool(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	st Store,
	snap func(string) json.RawMessage,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, string, error) {
	owner, key, ok := PublicOwner(hello, manager)
	if !ok || st == nil {
		return LegacyFoldToolPlan{}, "", nil
	}
	layoutRaw := snap(key)
	if len(layoutRaw) == 0 {
		if _, err := st.Setting(ctx, key, &layoutRaw); err != nil {
			return LegacyFoldToolPlan{}, key, err
		}
	}
	plan, err := PrepareLegacyFoldTool(layoutRaw, owner, profileFold, raw, auto)
	return plan, key, err
}
