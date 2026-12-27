package wa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// TestInboxReplySingleflightProperty exercises the two-phase inbox reply deduplication
// protocol under seeded sequential and concurrent workloads with anti-vacuity gates.
func TestInboxReplySingleflightProperty(t *testing.T) {
	var (
		distinctOverlaps    atomic.Int64
		coalescedWaiters    atomic.Int64
		mismatchErrors      atomic.Int64
		cancelledWaiters    atomic.Int64
		failedRetrySuccess  atomic.Int64
		panicRecoveries     atomic.Int64
		accountCacheClears  atomic.Int64
		crossGenSamePayload atomic.Int64
		crossGenDiffPayload atomic.Int64
		crossGenOldErrors   atomic.Int64
		crossGenOldPanics   atomic.Int64
		postGenLogoutBlocks atomic.Int64
		postGenSwitchBlocks atomic.Int64
	)

	const numSeeds = 5
	const roundsPerSeed = 24

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5a5a5a5a5))
		conn, be, st, _ := setupSeededConn(t, DefaultConfig())
		acctSeq := 0

		for round := range roundsPerSeed {
			mode := rng.IntN(7)
			cidA := fmt.Sprintf("s%d-r%d-a", seed, round)
			cidB := fmt.Sprintf("s%d-r%d-b", seed, round)

			switch mode {
			case 0:
				// Distinct ClientIDs execute concurrently without serializing SendText.
				inA, inB := make(chan struct{}), make(chan struct{})
				release := make(chan struct{})
				be.mu.Lock()
				be.onSendTextWith = func(_, _, text string, _ *Message) (SendReceipt, error) {
					if text == "msg-A" {
						close(inA)
					} else if text == "msg-B" {
						close(inB)
					}
					<-release
					return SendReceipt{ID: "OK-" + text, At: conn.now()}, nil
				}
				be.mu.Unlock()

				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					if err := conn.Reply(context.Background(), connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "msg-A", ClientID: cidA}); err != nil {
						t.Errorf("distinct A: %v", err)
					}
				}()
				go func() {
					defer wg.Done()
					if err := conn.Reply(context.Background(), connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "msg-B", ClientID: cidB}); err != nil {
						t.Errorf("distinct B: %v", err)
					}
				}()
				select {
				case <-inA:
				case <-time.After(2 * time.Second):
					t.Fatal("distinct reply A did not enter SendText")
				}
				select {
				case <-inB:
				case <-time.After(2 * time.Second):
					close(release)
					t.Fatal("distinct reply B blocked behind reply A")
				}
				distinctOverlaps.Add(1)
				close(release)
				wg.Wait()

			case 1:
				// Same ClientID coalesces, conflicting text fails, cancelled waiter unblocks promptly.
				entered := make(chan struct{})
				release := make(chan struct{})
				waiterQueued := make(chan struct{}, 2)
				var calls atomic.Int32
				be.mu.Lock()
				be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
					if calls.Add(1) == 1 {
						close(entered)
						<-release
					}
					return SendReceipt{ID: "SF-" + cidA, At: conn.now()}, nil
				}
				be.mu.Unlock()
				conn.replyMu.Lock()
				conn.onReplyWait = func() { waiterQueued <- struct{}{} }
				conn.replyMu.Unlock()

				req := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "same-body", ClientID: cidA}
				bad := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "other-body", ClientID: cidA}

				var wg sync.WaitGroup
				wg.Add(3)
				go func() {
					defer wg.Done()
					if err := conn.Reply(context.Background(), req); err != nil {
						t.Errorf("leader reply: %v", err)
					}
				}()
				<-entered

				go func() {
					defer wg.Done()
					if err := conn.Reply(context.Background(), req); err != nil {
						t.Errorf("coalesced reply: %v", err)
					}
					coalescedWaiters.Add(1)
				}()

				wctx, cancel := context.WithCancel(context.Background())
				go func() {
					defer wg.Done()
					if err := conn.Reply(wctx, req); !errors.Is(err, context.Canceled) {
						t.Errorf("cancelled reply waiter got %v, want context.Canceled", err)
					}
					cancelledWaiters.Add(1)
				}()

				<-waiterQueued
				<-waiterQueued
				cancel()

				if err := conn.Reply(context.Background(), bad); !errors.Is(err, errReplyClientMismatch) {
					close(release)
					t.Fatalf("conflicting in-flight reply got %v, want mismatch", err)
				}
				mismatchErrors.Add(1)

				close(release)
				wg.Wait()
				conn.replyMu.Lock()
				conn.onReplyWait = nil
				conn.replyMu.Unlock()
				if calls.Load() != 1 {
					t.Fatalf("coalesced reply called SendText %d times, want 1", calls.Load())
				}
				if err := conn.Reply(context.Background(), bad); !errors.Is(err, errReplyClientMismatch) {
					t.Fatalf("conflicting completed reply got %v, want mismatch", err)
				}

			case 2:
				// Transient send failure must NOT cache ClientID, allowing subsequent retry to succeed.
				var calls atomic.Int32
				be.mu.Lock()
				be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
					if calls.Add(1) == 1 {
						return SendReceipt{}, errors.New("temporary network failure")
					}
					return SendReceipt{ID: "RETRY-OK", At: conn.now()}, nil
				}
				be.mu.Unlock()
				req := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "retry-me", ClientID: cidA}
				if err := conn.Reply(context.Background(), req); err == nil {
					t.Fatal("first attempt should fail")
				}
				if err := conn.Reply(context.Background(), req); err != nil {
					t.Fatalf("retry after failure failed: %v", err)
				}
				if calls.Load() != 2 {
					t.Fatalf("expected 2 send attempts, got %d", calls.Load())
				}
				failedRetrySuccess.Add(1)

			case 3:
				// Leader panic wakes queued waiter cleanly and allows subsequent retry.
				entered := make(chan struct{})
				release := make(chan struct{})
				waiterQueued := make(chan struct{}, 1)
				be.mu.Lock()
				be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
					close(entered)
					<-release
					panic("send panic")
				}
				be.mu.Unlock()
				conn.replyMu.Lock()
				conn.onReplyWait = func() { waiterQueued <- struct{}{} }
				conn.replyMu.Unlock()

				req := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "panic-body", ClientID: cidA}
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					defer func() { _ = recover() }()
					_ = conn.Reply(context.Background(), req)
				}()
				<-entered
				go func() {
					defer wg.Done()
					if err := conn.Reply(context.Background(), req); !errors.Is(err, errReplyAborted) {
						t.Errorf("waiter after panic got %v, want errReplyAborted", err)
					}
				}()
				<-waiterQueued
				close(release)
				wg.Wait()
				conn.replyMu.Lock()
				conn.onReplyWait = nil
				conn.replyMu.Unlock()

				be.mu.Lock()
				be.onSendTextWith = nil
				be.mu.Unlock()
				if err := conn.Reply(context.Background(), req); err != nil {
					t.Fatalf("retry after panic failed: %v", err)
				}
				panicRecoveries.Add(1)

			case 4:
				// clearSessionCaches resets account dedup state so the same ClientID can be used cleanly after switch.
				be.mu.Lock()
				be.onSendTextWith = nil
				be.mu.Unlock()
				req1 := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "acct-a", ClientID: cidA}
				req2 := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "acct-b", ClientID: cidA}
				if err := conn.Reply(context.Background(), req1); err != nil {
					t.Fatal(err)
				}
				conn.clearSessionCaches()
				if err := conn.Reply(context.Background(), req2); err != nil {
					t.Fatalf("reply after clearSessionCaches failed: %v", err)
				}
				accountCacheClears.Add(1)

			case 5:
				// In-flight reply across account generation switch: old SendText stays blocked while
				// clearSessionCaches advances replyGen; new generation sends with the same ClientID
				// (same or different payload), and old completion (success/error/panic) must neither
				// coalesce with, reject, delete, nor pollute the new generation.
				samePayload := rng.IntN(2) == 0
				oldOutcome := rng.IntN(3) // 0=success, 1=error, 2=panic
				oldEntered := make(chan struct{})
				oldRelease := make(chan struct{})
				newEntered := make(chan struct{})
				newRelease := make(chan struct{})
				waiterQueued := make(chan struct{}, 1)
				var calls atomic.Int32
				be.mu.Lock()
				be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
					n := calls.Add(1)
					if n == 1 {
						close(oldEntered)
						<-oldRelease
						switch oldOutcome {
						case 1:
							return SendReceipt{}, errors.New("old gen transport failed")
						case 2:
							panic("old gen send panic")
						default:
							return SendReceipt{ID: "OLD-" + cidA, At: conn.now()}, nil
						}
					}
					if n == 2 {
						close(newEntered)
						<-newRelease
						return SendReceipt{ID: "NEW-" + cidA, At: conn.now()}, nil
					}
					return SendReceipt{ID: "EXTRA-" + cidA, At: conn.now()}, nil
				}
				be.mu.Unlock()
				conn.replyMu.Lock()
				conn.onReplyWait = func() { waiterQueued <- struct{}{} }
				conn.replyMu.Unlock()

				oldBody := "gen-old-" + cidA
				newBody := oldBody
				if !samePayload {
					newBody = "gen-new-" + cidA
				}
				oldReq := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: oldBody, ClientID: cidA}
				newReq := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: newBody, ClientID: cidA}

				oldDone := make(chan error, 1)
				go func() {
					defer func() {
						if r := recover(); r != nil {
							oldDone <- errReplyAborted
						}
					}()
					oldDone <- conn.Reply(context.Background(), oldReq)
				}()
				<-oldEntered

				conn.clearSessionCaches()

				newLeaderErr := make(chan error, 1)
				go func() { newLeaderErr <- conn.Reply(context.Background(), newReq) }()

				select {
				case <-newEntered:
				case err := <-newLeaderErr:
					close(oldRelease)
					<-oldDone
					conn.replyMu.Lock()
					conn.onReplyWait = nil
					conn.replyMu.Unlock()
					t.Fatalf("seed=%d round=%d samePayload=%v: new generation Reply failed before sending: %v", seed, round, samePayload, err)
				case <-time.After(2 * time.Second):
					close(oldRelease)
					close(newRelease)
					<-oldDone
					conn.replyMu.Lock()
					conn.onReplyWait = nil
					conn.replyMu.Unlock()
					t.Fatalf("seed=%d round=%d samePayload=%v: new generation Reply coalesced onto old in-flight call", seed, round, samePayload)
				}

				// Finish old generation while new generation is still in flight.
				close(oldRelease)
				gotOldErr := <-oldDone
				switch oldOutcome {
				case 0:
					if gotOldErr != nil {
						close(newRelease)
						t.Fatalf("old success returned unexpected err: %v", gotOldErr)
					}
				case 1:
					if gotOldErr == nil {
						close(newRelease)
						t.Fatal("old error returned nil")
					}
					crossGenOldErrors.Add(1)
				case 2:
					if !errors.Is(gotOldErr, errReplyAborted) {
						close(newRelease)
						t.Fatalf("old panic returned %v, want errReplyAborted", gotOldErr)
					}
					crossGenOldPanics.Add(1)
				}

				// New-generation duplicate waiter must still coalesce onto newLeader.
				newWaiterErr := make(chan error, 1)
				go func() { newWaiterErr <- conn.Reply(context.Background(), newReq) }()
				select {
				case <-waiterQueued:
				case <-time.After(2 * time.Second):
					close(newRelease)
					t.Fatalf("seed=%d round=%d: new-generation waiter did not coalesce after old cleanup", seed, round)
				}

				close(newRelease)
				if err := <-newLeaderErr; err != nil {
					t.Fatalf("new leader Reply: %v", err)
				}
				if err := <-newWaiterErr; err != nil {
					t.Fatalf("new waiter Reply: %v", err)
				}
				conn.replyMu.Lock()
				conn.onReplyWait = nil
				conn.replyMu.Unlock()

				if calls.Load() != 2 {
					t.Fatalf("seed=%d round=%d: cross-gen calls = %d, want 2", seed, round, calls.Load())
				}
				// Verify new generation cache holds newReq (not polluted by oldReq).
				if err := conn.Reply(context.Background(), newReq); err != nil {
					t.Fatalf("seed=%d round=%d: post-switch dedup retry failed: %v", seed, round, err)
				}
				if calls.Load() != 2 {
					t.Fatalf("seed=%d round=%d: post-switch dedup retry sent again (calls=%d)", seed, round, calls.Load())
				}
				if samePayload {
					crossGenSamePayload.Add(1)
				} else {
					if err := conn.Reply(context.Background(), oldReq); !errors.Is(err, errReplyClientMismatch) {
						t.Fatalf("seed=%d round=%d: old payload after new completion got %v, want mismatch", seed, round, err)
					}
					crossGenDiffPayload.Add(1)
				}

			case 6:
				// Post-sameGen / pre-recordSentMessage TOCTOU window: pause Reply right after
				// replyMu unlock and run full Logout or switchAccount before releasing store write.
				useLogout := rng.IntN(2) == 0
				withCID := rng.IntN(2) == 0
				staleID := fmt.Sprintf("STALE-%d-%d", seed, round)
				hookEntered := make(chan struct{})
				hookRelease := make(chan struct{})
				be.mu.Lock()
				be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
					return SendReceipt{ID: staleID, At: conn.now()}, nil
				}
				be.mu.Unlock()
				conn.replyMu.Lock()
				conn.onBeforeReplyRecord = func() {
					close(hookEntered)
					<-hookRelease
				}
				conn.replyMu.Unlock()

				req := connector.InboxReply{Thread: "12025550101@s.whatsapp.net", Text: "post-gen-stale"}
				if withCID {
					req.ClientID = cidA
				}
				replyErr := make(chan error, 1)
				go func() { replyErr <- conn.Reply(context.Background(), req) }()
				<-hookEntered

				acctSeq++
				nextAcct := fmt.Sprintf("1202555%04d@s.whatsapp.net", 2000+acctSeq)
				if useLogout {
					if err := conn.Logout(context.Background()); err != nil {
						close(hookRelease)
						<-replyErr
						t.Fatalf("seed=%d round=%d: Logout: %v", seed, round, err)
					}
				} else {
					conn.switchAccount(nextAcct, "")
					conn.mu.Lock()
					conn.selfJID = nextAcct
					conn.mu.Unlock()
				}
				close(hookRelease)
				if err := <-replyErr; err != nil {
					t.Fatalf("seed=%d round=%d: Reply: %v", seed, round, err)
				}
				conn.replyMu.Lock()
				conn.onBeforeReplyRecord = nil
				conn.replyMu.Unlock()

				if _, ok, err := st.GetMessage("12025550101@s.whatsapp.net", staleID); err != nil || ok {
					t.Fatalf("seed=%d round=%d useLogout=%v: stale reply %s wrote into cleaned store (ok=%v err=%v)", seed, round, useLogout, staleID, ok, err)
				}
				chats, _, err := st.ListChats(10, false, true, "all")
				if err != nil {
					t.Fatalf("seed=%d round=%d: ListChats: %v", seed, round, err)
				}
				if len(chats) != 0 {
					t.Fatalf("seed=%d round=%d useLogout=%v: stale reply resurrected %d chat(s)", seed, round, useLogout, len(chats))
				}
				if useLogout {
					postGenLogoutBlocks.Add(1)
					be.mu.Lock()
					be.hasSession = true
					be.connected = true
					be.jid = nextAcct
					be.account = "Reconnected"
					be.mu.Unlock()
					conn.mu.Lock()
					conn.selfJID = nextAcct
					conn.mu.Unlock()
				} else {
					postGenSwitchBlocks.Add(1)
				}
			}

			conn.replyMu.Lock()
			leaked := len(conn.replyRunning)
			cacheLen := len(conn.sentReply)
			conn.replyMu.Unlock()
			if leaked != 0 {
				t.Fatalf("seed=%d round=%d: leaked %d in-flight replies", seed, round, leaked)
			}
			if cacheLen > inboxReplyCacheCap {
				t.Fatalf("seed=%d round=%d: cache exceeded cap %d > %d", seed, round, cacheLen, inboxReplyCacheCap)
			}
		}
	}

	// Verify bounded cache cap enforcement under bursty unique ClientIDs.
	connCap, beCap, _, _ := setupSeededConn(t, DefaultConfig())
	beCap.mu.Lock()
	beCap.onSendTextWith = nil
	beCap.mu.Unlock()
	for i := range inboxReplyCacheCap + 32 {
		if err := connCap.Reply(context.Background(), connector.InboxReply{
			Thread:   "12025550101@s.whatsapp.net",
			Text:     "burst",
			ClientID: "cap-" + strconv.Itoa(i),
		}); err != nil {
			t.Fatalf("burst %d: %v", i, err)
		}
	}
	connCap.replyMu.Lock()
	gotCap := len(connCap.sentReply)
	gotOrder := len(connCap.replyOrder)
	connCap.replyMu.Unlock()
	if gotCap != inboxReplyCacheCap || gotOrder != inboxReplyCacheCap {
		t.Fatalf("bounded cache mismatch: map=%d order=%d want=%d", gotCap, gotOrder, inboxReplyCacheCap)
	}

	if distinctOverlaps.Load() < 3 || coalescedWaiters.Load() < 3 || mismatchErrors.Load() < 3 ||
		cancelledWaiters.Load() < 3 || failedRetrySuccess.Load() < 3 || panicRecoveries.Load() < 3 ||
		accountCacheClears.Load() < 3 || crossGenSamePayload.Load() < 2 || crossGenDiffPayload.Load() < 2 ||
		crossGenOldErrors.Load() < 2 || crossGenOldPanics.Load() < 2 ||
		postGenLogoutBlocks.Load() < 2 || postGenSwitchBlocks.Load() < 2 {
		t.Fatalf("anti-vacuity failure: distinct=%d coalesced=%d mismatch=%d cancelled=%d failedRetry=%d panic=%d clear=%d crossGenSame=%d crossGenDiff=%d crossGenOldErr=%d crossGenOldPanic=%d postGenLogout=%d postGenSwitch=%d",
			distinctOverlaps.Load(), coalescedWaiters.Load(), mismatchErrors.Load(),
			cancelledWaiters.Load(), failedRetrySuccess.Load(), panicRecoveries.Load(), accountCacheClears.Load(),
			crossGenSamePayload.Load(), crossGenDiffPayload.Load(), crossGenOldErrors.Load(), crossGenOldPanics.Load(),
			postGenLogoutBlocks.Load(), postGenSwitchBlocks.Load())
	}
}

