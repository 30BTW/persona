package orcahost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

const testWaitTimeout = 5 * time.Second

type fakeClock struct {
	mu  sync.Mutex
	cur time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{cur: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.cur = c.cur.Add(d)
	c.mu.Unlock()
}

type syncTestLocal struct {
	testLocal
	mu          sync.Mutex
	procs       map[string][]Process
	scanCalls   atomic.Int32
	zeroMaxAge  atomic.Int32
	onProcesses func(maxAge time.Duration) (map[string][]Process, error)

	useCache   bool
	procsCache ProcessCache
	procsAt    time.Time
}

func (l *syncTestLocal) enableProcessCache(clk func() time.Time) {
	l.mu.Lock()
	l.useCache = true
	l.procsCache.clock = clk
	l.mu.Unlock()
}

func (l *syncTestLocal) setProcs(table map[string][]Process) {
	l.mu.Lock()
	l.procs = table
	l.mu.Unlock()
}

func (l *syncTestLocal) resetScans() {
	l.scanCalls.Store(0)
	l.zeroMaxAge.Store(0)
}

func (l *syncTestLocal) scanOnce(maxAge time.Duration) (map[string][]Process, error) {
	l.scanCalls.Add(1)
	if maxAge == 0 {
		l.zeroMaxAge.Add(1)
	}
	l.mu.Lock()
	hook := l.onProcesses
	table := l.procs
	l.mu.Unlock()
	if hook != nil {
		return hook(maxAge)
	}
	return table, nil
}

func (l *syncTestLocal) Processes(maxAge time.Duration) (map[string][]Process, error) {
	return l.ProcessesIf(maxAge, nil)
}

func (l *syncTestLocal) ProcessesIf(maxAge time.Duration, commitGuard func(func())) (map[string][]Process, error) {
	l.mu.Lock()
	cached := l.useCache
	l.mu.Unlock()
	if !cached {
		return l.scanOnce(maxAge)
	}
	return l.procsCache.Read(&l.mu, maxAge, &l.procsAt, func() (map[string][]Process, error) {
		return l.scanOnce(maxAge)
	}, commitGuard)
}

func (*syncTestLocal) PasteGap(string) time.Duration { return 0 }

func (*syncTestLocal) WorktreeError(_ context.Context, key string, _ ...i18n.Args) error {
	return errors.New("worktree_error:" + key)
}

func (*syncTestLocal) ComposerRepo(_ context.Context, dir string) (proto.WorktreePrepare, error) {
	return proto.WorktreePrepare{Root: dir, RepoName: "repo", Branch: "main"}, nil
}

func (*syncTestLocal) Git(_ context.Context, _ string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "show-ref" {
		return "", errors.New("not found")
	}
	if len(args) > 0 && (args[0] == "branch" || args[0] == "for-each-ref") {
		return "main\n", nil
	}
	return "", nil
}

type testFataler interface {
	Helper()
	Fatalf(string, ...any)
}

func waitSignal(t testFataler, stage string, ch <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(testWaitTimeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting at stage %q", stage)
	}
}

func waitGate(ch <-chan struct{}) bool {
	timer := time.NewTimer(testWaitTimeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func recv[T any](t testFataler, stage string, ch <-chan T) T {
	t.Helper()
	timer := time.NewTimer(testWaitTimeout)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		var zero T
		t.Fatalf("timed out waiting at stage %q", stage)
		return zero
	}
}

func activeLookFlight(h *Host) (*orcaLookFlight, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lookFlight == nil {
		return nil, 0
	}
	return h.lookFlight, len(h.lookFlight.waiters)
}

func attachWaiterNotify(h *Host) <-chan struct{} {
	notify := make(chan struct{}, 64)
	h.mu.Lock()
	h.onLookWaiterChange = func(int) {
		select {
		case notify <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
	return notify
}

func waitForFlight(t testFataler, stage string, h *Host, notify <-chan struct{}, cond func(f *orcaLookFlight, waiters int) bool) (*orcaLookFlight, int) {
	t.Helper()
	timer := time.NewTimer(testWaitTimeout)
	defer timer.Stop()
	for {
		f, w := activeLookFlight(h)
		if cond(f, w) {
			return f, w
		}
		select {
		case <-notify:
		case <-timer.C:
			f, w = activeLookFlight(h)
			t.Fatalf("timed out waiting at stage %q (active=%v waiters=%d)", stage, f != nil, w)
			return nil, 0
		}
	}
}

func holdOnce(fake *orcarttest.Fake, method string) (<-chan struct{}, func()) {
	ready, rawRelease := fake.Hold(method)
	var once sync.Once
	return ready, func() { once.Do(rawRelease) }
}

func holdWithCleanup(t testing.TB, fake *orcarttest.Fake, method string) (<-chan struct{}, func()) {
	t.Helper()
	ready, release := holdOnce(fake, method)
	t.Cleanup(release)
	return ready, release
}

func freshAgentRow(paneKey, agentType, state string, now time.Time) orcarttest.Params {
	row := orcarttest.Agent(paneKey, agentType, state)
	row["updatedAt"] = now.UnixMilli()
	return row
}

func steadyReadHost(t testing.TB) (*orcarttest.Fake, *Host, *syncTestLocal, *fakeClock, <-chan struct{}) {
	t.Helper()
	fake := orcarttest.New(t)
	clk := newFakeClock()
	wtID := "repo::" + orcaCwd
	fake.SetTerminals(
		orcarttest.Terminal("term_1", "tab1", "leaf1", wtID, orcaCwd, "refs/heads/main", "claude-1", "claude"),
		orcarttest.Terminal("term_2", "tab2", "leaf2", wtID, orcaCwd, "refs/heads/main", "codex-2", "codex"),
	)
	fake.SetWorktrees(orcarttest.Worktree(
		wtID, orcaCwd, "refs/heads/main",
		freshAgentRow("tab1:leaf1", "claude", "working", clk.Now()),
		freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
	))
	local := &syncTestLocal{}
	local.setProcs(map[string][]Process{
		"tab1:leaf1": {NewProcess(1001, "claude", orcaCwd, clk.Now().Add(-time.Minute), "b1")},
		"tab2:leaf2": {NewProcess(1002, "codex", orcaCwd, clk.Now().Add(-time.Minute), "b2")},
	})
	h := New(&orcart.Client{MetaPath: fake.MetaPath}, local)
	h.clock = clk.Now
	notify := attachWaiterNotify(h)
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatalf("warmup Snapshot: %v", err)
	}
	// Advance past orcaViewReuse so subsequent Agents calls enter look instead of hitting the completed view.
	clk.Advance(orcaViewReuse + time.Millisecond)
	fake.Reset()
	local.resetScans()
	return fake, h, local, clk, notify
}

func agentStatusMap(agents []host.Agent) map[string]string {
	got := make(map[string]string, len(agents))
	for _, a := range agents {
		got[a.PaneID] = a.Agent + ":" + a.AgentStatus
	}
	return got
}

func TestLookCoalescesEightConcurrentReadOnlyQueries(t *testing.T) {
	fake, h, local, clk, notify := steadyReadHost(t)

	ready, release := holdWithCleanup(t, fake, "terminal.list")

	const total = 8
	errs := make(chan error, total)
	want := map[string]string{
		"orca:tab1:leaf1": "claude:" + proto.StatusWorking,
		"orca:tab2:leaf2": "codex:" + proto.StatusDone,
	}

	// Start the first caller and wait until its RPC reaches the fake runtime.
	go func() {
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			errs <- fmt.Errorf("snapshot[0]: %w", err)
			return
		}
		if len(snap.Panes) != 2 || !maps.Equal(agentStatusMap(snap.Agents), want) {
			errs <- fmt.Errorf("snapshot[0]: panes=%d agents=%v, want %v", len(snap.Panes), agentStatusMap(snap.Agents), want)
			return
		}
		errs <- nil
	}()
	waitSignal(t, "leader terminal.list entered", ready)

	// Launch 7 more concurrent read-only callers mixing Snapshot and Agents.
	for i := 1; i < total; i++ {
		idx := i
		go func() {
			if idx%2 == 0 {
				snap, err := h.Snapshot(t.Context())
				if err != nil {
					errs <- fmt.Errorf("snapshot[%d]: %w", idx, err)
					return
				}
				if len(snap.Panes) != 2 || !maps.Equal(agentStatusMap(snap.Agents), want) {
					errs <- fmt.Errorf("snapshot[%d]: panes=%d agents=%v", idx, len(snap.Panes), agentStatusMap(snap.Agents))
					return
				}
			} else {
				agents, err := h.Agents(t.Context())
				if err != nil {
					errs <- fmt.Errorf("agents[%d]: %w", idx, err)
					return
				}
				if !maps.Equal(agentStatusMap(agents), want) {
					errs <- fmt.Errorf("agents[%d]: got %v, want %v", idx, agentStatusMap(agents), want)
					return
				}
			}
			errs <- nil
		}()
	}

	f, _ := waitForFlight(t, "all 8 read-only callers joined", h, notify, func(f *orcaLookFlight, w int) bool {
		return f != nil && w == total
	})
	release()
	waitSignal(t, "shared flight done", f.done)

	for i := range total {
		if err := recv(t, fmt.Sprintf("caller[%d] result", i), errs); err != nil {
			t.Fatal(err)
		}
	}

	if got := fake.Count("terminal.list"); got != 1 {
		t.Fatalf("terminal.list count = %d, want 1", got)
	}
	if got := fake.Count("worktree.ps"); got != 1 {
		t.Fatalf("worktree.ps count = %d, want 1", got)
	}
	if got := fake.Count("terminal.list") + fake.Count("worktree.ps"); got != 2 {
		t.Fatalf("base RPC count = %d, want 2", got)
	}
	if got := local.scanCalls.Load(); got != 1 {
		t.Fatalf("process scan count = %d, want 1", got)
	}

	// Verify fallback terminal.agentStatus is also coalesced across 8 concurrent callers.
	wtID := "repo::" + orcaCwd
	fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main"))
	fake.SetAgentStatus("term_1", true, "permission")
	fake.SetAgentStatus("term_2", true, "idle")
	clk.Advance(orcaFallbackMaxAge + time.Millisecond)
	fake.Reset()
	local.resetScans()

	wantFallback := map[string]string{
		"orca:tab1:leaf1": "claude:" + proto.StatusBlocked,
		"orca:tab2:leaf2": "codex:" + proto.StatusDone,
	}
	ready2, release2 := holdWithCleanup(t, fake, "terminal.list")
	errs2 := make(chan error, total)
	for i := range total {
		idx := i
		go func() {
			if idx%2 == 0 {
				snap, err := h.Snapshot(t.Context())
				if err != nil {
					errs2 <- err
					return
				}
				if !maps.Equal(agentStatusMap(snap.Agents), wantFallback) {
					errs2 <- fmt.Errorf("fallback snapshot[%d] = %v, want %v", idx, agentStatusMap(snap.Agents), wantFallback)
					return
				}
			} else {
				agents, err := h.Agents(t.Context())
				if err != nil {
					errs2 <- err
					return
				}
				if !maps.Equal(agentStatusMap(agents), wantFallback) {
					errs2 <- fmt.Errorf("fallback agents[%d] = %v, want %v", idx, agentStatusMap(agents), wantFallback)
					return
				}
			}
			errs2 <- nil
		}()
		if idx == 0 {
			waitSignal(t, "fallback wave terminal.list entered", ready2)
		}
	}
	f2, _ := waitForFlight(t, "all 8 fallback callers joined", h, notify, func(f *orcaLookFlight, w int) bool {
		return f != nil && w == total
	})
	release2()
	waitSignal(t, "fallback wave flight done", f2.done)
	for i := range total {
		if err := recv(t, fmt.Sprintf("fallback caller[%d] result", i), errs2); err != nil {
			t.Fatal(err)
		}
	}
	if got := fake.Count("terminal.agentStatus"); got != 2 {
		t.Fatalf("terminal.agentStatus count = %d, want 2 (1 per pane)", got)
	}
	if got := local.scanCalls.Load(); got != 1 {
		t.Fatalf("fallback wave process scan count = %d, want 1", got)
	}
}

func TestLookWaiterCancelDoesNotInterruptSharedRefresh(t *testing.T) {
	for _, heldMethod := range []string{"terminal.list", "worktree.ps"} {
		t.Run("held_"+heldMethod, func(t *testing.T) {
			fake, h, local, _, notify := steadyReadHost(t)

			// Already-cancelled context must fail immediately with zero RPCs.
			preCanceled, preCancel := context.WithCancel(t.Context())
			preCancel()
			if _, err := h.Snapshot(preCanceled); !errors.Is(err, context.Canceled) {
				t.Fatalf("pre-cancelled Snapshot err = %v, want context.Canceled", err)
			}
			if _, err := h.Agents(preCanceled); !errors.Is(err, context.Canceled) {
				t.Fatalf("pre-cancelled Agents err = %v, want context.Canceled", err)
			}
			if _, err := h.Agent(preCanceled, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}); !errors.Is(err, context.Canceled) {
				t.Fatalf("pre-cancelled Agent err = %v, want context.Canceled", err)
			}
			if fake.Count("terminal.list") != 0 || fake.Count("worktree.ps") != 0 || local.scanCalls.Load() != 0 {
				t.Fatalf("pre-cancelled call performed work: list=%d ps=%d scans=%d",
					fake.Count("terminal.list"), fake.Count("worktree.ps"), local.scanCalls.Load())
			}

			ready, release := holdWithCleanup(t, fake, heldMethod)

			ctxLeader, cancelLeader := context.WithCancel(t.Context())
			t.Cleanup(cancelLeader)
			leaderDone := make(chan error, 1)
			go func() {
				_, err := h.Snapshot(ctxLeader)
				leaderDone <- err
			}()
			waitSignal(t, heldMethod+" leader entered", ready)

			const canceledJoiners = 2
			const activeJoiners = 5
			cancelErrs := make(chan error, canceledJoiners)
			cancels := make([]context.CancelFunc, 0, canceledJoiners)
			for i := range canceledJoiners {
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				cancels = append(cancels, cancel)
				idx := i
				go func() {
					var err error
					if idx%2 == 0 {
						_, err = h.Agents(ctx)
					} else {
						_, err = h.Snapshot(ctx)
					}
					cancelErrs <- err
				}()
			}

			want := map[string]string{
				"orca:tab1:leaf1": "claude:" + proto.StatusWorking,
				"orca:tab2:leaf2": "codex:" + proto.StatusDone,
			}
			activeErrs := make(chan error, activeJoiners)
			for i := range activeJoiners {
				idx := i
				go func() {
					if idx%2 == 0 {
						snap, err := h.Snapshot(t.Context())
						if err != nil {
							activeErrs <- err
							return
						}
						if !maps.Equal(agentStatusMap(snap.Agents), want) {
							activeErrs <- fmt.Errorf("active snapshot agents=%v, want %v", agentStatusMap(snap.Agents), want)
							return
						}
					} else {
						agents, err := h.Agents(t.Context())
						if err != nil {
							activeErrs <- err
							return
						}
						if !maps.Equal(agentStatusMap(agents), want) {
							activeErrs <- fmt.Errorf("active agents=%v, want %v", agentStatusMap(agents), want)
							return
						}
					}
					activeErrs <- nil
				}()
			}

			totalWaiters := 1 + canceledJoiners + activeJoiners
			f, _ := waitForFlight(t, "all 8 waiters joined", h, notify, func(f *orcaLookFlight, w int) bool {
				return f != nil && w == totalWaiters
			})

			// Cancel the leader AND two joiners while five other waiters remain active.
			cancelLeader()
			for _, c := range cancels {
				c()
			}
			if err := recv(t, "cancelled leader return", leaderDone); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
			}
			for i := range canceledJoiners {
				if err := recv(t, fmt.Sprintf("cancelled joiner[%d] return", i), cancelErrs); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled joiner[%d] err = %v, want context.Canceled", i, err)
				}
			}

			waitForFlight(t, "remaining waiters count equals 5", h, notify, func(cur *orcaLookFlight, w int) bool {
				return cur == f && w == activeJoiners
			})

			release()
			waitSignal(t, heldMethod+" flight done", f.done)
			for i := range activeJoiners {
				if err := recv(t, fmt.Sprintf("active waiter[%d] result", i), activeErrs); err != nil {
					t.Fatalf("active waiter[%d] failed after peer cancel: %v", i, err)
				}
			}
			if got := fake.Count("terminal.list"); got != 1 {
				t.Fatalf("terminal.list = %d, want 1", got)
			}
			if got := fake.Count("worktree.ps"); got != 1 {
				t.Fatalf("worktree.ps = %d, want 1", got)
			}
			if got := local.scanCalls.Load(); got != 1 {
				t.Fatalf("scans = %d, want 1", got)
			}
		})
	}

	t.Run("done_branch_rechecks_caller_context", func(t *testing.T) {
		_, h, _, _, _ := steadyReadHost(t)
		doneCh := make(chan struct{})
		close(doneCh)
		syntheticView := &orcaView{}

		// Repeatedly race a pre-completed flight against a caller context cancelled right after joining,
		// so Go's select hits both <-f.done and <-ctx.Done() branches. Both must return context.Canceled.
		for i := range 64 {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			h.mu.Lock()
			h.lookFlight = &orcaLookFlight{
				done:     doneCh,
				cancel:   func() {},
				epoch:    h.lookEpoch,
				waiters:  []*lookWaiter{{ctx: t.Context()}},
				finished: true,
				view:     syntheticView,
			}
			h.onLookWaiterChange = func(int) {
				cancel()
			}
			h.mu.Unlock()

			v, err := h.look(ctx)
			if !errors.Is(err, context.Canceled) || v != nil {
				t.Fatalf("iter %d: look(cancelled) = (%v, %v), want (nil, context.Canceled)", i, v, err)
			}
		}
		h.mu.Lock()
		h.lookFlight = nil
		h.onLookWaiterChange = nil
		h.mu.Unlock()
	})
}

