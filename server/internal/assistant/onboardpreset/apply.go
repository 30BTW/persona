package onboardpreset

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Store reads typed settings and commits one explicit preset batch. A missing
// feature flag is false. Put must leave every key outside its batch unchanged.
type Store interface {
	Get(context.Context, string) (assistantwire.OnboardPresetValue, bool, error)
	Put(context.Context, []assistantwire.OnboardPresetSetting) error
}

// Preview returns exactly the keys and values Apply would write. It never calls
// Put and never enables a module.
func Preview(ctx context.Context, store Store, request assistantwire.OnboardPresetRequest) (assistantwire.OnboardPresetPreview, error) {
	if err := available(ctx, store); err != nil {
		return assistantwire.OnboardPresetPreview{}, err
	}
	preset, err := resolve(request)
	if err != nil {
		return assistantwire.OnboardPresetPreview{}, err
	}
	changes := make([]assistantwire.OnboardPresetDiff, 0, len(preset.Settings))
	for _, setting := range preset.Settings {
		before, found, err := store.Get(ctx, string(setting.Key))
		if err != nil {
			return assistantwire.OnboardPresetPreview{}, fmt.Errorf("read onboard preset key %q: %w", setting.Key, err)
		}
		if found && !before.Valid() {
			return assistantwire.OnboardPresetPreview{}, fmt.Errorf("%w: stored key %q has an unknown value", ErrUnavailable, setting.Key)
		}
		if found && before == setting.Value {
			continue
		}
		change := assistantwire.OnboardPresetDiff{Key: setting.Key, After: setting.Value}
		if found {
			copy := before
			change.Before = &copy
		}
		changes = append(changes, change)
	}
	return assistantwire.OnboardPresetPreview{Preset: preset, Changes: changes}, nil
}

// Apply recomputes the preview and commits only its changed whitelisted keys.
// No change means no Put call. Existing unrelated profile values are untouched.
func Apply(ctx context.Context, store Store, request assistantwire.OnboardPresetRequest) (assistantwire.OnboardPresetApplyResponse, error) {
	preview, err := Preview(ctx, store, request)
	if err != nil {
		return assistantwire.OnboardPresetApplyResponse{}, err
	}
	response := assistantwire.OnboardPresetApplyResponse{Preview: preview}
	if len(preview.Changes) == 0 {
		return response, nil
	}
	settings := make([]assistantwire.OnboardPresetSetting, 0, len(preview.Changes))
	for _, change := range preview.Changes {
		settings = append(settings, assistantwire.OnboardPresetSetting{Key: change.Key, Value: change.After})
	}
	if err := store.Put(ctx, settings); err != nil {
		return assistantwire.OnboardPresetApplyResponse{}, fmt.Errorf("write onboard preset: %w", err)
	}
	response.Applied = true
	return response, nil
}

// ConditionalStore never falls back to Store.Put. EditConditional reads one
// profile snapshot, gives decide the requested values (including unset), and
// checks the profile and feature revisions together with the returned writes.
// An empty list checks the revisions without writing. Only a proven stale
// revision returns false, nil, so a write with an unknown outcome is not retried.
// CheckConditional probes availability without making any writes.
type ConditionalStore interface {
	CheckConditional(context.Context) error
	EditConditional(ctx context.Context, keys []assistantwire.OnboardPresetKey,
		decide func(map[assistantwire.OnboardPresetKey]assistantwire.OnboardPresetValue) []assistantwire.OnboardPresetSetting) (bool, error)
}

const conditionalAttempts = 8

func applyConditional(ctx context.Context, store ConditionalStore, request assistantwire.OnboardPresetConditionalRequest) (assistantwire.OnboardPresetConditionalResponse, []assistantwire.OnboardPresetConflict, error) {
	if err := validateConditionalChanges(request.Changes); err != nil {
		return assistantwire.OnboardPresetConditionalResponse{}, nil, err
	}
	keys := make([]assistantwire.OnboardPresetKey, 0, len(request.Changes))
	for _, change := range request.Changes {
		keys = append(keys, change.Key)
	}
	for range conditionalAttempts {
		var conflicts []assistantwire.OnboardPresetConflict
		undo := make([]assistantwire.OnboardPresetChange, 0, len(keys))
		matched, err := store.EditConditional(ctx, keys, func(current map[assistantwire.OnboardPresetKey]assistantwire.OnboardPresetValue) []assistantwire.OnboardPresetSetting {
			var writes []assistantwire.OnboardPresetSetting
			for _, change := range request.Changes {
				actual := current[change.Key]
				if actual != change.Before {
					conflicts = append(conflicts, assistantwire.OnboardPresetConflict{Key: change.Key, Expected: change.Before, Actual: actual})
				} else if actual != change.After {
					writes = append(writes, assistantwire.OnboardPresetSetting{Key: change.Key, Value: change.After})
					undo = append(undo, assistantwire.OnboardPresetChange{Key: change.Key, Before: change.After, After: actual})
				}
			}
			if len(conflicts) > 0 {
				return nil
			}
			return writes
		})
		if err != nil {
			return assistantwire.OnboardPresetConditionalResponse{}, nil, err
		}
		if !matched {
			// An unrelated edit can move the revision. Only report a conflict
			// if the requested fields differ in the newly checked snapshot.
			continue
		}
		if len(conflicts) > 0 {
			return assistantwire.OnboardPresetConditionalResponse{}, conflicts, nil
		}
		return assistantwire.OnboardPresetConditionalResponse{
			Applied: len(undo) > 0,
			Undo:    assistantwire.OnboardPresetConditionalRequest{Changes: undo},
		}, nil, nil
	}
	return assistantwire.OnboardPresetConditionalResponse{}, nil, ErrUnavailable
}

func available(ctx context.Context, store Store) error {
	if store == nil {
		return ErrUnavailable
	}
	value, found, err := store.Get(ctx, assistantwire.OnboardPresetsFeatureKey)
	if err != nil {
		return fmt.Errorf("%w: read feature flag: %v", ErrUnavailable, err)
	}
	if !found || !value.Valid() || value.Kind != assistantwire.OnboardPresetValueBoolean || !value.Boolean {
		return ErrUnavailable
	}
	return nil
}
