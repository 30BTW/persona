package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
)

// modelGroupOwnSettings exposes the existing model configuration through the same approval gate as other own settings.
// Provider IDs, effective bindings and revisions come from modelPurpose; no credential field is part of either view.
func (s *Service) modelGroupOwnSettings() []ownSetting {
	actions := []string{"get", "set", "test"}
	out := make([]ownSetting, 0, len(models.BackgroundModelGroupIDs))
	for _, id := range append(slices.Clone(models.BackgroundModelGroupIDs), models.PurposeLarkAgent) {
		id := id
		lark := id == models.PurposeLarkAgent
		about := "provider for this background model group; get returns the effective provider, model, effort and revision plus valid provider IDs; set waits for phone approval and a provider change clears the old provider's model, effort and permission mode; test makes one bounded connection request and saves no model-group setting"
		value := "provider ID string from get's purpose.provider_ids (set and test)"
		if lark {
			about = "model and thinking effort for Lark /agent conversations started by the trigger prefix or self-mention; get returns the effective binding, override, revision and valid provider IDs; set waits for phone approval and writes the same record as Settings › Model configuration › Lark /agent; empty provider/model/effort inherit the conversation defaults; test makes one bounded connection request and saves nothing"
			value = `{"provider": provider ID from purpose.provider_ids, "model": model id or null, "effort": effort or null}; only fields to change, or null to clear the whole override and inherit; a provider ID string is also accepted and clears that provider's old model/effort/permission mode`
		}
		out = append(out, ownSetting{
			Setting: Setting{
				Key:     models.ModelKey(id),
				Title:   models.PurposeName(i18n.En, id),
				Actions: actions,
				About:   about,
				Value:   value,
			},
			get: func(ctx context.Context) (string, error) { return s.getModelGroupSetting(ctx, id) },
			set: func(ctx context.Context, v json.RawMessage) (*ownChange, error) {
				if lark {
					return s.setLarkAgentModel(ctx, v)
				}
				return s.setModelGroupProvider(ctx, id, v)
			},
			change: func(ctx context.Context, action string, v json.RawMessage) (*ownChange, error) {
				return s.testModelGroupProvider(ctx, id, action, v)
			},
			cardTitle: func(l i18n.Lang) string { return models.PurposeName(l, id) },
		})
	}
	return out
}

// getModelGroupSetting returns only providers compatible with this purpose. ModelProvider and ModelPurpose contain
// connection metadata and effective bindings, never API keys, sealed keys, tokens or secret header values.
func (s *Service) getModelGroupSetting(ctx context.Context, id string) (string, error) {
	providers := s.models().ModelProviders(ctx)
	p, err := s.models().ModelPurpose(ctx, id, providers)
	if err != nil {
		return "", err
	}
	compatible := make([]models.ModelProvider, 0, len(p.ProviderIDs))
	for _, provider := range providers {
		if slices.Contains(p.ProviderIDs, provider.ID) {
			compatible = append(compatible, provider)
		}
	}
	p = p.Localized(s.models().RequestCtxLang(ctx))
	raw, err := json.Marshal(map[string]any{"key": models.ModelKey(id), "purpose": p, "providers": compatible})
	return string(raw), err
}

func modelGroupProviderValue(v json.RawMessage) (string, error) {
	var provider string
	if len(v) == 0 || json.Unmarshal(v, &provider) != nil || strings.TrimSpace(provider) != provider || provider == "" || len(provider) > 512 || strings.ContainsAny(provider, "\r\n\x00") {
		return "", errors.New("value must be one provider ID string from get's purpose.provider_ids")
	}
	return provider, nil
}

// modelGroupProviderChoice is deliberately checked before a card or a probe. An unknown or incompatible value can
// neither create an approval nor cause a paid request, and the refusal tells the assistant exactly what is configured.
func modelGroupProviderChoice(p models.ModelPurpose, providers []models.ModelProvider, id string) (models.ModelProvider, error) {
	for _, provider := range providers {
		if provider.ID == id && slices.Contains(p.ProviderIDs, id) {
			return provider, nil
		}
	}
	choices := strings.Join(p.ProviderIDs, ", ")
	if choices == "" {
		choices = "(none configured)"
	}
	return models.ModelProvider{}, fmt.Errorf("%q is not a valid provider for %s; valid configured providers: %s", id, models.ModelKey(p.ID), choices)
}

// testModelGroupProvider is the read-only test action. It uses the existing launcher check and returns an ordinary
// result even when the remote check fails: the structured check, not a tool transport error, is what failed.
func (s *Service) testModelGroupProvider(ctx context.Context, id, action string, v json.RawMessage) (*ownChange, error) {
	if action != "test" {
		return nil, fmt.Errorf("%s does not take %q", models.ModelKey(id), action)
	}
	providerID, err := modelGroupProviderValue(v)
	if err != nil {
		return nil, err
	}
	providers := s.models().ModelProviders(ctx)
	p, err := s.models().ModelPurpose(ctx, id, providers)
	if err != nil {
		return nil, err
	}
	provider, err := modelGroupProviderChoice(p, providers, providerID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, models.LauncherCheckTimeout)
	defer cancel()
	machine, check, err := s.models().CheckModelProvider(ctx, provider, "", "model_run")
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(map[string]any{"key": models.ModelKey(id), "provider": providerID, "machine": machine, "check": check, "api_warning": s.models().BindingAPIWarning(ctx, p.Kind, ModelBinding{Provider: providerID, Model: provider.Model})})
	if err != nil {
		return nil, err
	}
	return &ownChange{summary: string(raw)}, nil
}

