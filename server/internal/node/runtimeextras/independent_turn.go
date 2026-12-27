package runtimeextras

import (
	"context"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ProbeIdle requires a live affirmative reply even when all visible work
// belongs to another client.
func ProbeIdle(ctx context.Context, peer *rpc.Peer) bool {
	var reply struct {
		Idle bool `json:"idle"`
	}
	return ctx.Err() == nil && peer != nil && peer.Call(ctx, "runtime.check_idle", struct{}{}, &reply) == nil && reply.Idle
}

type observedTurns map[string]int

// IndependentTurns captures evidence before normalization compacts the list in place.
// Only a local runtime supporting a native probe can make this assertion.
func IndependentTurns(list []proto.Session, eligible bool) observedTurns {
	if !eligible {
		return nil
	}
	var ids observedTurns
	for i := range list {
		s := &list[i]
		if s.Capabilities != nil && s.Capabilities.IndependentTurn && s.Status == proto.StatusWorking &&
			!s.StartedByPersona && !s.Assistant && s.SessionID != "" {
			if ids == nil {
				ids = make(observedTurns)
			}
			ids[s.SessionID] = 0
		}
	}
	// Never let a duplicate id transfer evidence to a different row.
	if len(ids) > 0 {
		for i := range list {
			id := list[i].SessionID
			if _, ok := ids[id]; ok {
				ids[id]++
			}
		}
	}
	return ids
}

// Apply restores evidence to the normalized rows without mutating shared capabilities.
func (ids observedTurns) Apply(out *[]proto.Session) {
	if len(ids) == 0 {
		return
	}
	rows := *out
	for i := range rows {
		s := &rows[i]
		if ids[s.SessionID] == 1 && s.Capabilities != nil && s.Status == proto.StatusWorking && !s.StartedByPersona && !s.Assistant {
			caps := *s.Capabilities
			caps.IndependentTurn = true
			s.Capabilities = &caps
		}
	}
}
