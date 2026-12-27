package agentdelivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReservationsBoundedCompletedKeysAndInFlightProtection(t *testing.T) {
	var r Reservations
	entered := make(chan struct{})
	release := make(chan struct{})
	var slowDone sync.WaitGroup
	slowDone.Add(1)
	go func() {
		defer slowDone.Done()
		attempted, err := r.Do("inflight-key", func() error {
			close(entered)
			<-release
			return nil
		})
		if !attempted || err != nil {
			t.Errorf("in-flight reservation = (%v, %v), want (true, nil)", attempted, err)
		}
	}()
	<-entered

	const total = 4500
	for i := range total {
		key := fmt.Sprintf("completed-%d", i)
		attempted, err := r.Do(key, func() error { return nil })
		if !attempted || err != nil {
			t.Fatalf("Do(%q) = (%v, %v), want (true, nil)", key, attempted, err)
		}
	}

	// Overlapping call for the still-active in-flight key must remain deduplicated even after thousands of completions.
	if attempted, err := r.Do("inflight-key", func() error {
		t.Fatal("in-flight key ran twice after completions")
		return nil
	}); attempted || err != nil {
		t.Fatalf("overlapping in-flight Do = (%v, %v), want (false, nil)", attempted, err)
	}

	close(release)
	slowDone.Wait()

	r.mu.Lock()
	size := len(r.keys)
	r.mu.Unlock()
	if size > 4096 {
		t.Fatalf("completed reservations grew unbounded: len(keys) = %d, want <= 4096", size)
	}
}

func TestDeliverWakeAttemptCountersNeverUnderflow(t *testing.T) {
	turn := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	due := turn.Add(5 * time.Minute)
	for _, kind := range []string{"woke", "continued"} {
		t.Run(kind, func(t *testing.T) {
			row := db.SessionWork{
				MachineID: "box",
				SessionID: "s1",
				TurnAt:    turn,
				WakeAt:    &due,
				Work:      proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: due},
			}
			DeliverWake(context.Background(), row, kind, turn.Add(10*time.Minute), false, "",
				func() (db.SessionWork, bool) { return row, true },
				func(apply func(db.SessionWork, bool) (db.SessionWork, bool)) {
					if next, ok := apply(row, true); ok {
						row = next
					}
				},
				func(context.Context, string) error { return errors.New("temporary error") },
			)
			if row.Wakes < 0 || row.Retries < 0 {
				t.Fatalf("negative attempt counters after failed delivery: wakes=%d retries=%d", row.Wakes, row.Retries)
			}
		})
	}
}

