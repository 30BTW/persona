package roundbind

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestRoundProofsLiveInterruptedRanking(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	idleInterruptedSub := proto.Session{
		MachineID: "box", SessionID: "child", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
		IsSubagent: true, UpdatedAt: now.Add(5 * time.Minute), Rev: 8,
	}
	idleInterruptedMain := proto.Session{
		MachineID: "box", SessionID: "main-int", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
		UpdatedAt: now.Add(5 * time.Minute), Rev: 8,
	}
	earlierParent := historyRow("parent", false, now)
	otherLive := proto.Session{
		MachineID: "box2", SessionID: "worker2", Agent: "codex", Status: proto.StatusIdle, State: proto.StateIdle,
		UpdatedAt: now.Add(time.Minute), Rev: 5, // older clock than child
	}
	otherStoppedClean := proto.Session{
		MachineID: "box2", SessionID: "worker2-stop", Agent: "codex", SourceKind: "codex_history",
		Status: proto.StatusOffline, State: proto.StateOffline,
		Capabilities: &proto.SessionCapabilities{Read: true}, UpdatedAt: now.Add(time.Minute), Rev: 5,
	}
	cleanSub := proto.Session{
		MachineID: "box2", SessionID: "sub-clean", Agent: "codex", SourceKind: "codex_history",
		Status: proto.StatusOffline, State: proto.StateOffline, IsSubagent: true,
		Capabilities: &proto.SessionCapabilities{Read: true}, UpdatedAt: now.Add(time.Minute), Rev: 5,
	}
	link := func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
	}

	t.Run("interrupted_idle_alone_beats_earlier_round_parent", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, earlierParent}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "parent" {
				return true, false, "r1"
			}
			return false, true, "abort-2"
		})
		if p.Rank(idleInterruptedSub) != 0 || p.Rank(earlierParent) != 2 {
			t.Fatalf("ranks: child=%d parent=%d, want 0 and 2", p.Rank(idleInterruptedSub), p.Rank(earlierParent))
		}
		if pick, ok := SelectRankedSession([]proto.Session{earlierParent, idleInterruptedSub}, p.Rank); !ok || pick.SessionID != "child" {
			t.Fatalf("picked %q, want interrupted idle child over round-1 parent", pick.SessionID)
		}
	})

	t.Run("interrupted_idle_yields_to_newer_live_worker_despite_clock_skew", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, otherLive}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "child" {
				return false, true, "abort-2"
			}
			return false, false, ""
		})
		if !p.Interrupted(idleInterruptedSub) || p.Rank(idleInterruptedSub) != 4 || p.Rank(otherLive) != 0 {
			t.Fatalf("ranks: child=%d worker2=%d", p.Rank(idleInterruptedSub), p.Rank(otherLive))
		}
		if pick, ok := SelectRankedSession([]proto.Session{idleInterruptedSub, otherLive}, p.Rank); !ok || pick.SessionID != "worker2" {
			t.Fatalf("picked %q, want worker2", pick.SessionID)
		}
	})

	t.Run("interrupted_idle_yields_to_stopped_clean_in_round_worker", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, otherStoppedClean}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "child" {
				return false, true, "abort-2"
			}
			return true, false, "r2-done"
		})
		if !p.CleanFor(otherStoppedClean) || p.CleanFor(earlierParent) {
			t.Fatalf("CleanFor unexpected: other=%v earlier=%v", p.CleanFor(otherStoppedClean), p.CleanFor(earlierParent))
		}
		if pick, ok := SelectRankedSession([]proto.Session{idleInterruptedSub, otherStoppedClean}, p.Rank); !ok || pick.SessionID != "worker2-stop" {
			t.Fatalf("picked %q, want worker2-stop", pick.SessionID)
		}
	})

	t.Run("interrupted_main_does_not_yield_to_spawned_subagent", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedMain, cleanSub}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "main-int" {
				return false, true, "abort-2"
			}
			return true, false, "r2-sub"
		})
		if p.Rank(idleInterruptedMain) != 0 {
			t.Fatalf("interrupted main must stay rank 0 next to subagent only, got %d", p.Rank(idleInterruptedMain))
		}
		if pick, ok := SelectRankedSession([]proto.Session{cleanSub, idleInterruptedMain}, p.Rank); !ok || pick.SessionID != "main-int" {
			t.Fatalf("picked %q, want main-int", pick.SessionID)
		}
	})

	t.Run("stopped_aborted_main_not_released_by_stopped_clean_main", func(t *testing.T) {
		abortedMain := historyRow("main-aborted", false, now.Add(2*time.Minute))
		p := NewRoundProofs([]proto.Session{abortedMain, otherStoppedClean}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "main-aborted" {
				return false, true, "abort-2"
			}
			return true, false, "r2-done"
		})
		if p.Released(abortedMain) || p.Releasable(abortedMain) || p.Proven(abortedMain) || !p.Holds([]proto.Session{abortedMain, otherStoppedClean}) {
			t.Fatalf("stopped clean main must not release an interrupted main session: released=%v releasable=%v proven=%v holds=%v",
				p.Released(abortedMain), p.Releasable(abortedMain), p.Proven(abortedMain), p.Holds([]proto.Session{abortedMain, otherStoppedClean}))
		}
	})

	t.Run("live_earlier_round_parent_does_not_outrank_interrupted_child", func(t *testing.T) {
		liveEarlierParent := proto.Session{
			MachineID: "box", SessionID: "parent-live", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
			UpdatedAt: now, Rev: 4,
		}
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, liveEarlierParent}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "parent-live" {
				return true, false, "r1"
			}
			return false, true, "abort-2"
		})
		if p.Rank(idleInterruptedSub) != 0 || p.Rank(liveEarlierParent) != 2 {
			t.Fatalf("ranks: child=%d parent=%d, want 0 and 2", p.Rank(idleInterruptedSub), p.Rank(liveEarlierParent))
		}
		if pick, ok := SelectRankedSession([]proto.Session{liveEarlierParent, idleInterruptedSub}, p.Rank); !ok || pick.SessionID != "child" {
			t.Fatalf("picked %q, want child", pick.SessionID)
		}
	})
}

