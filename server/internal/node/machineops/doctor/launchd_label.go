package doctor

import (
	"slices"

	"github.com/nwverse/persona/server/internal/compat"
)

// The resident node on a Mac runs as a launchd agent, and the node's children
// inherit its XPC_SERVICE_NAME label. These are the labels a resident node can
// run under (the current loose plist, the bundle-backed SMAppService agent and
// the pre-rename legacy label).

// NodeLaunchdLabel is the resident node's launchd agent, as both installers name it.
const NodeLaunchdLabel = "com.persona.node"

// SMAppServiceNodeLaunchdLabel and SMAppServiceConnectorLaunchdLabel are the
// bundle-backed SMAppService agent labels packaged in Persona Link.app.
const (
	SMAppServiceNodeLaunchdLabel      = "com.persona.link.node"
	SMAppServiceConnectorLaunchdLabel = "com.persona.link.connector"
)

// LegacyNodeLaunchdLabel is the name the installers gave the agent before the
// rename; an installed agent is left as it is.
const LegacyNodeLaunchdLabel = compat.NodeLabel

var nodeLaunchdLabels = []string{SMAppServiceNodeLaunchdLabel, NodeLaunchdLabel, LegacyNodeLaunchdLabel}

// IsNodeLaunchdLabel reports whether name is one of the resident node's labels.
func IsNodeLaunchdLabel(name string) bool { return slices.Contains(nodeLaunchdLabels, name) }

// IsSMAppServiceNodeLabel reports whether label is the bundle-backed node agent.
func IsSMAppServiceNodeLabel(label string) bool { return label == SMAppServiceNodeLaunchdLabel }

// IsSMAppServiceLaunchdLabel reports whether label is either bundle-backed agent.
func IsSMAppServiceLaunchdLabel(label string) bool {
	return label == SMAppServiceNodeLaunchdLabel || label == SMAppServiceConnectorLaunchdLabel
}