// TestDeviceVaultStateMachineProperty verifies Flush/Clear/SetMeta/Reopen invariants
// across seeded sequential and concurrent interleavings, with anti-vacuity gates.
func TestDeviceVaultStateMachineProperty(t *testing.T) {
	var (
		flushes         int
		clears          int
		concurrentClear int
		concurrentDirty int
		reopenChecks    int
	)

	ctx := context.Background()
	for seed := uint64(1); seed <= 4; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x123456789abcdef))
		sec := &blockingSecrets{}
		v, err := OpenDeviceVault(ctx, sec)
		if err != nil {
			t.Fatal(err)
		}
		paired := false
		latestName := ""

		for step := range 12 {
			op := rng.IntN(4)
			if !paired && op != 0 {
				op = 0
			}
			switch op {
			case 0:
				if !paired {
					pairTestVaultDevice(t, v)
					paired = true
				}
				latestName = fmt.Sprintf("User-s%d-k%d", seed, step)
				v.SetMeta(latestName, "12025550199@s.whatsapp.net", "7766554433@lid", latestName)
				if !v.Dirty() {
					t.Fatalf("seed=%d step=%d: vault not dirty after SetMeta", seed, step)
				}
				if err := v.Flush(ctx, false); err != nil {
					t.Fatalf("Flush: %v", err)
				}
				flushes++
				if v.Dirty() {
					t.Fatalf("seed=%d step=%d: vault remained dirty after quiescent Flush", seed, step)
				}
				// Verify reopen matches latest committed metadata.
				v2, err := OpenDeviceVault(ctx, sec)
				if err != nil {
					t.Fatalf("reopen: %v", err)
				}
				gotAcc, _, _, _ := v2.Meta()
				_ = v2.Close(ctx)
				if gotAcc != latestName {
					t.Fatalf("reopen account = %q, want %q", gotAcc, latestName)
				}
				reopenChecks++

			case 1:
				// Concurrent Flush + Clear must never leave resurrected secrets.
				sec.mu.Lock()
				sec.saveEntered = make(chan struct{})
				sec.saveRelease = make(chan struct{})
				sec.blockOnce = sync.Once{}
				sec.mu.Unlock()

				v.SetMeta(fmt.Sprintf("PreClear-%d-%d", seed, step), "12025550199@s.whatsapp.net", "7766554433@lid", "PreClear")
				flushErr := make(chan error, 1)
				go func() { flushErr <- v.Flush(ctx, true) }()
				<-sec.saveEntered
				clearErr := make(chan error, 1)
				go func() { clearErr <- v.Clear(ctx) }()
				close(sec.saveRelease)
				if err := <-flushErr; err != nil {
					t.Fatalf("concurrent Flush: %v", err)
				}
				if err := <-clearErr; err != nil {
					t.Fatalf("concurrent Clear: %v", err)
				}
				sec.mu.Lock()
				sec.saveEntered = nil
				sec.saveRelease = nil
				sec.mu.Unlock()

				raw, _ := sec.Load(ctx)
				if len(raw) != 0 {
					t.Fatalf("seed=%d step=%d: concurrent Clear+Flush resurrected %d bytes", seed, step, len(raw))
				}
				if v.HasPairedDevice(ctx) {
					t.Fatalf("seed=%d step=%d: vault still reports paired after Clear", seed, step)
				}
				paired = false
				latestName = ""
				clears++
				concurrentClear++

			case 2:
				// Mutation arriving while Flush is in flight must keep Dirty()==true.
				sec.mu.Lock()
				sec.saveEntered = make(chan struct{})
				sec.saveRelease = make(chan struct{})
				sec.blockOnce = sync.Once{}
				sec.mu.Unlock()

				v.SetMeta(fmt.Sprintf("Before-%d-%d", seed, step), "12025550199@s.whatsapp.net", "7766554433@lid", "Before")
				flushErr := make(chan error, 1)
				go func() { flushErr <- v.Flush(ctx, true) }()
				<-sec.saveEntered
				latestName = fmt.Sprintf("During-%d-%d", seed, step)
				v.SetMeta(latestName, "12025550199@s.whatsapp.net", "7766554433@lid", latestName)
				close(sec.saveRelease)
				if err := <-flushErr; err != nil {
					t.Fatalf("in-flight Flush: %v", err)
				}
				sec.mu.Lock()
				sec.saveEntered = nil
				sec.saveRelease = nil
				sec.mu.Unlock()

				if !v.Dirty() {
					t.Fatalf("seed=%d step=%d: concurrent SetMeta during Flush lost dirty state", seed, step)
				}
				concurrentDirty++
				if err := v.Flush(ctx, false); err != nil {
					t.Fatalf("follow-up Flush: %v", err)
				}
				flushes++

			case 3:
				if err := v.Clear(ctx); err != nil {
					t.Fatalf("Clear: %v", err)
				}
				raw, _ := sec.Load(ctx)
				if len(raw) != 0 {
					t.Fatalf("Clear left %d bytes in secrets", len(raw))
				}
				paired = false
				latestName = ""
				clears++
			}
		}
		if err := v.Close(ctx); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}

	if flushes < 8 || clears < 4 || concurrentClear < 2 || concurrentDirty < 2 || reopenChecks < 4 {
		t.Fatalf("anti-vacuity failure: flushes=%d clears=%d concurrentClear=%d concurrentDirty=%d reopen=%d",
			flushes, clears, concurrentClear, concurrentDirty, reopenChecks)
	}
}

