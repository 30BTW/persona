package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type scriptedNodes struct {
	mu   sync.Mutex
	fn   func(ctx context.Context, machine string) (Snapshot, error)
	hits map[string]int
}

func (s *scriptedNodes) Call(ctx context.Context, machine, _ string, _ any, out any) error {
	s.mu.Lock()
	if s.hits == nil {
		s.hits = map[string]int{}
	}
	s.hits[machine]++
	fn := s.fn
	s.mu.Unlock()

	snap, err := fn(ctx, machine)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

type staticPressure struct {
	tier ext.PressureTier
}

func (p staticPressure) HostPressure(context.Context) (ext.Pressure, error) {
	return ext.Pressure{Tier: p.tier}, nil
}

func TestSyncFailureTrackingAndRecovery(t *testing.T) {
	base := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	curNow := base
	var mu sync.Mutex
	mode := map[string]string{
		"m-a": "ok",
		"m-b": "scan_perm",
	}

	makeSnap := func(at time.Time, steps int64) Snapshot {
		return Snapshot{
			Version:     1,
			GeneratedAt: at.Format(time.RFC3339),
			Today:       at.Format("2006-01-02"),
			Zone:        "UTC",
			Days:        RetentionDays,
			Rows: []AggRow{
				row(at.Format("2006-01-02"), RuntimeCodex, "model-alpha", "high", Counters{Steps: steps}),
			},
		}
	}

	nodes := &scriptedNodes{
		fn: func(_ context.Context, machine string) (Snapshot, error) {
			mu.Lock()
			m := mode[machine]
			tNow := curNow
			mu.Unlock()
			switch m {
			case "ok":
				return makeSnap(tNow, 3), nil
			case "timeout":
				return Snapshot{}, context.DeadlineExceeded
			case "scan_perm":
				return Snapshot{}, &ext.Error{Code: "unavailable", Message: "local scan failed (open): permission denied"}
			case "hostile":
				return Snapshot{}, errors.New("dial tcp example.invalid:9999: /home/secret/.codex/token.jsonl sk-secret")
			default:
				return Snapshot{}, errors.New("unexpected")
			}
		},
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curNow
	}
	a.cfg = configSpec{Machines: []string{"m-a", "m-b"}, Timezone: "UTC"}
	a.nodes = nodes
	a.lister = &fakeLister{machines: []hubMachine{
		{ID: "m-a", Name: "Box Alpha", Online: true},
		{ID: "m-b", Name: "Box Beta", Online: true},
	}}

	// Pass 1: m-a succeeds; m-b fails before ever syncing.
	if !a.syncAll(context.Background(), time.Second) {
		t.Fatalf("expected syncAll pass 1 to report changed=true from m-a")
	}

	nodesOut := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	byID := map[string]map[string]any{}
	for _, raw := range nodesOut["computers"].([]any) {
		entry := raw.(map[string]any)
		byID[entry["id"].(string)] = entry
	}
	if byID["m-a"]["status"] != "online" || byID["m-a"]["error_summary"] != nil || byID["m-a"]["sync_failures"] != nil {
		t.Fatalf("healthy m-a entry unexpected: %v", byID["m-a"])
	}
	if byID["m-a"]["last_attempt_at"] != base.Format(time.RFC3339) {
		t.Fatalf("healthy m-a last_attempt_at = %v, want %s", byID["m-a"]["last_attempt_at"], base.Format(time.RFC3339))
	}
	if byID["m-b"]["status"] != "pending" || byID["m-b"]["synced"] != false || numOf(t, byID["m-b"], "sync_failures") != 1 {
		t.Fatalf("failing unsynced m-b entry unexpected: %v", byID["m-b"])
	}
	if s, _ := byID["m-b"]["error_summary"].(string); s != "Local scan failed (open): permission denied" {
		t.Fatalf("m-b error_summary = %q, want sanitized scan failure", s)
	}

	st := a.connectorStatus(context.Background())
	if err := wire.Validate("ConnectorStatus", &st); err != nil {
		t.Fatalf("connectorStatus pass 1 wire.Validate: %v", err)
	}
	if !strings.Contains(st.Account, "1 failing sync") {
		t.Fatalf("status account missing failing sync count: %q", st.Account)
	}
	healthBySubject := map[string]wire.SyncHealth{}
	for _, sh := range st.SyncHealth {
		healthBySubject[sh.Subject.String()] = sh
	}
	shA := healthBySubject["mv_"+subjectHash("m-a")]
	if shA.State != wire.SyncStateHealthy || shA.Failures != 0 || shA.Sustained || !shA.FailureSince.IsZero() {
		t.Fatalf("healthy m-a SyncHealth unexpected: %+v", shA)
	}
	shB := healthBySubject["mv_"+subjectHash("m-b")]
	if shB.State != wire.SyncStateDegraded || shB.Code != wire.SyncReadCodeFailed || shB.Failures != 1 || shB.Sustained || !shB.LastSuccessAt.IsZero() || !shB.FailureSince.Equal(base) {
		t.Fatalf("failing unsynced m-b SyncHealth unexpected: %+v", shB)
	}

	// Passes 2, 3, 4: previously-synced m-a now times out 3 times in a row -> sustained degraded.
	// m-b returns a hostile transport error with paths/secrets -> must redact fail-closed.
	t2 := base.Add(5 * time.Minute)
	t3 := base.Add(10 * time.Minute)
	t4 := base.Add(15 * time.Minute)
	mu.Lock()
	mode["m-a"] = "timeout"
	mode["m-b"] = "hostile"
	mu.Unlock()

	for _, ts := range []time.Time{t2, t3, t4} {
		mu.Lock()
		curNow = ts
		mu.Unlock()
		if a.syncAll(context.Background(), time.Second) {
			t.Fatalf("all-failing syncAll at %v should return changed=false", ts)
		}
	}

	nodesText := callToolOK(t, a, toolNodes, `{}`)
	assertNoPathLeak(t, nodesText, "/home/secret", "example.invalid", "sk-secret", "token.jsonl")
	nodesOut = decodeJSONMap(t, nodesText)
	byID = map[string]map[string]any{}
	for _, raw := range nodesOut["computers"].([]any) {
		entry := raw.(map[string]any)
		byID[entry["id"].(string)] = entry
	}

	if numOf(t, byID["m-a"], "sync_failures") != 3 {
		t.Fatalf("m-a sync_failures = %v, want 3", byID["m-a"]["sync_failures"])
	}
	if byID["m-a"]["synced_at"] != base.Format(time.RFC3339) || byID["m-a"]["last_attempt_at"] != t4.Format(time.RFC3339) {
		t.Fatalf("m-a timestamps mismatch: synced_at=%v last_attempt_at=%v", byID["m-a"]["synced_at"], byID["m-a"]["last_attempt_at"])
	}
	if s, _ := byID["m-a"]["error_summary"].(string); !strings.Contains(s, "Sync timed out (3 consecutive failures)") || !strings.Contains(s, "showing cached aggregates") {
		t.Fatalf("m-a error_summary = %q", s)
	}
	if numOf(t, byID["m-b"], "sync_failures") != 4 {
		t.Fatalf("m-b sync_failures = %v, want 4", byID["m-b"]["sync_failures"])
	}
	if s, _ := byID["m-b"]["error_summary"].(string); s != "Sync request failed (4 consecutive failures)" {
		t.Fatalf("m-b hostile error not fail-closed: %q", s)
	}

	st = a.connectorStatus(context.Background())
	if err := wire.Validate("ConnectorStatus", &st); err != nil {
		t.Fatalf("connectorStatus sustained wire.Validate: %v", err)
	}
	if !strings.Contains(st.Account, "2 failing sync") {
		t.Fatalf("status account should report 2 failing sync: %q", st.Account)
	}
	healthBySubject = map[string]wire.SyncHealth{}
	for _, sh := range st.SyncHealth {
		healthBySubject[sh.Subject.String()] = sh
	}
	shA = healthBySubject["mv_"+subjectHash("m-a")]
	if shA.State != wire.SyncStateDegraded || shA.Code != wire.SyncReadCodeTimeout || shA.Failures != 3 || !shA.Sustained {
		t.Fatalf("m-a sustained timeout SyncHealth unexpected: %+v", shA)
	}
	if !shA.FailureSince.Equal(t2) || !shA.LastAttemptAt.Equal(t4) || !shA.LastSuccessAt.Equal(base) {
		t.Fatalf("m-a SyncHealth timestamps unexpected: failureSince=%v attempt=%v success=%v", shA.FailureSince, shA.LastAttemptAt, shA.LastSuccessAt)
	}

	// Pass 5: both recover -> failures clear immediately and SyncHealth returns to healthy.
	t5 := base.Add(20 * time.Minute)
	mu.Lock()
	curNow = t5
	mode["m-a"] = "ok"
	mode["m-b"] = "ok"
	mu.Unlock()
	if !a.syncAll(context.Background(), time.Second) {
		t.Fatalf("expected recovery syncAll to return changed=true")
	}

	nodesOut = decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	for _, raw := range nodesOut["computers"].([]any) {
		entry := raw.(map[string]any)
		if entry["error_summary"] != nil || entry["sync_failures"] != nil {
			t.Fatalf("recovered computer %v still shows error: %v", entry["id"], entry)
		}
		if entry["synced_at"] != t5.Format(time.RFC3339) || entry["last_attempt_at"] != t5.Format(time.RFC3339) {
			t.Fatalf("recovered computer %v timestamps mismatch: %v", entry["id"], entry)
		}
	}
	st = a.connectorStatus(context.Background())
	if err := wire.Validate("ConnectorStatus", &st); err != nil {
		t.Fatalf("connectorStatus recovered wire.Validate: %v", err)
	}
	if strings.Contains(st.Account, "failing sync") {
		t.Fatalf("recovered status account still reports failing sync: %q", st.Account)
	}
	for _, sh := range st.SyncHealth {
		if sh.State != wire.SyncStateHealthy || sh.Failures != 0 || sh.Sustained || sh.Code != "" || !sh.FailureSince.IsZero() {
			t.Fatalf("recovered SyncHealth not clean: %+v", sh)
		}
	}
}

func TestClassifySyncErrorFailClosedSecurity(t *testing.T) {
	cases := []struct {
		name       string
		parentErr  error
		callErr    error
		err        error
		wantCode   wire.SyncReadCode
		wantMsg    string
		wantRecord bool
	}{
		{
			name:       "nil error",
			wantRecord: false,
		},
		{
			name:       "parent canceled ignores computer failure",
			parentErr:  context.Canceled,
			callErr:    context.Canceled,
			err:        context.Canceled,
			wantRecord: false,
		},
		{
			name:       "direct deadline exceeded",
			callErr:    context.DeadlineExceeded,
			err:        context.DeadlineExceeded,
			wantCode:   wire.SyncReadCodeTimeout,
			wantMsg:    "Sync timed out",
			wantRecord: true,
		},
		{
			name:       "scan busy sentinel",
			err:        ErrScanBusy,
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Local scan is already running",
			wantRecord: true,
		},
		{
			name:       "scan busy RPC string",
			err:        &ext.Error{Code: "unavailable", Message: "a scan is already running"},
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Local scan is already running",
			wantRecord: true,
		},
		{
			name:       "sanitized node scan op+reason",
			err:        errors.New("local scan failed (open): permission denied"),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Local scan failed (open): permission denied",
			wantRecord: true,
		},
		{
			name:       "sanitized node scan reason only",
			err:        errors.New("local scan failed: no such file or directory"),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Local scan failed: no such file or directory",
			wantRecord: true,
		},
		{
			name:       "sanitized node scan bare",
			err:        errors.New("local scan failed"),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Local scan failed",
			wantRecord: true,
		},
		{
			name:       "path injected into scan error fails closed",
			err:        errors.New("local scan failed (open): /home/user/.codex/secret.jsonl"),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Sync request failed",
			wantRecord: true,
		},
		{
			name:       "windows path fails closed",
			err:        errors.New(`local scan failed (open): C:\Users\alice\secret`),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Sync request failed",
			wantRecord: true,
		},
		{
			name:       "invalid op fails closed",
			err:        errors.New("local scan failed (../open): permission denied"),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Sync request failed",
			wantRecord: true,
		},
		{
			name:       "transport URL and token fail closed",
			err:        errors.New("Post https://internal.host:8443/rpc: bearer sk-secret-123"),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Sync request failed",
			wantRecord: true,
		},
		{
			name:       "overlong message fails closed",
			err:        errors.New("local scan failed: " + strings.Repeat("a", 200)),
			wantCode:   wire.SyncReadCodeFailed,
			wantMsg:    "Sync request failed",
			wantRecord: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, msg, rec := classifySyncError(tc.parentErr, tc.callErr, tc.err)
			if rec != tc.wantRecord || code != tc.wantCode || msg != tc.wantMsg {
				t.Fatalf("classifySyncError = (%q, %q, %v), want (%q, %q, %v)",
					code, msg, rec, tc.wantCode, tc.wantMsg, tc.wantRecord)
			}
		})
	}
}

