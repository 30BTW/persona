package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// WarmRoute identifies a cache-warm circuit by launcher and upstream base URL.
type WarmRoute struct {
	launcher string
	upstream string
}

// NewWarmRoute builds a cache-warm route projection.
func NewWarmRoute(launcher, upstream string) WarmRoute {
	return WarmRoute{launcher: launcher, upstream: upstream}
}

func (r WarmRoute) Launcher() string { return r.launcher }
func (r WarmRoute) Upstream() string { return r.upstream }

// EffectiveCacheWarmExecution folds the policy, tone card and system prompt
// the runtime actually runs into the request execution the warm circuit binds.
// A same-role revision deferred while the runtime works keeps the stored
// values, so the unchanged prefix reuses its proxy instead of switching ports
// and restarting the worker. The resolved-layer attestation flags are left as
// the request attested them; the identity predicate gates comparison on them.
func EffectiveCacheWarmExecution(e modelswitch.Execution, supervisionInstructions, styleInstructions, systemPrompt string) modelswitch.Execution {
	e.SupervisionInstructions = supervisionInstructions
	e.StyleInstructions = styleInstructions
	e.SystemPrompt = systemPrompt
	return e
}

// ReleaseWindow is the portable projection of the root assistantRelease.
type ReleaseWindow struct {
	after     time.Duration
	compactAt int
}

// NewReleaseWindow builds a release-window projection.
func NewReleaseWindow(after time.Duration, compactAt int) ReleaseWindow {
	return ReleaseWindow{after: after, compactAt: compactAt}
}

func (r ReleaseWindow) After() time.Duration { return r.after }
func (r ReleaseWindow) CompactAt() int       { return r.compactAt }
