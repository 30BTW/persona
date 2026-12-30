package jobrunner_test

// Property tests for the job runner's generation and queue lifecycle. Pure and deterministic: injected clock,
// in-memory stores, no goroutines, sleeps, database or network.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	hostmodule "github.com/nwverse/persona/server/internal/extmgr/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/jobrunner"
	"pgregory.net/rapid"
)

type rapidJobTarget struct {
	eligible   bool
	dispatched []jobrunner.ClaimedJob
	handler    func(ctx context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error)
}

func (t *rapidJobTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool { return t.eligible }

func (t *rapidJobTarget) DispatchJob(ctx context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	t.dispatched = append(t.dispatched, claimed)
	if t.handler != nil {
		return t.handler(ctx, claimed)
	}
	return jobrunner.AckOutcome(), nil
}

func rapidInvokeGuard(guard *hostmodule.Guard, ext contract.ModuleExtensionID, inv contract.InvocationID, gen contract.Generation) (bool, error) {
	cctx, err := contract.NewContext(ext, inv, contract.Method(jobrunner.MethodDispatch), gen, jobrunner.PermissionDispatch)
	if err != nil {
		return false, err
	}
	called := false
	err = guard.Invoke(context.Background(), cctx, func(context.Context) error {
		called = true
		return nil
	})
	return called, err
}

// Runner lifecycle: disabled by default; EnableExtension mints strictly
// increasing generations; disable/remove/set-enabled(false) withdraw them
// (old generations stay stale or disabled); invalid declarations are refused
// without changing state; RunOnce dispatches only eligible due pending jobs
// exactly once; terminal jobs never revisit pending.
func TestRapidJobRunnerGenerationAndQueueLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		t0 := time.Unix(1_700_000_000, 0).UTC()
		now := t0
		store := jobrunner.NewStateStore()
		target := &rapidJobTarget{eligible: true}
		guard := hostmodule.NewGuard(nil)
		runner := jobrunner.NewRunner(store, target,
			jobrunner.WithClock(func() time.Time { return now }),
			jobrunner.WithOwner("rapid-owner"),
			jobrunner.WithGuard(guard))
		exts := []contract.ModuleExtensionID{"ext-a", "ext-b"}
		keys := []string{"queue/a", "queue/b"}

		type jobInfo struct {
			ext, key, id, state string
		}
		jobs := map[string]*jobInfo{}
		var jobOrder []string
		for _, ext := range exts {
			for _, key := range keys {
				for i := 0; i < rapid.IntRange(0, 2).Draw(rt, "jobs"); i++ {
					id, err := store.Enqueue(context.Background(), ext, key,
						fmt.Sprintf("dedup-%s-%s-%d", ext, key, i), []byte("payload"), t0.UnixMilli(), t0)
					if err != nil {
						rt.Fatalf("Enqueue error = %v", err)
					}
					jobs[id] = &jobInfo{ext: string(ext), key: key, id: id, state: "pending"}
					jobOrder = append(jobOrder, id)
				}
			}
		}

		runnerEnabled := false
		extActive := map[contract.ModuleExtensionID]bool{}
		currentGen := map[contract.ModuleExtensionID]contract.Generation{}
		declared := map[contract.ModuleExtensionID]map[string]bool{}
		acked := map[string]bool{}
		lastGen := contract.Generation(0)
		invSeq := 0
		nextInv := func() contract.InvocationID {
			invSeq++
			return contract.InvocationID(fmt.Sprintf("rapid-inv-%d", invSeq))
		}
		checkStates := func() {
			rt.Helper()
			for _, id := range jobOrder {
				info := jobs[id]
				state, ok := store.StoredJobState(contract.ModuleExtensionID(info.ext), info.key, id)
				if !ok || state != info.state {
					rt.Fatalf("job %s stored state = (%q,%v), model %q", id, state, ok, info.state)
				}
				if info.state == "completed" && !acked[id] {
					rt.Fatalf("job %s completed without an ack", id)
				}
			}
		}

		for step := 0; step < rapid.IntRange(1, 18).Draw(rt, "steps"); step++ {
			switch rapid.SampledFrom([]string{
				"set_enabled", "set_enabled", "enable", "enable", "disable", "remove",
				"declare", "declare", "declare_invalid", "run", "run", "advance", "fence",
			}).Draw(rt, "op") {
			case "set_enabled":
				v := rapid.Bool().Draw(rt, "enabled")
				runner.SetEnabled(v)
				runnerEnabled = v
				if !v {
					for ext, gen := range currentGen {
						extActive[ext] = false
						if _, err := rapidInvokeGuard(guard, ext, nextInv(), gen); !errors.Is(err, hostmodule.ErrDisabled) {
							rt.Fatalf("step %d: disabled runner admitted generation %d of %s: %v", step, gen, ext, err)
						}
					}
					clear(currentGen)
				}
			case "enable":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				oldGen, hadOld := currentGen[ext]
				gen, err := runner.EnableExtension(ext)
				if !runnerEnabled {
					if !errors.Is(err, jobrunner.ErrRunnerDisabled) || gen != 0 {
						rt.Fatalf("step %d: EnableExtension while disabled = (%d, %v), want ErrRunnerDisabled", step, gen, err)
					}
				} else {
					if err != nil || !gen.Valid() || gen <= lastGen {
						rt.Fatalf("step %d: EnableExtension(%s) = (%d, %v), last generation %d", step, ext, gen, err, lastGen)
					}
					lastGen = gen
					currentGen[ext] = gen
					extActive[ext] = true
					if hadOld && oldGen != 0 {
						called, err := rapidInvokeGuard(guard, ext, nextInv(), oldGen)
						if called || !errors.Is(err, hostmodule.ErrStaleGeneration) {
							rt.Fatalf("step %d: old generation %d admitted after re-enable to %d: called=%v err=%v", step, oldGen, gen, called, err)
						}
					}
					if called, err := rapidInvokeGuard(guard, ext, nextInv(), gen); err != nil || !called {
						rt.Fatalf("step %d: current generation %d refused: called=%v err=%v", step, gen, called, err)
					}
				}
			case "disable":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				gen, hadGen := currentGen[ext]
				runner.DisableExtension(ext)
				extActive[ext] = false
				delete(currentGen, ext)
				if hadGen && runnerEnabled {
					called, err := rapidInvokeGuard(guard, ext, nextInv(), gen)
					if called || !errors.Is(err, hostmodule.ErrDisabled) {
						rt.Fatalf("step %d: disabled extension generation %d admitted: called=%v err=%v", step, gen, called, err)
					}
				}
			case "remove":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				gen, hadGen := currentGen[ext]
				runner.RemoveExtension(ext)
				extActive[ext] = false
				delete(currentGen, ext)
				delete(declared, ext)
				if hadGen && runnerEnabled {
					called, err := rapidInvokeGuard(guard, ext, nextInv(), gen)
					if called || !errors.Is(err, hostmodule.ErrDisabled) {
						rt.Fatalf("step %d: removed extension generation %d admitted: called=%v err=%v", step, gen, called, err)
					}
				}
			case "declare":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				key := rapid.SampledFrom(keys).Draw(rt, "key")
				dispatch := rapid.Bool().Draw(rt, "dispatch")
				lease := rapid.SampledFrom([]int{0, 1, jobrunner.DefaultLeaseSeconds, jobrunner.MaxLeaseSeconds}).Draw(rt, "lease")
				conc := rapid.SampledFrom([]int{0, 1, jobrunner.MaxQueueConcurrency}).Draw(rt, "conc")
				decl, err := jobrunner.NewQueueDeclaration(ext, key, dispatch, lease, conc, "")
				if err != nil {
					rt.Fatalf("step %d: valid declaration error = %v", step, err)
				}
				if err := runner.DeclareQueue(decl); err != nil {
					rt.Fatalf("step %d: DeclareQueue error = %v", step, err)
				}
				if declared[ext] == nil {
					declared[ext] = map[string]bool{}
				}
				if dispatch {
					declared[ext][key] = true
				} else {
					delete(declared[ext], key)
				}
			case "declare_invalid":
				if err := runner.DeclareQueue(jobrunner.QueueDeclaration{}); !errors.Is(err, jobrunner.ErrInvalidQueue) {
					rt.Fatalf("step %d: zero declaration error = %v, want ErrInvalidQueue", step, err)
				}
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				if _, err := jobrunner.NewQueueDeclaration(ext, "queue/a", true, 30, 1, "node"); !errors.Is(err, jobrunner.ErrUnsupportedTarget) {
					rt.Fatalf("step %d: non-hub target error = %v, want ErrUnsupportedTarget", step, err)
				}
			case "run":
				want := map[string]bool{}
				for _, id := range jobOrder {
					info := jobs[id]
					ext := contract.ModuleExtensionID(info.ext)
					if info.state == "pending" && runnerEnabled && extActive[ext] && declared[ext][info.key] && target.eligible {
						want[id] = true
					}
				}
				before := len(target.dispatched)
				got, err := runner.RunOnce(context.Background())
				if err != nil {
					rt.Fatalf("step %d: RunOnce error = %v", step, err)
				}
				if got != len(want) || len(target.dispatched)-before != len(want) {
					rt.Fatalf("step %d: RunOnce dispatched %d (observed %d), want %d", step, got, len(target.dispatched)-before, len(want))
				}
				seen := map[string]bool{}
				for _, claimed := range target.dispatched[before:] {
					id := claimed.Job().ID
					if !want[id] || seen[id] || acked[id] {
						rt.Fatalf("step %d: ineligible or duplicate dispatch of job %s", step, id)
					}
					seen[id] = true
					info := jobs[id]
					if contract.ModuleExtensionID(info.ext) != claimed.Extension() || info.key != claimed.Queue() {
						rt.Fatalf("step %d: job %s dispatched under %s/%s, want %s/%s", step, id, claimed.Extension(), claimed.Queue(), info.ext, info.key)
					}
					info.state = "completed"
					acked[id] = true
				}
				// A second immediate pass has nothing left to dispatch.
				if again, err := runner.RunOnce(context.Background()); err != nil || again != 0 {
					rt.Fatalf("step %d: repeat RunOnce = (%d, %v), want (0, nil)", step, again, err)
				}
			case "advance":
				now = now.Add(time.Duration(rapid.IntRange(1, 3600).Draw(rt, "secs")) * time.Second)
			case "fence":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				if err := runner.FencePreviousRuns(context.Background(), ext); err != nil {
					rt.Fatalf("step %d: FencePreviousRuns error = %v", step, err)
				}
			}
			if runner.Enabled() != runnerEnabled {
				rt.Fatalf("step %d: runner enabled=%v, model=%v", step, runner.Enabled(), runnerEnabled)
			}
			checkStates()
			// For every extension, the guard admits only the currently active
			// generation while the runner is enabled.
			for _, ext := range exts {
				if runnerEnabled && extActive[ext] {
					if called, err := rapidInvokeGuard(guard, ext, nextInv(), currentGen[ext]); err != nil || !called {
						rt.Fatalf("step %d: active generation of %s refused: called=%v err=%v", step, ext, called, err)
					}
				} else if called, err := rapidInvokeGuard(guard, ext, nextInv(), 1); called || !errors.Is(err, hostmodule.ErrDisabled) {
					rt.Fatalf("step %d: inactive %s admitted a call: called=%v err=%v", step, ext, called, err)
				}
			}
		}

		// Drain: enable the runner and every extension, opt every queue into
		// dispatch, and verify all pending jobs complete exactly once.
		if !runnerEnabled {
			runner.SetEnabled(true)
			runnerEnabled = true
		}
		for _, ext := range exts {
			if !extActive[ext] {
				gen, err := runner.EnableExtension(ext)
				if err != nil || !gen.Valid() || gen <= lastGen {
					rt.Fatalf("drain EnableExtension(%s) = (%d, %v), last %d", ext, gen, err, lastGen)
				}
				lastGen = gen
				extActive[ext] = true
				currentGen[ext] = gen
			}
			for _, key := range keys {
				decl, err := jobrunner.NewQueueDeclaration(ext, key, true, 30, 1, "")
				if err != nil {
					rt.Fatalf("drain declaration error = %v", err)
				}
				if err := runner.DeclareQueue(decl); err != nil {
					rt.Fatalf("drain DeclareQueue error = %v", err)
				}
				if declared[ext] == nil {
					declared[ext] = map[string]bool{}
				}
				declared[ext][key] = true
			}
		}
		got, err := runner.RunOnce(context.Background())
		if err != nil {
			rt.Fatalf("drain RunOnce error = %v", err)
		}
		pending := 0
		for _, info := range jobs {
			if info.state == "pending" {
				pending++
			}
		}
		if got != pending {
			rt.Fatalf("drain dispatched %d jobs, want %d pending", got, pending)
		}
		for _, id := range jobOrder {
			jobs[id].state = "completed"
			acked[id] = true
		}
		checkStates()
		if again, err := runner.RunOnce(context.Background()); err != nil || again != 0 {
			rt.Fatalf("final RunOnce = (%d, %v), want (0, nil)", again, err)
		}
		// Every job was dispatched at most once across the entire run.
		seenJob := map[string]bool{}
		for _, claimed := range target.dispatched {
			id := claimed.Job().ID
			if seenJob[id] {
				rt.Fatalf("job %s was dispatched more than once", id)
			}
			seenJob[id] = true
		}
		if len(seenJob) != len(jobOrder) {
			rt.Fatalf("dispatched %d distinct jobs, want %d", len(seenJob), len(jobOrder))
		}
	})
}

