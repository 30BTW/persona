package assistant

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

var agentKnowledgeToolNames = []string{assistantwire.KBAgentSearch, assistantwire.KBAgentRead}

func isPrivateKnowledgeTool(name string) bool {
	return knowledge.IsFolderTool(name) || slices.Contains(agentKnowledgeToolNames, name)
}

// Discovery and direct calls both require a manager-tracked task link. Work machines
// and guests are refused earlier by the node MCP entry points. A logical
// conversation can run on a different physical computer from its task link.
func (s *Service) agentKnowledgeAllowed(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" || !s.knowledge.On(ctx) {
		return false
	}
	_, linked := s.taskOf(ctx, s.canonical(machine), session)
	return linked
}

func (s *Service) agentKnowledgeCall(ctx context.Context, name string, args json.RawMessage) proto.ToolResult {
	if name == assistantwire.KBAgentSearch {
		var a struct {
			Query string `json:"query"`
			Scope string `json:"scope"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return proto.TextResult("invalid knowledge search arguments", true)
		}
		paths, truncated, err := kb.SearchAgentNotes(ctx, s.knowledge.Dir(), a.Scope, a.Query)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		raw, err := json.Marshal(struct {
			Paths     []string `json:"paths"`
			Truncated bool     `json:"truncated"`
		}{Paths: paths, Truncated: truncated})
		if err != nil {
			return proto.TextResult("knowledge search unavailable", true)
		}
		return proto.TextResult(string(raw), false)
	}
	var a struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return proto.TextResult("invalid knowledge read arguments", true)
	}
	note, err := kb.ReadAgentNote(s.knowledge.Dir(), a.Path)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(note, false)
}