type gatedLoginBackend struct {
	*fakeBackend
	onStart func()
}

func (g *gatedLoginBackend) StartLogin(ctx context.Context) (LoginSession, error) {
	if g.onStart != nil {
		g.onStart()
	}
	return g.fakeBackend.StartLogin(ctx)
}

// TestConnLifecycleGenerationProperty tests session generation fencing and login
// cancellation invariants across seeded sequences of connect, logout, remote logout,
// account switch, concurrent backend history-sync/LID-canonicalize, login races,
// and stale callbacks, with anti-vacuity gates.
func TestConnLifecycleGenerationProperty(t *testing.T) {
	var (
		connectEvents         int
		localLogouts          int
		remoteLogouts         int
		staleDropped          int
		supersededLogins      int
		closedStreamFails     int
		historySyncFenced     int
		canonicalizeLIDFenced int
		activeBackendWrites   int
	)

	ctx := context.Background()
	for seed := uint64(1); seed <= 4; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0xf00dbabe12345678))
		conn, be, st, now := setupSeededConn(t, DefaultConfig())
		gbe := &gatedLoginBackend{fakeBackend: be}
		conn.backend = gbe
		wc := &waClient{store: st}
		var staleCBs []BackendCallbacks
		signedIn := true
		acctCounter := 0

		for step := range 36 {
			op := rng.IntN(8)
			switch op {
			case 0:
				// Fresh connection for current generation.
				cb := conn.callbacks()
				acc := fmt.Sprintf("Acct-%d-%d", seed, step)
				jid := fmt.Sprintf("1202555%04d@s.whatsapp.net", (step%3)+1)
				be.mu.Lock()
				be.hasSession = true
				be.connected = true
				be.account = acc
				be.jid = jid
				be.mu.Unlock()
				cb.OnConnected(acc, jid, "")
				signedIn = true
				connectEvents++
				if got := conn.Status(ctx).State; got != connector.StateOK {
					t.Fatalf("seed=%d step=%d: expected StateOK after OnConnected, got %q", seed, step, got)
				}

			case 1:
				// Capture callbacks then local Logout: captured callbacks become stale.
				staleCBs = append(staleCBs, conn.callbacks())
				if err := conn.Logout(ctx); err != nil {
					t.Fatalf("Logout: %v", err)
				}
				signedIn = false
				localLogouts++
				if got := conn.Status(ctx).State; got != connector.StateNotSignedIn {
					t.Fatalf("seed=%d step=%d: expected StateNotSignedIn after Logout, got %q", seed, step, got)
				}

			case 2:
				// Remote OnLoggedOut invalidates current generation.
				cb := conn.callbacks()
				staleCBs = append(staleCBs, cb)
				cb.OnLoggedOut("unlinked")
				signedIn = false
				remoteLogouts++
				if got := conn.Status(ctx).State; got != connector.StateNotSignedIn {
					t.Fatalf("seed=%d step=%d: expected StateNotSignedIn after OnLoggedOut, got %q", seed, step, got)
				}

			case 3:
				// Deliver stale events from older generations: must NEVER clobber status or repopulate store when signed out.
				if len(staleCBs) == 0 {
					continue
				}
				scb := staleCBs[rng.IntN(len(staleCBs))]
				statusBefore := conn.Status(ctx)
				chatsBefore, _, _ := st.ListChats(100, false, true, "all")
				scb.OnDisconnected(errors.New("stale disconnect"))
				scb.OnContact(Contact{JID: "12025550999@s.whatsapp.net", FullName: "Ghost"})
				scb.OnChat(Chat{JID: "12025550998@s.whatsapp.net", Kind: "dm", Name: "Ghost History"})
				scb.OnLIDMapping(LIDPair{LID: "998000111@lid", PN: "12025550998@s.whatsapp.net"})
				scb.OnMessage(Message{
					ChatJID:   "12025550999@s.whatsapp.net",
					ID:        fmt.Sprintf("GHOST-%d-%d", seed, step),
					SenderJID: "12025550999@s.whatsapp.net",
					Type:      "TEXT",
					Text:      "ghost",
					At:        now,
				}, Chat{Kind: "dm"}, true)
				scb.OnLoggedOut("stale logout")
				staleDropped++
				statusAfter := conn.Status(ctx)
				chatsAfter, _, _ := st.ListChats(100, false, true, "all")
				if statusAfter.State != statusBefore.State || statusAfter.Account != statusBefore.Account {
					t.Fatalf("seed=%d step=%d: stale callbacks mutated status %+v -> %+v", seed, step, statusBefore, statusAfter)
				}
				if !signedIn && len(chatsAfter) != 0 {
					t.Fatalf("seed=%d step=%d: stale callbacks repopulated %d chats while signed out", seed, step, len(chatsAfter))
				}
				if len(chatsAfter) != len(chatsBefore) {
					t.Fatalf("seed=%d step=%d: stale callbacks altered chat count %d -> %d", seed, step, len(chatsBefore), len(chatsAfter))
				}

			case 4:
				// Start QR login that is deterministically superseded by Logout while StartLogin is in flight:
				// the returned session must be cancelled and must never be installed as pending.
				ls := newFakeLoginSession()
				ls.events <- LoginEvent{QRCode: "2@late-qr"}
				inStart := make(chan struct{})
				releaseStart := make(chan struct{})
				be.mu.Lock()
				be.nextLogin = ls
				be.mu.Unlock()
				gbe.onStart = func() {
					close(inStart)
					<-releaseStart
				}

				done := make(chan connector.Prompt, 1)
				go func() {
					p, _ := conn.LoginStep(ctx, stepMethod, map[string]string{"method": "qr"})
					done <- p
				}()
				<-inStart
				if err := conn.Logout(ctx); err != nil {
					close(releaseStart)
					t.Fatalf("Logout during login: %v", err)
				}
				signedIn = false
				close(releaseStart)
				p := <-done
				gbe.onStart = nil

				if p.Step != stepMethod || p.Error == "" {
					t.Fatalf("seed=%d step=%d: superseded login returned %+v, want cancelled method prompt", seed, step, p)
				}
				ls.mu.Lock()
				cancelled := ls.cancelled
				ls.mu.Unlock()
				if !cancelled {
					t.Fatalf("seed=%d step=%d: superseded login session was not cancelled", seed, step)
				}
				conn.loginMu.Lock()
				pendingLeft := conn.pending
				conn.loginMu.Unlock()
				if pendingLeft != nil {
					t.Fatalf("seed=%d step=%d: Logout left dangling pending login", seed, step)
				}
				supersededLogins++

			case 5:
				// Closed login event stream must terminate immediately without hanging.
				ls := newFakeLoginSession()
				close(ls.events)
				be.mu.Lock()
				be.nextLogin = ls
				be.mu.Unlock()
				p, err := conn.LoginStep(ctx, stepMethod, map[string]string{"method": "qr"})
				if err != nil || p.Step != stepMethod || p.Error == "" {
					t.Fatalf("seed=%d step=%d: closed login stream gave prompt=%+v err=%v", seed, step, p, err)
				}
				closedStreamFails++

			case 6:
				// Concurrent processHistorySync paused before UpsertChat while Logout or switchAccount wipes store.
				useLogout := rng.IntN(2) == 0
				histChat := fmt.Sprintf("1202555%04d@s.whatsapp.net", 5000+step)
				histLID := fmt.Sprintf("5000%04d@lid", step)
				acctCounter++
				curAcct := fmt.Sprintf("1202555%04d@s.whatsapp.net", 7000+acctCounter)
				conn.mu.Lock()
				if conn.selfJID == "" {
					conn.selfJID = curAcct
				}
				selfJID := conn.selfJID
				conn.mu.Unlock()
				selfParsed, _ := ParseCanonicalJID(selfJID)
				cli := whatsmeow.NewClient(&store.Device{ID: &selfParsed}, waLog.Noop)

				baseCB := conn.callbacks()
				staleCBs = append(staleCBs, baseCB)
				entered := make(chan struct{})
				release := make(chan struct{})
				var once sync.Once
				wrapped := baseCB
				wrapped.OnLIDMapping = func(pair LIDPair) {
					once.Do(func() { close(entered) })
					<-release
					baseCB.OnLIDMapping(pair)
				}
				evt := &events.HistorySync{
					Data: &waHistorySync.HistorySync{
						Conversations: []*waHistorySync.Conversation{{
							ID:          proto.String(histChat),
							PnJID:       proto.String(histChat),
							LidJID:      proto.String(histLID),
							DisplayName: proto.String("Stale History"),
							UnreadCount: proto.Uint32(2),
						}},
					},
				}

				done := make(chan struct{})
				go func() {
					defer close(done)
					wc.processHistorySync(ctx, cli, evt, wrapped)
				}()
				<-entered

				if useLogout {
					if err := conn.Logout(ctx); err != nil {
						close(release)
						<-done
						t.Fatalf("seed=%d step=%d: Logout: %v", seed, step, err)
					}
					signedIn = false
				} else {
					acctCounter++
					nextAcct := fmt.Sprintf("1202555%04d@s.whatsapp.net", 7000+acctCounter)
					conn.switchAccount(nextAcct, "")
					conn.mu.Lock()
					conn.selfJID = nextAcct
					conn.mu.Unlock()
					signedIn = true
				}
				close(release)
				<-done

				if _, ok, err := st.GetChat(histChat); err != nil || ok {
					t.Fatalf("seed=%d step=%d useLogout=%v: stale processHistorySync wrote chat %s (ok=%v err=%v)", seed, step, useLogout, histChat, ok, err)
				}
				if pn, ok := st.ResolveLIDToPN(histLID); ok {
					t.Fatalf("seed=%d step=%d useLogout=%v: stale processHistorySync wrote LID %s -> %s", seed, step, useLogout, histLID, pn)
				}
				historySyncFenced++

			case 7:
				// Concurrent canonicalize PutLIDMapping vs Logout/switchAccount, plus active-gen write check.
				useLogout := rng.IntN(2) == 0
				lidNum := fmt.Sprintf("6000%04d", step)
				lidStr := lidNum + "@lid"
				pnJID := types.NewJID(fmt.Sprintf("1202555%04d", 6000+step), types.DefaultUserServer)

				acctCounter++
				curAcct := fmt.Sprintf("1202555%04d@s.whatsapp.net", 8000+acctCounter)
				conn.mu.Lock()
				if conn.selfJID == "" {
					conn.selfJID = curAcct
				}
				selfJID := conn.selfJID
				conn.mu.Unlock()
				selfParsed, _ := ParseCanonicalJID(selfJID)

				// First verify active session write works (positive control).
				activeCB := conn.callbacks()
				activeLIDNum := fmt.Sprintf("6100%04d", step)
				activeCli := whatsmeow.NewClient(&store.Device{
					ID:   &selfParsed,
					LIDs: &gatedLIDStore{pn: pnJID},
				}, waLog.Noop)
				if got := wc.canonicalize(activeCli, types.NewJID(activeLIDNum, types.HiddenUserServer), activeCB); got != pnJID.String() {
					t.Fatalf("seed=%d step=%d: active canonicalize got %q, want %q", seed, step, got, pnJID.String())
				}
				if pn, ok := st.ResolveLIDToPN(activeLIDNum + "@lid"); !ok || pn != pnJID.String() {
					t.Fatalf("seed=%d step=%d: active canonicalize did not persist LID mapping: (%q, %v)", seed, step, pn, ok)
				}
				activeBackendWrites++

				// Now fence concurrent canonicalize against Logout or switchAccount.
				entered := make(chan struct{})
				release := make(chan struct{})
				cli := whatsmeow.NewClient(&store.Device{
					ID:   &selfParsed,
					LIDs: &gatedLIDStore{pn: pnJID, entered: entered, release: release},
				}, waLog.Noop)
				cb := conn.callbacks()
				staleCBs = append(staleCBs, cb)

				done := make(chan string, 1)
				go func() {
					done <- wc.canonicalize(cli, types.NewJID(lidNum, types.HiddenUserServer), cb)
				}()
				<-entered

				if useLogout {
					if err := conn.Logout(ctx); err != nil {
						close(release)
						<-done
						t.Fatalf("seed=%d step=%d: Logout: %v", seed, step, err)
					}
					signedIn = false
				} else {
					acctCounter++
					nextAcct := fmt.Sprintf("1202555%04d@s.whatsapp.net", 8000+acctCounter)
					conn.switchAccount(nextAcct, "")
					conn.mu.Lock()
					conn.selfJID = nextAcct
					conn.mu.Unlock()
					signedIn = true
				}
				close(release)
				<-done

				if pn, ok := st.ResolveLIDToPN(lidStr); ok {
					t.Fatalf("seed=%d step=%d useLogout=%v: stale canonicalize wrote LID %s -> %s", seed, step, useLogout, lidStr, pn)
				}
				canonicalizeLIDFenced++
			}
		}
	}

	if connectEvents < 6 || localLogouts < 4 || remoteLogouts < 4 || staleDropped < 6 ||
		supersededLogins < 4 || closedStreamFails < 4 ||
		historySyncFenced < 4 || canonicalizeLIDFenced < 4 || activeBackendWrites < 4 {
		t.Fatalf("anti-vacuity failure: connect=%d localLogout=%d remoteLogout=%d stale=%d superseded=%d closedStream=%d historySyncFenced=%d canonicalizeLIDFenced=%d activeBackendWrites=%d",
			connectEvents, localLogouts, remoteLogouts, staleDropped, supersededLogins, closedStreamFails,
			historySyncFenced, canonicalizeLIDFenced, activeBackendWrites)
	}
}

