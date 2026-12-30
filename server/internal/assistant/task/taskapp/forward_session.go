package taskapp

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ForwardBinding is an active task session considered for delivery.
type ForwardBinding struct {
	machine, session string
	linkedAt         time.Time
}

func NewForwardBinding(machine, session string, linkedAt time.Time) ForwardBinding {
	return ForwardBinding{machine: machine, session: session, linkedAt: linkedAt}
}

// LatestForwardSession resolves the newest live binding, keeping the newest
// stopped one only if no live binding is available. An unavailable listing
// is distinct from a confirmed missing session during recovery.
func LatestForwardSession(ctx context.Context, active []ForwardBinding, reachable func(string) bool, sessions func(context.Context, string) ([]proto.Session, error), eligible ...func(proto.Session) bool) (session proto.Session, found bool, reason string, unreachable bool) {
	if len(active) == 0 {
		return proto.Session{}, false, "no bound agent on to-do", false
	}
	// Later bindings win ties.
	slices.Reverse(active)
	slices.SortStableFunc(active, func(a, b ForwardBinding) int { return b.linkedAt.Compare(a.linkedAt) })
	machineCache := map[string][]proto.Session{}
	machineErr := map[string]error{}
	var firstStopped *proto.Session
	var lastReason string

	for _, a := range active {
		if !reachable(a.machine) {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s is offline", a.machine)
			}
			continue
		}
		list, cached := machineCache[a.machine]
		if !cached {
			var err error
			list, err = sessions(ctx, a.machine)
			machineCache[a.machine], machineErr[a.machine] = list, err
		}
		if machineErr[a.machine] != nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s unreachable: %v", a.machine, machineErr[a.machine])
			}
			continue
		}
		var matched *proto.Session
		for i := range list {
			if list[i].SessionID == a.session {
				sess := list[i]
				sess.MachineID = a.machine
				matched = &sess
				break
			}
		}
		if matched == nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("bound session %s/%s not found", a.machine, textfmt.Short(a.session))
			}
			continue
		}
		if len(eligible) > 0 && !eligible[0](*matched) {
			continue
		}
		stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
		if !stopped {
			return *matched, true, "", false
		}
		if firstStopped == nil {
			firstStopped = matched
		}
	}
	if firstStopped != nil {
		return *firstStopped, true, "", false
	}
	if lastReason == "" {
		lastReason = "no usable bound agent"
	}
	return proto.Session{}, false, lastReason, machineErr[active[0].machine] != nil
}
