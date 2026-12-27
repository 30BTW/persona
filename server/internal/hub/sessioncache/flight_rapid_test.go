package sessioncache

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/timelinewire"
	"pgregory.net/rapid"
)

type flightOutcome int

const (
	flightOutcomePage flightOutcome = iota
	flightOutcomeErr
	flightOutcomeGoexit
)

type flightModelCoverage struct {
	started                     int
	joined                      int
	isolatedByRev               int
	isolatedByFence             int
	isolatedByBypass            int
	partialCancel               int
	allCancel                   int
	completedOK                 int
	completedErr                int
	abortedGoexit               int
	reenteredAfterDone          int
	reenteredAfterGoexit        int
	reenteredAfterAllCancel     int
	staleLeaderFinishedOverLive int
	precanceledNoStart          int
	pageIsolationChecked        int
}

type flightModelWaiter struct {
	ctx    context.Context
	cancel context.CancelFunc
	resCh  <-chan answer
}

type flightModelEntry struct {
	id         int
	fk         flightKey
	flight     *flight
	started    chan struct{}
	ctxCh      chan context.Context
	cmd        chan flightOutcome
	readExited chan struct{}
	readCtx    context.Context
	page       Page
	errVal     error
	waiters    []*flightModelWaiter
	cmdSent    bool
}

type readFlightModel struct {
	c             Cache
	keys          []Key
	sessions      []Session
	queries       []Query
	active        map[flightKey]*flightModelEntry
	abandoned     []*flightModelEntry
	vacated       map[vacatedKey]string
	nextID        int
	bypassOps     int
	spuriousReads atomic.Int64
	cov           *flightModelCoverage
	maxActive     int
	maxWaiters    int
	maxAbandoned  int
	waitTimeout   time.Duration
}

type vacatedKey struct {
	key     Key
	session Session
	query   Query
}

func newReadFlightModel(cov *flightModelCoverage) *readFlightModel {
	return &readFlightModel{
		keys: []Key{
			keyOf("m1", "s1"),
		},
		sessions: []Session{
			{listed: true, rev: 1},
			{listed: true, rev: 2},
		},
		queries: []Query{
			{limit: 10},
			{after: true, afterSeq: 1},
		},
		active:       map[flightKey]*flightModelEntry{},
		vacated:      map[vacatedKey]string{},
		cov:          cov,
		maxActive:    6,
		maxWaiters:   4,
		maxAbandoned: 4,
		waitTimeout:  2 * time.Second,
	}
}

func makeFlightPage(id int) Page {
	from := id * 10
	to := id*10 + 1
	floor := id * 10
	committed := id*10 + 1
	return Page{
		items:           []proto.Item{assistantItem(to, fmt.Sprintf("flight-%d", id))},
		tailBranches:    []proto.BranchSummary{{BranchID: proto.BranchID(fmt.Sprintf("br-%d", id)), Preview: fmt.Sprintf("preview-%d", id)}},
		committedToSeq:  &committed,
		timelineEntries: []timelinewire.TimelineEntryMeta{{ID: timelinewire.TimelineEntryID(fmt.Sprintf("tl-%d", id))}},
		span: Span{
			history:       "h-flight",
			fromSeq:       &from,
			toSeq:         &to,
			clearFloorSeq: &floor,
		},
	}
}

type flightFataler interface {
	Helper()
	Fatalf(string, ...any)
}

func verifyFlightPage(tb flightFataler, id int, p Page, label string) {
	tb.Helper()
	wantText := fmt.Sprintf("flight-%d", id)
	if len(p.Items()) != 1 || p.Items()[0].Text != wantText {
		tb.Fatalf("%s: items=%+v, want single item %q", label, p.Items(), wantText)
	}
	wantPreview := fmt.Sprintf("preview-%d", id)
	if len(p.tailBranches) != 1 || p.tailBranches[0].Preview != wantPreview {
		tb.Fatalf("%s: tailBranches=%+v, want preview %q", label, p.tailBranches, wantPreview)
	}
	wantTL := timelinewire.TimelineEntryID(fmt.Sprintf("tl-%d", id))
	if len(p.timelineEntries) != 1 || p.timelineEntries[0].ID != wantTL {
		tb.Fatalf("%s: timelineEntries=%+v, want id %q", label, p.timelineEntries, wantTL)
	}
	wantFrom := id * 10
	wantTo := id*10 + 1
	if p.FromSeq() == nil || *p.FromSeq() != wantFrom ||
		p.ToSeq() == nil || *p.ToSeq() != wantTo ||
		p.ClearFloorSeq() == nil || *p.ClearFloorSeq() != wantFrom ||
		p.committedToSeq == nil || *p.committedToSeq != wantTo {
		tb.Fatalf("%s: span/committed mismatch: from=%v to=%v clear=%v committed=%v",
			label, p.FromSeq(), p.ToSeq(), p.ClearFloorSeq(), p.committedToSeq)
	}
}

func mutateFlightPage(p Page) {
	p.items[0].Text = "mutated"
	p.tailBranches[0].Preview = "mutated"
	p.timelineEntries[0].ID = "mutated"
	*p.span.fromSeq = -1
	*p.span.toSeq = -1
	*p.span.clearFloorSeq = -1
	*p.committedToSeq = -1
}

