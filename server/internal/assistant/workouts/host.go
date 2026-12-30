// Package workouts is the host side of the phone's upload of a finished workout, for the Health space's automatic report
// (docs/assistant/health.md "Automatic workout reports (iOS)"): POST /api/v1/assistant/health/workouts checks who sends
// and hands the report to the claimed Health extension, which checks it, asks for its one-off report task in the Health
// space and keeps its receipt. A workout is recorded before its task may go, so a retried or deleted report does not come
// back; when the task runs, the extension assembles the strength report's prompt again. It moved out of the root package as
// one component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported names.
//
//persona:layer application
package workouts

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is what the workout uploads take from the rest of the assistant: the platform's base and its routes, the
// Health module's strength report (HealthWorkoutReport), and the schedule's lock and write
// (docs/server/architecture.md "The assistant root package"). kernel/assembly/workflows.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// HealthWorkoutReport is the Health module's strength report prompt for workout id in language, assembled now; ok
	// is false without the module, and the task then keeps the prompt it was stored with.
	HealthWorkoutReport(ctx context.Context, id, language string) (assistantwire.StrengthReportPrompt, bool, error)
	// LockedSchedule is the schedule, locked (the caller unlocks sc.Mu), or an error and nothing locked while it could
	// not be read.
	LockedSchedule(ctx context.Context) (*schedule.Schedule, error)
	// SaveLocked saves tasks as the locked schedule's tasks before it publishes them.
	SaveLocked(sc *schedule.Schedule, tasks []schedule.Task) error
}

// AuthorityPort says who owns Health and hands an upload to the claimed plugin. SubmitClaimedWorkout is called without
// the schedule's lock: the plugin answers after it asked EnsureClaimedTask for the report's task.
type AuthorityPort interface {
	HealthClaimed(context.Context) bool
	HealthWorkoutsBlocked(context.Context) bool
	SubmitClaimedWorkout(ctx context.Context, report []byte) error
}

// Option configures explicit collaborator ports on a Component.
type Option func(*Component)

// WithAuthority wires the Health authority port.
func WithAuthority(port AuthorityPort) Option {
	return func(c *Component) { c.authority = port }
}

// Component is the workout uploads. It holds no state of its own, so the root makes one on each use.
type Component struct {
	host      Host
	authority AuthorityPort
}

// New is the workout uploads on h with any explicit collaborator options.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
