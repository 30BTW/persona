package node

import (
	"context"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// observeUpdateThreads reads without resuming/joining a thread, canceling asks or
// replacing the normal display cache. An unread loaded thread is unknown, never
// an idle copy from a previous refresh. The caller owns the total read deadline.
func (c *codexRemote) observeUpdateThreads(ctx context.Context) (doctor.UpdateCodexObservation, error) {
	out := doctor.UpdateCodexObservation{Instance: c.spec.ID, Generation: c.generation, Threads: []doctor.UpdateCodexThread{}}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	c.mu.Lock()
	ready := c.ready
	c.mu.Unlock()
	if !ready || c.spec.ID == "" || c.generation == "" {
		return out, fmt.Errorf("app-server source identity is not ready")
	}
	ids, err := nodekit.LoadedForUpdate(ctx, c.wire.Call)
	if err != nil {
		return out, fmt.Errorf("read complete loaded thread inventory: %w", err)
	}
	slices.Sort(ids)
	for i, id := range ids {
		if !validID(id) || i > 0 && id == ids[i-1] {
			return out, fmt.Errorf("invalid or duplicate loaded thread identity")
		}
		var response struct {
			Thread remoteThreadData `json:"thread"`
		}
		if err := c.wire.Call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": true}, &response); err != nil {
			return out, fmt.Errorf("loaded thread activity unavailable: %w", err)
		}
		d := response.Thread
		if d.ID != id {
			return out, fmt.Errorf("loaded thread read identity conflicts")
		}
		turnStatuses := make([]string, len(d.Turns))
		for j, turn := range d.Turns {
			turnStatuses[j] = turn.Status()
		}
		status := doctor.ClassifyCodexThreadStatus(d.Status.Type(), d.Status.ActiveFlags(), turnStatuses)
		// Keep activity and identity only. Conversation previews, prompts, titles
		// and transcript paths do not belong in an update receipt.
		background, revision, err := nodekit.UpdateBackground(ctx, c.wire.Call, id)
		if err != nil {
			return out, err
		}
		out.Threads = append(out.Threads, doctor.UpdateCodexThread{
			ID:                  id,
			Status:              status,
			Ephemeral:           d.Ephemeral,
			ParentThreadID:      d.ParentThreadID,
			BackgroundTerminals: background,
			BackgroundRevision:  revision,
		})
	}
	finalIDs, err := nodekit.LoadedForUpdate(ctx, c.wire.Call)
	if err != nil {
		return out, fmt.Errorf("recheck loaded thread inventory: %w", err)
	}
	slices.Sort(finalIDs)
	if !slices.Equal(ids, finalIDs) {
		return out, fmt.Errorf("loaded thread inventory changed while being read")
	}
	c.mu.Lock()
	ready = c.ready
	for i := range out.Threads {
		for _, ask := range c.asks {
			if ask.thread == out.Threads[i].ID {
				out.Threads[i].PendingInteractions++
			}
		}
	}
	c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if !ready {
		return out, fmt.Errorf("app-server disconnected during activity read")
	}
	rev := doctor.UpdateDigest(out)
	if rev == "" {
		return out, fmt.Errorf("marshal update observation")
	}
	out.Revision = rev
	return out, nil
}
