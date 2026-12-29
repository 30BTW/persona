package orcahost

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidLookCoalescingInvariants(t *testing.T) {
	fake := orcarttest.New(t)
	wtID := "repo::" + orcaCwd

	rapid.Check(t, func(rt *rapid.T) {
		clk := newFakeClock()
		local := &syncTestLocal{}
		h := New(&orcart.Client{MetaPath: fake.MetaPath}, local)
		h.clock = clk.Now
		notify := attachWaiterNotify(h)

		var failList atomic.Bool
		statusList := []string{"working", "done", "blocked"}

		applyState := func(paneCount int, st string) (map[string]string, []string) {
			terms := make([]orcarttest.Params, 0, paneCount)
			rows := make([]orcarttest.Params, 0, paneCount)
			procs := make(map[string][]Process, paneCount)
			want := make(map[string]string, paneCount)
			paneIDs := make([]string, 0, paneCount)
			for i := 1; i <= paneCount; i++ {
				tab := fmt.Sprintf("tab%d", i)
				leaf := fmt.Sprintf("leaf%d", i)
				key := tab + ":" + leaf
				handle := fmt.Sprintf("term_%d", i)
				agentKind := "claude"
				if i%2 == 0 {
					agentKind = "codex"
				}
				terms = append(terms, orcarttest.Terminal(handle, tab, leaf, wtID, orcaCwd, "refs/heads/main", key, agentKind))
				rows = append(rows, freshAgentRow(key, agentKind, st, clk.Now()))
				procs[key] = []Process{NewProcess(2000+i, agentKind, orcaCwd, clk.Now().Add(-time.Minute), fmt.Sprintf("b%d", i))}
				wantStatus := proto.StatusWorking
				if st == "done" {
					wantStatus = proto.StatusDone
				} else if st == "blocked" {
					wantStatus = proto.StatusBlocked
				}
				want[host.PaneRef{Kind: host.Orca, ID: key}.String()] = agentKind + ":" + wantStatus
				paneIDs = append(paneIDs, key)
			}
			fake.SetTerminals(terms...)
			fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main", rows...))
			local.setProcs(procs)
			return want, paneIDs
		}

		var stateMu sync.Mutex
		var curTerms []orcarttest.Params
		setModel := func(paneCount int, st string) (map[string]string, []string) {
			stateMu.Lock()
			defer stateMu.Unlock()
			want, paneIDs := applyState(paneCount, st)
			curTerms = make([]orcarttest.Params, 0, paneCount)
			for i := 1; i <= paneCount; i++ {
				tab := fmt.Sprintf("tab%d", i)
				leaf := fmt.Sprintf("leaf%d", i)
				agentKind := "claude"
				if i%2 == 0 {
					agentKind = "codex"
				}
				curTerms = append(curTerms, orcarttest.Terminal(fmt.Sprintf("term_%d", i), tab, leaf, wtID, orcaCwd, "refs/heads/main", tab+":"+leaf, agentKind))
			}
			return want, paneIDs
		}
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			if failList.Load() {
				return orcarttest.Fail{Code: "runtime_busy"}
			}
			stateMu.Lock()
			terms := make([]any, len(curTerms))
			for i, tm := range curTerms {
				terms[i] = maps.Clone(tm)
			}
			stateMu.Unlock()
			out := orcarttest.Params{
				"terminals":         terms,
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        len(terms),
				"truncated":         false,
			}
			if p["includeVisualLayouts"] != false {
				out["visualLayouts"] = []any{}
			}
			return out
		})

		paneCount := rapid.IntRange(1, 3).Draw(rt, "initial_panes")
		initStatus := rapid.SampledFrom(statusList).Draw(rt, "initial_status")
		want, paneIDs := setModel(paneCount, initStatus)

		// Warm up steady state so layout topology is primed.
		if _, err := h.Snapshot(context.Background()); err != nil {
			rt.Fatalf("warmup Snapshot: %v", err)
		}

		waves := rapid.IntRange(2, 4).Draw(rt, "waves")
		for wave := range waves {
			// Advance clock past view reuse (and past 1s failure cooldown when recovering from error).
			stepMs := rapid.SampledFrom([]int{501, 1000, 1500}).Draw(rt, fmt.Sprintf("step_ms_%d", wave))
			clk.Advance(time.Duration(stepMs) * time.Millisecond)

			nextStatus := rapid.SampledFrom(statusList).Draw(rt, fmt.Sprintf("status_%d", wave))
			want, paneIDs = setModel(paneCount, nextStatus)

			injectFail := rapid.Bool().Draw(rt, fmt.Sprintf("fail_%d", wave))
			failList.Store(injectFail)

			nCallers := rapid.IntRange(2, 8).Draw(rt, fmt.Sprintf("callers_%d", wave))
			cancelMask := make([]bool, nCallers)
			cancelCount := 0
			for i := range nCallers {
				cancelMask[i] = rapid.Bool().Draw(rt, fmt.Sprintf("cancel_%d_%d", wave, i))
				if cancelMask[i] {
					cancelCount++
				}
			}
			callKinds := make([]int, nCallers)
			for i := range nCallers {
				callKinds[i] = rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("kind_%d_%d", wave, i))
			}

			fake.Reset()
			local.resetScans()

			func() {
				ready, release := holdOnce(fake, "terminal.list")
				defer release()

				ctxs := make([]context.Context, nCallers)
				cancels := make([]context.CancelFunc, nCallers)
				for i := range nCallers {
					ctxs[i], cancels[i] = context.WithCancel(context.Background())
				}
				defer func() {
					for _, c := range cancels {
						c()
					}
				}()

				type callOutcome struct {
					idx    int
					err    error
					agents map[string]string
				}
				results := make(chan callOutcome, nCallers)
				for i := range nCallers {
					idx := i
					kind := callKinds[idx]
					go func() {
						if kind == 0 {
							snap, err := h.Snapshot(ctxs[idx])
							if err != nil {
								results <- callOutcome{idx: idx, err: err}
								return
							}
							got := agentStatusMap(snap.Agents)
							// Mutate returned Layout to prove isolation across callers.
							if len(snap.Agents) > 0 {
								snap.Agents[0].Agent = "mutated"
							}
							results <- callOutcome{idx: idx, agents: got}
							return
						}
						agents, err := h.Agents(ctxs[idx])
						if err != nil {
							results <- callOutcome{idx: idx, err: err}
							return
						}
						got := agentStatusMap(agents)
						if len(agents) > 0 {
							agents[0].AgentStatus = "mutated"
						}
						results <- callOutcome{idx: idx, agents: got}
					}()
					if idx == 0 {
						waitSignal(rt, fmt.Sprintf("wave %d terminal.list leader entered", wave), ready)
					}
				}

				f, _ := waitForFlight(rt, fmt.Sprintf("wave %d all %d callers joined", wave, nCallers), h, notify, func(cur *orcaLookFlight, w int) bool {
					return cur != nil && w == nCallers
				})
				defer func() {
					release()
					waitSignal(rt, fmt.Sprintf("wave %d flight teardown", wave), f.done)
				}()

				for i := range nCallers {
					if cancelMask[i] {
						cancels[i]()
					}
				}

				// Wait for every cancelled caller to return promptly before releasing the RPC.
				seen := make(map[int]callOutcome, nCallers)
				for c := range cancelCount {
					out := recv(rt, fmt.Sprintf("wave %d cancelled caller %d/%d", wave, c+1, cancelCount), results)
					if !cancelMask[out.idx] {
						rt.Fatalf("wave %d: non-cancelled caller %d returned before release: %+v", wave, out.idx, out)
					}
					if !errors.Is(out.err, context.Canceled) {
						rt.Fatalf("wave %d: cancelled caller %d err = %v, want context.Canceled", wave, out.idx, out.err)
					}
					seen[out.idx] = out
				}

				release()
				waitSignal(rt, fmt.Sprintf("wave %d flight done", wave), f.done)

				for rem := range nCallers - cancelCount {
					out := recv(rt, fmt.Sprintf("wave %d active caller %d/%d", wave, rem+1, nCallers-cancelCount), results)
					seen[out.idx] = out
				}

				// Property 1: at most 1 terminal.list, 1 worktree.ps, and 1 process scan per concurrent wave.
				if got := fake.Count("terminal.list"); got != 1 {
					rt.Fatalf("wave %d: terminal.list count = %d, want 1", wave, got)
				}
				wantPS := 1
				wantScans := int32(1)
				if injectFail || cancelCount == nCallers {
					wantPS = 0
					wantScans = 0
				}
				if got := fake.Count("worktree.ps"); got != wantPS {
					rt.Fatalf("wave %d: worktree.ps count = %d, want %d (fail=%v canceled=%d/%d)",
						wave, got, wantPS, injectFail, cancelCount, nCallers)
				}
				if got := local.scanCalls.Load(); got != wantScans {
					rt.Fatalf("wave %d: process scans = %d, want %d", wave, got, wantScans)
				}

				// Property 2: non-cancelled callers agree with model (or all see the injected RPC failure).
				for i := range nCallers {
					if cancelMask[i] {
						continue
					}
					out := seen[i]
					if injectFail {
						if out.err == nil {
							rt.Fatalf("wave %d caller %d: expected error under injected failure", wave, i)
						}
						continue
					}
					if out.err != nil {
						rt.Fatalf("wave %d caller %d: unexpected err %v", wave, i, out.err)
					}
					if !maps.Equal(out.agents, want) {
						rt.Fatalf("wave %d caller %d: got %v, want %v", wave, i, out.agents, want)
					}
				}

				// Property 3: flight is never left attached; cancelled wave never poisons failErr.
				if active, _ := activeLookFlight(h); active != nil {
					rt.Fatalf("wave %d: lookFlight remained active", wave)
				}
				if cancelCount == nCallers {
					h.mu.Lock()
					fe := h.failErr
					h.mu.Unlock()
					if fe != nil {
						rt.Fatalf("wave %d: all-cancelled wave poisoned failErr: %v", wave, fe)
					}
					// Immediate recovery (+0ms) succeeds once failure injection is cleared and matches full model.
					failList.Store(false)
					snap, err := h.Snapshot(context.Background())
					if err != nil {
						rt.Fatalf("wave %d: recovery Snapshot after all-cancel failed: %v", wave, err)
					}
					if got := agentStatusMap(snap.Agents); !maps.Equal(got, want) {
						rt.Fatalf("wave %d: recovery after all-cancel got %v, want %v", wave, got, want)
					}
				} else if injectFail {
					// Advance past the 1s failure cooldown and verify next wave recovers with exact model match.
					failList.Store(false)
					clk.Advance(time.Second)
					snap, err := h.Snapshot(context.Background())
					if err != nil {
						rt.Fatalf("wave %d: post-cooldown recovery Snapshot failed: %v", wave, err)
					}
					if got := agentStatusMap(snap.Agents); !maps.Equal(got, want) {
						rt.Fatalf("wave %d: post-cooldown recovery got %v, want %v", wave, got, want)
					}
				}

				// Property 4: isolated Agent lookup always agrees with model for a live pane.
				if !failList.Load() && len(paneIDs) > 0 {
					paneKey := paneIDs[wave%len(paneIDs)]
					a, err := h.Agent(context.Background(), host.PaneRef{Kind: host.Orca, ID: paneKey})
					if err != nil {
						rt.Fatalf("wave %d: Agent(%s) failed: %v", wave, paneKey, err)
					}
					fullPane := host.PaneRef{Kind: host.Orca, ID: paneKey}.String()
					if got := a.Agent + ":" + a.AgentStatus; got != want[fullPane] {
						rt.Fatalf("wave %d: Agent(%s) = %q, want %q", wave, paneKey, got, want[fullPane])
					}
				}
			}()
		}
	})
}