// modelGroupProviderPreparation is one validated provider edit at one model-record revision.
type modelGroupProviderPreparation struct {
	purpose         models.ModelPurpose
	binding         ModelBinding
	before, after   ModelBinding
	inheritedBefore bool
	unchanged       bool
	apiWarning      string
}

func (p modelGroupProviderPreparation) card(l i18n.Lang) string {
	before := modelGroupCardBinding(l, p.before)
	after := modelGroupCardBinding(l, p.after)
	if p.inheritedBefore {
		before += " (" + i18n.T(l, "assistant-settings_tool.model_group_inherited") + ")"
	} else {
		before += " (" + i18n.T(l, "assistant-settings_tool.model_group_explicit") + ")"
	}
	after += " (" + i18n.T(l, "assistant-settings_tool.model_group_explicit") + ")"
	text := i18n.T(l, "assistant-settings_tool.change_model_group_provider", i18n.Args{
		"purpose": models.PurposeName(l, p.purpose.ID) + " (" + models.ModelKey(p.purpose.ID) + ")",
		"before":  before,
		"after":   after,
	})
	if p.apiWarning != "" {
		text += "\n\n" + i18n.T(l, "assistant-models.claude_api_warning")
	}
	return text
}

func modelGroupCardBinding(l i18n.Lang, b ModelBinding) string {
	provider, model := b.Provider, b.Model
	if provider == "" {
		provider = i18n.T(l, "assistant-settings_tool.none")
	}
	if model == "" {
		model = i18n.T(l, "assistant-settings_tool.none")
	}
	text := provider + " · " + model
	if b.Effort != "" {
		text += " · effort=" + b.Effort
	}
	return text
}

// prepareModelGroupProviderLocked follows the HTTP model-config update's compatibility, inheritance, triage and
// validation path. The caller holds models.mu so the validated revision and the eventual write cannot drift apart.
func (s *Service) prepareModelGroupProviderLocked(ctx context.Context, id, providerID string) (modelGroupProviderPreparation, error) {
	raw, _ := json.Marshal(providerID)
	return s.prepareModelGroupPatchLocked(ctx, id, models.ModelPatch{Provider: raw}, true)
}

// prepareModelGroupPatchLocked validates a sparse patch exactly as the HTTP purpose editor does. providerRequired
// keeps the original persona_settings model-group contract: a set names a compatible provider. Lark's richer object
// form may change only model or effort, or clear the whole override.
func (s *Service) prepareModelGroupPatchLocked(ctx context.Context, id string, in models.ModelPatch, providerRequired bool) (modelGroupProviderPreparation, error) {
	var out modelGroupProviderPreparation
	if s.store() == nil {
		return out, i18n.Err("assistant-models.err_no_database")
	}
	providers := s.models().ModelProviders(ctx)
	p, err := s.models().ModelPurpose(ctx, id, providers)
	if err != nil {
		return out, err
	}
	providerID := p.Override.Provider
	if in.Provider != nil && string(in.Provider) != "null" {
		if err := json.Unmarshal(in.Provider, &providerID); err != nil {
			return out, i18n.Err("assistant-models.err_provider_type")
		}
	}
	var selected models.ModelProvider
	if providerRequired {
		selected, err = modelGroupProviderChoice(p, providers, providerID)
		if err != nil {
			return out, err
		}
	}
	out.purpose, out.before, out.inheritedBefore = p, p.Effective, !overriddenBinding(p.Override)
	b, err := models.PatchModel(p.Override, in)
	if err != nil {
		return out, err
	}
	base, _, err := s.models().ModelBaseline(ctx, p)
	if err != nil {
		return out, err
	}
	effective := models.EffectiveModel(p, base, b)
	if body, err := s.models().TriageInUse(ctx, id, effective); err != nil {
		return out, err
	} else if body != nil {
		return out, fmt.Errorf("%v", body["error"])
	}
	if b != (ModelBinding{}) {
		if err := s.models().ValidateModel(ctx, p, effective, providers); err != nil {
			return out, err
		}
	}
	out.binding, out.after = b, effective
	out.apiWarning = s.models().BindingAPIWarning(ctx, p.Kind, effective)
	if out.after.Model == "" && selected.Model != "" {
		out.after.Model = selected.Model
	}
	out.unchanged = b == p.Override
	return out, nil
}

func overriddenBinding(b ModelBinding) bool {
	return b.Provider != "" || b.Model != "" || b.Effort != "" || b.PermissionMode != "" || !b.Orchestrator.Empty()
}