func TestLookAllWaitersCancelDoesNotPoisonNextRefresh(t *testing.T) {
	t.Run("during_terminal_list", func(t *testing.T) {
		fake, h, _, _, notify := steadyReadHost(t)
		ready, release := holdWithCleanup(t, fake, "terminal.list")

		ctx1, cancel1 := context.WithCancel(t.Context())
		ctx2, cancel2 := context.WithCancel(t.Context())
		t.Cleanup(cancel1)
		t.Cleanup(cancel2)
		err1 := make(chan error, 1)
		err2 := make(chan error, 1)
		go func() { _, err := h.Snapshot(ctx1); err1 <- err }()
		waitSignal(t, "terminal.list entered", ready)
		go func() { _, err := h.Agents(ctx2); err2 <- err }()
		f1, _ := waitForFlight(t, "2 waiters joined", h, notify, func(f *orcaLookFlight, w int) bool {
			return f != nil && w == 2
		})
		cancel1()
		cancel2()
		if err := recv(t, "waiter 1 cancel", err1); !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 1 err = %v", err)
		}
		if err := recv(t, "waiter 2 cancel", err2); !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 2 err = %v", err)
		}
		if f, _ := activeLookFlight(h); f != nil {
			t.Fatalf("lookFlight still set after all waiters cancelled")
		}

		// Launch a brand-new healthy Snapshot immediately (+0ms), even before the cancelled RPC unwinds.
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("immediate Snapshot after all-waiter cancel failed: %v", err)
		}
		if len(snap.Agents) != 2 {
			t.Fatalf("immediate Snapshot agents = %d, want 2", len(snap.Agents))
		}

		// Let the cancelled flight finish unwinding and verify it never poisons failErr or view.
		release()
		waitSignal(t, "cancelled flight unwound", f1.done)
		h.mu.Lock()
		failErr := h.failErr
		h.mu.Unlock()
		if failErr != nil {
			t.Fatalf("cancelled flight poisoned failErr: %v", failErr)
		}
		if snap2, err := h.Snapshot(t.Context()); err != nil || len(snap2.Agents) != 2 {
			t.Fatalf("post-unwind Snapshot = (%v, %v)", snap2, err)
		}
	})

	t.Run("last_waiter_cancel_with_runtime_error_does_not_poison_cooldown", func(t *testing.T) {
		fake, h, _, _, _ := steadyReadHost(t)
		var failList atomic.Bool
		failList.Store(true)
		entered := make(chan struct{}, 1)
		unblock := make(chan struct{})
		var unblockOnce sync.Once
		releaseRPC := func() { unblockOnce.Do(func() { close(unblock) }) }
		t.Cleanup(releaseRPC)

		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			if failList.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				waitGate(unblock)
				return orcarttest.Fail{Code: "runtime_busy"}
			}
			return orcarttest.Params{
				"terminals": []any{
					orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "codex-2", "codex"),
				},
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        2,
				"truncated":         false,
			}
		})

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		errCh := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(ctx)
			errCh <- err
		}()
		waitSignal(t, "failing terminal.list entered", entered)
		f1, _ := activeLookFlight(h)
		if f1 == nil {
			t.Fatal("expected active lookFlight")
		}

		// Last waiter cancels before the RPC returns a non-context runtime error.
		cancel()
		if err := recv(t, "last waiter cancel return", errCh); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled waiter err = %v, want context.Canceled", err)
		}
		releaseRPC()
		waitSignal(t, "invalidated failing flight unwound", f1.done)

		h.mu.Lock()
		fe := h.failErr
		h.mu.Unlock()
		if fe != nil {
			t.Fatalf("detached failing flight poisoned failErr cooldown: %v", fe)
		}

		// Healthy read immediately (+0ms) succeeds without hitting a 1s cooldown.
		failList.Store(false)
		snap, err := h.Snapshot(t.Context())
		if err != nil || len(snap.Agents) != 2 {
			t.Fatalf("healthy Snapshot after cancelled error flight = (%+v, %v), want 2 agents", snap, err)
		}
	})

	t.Run("last_waiter_ctx_cancelled_before_select_branch_cannot_be_joined_or_poison_cooldown", func(t *testing.T) {
		fake, h, _, _, _ := steadyReadHost(t)

		// Construct the exact scheduling-gap state: the sole registered waiter's ctx is ALREADY cancelled,
		// while its cancel select branch has not yet executed to detach h.lookFlight.
		deadCtx, cancelDead := context.WithCancel(t.Context())
		cancelDead()
		var staleCanceled atomic.Bool
		deadFlight := &orcaLookFlight{
			done:    make(chan struct{}),
			cancel:  func() { staleCanceled.Store(true) },
			epoch:   h.lookEpoch,
			waiters: []*lookWaiter{{ctx: deadCtx}},
		}
		h.mu.Lock()
		h.lookFlight = deadFlight
		canCommit := h.canCommitLocked(t.Context(), lookCommit{flight: deadFlight, epoch: deadFlight.epoch, checkEpoch: true})
		h.mu.Unlock()
		if canCommit {
			t.Fatal("canCommitLocked returned true when sole waiter context was already cancelled")
		}

		// A concurrent error on the dead flight must NOT write failErr cooldown even before flightCtx is cancelled.
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			return orcarttest.Fail{Code: "runtime_busy"}
		})
		if _, err := h.listTerminalsCommit(t.Context(), listOpts{}, lookCommit{flight: deadFlight, epoch: deadFlight.epoch, checkEpoch: true}); err == nil {
			t.Fatal("expected runtime_busy error from dead flight listTerminalsCommit")
		}
		h.mu.Lock()
		if h.failErr != nil {
			h.mu.Unlock()
			t.Fatalf("dead flight error poisoned failErr cooldown before cancel branch ran: %v", h.failErr)
		}
		h.mu.Unlock()

		// Now restore healthy terminal.list and verify a new Snapshot does NOT join deadFlight:
		// it detaches and cancels deadFlight and starts a fresh flight that succeeds immediately.
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			return orcarttest.Params{
				"terminals": []any{
					orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "codex-2", "codex"),
				},
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        2,
				"truncated":         false,
			}
		})
		snap, err := h.Snapshot(t.Context())
		if err != nil || len(snap.Agents) != 2 {
			t.Fatalf("new Snapshot after dead flight = (%+v, %v), want 2 agents", snap, err)
		}
		if !staleCanceled.Load() {
			t.Fatal("new Snapshot did not cancel detached dead flight")
		}
	})

	t.Run("during_worktree_ps", func(t *testing.T) {
		fake, h, _, _, _ := steadyReadHost(t)
		h.mu.Lock()
		origTreesID := h.treesID
		origView := h.view
		h.mu.Unlock()
		if origTreesID == "" {
			t.Fatal("expected populated treesID after warmup")
		}

		ready, release := holdWithCleanup(t, fake, "worktree.ps")

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { _, err := h.Snapshot(ctx); done <- err }()
		waitSignal(t, "worktree.ps entered", ready)
		f1, _ := activeLookFlight(h)
		cancel()
		if err := recv(t, "cancelled worktree.ps Snapshot", done); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Snapshot err = %v", err)
		}
		release()
		waitSignal(t, "cancelled worktree.ps flight unwound", f1.done)

		h.mu.Lock()
		gotTreesID := h.treesID
		gotView := h.view
		h.mu.Unlock()
		if gotTreesID != origTreesID {
			t.Fatalf("cancelled worktree.ps wiped treesID: got %q, want %q", gotTreesID, origTreesID)
		}
		if gotView != origView {
			t.Fatalf("cancelled flight overwrote cached view")
		}
		snap, err := h.Snapshot(t.Context())
		if err != nil || len(snap.Agents) != 2 || snap.Agents[0].AgentStatus != proto.StatusWorking {
			t.Fatalf("next Snapshot after cancelled worktree.ps = (%+v, %v)", snap, err)
		}
	})

	t.Run("during_fallback_status", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		wtID := "repo::" + orcaCwd
		fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main"))
		fake.SetAgentStatus("term_1", true, "permission")
		fake.SetAgentStatus("term_2", true, "idle")
		clk.Advance(orcaFallbackMaxAge + time.Millisecond)
		fake.Reset()

		ready, release := holdWithCleanup(t, fake, "terminal.agentStatus")

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { _, err := h.Snapshot(ctx); done <- err }()
		waitSignal(t, "fallback agentStatus entered", ready)
		f1, _ := activeLookFlight(h)
		cancel()
		if err := recv(t, "cancelled fallback Snapshot", done); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled fallback Snapshot err = %v", err)
		}
		release()
		waitSignal(t, "cancelled fallback flight unwound", f1.done)

		h.mu.Lock()
		cachedCount := len(h.fallback)
		h.mu.Unlock()
		if cachedCount != 0 {
			t.Fatalf("cancelled agentStatus polluted fallback cache with %d entries", cachedCount)
		}
		a, err := h.Agent(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"})
		if err != nil || a.AgentStatus != proto.StatusBlocked {
			t.Fatalf("next Agent after cancelled fallback = (%+v, %v), want blocked", a, err)
		}
	})
}

