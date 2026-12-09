package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const modelProfileBindingsKey = "model_profiles.bindings"

// modelProfileBindingsInput is persona_settings model_profiles.bindings' set value. Each purpose replaces that whole
// binding; null or {} restores inheritance on the next switch. Launcher entries patch individual fields: omitted keeps
// the profile's field, while null or "" clears it to the launcher's default on the next switch (the main model cannot
// be cleared). The catalog revision is captured while preparing the card and checked again before anything is written.
type modelProfileBindingsInput struct {
	Profile   string                     `json:"profile"`
	Purposes  map[string]json.RawMessage `json:"purposes"`
	Launchers map[string]json.RawMessage `json:"launchers"`
}

// modelProfileProposal is the exact before/after image shown on the phone. Its apply neither recaptures nor rebases:
// the catalog revision and the complete target profile must still match, or nothing is written.
type modelProfileProposal struct {
	id       string
	revision int64
	before   models.ModelProfile
	after    models.ModelProfile
	changed  []string
	capture  bool
}

// prepareModelProfileProposal reads and validates one target under the profile lock, but performs no write.
func (s *Service) prepareModelProfileProposal(ctx context.Context, id string, capture bool, edit func(*models.ModelProfile) error) (*modelProfileProposal, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("profile id is required; use model_profiles_list")
	}
	s.models().LockModels()
	defer s.models().UnlockModels()
	ps, err := s.models().ModelProfilesLocked(ctx)
	if err != nil {
		return nil, err
	}
	if len(ps.Profiles) == 0 {
		return nil, models.ErrModelProfileEmpty
	}
	i := slices.IndexFunc(ps.Profiles, func(p models.ModelProfile) bool { return p.ID == id })
	if i < 0 {
		return nil, models.ErrModelProfileNotFound
	}
	before := models.CloneModelProfile(ps.Profiles[i])
	after := models.CloneModelProfile(before)
	if capture {
		purposes, launchers, tiers, err := s.models().CaptureModels(ctx)
		if err != nil {
			return nil, err
		}
		after.Purposes, after.Launchers = purposes, launchers
		if s.collaborationRolesEnabled(ctx) {
			after.Tiers = tiers
		}
	} else if edit != nil {
		if err := edit(&after); err != nil {
			return nil, err
		}
	}
	if err := s.models().CheckModelProfileForSave(ctx, &after, before.Tiers); err != nil {
		return nil, err
	}
	return &modelProfileProposal{id: id, revision: ps.Revision, before: before, after: after,
		changed: models.ModelProfileChangedFields(before, after), capture: capture}, nil
}

