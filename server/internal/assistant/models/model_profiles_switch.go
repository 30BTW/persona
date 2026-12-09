package models

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ---- switching ----

// modelProfileSwitch is what applyModelProfile and rollbackModelProfile did.
type modelProfileSwitch struct {
	From, To string
	Changed  []string
}

// ModelProfileApproval is a dry-run's exact display and expected catalog
// revision. A non-nil preview makes the locked switch/rollback plan read-only.
type ModelProfileApproval struct {
	Revision int64  `json:"-"`
	Display  string `json:"-"`
}

type modelProfileDisplayChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// ApplyModelProfile switches to profile id: every category it sets is checked as a save in Settings › Model
// configuration would check it, then all of it, the launcher fields, what they replace (the rollback) and the history
// are written in one transaction. Nothing is written when anything fails. A switch to the profile already in use
// that changes nothing keeps the rollback as it was.
func (c *Component) ApplyModelProfile(ctx context.Context, id string, by ProfileActor) (modelProfileSwitch, error) {
	c.models.Mu.Lock()
	sw, pushed, err := c.applyModelProfileLocked(ctx, id, by)
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

func (c *Component) applyModelProfileLocked(ctx context.Context, id string, by ProfileActor) (modelProfileSwitch, bool, error) {
	return c.modelProfileSwitchLocked(ctx, id, by, nil)
}

func (c *Component) modelProfileSwitchLocked(ctx context.Context, id string, by ProfileActor, preview *ModelProfileApproval) (modelProfileSwitch, bool, error) {
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	if preview != nil {
		preview.Revision = ps.Revision
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == id })
	if i < 0 {
		return modelProfileSwitch{}, false, ErrModelProfileNotFound
	}
	p := ps.Profiles[i]
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	ctx = WithManagedSnapshot(ctx, stored)
	if p.Purposes, err = c.normalizeProfilePurposes(ctx, p.Purposes, map[string]ModelRecord{}, stored); err != nil {
		return modelProfileSwitch{}, false, err
	}
	// A live role edit can leave a historical supervise tier in the saved profile.
	if err := c.checkModelProfile(ctx, &p, customTierCount(p.Tiers), stored); err != nil {
		return modelProfileSwitch{}, false, err
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	now := time.Now().UTC()
	image := &ModelProfileImage{Profile: state.Active, At: now, Purposes: map[string]assistantwire.ModelBinding{}, Launchers: map[string]LauncherModels{}}
	writes := map[string]any{}
	sw := modelProfileSwitch{From: state.Active, To: id}
	providers := c.ModelProviders(ctx)
	for _, cat := range ModelCategoryIDs {
		b, ok := p.Purposes[cat]
		if !ok {
			continue
		}
		purpose, err := c.ModelPurpose(ctx, cat, providers)
		if err != nil {
			return sw, false, err
		}
		b.ConfigDir = purpose.Override.ConfigDir // where the main chat's new conversations start is not a profile's (#4633)
		if b == purpose.Override {
			continue
		}
		base, _, err := c.ModelBaseline(ctx, purpose)
		if err != nil {
			return sw, false, err
		}
		effective := EffectiveModel(purpose, base, b)
		if body, err := c.TriageInUse(ctx, cat, effective); err != nil {
			return sw, false, err
		} else if body != nil {
			return sw, false, i18n.Err("assistant-model_profiles.err_cannot_run", i18n.Args{"purpose": purpose.Name, "error": body["error"]})
		}
		if b.Effort != "" && purpose.Kind == "api" {
			config, err := c.ApiConfig(ctx, effective)
			if err != nil {
				return sw, false, err
			}
			if !MessagesAPI(config.API) && config.API != "responses" && config.API != "chat" {
				return sw, false, i18n.Err("assistant-models.err_api_effort")
			}
		}
		modelOnly := b
		modelOnly.ConfigDir = ""
		if modelOnly != (assistantwire.ModelBinding{}) {
			if err := c.ValidateModel(ctx, purpose, effective, providers); err != nil {
				return sw, false, i18n.Err("assistant-model_profiles.err_cannot_run", i18n.Args{"purpose": purpose.Name, "error": err})
			}
		}
		beforeBinding := purpose.Override
		if beforeBinding.Provider == "" && beforeBinding.Model != "" {
			if provider := c.migratableProvider(ctx, base.Provider); provider != "" {
				beforeBinding.Provider = provider
			}
		}
		image.Purposes[cat] = beforeBinding
		oldPool := purpose.Pool
		if oldPool == "" && poolPurpose(cat) {
			if rec, err := c.ModelRecord(ctx, cat); err == nil {
				oldPool = rec.Pool
			}
		}
		writes[ModelRecordKey(cat)] = ModelRecord{Revision: purpose.Revision + 1, Binding: b, Pool: oldPool}
		sw.Changed = append(sw.Changed, cat)
	}
	changedLaunchers := false
	for _, name := range slices.Sorted(maps.Keys(p.Launchers)) {
		li := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name })
		if li < 0 {
			return sw, false, i18n.Err("assistant-model_profiles.err_launcher_missing", i18n.Args{"launcher": name})
		}
		if stored[li].ChannelAlias != "" {
			return sw, false, errChannelAlias(stored[li])
		}
		set := p.Launchers[name]
		var before LauncherModels
		was := LauncherModelFields(&before, &stored[li].ManagedLauncher)
		for k, f := range LauncherModelFields(&set, &stored[li].ManagedLauncher) {
			if *f.Set == nil || *f.Launcher == **f.Set {
				continue
			}
			if stored[li].Kind == "api" && f.Name != "model" && **f.Set != "" {
				return sw, false, i18n.Err("assistant-model_profiles.err_launcher_api", i18n.Args{"launcher": name, "field": f.Name})
			}
			*was[k].Set = ProfileValue(*f.Launcher)
			*f.Launcher = **f.Set
			sw.Changed = append(sw.Changed, name+"."+f.Name)
			changedLaunchers = true
		}
		if before != (LauncherModels{}) {
			image.Launchers[name] = before
			stored[li].Updated = now
		}
	}
	if len(sw.Changed) == 0 && state.Active == id {
		// Already in use: keep the rollback from the switch that got here.
		if preview != nil {
			preview.Display = modelProfileApprovalDisplay("switch", "", sw, image, p.Purposes, stored)
			return sw, false, nil
		}
		return sw, false, nil
	}
	if preview != nil {
		preview.Display = modelProfileApprovalDisplay("switch", "", sw, image, p.Purposes, stored)
		return sw, false, nil
	}
	if changedLaunchers {
		writes[LaunchersManagedKey] = persistedLaunchers(stored)
	}
	state.Active, state.At, state.By = id, now, by
	state.RoleRevision++
	state.pushRollback(*image)
	state.record(ModelProfileEvent{At: now, Action: "switch", From: sw.From, To: id, By: by, Changed: sw.Changed})
	writes[ModelProfileStateKey] = state
	if err := c.putModelProfileSettings(ctx, writes); err != nil {
		return sw, false, err
	}
	return sw, changedLaunchers, nil
}

