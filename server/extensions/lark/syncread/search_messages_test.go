package syncread

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

// searchedMsg is one message the fake platform holds.
type searchedMsg struct {
	id, chat string
	p2p      bool
	at       time.Time
	text     string // empty: "text of " and its id
	topic    string // the topic it is in
	reply    bool   // listed with its topic, not with its chat
	unfound  bool   // search does not give it yet
	from     string // who wrote it: a person, or a bot (cli_…), which no lookup names; empty: ou_peer
}

func (m searchedMsg) wire() map[string]any {
	out := textMsg(m.id, m.chat, cmp.Or(m.from, "ou_peer"), cmp.Or(m.text, "text of "+m.id), m.at)
	if m.topic != "" {
		out["thread_id"] = m.topic
	}
	if strings.HasPrefix(m.from, "cli_") {
		out["sender"] = map[string]string{"id": m.from, "sender_type": "app"}
	}
	return out
}

// fakeSearch answers message search the way the platform was measured to (#28799): both ends of a window count, and a
// window gives at most 100 distinct messages. Past them it says has_more=false, or with refuses set it repeats hits for
// two more pages and refuses the fifth.
type fakeSearch struct {
	f       *syncreadtest.Open
	msgs    []searchedMsg
	refuses bool
	// fail, when set, may answer a request itself (true: it did).
	fail func(w http.ResponseWriter, p2p bool, from, to int64) bool

	mu      sync.Mutex
	windows map[bool][][2]int64 // first pages asked for, by p2p
}

func newFakeSearch(f *syncreadtest.Open, msgs ...searchedMsg) *fakeSearch {
	fs := &fakeSearch{f: f, msgs: msgs, windows: map[bool][][2]int64{}}
	syncreadtest.EmptyDocs(f)
	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{}})
	f.Handle("/open-apis/search/v2/message", fs.search)
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		from, to, id := parseUnix(q.Get("start_time")), parseUnix(q.Get("end_time")), q.Get("container_id")
		var items []any
		for _, m := range slices.SortedStableFunc(slices.Values(fs.msgs), func(a, b searchedMsg) int { return a.at.Compare(b.at) }) {
			// A topic is given from its first message on, whatever start_time says.
			if at := m.at.Unix(); m.chat == id && !m.reply && at >= from && at <= to || m.topic == id {
				items = append(items, m.wire())
			}
		}
		syncreadtest.WriteData(w, map[string]any{"items": items})
	})
	fs.post()
	return fs
}

// post adds messages to those the platform holds.
func (fs *fakeSearch) post(msgs ...searchedMsg) {
	fs.msgs = append(fs.msgs, msgs...)
	for _, m := range fs.msgs {
		fs.f.Data("/open-apis/im/v1/messages/"+m.id, map[string]any{"items": []any{m.wire()}})
	}
}

func (fs *fakeSearch) search(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	p2p := body["chat_type"] == searchChatTypeP2P
	from, to := parseUnix(body["start_time"]), parseUnix(body["end_time"])
	pageNo, _ := strconv.Atoi(r.URL.Query().Get("page_token"))
	if pageNo == 0 {
		fs.mu.Lock()
		fs.windows[p2p] = append(fs.windows[p2p], [2]int64{from, to})
		fs.mu.Unlock()
	}
	if fs.fail != nil && fs.fail(w, p2p, from, to) {
		return
	}
	var hits []searchedMsg
	for _, m := range fs.msgs {
		if at := m.at.Unix(); (!p2p || m.p2p) && !m.unfound && at >= from && at <= to {
			hits = append(hits, m)
		}
	}
	slices.SortStableFunc(hits, func(a, b searchedMsg) int { return cmp.Compare(b.at.Unix(), a.at.Unix()) })
	more := len(hits) > 100
	hits = hits[:min(len(hits), 100)]
	ids := func(a, b int) []string {
		out := []string{}
		for _, m := range hits[min(a, len(hits)):min(b, len(hits))] {
			out = append(out, m.id)
		}
		return out
	}
	switch {
	case pageNo < 2:
		next := (pageNo + 1) * 50
		hasMore := next < len(hits) || more && fs.refuses
		syncreadtest.WriteData(w, map[string]any{"items": ids(pageNo*50, next), "has_more": hasMore, "page_token": strconv.Itoa(pageNo + 1)})
	case pageNo < 4:
		syncreadtest.WriteData(w, map[string]any{"items": ids(0, 50), "has_more": true, "page_token": strconv.Itoa(pageNo + 1)})
	default:
		syncreadtest.WriteCode(w, http.StatusBadRequest, codeSearchRefused, "invalid param")
	}
}