func TestLookCacheOrderingAndBaselineGuards(t *testing.T) {
	t.Run("stale_list_success_blocked_does_not_clear_newer_failure", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)

		// Force the first direct listTerminals call to enter session.tabs.list (namedTabs),
		// where we hold its already-received terminal.list success before it commits under h.mu.
		clk.Advance(orcaLayoutMaxAge + time.Second)
		var failList atomic.Bool
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			if failList.Load() {
				return orcarttest.Fail{Code: "runtime_busy"}
			}
			out := orcarttest.Params{
				"terminals": []any{
					orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "codex-2", "codex"),
				},
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        2,
				"truncated":         false,
			}
			if p["includeVisualLayouts"] != false {
				out["visualLayouts"] = []any{
					orcarttest.Params{
						"worktreeId": "repo::" + orcaCwd,
						"root": orcarttest.Params{
							"type": "group",
							"tabs": []any{
								orcarttest.Params{"tabId": "tab1", "title": "t1"},
							},
						},
					},
				}
			}
			return out
		})

		tabsReady, tabsRelease := holdWithCleanup(t, fake, "session.tabs.list")

		oldDone := make(chan error, 1)
		go func() {
			_, _, err := h.terminals(t.Context())
			oldDone <- err
		}()
		waitSignal(t, "older listTerminals blocked in namedTabs", tabsReady)

		// Now a newer terminals call (same epoch, higher listSeq) runs and fails with a non-cancelled runtime error.
		failList.Store(true)
		if _, _, err := h.terminals(t.Context()); err == nil {
			t.Fatal("newer terminals call should fail under injected terminal.list error")
		}
		h.mu.Lock()
		newerFail := h.failErr
		newerApplied := h.listApplied
		h.mu.Unlock()
		if newerFail == nil {
			t.Fatal("newer failure did not record failErr")
		}

		// Release the older blocked listTerminals success: it MUST NOT clear newerFail or roll back listApplied.
		tabsRelease()
		if err := recv(t, "older terminals completion", oldDone); err != nil {
			t.Fatalf("older terminals err = %v", err)
		}

		h.mu.Lock()
		afterFail := h.failErr
		afterApplied := h.listApplied
		h.mu.Unlock()
		if afterFail == nil {
			t.Fatal("stale listTerminals success cleared newer failErr")
		}
		if afterApplied < newerApplied {
			t.Fatalf("listApplied regressed from %d to %d", newerApplied, afterApplied)
		}

		// Within the 1s cooldown, Agents still observes failErr without hitting Orca again.
		fake.Reset()
		failList.Store(false)
		if _, err := h.Agents(t.Context()); err == nil {
			t.Fatal("expected cooldown error to remain intact after stale success unwound")
		}
		if got := fake.Count("terminal.list"); got != 0 {
			t.Fatalf("cooldown bypassed after stale success: terminal.list = %d, want 0", got)
		}
	})

	t.Run("fresh_failure_and_truncated_advance_list_seq_without_cooldown_and_terminal_rechecks", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		clk.Advance(orcaLayoutMaxAge + time.Second)

		var mode atomic.Int32 // 0=normal with layouts, 1=truncated, 2=fail
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			switch mode.Load() {
			case 1:
				return orcarttest.Params{
					"terminals": []any{
						orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					},
					"topologyRevisions": orcarttest.Params{},
					"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
					"totalCount":        2,
					"truncated":         true,
				}
			case 2:
				return orcarttest.Fail{Code: "runtime_busy"}
			default:
				out := orcarttest.Params{
					"terminals": []any{
						orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
						orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "codex-2", "codex"),
					},
					"topologyRevisions": orcarttest.Params{},
					"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
					"totalCount":        2,
					"truncated":         false,
				}
				if p["includeVisualLayouts"] != false {
					out["visualLayouts"] = []any{
						orcarttest.Params{
							"worktreeId": "repo::" + orcaCwd,
							"root": orcarttest.Params{
								"type": "group",
								"tabs": []any{orcarttest.Params{"tabId": "tab1", "title": "old-title"}},
							},
						},
					}
				}
				return out
			}
		})

		// Clear h.terms so a false fallback to h.terms would wrongly report ErrNoTerminal.
		h.mu.Lock()
		h.terms = map[string]orcart.Terminal{}
		h.mu.Unlock()

		tabsReady, tabsRelease := holdWithCleanup(t, fake, "session.tabs.list")

		termCh := make(chan orcart.Terminal, 1)
		termErr := make(chan error, 1)
		go func() {
			tm, err := h.Terminal(t.Context(), "tab2:leaf2", true)
			termCh <- tm
			termErr <- err
		}()
		waitSignal(t, "Terminal first listing blocked in namedTabs", tabsReady)

		// Newer fresh read (SnapshotForUpdate) gets Truncated: MUST advance listApplied without setting failErr.
		mode.Store(1)
		if _, err := h.SnapshotForUpdate(t.Context()); !errors.Is(err, orcart.ErrPartial) {
			t.Fatalf("SnapshotForUpdate on truncated = %v, want ErrPartial", err)
		}
		h.mu.Lock()
		if h.failErr != nil {
			h.mu.Unlock()
			t.Fatalf("fresh truncated read set failErr cooldown: %v", h.failErr)
		}
		h.mu.Unlock()

		// Restore normal responses and release the blocked older listing.
		// Attempt 1 sees committed=false (superseded by truncated fresh seq), so Terminal MUST NOT falsely
		// return ErrNoTerminal; it retries at the current seq and finds tab2:leaf2.
		mode.Store(0)
		tabsRelease()
		if err := recv(t, "Terminal retry error", termErr); err != nil {
			t.Fatalf("Terminal failed after uncommitted attempt (must not false ErrNoTerminal): %v", err)
		}
		if got := recv(t, "Terminal retry result", termCh); got.PaneKey() != "tab2:leaf2" {
			t.Fatalf("Terminal pane = %q, want tab2:leaf2", got.PaneKey())
		}

		// Also verify fresh error advances listApplied without setting failErr cooldown.
		h.mu.Lock()
		beforeApplied := h.listApplied
		h.mu.Unlock()
		mode.Store(2)
		if _, err := h.SnapshotForUpdate(t.Context()); err == nil {
			t.Fatal("SnapshotForUpdate should fail under runtime_busy")
		}
		h.mu.Lock()
		if h.listApplied <= beforeApplied {
			h.mu.Unlock()
			t.Fatalf("fresh failure did not advance listApplied (%d -> %d)", beforeApplied, h.listApplied)
		}
		if h.failErr != nil {
			h.mu.Unlock()
			t.Fatalf("fresh failure set failErr cooldown: %v", h.failErr)
		}
		h.mu.Unlock()
	})

	t.Run("stale_worktree_success_does_not_restore_treesID_after_newer_failure", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		wtID := "repo::" + orcaCwd

		oldEntered := make(chan struct{}, 1)
		oldRelease := make(chan struct{})
		var oldReleaseOnce sync.Once
		releaseOld := func() { oldReleaseOnce.Do(func() { close(oldRelease) }) }
		t.Cleanup(releaseOld)

		var psCalls atomic.Int32
		fake.Handle("worktree.ps", func(p orcarttest.Params) any {
			switch psCalls.Add(1) {
			case 1:
				oldEntered <- struct{}{}
				waitGate(oldRelease)
				return orcarttest.Params{
					"worktrees": []any{
						orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main",
							freshAgentRow("tab1:leaf1", "claude", "working", clk.Now()),
							freshAgentRow("tab2:leaf2", "codex", "done", clk.Now())),
					},
					"snapshotId": "snap-stale",
					"totalCount": 1,
					"truncated":  false,
				}
			case 2:
				return orcarttest.Fail{Code: "runtime_busy"}
			default:
				return orcarttest.Params{
					"worktrees": []any{
						orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main",
							freshAgentRow("tab1:leaf1", "claude", "done", clk.Now()),
							freshAgentRow("tab2:leaf2", "codex", "done", clk.Now())),
					},
					"snapshotId": "snap-fresh",
					"totalCount": 1,
					"truncated":  false,
				}
			}
		})

		commit := lookCommit{epoch: h.lookEpoch, checkEpoch: true}
		oldDone := make(chan error, 1)
		go func() {
			_, err := h.worktrees(t.Context(), commit, false)
			oldDone <- err
		}()
		waitSignal(t, "older worktree.ps entered", oldEntered)

		// Newer worktrees call (same epoch, higher seq) hits case 2 failure, clears treesID and advances treesApplied.
		if _, err := h.worktrees(t.Context(), commit, false); err != nil {
			t.Fatalf("non-strict worktrees error: %v", err)
		}
		h.mu.Lock()
		idAfterFail := h.treesID
		h.mu.Unlock()
		if idAfterFail != "" {
			t.Fatalf("treesID after newer failure = %q, want empty", idAfterFail)
		}

		// Release the older worktree.ps success: it MUST NOT restore treesID to "snap-stale".
		releaseOld()
		if err := recv(t, "older worktrees completion", oldDone); err != nil {
			t.Fatalf("older worktrees err = %v", err)
		}
		h.mu.Lock()
		idAfterOld := h.treesID
		h.mu.Unlock()
		if idAfterOld != "" {
			t.Fatalf("stale worktree.ps success restored treesID to %q, want empty", idAfterOld)
		}

		// Next Snapshot must send afterSnapshotId=null and pick up snap-fresh.
		fake.Reset()
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("follow-up Snapshot: %v", err)
		}
		if tr := fake.Trace("worktree.ps"); len(tr) != 1 || !strings.Contains(tr[0], `"afterSnapshotId":null`) {
			t.Fatalf("expected full worktree.ps after stale protection, got trace %v", tr)
		}
		if got := agentStatusMap(snap.Agents)["orca:tab1:leaf1"]; got != "claude:"+proto.StatusDone {
			t.Fatalf("follow-up status = %q, want claude:%s", got, proto.StatusDone)
		}
	})

	t.Run("out_of_order_fallback_agent_status_does_not_overwrite_newer_status", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		wtID := "repo::" + orcaCwd
		fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main"))
		clk.Advance(orcaFallbackMaxAge + time.Millisecond)

		firstEntered := make(chan struct{}, 1)
		firstRelease := make(chan struct{})
		var firstReleaseOnce sync.Once
		releaseFirst := func() { firstReleaseOnce.Do(func() { close(firstRelease) }) }
		t.Cleanup(releaseFirst)

		var term1Calls atomic.Int32
		fake.Handle("terminal.agentStatus", func(p orcarttest.Params) any {
			if p["terminal"] == "term_1" {
				if term1Calls.Add(1) == 1 {
					firstEntered <- struct{}{}
					waitGate(firstRelease)
					return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "working"}}
				}
				return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "idle"}}
			}
			return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "idle"}}
		})

		h.mu.Lock()
		term1 := h.terms["tab1:leaf1"]
		commit := lookCommit{epoch: h.lookEpoch, checkEpoch: true}
		h.mu.Unlock()

		firstStatus := make(chan string, 1)
		go func() {
			firstStatus <- h.fallbackStatus(t.Context(), term1, commit, false)
		}()
		waitSignal(t, "first agentStatus for term_1 entered", firstEntered)

		// Second overlapping fallbackStatus for the same terminal completes first with "idle" (StatusDone).
		if got := h.fallbackStatus(t.Context(), term1, commit, false); got != proto.StatusDone {
			t.Fatalf("newer fallbackStatus = %q, want %q", got, proto.StatusDone)
		}

		// Now release the older "working" response: it must NOT overwrite the cached "done" status.
		releaseFirst()
		if got := recv(t, "older fallbackStatus completion", firstStatus); got != proto.StatusWorking {
			t.Fatalf("older fallbackStatus = %q, want %q", got, proto.StatusWorking)
		}

		fake.Reset()
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("cached fallback Snapshot: %v", err)
		}
		if got := fake.Count("terminal.agentStatus"); got != 1 {
			t.Fatalf("expected only uncached term_2 to query agentStatus, got %d RPCs", got)
		}
		if got := agentStatusMap(snap.Agents)["orca:tab1:leaf1"]; got != "claude:"+proto.StatusDone {
			t.Fatalf("out-of-order agentStatus overwrote newer cache: got %q, want claude:%s", got, proto.StatusDone)
		}
	})

	t.Run("fallback_prunes_gone_panes_and_rejects_late_responses_for_pruned_or_replaced_terminals", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		wtID := "repo::" + orcaCwd
		fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main"))

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)

		var term1Calls atomic.Int32
		fake.Handle("terminal.agentStatus", func(p orcarttest.Params) any {
			if p["terminal"] == "term_1" && term1Calls.Add(1) == 1 {
				entered <- struct{}{}
				waitGate(release)
				return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "working"}}
			}
			return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "idle"}}
		})

		h.mu.Lock()
		term1 := h.terms["tab1:leaf1"]
		commit := lookCommit{epoch: h.lookEpoch, checkEpoch: true}
		h.mu.Unlock()

		lateDone := make(chan string, 1)
		go func() {
			lateDone <- h.fallbackStatus(t.Context(), term1, commit, false)
		}()
		waitSignal(t, "term_1 fallbackStatus entered", entered)

		// Remove tab1:leaf1 from Orca and run a listing: h.fallback MUST prune tab1:leaf1.
		fake.SetTerminals(
			orcarttest.Terminal("term_2", "tab2", "leaf2", wtID, orcaCwd, "refs/heads/main", "codex-2", "codex"),
		)
		if _, _, err := h.terminals(t.Context()); err != nil {
			t.Fatalf("terminals after pane gone: %v", err)
		}
		h.mu.Lock()
		_, stillPresent := h.fallback["tab1:leaf1"]
		h.mu.Unlock()
		if stillPresent {
			t.Fatal("h.fallback did not prune disappeared pane tab1:leaf1")
		}

		// Release the late term_1 response: because its entry was pruned, it MUST NOT resurrect in h.fallback.
		unblock()
		_ = recv(t, "late pruned fallbackStatus", lateDone)
		h.mu.Lock()
		_, resurrected := h.fallback["tab1:leaf1"]
		h.mu.Unlock()
		if resurrected {
			t.Fatal("late response resurrected pruned pane in h.fallback")
		}

		// Now recycle tab1:leaf1 with a new terminal handle term_9: a late response for term_1 must not overwrite term_9.
		fake.SetTerminals(
			orcarttest.Terminal("term_9", "tab1", "leaf1", wtID, orcaCwd, "refs/heads/main", "claude-9", "claude"),
			orcarttest.Terminal("term_2", "tab2", "leaf2", wtID, orcaCwd, "refs/heads/main", "codex-2", "codex"),
		)
		if _, _, err := h.terminals(t.Context()); err != nil {
			t.Fatalf("terminals with recycled pane: %v", err)
		}
		entered2 := make(chan struct{}, 1)
		release2 := make(chan struct{})
		var release2Once sync.Once
		unblock2 := func() { release2Once.Do(func() { close(release2) }) }
		t.Cleanup(unblock2)
		fake.Handle("terminal.agentStatus", func(p orcarttest.Params) any {
			if p["terminal"] == "term_1" {
				entered2 <- struct{}{}
				waitGate(release2)
				return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "permission"}}
			}
			return orcarttest.Params{"agentStatus": orcarttest.Params{"isRunningAgent": true, "status": "idle"}}
		})

		h.mu.Lock()
		term9 := h.terms["tab1:leaf1"]
		commit2 := lookCommit{epoch: h.lookEpoch, checkEpoch: true}
		h.mu.Unlock()
		// Start stale call carrying old term_1 identity while term_9 is live.
		staleCh := make(chan string, 1)
		go func() {
			staleCh <- h.fallbackStatus(t.Context(), term1, commit2, true)
		}()
		waitSignal(t, "stale term_1 agentStatus entered", entered2)
		// Live term_9 populates h.fallback with StatusDone under term_9 identity.
		if got := h.fallbackStatus(t.Context(), term9, commit2, true); got != proto.StatusDone {
			t.Fatalf("term_9 fallbackStatus = %q, want %q", got, proto.StatusDone)
		}
		unblock2()
		_ = recv(t, "stale term_1 completion", staleCh)

		clk.Advance(time.Millisecond)
		if got := h.fallbackStatus(t.Context(), term9, commit2, false); got != proto.StatusDone {
			t.Fatalf("late term_1 response overwrote recycled term_9 fallback: got %q, want %q", got, proto.StatusDone)
		}

		// A stale term_1 fallbackStatus starting AFTER term_9 is cached must not evict term_9's cache either.
		_ = h.fallbackStatus(t.Context(), term1, commit2, true)
		fake.Reset()
		if got := h.fallbackStatus(t.Context(), term9, commit2, false); got != proto.StatusDone {
			t.Fatalf("post-cache stale term_1 call evicted term_9 fallback: got %q, want %q", got, proto.StatusDone)
		}
		if got := fake.Count("terminal.agentStatus"); got != 0 {
			t.Fatalf("post-cache stale term_1 call caused term_9 cache miss (%d RPCs)", got)
		}
	})

	t.Run("overlapping_worktree_ps_unchanged_baseline_mismatch_rereads_full", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		wtID := "repo::" + orcaCwd

		h.mu.Lock()
		baseID := h.treesID
		commit := lookCommit{epoch: h.lookEpoch, checkEpoch: true}
		h.mu.Unlock()
		if baseID == "" {
			t.Fatal("expected non-empty baseline treesID")
		}

		reqAEntered := make(chan struct{}, 1)
		reqBEntered := make(chan struct{}, 1)
		reqARelease := make(chan struct{})
		reqBRelease := make(chan struct{})
		var relAOnce, relBOnce sync.Once
		releaseA := func() { relAOnce.Do(func() { close(reqARelease) }) }
		releaseB := func() { relBOnce.Do(func() { close(reqBRelease) }) }
		t.Cleanup(releaseA)
		t.Cleanup(releaseB)

		var psCalls atomic.Int32
		fake.Handle("worktree.ps", func(p orcarttest.Params) any {
			switch psCalls.Add(1) {
			case 1:
				reqAEntered <- struct{}{}
				waitGate(reqARelease)
				return orcarttest.Params{
					"worktrees": []any{
						orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main",
							freshAgentRow("tab1:leaf1", "claude", "done", clk.Now()),
							freshAgentRow("tab2:leaf2", "codex", "done", clk.Now())),
					},
					"snapshotId": "snap-2",
					"totalCount": 1,
					"truncated":  false,
				}
			case 2:
				reqBEntered <- struct{}{}
				waitGate(reqBRelease)
				return orcarttest.Params{
					"unchanged":  true,
					"snapshotId": baseID,
				}
			default:
				return orcarttest.Params{
					"worktrees": []any{
						orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main",
							freshAgentRow("tab1:leaf1", "claude", "done", clk.Now()),
							freshAgentRow("tab2:leaf2", "codex", "done", clk.Now())),
					},
					"snapshotId": "snap-2",
					"totalCount": 1,
					"truncated":  false,
				}
			}
		})

		doneA := make(chan error, 1)
		go func() {
			_, err := h.worktrees(t.Context(), commit, false)
			doneA <- err
		}()
		waitSignal(t, "request A worktree.ps entered", reqAEntered)

		treesBCh := make(chan []orcart.Worktree, 1)
		errBCh := make(chan error, 1)
		go func() {
			ws, err := h.worktrees(t.Context(), commit, false)
			treesBCh <- ws
			errBCh <- err
		}()
		waitSignal(t, "request B worktree.ps entered", reqBEntered)

		// Finish Request A first so h.treesID becomes "snap-2" and treesGen advances.
		releaseA()
		if err := recv(t, "request A worktrees", doneA); err != nil {
			t.Fatalf("request A worktrees err = %v", err)
		}
		h.mu.Lock()
		midID := h.treesID
		h.mu.Unlock()
		if midID != "snap-2" {
			t.Fatalf("treesID after request A = %q, want snap-2", midID)
		}

		// Now release Request B's stale unchanged(baseID) reply: it must detect mismatch and re-read full.
		releaseB()
		if err := recv(t, "request B worktrees err", errBCh); err != nil {
			t.Fatalf("request B worktrees err = %v", err)
		}
		gotB := recv(t, "request B worktrees", treesBCh)
		if len(gotB) != 1 || len(gotB[0].Agents) != 2 || gotB[0].Agents[0].State != "done" {
			t.Fatalf("request B worktrees = %+v, want snap-2 done row", gotB)
		}

		h.mu.Lock()
		finalID := h.treesID
		h.mu.Unlock()
		if finalID != "snap-2" {
			t.Fatalf("overlapping unchanged(baseID) corrupted treesID to %q, want snap-2", finalID)
		}
		tr := fake.Trace("worktree.ps")
		if len(tr) != 3 {
			t.Fatalf("expected 3 worktree.ps calls (A, B unchanged, B full re-read), got %d: %v", len(tr), tr)
		}
		if !strings.Contains(tr[2], `"afterSnapshotId":null`) {
			t.Fatalf("expected request B re-read with afterSnapshotId:null, got %s", tr[2])
		}
	})

	t.Run("rekeyed_returned_atomically_and_direct_terminals_checks_epoch_against_rename", func(t *testing.T) {
		fake, h, local, clk, _ := steadyReadHost(t)
		wtID := "repo::" + orcaCwd

		// 1. Atomic rekeyed from the same terminal.list response:
		// Track a terminal created under tab1:leaf1 that Orca orphans and re-keys to tab9:orphan9.
		orig := orcart.Terminal{
			Handle: "term_rekey", IncarnationID: "inc_rekey",
			WorktreeID: wtID, TabID: "tab1", LeafID: "leaf1", Writable: true, Connected: true,
		}
		h.mu.Lock()
		cancel := h.track(orig)
		h.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		rekeyedTerm := orcarttest.Terminal("term_rekey", "tab9", "orphan9", wtID, orcaCwd, "refs/heads/main", "claude-rekey", "claude")
		rekeyedTerm["incarnationId"] = "inc_rekey"
		rekeyedTerm["orphaned"] = true
		fake.SetTerminals(rekeyedTerm)
		fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main",
			freshAgentRow("tab9:orphan9", "claude", "working", clk.Now())))
		local.setProcs(map[string][]Process{
			"tab9:orphan9": {NewProcess(3003, "claude", orcaCwd, clk.Now().Add(-time.Minute), "b3")},
		})

		// Even if global h.rekeyed is cleared concurrently after listTerminalsCommit returns,
		// doLook uses listing.rekeyed directly so the re-keyed agent is never dropped.
		listing, err := h.listTerminalsCommit(t.Context(), listOpts{}, lookCommit{})
		if err != nil {
			t.Fatalf("listTerminalsCommit rekeyed: %v", err)
		}
		if listing.rekeyed["tab1:leaf1"] != "tab9:orphan9" {
			t.Fatalf("listing.rekeyed = %v, want tab1:leaf1 -> tab9:orphan9", listing.rekeyed)
		}
		h.mu.Lock()
		h.rekeyed = map[string]string{} // simulate another concurrent listing mutating global h.rekeyed
		h.mu.Unlock()
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("Snapshot with rekeyed terminal: %v", err)
		}
		if got := agentStatusMap(snap.Agents)["orca:tab1:leaf1"]; got != "claude:"+proto.StatusWorking {
			t.Fatalf("rekeyed agent = %q, want claude:%s", got, proto.StatusWorking)
		}

		// 2. Direct terminals() captures lookEpoch at listSeq and does not overwrite tabs after a rename.
		fake2, h2, _, clk2, _ := steadyReadHost(t)
		clk2.Advance(orcaLayoutMaxAge + time.Second)
		fake2.Handle("terminal.list", func(p orcarttest.Params) any {
			out := orcarttest.Params{
				"terminals": []any{
					orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
				},
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        1,
				"truncated":         false,
			}
			if p["includeVisualLayouts"] != false {
				out["visualLayouts"] = []any{
					orcarttest.Params{
						"worktreeId": "repo::" + orcaCwd,
						"root": orcarttest.Params{
							"type": "group",
							"tabs": []any{orcarttest.Params{"tabId": "tab1", "title": "before-rename"}},
						},
					},
				}
			}
			return out
		})
		tabsReady, tabsRelease := holdWithCleanup(t, fake2, "session.tabs.list")
		directDone := make(chan error, 1)
		go func() {
			_, _, err := h2.terminals(t.Context())
			directDone <- err
		}()
		waitSignal(t, "pre-rename direct terminals blocked in namedTabs", tabsReady)

		// Rename bumps lookEpoch and clears h.tabsAt.
		h2.renamedTab()
		tabsRelease()
		if err := recv(t, "pre-rename direct terminals completion", directDone); err != nil {
			t.Fatalf("pre-rename direct terminals err = %v", err)
		}
		h2.mu.Lock()
		tabsAt := h2.tabsAt
		h2.mu.Unlock()
		if !tabsAt.IsZero() {
			t.Fatalf("pre-rename direct terminals overwrote h.tabsAt (%v) after rename invalidation", tabsAt)
		}
	})
}

