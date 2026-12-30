package historyadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

func openEvidence(t *testing.T, p *pair) (*session, *grant) {
	t.Helper()
	r := &session{ctx: t.Context(), ctl: &controls{host: p.h, instance: "evidence"}, assets: p.h.assets, slot: runProgram(t), now: p.h.now, closed: func() { t.Fatal("failed stop") }}
	t.Cleanup(r.close)
	if err := r.open(); err != nil || len(r.order) != 1 {
		t.Fatal(err, r.order)
	}
	g := r.sources[r.order[0]]
	for _, op := range []engineOp{{Op: "lease", Args: json.RawMessage(`{"Action":"take"}`)}, {Op: "lease", Args: json.RawMessage(fmt.Sprintf(`{"Action":"beat","Source":%q}`, g.ref))}, {Op: "backup"}} {
		if _, err := r.answer(op); err != nil {
			t.Fatal(err)
		}
	}
	return r, g
}

func TestDirectionalPageEvidence(t *testing.T) {
	p, h := directHistory(t, 2, "a")
	r, g := openEvidence(t, p)
	c := g.chats[g.listed["a"]]
	if _, err := r.checkpoint(g, c, "", 0); err != nil {
		t.Fatal(err)
	}
	c.previous.Positions = &history.PositionState{}
	for _, tc := range []struct {
		forward, more, unreadable bool
		token, want               string
	}{
		{false, true, false, "68213475", "Lower"}, {true, false, false, "98213475", "Upper"},
		{false, true, false, "98213475", ""}, {true, true, false, "68213475", ""},
		{false, false, false, "68213475", ""}, {true, true, true, "98213475", ""},
		{false, true, false, "secret-position", ""}, {true, false, false, "78213475", ""},
	} {
		q := history.HistoryQuery{Chat: c.ref, Limit: 10}
		page := history.HistoryPage{More: tc.more, Unreadable: tc.unreadable}
		if tc.forward {
			q.After = "78213475"
			page.Newer = tc.token
		} else {
			q.Before = "78213475"
			page.Older = tc.token
		}
		h.hook = func(_ int, _ history.HistoryQuery, v *history.HistoryPage) error { *v = page; return nil }
		args, _ := json.Marshal(map[string]any{"Source": g.ref, "Query": q})
		if _, err := r.answer(engineOp{Op: "beginCall", Args: json.RawMessage(fmt.Sprintf(`{"Method":"history","Chat":%q}`, c.ref))}); err != nil {
			t.Fatal(err)
		}
		out, err := r.answer(engineOp{Op: "page", Args: args})
		_, _ = r.answer(engineOp{Op: "endCall"})
		if err != nil {
			t.Fatal(tc, err)
		}
		wire, _ := json.Marshal(out)
		if tc.want == "" {
			if bytes.Contains(wire, []byte(tc.token)) || bytes.Contains(wire, []byte(`"Lower"`)) || bytes.Contains(wire, []byte(`"Upper"`)) {
				t.Fatal(tc, string(wire))
			}
		} else if !strings.Contains(string(wire), `"`+tc.want+`":`+tc.token) {
			t.Fatal(tc, string(wire))
		}
	}
}

func TestProgressEvidence(t *testing.T) {
	p, _ := directHistory(t, 1, "a")
	ring := []history.SourceMessage{{ID: "held", Position: "42", Text: "pending", At: p.now.UTC()}}
	st := history.HistoryState{Source: "source0", Connector: "source0", SourceID: "a", State: history.HistoryRunning, Filter: &history.AnchorFilterState{Ring: ring}, Positions: &history.PositionState{Anchors: []history.PositionAnchor{{Pos: 42, Mine: true, At: p.now.UTC()}}}}
	if err := seedHistory(t, p.dir, "source0-a", st); err != nil {
		t.Fatal(err)
	}
	r, g := openEvidence(t, p)
	c := g.chats[g.listed["a"]]
	rapid.Check(t, func(rt *rapid.T) {
		result, err := r.checkpoint(g, c, "", 0)
		if err != nil {
			rt.Fatal(err)
		}
		prev := c.previous
		next := result.(map[string]any)["State"].(history.HistoryState)
		low := rapid.Int64Range(1, 100000).Draw(rt, "low")
		next.Positions.Have = [][2]int64{{low, low + 20}}
		next.Positions.Year = rapid.IntRange(1990, 2026).Draw(rt, "year")
		next.Cursor = strconv.FormatInt(low, 10)
		commit := func(n history.HistoryState) error {
			args, _ := json.Marshal(publication{Source: g.ref, Chat: c.ref, Base: c.base, Next: n})
			_, err := r.commit(g, args)
			return err
		}
		for _, bad := range []string{"anchor", "ring", "changed plan with cursor", "cursor"} {
			n := next
			ps := *next.Positions
			n.Positions = &ps
			switch bad {
			case "anchor":
				ps.Anchors = append(slices.Clone(ps.Anchors), history.PositionAnchor{Pos: low + 100, At: p.now})
			case "ring":
				n.Filter, n.Cursor = nil, ""
			case "changed plan with cursor":
				n.Filter, n.Plan = nil, &c.read.Need
			case "cursor":
				n.Cursor = strconv.FormatInt(low+200000, 10)
			}
			if !errors.Is(commit(n), errStep) {
				rt.Fatal("accepted", bad)
			}
			got, _, err := r.assets.HistoryState(c.id)
			if err != nil || !reflect.DeepEqual(got, prev) {
				rt.Fatal("checkpoint changed", bad, err)
			}
		}
		if err := commit(next); err != nil {
			rt.Fatal(err)
		}
		if c.previous.Cursor != next.Cursor || !reflect.DeepEqual(c.previous.Positions.Have, next.Positions.Have) || len(c.previous.Filter.Ring) != 1 {
			rt.Fatal("lost advance")
		}
	})
}