func TestSelectUninterruptedTurnAndLedgerProof(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	w1 := proto.Session{MachineID: "box", SessionID: "w1", Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute), Rev: 8}
	w2 := proto.Session{MachineID: "box2", SessionID: "w2", Status: proto.StatusIdle, UpdatedAt: now, Rev: 5}
	abortedItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "go", TS: now},
		{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: now.Add(time.Second)},
	}
	cleanItems := []proto.Item{
		{ID: "u2", Role: "user", Kind: proto.KindText, Text: "go", TS: now},
		{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "done", TS: now.Add(time.Second)},
		{ID: "d2", Kind: "turn_duration", TS: now.Add(2 * time.Second)},
	}
	if ok, key := LedgerInterruptedProof(true, "interrupted", "interrupted", "box", "w1", "n1", 8, now, w1); !ok || key != "n1" {
		t.Fatalf("LedgerInterruptedProof(same rev) = (%v, %q), want (true, n1)", ok, key)
	}
	w1Moved := w1
	w1Moved.Rev = 12
	if ok, _ := LedgerInterruptedProof(true, "interrupted", "interrupted", "box", "w1", "n1", 8, now, w1Moved); ok {
		t.Fatal("LedgerInterruptedProof must reject a moved revision")
	}

	p := NewRoundProofs([]proto.Session{w1, w2}, func(c proto.Session, end string) (bool, RoundStart) {
		return false, RoundStart{end: end, base: "r1", known: true}
	}, func(proto.Session) (bool, bool, string) { return false, false, "" })
	noted := 0
	gotLast, gotItems, gotRead := SelectUninterruptedTurn(
		[]proto.Session{w1, w2}, &p, w1, abortedItems, true, false, [2]string{}, nil,
		func(string) (uint64, time.Time) { return 1, now },
		func(proto.Session, time.Time, uint64, bool, string) { noted++ },
		func(c proto.Session) ([]proto.Item, bool) {
			if c.SessionID == "w2" {
				return cleanItems, true
			}
			return abortedItems, true
		},
		func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) },
	)
	if !gotRead || gotLast.SessionID != "w2" || len(gotItems) != len(cleanItems) || noted != 1 {
		t.Fatalf("SelectUninterruptedTurn = (%s, read=%v, noted=%d), want w2", gotLast.SessionID, gotRead, noted)
	}

	// An earlier-round clean idle peer must never swallow a current-round interruption.
	earlierItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "round 1", TS: now.Add(-time.Minute)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "round 1 done", TS: now.Add(-30 * time.Second)},
		{ID: "r1", Kind: "turn_duration", TS: now.Add(-20 * time.Second), TurnDuration: &proto.TurnDuration{TurnID: "r1"}},
	}
	parentIdle := proto.Session{MachineID: "box", SessionID: "parent", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now, Rev: 3}
	childInt := proto.Session{MachineID: "box", SessionID: "child", Agent: "claude", IsSubagent: true, Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute), Rev: 8}
	pEarlier := NewRoundProofs([]proto.Session{parentIdle, childInt}, func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
	}, func(proto.Session) (bool, bool, string) { return false, false, "" })
	gotLast, _, gotRead = SelectUninterruptedTurn(
		[]proto.Session{parentIdle, childInt}, &pEarlier, childInt, abortedItems, true, false, [2]string{}, nil,
		func(string) (uint64, time.Time) { return 1, now },
		func(proto.Session, time.Time, uint64, bool, string) {},
		func(c proto.Session) ([]proto.Item, bool) {
			if c.SessionID == "parent" {
				return earlierItems, true
			}
			return abortedItems, true
		},
		func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) },
	)
	if !gotRead || gotLast.SessionID != "child" {
		t.Fatalf("earlier-round live peer swallowed interruption: got %s, want child", gotLast.SessionID)
	}

	// A live clean sub-agent must never swallow an interrupted main session.
	mainInt := proto.Session{MachineID: "box", SessionID: "main", Agent: "codex", Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute), Rev: 8}
	subClean := proto.Session{MachineID: "box2", SessionID: "sub", Agent: "codex", IsSubagent: true, Status: proto.StatusIdle, UpdatedAt: now, Rev: 5}
	pSub := NewRoundProofs([]proto.Session{mainInt, subClean}, func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
	}, func(proto.Session) (bool, bool, string) { return false, false, "" })
	gotLast, _, gotRead = SelectUninterruptedTurn(
		[]proto.Session{mainInt, subClean}, &pSub, mainInt, abortedItems, true, false, [2]string{}, nil,
		func(string) (uint64, time.Time) { return 1, now },
		func(proto.Session, time.Time, uint64, bool, string) {},
		func(c proto.Session) ([]proto.Item, bool) {
			if c.SessionID == "sub" {
				return cleanItems, true
			}
			return abortedItems, true
		},
		func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) },
	)
	if !gotRead || gotLast.SessionID != "main" {
		t.Fatalf("clean sub-agent swallowed interrupted main: got %s, want main", gotLast.SessionID)
	}
}

func TestRoundSettleStateMachineProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		n := rapid.IntRange(2, 5).Draw(rt, "workers")
		type kind int
		const (
			kLiveClean kind = iota
			kLiveInterrupted
			kStoppedCleanCurrent
			kStoppedCleanEarlier
			kStoppedAborted
			kStoppedUnproven
		)
		sessions := make([]proto.Session, n)
		kinds := make([]kind, n)
		for i := range n {
			k := kind(rapid.IntRange(int(kLiveClean), int(kStoppedUnproven)).Draw(rt, "kind"))
			sub := rapid.Bool().Draw(rt, "sub")
			skew := time.Duration(rapid.IntRange(-600, 600).Draw(rt, "skew")) * time.Second
			sid := "s" + string(rune('0'+i))
			m := "box"
			if i > 0 && rapid.Bool().Draw(rt, "otherBox") {
				m = "box2"
			}
			s := proto.Session{
				MachineID: m, SessionID: sid, Agent: "codex", IsSubagent: sub,
				UpdatedAt: base.Add(skew), Rev: int64(i + 1),
			}
			switch k {
			case kLiveClean, kLiveInterrupted:
				s.Status, s.State = proto.StatusIdle, proto.StateIdle
				s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true}
			default:
				s.Status, s.State = proto.StatusOffline, proto.StateOffline
				s.SourceKind = "codex_history"
				s.Capabilities = &proto.SessionCapabilities{Read: true}
			}
			sessions[i] = s
			kinds[i] = k
		}
		link := func(c proto.Session, end string) (bool, RoundStart) {
			return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
		}
		p := NewRoundProofs(sessions, link, func(c proto.Session) (bool, bool, string) {
			for i, s := range sessions {
				if s.MachineID == c.MachineID && s.SessionID == c.SessionID {
					switch kinds[i] {
					case kLiveInterrupted:
						return false, true, "abort"
					case kStoppedCleanCurrent:
						return true, false, "r2"
					case kStoppedCleanEarlier:
						return true, false, "r1"
					case kStoppedAborted:
						return false, true, "abort"
					}
				}
			}
			return false, false, ""
		})

		rep, ok := SelectRankedSession(sessions, p.Rank)
		if !ok {
			rt.Fatal("SelectRankedSession returned !ok on non-empty sessions")
		}
		repIdx := -1
		for i, s := range sessions {
			if s.MachineID == rep.MachineID && s.SessionID == rep.SessionID {
				repIdx = i
				break
			}
		}

		// Check if any live-clean or stopped-clean-current main worker exists.
		hasLiveClean := false
		hasCleanCurrent := false
		hasCleanMain := false
		hasLiveInterruptedMain := false
		for i := range n {
			switch kinds[i] {
			case kLiveClean:
				hasLiveClean = true
				if !sessions[i].IsSubagent {
					hasCleanMain = true
				}
			case kStoppedCleanCurrent:
				hasCleanCurrent = true
				if !sessions[i].IsSubagent {
					hasCleanMain = true
				}
			case kLiveInterrupted:
				if !sessions[i].IsSubagent {
					hasLiveInterruptedMain = true
				}
			}
		}

		// Invariant 1: when a non-subagent live-clean or stopped-clean-current worker exists,
		// SelectRankedSession never picks an earlier-round, unproven, aborted, or live-interrupted worker.
		if hasCleanMain {
			if kinds[repIdx] != kLiveClean && kinds[repIdx] != kStoppedCleanCurrent {
				rt.Fatalf("clean main worker existed, but picked kind=%d (%s)", kinds[repIdx], rep.SessionID)
			}
		}
		// Invariant 2: if a live-interrupted main worker exists and NO clean main worker exists,
		// a subagent never outranks it (so interrupted main is not displaced by a subagent alone).
		if hasLiveInterruptedMain && !hasCleanMain {
			for i := range n {
				if kinds[i] == kLiveInterrupted && !sessions[i].IsSubagent && p.Rank(sessions[i]) != 0 {
					rt.Fatalf("interrupted main lost rank 0 without any clean main worker: rank=%d", p.Rank(sessions[i]))
				}
			}
		}
		// Invariant 3: if no live-clean or stopped-clean-current worker exists at all,
		// a live-interrupted worker strictly outranks earlier-round / unproven / aborted stopped rows.
		if !hasLiveClean && !hasCleanCurrent {
			for i := range n {
				if kinds[i] == kLiveInterrupted && p.Rank(sessions[i]) != 0 {
					rt.Fatalf("sole interrupted live worker rank=%d, want 0", p.Rank(sessions[i]))
				}
			}
		}
		// Invariant 4: CleanFor holds iff kind == kStoppedCleanCurrent.
		for i := range n {
			want := kinds[i] == kStoppedCleanCurrent
			if got := p.CleanFor(sessions[i]); got != want {
				rt.Fatalf("CleanFor(%s) = %v, want %v", sessions[i].SessionID, got, want)
			}
		}
	})
}

