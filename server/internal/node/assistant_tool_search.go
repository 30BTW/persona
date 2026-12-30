package node

import nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

// Claude Code's tool search policy and in-memory refusal book live in internal/node/assistant/tool_search.go; this
// file keeps the thin root type and *Node adapters for existing callers and tests.

// toolSearchEnv is Claude Code's switch: "true" (or unset) defers, "false" loads every tool up front.
const toolSearchEnv = nodeassistant.ToolSearchEnv

// toolSearchStart is what a claude start does about tool search.
type toolSearchStart struct {
	env      string
	forceOff bool
}

func toolSearchFor(endpoint string, known, own, refused bool) toolSearchStart {
	d := nodeassistant.ToolSearchFor(endpoint, known, own, refused)
	return toolSearchStart{env: d.Env(), forceOff: d.ForceOff()}
}

// noteToolSearchRefused remembers that endpoint refused tool search for launcher running model; it says whether that is
// news.
func (n *Node) noteToolSearchRefused(launcher, model, endpoint string) bool {
	return nodeassistant.DefaultToolSearchRefusals().Note(n.dir, launcher, model, endpoint)
}

// toolSearchRefused reports whether endpoint refused tool search for launcher running model.
func (n *Node) toolSearchRefused(launcher, model, endpoint string) bool {
	return nodeassistant.DefaultToolSearchRefusals().Refused(n.dir, launcher, model, endpoint)
}

// assistantToolSearch is the tool search of a claude start of launcher running model, its endpoint as the compaction
// policy read it (c).
func (n *Node) assistantToolSearch(launcher, model string, c assistantCompaction) toolSearchStart {
	return toolSearchFor(c.endpoint, c.endpointKnown, c.ownToolSearch, n.toolSearchRefused(launcher, model, c.endpoint))
}

// toolSearchStale reports whether p runs a launcher and model whose endpoint has refused tool search since start.
func (n *Node) toolSearchStale(p *nodeassistant.Process) bool {
	return p != nil && nodeassistant.ToolSearchStale(p.StartedWith().Agent, p.StartedWith().ToolSearchOff, n.toolSearchRefused(p.StartedWith().Launcher, p.RunningModel(), p.StartedWith().Endpoint))
}
