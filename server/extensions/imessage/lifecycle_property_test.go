package imessage

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

func recentChatsPage(id string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"chats": []map[string]any{{
			"id": id, "name": "Chat " + id, "last": time.Now().UTC().Format(time.RFC3339), "unread": 0,
		}},
	})
	return raw
}

func listStatusPage(state string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"connectors": []map[string]any{{"id": ID, "status": state}},
	})
	return raw
}

func noopChanged(string) {}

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

// TestCheckRapidFenceAppliesNewestCall exhausts the old/new outcome matrix while the newest call count is
// generated, and asserts the monotonic sequence fence keeps the newer status.
func TestCheckRapidFenceAppliesNewestCall(t *testing.T) {
	var cov struct {
		oldOK, oldError, oldCanceled, newOK, newError, newestRuns int
	}
	rapid.Check(t, func(rt *rapid.T) {
		newestRuns := rapid.IntRange(1, 3).Draw(rt, "newest-runs")
		for oldOutcome := 0; oldOutcome < 3; oldOutcome++ {
			for newOutcome := 0; newOutcome < 2; newOutcome++ {
				entered := make(chan struct{})
				release := make(chan struct{})
				var calls atomic.Int32
				var unexpected atomic.Int32
				c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
					if method != "connector.list" {
						unexpected.Add(1)
						return nil
					}
					if calls.Add(1) == 1 {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
						switch oldOutcome {
						case 0:
							return json.Unmarshal(listStatusPage("ok"), out)
						case 1:
							return &ext.Error{Code: "offline", Message: "offline"}
						default:
							return context.Canceled
						}
					}
					if newOutcome == 0 {
						return json.Unmarshal(listStatusPage("ok"), out)
					}
					return &ext.Error{Code: "offline", Message: "offline"}
				})

				var wg sync.WaitGroup
				wg.Add(1)
				go func() { defer wg.Done(); c.Check(context.Background()) }()
				<-entered
				for i := 0; i < newestRuns; i++ {
					c.Check(context.Background())
				}
				close(release)
				wg.Wait()

				if unexpected.Load() != 0 {
					rt.Fatalf("unexpected method calls: %d", unexpected.Load())
				}
				st := c.Status(context.Background())
				if newOutcome == 0 {
					if st.State != wire.ConnectorStateOk {
						rt.Fatalf("old=%d new=%d: newer ok lost, status=%+v", oldOutcome, newOutcome, st)
					}
					cov.newOK++
				} else {
					if st.State != wire.ConnectorStateError || !strings.Contains(st.Error, "不在线") {
						rt.Fatalf("old=%d new=%d: newer offline lost, status=%+v", oldOutcome, newOutcome, st)
					}
					cov.newError++
				}
				switch oldOutcome {
				case 0:
					cov.oldOK++
				case 1:
					cov.oldError++
				default:
					cov.oldCanceled++
				}
				cov.newestRuns += newestRuns
			}
		}
	})

	if cov.oldOK < 10 || cov.oldError < 10 || cov.oldCanceled < 10 || cov.newOK < 10 || cov.newError < 10 {
		t.Fatalf("anti-vacuity fence coverage: %+v", cov)
	}
	if cov.newestRuns == 0 {
		t.Fatal("anti-vacuity: newest-runs generator never drew")
	}
}

