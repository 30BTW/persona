//go:build !persona_without_knowledge_history && !persona_without_knowledge_ui && !persona_core_only

package all

import (
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	knowledgehistory "github.com/nwverse/persona/server/internal/modules/knowledge-history"
)

// The knowledge history import's module: its layer, which the assistant reaches through internal/knowledgeuihost.
// persona_without_knowledge_ui, the tag from before the module had its own id (#16266), still leaves it out. The
// module.json mcp_tools names travel with the Provide so the core lists and routes the four kb_history_* tools through
// the same seam (knowledgeuihost.Tools), static per build and switch.
func init() {
	info := knowledgehistory.Module{}.Info()
	modules = append(modules, knowledgehistory.Module{})
	knowledgeuihost.Provide(info.ID, func(h knowledgeuihost.Host) knowledgeuihost.Layer { return knowledgehistory.New(h) }, info.MCPTools...)
}
