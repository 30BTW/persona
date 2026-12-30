package assistant

import (
	"cmp"
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"slices"
	"time"
)

// supervisorRelayEscalateAfter bounds how long an actionable supervision relay waits for an assigned Assistant
var supervisorRelayEscalateAfter = 30 * time.Minute

type staleSupervisorRelay struct {
	to  string
	msg relayMsg
}

// escalateStaleSupervisorRelays covers queues whose recipient cannot appear in an ordinary session-list drain.
func (s *Service) escalateStaleSupervisorRelays(ctx context.Context, now time.Time) {
	here := s.settings(ctx)
	if here.Main == "" || here.MachineID == "" {
		return
	}
	var stale []staleSupervisorRelay
	b, held := &s.relays, relayQueues{s}.Held
	s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for msg, signals := range queuedSupervision(queues) {
			if to := msg.to; to != here.Main && to != here.BackgroundSupervisor && !held(to) && !msg.Withdrawn && msg.TriedAt.IsZero() && msg.DoubtedAt.IsZero() && msg.Looks == 0 && msg.LookAfter.IsZero() && !msg.Due.After(now) && !b.tries.InDoubt(relayMsgID(to, msg.relayMsg)) && slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.waitsOnDecision() && g.Todo != "" }) && !msg.decisionSince().IsZero() {
				stale = append(stale, staleSupervisorRelay{to: to, msg: msg.relayMsg})
			}
		}
	})
	if len(stale) == 0 {
		return
	}
	ids := make([]string, len(stale))
	for i, item := range stale {
		ids[i] = item.to
	}
	list, missing, rows := supervisequeue.SupervisorRows(ctx, here.MachineID, s.assistantMachines(ctx, here), ids, s.sessions, s.canonical, func(id string) (string, string) {
		home := s.directionMachine(ctx, here, id)
		return home, s.logicalExecutionMachine(ctx, home, id)
	})
	changed := false
	for _, candidate := range stale {
		to, guardFallback, seenRev := candidate.to, false, uint64(0)
		queuedAt := candidate.msg.decisionSince()
		aged := now.Sub(queuedAt) >= supervisorRelayEscalateAfter
		machine := cmp.Or(rows[to].MachineID, s.conversationMachine(ctx, to, ""), here.MachineID)
		if row, ok := rows[to]; ok && !missing[to] && !s.refusalCloses(ctx, machine, to) {
			// Observe even before aged so a zero UpdatedAt starts tracking when the limit first appears.
			if !b.holdCallbacks.CheckUsageLimitEscalation(to, &row, queuedAt, now, supervisorRelayEscalateAfter) || !aged {
				continue
			}
			inFlight, rev := s.convswitch().LimitFallbackSnapshot(ctx, machine, to)
			if inFlight {
				continue
			}
			guardFallback, seenRev = true, rev
		} else if !aged || (!missing[to] && !s.refusalCloses(ctx, machine, to)) {
			continue
		}
		_, _, keep := s.recheckQueuedDigestAt(ctx, to, candidate.msg, true, func(g superviseSignal) (superviseSignal, bool) {
			if !g.waitsOnDecision() || g.Todo == "" || s.recheckDigestTarget(ctx, here, g) != to || (guardFallback && !s.convswitch().LimitFallbackCommitAllowed(ctx, machine, to, seenRev)) {
				return g, false
			}
			why := fmt.Sprintf("Its assigned supervisor conversation %s could not receive this supervision within %s; take over the worker's follow-up (%s: %s).", short(to), supervisorRelayEscalateAfter, g.Kind, clip(oneLine(g.Detail), 300))
			seat, _ := s.activeSupervisor(ctx, to)
			private := s.noticePrivate(ctx, seat.Space, to)
			if private {
				why = sigDecide
			}
			return superviseSignal{Todo: g.Todo, SpaceSlug: seat.Space, RaisedBy: to, Kind: sigDecide, To: here.Main, Unreachable: true, Recipient: to, Key: supervisequeue.EscalationKey(g.Todo, g.Kind, g.Key, private), Detail: why, At: g.At}, true
		})
		changed = changed || !keep
	}
	if changed {
		if mainMachine := here.mainRouteMachine(); s.sameMachine(mainMachine, here.MachineID) {
			s.drainRelays(here.MachineID, list)
		} else if mainList, err := s.sessions(ctx, mainMachine); err == nil {
			s.drainRelays(mainMachine, mainList)
		}
	}
}