func TestSyncAllBoundedParallelFanOutAndL1SerialPacing(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)

	t.Run("normal pressure fans out concurrently up to hubMaxSyncConcurrency", func(t *testing.T) {
		const machineCount = 8
		selected := make([]string, 0, machineCount)
		known := make([]hubMachine, 0, machineCount)
		for i := 0; i < machineCount; i++ {
			id := "m-" + intToStr(int64(i))
			selected = append(selected, id)
			known = append(known, hubMachine{ID: id, Name: "Box " + intToStr(int64(i)), Online: true})
		}

		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		reachedConcurrency := make(chan struct{})
		var closeOnce sync.Once

		nodes := &scriptedNodes{
			fn: func(_ context.Context, machine string) (Snapshot, error) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				if cur >= 2 {
					closeOnce.Do(func() { close(reachedConcurrency) })
				}
				select {
				case <-reachedConcurrency:
				case <-time.After(2 * time.Second):
				}
				return Snapshot{
					Version:     1,
					GeneratedAt: now.Format(time.RFC3339),
					Today:       "2026-12-27",
					Zone:        "UTC",
					Days:        RetentionDays,
					Rows:        []AggRow{row("2026-12-27", RuntimeCodex, "model-"+machine, "high", Counters{Steps: 1})},
				}, nil
			},
		}

		a := newApp(t.TempDir())
		a.now = func() time.Time { return now }
		a.cfg = configSpec{Machines: selected, Timezone: "UTC"}
		a.nodes = nodes
		a.lister = &fakeLister{machines: known}

		if !a.syncAll(context.Background(), 5*time.Second) {
			t.Fatalf("expected syncAll to sync all %d machines", machineCount)
		}
		if got := maxInFlight.Load(); got < 2 || got > hubMaxSyncConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", got, hubMaxSyncConcurrency)
		}
		snap := a.mergedSnapshot(context.Background())
		if len(snap.Rows) != machineCount {
			t.Fatalf("merged rows = %d, want %d", len(snap.Rows), machineCount)
		}
	})

	t.Run("L1 host pressure stays strictly serial", func(t *testing.T) {
		var inFlight atomic.Int32
		var maxInFlight atomic.Int32

		nodes := &scriptedNodes{
			fn: func(_ context.Context, _ string) (Snapshot, error) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				return Snapshot{
					Version:     1,
					GeneratedAt: now.Format(time.RFC3339),
					Today:       "2026-12-27",
					Zone:        "UTC",
					Days:        RetentionDays,
					Rows:        []AggRow{row("2026-12-27", RuntimeCodex, "model-l1", "high", Counters{Steps: 1})},
				}, nil
			},
		}

		a := newApp(t.TempDir())
		a.now = func() time.Time { return now }
		a.cfg = configSpec{Machines: []string{"m-1", "m-2"}, Timezone: "UTC"}
		a.nodes = nodes
		a.pressure = staticPressure{tier: ext.PressureL1}
		a.lister = &fakeLister{machines: []hubMachine{
			{ID: "m-1", Name: "One", Online: true},
			{ID: "m-2", Name: "Two", Online: true},
		}}

		// Cancel right after m-1 completes (or allow full run if brief).
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if !a.syncAll(ctx, time.Second) {
			t.Fatalf("expected L1 syncAll to succeed")
		}
		if got := maxInFlight.Load(); got != 1 {
			t.Fatalf("L1 pressure sync must remain serial, maxInFlight = %d", got)
		}
	})
}

