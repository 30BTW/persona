package proto

// Node RPCs for a computer's persistent work directory setting (capability nodeproto.WorkDirSetting).
// The node is the sole source of truth (<state>/work-dir.json); PERSONA_WORK_DIR always overrides it.
const (
	MethodMachineWorkDirGet = "machine.work_dir.get" // {} -> MachineWorkDirState
	MethodMachineWorkDirSet = "machine.work_dir.set" // MachineWorkDirSetParams -> MachineWorkDirState
)

// Work directory setting sources reported by machine.work_dir.get / .set.
const (
	WorkDirSourceDefault     = "default"
	WorkDirSourceSetting     = "setting"
	WorkDirSourceEnvironment = "environment"
)

// Stable error codes returned by machine.work_dir.get / .set and relayed by the manager.
const (
	WorkDirErrEnvOverride   = "env_override"
	WorkDirErrUNCNotAllowed = "unc_not_allowed"
	WorkDirErrInvalidPath   = "invalid_path"
	WorkDirErrNotFound      = "not_found"
	WorkDirErrNotDirectory  = "not_directory"
	WorkDirErrNotEmpty      = "not_empty"
	WorkDirErrInvalidConfig = "invalid_config"
	WorkDirErrWriteFailed   = "write_failed"
)

// MachineWorkDirState is the reply to machine.work_dir.get and machine.work_dir.set.
type MachineWorkDirState struct {
	Effective string `json:"effective"`
	Pending   string `json:"pending"`
	Source    string `json:"source"`
	ErrorCode string `json:"error_code"`
}

// MachineWorkDirSetParams is the request body for machine.work_dir.set.
// An empty Path resets the node back to its default state directory on the next restart.
type MachineWorkDirSetParams struct {
	Path string `json:"path"`
}