func (fs *fakeSearch) asked(p2p bool) [][2]int64 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return slices.Clone(fs.windows[p2p])
}

// syncRuns runs a binding again and again the way the manager does: what a run hands over is committed (its cursors
// without those an error names, its index records) and the next run goes on from it.
type syncRuns struct {
	t       *testing.T
	s       *testSyncer
	b       wire.Binding
	cursors map[string]string
	idx     *memIndex
	stored  map[string]int // how often each message was handed over
}

func newSyncRuns(t *testing.T, f *syncreadtest.Open, s *testSyncer) *syncRuns {
	return &syncRuns{t: t, s: s, b: binding(f, "primary~a1", wire.TierFull), cursors: map[string]string{}, idx: newMemIndex(), stored: map[string]int{}}
}

func (sr *syncRuns) run() wire.Result {
	sr.t.Helper()
	res, err := sr.s.Run(sr.t.Context(), sr.b, staticToken("tok"), maps.Clone(sr.cursors), sr.idx)
	if err != nil {
		sr.t.Fatal(err)
	}
	maps.Copy(sr.cursors, MovedCursors(res))
	for _, m := range res.Messages {
		sr.stored[string(m.ID)]++
	}
	return res
}

func (sr *syncRuns) wantEachOnce(msgs []searchedMsg) {
	sr.t.Helper()
	for _, m := range msgs {
		if n := sr.stored[m.id]; n != 1 {
			sr.t.Errorf("%s (%s) was handed over %d times, want once", m.id, m.at.Format(time.RFC3339), n)
		}
	}
	if len(sr.stored) != len(msgs) {
		sr.t.Errorf("handed over %d messages, want %d", len(sr.stored), len(msgs))
	}
}

// spread is n messages of chat, evenly from newest back over span.
func spread(chat string, p2p bool, n int, newest time.Time, span time.Duration) []searchedMsg {
	var out []searchedMsg
	for i := range n {
		out = append(out, searchedMsg{id: fmt.Sprintf("om_%s_%d", chat, i), chat: chat, p2p: p2p, at: newest.Add(-span * time.Duration(i) / time.Duration(n))})
	}
	return out
}

// A span with far more messages than one window gives is searched whole, however the platform cuts it off: a quiet
// single chat behind a busy one is found, and the general search reads every message of a chat the owner left.
func TestMessageSearchSplitsWindowsPastThePlatformLimit(t *testing.T) {
	for _, refuses := range []bool{false, true} {
		t.Run(fmt.Sprintf("refuses=%v", refuses), func(t *testing.T) {
			clk := syncreadtest.NewClock()
			f := syncreadtest.NewOpen(t, clk)
			msgs := slices.Concat(
				spread("oc_busy", true, 450, syncreadtest.Now.Add(-time.Minute), 20*time.Hour),
				spread("oc_quiet", true, 1, syncreadtest.Now.Add(-19*time.Hour), 0),
				spread("oc_old", true, 1, syncreadtest.Now.Add(-47*time.Hour), 0),
				spread("oc_left", false, 320, syncreadtest.Now.Add(-2*time.Hour), 3*time.Hour),
			)
			fs := newFakeSearch(f, msgs...)
			fs.refuses = refuses
			sr := newSyncRuns(t, f, newTestSyncer(t, clk))
			res := sr.run()
			if len(res.Errors) != 0 || res.Partial {
				t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
			}
			sr.wantEachOnce(msgs)
			for _, resource := range []string{p2pSearchResource, searchResource} {
				if got := res.Cursors[resource]; got != syncreadtest.Secs(syncreadtest.Now) {
					t.Errorf("%s cursor = %q, want the plain %q", resource, got, syncreadtest.Secs(syncreadtest.Now))
				}
			}
			for _, step := range []string{searchResource, generalSearchErrors} {
				if !slices.Contains(res.Completed, step) {
					t.Errorf("completed = %v, want %s in it", res.Completed, step)
				}
			}
			if got := fs.asked(true)[0]; got != [2]int64{syncreadtest.Now.Add(-24 * time.Hour).Unix(), syncreadtest.Now.Unix()} {
				t.Errorf("first window = %v, want the newest day", got)
			}
		})
	}
}

