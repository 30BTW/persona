package assistantwire

// These manager routes require full access and grant no extension scope.
const (
	RouteKBArchiveMaintenance       = "GET /api/v1/kb/archive-maintenance"
	RouteKBArchiveMaintenanceChange = "POST /api/v1/kb/archive-maintenance"
)

func init() {
	Routes = append(Routes, RouteKBArchiveMaintenance, RouteKBArchiveMaintenanceChange)
}
