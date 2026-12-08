package assistant

import (
	"context"
	"errors"

	approvalops "github.com/nwverse/persona/server/internal/approval"
)

type attentionPreferenceStore interface {
	SettingsWithAttentionDigest(ctx context.Context, key string, out any) (*int, error)
	PutAttentionDigest(ctx context.Context, minutes int) error
	PutSettingsWithAttentionDigest(ctx context.Context, profile map[string]any, minutes int) error
}

var errAttentionPrefsStore = errors.New("attention preferences need the assistant manager database")

// The first workspace save makes the digest row authoritative. Older clients can still edit it through their
// settings route. Until then, they read and write their existing setting.
func (v *Settings) setAttentionDigest(minutes int, workspaceSave bool) {
	if workspaceSave || v.attentionDigest != nil {
		v.attentionDigest = &minutes
		return
	}
	v.TodosV2DigestWindowMinutes = &minutes
}

func saveSettingsWithAttentionDigest(ctx context.Context, st Store, v Settings) error {
	if v.attentionDigest == nil {
		return st.PutSetting(ctx, settingsKey, v)
	}
	store, ok := st.(attentionPreferenceStore)
	if !ok {
		return errAttentionPrefsStore
	}
	return store.PutSettingsWithAttentionDigest(ctx, map[string]any{settingsKey: v}, *v.attentionDigest)
}

func (s *Service) updateAttentionDigest(ctx context.Context, minutes int, workspaceSave bool, expected *int) (Settings, error) {
	return s.updateSettingsSaveChecked(ctx, func(v *Settings) error {
		v.setAttentionDigest(minutes, workspaceSave)
		return nil
	}, func(ctx context.Context, st Store, v Settings) error {
		if v.attentionDigest == nil {
			return st.PutSetting(ctx, settingsKey, v)
		}
		store, ok := st.(attentionPreferenceStore)
		if !ok {
			return errAttentionPrefsStore
		}
		return store.PutAttentionDigest(ctx, *v.attentionDigest)
	}, func(v Settings) error {
		if expected != nil && v.todosV2DigestWindowMinutes() != *expected {
			return approvalops.ErrStale
		}
		return nil
	})
}