func TestStartCIWatchRejectsOverflowAndUnsafeRepoSegments(t *testing.T) {
	turnEnd := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	at := turnEnd.Add(10 * time.Minute)

	cases := []struct {
		name     string
		text     string
		artifact *proto.WorkArtifact
	}{
		{
			name: "overflowing bare hash number",
			text: "Waiting for CI on #99999999999999999999999",
		},
		{
			name: "two distinct overflowing numbers",
			text: "Waiting for CI on #99999999999999999999999 and #88888888888888888888888",
		},
		{
			name: "overflowing pull URL",
			text: "Waiting for CI on https://github.com/example/repo/pull/99999999999999999999999",
		},
		{
			name: "dot-dot owner in URL",
			text: "Waiting for CI on https://github.com/../evil/pull/12",
		},
		{
			name: "dot-dot repo in URL",
			text: "Waiting for CI on https://github.com/example/../pull/12",
		},
		{
			name: "leading hyphen owner in URL",
			text: "Waiting for CI on https://github.com/--flag/repo/pull/12",
		},
		{
			name:     "dot-dot repo in PR artifact",
			text:     "Waiting for CI",
			artifact: &proto.WorkArtifact{Kind: proto.WorkArtifactPR, Ref: "../evil#12"},
		},
		{
			name:     "leading hyphen owner in PR artifact",
			text:     "Waiting for CI",
			artifact: &proto.WorkArtifact{Kind: proto.WorkArtifactPR, Ref: "-bad/repo#12"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := proto.Session{SessionID: "ci", Cwd: "/repo", Status: proto.StatusDone, UpdatedAt: turnEnd, LastText: tc.text}
			e := db.SessionWork{
				MachineID: "box",
				SessionID: "ci",
				TurnAt:    turnEnd,
				WakeAt:    &at,
				Work:      proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: "CI", WakeAt: at},
			}
			if tc.artifact != nil {
				e.Work.Artifacts = []proto.WorkArtifact{*tc.artifact}
			}
			StartCIWatch(c, &e, turnEnd, "", "")
			if e.Work.CI != nil {
				t.Fatalf("unexpected CI watch registered: %+v", e.Work.CI)
			}
		})
	}

	// StartRuntimeCIWatch must also reject unsafe repo segments and nil inputs without panicking.
	w := &assistantwire.TaskWaitState{
		WaitingOn: assistantwire.WaitExternal,
		Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: "https://github.com/../evil/pull/12"},
	}
	e := db.SessionWork{}
	if StartRuntimeCIWatch(assistantwire.TaskPhaseWaiting, w, "https://github.com/../evil/pull/12", func(a, b string) bool { return a == b }, true, &e, turnEnd, at) {
		t.Fatalf("StartRuntimeCIWatch accepted traversal repo: %+v", e.Work.CI)
	}
	if CIWaitIntent(nil) {
		t.Fatal("CIWaitIntent(nil) returned true")
	}
	StartCIWatch(proto.Session{}, nil, turnEnd, "", "")
	KeepCIWatch(nil, turnEnd, "example/repo", 12)
	KeepCIWatch(&db.SessionWork{}, turnEnd, "example/repo", 12)
	if StartRuntimeCIWatch(assistantwire.TaskPhaseWaiting, w, "https://github.com/example/repo/pull/12", nil, true, nil, turnEnd, at) {
		t.Fatal("StartRuntimeCIWatch accepted nil session work")
	}
}

func TestSameCIWatchMatchesAcrossTimezonesAndMonotonicClocks(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	base := time.Now()
	turn := base.Truncate(time.Microsecond)
	wake := turn.Add(time.Minute)
	fallbackLocal := base.Add(10 * time.Minute) // carries monotonic reading
	observedLocal := base.Add(2 * time.Minute).In(cst)

	a := db.SessionWork{
		MachineID: "box",
		SessionID: "ci",
		TurnAt:    turn.In(cst),
		WakeAt:    &wake,
		Work: proto.WorkState{
			CI: &proto.WorkCI{
				Repo:       "example/repo",
				Number:     42,
				FallbackAt: fallbackLocal,
				Observed:   "fp-1",
				ObservedAt: observedLocal,
			},
		},
	}
	wakeUTC := wake.UTC().Round(0)
	b := db.SessionWork{
		MachineID: "box",
		SessionID: "ci",
		TurnAt:    turn.UTC().Round(0),
		WakeAt:    &wakeUTC,
		Work: proto.WorkState{
			CI: &proto.WorkCI{
				Repo:       "example/repo",
				Number:     42,
				FallbackAt: fallbackLocal.UTC().Round(0),
				Observed:   "fp-1",
				ObservedAt: observedLocal.UTC().Round(0),
			},
		},
	}
	if !SameCIWatch(a, b) {
		t.Fatalf("SameCIWatch returned false for identical instant with different locations/monotonic clocks:\na=%+v\nb=%+v", a.Work.CI, b.Work.CI)
	}

	// KeepCIWatch should normalize FallbackAt and WakeAt to UTC without monotonic readings.
	localWake := time.Date(2026, 12, 24, 18, 0, 0, 0, cst)
	e := db.SessionWork{WakeAt: &localWake}
	KeepCIWatch(&e, localWake.Add(-30*time.Second), "example/repo", 7)
	if e.Work.CI.FallbackAt.Location() != time.UTC || e.WakeAt.Location() != time.UTC {
		t.Fatalf("KeepCIWatch did not normalize timestamps to UTC: fallback=%v wake=%v", e.Work.CI.FallbackAt.Location(), e.WakeAt.Location())
	}
}