func TestSummaryCannotReplaceIndex(t *testing.T) {
	f := &pairFeed{chats: []*pairChat{datedChat("a", "group", true)}, searches: true}
	p := newPairFeeds(t, t.TempDir(), 1, 1, f)
	p.horizon(t, 1)
	p.accelerate(t)
	r, g := openEvidence(t, p)
	path := historyAnchorsPath(p.dir, f.name)
	before, err := os.ReadFile(path)
	if err != nil || len(before) == 0 {
		t.Fatal(err)
	}
	if err := r.openIndex(g, true); err != nil {
		t.Fatal(err)
	}
	g.response = &resultPage{ref: "search", search: true}
	for _, op := range []string{"stageHits", "saveIndex"} {
		args := map[string]any{"Source": g.ref, "Base": g.index.ref}
		if op == "stageHits" {
			args["Search"] = "search"
		} else {
			args["Since"] = p.now
		}
		data, _ := json.Marshal(args)
		if _, err := r.answer(engineOp{Op: op, Args: data}); !errors.Is(err, errStep) {
			t.Fatal(op, err)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal(op, err)
		}
	}
}

type withdrawingFeed struct {
	*pairSource
	calls int
}

func (h *withdrawingFeed) Archives(ctx context.Context) ([]history.ArchiveSource, error) {
	infos, err := h.pairSource.Archives(ctx)
	if err != nil {
		return nil, err
	}
	h.calls++
	files, err := filepath.Glob(filepath.Join(historyBackupDir(h.assets.DataDir()), "kb-*.tar.gz"))
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		infos[0].History = false
	}
	return infos, err
}
func TestRunOnceSkipsSourceWhenPostBackupRefreshDropsHistory(t *testing.T) {
	g := &pairChat{id: "g", kind: "group"}
	for i := range 10 {
		g.rows = append(g.rows, pairRow{pos: int64(i), at: time.Now().UTC().Add(time.Duration(i-11) * time.Minute), mine: i == 5})
	}
	p := newPairFeeds(t, t.TempDir(), 50, 0, &pairFeed{chats: []*pairChat{g}})
	p.sel.Messages.Rules[kb.RuleGroup] = kb.MessageRule{On: true}
	p.horizon(t, 30)
	h := &withdrawingFeed{pairSource: p.h}
	ctl := &controls{host: h, instance: "refresh"}
	if _, err := p.observe(t, ctl, nil); err != nil {
		t.Fatal(err)
	}
	st := readStatus(p.dir)["source0"]
	if h.calls < 2 || h.pages != 0 || h.searched != 0 || st.State != "unavailable" {
		t.Fatal(h.calls, h.pages, st, h.logs)
	}
}

func TestManualStopFailureRequiresResume(t *testing.T) {
	p, h := directHistory(t, 1, "a")
	disk := &failedArchive{KBHistoryAssets: h.assets, noStop: true}
	h.assets = disk
	ctl := &controls{host: h, instance: "stop"}
	slot := runProgram(t)
	if _, err := ctl.Call(t.Context(), slot, "kb_history_stop", json.RawMessage(`{}`)); err == nil {
		t.Fatal("failed stop not surfaced")
	}
	disk.noStop = false
	if err := ctl.dispatch(t.Context(), slot, nil); err != nil || h.pages != 0 {
		t.Fatal(err, h.pages)
	}
	if _, err := ctl.Call(t.Context(), slot, "kb_history_resume", json.RawMessage(`{"source":"source0"}`)); err != nil {
		t.Fatal(err)
	}
	if err := ctl.dispatch(t.Context(), slot, nil); err != nil || h.pages != 1 {
		t.Fatal(err, h.pages)
	}
	p.done(t, "a")
}