func TestLookProcessCacheOrderingAndRefreshValidity(t *testing.T) {
	t.Run("older_slow_scan_finishing_last_does_not_overwrite_newer_cache_or_procsAt", func(t *testing.T) {
		clk := newFakeClock()
		var cache ProcessCache
		cache.clock = clk.Now
		var procsAt time.Time

		scan1Entered := make(chan struct{}, 1)
		scan1Release := make(chan struct{})
		var relOnce sync.Once
		unblock1 := func() { relOnce.Do(func() { close(scan1Release) }) }
		t.Cleanup(unblock1)

		oldProcs := map[string][]Process{
			"tab1:leaf1": {NewProcess(1001, "claude", orcaCwd, clk.Now().Add(-time.Minute), "b1")},
		}
		newProcs := map[string][]Process{}

		done1 := make(chan map[string][]Process, 1)
		go func() {
			p, _ := cache.Read(nil, ProcessesMaxAge, &procsAt, func() (map[string][]Process, error) {
				scan1Entered <- struct{}{}
				waitGate(scan1Release)
				return oldProcs, nil
			}, nil)
			done1 <- p
		}()
		waitSignal(t, "older process scan 1 entered", scan1Entered)

		// Newer scan 2 (maxAge=0) starts at T+100ms, finishes FIRST, and caches empty process table at T+100ms.
		clk.Advance(100 * time.Millisecond)
		t2 := clk.Now()
		got2, err := cache.Read(nil, 0, &procsAt, func() (map[string][]Process, error) {
			return newProcs, nil
		}, nil)
		if err != nil || len(got2) != 0 {
			t.Fatalf("scan 2 = (%v, %v), want empty", got2, err)
		}
		if !procsAt.Equal(t2) {
			t.Fatalf("procsAt after scan 2 = %v, want %v", procsAt, t2)
		}

		// Advance clock and release older slow scan 1: it MUST NOT overwrite cache or refresh procsAt.
		clk.Advance(200 * time.Millisecond)
		unblock1()
		_ = recv(t, "older scan 1 return", done1)

		if !procsAt.Equal(t2) {
			t.Fatalf("older scan 1 bumped procsAt to %v, want %v", procsAt, t2)
		}
		cached, err := cache.Read(nil, ProcessesMaxAge, &procsAt, func() (map[string][]Process, error) {
			t.Fatal("cache read within ProcessesMaxAge should not rescan")
			return nil, nil
		}, nil)
		if err != nil || len(cached) != 0 {
			t.Fatalf("older scan 1 overwrote newer ProcessCache: got %v, want empty", cached)
		}

		// Resetting procsAt to zero (as existing node tests do) must still force a fresh scan.
		procsAt = time.Time{}
		rescanned := false
		_, _ = cache.Read(nil, ProcessesMaxAge, &procsAt, func() (map[string][]Process, error) {
			rescanned = true
			return oldProcs, nil
		}, nil)
		if !rescanned {
			t.Fatal("resetting procsAt to zero did not force a fresh ProcessCache scan")
		}
	})

	t.Run("cancelled_or_superseded_look_scan_does_not_write_process_cache", func(t *testing.T) {
		fake, h, local, clk, _ := steadyReadHost(t)
		local.enableProcessCache(clk.Now)
		local.mu.Lock()
		local.procsAt = time.Time{}
		local.mu.Unlock()

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var relOnce sync.Once
		unblock := func() { relOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)

		var calls atomic.Int32
		local.mu.Lock()
		local.onProcesses = func(time.Duration) (map[string][]Process, error) {
			if calls.Add(1) == 1 {
				entered <- struct{}{}
				waitGate(release)
				return map[string][]Process{
					"tab1:leaf1": {NewProcess(9999, "claude", orcaCwd, clk.Now(), "stale")},
				}, nil
			}
			return map[string][]Process{}, nil
		}
		local.mu.Unlock()

		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		errCh := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(ctx)
			errCh <- err
		}()
		waitSignal(t, "cancelled look entered ProcessCache scan", entered)
		f, _ := activeLookFlight(h)

		// Cancel the sole waiter BEFORE scan returns (and with no second scan running).
		cancel()
		if err := recv(t, "cancelled Snapshot", errCh); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Snapshot err = %v, want context.Canceled", err)
		}
		unblock()
		if f != nil {
			waitSignal(t, "cancelled flight unwound", f.done)
		}

		// ProcessCache must remain unpopulated (procsAt still zero) so next Snapshot scans live processes.
		local.mu.Lock()
		cachedAt := local.procsAt
		local.mu.Unlock()
		if !cachedAt.IsZero() {
			t.Fatalf("cancelled look scan wrote ProcessCache procsAt = %v, want zero", cachedAt)
		}
		fake.Reset()
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("follow-up Snapshot: %v", err)
		}
		if len(snap.Agents) != 0 {
			t.Fatalf("follow-up Snapshot saw stale cached processes from cancelled scan: %+v", snap.Agents)
		}
	})
}

func TestLookFailureAllowsIndependentRefresh(t *testing.T) {
	t.Run("terminal_list_failure_and_exact_cooldown_boundary", func(t *testing.T) {
		fake, h, local, clk, notify := steadyReadHost(t)
		var failList atomic.Bool
		failList.Store(true)
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			if failList.Load() {
				return orcarttest.Fail{Code: "runtime_busy"}
			}
			return orcarttest.Params{
				"terminals": []any{
					orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "codex-2", "codex"),
				},
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        2,
				"truncated":         false,
			}
		})

		ready, release := holdWithCleanup(t, fake, "terminal.list")

		const n = 4
		errs := make(chan error, n)
		for i := range n {
			idx := i
			go func() {
				var err error
				if idx%2 == 0 {
					_, err = h.Snapshot(t.Context())
				} else {
					_, err = h.Agents(t.Context())
				}
				errs <- err
			}()
			if idx == 0 {
				waitSignal(t, "failing terminal.list entered", ready)
			}
		}
		f, _ := waitForFlight(t, "4 failing callers joined", h, notify, func(f *orcaLookFlight, w int) bool {
			return f != nil && w == n
		})
		release()
		waitSignal(t, "failing flight done", f.done)
		for i := range n {
			if err := recv(t, fmt.Sprintf("failing caller[%d]", i), errs); err == nil {
				t.Fatal("expected error from failed terminal.list")
			}
		}
		if got := fake.Count("terminal.list"); got != 1 {
			t.Fatalf("failed wave terminal.list count = %d, want 1", got)
		}
		if cur, _ := activeLookFlight(h); cur != nil {
			t.Fatal("failed flight remained attached to host")
		}

		// Within the existing 1s cooldown (< 1s), Agents/Snapshot fail fast without another RPC.
		failList.Store(false)
		clk.Advance(time.Second - time.Nanosecond)
		if _, err := h.Agents(t.Context()); err == nil {
			t.Fatal("expected cooldown error at 1s-1ns")
		}
		if got := fake.Count("terminal.list"); got != 1 {
			t.Fatalf("cooldown hit Orca early: count = %d, want 1", got)
		}

		// At exact 1s boundary, the next request performs an independent fresh look and succeeds.
		clk.Advance(time.Nanosecond)
		local.resetScans()
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("independent refresh at 1s boundary failed: %v", err)
		}
		if len(snap.Agents) != 2 {
			t.Fatalf("recovered agents = %d, want 2", len(snap.Agents))
		}
		if got := fake.Count("terminal.list"); got != 2 {
			t.Fatalf("recovered terminal.list count = %d, want 2", got)
		}
		if got := local.scanCalls.Load(); got != 1 {
			t.Fatalf("recovered scan count = %d, want 1", got)
		}
	})

	t.Run("worktree_ps_transient_failure", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		var failTrees atomic.Bool
		failTrees.Store(true)
		fake.Handle("worktree.ps", func(p orcarttest.Params) any {
			if failTrees.Load() {
				return orcarttest.Fail{Code: "runtime_busy"}
			}
			return orcarttest.Params{
				"worktrees": []any{
					orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/main",
						freshAgentRow("tab1:leaf1", "claude", "working", clk.Now()),
						freshAgentRow("tab2:leaf2", "codex", "done", clk.Now())),
				},
				"snapshotId": "snap-recovered",
				"totalCount": 1,
				"truncated":  false,
			}
		})

		if _, err := h.Snapshot(t.Context()); err != nil {
			t.Fatalf("Snapshot with failed worktree.ps should degrade gracefully: %v", err)
		}
		failTrees.Store(false)
		fake.Reset()
		// Immediate next Snapshot independently refreshes full worktree.ps with afterSnapshotId=null.
		snap, err := h.Snapshot(t.Context())
		if err != nil {
			t.Fatalf("recovered Snapshot failed: %v", err)
		}
		if len(snap.Agents) != 2 || snap.Agents[0].AgentStatus != proto.StatusWorking {
			t.Fatalf("recovered agents = %+v", snap.Agents)
		}
		if tr := fake.Trace("worktree.ps"); len(tr) != 1 || !strings.Contains(tr[0], `"afterSnapshotId":null`) {
			t.Fatalf("expected full worktree.ps after failure, got trace %v", tr)
		}
	})

	t.Run("aborted_worker_detaches_flight_without_poisoning", func(t *testing.T) {
		fake, h, local, _, notify := steadyReadHost(t)
		entered := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)

		var calls atomic.Int32
		local.mu.Lock()
		local.onProcesses = func(time.Duration) (map[string][]Process, error) {
			if calls.Add(1) == 1 {
				close(entered)
				waitGate(release)
				runtime.Goexit()
			}
			local.mu.Lock()
			tbl := local.procs
			local.mu.Unlock()
			return tbl, nil
		}
		local.mu.Unlock()

		const n = 4
		errs := make(chan error, n)
		go func() { _, err := h.Snapshot(t.Context()); errs <- err }()
		waitSignal(t, "aborted worker entered Processes", entered)
		for range n - 1 {
			go func() { _, err := h.Agents(t.Context()); errs <- err }()
		}
		f, _ := waitForFlight(t, "4 waiters before worker abort", h, notify, func(f *orcaLookFlight, w int) bool {
			return f != nil && w == n
		})
		unblock()
		waitSignal(t, "aborted flight done", f.done)
		for i := range n {
			err := recv(t, fmt.Sprintf("aborted waiter[%d]", i), errs)
			if err == nil || !strings.Contains(err.Error(), "look aborted") {
				t.Fatalf("abort err = %v, want look aborted error", err)
			}
		}
		if cur, _ := activeLookFlight(h); cur != nil {
			t.Fatal("lookFlight remained attached after worker abort")
		}
		h.mu.Lock()
		fe := h.failErr
		h.mu.Unlock()
		if fe != nil {
			t.Fatalf("aborted worker poisoned failErr: %v", fe)
		}
		fake.Reset()
		local.resetScans()
		snap, err := h.Snapshot(t.Context())
		if err != nil || len(snap.Agents) != 2 {
			t.Fatalf("Snapshot after worker abort = (%+v, %v), want 2 agents", snap, err)
		}
	})

	t.Run("process_scan_error_does_not_pollute_next_refresh", func(t *testing.T) {
		fake, h, local, _, _ := steadyReadHost(t)
		var failScan atomic.Bool
		failScan.Store(true)
		local.mu.Lock()
		local.onProcesses = func(time.Duration) (map[string][]Process, error) {
			if failScan.Load() {
				return nil, errors.New("proc scan unavailable")
			}
			local.mu.Lock()
			tbl := local.procs
			local.mu.Unlock()
			return tbl, nil
		}
		local.mu.Unlock()

		if _, err := h.Snapshot(t.Context()); err != nil {
			t.Fatalf("Snapshot with failed process scan should degrade gracefully: %v", err)
		}
		failScan.Store(false)
		fake.Reset()
		local.resetScans()
		snap, err := h.Snapshot(t.Context())
		if err != nil || len(snap.Agents) != 2 || snap.Agents[0].ForegroundCwd != orcaCwd {
			t.Fatalf("next Snapshot after scan recovery = (%+v, %v), want live process metadata", snap, err)
		}
		if got := local.scanCalls.Load(); got != 1 {
			t.Fatalf("recovery scan count = %d, want 1", got)
		}
	})
}