func TestDecisionHistoryRenderBudgetWithTrimmedViewAndDedupIDs(t *testing.T) {
	// Duplicate todo IDs should only be read once, and nil logf must not panic on read error.
	reads := 0
	h := ReadDecisionHistory(t.Context(), []string{"todo_1", "todo_1", "todo_err"}, func(_ context.Context, id string, _ bool) ([]db.TodoDecisionRow, error) {
		reads++
		if id == "todo_err" {
			return nil, errors.New("boom")
		}
		return []db.TodoDecisionRow{{ID: "d1", Source: db.DecisionManual, Question: "Ship?", Choice: "Yes"}}, nil
	}, nil)
	if reads != 2 || len(h.rows) != 1 || !h.readFailed {
		t.Fatalf("reads=%d rows=%d readFailed=%v, want 2/1/true", reads, len(h.rows), h.readFailed)
	}

	// A user decision whose raw reason has lots of leading/trailing whitespace trimmed by ContextItem
	// must still be retained when its rendered view fits easily within the 32 KiB byte limit.
	huge := strings.Repeat("x", 35000)
	padded := strings.Repeat(" ", 33000) + "keep-this-reason"
	h2 := DecisionHistory{rows: []db.TodoDecisionRow{
		{ID: "big", Source: db.DecisionAgent, Question: "Oversized", Choice: huge},
		{ID: "user", Source: db.DecisionManual, Question: "Keep me", Choice: "Yes", Reason: padded},
	}}
	got := h2.Render("English", "Task", func(r db.TodoDecisionRow) prompts.TodoDecision {
		return prompts.TodoDecision{
			Question: prompts.ContextItem(r.Question),
			Choice:   prompts.ContextItem(r.Choice),
			Reason:   prompts.ContextItem(r.Reason),
			When:     "12-24 01:00",
			Source:   r.Source,
		}
	})
	if len(got) > maxDecisionBytes {
		t.Fatalf("rendered decision history exceeded limit: %d > %d", len(got), maxDecisionBytes)
	}
	if !strings.Contains(got, "Keep me") || !strings.Contains(got, "keep-this-reason") {
		t.Fatalf("trimmed user decision was dropped even though it fits: %s", got)
	}
}

func TestOverduePersistFailureReportsUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	r := decisionAnswerReceipt{
		Delivery:       "pending",
		ProbeMachine:   "box",
		ProbeSession:   "s1",
		ProbeID:        "msg-1",
		ProbePhase:     proto.SessionDeliveryQueued,
		NeedsReconcile: true,
		UpdatedAt:      now.Add(-3 * time.Hour),
		Wait:           decisionWait{Since: now.Add(-3 * time.Hour)},
	}
	before := r
	persistErr := errors.New("db unavailable")
	changed, err := r.Overdue(nil, now, i18n.En, func(_, _ *DecisionAnswerReceipt) error {
		return persistErr
	})
	if !errors.Is(err, persistErr) {
		t.Fatalf("err = %v, want %v", err, persistErr)
	}
	if changed {
		t.Fatalf("Overdue reported changed=true despite persist failure")
	}
	if r != before {
		t.Fatalf("receipt mutated despite persist failure: %+v", r)
	}
}

func TestFollowConfirmedSetsSettledDeliveryFields(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	r := decisionAnswerReceipt{
		Delivery:          "pending",
		ProbeMachine:      "box",
		ProbeSession:      "s1",
		ProbeID:           "msg-1",
		ProbePhase:        proto.SessionDeliveryQueued,
		NeedsReconcile:    true,
		LastError:         "transient timeout",
		TemporaryLinkedAt: now.Add(-time.Minute),
		UpdatedAt:         now.Add(-time.Minute),
		Wait:              decisionWait{Since: now.Add(-time.Minute)},
	}
	hand, late := r.Follow(context.Background(), func(_ context.Context, _, _ string, _, out any) error {
		out.(*proto.SessionEchoStatus).State = proto.EchoSeen
		return nil
	}, nil, now, i18n.En)
	if hand != nil || late {
		t.Fatalf("Follow returned hand=%v late=%v, want nil/false", hand, late)
	}
	if r.Delivery != "sent" || r.NeedsReconcile || r.ProbePhase != proto.SessionDeliveryDelivered ||
		!r.ConfirmedAt.Equal(now) || r.LastError != "" || !r.TemporaryLinkedAt.IsZero() {
		t.Fatalf("confirmed Follow left inconsistent delivery state: %+v", r)
	}
}

