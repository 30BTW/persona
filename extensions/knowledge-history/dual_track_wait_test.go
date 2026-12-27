package main

import (
	"context"
	"errors"
	mrand "math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// TestRemotePacerRestPreservedOnLocalWakeupDuringMediaCall verifies that when dual-track
// mode is active (local history reads + in-progress remote anchor search) and a local chat's
// page download enters paced(remotePacer, image=true), a concurrent requeue_deferred wakeup
// never short-circuits remotePacer's active slow/batch rest or carried-over quiet deadline.
func TestRemotePacerRestPreservedOnLocalWakeupDuringMediaCall(t *testing.T) {
	t.Run("carried_over_slow_rest", func(t *testing.T) {
		msgsA := historyConv("a", 10, recentStart(10, time.Minute), time.Minute)
		msgsA[5].Type, msgsA[5].Media = "IMAGE", []string{"img-5"}
		src := &fakeHistory{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true, HistoryAnchors: true, HistoryFill: "local"},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "b", Kind: "dm"}, {ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{
				"a": msgsA,
				"b": historyConv("b", 10, recentStart(10, time.Minute), time.Minute),
				"g": historyConv("g", 11, recentStart(11, time.Minute), time.Minute),
			},
		}
		src.convs["g"][5].Mentioned = true

		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		noQuiet := history.KBRange{0, 0}
		ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
		ht.e.AttachmentDaysBySource = map[string]int{testSource: 3650}
		ht.selection(func(s *testSelection) {
			days := 3
			s.History = map[string]testHistorySelection{testSource: {BackDays: &days}}
		})
		ht.plan(true, nil)

		runStart := ht.clock.Now()
		remoteUntil := runStart.Add(30 * time.Minute)

		needB := Need(ht.e.Selection(), testSource, planChat{ID: "b", Kind: "dm", FiledAs: testSource})
		if err := ht.e.PutHistoryState(archiveID(testSource, "b"), history.HistoryState{
			Connector: testSource, SourceID: "b", Source: testSource, Mode: history.HistoryFull,
			State: history.HistoryDeferred, DeferredReason: "local_gap", DeferredFill: "local", Plan: &needB,
		}); err != nil {
			t.Fatal(err)
		}
		cut, end := ht.e.CutoffFor(3), runStart
		writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
			Source: testSource, Since: cut,
			Years: []historyAnchorYear{{Year: end.Year(), Since: cut, Until: end,
				Periods: []historyAnchorPeriod{{Since: cut, Until: end}}}},
		})
		changeStatus(ht.data, testSource, func(st *sourceStatus) {
			st.State = "resting"
			st.Until = remoteUntil
			st.HistoryFill = "local"
			st.Pace = &historyPaceState{NotBefore: remoteUntil, Waiting: "resting", Mult: 1, BatchLeft: 50}
		})

		var mediaAt, anchorAt time.Time
		src.media = func(_ string) (history.Media, error) {
			mediaAt = src.clock.Now()
			return history.Media{Mime: "image/png", Data: []byte("png")}, nil
		}
		src.anchorHook = func(_ history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			if anchorAt.IsZero() {
				anchorAt = src.clock.Now()
			}
			hit := history.HistoryAnchor{Chat: "g", Position: "5", Mention: true, At: src.convs["g"][5].At}
			return history.HistoryAnchors{Anchors: []history.HistoryAnchor{hit}}, nil, true
		}

		requeued := false
		ht.d.sleep = func(ctx context.Context, d time.Duration) error {
			if err := ht.clock.Sleep(ctx, d); err != nil {
				return err
			}
			if !requeued && ht.clock.Now().Sub(runStart) >= historyWaitStep {
				requeued = true
				if _, err := ht.driver.Call(ctx, "kb_history_resume", []byte(`{"source":"chat","requeue_deferred":true}`)); err != nil {
					t.Errorf("kb_history_resume: %v", err)
				}
			}
			return nil
		}

		ht.run()

		if !requeued {
			t.Fatal("requeue_deferred was never triggered during remote media rest")
		}
		if mediaAt.IsZero() {
			t.Fatal("remote media download never ran")
		}
		if mediaAt.Before(remoteUntil) {
			t.Fatalf("remote media call ran early at %v before remotePacer.notBefore %v (short by %v)",
				mediaAt, remoteUntil, remoteUntil.Sub(mediaAt))
		}
		if anchorAt.IsZero() || anchorAt.Before(remoteUntil) {
			t.Fatalf("remote anchor search ran at %v before remotePacer.notBefore %v", anchorAt, remoteUntil)
		}
		for _, id := range []string{"a", "b", "g"} {
			if st := ht.state(id); st.State != history.HistoryDone {
				t.Fatalf("chat %s state = %q, want done", id, st.State)
			}
		}
	})

	t.Run("due_batch_rest", func(t *testing.T) {
		ht := newResumeBackoffHistory(t)
		initResumeBackoffDriver(t, ht)
		ht.d.info.HistoryFill = "local"
		ht.d.dualTrack = true
		ht.d.inAnchorStep = false
		ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)
		ht.d.remotePacer.pace.Rest = historyRange(10, 10) // deterministic 10m batch rest
		ht.d.remotePacer.batchLeft = 0

		runStart := ht.clock.Now()
		wantAtLeast := runStart.Add(10 * time.Minute)
		woke := false
		ht.d.pollDeferred = func(context.Context) (bool, error) {
			if !woke && ht.clock.Now().Sub(runStart) >= historyWaitStep {
				woke = true
				return true, nil
			}
			return false, nil
		}

		var calledAt time.Time
		if _, err := ht.d.call(context.Background(), ht.d.remotePacer, historyImageMethod, testSource, "a", true,
			func(context.Context) (int, string, string, error) {
				calledAt = ht.clock.Now()
				return 1, "ok", "", nil
			}); err != nil {
			t.Fatalf("call(archive_media): %v", err)
		}
		if !woke {
			t.Fatal("pollDeferred did not trigger during batch rest")
		}
		if calledAt.Before(wantAtLeast) {
			t.Fatalf("remote media call ran early at %v before 10m batch rest end %v (short by %v)",
				calledAt, wantAtLeast, wantAtLeast.Sub(calledAt))
		}
	})
}

