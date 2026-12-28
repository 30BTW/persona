package pushburst

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const SecretWindow = 30 * time.Second

// ReserveSecret groups alerts only. Each request keeps its own pending card,
// approval, expiry and answer. Never group a short deadline or an unrelated task.
func (l *Limiter) ReserveSecret(now time.Time, manager string, ix proto.Interaction, level string) (func(bool), bool) {
	if l == nil || manager == "" || ix.MachineID == "" || ix.SessionID == "" ||
		ix.Kind == proto.IxElicitation || ix.Kind == proto.IxScreen ||
		(!ix.ExpiresAt.IsZero() && !ix.ExpiresAt.After(now.Add(SecretWindow))) ||
		(!ix.Secret && ix.ToolName != proto.SecretRunTool && ix.ToolName != proto.SecretHandoffTool &&
			!slices.ContainsFunc(ix.Fields, func(f proto.Field) bool { return f.Secret })) {
		return nil, true
	}
	key := KeylessKey(manager, ix.MachineID, ix.SessionID, string(ix.TodoID), level)
	claim, ok := l.secrets.reserveFor(now, key, SecretWindow)
	if !ok {
		return nil, false
	}
	return func(selected bool) { l.secrets.Settle(claim, selected) }, true
}