func TestLookCacheExpiryBoundariesUnchanged(t *testing.T) {
	if ProcessesMaxAge != 1500*time.Millisecond {
		t.Fatalf("ProcessesMaxAge = %v, want 1500ms", ProcessesMaxAge)
	}
	if orcaLayoutMaxAge != 30*time.Second {
		t.Fatalf("orcaLayoutMaxAge = %v, want 30s", orcaLayoutMaxAge)
	}
	if orcaFallbackMaxAge != 3*time.Second {
		t.Fatalf("orcaFallbackMaxAge = %v, want 3s", orcaFallbackMaxAge)
	}
	if orcaViewReuse != 500*time.Millisecond {
		t.Fatalf("orcaViewReuse = %v, want 500ms", orcaViewReuse)
	}
	if orcaRowSlack != 2*time.Second {
		t.Fatalf("orcaRowSlack = %v, want 2s", orcaRowSlack)
	}

	fake, h, local, clk, _ := steadyReadHost(t)

	// 1. orcaViewReuse (500ms): Agents reuses at exact 500ms, refreshes at 500ms+1ns.
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	fake.Reset()
	local.resetScans()

	clk.Advance(orcaViewReuse)
	if agents, err := h.Agents(t.Context()); err != nil || len(agents) != 2 {
		t.Fatalf("Agents at 500ms = (%v, %v)", agents, err)
	}
	if fake.Count("terminal.list") != 0 || fake.Count("worktree.ps") != 0 || local.scanCalls.Load() != 0 {
		t.Fatalf("Agents at exact 500ms should reuse view: list=%d ps=%d scans=%d",
			fake.Count("terminal.list"), fake.Count("worktree.ps"), local.scanCalls.Load())
	}

	clk.Advance(time.Nanosecond)
	if agents, err := h.Agents(t.Context()); err != nil || len(agents) != 2 {
		t.Fatalf("Agents at 500ms+1ns = (%v, %v)", agents, err)
	}
	if fake.Count("terminal.list") != 1 || fake.Count("worktree.ps") != 1 || local.scanCalls.Load() != 1 {
		t.Fatalf("Agents at 500ms+1ns should refresh: list=%d ps=%d scans=%d",
			fake.Count("terminal.list"), fake.Count("worktree.ps"), local.scanCalls.Load())
	}

	// 2. Sequential Snapshot and Agent never reuse a completed h.view even within 500ms.
	fake.Reset()
	local.resetScans()
	clk.Advance(time.Millisecond)
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Agent(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}); err != nil {
		t.Fatal(err)
	}
	if fake.Count("terminal.list") != 2 || fake.Count("worktree.ps") != 2 || local.scanCalls.Load() != 2 {
		t.Fatalf("sequential Snapshot+Agent reused completed view: list=%d ps=%d scans=%d",
			fake.Count("terminal.list"), fake.Count("worktree.ps"), local.scanCalls.Load())
	}

	// 3. orcaFallbackMaxAge (3s): reused at 3s-1ns, refreshed at exact 3s.
	wtID := "repo::" + orcaCwd
	fake.SetWorktrees(orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main"))
	fake.SetAgentStatus("term_1", true, "working")
	fake.SetAgentStatus("term_2", true, "idle")
	fake.Reset()
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake.Count("terminal.agentStatus"); got != 2 {
		t.Fatalf("initial fallback count = %d, want 2", got)
	}
	fake.Reset()
	clk.Advance(orcaFallbackMaxAge - time.Nanosecond)
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake.Count("terminal.agentStatus"); got != 0 {
		t.Fatalf("fallback at 3s-1ns count = %d, want 0", got)
	}
	clk.Advance(time.Nanosecond)
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := fake.Count("terminal.agentStatus"); got != 2 {
		t.Fatalf("fallback at exact 3s count = %d, want 2", got)
	}

	// 4. orcaLayoutMaxAge (30s): reused at exact 30s, re-read at 30s+1ns.
	h.mu.Lock()
	tabsAt := h.tabsAt
	h.mu.Unlock()
	now := clk.Now()
	if rem := tabsAt.Add(orcaLayoutMaxAge).Sub(now); rem > 0 {
		clk.Advance(rem)
	}
	fake.Reset()
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	layoutReads := func() int {
		n := 0
		for _, line := range fake.Trace("terminal.list") {
			if strings.Contains(line, `"includeVisualLayouts":true`) {
				n++
			}
		}
		return n
	}
	if got := layoutReads(); got != 0 {
		t.Fatalf("layout reads at exact 30s = %d, want 0", got)
	}
	clk.Advance(time.Nanosecond)
	fake.Reset()
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := layoutReads(); got != 1 {
		t.Fatalf("layout reads at 30s+1ns = %d, want 1", got)
	}
}

func TestLookSnapshotImmutabilityAcrossConcurrentCallers(t *testing.T) {
	fake, h, local, clk, notify := steadyReadHost(t)

	// Return a shared mutable map from Processes and mutate it immediately after returning.
	backing := map[string][]Process{
		"tab1:leaf1": {NewProcess(1001, "claude", orcaCwd, clk.Now().Add(-time.Minute), "b1")},
		"tab2:leaf2": {NewProcess(1002, "codex", orcaCwd, clk.Now().Add(-time.Minute), "b2")},
	}
	local.mu.Lock()
	local.onProcesses = func(time.Duration) (map[string][]Process, error) {
		return backing, nil
	}
	local.mu.Unlock()

	ready, release := holdWithCleanup(t, fake, "terminal.list")

	const callers = 8
	errs := make(chan error, callers)
	for i := range callers {
		idx := i
		go func() {
			if idx%2 == 0 {
				snap, err := h.Snapshot(t.Context())
				if err != nil {
					errs <- err
					return
				}
				if len(snap.Spaces) != 1 || len(snap.Panes) != 2 || len(snap.Agents) != 2 {
					errs <- fmt.Errorf("caller %d unexpected layout %+v", idx, snap)
					return
				}
				if snap.Panes[0].Tokens[HandleToken] != "term_1" {
					errs <- fmt.Errorf("caller %d token = %q, want term_1", idx, snap.Panes[0].Tokens[HandleToken])
					return
				}
				// Mutate every slice and map in this caller's Layout.
				snap.Spaces[0].Label = "mutated-space"
				snap.Panes[0].Agent = "mutated-agent"
				snap.Panes[0].Tokens[HandleToken] = "mutated-handle"
				snap.Agents[0].AgentStatus = "mutated-status"
			} else {
				agents, err := h.Agents(t.Context())
				if err != nil {
					errs <- err
					return
				}
				if len(agents) != 2 || agents[0].Agent != "claude" || agents[1].Agent != "codex" {
					errs <- fmt.Errorf("caller %d unexpected agents %+v", idx, agents)
					return
				}
				agents[0].Agent = "mutated"
				agents[1].AgentStatus = "mutated"
			}
			errs <- nil
		}()
		if idx == 0 {
			waitSignal(t, "immutability leader entered", ready)
		}
	}

	f, _ := waitForFlight(t, "all 8 immutability callers joined", h, notify, func(f *orcaLookFlight, w int) bool {
		return f != nil && w == callers
	})
	release()
	waitSignal(t, "immutability flight done", f.done)
	for i := range callers {
		if err := recv(t, fmt.Sprintf("immutability caller[%d]", i), errs); err != nil {
			t.Fatal(err)
		}
	}

	// Mutate the external backing process map after the scan completed.
	backing["tab1:leaf1"][0] = NewProcess(9999, "corrupted", "/corrupted", time.Time{}, "")
	delete(backing, "tab2:leaf2")

	// Cached h.view reused by Agents within 500ms must remain completely intact.
	agents, err := h.Agents(t.Context())
	if err != nil {
		t.Fatalf("post-mutation Agents: %v", err)
	}
	want := map[string]string{
		"orca:tab1:leaf1": "claude:" + proto.StatusWorking,
		"orca:tab2:leaf2": "codex:" + proto.StatusDone,
	}
	if !maps.Equal(agentStatusMap(agents), want) {
		t.Fatalf("cached view mutated: got %v, want %v", agentStatusMap(agents), want)
	}
}

func TestLookStrictAndSupersededSemantics(t *testing.T) {
	t.Run("strict_snapshots_require_fresh_pty_complete_inventory_and_fail_closed", func(t *testing.T) {
		fake, h, local, _, _ := steadyReadHost(t)

		// 1. Strict snapshots send requireFreshPtyLiveness=true (CloseInventory) and Processes(0).
		fake.Reset()
		local.resetScans()
		if _, err := h.SnapshotForPaneStrict(t.Context(), "orca:tab1:leaf1"); err != nil {
			t.Fatalf("SnapshotForPaneStrict: %v", err)
		}
		if _, err := h.SnapshotStrictAll(t.Context()); err != nil {
			t.Fatalf("SnapshotStrictAll: %v", err)
		}
		tr := fake.Trace("terminal.list")
		if len(tr) != 2 || !strings.Contains(tr[0], `"requireFreshPtyLiveness":true`) || !strings.Contains(tr[1], `"requireFreshPtyLiveness":true`) {
			t.Fatalf("strict snapshots did not send requireFreshPtyLiveness=true: %v", tr)
		}
		if got := local.zeroMaxAge.Load(); got != 2 {
			t.Fatalf("strict snapshots Processes(0) count = %d, want 2", got)
		}

		// 2. InventoryIncomplete (truncated field omitted) fails closed on strict snapshots.
		var incompleteMode atomic.Bool
		incompleteMode.Store(true)
		fake.Handle("terminal.list", func(p orcarttest.Params) any {
			if incompleteMode.Load() {
				return orcarttest.Params{
					"terminals": []any{
						orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					},
					"topologyRevisions": orcarttest.Params{},
					"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
					"totalCount":        1,
					// Intentionally omit "truncated" -> InventoryIncomplete == true.
				}
			}
			return orcarttest.Params{
				"terminals": []any{
					orcarttest.Terminal("term_1", "tab1", "leaf1", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "claude-1", "claude"),
					orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/main", "codex-2", "codex"),
				},
				"topologyRevisions": orcarttest.Params{},
				"hostScope":         orcarttest.Params{"hostIds": []string{"local"}},
				"totalCount":        2,
				"truncated":         false,
			}
		})
		if _, err := h.SnapshotForPaneStrict(t.Context(), "orca:tab1:leaf1"); !errors.Is(err, orcart.ErrPartial) {
			t.Fatalf("SnapshotForPaneStrict with InventoryIncomplete = %v, want ErrPartial", err)
		}
		if _, err := h.SnapshotStrictAll(t.Context()); !errors.Is(err, orcart.ErrPartial) {
			t.Fatalf("SnapshotStrictAll with InventoryIncomplete = %v, want ErrPartial", err)
		}
		incompleteMode.Store(false)

		// 3. worktree.ps error fails closed on strict snapshots while ordinary Snapshot still degrades gracefully.
		var failTrees atomic.Bool
		failTrees.Store(true)
		fake.Handle("worktree.ps", func(p orcarttest.Params) any {
			if failTrees.Load() {
				return orcarttest.Fail{Code: "runtime_busy"}
			}
			return orcarttest.Params{
				"worktrees": []any{
					orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/main"),
				},
				"snapshotId": "snap-ok",
				"totalCount": 1,
				"truncated":  false,
			}
		})
		if _, err := h.SnapshotForPaneStrict(t.Context(), "orca:tab1:leaf1"); err == nil {
			t.Fatal("SnapshotForPaneStrict must fail closed when worktree.ps fails")
		}
		if _, err := h.SnapshotStrictAll(t.Context()); err == nil {
			t.Fatal("SnapshotStrictAll must fail closed when worktree.ps fails")
		}
		if _, err := h.Snapshot(t.Context()); err != nil {
			t.Fatalf("ordinary Snapshot must still degrade gracefully on worktree.ps error: %v", err)
		}
		failTrees.Store(false)

		// 4. Process scan error fails closed on strict snapshots while ordinary Snapshot still degrades gracefully.
		var failScan atomic.Bool
		failScan.Store(true)
		local.mu.Lock()
		local.onProcesses = func(time.Duration) (map[string][]Process, error) {
			if failScan.Load() {
				return nil, errors.New("proc scan unavailable")
			}
			local.mu.Lock()
			tbl := local.procs
			local.mu.Unlock()
			return tbl, nil
		}
		local.mu.Unlock()
		if _, err := h.SnapshotForPaneStrict(t.Context(), "orca:tab1:leaf1"); err == nil {
			t.Fatal("SnapshotForPaneStrict must fail closed when Processes(0) fails")
		}
		if _, err := h.SnapshotStrictAll(t.Context()); err == nil {
			t.Fatal("SnapshotStrictAll must fail closed when Processes(0) fails")
		}
		if _, err := h.Snapshot(t.Context()); err != nil {
			t.Fatalf("ordinary Snapshot must still degrade gracefully on Processes error: %v", err)
		}
	})

	t.Run("superseded_inflight_snapshot_rereads_and_never_resurrects_closed_pane", func(t *testing.T) {
		fake, h, local, clk, notify := steadyReadHost(t)
		wtID := "repo::" + orcaCwd

		// Hold an older Snapshot (and a joiner Snapshot) in worktree.ps AFTER terminal.list saw tab1:leaf1 open.
		oldReady, oldRelease := holdWithCleanup(t, fake, "worktree.ps")
		snap1Ch := make(chan *host.Layout, 1)
		err1Ch := make(chan error, 1)
		snap2Ch := make(chan *host.Layout, 1)
		err2Ch := make(chan error, 1)
		go func() {
			s, err := h.Snapshot(t.Context())
			snap1Ch <- s
			err1Ch <- err
		}()
		waitSignal(t, "old Snapshot 1 held in worktree.ps", oldReady)
		go func() {
			s, err := h.Snapshot(t.Context())
			snap2Ch <- s
			err2Ch <- err
		}()
		oldFlight, _ := waitForFlight(t, "2 waiters on old Snapshot", h, notify, func(f *orcaLookFlight, w int) bool {
			return f != nil && w == 2
		})

		// User closes tab1:leaf1 directly in Orca desktop.
		fake.SetTerminals(
			orcarttest.Terminal("term_2", "tab2", "leaf2", wtID, orcaCwd, "refs/heads/main", "codex-2", "codex"),
		)
		fake.SetWorktrees(orcarttest.Worktree(
			wtID, orcaCwd, "refs/heads/main",
			freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
		))
		local.setProcs(map[string][]Process{
			"tab2:leaf2": {NewProcess(1002, "codex", orcaCwd, clk.Now().Add(-time.Minute), "b2")},
		})

		// Strict read runs, advances lookEpoch, supersedes oldFlight, and confirms tab1:leaf1 is gone.
		strictSnap, err := h.SnapshotForPaneStrict(t.Context(), "orca:tab1:leaf1")
		if err != nil {
			t.Fatalf("SnapshotForPaneStrict: %v", err)
		}
		if len(strictSnap.Panes) != 1 || strictSnap.Panes[0].PaneID != "orca:tab2:leaf2" {
			t.Fatalf("strictSnap panes = %+v, want only orca:tab2:leaf2", strictSnap.Panes)
		}

		// Both ordinary Snapshots that had joined oldFlight MUST automatically re-read the new epoch
		// and NEVER return the superseded 2-pane layout that would resurrect tab1:leaf1.
		oldRelease()
		waitSignal(t, "superseded flight unwound", oldFlight.done)
		if err := recv(t, "Snapshot 1 err", err1Ch); err != nil {
			t.Fatalf("Snapshot 1 err: %v", err)
		}
		if err := recv(t, "Snapshot 2 err", err2Ch); err != nil {
			t.Fatalf("Snapshot 2 err: %v", err)
		}
		s1 := recv(t, "Snapshot 1 result", snap1Ch)
		s2 := recv(t, "Snapshot 2 result", snap2Ch)
		if len(s1.Panes) != 1 || s1.Panes[0].PaneID != "orca:tab2:leaf2" {
			t.Fatalf("Snapshot 1 resurrected stale closed pane: %+v", s1.Panes)
		}
		if len(s2.Panes) != 1 || s2.Panes[0].PaneID != "orca:tab2:leaf2" {
			t.Fatalf("Snapshot 2 resurrected stale closed pane: %+v", s2.Panes)
		}

		// Follow-up Agent and Agents both confirm only tab2:leaf2 remains.
		if _, err := h.Agent(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}); !errors.Is(err, ErrNoTerminal) {
			t.Fatalf("Agent(tab1:leaf1) = %v, want ErrNoTerminal", err)
		}
		agents, err := h.Agents(t.Context())
		if err != nil || len(agents) != 1 || agents[0].PaneID != "orca:tab2:leaf2" {
			t.Fatalf("Agents after close = (%+v, %v), want only orca:tab2:leaf2", agents, err)
		}
	})
}

