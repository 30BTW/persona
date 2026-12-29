package assistant

import (
	"context"
	"encoding/json"
	"errors"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/supervisionprompt"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (s *Service) supervisionPromptSetting(member string, actions []string) ownSetting {
	key := "assistant." + member
	return ownSetting{
		Setting: supervisionprompt.Entry(member, actions),
		get: func(ctx context.Context) (string, error) {
			v, ok := s.savedSettings(ctx)
			if !ok {
				return "", errAssistantSettingsUnread
			}
			return v.SupervisionPrompts.Text(member), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
			after, ok := supervisionprompt.Clean(raw)
			if !ok {
				return nil, i18n.Err("assistant-settings_tool.bad_supervision_prompt", i18n.Args{"max": supervisionprompt.MaxBytes})
			}
			v, ok := s.savedSettings(ctx)
			if !ok {
				return nil, errAssistantSettingsUnread
			}
			before := v.SupervisionPrompts.Text(member)
			if before == after {
				return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.supervision_prompt_unchanged")}, nil
			}
			if s.store() == nil {
				return nil, errors.New("no database on this hub")
			}
			assign := func(v *Settings) error { v.SupervisionPrompts.SetText(member, after); return nil }
			applyFn := func(ctx context.Context) (string, error) {
				_, err := s.updateSettingsChecked(ctx, assign, func(v Settings) error {
					if v.SupervisionPrompts.Text(member) != before {
						return approvalops.ErrStale
					}
					return nil
				})
				if err != nil {
					return "", err
				}
				return i18n.T(s.lang(ctx), "assistant-settings_tool.supervision_prompt_saved"), nil
			}
			return &ownChange{
				batchProfile:        &reversibleSetting{assign: assign},
				applyChecksProposal: true,
				preview:             &settingChangePreview{before: before, after: after},
				proposalDigest:      settingProposalDigest(key, "set", before, after),
				cardText: func(l i18n.Lang) string {
					return i18n.T(l, "assistant-settings_tool.change_supervision_prompt", i18n.Args{
						"title":  i18n.T(l, "assistant-settings_tool."+settings.CardTitleKey(key)),
						"before": clipped(l, before), "after": clipped(l, after), "effect": i18n.T(l, "assistant-settings_tool.effect_"+member),
					})
				},
				apply:      applyFn,
				reversible: &reversibleSetting{before: reversibleSettingJSON(before), after: reversibleSettingJSON(after), customSave: applyFn},
			}, nil
		},
	}
}
