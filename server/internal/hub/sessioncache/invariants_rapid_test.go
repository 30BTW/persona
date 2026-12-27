package sessioncache

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
	"pgregory.net/rapid"
)

func TestRapidCacheMachineFenceAndBudgetInvariants(t *testing.T) {
	var (
		coldMachineFenceRejected  int
		unsupportedFoldBgRejected int
		budgetRecountObserved     int
		validStoreCommitted       int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var c Cache
		machines := []string{"m1", "m2"}
		sids := []string{"s1", "s2", "s3"}
		sess := Session{listed: true, rev: 1}

		type minted struct {
			key           Key
			ticket        Ticket
			coldAtMint    bool
			invalid       bool
			machineFenced bool
		}
		var tickets []*minted
		histSeq := 0
		nextHistory := func() string {
			histSeq++
			return fmt.Sprintf("h-%d", histSeq)
		}
		drawKey := func(label string) Key {
			return NewKey(
				rapid.SampledFrom(machines).Draw(rt, label+"-m"),
				rapid.SampledFrom(sids).Draw(rt, label+"-s"),
			)
		}
		checkInvariants := func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			sum := 0
			for k, e := range c.entries {
				want := entryBytes(e)
				if e.bytes != want {
					rt.Fatalf("entry %+v bytes=%d != entryBytes=%d", k, e.bytes, want)
				}
				if e.bytes > MaxBytesPerSession {
					rt.Fatalf("entry %+v bytes=%d exceeds MaxBytesPerSession=%d", k, e.bytes, MaxBytesPerSession)
				}
				sum += e.bytes
			}
			if c.total != sum {
				rt.Fatalf("c.total=%d != sum(entries)=%d", c.total, sum)
			}
			if c.total > MaxBytes {
				rt.Fatalf("c.total=%d exceeds MaxBytes=%d", c.total, MaxBytes)
			}
			if len(c.entries) > MaxSessions {
				rt.Fatalf("entries=%d exceeds MaxSessions=%d", len(c.entries), MaxSessions)
			}
		}

		steps := rapid.IntRange(14, 28).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 10).Draw(rt, "op") {
			case 0, 8: // mint ticket (often on a cold key)
				c.mu.Lock()
				var coldKeys []Key
				for _, m := range machines {
					for _, s := range sids {
						ck := NewKey(m, s)
						if c.entries[ck] == nil && c.fences[ck].epoch == 0 {
							coldKeys = append(coldKeys, ck)
						}
					}
				}
				c.mu.Unlock()
				var k Key
				if len(coldKeys) > 0 && rapid.IntRange(0, 3).Draw(rt, "prefer-cold-key") != 0 {
					k = coldKeys[rapid.IntRange(0, len(coldKeys)-1).Draw(rt, "cold-key-idx")]
				} else {
					k = drawKey("mint")
				}
				c.mu.Lock()
				cold := c.entries[k] == nil && c.fences[k].epoch == 0
				c.mu.Unlock()
				tickets = append(tickets, &minted{key: k, ticket: c.BeginRead(k), coldAtMint: cold})

			case 1, 9: // InvalidateMachine
				var coldLiveMachines []string
				for _, m := range machines {
					for _, tk := range tickets {
						if !tk.invalid && tk.coldAtMint && tk.key.machineID == m {
							coldLiveMachines = append(coldLiveMachines, m)
							break
						}
					}
				}
				var mid string
				if len(coldLiveMachines) > 0 && rapid.IntRange(0, 3).Draw(rt, "inv-cold-machine") != 0 {
					mid = coldLiveMachines[rapid.IntRange(0, len(coldLiveMachines)-1).Draw(rt, "inv-cold-m-idx")]
				} else {
					mid = rapid.SampledFrom(machines).Draw(rt, "inv-m")
				}
				c.InvalidateMachine(mid)
				for _, tk := range tickets {
					if tk.key.machineID == mid {
						if !tk.invalid {
							tk.machineFenced = true
						}
						tk.invalid = true
					}
				}

			case 2: // Invalidate single session
				k := drawKey("inv-k")
				c.Invalidate(k.machineID, k.sessionID)
				for _, tk := range tickets {
					if tk.key == k {
						tk.invalid = true
					}
				}

			case 3: // Clear (occasional so cache builds realistic multi-entry state)
				if rapid.IntRange(0, 4).Draw(rt, "do-clear") == 0 {
					c.Clear()
					for _, tk := range tickets {
						tk.invalid = true
					}
					break
				}
				// Otherwise commit a fresh valid watermarked read.
				k := drawKey("fresh-k")
				c.mu.Lock()
				prev := c.entries[k]
				prevHist := ""
				if prev != nil {
					prevHist = prev.history
				}
				c.mu.Unlock()
				h := nextHistory()
				p := latestPage(h, false, userItem(1, "q"), assistantItem(2, "a"), assistantItem(10, "tail"))
				p.committedToSeq = ptr(3)
				if c.StoreRead(k, c.BeginRead(k), sess, Query{limit: 10}, p) {
					validStoreCommitted++
					if prevHist != "" && prevHist != h {
						for _, other := range tickets {
							if other.key == k {
								other.invalid = true
							}
						}
					}
				}

			case 4, 10: // StoreRead using an existing or fresh ticket
				var tk *minted
				if len(tickets) > 0 && rapid.IntRange(0, 3).Draw(rt, "reuse-ticket") != 0 {
					// Prefer testing cold tickets invalidated by InvalidateMachine when present.
					var coldInv []*minted
					for _, cand := range tickets {
						if cand.invalid && cand.coldAtMint && cand.machineFenced {
							coldInv = append(coldInv, cand)
						}
					}
					if len(coldInv) > 0 && rapid.IntRange(0, 3).Draw(rt, "pick-cold-inv") != 0 {
						tk = coldInv[rapid.IntRange(0, len(coldInv)-1).Draw(rt, "cold-idx")]
					} else {
						tk = tickets[rapid.IntRange(0, len(tickets)-1).Draw(rt, "tk-idx")]
					}
				} else {
					k := drawKey("store-k")
					tk = &minted{key: k, ticket: c.BeginRead(k)}
					tickets = append(tickets, tk)
				}
				c.mu.Lock()
				prev := c.entries[tk.key]
				prevHist := ""
				if prev != nil {
					prevHist = prev.history
				}
				c.mu.Unlock()

				h := prevHist
				if h == "" || rapid.Bool().Draw(rt, "new-hist") {
					h = nextHistory()
				}
				p := latestPage(h, false, userItem(1, "q"), assistantItem(2, "a"), assistantItem(10, "tail"))
				if rapid.IntRange(0, 3).Draw(rt, "with-watermark") != 0 {
					p.committedToSeq = ptr(3)
				}
				committed := c.StoreRead(tk.key, tk.ticket, sess, Query{limit: 10}, p)
				if tk.invalid {
					if committed {
						rt.Fatalf("invalidated ticket committed StoreRead for %+v", tk.key)
					}
					if c.TicketValid(tk.key, tk.ticket) {
						rt.Fatalf("invalidated ticket still valid for %+v", tk.key)
					}
					if _, staleOK := c.StaleRead(tk.key, sess, Query{limit: 10}, tk.ticket); staleOK {
						rt.Fatalf("invalidated ticket served StaleRead for %+v", tk.key)
					}
					if tk.coldAtMint && tk.machineFenced {
						coldMachineFenceRejected++
					}
				} else if committed {
					validStoreCommitted++
					// A structural history change invalidates older tickets on the same key.
					if prevHist != "" && prevHist != h {
						for _, other := range tickets {
							if other.key == tk.key && other != tk {
								other.invalid = true
							}
						}
					}
				}

			case 5: // Unsupported fold_background query must always be AnswerNotCacheable
				k := drawKey("bg-k")
				badQ := rapid.SampledFrom([]Query{
					{after: true, afterSeq: 2, foldBackground: true},
					{after: true, afterSeq: 2, turns: 2, foldBackground: true},
					{beforeSeq: 4, turns: 2, foldBackground: true},
					{limit: 80, foldBackground: true},
				}).Draw(rt, "bad-bg-q")
				if _, ans := c.Answer(k, sess, badQ, false); ans != AnswerNotCacheable {
					rt.Fatalf("unsupported fold_background query answered %v, want %v", ans, AnswerNotCacheable)
				}
				bgFold := proto.Item{
					ID: "fold:bg", Seq: 5, Role: "assistant", Kind: proto.KindFold,
					Fold: &proto.Fold{Scope: proto.FoldScopeBackground, Rounds: 2, ThroughSeq: 5},
				}
				if c.StoreRead(k, c.BeginRead(k), sess, badQ, Page{
					items: []proto.Item{bgFold},
					span:  Span{history: nextHistory(), fromSeq: ptr(2), toSeq: ptr(5)},
				}) {
					rt.Fatalf("unsupported fold_background query stored into cache: %+v", badQ)
				}
				unsupportedFoldBgRejected++

			case 6: // Raised-watermark non-reread tailBranches recount path
				c.mu.Lock()
				var eligible []Key
				for ek, e := range c.entries {
					if e != nil && !e.folded && !e.foldBackground && e.committedToSeq != nil && *e.committedToSeq < 8 && e.coveredTo >= 10 {
						eligible = append(eligible, ek)
					}
				}
				slices.SortFunc(eligible, func(a, b Key) int {
					if keyLess(a, b) {
						return -1
					}
					if keyLess(b, a) {
						return 1
					}
					return 0
				})
				var k Key
				var hist string
				hasWatermark := len(eligible) > 0
				if hasWatermark {
					k = eligible[rapid.IntRange(0, len(eligible)-1).Draw(rt, "branch-idx")]
					hist = c.entries[k].history
				}
				c.mu.Unlock()
				if hasWatermark {
					size := rapid.SampledFrom([]int{64, 512 << 10, MaxBytesPerSession + 256}).Draw(rt, "branch-size")
					c.Store(k, sess, Query{after: true, afterSeq: 5}, Page{
						items:          []proto.Item{assistantItem(6, "x"), assistantItem(10, "tail")},
						tailBranches:   []proto.BranchSummary{{BranchID: "b1", Preview: strings.Repeat("b", size)}},
						committedToSeq: ptr(8),
						span:           Span{history: hist, fromSeq: ptr(5), toSeq: ptr(10)},
					})
					budgetRecountObserved++
				}

			case 7: // Push frame with optional explicit from_seq=0 reset
				k := drawKey("push-k")
				h := nextHistory()
				c.ApplyPushFrame(k, sess, Span{history: h, fromSeq: ptr(0), toSeq: ptr(4)}, false, false, ptr(2),
					[]proto.Item{userItem(1, "p1"), assistantItem(2, "p2"), assistantItem(4, "p4")})
				for _, tk := range tickets {
					if tk.key == k {
						tk.invalid = true
					}
				}
			}
			checkInvariants()
		}
	})

	if unsupportedFoldBgRejected == 0 {
		t.Fatal("anti-vacuity: unsupported fold_background rejection never triggered")
	}
	if validStoreCommitted == 0 {
		t.Fatal("anti-vacuity: valid StoreRead commit never triggered")
	}
	if coldMachineFenceRejected == 0 {
		t.Fatal("anti-vacuity: cold InvalidateMachine ticket rejection never triggered")
	}
	if budgetRecountObserved == 0 {
		t.Fatal("anti-vacuity: raised-watermark tailBranches recount never triggered")
	}
}

