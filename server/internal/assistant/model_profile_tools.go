package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Profile tools expose the same operations as settings, without copying credentials into model context.
func (s *Service) toolModelProfile(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	if name == "model_profile_capture" {
		return s.captureModelProfile(ctx, ToolCall{MachineID: machine, SessionID: self}, args)
	}
	if name == "model_profile_deactivate" || name == "model_profile_clear" {
		return s.toolModelProfileRemoval(ctx, ToolCall{MachineID: machine, SessionID: self}, name, args)
	}
	var a struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	by := models.ProfileActor{Kind: "assistant"}
	var execution *ownerActionExecution
	var err error
	if name == "model_profile_switch" || name == "model_profile_rollback" {
		execution, err = s.consumeOwnerBuiltin(ctx, machine, self, name, args)
		if err != nil {
			return "", err
		}
	}
	switch name {
	case "model_profile_switch":
		if a.ID == "" {
			if execution != nil {
				return s.finishOwnerBuiltin(ctx, *execution, "", fmt.Errorf("id is required; use model_profiles_list"))
			}
			return "", fmt.Errorf("id is required; use model_profiles_list")
		}
		if execution != nil {
			_, err = s.models().ApplyApprovedModelProfileSwitch(ctx, a.ID, by, execution.Item.Revision, execution.Item.Display)
		} else {
			_, err = s.models().ApplyModelProfile(ctx, a.ID, by)
		}
	case "model_profile_rollback":
		if execution != nil {
			_, err = s.models().ApplyApprovedModelProfileRollback(ctx, by, execution.Item.Revision, execution.Item.Display)
		} else {
			_, err = s.models().RollbackModelProfile(ctx, by)
		}
	}
	if err != nil {
		if execution != nil {
			return s.finishOwnerBuiltin(ctx, *execution, "", err)
		}
		return "", err
	}
	v, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		if execution != nil {
			return s.finishOwnerBuiltin(ctx, *execution, "", ownerActionCompletedError{err: err})
		}
		return "", err
	}
	var result any = v
	switch name {
	case "model_profiles_list":
		if profiles := s.modelProfileToolViews(ctx, machine, v.Profiles); profiles != nil {
			result = struct {
				models.ModelProfilesView
				Profiles []modelProfileToolView `json:"profiles"`
			}{v, profiles}
		}
	case "model_profile_get":
		i := slices.IndexFunc(v.Profiles, func(p models.ModelProfileView) bool { return p.ID == a.ID })
		if i < 0 {
			return "", models.ErrModelProfileNotFound
		}
		result = v.Profiles[i]
		if profiles := s.modelProfileToolViews(ctx, machine, v.Profiles[i:i+1]); profiles != nil {
			result = profiles[0]
		}
	}
	raw, err := json.Marshal(result)
	if execution != nil {
		if err != nil {
			err = ownerActionCompletedError{err: err}
		}
		return s.finishOwnerBuiltin(ctx, *execution, string(raw), err)
	}
	return string(raw), err
}

// Only the planning tools add warnings to the shared profile view.
type modelProfileToolView struct {
	models.ModelProfileView
	QuotaWarnings map[string][]modelProfileQuotaWarning `json:"quota_warnings,omitempty"`
}

type modelProfileQuotaWarning struct {
	Launcher   string  `json:"launcher"`
	Model      string  `json:"model,omitempty"`
	Percent    float64 `json:"percent"`
	RecoversAt string  `json:"recovers_at,omitempty"`
}

func (s *Service) modelProfileToolViews(ctx context.Context, machine string, profiles []models.ModelProfileView) []modelProfileToolView {
	if !slices.ContainsFunc(profiles, func(p models.ModelProfileView) bool { return len(p.Tiers) > 0 }) {
		return nil
	}
	ctx = devices.WithCachedUsage(ctx)
	m := s.models()
	// An empty usage snapshot still leaves the in-memory gateway inventory and capacity available.
	accounts := m.UsageAccounts(ctx)
	ctx = withRequestDeviceMemo(ctx)
	if machine == "" {
		machine = s.settings(ctx).MachineID // also used by ModelProfileCandidates
	}
	now := time.Now().UTC()
	// Keep the original JSON field order when there are no warnings.
	var views []modelProfileToolView
	for i, p := range profiles {
		for name, tier := range p.Tiers {
			policy := tier.Policy()
			for _, candidate := range tier.List() {
				h := m.CandidateHeadroomAtFor(ctx, accounts, machine, candidate.Launcher, candidate.Model, now, policy)
				if !h.Known || h.Stale || h.H > 0 {
					continue
				}
				warning := modelProfileQuotaWarning{Launcher: candidate.Launcher, Model: candidate.Model, Percent: h.Percent}
				if h.RecoversAt != nil && h.RecoversAt.After(now) {
					warning.RecoversAt = h.RecoversAt.UTC().Format(time.RFC3339Nano)
				}
				if views == nil {
					views = make([]modelProfileToolView, len(profiles))
					for j, profile := range profiles {
						views[j].ModelProfileView = profile
					}
				}
				if views[i].QuotaWarnings == nil {
					views[i].QuotaWarnings = make(map[string][]modelProfileQuotaWarning)
				}
				views[i].QuotaWarnings[name] = append(views[i].QuotaWarnings[name], warning)
			}
		}
	}
	return views
}

