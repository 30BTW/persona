package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// LaunchRestore is the fixed launch credential restored after a failed launcher or permission-mode restart: the
// fields the switch owns, and the read-only/boundary evidence merged onto the current row.
// It carries values, never a field-selection instruction or a mutable record pointer.
type LaunchRestore struct {
	launcher            string
	cwd                 string
	startedAt           time.Time
	model               string
	modelFingerprint    string
	modelEffort         string
	modelSource         modelhttp.Source
	planThen            string
	engineRuntime       string
	mcpPolicy           *recordwire.MCPPolicy
	dispatchReadonly    bool
	boundaryConstraints *proto.BoundaryConstraints
	readonlyRuntime     string
	readonlyOSSandbox   bool
}

// NewLaunchRestore captures the launch facts for a same-id switch rollback.
func NewLaunchRestore(launcher, cwd string, startedAt time.Time, model, fingerprint, effort string, source modelhttp.Source,
	planThen, engineRuntime string, mcpPolicy *recordwire.MCPPolicy, dispatchReadonly bool,
	boundary *proto.BoundaryConstraints, readonlyRuntime string, readonlyOSSandbox bool) *LaunchRestore {
	return &LaunchRestore{
		launcher: launcher, cwd: cwd, startedAt: startedAt, model: model, modelFingerprint: fingerprint,
		modelEffort: effort, modelSource: source, planThen: planThen, engineRuntime: engineRuntime,
		mcpPolicy: mcpPolicy, dispatchReadonly: dispatchReadonly, boundaryConstraints: boundary, readonlyRuntime: readonlyRuntime, readonlyOSSandbox: readonlyOSSandbox,
	}
}

func (r *LaunchRestore) Launcher() string                 { return r.launcher }
func (r *LaunchRestore) Cwd() string                      { return r.cwd }
func (r *LaunchRestore) StartedAt() time.Time             { return r.startedAt }
func (r *LaunchRestore) Model() string                    { return r.model }
func (r *LaunchRestore) ModelFingerprint() string         { return r.modelFingerprint }
func (r *LaunchRestore) ModelEffort() string              { return r.modelEffort }
func (r *LaunchRestore) ModelSource() modelhttp.Source    { return r.modelSource }
func (r *LaunchRestore) PlanThen() string                 { return r.planThen }
func (r *LaunchRestore) EngineRuntime() string            { return r.engineRuntime }
func (r *LaunchRestore) MCPPolicy() *recordwire.MCPPolicy { return r.mcpPolicy }
func (r *LaunchRestore) DispatchReadonly() bool           { return r.dispatchReadonly }
func (r *LaunchRestore) BoundaryConstraints() *proto.BoundaryConstraints {
	return r.boundaryConstraints
}
func (r *LaunchRestore) ReadonlyRuntime() string { return r.readonlyRuntime }
func (r *LaunchRestore) ReadonlyOSSandbox() bool { return r.readonlyOSSandbox }
