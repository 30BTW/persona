package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ReadInputIndex projects the input index without caching it. A restored node
// can report just before its runtime attaches. Bridge that race once for
// metadata reads, before the client starts its multi-second failure backoff.
func ReadInputIndex(ctx context.Context, params map[string]any, warmUntil time.Time, call func(context.Context, string, any, any) error) (proto.UserInputIndex, error) {
	var index proto.UserInputIndex
	metaOnly := params["meta_only"] == true
	err := call(ctx, "session.items", params, &index)
	if err != nil && metaOnly && params["strict_read"] != true && awaitInputRuntime(ctx, warmUntil, err) {
		index = proto.UserInputIndex{}
		err = call(ctx, "session.items", params, &index)
	}
	if err == nil && metaOnly {
		// An older node may have returned the legacy index with excerpts.
		for i := range index.Inputs {
			index.Inputs[i] = index.Inputs[i].WithoutExcerpts()
		}
	}
	return index, err
}

func awaitInputRuntime(ctx context.Context, warmUntil time.Time, err error) bool {
	const grace = 120 * time.Millisecond
	var refusal *rpc.Error
	if time.Until(warmUntil) <= grace || !errors.As(err, &refusal) || refusal.Code != "runtime_away" {
		return false
	}
	var detail struct {
		Delivered string `json:"delivered"`
		Reason    string `json:"reason"`
	}
	if json.Unmarshal(refusal.Data, &detail) != nil || detail.Delivered != "none" || detail.Reason != "" {
		return false // includes quarantined runtimes and unknown delivery
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(grace):
		return ctx.Err() == nil && time.Now().Before(warmUntil)
	}
}
