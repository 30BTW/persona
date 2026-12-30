package historyadapt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type calendarAssets struct {
	assistantwire.KBHistoryAssets
	shift time.Duration
}

func (a *calendarAssets) CutoffFor(days int) time.Time {
	return a.KBHistoryAssets.CutoffFor(days).Add(a.shift)
}

func TestHistoryNewDay(t *testing.T) {
	for _, search := range []bool{false, true} {
		t.Run(fmt.Sprint("search=", search), func(t *testing.T) {
			p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "group", true)}, searches: search})
			approvePair(t, p, 1)
			a := &calendarAssets{KBHistoryAssets: p.h.assets}
			p.h.assets = a

			old := a.CutoffFor(1)
			cfg := &p.h.config.Sources[0]
			cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
			cfg.QuietPeriodsPerDay = &history.KBRange{0, 0}
			prog := interceptProgram{runProgram(t), func(op *engineOp) {
				if p.h.pages+p.h.searched == 1 && (op.Op == "commit" || op.Op == "stageHits") {
					a.shift = 24 * time.Hour
				}
			}}
			_, dispatch := New(p.h)
			err := dispatch(t.Context(), prog, nil)
			if err == nil || a.shift == 0 || p.h.pages+p.h.searched != 1 {
				t.Fatal("stale step after midnight", err, p.h.pages, p.h.searched)
			}
			if st, _, _ := a.HistoryState("source0-a"); st.Written != 0 || st.Read != 0 || st.Cursor != "" {
				t.Fatal("stale checkpoint", st)
			}
			if !a.CutoffFor(1).After(old) {
				t.Fatal("cutoff unchanged")
			}
			if cache, err := loadHistoryAnchors(p.dir, "source0"); err != nil || cache.Done || len(cache.Anchors) > 0 {
				t.Fatal("stale hits", err)
			}
			if err := dispatch(t.Context(), runProgram(t), nil); err != nil {
				t.Fatal("restart", err)
			}
		})
	}
}
func TestHistoryMissingSearchSource(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "dm", true)}, limit: 1})
	approvePair(t, p, 1)
	p.run(t)
	h := &continuityFeed{pairSource: p.h}
	h.searches = true
	h.chats[0].hits = append(h.chats[0].hits, h.chats[0].hits[0])

	cfg := &h.config.Sources[0]
	cfg.PageLimit = 1
	_, dispatch := New(h)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	saved := false
	probe := interceptProgram{runProgram(t), func(op *engineOp) {
		if saved {
			cancel()
			return
		}
		if op.Op == "saveIndex" && h.searched == 1 {
			saved = true
		}
	}}
	_ = dispatch(ctx, probe, nil)
	cache, err := loadHistoryAnchors(p.dir, "source0")
	if err != nil || !saved || cache.Done || len(cache.Years) == 0 || cache.Years[0].Periods[0].Cursor == "" {
		t.Fatal("missing live cursor", saved, h.searched, err)
	}
	controls := &controls{host: h}
	prog := runProgram(t)
	h.missing = true
	for _, err := range []error{nil, errors.New("listing offline")} {
		h.listErr = err
		job := controls.JobSnapshots(t.Context(), prog)[0]
		text := controls.historyStatusText(t.Context(), prog, h.assets, "source0", false)
		if job.State != "unavailable" || !strings.Contains(text, i18n.T("en", "assistant-kb_history.state_unavailable")) {
			t.Error("missing source", job.State, text)
		}
	}
	h.missing, h.searches, h.listErr = false, false, nil
	if job := controls.JobSnapshots(t.Context(), prog)[0]; job.State != "running" {
		t.Fatal("saved cursor still pending without search capability", job.State)
	}
	state := p.state(t, "a")
	state.State = history.HistoryRunning
	if err := seedHistory(t, h.assets.DataDir(), "source0-a", state); err != nil {
		t.Fatal(err)
	}
	h.missing = true
	if job := controls.JobSnapshots(t.Context(), prog)[0]; job.State != "unavailable" {
		t.Fatal("missing source with unfinished chat", job.State)
	}
}

func TestHistoryWholeChatYear(t *testing.T) {
	a := datedChat("a", "dm", true)
	a.hits = append(a.hits, a.hits[0])
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{a, datedChat("b", "group", false)}, limit: 1, searches: true})
	approvePair(t, p, 1)

	p.h.config.Sources[0].PageLimit = 1
	p.run(t)
	cache, err := loadHistoryAnchors(p.dir, "source0")
	if err != nil || p.h.searched < 2 || len(cache.Years) == 0 || cache.Years[0].Hits != 1 || len(cache.Anchors) != 1 {
		t.Fatal("missing or repeated annual hit", p.h.searched, err)
	}
	p.done(t, "a", "b")
	if p.h.perChat["b"] != 0 {
		t.Fatal("reread empty group", p.h.perChat)
	}
}
