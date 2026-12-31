package devicewire

// Per-computer work directory setting routes, relayed by the hub to the owning manager.
// PUT takes {"path": "<absolute path>"} (empty string resets to default) from a device with full credentials.
const (
	MachineWorkDirGetRoute = "GET /api/v1/machines/{mid}/work-dir"
	MachineWorkDirPutRoute = "PUT /api/v1/machines/{mid}/work-dir"
)

func init() {
	Routes = append(Routes,
		MachineWorkDirGetRoute,
		MachineWorkDirPutRoute,
	)
}
