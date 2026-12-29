// Package update owns the node self-update command flow, the admission that
// orders a planned handover against new work, and the replay of a preflight
// failure to the next manager connection.
//
//persona:layer application
package update

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// preflightSendWait bounds one failure-event write so a stalled peer never holds the reload worker.
const preflightSendWait = 2 * time.Second

// PreflightSlot retains one terminal node-update preflight failure until a manager peer accepts it.
//
// The resident handover announcement closes the peer that timed out before the preflight failure is
// reported, so the failure often has no live connection at report time. The slot keeps the exact
// reason and replays it to the next manager peer that registers, which stops the manager from
// waiting out its confirmation window and reporting a misleading version mismatch.
//
// The zero value is ready to use.
type PreflightSlot struct {
	mu      sync.Mutex
	current *proto.NodeUpdatePreflightFailure
}

// Store retains failure for delivery and returns the send operation that delivers this exact
// failure. The captured pointer is the identity used by send to clear the slot only when the same
// failure is still current, so a late receipt cannot clear a newer failure.
func (s *PreflightSlot) Store(id string, cause error) func(context.Context, *rpc.Peer) {
	failure := &proto.NodeUpdatePreflightFailure{ID: id, Error: cause.Error()}
	s.mu.Lock()
	s.current = failure
	s.mu.Unlock()
	return func(ctx context.Context, peer *rpc.Peer) {
		s.send(ctx, peer, failure)
	}
}

// Clear drops any retained failure, for example when a new drain supersedes it.
func (s *PreflightSlot) Clear() {
	s.mu.Lock()
	s.current = nil
	s.mu.Unlock()
}

// pending returns the retained failure, or nil when none is waiting.
func (s *PreflightSlot) pending() *proto.NodeUpdatePreflightFailure {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// Replay sends the retained failure to a newly registered peer, if one is waiting. The write runs
// off the caller's goroutine so a stalled peer cannot hold the registration lock.
func (s *PreflightSlot) Replay(ctx context.Context, peer *rpc.Peer) {
	if failure := s.pending(); failure != nil {
		go s.send(ctx, peer, failure)
	}
}

// send writes failure to peer with a bounded wait and clears the slot once the write is accepted.
// A failed write leaves failure retained so a later peer can receive it. Delivery is best-effort:
// the caller already logs the handover failure and the manager learns the outcome through the
// update confirmation path.
func (s *PreflightSlot) send(ctx context.Context, peer *rpc.Peer, failure *proto.NodeUpdatePreflightFailure) {
	if s == nil || peer == nil || failure == nil {
		return
	}
	send, cancel := context.WithTimeout(ctx, preflightSendWait)
	defer cancel()
	if err := peer.NotifyContext(send, nodeproto.EventUpdatePreflightFailed, *failure); err != nil {
		return
	}
	s.mu.Lock()
	if s.current == failure {
		s.current = nil
	}
	s.mu.Unlock()
}