func compareFlightKeys(a, b flightKey) int {
	if c := cmp.Compare(a.ticket.key.machineID, b.ticket.key.machineID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ticket.key.sessionID, b.ticket.key.sessionID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ticket.epoch, b.ticket.epoch); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ticket.machineGen, b.ticket.machineGen); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ticket.global, b.ticket.global); c != 0 {
		return c
	}
	if c := cmp.Compare(a.session.rev, b.session.rev); c != 0 {
		return c
	}
	if a.session.listed != b.session.listed {
		if !a.session.listed {
			return -1
		}
		return 1
	}
	if a.query.after != b.query.after {
		if !a.query.after {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(a.query.afterSeq, b.query.afterSeq); c != 0 {
		return c
	}
	return cmp.Compare(a.query.limit, b.query.limit)
}

func (m *readFlightModel) sortedActiveKeys() []flightKey {
	keys := make([]flightKey, 0, len(m.active))
	for k := range m.active {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareFlightKeys)
	return keys
}

func (m *readFlightModel) sortedVacatedKeys() []vacatedKey {
	keys := make([]vacatedKey, 0, len(m.vacated))
	for k := range m.vacated {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b vacatedKey) int {
		if c := cmp.Compare(a.key.machineID, b.key.machineID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.key.sessionID, b.key.sessionID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.session.rev, b.session.rev); c != 0 {
			return c
		}
		if a.query.after != b.query.after {
			if !a.query.after {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.query.limit, b.query.limit)
	})
	return keys
}

func (m *readFlightModel) findUnexpectedWaiterDrift(allowedNew *flightKey) string {
	m.c.reads.mu.Lock()
	defer m.c.reads.mu.Unlock()
	for fk, mf := range m.active {
		if mf.flight.waiters != len(mf.waiters) {
			return fmt.Sprintf("active flight %+v waiters=%d, want %d", fk, mf.flight.waiters, len(mf.waiters))
		}
	}
	for fk, f := range m.c.reads.m {
		if _, ok := m.active[fk]; ok {
			continue
		}
		if allowedNew != nil && fk == *allowedNew {
			continue
		}
		return fmt.Sprintf("unexpected flight entry %+v with waiters=%d", fk, f.waiters)
	}
	return ""
}

func (m *readFlightModel) waitForDone(rt *rapid.T, ch <-chan struct{}, desc string) {
	rt.Helper()
	timer := time.NewTimer(m.waitTimeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		rt.Fatalf("timed out waiting for %s", desc)
	}
}

func (m *readFlightModel) waitForAnswer(rt *rapid.T, ch <-chan answer, desc string) answer {
	rt.Helper()
	timer := time.NewTimer(m.waitTimeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res
	case <-timer.C:
		rt.Fatalf("timed out waiting for %s", desc)
		return answer{}
	}
}

// Check runs after every state-machine step to assert active-map, waiter-count,
// channel-lifecycle, and leader-context invariants.
func (m *readFlightModel) Check(rt *rapid.T) {
	rt.Helper()
	if n := m.spuriousReads.Load(); n != 0 {
		rt.Fatalf("coalesced co-waiter invoked remote read %d times", n)
	}

	m.c.reads.mu.Lock()
	defer m.c.reads.mu.Unlock()

	if len(m.c.reads.m) != len(m.active) {
		rt.Fatalf("active map len=%d, model active=%d", len(m.c.reads.m), len(m.active))
	}
	for fk, mf := range m.active {
		got := m.c.reads.m[fk]
		if got != mf.flight {
			rt.Fatalf("active slot mismatch for %+v: got %p, want %p", fk, got, mf.flight)
		}
		if got.waiters != len(mf.waiters) || got.waiters <= 0 {
			rt.Fatalf("active flight %+v waiters=%d, model=%d", fk, got.waiters, len(mf.waiters))
		}
		if got.completed {
			rt.Fatalf("active flight %+v marked completed while still running", fk)
		}
		select {
		case <-got.done:
			rt.Fatalf("active flight %+v done channel closed prematurely", fk)
		default:
		}
		if mf.readCtx.Err() != nil {
			rt.Fatalf("active flight %+v readCtx ended while %d waiter(s) remain: %v", fk, len(mf.waiters), mf.readCtx.Err())
		}
	}

	for _, mf := range m.abandoned {
		if m.c.reads.m[mf.fk] == mf.flight {
			rt.Fatalf("abandoned flight %+v still occupies active slot", mf.fk)
		}
		if mf.flight.waiters != 0 {
			rt.Fatalf("abandoned flight %+v waiters=%d, want 0", mf.fk, mf.flight.waiters)
		}
		if !errors.Is(mf.readCtx.Err(), context.Canceled) {
			rt.Fatalf("abandoned flight %+v readCtx err=%v, want context.Canceled", mf.fk, mf.readCtx.Err())
		}
		select {
		case <-mf.flight.done:
			rt.Fatalf("abandoned flight %+v done channel closed before leader returned", mf.fk)
		default:
		}
	}
}

func (m *readFlightModel) cleanup() {
	for _, mf := range m.active {
		for _, w := range mf.waiters {
			w.cancel()
		}
		if !mf.cmdSent {
			mf.cmdSent = true
			select {
			case mf.cmd <- flightOutcomeErr:
			default:
			}
		}
	}
	for _, mf := range m.abandoned {
		if !mf.cmdSent {
			mf.cmdSent = true
			select {
			case mf.cmd <- flightOutcomeErr:
			default:
			}
		}
	}
	drain := func(mf *flightModelEntry) {
		timer := time.NewTimer(500 * time.Millisecond)
		defer timer.Stop()
		for _, w := range mf.waiters {
			select {
			case <-w.resCh:
			case <-timer.C:
				return
			}
		}
		if mf.flight != nil {
			select {
			case <-mf.flight.done:
			case <-timer.C:
			}
		}
	}
	for _, mf := range m.active {
		drain(mf)
	}
	for _, mf := range m.abandoned {
		drain(mf)
	}
}

func (m *readFlightModel) joinFlight(rt *rapid.T, mf *flightModelEntry) {
	rt.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	resCh := make(chan answer, 1)
	go func() {
		p, err := m.c.Read(ctx, mf.fk.ticket.key, mf.fk.session, mf.fk.query, func(_ context.Context) (Page, error) {
			m.spuriousReads.Add(1)
			return Page{}, errors.New("spurious read on coalesced waiter")
		})
		resCh <- answer{p, err}
	}()

	wantWaiters := len(mf.waiters) + 1
	deadline := time.Now().Add(m.waitTimeout)
	for {
		if m.spuriousReads.Load() > 0 {
			cancel()
			rt.Fatalf("co-waiter for %+v started a duplicate remote read instead of coalescing", mf.fk)
		}
		m.c.reads.mu.Lock()
		gotWaiters := mf.flight.waiters
		slotOK := m.c.reads.m[mf.fk] == mf.flight
		m.c.reads.mu.Unlock()
		if slotOK && gotWaiters == wantWaiters {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			rt.Fatalf("timed out waiting for co-waiter to join %+v (waiters=%d, want %d)", mf.fk, gotWaiters, wantWaiters)
		}
		runtime.Gosched()
	}
	mf.waiters = append(mf.waiters, &flightModelWaiter{ctx: ctx, cancel: cancel, resCh: resCh})
	m.cov.joined++
}

func (m *readFlightModel) startNewFlight(rt *rapid.T, key Key, session Session, query Query) {
	rt.Helper()
	ticket := m.c.BeginRead(key)
	fk := flightKey{ticket: ticket, session: session, query: query}

	m.nextID++
	id := m.nextID
	mf := &flightModelEntry{
		id:         id,
		fk:         fk,
		started:    make(chan struct{}),
		ctxCh:      make(chan context.Context, 1),
		cmd:        make(chan flightOutcome, 1),
		readExited: make(chan struct{}),
		page:       makeFlightPage(id),
		errVal:     &rpc.Error{Code: "not_found", Message: fmt.Sprintf("remote read failed #%d", id)},
	}

	ctx, cancel := context.WithCancel(context.Background())
	resCh := make(chan answer, 1)
	go func() {
		p, err := m.c.Read(ctx, key, session, query, func(readCtx context.Context) (Page, error) {
			defer close(mf.readExited)
			mf.ctxCh <- readCtx
			close(mf.started)
			outcome := <-mf.cmd
			switch outcome {
			case flightOutcomeGoexit:
				runtime.Goexit()
				return Page{}, nil
			case flightOutcomeErr:
				return Page{}, mf.errVal
			default:
				return mf.page, nil
			}
		})
		resCh <- answer{p, err}
	}()

	deadline := time.Now().Add(m.waitTimeout)
	for {
		select {
		case <-mf.started:
			mf.readCtx = <-mf.ctxCh
			m.c.reads.mu.Lock()
			got := m.c.reads.m[fk]
			waiters := 0
			if got != nil {
				waiters = got.waiters
			}
			m.c.reads.mu.Unlock()
			if got == nil {
				cancel()
				rt.Fatalf("started leader for %+v missing from active read map", fk)
			}
			if waiters != 1 {
				cancel()
				rt.Fatalf("started leader for %+v waiters=%d, want 1", fk, waiters)
			}
			mf.flight = got
			mf.waiters = []*flightModelWaiter{{ctx: ctx, cancel: cancel, resCh: resCh}}

			// Record concurrency isolation & re-entry coverage.
			for otherFK := range m.active {
				if otherFK.ticket.key == key && otherFK.query == query {
					if otherFK.ticket == ticket && otherFK.session != session {
						m.cov.isolatedByRev++
					}
					if otherFK.ticket != ticket && otherFK.session == session {
						m.cov.isolatedByFence++
					}
				}
			}
			vk := vacatedKey{key: key, session: session, query: query}
			if reason, ok := m.vacated[vk]; ok {
				switch reason {
				case "done":
					m.cov.reenteredAfterDone++
				case "goexit":
					m.cov.reenteredAfterGoexit++
				case "all-cancel":
					m.cov.reenteredAfterAllCancel++
				}
				delete(m.vacated, vk)
			}

			m.active[fk] = mf
			m.cov.started++
			return
		case res := <-resCh:
			cancel()
			rt.Fatalf("new flight for %+v returned early without running leader: %+v", fk, res)
		default:
			if drift := m.findUnexpectedWaiterDrift(&fk); drift != "" {
				cancel()
				rt.Fatalf("new flight for %+v wrongly coalesced: %s", fk, drift)
			}
			if time.Now().After(deadline) {
				cancel()
				rt.Fatalf("timed out waiting for new leader %+v to start", fk)
			}
			runtime.Gosched()
		}
	}
}

// StartOrJoin launches a new flight or joins an existing matching flight.
func (m *readFlightModel) StartOrJoin(rt *rapid.T) {
	var key Key
	var session Session
	var query Query

	var reenterAbandoned []*flightModelEntry
	for _, ab := range m.abandoned {
		if m.active[ab.fk] == nil && m.c.BeginRead(ab.fk.ticket.key) == ab.fk.ticket {
			reenterAbandoned = append(reenterAbandoned, ab)
		}
	}
	var fencedActive []flightKey
	for _, afk := range m.sortedActiveKeys() {
		curTicket := m.c.BeginRead(afk.ticket.key)
		if curTicket != afk.ticket {
			curFK := flightKey{ticket: curTicket, session: afk.session, query: afk.query}
			if m.active[curFK] == nil {
				fencedActive = append(fencedActive, afk)
			}
		}
	}
	var siblingRev []vacatedKey
	for _, afk := range m.sortedActiveKeys() {
		if m.c.BeginRead(afk.ticket.key) != afk.ticket {
			continue
		}
		otherRev := Session{listed: true, rev: 2}
		if afk.session.rev == 2 {
			otherRev.rev = 1
		}
		otherFK := flightKey{ticket: afk.ticket, session: otherRev, query: afk.query}
		if m.active[otherFK] == nil {
			siblingRev = append(siblingRev, vacatedKey{key: afk.ticket.key, session: otherRev, query: afk.query})
		}
	}
	vacatedKeys := m.sortedVacatedKeys()
	var vacatedGoexit, vacatedDone []vacatedKey
	for _, vk := range vacatedKeys {
		fk := flightKey{ticket: m.c.BeginRead(vk.key), session: vk.session, query: vk.query}
		if m.active[fk] != nil {
			continue
		}
		switch m.vacated[vk] {
		case "goexit":
			vacatedGoexit = append(vacatedGoexit, vk)
		case "done":
			vacatedDone = append(vacatedDone, vk)
		}
	}
	var joinableActive []*flightModelEntry
	for _, afk := range m.sortedActiveKeys() {
		mf := m.active[afk]
		if len(mf.waiters) < m.maxWaiters && m.c.BeginRead(afk.ticket.key) == afk.ticket {
			joinableActive = append(joinableActive, mf)
		}
	}

	var freeTriples []vacatedKey
	if len(m.active) < m.maxActive {
		for _, k := range m.keys {
			tk := m.c.BeginRead(k)
			for _, s := range m.sessions {
				for _, q := range m.queries {
					candFK := flightKey{ticket: tk, session: s, query: q}
					if mf, exists := m.active[candFK]; !exists || len(mf.waiters) < m.maxWaiters {
						freeTriples = append(freeTriples, vacatedKey{key: k, session: s, query: q})
					}
				}
			}
		}
	}

	modes := make([]string, 0, 12)
	if len(reenterAbandoned) > 0 && len(m.active) < m.maxActive {
		modes = append(modes, "reenter-abandoned", "reenter-abandoned", "reenter-abandoned")
	}
	if len(fencedActive) > 0 && len(m.active) < m.maxActive {
		modes = append(modes, "fenced-active", "fenced-active")
	}
	if len(vacatedGoexit) > 0 && len(m.active) < m.maxActive {
		modes = append(modes, "vacated-goexit", "vacated-goexit")
	}
	if len(vacatedDone) > 0 && len(m.active) < m.maxActive {
		modes = append(modes, "vacated-done")
	}
	if len(siblingRev) > 0 && len(m.active) < m.maxActive {
		modes = append(modes, "sibling-rev", "sibling-rev")
	}
	if len(joinableActive) > 0 {
		modes = append(modes, "join-active", "join-active")
	}
	if len(freeTriples) > 0 {
		modes = append(modes, "random")
	}
	if len(modes) == 0 {
		rt.Skip("active flight and waiter caps reached")
	}

	switch rapid.SampledFrom(modes).Draw(rt, "start-mode") {
	case "reenter-abandoned":
		ab := reenterAbandoned[rapid.IntRange(0, len(reenterAbandoned)-1).Draw(rt, "abandoned-reenter-idx")]
		key, session, query = ab.fk.ticket.key, ab.fk.session, ab.fk.query
	case "fenced-active":
		afk := fencedActive[rapid.IntRange(0, len(fencedActive)-1).Draw(rt, "fenced-idx")]
		key, session, query = afk.ticket.key, afk.session, afk.query
	case "vacated-goexit":
		vk := vacatedGoexit[rapid.IntRange(0, len(vacatedGoexit)-1).Draw(rt, "vacated-goexit-idx")]
		key, session, query = vk.key, vk.session, vk.query
	case "vacated-done":
		vk := vacatedDone[rapid.IntRange(0, len(vacatedDone)-1).Draw(rt, "vacated-done-idx")]
		key, session, query = vk.key, vk.session, vk.query
	case "sibling-rev":
		vk := siblingRev[rapid.IntRange(0, len(siblingRev)-1).Draw(rt, "sibling-rev-idx")]
		key, session, query = vk.key, vk.session, vk.query
	case "join-active":
		mf := joinableActive[rapid.IntRange(0, len(joinableActive)-1).Draw(rt, "start-join-idx")]
		m.joinFlight(rt, mf)
		return
	default:
		vk := freeTriples[rapid.IntRange(0, len(freeTriples)-1).Draw(rt, "triple-idx")]
		key, session, query = vk.key, vk.session, vk.query
	}

	fk := flightKey{ticket: m.c.BeginRead(key), session: session, query: query}
	if mf, exists := m.active[fk]; exists {
		if len(mf.waiters) >= m.maxWaiters {
			rt.Skip("flight waiter cap reached")
		}
		m.joinFlight(rt, mf)
		return
	}
	if len(m.active) >= m.maxActive {
		rt.Skip("active flight cap reached")
	}
	m.startNewFlight(rt, key, session, query)
}

// JoinActive attaches an additional concurrent waiter to an already-active flight.
func (m *readFlightModel) JoinActive(rt *rapid.T) {
	keys := m.sortedActiveKeys()
	var candidates []*flightModelEntry
	for _, fk := range keys {
		mf := m.active[fk]
		if len(mf.waiters) < m.maxWaiters && m.c.BeginRead(fk.ticket.key) == fk.ticket {
			candidates = append(candidates, mf)
		}
	}
	if len(candidates) == 0 {
		rt.Skip("no joinable active flight")
	}
	mf := candidates[rapid.IntRange(0, len(candidates)-1).Draw(rt, "join-idx")]
	m.joinFlight(rt, mf)
}

// CancelWaiter cancels one waiter on an active flight, exercising both partial
// cancellation (leader stays alive) and full cancellation (leader canceled and slot freed).
func (m *readFlightModel) CancelWaiter(rt *rapid.T) {
	keys := m.sortedActiveKeys()
	var cancelable []flightKey
	for _, k := range keys {
		if len(m.active[k].waiters) > 1 || len(m.abandoned) < m.maxAbandoned {
			cancelable = append(cancelable, k)
		}
	}
	if len(cancelable) == 0 {
		rt.Skip("no cancelable active flight")
	}
	fk := cancelable[rapid.IntRange(0, len(cancelable)-1).Draw(rt, "cancel-flight-idx")]
	mf := m.active[fk]

	wIdx := rapid.IntRange(0, len(mf.waiters)-1).Draw(rt, "cancel-waiter-idx")
	w := mf.waiters[wIdx]
	mf.waiters = slices.Delete(mf.waiters, wIdx, wIdx+1)

	w.cancel()
	res := m.waitForAnswer(rt, w.resCh, "canceled waiter result")
	if !errors.Is(res.err, context.Canceled) {
		rt.Fatalf("canceled waiter got err=%v, want context.Canceled", res.err)
	}

	if len(mf.waiters) > 0 {
		m.cov.partialCancel++
		if mf.readCtx.Err() != nil {
			rt.Fatalf("partial cancel aborted shared leader while %d waiter(s) remained: %v", len(mf.waiters), mf.readCtx.Err())
		}
		return
	}

	// All waiters have canceled: slot must be removed and leader context canceled immediately.
	m.cov.allCancel++
	if !errors.Is(mf.readCtx.Err(), context.Canceled) {
		rt.Fatalf("all-waiter cancel left leader readCtx err=%v, want context.Canceled", mf.readCtx.Err())
	}
	m.c.reads.mu.Lock()
	stillInMap := m.c.reads.m[fk] == mf.flight
	waiters := mf.flight.waiters
	m.c.reads.mu.Unlock()
	if stillInMap {
		rt.Fatalf("all-waiter cancel left flight %+v in active map", fk)
	}
	if waiters != 0 {
		rt.Fatalf("all-waiter cancel left waiters=%d, want 0", waiters)
	}

	delete(m.active, fk)
	m.vacated[vacatedKey{key: fk.ticket.key, session: fk.session, query: fk.query}] = "all-cancel"
	m.abandoned = append(m.abandoned, mf)
}

// FinishActive terminates an active leader with a page, an error, or runtime.Goexit().
func (m *readFlightModel) FinishActive(rt *rapid.T) {
	keys := m.sortedActiveKeys()
	if len(keys) == 0 {
		rt.Skip("no active flight to finish")
	}
	var multiWaiter []flightKey
	for _, k := range keys {
		if len(m.active[k].waiters) >= 2 {
			multiWaiter = append(multiWaiter, k)
		}
	}
	var fk flightKey
	if len(multiWaiter) > 0 && rapid.IntRange(0, 3).Draw(rt, "prefer-multi-waiter") != 0 {
		fk = multiWaiter[rapid.IntRange(0, len(multiWaiter)-1).Draw(rt, "finish-multi-idx")]
	} else {
		fk = keys[rapid.IntRange(0, len(keys)-1).Draw(rt, "finish-flight-idx")]
	}
	mf := m.active[fk]
	outcome := rapid.SampledFrom([]flightOutcome{
		flightOutcomePage,
		flightOutcomeErr,
		flightOutcomeGoexit,
	}).Draw(rt, "outcome")

	delete(m.active, fk)
	mf.cmdSent = true
	mf.cmd <- outcome

	m.waitForDone(rt, mf.readExited, "leader read callback exit")
	m.waitForDone(rt, mf.flight.done, "flight done channel close")

	if !errors.Is(mf.readCtx.Err(), context.Canceled) {
		rt.Fatalf("finished flight readCtx err=%v, want context.Canceled", mf.readCtx.Err())
	}
	m.c.reads.mu.Lock()
	stillInMap := m.c.reads.m[fk] == mf.flight
	m.c.reads.mu.Unlock()
	if stillInMap {
		rt.Fatalf("finished flight %+v leaked in active map", fk)
	}

	wantCompleted := outcome != flightOutcomeGoexit
	if mf.flight.completed != wantCompleted {
		rt.Fatalf("finished flight completed=%v, want %v (outcome=%d)", mf.flight.completed, wantCompleted, outcome)
	}

	results := make([]answer, len(mf.waiters))
	for i, w := range mf.waiters {
		results[i] = m.waitForAnswer(rt, w.resCh, fmt.Sprintf("waiter %d result", i))
	}

	vk := vacatedKey{key: fk.ticket.key, session: fk.session, query: fk.query}
	switch outcome {
	case flightOutcomeGoexit:
		m.cov.abortedGoexit++
		m.vacated[vk] = "goexit"
		for i, res := range results {
			if !errors.Is(res.err, context.Canceled) {
				rt.Fatalf("goexit waiter %d got err=%v, want context.Canceled", i, res.err)
			}
			if len(res.page.Items()) != 0 {
				rt.Fatalf("goexit waiter %d received non-empty page: %+v", i, res.page.Items())
			}
		}

	case flightOutcomeErr:
		m.cov.completedErr++
		m.vacated[vk] = "done"
		for i, res := range results {
			if !errors.Is(res.err, mf.errVal) {
				rt.Fatalf("error waiter %d got err=%v, want %v", i, res.err, mf.errVal)
			}
		}

	case flightOutcomePage:
		m.cov.completedOK++
		m.vacated[vk] = "done"
		for i, res := range results {
			if res.err != nil {
				rt.Fatalf("page waiter %d got unexpected err: %v", i, res.err)
			}
			verifyFlightPage(rt, mf.id, res.page, fmt.Sprintf("waiter-%d", i))
		}
		if len(results) > 0 {
			mutateFlightPage(results[0].page)
			verifyFlightPage(rt, mf.id, mf.flight.page, "stored-flight-page-after-waiter0-mutation")
			for i := 1; i < len(results); i++ {
				verifyFlightPage(rt, mf.id, results[i].page, fmt.Sprintf("co-waiter-%d-after-waiter0-mutation", i))
			}
			if len(results) >= 2 {
				m.cov.pageIsolationChecked++
			}
		}
	}
}

// FinishAbandoned completes an all-canceled leader whose slot may already have
// been re-occupied by a newer flight on the same key.
func (m *readFlightModel) FinishAbandoned(rt *rapid.T) {
	if len(m.abandoned) == 0 {
		rt.Skip("no abandoned flight")
	}
	var overlapping []int
	for i, ab := range m.abandoned {
		if m.active[ab.fk] != nil {
			overlapping = append(overlapping, i)
		}
	}
	var idx int
	if len(overlapping) > 0 && rapid.IntRange(0, 7).Draw(rt, "prefer-overlapping") != 0 {
		idx = overlapping[rapid.IntRange(0, len(overlapping)-1).Draw(rt, "overlap-idx")]
	} else {
		idx = rapid.IntRange(0, len(m.abandoned)-1).Draw(rt, "abandoned-idx")
	}
	mf := m.abandoned[idx]
	m.abandoned = slices.Delete(m.abandoned, idx, idx+1)

	replacement := m.active[mf.fk]
	outcome := rapid.SampledFrom([]flightOutcome{
		flightOutcomePage,
		flightOutcomeErr,
		flightOutcomeGoexit,
	}).Draw(rt, "abandoned-outcome")

	mf.cmdSent = true
	mf.cmd <- outcome

	m.waitForDone(rt, mf.readExited, "abandoned leader callback exit")
	m.waitForDone(rt, mf.flight.done, "abandoned flight done close")

	wantCompleted := outcome != flightOutcomeGoexit
	if mf.flight.completed != wantCompleted {
		rt.Fatalf("abandoned flight completed=%v, want %v", mf.flight.completed, wantCompleted)
	}
	if replacement != nil {
		m.c.reads.mu.Lock()
		got := m.c.reads.m[mf.fk]
		m.c.reads.mu.Unlock()
		if got != replacement.flight {
			rt.Fatalf("stale leader cleanup clobbered live replacement flight %+v: got %p, want %p",
				mf.fk, got, replacement.flight)
		}
		m.cov.staleLeaderFinishedOverLive++
	}
}

// InvalidateFence bumps a key or machine fence while flights are in-flight.
func (m *readFlightModel) InvalidateFence(rt *rapid.T) {
	keys := m.sortedActiveKeys()
	if len(keys) == 0 {
		rt.Skip("no active flight to fence")
	}
	fk := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, "inv-flight-idx")]
	key := fk.ticket.key
	if rapid.Bool().Draw(rt, "whole-machine") {
		m.c.InvalidateMachine(key.machineID)
	} else {
		m.c.Invalidate(key.machineID, key.sessionID)
	}
}

