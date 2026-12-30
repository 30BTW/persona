package codex

import (
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

// StartPorts are what the codexstart argument planner reads of a -c override: its read-only network bit and the
// developer instructions it sets.
func StartPorts() codexstart.Ports {
	return codexstart.NewPorts(
		func(raw string) int { return int(ReadOnlyNetworkConfigBit(raw)) },
		func(raw string) (string, bool) { return modelhttp.CodexOverrideText(raw, "developer_instructions") },
	)
}
