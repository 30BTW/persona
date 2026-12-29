package memoryapp

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func standingEntry(t *testing.T, id, text string, standing bool) Entry {
	t.Helper()
	e, ok, reason := FromWire(wire.MemoryEntry{
		ID:       id,
		Status:   "active",
		Standing: standing,
		Domain:   "work",
		Text:     text,
	})
	if !ok {
		t.Fatalf("FromWire(%s) rejected: %v", id, reason)
	}
	return e.AtSource("memory-ext", true, false)
}

func runStandingTurn(version *Version, batch []Entry, limit int) (string, []proto.AssistantEntry) {
	turn := version.Begin()
	selectedBatch, snap := turn.Select(batch)
	standingOnly := StandingOnly(selectedBatch)
	var assistantEntries []proto.AssistantEntry
	for _, e := range standingOnly {
		assistantEntries = append(assistantEntries, e.Assistant("English"))
	}
	section, kept := StandingWithActiveRecall(assistantEntries, "English", limit, false)
	turn.Remember(snap, kept)
	return section, kept
}

func TestStandingPinsRefreshImmediatelyOnRevokeEditAndAdd(t *testing.T) {
	var pins Pins
	ruleA := standingEntry(t, "rule-a", "Always include test evidence", true)
	ruleB := standingEntry(t, "rule-b", "Keep responses concise", true)
	note := standingEntry(t, "note-1", "Non-standing project fact", false)

	// Turn 1: pins both standing rules in an open conversation.
	v := pins.Open("mac", "open-chat", "")
	sec1, kept1 := runStandingTurn(v, []Entry{ruleA, ruleB, note}, 4096)
	if len(kept1) != 2 || !strings.Contains(sec1, "Always include test evidence") || !strings.Contains(sec1, "Keep responses concise") {
		t.Fatalf("turn 1 standing = %q (kept=%d)", sec1, len(kept1))
	}

	// Turn 2: unchanged standing list (even with a new non-standing entry and reversed order) stays locked identically.
	note2 := standingEntry(t, "note-2", "Another non-standing fact", false)
	sec2, kept2 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleB, note, ruleA, note2}, 4096)
	if sec2 != sec1 || len(kept2) != 2 {
		t.Fatalf("unchanged standing list drifted:\nturn1=%q\nturn2=%q", sec1, sec2)
	}

	// Turn 3: revoking ruleA removes it immediately on the next turn without waiting for compaction.
	sec3, kept3 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleB, note}, 4096)
	if len(kept3) != 1 || strings.Contains(sec3, "Always include test evidence") || !strings.Contains(sec3, "Keep responses concise") {
		t.Fatalf("revoked rule lingered on next turn:\n%s", sec3)
	}

	// Turn 4: editing ruleB switches the open conversation to the new wording on the next turn.
	ruleBEdited := standingEntry(t, "rule-b", "Use structured bullet summaries", true)
	sec4, kept4 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleBEdited, note}, 4096)
	if len(kept4) != 1 || strings.Contains(sec4, "Keep responses concise") || !strings.Contains(sec4, "Use structured bullet summaries") {
		t.Fatalf("edited rule did not refresh on next turn:\n%s", sec4)
	}

	// Turn 5: demoting the last standing rule to non-standing clears standing memory immediately.
	ruleBDemoted := standingEntry(t, "rule-b", "Use structured bullet summaries", false)
	sec5, kept5 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleBDemoted, note}, 4096)
	if len(kept5) != 0 || strings.Contains(sec5, "Use structured bullet summaries") {
		t.Fatalf("demoted last standing rule lingered:\n%s", sec5)
	}

	// Turn 6: adding a new standing rule delivers it immediately on the next turn.
	ruleC := standingEntry(t, "rule-c", "Verify links before reporting", true)
	sec6, kept6 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{ruleC, note}, 4096)
	if len(kept6) != 1 || !strings.Contains(sec6, "Verify links before reporting") {
		t.Fatalf("added standing rule missing on next turn:\n%s", sec6)
	}
}

func TestStandingPinsStayLockedUnderBudgetTrimWhenUnchanged(t *testing.T) {
	var pins Pins
	large := standingEntry(t, "rule-large", strings.Repeat("alpha ", 60), true)
	small := standingEntry(t, "rule-small", "Short standing rule", true)

	// Tight budget fits only the short standing rule (not large + small).
	secSmallOnly, _ := StandingWithActiveRecall([]proto.AssistantEntry{small.Assistant("English")}, "English", 4096, false)
	secBoth, _ := StandingWithActiveRecall([]proto.AssistantEntry{large.Assistant("English"), small.Assistant("English")}, "English", 4096, false)
	tightBudget := len(secSmallOnly) + 20
	if tightBudget >= len(secBoth) {
		t.Fatalf("expected tightBudget (%d) < len(secBoth) (%d)", tightBudget, len(secBoth))
	}
	sec1, kept1 := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{large, small}, tightBudget)
	if len(kept1) != 1 || !strings.Contains(sec1, "Short standing rule") {
		t.Fatalf("turn 1 tight budget = %q (kept=%d)", sec1, len(kept1))
	}
	st1 := pins.Open("mac", "open-chat", "").state.Load()

	// Subsequent turns with the same unchanged standing set keep the exact same pinned state and bytes.
	for i := range 3 {
		secN, keptN := runStandingTurn(pins.Open("mac", "open-chat", ""), []Entry{large, small}, tightBudget)
		if secN != sec1 || len(keptN) != len(kept1) || keptN[0].ID != kept1[0].ID {
			t.Fatalf("turn %d drifted under unchanged standing set:\nwant=%q\ngot=%q", i+2, sec1, secN)
		}
		if cur := pins.Open("mac", "open-chat", "").state.Load(); cur != st1 {
			t.Fatalf("turn %d replaced pinned state unnecessarily", i+2)
		}
	}
}

