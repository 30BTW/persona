package toolscope

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SetCodeMode builds the change for assistant.code_mode. It applies only while the level the card showed is still saved.
func SetCodeMode(ctx context.Context, raw json.RawMessage, host SettingsHost) (string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
	after, err := codemode.ParseJSON(raw)
	if err != nil {
		return "", nil, nil, err
	}
	before := host.ToolSettings(ctx).CodeMode()
	if before == after {
		return "assistant.code_mode is unchanged", nil, nil, nil
	}
	return "", func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_code_mode", i18n.Args{"before": before, "after": after})
		}, func(ctx context.Context) (string, error) {
			if err := host.UpdateToolSettings(ctx, func(v *Settings) error {
				if v.CodeMode() != before {
					return errors.New("code mode has changed; request a fresh setting change")
				}
				v.UseCodeMode(after)
				return nil
			}); err != nil {
				return "", err
			}
			return fmt.Sprintf("assistant.code_mode is %s from the next tool discovery on.", after), nil
		}, nil
}