// setLarkAgentModel accepts the same fields as the Web purpose editor. Unlike the older provider-only model groups,
// it can set just model/effort and can clear the whole override with null; writes still need the owner's approval.
func (s *Service) setLarkAgentModel(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	const id = models.PurposeLarkAgent
	trimmed := bytes.TrimSpace(v)
	if len(trimmed) == 0 {
		return nil, errors.New(`value must be a provider ID, null, or {"provider"?, "model"?, "effort"?}`)
	}
	var patch models.ModelPatch
	switch trimmed[0] {
	case '"':
		providerID, err := modelGroupProviderValue(v)
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(providerID)
		patch.Provider = raw
	case '{':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&patch); err != nil {
			return nil, fmt.Errorf("invalid Lark /agent model value: %w", err)
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			return nil, errors.New("Lark /agent model value must be one JSON object")
		}
		if patch.Revision != nil {
			return nil, errors.New("revision is read from the current setting; read it again and retry")
		}
		if patch.PermissionMode != nil || patch.ConfigDir != nil || patch.Runtime != nil || patch.Orchestrator != nil || patch.Candidates != nil {
			return nil, errors.New("only provider, model and effort belong in this value; use Model Settings for permissions and other options")
		}
	case 'n':
		if !bytes.Equal(trimmed, []byte("null")) {
			return nil, errors.New("invalid Lark /agent model value")
		}
		patch.Provider, patch.Model, patch.Effort = json.RawMessage("null"), json.RawMessage("null"), json.RawMessage("null")
	default:
		return nil, errors.New(`value must be a provider ID, null, or {"provider"?, "model"?, "effort"?}`)
	}
	s.models().LockModels()
	prep, err := s.prepareModelGroupPatchLocked(ctx, id, patch, false)
	s.models().UnlockModels()
	if err != nil {
		return nil, err
	}
	if prep.unchanged {
		return &ownChange{summary: fmt.Sprintf("%s is unchanged; nothing to do.", models.ModelKey(id))}, nil
	}
	l := s.lang(ctx)
	approved := prep.card(l)
	revision := prep.purpose.Revision
	return &ownChange{
		applyChecksProposal: true,
		revision:            &revision,
		cardText:            func(lang i18n.Lang) string { return prep.card(lang) },
		apply: func(ctx context.Context) (string, error) {
			return s.applyModelGroupPatch(ctx, id, patch, false, revision, l, approved, "binding")
		},
	}, nil
}

func (s *Service) setModelGroupProvider(ctx context.Context, id string, v json.RawMessage) (*ownChange, error) {
	providerID, err := modelGroupProviderValue(v)
	if err != nil {
		return nil, err
	}
	s.models().LockModels()
	prep, err := s.prepareModelGroupProviderLocked(ctx, id, providerID)
	s.models().UnlockModels()
	if err != nil {
		return nil, err
	}
	if prep.unchanged {
		text := fmt.Sprintf("%s already has provider %s; nothing to change.", models.ModelKey(id), providerID)
		if warning := s.models().BindingAPIWarning(ctx, prep.purpose.Kind, prep.purpose.Effective); warning != "" {
			text += "\n\n" + warning
		}
		return &ownChange{summary: text}, nil
	}
	l := s.lang(ctx)
	approved := prep.card(l)
	revision := prep.purpose.Revision
	return &ownChange{
		applyChecksProposal: true,
		revision:            &revision,
		cardText:            func(lang i18n.Lang) string { return prep.card(lang) },
		apply: func(ctx context.Context) (string, error) {
			return s.applyModelGroupProvider(ctx, id, providerID, revision, l, approved)
		},
	}, nil
}

// applyModelGroupProvider revalidates the exact approved card under the model-configuration lock. A record revision
// or approved effective-binding change invalidates the approval instead of rebasing it onto something else.
func (s *Service) applyModelGroupProvider(ctx context.Context, id, providerID string, revision int64, l i18n.Lang, approved string) (string, error) {
	raw, _ := json.Marshal(providerID)
	return s.applyModelGroupPatch(ctx, id, models.ModelPatch{Provider: raw}, true, revision, l, approved, "provider")
}

func (s *Service) applyModelGroupPatch(ctx context.Context, id string, in models.ModelPatch, providerRequired bool, revision int64, l i18n.Lang, approved, what string) (string, error) {
	s.models().LockModels()
	fresh, err := s.prepareModelGroupPatchLocked(ctx, id, in, providerRequired)
	if err != nil {
		s.models().UnlockModels()
		return "", fmt.Errorf("%w: revalidate the approved model-group %s: %v", approvalops.ErrNotApplied, what, err)
	}
	if fresh.unchanged || fresh.purpose.Revision != revision || fresh.card(l) != approved {
		s.models().UnlockModels()
		return "", fmt.Errorf("the model group or its providers changed after the card was shown, so nothing was saved: %w", approvalops.ErrStale)
	}
	err = s.models().WriteModelRecord(ctx, id, fresh.purpose.Revision, fresh.binding, nil, false)
	s.models().UnlockModels()
	if err != nil {
		return "", err
	}
	text, err := s.getModelGroupSetting(ctx, id)
	if err != nil {
		return fmt.Sprintf("Saved %s, but reading back the saved view failed: %v", models.ModelKey(id), err), nil
	}
	return text, nil
}
