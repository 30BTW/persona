package imessage

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestRemoteLifecycleProperty runs bounded seeded interleavings of status checks, inbox collects, sharing
// toggles and watch passes against a fake node, then asserts the status contract and non-nil inbox snapshots.
// The race detector validates the fencing and lock discipline; the deterministic operation round-robin keeps
// the property from passing vacuously.
func TestRemoteLifecycleProperty(t *testing.T) {
	seeds := []uint64{11, 29, 73, 137}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		var nodeMu sync.Mutex
		state := "ok"
		handed := true
		var checks, collects, looks, toggles atomic.Int64

		c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			nodeMu.Lock()
			s, h := state, handed
			nodeMu.Unlock()
			switch method {
			case "connector.list":
				raw, _ := json.Marshal(map[string]any{
					"connectors": []map[string]any{{"id": ID, "status": s}},
				})
				return json.Unmarshal(raw, out)
			case "connector.chats", "connector.older", "connector.changes":
				if !h {
					return &ext.Error{Code: "not_handed", Message: "sharing off"}
				}
				raw, _ := json.Marshal(map[string]any{"chats": []any{}})
				return json.Unmarshal(raw, out)
			default:
				return nil
			}
		})

		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		steps := 240
		for i := 0; i < steps; i++ {
			switch i % 6 {
			case 0:
				checks.Add(1)
				wg.Add(1)
				go func() { defer wg.Done(); c.Check(ctx) }()
			case 1:
				collects.Add(1)
				wg.Add(1)
				go func() { defer wg.Done(); _, _ = c.Collect(ctx) }()
			case 2:
				toggles.Add(1)
				on := rng.IntN(2) == 0
				wg.Add(1)
				go func() { defer wg.Done(); c.SetAI(on) }()
			case 3:
				looks.Add(1)
				wg.Add(1)
				go func() { defer wg.Done(); c.Look(ctx, func(string) {}) }()
			case 4:
				nodeMu.Lock()
				if state == "ok" {
					state = "error"
				} else {
					state = "ok"
				}
				nodeMu.Unlock()
			case 5:
				cx, cc := context.WithCancel(ctx)
				cc()
				c.Check(cx)
			}
		}
		wg.Wait()
		cancel()

		st := c.Status(context.Background())
		switch st.State {
		case wire.ConnectorStateOk, wire.ConnectorStateNotConfigured,
			wire.ConnectorStateNoPermission, wire.ConnectorStateError:
		default:
			t.Fatalf("seed=%d invalid status state %q", seed, st.State)
		}
		things, err := c.Collect(context.Background())
		if err != nil || things == nil {
			t.Fatalf("seed=%d Collect = %v, %v", seed, things, err)
		}

		// Recovery: restore a healthy node and sharing, then a synchronous check settles to ok.
		nodeMu.Lock()
		state, handed = "ok", true
		nodeMu.Unlock()
		c.SetAI(true)
		c.Check(context.Background())
		if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
			t.Fatalf("seed=%d final status = %q, want ok", seed, got)
		}

		if checks.Load() == 0 || collects.Load() == 0 || looks.Load() == 0 || toggles.Load() == 0 {
			t.Fatalf("seed=%d coverage gaps checks=%d collects=%d looks=%d toggles=%d",
				seed, checks.Load(), collects.Load(), looks.Load(), toggles.Load())
		}
	}
}