func TestLookWriteInvalidationAndLiveChecks(t *testing.T) {
	t.Run("pre_send_checks_bypass_look_and_enforce_live_front", func(t *testing.T) {
		fake, h, local, _, _ := steadyReadHost(t)
		pane := host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}

		// Start a background look and hold it in worktree.ps.
		ready, release := holdWithCleanup(t, fake, "worktree.ps")
		bgDone := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(t.Context())
			bgDone <- err
		}()
		waitSignal(t, "background Snapshot held in worktree.ps", ready)

		// 1. Permission dialog open: Prompt must refuse with ErrDialogOpen and write nothing.
		fake.SetAgentStatus("term_1", true, "permission")
		err := h.Prompt(t.Context(), pane, "hello")
		if !errors.Is(err, host.ErrDialogOpen) || !errors.Is(err, host.ErrNotDelivered) {
			t.Fatalf("Prompt under permission dialog = %v, want ErrDialogOpen+ErrNotDelivered", err)
		}
		if len(fake.Writes()) != 0 {
			t.Fatalf("Prompt wrote under permission dialog: %+v", fake.Writes())
		}

		// 2. Agent exited (no foreground process): Prompt must refuse and write nothing, even with fresh view/look.
		fake.SetAgentStatus("term_1", true, "idle")
		local.setProcs(nil)
		err = h.Prompt(t.Context(), pane, "hello")
		if !errors.Is(err, host.ErrNotDelivered) {
			t.Fatalf("Prompt without foreground agent = %v, want ErrNotDelivered", err)
		}
		if len(fake.Writes()) != 0 {
			t.Fatalf("Prompt wrote without foreground agent: %+v", fake.Writes())
		}

		// 3. Foreground agent present: Prompt performs live Processes(0) + agentStatus before paste and before submit.
		local.setProcs(map[string][]Process{
			"tab1:leaf1": {NewProcess(1001, "claude", orcaCwd, time.Now().Add(-time.Minute), "b1")},
		})
		local.resetScans()
		if err := h.Prompt(t.Context(), pane, "ship it"); err != nil {
			t.Fatalf("Prompt with live agent failed: %v", err)
		}
		if got := local.zeroMaxAge.Load(); got != 2 {
			t.Fatalf("Prompt fresh Processes(0) scans = %d, want 2 (pre-paste + pre-submit)", got)
		}
		writes := fake.Writes()
		if len(writes) != 2 || !strings.Contains(writes[0].Text, "ship it") || writes[1].Text != "\r" {
			t.Fatalf("unexpected Prompt writes: %+v", writes)
		}

		release()
		if err := recv(t, "background Snapshot completion", bgDone); err != nil {
			t.Fatalf("background Snapshot failed: %v", err)
		}
	})

	t.Run("split_invalidates_inflight_look_and_post_split_readers_coalesce", func(t *testing.T) {
		fake, h, local, _, notify := steadyReadHost(t)

		// Hold an older Snapshot AFTER it already received terminal.list with 2 panes.
		oldReady, oldRelease := holdWithCleanup(t, fake, "worktree.ps")
		oldSnapCh := make(chan *host.Layout, 1)
		oldErrCh := make(chan error, 1)
		go func() {
			s, err := h.Snapshot(t.Context())
			oldSnapCh <- s
			oldErrCh <- err
		}()
		waitSignal(t, "old Snapshot held in worktree.ps", oldReady)
		oldFlight, _ := activeLookFlight(h)

		// Split tab1:leaf1 while the old Snapshot is still blocked.
		created, err := h.Split(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "right", orcaCwd)
		if err != nil {
			t.Fatalf("Split: %v", err)
		}
		waitSignal(t, "superseded pre-split flight cancelled and done", oldFlight.done)
		// Pre-split caller automatically re-reads and sees the new 3-pane layout.
		if err := recv(t, "re-read Snapshot err", oldErrCh); err != nil {
			t.Fatalf("re-read Snapshot err: %v", err)
		}
		wantCreated := created.String()
		if s := recv(t, "re-read Snapshot", oldSnapCh); len(s.Panes) != 3 || !slices.ContainsFunc(s.Panes, func(p host.Agent) bool { return p.PaneID == wantCreated }) {
			t.Fatalf("re-read Snapshot panes = %+v, want 3 including %s", s.Panes, wantCreated)
		}
		oldRelease()

		// Two post-split concurrent Snapshots coalesce with each other on the new epoch.
		fake.Reset()
		local.resetScans()
		postReady, postRelease := holdWithCleanup(t, fake, "terminal.list")
		postSnaps := make(chan *host.Layout, 2)
		postErrs := make(chan error, 2)
		for i := range 2 {
			go func() {
				s, err := h.Snapshot(t.Context())
				postSnaps <- s
				postErrs <- err
			}()
			if i == 0 {
				waitSignal(t, "post-split Snapshot leader entered", postReady)
			}
		}
		postFlight, _ := waitForFlight(t, "2 post-split Snapshots coalesced", h, notify, func(f *orcaLookFlight, w int) bool {
			return f != nil && f != oldFlight && w == 2
		})
		postRelease()
		waitSignal(t, "post-split flight done", postFlight.done)

		for i := range 2 {
			if err := recv(t, fmt.Sprintf("post-split Snapshot[%d] err", i), postErrs); err != nil {
				t.Fatalf("post-split Snapshot[%d] err: %v", i, err)
			}
			snap := recv(t, fmt.Sprintf("post-split Snapshot[%d]", i), postSnaps)
			if len(snap.Panes) != 3 || !slices.ContainsFunc(snap.Panes, func(p host.Agent) bool { return p.PaneID == wantCreated }) {
				t.Fatalf("post-split Snapshot[%d] panes = %+v, want 3 including %s", i, snap.Panes, wantCreated)
			}
		}
		if got := fake.Count("terminal.list"); got != 1 {
			t.Fatalf("post-split coalesced terminal.list = %d, want 1", got)
		}
		if got := fake.Count("worktree.ps"); got != 1 {
			t.Fatalf("post-split coalesced worktree.ps = %d, want 1", got)
		}
		if got := local.scanCalls.Load(); got != 1 {
			t.Fatalf("post-split coalesced process scans = %d, want 1", got)
		}
	})

	t.Run("write_invalidation_covers_all_orca_writes_and_distinguishes_refusal_vs_unknown", func(t *testing.T) {
		t.Run("rename_explicit_refusal_keeps_inflight_look_while_timeout_invalidates", func(t *testing.T) {
			fake, h, _, _, _ := steadyReadHost(t)
			ready, release := holdWithCleanup(t, fake, "worktree.ps")
			bgErr := make(chan error, 1)
			go func() {
				_, err := h.Snapshot(t.Context())
				bgErr <- err
			}()
			waitSignal(t, "Snapshot held before rename refusal", ready)
			oldFlight, _ := activeLookFlight(h)
			h.mu.Lock()
			beforeEpoch := h.lookEpoch
			h.mu.Unlock()

			// Definite pre-execution refusal (orcart.Refused) on RenameSlot / NameAgent must NOT detach the active flight.
			// Use the existing title because orcarttest.Fake applies answerLocked before invoking Handle.
			fake.Handle("terminal.rename", func(p orcarttest.Params) any {
				return orcarttest.Fail{Code: "invalid_argument"}
			})
			if err := h.RenameSlot(t.Context(), "tab1", "claude-1"); err == nil {
				t.Fatal("expected RenameSlot explicit refusal")
			}
			if err := h.NameAgent(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "claude-1"); err == nil {
				t.Fatal("expected NameAgent explicit refusal")
			}
			h.mu.Lock()
			if h.lookEpoch != beforeEpoch || h.lookFlight != oldFlight {
				h.mu.Unlock()
				t.Fatalf("explicit rename refusal unexpectedly invalidated active look (epoch %d->%d, sameFlight=%v)",
					beforeEpoch, h.lookEpoch, h.lookFlight == oldFlight)
			}
			h.mu.Unlock()

			// Unknown outcome (runtime_timeout) MUST invalidate so the next read refreshes.
			fake.Handle("terminal.rename", func(p orcarttest.Params) any {
				return orcarttest.Fail{Code: "runtime_timeout"}
			})
			if err := h.NameAgent(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "maybe-renamed"); err == nil {
				t.Fatal("expected NameAgent timeout error")
			}
			h.mu.Lock()
			afterEpoch := h.lookEpoch
			afterFlight := h.lookFlight
			h.mu.Unlock()
			if afterEpoch <= beforeEpoch || afterFlight == oldFlight {
				t.Fatalf("unknown-outcome rename did not invalidate look (epoch %d->%d)", beforeEpoch, afterEpoch)
			}
			release()
			waitSignal(t, "superseded flight done", oldFlight.done)
			if err := recv(t, "background Snapshot completion", bgErr); err != nil {
				t.Fatalf("background Snapshot err = %v", err)
			}
		})

		t.Run("composer_create_delete_worktree_and_repoadd_invalidate_before_followup", func(t *testing.T) {
			fake, h, _, _, _ := steadyReadHost(t)
			wtDir := mkdir(t, filepath.Join(t.TempDir(), "repo"))
			wtID := "repo::" + wtDir
			w := Worktree{
				WorktreeID:    wtID,
				RepoID:        "repo",
				Path:          wtDir,
				Branch:        "refs/heads/main",
				HostID:        "local",
				InstanceID:    "inst-1",
				WorkspaceKind: "git",
			}

			// 1. Composer.Create invalidates BEFORE refresh() and on unknown outcomes (not explicit refusals).
			fake.SetWorktrees(orcarttest.Params{
				"worktreeId":    wtID,
				"repoId":        "repo",
				"path":          wtDir,
				"branch":        "refs/heads/main",
				"hostId":        "local",
				"workspaceKind": "git",
			})
			fake.Handle("repo.show", func(p orcarttest.Params) any {
				return orcarttest.Params{
					"repo": orcarttest.Params{
						"displayName":     "repo",
						"worktreeBaseRef": "main",
					},
				}
			})
			fake.Handle("repo.sparsePresets", func(p orcarttest.Params) any {
				return orcarttest.Params{"presets": []any{}}
			})
			fake.SetStatus(orcarttest.Params{"capabilities": []string{
				"worktree.open-existing-branch.v2-request.v1",
			}})
			var epochAtRefresh uint64
			composer := Composer(func(ctx context.Context, kind, id string) (*Host, Worktree, []Worktree, func(), error) {
				selected, trees, err := h.ComposerWorkspace(ctx, id)
				return h, selected, trees, func() {
					h.mu.Lock()
					epochAtRefresh = h.lookEpoch
					h.mu.Unlock()
				}, err
			})
			raw, _ := json.Marshal(map[string]any{"parent_workspace_id": wtID, "name": "feat"})
			h.mu.Lock()
			beforeCreateEpoch := h.lookEpoch
			h.mu.Unlock()
			fake.Handle("worktree.create", func(p orcarttest.Params) any {
				return orcarttest.Params{
					"worktree": orcarttest.Params{
						"id":     wtID + "-new",
						"path":   wtDir + "-new",
						"branch": "refs/heads/feat",
					},
				}
			})
			if _, err := composer.Create(t.Context(), "orca", wtID, raw, 128); err != nil {
				t.Fatalf("Composer.Create: %v", err)
			}
			if epochAtRefresh <= beforeCreateEpoch {
				t.Fatalf("Composer.Create did not invalidate look before refresh (%d -> %d)", beforeCreateEpoch, epochAtRefresh)
			}
			h.mu.Lock()
			beforeTimeoutCreate := h.lookEpoch
			h.mu.Unlock()
			fake.Handle("worktree.create", func(p orcarttest.Params) any {
				return orcarttest.Fail{Code: "runtime_timeout"}
			})
			if _, err := composer.Create(t.Context(), "orca", wtID, raw, 128); err == nil {
				t.Fatal("expected Composer.Create timeout error")
			}
			h.mu.Lock()
			afterTimeoutCreate := h.lookEpoch
			h.mu.Unlock()
			if afterTimeoutCreate <= beforeTimeoutCreate {
				t.Fatalf("Composer.Create unknown outcome did not invalidate look (%d -> %d)", beforeTimeoutCreate, afterTimeoutCreate)
			}

			// 2. Host.DeleteWorkspace: definite pre-execution refusal keeps epoch; ambiguous and confirmed outcomes invalidate.
			h.mu.Lock()
			epBeforeDel := h.lookEpoch
			h.mu.Unlock()
			fake.Handle("worktree.rm", func(p orcarttest.Params) any {
				return orcarttest.Fail{Code: "invalid_argument"}
			})
			if _, err := h.DeleteWorkspace(t.Context(), w, false, false, false, nil); err == nil {
				t.Fatal("expected DeleteWorkspace explicit refusal")
			}
			h.mu.Lock()
			if h.lookEpoch != epBeforeDel {
				h.mu.Unlock()
				t.Fatalf("DeleteWorkspace explicit refusal unexpectedly bumped epoch (%d -> %d)", epBeforeDel, h.lookEpoch)
			}
			h.mu.Unlock()

			fake.Handle("worktree.rm", func(p orcarttest.Params) any {
				return orcarttest.Fail{Code: "runtime_error"}
			})
			if _, err := h.DeleteWorkspace(t.Context(), w, false, false, false, nil); err == nil {
				t.Fatal("expected DeleteWorkspace runtime_error")
			}
			h.mu.Lock()
			epAfterRuntimeErr := h.lookEpoch
			h.mu.Unlock()
			if epAfterRuntimeErr <= epBeforeDel {
				t.Fatalf("DeleteWorkspace runtime_error did not invalidate epoch (%d -> %d)", epBeforeDel, epAfterRuntimeErr)
			}

			fake.Handle("worktree.rm", func(p orcarttest.Params) any {
				return orcarttest.Fail{Code: "runtime_timeout"}
			})
			rem, err := h.DeleteWorkspace(t.Context(), w, false, false, false, nil)
			if err != nil || !rem.Unknown {
				t.Fatalf("DeleteWorkspace timeout = (%+v, %v), want Unknown=true", rem, err)
			}
			h.mu.Lock()
			epAfterTimeout := h.lookEpoch
			h.mu.Unlock()
			if epAfterTimeout <= epAfterRuntimeErr {
				t.Fatalf("DeleteWorkspace unknown outcome did not invalidate epoch (%d -> %d)", epAfterRuntimeErr, epAfterTimeout)
			}

			fake.Handle("worktree.rm", func(p orcarttest.Params) any {
				return orcarttest.Params{"removed": true}
			})
			if _, err := h.DeleteWorkspace(t.Context(), w, false, false, false, nil); err != nil {
				t.Fatalf("DeleteWorkspace confirmed: %v", err)
			}
			h.mu.Lock()
			epAfterConfirmed := h.lookEpoch
			h.mu.Unlock()
			if epAfterConfirmed <= epAfterTimeout {
				t.Fatalf("DeleteWorkspace confirmed did not invalidate epoch (%d -> %d)", epAfterTimeout, epAfterConfirmed)
			}

			// 3. CreateWorktree invalidates immediately after Orca creates even when post-create branch check fails.
			fake.SetWorktrees(orcarttest.Params{
				"worktreeId":    wtID,
				"repoId":        "repo",
				"path":          wtDir,
				"branch":        "refs/heads/main",
				"hostId":        "local",
				"workspaceKind": "git",
			})
			fake.Handle("worktree.create", func(p orcarttest.Params) any {
				return orcarttest.Params{
					"worktree": orcarttest.Params{
						"worktreeId": "repo::" + wtDir + "-other",
						"path":       wtDir + "-other",
						"branch":     "refs/heads/unexpected-2",
					},
				}
			})
			h.mu.Lock()
			epBeforeWT := h.lookEpoch
			h.mu.Unlock()
			if _, err := h.CreateWorktree(t.Context(), wtID, "wanted-branch", filepath.Join(t.TempDir(), "new-wt")); err == nil {
				t.Fatal("expected orca_branch_changed error")
			}
			h.mu.Lock()
			epAfterWT := h.lookEpoch
			h.mu.Unlock()
			if epAfterWT <= epBeforeWT {
				t.Fatalf("CreateWorktree did not invalidate immediately after worktree.create (%d -> %d)", epBeforeWT, epAfterWT)
			}

			// 4. AgentWorktreeSource invalidates immediately after repo.add before find().
			repoDir := filepath.FromSlash("/opt/persona-orca-repoadd-test")
			fake.SetWorktrees()
			var repoAddCalls atomic.Int32
			fake.Handle("repo.add", func(p orcarttest.Params) any {
				repoAddCalls.Add(1)
				return orcarttest.Params{"ok": true}
			})
			h.mu.Lock()
			epBeforeRepoAdd := h.lookEpoch
			h.mu.Unlock()
			if _, err := h.AgentWorktreeSource(t.Context(), repoDir, false); err != nil {
				t.Fatalf("AgentWorktreeSource: %v", err)
			}
			h.mu.Lock()
			epAfterRepoAdd := h.lookEpoch
			h.mu.Unlock()
			if repoAddCalls.Load() != 1 || epAfterRepoAdd <= epBeforeRepoAdd {
				t.Fatalf("AgentWorktreeSource RepoAdd calls=%d epoch %d->%d, want 1 and incremented",
					repoAddCalls.Load(), epBeforeRepoAdd, epAfterRepoAdd)
			}
		})

		cases := []struct {
			name string
			op   func(t *testing.T, fake *orcarttest.Fake, h *Host) error
		}{
			{
				name: "Close",
				op: func(t *testing.T, _ *orcarttest.Fake, h *Host) error {
					return h.Close(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab2:leaf2"}, "", "")
				},
			},
			{
				name: "CloseSlot",
				op: func(t *testing.T, _ *orcarttest.Fake, h *Host) error {
					return h.CloseSlot(t.Context(), "tab2")
				},
			},
			{
				name: "RenameSlot",
				op: func(t *testing.T, _ *orcarttest.Fake, h *Host) error {
					return h.RenameSlot(t.Context(), "tab1", "renamed-tab")
				},
			},
			{
				name: "NameAgent",
				op: func(t *testing.T, _ *orcarttest.Fake, h *Host) error {
					return h.NameAgent(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "renamed-agent")
				},
			},
			{
				name: "RenameSpace",
				op: func(t *testing.T, _ *orcarttest.Fake, h *Host) error {
					return h.RenameSpace(t.Context(), "repo::"+orcaCwd, "renamed-space")
				},
			},
			{
				name: "AdoptPane",
				op: func(t *testing.T, _ *orcarttest.Fake, h *Host) error {
					return h.AdoptPane(t.Context(), host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, orcaCwd)
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake, h, _, _, _ := steadyReadHost(t)
				ready, release := holdWithCleanup(t, fake, "worktree.ps")
				bgErr := make(chan error, 1)
				go func() {
					_, err := h.Snapshot(t.Context())
					bgErr <- err
				}()
				waitSignal(t, tc.name+" old Snapshot held", ready)
				oldFlight, _ := activeLookFlight(h)
				h.mu.Lock()
				beforeEpoch := h.lookEpoch
				h.mu.Unlock()

				if err := tc.op(t, fake, h); err != nil {
					t.Fatalf("%s failed: %v", tc.name, err)
				}
				h.mu.Lock()
				afterEpoch := h.lookEpoch
				curFlight := h.lookFlight
				curView := h.view
				h.mu.Unlock()
				if afterEpoch <= beforeEpoch {
					t.Fatalf("%s did not advance lookEpoch (%d -> %d)", tc.name, beforeEpoch, afterEpoch)
				}
				if curFlight == oldFlight {
					t.Fatalf("%s left pre-write lookFlight attached", tc.name)
				}
				if curView != nil && curFlight == nil {
					// If re-read already completed, view belongs to afterEpoch; otherwise view was cleared.
					t.Fatalf("%s unexpectedly kept stale pre-write view", tc.name)
				}

				release()
				if oldFlight != nil {
					waitSignal(t, tc.name+" old flight done", oldFlight.done)
				}
				if err := recv(t, tc.name+" old Snapshot completion", bgErr); err != nil {
					t.Fatalf("%s old Snapshot err = %v", tc.name, err)
				}
			})
		}
	})

	t.Run("post_launch_identity_sees_new_terminal_across_platforms", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			goos    string
			wantCmd func(local *syncTestLocal, dir string) string
		}{
			{
				name: "unix",
				goos: "linux",
				wantCmd: func(local *syncTestLocal, dir string) string {
					return "cd -- " + local.Quote(dir) + " && claude\r"
				},
			},
			{
				name: "windows",
				goos: "windows",
				wantCmd: func(local *syncTestLocal, dir string) string {
					return local.DirectoryCommand(dir, "claude") + "\r"
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake, h, local, _, _ := steadyReadHost(t)
				h.goos = tc.goos
				projDir := mkdir(t, t.TempDir())
				wtID := "repo::" + projDir
				fake.SetWorktrees(orcarttest.Worktree(wtID, projDir, "refs/heads/main"))
				fake.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", wtID, projDir, "refs/heads/main", "old", "claude"))
				if _, err := h.Snapshot(t.Context()); err != nil {
					t.Fatal(err)
				}
				fake.Reset()

				// Hold an older Snapshot after it has ALREADY received terminal.list without the new terminal.
				ready, release := holdWithCleanup(t, fake, "worktree.ps")
				oldSnapCh := make(chan *host.Layout, 1)
				oldErrCh := make(chan error, 1)
				go func() {
					s, err := h.Snapshot(t.Context())
					oldSnapCh <- s
					oldErrCh <- err
				}()
				waitSignal(t, tc.name+" old Snapshot held in worktree.ps", ready)
				oldFlight, _ := activeLookFlight(h)

				// Create a new terminal while the older Snapshot is still in flight.
				created, err := h.CreateSpace(t.Context(), projDir, "fresh-tab")
				if err != nil {
					t.Fatalf("CreateSpace(%s): %v", tc.goos, err)
				}
				if err := h.Run(t.Context(), created.Pane, "claude"); err != nil {
					t.Fatalf("Run(%s) on newly created terminal: %v", tc.goos, err)
				}
				wantWrite := tc.wantCmd(local, projDir)
				if writes := fake.Writes(); len(writes) != 1 || writes[0].Text != wantWrite {
					t.Fatalf("Run(%s) writes = %+v, want %q", tc.goos, writes, wantWrite)
				}

				// Register the launched claude process and verify post-launch Agent check sees it immediately.
				local.setProcs(map[string][]Process{
					"tab1:leaf1":    {NewProcess(1001, "claude", projDir, time.Now().Add(-time.Minute), "b1")},
					created.Pane.ID: {NewProcess(2002, "claude", projDir, time.Now(), "b2")},
				})
				a, err := h.Agent(t.Context(), created.Pane)
				if err != nil {
					t.Fatalf("post-launch Agent(%s) failed while older look was in flight: %v", created.Pane.ID, err)
				}
				if a.Agent != "claude" {
					t.Fatalf("post-launch Agent = %+v, want claude", a)
				}

				// Pre-creation Snapshot was superseded and re-read, so it sees the new terminal and never clobbers h.view.
				release()
				waitSignal(t, tc.name+" old flight done", oldFlight.done)
				if err := recv(t, tc.name+" re-read Snapshot err", oldErrCh); err != nil {
					t.Fatalf("re-read Snapshot err: %v", err)
				}
				if gotSnap := recv(t, tc.name+" re-read Snapshot", oldSnapCh); len(gotSnap.Panes) != 2 {
					t.Fatalf("re-read Snapshot panes = %d, want 2", len(gotSnap.Panes))
				}

				agents, err := h.Agents(t.Context())
				if err != nil {
					t.Fatalf("Agents after pre-creation Snapshot unwound: %v", err)
				}
				paneIDs := make([]string, 0, len(agents))
				for _, ag := range agents {
					paneIDs = append(paneIDs, ag.PaneID)
				}
				if !slices.Contains(paneIDs, created.Pane.String()) {
					t.Fatalf("pre-creation Snapshot clobbered h.view: got %v, want %s included", paneIDs, created.Pane.String())
				}
			})
		}
	})
}