// Unknown outcomes and disable-during-dispatch fail closed: the lease is
// frozen as unknown (never auto-replayed even after the lease expires and a new
// generation is enabled), and a re-enable gets a strictly newer generation.
func TestRapidJobRunnerUnknownAndFenceFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		t0 := time.Unix(1_700_000_000, 0).UTC()
		now := t0
		store := jobrunner.NewStateStore()
		ext := contract.ModuleExtensionID("ext-fence")
		key := "queue/jobs"
		n := rapid.IntRange(1, 4).Draw(rt, "n")
		jobIDs := make([]string, n)
		modeOf := map[string]string{}
		for i := range n {
			id, err := store.Enqueue(context.Background(), ext, key, fmt.Sprintf("d-%d", i), []byte("payload"), t0.UnixMilli(), t0)
			if err != nil {
				rt.Fatalf("Enqueue error = %v", err)
			}
			jobIDs[i] = id
			modeOf[id] = rapid.SampledFrom([]string{"ack", "unknown", "fence"}).Draw(rt, "mode")
		}
		dispatches := map[string]int{}
		var runner *jobrunner.Runner
		target := &rapidJobTarget{eligible: true}
		target.handler = func(_ context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
			id := claimed.Job().ID
			dispatches[id]++
			switch modeOf[id] {
			case "ack":
				return jobrunner.AckOutcome(), nil
			case "unknown":
				return jobrunner.UnknownOutcome(), nil
			default:
				runner.DisableExtension(claimed.Extension())
				return jobrunner.AckOutcome(), nil
			}
		}
		runner = jobrunner.NewRunner(store, target,
			jobrunner.WithClock(func() time.Time { return now }),
			jobrunner.WithOwner("rapid-outcome"))
		runner.SetEnabled(true)
		decl, err := jobrunner.NewQueueDeclaration(ext, key, true, 30, 1, "")
		if err != nil {
			rt.Fatalf("NewQueueDeclaration error = %v", err)
		}
		if err := runner.DeclareQueue(decl); err != nil {
			rt.Fatalf("DeclareQueue error = %v", err)
		}
		gen, err := runner.EnableExtension(ext)
		if err != nil {
			rt.Fatalf("EnableExtension error = %v", err)
		}
		lastGen := gen
		extEnabled := true
		terminal := map[string]string{}
		for round := 0; round < n+4; round++ {
			pending := 0
			for _, id := range jobIDs {
				if terminal[id] == "" {
					pending++
				}
			}
			if pending == 0 {
				break
			}
			if !extEnabled {
				next, err := runner.EnableExtension(ext)
				if err != nil || !next.Valid() || next <= lastGen {
					rt.Fatalf("re-enable = (%d, %v), last %d", next, err, lastGen)
				}
				lastGen = next
				extEnabled = true
			}
			countsBefore := map[string]int{}
			totalBefore := 0
			for _, c := range dispatches {
				totalBefore += c
			}
			for _, id := range jobIDs {
				countsBefore[id] = dispatches[id]
			}
			got, err := runner.RunOnce(context.Background())
			if err != nil {
				rt.Fatalf("RunOnce error = %v", err)
			}
			totalAfter := 0
			for _, c := range dispatches {
				totalAfter += c
			}
			if got != totalAfter-totalBefore || got == 0 {
				rt.Fatalf("round %d: RunOnce = %d, observed %d dispatches", round, got, totalAfter-totalBefore)
			}
			for _, id := range jobIDs {
				if dispatches[id] == countsBefore[id] {
					continue
				}
				if dispatches[id] != 1 {
					rt.Fatalf("job %s dispatched %d times", id, dispatches[id])
				}
				wantState := "completed"
				if modeOf[id] != "ack" {
					wantState = "unknown"
				}
				terminal[id] = wantState
				state, ok := store.StoredJobState(ext, key, id)
				if !ok || state != wantState {
					rt.Fatalf("job %s (%s) state = (%q,%v), want %q", id, modeOf[id], state, ok, wantState)
				}
				if modeOf[id] == "fence" {
					extEnabled = false
				}
			}
			// Advance beyond the lease timeout: unknown jobs must never become
			// due again or be redispatched.
			now = now.Add(2 * time.Hour)
		}
		for _, id := range jobIDs {
			if terminal[id] == "" || dispatches[id] != 1 {
				rt.Fatalf("job %s terminal=%q dispatches=%d", id, terminal[id], dispatches[id])
			}
			view, ok := store.InspectJob(ext, key, id, now)
			if !ok || view.State != terminal[id] {
				rt.Fatalf("job %s inspect = (%+v, %v), want state %q", id, view, ok, terminal[id])
			}
		}
		if !extEnabled {
			next, err := runner.EnableExtension(ext)
			if err != nil || next <= lastGen {
				rt.Fatalf("final re-enable = (%d, %v), last %d", next, err, lastGen)
			}
		}
		if got, err := runner.RunOnce(context.Background()); err != nil || got != 0 {
			rt.Fatalf("terminal RunOnce = (%d, %v), want (0, nil)", got, err)
		}
	})
}
