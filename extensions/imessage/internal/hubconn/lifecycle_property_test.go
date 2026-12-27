package hubconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestConnLifecycleProperty exercises Conn's concurrent status, check-generation fence,
// caller-cancellation isolation, revocation generation fence, inbox look sequencing, and
// Watch recovery callback across bounded seeded traces with strict invariants and anti-vacuity gates.
func TestConnLifecycleProperty(t *testing.T) {
	seeds := []uint64{11, 29, 73, 137, 251}

	type coverage struct {
		staleCheckDropped                 atomic.Int64
		callerCancelPreservedOK           atomic.Int64
		invalidReaderStateClamped         atomic.Int64
		becameOKTransitions               atomic.Int64
		revocationsApplied                atomic.Int64
		staleRevokedReadDidNotClearMemory atomic.Int64
		emptyInboxLookNonNil              atomic.Int64
		canceledContextLookAborted        atomic.Int64
	}
	var cov coverage

	validStatusState := func(s string) bool {
		switch s {
		case StateOK, StateNotConfigured, StateNoPermission, StateError:
			return true
		default:
			return false
		}
	}

	assertInvariants := func(t *testing.T, c *Conn, seed uint64, step int) {
		t.Helper()
		st := c.Status(context.Background())
		if !validStatusState(st.State) {
			t.Fatalf("seed=%d step=%d: invalid status state %q (%+v)", seed, step, st.State, st)
		}
		things := c.Collect(context.Background())
		if things == nil {
			t.Fatalf("seed=%d step=%d: Collect returned nil slice", seed, step)
		}
		raw, err := json.Marshal(wire.ConnectorCollectResult{Things: things})
		if err != nil {
			t.Fatalf("seed=%d step=%d: marshal collect: %v", seed, step, err)
		}
		if err := wire.ValidateResult("connector.inbox.collect", raw); err != nil {
			t.Fatalf("seed=%d step=%d: Collect result %s failed wire validation: %v", seed, step, raw, err)
		}
	}

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		last := now.Add(-time.Minute).Format(time.RFC3339Nano)

		var (
			nodeMu          sync.Mutex
			listMode        = "ok" // ok | offline | no_perm | invalid | not_handed
			handed          = true
			emptyChats      = false
			cancelOlderOnce = false
			holdFirstList   chan struct{}
			firstListSeen   chan struct{}
			holdFirstRead   chan struct{}
			firstReadSeen   chan struct{}
		)

		var becameOKCount atomic.Int64
		var c *Conn
		c = New(Config{
			Machine: testMacID,
			Name:    testName(),
			Now:     fixedAt(now),
			Zone:    time.UTC,
			OnBecomeOK: func() {
				becameOKCount.Add(1)
				cov.becameOKTransitions.Add(1)
			},
			Nodes: func(ctx context.Context, _ string, method string, _ any, out any) error {
				if ctx != nil && ctx.Err() != nil {
					return ctx.Err()
				}
				switch method {
				case imessagewire.MethodList:
					nodeMu.Lock()
					hold := holdFirstList
					seen := firstListSeen
					if hold != nil {
						holdFirstList = nil
						firstListSeen = nil
					}
					mode := listMode
					nodeMu.Unlock()

					if hold != nil {
						close(seen)
						select {
						case <-hold:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					switch mode {
					case "ok":
						return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
					case "offline":
						return ErrOffline
					case "no_perm":
						return imessagewire.ErrNoPermission
					case "not_handed":
						return ErrNotHanded
					case "invalid":
						return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"bogus_state"}]}`), out)
					default:
						return ErrReaderNotRunning
					}

				case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges:
					nodeMu.Lock()
					hold := holdFirstRead
					seen := firstReadSeen
					if hold != nil && method == imessagewire.MethodChanges {
						holdFirstRead = nil
						firstReadSeen = nil
					} else {
						hold = nil
					}
					isHanded := handed
					isEmpty := emptyChats
					shouldCancelOlder := cancelOlderOnce && method == imessagewire.MethodOlder
					if shouldCancelOlder {
						cancelOlderOnce = false
					}
					nodeMu.Unlock()

					if hold != nil {
						close(seen)
						<-hold
					}
					if shouldCancelOlder {
						return context.Canceled
					}
					if !isHanded {
						return ErrNotHanded
					}
					switch method {
					case imessagewire.MethodChats:
						if isEmpty {
							return json.Unmarshal([]byte(`{"chats":[]}`), out)
						}
						return json.Unmarshal([]byte(`{"chats":[{"id":"imessage-0123456789ab","name":"Peer","members":[{"handle":"+15550100","name":"Peer"}],"last":"`+last+`","unread":1,"preview":"hello"}]}`), out)
					case imessagewire.MethodOlder:
						return json.Unmarshal([]byte(`{"chat":{"id":"imessage-0123456789ab","name":"Peer","members":[]},"messages":[{"id":"1","at":"`+last+`","kind":"message","text":"hi"}]}`), out)
					case imessagewire.MethodChanges:
						return json.Unmarshal([]byte(`{"batches":[],"next":"22"}`), out)
					}
				}
				return fmt.Errorf("unexpected method %s", method)
			},
		})

		for step := 0; step < 80; step++ {
			op := rng.IntN(8)
			switch op {
			case 0:
				// Normal Check across random node state; verifies OnBecomeOK fires only on non-ok -> ok.
				states := []string{"ok", "offline", "no_perm", "not_handed"}
				nextMode := states[rng.IntN(len(states))]
				prevOK := c.Status(context.Background()).State == StateOK
				prevBecame := becameOKCount.Load()
				nodeMu.Lock()
				listMode = nextMode
				nodeMu.Unlock()
				c.Check(context.Background())
				nowOK := c.Status(context.Background()).State == StateOK
				if prevOK && becameOKCount.Load() != prevBecame {
					t.Fatalf("seed=%d step=%d: OnBecomeOK fired while already OK", seed, step)
				}
				if !prevOK && nowOK && becameOKCount.Load() != prevBecame+1 {
					t.Fatalf("seed=%d step=%d: OnBecomeOK missed non-ok -> ok transition", seed, step)
				}

			case 1:
				// Stale Check generation fence: older failing Check must not overwrite newer OK Check.
				nodeMu.Lock()
				listMode = "offline"
				holdFirstList = make(chan struct{})
				firstListSeen = make(chan struct{})
				hold := holdFirstList
				seen := firstListSeen
				nodeMu.Unlock()

				oldDone := make(chan struct{})
				go func() {
					defer close(oldDone)
					c.Check(context.Background())
				}()
				<-seen

				nodeMu.Lock()
				listMode = "ok"
				nodeMu.Unlock()
				c.Check(context.Background())
				if st := c.Status(context.Background()); st.State != StateOK {
					close(hold)
					<-oldDone
					t.Fatalf("seed=%d step=%d: newer Check failed to set OK: %+v", seed, step, st)
				}
				close(hold)
				<-oldDone
				if st := c.Status(context.Background()); st.State != StateOK {
					t.Fatalf("seed=%d step=%d: stale Check overwrote newer OK: %+v", seed, step, st)
				}
				cov.staleCheckDropped.Add(1)

			case 2:
				// Caller cancellation during Check must preserve healthy OK status.
				nodeMu.Lock()
				listMode = "ok"
				nodeMu.Unlock()
				c.Check(context.Background())
				canceled, cancel := context.WithCancel(context.Background())
				cancel()
				c.Check(canceled)
				if st := c.Status(context.Background()); st.State != StateOK {
					t.Fatalf("seed=%d step=%d: canceled Check poisoned OK status: %+v", seed, step, st)
				}
				cov.callerCancelPreservedOK.Add(1)

			case 3:
				// Invalid reader state must fail closed to StateError.
				nodeMu.Lock()
				listMode = "invalid"
				nodeMu.Unlock()
				c.Check(context.Background())
				if st := c.Status(context.Background()); st.State != StateError {
					t.Fatalf("seed=%d step=%d: invalid reader state produced %+v, want StateError", seed, step, st)
				}
				cov.invalidReaderStateClamped.Add(1)

			case 4:
				// Stale in-flight read across revocation -> recovery must not clear recovered Inbox memory.
				nodeMu.Lock()
				handed = true
				emptyChats = false
				holdFirstRead = make(chan struct{})
				firstReadSeen = make(chan struct{})
				hold := holdFirstRead
				seen := firstReadSeen
				nodeMu.Unlock()

				staleDone := make(chan error, 1)
				go func() {
					_, _, _, err := c.ArchiveChanges(context.Background(), "", 0)
					staleDone <- err
				}()
				<-seen

				// Revoke sharing.
				nodeMu.Lock()
				handed = false
				nodeMu.Unlock()
				if _, _, _, err := c.ArchiveChanges(context.Background(), "1", 0); !errors.Is(err, ErrNotHanded) {
					close(hold)
					<-staleDone
					t.Fatalf("seed=%d step=%d: revocation err = %v, want ErrNotHanded", seed, step, err)
				}
				cov.revocationsApplied.Add(1)
				if got := len(c.Collect(context.Background())); got != 0 {
					close(hold)
					<-staleDone
					t.Fatalf("seed=%d step=%d: revocation left %d things", seed, step, got)
				}

				// Resume sharing and recover Inbox item.
				nodeMu.Lock()
				handed = true
				nodeMu.Unlock()
				if notHanded := c.look(context.Background(), func(string) {}); notHanded {
					close(hold)
					<-staleDone
					t.Fatalf("seed=%d step=%d: recovered look reported not_handed", seed, step)
				}
				if got := len(c.Collect(context.Background())); got != 1 {
					close(hold)
					<-staleDone
					t.Fatalf("seed=%d step=%d: recovered inbox len = %d, want 1", seed, step, got)
				}

				// Release stale gen read; recovered memory must stay intact.
				close(hold)
				if err := <-staleDone; !errors.Is(err, ErrNotHanded) {
					t.Fatalf("seed=%d step=%d: stale read err = %v, want ErrNotHanded", seed, step, err)
				}
				if got := len(c.Collect(context.Background())); got != 1 {
					t.Fatalf("seed=%d step=%d: stale read cleared recovered inbox: len = %d, want 1", seed, step, got)
				}
				cov.staleRevokedReadDidNotClearMemory.Add(1)

			case 5:
				// Empty inbox look must keep non-nil empty JSON array.
				nodeMu.Lock()
				handed = true
				emptyChats = true
				nodeMu.Unlock()
				c.look(context.Background(), func(string) {})
				things := c.Collect(context.Background())
				raw, err := json.Marshal(things)
				if err != nil || things == nil || string(raw) != `[]` {
					t.Fatalf("seed=%d step=%d: empty look Collect produced %s (nil=%v err=%v)", seed, step, raw, things == nil, err)
				}
				cov.emptyInboxLookNonNil.Add(1)

			case 6:
				// Canceled older read during look must abort instead of committing partial inbox rows.
				nodeMu.Lock()
				handed = true
				emptyChats = false
				cancelOlderOnce = true
				nodeMu.Unlock()
				// Clear cached contexts so older is actually queried.
				c.inboxMu.Lock()
				c.contexts = map[string]string{}
				beforeThings := len(c.things)
				c.inboxMu.Unlock()
				var emitted int
				c.look(context.Background(), func(string) { emitted++ })
				if emitted != 0 {
					t.Fatalf("seed=%d step=%d: canceled context look emitted %d scopes", seed, step, emitted)
				}
				if got := len(c.Collect(context.Background())); got != beforeThings {
					t.Fatalf("seed=%d step=%d: canceled context look mutated inbox %d -> %d", seed, step, beforeThings, got)
				}
				cov.canceledContextLookAborted.Add(1)

			case 7:
				// Concurrent read surface check (Status + Detail + Collect + ToolCall).
				nodeMu.Lock()
				handed = true
				emptyChats = false
				nodeMu.Unlock()
				var wg sync.WaitGroup
				wg.Add(3)
				go func() {
					defer wg.Done()
					_ = c.Status(context.Background())
				}()
				go func() {
					defer wg.Done()
					_ = c.Detail(context.Background())
				}()
				go func() {
					defer wg.Done()
					_, _, _ = c.ToolCall(context.Background(), toolChats, json.RawMessage(`{"limit":5}`))
				}()
				wg.Wait()
			}
			assertInvariants(t, c, seed, step)
		}
	}

	// Anti-vacuity gates: guarantee every state transition class actually executed across the seeded traces.
	checks := []struct {
		name string
		got  int64
		min  int64
	}{
		{"staleCheckDropped", cov.staleCheckDropped.Load(), 10},
		{"callerCancelPreservedOK", cov.callerCancelPreservedOK.Load(), 10},
		{"invalidReaderStateClamped", cov.invalidReaderStateClamped.Load(), 5},
		{"becameOKTransitions", cov.becameOKTransitions.Load(), 10},
		{"revocationsApplied", cov.revocationsApplied.Load(), 10},
		{"staleRevokedReadDidNotClearMemory", cov.staleRevokedReadDidNotClearMemory.Load(), 10},
		{"emptyInboxLookNonNil", cov.emptyInboxLookNonNil.Load(), 5},
		{"canceledContextLookAborted", cov.canceledContextLookAborted.Load(), 5},
	}
	for _, chk := range checks {
		if chk.got < chk.min {
			t.Fatalf("anti-vacuity failure: %s = %d, want >= %d", chk.name, chk.got, chk.min)
		}
	}
}