func TestStandingScopeKeyIsolatesVisibilityScopes(t *testing.T) {
	mainScene := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOwnerMain)
	leaderWorkA := NewScene("work", "work", []string{"alpha", "beta"}, "").WithCallerScene(wire.MemoryCallerSceneOwnerLeader)
	leaderWorkB := NewScene("work", "work", []string{"beta", "alpha"}, "").WithCallerScene(wire.MemoryCallerSceneOwnerLeader)
	ordinarySpace := NewScene("work", "work", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	feishuTopic := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneWorkSpace)
	outward := NewScene("", "", nil, "").WithCallerScene(wire.MemoryCallerSceneOutward)

	kMain := mainScene.StandingScopeKey("main", "English", true, true)
	kLeaderA := leaderWorkA.StandingScopeKey("leader", "English", true, true)
	kLeaderB := leaderWorkB.StandingScopeKey("leader", "English", true, true)
	kSpace := ordinarySpace.StandingScopeKey("", "English", true, true)
	kTopic := feishuTopic.StandingScopeKey("", "English", true, true)

	if kMain == "" || kLeaderA == "" || kSpace == "" || kTopic == "" {
		t.Fatalf("expected non-empty scope keys for verified owner scenes: main=%q leader=%q space=%q topic=%q", kMain, kLeaderA, kSpace, kTopic)
	}
	if kLeaderA != kLeaderB {
		t.Fatalf("equivalent project sets should produce identical scope keys:\nA=%q\nB=%q", kLeaderA, kLeaderB)
	}
	seen := map[string]string{
		kMain:    "main",
		kLeaderA: "leader",
		kSpace:   "ordinary_space",
		kTopic:   "feishu_topic",
	}
	if len(seen) != 4 {
		t.Fatalf("visibility scopes collided: main=%q leader=%q space=%q topic=%q", kMain, kLeaderA, kSpace, kTopic)
	}
	if got := outward.StandingScopeKey("", "English", true, true); got != "" {
		t.Fatalf("outward scene must stay isolated (empty scope key), got %q", got)
	}
	if got := mainScene.StandingScopeKey("main", "English", false, true); got != "" {
		t.Fatalf("unknown space must stay isolated (empty scope key), got %q", got)
	}
}

func standingEntryWithRank(t *testing.T, id, text string, rank int) Entry {
	t.Helper()
	e, ok, reason := FromWire(wire.MemoryEntry{
		ID:       id,
		Status:   "active",
		Standing: true,
		Domain:   "work",
		Rank:     rank,
		Text:     text,
	})
	if !ok {
		t.Fatalf("FromWire(%s) rejected: %v", id, reason)
	}
	return e.AtSource("memory-ext", true, false)
}