// RollbackModelProfile undoes the most recent switch: what it replaced goes back, and the profile in use before it is
// in use again. Earlier switches stay on the bounded rollback stack so a quick A -> B -> A round trip can still be
// unwound to the pre-switch configuration; rolling back the last remaining point keeps a redo entry.
func (c *Component) RollbackModelProfile(ctx context.Context, by ProfileActor) (modelProfileSwitch, error) {
	return c.rollbackModelProfileTo(ctx, "", by)
}

// rollbackModelProfileTo rolls back atomically to targetID ("" for the latest rollback point), folding any intermediate
// rollback points so the configuration matches the state before targetID's switch.
func (c *Component) rollbackModelProfileTo(ctx context.Context, targetID string, by ProfileActor) (modelProfileSwitch, error) {
	c.models.Mu.Lock()
	sw, pushed, err := c.rollbackModelProfileLocked(ctx, targetID, by)
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

func (c *Component) rollbackModelProfileLocked(ctx context.Context, targetID string, by ProfileActor) (modelProfileSwitch, bool, error) {
	return c.modelProfileRollbackLocked(ctx, targetID, by, nil)
}

func (c *Component) modelProfileRollbackLocked(ctx context.Context, targetID string, by ProfileActor, preview *ModelProfileApproval) (modelProfileSwitch, bool, error) {
	if preview != nil {
		ps, err := c.ModelProfilesLocked(ctx)
		if err != nil {
			return modelProfileSwitch{}, false, err
		}
		preview.Revision = ps.Revision
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	stack := state.RollbackStack()
	idx := findRollbackIndex(stack, targetID)
	if idx < 0 {
		return modelProfileSwitch{}, false, errModelProfileNoRollback
	}
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	ctx = WithManagedSnapshot(ctx, stored)
	prev := composeRollbackImage(stack, idx)
	records := map[string]ModelRecord{}
	if prev.Purposes, err = c.normalizeProfilePurposes(ctx, prev.Purposes, records, stored); err != nil {
		return modelProfileSwitch{}, false, err
	}
	for name := range prev.Launchers {
		if !slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name }) {
			return modelProfileSwitch{}, false, i18n.Err("assistant-model_profiles.err_launcher_missing", i18n.Args{"launcher": name})
		}
	}
	var providers []ModelProvider
	for _, b := range prev.Purposes {
		name, ok := strings.CutPrefix(b.Provider, "launcher.")
		if !ok {
			continue
		}
		if providers == nil {
			providers = c.ModelProviders(ctx)
		}
		if !slices.ContainsFunc(providers, func(p ModelProvider) bool { return p.ID == b.Provider }) {
			return modelProfileSwitch{}, false, i18n.Err("assistant-model_profiles.err_launcher_missing", i18n.Args{"launcher": name})
		}
	}
	now := time.Now().UTC()
	sw := modelProfileSwitch{From: state.Active, To: prev.Profile}
	undo := &ModelProfileImage{Profile: state.Active, At: now, Purposes: map[string]assistantwire.ModelBinding{}, Launchers: map[string]LauncherModels{}}
	writes := map[string]any{}
	for _, cat := range ModelCategoryIDs {
		b, ok := prev.Purposes[cat]
		if !ok {
			continue
		}
		// Restore model choices while preserving the new conversations' profile selected since the switch.
		r, cached := records[cat]
		if !cached {
			r, err = c.ModelRecord(ctx, cat)
			if err != nil {
				return sw, false, err
			}
			records[cat] = r
		}
		b.ConfigDir = r.Binding.ConfigDir
		liveNormalized := r.Binding
		if liveNormalized.Provider == "" && liveNormalized.Model != "" {
			if provider, err := c.resolveLegacyModelProvider(ctx, cat, nil, records, stored); err != nil {
				return sw, false, err
			} else if provider != "" {
				liveNormalized.Provider = provider
			}
		}
		if b == liveNormalized {
			continue
		}
		undo.Purposes[cat] = liveNormalized
		writes[ModelRecordKey(cat)] = ModelRecord{Revision: r.Revision + 1, Binding: b, Pool: r.Pool}
		sw.Changed = append(sw.Changed, cat)
	}
	changedLaunchers := false
	for _, name := range slices.Sorted(maps.Keys(prev.Launchers)) {
		li := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name })
		if li < 0 || stored[li].ChannelAlias != "" {
			continue // gone, or now a channel's alias: its channel keeps its models
		}
		set := prev.Launchers[name]
		var before LauncherModels
		was := LauncherModelFields(&before, &stored[li].ManagedLauncher)
		for k, f := range LauncherModelFields(&set, &stored[li].ManagedLauncher) {
			if *f.Set == nil || *f.Launcher == **f.Set {
				continue
			}
			*was[k].Set = ProfileValue(*f.Launcher)
			*f.Launcher = **f.Set
			sw.Changed = append(sw.Changed, name+"."+f.Name)
			changedLaunchers = true
		}
		if before != (LauncherModels{}) {
			undo.Launchers[name] = before
			stored[li].Updated = now
		}
	}
	if changedLaunchers {
		writes[LaunchersManagedKey] = persistedLaunchers(stored)
	}
	if preview != nil {
		preview.Display = modelProfileApprovalDisplay("rollback", rollbackEntryID(stack[idx]), sw, undo, prev.Purposes, stored)
		return sw, false, nil
	}
	if len(sw.Changed) == 0 && state.Active == prev.Profile {
		return sw, false, nil
	}
	state.Active, state.At, state.By = prev.Profile, now, by
	state.RoleRevision++
	if remaining := slices.Clone(stack[:idx]); len(remaining) > 0 {
		state.SetRollbacks(remaining)
	} else {
		undo.Redo = !prev.Redo
		undo.ID = state.nextRollbackID()
		state.SetRollbacks([]ModelProfileImage{*undo})
	}
	state.record(ModelProfileEvent{At: now, Action: "rollback", From: sw.From, To: sw.To, By: by, Changed: sw.Changed})
	writes[ModelProfileStateKey] = state
	if err := c.putModelProfileSettings(ctx, writes); err != nil {
		return sw, false, err
	}
	return sw, changedLaunchers, nil
}