func TestMentionHandoffIsDirectional(t *testing.T) {
	for _, ignore := range []bool{false, true} {
		p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("g", "group", true)}})
		rule := p.sel.Messages.Rules[kb.RuleMentions]
		rule.IgnoreBotSenders = &ignore
		p.sel.Messages.Rules[kb.RuleMentions] = rule
		p.horizon(t, 1)
		rule.IgnoreBotSenders = new(!ignore)
		p.sel.Messages.Rules[kb.RuleMentions] = rule
		ok, err := p.h.assets.Handoff(t.Context(), "source0", "owner", false, nil, 0)
		if ok == ignore || !ignore && err != nil {
			t.Fatal("initial bot exclusion", ignore, ok, err)
		}
	}
}

func TestHistoryMatchingThroughEnvironment(t *testing.T) {
	p, h := directHistory(t, 1, "big", "src-123", "src-1-123", "src-9123", "-123", "a", "b")
	r, g := openEvidence(t, p)
	for _, list := range [][]string{{" a ", "", "a", "b", "  "}, {"big"}, {"123"}, {"src-123"}, {"12"}, nil} {
		cfg := &h.config.Sources[0]
		cfg.RunLast, cfg.DeferChats = list, list
		out, err := r.env()
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		var wire struct {
			Sources []struct{ Settings history.KBHistorySource }
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		want := []string(nil)
		if len(list) > 1 {
			want = []string{g.listed["a"], g.listed["b"]}
		} else if len(list) == 1 {
			switch list[0] {
			case "123", "src-123":
				want = []string{g.listed["src-123"]}
			case "big":
				want = []string{g.listed["big"]}
			}
		}
		got := wire.Sources[0].Settings
		if !slices.Equal(got.RunLast, want) || !slices.Equal(got.DeferChats, want) {
			t.Fatal(list, got.RunLast, got.DeferChats, want)
		}
	}
	var ids []string
	for _, c := range g.chats {
		ids = append(ids, g.original[c.rank])
	}
	slices.Sort(ids)
	for i, key := range ids {
		rank := g.statusRef(key, false)
		missing := key + "0"
		after := g.statusRef(missing, false)
		if rank >= after || i+1 < len(ids) && after >= g.statusRef(ids[i+1], false) {
			t.Fatal("lost insertion point", i, rank, after)
		}
		if g.statusRef(after, true) != missing {
			t.Fatal("old key did not round trip")
		}
	}
}

func TestActiveChatReceipts(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "group", true), datedChat("b", "group", true)}, searches: true})
	p.horizon(t, 1)
	cache := &historyAnchorsCache{Source: "source0", Since: p.h.assets.CutoffFor(1)}
	for _, chat := range []string{"a", "b"} {
		for i := range 1000 {
			pos := strconv.Itoa(i)
			cache.addAnchor(history.HistoryAnchor{Chat: chat, At: p.now, Position: pos, Mine: true, Message: &history.SourceMessage{ID: chat + pos, Position: pos, Mine: true, Text: "body", At: p.now}})
		}
	}
	if err := saveHistoryAnchors(p.dir, "source0", cache, p.now); err != nil {
		t.Fatal(err)
	}
	r, g := openEvidence(t, p)
	if err := r.openIndex(g, false); err != nil {
		t.Fatal(err)
	}
	base := len(g.aliases)
	for _, chat := range []string{"a", "b", "a", "b"} {
		c := g.chats[g.listed[chat]]
		if _, err := r.checkpoint(g, c, "", 0); err != nil {
			t.Fatal(err)
		}
		n := 0
		for part := 0; ; part++ {
			args, _ := json.Marshal(indexSlice{Source: g.ref, Base: g.index.ref, Chat: c.ref, Part: part})
			out, err := r.answer(engineOp{Op: "chatHits", Args: args})
			if err != nil {
				t.Fatal(err)
			}
			result := out.(map[string]any)
			n += len(result["Keys"].(map[string]rowKey))
			if result["Last"].(bool) {
				break
			}
		}
		if n != 1000 {
			t.Fatal(n)
		}
		for i := range 1000 {
			g.token(c.ref, strconv.Itoa(i))
		}
		if len(g.aliases) > base+2002 || len(g.original) > base+2002 || len(g.index.rows) != 1000 {
			t.Fatal(chat, len(g.aliases), len(g.original), len(g.index.rows))
		}
		for _, other := range g.chats {
			if c != other && (other.base != "" || len(other.rows) > 0) {
				t.Fatal("retained rows from previous chat")
			}
		}
	}
}