func TestRapidHeldNeedsClassificationInvariants(t *testing.T) {
	var (
		sawSupervised              int
		sawHeld                    int
		sawDelegatingQuestionAndP1 int
		sawCrossMachineFold        int
	)

	rapid.Check(t, func(rt *rapid.T) {
		machines := []string{"m1", "m2"}
		sessions := []string{"s1", "s2"}
		kinds := []string{proto.IxPermission, proto.IxScreen, proto.IxQuestion}
		levels := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}

		n := rapid.IntRange(2, 16).Draw(rt, "cardCount")
		crossMachine := rapid.Bool().Draw(rt, "crossMachine")
		cards := make([]proto.Interaction, 0, n)
		for i := range n {
			mid := rapid.SampledFrom(machines).Draw(rt, "mid")
			sid := rapid.SampledFrom(sessions).Draw(rt, "sid")
			ix := proto.Interaction{
				ID:         fmt.Sprintf("ix-%d", i),
				MachineID:  mid,
				SessionID:  sid,
				Kind:       rapid.SampledFrom(kinds).Draw(rt, "kind"),
				Delegating: rapid.Bool().Draw(rt, "delegating"),
				PushLevel:  rapid.SampledFrom(levels).Draw(rt, "level"),
			}
			if rapid.IntRange(0, 4).Draw(rt, "mirror") == 0 {
				ix.MirrorOf = "orig"
			}
			if rapid.IntRange(0, 2).Draw(rt, "folded") == 0 {
				ix.FoldedUnder = rapid.SampledFrom(sessions).Draw(rt, "under")
				ix.FoldedUnderMachineID = rapid.SampledFrom([]string{"", "m1", "m2"}).Draw(rt, "under-m")
			}
			cards = append(cards, ix)
		}

		// Independent oracle from the card semantics.
		type homeOracle struct {
			supCount  int
			heldCount int
			openCount int // P0 or delegating question (stays counted)
		}
		homes := map[[2]string]*homeOracle{}
		for _, ix := range cards {
			if ix.MirrorOf != "" {
				continue
			}
			home := ix.FoldedUnder
			homeM := ix.FoldedUnderMachineID
			if home != "" && homeM != "" && homeM != ix.MachineID {
				sawCrossMachineFold++
			}
			if home == "" || (!crossMachine && homeM != "" && homeM != ix.MachineID) {
				home = ix.SessionID
				homeM = ix.MachineID
			} else if homeM == "" {
				homeM = ix.MachineID
			}
			if home == "" {
				continue
			}
			k := [2]string{homeM, home}
			st := homes[k]
			if st == nil {
				st = &homeOracle{}
				homes[k] = st
			}
			switch {
			case ix.Delegating && ix.Kind != proto.IxQuestion:
				st.supCount++
			case ix.Delegating:
				st.openCount++
			case ix.PushLevel == assistantwire.LevelP1 || ix.PushLevel == assistantwire.LevelP2:
				st.heldCount++
			default:
				st.openCount++
			}
		}

		var wantHeld, wantSup []string
		for k, st := range homes {
			id := sessionlist.ListID(k[0], k[1])
			if st.openCount > 0 && st.heldCount > 0 {
				sawDelegatingQuestionAndP1++
			}
			switch {
			case st.supCount > 0 && st.heldCount == 0 && st.openCount == 0:
				wantSup = append(wantSup, id)
				sawSupervised++
			case st.heldCount > 0 && st.openCount == 0:
				wantHeld = append(wantHeld, id)
				sawHeld++
			}
		}
		slices.Sort(wantHeld)
		slices.Sort(wantSup)

		gotHeld, gotSup := HeldNeedsIDs(cards, crossMachine)
		if !slices.Equal(gotHeld, wantHeld) {
			rt.Fatalf("held = %v, want %v (crossMachine=%v)", gotHeld, wantHeld, crossMachine)
		}
		if !slices.Equal(gotSup, wantSup) {
			rt.Fatalf("supervised = %v, want %v (crossMachine=%v)", gotSup, wantSup, crossMachine)
		}
		// Repeat call must produce identical deterministic order.
		gotHeld2, gotSup2 := HeldNeedsIDs(cards, crossMachine)
		if !slices.Equal(gotHeld, gotHeld2) || !slices.Equal(gotSup, gotSup2) {
			rt.Fatalf("HeldNeedsIDs returned non-deterministic order")
		}
	})

	if sawSupervised == 0 || sawHeld == 0 || sawDelegatingQuestionAndP1 == 0 || sawCrossMachineFold == 0 {
		t.Fatalf("anti-vacuity failed: sup=%d held=%d open+held=%d cross=%d",
			sawSupervised, sawHeld, sawDelegatingQuestionAndP1, sawCrossMachineFold)
	}
}

