package placement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestEvaluateCandidatesConcurrencyOrderPanicAndCancel(t *testing.T) {
	t.Run("bounded-concurrency-and-order", func(t *testing.T) {
		items := []int{0, 1, 2, 3, 4, 5, 6, 7}
		var inFlight, maxSeen atomic.Int32
		started := make(chan int, len(items))
		release := make(chan struct{})

		done := make(chan []bool, 1)
		go func() {
			done <- EvaluateCandidates(context.Background(), 3, items, func(_ context.Context, idx int, v int) bool {
				cur := inFlight.Add(1)
				for {
					prev := maxSeen.Load()
					if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
						break
					}
				}
				started <- idx
				<-release
				inFlight.Add(-1)
				return v%2 == 0
			})
		}()

		for range 3 {
			<-started
		}
		select {
		case extra := <-started:
			t.Fatalf("exceeded limit=3 concurrency with item %d", extra)
		case <-time.After(25 * time.Millisecond):
		}
		close(release)

		got := <-done
		if maxSeen.Load() > 3 {
			t.Fatalf("max concurrent workers = %d, want <= 3", maxSeen.Load())
		}
		want := []bool{true, false, true, false, true, false, true, false}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got[%d] = %v, want %v (full=%v)", i, got[i], want[i], got)
			}
		}
	})

	t.Run("panic-fails-closed-without-aborting-siblings", func(t *testing.T) {
		items := []string{"ok-0", "boom", "ok-2", "false-3"}
		got := EvaluateCandidates(context.Background(), 2, items, func(_ context.Context, _ int, v string) bool {
			if v == "boom" {
				panic("simulated rpc panic")
			}
			return strings.HasPrefix(v, "ok-")
		})
		if got[0] != true || got[1] != false || got[2] != true || got[3] != false {
			t.Fatalf("got %v, want [true false true false]", got)
		}
	})

	t.Run("canceled-context-fails-closed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var called atomic.Int32
		got := EvaluateCandidates(ctx, 4, []int{1, 2, 3, 4}, func(context.Context, int, int) bool {
			called.Add(1)
			return true
		})
		if called.Load() != 0 {
			t.Fatalf("canceled context invoked %d probes, want 0", called.Load())
		}
		for i, v := range got {
			if v {
				t.Fatalf("got[%d] = true on canceled ctx", i)
			}
		}
	})
}

func TestEvaluateCandidatesCancelMidFlight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan []bool, 1)
	go func() {
		done <- EvaluateCandidates(ctx, 2, []int{0, 1, 2, 3}, func(context.Context, int, int) bool {
			started <- struct{}{}
			<-release
			return true
		})
	}()
	<-started
	<-started
	cancel()
	close(release)
	select {
	case got := <-done:
		if len(got) != 4 || !got[0] || !got[1] || got[2] || got[3] {
			t.Fatalf("mid-flight cancel got %v, want [true true false false]", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EvaluateCandidates deadlocked after mid-flight cancellation")
	}
}

func TestEvaluateCandidatesProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 20).Draw(rt, "n")
		limit := rapid.IntRange(0, 8).Draw(rt, "limit")
		effLimit := limit
		if effLimit <= 0 {
			effLimit = DefaultProbeConcurrency
		}
		items := make([]int, n)
		shouldPanic := make([]bool, n)
		for i := range n {
			items[i] = rapid.IntRange(-100, 100).Draw(rt, fmt.Sprintf("item_%d", i))
			shouldPanic[i] = rapid.Bool().Draw(rt, fmt.Sprintf("panic_%d", i))
		}
		var inFlight, maxSeen atomic.Int32
		got := EvaluateCandidates(context.Background(), limit, items, func(_ context.Context, idx int, val int) bool {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			if shouldPanic[idx] {
				panic("boom")
			}
			return val%3 == 0
		})
		if len(got) != n {
			rt.Fatalf("len(got)=%d, want %d", len(got), n)
		}
		if maxSeen.Load() > int32(effLimit) {
			rt.Fatalf("max concurrent=%d > limit=%d", maxSeen.Load(), effLimit)
		}
		for i, v := range items {
			want := !shouldPanic[i] && v%3 == 0
			if got[i] != want {
				rt.Fatalf("got[%d]=%v, want %v", i, got[i], want)
			}
		}
	})
}

func TestNextWakeDelayProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		maxInt := time.Duration(rapid.Int64Range(1, 300).Draw(rt, "max_sec")) * time.Second
		if got := NextWakeDelay(now, time.Time{}, maxInt); got != maxInt {
			rt.Fatalf("zero earliest = %v, want %v", got, maxInt)
		}
		deltaMs := rapid.Int64Range(-60_000, 600_000).Draw(rt, "delta_ms")
		earliest := now.Add(time.Duration(deltaMs) * time.Millisecond)
		got := NextWakeDelay(now, earliest, maxInt)
		if got < minQueueWakeDelay || got > maxInt {
			rt.Fatalf("NextWakeDelay(%v) = %v outside [%v, %v]", earliest.Sub(now), got, minQueueWakeDelay, maxInt)
		}
	})
}

