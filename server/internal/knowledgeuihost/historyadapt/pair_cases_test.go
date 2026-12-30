package historyadapt

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestPairManyWindows(t *testing.T) {
	var own, want []int64
	var hits []pairHit
	for pos := int64(10); pos < 1250; pos += 20 {
		own, want = append(own, pos), append(want, pairSpan(pos-2, pos+2)...)
		hits = append(hits, pairHit{pos: pos, at: pairAt(pos), mine: true})
	}
	p := newPair(t, t.TempDir(), 2, 2, true, &pairChat{id: "g", kind: "group", rows: pairRows(1300, time.Minute, pairOwn(own...)), hits: hits}, pairWhole("b", 30))
	p.h.limit = 4
	p.accelerate(t)
	p.done(t, "g", "b", "years")
	p.kept(t, "g", want)
	p.kept(t, "b", pairSpan(0, 29))
	if p.h.perChat["g"] > 3*len(own) {
		t.Fatalf("%d reads for %d windows", p.h.perChat["g"], len(own))
	}
}

// Each outcome of the ruling table, for a chat read whole and by position. What
// is put down is not asked again, another chat goes on, and the owner's resume
// tool brings it back to a complete import.
func TestPairEmptyDirectionalPages(t *testing.T) {
	for name, tc := range map[string]struct {
		n       int
		deleted []int64
		want    []int64
	}{
		"end above":         {101, nil, pairSpan(90, 100)},
		"end below":         {130, pairSpan(0, 99), pairSpan(100, 110)},
		"deleted run above": {200, pairSpan(101, 108), append(pairSpan(90, 100), 109, 110)},
		"deleted run below": {200, pairSpan(92, 99), append([]int64{90, 91}, pairSpan(100, 110)...)},
		"alone":             {121, append(pairSpan(0, 99), pairSpan(101, 120)...), []int64{100}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPair(t, t.TempDir(), 10, 0, true, &pairChat{id: "g", kind: "group", rows: pairRows(tc.n, time.Minute, pairOwn(100), tc.deleted...), hits: []pairHit{{pos: 100, at: pairAt(100), mine: true}}})
			p.h.size, p.h.scan = func(int) int { return 1 }, 3
			p.accelerate(t)
			p.done(t, "g")
			p.kept(t, "g", tc.want)
		})
	}
}

// Every kind of search hit, with and without its body, by what the page says.
func TestPairAnchorKinds(t *testing.T) {
	context := pairSpan(95, 105)
	hit := func(own, mention, body bool) pairHit {
		return pairHit{pos: 100, at: pairAt(100), mine: own, mention: mention, body: body}
	}
	at := func(edit func(*pairRow)) func(*pairRow) {
		return func(r *pairRow) {
			if r.pos == 100 {
				edit(r)
			}
		}
	}
	for name, tc := range map[string]struct {
		hit     pairHit
		row     func(*pairRow)
		deleted []int64
		want    []int64
	}{
		"own message":              {hit(true, false, false), at(func(r *pairRow) { r.mine = true }), nil, pairSpan(98, 102)},
		"own message and mention":  {hit(true, true, true), at(func(r *pairRow) { r.mine, r.mention = true, true }), nil, pairSpan(98, 102)},
		"mention":                  {hit(false, true, false), at(func(r *pairRow) { r.mention = true }), nil, context},
		"mention with its body":    {hit(false, true, true), at(func(r *pairRow) { r.mention = true }), nil, context},
		"mention, own on the page": {hit(false, true, false), at(func(r *pairRow) { r.mine, r.mention = true, true }), nil, pairSpan(98, 102)},
		"deleted mention":          {hit(false, true, false), nil, []int64{100}, slices.DeleteFunc(slices.Clone(context), func(v int64) bool { return v == 100 })},
		"excluded mention":         {hit(false, true, false), at(func(r *pairRow) { r.atAll = true }), nil, []int64{}},
		"mention without the flag": {hit(false, true, false), nil, nil, context},
		"reaction":                 {hit(false, false, true), at(func(r *pairRow) { r.reaction = true }), nil, pairSpan(98, 102)},
		"reaction to a mention":    {hit(false, false, true), at(func(r *pairRow) { r.reaction, r.mention = true, true }), nil, pairSpan(98, 102)},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPair(t, t.TempDir(), 2, 5, true, &pairChat{id: "g", kind: "group", rows: pairRows(200, time.Minute, tc.row, tc.deleted...), hits: []pairHit{tc.hit}})
			p.accelerate(t)
			p.done(t, "g")
			p.kept(t, "g", tc.want)
			if p.h.perChat["g"] > 4 {
				t.Fatalf("%d reads", p.h.perChat["g"])
			}
		})
	}
}