func TestStandingPinsRejectStaleTurnOverwrite(t *testing.T) {
	ruleOld := standingEntry(t, "rule-old", "Keep legacy output format", true)
	ruleNew := standingEntry(t, "rule-new", "Keep concise bullet output", true)

	t.Run("late stale remember does not overwrite newer pin", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-stale", "")

		oldSelected := make(chan struct{})
		newRemembered := make(chan struct{})
		done := make(chan struct{})

		go func() {
			defer close(done)
			turnOld := v.Begin()
			_, snapOld := turnOld.Select([]Entry{ruleOld})
			close(oldSelected)
			<-newRemembered
			turnOld.Remember(snapOld, []proto.AssistantEntry{ruleOld.Assistant("English")})
		}()

		<-oldSelected
		turnNew := v.Begin()
		_, snapNew := turnNew.Select([]Entry{ruleNew})
		turnNew.Remember(snapNew, []proto.AssistantEntry{ruleNew.Assistant("English")})
		stNew := v.state.Load()
		close(newRemembered)
		<-done

		st := v.state.Load()
		if st != stNew || len(st.rows) != 1 || st.rows[0].id != "rule-new" {
			t.Fatalf("late stale turn overwrote newer pin: got %+v, want rule-new", st)
		}
	})

	t.Run("turn acquired before candidate read rejects delayed stale select and write", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-begin-first", "")

		oldBegun := make(chan struct{})
		newRemembered := make(chan struct{})
		done := make(chan struct{})

		go func() {
			defer close(done)
			turnOld := v.Begin()
			close(oldBegun)
			<-newRemembered
			_, snapOld := turnOld.Select([]Entry{ruleOld})
			turnOld.Remember(snapOld, []proto.AssistantEntry{ruleOld.Assistant("English")})
		}()

		<-oldBegun
		turnNew := v.Begin()
		_, snapNew := turnNew.Select([]Entry{ruleNew})
		turnNew.Remember(snapNew, []proto.AssistantEntry{ruleNew.Assistant("English")})
		stNew := v.state.Load()
		close(newRemembered)
		<-done

		st := v.state.Load()
		if st != stNew || len(st.rows) != 1 || st.rows[0].id != "rule-new" {
			t.Fatalf("delayed pre-read turn overwrote newer pin: got %+v, want rule-new", st)
		}
	})

	t.Run("old remember followed by new remember lets newer win", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-newer-wins", "")

		oldSelected := make(chan struct{})
		newSelected := make(chan struct{})
		oldRemembered := make(chan struct{})
		done := make(chan struct{})

		go func() {
			defer close(done)
			turnOld := v.Begin()
			_, snapOld := turnOld.Select([]Entry{ruleOld})
			close(oldSelected)
			<-newSelected
			turnOld.Remember(snapOld, []proto.AssistantEntry{ruleOld.Assistant("English")})
			close(oldRemembered)
		}()

		<-oldSelected
		turnNew := v.Begin()
		_, snapNew := turnNew.Select([]Entry{ruleNew})
		close(newSelected)
		<-oldRemembered
		turnNew.Remember(snapNew, []proto.AssistantEntry{ruleNew.Assistant("English")})
		<-done

		st := v.state.Load()
		if st == nil || len(st.rows) != 1 || st.rows[0].id != "rule-new" {
			t.Fatalf("newer turn did not replace older pin: got %+v, want rule-new", st)
		}
	})

	t.Run("reverted batch advances applied turn and blocks stale middle turn", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-aba-revert", "")

		t1 := v.Begin()
		_, snap1 := t1.Select([]Entry{ruleOld})
		t1.Remember(snap1, []proto.AssistantEntry{ruleOld.Assistant("English")})
		st1 := v.state.Load()

		t2 := v.Begin()
		_, snap2 := t2.Select([]Entry{ruleNew})

		t3 := v.Begin()
		_, snap3 := t3.Select([]Entry{ruleOld})
		t3.Remember(snap3, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if v.state.Load() != st1 {
			t.Fatal("unchanged reverted batch replaced existing pin pointer")
		}

		// Stale turn 2 arrives after turn 3 already confirmed the reverted batch.
		t2.Remember(snap2, []proto.AssistantEntry{ruleNew.Assistant("English")})
		st := v.state.Load()
		if st != st1 || len(st.rows) != 1 || st.rows[0].id != "rule-old" {
			t.Fatalf("stale middle turn overwrote reverted pin: got %+v, want rule-old", st)
		}
	})

	t.Run("snapshot credential is one-time and bound to its version", func(t *testing.T) {
		var pins Pins
		v1 := pins.Open("mac", "chat-once-a", "")
		v2 := pins.Open("mac", "chat-once-b", "")

		t1 := v1.Begin()
		_, snap1 := t1.Select([]Entry{ruleOld})
		if snap1.used.Load() {
			t.Fatal("fresh snapshot credential already marked consumed")
		}
		t1.Remember(snap1, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if !snap1.used.Load() {
			t.Fatal("committed snapshot credential was not marked consumed")
		}

		// Reusing the same snapshot credential with different rows is blocked strictly by
		// one-time consumption (turn == appliedTurn and reused == nil != stBefore).
		stBefore := v1.state.Load()
		if snap1.reused == stBefore || snap1.turn < v1.appliedTurn {
			t.Fatalf("replay test precondition broken: reused=%p stBefore=%p turn=%d applied=%d", snap1.reused, stBefore, snap1.turn, v1.appliedTurn)
		}
		t1.Remember(snap1, nil)
		if v1.state.Load() != stBefore || len(stBefore.rows) != 1 || stBefore.rows[0].id != "rule-old" {
			t.Fatal("reused snapshot credential mutated pinned state")
		}

		// Calling Select a second time on the same StandingTurn returns a non-writable credential
		// even before any pin or applied turn exists on the version.
		vDup := pins.Open("mac", "chat-dup-select", "")
		tDup := vDup.Begin()
		_, snapFirst := tDup.Select([]Entry{ruleOld})
		outSecond, snapSecond := tDup.Select([]Entry{ruleNew})
		if len(outSecond) != 1 || outSecond[0].ID() != "rule-new" {
			t.Fatalf("second Select did not return ordered entries: %+v", outSecond)
		}
		tDup.Remember(snapSecond, []proto.AssistantEntry{ruleNew.Assistant("English")})
		if vDup.state.Load() != nil || vDup.appliedTurn != 0 {
			t.Fatalf("second Select issued a writable credential: state=%+v appliedTurn=%d", vDup.state.Load(), vDup.appliedTurn)
		}
		tDup.Remember(snapFirst, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if st := vDup.state.Load(); st == nil || len(st.rows) != 1 || st.rows[0].id != "rule-old" {
			t.Fatalf("first Select credential did not commit cleanly: %+v", st)
		}

		// Direct Version.Select is strictly read-only and does not reserve a turn.
		beforeNextTurn := v2.nextTurn.Load()
		if got := v2.Select([]Entry{ruleNew}); len(got) != 1 || got[0].ID() != "rule-new" {
			t.Fatalf("direct Version.Select = %+v", got)
		}
		if v2.nextTurn.Load() != beforeNextTurn || v2.state.Load() != nil {
			t.Fatalf("direct Version.Select mutated turn counter or state: nextTurn=%d state=%+v", v2.nextTurn.Load(), v2.state.Load())
		}

		// Passing a snapshot from v1 to v2 is rejected.
		t1Other := v1.Begin()
		_, snapForV1 := t1Other.Select([]Entry{ruleNew})
		t2 := v2.Begin()
		t2.Remember(snapForV1, []proto.AssistantEntry{ruleNew.Assistant("English")})
		if v2.state.Load() != nil || v2.appliedTurn != 0 {
			t.Fatal("foreign version snapshot mutated target version")
		}

		// Zero-value snapshot is rejected.
		t2.Remember(PinSnapshot{}, []proto.AssistantEntry{ruleNew.Assistant("English")})
		if v2.state.Load() != nil || v2.appliedTurn != 0 {
			t.Fatal("zero-value snapshot mutated version")
		}
	})

	t.Run("concurrent same fingerprint turns let newer delivery replace older new pin", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-same-fp-race", "")
		batch := []Entry{ruleOld, ruleNew}

		turn1Selected := make(chan struct{})
		turn2Selected := make(chan struct{})
		turn1Done := make(chan struct{})
		done := make(chan struct{})

		go func() {
			defer close(done)
			t1 := v.Begin()
			_, snap1 := t1.Select(batch)
			close(turn1Selected)
			<-turn2Selected
			t1.Remember(snap1, []proto.AssistantEntry{ruleOld.Assistant("English")})
			close(turn1Done)
		}()

		<-turn1Selected
		t2 := v.Begin()
		_, snap2 := t2.Select(batch)
		close(turn2Selected)
		<-turn1Done
		t2.Remember(snap2, []proto.AssistantEntry{ruleOld.Assistant("English"), ruleNew.Assistant("English")})
		<-done

		st := v.state.Load()
		if st == nil || len(st.rows) != 2 || st.rows[0].id != "rule-old" || st.rows[1].id != "rule-new" {
			t.Fatalf("newer concurrent turn with same fingerprint was skipped: got %+v, want [rule-old rule-new]", st)
		}

		// Reverse finish order: newer commits first, delayed older turn with same fingerprint is rejected.
		vRev := pins.Open("mac", "chat-same-fp-race-rev", "")
		tOld := vRev.Begin()
		_, snapOld := tOld.Select(batch)
		tNew := vRev.Begin()
		_, snapNew := tNew.Select(batch)
		tNew.Remember(snapNew, []proto.AssistantEntry{ruleOld.Assistant("English"), ruleNew.Assistant("English")})
		stNew := vRev.state.Load()
		tOld.Remember(snapOld, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if got := vRev.state.Load(); got != stNew || len(got.rows) != 2 {
			t.Fatalf("late older turn overwrote same-fingerprint newer pin: got %+v", got)
		}
	})

	t.Run("confirmed empty newer turn advances watermark while cold and failed reads do not", func(t *testing.T) {
		ctx := context.Background()

		// Subcase A: no prior pin; confirmed empty newer turn finishes first and blocks late older write.
		var pins Pins
		vEmpty := pins.Open("mac", "chat-empty-first", "")
		healthyEmptyCache := memrecall.NewBatchCache(
			func(context.Context) ([]Entry, memrecall.ReadOutcome) {
				return nil, memrecall.ReadOutcome{}.WithSource(false)
			},
			func() uint64 { return 1 },
			func(b []Entry) bool { return len(b) > 0 },
			nil,
		)
		if _, err := healthyEmptyCache.Get(ctx, 5*time.Second, context.DeadlineExceeded); err != nil {
			t.Fatalf("warm healthy empty cache: %v", err)
		}

		oldSelected := make(chan struct{})
		emptyDone := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			turnOld := vEmpty.Begin()
			_, snapOld := turnOld.Select([]Entry{ruleOld})
			close(oldSelected)
			<-emptyDone
			turnOld.Remember(snapOld, []proto.AssistantEntry{ruleOld.Assistant("English")})
		}()

		<-oldSelected
		turnNew := vEmpty.Begin()
		readCtx := memrecall.EnsureStandingTracker(ctx)
		emptyBatch := healthyEmptyCache.Cached(readCtx)
		selected, snapNew := turnNew.Select(emptyBatch)
		confirmed := memrecall.StandingEmptyConfirmed(readCtx, false)
		if len(selected) != 0 || !confirmed {
			t.Fatalf("healthy empty cache expected confirmed empty: len=%d confirmed=%v", len(selected), confirmed)
		}
		turnNew.RememberEmpty(snapNew, confirmed)
		close(emptyDone)
		<-done

		if vEmpty.state.Load() != nil || vEmpty.appliedTurn != 2 {
			t.Fatalf("late older turn wrote past confirmed empty watermark: state=%+v appliedTurn=%d", vEmpty.state.Load(), vEmpty.appliedTurn)
		}

		// Subcase B: prior pin existed; confirmed empty newer turn clears prior pin and blocks late older write.
		vClear := pins.Open("mac", "chat-empty-clears", "")
		t0 := vClear.Begin()
		_, snap0 := t0.Select([]Entry{ruleOld})
		t0.Remember(snap0, []proto.AssistantEntry{ruleOld.Assistant("English")})

		t1 := vClear.Begin()
		_, snap1 := t1.Select([]Entry{ruleOld})
		t2 := vClear.Begin()
		_, snap2 := t2.Select(nil)
		t2.RememberEmpty(snap2, true)
		t1.Remember(snap1, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if st := vClear.state.Load(); st == nil || len(st.rows) != 0 || vClear.appliedTurn != 3 {
			t.Fatalf("confirmed empty turn did not clear pin and block stale write: state=%+v appliedTurn=%d", st, vClear.appliedTurn)
		}

		// Subcase C: cold cache read does not advance watermark or clear prior pin.
		vCold := pins.Open("mac", "chat-cold-cache", "")
		tSeed := vCold.Begin()
		_, snapSeed := tSeed.Select([]Entry{ruleOld})
		tSeed.Remember(snapSeed, []proto.AssistantEntry{ruleOld.Assistant("English")})
		seedState := vCold.state.Load()

		releaseCold := make(chan struct{})
		coldCache := memrecall.NewBatchCache(
			func(context.Context) ([]Entry, memrecall.ReadOutcome) {
				<-releaseCold
				return []Entry{ruleNew}, memrecall.ReadOutcome{}.WithSource(false)
			},
			func() uint64 { return 1 },
			func(b []Entry) bool { return len(b) > 0 },
			nil,
		)
		tHealthy := vCold.Begin()
		_, snapHealthy := tHealthy.Select([]Entry{ruleNew})

		tCold := vCold.Begin()
		coldCtx := memrecall.EnsureStandingTracker(ctx)
		coldBatch := coldCache.Cached(coldCtx)
		_, snapCold := tCold.Select(coldBatch)
		coldConfirmed := memrecall.StandingEmptyConfirmed(coldCtx, false)
		if coldConfirmed {
			t.Fatal("cold cache read must not be reported as confirmed empty")
		}
		tCold.RememberEmpty(snapCold, coldConfirmed)
		if vCold.state.Load() != seedState || vCold.appliedTurn != 1 {
			t.Fatalf("cold cache mutated prior pin or watermark: state=%+v appliedTurn=%d", vCold.state.Load(), vCold.appliedTurn)
		}
		close(releaseCold)
		_ = coldCache.Wait(ctx)

		// Healthy turn started before the cold turn still commits cleanly.
		tHealthy.Remember(snapHealthy, []proto.AssistantEntry{ruleNew.Assistant("English")})
		if st := vCold.state.Load(); st == nil || len(st.rows) != 1 || st.rows[0].id != "rule-new" {
			t.Fatalf("cold cache blocked healthy turn: got %+v", st)
		}

		// Subcase D: failed cache read and non-cache read error leave prior pin & watermark untouched.
		failedCache := memrecall.NewBatchCache(
			func(context.Context) ([]Entry, memrecall.ReadOutcome) {
				return nil, memrecall.ReadOutcome{}.WithSource(true)
			},
			func() uint64 { return 1 },
			func(b []Entry) bool { return len(b) > 0 },
			nil,
		)
		_, _ = failedCache.Get(ctx, 5*time.Second, context.DeadlineExceeded)
		stateBeforeFail := vCold.state.Load()
		appliedBeforeFail := vCold.appliedTurn

		tFail := vCold.Begin()
		failCtx := memrecall.EnsureStandingTracker(ctx)
		failBatch := failedCache.Cached(failCtx)
		_, snapFail := tFail.Select(failBatch)
		if memrecall.StandingEmptyConfirmed(failCtx, false) {
			t.Fatal("failed cache read must not be reported as confirmed empty")
		}
		tFail.RememberEmpty(snapFail, memrecall.StandingEmptyConfirmed(failCtx, false))
		if vCold.state.Load() != stateBeforeFail || vCold.appliedTurn != appliedBeforeFail {
			t.Fatalf("failed cache read mutated pin or watermark: state=%+v appliedTurn=%d", vCold.state.Load(), vCold.appliedTurn)
		}

		tErr := vCold.Begin()
		errCtx := memrecall.EnsureStandingTracker(ctx)
		memrecall.RecordStandingReadFailure(errCtx)
		_, snapErr := tErr.Select(nil)
		if memrecall.StandingEmptyConfirmed(errCtx, false) {
			t.Fatal("non-cache source read error must not be reported as confirmed empty")
		}
		tErr.RememberEmpty(snapErr, memrecall.StandingEmptyConfirmed(errCtx, false))
		if vCold.state.Load() != stateBeforeFail || vCold.appliedTurn != appliedBeforeFail {
			t.Fatalf("non-cache source error mutated pin or watermark: state=%+v appliedTurn=%d", vCold.state.Load(), vCold.appliedTurn)
		}

		// Subcase E: no memory extension configured confirms empty and advances watermark.
		noExtCtx := memrecall.EnsureStandingTracker(ctx)
		if !memrecall.StandingEmptyConfirmed(noExtCtx, true) {
			t.Fatal("noExtension=true must confirm empty")
		}

		// Subcase F: non-standing-only batch under RememberEmpty & RememberResult checks standing candidates.
		vNonStanding := pins.Open("mac", "chat-non-standing-only", "")
		noteOnly := standingEntry(t, "note-only", "Non-standing project fact", false)
		tPre := vNonStanding.Begin()
		_, snapPre := tPre.Select([]Entry{ruleOld})
		tPre.Remember(snapPre, []proto.AssistantEntry{ruleOld.Assistant("English")})
		preState := vNonStanding.state.Load()

		// Unconfirmed empty with non-standing entry must NOT clear pin or raise appliedTurn.
		tPartial := vNonStanding.Begin()
		_, snapPartial := tPartial.Select([]Entry{noteOnly})
		tPartial.RememberResult(snapPartial, nil, false)
		if vNonStanding.state.Load() != preState || vNonStanding.appliedTurn != 1 {
			t.Fatalf("unconfirmed non-standing batch mutated pin or watermark: state=%+v appliedTurn=%d", vNonStanding.state.Load(), vNonStanding.appliedTurn)
		}

		// Confirmed empty with non-standing entry clears pin and advances appliedTurn.
		tHealthyNonStanding := vNonStanding.Begin()
		_, snapHealthyNonStanding := tHealthyNonStanding.Select([]Entry{noteOnly})
		tHealthyNonStanding.RememberEmpty(snapHealthyNonStanding, true)
		if st := vNonStanding.state.Load(); st == nil || len(st.rows) != 0 || vNonStanding.appliedTurn != 3 {
			t.Fatalf("confirmed non-standing-only batch did not clear pin: state=%+v appliedTurn=%d", st, vNonStanding.appliedTurn)
		}
	})

	t.Run("mismatched turn credential on same version is rejected", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-turn-mismatch", "")

		t1 := v.Begin()
		_, snap1 := t1.Select([]Entry{ruleOld})
		t2 := v.Begin()
		_, snap2 := t2.Select([]Entry{ruleNew})

		// Passing turn 1's credential to turn 2 (or vice versa) on the same version must be rejected.
		t2.Remember(snap1, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if v.state.Load() != nil || v.appliedTurn != 0 {
			t.Fatalf("turn 2 accepted turn 1 credential: state=%+v appliedTurn=%d", v.state.Load(), v.appliedTurn)
		}
		t1.Remember(snap2, []proto.AssistantEntry{ruleNew.Assistant("English")})
		if v.state.Load() != nil || v.appliedTurn != 0 {
			t.Fatalf("turn 1 accepted turn 2 credential: state=%+v appliedTurn=%d", v.state.Load(), v.appliedTurn)
		}
		(StandingTurn{}).Remember(snap1, []proto.AssistantEntry{ruleOld.Assistant("English")})
		if v.state.Load() != nil || v.appliedTurn != 0 {
			t.Fatalf("zero turn accepted credential: state=%+v appliedTurn=%d", v.state.Load(), v.appliedTurn)
		}

		// Original matching turn 2 still commits cleanly.
		t2.Remember(snap2, []proto.AssistantEntry{ruleNew.Assistant("English")})
		st := v.state.Load()
		if st == nil || len(st.rows) != 1 || st.rows[0].id != "rule-new" {
			t.Fatalf("matching turn 2 failed after rejected mismatch: got %+v", st)
		}
	})

	t.Run("concurrent barrier release always settles on highest turn", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-concurrent-race", "")
		const turnsCount = 12
		turns := make([]StandingTurn, turnsCount)
		entries := make([]Entry, turnsCount)
		for i := range turnsCount {
			turns[i] = v.Begin()
			entries[i] = standingEntry(t, "rule-"+strconv.Itoa(i), "Rule text "+strconv.Itoa(i), true)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range turnsCount {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, snap := turns[idx].Select([]Entry{entries[idx]})
				turns[idx].Remember(snap, []proto.AssistantEntry{entries[idx].Assistant("English")})
			}(i)
		}
		close(start)
		wg.Wait()

		st := v.state.Load()
		wantID := "rule-" + strconv.Itoa(turnsCount-1)
		if st == nil || len(st.rows) != 1 || st.rows[0].id != wantID {
			t.Fatalf("concurrent turns settled on %+v, want %s", st, wantID)
		}
	})
}

