package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// deviceSessionSeen tells a node the user saw one of its sessions (node runtimes_calls.go): a runtime keeping an unread
// mark of its own clears it there too (Paseo, #6299).
const deviceSessionSeen = "session.seen"

// seenCallTimeout bounds telling the node (the runtime's own answer is bounded at 10 s).
var seenCallTimeout = 15 * time.Second

// activityHost connects the session-list owner to the service's lazily resolved store, missing-table sentinel and
// logger. It is created at each use so the store is resolved late and is never cached before it exists.
type activityHost struct{ s *Service }

func (h activityHost) Receipts() fleetinventory.ReceiptStore { return h.s.fleetStore() }

func (h activityHost) MissingTable(err error) bool { return errors.Is(err, errNoTable) }

func (h activityHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// retrySeen reads the seen times again if they could not be read so far, and refreshes the session lists' states
// once they are.
func (s *Service) retrySeen(ctx context.Context) {
	if !s.fleet.list.LoadSeen(ctx, activityHost{s}) {
		return
	}
	for _, m := range s.listFleetMachines(true) {
		s.publishSessions(m.ID)
	}
}

func (s *Service) markSeen(ctx context.Context, machine, session string, observedAt ...time.Time) bool {
	row, ok := s.listedSession(machine, session)
	obs, stale := s.agentPrefs().StaleSeenReceiptFor(machine, session, observedAt, row.UpdatedAt, ok)
	if stale {
		return false
	}
	now := s.fleet.list.MarkRead(ctx, activityHost{s}, machine, session, time.Time{})
	s.agentPrefs().ClearUnreadPromoted(ctx, machine, session, now, obs)
	s.SessionSeen(ctx, SessionSeen{MachineID: machine, SessionID: session, At: now})
	s.publishSessions(machine)
	s.seenToRuntime(machine, session, row)
	s.markSessionOwnerCardsSeen(ctx, machine, session)
	return true
}

// seenToRuntime tells the node of a runtime's session the user saw, while its node lists it as unread (done), #6299: a
// runtime that keeps an unread mark of its own (Paseo's requiresAttention) clears it, so the session is not unread in
// the runtime's own app as well. Only echo the result checked for staleness, even if the list changes before delivery.
func (s *Service) seenToRuntime(machine, session string, row proto.Session) {
	if row.SourceKind != proto.SourceRuntime || row.Status != proto.StatusDone {
		return
	}
	receipt := proto.NewRuntimeSeen(session, row.RuntimeReadTurn())
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), seenCallTimeout)
		defer cancel()
		err := s.nodeCall(ctx, machine, deviceSessionSeen, receipt, nil)
		var re *rpc.Error
		if err != nil && !(errors.As(err, &re) && strings.HasPrefix(re.Message, "unknown method")) {
			s.logf("seen %s on %s: %v", session, machine, err)
		}
	}()
}
