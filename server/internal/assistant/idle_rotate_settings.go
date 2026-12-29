package assistant

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/i18n"
)

func idleRotationTitle(l i18n.Lang, key string) string {
	return i18n.T(l, "assistant-settings_tool.title_"+key)
}

func idleRotationChangeText(l i18n.Lang, key string, before, after any) string {
	return i18n.T(l, "assistant-settings_tool.change_idle_auto_rotate", i18n.Args{
		"title": idleRotationTitle(l, key), "before": before, "after": after,
	})
}

func (s *Service) idleAutoRotateSettings(actions []string) []ownSetting {
	enabled := func(ctx context.Context) bool { return s.settings(ctx).Rotation.On() }
	settings := []ownSetting{{
		Setting:   mainchat.DescribeRotation(mainchat.RotateKey, actions),
		get:       func(ctx context.Context) (string, error) { return fmt.Sprint(enabled(ctx)), nil },
		cardTitle: func(l i18n.Lang) string { return idleRotationTitle(l, mainchat.RotateKey) },
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			var value *bool
			if err := json.Unmarshal(raw, &value); err != nil || value == nil {
				return nil, i18n.Err("assistant-settings_tool.bad_idle_auto_rotate")
			}
			return s.setBoolSettingWith(ctx, raw, enabled, i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_rotate_unchanged"),
				func(l i18n.Lang, before, after string) string {
					return idleRotationChangeText(l, mainchat.RotateKey, before, after)
				}, func(v Settings) any { return v.Rotation.Image(mainchat.RotateKey) }, func(v *Settings, on bool) { v.Rotation.Turn(on) },
				i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_rotate_switch_saved"))
		},
	}}
	for _, key := range mainchat.RotationLimitKeys() {
		settings = append(settings, ownSetting{
			Setting:   mainchat.DescribeRotation(key, actions),
			get:       func(ctx context.Context) (string, error) { return fmt.Sprint(s.settings(ctx).Rotation.Int(key)), nil },
			cardTitle: func(l i18n.Lang) string { return idleRotationTitle(l, key) },
			set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
				return s.setIdleRotationLimit(ctx, key, raw)
			},
		})
	}
	return settings
}

func (s *Service) setIdleRotationLimit(ctx context.Context, key string, raw json.RawMessage) (*ownChange, error) {
	var value int
	if json.Unmarshal(raw, &value) != nil {
		value = 0 // no limit takes it
	}
	if err := mainchat.CheckRotationLimit(key, value); err != nil {
		return nil, err
	}
	before := s.settings(ctx).Rotation.Int(key)
	if value == before {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_rotate_unchanged")}, nil
	}
	savedMsg := i18n.T(s.lang(ctx), "assistant-settings_tool.idle_auto_rotate_saved")
	assign := func(v *Settings) error { v.Rotation.SetInt(key, value); return nil }
	return &ownChange{
		cardText: func(l i18n.Lang) string { return idleRotationChangeText(l, key, before, value) },
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, assign); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return savedMsg, nil
		},
		reversible: s.settingsReversible(ctx, before, value, func(v Settings) any { return v.Rotation.Image(key) }, assign, savedMsg, nil),
	}, nil
}