type connectionFeed struct{ *resumeFeed }

func (h connectionFeed) Connected() bool { return h.pages == 0 }

func TestLiveDisconnectAndLocalPressure(t *testing.T) {
	p, h := directHistory(t, 20, "a")
	h.config.Sources[0].IntervalSeconds = &history.KBRange{.15, .15}
	ctl := &controls{host: connectionFeed{h}, instance: "disconnect"}
	var probed bool
	if _, err := p.observe(t, ctl, func(_ *session, op engineOp, v any) bool {
		if op.Op == "pressure" {
			probed = true
			s := v.(pressureSnapshot)
			if s.DBForegroundWaiting != 0 || s.DBPoolSaturatedDelta != 0 || s.ForegroundActive != 0 {
				t.Fatal(s)
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	_, stop := h.assets.ReadStop()
	if !probed || h.pages != 1 || stop || h.notices != 0 {
		t.Fatal(probed, h.pages, h.notices, stop)
	}
}

func TestNarrowedSearchWire(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "group", true), datedChat("b", "group", true)}, searches: true})
	p.horizon(t, 2)
	p.accelerate(t)
	cache, err := loadHistoryAnchors(p.dir, "source0")
	if err != nil {
		t.Fatal(err)
	}
	private := p.now.Add(-13 * time.Minute).UTC()
	cache.addAnchor(history.HistoryAnchor{Chat: "b", Position: "92718440", At: private, Mine: true})
	if err := saveHistoryAnchors(p.dir, "source0", cache, p.now); err != nil {
		t.Fatal(err)
	}
	p.sel.Items = []kb.SelectionItem{{Source: "source0", Kind: kb.ItemChat, ID: "b"}}
	r, g := openEvidence(t, p)
	for _, op := range []string{"openIndex", "scanTimes"} {
		q := indexSlice{Source: g.ref}
		if g.index != nil {
			q.Base = g.index.ref
		}
		data, _ := json.Marshal(q)
		result, err := r.answer(engineOp{Op: op, Args: data})
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(result)
		if bytes.Contains(wire, []byte(private.Format(time.RFC3339))) || bytes.Contains(wire, []byte("92718440")) {
			t.Fatal(string(wire))
		}
		if op == "scanTimes" {
			times := result.(map[string]any)["Times"].([]history.HistoryAnchor)
			if len(times) == 0 {
				t.Fatal("no authorized positions")
			}
			for _, a := range times {
				if a.Chat != g.listed["a"] {
					t.Fatal(a)
				}
			}
		}
	}
}