// A search stopped by the budget saves the windows it finished: every further run goes on behind them, finds what is
// new first, and nothing is lost or handed over twice.
func TestMessageSearchResumesUnfinishedWindows(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	msgs := slices.Concat(
		spread("oc_busy", true, 300, syncreadtest.Now.Add(-time.Minute), 30*time.Hour),
		spread("oc_old", true, 2, syncreadtest.Now.Add(-46*time.Hour), time.Hour),
		spread("oc_left", false, 240, syncreadtest.Now.Add(-time.Hour), 40*time.Hour),
	)
	fs := newFakeSearch(f, msgs...)
	sr := newSyncRuns(t, f, newTestSyncer(t, clk))
	sr.b.Budget = 2 * time.Minute
	f.SetStep(2 * time.Second)

	res := sr.run()
	if !res.Partial || slices.Contains(res.Completed, generalSearchErrors) {
		t.Fatalf("partial %v completed %v, want a run that did not get through", res.Partial, res.Completed)
	}
	runs := 1
	for ; res.Partial; runs++ {
		if runs > 60 {
			t.Fatalf("still partial after %d runs: p2p %s general %s", runs, sr.cursors[p2pSearchResource], sr.cursors[searchResource])
		}
		clk.Advance(15 * time.Minute)
		before, start := len(fs.asked(true)), clk.Now().Unix()
		res = sr.run()
		if len(res.Errors) != 0 {
			t.Fatalf("run %d: errors %+v", runs, res.Errors)
		}
		if asked := fs.asked(true)[before:]; len(asked) > 0 && asked[0][1] != start {
			t.Errorf("run %d asked for %v first, want the newest messages first", runs, asked[0])
		}
	}
	if runs < 3 {
		t.Fatalf("done after %d runs: the budget did not stop the search", runs)
	}
	sr.wantEachOnce(msgs)
	if strings.HasPrefix(sr.cursors[p2pSearchResource], "{") || strings.HasPrefix(sr.cursors[searchResource], "{") {
		t.Errorf("finished cursors still hold gaps: %q, %q", sr.cursors[p2pSearchResource], sr.cursors[searchResource])
	}

	// Caught up: the next run asks for the minutes since, and nothing older.
	before := len(fs.asked(true))
	from := parseUnix(sr.cursors[p2pSearchResource]) - 300
	f.SetStep(0)
	clk.Advance(15 * time.Minute)
	sr.run()
	if asked := fs.asked(true)[before:]; len(asked) != 1 || asked[0][0] != from {
		t.Errorf("caught-up run asked for %v, want one window from %d", asked, from)
	}
}

