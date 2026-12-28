package setuproutes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/onboarding"
	"github.com/nwverse/persona/server/internal/assistant/onboardpreset"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// settingStore adapts the assistant's settings store to both preset writes and durable onboarding state. The four
// preset values live in the assistant profile; the feature switches and onboarding records are standalone keys.
type settingStore struct {
	host    Host
	changed func(context.Context)
}

var _ onboardpreset.Store = (*settingStore)(nil)
var _ onboardpreset.ConditionalStore = (*settingStore)(nil)
var _ onboarding.Store = (*settingStore)(nil)

func (s *settingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	store := s.host.Store()
	if store == nil {
		return false, nil
	}
	return store.Setting(ctx, key, out)
}

func (s *settingStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	store := s.host.Store()
	if store == nil {
		return nil, errStoreUnavailable
	}
	updater, ok := store.(interface {
		UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
	})
	if !ok {
		return nil, fmt.Errorf("%w: atomic updates unsupported", errStoreUnavailable)
	}
	return updater.UpdateSetting(ctx, key, edit)
}

func (s *settingStore) Get(ctx context.Context, key string) (assistantwire.OnboardPresetValue, bool, error) {
	store := s.host.Store()
	if store == nil {
		return assistantwire.OnboardPresetValue{}, false, errStoreUnavailable
	}
	if key == assistantwire.OnboardPresetsFeatureKey {
		var enabled bool
		found, err := store.Setting(ctx, key, &enabled)
		return assistantwire.OnboardPresetBoolean(enabled), found, err
	}
	field, ok := presetProfileField(key)
	if !ok {
		return assistantwire.OnboardPresetValue{}, false, fmt.Errorf("unknown onboard preset key %q", key)
	}
	var profile map[string]json.RawMessage
	found, err := store.Setting(ctx, settings.ProfileKey, &profile)
	if err != nil || !found {
		return assistantwire.OnboardPresetValue{}, false, err
	}
	return decodePresetField(key, profile[field])
}

func decodePresetField(key string, raw json.RawMessage) (assistantwire.OnboardPresetValue, bool, error) {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return assistantwire.OnboardPresetValue{}, false, nil
	}
	switch assistantwire.OnboardPresetKey(key) {
	case assistantwire.OnboardPresetKeyAutopullIdle:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return assistantwire.OnboardPresetValue{}, true, fmt.Errorf("decode %s: %w", key, err)
		}
		return assistantwire.OnboardPresetBoolean(value), true, nil
	default:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return assistantwire.OnboardPresetValue{}, true, fmt.Errorf("decode %s: %w", key, err)
		}
		return assistantwire.OnboardPresetText(value), true, nil
	}
}

func (s *settingStore) Put(ctx context.Context, changes []assistantwire.OnboardPresetSetting) error {
	if len(changes) == 0 {
		return nil
	}
	store := s.host.Store()
	if store == nil {
		return errStoreUnavailable
	}
	var profile map[string]json.RawMessage
	edit, _, err := settings.ReadForEdit(ctx, store, &profile)
	if err != nil {
		return err
	}
	if profile == nil {
		profile = map[string]json.RawMessage{}
	}
	for _, change := range changes {
		field, ok := presetProfileField(string(change.Key))
		if !ok {
			return fmt.Errorf("unknown onboard preset key %q", change.Key)
		}
		var value any = change.Value.Text
		if change.Value.Kind == assistantwire.OnboardPresetValueBoolean {
			value = change.Value.Boolean
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		profile[field] = raw
	}
	return s.writePresetProfile(ctx, edit, profile)
}

func (s *settingStore) CheckConditional(ctx context.Context) error {
	store, ok := s.host.Store().(settings.RevisionStore)
	if !ok {
		return onboardpreset.ErrUnavailable
	}
	var enabled bool
	if _, found, err := store.SettingWithRevision(ctx, assistantwire.OnboardPresetsFeatureKey, &enabled); err != nil || !found || !enabled {
		return onboardpreset.ErrUnavailable
	}
	return nil
}

func (s *settingStore) EditConditional(ctx context.Context, keys []assistantwire.OnboardPresetKey,
	decide func(map[assistantwire.OnboardPresetKey]assistantwire.OnboardPresetValue) []assistantwire.OnboardPresetSetting) (bool, error) {
	store := s.host.Store()
	if !settings.Conditional(store) {
		return false, onboardpreset.ErrUnavailable
	}
	profile := make(map[string]json.RawMessage)
	edit, _, err := settings.ReadForEdit(ctx, store, &profile)
	if err != nil {
		return false, err
	}
	var enabled bool
	if err := edit.ReadGuarded(ctx, assistantwire.OnboardPresetsFeatureKey, &enabled); err != nil || !enabled {
		return false, onboardpreset.ErrUnavailable
	}
	current := make(map[assistantwire.OnboardPresetKey]assistantwire.OnboardPresetValue, len(keys))
	for _, key := range keys {
		field, ok := presetProfileField(string(key))
		if !ok {
			return false, fmt.Errorf("unknown onboard preset key %q", key)
		}
		value, found, err := decodePresetField(string(key), profile[field])
		if err != nil {
			return false, err
		}
		if !found {
			value = assistantwire.OnboardPresetUnset()
		}
		current[key] = value
	}
	writes := decide(current)
	if len(writes) == 0 {
		// A no-op or conflict still depends on the profile and switch read
		// above. Check both without replacing either row or bumping revisions.
		err = edit.CheckGuards(ctx)
	} else {
		if profile == nil {
			profile = make(map[string]json.RawMessage)
		}
		for _, change := range writes {
			field, ok := presetProfileField(string(change.Key))
			if !ok {
				return false, fmt.Errorf("unknown onboard preset key %q", change.Key)
			}
			if change.Value == assistantwire.OnboardPresetUnset() {
				delete(profile, field)
				continue
			}
			var value any = change.Value.Text
			if change.Value.Kind == assistantwire.OnboardPresetValueBoolean {
				value = change.Value.Boolean
			}
			raw, err := json.Marshal(value)
			if err != nil {
				return false, err
			}
			profile[field] = raw
		}
		err = s.writePresetProfile(ctx, edit, profile)
	}
	if errors.Is(err, settings.ErrProfileConflict) {
		return false, nil
	}
	return err == nil, err
}

func (s *settingStore) writePresetProfile(ctx context.Context, edit settings.ProfileEdit, profile map[string]json.RawMessage) error {
	raw, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	if err := edit.Put(ctx, map[string]any{settings.ProfileKey: json.RawMessage(raw)}); err != nil {
		return err
	}
	if s.changed != nil {
		s.changed(ctx)
	}
	return nil
}

func presetProfileField(key string) (string, bool) {
	switch assistantwire.OnboardPresetKey(key) {
	case assistantwire.OnboardPresetKeyReadOnlyMode,
		assistantwire.OnboardPresetKeyWorkspacePreference,
		assistantwire.OnboardPresetKeySupervisionMode,
		assistantwire.OnboardPresetKeyAutopullIdle:
		return strings.TrimPrefix(key, "assistant."), true
	default:
		return "", false
	}
}
