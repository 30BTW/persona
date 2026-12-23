package directionidle

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// countingStore is the platform fake's store that counts how often the idle book is read.
type countingStore struct {
	*platformtest.MemStore
	mu    sync.Mutex
	reads int
}

func (s *countingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == BookKey {
		s.mu.Lock()
		s.reads++
		s.mu.Unlock()
	}
	return s.MemStore.Setting(ctx, key, out)
}

func (s *countingStore) bookReads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// gateHost is the fake host with a per-lead world and a count of every gate it was asked.
type gateHost struct {
	*fakeHost
	store                        *countingStore
	wakes                        map[string]directionwake.State
	closedAsks, wakeAsks, seatAs int
}

func newGateHost(t *testing.T) *gateHost {
	t.Helper()
	h := &gateHost{fakeHost: newFakeHost(t), wakes: map[string]directionwake.State{}}
	h.store = &countingStore{MemStore: h.fakeHost.MemStore()}
	h.SetStore(h.store)
	return h
}

func (h *gateHost) Closed(ctx context.Context, lead string) (bool, bool) {
	h.closedAsks++
	return h.fakeHost.Closed(ctx, lead)
}

func (h *gateHost) Wake(_ context.Context, lead string, _ time.Time) (directionwake.State, bool) {
	h.wakeAsks++
	if w, ok := h.wakes[lead]; ok {
		return w, h.wakeOK
	}
	return h.wake, h.wakeOK
}

func (h *gateHost) Seat(ctx context.Context, lead string) (string, string) {
	h.seatAs++
	return h.fakeHost.Seat(ctx, lead)
}

// A sweep in which no direction is idle-due reads and writes no setting and asks no archive, record or wake state.
func TestRunWithNothingDueTouchesNoBook(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	h := newGateHost(t)
	h.leads = []string{"leadA", "leadB", "main", "bg", ""}
	h.lastTurns["leadA"] = now.Add(-time.Hour)                    // at work recently
	h.lastTurns["leadB"] = now.Add(-2*time.Hour - 59*time.Minute) // just under the threshold
	for range 3 {
		Run(context.Background(), now, baseCfg(ptrInt(3)), h)
	}
	if got := h.store.bookReads(); got != 0 {
		t.Fatalf("book read %d times with nothing due", got)
	}
	if puts := h.store.MemStore.Puts(); puts != 0 {
		t.Fatalf("book written %d times with nothing due", puts)
	}
	if h.closedAsks+h.wakeAsks+h.seatAs != 0 || len(h.raises) != 0 {
		t.Fatalf("gates asked closed=%d wake=%d seat=%d, raises %v", h.closedAsks, h.wakeAsks, h.seatAs, h.raises)
	}
}

// Once a stretch was told, the following sweeps read the book once each and stop at it: no archive, record or wake
// read and no write while the direction stays idle; its next turn is a new stretch and is told at once.
func TestRunToldStretchStopsAtTheBook(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	h := newGateHost(t)
	h.lastTurn = now.Add(-4 * time.Hour)
	Run(ctx, now, baseCfg(ptrInt(3)), h)
	if len(h.raises) != 1 || h.closedAsks != 1 || h.wakeAsks != 1 {
		t.Fatalf("first sweep: raises %v closed %d wake %d", h.raises, h.closedAsks, h.wakeAsks)
	}
	puts := h.store.MemStore.Puts()
	for i := range 4 {
		Run(ctx, now.Add(time.Duration(i+1)*time.Minute), baseCfg(ptrInt(3)), h)
	}
	if h.closedAsks != 1 || h.wakeAsks != 1 || len(h.raises) != 1 || h.store.MemStore.Puts() != puts {
		t.Fatalf("told sweeps: closed %d wake %d raises %d puts %d->%d", h.closedAsks, h.wakeAsks, len(h.raises), puts, h.store.MemStore.Puts())
	}
	if got := h.store.bookReads(); got != 5 {
		t.Fatalf("book reads %d, want one per sweep with a due direction (5)", got)
	}
	// A new turn ended: a new stretch, told on the first sweep it is due (no settle, no extra delay).
	h.lastTurn = now.Add(time.Hour)
	Run(ctx, now.Add(4*time.Hour+time.Second), baseCfg(ptrInt(3)), h)
	if len(h.raises) != 2 || h.raises[1].key != directionwake.IdleKey("leadA", now.Add(time.Hour)) {
		t.Fatalf("the new stretch was not told at once: %+v", h.raises)
	}
}

// A book that cannot be read stops the sweep before any raise, only once a direction is due.
func TestRunUnreadableBookFailsClosedOnlyWhenDue(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	h := newGateHost(t)
	h.store.MemStore.FailSettings(errors.New("db down"))
	h.lastTurn = now.Add(-time.Hour)
	Run(context.Background(), now, baseCfg(ptrInt(3)), h)
	if logs := h.Logs(); len(logs) != 0 {
		t.Fatalf("a sweep with nothing due logged %v", logs)
	}
	h.lastTurn = now.Add(-4 * time.Hour)
	Run(context.Background(), now, baseCfg(ptrInt(3)), h)
	if len(h.raises) != 0 || h.closedAsks != 0 {
		t.Fatalf("unreadable book: raises %v closed asks %d", h.raises, h.closedAsks)
	}
	if logs := h.Logs(); len(logs) != 1 {
		t.Fatalf("want one load-book log, got %v", logs)
	}
}