// A failure part way keeps the windows searched before it and its name is not the cursor's: the next run asks again
// only for what is missing.
func TestMessageSearchFailureKeepsFinishedWindows(t *testing.T) {
	for _, p2p := range []bool{true, false} {
		t.Run(fmt.Sprintf("p2p=%v", p2p), func(t *testing.T) {
			clk := syncreadtest.NewClock()
			f := syncreadtest.NewOpen(t, clk)
			msgs := slices.Concat(
				spread("oc_new", p2p, 1, syncreadtest.Now.Add(-time.Hour), 0),
				spread("oc_old", p2p, 1, syncreadtest.Now.Add(-40*time.Hour), 0),
			)
			fs := newFakeSearch(f, msgs...)
			dayAgo := syncreadtest.Now.Add(-24 * time.Hour).Unix()
			fs.fail = func(w http.ResponseWriter, asP2P bool, _, to int64) bool {
				if asP2P != p2p || to > dayAgo {
					return false
				}
				syncreadtest.WriteCode(w, http.StatusBadRequest, codeSearchRefused, "invalid param") // on a first page: a real failure
				return true
			}
			sr := newSyncRuns(t, f, newTestSyncer(t, clk))
			res := sr.run()
			resource, step := p2pSearchResource, searchResource
			if !p2p {
				resource, step = searchResource, generalSearchErrors
			}
			if len(res.Errors) != 1 || res.Errors[0].Resource != step || slices.Contains(res.Completed, step) {
				t.Fatalf("errors %+v completed %v, want one error of %s", res.Errors, res.Completed, step)
			}
			if sr.stored["om_oc_new_0"] != 1 || sr.stored["om_oc_old_0"] != 0 {
				t.Fatalf("stored = %v, want the newest day's message", sr.stored)
			}
			if got := parseSearchProgress(sr.cursors[resource]); len(got.Gaps) != 1 || got.Gaps[0] != [2]int64{syncreadtest.Now.Add(-48 * time.Hour).Unix(), dayAgo} {
				t.Fatalf("%s = %q, want the older day left", resource, sr.cursors[resource])
			}

			fs.fail = nil
			res = sr.run()
			if len(res.Errors) != 0 || !slices.Contains(res.Completed, step) {
				t.Fatalf("second run: errors %+v completed %v", res.Errors, res.Completed)
			}
			sr.wantEachOnce(msgs)
		})
	}
}

// Messages on the seconds where windows meet are found, and once.
func TestMessageSearchWindowBoundaries(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	// A message on every quarter hour puts one on each boundary the halving of a day makes first; the ends of the
	// backfill are boundaries too.
	var msgs []searchedMsg
	for i := range 48*4 + 1 {
		msgs = append(msgs, searchedMsg{id: fmt.Sprintf("om_q%d", i), chat: "oc_left", at: syncreadtest.Now.Add(-time.Duration(i) * 15 * time.Minute)})
	}
	msgs = append(msgs, spread("oc_noise", false, 400, syncreadtest.Now.Add(-5*time.Hour-time.Second), 2*time.Hour)...)
	fs := newFakeSearch(f, msgs...)
	sr := newSyncRuns(t, f, newTestSyncer(t, clk))
	if res := sr.run(); len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	sr.wantEachOnce(msgs)
	if len(fs.asked(false)) < 8 {
		t.Errorf("only %d windows asked for: the day was not split", len(fs.asked(false)))
	}
}

