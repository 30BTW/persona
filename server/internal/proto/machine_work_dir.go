package proto

// Node RPCs for a computer's persistent work directory setting (capability nodeproto.WorkDirSetting).
// The node is the sole source of truth (<state>/work-dir.json); PERSONA_WORK_DIR always overrides it.
const (
	MethodMachineWorkDirGet = "machine.work_dir.get" // {} -> MachineWorkDirState
	MethodMachineWorkDirSet = "machine.work_dir.set" // MachineWorkDirSetParams -> MachineWorkDirState
)

// WorkDirSource identifies where a node's active work directory resolution came from.
type WorkDirSource string

// Work directory setting sources reported by machine.work_dir.get / .set.
const (
	WorkDirSourceDefault     WorkDirSource = "default"
	WorkDirSourceSetting     WorkDirSource = "setting"
	WorkDirSourceEnvironment WorkDirSource = "environment"
)

// WorkDirErrorCode is a stable machine-readable error code returned by machine.work_dir.get / .set.
type WorkDirErrorCode string

// Stable error codes returned by machine.work_dir.get / .set and relayed by the manager.
const (
	WorkDirErrEnvOverride   WorkDirErrorCode = "env_override"
	WorkDirErrUNCNotAllowed WorkDirErrorCode = "unc_not_allowed"
	WorkDirErrInvalidPath   WorkDirErrorCode = "invalid_path"
	WorkDirErrNotFound      WorkDirErrorCode = "not_found"
	WorkDirErrNotDirectory  WorkDirErrorCode = "not_directory"
	WorkDirErrNotEmpty      WorkDirErrorCode = "not_empty"
	WorkDirErrInvalidConfig WorkDirErrorCode = "invalid_config"
	WorkDirErrWriteFailed   WorkDirErrorCode = "write_failed"
)

// MachineWorkDirState is the reply to machine.work_dir.get and machine.work_dir.set.
type MachineWorkDirState struct {
	Effective string           `json:"effective"`
	Pending   string           `json:"pending"`
	Source    WorkDirSource    `json:"source"`
	ErrorCode WorkDirErrorCode `json:"error_code"`
}

// MachineWorkDirSetParams is the request body for machine.work_dir.set.
// An empty Path resets the node back to its default state directory on the next restart.
type MachineWorkDirSetParams struct {
	Path string `json:"path"`
}