// An exact batch grant and a standalone phone card both approve the same proposal.
func (s *Service) toolModelProfileRemoval(ctx context.Context, call ToolCall, tool string, args json.RawMessage) (string, error) {
	if err := decodeManagedProfileJSON(args, &struct{}{}); err != nil {
		return "", err
	}
	execution, err := s.consumeOwnerBuiltin(ctx, call.MachineID, call.SessionID, tool, args)
	if err != nil {
		return "", err
	}
	title := "assistant-model_profiles.title_deactivate"
	if tool == "model_profile_clear" {
		title = "assistant-model_profiles.title_clear"
	}
	setting := ownSetting{
		Setting:   Setting{Key: tool},
		toolName:  tool,
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, title) },
		set: func(ctx context.Context, _ json.RawMessage) (*ownChange, error) {
			proposal, err := s.prepareModelProfileRemoval(ctx, tool)
			if err != nil {
				return nil, err
			}
			return &ownChange{
				applyChecksProposal: true,
				revision:            &proposal.Revision,
				cardText:            func(i18n.Lang) string { return proposal.Display },
				apply: func(ctx context.Context) (string, error) {
					return s.applyApprovedModelProfileRemoval(ctx, tool, proposal)
				},
			}, nil
		},
	}
	return s.ownSettingActionExact(ctx, call, setting, "set", args, execution)
}

func (s *Service) prepareModelProfileRemoval(ctx context.Context, tool string) (models.ModelProfileApproval, error) {
	s.models().LockModels()
	defer s.models().UnlockModels()
	return s.modelProfileRemovalApprovalLocked(ctx, tool)
}

func (s *Service) modelProfileRemovalApprovalLocked(ctx context.Context, tool string) (models.ModelProfileApproval, error) {
	ps, err := s.models().ModelProfilesLocked(ctx)
	if err != nil {
		return models.ModelProfileApproval{}, err
	}
	state, err := s.models().ReadModelProfileState(ctx)
	if err != nil {
		return models.ModelProfileApproval{}, err
	}
	proposal := models.ModelProfileApproval{Revision: ps.Revision}
	lang := s.lang(ctx)
	switch {
	case tool == "model_profile_clear":
		names := make([]string, 0, len(ps.Profiles))
		for _, p := range ps.Profiles {
			names = append(names, p.Name)
		}
		saved := strings.Join(names, ", ")
		if saved == "" {
			saved = i18n.T(lang, "assistant-settings_tool.none")
		}
		proposal.Display = i18n.T(lang, "assistant-model_profiles.confirm_clear",
			i18n.Args{"profiles": i18n.Verbatim(saved), "rollbacks": len(state.RollbackStack())})
	case state.Active == "":
		proposal.Display = i18n.T(lang, "assistant-model_profiles.confirm_already_inactive")
	default:
		name := state.Active
		if i := slices.IndexFunc(ps.Profiles, func(p models.ModelProfile) bool { return p.ID == state.Active }); i >= 0 {
			name = fmt.Sprintf("%s (%s)", ps.Profiles[i].Name, state.Active)
		}
		proposal.Display = i18n.T(lang, "assistant-model_profiles.confirm_deactivate",
			i18n.Args{"profile": i18n.Verbatim(name)})
	}
	return proposal, nil
}

func (s *Service) applyApprovedModelProfileRemoval(ctx context.Context, tool string, approved models.ModelProfileApproval) (string, error) {
	s.models().LockModels()
	fresh, err := s.modelProfileRemovalApprovalLocked(ctx, tool)
	if err == nil && fresh != approved {
		err = approvalops.ErrStale
	}
	var changed bool
	if err == nil {
		by := models.ProfileActor{Kind: "assistant"}
		if tool == "model_profile_clear" {
			err = s.models().ClearModelProfilesLocked(ctx, &approved.Revision, by)
			changed = err == nil
		} else {
			changed, err = s.models().DeactivateModelProfileLocked(ctx, by)
		}
	}
	s.models().UnlockModels()
	if err != nil {
		return "", err
	}
	if changed {
		s.ProfileChanged(ctx)
		s.models().ProfileEvent(ctx, "")
	}
	v, err := s.models().ModelProfilesView(ctx)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", ownerActionCompletedError{err: err}
	}
	return string(raw), nil
}

// modelProfileContext is the snapshot's model profile line: read outside the ordinary source cache so every turn
// observes a switch, including a rollback to no profile, and a tier edited in the profile in use.
func (s *Service) modelProfileContext(ctx context.Context) *prompts.SnapshotProfile {
	s.models().LockModels() // the profiles and the state of one switch, not one from either side of it
	p, active, err := s.models().ActiveModelProfile(ctx)
	s.models().UnlockModels()
	switch {
	case err != nil:
		return &prompts.SnapshotProfile{Unreadable: true}
	case p == nil && active != "":
		return &prompts.SnapshotProfile{ID: active, Gone: true}
	case p == nil:
		return nil
	}
	out := &prompts.SnapshotProfile{ID: p.ID, Name: p.Name}
	for _, name := range slices.Sorted(maps.Keys(p.Tiers)) {
		t := p.Tiers[name]
		// The first candidate, with how many others follow it: the whole list would grow every turn's snapshot.
		out.Tiers = append(out.Tiers, prompts.SnapshotTier{Name: name, Launcher: t.Launcher, Model: t.Model, Effort: t.Effort, Speed: t.Speed,
			PermissionMode: t.PermissionMode, Description: t.Description, More: len(t.List()) - 1, Aliases: t.Aliases})
	}
	return out
}
