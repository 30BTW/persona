package schedule

import (
	"context"
	"time"
)

// fallbackScheduleMachine returns a backup computer for an unbound default scheduled routine when defMachine has
// been physically offline past the configured threshold. The machine owner supplies the fallback list, threshold and
// physical link state; the choice and the threshold comparison are the scheduler's own.
func (c *Component) fallbackScheduleMachine(ctx context.Context, defMachine string, now time.Time) string {
	fallbacks, threshold := c.machineFallback.MachineFallbackConfig(ctx)
	if len(fallbacks) == 0 || defMachine == "" {
		return defMachine
	}
	if !c.machineFallback.MachinePhysicallyOffline(ctx, defMachine) {
		return defMachine
	}
	offlineAt, tracked := c.machineFallback.MachineOfflineSince(defMachine)
	if !tracked || now.Sub(offlineAt) < threshold {
		return defMachine
	}
	for _, cand := range fallbacks {
		if cand == "" || cand == defMachine {
			continue
		}
		if c.machineFallback.MachinePhysicallyOnline(ctx, cand) {
			return cand
		}
	}
	return defMachine
}
