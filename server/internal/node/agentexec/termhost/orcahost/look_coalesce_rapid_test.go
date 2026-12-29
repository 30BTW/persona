package orcahost

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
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

func TestRapidWriteOutcomeClassificationAndInvalidation(t *testing.T) {
	refusedCodes := []string{
		"bad_request", "unauthorized", "method_not_found", "method_not_supported",
		"invalid_argument", "terminal_handle_stale", "terminal_not_writable",
		"terminal_gone", "terminal_exited", "runtime_busy", "request_too_large",
		"agent_session_not_found", "agent_session_identity_required",
		"incarnation_mismatch", "expected_incarnation_changed",
	}
	ambiguousCodes := []string{
		"runtime_error", "runtime_timeout", "agent_session_operation_unknown",
		"archive_hook_failed", "internal_failure", "error", "io_interrupted",
	}

	t.Run("classification_matches_refused_boundary", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			category := rapid.IntRange(0, 5).Draw(rt, "category")
			var (
				err         error
				wantUnknown bool
			)
			switch category {
			case 0:
				err = nil
				wantUnknown = false
			case 1:
				err = rapid.SampledFrom([]error{
					host.Mark(errors.New("pre-dispatch"), host.ErrNotDelivered),
					orcart.ErrNotRunning,
					orcart.ErrIncompatible,
					&orcart.Refusal{Reason: rapid.SampledFrom([]string{"no-agent", "permission", "not accepted"}).Draw(rt, "reason")},
				}).Draw(rt, "pre_dispatch_err")
				wantUnknown = false
			case 2:
				code := rapid.SampledFrom(refusedCodes).Draw(rt, "refused_code")
				err = &orcart.Error{Method: "terminal.rename", Code: code, Message: "refused"}
				wantUnknown = false
			case 3:
				suffix := rapid.StringMatching(`[a-z]{1,12}`).Draw(rt, "session_suffix")
				code := "agent_session_" + suffix
				err = &orcart.Error{Method: "agentSession.send", Code: code}
				wantUnknown = code == "agent_session_operation_unknown"
			case 4:
				code := rapid.SampledFrom(ambiguousCodes).Draw(rt, "ambiguous_code")
				err = &orcart.Error{Method: "worktree.rm", Code: code, Message: "ambiguous"}
				wantUnknown = true
			case 5:
				err = rapid.SampledFrom([]error{
					context.Canceled,
					context.DeadlineExceeded,
					errors.New("connection reset"),
				}).Draw(rt, "transport_err")
				wantUnknown = true
			}
			got := writeOutcomeUnknown(err)
			if got != wantUnknown {
				rt.Fatalf("writeOutcomeUnknown(%v) = %v, want %v (orcart.Refused=%v)", err, got, wantUnknown, orcart.Refused(err))
			}
		})
	})

	t.Run("active_look_invalidation_across_mutations", func(t *testing.T) {
		fake := orcarttest.New(t)
		wtID := "repo::" + orcaCwd
		wtBaseDir := t.TempDir()

		rapid.Check(t, func(rt *rapid.T) {
			clk := newFakeClock()
			local := &syncTestLocal{}
			fake.SetTerminals(
				orcarttest.Terminal("term_1", "tab1", "leaf1", wtID, orcaCwd, "refs/heads/main", "claude-1", "claude"),
				orcarttest.Terminal("term_2", "tab2", "leaf2", wtID, orcaCwd, "refs/heads/main", "codex-2", "codex"),
			)
			fake.SetWorktrees(orcarttest.Worktree(
				wtID, orcaCwd, "refs/heads/main",
				freshAgentRow("tab1:leaf1", "claude", "working", clk.Now()),
				freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
			))
			local.setProcs(map[string][]Process{
				"tab1:leaf1": {NewProcess(3001, "claude", orcaCwd, clk.Now().Add(-time.Minute), "b1")},
				"tab2:leaf2": {NewProcess(3002, "codex", orcaCwd, clk.Now().Add(-time.Minute), "b2")},
			})
			h := New(&orcart.Client{MetaPath: fake.MetaPath}, local)
			h.clock = clk.Now

			// Clear any previous RPC overrides before warmup.
			for _, m := range []string{"terminal.create", "terminal.rename", "terminal.close", "worktree.create", "worktree.rm", "folderWorkspace.delete"} {
				fake.Handle(m, nil)
			}
			if _, err := h.Snapshot(context.Background()); err != nil {
				rt.Fatalf("warmup Snapshot: %v", err)
			}
			clk.Advance(orcaViewReuse + time.Millisecond)

			mutKind := rapid.SampledFrom([]string{
				"create_space", "rename_slot", "close_pane", "create_worktree", "delete_worktree", "delete_folder",
			}).Draw(rt, "mutation")

			// Avoid terminal_handle_stale/terminal_gone/terminal_exited on close_pane because Close intentionally treats
			// an already-gone terminal as closed and invalidates.
			var code string
			if rapid.Bool().Draw(rt, "is_ambiguous") {
				code = rapid.SampledFrom(ambiguousCodes).Draw(rt, "ambiguous_code")
			} else {
				code = rapid.SampledFrom([]string{
					"bad_request", "invalid_argument", "runtime_busy", "method_not_supported", "request_too_large",
				}).Draw(rt, "refused_code")
			}
			wantInvalidate := !orcart.Refused(&orcart.Error{Code: code})

			ready, release := holdOnce(fake, "worktree.ps")
			defer release()

			type snapOut struct {
				layout *host.Layout
				err    error
			}
			snapCh := make(chan snapOut, 1)
			go func() {
				l, err := h.Snapshot(context.Background())
				snapCh <- snapOut{layout: l, err: err}
			}()
			waitSignal(rt, mutKind+" Snapshot held", ready)
			oldFlight, _ := activeLookFlight(h)
			if oldFlight == nil {
				rt.Fatalf("%s: expected active lookFlight", mutKind)
			}
			defer func() {
				release()
				waitSignal(rt, mutKind+" teardown flight done", oldFlight.done)
			}()

			h.mu.Lock()
			beforeEpoch := h.lookEpoch
			h.mu.Unlock()

			// Advance backend agent status to post-write ("done") while old look is held.
			fake.SetWorktrees(orcarttest.Worktree(
				wtID, orcaCwd, "refs/heads/main",
				freshAgentRow("tab1:leaf1", "claude", "done", clk.Now()),
				freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
			))

			var method string
			switch mutKind {
			case "create_space":
				method = "terminal.create"
			case "rename_slot":
				method = "terminal.rename"
			case "close_pane":
				method = "terminal.close"
			case "create_worktree":
				method = "worktree.create"
			case "delete_worktree":
				method = "worktree.rm"
			case "delete_folder":
				method = "folderWorkspace.delete"
			}
			fake.Handle(method, func(orcarttest.Params) any {
				return orcarttest.Fail{Code: code}
			})
			defer fake.Handle(method, nil)

			beforeCalls := fake.Count(method)
			switch mutKind {
			case "create_space":
				if _, err := h.CreateSpace(context.Background(), orcaCwd, "p"); err == nil {
					rt.Fatalf("CreateSpace(%s): expected error", code)
				}
			case "rename_slot":
				if err := h.RenameSlot(context.Background(), "tab1", "claude-1"); err == nil {
					rt.Fatalf("RenameSlot(%s): expected error", code)
				}
			case "close_pane":
				if err := h.Close(context.Background(), host.PaneRef{Kind: host.Orca, ID: "tab2:leaf2"}, "", ""); err == nil {
					rt.Fatalf("Close(%s): expected error", code)
				}
			case "create_worktree":
				branch := "feat-" + rapid.StringMatching(`[a-z0-9]{4}`).Draw(rt, "branch")
				if _, err := h.CreateWorktree(context.Background(), wtID, branch, filepath.Join(wtBaseDir, branch)); err == nil {
					rt.Fatalf("CreateWorktree(%s): expected error", code)
				}
			case "delete_worktree":
				w := Worktree{
					WorktreeID:    wtID,
					RepoID:        "repo",
					Path:          orcaCwd,
					Branch:        "refs/heads/main",
					HostID:        "local",
					InstanceID:    "inst-1",
					WorkspaceKind: "git",
				}
				rem, err := h.DeleteWorkspace(context.Background(), w, false, false, false, nil)
				if code == "runtime_timeout" {
					if err != nil || !rem.Unknown {
						rt.Fatalf("DeleteWorkspace(runtime_timeout) = (%+v, %v), want Unknown=true", rem, err)
					}
				} else if err == nil {
					rt.Fatalf("DeleteWorkspace(%s): expected non-nil error", code)
				}
			case "delete_folder":
				w := Worktree{
					WorktreeID:    "folder:sample",
					Path:          orcaCwd,
					HostID:        "local",
					InstanceID:    "sample",
					WorkspaceKind: "folder-workspace",
				}
				rem, err := h.DeleteWorkspace(context.Background(), w, true, false, false, nil)
				if code == "runtime_timeout" {
					if err != nil || !rem.Unknown {
						rt.Fatalf("DeleteWorkspace folder(runtime_timeout) = (%+v, %v), want Unknown=true", rem, err)
					}
				} else if err == nil {
					rt.Fatalf("DeleteWorkspace folder(%s): expected non-nil error", code)
				}
			}

			if fake.Count(method) <= beforeCalls {
				rt.Fatalf("%s (%s): write RPC %s was never dispatched", mutKind, code, method)
			}

			h.mu.Lock()
			afterEpoch := h.lookEpoch
			curFlight := h.lookFlight
			oldInvalidated := oldFlight.invalidated
			h.mu.Unlock()

			if wantInvalidate {
				if afterEpoch <= beforeEpoch || curFlight == oldFlight || !oldInvalidated {
					rt.Fatalf("%s (%s): ambiguous error failed to invalidate active look (epoch %d->%d, sameFlight=%v, invalidated=%v)",
						mutKind, code, beforeEpoch, afterEpoch, curFlight == oldFlight, oldInvalidated)
				}
			} else {
				if afterEpoch != beforeEpoch || curFlight != oldFlight || oldInvalidated {
					rt.Fatalf("%s (%s): definite refusal invalidated active look (epoch %d->%d, sameFlight=%v, invalidated=%v)",
						mutKind, code, beforeEpoch, afterEpoch, curFlight == oldFlight, oldInvalidated)
				}
			}

			release()
			waitSignal(rt, mutKind+" flight done", oldFlight.done)
			res := recv(rt, mutKind+" Snapshot completion", snapCh)
			if res.err != nil {
				rt.Fatalf("%s (%s): Snapshot err = %v", mutKind, code, res.err)
			}
			got := agentStatusMap(res.layout.Agents)
			if wantInvalidate {
				if got["orca:tab1:leaf1"] != "claude:"+proto.StatusDone {
					rt.Fatalf("%s (%s): stale pre-write state leaked (%v), want claude:done", mutKind, code, got)
				}
			} else {
				if got["orca:tab1:leaf1"] != "claude:"+proto.StatusWorking {
					rt.Fatalf("%s (%s): held flight state = %v, want claude:working", mutKind, code, got)
				}
			}
		})
	})
}
