package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestHistoryUncoveredYearFallsBack(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	start := time.Date(2024, 6, 1, 8, 0, 0, 0, time.UTC)
	step := 12 * time.Hour
	n := int(now.Sub(start)/step) - 2
	firstPrev := int(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Sub(start)/step) + 1
	lastPrev := int(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Sub(start)/step) - 1
	mid := (firstPrev + lastPrev) / 2
	c := &pairChat{id: "g", kind: "group"}
	for i := range n {
		at := start.Add(time.Duration(i) * step)
		hit := i == 50 || i == n-100
		c.rows = append(c.rows, pairRow{pos: int64(i), at: at, mine: hit || i == mid})
		if hit {
			c.hits = append(c.hits, pairHit{pos: int64(i), at: at, mine: true, body: true})
		}
	}
	p := newPairFeeds(t, t.TempDir(), 50, 0, &pairFeed{chats: []*pairChat{c}, searches: true})
	p.now = now
	store, err := kb.NewStore(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.CloseArchive()
	p.h.assets = (&kb.Engine{Store: store, TextDays: 3650, ConsentSelection: func() *kb.Selection { return p.sel }}).HistoryAssets(func(context.Context, string, bool) bool { return true })
	p.horizon(t, 1000)
	p.h.assets = searchCalendar{p.h.assets, now.Truncate(24*time.Hour).AddDate(0, 0, -1000)}
	if _, err = p.observe(t, &controls{host: cutoffFeed{p.h}, instance: "years"}, nil); err != nil {
		t.Fatal(err)
	}
	want := append(append(pairSpan(0, 100), pairSpan(int64(mid-50), int64(mid+50))...), pairSpan(int64(n-150), int64(n-50))...)
	p.kept(t, "g", want)
	st := p.state(t, "g")
	if st.State != history.HistoryDone || st.Positions == nil || len(st.Positions.Fallback) != 0 || st.Positions.Year != 0 {
		t.Fatal(st.State)
	}
	_, gaps := p.archived(t)
	if !slices.Contains(gaps["g"], mid-50-firstPrev) {
		t.Fatal("missing gap at start of year", gaps)
	}
}

func TestFallbackAcrossPages(t *testing.T) {
	for _, kind := range []string{"mine", "mention", "anonymous", "midnight"} {
		t.Run(kind, func(t *testing.T) {
			c := &pairChat{id: "a", kind: "group"}
			f := &pairFeed{chats: []*pairChat{c}, searches: kind != "anonymous", limit: 5}
			p := newPairFeeds(t, t.TempDir(), 2, 2, f)
			if !f.searches {
				f.limit = 50
				rule := p.sel.Messages.Rules[kb.RuleMentions]
				rule.Days = new(1)
				p.sel.Messages.Rules[kb.RuleMentions] = rule
				f.hook = func(_ int, _ history.HistoryQuery, v *history.HistoryPage) error {
					for i, m := range v.Messages {
						if m.Position == "3" || m.Position == "17" {
							v.Messages[i].ID = ""
						}
					}
					return nil
				}
			}
			p.horizon(t, 30)
			for i := range int64(20) {
				at := p.h.assets.CutoffFor(3).Add(time.Duration(i) * time.Minute)
				r := pairRow{pos: i, at: at, mine: i == 15}
				switch kind {
				case "mention":
					r.mine, r.mention = false, i == 15
				case "anonymous":
					r.mine, r.mention = i == 4, i == 16
					if i > 10 {
						r.at = p.h.assets.CutoffFor(1).Add(time.Duration(i) * time.Minute)
					}
				case "midnight":
					r.at = p.h.assets.CutoffFor(30).Add(time.Duration(i) * time.Second)
					r.mine = i == 5
					if r.mine {
						c.hits = []pairHit{{pos: i, at: r.at, mine: true, body: true}}
					}
				}
				c.rows = append(c.rows, r)
			}
			p.accelerate(t)
			p.done(t, "a")
			want := pairSpan(13, 17)
			if !f.searches {
				want = append(pairSpan(2, 6), pairSpan(14, 18)...)
			}
			if kind == "midnight" {
				want = pairSpan(3, 7)
			}
			p.kept(t, "a", want)
		})
	}
}

func TestGrantAfterSearch(t *testing.T) {
	a, b := datedChat("a", "group", true), datedChat("b", "group", true)
	f := &pairFeed{chats: []*pairChat{a, b}, searches: true}
	p := newPairFeeds(t, t.TempDir(), 1, 1, f)
	for i := range b.hits {
		b.hits[i].body = true
	}
	p.sel.Items = []kb.SelectionItem{{Source: "source0", Kind: kb.ItemChat, ID: "b"}}
	p.horizon(t, 1)
	p.accelerate(t)
	cache, err := loadHistoryAnchors(p.dir, f.name)
	if err != nil || !cache.Done || f.perChat["b"] != 0 {
		t.Fatal(cache, err, f.perChat)
	}
	local, err := cache.anchorsForChat("b")
	if err != nil || len(local) == 0 || local[0].Message != nil {
		t.Fatal(local, err)
	}
	calls := f.searched
	p.sel.Items = nil
	p.open(t)
	p.horizon(t, 1)
	p.accelerate(t)
	p.accelerate(t)
	p.done(t, "a", "b")
	p.kept(t, "b", pairSpan(0, 2))
	if f.searched != calls || f.perChat["b"] == 0 {
		t.Fatal("search repeated or chat skipped", calls, f.searched, f.perChat)
	}
}

func TestDiscoveryReview(t *testing.T) {
	for _, which := range []string{"whole", "exclude", "second"} {
		t.Run(which, func(t *testing.T) {
			f := &pairFeed{chats: []*pairChat{datedChat("a", "group", true)}, searches: true}
			feeds := []*pairFeed{f}
			if which == "second" {
				feeds = append(feeds, &pairFeed{chats: []*pairChat{pairWhole("c", 4)}})
			}
			p := newPairFeeds(t, t.TempDir(), 1, 1, feeds...)
			allow := which != "exclude"
			p.sel.Items = []kb.SelectionItem{{Source: f.name, Kind: kb.ItemChat, ID: "new", Read: allow, Store: allow}}
			p.horizon(t, 1)
			f.chats = append(f.chats, datedChat("new", "group", true))
			h := &resumeFeed{pairSource: p.h}
			ctl := &controls{host: h, instance: "discovery"}
			for range 2 {
				if _, err := p.observe(t, ctl, nil); err != nil {
					t.Fatal(err)
				}
			}
			plan, _, err := h.assets.LoadPlan(f.name)
			status := readStatus(p.dir)[f.name]
			if err != nil || (plan.ApprovedAt() == nil) != allow || f.perChat["new"] != 0 {
				t.Fatal(plan.ApprovedAt(), err, f.perChat)
			}
			if allow {
				if h.notices != 1 || status.State != "not_approved" || status.LastStop == nil || status.LastStop.Code != "plan_changed" {
					t.Fatal(h.notices, status)
				}
			} else if h.notices != 0 || chatOf(plan, "new") != nil {
				t.Fatal("excluded discovery", h.notices)
			}
			if len(feeds) == 2 {
				st, ok, err := h.assets.HistoryState("source1-c")
				if !ok || err != nil || st.Written != 4 || !st.Finished() {
					t.Fatal("healthy source", st, err)
				}
			}
		})
	}
}

func TestLocalPersistenceStops(t *testing.T) {
	for _, what := range []string{"state", "anchors", "status", "log"} {
		t.Run(what, func(t *testing.T) {
			p, h := directHistory(t, 1, "a")
			dir := historyDir(p.dir)
			path := filepath.Join(dir, "state", "source0-a.json")
			switch what {
			case "anchors":
				h.searches = true
				path = historyAnchorsPath(p.dir, "source0")
			case "status":
				path = filepath.Join(dir, "status.json")
			case "log":
				path = filepath.Join(dir, "log-"+p.now.In(pairZone).Format(time.DateOnly)+".jsonl")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if what == "log" {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte("{corrupt\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctl, dispatch := New(h)
			proc := runProgram(t)
			for range 2 {
				_ = dispatch(t.Context(), proc, nil)
			}
			stop, ok := h.assets.ReadStop()
			if !ok || h.notices != 1 || h.pages != 0 {
				t.Fatal(what, ok, h.notices, h.pages, stop)
			}
			if what != "log" {
				if raw, _ := os.ReadFile(path); string(raw) != "{corrupt\n" {
					t.Fatal("overwrote corrupt file")
				}
			}
			text, err := ctl.Call(t.Context(), proc, "kb_history_status", json.RawMessage(`{"source":"source0"}`))
			if err != nil || strings.TrimSpace(text) == "" {
				t.Fatal(text, err)
			}
			t.Log(fmt.Sprint(what, " ", stop.Code))
		})
	}
}

func TestScopeResetWithBufferedPage(t *testing.T) {
	for _, whole := range []bool{true, false} {
		name := "whole-to-personal"
		if !whole {
			name = "personal-to-wider"
		}
		t.Run(name, func(t *testing.T) {
			c := &pairChat{id: "a", kind: "group"}
			f := &pairFeed{chats: []*pairChat{c}, limit: 5, searches: whole}
			p := newPairFeeds(t, t.TempDir(), 2, 2, f)
			start := p.h.assets.CutoffFor(3)
			for i := range 20 {
				at := start.Add(time.Duration(i) * time.Minute).UTC()
				c.rows = append(c.rows, pairRow{pos: int64(i), at: at, mine: i == 6})
				if i == 6 {
					c.hits = []pairHit{{pos: 6, at: at, mine: true, body: true}}
				}
			}
			rule := p.sel.Messages.Rules[kb.RuleGroup]
			rule.On = whole
			p.sel.Messages.Rules[kb.RuleGroup] = rule
			days := 7
			if whole {
				days = 30
			}
			p.horizon(t, days)
			f.hook = func(n int, _ history.HistoryQuery, page *history.HistoryPage) error {
				if n == 2 {
					*page = history.HistoryPage{Pace: &history.Pace{Stop: true}}
				}
				return nil
			}
			p.accelerate(t)
			st := p.state(t, "a")
			if st.Cursor != "15" || st.Filter == nil || len(st.Filter.Ring) != 2 || st.Finished() {
				t.Fatal(st)
			}
			if err := p.h.assets.RemoveStop(); err != nil {
				t.Fatal(err)
			}
			p.open(t)
			f.searches = true
			rule.On = false
			p.sel.Messages.Rules[kb.RuleGroup] = rule
			p.horizon(t, 30)
			p.accelerate(t)
			p.done(t, "a")
			want := pairSpan(4, 8)
			if whole {
				want = append(want, pairSpan(15, 19)...)
			}
			p.kept(t, "a", want)
		})
	}
}

// Damage the checkpoint only after reading the page, either just inside
// the publication fence or after a successful publication.
type lateReadFault struct {
	assistantwire.KBHistoryAssets
	after bool
}

func (a lateReadFault) CommitPage(ctx context.Context, page assistantwire.KBHistoryCommit) error {
	if page.SaveSource != nil || len(page.Messages) == 0 {
		return a.KBHistoryAssets.CommitPage(ctx, page)
	}
	corrupt := func() error {
		path := filepath.Join(historyDir(a.DataDir()), "state", "source0-a.json")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte("{bad"), 0600)
	}
	if a.after {
		if err := a.KBHistoryAssets.CommitPage(ctx, page); err != nil {
			return err
		}
		return corrupt()
	}
	fence := page.Fence
	page.Fence = func(publish func() error) error {
		if publish == nil {
			return fence(nil)
		}
		return fence(func() error {
			if err := corrupt(); err != nil {
				return err
			}
			return publish()
		})
	}
	return a.KBHistoryAssets.CommitPage(ctx, page)
}

func TestLateCheckpointReadFailure(t *testing.T) {
	for _, phase := range []string{"locked", "published"} {
		t.Run(phase, func(t *testing.T) {
			_, h := directHistory(t, 1, "a")
			h.assets = lateReadFault{h.assets, phase == "published"}
			_, dispatch := New(h)
			slot := runProgram(t)
			err := dispatch(t.Context(), slot, nil)
			stop, ok := h.assets.ReadStop()
			var syntax *json.SyntaxError
			if !errors.As(err, &syntax) || !ok || h.notices != 1 || h.pages != 1 {
				t.Fatal(err, stop, ok, h.notices, h.pages)
			}
			if err := dispatch(t.Context(), slot, nil); err != nil || h.pages != 1 || h.notices != 1 {
				t.Fatal(err, h.pages, h.notices)
			}
			if _, _, err := h.assets.HistoryState("source0-a"); !errors.As(err, &syntax) {
				t.Fatal("corruption replaced", err)
			}
		})
	}
}