func TestReplacedIsolationDedupAndRollback(t *testing.T) {
	t1 := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	t2 := t1.Add(time.Minute)
	r1 := decisionAnswerReceipt{DecisionAskedAt: t1, Delivery: "pending", Choice: "A", UpdatedAt: time.Now().UTC()}
	r2 := decisionAnswerReceipt{DecisionAskedAt: t2, Delivery: "pending", Choice: "B", UpdatedAt: time.Now().UTC()}

	t.Run("saving returns isolated clone", func(t *testing.T) {
		var b Replaced
		b.Loaded("t1", []DecisionAnswerReceipt{r1})
		snap := b.Saving("t1", t2, time.Time{}, &r2)
		if len(snap) != 1 || snap[0].Choice != "A" {
			t.Fatalf("unexpected snap: %+v", snap)
		}
		snap[0].Choice = "MUTATED"
		if got := b.Left()["t1"]; len(got) != 1 || got[0].Choice != "A" {
			t.Fatalf("mutating Saving result corrupted internal state: %+v", got)
		}
	})

	t.Run("set on absent closed receipt reports unchanged", func(t *testing.T) {
		var b Replaced
		closed := decisionAnswerReceipt{DecisionAskedAt: t1, Delivery: "sent", UpdatedAt: time.Now().UTC().Add(-48 * time.Hour)}
		if b.Set("t1", closed) {
			t.Fatal("Set reported changed=true for absent closed receipt")
		}
	})

	t.Run("leave deduplicates same round", func(t *testing.T) {
		var b Replaced
		b.Saving("t1", t1, time.Time{}, &r1)
		updated := r1
		updated.LastError = "retry"
		b.Set("t1", updated)
		b.Saving("t1", t2, time.Time{}, &r2)
		if got := b.Left()["t1"]; len(got) != 1 {
			t.Fatalf("leave duplicated same round in left: %+v", got)
		}
	})

	t.Run("settle rollback restores prior entry even past late window", func(t *testing.T) {
		var b Replaced
		expired := decisionAnswerReceipt{
			DecisionAskedAt: t1,
			Delivery:        "sent",
			UpdatedAt:       time.Now().UTC().Add(-25 * time.Hour),
		}
		b.Loaded("t1", []DecisionAnswerReceipt{expired})
		cleared := expired
		cleared.Delivery = ""
		changed, err := b.Settle("t1", expired, cleared, func() error { return errors.New("save failed") })
		if changed || err == nil {
			t.Fatalf("Settle = (%v, %v), want (false, err)", changed, err)
		}
		if got := b.Left()["t1"]; len(got) != 1 || got[0] != expired {
			t.Fatalf("failed Settle did not restore previous entry: %+v", got)
		}
	})

	t.Run("keeps link handles nil receipt", func(t *testing.T) {
		var b Replaced
		if b.KeepsLink("t1", nil, false) {
			t.Fatal("KeepsLink(nil) returned true")
		}
	})
}

