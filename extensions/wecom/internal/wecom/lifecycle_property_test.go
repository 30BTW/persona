package wecom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api/apitest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestSentRefsStateMachineSeededProperty exercises sentRefs under bounded seeded
// sequences covering caching, retryable errors, kept uncertain errors, generation
// switches, concurrent coalescing, caller cancellation without aborting coalesced
// waiters, panic recovery, and FIFO eviction past doneMost.
func TestSentRefsStateMachineSeededProperty(t *testing.T) {
	type coverage struct {
		successes                  int
		cacheHits                  int
		retryableFailures          int
		keptFailures               int
		generationSwitches         int
		coalescedWaiters           int
		caller1CanceledCaller2Pass int
		preCanceled                int
		evictions                  int
		panicRecovered             int
	}
	var cov coverage

	errRetryable := errors.New("temporary refusal")
	errKeptUncertain := kept{errors.New("uncertain outcome")}

	const (
		seeds = 4
		steps = 520
	)
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*1009+17))
		var sr sentRefs

		// Model tracks the currently cached outcome per ref for the active generation.
		type modelEntry struct {
			key string
			err error
		}
		cached := map[string]modelEntry{}
		order := []string{}
		execCounts := map[string]int{} // key: ref+"@"+gen

		gen := 1
		refSpace := doneMost + 24

		for step := range steps {
			op := rng.IntN(100)
			switch {
			case op < 4:
				// Generation switch.
				gen++
				cov.generationSwitches++

			case op < 10:
				// Pre-canceled context must never invoke send or pollute sentRefs.
				ref := fmt.Sprintf("ref-%d", rng.IntN(refSpace))
				key := strconv.Itoa(gen)
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				called := false
				_, err := sr.do(cctx, ref, key, func() (wire.ChannelSendResult, error) {
					called = true
					return wire.ChannelSendResult{}, nil
				})
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: pre-canceled err = %v, want context.Canceled", seed, step, err)
				}
				if called {
					t.Fatalf("seed %d step %d: pre-canceled call invoked send", seed, step)
				}
				cov.preCanceled++

			case op < 22:
				// Panic inside send must recover, clean up ref, and allow retry without deadlocking.
				ref := fmt.Sprintf("panic-%d-%d", seed, step)
				key := strconv.Itoa(gen)
				_, err := sr.do(context.Background(), ref, key, func() (wire.ChannelSendResult, error) {
					panic("synthetic send panic")
				})
				if err == nil {
					t.Fatalf("seed %d step %d: panicked send returned nil error", seed, step)
				}
				// Must not remain cached after panic; immediate retry succeeds.
				if _, err := sr.do(context.Background(), ref, key, func() (wire.ChannelSendResult, error) {
					return wire.ChannelSendResult{MessageID: "recovered"}, nil
				}); err != nil {
					t.Fatalf("seed %d step %d: retry after panic failed: %v", seed, step, err)
				}
				cached[ref] = modelEntry{key: key, err: nil}
				order = append(order, ref)
				if len(order) > doneMost {
					evicted := order[0]
					order = order[1:]
					delete(cached, evicted)
					cov.evictions++
				}
				cov.panicRecovered++

			case op < 34:
				// Concurrent coalescing: Caller 1 starts in-flight send, Caller 2 coalesces on same ref.
				// Half the time Caller 1 cancels before send completes; Caller 2 must still receive
				// the real result and send must run exactly once.
				ref := fmt.Sprintf("coal-%d-%d", seed, step)
				key := strconv.Itoa(gen)
				started := make(chan struct{})
				release := make(chan struct{})
				var runs atomic.Int32
				wantKept := rng.IntN(3) == 0
				cancelCaller1 := rng.IntN(2) == 0

				ctx1, cancel1 := context.WithCancel(context.Background())
				done1 := make(chan error, 1)
				go func() {
					_, err := sr.do(ctx1, ref, key, func() (wire.ChannelSendResult, error) {
						runs.Add(1)
						close(started)
						<-release
						if wantKept {
							return wire.ChannelSendResult{}, errKeptUncertain
						}
						return wire.ChannelSendResult{MessageID: ref}, nil
					})
					done1 <- err
				}()
				<-started

				done2 := make(chan error, 1)
				go func() {
					_, err := sr.do(context.Background(), ref, key, func() (wire.ChannelSendResult, error) {
						runs.Add(1)
						return wire.ChannelSendResult{}, nil
					})
					done2 <- err
				}()

				if cancelCaller1 {
					cancel1()
					err1 := <-done1
					if !errors.Is(err1, context.Canceled) {
						t.Fatalf("seed %d step %d: canceled caller 1 err = %v, want context.Canceled", seed, step, err1)
					}
				} else {
					defer cancel1()
				}

				close(release)
				err2 := <-done2
				if !cancelCaller1 {
					err1 := <-done1
					if (err1 == nil) != (err2 == nil) {
						t.Fatalf("seed %d step %d: coalesced callers disagreed: err1=%v err2=%v", seed, step, err1, err2)
					}
				}
				if wantKept {
					if !errors.Is(err2, errKeptUncertain) {
						t.Fatalf("seed %d step %d: coalesced kept err = %v, want %v", seed, step, err2, errKeptUncertain)
					}
				} else if err2 != nil {
					t.Fatalf("seed %d step %d: coalesced caller 2 failed: %v", seed, step, err2)
				}
				if gotRuns := runs.Load(); gotRuns != 1 {
					t.Fatalf("seed %d step %d: coalesced ref executed %d times, want 1", seed, step, gotRuns)
				}
				cov.coalescedWaiters++
				if cancelCaller1 && !wantKept {
					cov.caller1CanceledCaller2Pass++
				}
				var storedErr error
				if wantKept {
					storedErr = errKeptUncertain
				}
				cached[ref] = modelEntry{key: key, err: storedErr}
				order = append(order, ref)
				if len(order) > doneMost {
					evicted := order[0]
					order = order[1:]
					delete(cached, evicted)
					cov.evictions++
				}

			default:
				// Standard single send / replay / eviction step.
				var ref string
				if len(order) > 0 && rng.IntN(3) == 0 {
					ref = order[rng.IntN(len(order))]
				} else {
					ref = fmt.Sprintf("r-%d-%d", seed, step)
				}
				key := strconv.Itoa(gen)
				mode := rng.IntN(4) // 0,1: ok, 2: retryable fail, 3: kept fail

				prev, wasCached := cached[ref]
				expectHit := wasCached && prev.key == key

				executed := false
				_, err := sr.do(context.Background(), ref, key, func() (wire.ChannelSendResult, error) {
					executed = true
					execCounts[ref+"@"+key]++
					switch mode {
					case 2:
						return wire.ChannelSendResult{}, errRetryable
					case 3:
						return wire.ChannelSendResult{}, errKeptUncertain
					default:
						return wire.ChannelSendResult{MessageID: ref}, nil
					}
				})

				if expectHit {
					if executed {
						t.Fatalf("seed %d step %d: cached ref %q (key %s) re-executed send", seed, step, ref, key)
					}
					if (err == nil) != (prev.err == nil) {
						t.Fatalf("seed %d step %d: cached ref %q returned err=%v, model wanted %v", seed, step, ref, err, prev.err)
					}
					cov.cacheHits++
				} else {
					if !executed {
						t.Fatalf("seed %d step %d: uncached/new-gen ref %q (key %s) skipped send", seed, step, ref, key)
					}
					if wasCached && prev.key != key {
						// Old generation entry removed from model FIFO order.
						for i, o := range order {
							if o == ref {
								order = append(order[:i], order[i+1:]...)
								break
							}
						}
						delete(cached, ref)
					}
					switch mode {
					case 2:
						if !errors.Is(err, errRetryable) {
							t.Fatalf("seed %d step %d: retryable err = %v", seed, step, err)
						}
						cov.retryableFailures++
					case 3:
						if !errors.Is(err, errKeptUncertain) {
							t.Fatalf("seed %d step %d: kept err = %v", seed, step, err)
						}
						cached[ref] = modelEntry{key: key, err: errKeptUncertain}
						order = append(order, ref)
						cov.keptFailures++
					default:
						if err != nil {
							t.Fatalf("seed %d step %d: unexpected err = %v", seed, step, err)
						}
						cached[ref] = modelEntry{key: key, err: nil}
						order = append(order, ref)
						cov.successes++
					}
					if len(order) > doneMost {
						evicted := order[0]
						order = order[1:]
						delete(cached, evicted)
						cov.evictions++
					}
				}
			}

			// Structural invariants on every step once idle.
			sr.mu.Lock()
			gotOrderLen := len(sr.order)
			gotMapLen := len(sr.sent)
			sr.mu.Unlock()
			if gotOrderLen > doneMost || gotMapLen > doneMost {
				t.Fatalf("seed %d step %d: cache overflow order=%d map=%d (max %d)", seed, step, gotOrderLen, gotMapLen, doneMost)
			}
			if gotOrderLen != len(order) || gotMapLen != len(cached) {
				t.Fatalf("seed %d step %d: model drift order=%d/%d map=%d/%d", seed, step, gotOrderLen, len(order), gotMapLen, len(cached))
			}
		}
	}

	// Anti-vacuity assertions: every modeled state transition must have been exercised.
	if cov.successes == 0 || cov.cacheHits == 0 || cov.retryableFailures == 0 || cov.keptFailures == 0 ||
		cov.generationSwitches == 0 || cov.coalescedWaiters == 0 || cov.caller1CanceledCaller2Pass == 0 ||
		cov.preCanceled == 0 || cov.evictions == 0 || cov.panicRecovered == 0 {
		t.Fatalf("anti-vacuity failure: incomplete sentRefs coverage: %+v", cov)
	}
}