// TestRemotePacerRestPreservedOnLocalWakeupDuringChatScopedAnchorRefresh verifies that
// chat-scoped anchor refreshes (refreshAnchorHits) preserve remotePacer.notBefore and batch
// rests when dualTrack is true and pollDeferred reports newly ready local work.
func TestRemotePacerRestPreservedOnLocalWakeupDuringChatScopedAnchorRefresh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setupRest func(d *historyDriver, now time.Time) time.Time
	}{
		{
			name: "carried_over_slow_rest",
			setupRest: func(d *historyDriver, now time.Time) time.Time {
				until := now.Add(30 * time.Minute)
				d.remotePacer.notBefore = until
				d.remotePacer.waiting = "resting"
				d.remotePacer.notBeforeLogged = true
				return until
			},
		},
		{
			name: "due_batch_rest",
			setupRest: func(d *historyDriver, now time.Time) time.Time {
				d.remotePacer.pace.Rest = historyRange(12, 12)
				d.remotePacer.batchLeft = 0
				return now.Add(12 * time.Minute)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute)
			var anchorCalledAt time.Time
			src := &fakeHistory{
				info:  history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"},
				chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
				convs: map[string][]history.SourceMessage{},
			}
			src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
				anchorCalledAt = src.clock.Now()
				return history.HistoryAnchors{
					Anchors: []history.HistoryAnchor{{
						Chat: "g", Position: "5", Mine: true, At: at,
						Message: &history.SourceMessage{
							ID: "g-5", Position: "5", Mine: true, At: at,
							SenderID: "me", SenderName: "Me", Type: "TEXT", Text: "hello",
						},
					}},
				}, nil, true
			}

			ht := newHistoryTest(t, src)
			ht.plan(true, map[string]string{"g": "anchor"})
			initResumeBackoffDriver(t, ht)
			ht.d.info.HistoryFill = "local"
			ht.d.dualTrack = true
			ht.d.inAnchorStep = false
			ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)

			runStart := ht.clock.Now()
			wantAtLeast := tc.setupRest(ht.d, runStart)

			woke := false
			ht.d.pollDeferred = func(context.Context) (bool, error) {
				if !woke && ht.clock.Now().Sub(runStart) >= historyWaitStep {
					woke = true
					return true, nil
				}
				return false, nil
			}

			need := Need(ht.e.Selection(), testSource, planChat{ID: "g", Kind: "group", FiledAs: testSource})
			w := historyWork{
				chat: planChat{ID: "g", Kind: "group", FiledAs: testSource},
				id:   archiveID(testSource, "g"),
				need: need,
			}
			st := history.HistoryState{
				Source: testSource, Mode: historyMode(need), State: history.HistoryRunning,
				Plan: &need,
				Positions: &history.PositionState{
					Anchors: []history.PositionAnchor{{Pos: 5, At: at, Mine: true}},
				},
			}

			if err := ht.d.refreshAnchorHits(context.Background(), ht.e, w, &st); err != nil {
				t.Fatalf("refreshAnchorHits: %v", err)
			}
			if !woke {
				t.Fatal("pollDeferred did not trigger during chat-scoped anchor rest")
			}
			if anchorCalledAt.IsZero() {
				t.Fatal("chat-scoped anchor search never ran")
			}
			if anchorCalledAt.Before(wantAtLeast) {
				t.Fatalf("chat-scoped anchor search ran early at %v before deadline %v (short by %v)",
					anchorCalledAt, wantAtLeast, wantAtLeast.Sub(anchorCalledAt))
			}
		})
	}
}

// TestRemotePacerCarriedOverQuietPreservedOnBackoffResetDuringPacedCall verifies that an
// explicit normal resume clearing localPacer's resting deadline during dualTrack never
// short-circuits a remote call's carried-over quiet deadline inside callWithDetails.
func TestRemotePacerCarriedOverQuietPreservedOnBackoffResetDuringPacedCall(t *testing.T) {
	ht := newResumeBackoffHistory(t)
	initResumeBackoffDriver(t, ht)
	ht.d.info.HistoryFill = "local"
	ht.d.dualTrack = true
	ht.d.inAnchorStep = false
	ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)

	runStart := ht.clock.Now()
	quietUntil := runStart.Add(30 * time.Minute)
	localRestUntil := runStart.Add(10 * time.Minute)
	ht.d.remotePacer.notBefore = quietUntil
	ht.d.remotePacer.waiting = "quiet"
	ht.d.remotePacer.notBeforeLogged = true
	ht.d.localPacer.notBefore = localRestUntil
	ht.d.localPacer.waiting = "resting"
	ht.d.localPacer.mult = 8

	resetFired := false
	ht.d.sleep = func(ctx context.Context, d time.Duration) error {
		if err := ht.clock.Sleep(ctx, d); err != nil {
			return err
		}
		if !resetFired && ht.clock.Now().Sub(runStart) >= historyWaitStep {
			resetFired = true
			mustCallResume(t, ht, `{"source":"chat","slow":false}`)
		}
		return nil
	}

	var calledAt time.Time
	if _, err := ht.d.call(context.Background(), ht.d.remotePacer, historyImageMethod, testSource, "a", true,
		func(context.Context) (int, string, string, error) {
			calledAt = ht.clock.Now()
			return 1, "ok", "", nil
		}); err != nil {
		t.Fatalf("call(archive_media) during carried-over quiet: %v", err)
	}
	if !resetFired {
		t.Fatal("backoff reset did not fire during carried-over quiet wait")
	}
	if calledAt.Before(quietUntil) {
		t.Fatalf("remote call ran early at %v before carried-over quiet deadline %v (short by %v)",
			calledAt, quietUntil, quietUntil.Sub(calledAt))
	}
	if !ht.d.localPacer.notBefore.IsZero() || ht.d.localPacer.mult != 1 {
		t.Fatalf("localPacer resting deadline was not cleared by backoff reset: notBefore=%v mult=%v",
			ht.d.localPacer.notBefore, ht.d.localPacer.mult)
	}
}