func TestPassToSuccessorResetsStaleOldAgentWaitWindow(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	r := decisionAnswerReceipt{
		Delivery:         "pending",
		UpdatedAt:        now.Add(-48 * time.Hour),
		ProbeMachine:     "box",
		ProbeSession:     "s1",
		ProbeID:          "msg-1",
		NeedsReconcile:   true,
		SuccessorRuntime: "claude",
		HandbackReason:   "resume_not_allowed",
		ProbePhase:       proto.SessionDeliveryRejected,
		Resume:           decisionResume{Required: true, Entity: "s1"},
		Wait: decisionWait{
			Since:     now.Add(-3 * time.Hour),
			Listed:    true,
			OutSince:  now.Add(-10 * time.Minute),
			RestSince: now.Add(-10 * time.Minute),
			Doubtful:  true,
		},
	}
	ctx := ForSuccessor(r.WithProbe(context.Background(), func(_, _ *DecisionAnswerReceipt) error { return nil }))
	if err := PassToSuccessor(ctx); err != nil {
		t.Fatalf("PassToSuccessor: %v", err)
	}
	stopped := []proto.Session{{MachineID: "box", SessionID: "s1", Status: proto.StatusOffline}}
	// First sweep after passing to successor must start a fresh confirmation window, not immediately hand back.
	if _, err := r.Overdue(stopped, now, i18n.En, func(_, _ *DecisionAnswerReceipt) error { return nil }); err != nil {
		t.Fatalf("Overdue(now): %v", err)
	}
	if r.HandbackPending() {
		t.Fatalf("stale old-agent wait immediately expired successor handoff: %+v", r)
	}
	// After confirmAtRest has elapsed, even with >24h old UpdatedAt, Overdue must hand back cleanly.
	if _, err := r.Overdue(stopped, now.Add(confirmAtRest), i18n.En, func(_, _ *DecisionAnswerReceipt) error { return nil }); err != nil {
		t.Fatalf("Overdue(+confirmAtRest): %v", err)
	}
	if !r.HandbackPending() || r.HandbackReason != handbackSuccessor {
		t.Fatalf("successor did not hand back after confirmAtRest: %+v", r)
	}
}

func TestReactionReconcileIgnoresEmptyOnceIDAndNilCallbacks(t *testing.T) {
	f := &reactionFake{
		sent: db.ReactionTurn{Machine: "m", Session: "s", OnceID: ""},
	}
	a := reactionService{
		Store: func() any { return f },
		Session: func(context.Context, string, string) (proto.Session, bool) {
			return proto.Session{Assistant: true, State: proto.StateIdle}, true
		},
		Call: func(_ context.Context, _, _ string, _, out any) error {
			p := out.(*struct {
				Items []proto.Item `json:"items"`
			})
			p.Items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: "ordinary message"}}
			return nil
		},
	}
	if err := a.reconcile(context.Background(), f); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if f.confirmed != 0 {
		t.Fatalf("empty OnceID matched ordinary transcript item and confirmed %d time(s)", f.confirmed)
	}

	// Zero-value Reactions and Reactions with nil optional callbacks must not panic.
	var empty Reactions
	empty.Promote(context.Background(), "m", "s")
	empty.Settle(context.Background(), assistantwire.ConversationSent{ClientMsgID: "c1", Outcome: assistantwire.ConversationDelivered})
	if _, err := empty.write(context.Background(), f, "m", "s", db.ReactionWrite{}); err != nil {
		t.Fatalf("write with nil Broadcast/Silent: %v", err)
	}
}

func TestConfirmRelayTranscriptRejectsInvalidSeqCursorAndEmptyOnceID(t *testing.T) {
	triedAt := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	t.Run("seq zero with has_more fails closed", func(t *testing.T) {
		found, err := ConfirmRelayTranscript(
			context.Background(), "relay-id", "", "relay", "relay", "",
			triedAt, 30*time.Second, false, false, 3,
			func(_ context.Context, _, _ int) ([]proto.Item, bool, error) {
				return []proto.Item{{Seq: 0, Role: "user", Kind: proto.KindText, TS: triedAt, Text: "other"}}, true, nil
			},
		)
		if found || err == nil {
			t.Fatalf("seq=0 with has_more returned found=%v err=%v, want false and non-nil error", found, err)
		}
	})

	t.Run("empty onceID does not match bare prefix ClientMsgID", func(t *testing.T) {
		found, err := ConfirmRelayTranscript(
			context.Background(), "", "", "relay", "relay", "",
			triedAt, 30*time.Second, false, false, 1,
			func(_ context.Context, _, _ int) ([]proto.Item, bool, error) {
				return []proto.Item{{
					Seq:         5,
					Role:        "user",
					Kind:        proto.KindText,
					TS:          triedAt,
					Text:        "unrelated text",
					ClientMsgID: proto.SegmentOnceIDPrefix,
				}}, false, nil
			},
		)
		if found || err != nil {
			t.Fatalf("empty onceID matched bare prefix: found=%v err=%v, want false/nil", found, err)
		}
	})
}