// oracleRun is the sweep with the gates in their previous order (book first, then closed, wake, last turn, told):
// the reference the reordered Run must match raise for raise and book for book.
func oracleRun(ctx context.Context, now time.Time, cfg Config, h Host) {
	hours := directionwake.IdleHoursOf(cfg.hours)
	if hours <= 0 || cfg.quiet {
		return
	}
	leads, ok := h.Leads(ctx)
	if !ok || len(leads) == 0 {
		return
	}
	b, err := loadBook(ctx, h)
	if err != nil {
		return
	}
	dirty := prune(b, now)
	var candidates []candidate
	for _, lead := range leads {
		if lead == "" || lead == cfg.main || lead == cfg.background {
			continue
		}
		closed, loaded := h.Closed(ctx, lead)
		if !loaded || closed {
			continue
		}
		wake, wakeOK := h.Wake(ctx, lead, now)
		if !wakeOK || !wake.FullyEmpty() {
			continue
		}
		last, lastOK := h.LastTurnEnd(ctx, lead)
		if !lastOK || !directionwake.IdleDue(last, now, hours) {
			continue
		}
		if _, told := b[directionwake.IdleKey(lead, last)]; told {
			continue
		}
		name, space := h.Seat(ctx, lead)
		if name == "" {
			name = lead
		}
		key := directionwake.IdleKey(lead, last)
		b[key] = now
		dirty = true
		candidates = append(candidates, candidate{lead: lead, space: space, key: key,
			detail: clipIdle(name + " · idle " + strconv.Itoa(int(now.Sub(last).Hours())) + "h")})
	}
	if dirty {
		if err := saveBook(ctx, h, b); err != nil {
			return
		}
	}
	for _, c := range candidates {
		h.Raise(c.lead, c.space, c.key, c.detail)
	}
}

// Over random worlds and sweeps (leads at work or idle, closed, unreadable, woken, told before, sweeps minutes to
// days apart so the book prunes), the reordered sweep raises exactly what the previous order raised, in the same
// order, and leaves the same book after every sweep.
func TestRunMatchesThePreviousGateOrder(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 39826))
		got, want := newGateHost(t), newGateHost(t)
		now := start
		for sweep := range 12 {
			now = now.Add([]time.Duration{time.Minute, time.Hour, 7 * time.Hour, 20 * 24 * time.Hour}[rng.IntN(4)])
			leads := []string{"main", "bg"}
			for i := range 1 + rng.IntN(5) {
				leads = append(leads, fmt.Sprintf("lead%d", i))
			}
			rng.Shuffle(len(leads), func(i, j int) { leads[i], leads[j] = leads[j], leads[i] })
			for _, h := range []*gateHost{got, want} {
				h.leads = leads
				h.closed, h.closedOK, h.lastTurns, h.wakes = map[string]bool{}, map[string]bool{}, map[string]time.Time{}, map[string]directionwake.State{}
				h.names, h.spaces = map[string]string{}, map[string]string{}
			}
			for _, lead := range leads {
				closed, closedOK := rng.IntN(5) == 0, rng.IntN(8) != 0
				last := now.Add(-time.Duration(rng.IntN(10)) * time.Hour)
				var wake directionwake.State
				if rng.IntN(4) == 0 {
					wake = wakeWithSomething(now)
				}
				for _, h := range []*gateHost{got, want} {
					h.closed[lead], h.closedOK[lead], h.lastTurns[lead], h.wakes[lead] = closed, closedOK, last, wake
					h.names[lead], h.spaces[lead] = "name "+lead, "space-"+lead
				}
			}
			lastOK, wakeOK := rng.IntN(10) != 0, rng.IntN(10) != 0
			got.lastTurnOK, want.lastTurnOK, got.wakeOK, want.wakeOK = lastOK, lastOK, wakeOK, wakeOK
			cfg := baseCfg(ptrInt(1 + rng.IntN(5)))
			Run(ctx, now, cfg, got)
			oracleRun(ctx, now, cfg, want)
			if !slices.Equal(got.raises, want.raises) {
				t.Fatalf("seed %d sweep %d: raises\n got %+v\nwant %+v", seed, sweep, got.raises, want.raises)
			}
			gb, wb := readBook(t, got), readBook(t, want)
			if fmt.Sprint(gb) != fmt.Sprint(wb) && !onlyPruneLag(gb, wb, now) {
				t.Fatalf("seed %d sweep %d: book\n got %v\nwant %v", seed, sweep, gb, wb)
			}
		}
	}
}

// onlyPruneLag: the reordered sweep saves a prune only with a sweep that reads the book, so its stored book may still
// hold keys past bookKeep the previous order already dropped. Every such key is pruned before it is consulted.
func onlyPruneLag(got, want book, now time.Time) bool {
	for k, at := range got {
		if w, ok := want[k]; ok {
			if !w.Equal(at) {
				return false
			}
			continue
		}
		if now.Sub(at) <= bookKeep {
			return false
		}
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			return false
		}
	}
	return true
}

func readBook(t *testing.T, h *gateHost) book {
	t.Helper()
	var b book
	if _, err := h.store.MemStore.Setting(context.Background(), BookKey, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// Sweeps over separate hosts run concurrently without sharing state (run with -race).
func TestRunConcurrentSweepsShareNothing(t *testing.T) {
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	hosts := make([]*gateHost, 8)
	for i := range hosts {
		hosts[i] = newGateHost(t)
		hosts[i].lastTurn = now.Add(-4 * time.Hour)
	}
	for _, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				Run(context.Background(), now.Add(time.Duration(j)*time.Minute), baseCfg(ptrInt(3)), h)
			}
		}()
	}
	wg.Wait()
	for i, h := range hosts {
		if len(h.raises) != 1 {
			t.Fatalf("host %d: %d raises, want one per stretch", i, len(h.raises))
		}
	}
}

// wakeWithSomething is a wake state with one active task: the direction will be woken, so it is not idle.
func wakeWithSomething(time.Time) directionwake.State { return directionwake.State{}.WithActive(1) }