func TestRapidOriginBookRecoveryAndSilentReclamation(t *testing.T) {
	var (
		sawSaid         atomic.Int64
		sawUnsupported  atomic.Int64
		sawUnanswered   atomic.Int64
		sawAbort        atomic.Int64
		sawSilentPruned int
	)

	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		now := base
		book := &OriginBook{
			Now:  func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now },
			Wait: time.Second,
		}
		machines := []string{"m1", "m2", "m3"}
		dirs := []string{"/a", "/b", "/c"}

		steps := rapid.IntRange(4, 10).Draw(rt, "steps")
		for range steps {
			if rapid.Bool().Draw(rt, "advance") {
				delta := rapid.SampledFrom([]time.Duration{
					30 * time.Second,
					OriginRetry + time.Second,
					OriginFresh + time.Minute,
				}).Draw(rt, "delta")
				clockMu.Lock()
				now = now.Add(delta)
				clockMu.Unlock()
			}
			clockMu.Lock()
			cur := now
			clockMu.Unlock()
			var expiredSilent []string
			book.mu.Lock()
			for mid, until := range book.silent {
				if !cur.Before(until) {
					expiredSilent = append(expiredSilent, mid)
				}
			}
			book.mu.Unlock()

			p := sessionlist.Place{
				Machine: rapid.SampledFrom(machines).Draw(rt, "m"),
				Key:     rapid.SampledFrom(dirs).Draw(rt, "dir"),
			}
			outcome := rapid.SampledFrom([]string{"said", "unsupported", "unanswered", "abort"}).Draw(rt, "outcome")
			book.OriginsOf(context.Background(), []sessionlist.Place{p}, func(_ context.Context, _ sessionlist.Place) (string, int) {
				switch outcome {
				case "said":
					sawSaid.Add(1)
					return "github.com/org/repo", OriginSaid
				case "unsupported":
					sawUnsupported.Add(1)
					return "", OriginUnsupported
				case "abort":
					sawAbort.Add(1)
					runtime.Goexit()
					return "", OriginUnanswered
				default:
					sawUnanswered.Add(1)
					return "", OriginUnanswered
				}
			})
			if !book.WaitForAsks(context.Background()) {
				rt.Fatal("WaitForAsks did not complete")
			}
			// ask releases its per-machine slot in the outer defer right after closing e.asking.
			slotDeadline := time.Now().Add(2 * time.Second)
			for {
				book.mu.Lock()
				busy := ""
				for mid, slot := range book.slots {
					if len(slot) != 0 {
						busy = mid
						break
					}
				}
				book.mu.Unlock()
				if busy == "" {
					break
				}
				if time.Now().After(slotDeadline) {
					rt.Fatalf("OriginAsks slot leaked for %s", busy)
				}
				runtime.Gosched()
			}

			book.mu.Lock()
			for _, mid := range expiredSilent {
				if mid == p.Machine && outcome == "unsupported" {
					continue
				}
				if until, still := book.silent[mid]; still && !cur.Before(until) {
					book.mu.Unlock()
					rt.Fatalf("expired silent record for %s survived OriginsOf prune", mid)
				}
				sawSilentPruned++
			}
			for pl, e := range book.entries {
				if e.asking != nil {
					book.mu.Unlock()
					rt.Fatalf("asking channel stuck non-nil for %+v", pl)
				}
			}
			book.mu.Unlock()
		}
	})

	if sawSaid.Load() == 0 || sawUnsupported.Load() == 0 || sawUnanswered.Load() == 0 || sawAbort.Load() == 0 || sawSilentPruned == 0 {
		t.Fatalf("anti-vacuity failed: said=%d unsupported=%d unanswered=%d abort=%d silentPruned=%d",
			sawSaid.Load(), sawUnsupported.Load(), sawUnanswered.Load(), sawAbort.Load(), sawSilentPruned)
	}
}

