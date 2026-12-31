package codexdaemon

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// RemoteReleaseState holds per-connection loaded-list authority and
// thread-level send/rewind reservations. Callers protect all fields under
// codexRemote.mu (Reserve/Unreserve take a caller-provided lock pair or callers
// lock around them). Zero value is ready to use.
type RemoteReleaseState struct {
	loadedIDs        map[string]bool
	loadedSeq        uint64
	loadedFresh      bool
	sendReservations map[string]int
}

// SetLoaded records the authoritative thread/loaded/list set from a completed
// refresh of sequence seq, rejecting older out-of-order refresh snapshots.
func (s *RemoteReleaseState) SetLoaded(seq uint64, ids map[string]bool) bool {
	if seq < s.loadedSeq {
		return false
	}
	s.loadedSeq = seq
	s.loadedIDs = ids
	s.loadedFresh = true
	return true
}

// ClearLoaded clears loaded-list authority when a connection closes.
func (s *RemoteReleaseState) ClearLoaded() {
	s.loadedFresh = false
	s.loadedIDs = nil
	s.loadedSeq = 0
}

// HasLoaded reports whether raw is in the latest complete loaded list.
func (s *RemoteReleaseState) HasLoaded(raw string) bool { return s.loadedIDs[raw] }

// LoadedFresh reports whether a complete loaded list has been recorded on this generation.
func (s *RemoteReleaseState) LoadedFresh() bool { return s.loadedFresh }

// AddReservation increments raw's active send/rewind reservation count.
func (s *RemoteReleaseState) AddReservation(raw string) {
	if raw == "" {
		return
	}
	if s.sendReservations == nil {
		s.sendReservations = map[string]int{}
	}
	s.sendReservations[raw]++
}

// ReleaseReservation decrements raw's active send/rewind reservation count.
func (s *RemoteReleaseState) ReleaseReservation(raw string) {
	if raw == "" {
		return
	}
	if s.sendReservations[raw] <= 1 {
		delete(s.sendReservations, raw)
	} else {
		s.sendReservations[raw]--
	}
}

// Reserved reports whether raw currently has an active send/rewind reservation.
func (s *RemoteReleaseState) Reserved(raw string) bool { return s.sendReservations[raw] > 0 }

// ThreadIdle reports whether a thread has no active turn, status, pending
// post-exit phone plan/interaction, or send reservation.
func (s *RemoteReleaseState) ThreadIdle(raw, status, turn string, startingPersona, hasPhonePlan, hasPhoneAsk bool) bool {
	return turn == "" && !startingPersona && !hasPhonePlan && !hasPhoneAsk &&
		status != proto.StatusWorking && status != proto.StatusBlocked && !s.Reserved(raw)
}

// ThreadReleasable reports whether an exited thread is either idle or blocked
// solely by stale pre-exit (non-phone) interaction cards from before pane exit.
// A pending post-exit phone plan or ask always blocks background release until settled.
func (s *RemoteReleaseState) ThreadReleasable(raw, status, turn, personaTurn string, startingPersona, hasStaleAsk, hasPhonePlan, hasPhoneAsk bool) bool {
	if s.Reserved(raw) || startingPersona || turn != "" || hasPhonePlan || hasPhoneAsk || status == proto.StatusWorking {
		return false
	}
	if status == proto.StatusBlocked {
		return personaTurn == "" && hasStaleAsk
	}
	return true
}

// CanDismissStaleAsks reports whether exit cleanup may clear pre-exit asks/plans
// for raw without touching an active phone-initiated turn.
func (s *RemoteReleaseState) CanDismissStaleAsks(raw, personaTurn string, startingPersona bool) bool {
	return !s.Reserved(raw) && !startingPersona && personaTurn == ""
}