// TestWAStrictJSONUnicodeSimpleFoldOrbits exhaustively verifies foldRune / foldJSONKey
// across every Unicode simple-fold orbit in internal/wa.
func TestWAStrictJSONUnicodeSimpleFoldOrbits(t *testing.T) {
	var (
		orbitsChecked     int
		nonToLowerPairs   int
		asciiFoldedTested int
	)
	canonicalByOrbit := map[rune]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.SimpleFold(r) == r {
			continue
		}
		orbitsChecked++
		rep := foldRune(r)
		if prev, ok := canonicalByOrbit[rep]; ok && !strings.EqualFold(string(prev), string(r)) {
			t.Fatalf("foldRune collision across non-EqualFold runes U+%04X and U+%04X -> U+%04X", prev, r, rep)
		}
		canonicalByOrbit[rep] = r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if !strings.EqualFold(string(r), string(f)) {
				t.Fatalf("SimpleFold runes U+%04X and U+%04X not EqualFold", r, f)
			}
			if foldJSONKey(string(r)) != foldJSONKey(string(f)) {
				t.Fatalf("foldJSONKey mismatch for EqualFold pair U+%04X vs U+%04X", r, f)
			}
			if strings.ToLower(string(r)) != strings.ToLower(string(f)) {
				nonToLowerPairs++
				ka, _ := json.Marshal(string(r))
				kb, _ := json.Marshal(string(f))
				pair := []byte(`{` + string(ka) + `:"1",` + string(kb) + `:"2"}`)
				if err := checkStrictJSONObject(pair, maxToolArgBytes, false, nil); err == nil {
					t.Fatalf("checkStrictJSONObject accepted non-ToLower EqualFold duplicate U+%04X / U+%04X", r, f)
				}
			}
			if f >= 'a' && f <= 'z' && r > unicode.MaxASCII {
				asciiFoldedTested++
				badKey, _ := json.Marshal("x" + string(r))
				single := []byte(`{` + string(badKey) + `:"1"}`)
				if err := checkStrictJSONObject(single, maxToolArgBytes, true, nil); err == nil {
					t.Fatalf("requireLowerTopLevel accepted non-ASCII ASCII-folding key U+%04X", r)
				}
				known := makeKnownFoldedFields("x" + string(f))
				if err := checkStrictJSONObject(single, maxConfigJSONBytes, false, known); err == nil {
					t.Fatalf("knownLower accepted non-ASCII ASCII-folding shadow key U+%04X", r)
				}
			}
		}
	}
	if orbitsChecked == 0 || nonToLowerPairs == 0 || asciiFoldedTested < 2 {
		t.Fatalf("anti-vacuity failure: orbits=%d nonToLowerPairs=%d asciiFolded=%d",
			orbitsChecked, nonToLowerPairs, asciiFoldedTested)
	}
}
