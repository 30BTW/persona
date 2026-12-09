package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
)

var errAutoFreshSegmentPatch = errors.New("invalid automatic chat section settings")

// A partial override lets existing file settings supply any fields the owner has not edited in Settings.
type autoFreshSegmentPatch struct {
	Enabled        *bool `json:"enabled,omitempty"`
	IdleMinutes    *int  `json:"idle_minutes,omitempty"`
	MinCompactions *int  `json:"min_compactions,omitempty"`
}

func decodeAutoFreshSegmentPatch(raw json.RawMessage) (autoFreshSegmentPatch, error) {
	var p autoFreshSegmentPatch
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("%w: %v", errAutoFreshSegmentPatch, err)
	}
	if p == (autoFreshSegmentPatch{}) {
		return p, errAutoFreshSegmentPatch
	}
	return p, nil
}

type autoFreshSegmentValues struct {
	Enabled        bool `json:"enabled"`
	IdleMinutes    int  `json:"idle_minutes"`
	MinCompactions int  `json:"min_compactions"`
}

func freshSegmentValues(p segmentrotate.Policy) autoFreshSegmentValues {
	return autoFreshSegmentValues{Enabled: p.Enabled(), IdleMinutes: p.IdleMinutes(), MinCompactions: p.MinCompactions()}
}

type autoFreshSegmentView struct {
	autoFreshSegmentValues
	IdleMinutesDefault    int `json:"idle_minutes_default"`
	IdleMinutesMin        int `json:"idle_minutes_min"`
	IdleMinutesMax        int `json:"idle_minutes_max"`
	MinCompactionsDefault int `json:"min_compactions_default"`
	MinCompactionsMax     int `json:"min_compactions_max"`
}

func (s *Service) autoFreshSegmentPolicyFor(saved *autoFreshSegmentPatch) (segmentrotate.Policy, error) {
	cfg, err := readAutoFreshSegmentConfig(s.repositoryConfig)
	if err != nil {
		return segmentrotate.Policy{}, err
	}
	if saved != nil {
		cfg = cfg.WithSettings(saved.Enabled, saved.IdleMinutes, saved.MinCompactions)
	}
	return cfg.Resolve(), cfg.Validate()
}

func (s *Service) autoFreshSegmentView(saved *autoFreshSegmentPatch) *autoFreshSegmentView {
	p, err := s.autoFreshSegmentPolicyFor(saved)
	if err != nil {
		return nil
	}
	return &autoFreshSegmentView{
		autoFreshSegmentValues: freshSegmentValues(p),
		IdleMinutesDefault:     segmentrotate.DefaultIdleMinutes, IdleMinutesMax: segmentrotate.MaxIdleMinutes,
		IdleMinutesMin:        segmentrotate.MinIdleMinutes,
		MinCompactionsDefault: segmentrotate.DefaultMinCompactions, MinCompactionsMax: segmentrotate.MaxMinCompactions,
	}
}

func (s *Service) applyAutoFreshSegment(v *Settings, patch autoFreshSegmentPatch) (segmentrotate.Policy, error) {
	if saved := v.AutoFreshSegment; saved != nil {
		patch.Enabled = cmp.Or(patch.Enabled, saved.Enabled)
		patch.IdleMinutes = cmp.Or(patch.IdleMinutes, saved.IdleMinutes)
		patch.MinCompactions = cmp.Or(patch.MinCompactions, saved.MinCompactions)
	}
	p, err := s.autoFreshSegmentPolicyFor(&patch)
	if err != nil {
		return p, fmt.Errorf("%w: %v", errAutoFreshSegmentPatch, err)
	}
	v.AutoFreshSegment = &patch
	return p, nil
}

func (s *Service) autoFreshSegmentSetting(actions []string) ownSetting {
	return ownSetting{
		Setting:   settings.ManagerEntry(settings.AutoFreshSegmentKey, actions),
		cardTitle: func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_auto_fresh_segment") },
		get: func(ctx context.Context) (string, error) {
			p, err := s.autoFreshSegmentPolicyFor(s.settings(ctx).AutoFreshSegment)
			return string(reversibleSettingJSON(freshSegmentValues(p))), err
		},
		set: s.setAutoFreshSegment,
	}
}

func (s *Service) setAutoFreshSegment(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	patch, err := decodeAutoFreshSegmentPatch(raw)
	if err != nil {
		return nil, err
	}
	v := s.settings(ctx)
	before, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	if err != nil {
		return nil, err
	}
	after, err := s.applyAutoFreshSegment(&v, patch)
	if err != nil {
		return nil, err
	}
	describe := func(l i18n.Lang, p segmentrotate.Policy) string {
		return i18n.T(l, "assistant-settings_tool.describe_auto_fresh_segment", i18n.Args{
			"state":   i18n.T(l, map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}[p.Enabled()]),
			"minutes": p.IdleMinutes(), "count": p.MinCompactions(),
		})
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return idleRotationChangeText(l, "auto_fresh_segment", describe(l, before), describe(l, after))
		},
		apply: func(ctx context.Context) (string, error) {
			_, err := s.updateSettings(ctx, func(v *Settings) error {
				current, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
				if err != nil {
					return err
				}
				if freshSegmentValues(current) != freshSegmentValues(before) {
					return i18n.Err("assistant-settings_tool.auto_fresh_segment_changed")
				}
				_, err = s.applyAutoFreshSegment(v, patch)
				return err
			})
			if err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return i18n.T(s.lang(ctx), "assistant-settings_tool.auto_fresh_segment_saved"), nil
		},
	}, nil
}