// BypassOrPrecanceled verifies non-coalesced reads (assistant, deleted, strict)
// and pre-canceled contexts never disturb active flights or enter the flight map.
func (m *readFlightModel) BypassOrPrecanceled(rt *rapid.T) {
	if m.nextID == 0 || m.bypassOps >= 3 {
		rt.Skip("bypass budget reached for this trace")
	}
	m.bypassOps++
	key := rapid.SampledFrom(m.keys).Draw(rt, "bypass-key")
	if rapid.Bool().Draw(rt, "precanceled") {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var called atomic.Int32
		_, err := m.c.Read(ctx, key, m.sessions[0], m.queries[0], func(_ context.Context) (Page, error) {
			called.Add(1)
			return Page{}, nil
		})
		if !errors.Is(err, context.Canceled) {
			rt.Fatalf("precanceled Read err=%v, want context.Canceled", err)
		}
		if called.Load() != 0 {
			rt.Fatalf("precanceled Read invoked callback %d times", called.Load())
		}
		m.cov.precanceledNoStart++
		return
	}

	session := Session{listed: true, rev: 1}
	query := Query{limit: 10}
	switch rapid.IntRange(0, 2).Draw(rt, "bypass-kind") {
	case 0:
		session.assistant = true
	case 1:
		session.deleted = true
	default:
		query = Query{strict: true}
	}

	release := make(chan struct{})
	var entered atomic.Int32
	run := func() <-chan answer {
		ch := make(chan answer, 1)
		go func() {
			p, err := m.c.Read(context.Background(), key, session, query, func(_ context.Context) (Page, error) {
				entered.Add(1)
				<-release
				return latestPage("h-flight", false, assistantItem(1, "bypass")), nil
			})
			ch <- answer{p, err}
		}()
		return ch
	}

	a1 := run()
	a2 := run()
	deadline := time.Now().Add(m.waitTimeout)
	for entered.Load() < 2 {
		if drift := m.findUnexpectedWaiterDrift(nil); drift != "" {
			close(release)
			rt.Fatalf("bypassing read entered singleflight map: %s", drift)
		}
		if time.Now().After(deadline) {
			close(release)
			rt.Fatalf("bypassing reads did not run independently (entered=%d, want 2)", entered.Load())
		}
		runtime.Gosched()
	}
	close(release)
	res1 := m.waitForAnswer(rt, a1, "bypass reader 1")
	res2 := m.waitForAnswer(rt, a2, "bypass reader 2")
	if res1.err != nil || res2.err != nil {
		rt.Fatalf("bypass reads returned unexpected errors: %v, %v", res1.err, res2.err)
	}
	m.cov.isolatedByBypass++
}

