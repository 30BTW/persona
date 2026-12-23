package settings

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/i18n"
)

type CodeModeHost interface {
	CodeModeLevel(context.Context) assistantwire.CodeModeLevel
	SaveCodeMode(context.Context, assistantwire.CodeModeLevel, assistantwire.CodeModeLevel) error
}

func GetCodeMode(ctx context.Context, host CodeModeHost) (string, error) {
	return string(host.CodeModeLevel(ctx)), nil
}

func SetCodeMode(ctx context.Context, raw json.RawMessage, host CodeModeHost) (string, func(i18n.Lang) string, func(context.Context) (string, error), error) {
	after, err := codemode.ParseJSON(raw)
	if err != nil {
		return "", nil, nil, err
	}
	before := host.CodeModeLevel(ctx)
	if before == after {
		return "assistant.code_mode is unchanged", nil, nil, nil
	}
	return "", func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_code_mode", i18n.Args{"before": before, "after": after})
		}, func(ctx context.Context) (string, error) {
			if err := host.SaveCodeMode(ctx, before, after); err != nil {
				return "", err
			}
			return fmt.Sprintf("assistant.code_mode is %s from the next tool discovery on.", after), nil
		}, nil
}