func TestRoundStoppedBesideInterruption(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	idle, stopped := liveRow("first", false, now), historyRow("second", false, now)
	idle.Status = proto.StatusIdle
	for _, tc := range []struct {
		name, idleEnd, stoppedEnd string
		sub, unknown, want        bool
	}{
		{"both in this round", "i", "k", false, false, true},
		{"idle end before round", "before", "k", false, false, false},
		{"stopped end before round", "i", "before", false, false, false},
		{"unknown baseline", "i", "k", false, true, false},
		{"no native end", "i", "", false, false, false},
		{"subagent cannot release a main", "i", "k", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []proto.Session{idle, stopped}
			p := NewRoundProofs(rows, func(c proto.Session, end string) (bool, RoundStart) {
				return tc.sub && c.SessionID == idle.SessionID, RoundStart{end: end, base: "before", known: !tc.unknown}
			}, func(c proto.Session) (bool, bool, string) {
				if c.SessionID == idle.SessionID {
					return false, true, tc.idleEnd
				}
				return false, false, ""
			})
			if p.StoppedBesideInterruption(stopped, tc.stoppedEnd) != tc.want || p.Proven(stopped) {
				t.Fatal("a candidate must still prove its stopped turn")
			}
			p.Saw(stopped, true, tc.stoppedEnd)
			if got := p.SettledRows(rows)[1].Status == proto.StatusIdle; got != tc.want || p.Clean() {
				t.Fatalf("settled = %v, want %v, clean = %v", got, tc.want, p.Clean())
			}
		})
	}
}

func TestRoundInterruptionSelectionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		idle := liveRow("first", false, now)
		idle.Status = proto.StatusIdle
		// Keep timestamps distinct when neither a receipt nor an event breaks
		// a tie: SelectRankedSession explicitly takes the first row on exact ties.
		skew := time.Duration(rapid.IntRange(-7200, 7200).Draw(rt, "seconds")) * time.Second
		peer := historyRow("second", false, now.Add(skew+time.Nanosecond))
		if rapid.Bool().Draw(rt, "remote") {
			peer.MachineID = "other"
		}
		stopped := rapid.Bool().Draw(rt, "stopped")
		if !stopped {
			peer.Status, peer.State = proto.StatusIdle, proto.StateIdle
		}
		rows := []proto.Session{idle, peer}
		if rapid.Bool().Draw(rt, "third") {
			third := liveRow("third", false, now.Add(time.Minute))
			third.Status = proto.StatusIdle
			rows = append(rows, third)
		}

		// Start from a receipt snapshot. Only sessions that advanced since then
		// have new work. A stopped session must also prove its new end.
		recorded := rapid.Bool().Draw(rt, "recorded")
		receipt := rows[rapid.IntRange(0, len(rows)-1).Draw(rt, "receipt")]
		var covered [][3]string
		ends := map[string]string{}
		pending, unchanged := map[string]proto.Session{}, map[string]proto.Session{}
		for _, c := range rows {
			id := c.SessionID
			if id != receipt.SessionID {
				covered = append(covered, [3]string{c.MachineID, id, id})
			}
			ends[id] = id
			if !recorded || rapid.Bool().Draw(rt, "advanced "+id) {
				ends[id] += "-new"
				pending[id] = c
			} else {
				unchanged[id] = c
			}
		}
		_, peerAdvanced := pending[peer.SessionID]
		stale := stopped && peerAdvanced && rapid.Bool().Draw(rt, "stale")
		if stale {
			delete(pending, peer.SessionID)
		}
		eligible := pending
		var sweep proto.Session
		if len(pending) == 0 {
			eligible = unchanged
			sweep = unchanged[receipt.SessionID]
		} else if stopped {
			sweep = pending[peer.SessionID]
		}
		items := func(c proto.Session) ([]proto.Item, bool) {
			return []proto.Item{{ID: ends[c.SessionID], Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: c.UpdatedAt}}, true
		}

		selectTurn := func(order []proto.Session, event [2]string) proto.Session {
			p := NewRoundProofs(order, func(c proto.Session, end string) (bool, RoundStart) {
				return false, RoundStart{end: end, base: "before", known: true}
			}, func(c proto.Session) (bool, bool, string) {
				if stale && c.SessionID == peer.SessionID {
					return false, true, c.SessionID
				}
				return false, true, ends[c.SessionID]
			}).WithInterruptedReceipt(recorded, receipt.MachineID, receipt.SessionID, receipt.SessionID, covered)
			agents := p.SettledRows(order)
			last, _ := SelectRankedSession(agents, p.Rank)
			its, _ := items(last)
			got, selected, read, held := SelectRoundTurn(agents, &p, last, its, true, false, event,
				map[[2]string]bool{{peer.MachineID, peer.SessionID}: stopped},
				func(string) (uint64, time.Time) { return 1, now }, func(proto.Session, time.Time, uint64, bool, string) {}, items,
				func(_ proto.Session, items []proto.Item) string { return RoundEnd(items) })
			id := got.SessionID
			if _, ok := eligible[id]; !ok || held || !read || RoundEnd(selected) != ends[id] {
				rt.Fatalf("event %v selected %s end %q (held=%v read=%v), ends %v", event, id, RoundEnd(selected), held, read, ends)
			}
			return got
		}

		// Replay each event and a sweep against the same snapshot in both orders.
		reversed := slices.Clone(rows)
		slices.Reverse(reversed)
		for _, source := range append(rows, proto.Session{}) {
			event := TurnEvent(source.MachineID, source.SessionID, "")
			want := sweep
			if event[1] != "" {
				want = eligible[source.SessionID]
			}
			orders := [][]proto.Session{rows, reversed}
			// A decisive event or receipt must also win with identical clocks.
			if want.SessionID != "" || len(eligible) == 1 {
				tied := slices.Clone(rows)
				for i := range tied {
					tied[i].UpdatedAt = now
				}
				orders = append(orders, slices.Clone(tied))
				slices.Reverse(tied)
				orders = append(orders, tied)
			}
			for _, order := range orders {
				got := selectTurn(order, event)
				// Without an explicit tie-break, both orders must still agree.
				if want.SessionID == "" {
					want = eligible[got.SessionID]
				}
				if got.SessionID != want.SessionID || got.MachineID != want.MachineID {
					rt.Fatalf("event %v selected %s/%s, want %s/%s", event, got.MachineID, got.SessionID, want.MachineID, want.SessionID)
				}
			}
		}
	})
}

func TestRoundInterruptedReceiptRecovery(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	idle, peer := liveRow("first", false, now), historyRow("second", false, now.Add(time.Hour))
	idle.Status, peer.MachineID = proto.StatusIdle, "other"
	rows := []proto.Session{idle, peer}
	p := NewRoundProofs(rows, func(_ proto.Session, end string) (bool, RoundStart) {
		return false, RoundStart{end: end, base: "before", known: true}
	}, func(c proto.Session) (bool, bool, string) {
		return false, c.SessionID == idle.SessionID, "i"
	})
	for _, tc := range []struct {
		name, receipt string
		target        proto.Session
		end           string
		coveredEnds   [][3]string
		covered       bool
		settle        bool
	}{
		{"uncovered stopped peer", "i", peer, "k", [][3]string{{idle.MachineID, idle.SessionID, "i"}}, false, true},
		{"missed later start after prior covered peer end", "i", peer, "k2", [][3]string{{idle.MachineID, idle.SessionID, "i"}, {peer.MachineID, peer.SessionID, "k1"}}, false, true},
		{"peer already covered", "i", peer, "k", [][3]string{{idle.MachineID, idle.SessionID, "i"}, {peer.MachineID, peer.SessionID, "k"}}, true, false},
		{"receipted session itself stays recoverable for replay", "i", idle, "i", [][3]string{{idle.MachineID, idle.SessionID, "i"}}, false, false},
		{"old receipt", "old", peer, "k", [][3]string{{idle.MachineID, idle.SessionID, "old"}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proofs := p.WithInterruptedReceipt(true, idle.MachineID, idle.SessionID, tc.receipt, tc.coveredEnds)
			covered, record, settle := proofs.RecoverInterruption(tc.target, tc.end)
			if covered != tc.covered || settle != tc.settle || record != tc.settle {
				t.Fatalf("covered=%v, record=%v, settle=%v", covered, record, settle)
			}
		})
	}
}