func TestSyncAllWaveFairDeadlinePreventsMultiWaveStarvation(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	// First 4 machines (full wave 1) hang until their per-call deadline;
	// machines 4 and 5 (wave 2) respond immediately.
	selected := []string{"m-hang-0", "m-hang-1", "m-hang-2", "m-hang-3", "m-fast-4", "m-fast-5"}
	known := make([]hubMachine, 0, len(selected))
	for _, id := range selected {
		known = append(known, hubMachine{ID: id, Name: id, Online: true})
	}

	nodes := &scriptedNodes{
		fn: func(ctx context.Context, machine string) (Snapshot, error) {
			if strings.HasPrefix(machine, "m-hang-") {
				<-ctx.Done()
				return Snapshot{}, ctx.Err()
			}
			return Snapshot{
				Version:     1,
				GeneratedAt: now.Format(time.RFC3339),
				Today:       "2026-12-27",
				Zone:        "UTC",
				Days:        RetentionDays,
				Rows:        []AggRow{row("2026-12-27", RuntimeCodex, "model-"+machine, "high", Counters{Steps: 2})},
			}, nil
		},
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: selected, Timezone: "UTC"}
	a.nodes = nodes
	a.lister = &fakeLister{machines: known}

	rctx, cancel := context.WithTimeout(context.Background(), 240*time.Millisecond)
	defer cancel()

	if !a.syncAll(rctx, 240*time.Millisecond) {
		t.Fatalf("expected wave-2 healthy machines to sync despite all 4 wave-1 machines hanging")
	}

	snap := a.mergedSnapshot(context.Background())
	if len(snap.Rows) != 2 {
		t.Fatalf("expected 2 healthy wave-2 rows, got %+v", snap.Rows)
	}
	nodesOut := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	byID := map[string]map[string]any{}
	for _, raw := range nodesOut["computers"].([]any) {
		entry := raw.(map[string]any)
		byID[entry["id"].(string)] = entry
	}
	for _, id := range selected[:4] {
		if numOf(t, byID[id], "sync_failures") != 1 {
			t.Fatalf("hanging machine %s sync_failures = %v, want 1", id, byID[id]["sync_failures"])
		}
		if s, _ := byID[id]["error_summary"].(string); !strings.Contains(s, "Sync timed out") {
			t.Fatalf("hanging machine %s error_summary = %q", id, s)
		}
	}
	for _, id := range selected[4:] {
		if byID[id]["sync_failures"] != nil || byID[id]["error_summary"] != nil {
			t.Fatalf("healthy wave-2 machine %s unexpected error: %v", id, byID[id])
		}
	}
}