// TestAnchorStepQuietYieldsErrLocalWorkReadyOnBackoffReset verifies that while stepAnchors
// waits out a remote quiet period with localPacer resting, an explicit normal resume that
// unblocks localPacer yields errLocalWorkReady instead of either issuing the remote call
// early or stalling local work behind the remote quiet window.
func TestAnchorStepQuietYieldsErrLocalWorkReadyOnBackoffReset(t *testing.T) {
	ht := newResumeBackoffHistory(t)
	initResumeBackoffDriver(t, ht)
	ht.d.info.HistoryFill = "local"
	ht.d.dualTrack = true
	ht.d.inAnchorStep = true
	ht.d.remotePacer = newHistoryPacer(historyProfile(historyProfileCareful), mrand.New(mrand.NewPCG(7, 8)), time.UTC, ht.clock.Now(), time.Time{})
	ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)

	runStart := ht.clock.Now()
	quietUntil := runStart.Add(30 * time.Minute)
	localRestUntil := runStart.Add(10 * time.Minute)
	ht.d.remotePacer.notBefore = quietUntil
	ht.d.remotePacer.waiting = "quiet"
	ht.d.remotePacer.notBeforeLogged = true
	ht.d.localPacer.notBefore = localRestUntil
	ht.d.localPacer.waiting = "resting"
	ht.d.localPacer.mult = 8

	resetFired := false
	ht.d.sleep = func(ctx context.Context, d time.Duration) error {
		if err := ht.clock.Sleep(ctx, d); err != nil {
			return err
		}
		if !resetFired && ht.clock.Now().Sub(runStart) >= historyWaitStep {
			resetFired = true
			mustCallResume(t, ht, `{"source":"chat","slow":false}`)
		}
		return nil
	}

	called := false
	_, err := ht.d.call(context.Background(), ht.d.remotePacer, "history_anchors", testSource, "", false,
		func(context.Context) (int, string, string, error) {
			called = true
			return 0, "ok", "", nil
		})
	if !errors.Is(err, errLocalWorkReady) {
		t.Fatalf("call err = %v, want errLocalWorkReady (called=%v)", err, called)
	}
	if called {
		t.Fatal("remote anchor request ran during quiet window")
	}
	if !ht.d.remotePacer.notBefore.Equal(quietUntil) || ht.d.remotePacer.waiting != "quiet" {
		t.Fatalf("remote quiet deadline not preserved: notBefore=%v waiting=%q, want (%v, quiet)",
			ht.d.remotePacer.notBefore, ht.d.remotePacer.waiting, quietUntil)
	}
	if !ht.d.localPacer.notBefore.IsZero() || ht.d.localPacer.mult != 1 {
		t.Fatalf("localPacer resting deadline was not cleared: notBefore=%v mult=%v",
			ht.d.localPacer.notBefore, ht.d.localPacer.mult)
	}
}

// TestCallWithDetailsRechecksNotBeforeQuietAndLongRestAfterLockWait verifies that when
// callWithDetails queues behind d.calls.Lock() and time crosses a quiet boundary, a
// long-rest deadline, or an active pacer notBefore deadline, it unlocks, re-paces, and
// never dispatches the connector request before the deadline elapses.
func TestCallWithDetailsRechecksNotBeforeQuietAndLongRestAfterLockWait(t *testing.T) {
	for _, kind := range []string{"quiet_boundary", "long_rest_boundary", "not_before_active"} {
		t.Run(kind, func(t *testing.T) {
			ht := newResumeBackoffHistory(t)
			initResumeBackoffDriver(t, ht)
			ht.d.info.HistoryFill = "local"
			ht.d.dualTrack = true
			ht.d.inAnchorStep = false
			now := ht.clock.Now()
			ht.d.remotePacer = newHistoryPacer(historyProfile(historyProfileCareful), mrand.New(mrand.NewPCG(19, 23)), time.UTC, now, time.Time{})
			ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)
			ht.d.remotePacer.pace.LongRest = historyRange(15, 15)
			ht.d.remotePacer.ready = true

			var wantAtLeast time.Time
			switch kind {
			case "quiet_boundary":
				quietStart := now.Add(20 * time.Second)
				quietEnd := quietStart.Add(20 * time.Minute)
				ht.d.remotePacer.quietDay = now.UTC().Format("2006-01-02")
				ht.d.remotePacer.quiet = [][2]time.Time{{quietStart, quietEnd}}
				wantAtLeast = quietEnd
			case "long_rest_boundary":
				ht.d.remotePacer.callsSinceLongRest = 1
				ht.d.remotePacer.nextLongRest = now.Add(20 * time.Second)
				wantAtLeast = now.Add(30*time.Second + 15*time.Minute)
			case "not_before_active":
				wantAtLeast = now.Add(15 * time.Minute)
			}

			// Hold d.calls so callWithDetails takes the slow Lock() path, advance the virtual
			// clock across the boundary while the caller is blocked on the mutex, then release.
			// With ready=true and image=false, paced() waits 0s, calls gate(), and returns so
			// callWithDetails immediately hits TryLock() (which fails) and blocks on Lock().
			ht.d.calls.Lock()
			inPacedDone := make(chan struct{})
			gateCalls := 0
			origCfg := ht.d.cfg
			ht.d.cfg = func(ctx context.Context) *history.KBHistory {
				gateCalls++
				if gateCalls == 1 {
					close(inPacedDone)
				}
				return origCfg(ctx)
			}

			var calledAt time.Time
			errCh := make(chan error, 1)
			go func() {
				_, err := ht.d.call(context.Background(), ht.d.remotePacer, historyImageMethod, testSource, "a", false,
					func(context.Context) (int, string, string, error) {
						calledAt = ht.clock.Now()
						return 1, "ok", "", nil
					})
				errCh <- err
			}()

			<-inPacedDone
			ht.clock.Advance(30 * time.Second)
			if kind == "not_before_active" {
				// Simulate a surviving future notBefore while waiting behind d.calls.Lock().
				ht.d.remotePacer.notBefore = wantAtLeast
				ht.d.remotePacer.waiting = "resting"
				ht.d.remotePacer.notBeforeLogged = true
			}
			ht.d.calls.Unlock()

			if err := <-errCh; err != nil {
				t.Fatalf("call(%s): %v", kind, err)
			}
			if calledAt.IsZero() {
				t.Fatalf("%s: request was never executed", kind)
			}
			if calledAt.Before(wantAtLeast) {
				t.Fatalf("%s: call ran at %v before deadline %v (short by %v)",
					kind, calledAt, wantAtLeast, wantAtLeast.Sub(calledAt))
			}
			if ht.d.remotePacer.notBefore.After(calledAt) || !ht.d.remotePacer.quietUntil(calledAt).IsZero() || ht.d.remotePacer.longRestDue(calledAt) {
				t.Fatalf("%s: post-lock deadline invariant broken at %v", kind, calledAt)
			}
		})
	}
}

