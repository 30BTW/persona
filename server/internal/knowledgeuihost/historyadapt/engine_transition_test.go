package historyadapt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Resume an existing archive without regenerating a listing or approving it.
func openTransition(t *testing.T, dir string, search bool) *pair {
	t.Helper()
	sel := kb.Defaults()
	for key, n := range map[string]int{kb.RuleMine: 2, kb.RuleMentions: 5} {
		rule := sel.Messages.Rules[key]
		rule.Context = &n
		if key == kb.RuleMentions {
			rule.IncludeAll = new(false)
		}
		sel.Messages.Rules[key] = rule
	}
	f := &pairFeed{chats: []*pairChat{pairWhole("a", 33)}, name: "source0", perChat: map[string]int{}, limit: 10, searches: search}
	cfg := history.KBHistorySource{Name: "source0", NeedsSearchIndex: new(false), Profile: "standard", PageLimit: 10, Media: history.KBHistoryMediaOff, QuietPeriodsPerDay: &history.KBRange{0, 0}, IntervalSeconds: &history.KBRange{.000001, .000001}}
	h := &pairSource{pairFeed: f, feeds: []*pairFeed{f}, config: &history.KBHistory{Enabled: true, Sources: []history.KBHistorySource{cfg}}}
	p := &pair{h: h, dir: dir, sel: &sel, now: time.Now().UTC().Truncate(time.Second)}
	h.now = func() time.Time { return p.now }
	p.open(t)
	return p
}

func onePublishedPage(t *testing.T, p *pair, want string, written int) {
	t.Helper()
	var reads []string
	p.h.hook = func(n int, q history.HistoryQuery, page *history.HistoryPage) error {
		reads = append(reads, q.Before)
		return nil
	}
	_, do := New(p.h)
	prog := interceptProgram{runProgram(t), func(op *engineOp) {
		if op.Op == "commit" && len(reads) == 2 {
			p.h.config.Enabled = false
		}
	}}
	if err := do(t.Context(), prog, nil); !errors.Is(err, history.ErrHistoryNotApproved) {
		t.Fatal("disable", err)
	}
	st := p.state(t, "a")
	if len(reads) != 2 || reads[0] != want || st.Written != written || st.Read != written || st.Cursor != fmt.Sprint(33-written) || st.Filter == nil || len(st.Filter.Ring) != 5 {
		t.Fatal("handoff", reads, st)
	}
	p.kept(t, "a", pairSpan(int64(33-written), 32))
	t.Logf("new: reads=%q archived=%d cursor=%s ring=%d", reads, st.Written, st.Cursor, len(st.Filter.Ring))
}
func TestEngineBridgeDowngrade(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: []*pairChat{pairWhole("a", 33)}, limit: 10})
	dir := p.dir
	onePublishedPage(t, openTransition(t, dir, false), "", 10)
	onePublishedPage(t, openTransition(t, dir, false), "23", 20)
	p = openTransition(t, dir, false)
	p.run(t)
	p.done(t, "a")
	p.kept(t, "a", pairSpan(0, 32))
	if p.h.pages != 2 || p.state(t, "a").Read != 33 {
		t.Fatal(p.h.pages, p.state(t, "a"))
	}
}
func TestEngineBridgeParity(t *testing.T) {
	for _, search := range []bool{true, false} {
		t.Run(fmt.Sprintf("search-%t", search), func(t *testing.T) {
			p := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: []*pairChat{pairWhole("a", 33)}, limit: 10, searches: search})
			p = openTransition(t, p.dir, search)
			var before []string
			p.h.hook = func(_ int, q history.HistoryQuery, pg *history.HistoryPage) error {
				before = append(before, q.Before)
				return nil
			}
			p.run(t)
			p.done(t, "a")
			p.kept(t, "a", pairSpan(0, 32))
			st := p.state(t, "a")
			if !slices.Equal(before, []string{"", "23", "13", "3"}) || st.Read != 33 || st.Written != 33 || st.Deferred != 0 || st.Cursor != "" {
				t.Fatal(before, st)
			}
			if _, stop := p.h.assets.ReadStop(); stop {
				t.Fatal("unexpected stop")
			}
			if search {
				c, err := loadHistoryAnchors(p.dir, "source0")
				if err != nil || !c.Done || len(c.Years) == 0 || len(c.Anchors) != 0 {
					t.Fatal(c, err)
				}
			}
			t.Logf("before=%q read=%d written=%d cursor=%q stop=false searches=%d", before, st.Read, st.Written, st.Cursor, p.h.searched)
		})
	}
}

type lostAnswer struct {
	assistantwire.KBHistoryAssets
	cancel context.CancelFunc
	search bool
}

func (a *lostAnswer) CommitPage(ctx context.Context, p assistantwire.KBHistoryCommit) error {
	err := a.KBHistoryAssets.CommitPage(ctx, p)
	if err == nil && a.cancel != nil {
		lost := len(p.Messages) > 0 && !a.search
		if a.search && p.SaveSource != nil {
			c, err := loadHistoryAnchors(a.DataDir(), "source0")
			lost = err == nil && len(c.Anchors) > 0
		}
		if lost {
			a.cancel()
			a.cancel = nil
		}
	}
	return err
}
func TestEngineBridgeReplay(t *testing.T) {
	for _, search := range []bool{false, true} {
		t.Run(fmt.Sprintf("after-search-%v", search), func(t *testing.T) {
			p := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: []*pairChat{pairWhole("a", 33)}, limit: 10, searches: search})
			p = openTransition(t, p.dir, search)
			h := p.h
			if search {
				c := h.chats[0]
				c.hits = []pairHit{{pos: 20, at: c.rows[20].at, mine: true}}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a := &lostAnswer{h.assets, cancel, search}
			h.assets = a
			_, do := New(h)
			_ = do(ctx, runProgram(t), nil)
			if a.cancel != nil {
				t.Fatal("did not reach commit")
			}
			n := h.pages
			p.open(t)
			if search {
				h.refuse = func(q history.HistoryAnchorsQuery) error {
					at := h.chats[0].hits[0].at
					if !at.Before(q.Since) && !at.After(q.Until) {
						t.Fatal("replayed saved search")
					}
					return nil
				}
			}
			p.run(t)
			p.done(t, "a")
			p.kept(t, "a", pairSpan(0, 32))
			if !search && (n != 1 || h.pages != 4) {
				t.Fatal("page replayed", n, h.pages)
			}
			if _, err := os.Stat(filepath.Join(historyDir(p.dir), "STOP")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		})
	}
}