// A second with more messages than the platform gives cannot be split: what it gives is read, the rest is reported
// once and kept in the cursor, the older messages are still reached, and no later run asks for it again.
func TestMessageSearchRecordsASecondPastTheLimit(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	burst := syncreadtest.Now.Add(-3 * time.Hour)
	var msgs []searchedMsg
	for i := range 130 {
		msgs = append(msgs, searchedMsg{id: fmt.Sprintf("om_burst_%d", i), chat: "oc_left", at: burst})
	}
	older := spread("oc_left2", false, 3, syncreadtest.Now.Add(-30*time.Hour), time.Hour)
	fs := newFakeSearch(f, slices.Concat(msgs, older)...)
	sr := newSyncRuns(t, f, newTestSyncer(t, clk))
	res := sr.run()
	if len(res.Errors) != 1 || res.Errors[0].Kind != wire.ErrKindUnreadable || res.Errors[0].Resource != searchResource+":dense" ||
		!strings.Contains(res.Errors[0].Detail, burst.Format(time.RFC3339)) {
		t.Fatalf("errors = %+v, want the cut-off second reported", res.Errors)
	}
	if len(sr.stored) != 100+len(older) || sr.stored["om_oc_left2_0"] != 1 {
		t.Errorf("stored %d messages, want the 100 the platform gives and the %d older ones", len(sr.stored), len(older))
	}
	prog := parseSearchProgress(sr.cursors[searchResource])
	if !slices.Equal(prog.Dense, []int64{burst.Unix()}) || prog.DenseSeen != 1 || len(prog.Gaps) != 0 {
		t.Fatalf("cursor = %q, want the second recorded and no gap", sr.cursors[searchResource])
	}

	before := len(fs.asked(false))
	clk.Advance(time.Hour)
	res = sr.run()
	if len(res.Errors) != 0 || res.Partial {
		t.Errorf("second run: errors %+v partial %v", res.Errors, res.Partial)
	}
	for _, w := range fs.asked(false)[before:] {
		if w[0] <= burst.Unix() {
			t.Errorf("second run asked for %v again", w)
		}
	}
	if got := parseSearchProgress(sr.cursors[searchResource]); !slices.Equal(got.Dense, prog.Dense) || got.To != clk.Now().Unix() {
		t.Errorf("second run's cursor = %q, want the record kept and the end moved", sr.cursors[searchResource])
	}
}

func TestSearchProgress(t *testing.T) {
	plain := parseSearchProgress("1000000")
	if plain.To != 1000000 || len(plain.Gaps) != 0 || plain.encode() != "1000000" {
		t.Errorf("plain cursor = %+v", plain)
	}
	if got := parseSearchProgress("{broken"); got.To != 0 {
		t.Errorf("broken cursor = %+v, want a fresh start", got)
	}
	open := searchProgress{To: 1000000, Gaps: [][2]int64{{1, 2}}}
	if got := parseUnix(open.encode()); got != 0 {
		t.Errorf("an earlier build reads %q as %d, want a fresh start", open.encode(), got)
	}

	// A gap the overlap touches grows; the others stay apart.
	p := searchProgress{To: 10000, Gaps: [][2]int64{{100, 200}, {9000, 9800}}}
	p.extend(1, 20000, messageOverlap)
	if want := [][2]int64{{100, 200}, {9000, 20000}}; !slices.Equal(p.Gaps, want) || p.To != 20000 {
		t.Errorf("extended = %+v, want %v", p, want)
	}
	p.extend(1, 15000, messageOverlap) // the clock went back
	if p.To != 20000 || len(p.Gaps) != 2 {
		t.Errorf("after the clock went back = %+v", p)
	}

	// However many runs leave a gap, the cursor stays small and covers all of them.
	p = searchProgress{To: 100000}
	for i := range int64(3 * searchGapsMost) {
		p.extend(1, 100000+1000*(i+1), messageOverlap)
		p.Gaps[len(p.Gaps)-1][1] -= 600 // the run read the newest part
	}
	if len(p.Gaps) != searchGapsMost || p.Gaps[0][0] != 100000-300 {
		t.Errorf("%d gaps from %v", len(p.Gaps), p.Gaps[0])
	}

	// Halving ends at one second, and one second moves on.
	p = searchProgress{Gaps: [][2]int64{{0, 86400}}}
	for range 40 {
		from, to := p.window()
		if from == to {
			break
		}
		p.split(from, to)
	}
	from, to := p.window()
	if from != 86400 || to != 86400 {
		t.Fatalf("smallest window = [%d, %d], want one second", from, to)
	}
	p.searched(from, to)
	if from, to = p.window(); from != 86399 || to != 86399 {
		t.Errorf("next window = [%d, %d]", from, to)
	}
}