// TestDualTrackWaitGateProperty is a bounded seeded state-machine property test for the
// dual-track wait gate and pacer protocol (call.go wait/waitGate/paced/callWithDetails).
// Across deterministic seeds it explores combinations of caller mode (scheduler wait vs
// paced remote media / chat-scoped anchor / account-wide anchor step / lock contention),
// deadline type (carried resting, batch rest, carried quiet, scheduled quiet, long rest,
// hard pause), local track state, and mid-wait events (pollDeferred local wakeup, explicit
// backoff reset, context cancellation, STOP file, or normal completion), verifying every
// protocol safety/liveness invariant and enforcing non-vacuous coverage across all branches.
func TestDualTrackWaitGateProperty(t *testing.T) {
	type callerMode int
	const (
		modeSchedulerRemote callerMode = iota
		modeSchedulerLocal
		modeSchedulerRetryWait
		modePacedMedia
		modePacedChatAnchor
		modePacedAnchorStep
		modePacedLockBoundary
		modeCount
	)

	type deadlineKind int
	const (
		dlCarriedResting deadlineKind = iota
		dlBatchRest
		dlCarriedQuiet
		dlScheduledQuiet
		dlLongRest
		dlPaused
		dlCount
	)

	type midEvent int
	const (
		evNone midEvent = iota
		evPollDeferred
		evBackoffReset
		evPollThenReset
		evCtxCancel
		evStopFile
		evCount
	)

	type covCounts struct {
		trials                      int
		pacedMediaLocalWakeup       int
		pacedChatAnchorLocalWakeup  int
		pacedQuietBackoffReset      int
		anchorStepYieldLocalWakeup  int
		anchorStepYieldBackoffReset int
		schedulerRemoteWakeup       int
		schedulerQuietBackoffWakeup int
		schedulerRetryWakeup        int
		lockBoundaryQuietOrLongRest int
		pausedInviolable            int
		ctxCanceledPreserved        int
		stopFilePreserved           int
		restingClearedByReset       int
		normalCompletion            int
	}
	var cov covCounts

	const numSeeds = 72
	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := mrand.New(mrand.NewPCG(seed, seed*0x9e3779b97f4a7c15+1))
		// Guarantee systematic exploration across modes while randomizing combinations per seed.
		for step := 0; step < 3; step++ {
			cov.trials++
			mode := callerMode((int(seed)*3 + step) % int(modeCount))
			dl := deadlineKind(rng.IntN(int(dlCount)))
			ev := midEvent(rng.IntN(int(evCount)))
			localRestActive := rng.IntN(2) == 1

			// Normalize deadline to what is structurally reachable for scheduler modes.
			switch mode {
			case modeSchedulerRemote:
				switch dl {
				case dlBatchRest, dlLongRest:
					dl = dlCarriedResting
				case dlScheduledQuiet:
					dl = dlCarriedQuiet
				}
			case modeSchedulerLocal:
				switch dl {
				case dlBatchRest, dlLongRest, dlScheduledQuiet:
					dl = dlCarriedQuiet
				case dlPaused:
					dl = dlCarriedResting
				}
			case modeSchedulerRetryWait:
				dl = dlCarriedResting // remote holds resting so backoffReset can unblock it
				localRestActive = false
			case modePacedLockBoundary:
				if rng.IntN(2) == 0 {
					dl = dlScheduledQuiet
				} else {
					dl = dlLongRest
				}
				if ev == evCtxCancel || ev == evStopFile {
					ev = evNone
				}
			}

			// Ensure anchor-step quiet + backoff-reset unblocking local rest is frequently explored.
			if mode == modePacedAnchorStep && (ev == evBackoffReset || ev == evPollThenReset) {
				dl = dlCarriedQuiet
				localRestActive = true
			}
			// Ensure paced media/chat-anchor quiet + backoff reset is frequently explored.
			if (mode == modePacedMedia || mode == modePacedChatAnchor) && ev == evBackoffReset && rng.IntN(2) == 0 {
				dl = dlCarriedQuiet
				localRestActive = true
			}

			ht := newResumeBackoffHistory(t)
			initResumeBackoffDriver(t, ht)
			ht.d.info.HistoryFill = "local"
			ht.d.dualTrack = true
			ht.d.inAnchorStep = mode == modePacedAnchorStep
			now := ht.clock.Now()
			ht.d.remotePacer = newHistoryPacer(historyProfile(historyProfileCareful), mrand.New(mrand.NewPCG(seed+100, uint64(step+1))), time.UTC, now, time.Time{})
			ht.d.remotePacer.pace.QuietPerDay = historyRange(0, 0)
			ht.d.remotePacer.pace.Interval = historyRange(2, 2)
			ht.d.remotePacer.pace.ImageInterval = historyRange(6, 6)
			ht.d.remotePacer.pace.Rest = historyRange(8, 8)
			ht.d.remotePacer.pace.LongRest = historyRange(12, 12)
			ht.d.remotePacer.quietDay = now.UTC().Format("2006-01-02")
			ht.d.remotePacer.quiet = nil
			ht.d.remotePacer.mult = 4

			ht.d.localPacer = newHistoryPacer(historyProfile(historyProfileLocal), mrand.New(mrand.NewPCG(seed+200, uint64(step+1))), time.UTC, now, time.Time{})
			ht.d.localPacer.pace.QuietPerDay = historyRange(0, 0)
			ht.d.localPacer.mult = 4

			dur := time.Duration(3+rng.IntN(5)) * time.Minute
			var deadline time.Time
			var waitState string

			switch mode {
			case modeSchedulerLocal:
				if dl == dlCarriedQuiet {
					waitState = "quiet"
					deadline = now.Add(dur)
					ht.d.localPacer.notBefore = deadline
					ht.d.localPacer.waiting = "quiet"
					// Remote has a resting deadline so backoffReset can unblock remote track.
					ht.d.remotePacer.notBefore = now.Add(dur + 2*time.Minute)
					ht.d.remotePacer.waiting = "resting"
				} else {
					waitState = "resting"
					deadline = now.Add(dur)
					ht.d.localPacer.notBefore = deadline
					ht.d.localPacer.waiting = "resting"
				}
			case modeSchedulerRetryWait:
				waitState = "retry_wait"
				deadline = now.Add(dur)
				ht.d.remotePacer.notBefore = now.Add(dur + 2*time.Minute)
				ht.d.remotePacer.waiting = "resting"
			case modePacedLockBoundary:
				ht.d.remotePacer.ready = true
				if dl == dlScheduledQuiet {
					qStart := now.Add(15 * time.Second)
					qEnd := qStart.Add(dur)
					ht.d.remotePacer.quiet = [][2]time.Time{{qStart, qEnd}}
					deadline = qEnd
				} else {
					ht.d.remotePacer.callsSinceLongRest = 1
					ht.d.remotePacer.nextLongRest = now.Add(15 * time.Second)
					deadline = now.Add(20*time.Second + 12*time.Minute)
				}
			default:
				if localRestActive {
					ht.d.localPacer.notBefore = now.Add(dur + time.Minute)
					ht.d.localPacer.waiting = "resting"
				}
				switch dl {
				case dlCarriedResting:
					waitState = "resting"
					deadline = now.Add(dur)
					ht.d.remotePacer.notBefore = deadline
					ht.d.remotePacer.waiting = "resting"
					ht.d.remotePacer.notBeforeLogged = true
				case dlBatchRest:
					waitState = "resting"
					ht.d.remotePacer.batchLeft = 0
					deadline = now.Add(8 * time.Minute)
				case dlCarriedQuiet:
					waitState = "quiet"
					deadline = now.Add(dur)
					ht.d.remotePacer.notBefore = deadline
					ht.d.remotePacer.waiting = "quiet"
					ht.d.remotePacer.notBeforeLogged = true
				case dlScheduledQuiet:
					waitState = "quiet"
					deadline = now.Add(dur)
					ht.d.remotePacer.quiet = [][2]time.Time{{now.Add(-time.Second), deadline}}
				case dlLongRest:
					waitState = "resting"
					ht.d.remotePacer.callsSinceLongRest = 1
					ht.d.remotePacer.nextLongRest = now.Add(-time.Second)
					deadline = now.Add(12 * time.Minute)
				case dlPaused:
					waitState = "paused"
					deadline = now.Add(dur)
					ht.d.remotePacer.notBefore = deadline
					ht.d.remotePacer.waiting = "paused"
					ht.d.remotePacer.notBeforeLogged = true
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			pollFired := false
			resetFired := false
			canceledFired := false
			stopFired := false

			ht.d.pollDeferred = func(context.Context) (bool, error) {
				if (ev == evPollDeferred || ev == evPollThenReset) && !pollFired && ht.clock.Now().Sub(now) >= historyWaitStep {
					pollFired = true
					return true, nil
				}
				return false, nil
			}
			ht.d.sleep = func(sctx context.Context, d time.Duration) error {
				if err := ht.clock.Sleep(sctx, d); err != nil {
					return err
				}
				elapsed := ht.clock.Now().Sub(now)
				switch ev {
				case evBackoffReset:
					if !resetFired && elapsed >= historyWaitStep {
						resetFired = true
						mustCallResume(t, ht, `{"source":"chat","slow":false}`)
					}
				case evPollThenReset:
					if !resetFired && elapsed >= 2*historyWaitStep {
						resetFired = true
						mustCallResume(t, ht, `{"source":"chat","slow":false}`)
					}
				case evCtxCancel:
					if !canceledFired && elapsed >= historyWaitStep {
						canceledFired = true
						cancel()
					}
				case evStopFile:
					if !stopFired && elapsed >= historyWaitStep {
						stopFired = true
						if err := writeStop(ht.e, stopRecord{At: ht.clock.Now(), By: "tool", historyReason: NewReason("stop_file")}); err != nil {
							t.Errorf("writeStop: %v", err)
						}
					}
				}
				return nil
			}

			switch mode {
			case modeSchedulerRemote:
				err := ht.d.wait(ctx, ht.d.remotePacer, dur, waitState, historyReason{})
				finishedAt := ht.clock.Now()
				switch ev {
				case evCtxCancel:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("seed=%d step=%d schedulerRemote cancel: err=%v, want context.Canceled", seed, step, err)
					}
					if !ht.d.remotePacer.notBefore.Equal(deadline) {
						t.Fatalf("seed=%d step=%d schedulerRemote cancel lost notBefore: got %v, want %v", seed, step, ht.d.remotePacer.notBefore, deadline)
					}
					cov.ctxCanceledPreserved++
				case evStopFile:
					var h *Halt
					if !errors.As(err, &h) || !h.fromGate {
						t.Fatalf("seed=%d step=%d schedulerRemote stop: err=%v, want gate Halt", seed, step, err)
					}
					if !ht.d.remotePacer.notBefore.Equal(deadline) {
						t.Fatalf("seed=%d step=%d schedulerRemote stop lost notBefore: got %v, want %v", seed, step, ht.d.remotePacer.notBefore, deadline)
					}
					cov.stopFilePreserved++
				default:
					if err != nil {
						t.Fatalf("seed=%d step=%d schedulerRemote(state=%s ev=%d): unexpected err=%v", seed, step, waitState, ev, err)
					}
					switch {
					case waitState == "paused":
						if finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d paused shortened: finished %v < %v", seed, step, finishedAt, deadline)
						}
						cov.pausedInviolable++
					case (ev == evPollDeferred || ev == evPollThenReset) && (waitState == "resting" || waitState == "quiet"):
						if !finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d schedulerRemote(%s) failed to wake early on pollDeferred", seed, step, waitState)
						}
						if !ht.d.remotePacer.notBefore.Equal(deadline) || ht.d.remotePacer.waiting != waitState {
							t.Fatalf("seed=%d step=%d schedulerRemote wakeup corrupted remote deadline: (%v, %q) want (%v, %q)",
								seed, step, ht.d.remotePacer.notBefore, ht.d.remotePacer.waiting, deadline, waitState)
						}
						if st := readStatus(ht.data)[testSource]; st.Pace == nil || !st.Pace.NotBefore.Equal(deadline) {
							t.Fatalf("seed=%d step=%d schedulerRemote wakeup lost disk deadline: %+v", seed, step, st.Pace)
						}
						cov.schedulerRemoteWakeup++
					case ev == evBackoffReset && waitState == "resting":
						if !finishedAt.Before(deadline) || !ht.d.remotePacer.notBefore.IsZero() || ht.d.remotePacer.mult != 1 {
							t.Fatalf("seed=%d step=%d resting not cleared on backoffReset", seed, step)
						}
						cov.restingClearedByReset++
					case ev == evBackoffReset && waitState == "quiet" && localRestActive:
						if !finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d schedulerRemote(quiet) failed to yield when local resting cleared", seed, step)
						}
						if !ht.d.remotePacer.notBefore.Equal(deadline) || ht.d.remotePacer.waiting != "quiet" {
							t.Fatalf("seed=%d step=%d quiet deadline lost on reset yield: (%v, %q)",
								seed, step, ht.d.remotePacer.notBefore, ht.d.remotePacer.waiting)
						}
						if !ht.d.localPacer.notBefore.IsZero() {
							t.Fatalf("seed=%d step=%d local resting not cleared", seed, step)
						}
						cov.schedulerQuietBackoffWakeup++
					default:
						if finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d schedulerRemote(%s ev=%d) ended early: %v < %v", seed, step, waitState, ev, finishedAt, deadline)
						}
						cov.normalCompletion++
					}
				}

			case modeSchedulerLocal:
				err := ht.d.wait(ctx, ht.d.localPacer, dur, waitState, historyReason{})
				finishedAt := ht.clock.Now()
				switch ev {
				case evCtxCancel:
					if !errors.Is(err, context.Canceled) || !ht.d.localPacer.notBefore.Equal(deadline) {
						t.Fatalf("seed=%d step=%d schedulerLocal cancel: err=%v notBefore=%v", seed, step, err, ht.d.localPacer.notBefore)
					}
					cov.ctxCanceledPreserved++
				case evStopFile:
					var h *Halt
					if !errors.As(err, &h) || !h.fromGate || !ht.d.localPacer.notBefore.Equal(deadline) {
						t.Fatalf("seed=%d step=%d schedulerLocal stop: err=%v notBefore=%v", seed, step, err, ht.d.localPacer.notBefore)
					}
					cov.stopFilePreserved++
				default:
					if err != nil {
						t.Fatalf("seed=%d step=%d schedulerLocal: unexpected err=%v", seed, step, err)
					}
					if waitState == "quiet" && (ev == evBackoffReset || ev == evPollThenReset) {
						if !finishedAt.Before(deadline) || !ht.d.localPacer.notBefore.Equal(deadline) || !ht.d.remotePacer.notBefore.IsZero() {
							t.Fatalf("seed=%d step=%d schedulerLocal quiet reset: finished=%v localNB=%v remoteNB=%v",
								seed, step, finishedAt, ht.d.localPacer.notBefore, ht.d.remotePacer.notBefore)
						}
						cov.schedulerQuietBackoffWakeup++
					} else if waitState == "resting" && (ev == evBackoffReset || ev == evPollThenReset) {
						if !finishedAt.Before(deadline) || !ht.d.localPacer.notBefore.IsZero() {
							t.Fatalf("seed=%d step=%d schedulerLocal resting reset did not clear", seed, step)
						}
						cov.restingClearedByReset++
					} else {
						if finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d schedulerLocal(%s ev=%d) ended early: %v < %v", seed, step, waitState, ev, finishedAt, deadline)
						}
						cov.normalCompletion++
					}
				}

			case modeSchedulerRetryWait:
				err := ht.d.wait(ctx, nil, dur, "retry_wait", historyReason{})
				finishedAt := ht.clock.Now()
				switch ev {
				case evCtxCancel:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("seed=%d step=%d retry_wait cancel: err=%v", seed, step, err)
					}
					cov.ctxCanceledPreserved++
				case evStopFile:
					var h *Halt
					if !errors.As(err, &h) || !h.fromGate {
						t.Fatalf("seed=%d step=%d retry_wait stop: err=%v", seed, step, err)
					}
					cov.stopFilePreserved++
				default:
					if err != nil {
						t.Fatalf("seed=%d step=%d retry_wait: err=%v", seed, step, err)
					}
					if ev == evPollDeferred || ev == evPollThenReset || ev == evBackoffReset {
						if !finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d retry_wait did not wake early on ev=%d", seed, step, ev)
						}
						cov.schedulerRetryWakeup++
					} else {
						if finishedAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d retry_wait ended early", seed, step)
						}
						cov.normalCompletion++
					}
				}

			case modePacedLockBoundary:
				ht.d.calls.Lock()
				lockReached := make(chan struct{})
				gateCalls := 0
				origCfg := ht.d.cfg
				ht.d.cfg = func(gctx context.Context) *history.KBHistory {
					gateCalls++
					if gateCalls == 1 {
						close(lockReached)
					}
					return origCfg(gctx)
				}
				var calledAt time.Time
				errCh := make(chan error, 1)
				go func() {
					_, err := ht.d.call(ctx, ht.d.remotePacer, historyImageMethod, testSource, "a", false,
						func(context.Context) (int, string, string, error) {
							calledAt = ht.clock.Now()
							return 1, "ok", "", nil
						})
					errCh <- err
				}()
				<-lockReached
				ht.clock.Advance(20 * time.Second)
				ht.d.calls.Unlock()
				if err := <-errCh; err != nil {
					t.Fatalf("seed=%d step=%d lockBoundary: err=%v", seed, step, err)
				}
				if calledAt.IsZero() {
					t.Fatalf("seed=%d step=%d lockBoundary(%d): request never ran", seed, step, dl)
				}
				if dl == dlLongRest && (ev == evBackoffReset || ev == evPollThenReset) {
					// Explicit normal resume legitimately ends a resting long_rest after the boundary was entered.
					if !calledAt.After(now.Add(20 * time.Second)) {
						t.Fatalf("seed=%d step=%d lockBoundary(longRest+reset): did not enter rest wait before reset: %v", seed, step, calledAt)
					}
					cov.restingClearedByReset++
				} else if calledAt.Before(deadline) {
					t.Fatalf("seed=%d step=%d lockBoundary(dl=%d ev=%d): calledAt=%v < deadline=%v", seed, step, dl, ev, calledAt, deadline)
				}
				if ht.d.remotePacer.notBefore.After(calledAt) || !ht.d.remotePacer.quietUntil(calledAt).IsZero() || ht.d.remotePacer.longRestDue(calledAt) {
					t.Fatalf("seed=%d step=%d lockBoundary: pacer invariant violated at %v", seed, step, calledAt)
				}
				cov.lockBoundaryQuietOrLongRest++

			case modePacedMedia, modePacedChatAnchor, modePacedAnchorStep:
				method := historyImageMethod
				image := true
				if mode != modePacedMedia {
					method = "history_anchors"
					image = false
				}
				var calledAt time.Time
				_, err := ht.d.callWithDetails(ctx, ht.d.remotePacer, method, testSource, "a", image, callDetails{},
					func(context.Context) (int, string, string, error) {
						calledAt = ht.clock.Now()
						return 1, "ok", "", nil
					})

				// Universal safety invariant: whenever f actually runs, pc has NO active deadline.
				if !calledAt.IsZero() {
					if ht.d.remotePacer.notBefore.After(calledAt) {
						t.Fatalf("seed=%d step=%d mode=%d dl=%d ev=%d: remote call ran while notBefore=%v > calledAt=%v",
							seed, step, mode, dl, ev, ht.d.remotePacer.notBefore, calledAt)
					}
					if !ht.d.remotePacer.quietUntil(calledAt).IsZero() {
						t.Fatalf("seed=%d step=%d mode=%d: remote call ran during quiet at %v", seed, step, mode, calledAt)
					}
					if ht.d.remotePacer.longRestDue(calledAt) {
						t.Fatalf("seed=%d step=%d mode=%d: remote call ran while longRestDue at %v", seed, step, mode, calledAt)
					}
				}

				switch ev {
				case evCtxCancel:
					if !errors.Is(err, context.Canceled) || !calledAt.IsZero() {
						t.Fatalf("seed=%d step=%d mode=%d cancel: err=%v calledAt=%v", seed, step, mode, err, calledAt)
					}
					if !ht.d.remotePacer.notBefore.Equal(deadline) {
						t.Fatalf("seed=%d step=%d mode=%d cancel lost notBefore=%v want %v",
							seed, step, mode, ht.d.remotePacer.notBefore, deadline)
					}
					cov.ctxCanceledPreserved++
				case evStopFile:
					var h *Halt
					if !errors.As(err, &h) || !h.fromGate || !calledAt.IsZero() {
						t.Fatalf("seed=%d step=%d mode=%d stop: err=%v calledAt=%v", seed, step, mode, err, calledAt)
					}
					if !ht.d.remotePacer.notBefore.Equal(deadline) {
						t.Fatalf("seed=%d step=%d mode=%d stop lost notBefore=%v want %v",
							seed, step, mode, ht.d.remotePacer.notBefore, deadline)
					}
					cov.stopFilePreserved++
				default:
					expectAnchorPollYield := mode == modePacedAnchorStep && (ev == evPollDeferred || ev == evPollThenReset) &&
						(waitState == "resting" || waitState == "quiet")
					expectAnchorResetYield := mode == modePacedAnchorStep && ev == evBackoffReset &&
						waitState == "quiet" && localRestActive
					expectResetClear := waitState == "resting" && (ev == evBackoffReset || (ev == evPollThenReset && !expectAnchorPollYield))

					switch {
					case expectAnchorPollYield:
						if !errors.Is(err, errLocalWorkReady) || !calledAt.IsZero() {
							t.Fatalf("seed=%d step=%d anchorStep pollDeferred: err=%v calledAt=%v", seed, step, err, calledAt)
						}
						if !ht.d.remotePacer.notBefore.Equal(deadline) {
							t.Fatalf("seed=%d step=%d anchorStep pollDeferred lost notBefore=%v want %v",
								seed, step, ht.d.remotePacer.notBefore, deadline)
						}
						cov.anchorStepYieldLocalWakeup++
					case expectAnchorResetYield:
						if !errors.Is(err, errLocalWorkReady) || !calledAt.IsZero() {
							t.Fatalf("seed=%d step=%d anchorStep backoffReset: err=%v calledAt=%v", seed, step, err, calledAt)
						}
						if !ht.d.remotePacer.notBefore.Equal(deadline) || ht.d.remotePacer.waiting != "quiet" {
							t.Fatalf("seed=%d step=%d anchorStep backoffReset lost quiet deadline: (%v, %q)",
								seed, step, ht.d.remotePacer.notBefore, ht.d.remotePacer.waiting)
						}
						if !ht.d.localPacer.notBefore.IsZero() {
							t.Fatalf("seed=%d step=%d anchorStep backoffReset did not clear local resting", seed, step)
						}
						cov.anchorStepYieldBackoffReset++
					case expectResetClear:
						if err != nil || calledAt.IsZero() {
							t.Fatalf("seed=%d step=%d mode=%d resetClear: err=%v calledAt=%v", seed, step, mode, err, calledAt)
						}
						if !calledAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d mode=%d resting not shortened by explicit reset: calledAt=%v deadline=%v",
								seed, step, mode, calledAt, deadline)
						}
						cov.restingClearedByReset++
					default:
						if err != nil || calledAt.IsZero() {
							t.Fatalf("seed=%d step=%d mode=%d dl=%d ev=%d: err=%v calledAt=%v", seed, step, mode, dl, ev, err, calledAt)
						}
						if calledAt.Before(deadline) {
							t.Fatalf("seed=%d step=%d mode=%d dl=%d ev=%d: remote call violated deadline: calledAt=%v < %v (short by %v)",
								seed, step, mode, dl, ev, calledAt, deadline, deadline.Sub(calledAt))
						}
						switch {
						case waitState == "paused":
							cov.pausedInviolable++
						case mode == modePacedMedia && pollFired:
							cov.pacedMediaLocalWakeup++
						case mode == modePacedChatAnchor && pollFired:
							cov.pacedChatAnchorLocalWakeup++
						case (mode == modePacedMedia || mode == modePacedChatAnchor) && waitState == "quiet" && resetFired && localRestActive:
							if !ht.d.localPacer.notBefore.IsZero() {
								t.Fatalf("seed=%d step=%d local rest not cleared during remote quiet", seed, step)
							}
							cov.pacedQuietBackoffReset++
						default:
							cov.normalCompletion++
						}
					}
				}
			}
		}
	}

	// Anti-vacuity gates: every dual-track wait gate transition class must have been exercised.
	checks := []struct {
		name  string
		count int
		min   int
	}{
		{"trials", cov.trials, numSeeds * 3},
		{"pacedMediaLocalWakeup", cov.pacedMediaLocalWakeup, 3},
		{"pacedChatAnchorLocalWakeup", cov.pacedChatAnchorLocalWakeup, 3},
		{"pacedQuietBackoffReset", cov.pacedQuietBackoffReset, 2},
		{"anchorStepYieldLocalWakeup", cov.anchorStepYieldLocalWakeup, 3},
		{"anchorStepYieldBackoffReset", cov.anchorStepYieldBackoffReset, 2},
		{"schedulerRemoteWakeup", cov.schedulerRemoteWakeup, 3},
		{"schedulerQuietBackoffWakeup", cov.schedulerQuietBackoffWakeup, 2},
		{"schedulerRetryWakeup", cov.schedulerRetryWakeup, 4},
		{"lockBoundaryQuietOrLongRest", cov.lockBoundaryQuietOrLongRest, 6},
		{"pausedInviolable", cov.pausedInviolable, 4},
		{"ctxCanceledPreserved", cov.ctxCanceledPreserved, 6},
		{"stopFilePreserved", cov.stopFilePreserved, 6},
		{"restingClearedByReset", cov.restingClearedByReset, 4},
		{"normalCompletion", cov.normalCompletion, 10},
	}
	for _, c := range checks {
		if c.count < c.min {
			t.Fatalf("dual-track wait gate property anti-vacuity failure: %s hit %d times, want >= %d (full=%+v)",
				c.name, c.count, c.min, cov)
		}
	}
}