func TestPinStartDialogBypassesInFlightSnapshot(t *testing.T) {
	fake := orcarttest.New(t)
	clk := newFakeClock()
	local := &syncTestLocal{}
	local.enableProcessCache(clk.Now)
	h := New(&orcart.Client{MetaPath: fake.MetaPath}, local)
	h.clock = clk.Now
	projDir := filepath.Join(t.TempDir(), "proj")
	wtID := "repo::" + projDir
	fake.SetWorktrees(orcarttest.Worktree(wtID, projDir, "refs/heads/main"))

	created, err := h.CreateSlot(t.Context(), wtID, projDir, "agent")
	if err != nil {
		t.Fatalf("CreateSlot: %v", err)
	}
	key := created.Pane.ID
	local.setProcs(map[string][]Process{
		key: {NewProcess(4040, "codex", projDir, clk.Now(), "b-start")},
	})

	// Hold a shared Snapshot in flight while PinStartDialog verifies the live terminal and fresh process table.
	ready, release := holdWithCleanup(t, fake, "worktree.ps")
	snapErrCh := make(chan error, 1)
	go func() {
		_, err := h.Snapshot(t.Context())
		snapErrCh <- err
	}()
	waitSignal(t, "Snapshot held in worktree.ps", ready)
	local.resetScans()

	box, pid, err := h.PinStartDialog(t.Context(), created.Pane, "codex", "")
	if err != nil {
		t.Fatalf("PinStartDialog while Snapshot in flight: %v", err)
	}
	if pid != 4040 || local.zeroMaxAge.Load() != 1 {
		t.Fatalf("PinStartDialog pid=%d zeroMaxAge=%d, want 4040 and 1", pid, local.zeroMaxAge.Load())
	}
	if err := box.Type(t.Context(), "\x1b"); err != nil {
		t.Fatalf("box.Type: %v", err)
	}

	release()
	if err := recv(t, "in-flight Snapshot err", snapErrCh); err != nil {
		t.Fatalf("in-flight Snapshot err: %v", err)
	}
}

func TestFreshTerminalListingSupersedesInFlightSnapshot(t *testing.T) {
	fake := orcarttest.New(t)
	clk := newFakeClock()
	local := &syncTestLocal{}
	local.enableProcessCache(clk.Now)
	h := New(&orcart.Client{MetaPath: fake.MetaPath}, local)
	h.clock = clk.Now
	projDir := filepath.Join(t.TempDir(), "proj")
	wtID := "repo::" + projDir
	fake.SetWorktrees(orcarttest.Worktree(wtID, projDir, "refs/heads/main"))

	created, err := h.CreateSlot(t.Context(), wtID, projDir, "agent")
	if err != nil {
		t.Fatalf("CreateSlot: %v", err)
	}
	key := created.Pane.ID
	local.setProcs(map[string][]Process{
		key: {NewProcess(4041, "codex", projDir, clk.Now(), "b-start-2")},
	})
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatalf("warmup Snapshot: %v", err)
	}
	clk.Advance(orcaViewReuse + time.Millisecond)

	// Hold Snapshot #1 in worktree.ps AFTER it already read a terminal.list containing the created pane.
	ready, release := holdWithCleanup(t, fake, "worktree.ps")
	type snapRes struct {
		layout *host.Layout
		err    error
	}
	snap1Ch := make(chan snapRes, 1)
	go func() {
		l, err := h.Snapshot(t.Context())
		snap1Ch <- snapRes{layout: l, err: err}
	}()
	waitSignal(t, "Snapshot #1 held in worktree.ps", ready)
	oldFlight, _ := activeLookFlight(h)
	if oldFlight == nil {
		t.Fatal("expected active shared lookFlight for Snapshot #1")
	}

	// The terminal closes; PinStartDialog performs a fresh terminal.list that observes the pane is gone.
	fake.SetTerminals()
	fake.SetWorktrees()
	local.setProcs(nil)
	if _, _, err := h.PinStartDialog(t.Context(), created.Pane, "codex", ""); !errors.Is(err, ErrNoTerminal) {
		t.Fatalf("PinStartDialog after close = %v, want ErrNoTerminal", err)
	}
	listsAfterPin := fake.Count("terminal.list")

	// A late Snapshot #2 must NOT join the stale flight; it must issue a new terminal.list and see 0 panes immediately.
	snap2Ch := make(chan snapRes, 1)
	go func() {
		l, err := h.Snapshot(t.Context())
		snap2Ch <- snapRes{layout: l, err: err}
	}()
	res2 := recv(t, "late Snapshot #2 without waiting for stale flight", snap2Ch)
	if res2.err != nil {
		t.Fatalf("late Snapshot #2 err: %v", res2.err)
	}
	if fake.Count("terminal.list") <= listsAfterPin {
		t.Fatalf("expected late Snapshot #2 to issue a fresh terminal.list: before=%d after=%d", listsAfterPin, fake.Count("terminal.list"))
	}
	if len(res2.layout.Panes) != 0 {
		t.Fatalf("late Snapshot #2 saw stale closed pane(s): %+v", res2.layout.Panes)
	}

	// Release the stale flight: Snapshot #1 must also re-read and never return or cache the closed pane.
	release()
	waitSignal(t, "stale flight finished", oldFlight.done)
	res1 := recv(t, "Snapshot #1 after stale flight superseded", snap1Ch)
	if res1.err != nil {
		t.Fatalf("Snapshot #1 err: %v", res1.err)
	}
	if len(res1.layout.Panes) != 0 {
		t.Fatalf("Snapshot #1 returned stale closed pane(s): %+v", res1.layout.Panes)
	}
	agents, err := h.Agents(t.Context())
	if err != nil {
		t.Fatalf("Agents after stale flight unwound: %v", err)
	}
	if len(agents) != 0 {
		t.Fatalf("stale view leaked closed agent(s): %+v", agents)
	}
}