func (m *readFlightModel) hasJoinableActive() bool {
	for fk, mf := range m.active {
		if len(mf.waiters) < m.maxWaiters && m.c.BeginRead(fk.ticket.key) == fk.ticket {
			return true
		}
	}
	return false
}

func (m *readFlightModel) canCancelAny() bool {
	for _, mf := range m.active {
		if len(mf.waiters) > 1 || len(m.abandoned) < m.maxAbandoned {
			return true
		}
	}
	return false
}

func (m *readFlightModel) hasReenterableAbandoned() bool {
	for _, ab := range m.abandoned {
		if m.active[ab.fk] == nil && m.c.BeginRead(ab.fk.ticket.key) == ab.fk.ticket {
			return true
		}
	}
	return false
}

func (m *readFlightModel) hasOverlappingAbandoned() bool {
	for _, ab := range m.abandoned {
		if m.active[ab.fk] != nil {
			return true
		}
	}
	return false
}

func (m *readFlightModel) hasFencedActive() bool {
	for fk := range m.active {
		curTicket := m.c.BeginRead(fk.ticket.key)
		if curTicket != fk.ticket {
			curFK := flightKey{ticket: curTicket, session: fk.session, query: fk.query}
			if m.active[curFK] == nil {
				return true
			}
		}
	}
	return false
}