func TestRunWorkTurn1FailoverAllowsNilResultCallbacks(t *testing.T) {
	const err503 = "API Error: 503 no eligible upstream account is currently available"
	turnAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	sess := proto.Session{
		MachineID: "box", SessionID: "old-1", Status: proto.StatusDone,
		TurnError: err503, TurnErrorKind: proto.TurnErrorTransient, UpdatedAt: turnAt,
	}
	goodItems := func(_ context.Context, _, _ string, _ any, out any) error {
		res := out.(*struct {
			Items   []proto.Item `json:"items"`
			HasMore bool         `json:"has_more"`
		})
		res.Items = []proto.Item{{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do work"}}
		return nil
	}
	goodSelect := func(string, bool) (string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool, bool) {
		return "box", assistantwire.ResolvedLaunchWire{}, "gw-a", "opus", "gw-a", "sonnet", "", "Do work", "/repo", false, true
	}

	// Nil onLaunchErr must not panic when launch fails.
	if ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
		goodItems, nil, goodSelect,
		func(assistantwire.PlanTurn1Failover) bool { return true },
		nil,
		func() error { return nil },
		nil,
		func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
			return "", "", "", "", errors.New("launch boom")
		},
		nil, nil,
	); !ok {
		t.Fatal("expected handled=true on launch error")
	}

	// Nil onSuccess must not panic when launch succeeds.
	if ok := RunWorkTurn1Failover(context.Background(), nil, i18n.En, "box", sess, "no_account", err503,
		goodItems, nil, goodSelect,
		func(assistantwire.PlanTurn1Failover) bool { return true },
		nil,
		func() error { return nil },
		nil,
		func(string, assistantwire.ResolvedLaunchWire, string, string, string, string, string, string, string, bool) (string, string, string, string, error) {
			return "box", "new-1", "gw-a", "sonnet", nil
		},
		nil, nil,
	); !ok {
		t.Fatal("expected handled=true on launch success")
	}

	// Nil logf in PersistWorkTurn1Failover and RevertWorkTurn1Failover must not panic on DB error.
	if err := PersistWorkTurn1Failover(context.Background(), "box", "old-1", turnAt, turnAt, true,
		func(context.Context) (func(), error) { return func() {}, nil },
		func() (db.SessionWork, bool) { return db.SessionWork{}, false },
		func(context.Context, db.SessionWork) error { return errors.New("db fail") },
		func(db.SessionWork) {}, nil); err == nil {
		t.Fatal("expected DB error from PersistWorkTurn1Failover")
	}
	if err := RevertWorkTurn1Failover(context.Background(), "box", "old-1", turnAt, turnAt,
		func(context.Context) (func(), error) { return func() {}, nil },
		func() (db.SessionWork, bool) { return db.SessionWork{Turn1FailoverDone: true}, true },
		func(context.Context, db.SessionWork) error { return errors.New("db fail") },
		func(db.SessionWork) {}, nil); err == nil {
		t.Fatal("expected DB error from RevertWorkTurn1Failover")
	}
}