// ReserveWith runs AddReservation under lock and returns an idempotent release
// closure that runs ReleaseReservation under lock.
func (s *RemoteReleaseState) ReserveWith(mu *sync.Mutex, raw string) func() {
	if s == nil || mu == nil || raw == "" {
		return func() {}
	}
	mu.Lock()
	s.AddReservation(raw)
	mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			s.ReleaseReservation(raw)
			mu.Unlock()
		})
	}
}

// RemoteProbe is a single-connection snapshot captured without holding codexRegistry.mu.
type RemoteProbe struct {
	serverID    string
	home        string
	generation  string
	ready       bool
	loadedFresh bool
	hasThread   bool
	provisional bool
	inLoaded    bool
	releasable  bool
}

// NewRemoteProbe constructs a RemoteProbe for EvaluateReleaseProbes.
func NewRemoteProbe(serverID, home, generation string, ready, loadedFresh, hasThread, provisional, inLoaded, releasable bool) RemoteProbe {
	return RemoteProbe{
		serverID:    serverID,
		home:        home,
		generation:  generation,
		ready:       ready,
		loadedFresh: loadedFresh,
		hasThread:   hasThread,
		provisional: provisional,
		inLoaded:    inLoaded,
		releasable:  releasable,
	}
}

type readTurnParams struct {
	ThreadID     string `json:"threadId"`
	IncludeTurns bool   `json:"includeTurns"`
}

// ReadTurnState queries thread/read with includeTurns=true and returns any
// in-progress turn ID, whether the latest turn ended interrupted, and whether
// any turns were returned.
func ReadTurnState(ctx context.Context, call func(ctx context.Context, method string, params, reply any) error, thread string) (turn string, interrupted, hasTurns, ok bool) {
	var reply struct {
		Thread struct {
			Turns []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if call(ctx, "thread/read", readTurnParams{ThreadID: thread, IncludeTurns: true}, &reply) != nil {
		return "", false, false, false
	}
	for _, t := range reply.Thread.Turns {
		if t.Status == "inProgress" {
			turn = t.ID
		}
	}
	hasTurns = len(reply.Thread.Turns) > 0
	interrupted = turn == "" && hasTurns && reply.Thread.Turns[len(reply.Thread.Turns)-1].Status == "interrupted"
	return turn, interrupted, hasTurns, true
}

// SelectWhenBusy decides how an incoming message interacts with a busy thread.
func SelectWhenBusy(planDecision, a2a, literal, blocked, steer, queuesExplicitly bool) WhenBusy {
	switch {
	case planDecision:
		return CarryOutPlan
	case a2a:
		return GiveWay
	case literal:
		return JoinOnly
	case blocked:
		return WaitOnly
	case steer:
		return Join
	case queuesExplicitly:
		return WaitOnly
	}
	return Wait
}

// EvaluateReleaseProbes computes a single-snapshot ReleaseTarget from per-remote probes.
func EvaluateReleaseProbes(serverID, home string, hasSrc bool, serverHomes map[string]string, probes []RemoteProbe) ReleaseTarget {
	readyByID := make(map[string]bool, len(probes))
	var owner RemoteProbe
	ownerCount := 0
	stillLoaded := false
	for _, p := range probes {
		readyByID[p.serverID] = p.ready && p.loadedFresh
		if !hasSrc || p.home != home || !p.ready {
			continue
		}
		if p.hasThread && !p.provisional {
			ownerCount++
			owner = p
		} else if p.inLoaded {
			stillLoaded = true
		}
	}
	if ownerCount > 1 {
		return NewReleaseTarget(false, serverID, "", false, false, true)
	}
	if ownerCount == 1 {
		return NewReleaseTarget(true, owner.serverID, owner.generation, owner.releasable, true, true)
	}
	if !hasSrc || stillLoaded {
		return NewReleaseTarget(false, serverID, "", false, false, true)
	}
	return NewReleaseTarget(false, serverID, "", true, EvaluateServerReadiness(serverID, home, readyByID, serverHomes), false)
}