func (m *readFlightModel) hasFreeCurrentTriple() bool {
	for _, k := range m.keys {
		tk := m.c.BeginRead(k)
		for _, s := range m.sessions {
			for _, q := range m.queries {
				candFK := flightKey{ticket: tk, session: s, query: q}
				if mf, exists := m.active[candFK]; !exists || len(mf.waiters) < m.maxWaiters {
					return true
				}
			}
		}
	}
	return false
}

func (m *readFlightModel) step(rt *rapid.T) {
	actions := make([]string, 0, 16)
	if m.hasJoinableActive() || (len(m.active) < m.maxActive && m.hasFreeCurrentTriple()) {
		actions = append(actions, "start-or-join", "start-or-join", "start-or-join")
		if m.hasReenterableAbandoned() || m.hasFencedActive() {
			actions = append(actions, "start-or-join")
		}
	}
	if m.hasJoinableActive() {
		actions = append(actions, "join-active", "join-active")
	}
	if len(m.active) > 0 && m.canCancelAny() {
		actions = append(actions, "cancel-waiter", "cancel-waiter")
	}
	if len(m.active) > 0 {
		actions = append(actions, "finish-active", "finish-active")
	}
	if len(m.abandoned) > 0 {
		if m.hasOverlappingAbandoned() {
			actions = append(actions, "finish-abandoned", "finish-abandoned", "finish-abandoned")
		} else {
			actions = append(actions, "finish-abandoned")
		}
	}
	if len(m.active) > 0 {
		actions = append(actions, "invalidate-fence")
	}
	if m.nextID > 0 && m.bypassOps < 3 {
		actions = append(actions, "bypass-or-precanceled")
	}
	switch rapid.SampledFrom(actions).Draw(rt, "action") {
	case "start-or-join":
		m.StartOrJoin(rt)
	case "join-active":
		m.JoinActive(rt)
	case "cancel-waiter":
		m.CancelWaiter(rt)
	case "finish-active":
		m.FinishActive(rt)
	case "finish-abandoned":
		m.FinishAbandoned(rt)
	case "invalidate-fence":
		m.InvalidateFence(rt)
	case "bypass-or-precanceled":
		m.BypassOrPrecanceled(rt)
	}
}

