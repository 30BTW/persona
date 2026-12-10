package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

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
	ctx = s.mcpDiscoveryContext(ctx, machine, session, assistant)
	base, changed := s.mcpChanges.Snapshot()
	decision := s.toolVisibilityDecision(ctx, machine, session, true)
	if decision.Mode == assistantwire.ToolVisibilityFailClosed {
		return s.mcpVisibilityDiscoveryFailure(ctx, decision)
	}
	cursor := s.mcpVisibilityCursor(ctx, machine, session, assistant, base, decision)
	if since == cursor {
		noteMCPWatchEvent("wait")
		timer := time.NewTimer(mcpToolsHeartbeat)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return mcpDiscoveryUnchanged(cursor, decision, session)
		case <-timer.C:
			noteMCPWatchEvent("heartbeat")
			// A heartbeat also rechecks filter state: expiry and read recovery do not call notify themselves.
			base, _ = s.mcpChanges.Snapshot()
			ctx = s.mcpDiscoveryContext(ctx, machine, session, assistant)
			decision = s.toolVisibilityDecision(ctx, machine, session, true)
			if decision.Mode == assistantwire.ToolVisibilityFailClosed {
				return s.mcpVisibilityDiscoveryFailure(ctx, decision)
			}
			next := s.mcpVisibilityCursor(ctx, machine, session, assistant, base, decision)
			if next == cursor {
				return mcpDiscoveryUnchanged(cursor, decision, session)
			}
		case <-changed:
			base, _ = s.mcpChanges.Snapshot()
		}
	}
	// Filter with a fresh capture and return its decision as the revision too. An admission read and a list read may
	// disagree transiently, but the list and revision a client caches always come from the same effective decision.
	ctx = s.moduleRuntime.Capture(s.mcpDiscoveryContext(ctx, machine, session, assistant))
	decision = s.toolVisibilityDecision(ctx, machine, session, true)
	if decision.Mode == assistantwire.ToolVisibilityFailClosed {
		return s.mcpVisibilityDiscoveryFailure(ctx, decision)
	}
	language := s.toolLanguage(ctx)
	tools, err := s.sessionMCPToolsVisible(ctx, machine, session, assistant, guest, decision, language)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	if tools == nil {
		tools = []proto.Tool{}
	}
	out := map[string]any{"tools": tools, "revision": s.mcpVisibilityCursor(ctx, machine, session, assistant, base, decision), "tool_language": language}
	if session != "" || decision.Mode != assistantwire.ToolVisibilityOpen {
		out["tool_visibility"] = decision
	}
	return out
}

func (s *Service) mcpVisibilityDiscoveryFailure(ctx context.Context, decision assistantwire.ToolVisibilityDecision) map[string]any {
	return map[string]any{
		"error":           i18n.T(s.lang(ctx), "assistant-tool_visibility.unavailable"),
		"tool_visibility": decision,
	}
}

func mcpDiscoveryUnchanged(cursor string, decision assistantwire.ToolVisibilityDecision, session string) map[string]any {
	out := map[string]any{"revision": cursor, "unchanged": true}
	if session != "" || decision.Mode != assistantwire.ToolVisibilityOpen {
		out["tool_visibility"] = decision
	}
	return out
}

func (s *Service) mcpVisibilityCursor(ctx context.Context, machine, session string, assistant bool, base string, decision assistantwire.ToolVisibilityDecision) string {
	base = s.guardDiscoveryCursor(ctx, machine, session, assistant, base)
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