func TestRapidReservationsBoundedConcurrency(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var r Reservations
		var running atomic.Int32
		keySpace := rapid.IntRange(1, 24).Draw(t, "keySpace")
		steps := rapid.IntRange(10, 60).Draw(t, "steps")
		for step := range steps {
			key := fmt.Sprintf("k-%d", rapid.IntRange(0, keySpace-1).Draw(t, fmt.Sprintf("k%d", step)))
			shouldFail := rapid.Bool().Draw(t, fmt.Sprintf("fail%d", step))
			workers := rapid.IntRange(1, 4).Draw(t, fmt.Sprintf("w%d", step))
			gate := make(chan struct{})
			var wg sync.WaitGroup
			var attempts atomic.Int32
			for range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-gate
					attempted, _ := r.Do(key, func() error {
						if running.Add(1) < 1 {
							t.Errorf("invalid running counter")
						}
						defer running.Add(-1)
						if shouldFail {
							return errors.New("failed")
						}
						return nil
					})
					if attempted {
						attempts.Add(1)
					}
				}()
			}
			close(gate)
			wg.Wait()
			if !shouldFail && attempts.Load() > 1 {
				t.Fatalf("successful key %q executed %d times concurrently", key, attempts.Load())
			}
		}
		r.mu.Lock()
		n := len(r.keys)
		r.mu.Unlock()
		if n > 4096 {
			t.Fatalf("reservation map exceeded bound: %d", n)
		}
	})
}

func TestRapidReplacedInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const task = "todo_1"
		var b Replaced
		now := time.Now().UTC().Truncate(time.Second)
		rounds := []time.Time{
			now.Add(-3 * time.Hour),
			now.Add(-2 * time.Hour),
			now.Add(-1 * time.Hour),
			now.Add(-30 * time.Minute),
		}
		steps := rapid.IntRange(5, 40).Draw(t, "steps")
		for step := range steps {
			asked := rapid.SampledFrom(rounds).Draw(t, fmt.Sprintf("asked%d", step))
			delivery := rapid.SampledFrom([]string{"pending", "blocked", "sent", "none", ""}).Draw(t, fmt.Sprintf("del%d", step))
			stale := rapid.Bool().Draw(t, fmt.Sprintf("stale%d", step))
			updated := now
			if stale {
				updated = now.Add(-48 * time.Hour)
			}
			r := decisionAnswerReceipt{
				DecisionAskedAt: asked,
				Delivery:        delivery,
				Choice:          fmt.Sprintf("c-%d", step),
				UpdatedAt:       updated,
			}
			switch rapid.IntRange(0, 4).Draw(t, fmt.Sprintf("op%d", step)) {
			case 0:
				snap := b.Saving(task, asked, time.Time{}, &r)
				if len(snap) > 0 {
					orig := snap[0].Choice
					snap[0].Choice = "tampered"
					if got := b.Left()[task]; len(got) > 0 && got[0].Choice == "tampered" && orig != "tampered" {
						t.Fatal("Saving returned aliased internal slice")
					}
				}
			case 1:
				before := slices.Clone(b.Left()[task])
				changed := b.Set(task, r)
				after := b.Left()[task]
				if !r.open() && !slices.ContainsFunc(before, func(x decisionAnswerReceipt) bool { return x.DecisionAskedAt.Equal(asked) }) && changed {
					t.Fatal("Set reported changed for absent closed receipt")
				}
				if !changed && !slices.Equal(before, after) {
					t.Fatal("Set reported unchanged but mutated left")
				}
			case 2:
				before := slices.Clone(b.Left()[task])
				was := r
				if len(before) > 0 {
					was = before[0]
				}
				changed, err := b.Settle(task, was, r, func() error { return errors.New("disk error") })
				if changed || err == nil {
					if err == nil && changed {
						t.Fatal("Settle ignored failing save")
					}
				}
				if !slices.Equal(before, b.Left()[task]) {
					t.Fatalf("failed Settle did not restore exact prior state:\nbefore=%+v\nafter=%+v", before, b.Left()[task])
				}
			case 3:
				_ = b.Dropped(func(string) bool { return rapid.Bool().Draw(t, fmt.Sprintf("has%d", step)) })
			case 4:
				b.Loaded(task, []DecisionAnswerReceipt{r})
			}

			// Invariant: left[task] never contains duplicate DecisionAskedAt entries.
			seen := map[time.Time]bool{}
			for _, x := range b.Left()[task] {
				if seen[x.DecisionAskedAt] {
					t.Fatalf("duplicate round %s in left: %+v", x.DecisionAskedAt, b.Left()[task])
				}
				seen[x.DecisionAskedAt] = true
			}
		}
	})
}
