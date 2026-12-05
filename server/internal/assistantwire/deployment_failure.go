package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// MethodDeploymentFailure reports a local deployment failure through the reporting node's manager.
const MethodDeploymentFailure = "deployment.failure"

// DeploymentFailure is an optional script report. TodoID names an existing task; the manager
// verifies an active Agent binding on the reporting machine before waking its supervisor.
type DeploymentFailure struct {
	TodoID      wireids.TodoID `json:"todo_id"`
	Batch       string         `json:"batch"`
	Stage       string         `json:"stage"`
	Log         string         `json:"log"`
	PRs         []string       `json:"prs,omitempty"`
	Fingerprint string         `json:"fingerprint"`
	Summary     string         `json:"summary"`
}
