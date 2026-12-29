package settings

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AgentReplyWakeKey is the own-setting key for the omitted reply_wake default.
const AgentReplyWakeKey = "assistant.agent_reply_wake_default"

// SetAgentReplyWakeDefault validates the setting and returns the resolved value,
// unchanged summary and card/apply closures. The root provides the current
// value and persistence; it owns reversibility and settings-change
// notifications.
func SetAgentReplyWakeDefault[S any](
	ctx context.Context,
	raw json.RawMessage,
	current string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	currentValue func(S) any,
	write func(*S, string) error,
) (PreparedChange[S], error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return PreparedChange[S]{}, errors.New("value must be immediate, deferred or none")
	}
	mode, known := agentwait.ParseReplyWakeMode(value)
	if !known || value == "" {
		return PreparedChange[S]{}, errors.New("value must be immediate, deferred or none")
	}
	after := mode.String()
	if current == after {
		return PreparedChange[S]{summary: AgentReplyWakeKey + " is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	summary := AgentReplyWakeKey + " is " + after + " for agent_send without reply_wake on supervised tasks"
	assign := func(v *S) error { return write(v, after) }
	return PreparedChange[S]{
		summary: summary,
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_agent_reply_wake_default", i18n.Args{"before": current, "after": after})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return summary, nil
		},
		reversible: &PreparedReversible[S]{
			before:  current,
			after:   after,
			current: currentValue,
			assign:  assign,
			applied: summary,
		},
	}, nil
}
