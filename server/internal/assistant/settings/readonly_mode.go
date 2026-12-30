package settings

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PrepareReadonlyMode validates assistant.readonly_mode and builds its card and apply. assign is the same edit for a
// batch, nil when the setting is unchanged. There is no restore image, so every change asks the owner.
func PrepareReadonlyMode[S any](
	raw json.RawMessage,
	before string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	write func(*S, string),
) (change PreparedChange[S], assign func(*S) error, err error) {
	var mode string
	if err := permissions.ReadReadonly(raw, &mode); err != nil {
		return change, nil, err
	}
	if mode == before {
		return PreparedChange[S]{summary: "assistant.readonly_mode is unchanged"}, nil, nil
	}
	if !hasStore() {
		return change, nil, errors.New("no database on this manager")
	}
	assign = func(v *S) error { write(v, mode); return nil }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_readonly_mode", i18n.Args{"before": before, "after": mode})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return "assistant.readonly_mode is " + mode + " for task and pipeline stage starts, retries and follow-ups", nil
		},
	}, assign, nil
}