func TestStandingPinsPreserveUnpinnedRankAndProviderOrder(t *testing.T) {
	t.Run("higher rank unpinned candidate wins tight budget over higher ID", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-rank-budget", "")

		pinnedRule := standingEntryWithRank(t, "rule-m", "Pinned anchor rule", 100)
		highRank := standingEntryWithRank(t, "rule-a", "High rank candidate rule", 90)
		lowRank := standingEntryWithRank(t, "rule-z", "Low rank candidate rule", 10)

		batch := []Entry{highRank, lowRank, pinnedRule}
		orderEntriesForAssembly(batch)

		pinOnlySec, _ := StandingWithActiveRecall([]proto.AssistantEntry{pinnedRule.Assistant("English")}, "English", StandingDefault, false)
		pinAndHighSec, _ := StandingWithActiveRecall([]proto.AssistantEntry{highRank.Assistant("English"), pinnedRule.Assistant("English")}, "English", StandingDefault, false)
		allThreeSec, _ := StandingWithActiveRecall([]proto.AssistantEntry{lowRank.Assistant("English"), highRank.Assistant("English"), pinnedRule.Assistant("English")}, "English", StandingDefault, false)

		// Turn 1: tight budget keeps only pinnedRule.
		_, kept1 := runStandingTurn(v, batch, len(pinOnlySec))
		if len(kept1) != 1 || kept1[0].ID != ExtensionEntryIDPrefix+"rule-m" {
			t.Fatalf("turn 1 kept %v, want only pinned rule-m", EntryIDs(kept1))
		}

		// Turn 2: budget fits pinnedRule + one unpinned candidate, not both.
		budgetForTwo := len(pinAndHighSec)
		if budgetForTwo >= len(allThreeSec) {
			t.Fatalf("expected budgetForTwo (%d) < allThree (%d)", budgetForTwo, len(allThreeSec))
		}
		_, kept2 := runStandingTurn(v, batch, budgetForTwo)
		gotIDs := EntryIDs(kept2)
		wantIDs := []string{ExtensionEntryIDPrefix + "rule-a", ExtensionEntryIDPrefix + "rule-m"}
		if len(gotIDs) != 2 || gotIDs[0] != wantIDs[0] || gotIDs[1] != wantIDs[1] {
			t.Fatalf("unpinned rank competition kept %v, want %v", gotIDs, wantIDs)
		}
	})

	t.Run("higher priority merged provider wins tight budget over lower provider rank and ID", func(t *testing.T) {
		var pins Pins
		v := pins.Open("mac", "chat-provider-budget", "")

		merged := MergeSources([]SourceRead{
			ReadSource("ext-a", "c", "p1", "Primary", []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "rule-pin", Status: "active", Standing: true, Domain: "work", Rank: 100, Text: "Pinned primary anchor"},
					{ID: "rule-a", Status: "active", Standing: true, Domain: "work", Rank: 10, Text: "Primary budget item"},
				},
			}}, nil, false, false),
			ReadSource("ext-z", "c", "p2", "Secondary", []wire.MemoryEntriesResult{{
				Tagged: true,
				Entries: []wire.MemoryEntry{
					{ID: "rule-z", Status: "active", Standing: true, Domain: "work", Rank: 90, Text: "Backing budget item"},
				},
			}}, nil, false, false),
		})
		batch := merged.Entries()
		if len(batch) != 3 {
			t.Fatalf("merged entries = %d, want 3", len(batch))
		}
		pinEntry := batch[2]
		primaryUnpinned := batch[1]

		pinOnlySec, _ := StandingWithActiveRecall([]proto.AssistantEntry{pinEntry.Assistant("English")}, "English", StandingDefault, false)
		pinAndPrimarySec, _ := StandingWithActiveRecall([]proto.AssistantEntry{primaryUnpinned.Assistant("English"), pinEntry.Assistant("English")}, "English", StandingDefault, false)
		allThreeSec, _ := StandingWithActiveRecall([]proto.AssistantEntry{batch[0].Assistant("English"), primaryUnpinned.Assistant("English"), pinEntry.Assistant("English")}, "English", StandingDefault, false)

		_, kept1 := runStandingTurn(v, batch, len(pinOnlySec))
		if len(kept1) != 1 || string(kept1[0].ID) != ExtensionEntryIDPrefix+pinEntry.ID() {
			t.Fatalf("turn 1 kept %v, want only %s", EntryIDs(kept1), pinEntry.ID())
		}

		budgetForTwo := len(pinAndPrimarySec)
		if budgetForTwo >= len(allThreeSec) {
			t.Fatalf("expected budgetForTwo (%d) < allThree (%d)", budgetForTwo, len(allThreeSec))
		}
		_, kept2 := runStandingTurn(v, batch, budgetForTwo)
		gotIDs := EntryIDs(kept2)
		wantIDs := []string{ExtensionEntryIDPrefix + primaryUnpinned.ID(), ExtensionEntryIDPrefix + pinEntry.ID()}
		if len(gotIDs) != 2 || gotIDs[0] != wantIDs[0] || gotIDs[1] != wantIDs[1] {
			t.Fatalf("unpinned provider competition kept %v, want %v", gotIDs, wantIDs)
		}
	})
}

func TestStandingPinsTurnOrderProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 6).Draw(rt, "turns")
		var v Version
		turns := make([]StandingTurn, n)
		entries := make([]Entry, n)
		isEmpty := make([]bool, n)
		indices := make([]int, n)
		for i := range n {
			turns[i] = v.Begin()
			entries[i] = standingEntry(t, "rule-"+strconv.Itoa(i), "Turn rule "+strconv.Itoa(i), true)
			isEmpty[i] = rapid.Bool().Draw(rt, "empty-"+strconv.Itoa(i))
			indices[i] = i
		}
		// Ensure the highest turn is non-empty half the time and empty half the time,
		// while at least one earlier turn is non-empty so watermarks are exercised.
		isEmpty[0] = false
		selectOrder := rapid.Permutation(indices).Draw(rt, "select order")
		rememberOrder := rapid.Permutation(indices).Draw(rt, "remember order")

		snaps := make([]PinSnapshot, n)
		for _, idx := range selectOrder {
			if isEmpty[idx] {
				_, snaps[idx] = turns[idx].Select(nil)
			} else {
				_, snaps[idx] = turns[idx].Select([]Entry{entries[idx]})
			}
			// Second Select on the same turn must never return a writable credential.
			if _, dup := turns[idx].Select([]Entry{entries[idx]}); dup.turn != 0 || dup.used != nil {
				rt.Fatalf("second Select on turn %d returned writable snapshot %+v", idx, dup)
			}
		}

		maxApplied := -1
		for _, idx := range rememberOrder {
			if isEmpty[idx] {
				turns[idx].RememberEmpty(snaps[idx], true)
			} else {
				turns[idx].Remember(snaps[idx], []proto.AssistantEntry{entries[idx].Assistant("English")})
			}
			if !snaps[idx].used.Load() {
				rt.Fatalf("snapshot %d was not marked consumed after Remember", idx)
			}
			if idx > maxApplied {
				maxApplied = idx
			}
			if v.appliedTurn != uint64(maxApplied+1) {
				rt.Fatalf("after committing turn %d, appliedTurn=%d, want %d", idx, v.appliedTurn, maxApplied+1)
			}
			st := v.state.Load()
			if isEmpty[maxApplied] {
				if st != nil && len(st.rows) != 0 {
					rt.Fatalf("after confirmed empty max turn %d, pinned rows=%+v, want empty", maxApplied, st.rows)
				}
			} else {
				wantID := "rule-" + strconv.Itoa(maxApplied)
				if st == nil || len(st.rows) != 1 || st.rows[0].id != wantID {
					rt.Fatalf("after committing turn %d (max=%d), pinned=%+v, want %s", idx, maxApplied, st, wantID)
				}
			}
		}

		// Replay every consumed snapshot; for the winning highest turn (n-1), neither
		// stale-turn nor reused-pin blocks a replay, independently proving one-time consumption.
		finalState := v.state.Load()
		for _, idx := range rememberOrder {
			turns[idx].Remember(snaps[idx], nil)
			if v.state.Load() != finalState {
				rt.Fatalf("replaying one-time snapshot %d mutated final pinned state", idx)
			}
		}
	})
}

func TestStandingPinsUnpinnedOrderProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		providerCount := rapid.IntRange(1, 3).Draw(rt, "providers")
		providerNames := []string{"ext-c", "ext-a", "ext-b"}
		var reads []SourceRead
		seq := 0
		for p := range providerCount {
			count := rapid.IntRange(1, 3).Draw(rt, "entries-"+strconv.Itoa(p))
			var wireEntries []wire.MemoryEntry
			for range count {
				id := "r-" + strconv.Itoa(10+seq)
				seq++
				rank := rapid.IntRange(0, 50).Draw(rt, "rank-"+id)
				if p == 0 && len(wireEntries) == 0 {
					// Guarantee one highest-priority anchor in the highest-priority provider.
					rank = 100
				}
				wireEntries = append(wireEntries, wire.MemoryEntry{
					ID:       id,
					Status:   "active",
					Standing: true,
					Domain:   "work",
					Rank:     rank,
					Text:     "Uniform budget rule " + id,
				})
			}
			ds := "d" + strconv.Itoa(p)
			reads = append(reads, ReadSource(providerNames[p], "c", ds, ds, []wire.MemoryEntriesResult{{
				Tagged:  true,
				Entries: wireEntries,
			}}, nil, false, false))
		}

		batch := MergeSources(reads).Entries()
		if len(batch) < 2 {
			return
		}
		anchor := batch[len(batch)-1]
		pinOnlySec, _ := StandingWithActiveRecall([]proto.AssistantEntry{anchor.Assistant("English")}, "English", StandingDefault, false)

		var v Version
		_, kept1 := runStandingTurn(&v, batch, len(pinOnlySec))
		if len(kept1) != 1 || string(kept1[0].ID) != ExtensionEntryIDPrefix+anchor.ID() {
			rt.Fatalf("turn 1 kept %v, want only anchor %s", EntryIDs(kept1), anchor.ID())
		}

		selected := v.Select(batch)
		if len(selected) != len(batch) {
			rt.Fatalf("selected len = %d, want %d", len(selected), len(batch))
		}
		if selected[len(selected)-1].ID() != anchor.ID() {
			rt.Fatalf("pinned anchor moved from tail: got %s, want %s", selected[len(selected)-1].ID(), anchor.ID())
		}

		providerOrder := make(map[string]int)
		for _, e := range batch {
			pk := standingProviderKey(e)
			if _, ok := providerOrder[pk]; !ok {
				providerOrder[pk] = len(providerOrder)
			}
		}
		unpinned := selected[:len(selected)-1]
		for i := 1; i < len(unpinned); i++ {
			a, b := unpinned[i-1], unpinned[i]
			c := cmp.Compare(providerOrder[standingProviderKey(a)], providerOrder[standingProviderKey(b)])
			if c == 0 {
				c = cmp.Compare(a.record.Rank, b.record.Rank)
			}
			if c == 0 {
				c = compareStandingID(a, b)
			}
			if c > 0 {
				rt.Fatalf("unpinned order violated at %d: %s (prov=%d rank=%d) before %s (prov=%d rank=%d)",
					i, a.ID(), providerOrder[standingProviderKey(a)], a.record.Rank,
					b.ID(), providerOrder[standingProviderKey(b)], b.record.Rank)
			}
		}

		k := rapid.IntRange(1, len(unpinned)).Draw(rt, "extra budget slots")
		var assistantEntries []proto.AssistantEntry
		for _, e := range selected {
			assistantEntries = append(assistantEntries, e.Assistant("English"))
		}
		wantSlice := assistantEntries[len(assistantEntries)-1-k:]
		exactBudgetSec, _ := StandingWithActiveRecall(wantSlice, "English", StandingDefault, false)
		_, kept2 := StandingWithActiveRecall(assistantEntries, "English", len(exactBudgetSec), false)
		if !slices.Equal(EntryIDs(kept2), EntryIDs(wantSlice)) {
			rt.Fatalf("tight budget for %d unpinned slots kept %v, want %v", k, EntryIDs(kept2), EntryIDs(wantSlice))
		}
	})
}