func TestRapidHistoryReadsKeyIsolationAndCapacityBounds(t *testing.T) {
	oldMax := HistoryReadMax
	HistoryReadMax = 3
	t.Cleanup(func() { HistoryReadMax = oldMax })

	var (
		sawNulKey         int
		sawEviction       int
		sawExpiredCleanup int
		sawHit            int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var r HistoryReads
		oracle := map[Key]time.Time{}
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

		// Include NUL-bearing keys that previously collided under machine+"\x00"+sid.
		machines := []string{"a", "a\x00b", "m1"}
		sids := []string{"c", "b\x00c", "s1", "s2"}

		steps := rapid.IntRange(14, 28).Draw(rt, "steps")
		for range steps {
			switch rapid.IntRange(0, 9).Draw(rt, "op") {
			case 0, 1: // advance clock
				delta := rapid.SampledFrom([]time.Duration{
					0,
					time.Minute,
					12 * time.Hour,
					HistoryKeep + time.Second,
				}).Draw(rt, "delta")
				now = now.Add(delta)

			case 2, 3, 4, 5, 6: // Remember
				m := rapid.SampledFrom(machines).Draw(rt, "m")
				s := rapid.SampledFrom(sids).Draw(rt, "s")
				if strings.Contains(m, "\x00") || strings.Contains(s, "\x00") {
					sawNulKey++
				}
				r.Remember(m, s, now)

				// Mirror contract in independent oracle.
				k := NewKey(m, s)
				if len(oracle) >= HistoryReadMax {
					for ok, at := range oracle {
						if now.Sub(at) > HistoryKeep {
							delete(oracle, ok)
						}
					}
					if _, exists := oracle[k]; !exists {
						for len(oracle) >= HistoryReadMax {
							var oldestKey Key
							var oldestAt time.Time
							has := false
							for ok, at := range oracle {
								if !has || at.Before(oldestAt) || (at.Equal(oldestAt) && keyLess(ok, oldestKey)) {
									oldestKey, oldestAt, has = ok, at, true
								}
							}
							delete(oracle, oldestKey)
							sawEviction++
						}
					}
				}
				oracle[k] = now

			default: // Readable
				var m, s string
				var expired []Key
				for ok, at := range oracle {
					if now.Sub(at) > HistoryKeep {
						expired = append(expired, ok)
					}
				}
				if len(expired) > 0 && rapid.IntRange(0, 3).Draw(rt, "read-expired") != 0 {
					slices.SortFunc(expired, func(a, b Key) int {
						if keyLess(a, b) {
							return -1
						}
						if keyLess(b, a) {
							return 1
						}
						return 0
					})
					ek := expired[rapid.IntRange(0, len(expired)-1).Draw(rt, "exp-idx")]
					m, s = ek.machineID, ek.sessionID
				} else {
					m = rapid.SampledFrom(machines).Draw(rt, "rm")
					s = rapid.SampledFrom(sids).Draw(rt, "rs")
				}
				got := r.Readable(m, s, now)
				k := NewKey(m, s)
				at, exists := oracle[k]
				want := exists && now.Sub(at) <= HistoryKeep
				if exists && !want {
					delete(oracle, k)
					sawExpiredCleanup++
				}
				if got != want {
					rt.Fatalf("Readable(%q, %q) = %v, want %v", m, s, got, want)
				}
				if got {
					sawHit++
				}
			}

			r.mu.Lock()
			size := len(r.at)
			r.mu.Unlock()
			if size > HistoryReadMax {
				rt.Fatalf("HistoryReads size=%d exceeds HistoryReadMax=%d", size, HistoryReadMax)
			}
			if size != len(oracle) {
				rt.Fatalf("HistoryReads size=%d != oracle size=%d", size, len(oracle))
			}
		}
	})

	if sawNulKey == 0 || sawEviction == 0 || sawExpiredCleanup == 0 || sawHit == 0 {
		t.Fatalf("anti-vacuity failed: nul=%d eviction=%d expired=%d hit=%d",
			sawNulKey, sawEviction, sawExpiredCleanup, sawHit)
	}
}