func modelProfileApprovalDisplay(action, rollbackID string, sw modelProfileSwitch, before *ModelProfileImage, afterPurposes map[string]assistantwire.ModelBinding, stored []StoredLauncher) string {
	changes := make([]modelProfileDisplayChange, 0, len(sw.Changed))
	for _, field := range sw.Changed {
		afterBinding, afterPurpose := afterPurposes[field]
		beforeBinding, beforePurpose := before.Purposes[field]
		if afterPurpose || beforePurpose {
			var a, b any
			if beforePurpose {
				beforeBinding.ConfigDir = ""
				a = beforeBinding
			}
			if afterPurpose {
				afterBinding.ConfigDir = ""
				b = afterBinding
			}
			changes = append(changes, modelProfileDisplayChange{Field: field, Before: a, After: b})
			continue
		}
		dot := strings.LastIndex(field, ".")
		if dot < 0 {
			continue
		}
		name, launcherField := field[:dot], field[dot+1:]
		var after LauncherModels
		if i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name }); i >= 0 {
			for _, f := range LauncherModelFields(&after, &stored[i].ManagedLauncher) {
				*f.Set = ProfileValue(*f.Launcher)
			}
		}
		changes = append(changes, modelProfileDisplayChange{Field: field,
			Before: modelProfileLauncherValue(before.Launchers[name], launcherField),
			After:  modelProfileLauncherValue(after, launcherField)})
	}
	raw, _ := json.Marshal(struct {
		Action     string                      `json:"action"`
		From       string                      `json:"from"`
		To         string                      `json:"to"`
		RollbackID string                      `json:"rollback_id,omitempty"`
		Changes    []modelProfileDisplayChange `json:"changes"`
	}{Action: action, From: sw.From, To: sw.To, RollbackID: rollbackID, Changes: changes})
	return string(raw)
}