func TestOrcaAmbiguousWriteErrorInvalidatesActiveLook(t *testing.T) {
	t.Run("writeOutcomeUnknown_classification_table", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			want bool
		}{
			{name: "nil", err: nil, want: false},
			{name: "not_delivered", err: host.Mark(errors.New("blocked"), host.ErrNotDelivered), want: false},
			{name: "not_running", err: orcart.ErrNotRunning, want: false},
			{name: "incompatible", err: orcart.ErrIncompatible, want: false},
			{name: "input_refusal", err: &orcart.Refusal{Reason: "permission"}, want: false},
			{name: "refused_bad_request", err: &orcart.Error{Method: "terminal.create", Code: "bad_request"}, want: false},
			{name: "refused_unauthorized", err: &orcart.Error{Method: "terminal.create", Code: "unauthorized"}, want: false},
			{name: "refused_method_not_found", err: &orcart.Error{Method: "terminal.split", Code: "method_not_found"}, want: false},
			{name: "refused_method_not_supported", err: &orcart.Error{Method: "terminal.split", Code: "method_not_supported"}, want: false},
			{name: "refused_invalid_argument", err: &orcart.Error{Method: "terminal.rename", Code: "invalid_argument"}, want: false},
			{name: "refused_terminal_handle_stale", err: &orcart.Error{Method: "terminal.close", Code: "terminal_handle_stale"}, want: false},
			{name: "refused_terminal_not_writable", err: &orcart.Error{Method: "terminal.send", Code: "terminal_not_writable"}, want: false},
			{name: "refused_terminal_gone", err: &orcart.Error{Method: "terminal.close", Code: "terminal_gone"}, want: false},
			{name: "refused_terminal_exited", err: &orcart.Error{Method: "terminal.close", Code: "terminal_exited"}, want: false},
			{name: "refused_runtime_busy", err: &orcart.Error{Method: "worktree.rm", Code: "runtime_busy"}, want: false},
			{name: "refused_request_too_large", err: &orcart.Error{Method: "terminal.send", Code: "request_too_large"}, want: false},
			{name: "refused_agent_session_not_found", err: &orcart.Error{Method: "agentSession.send", Code: "agent_session_not_found"}, want: false},
			{name: "refused_incarnation_mismatch", err: &orcart.Error{Method: "terminal.close", Code: "incarnation_mismatch"}, want: false},
			{name: "ambiguous_runtime_error", err: &orcart.Error{Method: "terminal.create", Code: "runtime_error"}, want: true},
			{name: "ambiguous_runtime_timeout", err: &orcart.Error{Method: "terminal.create", Code: "runtime_timeout"}, want: true},
			{name: "ambiguous_agent_session_operation_unknown", err: &orcart.Error{Method: "agentSession.send", Code: "agent_session_operation_unknown"}, want: true},
			{name: "ambiguous_archive_hook_failed", err: &orcart.Error{Method: "worktree.rm", Code: "archive_hook_failed"}, want: true},
			{name: "ambiguous_generic_rpc_error", err: &orcart.Error{Method: "worktree.create", Code: "error"}, want: true},
			{name: "ambiguous_unknown_code", err: &orcart.Error{Method: "worktree.set", Code: "unexpected_failure"}, want: true},
			{name: "transport_eof", err: io.EOF, want: true},
			{name: "context_canceled", err: context.Canceled, want: true},
			{name: "context_deadline", err: context.DeadlineExceeded, want: true},
			{name: "plain_error", err: errors.New("broken pipe"), want: true},
		}
		for _, tc := range cases {
			if got := writeOutcomeUnknown(tc.err); got != tc.want {
				t.Errorf("%s: writeOutcomeUnknown(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
			}
		}
	})

	type mutationCase struct {
		name   string
		method string
		setup  func(t *testing.T, fake *orcarttest.Fake, h *Host, clk *fakeClock) (invoke func(ctx context.Context) error, extraWorktrees []orcarttest.Params)
	}

	wtID := "repo::" + orcaCwd
	mutations := []mutationCase{
		{
			name:   "create_space",
			method: "terminal.create",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					_, err := h.CreateSpace(ctx, orcaCwd, "new-pane")
					return err
				}, nil
			},
		},
		{
			name:   "split_pane",
			method: "terminal.split",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					_, err := h.Split(ctx, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "right", orcaCwd)
					return err
				}, nil
			},
		},
		{
			name:   "rename_slot",
			method: "terminal.rename",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					return h.RenameSlot(ctx, "tab1", "claude-1")
				}, nil
			},
		},
		{
			name:   "name_agent",
			method: "terminal.rename",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					return h.NameAgent(ctx, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "claude-1")
				}, nil
			},
		},
		{
			name:   "rename_space",
			method: "worktree.set",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					return h.RenameSpace(ctx, wtID, "renamed-space")
				}, nil
			},
		},
		{
			name:   "close_pane",
			method: "terminal.close",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					return h.Close(ctx, host.PaneRef{Kind: host.Orca, ID: "tab2:leaf2"}, "", "")
				}, nil
			},
		},
		{
			name:   "close_slot",
			method: "terminal.closeTab",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				return func(ctx context.Context) error {
					return h.CloseSlot(ctx, "tab2")
				}, nil
			},
		},
		{
			name:   "close_verified",
			method: "terminal.close",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				term := orcart.Terminal{
					Handle:        "term_2",
					IncarnationID: "inc-2",
					TabID:         "tab2",
					LeafID:        "leaf2",
					WorktreeID:    wtID,
				}
				return func(ctx context.Context) error {
					return h.CloseVerified(ctx, term)
				}, nil
			},
		},
		{
			name:   "create_worktree",
			method: "worktree.create",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				wtPath := filepath.Join(t.TempDir(), "wt-new")
				return func(ctx context.Context) error {
					_, err := h.CreateWorktree(ctx, wtID, "feat-ambiguous", wtPath)
					return err
				}, nil
			},
		},
		{
			name:   "remove_agent_worktree",
			method: "worktree.rm",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				fake.SetStatus(orcarttest.Params{"capabilities": []string{RemoveBranchPolicy}})
				w := &orcart.Worktree{
					WorktreeID:    wtID,
					RepoID:        "repo",
					Path:          orcaCwd,
					Branch:        "refs/heads/main",
					HostID:        "local",
					InstanceID:    "inst-1",
					WorkspaceKind: "git",
				}
				return func(ctx context.Context) error {
					_, _, err := h.RemoveAgentWorktree(ctx, w, false, false, func() {})
					return err
				}, nil
			},
		},
		{
			name:   "agent_worktree_source_repoadd",
			method: "repo.add",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				repoDir := filepath.FromSlash("/opt/persona-orca-ambiguous-repoadd")
				return func(ctx context.Context) error {
					_, err := h.AgentWorktreeSource(ctx, repoDir, false)
					return err
				}, nil
			},
		},
		{
			name:   "composer_create",
			method: "worktree.create",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, clk *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				wtDir := mkdir(t, filepath.Join(t.TempDir(), "repo"))
				compWTID := "repo::" + wtDir
				compWT := orcarttest.Params{
					"worktreeId":    compWTID,
					"repoId":        "repo",
					"path":          wtDir,
					"branch":        "refs/heads/main",
					"hostId":        "local",
					"workspaceKind": "git",
				}
				fake.SetWorktrees(
					orcarttest.Worktree(wtID, orcaCwd, "refs/heads/main",
						freshAgentRow("tab1:leaf1", "claude", "working", clk.Now()),
						freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
					),
					compWT,
				)
				fake.Handle("repo.show", func(orcarttest.Params) any {
					return orcarttest.Params{"repo": orcarttest.Params{"displayName": "repo", "worktreeBaseRef": "main"}}
				})
				fake.Handle("repo.sparsePresets", func(orcarttest.Params) any {
					return orcarttest.Params{"presets": []any{}}
				})
				fake.SetStatus(orcarttest.Params{"capabilities": []string{"worktree.open-existing-branch.v2-request.v1"}})
				composer := Composer(func(ctx context.Context, kind, id string) (*Host, Worktree, []Worktree, func(), error) {
					selected, trees, err := h.ComposerWorkspace(ctx, id)
					return h, selected, trees, func() {}, err
				})
				raw, _ := json.Marshal(map[string]any{"parent_workspace_id": compWTID, "name": "feat"})
				return func(ctx context.Context) error {
					_, err := composer.Create(ctx, "orca", compWTID, raw, 128)
					return err
				}, []orcarttest.Params{compWT}
			},
		},
		{
			name:   "delete_workspace_worktree",
			method: "worktree.rm",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				w := Worktree{
					WorktreeID:    wtID,
					RepoID:        "repo",
					Path:          orcaCwd,
					Branch:        "refs/heads/main",
					HostID:        "local",
					InstanceID:    "inst-1",
					WorkspaceKind: "git",
				}
				return func(ctx context.Context) error {
					_, err := h.DeleteWorkspace(ctx, w, false, false, false, nil)
					return err
				}, nil
			},
		},
		{
			name:   "delete_workspace_folder",
			method: "folderWorkspace.delete",
			setup: func(t *testing.T, fake *orcarttest.Fake, h *Host, _ *fakeClock) (func(context.Context) error, []orcarttest.Params) {
				w := Worktree{
					WorktreeID:    "folder:sample-id",
					Path:          orcaCwd,
					HostID:        "local",
					InstanceID:    "sample-id",
					WorkspaceKind: "folder-workspace",
				}
				return func(ctx context.Context) error {
					_, err := h.DeleteWorkspace(ctx, w, true, false, false, nil)
					return err
				}, nil
			},
		},
	}

	for _, mc := range mutations {
		t.Run(mc.name, func(t *testing.T) {
			for _, outcome := range []struct {
				name           string
				code           string
				wantInvalidate bool
			}{
				{name: "refused_keeps_inflight_look", code: "runtime_busy", wantInvalidate: false},
				{name: "runtime_error_invalidates_stale_look", code: "runtime_error", wantInvalidate: true},
			} {
				t.Run(outcome.name, func(t *testing.T) {
					fake, h, _, clk, _ := steadyReadHost(t)
					invoke, extraWorktrees := mc.setup(t, fake, h, clk)

					// Hold an active Snapshot on worktree.ps while it carries pre-write ("working") state.
					ready, release := holdWithCleanup(t, fake, "worktree.ps")
					type snapOutcome struct {
						layout *host.Layout
						err    error
					}
					snapCh := make(chan snapOutcome, 1)
					go func() {
						l, err := h.Snapshot(t.Context())
						snapCh <- snapOutcome{layout: l, err: err}
					}()
					waitSignal(t, mc.name+" Snapshot held on worktree.ps", ready)
					oldFlight, _ := activeLookFlight(h)
					if oldFlight == nil {
						t.Fatalf("%s: expected active lookFlight", mc.name)
					}
					h.mu.Lock()
					beforeEpoch := h.lookEpoch
					h.mu.Unlock()

					// Transition backend state to post-write ("done") while the old look is still held.
					nextWorktrees := append([]orcarttest.Params{orcarttest.Worktree(
						wtID, orcaCwd, "refs/heads/main",
						freshAgentRow("tab1:leaf1", "claude", "done", clk.Now()),
						freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
					)}, extraWorktrees...)
					fake.SetWorktrees(nextWorktrees...)
					fake.Handle(mc.method, func(orcarttest.Params) any {
						return orcarttest.Fail{Code: outcome.code}
					})

					beforeCalls := fake.Count(mc.method)
					if err := invoke(t.Context()); err == nil {
						t.Fatalf("%s (%s): expected error from %s", mc.name, outcome.code, mc.method)
					}
					if fake.Count(mc.method) <= beforeCalls {
						t.Fatalf("%s (%s): write RPC %s was never dispatched", mc.name, outcome.code, mc.method)
					}

					h.mu.Lock()
					afterEpoch := h.lookEpoch
					curFlight := h.lookFlight
					oldInvalidated := oldFlight.invalidated
					h.mu.Unlock()

					if outcome.wantInvalidate {
						if afterEpoch <= beforeEpoch || curFlight == oldFlight || !oldInvalidated {
							t.Fatalf("%s (%s): stale look was NOT invalidated (epoch %d->%d, sameFlight=%v, invalidated=%v)",
								mc.name, outcome.code, beforeEpoch, afterEpoch, curFlight == oldFlight, oldInvalidated)
						}
					} else {
						if afterEpoch != beforeEpoch || curFlight != oldFlight || oldInvalidated {
							t.Fatalf("%s (%s): definite refusal unexpectedly invalidated look (epoch %d->%d, sameFlight=%v, invalidated=%v)",
								mc.name, outcome.code, beforeEpoch, afterEpoch, curFlight == oldFlight, oldInvalidated)
						}
					}

					release()
					waitSignal(t, mc.name+" old flight done", oldFlight.done)
					res := recv(t, mc.name+" Snapshot result", snapCh)
					if res.err != nil {
						t.Fatalf("%s (%s): Snapshot err = %v", mc.name, outcome.code, res.err)
					}

					got := agentStatusMap(res.layout.Agents)
					if outcome.wantInvalidate {
						// Invalidated flight must have been discarded and re-read, seeing post-write "done" state.
						if got["orca:tab1:leaf1"] != "claude:"+proto.StatusDone {
							t.Fatalf("%s (%s): Snapshot returned stale pre-write state %v, want claude:done",
								mc.name, outcome.code, got)
						}
						agents, err := h.Agents(t.Context())
						if err != nil {
							t.Fatalf("%s (%s): follow-up Agents err = %v", mc.name, outcome.code, err)
						}
						if gotAgents := agentStatusMap(agents); gotAgents["orca:tab1:leaf1"] != "claude:"+proto.StatusDone {
							t.Fatalf("%s (%s): cached view committed stale pre-write state %v, want claude:done",
								mc.name, outcome.code, gotAgents)
						}
					} else {
						// Non-invalidated flight finishes normally with its held pre-write answer.
						if got["orca:tab1:leaf1"] != "claude:"+proto.StatusWorking {
							t.Fatalf("%s (%s): non-invalidated Snapshot got %v, want held claude:working",
								mc.name, outcome.code, got)
						}
					}
				})
			}
		})
	}

	t.Run("delete_workspace_retry_after_runtime_error_still_invalidates", func(t *testing.T) {
		fake, h, _, clk, _ := steadyReadHost(t)
		w := Worktree{
			WorktreeID:    wtID,
			RepoID:        "repo",
			Path:          orcaCwd,
			Branch:        "refs/heads/main",
			HostID:        "local",
			InstanceID:    "inst-1",
			WorkspaceKind: "git",
		}
		ready, release := holdWithCleanup(t, fake, "worktree.ps")
		snapCh := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(t.Context())
			snapCh <- err
		}()
		waitSignal(t, "Snapshot held before DeleteWorkspace retry", ready)
		oldFlight, _ := activeLookFlight(h)
		h.mu.Lock()
		beforeEpoch := h.lookEpoch
		h.mu.Unlock()

		var attempts atomic.Int32
		fake.Handle("worktree.rm", func(orcarttest.Params) any {
			if attempts.Add(1) == 1 {
				return orcarttest.Fail{Code: "runtime_error"}
			}
			return orcarttest.Fail{Code: "runtime_busy"}
		})
		fake.SetWorktrees(orcarttest.Worktree(
			wtID, orcaCwd, "refs/heads/main",
			freshAgentRow("tab1:leaf1", "claude", "done", clk.Now()),
			freshAgentRow("tab2:leaf2", "codex", "done", clk.Now()),
		))
		if _, err := h.DeleteWorkspace(t.Context(), w, false, false, false, func() bool { return true }); err == nil {
			t.Fatal("expected DeleteWorkspace error on retried runtime_busy")
		}
		if attempts.Load() != 2 {
			t.Fatalf("worktree.rm attempts = %d, want 2", attempts.Load())
		}
		h.mu.Lock()
		afterEpoch := h.lookEpoch
		curFlight := h.lookFlight
		h.mu.Unlock()
		if afterEpoch <= beforeEpoch || curFlight == oldFlight {
			t.Fatalf("retried DeleteWorkspace after runtime_error did not invalidate look (epoch %d->%d)", beforeEpoch, afterEpoch)
		}
		release()
		waitSignal(t, "old flight done after DeleteWorkspace retry", oldFlight.done)
		if err := recv(t, "Snapshot completion", snapCh); err != nil {
			t.Fatalf("Snapshot err = %v", err)
		}
	})
}
