package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsAPILauncher reports whether launcher name is a Persona-managed metered API provider (Kind == "api").
func (c *Component) IsAPILauncher(ctx context.Context, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name == name && l.Kind == "api" {
			return true
		}
	}
	return false
}

// IsAPIProvider reports whether providerID refers to a metered API provider (legacy.* or Kind == "api").
func (c *Component) IsAPIProvider(ctx context.Context, providerID string) bool {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" {
		return false
	}
	if strings.HasPrefix(providerID, "legacy.") {
		return true
	}
	if name, ok := strings.CutPrefix(providerID, "launcher."); ok {
		return c.IsAPILauncher(ctx, name)
	}
	for _, p := range c.ModelProviders(ctx) {
		if p.ID == providerID && p.Kind == "api" {
			return true
		}
	}
	return false
}

// LauncherAPIWarning evaluates BindingAPIWarning for a launcher name and optional model ID.
func (c *Component) LauncherAPIWarning(ctx context.Context, launcher, model string) string {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return ""
	}
	return c.BindingAPIWarning(ctx, "api", assistantwire.ModelBinding{Provider: "launcher." + launcher, Model: model})
}

type managedProfilePurposeInput struct {
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	PermissionMode string `json:"permission_mode"`
}

// DecodeManagedProfileJSON decodes a strict managed profile JSON object while rejecting forbidden credential fields.
func DecodeManagedProfileJSON(raw json.RawMessage, dst any) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if top == nil {
		return errors.New("value must be a JSON object")
	}
	if err := CheckForbiddenProfilePayload(top); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// ParseManagedPurpose parses one purpose binding patch value for model_profiles.bindings.
func ParseManagedPurpose(raw json.RawMessage) (assistantwire.ModelBinding, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return assistantwire.ModelBinding{}, nil
	}
	var in managedProfilePurposeInput
	if err := DecodeManagedProfileJSON(raw, &in); err != nil {
		return assistantwire.ModelBinding{}, err
	}
	if strings.Contains(in.Provider, " ") || in.Model != "" && !proto.ValidModelID(in.Model) {
		return assistantwire.ModelBinding{}, errors.New("purpose provider or model is not a valid identifier")
	}
	return assistantwire.ModelBinding{Provider: in.Provider, Model: in.Model, Effort: in.Effort, PermissionMode: in.PermissionMode}, nil
}

// ParseManagedLauncher parses one launcher model patch object for model_profiles.bindings.
func ParseManagedLauncher(raw json.RawMessage) (LauncherModels, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return LauncherModels{}, err
	}
	if fields == nil {
		return LauncherModels{}, errors.New("a launcher patch must be an object of model fields")
	}
	if err := CheckForbiddenObjectKeys(fields); err != nil {
		return LauncherModels{}, err
	}
	var out LauncherModels
	known := LauncherModelFields(&out, nil)
	for name, rawValue := range fields {
		i := slices.IndexFunc(known, func(f LauncherField) bool { return f.Name == name })
		if i < 0 {
			return LauncherModels{}, fmt.Errorf("unknown launcher model field %q", name)
		}
		if bytes.Equal(bytes.TrimSpace(rawValue), []byte("null")) {
			*known[i].Set = ProfileValue("")
			continue
		}
		var value string
		if err := json.Unmarshal(rawValue, &value); err != nil {
			return LauncherModels{}, fmt.Errorf("launcher field %s must be a string or null: %w", name, err)
		}
		if name != "effort" && value != "" && !proto.ValidModelID(value) {
			return LauncherModels{}, fmt.Errorf("launcher field %s has an invalid model identifier", name)
		}
		*known[i].Set = ProfileValue(value)
	}
	return out, nil
}