func TestSyncAllFailureFencingCancellationAndClockRollback(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)

	t.Run("failure discarded when timezone changes in flight", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		nodes := &scriptedNodes{
			fn: func(_ context.Context, _ string) (Snapshot, error) {
				close(entered)
				<-release
				return Snapshot{}, context.DeadlineExceeded
			},
		}
		a := newApp(t.TempDir())
		a.now = func() time.Time { return now }
		a.cfg = configSpec{Machines: []string{"m-1"}, Timezone: "UTC"}
		a.nodes = nodes
		a.lister = &fakeLister{machines: []hubMachine{{ID: "m-1", Name: "Box", Online: true}}}

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.syncAll(context.Background(), time.Second)
		}()
		<-entered
		a.mu.Lock()
		a.cfg.Timezone = "Asia/Tokyo"
		a.mu.Unlock()
		close(release)
		<-done

		a.mu.Lock()
		st := a.syncStatus["m-1"]
		a.mu.Unlock()
		if st.ConsecutiveFailures != 0 || !st.LastAttemptAt.IsZero() {
			t.Fatalf("stale-timezone sync failure was recorded: %+v", st)
		}
	})

	t.Run("parent cancellation does not mark computer as failing", func(t *testing.T) {
		entered := make(chan struct{})
		nodes := &scriptedNodes{
			fn: func(ctx context.Context, _ string) (Snapshot, error) {
				close(entered)
				<-ctx.Done()
				return Snapshot{}, ctx.Err()
			},
		}
		a := newApp(t.TempDir())
		a.now = func() time.Time { return now }
		a.cfg = configSpec{Machines: []string{"m-1"}, Timezone: "UTC"}
		a.nodes = nodes
		a.lister = &fakeLister{machines: []hubMachine{{ID: "m-1", Name: "Box", Online: true}}}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.syncAll(ctx, time.Second)
		}()
		<-entered
		cancel()
		<-done

		a.mu.Lock()
		st := a.syncStatus["m-1"]
		a.mu.Unlock()
		if st.ConsecutiveFailures != 0 {
			t.Fatalf("parent cancellation falsely recorded sync failure: %+v", st)
		}
	})

	t.Run("failure discarded when machine removed or re-initialized in flight", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		nodes := &scriptedNodes{
			fn: func(_ context.Context, _ string) (Snapshot, error) {
				close(entered)
				<-release
				return Snapshot{}, context.DeadlineExceeded
			},
		}
		dir := t.TempDir()
		a := newApp(dir)
		a.now = func() time.Time { return now }
		a.cfg = configSpec{Machines: []string{"m-1"}, Timezone: "UTC"}
		a.nodes = nodes
		a.lister = &fakeLister{machines: []hubMachine{{ID: "m-1", Name: "Box", Online: true}}}

		done := make(chan struct{})
		go func() {
			defer close(done)
			a.syncAll(context.Background(), time.Second)
		}()
		<-entered
		if _, err := a.init(context.Background(), hubInitParams(dir, []string{"m-1"}, "UTC"), nil); err != nil {
			close(release)
			t.Fatalf("re-init: %v", err)
		}
		close(release)
		<-done

		a.mu.Lock()
		st := a.syncStatus["m-1"]
		a.mu.Unlock()
		if st.ConsecutiveFailures != 0 || !st.LastAttemptAt.IsZero() {
			t.Fatalf("stale pre-init sync failure was recorded: %+v", st)
		}
	})

	t.Run("consecutive failure count saturates and clamps SyncHealth failures", func(t *testing.T) {
		a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, nil)
		a.syncStatus = map[string]machineSyncStatus{
			"m-1": {
				LastAttemptAt:       now,
				FailureSince:        now.Add(-time.Hour),
				ConsecutiveFailures: MaxCounterVal,
				LastErrorCode:       wire.SyncReadCodeTimeout,
				LastErrorSummary:    "Sync timed out",
			},
		}
		a.nodes = &scriptedNodes{
			fn: func(_ context.Context, _ string) (Snapshot, error) {
				return Snapshot{}, context.DeadlineExceeded
			},
		}
		a.syncAll(context.Background(), time.Second)

		st := a.connectorStatus(context.Background())
		if err := wire.Validate("ConnectorStatus", &st); err != nil {
			t.Fatalf("saturated connectorStatus wire.Validate: %v", err)
		}
		if len(st.SyncHealth) != 1 || st.SyncHealth[0].Failures != 1_000_000 || !st.SyncHealth[0].Sustained {
			t.Fatalf("saturated SyncHealth = %+v", st.SyncHealth)
		}
		nodesOut := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
		entry := nodesOut["computers"].([]any)[0].(map[string]any)
		if numOf(t, entry, "sync_failures") != float64(MaxCounterVal) {
			t.Fatalf("saturated sync_failures = %v, want %d", entry["sync_failures"], MaxCounterVal)
		}
	})

	t.Run("clock rollback preserves latest attempt timestamp on failure", func(t *testing.T) {
		earlier := now.Add(-5 * time.Minute)
		a := newInsightApp(earlier, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, map[string]machineRecord{
			"m-1": recSnap(now, "Box", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1})),
		})
		a.nodes = &scriptedNodes{
			fn: func(_ context.Context, _ string) (Snapshot, error) {
				return Snapshot{}, context.DeadlineExceeded
			},
		}
		a.syncAll(context.Background(), time.Second)

		st := a.connectorStatus(context.Background())
		if len(st.SyncHealth) != 1 {
			t.Fatalf("sync health len = %d, want 1", len(st.SyncHealth))
		}
		sh := st.SyncHealth[0]
		if sh.State != wire.SyncStateDegraded || sh.Code != wire.SyncReadCodeTimeout || sh.Failures != 1 {
			t.Fatalf("clock rollback SyncHealth unexpected: %+v", sh)
		}
		if !sh.LastAttemptAt.Equal(earlier) || !sh.LastSuccessAt.Equal(now) {
			t.Fatalf("clock rollback timestamps: attempt=%v success=%v", sh.LastAttemptAt, sh.LastSuccessAt)
		}
	})
}