func TestSelectUninterruptedTurnPrefersUncoveredOverCovered(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	idle := liveRow("first", false, now.Add(time.Hour))
	idle.Status = proto.StatusIdle
	stopped := historyRow("second", false, now)
	stopped.MachineID = "other"
	idlePeer := liveRow("second", false, now)
	idlePeer.Status, idlePeer.MachineID = proto.StatusIdle, "other"
	itemsBy := func(ends map[string]string) func(proto.Session) ([]proto.Item, bool) {
		return func(c proto.Session) ([]proto.Item, bool) {
			return []proto.Item{{ID: ends[c.SessionID], Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: c.UpdatedAt}}, true
		}
	}
	link := func(_ proto.Session, end string) (bool, RoundStart) {
		return false, RoundStart{end: end, base: "before", known: true}
	}
	run := func(rows []proto.Session, proven map[string]string, receipt proto.Session, receiptEnd string, covered [][3]string, ends map[string]string, stoppedPeer bool) proto.Session {
		p := NewRoundProofs(rows, link, func(c proto.Session) (bool, bool, string) {
			end, ok := proven[c.SessionID]
			return false, ok, end
		}).WithInterruptedReceipt(receiptEnd != "", receipt.MachineID, receipt.SessionID, receiptEnd, covered)
		agents := p.SettledRows(rows)
		last, _ := SelectRankedSession(agents, p.Rank)
		items := itemsBy(ends)
		its, _ := items(last)
		got, _, read, held := SelectRoundTurn(agents, &p, last, its, true, false, [2]string{},
			map[[2]string]bool{{stopped.MachineID, stopped.SessionID}: stoppedPeer},
			func(string) (uint64, time.Time) { return 1, now }, func(proto.Session, time.Time, uint64, bool, string) {}, items,
			func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) })
		if held || !read {
			t.Fatalf("held=%v read=%v", held, read)
		}
		return got
	}

	// P1: B (stopped, k1) already receipted; A has a new unheard interruption i2 -> keep A.
	got := run([]proto.Session{idle, stopped}, map[string]string{stopped.SessionID: "k1"},
		stopped, "k1", [][3]string{{idle.MachineID, idle.SessionID, "i1"}, {stopped.MachineID, stopped.SessionID, "k1"}},
		map[string]string{idle.SessionID: "i2", stopped.SessionID: "k1"}, true)
	if got.SessionID != idle.SessionID {
		t.Fatalf("P1 receipted stopped peer stole sweep: got %s, want %s", got.SessionID, idle.SessionID)
	}

	// P1 follow-up: A later receipted i2 while B stayed covered at k1; A gets unheard i3 -> keep A.
	got = run([]proto.Session{idle, stopped}, map[string]string{stopped.SessionID: "k1"},
		idle, "i2", [][3]string{{idle.MachineID, idle.SessionID, "i2"}, {stopped.MachineID, stopped.SessionID, "k1"}},
		map[string]string{idle.SessionID: "i3", stopped.SessionID: "k1"}, true)
	if got.SessionID != idle.SessionID {
		t.Fatalf("P1 already-covered stopped peer stole sweep: got %s, want %s", got.SessionID, idle.SessionID)
	}

	// P2 + clock skew: A (i1, clock +1h) already receipted; idle peer B has uncovered missed-start j1 -> pick B.
	got = run([]proto.Session{idle, idlePeer}, map[string]string{idle.SessionID: "i1"},
		idle, "i1", [][3]string{{idle.MachineID, idle.SessionID, "i1"}},
		map[string]string{idle.SessionID: "i1", idlePeer.SessionID: "j1"}, false)
	if got.SessionID != idlePeer.SessionID {
		t.Fatalf("P2 missed-start idle peer did not beat covered representative: got %s, want %s", got.SessionID, idlePeer.SessionID)
	}

	// Both covered: sweep converges to the ledger's receipted turn so takeTurn stays idempotent.
	got = run([]proto.Session{idle, stopped}, map[string]string{idle.SessionID: "i1", stopped.SessionID: "k1"},
		stopped, "k1", [][3]string{{idle.MachineID, idle.SessionID, "i1"}, {stopped.MachineID, stopped.SessionID, "k1"}},
		map[string]string{idle.SessionID: "i1", stopped.SessionID: "k1"}, true)
	if got.SessionID != stopped.SessionID {
		t.Fatalf("both-covered sweep did not converge to receipted peer: got %s, want %s", got.SessionID, stopped.SessionID)
	}

	// RecoverySession keeps an uncovered interruption instead of switching back to the receipted peer.
	pUncovered := NewRoundProofs([]proto.Session{idle, stopped}, link, func(c proto.Session) (bool, bool, string) {
		if c.SessionID == idle.SessionID {
			return false, true, "i2"
		}
		return false, true, "k1"
	}).WithInterruptedReceipt(true, stopped.MachineID, stopped.SessionID, "k1",
		[][3]string{{idle.MachineID, idle.SessionID, "i1"}, {stopped.MachineID, stopped.SessionID, "k1"}})
	if rec, ok := pUncovered.RecoverySession(pUncovered.SettledRows([]proto.Session{idle, stopped})); !ok || rec.SessionID != idle.SessionID {
		t.Fatalf("RecoverySession = (%s, %v), want uncovered %s", rec.SessionID, ok, idle.SessionID)
	}
}