// ModelProfileCardChange formats one changed field of a model profile for approval cards and audit summaries.
func ModelProfileCardChange(l i18n.Lang, id, field string, before, after ModelProfile) string {
	beforeText, afterText := "(unknown)", "(unknown)"
	switch {
	case strings.HasPrefix(field, "purposes."):
		purpose := strings.TrimPrefix(field, "purposes.")
		beforeText, afterText = bindingCardText(l, before.Purposes, purpose), bindingCardText(l, after.Purposes, purpose)
	case strings.HasPrefix(field, "launchers."):
		remainder := strings.TrimPrefix(field, "launchers.")
		dot := strings.LastIndex(remainder, ".")
		if dot > 0 {
			name, nameField := remainder[:dot], remainder[dot+1:]
			beforeText = launcherCardText(l, before.Launchers, name, nameField)
			afterText = launcherCardText(l, after.Launchers, name, nameField)
		}
	case strings.HasPrefix(field, "tiers."):
		name := strings.TrimPrefix(field, "tiers.")
		a, aok := before.Tiers[name]
		b, bok := after.Tiers[name]
		beforeText, afterText = settings.TierCardText(l, mapTierPtr(a, aok)), settings.TierCardText(l, mapTierPtr(b, bok))
	case field == "name":
		beforeText, afterText = before.Name, after.Name
	case field == "description":
		beforeText, afterText = before.Description, after.Description
	}
	return i18n.T(l, "assistant-settings_tool.change_model_binding", i18n.Args{"profile": id, "field": field, "before": beforeText, "after": afterText})
}

func mapTierPtr(t ModelTier, ok bool) *ModelTier {
	if !ok {
		return nil
	}
	return &t
}

func bindingCardText(l i18n.Lang, bindings map[string]assistantwire.ModelBinding, id string) string {
	b, ok := bindings[id]
	if !ok {
		return i18n.T(l, "assistant-settings_tool.none")
	}
	if b == (assistantwire.ModelBinding{}) {
		return i18n.T(l, "assistant-settings_tool.model_binding_default")
	}
	raw, _ := json.Marshal(b)
	return string(raw)
}

func launcherCardText(l i18n.Lang, launchers map[string]LauncherModels, name, field string) string {
	m, ok := launchers[name]
	if !ok {
		return i18n.T(l, "assistant-settings_tool.none")
	}
	for _, f := range LauncherModelFields(&m, nil) {
		if f.Name != field {
			continue
		}
		if *f.Set == nil {
			return i18n.T(l, "assistant-settings_tool.none")
		}
		if **f.Set == "" {
			return i18n.T(l, "assistant-settings_tool.model_launcher_default")
		}
		return **f.Set
	}
	return i18n.T(l, "assistant-settings_tool.none")
}

// ModelGroupProviderValue validates a persona_settings model_config.<group> provider ID string.
func ModelGroupProviderValue(v json.RawMessage) (string, error) {
	var provider string
	if len(v) == 0 || json.Unmarshal(v, &provider) != nil || strings.TrimSpace(provider) != provider || provider == "" || len(provider) > 512 || strings.ContainsAny(provider, "\r\n\x00") {
		return "", errors.New("value must be one provider ID string from get's purpose.provider_ids")
	}
	return provider, nil
}

// ModelGroupProviderChoice validates that provider id is configured and compatible with purpose p.
func ModelGroupProviderChoice(p ModelPurpose, providers []ModelProvider, id string) (ModelProvider, error) {
	for _, provider := range providers {
		if provider.ID == id && slices.Contains(p.ProviderIDs, id) {
			return provider, nil
		}
	}
	choices := strings.Join(p.ProviderIDs, ", ")
	if choices == "" {
		choices = "(none configured)"
	}
	return ModelProvider{}, fmt.Errorf("%q is not a valid provider for %s; valid configured providers: %s", id, ModelKey(p.ID), choices)
}

// ModelGroupCardBinding renders a model group binding line for approval cards.
func ModelGroupCardBinding(l i18n.Lang, b assistantwire.ModelBinding) string {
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

// ModelGroupCardText formats the approval/audit summary for changing a background model group provider.
func ModelGroupCardText(l i18n.Lang, purposeID string, beforeB, afterB assistantwire.ModelBinding, inheritedBefore bool, apiWarning string) string {
	before := ModelGroupCardBinding(l, beforeB)
	after := ModelGroupCardBinding(l, afterB)
	if inheritedBefore {
		before += " (" + i18n.T(l, "assistant-settings_tool.model_group_inherited") + ")"
	} else {
		before += " (" + i18n.T(l, "assistant-settings_tool.model_group_explicit") + ")"
	}
	after += " (" + i18n.T(l, "assistant-settings_tool.model_group_explicit") + ")"
	text := i18n.T(l, "assistant-settings_tool.change_model_group_provider", i18n.Args{
		"purpose": PurposeName(l, purposeID) + " (" + ModelKey(purposeID) + ")",
		"before":  before,
		"after":   after,
	})
	if apiWarning != "" {
		text += "\n\n" + i18n.T(l, "assistant-models.claude_api_warning")
	}
	return text
}