func TestSyncAllConcurrentFailuresAndReadsNoRace(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	selected := []string{"m-0", "m-1", "m-2", "m-3", "m-4", "m-5"}
	known := make([]hubMachine, 0, len(selected))
	for _, id := range selected {
		known = append(known, hubMachine{ID: id, Name: "Box " + id, Online: true})
	}

	var cycle atomic.Int64
	nodes := &scriptedNodes{
		fn: func(_ context.Context, machine string) (Snapshot, error) {
			c := cycle.Add(1)
			if (c+int64(machine[len(machine)-1]))%3 == 0 {
				return Snapshot{}, context.DeadlineExceeded
			}
			if (c+int64(machine[len(machine)-1]))%5 == 0 {
				return Snapshot{}, errors.New("dial /home/secret/path: refused")
			}
			return Snapshot{
				Version:     1,
				GeneratedAt: now.Format(time.RFC3339),
				Today:       "2026-12-27",
				Zone:        "UTC",
				Days:        RetentionDays,
				Rows:        []AggRow{row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1})},
			}, nil
		},
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: selected, Timezone: "UTC"}
	a.nodes = nodes
	a.lister = &fakeLister{machines: known}

	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	recordErr := func(err error) {
		if err != nil {
			select {
			case errCh <- err:
			default:
			}
		}
	}

	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			a.syncAll(context.Background(), time.Second)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			text, err := a.callConnectorTool(context.Background(), toolNodes, json.RawMessage(`{}`))
			if err != nil {
				recordErr(err)
				return
			}
			if strings.Contains(text, "/home/secret") {
				recordErr(errors.New("path leaked in concurrent toolNodes"))
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			st := a.connectorStatus(context.Background())
			for _, sh := range st.SyncHealth {
				if !sh.State.Valid() {
					recordErr(errors.New("invalid SyncState"))
					return
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			snap := a.mergedSnapshot(context.Background())
			if snap.ConfiguredMachines != len(selected) {
				recordErr(errors.New("unexpected configured machine count"))
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent race check failed: %v", err)
	}
}