func TestSelectRoundTurnDelayedCoveredEvent(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a, b := liveRow("a", false, now), liveRow("b", false, now)
	a.Status, b.Status, b.MachineID = proto.StatusIdle, proto.StatusIdle, "other"
	event := TurnEvent(b.MachineID, b.SessionID, "")
	ends := map[string]string{"a": "a2", "b": "b1"}
	items := func(c proto.Session) ([]proto.Item, bool) {
		return []proto.Item{{ID: ends[c.SessionID], Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: now}}, true
	}
	for _, rows := range [][]proto.Session{{a, b}, {b, a}} {
		t.Run(rows[0].SessionID+" first", func(t *testing.T) {
			// B's receipt covered A's previous end, but A has since been interrupted again.
			p := roundProofsOf(rows, nil, nil).WithInterruptedReceipt(true, b.MachineID, b.SessionID, "b1",
				[][3]string{{a.MachineID, a.SessionID, "a1"}, {b.MachineID, b.SessionID, "b1"}})
			firstItems, _ := items(rows[0])
			got, selected, read, held := SelectRoundTurn(rows, &p, rows[0], firstItems, true, false, event, nil,
				func(string) (uint64, time.Time) { return 1, now }, func(proto.Session, time.Time, uint64, bool, string) {}, items,
				func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) })
			end := RoundEnd(selected)
			if held || !read || got.SessionID != a.SessionID || end != "a2" {
				t.Fatalf("selected %s end %q (held=%v, read=%v), want a end a2", got.SessionID, end, held, read)
			}

			// After A is receipted, recovering B must not settle its old end again.
			p = p.WithInterruptedReceipt(true, got.MachineID, got.SessionID, end, p.InterruptedEnds(got, true, end, true))
			handled, looked := p.HandleRecoveredInterruption(b, "b1", false, false, func() {}, func() bool {
				t.Fatal("settled B twice")
				return false
			})
			if !handled || !looked {
				t.Fatal("B's covered end was not suppressed on recovery")
			}
		})
	}
}

