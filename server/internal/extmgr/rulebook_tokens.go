package extmgr

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Managed rulebook writes (docs/assistant/rulebooks.md). An extension granted assistant.entries.write may write and
// withdraw rules of the rulebooks the owner set up; the assistant decides everything else. A write is the owner's own
// only when it carries a token this hub handed that extension with a ui.action the owner made on a full-access
// device: one use, within owneraction.UITokenFor. Without one it is stored as the extension's (by enkeep, agent trust).

// ownerUITokenFor is the token a ui.action to extension id carries: one when it is granted assistant.entries.write by
// name, "" otherwise.
func (h *Manager) ownerUITokenFor(id string) string {
	if h.extensions == nil || h.extensions.reg == nil || !h.extensions.reg.HubScopeGranted(id, extension.ScopeAssistantEntriesWrite) {
		return ""
	}
	return h.ownerUITokens.Issue(id, time.Now())
}

// extensionRulebookCall relays assistant.entries.write and assistant.entries.withdraw from extension id to the
// assistant, after checking its live grant by name and spending the owner token it presents.
func (ps *extensions) extensionRulebookCall(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	if ps.reg == nil || !ps.reg.HubScopeGranted(id, extension.ScopeAssistantEntriesWrite) {
		data, _ := json.Marshal(map[string]string{"scope": extension.ScopeAssistantEntriesWrite})
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": requires " + extension.ScopeAssistantEntriesWrite, Data: data}
	}
	if ps.h == nil {
		return nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()}
	}
	var token struct {
		OwnerUIToken string `json:"owner_ui_token"`
	}
	_ = json.Unmarshal(params, &token)
	owner := ps.h.ownerUITokens.Consume(id, token.OwnerUIToken, time.Now())
	var out json.RawMessage
	if err := ps.h.kbAsk(assistantwire.WithEntriesWriter(ctx, id, owner), method, params, &out); err != nil {
		return nil, err
	}
	return out, nil
}
