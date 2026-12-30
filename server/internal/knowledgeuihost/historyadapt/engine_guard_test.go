package historyadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

type gatedProgram struct {
	*pairProgram
	generation int
	owner      string
}

func (p *gatedProgram) BindMessaging(_ context.Context, _ string) (string, func(func() error) error, error) {
	before := p.generation
	return p.owner, func(fn func() error) error {
		if p.generation != before {
			return history.ErrHistoryNotApproved
		}
		if fn != nil {
			return fn()
		}
		return nil
	}, nil
}

type alteredReply struct {
	*gatedProgram
	change func(*engineOp) error
}

func (s alteredReply) CallJSON(ctx context.Context, method, path string, data json.RawMessage, lang string, out any) (string, error) {
	kind, err := s.pairProgram.CallJSON(ctx, method, path, data, lang, out)
	if err != nil {
		return kind, err
	}
	raw := out.(*json.RawMessage)
	var op engineOp
	if err := json.Unmarshal(*raw, &op); err != nil {
		return kind, err
	}
	if err := s.change(&op); err != nil {
		return kind, err
	}
	*raw, err = json.Marshal(op)
	return kind, err
}
func TestEngineBridgeAuthority(t *testing.T) {
	for _, kind := range []string{"other account", "replacement", "version", "out of order", "stale round", "out of range", "after STOP", "other chat", "extra field", "duplicate", "wrong case", "trailing"} {
		t.Run(kind, func(t *testing.T) {
			p, h := directHistory(t, 33, "a", "b")
			g := &gatedProgram{runProgram(t), 1, "owner"}
			if kind == "other account" {
				g.owner = "other"
			}
			bad := false
			prog := alteredReply{g, func(op *engineOp) error {
				if bad {
					return nil
				}
				if kind == "version" {
					op.V--
					bad = true
				}
				if kind == "stale round" {
					op.Round = "old"
					bad = true
				}
				if kind == "out of order" {
					op.Seq++
					bad = true
				}
				if op.Op != "page" && op.Op != "commit" {
					return nil
				}
				if op.Op == "page" {
					switch kind {
					case "extra field":
						op.Args = append([]byte(`{"other":1,`), op.Args[1:]...)
					case "duplicate":
						op.Args = append([]byte(`{"Source":"bad",`), op.Args[1:]...)
					case "wrong case":
						op.Args = bytes.ReplaceAll(op.Args, []byte("Source"), []byte("source"))
					case "trailing":
						op.Args = append(op.Args, []byte("{}")...)
					case "other chat":
						var q struct {
							Source string
							Query  history.HistoryQuery
						}
						_ = json.Unmarshal(op.Args, &q)
						q.Query.Chat = "another"
						op.Args, _ = json.Marshal(q)
					case "out of range":
						var q struct {
							Source string
							Query  history.HistoryQuery
						}
						_ = json.Unmarshal(op.Args, &q)
						q.Query.Before = "unknown-page-token"
						op.Args, _ = json.Marshal(q)
					default:
						return nil
					}
				} else {
					switch kind {
					case "replacement":
						g.generation++
					case "after STOP":
						if err := h.assets.WriteStop(history.KBHistoryStop{By: "tool", Code: "asked"}); err != nil {
							t.Fatal(err)
						}
					default:
						return nil
					}
				}
				bad = true
				return nil
			}}
			_, do := New(h)
			err := do(t.Context(), prog, nil)
			if kind != "other account" && (!bad || err == nil) {
				t.Fatal("invalid reply did not stop", bad, err)
			}
			expected := 0
			if kind == "replacement" || kind == "after STOP" {
				expected = 1
			}
			if h.pages != expected || h.searched != 0 {
				t.Fatal("unexpected reads", h.pages, h.searched)
			}
			for _, id := range []string{"a", "b"} {
				if st, _, _ := p.h.assets.HistoryState("source0-" + id); st.Read != 0 || st.Written != 0 || p.h.assets.HasArchive("source0-"+id) {
					t.Fatal("published", st)
				}
			}
		})
	}
}
func TestScheduledHistoryResumesExistingAssets(t *testing.T) {
	p, h := directHistory(t, 1, "a")
	cache := anchorJournalTestCache()
	cache.Source = "source0"
	save := func() {
		if err := saveHistoryAnchors(p.dir, "source0", cache, p.now); err != nil {
			t.Fatal(err)
		}
	}
	save()
	cache.Years[0].Periods[0].Cursor = "prior-page"
	aggregateHistoryAnchorYear(&cache.Years[0])
	cache.addAnchor(history.HistoryAnchor{Chat: "g", Position: "43", At: cache.Anchors[0].At, Mine: true})
	save()
	if cache.Format != historyAnchorFormat || cache.appendBytes == 0 {
		t.Fatal("missing delta")
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	path := filepath.Join(historyDir(p.dir), "plan-source0.json")
	idx := historyAnchorsPath(p.dir, "source0")
	before, old := read(path), read(idx)
	for _, bad := range []int{-1, 1, 0, 2} {
		c := &controls{host: h}
		g := &gatedProgram{runProgram(t), 1, "owner"}
		prog := alteredReply{g, func(op *engineOp) error {
			if bad == 2 {
				return errors.New("offline")
			}
			op.Seq = bad
			if bad == 0 {
				op.Round = ""
			}
			return nil
		}}
		if err := c.dispatch(t.Context(), prog, nil); err == nil || h.pages != 0 || c.busy(p.dir) {
			t.Fatal("invalid schedule", err, bad)
		}
	}
	for range 2 {
		_, do := New(h)
		if err := do(t.Context(), runProgram(t), nil); err != nil {
			t.Fatal(err)
		}
		if h.pages != 1 || p.state(t, "a").Written != 1 || !bytes.Equal(before, read(path)) || !bytes.Equal(old, read(idx)) {
			t.Fatal("changed plan or repeated import")
		}
		got, err := loadHistoryAnchors(p.dir, "source0")
		if err != nil {
			t.Fatal(err)
		}
		assertAnchorStateEqual(t, got, cache)
	}
}

type unavailableListing struct {
	*continuityFeed
	sel     *kb.Selection
	notices int
}

func (h *unavailableListing) Notify(context.Context, string, string) { h.notices++ }

func (h unavailableListing) HistoryChats(context.Context, string) ([]history.HistoryChat, error) {
	*h.sel = kb.KeepEverything()
	return []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "next", Kind: "group"}}, nil
}
func TestReviewUnavailableLeavesPlanUntouched(t *testing.T) {
	p, _ := directHistory(t, 3, "a")
	h := &unavailableListing{continuityFeed: &continuityFeed{pairSource: p.h}, sel: p.sel}
	initial := *p.sel
	path := filepath.Join(historyDir(p.dir), "plan-source0.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &controls{host: h}
	got, err := c.Call(t.Context(), runProgram(t), "kb_history_plan", []byte(`{"source":"source0"}`))
	if err != nil || !strings.Contains(got, i18n.T(i18n.En, "assistant-kb_history.selection_unavailable")) {
		t.Fatal(got, err)
	}
	// Now lose selection while the running program is reporting a discovery.
	*p.sel = initial
	h.searches = true
	r, g := openEvidence(t, p)
	r.ctl = c
	if err := r.openIndex(g, false); err != nil {
		t.Fatal(err)
	}
	g.index.store.addAnchor(history.HistoryAnchor{Chat: "next", Position: "1", Mine: true})
	ref := g.alias("chat:next")
	*p.sel = kb.KeepEverything()
	args, _ := json.Marshal(map[string]any{"Source": g.ref, "Chats": []string{ref}})
	if _, err := r.answer(engineOp{Op: "addUnlisted", Args: args}); !errors.Is(err, history.ErrHistorySelectionUnavailable) {
		t.Fatal(err)
	}
	if _, stopped := h.assets.ReadStop(); stopped || h.notices != 0 {
		t.Fatal("stopped")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("listing changed", err)
	}
}

func TestWholeWritesBeforeResumingJournalMonth(t *testing.T) {
	p, h := directHistory(t, 45, "a")
	h.searches = true
	h.hook = nil
	h.limit = 15
	cfg := &h.config.Sources[0]
	cfg.PageLimit = 15
	cfg.SwitchChatPages = &history.KBRange{1, 1}
	store, err := kb.NewStore(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.CloseArchive()
	h.assets = (&kb.Engine{Store: store, TextDays: 3650, ConsentSelection: func() *kb.Selection { return p.sel }}).HistoryAssets(func(context.Context, string, bool) bool { return true })
	p.horizon(t, 730)
	cut := h.assets.CutoffFor(h.assets.Selection().Need("source0", history.HistoryChat{Kind: "unlisted"}).Days)
	cache := &historyAnchorsCache{Source: "source0", Since: cut}
	for year := p.now.In(pairZone).Year(); year >= cut.In(pairZone).Year(); year-- {
		y := historyAnchorYear{Year: year, Since: time.Date(year, 1, 1, 0, 0, 0, 0, pairZone).UTC(), Until: time.Date(year+1, 1, 1, 0, 0, 0, 0, pairZone).UTC().Add(-time.Second)}
		if y.Since.Before(cut) {
			y.Since = cut
		}
		if y.Until.After(p.now) {
			y.Until = p.now
		}
		for m := 12; m > 0; m-- {
			from := time.Date(year, time.Month(m), 1, 0, 0, 0, 0, pairZone)
			end := from.AddDate(0, 1, 0).Add(-time.Second)
			if from.After(y.Until) || end.Before(y.Since) {
				continue
			}
			if from.Before(y.Since) {
				from = y.Since
			}
			if end.After(y.Until) {
				end = y.Until
			}
			y.Periods = append(y.Periods, historyAnchorPeriod{Since: from.UTC(), Until: end.UTC(), Done: true})
		}
		aggregateHistoryAnchorYear(&y)
		cache.Years = append(cache.Years, y)
	}
	y := &cache.Years[1]
	month := &y.Periods[4]
	month.Done = false
	aggregateHistoryAnchorYear(y)
	save := func() {
		if err := saveHistoryAnchors(p.dir, "source0", cache, p.now); err != nil {
			t.Fatal(err)
		}
	}
	save()
	month.Cursor = "resume-month"
	month.Hits = 1
	cache.addAnchor(history.HistoryAnchor{Chat: "a", Position: "8", At: month.Since, Mine: true})
	aggregateHistoryAnchorYear(y)
	save()
	if cache.Format != historyAnchorFormat || cache.appendBytes == 0 {
		t.Fatal("missing delta")
	}
	h.refuse = func(q history.HistoryAnchorsQuery) error {
		if !q.Since.Equal(month.Since) || !q.Until.Equal(month.Until) || q.Cursor != "resume-month" || p.state(t, "a").Cursor != "30" {
			t.Fatal("missed delta", q)
		}
		p.kept(t, "a", pairSpan(30, 44))
		return nil
	}
	p.accelerate(t)
	got, err := loadHistoryAnchors(p.dir, "source0")
	if err != nil || got.Format != historyAnchorFormat || !got.Done || len(got.Anchors) != 1 || got.Years[1].Hits != 1 || h.searched != 1 {
		t.Fatal(got, err, h.searched)
	}
	p.kept(t, "a", pairSpan(0, 44))
}