func TestSafeDefaultFailoverAndFallback(t *testing.T) {
	preWorkspaceErr := NewHTTPError(http.StatusUnprocessableEntity, "launcher_missing", errors.New("missing"), nil)
	if !SafeDefaultFailover(AssignFailureOutcome{}, preWorkspaceErr, nil) {
		t.Fatal("expected SafeDefaultFailover=true on pre-workspace 422")
	}
	if SafeDefaultFailover(NewAssignFailureOutcome(false, true, false, false, false, false), preWorkspaceErr, nil) {
		t.Fatal("expected SafeDefaultFailover=false after workspace touched")
	}
	if SafeDefaultFailover(NewAssignFailureOutcome(false, false, true, false, false, false), preWorkspaceErr, nil) {
		t.Fatal("expected SafeDefaultFailover=false after commit attempted")
	}
	sharedErr := NewHTTPError(http.StatusUnprocessableEntity, "assistant-tasks.admission_launcher_group_full", errors.New("group full"), nil)
	if SafeDefaultFailover(AssignFailureOutcome{}, sharedErr, nil) {
		t.Fatal("expected SafeDefaultFailover=false on shared launcher group limit")
	}

	var tried []string
	res := RunDefaultCandidateFallback(context.Background(), []string{"m1", "m2", "m3"}, nil, func(id string) (AssignFailureOutcome, error) {
		tried = append(tried, id)
		if id == "m1" {
			return AssignFailureOutcome{}, NewHTTPError(http.StatusServiceUnavailable, "node_reconnecting", errors.New("reconnecting"), nil)
		}
		return AssignFailureOutcome{}, nil
	})
	if !res.Assigned() || len(tried) != 2 || tried[0] != "m1" || tried[1] != "m2" {
		t.Fatalf("fallback result = assigned:%v tried:%v", res.Assigned(), tried)
	}

	tried = nil
	res = RunDefaultCandidateFallback(context.Background(), []string{"m1", "m2", "m3"}, func(err error) bool {
		return strings.Contains(err.Error(), "shared")
	}, func(id string) (AssignFailureOutcome, error) {
		tried = append(tried, id)
		return AssignFailureOutcome{}, errors.New("shared pool full")
	})
	if res.Assigned() || len(tried) != 1 || res.LastMachine() != "m1" || res.LastErr() == nil {
		t.Fatalf("shared-limit halt failed: assigned=%v tried=%v last=%q err=%v", res.Assigned(), tried, res.LastMachine(), res.LastErr())
	}
}

func TestEffectiveDiskFreeWorkloadHoldsNAS(t *testing.T) {
	free, total, mount := EffectiveDiskFree([]proto.DiskSpace{
		{Mount: "/", Free: 6 * giB, Total: 12 * giB, Holds: []string{proto.DiskHoldsSystem}},
		{Mount: "/volume2", Free: 837 * giB, Total: 2000 * giB, Holds: []string{proto.DiskHoldsWorkspace, proto.DiskHoldsPersona}},
	}, 0, 0)
	if free == nil || total == nil || *free != 837*giB || mount != "/volume2" {
		t.Fatalf("NAS disk headroom got (%v, %v, %q), want (837GiB, /volume2)", free, total, mount)
	}

	// Legacy unlabeled disks still preserve conservative minimum-free behavior.
	free, _, mount = EffectiveDiskFree([]proto.DiskSpace{
		{Mount: "/", Free: 200 * giB, Total: 500 * giB},
		{Mount: "/workspace", Free: 12 * giB, Total: 250 * giB},
	}, 0, 0)
	if free == nil || *free != 12*giB || mount != "/workspace" {
		t.Fatalf("legacy disk headroom got (%v, %q), want (12GiB, /workspace)", free, mount)
	}
}