// Stop after the connector supplies the excluded chat's hits, before a
// window can archive them. Both index replies must match a fresh exclusion.
func TestHiddenPeriodStatistics(t *testing.T) {
	for _, kind := range []string{"only", "mixed", "unfinished"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			btime := now.AddDate(0, 0, -45).Truncate(24 * time.Hour).Add(time.Hour)
			excluded := []kb.SelectionItem{{Source: "source0", Kind: kb.ItemChat, ID: "b"}}
			count := 3
			if kind == "unfinished" {
				count = 51
			}
			search := func(exclude bool) (*pair, *historyAnchorsCache) {
				a := datedChat("a", "group", true)
				if kind == "mixed" {
					for i := range a.rows {
						a.rows[i].at = btime.Add(time.Duration(i+1) * time.Minute)
					}
					a.hits[0].at = a.rows[1].at
				}
				b := &pairChat{id: "b", kind: "group"}
				for i := range count {
					at := btime.Add(time.Duration(i) * time.Second)
					b.rows = append(b.rows, pairRow{pos: int64(i), at: at, mine: true})
					b.hits = append(b.hits, pairHit{pos: int64(i), at: at, mine: true, body: true})
				}
				f := &pairFeed{chats: []*pairChat{a, b}, limit: 5, searches: true}
				p := newPairFeeds(t, t.TempDir(), 1, 1, f)
				p.now = now
				if exclude {
					p.sel.Items = excluded
				}
				p.horizon(t, 70)
				found := false
				_, err := p.observe(t, &controls{host: p.h, instance: "search"}, func(r *session, op engineOp, _ any) bool {
					if op.Op != "saveIndex" {
						return false
					}
					c := r.sources[r.order[0]].index.store
					found = len(c.chatSources) > 0 && slices.Contains(c.chatOrder, "b")
					return found
				})
				if err != nil || !found {
					t.Fatal("missing search result", err, f.searched)
				}
				c, err := loadHistoryAnchors(p.dir, "source0")
				if err != nil {
					t.Fatal(err)
				}
				return p, c
			}
			_, control := search(true)
			p, before := search(false)
			path := historyAnchorsPath(p.dir, "source0")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			p.sel.Items = excluded
			r, g := openEvidence(t, p)
			for _, op := range []string{"summary", "openIndex"} {
				args, _ := json.Marshal(indexSlice{Source: g.ref})
				out, err := r.answer(engineOp{Op: op, Args: args})
				if err != nil {
					t.Fatal(err)
				}
				wire, _ := json.Marshal(out)
				var reply struct{ Meta historyAnchorsCache }
				if err := json.Unmarshal(wire, &reply); err != nil {
					t.Fatal(err)
				}
				checked := false
				for i, year := range reply.Meta.Years {
					if year.Hits != control.Years[i].Hits {
						t.Errorf("%s year hits=%d want %d", op, year.Hits, control.Years[i].Hits)
					}
					for j, period := range year.Periods {
						old := before.Years[i].Periods[j]
						if btime.Before(period.Since) || btime.After(period.Until) {
							if !historyAnchorPeriodEqual(old, period) {
								t.Fatal("unaffected period changed", op, old, period)
							}
							continue
						}
						want := control.Years[i].Periods[j]
						if old.Hits <= want.Hits || old.MinSeenAt.IsZero() || (old.Cursor != "") != (kind == "unfinished") {
							t.Fatal("fixture", old, want)
						}
						if period.Hits != want.Hits || !period.MinSeenAt.Equal(want.MinSeenAt) || !period.MaxSeenAt.Equal(want.MaxSeenAt) {
							t.Errorf("%s leaked statistics: %v want %v", op, period, want)
						}
						checked = true
					}
				}
				if !checked {
					t.Fatal("missing period", op)
				}
			}
			r.close()
			if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(data, raw) {
				t.Fatal("open changed journal", err)
			}
			p.accelerate(t)
			p.done(t, "a")
			p.kept(t, "a", pairSpan(0, 2))
			p.kept(t, "b", nil)
			p.sel.Items = nil
			p.open(t)
			p.horizon(t, 70)
			p.accelerate(t)
			p.done(t, "a", "b")
			p.kept(t, "b", pairSpan(0, int64(count-1)))
		})
	}
}

func TestExcludedUpgradeAppendsMetadataOnly(t *testing.T) {
	b := datedChat("b", "group", true)
	b.hits[0].mention = true
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "group", true), b}, searches: true})
	p.sel.Items = []kb.SelectionItem{{Source: "source0", Kind: kb.ItemChat, ID: "b"}}
	p.horizon(t, 1)
	m := b.message(b.rows[1])
	cache := &historyAnchorsCache{Source: "source0", Anchors: []history.HistoryAnchor{{Chat: "b", Position: m.Position, At: m.At, Mine: true, Message: &m}}}
	if err := saveHistoryAnchors(p.dir, "source0", cache, p.now); err != nil {
		t.Fatal(err)
	}
	path := historyAnchorsPath(p.dir, "source0")
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte(m.Text)) {
		t.Fatal("missing original body", err)
	}
	p.accelerate(t)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(after, before) {
		t.Fatal("original journal changed", err)
	}
	updates := 0
	for _, line := range bytes.Split(bytes.TrimSpace(after[len(before):]), []byte("\n")) {
		var d historyAnchorDelta
		if err := json.Unmarshal(line, &d); err != nil {
			t.Fatal(err)
		}
		for _, a := range d.Anchors {
			if a.Chat != "b" {
				continue
			}
			updates++
			if a.Message != nil || !a.Mention || !a.Mine || bytes.Contains(line, []byte(m.Text)) {
				t.Fatal("unexpected delta body or lost flag")
			}
		}
	}
	c, err := loadHistoryAnchors(p.dir, "source0")
	if err != nil {
		t.Fatal(err)
	}
	hits, err := c.anchorsForChat("b")
	if err != nil || updates != 1 || len(hits) != 1 || !hits[0].Mention || hits[0].Message == nil || hits[0].Message.Text != m.Text {
		t.Fatal(err, updates, hits)
	}
}