func modelProfileLauncherValue(models LauncherModels, field string) any {
	for _, f := range LauncherModelFields(&models, nil) {
		if f.Name == field && *f.Set != nil {
			return **f.Set
		}
	}
	return nil
}

func (c *Component) PrepareModelProfileSwitch(ctx context.Context, id string) (ModelProfileApproval, error) {
	var approval ModelProfileApproval
	if strings.TrimSpace(id) == "" {
		return approval, fmt.Errorf("id is required; use model_profiles_list")
	}
	c.models.Mu.Lock()
	_, _, err := c.modelProfileSwitchLocked(ctx, id, ProfileActor{Kind: "assistant"}, &approval)
	c.models.Mu.Unlock()
	return approval, err
}

func (c *Component) PrepareModelProfileRollback(ctx context.Context) (ModelProfileApproval, error) {
	var approval ModelProfileApproval
	c.models.Mu.Lock()
	_, _, err := c.modelProfileRollbackLocked(ctx, "", ProfileActor{Kind: "assistant"}, &approval)
	c.models.Mu.Unlock()
	return approval, err
}

// modelProfileApprovalMatches: the approval prepared now is the one the owner's batch card showed, its revision and
// display.
func modelProfileApprovalMatches(fresh ModelProfileApproval, revision *int64, display string) bool {
	return revision != nil && fresh.Revision == *revision && display != "" && fresh.Display == display
}

func (c *Component) ApplyApprovedModelProfileSwitch(ctx context.Context, id string, by ProfileActor, revision *int64, display string) (modelProfileSwitch, error) {
	c.models.Mu.Lock()
	var fresh ModelProfileApproval
	_, _, err := c.modelProfileSwitchLocked(ctx, id, by, &fresh)
	if err == nil && !modelProfileApprovalMatches(fresh, revision, display) {
		err = fmt.Errorf("the model profile switch changed after the batch card was shown: %w", approvalops.ErrStale)
	}
	var sw modelProfileSwitch
	pushed := false
	if err == nil {
		sw, pushed, err = c.applyModelProfileLocked(ctx, id, by)
	}
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

func (c *Component) ApplyApprovedModelProfileRollback(ctx context.Context, by ProfileActor, revision *int64, display string) (modelProfileSwitch, error) {
	c.models.Mu.Lock()
	var fresh ModelProfileApproval
	_, _, err := c.modelProfileRollbackLocked(ctx, "", by, &fresh)
	if err == nil && !modelProfileApprovalMatches(fresh, revision, display) {
		err = fmt.Errorf("the model profile rollback changed after the batch card was shown: %w", approvalops.ErrStale)
	}
	var sw modelProfileSwitch
	pushed := false
	if err == nil {
		sw, pushed, err = c.rollbackModelProfileLocked(ctx, "", by)
	}
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

// modelProfileSwitched tells everyone after a switch or rollback: the nodes get the launchers (when their fields
// changed), the next message to the assistant a new snapshot, the apps an event.
func (c *Component) modelProfileSwitched(ctx context.Context, sw modelProfileSwitch, launchers bool) {
	if launchers {
		c.PushManaged(context.WithoutCancel(ctx), "")
	}
	c.host.ProfileChanged(ctx)
	c.ProfileEvent(ctx, sw.To)
}

// ProfileEvent tells the apps the profiles changed (a switch, a rollback, an edit): they read them again.
func (c *Component) ProfileEvent(ctx context.Context, active string) {
	c.host.Event(ctx, map[string]any{"type": "model_profile", "active": active})
}
