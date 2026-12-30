// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	approvaldurable "github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func withOutboundApproval(ctx context.Context, a approvaldurable.OutboundApproval) context.Context {
	return context.WithValue(ctx, approvaldurable.OutboundApprovalKey{}, a)
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func deleteBefore(messages []connectorwire.ThreadMessage, grantedAt time.Time) []connectorwire.ThreadMessage {
	return slices.DeleteFunc(messages, func(m connectorwire.ThreadMessage) bool { return m.At.Before(grantedAt) })
}

func scopeChanged() error { return i18n.Err("assistant-outbound.scope_changed") }

func outboundvoiceAlreadyDelivered() error {
	return i18n.Err("assistant-outbound.already_delivered")
}

func errInvalidSenderSelection() error { return cardanswer.ErrInvalidSenderSelection }