func TestRapidReadFlightStateMachine(t *testing.T) {
	var cov flightModelCoverage

	rapid.Check(t, func(rt *rapid.T) {
		sm := newReadFlightModel(&cov)
		defer sm.cleanup()
		sm.Check(rt)
		steps := rapid.IntRange(20, 36).Draw(rt, "steps")
		for range steps {
			sm.step(rt)
			sm.Check(rt)
		}
	})

	if cov.started == 0 || cov.joined == 0 {
		t.Fatalf("anti-vacuity: start/join not covered: started=%d joined=%d", cov.started, cov.joined)
	}
	if cov.partialCancel == 0 || cov.allCancel == 0 {
		t.Fatalf("anti-vacuity: waiter cancellation branches not covered: partial=%d all=%d",
			cov.partialCancel, cov.allCancel)
	}
	if cov.isolatedByRev == 0 || cov.isolatedByFence == 0 || cov.isolatedByBypass == 0 || cov.precanceledNoStart == 0 {
		t.Fatalf("anti-vacuity: isolation/precancel branches not covered: rev=%d fence=%d bypass=%d precancel=%d",
			cov.isolatedByRev, cov.isolatedByFence, cov.isolatedByBypass, cov.precanceledNoStart)
	}
	if cov.completedOK == 0 || cov.completedErr == 0 || cov.abortedGoexit == 0 {
		t.Fatalf("anti-vacuity: completion branches not covered: ok=%d err=%d goexit=%d",
			cov.completedOK, cov.completedErr, cov.abortedGoexit)
	}
	if cov.reenteredAfterDone == 0 || cov.reenteredAfterGoexit == 0 || cov.reenteredAfterAllCancel == 0 {
		t.Fatalf("anti-vacuity: re-entry branches not covered: done=%d goexit=%d allCancel=%d",
			cov.reenteredAfterDone, cov.reenteredAfterGoexit, cov.reenteredAfterAllCancel)
	}
	if cov.staleLeaderFinishedOverLive == 0 || cov.pageIsolationChecked == 0 {
		t.Fatalf("anti-vacuity: stale-leader/page-isolation not covered: stale=%d pageIso=%d",
			cov.staleLeaderFinishedOverLive, cov.pageIsolationChecked)
	}
	t.Logf("read-flight rapid coverage: started=%d joined=%d isoRev=%d isoFence=%d isoBypass=%d partialCancel=%d allCancel=%d ok=%d err=%d goexit=%d reDone=%d reGoexit=%d reAllCancel=%d staleOverLive=%d precancel=%d pageIso=%d",
		cov.started, cov.joined, cov.isolatedByRev, cov.isolatedByFence, cov.isolatedByBypass,
		cov.partialCancel, cov.allCancel, cov.completedOK, cov.completedErr, cov.abortedGoexit,
		cov.reenteredAfterDone, cov.reenteredAfterGoexit, cov.reenteredAfterAllCancel,
		cov.staleLeaderFinishedOverLive, cov.precanceledNoStart, cov.pageIsolationChecked)
}