func TestPreferInterruptionStoppedProofAndTies(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cur, peer := liveRow("b", false, now), historyRow("a", false, now)
	cur.Status, peer.MachineID = proto.StatusIdle, "other"
	curEvent, peerEvent := TurnEvent(cur.MachineID, cur.SessionID, ""), TurnEvent(peer.MachineID, peer.SessionID, "")
	sweep := [2]string{}
	p := roundProofsOf([]proto.Session{cur, peer}, nil, nil)
	p.Saw(peer, true, "a2")
	covered := p.WithInterruptedReceipt(true, cur.MachineID, cur.SessionID, "b1",
		[][3]string{{cur.MachineID, cur.SessionID, "b1"}, {peer.MachineID, peer.SessionID, "a1"}})
	for _, tc := range []struct {
		name    string
		proofs  RoundProofs
		peerEnd string
		event   [2]string
		want    bool
	}{
		{"uncovered proven peer beats current event", covered, "a2", curEvent, true},
		{"peer event cannot override changed end", covered, "a3", peerEvent, false},
		{"sweep rejects changed end", covered, "a3", sweep, false},
		{"both uncovered follow current event", p, "a2", curEvent, false},
		{"both uncovered follow peer event", p, "a2", peerEvent, true},
		{"both uncovered reject stale stopped event", p, "a3", peerEvent, false},
		{"both uncovered sweep prefers proven peer", p, "a2", sweep, true},
		{"both covered follow current event", covered, "a1", curEvent, false},
		{"both covered follow peer event", covered, "a1", peerEvent, true},
		{"both covered sweep keeps receipt", covered, "a1", sweep, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.proofs.preferInterruption(cur, "b1", peer, tc.peerEnd, tc.event); got != tc.want {
				t.Fatalf("preferInterruption = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInterruptedEndsAndInboxRecipientRecovery(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	idle := liveRow("first", false, now)
	idle.Status = proto.StatusIdle
	stopped := historyRow("second", false, now)
	stopped.MachineID = "other"
	idlePeer := liveRow("second", false, now)
	idlePeer.Status, idlePeer.MachineID = proto.StatusIdle, "other"
	third := historyRow("third", false, now)
	third.MachineID = "box3"
	link := func(_ proto.Session, end string) (bool, RoundStart) {
		return false, RoundStart{end: end, base: "before", known: true}
	}

	// coverPeers=false keeps prior covered ends and last, without marking an unhandled peer covered.
	p := NewRoundProofs([]proto.Session{idle, stopped, third}, link, func(c proto.Session) (bool, bool, string) {
		switch c.SessionID {
		case idle.SessionID:
			return false, true, "i1"
		case stopped.SessionID:
			return false, true, "k1"
		case third.SessionID:
			return false, true, "k3"
		}
		return false, false, ""
	}).WithInterruptedReceipt(true, idle.MachineID, idle.SessionID, "i1",
		[][3]string{{idle.MachineID, idle.SessionID, "i1"}})
	gotNoPeers := p.InterruptedEnds(stopped, true, "k1", false)
	wantNoPeers := [][3]string{{idle.MachineID, idle.SessionID, "i1"}, {stopped.MachineID, stopped.SessionID, "k1"}}
	if len(gotNoPeers) != len(wantNoPeers) || gotNoPeers[0] != wantNoPeers[0] || gotNoPeers[1] != wantNoPeers[1] {
		t.Fatalf("InterruptedEnds(coverPeers=false) = %v, want %v", gotNoPeers, wantNoPeers)
	}
	gotWithPeers := p.InterruptedEnds(stopped, true, "k1", true)
	if len(gotWithPeers) != 3 {
		t.Fatalf("InterruptedEnds(coverPeers=true) = %v, want 3 covered ends", gotWithPeers)
	}

	// HandleRecoveredInterruption must not suppress an Inbox recipient via CoveredPeer:
	// an idle recipient falls through to recoverTurn, and a stopped recipient settles.
	pIdleCovered := NewRoundProofs([]proto.Session{idle, idlePeer}, link, func(c proto.Session) (bool, bool, string) {
		return false, true, map[string]string{idle.SessionID: "i1", idlePeer.SessionID: "j1"}[c.SessionID]
	}).WithInterruptedReceipt(true, idle.MachineID, idle.SessionID, "i1",
		[][3]string{{idle.MachineID, idle.SessionID, "i1"}, {idlePeer.MachineID, idlePeer.SessionID, "j1"}})
	if handled, looked := pIdleCovered.HandleRecoveredInterruption(idlePeer, "j1", false, true, func() {}, func() bool { return true }); handled || looked {
		t.Fatalf("idle inbox recipient suppressed: handled=%v looked=%v, want false, false", handled, looked)
	}
	if handled, looked := pIdleCovered.HandleRecoveredInterruption(idlePeer, "j1", false, false, func() {}, func() bool { return true }); !handled || !looked {
		t.Fatalf("idle non-inbox covered peer not suppressed: handled=%v looked=%v, want true, true", handled, looked)
	}

	pStoppedCovered := NewRoundProofs([]proto.Session{idle, stopped}, link, func(c proto.Session) (bool, bool, string) {
		return false, true, map[string]string{idle.SessionID: "i1", stopped.SessionID: "k1"}[c.SessionID]
	}).WithInterruptedReceipt(true, idle.MachineID, idle.SessionID, "i1",
		[][3]string{{idle.MachineID, idle.SessionID, "i1"}, {stopped.MachineID, stopped.SessionID, "k1"}})
	settled := false
	if handled, looked := pStoppedCovered.HandleRecoveredInterruption(stopped, "k1", false, true, func() {}, func() bool { settled = true; return true }); !handled || !looked || !settled {
		t.Fatalf("stopped inbox recipient not settled: handled=%v looked=%v settled=%v", handled, looked, settled)
	}
}