// A mention lies in a gap other windows proved deleted or already covered.
func TestPairCoveredMention(t *testing.T) {
	own := pairHit{pos: 100, at: pairAt(100), mine: true}
	p := newPair(t, t.TempDir(), 10, 3, true, &pairChat{id: "g", kind: "group", rows: pairRows(108, time.Minute, pairOwn(100), 105, 106, 107), hits: []pairHit{own, {pos: 106, at: pairAt(106), mention: true}}})
	p.h.size = func(limit int) int { return min(limit, 2) }
	p.accelerate(t)
	p.done(t, "g")
	p.kept(t, "g", pairSpan(90, 104))
}

func TestPairNoHits(t *testing.T) {
	p := newPair(t, t.TempDir(), 2, 5, true, &pairChat{id: "g", kind: "group", rows: pairRows(500, time.Minute, nil)})
	p.accelerate(t)
	p.done(t, "g", "years")
	if p.h.perChat["g"] != 0 {
		t.Fatalf("%d reads", p.h.perChat["g"])
	}
}

// The hit at 60 covers the year. An unreported anchor at 20 alone does not trigger a scan.
func TestPairYearWithoutHits(t *testing.T) {
	g := &pairChat{id: "g", kind: "group", rows: pairRows(100, time.Minute, pairOwn(20, 60)), hits: []pairHit{{pos: 60, at: pairAt(60), mine: true}}}
	p := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: []*pairChat{g}, searches: true})
	p.accelerate(t)
	p.done(t, "g")
	p.kept(t, "g", pairSpan(58, 62))
}

// Exercise a mixed listing with deletions, rate limits and positional reads.
func TestPairFiftyChats(t *testing.T) {
	var chats []*pairChat
	for i := range 50 {
		c := pairWhole(fmt.Sprintf("c%d", i), 5+i*3)
		if i%2 == 1 {
			c = &pairChat{id: c.id, kind: "group", rows: pairRows(120, time.Minute, func(r *pairRow) {
				r.mine, r.mention = r.pos == int64(i), r.pos == int64(i+40)
			}, int64(i+2), int64(i+41))}
			c.hits = []pairHit{{pos: int64(i), at: pairAt(int64(i)), mine: true}, {pos: int64(i + 40), at: pairAt(int64(i + 40)), mention: true}}
		}
		chats = append(chats, c)
	}
	p := newPair(t, t.TempDir(), pairMine, pairMention, true, chats...)
	p.h.limit = 20
	p.h.hook = func(n int, _ history.HistoryQuery, a *history.HistoryPage) error {
		if n%17 == 0 {
			a.Pace = &history.Pace{RetryAfterMS: 30_000}
		}
		return nil
	}
	p.accelerate(t)
	for _, c := range chats {
		p.done(t, c.id)
	}
	pairVerify(t, p, pairMine, pairMention)
	if p.h.pages > 600 {
		t.Fatalf("%d reads", p.h.pages)
	}
}