func TestBuildScopedRecommendationsWithModeAndPass2Pruning(t *testing.T) {
	sSlow, _ := ScoreCandidate("slow-box", 32*giB, i64(200*giB), 2, f64(1.0), 8)
	sSlowMode := sSlow.WithFreeSlots(0).WithAdaptiveFacts(64*giB, 1.0, "linux")
	sFast, _ := ScoreCandidate("fast-box", 16*giB, i64(200*giB), 1, f64(0.5), 8)
	sFastMode := sFast.WithFreeSlots(4).WithAdaptiveFacts(32*giB, 1.0, "linux")
	inputs := []RecommendationInput{
		NewRecommendationInput("slow-box", "slow-box", false, nil, &sSlowMode, nil),
		NewRecommendationInput("fast-box", "fast-box", false, nil, &sFastMode, nil),
	}
	modeResp := BuildScopedRecommendationsWithMode(inputs, i18n.En, false, admissionline.DynamicSlotsOn)
	if len(modeResp) != 2 || modeResp[0].MachineID != "fast-box" {
		t.Fatalf("expected dynamic_slots=on to rank fast-box first, got %+v", modeResp)
	}

	snaps := []ResourceSnapshot{
		dispatchSnapshot("linux-bad-tier", false, "online", "linux", "amd64"),
		dispatchSnapshot("linux-missing-launcher", false, "online", "linux", "amd64"),
	}

	hooks := NewDispatchHooks(
		func(id string) string { return id },
		func(ctx context.Context, id string) (string, error) {
			if id == "linux-bad-tier" {
				return "", errors.New("tier mismatch")
			}
			return "fast", nil
		},
		func(context.Context, string, string) bool { return false }, // missing on Pass 1 -> Pass 2 allows missing-only
		func(context.Context, string, string) (string, bool) { return "", false },
		func(assistantwire.Device, string) bool { return false },
		func(context.Context, string, string) string { return "" },
	)
	resp := BuildDispatchRecommendations(context.Background(), snaps, assistantwire.PlacementRecommendRequest{}, i18n.En, false, dispatchReview, hooks)
	if resp.AutoMachineID != "linux-missing-launcher" {
		t.Fatalf("expected Pass 2 to select linux-missing-launcher only, got %q (%+v)", resp.AutoMachineID, resp.Recommendations)
	}
	bad := dispatchRec(t, resp, "linux-bad-tier")
	if bad.Eligible {
		t.Fatalf("linux-bad-tier must remain ineligible after Pass 2: %+v", bad)
	}
}

func TestQueueHelpers(t *testing.T) {
	st, ch, tgt := NormalizeDecision("", "box-a", "", "box-a", "sess-1", "")
	if st != "chosen" || ch != "box-a" || tgt != "box-a" {
		t.Fatalf("NormalizeDecision chosen = (%q,%q,%q)", st, ch, tgt)
	}
	st, ch, tgt = NormalizeDecision("chosen", "box-a", "", "box-a", "", "")
	if st != "pending" || ch != "" || tgt != "box-a" {
		t.Fatalf("NormalizeDecision unconfirmed = (%q,%q,%q)", st, ch, tgt)
	}
	if got := EffectiveDecisionStatus("", "", "boom"); got != "failed" {
		t.Fatalf("EffectiveDecisionStatus = %q, want failed", got)
	}

	t0 := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(20 * time.Minute)
	att, qAt := NextFallbackWait(true, false, 9, t0, t1)
	if att != 1 || !qAt.Equal(t1) {
		t.Fatalf("NextFallbackWait stretch reset = (%d, %v), want (1, %v)", att, qAt, t1)
	}

	status, sid, errMsg := ClassifyBindSessionReply(json.RawMessage(`{"session":{"session_id":"s-1"}}`), nil, false)
	if status != "chosen" || sid != "s-1" || errMsg != "" {
		t.Fatalf("ClassifyBindSessionReply chosen = (%q,%q,%q)", status, sid, errMsg)
	}
	status, _, _ = ClassifyBindSessionReply(nil, errors.New("timeout"), true)
	if status != "pending" {
		t.Fatalf("ClassifyBindSessionReply unknown = %q, want pending", status)
	}
	if !IsMachineResourceGateKey(admissionline.FreeDiskKey) || IsMachineResourceGateKey("unknown_key") {
		t.Fatal("IsMachineResourceGateKey mismatch")
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/t1/assign", strings.NewReader(`{"machine":"m1","version":2,"reason":"ok"}`))
	req.SetPathValue("todo_id", "t1")
	w := httptest.NewRecorder()
	tid, m, r, ver, _, _, ok := DecodeAssignAction(w, req)
	if !ok || tid != "t1" || m != "m1" || r != "ok" || ver != 2 {
		t.Fatalf("DecodeAssignAction = (%v,%q,%q,%q,%d) body=%s", ok, tid, m, r, ver, w.Body.String())
	}
}

func TestRetryMissingLauncherTargets(t *testing.T) {
	hits := map[string][]string{
		"healthy-missing": {"launcher_missing"},
		"loaded-missing":  {"assistant-tasks.admission_load", "launcher_missing"},
		"wrong-os":        {"constraints_os", "launcher_missing"},
		"only-load":       {"assistant-tasks.admission_load"},
	}
	cleared := map[string]bool{}
	retry := RetryMissingLauncherTargets(func(fn func(machine string, h []string, clearMissing func())) {
		for m, k := range hits {
			machine := m
			fn(machine, k, func() { cleared[machine] = true })
		}
	})
	if !retry["healthy-missing"] || !retry["loaded-missing"] || retry["wrong-os"] || retry["only-load"] {
		t.Fatalf("retry = %+v, want only healthy-missing and loaded-missing", retry)
	}
	if !cleared["healthy-missing"] || !cleared["loaded-missing"] || cleared["wrong-os"] {
		t.Fatalf("cleared = %+v", cleared)
	}
}