// TestLookRapidFenceKeepsNewestPage blocks the oldest Look and runs generated newer Looks, asserting the older
// page (success, error or cancellation) cannot replace the newer inbox snapshot.
func TestLookRapidFenceKeepsNewestPage(t *testing.T) {
	var cov struct {
		oldChats, oldError, oldCanceled, newestRuns int
	}
	rapid.Check(t, func(rt *rapid.T) {
		newestRuns := rapid.IntRange(1, 3).Draw(rt, "newest-runs")
		for oldOutcome := 0; oldOutcome < 3; oldOutcome++ {
			entered := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
				if method != "connector.chats" {
					return nil
				}
				if calls.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
					switch oldOutcome {
					case 0:
						return json.Unmarshal(recentChatsPage("imessage-old"), out)
					case 1:
						return &ext.Error{Code: "offline", Message: "offline"}
					default:
						return context.Canceled
					}
				}
				return json.Unmarshal(recentChatsPage("imessage-new"), out)
			})

			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); c.Look(context.Background(), noopChanged) }()
			<-entered
			for i := 0; i < newestRuns; i++ {
				c.Look(context.Background(), noopChanged)
			}
			close(release)
			wg.Wait()

			things, err := c.Collect(context.Background())
			if err != nil || things == nil || len(things) != 1 || things[0].Thread != "imessage-new" {
				rt.Fatalf("old=%d newestRuns=%d: inbox=%+v err=%v", oldOutcome, newestRuns, things, err)
			}
			switch oldOutcome {
			case 0:
				cov.oldChats++
			case 1:
				cov.oldError++
			default:
				cov.oldCanceled++
			}
			cov.newestRuns += newestRuns
		}
	})

	if cov.oldChats < 10 || cov.oldError < 10 || cov.oldCanceled < 10 {
		t.Fatalf("anti-vacuity look fence coverage: %+v", cov)
	}
}

// TestRevocationRapidGenerationCAS runs revoke/resume interleavings around in-flight reads and asserts a stale
// generation can never populate inbox memory after sharing was revoked, while a fresh read after resume can.
func TestRevocationRapidGenerationCAS(t *testing.T) {
	var cov struct {
		revokeResume, stayRevoked, multiToggle, canceled, freshPopulated int
	}
	rapid.Check(t, func(rt *rapid.T) {
		for scenario := 0; scenario < 4; scenario++ {
			entered := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
				if method != "connector.chats" {
					return nil
				}
				if calls.Add(1) == 1 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
					switch scenario {
					case 0, 2:
						return &ext.Error{Code: "not_handed", Message: "sharing off"}
					case 1:
						return json.Unmarshal(recentChatsPage("imessage-stale"), out)
					default:
						return ctx.Err()
					}
				}
				return json.Unmarshal(recentChatsPage("imessage-fresh"), out)
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); c.Look(ctx, noopChanged) }()
			<-entered

			switch scenario {
			case 0:
				c.SetAI(false)
				c.SetAI(true)
				cov.revokeResume++
			case 1:
				c.SetAI(false)
				cov.stayRevoked++
			case 2:
				c.SetAI(false)
				c.SetAI(true)
				c.SetAI(false)
				c.SetAI(true)
				cov.multiToggle++
			default:
				cancel()
				cov.canceled++
			}

			close(release)
			wg.Wait()

			things, err := c.Collect(context.Background())
			if err != nil || things == nil || len(things) != 0 {
				rt.Fatalf("scenario=%d: stale inbox=%+v err=%v", scenario, things, err)
			}

			c.SetAI(true)
			c.Look(context.Background(), noopChanged)
			things, err = c.Collect(context.Background())
			if err != nil || len(things) != 1 || things[0].Thread != "imessage-fresh" {
				rt.Fatalf("scenario=%d: fresh read did not populate: %+v err=%v", scenario, things, err)
			}
			cov.freshPopulated++
		}
	})

	if cov.revokeResume < 10 || cov.stayRevoked < 10 || cov.multiToggle < 10 ||
		cov.canceled < 10 || cov.freshPopulated < 10 {
		t.Fatalf("anti-vacuity revocation coverage: %+v", cov)
	}
}

func TestReadForPersonaSentinelWhenAIOff(t *testing.T) {
	var calls atomic.Int32
	c := NewRemote("mac-1", "Mac", func(context.Context, string, any, any) error {
		calls.Add(1)
		return nil
	})
	c.SetAI(false)
	var page reader.ChatsPage
	err := c.readForPersona(context.Background(), "connector.chats", map[string]any{}, &page)
	if !errors.Is(err, ErrNotHanded) {
		t.Fatalf("err = %v, want ErrNotHanded", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("host call happened while AI off: %d", calls.Load())
	}
}
