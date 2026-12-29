package assistant

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// InitializeCodexAssistant starts the app-server handshake. The caller verifies
// the reported home before sending the initialized notification.
func InitializeCodexAssistant(ctx context.Context, clientName string, call codex.ModelCall) (string, error) {
	var init struct {
		CodexHome string `json:"codexHome"`
	}
	err := call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": clientName, "title": "Persona", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true, "requestAttestation": false},
	}, &init)
	return init.CodexHome, err
}

// OpenCodexThread treats unarchiving and the one allowed resume retry as
// part of the same thread open. It never retries a fresh start or an input.
func OpenCodexThread(ctx context.Context, resume bool, rawID, label string, open func() error, call codex.ModelCall, logf func(string, ...any)) error {
	err := open()
	if err == nil || !resume || !nodekit.IsCodexArchivedError(err) {
		return err
	}
	logf("assistant codex %s: thread is archived, unarchiving once and retrying resume", label)
	if err := call(ctx, "thread/unarchive", map[string]any{"threadId": rawID}, nil); err != nil {
		return fmt.Errorf("codex thread %s is archived and could not be unarchived: %w", label, err)
	}
	return open()
}
