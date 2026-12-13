package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// mcpToolsHeartbeat is a discovery heartbeat, not a legacy startup wait. Revision-aware calls never use leaderListWait.
var mcpToolsHeartbeat = 30 * time.Second

// mcpToolsWatchEvent is a test-only observation hook. Production leaves it nil.
var mcpToolsWatchEvent func(string)

func noteMCPWatchEvent(event string) {
	if mcpToolsWatchEvent != nil {
		mcpToolsWatchEvent(event)
	}
}

type revisionDiscoveryKey struct{}

func (s *Service) sessionMCPToolsSince(ctx context.Context, machine, session string, assistant, guest bool, since string) map[string]any {
	if since != "" {
		ctx = context.WithValue(ctx, revisionDiscoveryKey{}, true)
	}
	// Check admission separately. A fresh capture binds the list and revision to the same effective policy.
	admission := s.mcpDiscoveryContext(ctx, machine, session, assistant)
	policy := s.toolVisibilityDecision(admission, machine, session, true)
	if policy.Mode == assistantwire.ToolVisibilityFailClosed {
		return s.mcpVisibilityDiscoveryFailure(admission, policy)
	}
	if assistant {
		s.guardDeniedForDiscovery(admission, machine, session)
	}
	for waited := false; ; waited = true {
		base, changed := s.mcpChanges.Snapshot()
		view := s.moduleRuntime.Capture(s.mcpDiscoveryContext(ctx, machine, session, assistant))
		decision := s.toolVisibilityDecision(view, machine, session, true)
		if decision.Mode == assistantwire.ToolVisibilityFailClosed {
			return s.mcpVisibilityDiscoveryFailure(view, decision)
		}
		language := s.toolLanguage(view)
		tools, err := s.sessionMCPToolsVisible(view, machine, session, assistant, guest, decision, language)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		if tools == nil {
			tools = []proto.Tool{}
		}
		digest, err := exttools.CatalogDigest(tools)
		if err != nil {
			return s.mcpVisibilityDiscoveryFailure(view, decision)
		}
		cursor := s.mcpVisibilityCursor(view, machine, session, assistant, base, decision, digest)
		out := map[string]any{"revision": cursor, "catalog_digest": digest}
		if session != "" || decision.Mode != assistantwire.ToolVisibilityOpen {
			out["tool_visibility"] = decision
		}
		if since != cursor {
			out["tools"], out["tool_language"] = exttools.WireTools(tools), language
			return out
		}
		out["unchanged"] = true
		if waited {
			return out
		}
		noteMCPWatchEvent("wait")
		timer := time.NewTimer(mcpToolsHeartbeat)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return out
		case <-timer.C:
			noteMCPWatchEvent("heartbeat")
		case <-changed:
		}
	}
}

func (s *Service) mcpVisibilityDiscoveryFailure(ctx context.Context, decision assistantwire.ToolVisibilityDecision) map[string]any {
	return map[string]any{
		"error":           i18n.T(s.lang(ctx), "assistant-tool_visibility.unavailable"),
		"tool_visibility": decision,
	}
}

func (s *Service) mcpVisibilityCursor(ctx context.Context, machine, session string, assistant bool, base string, decision assistantwire.ToolVisibilityDecision, catalog string) string {
	base = s.guardDiscoveryCursor(ctx, machine, session, assistant, base) + ":catalog_digest=" + catalog
	if decision.Mode == assistantwire.ToolVisibilityOpen {
		return base
	}
	encoded, _ := json.Marshal(decision)
	digest := sha256.Sum256(encoded)
	return base + ":visibility=" + hex.EncodeToString(digest[:16])
}

// extensionToolsChanged is the extmgr Manager's Options.MCPToolsChanged callback (wired in main.go beside
// TracksChanged): an extension install, upgrade, switch or market change altered the offered mcp_tools set, so
// running personad mcp discovery watches must rotate their cursor and relist.
func (s *Service) extensionToolsChanged() { s.mcpChanges.Notify() }

func (s *Service) mcpDiscoveryContext(ctx context.Context, machine, session string, assistant bool) context.Context {
	if assistant && machine != "" && session != "" {
		row, known := s.session(ctx, machine, session)
		ctx = context.WithValue(ctx, callerSpaceSnapshotKey{}, callerSpaceSnapshot{machine, session, row, known})
	}
	return context.WithValue(ctx, guardDecisionKey{}, &guardDecisionCapture{})
}
