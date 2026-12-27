package assistantwire

const (
	RouteMachineGitStorage       = "GET /api/v1/machines/{mid}/storage/git"
	RouteMachineReclaim          = "POST /api/v1/machines/{mid}/storage/reclaim"
	RouteWorkspaceReclaimSummary = "GET /api/v1/assistant/workspace-reclaim/summary"
	RouteWorkspaceReclaimRun     = "POST /api/v1/assistant/workspace-reclaim/run"
)

func init() {
	Routes = append(Routes, RouteMachineGitStorage, RouteMachineReclaim, RouteWorkspaceReclaimSummary, RouteWorkspaceReclaimRun)
}