// TestLifecycleStateMachineSeededProperty runs deterministic seeded transition
// sequences over the Bot + program lifecycle state machine (credentials binding,
// atomic Save/Delete failure rollback, pairing, wrong-code voiding, owner message
// forwarding and deduplication, stranger handling, stale-generation message drop,
// and pre-canceled / post-rebind sends) and checks state invariants after every step.
func TestLifecycleStateMachineSeededProperty(t *testing.T) {
	type coverage struct {
		loginOK            int
		loginBadCreds      int
		loginSaveFail      int
		sameBotRebind      int
		postRebindDeduped  int
		pairOK             int
		pairWrong          int
		pairVoided         int
		ownerForwarded     int
		ownerDeduped       int
		strangerHandled    int
		staleDropped       int
		logoutOK           int
		logoutDeleteFail   int
		sendDelivered      int
		sendPreCancelRetry int
		sendCannotSend     int
	}
	var cov coverage

	const (
		seeds = 5
		steps = 60
	)
	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed+100, seed*7919+3))
		f := apitest.New(t)
		sec := &failingSecrets{}
		hub := &memHub{}
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		var nowMu sync.Mutex

		bot := New(Options{
			Hub:        hub,
			KickedWait: time.Hour,
			Code:       func() string { return code },
			Now: func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return now
			},
			NewClient: func(id, secret string) (*api.Client, error) {
				return api.New(f.Options(id, secret))
			},
		}, sec)

		ctx, cancel := context.WithCancel(context.Background())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			bot.Run(ctx)
		}()
		p := &program{bot: bot}

		// Reference shadow model.
		var (
			modelBound       bool
			modelPaired      bool
			modelPairing     bool
			modelWrong       int
			modelGen         uint64
			modelHubCount    int
			lastOwnerMsg     string
			retainedOwnerMsg string
			msgSeq           int
		)

		waitSession := func() {
			t.Helper()
			apitest.Eventually(t, "bot session", func() bool {
				bot.mu.Lock()
				defer bot.mu.Unlock()
				return bot.session != nil
			})
		}

		doLogin := func(seed uint64, step int, failSave bool) {
			t.Helper()
			sec.mu.Lock()
			if failSave {
				sec.failSave = errors.New("save failed")
			} else {
				sec.failSave = nil
			}
			sec.mu.Unlock()

			pr, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": apitest.Secret})
			sec.mu.Lock()
			sec.failSave = nil
			sec.mu.Unlock()

			if failSave {
				if err == nil {
					t.Fatalf("seed %d step %d: LoginStep ignored secrets.Save failure", seed, step)
				}
				f.WaitConnected(t) // the Subscribe check succeeded before Save failed
				if modelBound {
					f.WaitConnected(t) // resumed serve connection for existing binding
					waitSession()
				}
				cov.loginSaveFail++
				return
			}
			if err != nil || pr.Kind != wire.ConnectorPromptKindDeviceCode {
				t.Fatalf("seed %d step %d: LoginStep failed: %+v, %v", seed, step, pr, err)
			}
			f.WaitConnected(t) // the Subscribe check
			f.WaitConnected(t) // the long-lived serve connection
			waitSession()
			wasBound := modelBound
			modelBound = true
			modelPaired = false
			modelPairing = true
			modelWrong = 0
			modelGen++
			lastOwnerMsg = ""
			cov.loginOK++
			if wasBound {
				cov.sameBotRebind++
				if retainedOwnerMsg != "" {
					bot.mu.Lock()
					memHas := slices.Contains(bot.st.Seen, retainedOwnerMsg)
					bot.mu.Unlock()
					if !memHas {
						t.Fatalf("seed %d step %d: same-bot rebind lost retained Seen ID %q in memory", seed, step, retainedOwnerMsg)
					}
					secData, _ := sec.Load(ctx)
					var persisted state
					if err := json.Unmarshal(secData, &persisted); err != nil || !slices.Contains(persisted.Seen, retainedOwnerMsg) {
						t.Fatalf("seed %d step %d: same-bot rebind lost retained Seen ID %q in storage", seed, step, retainedOwnerMsg)
					}
				}
			}
		}

		doLogout := func(seed uint64, step int, failDel bool) {
			t.Helper()
			sec.mu.Lock()
			if failDel {
				sec.failDelete = errors.New("delete failed")
			} else {
				sec.failDelete = nil
			}
			sec.mu.Unlock()

			err := bot.Logout(ctx)
			sec.mu.Lock()
			sec.failDelete = nil
			sec.mu.Unlock()

			if failDel {
				if err == nil {
					t.Fatalf("seed %d step %d: Logout ignored secrets.Delete failure", seed, step)
				}
				if modelBound {
					f.WaitConnected(t) // resumed serve connection after failed Delete
					waitSession()
				}
				cov.logoutDeleteFail++
				return
			}
			if err != nil {
				t.Fatalf("seed %d step %d: Logout failed: %v", seed, step, err)
			}
			modelBound = false
			modelPaired = false
			modelPairing = false
			modelWrong = 0
			modelGen++
			lastOwnerMsg = ""
			retainedOwnerMsg = ""
			cov.logoutOK++
		}

		doBadCreds := func(seed uint64, step int) {
			t.Helper()
			pr, err := bot.LoginStep(ctx, stepCreds, map[string]string{"bot_id": apitest.BotID, "secret": "wrong-secret"})
			if err != nil || pr.Step != stepCreds || pr.Error == "" {
				t.Fatalf("seed %d step %d: bad creds returned %+v, %v", seed, step, pr, err)
			}
			if modelBound {
				f.WaitConnected(t) // resumed serve connection for existing binding
				waitSession()
			}
			cov.loginBadCreds++
		}

		doStrangerAndStale := func(seed uint64, step int) {
			t.Helper()
			msgSeq++
			id := fmt.Sprintf("s-%d-%d", seed, msgSeq)
			before := len(f.Sent())
			f.Text(t, id, "stranger-"+strconv.Itoa(msgSeq), "hi")
			apitest.Eventually(t, "stranger reply", func() bool { return len(f.Sent()) > before })
			cov.strangerHandled++

			// Synchronous stale-generation handle must be dropped completely.
			bot.mu.Lock()
			c := bot.client
			staleGen := bot.sessionGen - 1
			bot.mu.Unlock()
			var staleMsg api.Message
			staleMsg.ID = "stale-" + id
			staleMsg.ChatType = api.ChatSingle
			staleMsg.From.UserID = ownerID
			staleMsg.Kind = api.KindText
			staleMsg.Text.Content = "stale"
			bot.handle(ctx, c, staleGen, staleMsg)
			if len(hub.messages()) != modelHubCount {
				t.Fatalf("seed %d step %d: stale generation message reached hub", seed, step)
			}
			cov.staleDropped++
		}

		doSend := func(seed uint64, step int) {
			t.Helper()
			ref := fmt.Sprintf("send-%d-%d", seed, step)
			raw, _ := json.Marshal(wire.ChannelSendParams{
				Contribution: ID, Ref: ref, Text: "reply-" + ref, Kind: wire.ChannelSendKindAnswer,
			})
			if !modelPaired {
				if _, err := p.channel(ctx, "send", raw); err == nil {
					t.Fatalf("seed %d step %d: send succeeded while unpaired/unbound", seed, step)
				}
				cov.sendCannotSend++
				return
			}
			if rng.IntN(2) == 0 {
				cctx, cancelReq := context.WithCancel(context.Background())
				cancelReq()
				before := len(f.Sent())
				if _, err := p.channel(cctx, "send", raw); !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: pre-canceled send err = %v", seed, step, err)
				}
				if _, err := p.channel(ctx, "send", raw); err != nil {
					t.Fatalf("seed %d step %d: retry after pre-canceled send failed: %v", seed, step, err)
				}
				if got := len(f.Sent()) - before; got != 1 {
					t.Fatalf("seed %d step %d: pre-canceled retry delivered %d messages, want 1", seed, step, got)
				}
				cov.sendPreCancelRetry++
				return
			}
			before := len(f.Sent())
			if _, err := p.channel(ctx, "send", raw); err != nil {
				t.Fatalf("seed %d step %d: channel.send failed: %v", seed, step, err)
			}
			// Immediate replay of same ref must not deliver a second copy.
			if _, err := p.channel(ctx, "send", raw); err != nil {
				t.Fatalf("seed %d step %d: channel.send replay failed: %v", seed, step, err)
			}
			if got := len(f.Sent()) - before; got != 1 {
				t.Fatalf("seed %d step %d: same ref delivered %d messages, want 1", seed, step, got)
			}
			cov.sendDelivered++
		}

		for step := range steps {
			nowMu.Lock()
			now = now.Add(time.Second)
			nowMu.Unlock()

			op := rng.IntN(100)
			switch {
			case !modelBound:
				switch {
				case op < 50:
					doLogin(seed, step, false)
				case op < 72:
					doLogin(seed, step, true)
				case op < 86:
					doBadCreds(seed, step)
				default:
					doSend(seed, step)
				}

			case modelPairing && !modelPaired:
				switch {
				case op < 55:
					msgSeq++
					id := fmt.Sprintf("w-%d-%d", seed, msgSeq)
					before := len(f.Sent())
					f.Text(t, id, "user-guess", "654321")
					apitest.Eventually(t, "wrong code reply", func() bool { return len(f.Sent()) > before })
					modelWrong++
					cov.pairWrong++
					if modelWrong >= pairTries {
						modelPairing = false
						cov.pairVoided++
					}
				case op < 80:
					msgSeq++
					id := fmt.Sprintf("p-%d-%d", seed, msgSeq)
					before := len(f.Sent())
					f.Text(t, id, ownerID, code)
					apitest.Eventually(t, "paired reply", func() bool { return len(f.Sent()) > before })
					modelPaired = true
					modelPairing = false
					cov.pairOK++
					if retainedOwnerMsg != "" {
						bot.mu.Lock()
						c := bot.client
						g := bot.sessionGen
						bot.mu.Unlock()
						var dupMsg api.Message
						dupMsg.ID = retainedOwnerMsg
						dupMsg.ChatType = api.ChatSingle
						dupMsg.From.UserID = ownerID
						dupMsg.Kind = api.KindText
						dupMsg.Text.Content = "post-rebind-dup"
						bot.handle(ctx, c, g, dupMsg)
						if len(hub.messages()) != modelHubCount {
							t.Fatalf("seed %d step %d: post-rebind redelivery of %q forwarded twice", seed, step, retainedOwnerMsg)
						}
						cov.postRebindDeduped++
					}
				case op < 90:
					doStrangerAndStale(seed, step)
				default:
					doSend(seed, step)
				}

			case !modelPaired:
				// Bound with voided pairing: rebind, logout, or verify non-paired paths.
				switch {
				case op < 45:
					doLogin(seed, step, false)
				case op < 70:
					doLogin(seed, step, true)
				case op < 85:
					doLogout(seed, step, false)
				default:
					doSend(seed, step)
				}

			default:
				// Bound and paired.
				switch {
				case op < 26:
					msgSeq++
					id := fmt.Sprintf("m-%d-%d", seed, msgSeq)
					f.Text(t, id, ownerID, "hello-"+id)
					modelHubCount++
					apitest.Eventually(t, "owner forwarded", func() bool { return len(hub.messages()) == modelHubCount })
					apitest.Eventually(t, "owner seen recorded", func() bool {
						bot.mu.Lock()
						defer bot.mu.Unlock()
						return slices.Contains(bot.st.Seen, id)
					})
					lastOwnerMsg = id
					retainedOwnerMsg = id
					cov.ownerForwarded++

					// Synchronous redelivery of same msgid proves deduplication.
					bot.mu.Lock()
					c := bot.client
					g := bot.sessionGen
					bot.mu.Unlock()
					var dupMsg api.Message
					dupMsg.ID = lastOwnerMsg
					dupMsg.ChatType = api.ChatSingle
					dupMsg.From.UserID = ownerID
					dupMsg.Kind = api.KindText
					dupMsg.Text.Content = "hello-dup"
					bot.handle(ctx, c, g, dupMsg)
					if len(hub.messages()) != modelHubCount {
						t.Fatalf("seed %d step %d: duplicate msgid %q forwarded twice", seed, step, lastOwnerMsg)
					}
					cov.ownerDeduped++
				case op < 48:
					doSend(seed, step)
				case op < 62:
					doStrangerAndStale(seed, step)
				case op < 70:
					doBadCreds(seed, step)
				case op < 78:
					doLogin(seed, step, true)
				case op < 86:
					doLogout(seed, step, true)
				case op < 94:
					doLogin(seed, step, false)
				default:
					doLogout(seed, step, false)
				}
			}

			// Check core state machine invariants after every single step.
			bot.mu.Lock()
			gotGen := bot.sessionGen
			gotPaused := bot.paused
			gotPauseCount := bot.pauseCount
			gotBound := bot.st.BotID != ""
			gotPaired := bot.st.Owner != nil
			gotSeenLen := len(bot.st.Seen)
			gotRepliedLen := len(bot.replied)
			gotHubErrLen := len(bot.hubErrorTold)
			bot.mu.Unlock()

			if gotGen != modelGen {
				t.Fatalf("seed %d step %d: sessionGen = %d, want %d", seed, step, gotGen, modelGen)
			}
			if gotPaused || gotPauseCount != 0 {
				t.Fatalf("seed %d step %d: leaked pause state paused=%v count=%d", seed, step, gotPaused, gotPauseCount)
			}
			if gotBound != modelBound || gotPaired != modelPaired {
				t.Fatalf("seed %d step %d: bound/paired = (%v,%v), want (%v,%v)", seed, step, gotBound, gotPaired, modelBound, modelPaired)
			}
			if gotSeenLen > maxSeen || gotRepliedLen > maxReplied || gotHubErrLen > maxSeen {
				t.Fatalf("seed %d step %d: unbounded map/slice seen=%d replied=%d hubErr=%d", seed, step, gotSeenLen, gotRepliedLen, gotHubErrLen)
			}

			secData, _ := sec.Load(ctx)
			if (len(secData) > 0) != modelBound {
				t.Fatalf("seed %d step %d: persisted secret presence=%v, want %v", seed, step, len(secData) > 0, modelBound)
			}

			st := bot.Status(ctx)
			if modelPaired && st.State != wire.ConnectorStateOk {
				t.Fatalf("seed %d step %d: paired status = %+v, want Ok", seed, step, st)
			}
			if !modelPaired && st.State != wire.ConnectorStateNotSignedIn {
				t.Fatalf("seed %d step %d: unpaired/unbound status = %+v, want NotSignedIn", seed, step, st)
			}
		}

		cancel()
		select {
		case <-runDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d: Bot.Run did not exit cleanly after cancel", seed)
		}
	}

	// Anti-vacuity assertions: every modeled lifecycle transition must have fired.
	if cov.loginOK == 0 || cov.loginBadCreds == 0 || cov.loginSaveFail == 0 ||
		cov.sameBotRebind == 0 || cov.postRebindDeduped == 0 ||
		cov.pairOK == 0 || cov.pairWrong == 0 || cov.pairVoided == 0 ||
		cov.ownerForwarded == 0 || cov.ownerDeduped == 0 || cov.strangerHandled == 0 ||
		cov.staleDropped == 0 || cov.logoutOK == 0 || cov.logoutDeleteFail == 0 ||
		cov.sendDelivered == 0 || cov.sendPreCancelRetry == 0 || cov.sendCannotSend == 0 {
		t.Fatalf("anti-vacuity failure: incomplete lifecycle coverage: %+v", cov)
	}
}
