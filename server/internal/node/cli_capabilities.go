package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) cliCapabilityEngine(launcher string) assistantwire.CLIEngine {
	if m, ok := n.managedLauncher(launcher); ok {
		return assistantwire.EngineForCLIName(m.AgentType())
	}
	if engine := assistantwire.EngineForCLIName(launcher); engine != "" {
		return engine
	}
	if runtime := n.runtimes.launcherRuntime(launcher); runtime != nil {
		return assistantwire.EngineForCLIName(runtime.agent())
	}
	probeCache.Lock()
	defer probeCache.Unlock()
	return assistantwire.EngineForCLIName(probeCache.got[launcher].Agent)
}

func init() {
	nodeRPC(assistantwire.DeviceCLICapabilities, func(n *Node, _ context.Context, in assistantwire.CLICapabilitiesRequest) (assistantwire.CLICapabilities, error) {
		return n.cliCapabilities(in), nil
	})
}

func (n *Node) cliCapabilities(in assistantwire.CLICapabilitiesRequest) assistantwire.CLICapabilities {
	return localext.CLICapabilities(in, n.cliCapabilityEngine(in.Launcher), n.home, n.codexHome, n.skillSelection(cmp.Or(in.Cwd, n.assistantDirOf(".persona/assistant"))))
}

// A current profile cannot reconstruct an offline session.
func (n *Node) addContextInventory(s *proto.Session, p *codexListPass) {
	if s.ContextBreakdown() == nil || s.Status == proto.StatusOffline || !filepath.IsAbs(n.home) || s.SourceInstanceID == agyRemoteRuntimeID {
		return
	}
	src := n.contextSources(s, false)
	if p == nil {
		p = newCodexListPass()
	}
	p.inventory.Add(s, n.home, src.Profile, src.Tools, p.stat)
}

func (n *Node) contextSources(s *proto.Session, detail bool) localext.ContextSources {
	src := localext.ContextSources{Home: n.home}
	if detail && (s.Agent == "codex" || s.Agent == "claude") {
		src.TranscriptPath = n.transcriptPath(s.SessionID)
	}
	switch s.Agent {
	case "codex":
		src.Profile = n.codexHomeOf(s.SessionID)
	case "claude":
		if dirs := n.cdirs; dirs != nil {
			dirs.mu.Lock()
			src.Profile = dirs.bySession[s.SessionID].ConfigDir
			dirs.mu.Unlock()
		}
		if src.Profile == "" && !s.Assistant && (n.sessionScope != nil || os.Getenv("CLAUDE_CONFIG_DIR") != "") {
			src.Profile = n.defaultClaudeDir()
		}
		n.mu.Lock()
		if src.TranscriptPath != "" {
			src.Deferred = n.metas[src.TranscriptPath].contextStats.DeferredMCPTools()
		}
		src.Tools = n.ctxTools[s.SessionID]
		n.mu.Unlock()
	case agyAgent:
		if detail || len(s.ContextBreakdown().MCPServers) == 0 {
			conv, _, _ := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
			if detail {
				conv = cmp.Or(conv, n.agyHandoffConversation(s.SessionID))
				src.TranscriptPath = n.agyTranscriptFilePath(conv)
			}
			src.Profile = n.agyRootKnownFor(conv)
		}
	}
	return src
}

func (n *Node) sessionContextDetail(ctx context.Context, id string) (*localext.ContextDetail, error) {
	n.mu.Lock()
	var s *proto.Session
	if !n.sessionProbeAt.IsZero() {
		s = localext.ContextSession(n.sessionProbeList, id, agyRemoteRuntimeID)
	}
	n.mu.Unlock()
	if s != nil {
		if guest, _, _, _, _ := n.guestSessionInfoFast(id, s.Cwd); !guest {
			src := n.contextSources(s, true)
			src.AssistantDir = n.assistantDirOf(".persona/assistant")
			src.MemoryDir, src.Visitor, src.CanonicalSession, src.DiscoverMCP = n.memoryDir(cmp.Or(s.Cwd, src.AssistantDir)), n.isVisitorSession(s.SessionID), n.canonicalAssistantSession(s.SessionID), n.discoverMCP
			return src.Collect(ctx, s)
		}
	}
	return nil, refusal("not_found", i18n.T(i18n.From(ctx), "assistant-conversation_segments.unavailable"), nil)
}