// TestReadFlightRecordedCounterexamples pins minimized failing examples
// captured by running TestRapidReadFlightStateMachine against pre-fix and
// incomplete-guard variants of flight.go.
func TestReadFlightRecordedCounterexamples(t *testing.T) {
	t.Run("partial_cancel_then_goexit_and_reentry", func(t *testing.T) {
		// Minimized sequence: Start(w1) -> Join(w2) -> Cancel(w1) -> LeaderGoexit -> Reenter(w3).
		// Without deferred cleanup, w2 deadlocks and the slot leaks; without the completed flag,
		// w2 receives a false empty (Page{}, nil) instead of context.Canceled.
		var c Cache
		k := keyOf("m1", "s1")
		s := Session{listed: true, rev: 1}
		q := Query{limit: 10}

		entered := make(chan struct{})
		ctxCh := make(chan context.Context, 1)
		release := make(chan struct{})
		abortRead := func(ctx context.Context) (Page, error) {
			ctxCh <- ctx
			close(entered)
			<-release
			runtime.Goexit()
			return Page{}, nil
		}

		ctx1, cancel1 := context.WithCancel(context.Background())
		w1 := make(chan answer, 1)
		go func() {
			p, err := c.Read(ctx1, k, s, q, abortRead)
			w1 <- answer{p, err}
		}()
		<-entered
		readCtx := <-ctxCh

		w2 := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, s, q, func(_ context.Context) (Page, error) {
				return Page{}, errors.New("unexpected duplicate read")
			})
			w2 <- answer{p, err}
		}()
		waitFor(t, "co-waiter join", func() bool { return c.waitersOf(k, q) == 2 })

		// Partial cancel: waiter 1 leaves, leader must stay alive with waiter count 1.
		cancel1()
		if res1 := <-w1; !errors.Is(res1.err, context.Canceled) {
			t.Fatalf("canceled waiter 1 got %v, want context.Canceled", res1.err)
		}
		if readCtx.Err() != nil {
			t.Fatalf("leader readCtx ended on partial cancel: %v", readCtx.Err())
		}
		if got := c.waitersOf(k, q); got != 1 {
			t.Fatalf("waiters after partial cancel = %d, want 1", got)
		}

		// Abnormal leader termination: remaining waiter must unblock with context.Canceled,
		// readCtx must be canceled, and the slot must be released for immediate re-entry.
		close(release)
		res2 := <-w2
		if !errors.Is(res2.err, context.Canceled) {
			t.Fatalf("remaining waiter after Goexit got err=%v page=%+v, want context.Canceled", res2.err, res2.page)
		}
		if !errors.Is(readCtx.Err(), context.Canceled) {
			t.Fatalf("leader readCtx after Goexit err=%v, want context.Canceled", readCtx.Err())
		}
		if got := c.waitersOf(k, q); got != 0 {
			t.Fatalf("waiters after Goexit = %d, want 0", got)
		}

		got, err := c.Read(context.Background(), k, s, q, func(_ context.Context) (Page, error) {
			return makeFlightPage(7), nil
		})
		if err != nil {
			t.Fatalf("re-entry read after Goexit failed: %v", err)
		}
		verifyFlightPage(t, 7, got, "re-entry-after-goexit")
	})

	t.Run("all_cancel_reenter_then_stale_goexit_keeps_live_slot", func(t *testing.T) {
		// Minimized sequence: Start(f1, w1) -> Cancel(w1) -> Start(f2, w2) -> StaleGoexit(f1) -> Join(f2, w3) -> Complete(f2).
		var c Cache
		k := keyOf("m1", "s1")
		s := Session{listed: true, rev: 1}
		q := Query{limit: 10}

		f1Entered := make(chan struct{})
		f1CtxCh := make(chan context.Context, 1)
		f1Release := make(chan struct{})
		f1Exited := make(chan struct{})

		ctx1, cancel1 := context.WithCancel(context.Background())
		w1 := make(chan answer, 1)
		go func() {
			p, err := c.Read(ctx1, k, s, q, func(ctx context.Context) (Page, error) {
				defer close(f1Exited)
				f1CtxCh <- ctx
				close(f1Entered)
				<-f1Release
				runtime.Goexit()
				return Page{}, nil
			})
			w1 <- answer{p, err}
		}()
		<-f1Entered
		f1Ctx := <-f1CtxCh
		fk := flightKey{ticket: c.BeginRead(k), session: s, query: q}
		c.reads.mu.Lock()
		f1Ptr := c.reads.m[fk]
		c.reads.mu.Unlock()
		if f1Ptr == nil {
			t.Fatal("f1 not registered in active flight map")
		}

		// Sole waiter cancels: f1 leaves the map and its context cancels, while f1's leader is still unwinding.
		cancel1()
		if res1 := <-w1; !errors.Is(res1.err, context.Canceled) {
			t.Fatalf("waiter 1 got %v, want context.Canceled", res1.err)
		}
		if !errors.Is(f1Ctx.Err(), context.Canceled) {
			t.Fatalf("f1 readCtx err=%v, want context.Canceled", f1Ctx.Err())
		}
		if got := c.waitersOf(k, q); got != 0 {
			t.Fatalf("waiters after all cancel = %d, want 0", got)
		}

		// Replacement flight f2 occupies the same flightKey while f1 is still running.
		f2Entered := make(chan struct{})
		f2Release := make(chan struct{})
		w2 := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, s, q, func(_ context.Context) (Page, error) {
				close(f2Entered)
				<-f2Release
				return makeFlightPage(2), nil
			})
			w2 <- answer{p, err}
		}()
		<-f2Entered

		c.reads.mu.Lock()
		f2Ptr := c.reads.m[fk]
		f2Waiters := 0
		if f2Ptr != nil {
			f2Waiters = f2Ptr.waiters
		}
		c.reads.mu.Unlock()
		if f2Ptr == nil || f2Waiters != 1 {
			t.Fatalf("replacement flight not active: ptr=%p waiters=%d", f2Ptr, f2Waiters)
		}

		// Stale f1 now aborts via Goexit: its deferred forget and close(done) must complete
		// without clobbering f2.
		close(f1Release)
		<-f1Exited
		<-f1Ptr.done
		if f1Ptr.completed {
			t.Fatal("stale aborted flight unexpectedly marked completed")
		}

		c.reads.mu.Lock()
		stillF2 := c.reads.m[fk] == f2Ptr
		c.reads.mu.Unlock()
		if !stillF2 {
			t.Fatal("stale flight cleanup clobbered live replacement flight")
		}

		// Co-waiter w3 must coalesce onto f2 instead of launching a third remote read.
		w3 := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, s, q, func(_ context.Context) (Page, error) {
				return Page{}, errors.New("unexpected third remote read")
			})
			w3 <- answer{p, err}
		}()
		waitFor(t, "w3 joins replacement flight", func() bool { return c.waitersOf(k, q) == 2 })

		close(f2Release)
		res2, res3 := <-w2, <-w3
		if res2.err != nil || res3.err != nil {
			t.Fatalf("replacement flight errors: w2=%v w3=%v", res2.err, res3.err)
		}
		verifyFlightPage(t, 2, res2.page, "f2-waiter2")
		verifyFlightPage(t, 2, res3.page, "f2-waiter3")
		mutateFlightPage(res2.page)
		verifyFlightPage(t, 2, res3.page, "f2-waiter3-isolated")
	})

	t.Run("revision_mismatch_and_co_waiter_metadata_isolation", func(t *testing.T) {
		// Minimized sequence: Start(rev1, w1) -> Start(rev2, w2) -> Join(rev1, w3) -> Complete(rev1) -> Complete(rev2).
		var c Cache
		k := keyOf("m1", "s1")
		rev1 := Session{listed: true, rev: 1}
		rev2 := Session{listed: true, rev: 2}
		q := Query{limit: 10}

		rev1Entered := make(chan struct{})
		rev1Release := make(chan struct{})
		rev2Entered := make(chan struct{})
		rev2Release := make(chan struct{})

		w1 := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, rev1, q, func(_ context.Context) (Page, error) {
				close(rev1Entered)
				<-rev1Release
				return makeFlightPage(11), nil
			})
			w1 <- answer{p, err}
		}()
		<-rev1Entered

		w2 := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, rev2, q, func(_ context.Context) (Page, error) {
				close(rev2Entered)
				<-rev2Release
				return makeFlightPage(22), nil
			})
			w2 <- answer{p, err}
		}()
		<-rev2Entered

		w3 := make(chan answer, 1)
		go func() {
			p, err := c.Read(context.Background(), k, rev1, q, func(_ context.Context) (Page, error) {
				return Page{}, errors.New("unexpected duplicate rev1 read")
			})
			w3 <- answer{p, err}
		}()
		fk1 := flightKey{ticket: c.BeginRead(k), session: rev1, query: q}
		waitFor(t, "w3 joins rev1 flight", func() bool {
			c.reads.mu.Lock()
			defer c.reads.mu.Unlock()
			f := c.reads.m[fk1]
			return f != nil && f.waiters == 2
		})

		close(rev1Release)
		close(rev2Release)
		res1, res2, res3 := <-w1, <-w2, <-w3
		if res1.err != nil || res2.err != nil || res3.err != nil {
			t.Fatalf("unexpected errors: w1=%v w2=%v w3=%v", res1.err, res2.err, res3.err)
		}
		verifyFlightPage(t, 11, res1.page, "rev1-w1")
		verifyFlightPage(t, 11, res3.page, "rev1-w3")
		verifyFlightPage(t, 22, res2.page, "rev2-w2")
		mutateFlightPage(res1.page)
		verifyFlightPage(t, 11, res3.page, "rev1-w3-after-w1-mutation")
	})
}