func (s *Service) setModelProfileBindings(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var in modelProfileBindingsInput
	if err := models.DecodeManagedProfileJSON(raw, &in); err != nil {
		return nil, err
	}
	if in.Purposes == nil && in.Launchers == nil {
		return nil, errors.New("give purposes and/or launchers to patch")
	}
	purposes := make(map[string]ModelBinding, len(in.Purposes))
	for id, value := range in.Purposes {
		binding, err := models.ParseManagedPurpose(value)
		if err != nil {
			return nil, fmt.Errorf("purpose %s: %w", id, err)
		}
		purposes[id] = binding
	}
	launchers := make(map[string]models.LauncherModels, len(in.Launchers))
	for name, value := range in.Launchers {
		fields, err := models.ParseManagedLauncher(value)
		if err != nil {
			return nil, fmt.Errorf("launcher %s: %w", name, err)
		}
		launchers[name] = fields
	}
	proposal, err := s.prepareModelProfileProposal(ctx, in.Profile, false, func(p *models.ModelProfile) error {
		if purposes != nil {
			p.Purposes = maps.Clone(p.Purposes)
			if p.Purposes == nil {
				p.Purposes = map[string]ModelBinding{}
			}
			for _, id := range slices.Sorted(maps.Keys(purposes)) {
				p.Purposes[id] = purposes[id]
			}
		}
		if launchers != nil {
			current := make(map[string]models.LauncherModels, len(p.Launchers))
			for name, fields := range p.Launchers {
				current[name] = models.CloneLauncherModels(fields)
			}
			for _, name := range slices.Sorted(maps.Keys(launchers)) {
				fields := models.CloneLauncherModels(current[name])
				patchModel := launchers[name]
				patch := models.LauncherModelFields(&patchModel, nil)
				for i, f := range models.LauncherModelFields(&fields, nil) {
					if *patch[i].Set != nil {
						*f.Set = models.ProfileValue(**patch[i].Set)
					}
				}
				current[name] = fields
			}
			p.Launchers = current
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.modelProfileOwnChange(ctx, proposal, s.lang(ctx)), nil
}

func (s *Service) captureModelProfile(ctx context.Context, call ToolCall, raw json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := models.DecodeManagedProfileJSON(raw, &in); err != nil {
		return "", err
	}
	setting := ownSetting{Setting: Setting{Key: "model_profile_capture", Title: "Model profile capture"}, toolName: "model_profile_capture",
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_model_capture") },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			proposal, err := s.prepareModelProfileProposal(ctx, in.ID, true, nil)
			if err != nil {
				return nil, err
			}
			return s.modelProfileOwnChange(ctx, proposal, s.lang(ctx)), nil
		}}
	return s.ownSettingAction(ctx, call, setting, "set", raw)
}

func (s *Service) modelProfileOwnChange(ctx context.Context, p *modelProfileProposal, lang i18n.Lang) *ownChange {
	if len(p.changed) == 0 {
		return &ownChange{summary: i18n.T(lang, "assistant-settings_tool.model_profile_unchanged", i18n.Args{"profile": p.id})}
	}
	applyFn := func(ctx context.Context) (string, error) { return s.applyModelProfileProposal(ctx, p) }
	ch := &ownChange{applyChecksProposal: true, revision: &p.revision, modelProfileWrite: true,
		profileAfter: map[string]models.ModelProfile{p.id: models.CloneModelProfile(p.after)}, cardText: func(l i18n.Lang) string {
			lines := make([]string, 0, len(p.changed)+2)
			for _, field := range p.changed {
				lines = append(lines, models.ModelProfileCardChange(l, p.id, field, p.before, p.after))
			}
			if p.capture {
				lines = append(lines, i18n.T(l, "assistant-settings_tool.model_profile_capture_note"))
			}
			lines = append(lines, i18n.T(l, "assistant-settings_tool.model_profile_save_only"))
			return strings.Join(lines, "\n")
		}, apply: applyFn}
	ch.decisionClass = proto.DecisionDirection
	reversibleOK := true
	if !p.capture {
		verdict := settings.EvaluateProfileBindingsGuard(p.before, p.after,
			func(id string) bool { return s.models().IsAPIProvider(ctx, id) },
			func(name string) bool { return s.models().IsAPILauncher(ctx, name) },
			func(b ModelBinding) string { return s.models().BindingAPIWarning(ctx, "api", b) })
		ch.decisionClass = verdict.DecisionClass()
		reversibleOK = verdict.ReversibleOK()
	}
	if reversibleOK {
		toolName, op := settings.ToolName, "persona_settings.set"
		if p.capture {
			toolName, op = "model_profile_capture", "model_profile_capture"
		}
		ch.reversible = &reversibleSetting{
			before:      reversibleSettingJSON(map[string]any{"revision": p.revision, "profile": p.before}),
			after:       reversibleSettingJSON(map[string]any{"revision": p.revision, "profile": p.after}),
			customSave:  applyFn,
			toolName:    toolName,
			operation:   op,
			restoreTool: settings.ToolName,
			restoreArgs: settings.ProfileBindingsRestoreArgs(p.id, p.changed, p.before),
		}
	}
	return ch
}

func (s *Service) applyModelProfileProposal(ctx context.Context, p *modelProfileProposal) (string, error) {
	_, err := s.models().SaveModelProfile(ctx, &p.revision, p.id, models.ProfileActor{Kind: "assistant"}, func(current *models.ModelProfile, exists bool) error {
		if !exists || !models.ProfileSaveImageEqual(*current, p.before) {
			return fmt.Errorf("the model profile changed after the card was shown, so nothing was saved: %w", approvalops.ErrStale)
		}
		*current = models.CloneModelProfile(p.after)
		return nil
	})
	if errors.Is(err, models.ErrModelProfileConflict) {
		err = fmt.Errorf("the model profiles changed after the card was shown, so nothing was saved: %w", approvalops.ErrStale)
	}
	if err != nil {
		return "", err
	}
	// A successful save is followed by an independent read-back. Any failure
	// below is after the commit: exact batches record the item as completed and
	// stop later items rather than falsely saying the write did not happen.
	view, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	i := slices.IndexFunc(view.Profiles, func(candidate models.ModelProfileView) bool { return candidate.ID == p.id })
	if i < 0 {
		return "", ownerActionCompletedError{err: errors.New("the saved model profile was not present on read-back")}
	}
	saved := view.Profiles[i]
	if changed := models.ModelProfileChangedFields(p.after, saved.ModelProfile); len(changed) != 0 {
		return "", ownerActionCompletedError{err: fmt.Errorf("saved model profile read-back differs in %s", strings.Join(changed, ", "))}
	}
	raw, err := json.Marshal(struct {
		Revision int64                   `json:"revision"`
		Profile  models.ModelProfileView `json:"profile"`
		Note     string                  `json:"note"`
	}{Revision: view.Revision, Profile: saved, Note: i18n.T(s.lang(ctx), "assistant-settings_tool.model_profile_save_only")})
	return string(raw), err
}

func (s *Service) getModelProfileBindings(ctx context.Context) (string, error) {
	view, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", err
	}
	if len(view.Profiles) == 0 {
		return "", models.ErrModelProfileEmpty
	}
	type bindings struct {
		ID        string                           `json:"id"`
		Name      string                           `json:"name"`
		Active    bool                             `json:"active,omitempty"`
		Purposes  map[string]ModelBinding          `json:"purposes,omitempty"`
		Launchers map[string]models.LauncherModels `json:"launchers,omitempty"`
	}
	out := struct {
		Revision int64      `json:"revision"`
		Profiles []bindings `json:"profiles"`
	}{Revision: view.Revision, Profiles: []bindings{}}
	for _, p := range view.Profiles {
		out.Profiles = append(out.Profiles, bindings{ID: p.ID, Name: p.Name, Active: p.Active, Purposes: p.Purposes, Launchers: p.Launchers})
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}
