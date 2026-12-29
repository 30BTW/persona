package fleetinventory

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChangedOriginMachines returns the distinct computers hosting origin conversations whose todo-only work or supervision
// changed. A new origin with no linked agent still resolves through its session view; the main profile is the fallback
// while a partial snapshot lacks that view.
func ChangedOriginMachines(old, next map[string]proto.WorkState, sessions map[string]assistantwire.SessionView,
	main, mainMachine, profileMachine string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(origin string) {
		mid := ""
		if v, ok := sessions[origin]; ok && v.MachineID != "" {
			mid = v.MachineID
		} else if origin == main {
			mid = mainMachine
			if mid == "" {
				mid = profileMachine
			}
		}
		if mid != "" && !seen[mid] {
			seen[mid] = true
			out = append(out, mid)
		}
	}
	for origin, w := range next {
		if o, ok := old[origin]; !ok || !sameOriginWork(o, w) {
			add(origin)
		}
	}
	for origin := range old {
		if _, ok := next[origin]; !ok {
			add(origin)
		}
	}
	return out
}

func sameOriginWork(a, b proto.WorkState) bool {
	return a.Phase == b.Phase && a.Running == b.Running && a.NeedsYou == b.NeedsYou && a.Failed == b.Failed && a.DoneRecent == b.DoneRecent
}

// SameOriginWork reports whether two origin maps have the same keys, counts and supervision.
func SameOriginWork(a, b map[string]proto.WorkState) bool {
	if len(a) != len(b) {
		return false
	}
	for origin, w := range b {
		old, ok := a[origin]
		if !ok || !sameOriginWork(old, w) {
			return false
		}
	}
	return true
}

// ProjectSupervision decorates only the rows published to clients. The runtime has really stopped:
// its status, delivery queue, channel transcript boundaries and the supervisor's next wake must stay independent.
func ProjectSupervision(rows []proto.Session, work map[string]proto.WorkState, sessions map[string]assistantwire.SessionView) {
	for i := range rows {
		s := &rows[i]
		if !s.Assistant || s.Archived || s.IsDeleted() || s.Starting || s.PendingInteractions > 0 ||
			(s.State != proto.StateIdle && s.State != proto.StateUnread) ||
			(s.Status != proto.StatusIdle && s.Status != proto.StatusDone) ||
			s.TurnError != "" || s.StartError != "" || s.StartErrorCode != "" || s.AwaitsReply {
			continue
		}
		if host := sessions[s.SessionID].MachineID; host != "" && host != s.MachineID {
			continue
		}
		phase := work[s.SessionID].Phase
		if phase == proto.WorkWorking || phase == proto.WorkBlocked {
			s.State, s.BackgroundWorking, s.BackgroundWaiting = proto.StateWorking, true, phase == proto.WorkBlocked
		}
	}
}