func pairVerify(t pairTB, p *pair, mine, mention int) {
	t.Helper()
	archived, gaps := p.archived(t)
	for _, c := range p.h.chats {
		got := archived[c.id]
		st := p.state(t, c.id)
		whole, positional := c.kind == "dm", c.kind != "dm" && st.Filter == nil
		must, may := map[int64]bool{}, map[int64]bool{}
		width := func(own, named bool) int64 {
			switch {
			case own && named && !positional:
				return int64(max(mine, mention))
			case own:
				return int64(mine)
			case named:
				return int64(mention)
			}
			return -1
		}
		for i, r := range c.rows {
			must[r.pos], may[r.pos] = must[r.pos] || whole, may[r.pos] || r.reaction
			found := slices.IndexFunc(c.hits, func(h pairHit) bool { return h.pos == r.pos })
			named := r.mention || found >= 0 && c.hits[found].mention && !r.atAll
			w := width(r.mine, named)
			if w < 0 {
				continue
			}
			known := found >= 0 || got[r.pos] > 0
			if !positional {
				known = r.mine || r.mention
			}
			for j, o := range c.rows {
				d := max(o.pos-r.pos, r.pos-o.pos)
				if !positional {
					d = int64(max(i-j, j-i))
				}
				if d <= w {
					must[o.pos], may[o.pos] = must[o.pos] || known, true
				}
				if !positional && d <= 2*int64(max(mine, mention)) {
					may[o.pos] = true
				}
			}
		}
		for _, h := range c.hits {
			if slices.ContainsFunc(c.rows, func(r pairRow) bool { return r.pos == h.pos }) {
				continue
			}
			for _, o := range c.rows { // a deleted hit still has its context
				if max(o.pos-h.pos, h.pos-o.pos) <= width(h.mine, h.mention) {
					must[o.pos], may[o.pos] = must[o.pos] || positional, true
				}
			}
		}
		for pos, want := range must {
			if want && got[pos] == 0 {
				t.Fatalf("chat %s (%s, positional %v, mine %d, mention %d) lost %d, kept %v\nhits %+v\nstart %s, now %s, state %+v\nops %v, log %q\nrows %+v", c.id, c.kind, positional, mine, mention, pos, slices.Sorted(maps.Keys(got)), c.hits, c.rows[0].at, p.now, st, p.ops, p.h.logs, c.rows)
			}
		}
		for pos, n := range got {
			if n != 1 || !must[pos] && !may[pos] {
				t.Fatalf("chat %s has message %d %d times, wanted %v", c.id, pos, n, must[pos] || may[pos])
			}
		}
		omitted := 0
		for _, n := range gaps[c.id] {
			omitted += n
		}
		if !whole && !positional && len(got) > 0 && omitted != len(c.rows)-len(got) {
			t.Fatalf("chat %s: omission lines %v for %d messages left out", c.id, gaps[c.id], len(c.rows)-len(got))
		}
	}
}

func (p *pair) horizon(t *testing.T, days int) {
	t.Helper()
	p.sel.History = map[string]kb.HistorySelection{"source0": {BackDays: &days}}
	a := p.h.assets
	plan, _, err := a.LoadPlan("source0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Approve(p.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Handoff(t.Context(), "source0", "owner", false, plan.ApprovedAt(), a.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}

}

// An empty result for the same source and range costs one query per
// calendar month, including when a plan contains many more conversations.
func TestSearchCallsPerSource(t *testing.T) {
	var baseline int
	for _, n := range []int{1, 10, 50} {
		var chats []*pairChat
		for i := range n {
			chats = append(chats, &pairChat{id: fmt.Sprint("g", i), kind: "group", rows: recentPairRows(3, nil)})
		}
		p := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: chats, searches: true})
		days := 90
		p.horizon(t, days)
		a := p.h.assets
		p.accelerate(t)
		for _, c := range chats {
			p.done(t, c.id)
		}
		from, to := a.CutoffFor(days).In(pairZone), p.now.In(pairZone)
		months := 12*(to.Year()-from.Year()) + int(to.Month()-from.Month()) + 1
		t.Logf("chats=%d months=%d search requests=%d", n, months, p.h.searched)
		if p.h.searched == 0 || p.h.searched > months || baseline != 0 && p.h.searched != baseline {
			t.Fatal("search requests exceeded one per source month or changed with chat count")
		}
		baseline = p.h.searched
	}
}
