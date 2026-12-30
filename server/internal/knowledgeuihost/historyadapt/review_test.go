package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

type pageHost struct {
	knowledgeuihost.Host
	config       *history.KBHistory
	assets       assistantwire.KBHistoryAssets
	answer       history.HistoryPage
	readErr      error
	searchErr    error
	zone         *time.Location
	logs         int
	waiting      int64
	util         int
	saturated    int64
	fill         string
	hits         history.HistoryAnchors
	raw          history.HistoryQuery
	search       history.HistoryAnchorsQuery
	beforeReturn func()
}

func (h *pageHost) History(context.Context) *history.KBHistory { return h.config }
func (h *pageHost) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return h.assets, nil
}
func (h *pageHost) HistoryPage(_ context.Context, _ string, q history.HistoryQuery) (history.HistoryPage, error) {
	h.raw = q
	if h.beforeReturn != nil {
		h.beforeReturn()
	}
	return h.answer, h.readErr
}
func (h *pageHost) HistoryAnchors(_ context.Context, _ string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	h.search = q
	if h.beforeReturn != nil {
		h.beforeReturn()
	}
	return h.hits, h.searchErr
}

type stepFixture struct {
	h          *pageHost
	store      *kb.Store
	now        time.Time
	owner      string
	generation int
	final      func()
}

func newStepFixture(t *testing.T, kind string, extra ...history.HistoryChat) *stepFixture {
	t.Helper()
	return newStepWithSelection(t, nil, kind, extra...)
}

func newStepWithSelection(t *testing.T, selection func() *kb.Selection, kind string, extra ...history.HistoryChat) *stepFixture {
	t.Helper()
	ctx := t.Context()
	s, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	no := false
	cfg := history.KBHistorySource{Name: "private-source", NeedsSearchIndex: &no, Profile: "local", PageLimit: 12, RunLast: []string{"raw-thread", "private-name"}}
	h := newPageHost(s, &history.KBHistory{Enabled: true, Sources: []history.KBHistorySource{cfg}}, selection)
	a := h.assets
	f := &stepFixture{h: h, store: s, owner: "private-account", generation: 1, now: time.Now().UTC().Truncate(time.Second)}
	p, _, err := a.LoadPlan(cfg.Name)
	if err != nil {
		t.Fatal(err)
	}
	chats := append([]history.HistoryChat{{ID: "raw-thread", Kind: kind, Name: "private-name", Estimate: 37}}, extra...)
	if err := p.Regenerate(chats, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Approve(f.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Handoff(ctx, cfg.Name, f.owner, false, p.ApprovedAt(), a.HistoryRevision()); err != nil || !ok {
		t.Fatal("initial handoff", err)
	}
	h.answer = history.HistoryPage{More: true, Older: "raw-cursor", Messages: []history.SourceMessage{{ID: "private-id", At: f.now.Add(-time.Minute), Text: "private-body", SenderName: "private-sender", Media: []string{"private-media"}}}}
	return f
}

func newPageHost(s *kb.Store, config *history.KBHistory, selection func() *kb.Selection) *pageHost {
	h := &pageHost{config: config, zone: time.UTC}
	h.assets = (&kb.Engine{Store: s, ConsentSelection: selection}).HistoryAssets(func(_ context.Context, _ string, media bool) bool {
		return h.config.Enabled && (!media || h.config.Sources[0].Media.Allows())
	})
	return h
}

func (f *stepFixture) bind() func(func() error) error {
	owner, generation := f.owner, f.generation
	return func(fn func() error) error {
		if fn != nil && f.final != nil {
			f.final()
		}
		// As in Installation.BindMessaging, only preflight can call GET me.
		// The publication callback holds the local generation locks.
		if fn == nil && f.owner != owner || f.generation != generation {
			return errors.New("no longer active")
		}
		if fn == nil {
			return nil
		}
		return fn()
	}
}

func (h *pageHost) Lang(context.Context) i18n.Lang { return "en" }
func (h *pageHost) Archives(context.Context) ([]history.ArchiveSource, error) {
	return []history.ArchiveSource{{ID: "private-source", History: true, Media: true}}, nil
}

func TestStepHandoffReview(t *testing.T) {
	f := newStepFixture(t, "dm")
	ctx := t.Context()
	a := f.h.assets
	if err := a.WriteStop(assistantwire.KBHistoryStop{Code: "asked"}); err != nil {
		t.Fatal(err)
	}
	// No previous approval for delegation with media access.
	s := stepReview{}
	var resumes int
	display := false
	tool := func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		if name == "kb_history_resume" {
			resumes++
			return "owner action", nil
		}
		if !display {
			return i18n.T("en", "assistant-kb_history.selection_unavailable"), nil
		}
		return (&controls{host: f.h}).ownerTool(ctx, nil, name, args)
	}
	call := func(name string) string {
		text, err := s.review(ctx, f.h, tool, name, json.RawMessage(`{"source":"private-source"}`), func(context.Context, string) (string, func(func() error) error, error) {
			return f.owner, f.bind(), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	disclosure := i18n.T("en", "assistant-kb_history.step_review")
	ctx = reviewContext(ctx, "unavailable", 1)
	if strings.Contains(call("kb_history_plan"), disclosure) || len(s.shown) != 0 {
		t.Fatal("a tool reply without a plan counted as a disclosure")
	}
	display = true
	ctx = reviewContext(ctx, "one", 1)
	if call("kb_history_resume") != disclosure || resumes != 0 {
		t.Fatal("resume silently approved delegation")
	}
	if !strings.Contains(call("kb_history_plan"), disclosure) {
		t.Fatal("plan omitted disclosure")
	}
	if ok, _ := a.Handoff(ctx, "private-source", f.owner, true, nil, 0); ok {
		t.Fatal("listing approved delegation")
	}
	if call("kb_history_resume") != disclosure || resumes != 0 {
		t.Fatal("same turn confirmed handoff")
	}
	ctx = t.Context()
	if call("kb_history_resume") != disclosure {
		t.Fatal("unverified caller confirmed handoff")
	}
	for _, other := range []knowledgeuihost.ReviewTurn{
		knowledgeuihost.NewReviewTurn("m", "s", "one", 2),
		knowledgeuihost.NewReviewTurn("m", "other", "two", 2),
		knowledgeuihost.NewReviewTurn("other", "s", "two", 2),
		knowledgeuihost.NewReviewTurn("m", "s", "two", 1),
	} {
		ctx = context.WithValue(t.Context(), knowledgeuihost.ReviewTurn{}, other)
		if call("kb_history_resume") != disclosure {
			t.Fatal("unrelated turn confirmed", other)
		}
	}
	ctx = reviewContext(ctx, "other", 2)
	if call("kb_history_resume") != i18n.T("en", "assistant-kb_history.step_confirmed") || resumes != 0 {
		t.Fatal("confirmation ran importer")
	}
	if _, stop := a.ReadStop(); !stop {
		t.Fatal("confirmation cleared stop")
	}
	if strings.Contains(call("kb_history_plan"), disclosure) {
		t.Fatal("asked again after confirmation")
	}
	if call("kb_history_resume") != "owner action" || resumes != 1 {
		t.Fatal("explicit resume was lost")
	}
}
func (h *pageHost) Location(context.Context) *time.Location { return h.zone }
func (h *pageHost) Logf(string, ...any)                     { h.logs++ }
func (h *pageHost) HostPressure(context.Context) (int64, int, int64, int64, int64) {
	return h.waiting, h.util, h.saturated, 0, 0
}
func (h *pageHost) HistorySettings(context.Context) *history.KBHistory { return h.config }
func (h *pageHost) Wake()                                              {}
