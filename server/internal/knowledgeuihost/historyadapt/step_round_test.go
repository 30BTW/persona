package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"pgregory.net/rapid"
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
	r          *stepRound
	c          *boundChat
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
	if ok, err := a.Handoff(ctx, cfg.Name, f.owner, false, p.ApprovedAt()); err != nil || !ok {
		t.Fatal("initial handoff", err)
	}
	r := &stepRound{host: h, assets: a, id: "round", revision: a.HistoryRevision(), chats: map[string]*boundChat{}}
	if err := r.offer(ctx, history.ArchiveSource{ID: cfg.Name, History: true, HistoryAnchors: true, HistoryLocalAnchors: true, HistoryPageLimit: 10}, cfg, p, f.owner, f.bind()); err != nil {
		t.Fatal(err)
	}
	f.r, f.c = r, r.sources[0].chats[0]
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

func (f *stepFixture) send(ctx context.Context, op stepResponse) error {
	op.Round, op.Version = f.r.id, stepVersion
	raw, err := json.Marshal(op)
	if err != nil {
		return err
	}
	_, err = f.r.accept(ctx, raw, f.now)
	return err
}
func (f *stepFixture) issue(t *testing.T) stepResponse {
	t.Helper()
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref, Before: f.c.view.Before}); err != nil {
		t.Fatal(err)
	}
	page := f.r.pending.view
	return stepResponse{Op: "commit", Page: page.Ref, Keep: []string{page.Messages[0].Ref}}
}

func TestStepRoundKeepsRawDataLocal(t *testing.T) {
	f := newStepFixture(t, "dm")
	ctx := t.Context()
	for _, bad := range []stepResponse{
		{Op: "read", Chat: "raw-thread"}, {Op: "read", Chat: f.c.view.Ref, Before: "raw-cursor"},
		{Op: "read", Chat: f.c.view.Ref, Limit: 11}, {Op: "read", Chat: f.c.view.Ref, Limit: -1},
	} {
		if f.send(ctx, bad) == nil || f.h.raw.Chat != "" {
			t.Fatal("issued unauthorized read")
		}
	}
	op := f.issue(t)
	req, err := f.r.request(ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(req)
	if err != nil || strings.Contains(string(raw), "raw-") || strings.Contains(string(raw), "private-") || strings.Contains(string(raw), f.store.Dir) {
		t.Fatal("request disclosed a host field", err)
	}
	if req.Page.Direction != "" || req.Page.Position != nil || f.h.raw.Chat != "raw-thread" || req.Sources[0].Settings.RunLast[0] != f.c.view.Ref {
		t.Fatal("wrong chat")
	}
	if f.send(ctx, stepResponse{Op: "done"}) == nil {
		t.Fatal("discarded a pending page")
	}
	if err := f.send(ctx, op); err != nil {
		t.Fatal(err)
	}
	st, exists, err := f.store.HistoryState(f.c.id)
	if err != nil || !exists || st.Cursor != "raw-cursor" || st.Written != 1 || st.Read != 1 {
		t.Fatalf("bad checkpoint %+v %v", st, err)
	}
	if f.send(ctx, op) == nil {
		t.Fatal("accepted replay")
	}
	f.h.answer = history.HistoryPage{}
	if err := f.send(ctx, stepResponse{Op: "read", Chat: f.c.view.Ref, Before: req.Page.Next}); err != nil || f.h.raw.Before != "raw-cursor" {
		t.Fatal("lost boundary", err)
	}
	if err := f.send(ctx, stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Finish: true}); err != nil {
		t.Fatal(err)
	}
	if f.c.previous.State != history.HistoryDone || f.c.previous.Written != 1 {
		t.Fatal("lost progress")
	}
}

func TestStepRetiredPage(t *testing.T) {
	for _, reason := range []string{"switch account", "disable", "revoke", "restart", "replace during publication", "replace during read", "account during read", "other writer", "selection edit"} {
		t.Run(reason, func(t *testing.T) {
			f := newStepFixture(t, "dm")
			if reason == "replace during read" {
				f.h.beforeReturn = func() { f.generation++ }
				if f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}) == nil || f.r.pending != nil {
					t.Fatal("accepted stale source page")
				}
				return
			}
			if reason == "account during read" {
				// A silent account change has no local generation signal.
				// Only the last GET me can detect it.
				f.h.beforeReturn = func() { f.owner = "replacement" }
			}
			op := f.issue(t)
			switch reason {
			case "switch account":
				f.owner = "replacement"
			case "disable":
				f.h.config.Enabled = false
			case "restart":
				f.generation++
			case "replace during publication":
				f.final = func() { f.generation++ }
			case "revoke":
				if err := f.h.assets.WriteStop(assistantwire.KBHistoryStop{Code: "asked"}); err != nil {
					t.Fatal(err)
				}
				if err := f.h.assets.RemoveStop(); err != nil {
					t.Fatal(err)
				}
			case "selection edit":
				f.store.ChangeHistoryConsent()()
			case "other writer":
				next := f.c.checkpoint().Next
				next.Read = 17
				if err := f.h.assets.PutHistoryState(f.c.id, next); err != nil {
					t.Fatal(err)
				}
			}
			if f.send(t.Context(), op) == nil {
				t.Fatal("retired page committed")
			}
			if _, ok := f.store.Chat(f.c.id); ok {
				t.Fatal("stale body")
			}
			st, ok, err := f.store.HistoryState(f.c.id)
			if err != nil || ok != (reason == "other writer") || ok && st.Read != 17 {
				t.Fatal("changed prior checkpoint", err)
			}
		})
	}
}

func TestStepAccountDuringGrantRead(t *testing.T) {
	for _, action := range []string{"read", "commit"} {
		t.Run(action, func(t *testing.T) {
			f := newStepFixture(t, "dm")
			ctx := t.Context()
			reads := 0
			e := &kb.Engine{Store: f.store, ConsentSelection: func() *kb.Selection {
				reads++
				// Commit first evaluates the messages, then checks the grant
				// again after any downloads. Switch during the latter check.
				if action == "read" || reads > 1 {
					f.owner = "replacement"
				}
				sel := kb.Defaults()
				return &sel
			}}
			a := e.HistoryAssets(func(context.Context, string, bool) bool { return true })
			if action == "read" {
				f.r.assets = a
				err := f.send(ctx, stepResponse{Op: "read", Chat: f.c.view.Ref})
				if err == nil || f.h.raw.Chat != "" {
					t.Fatal("source was read from a changed account")
				}
				return
			}
			op := f.issue(t)
			page, err := f.r.pending.prove(op)
			if err != nil {
				t.Fatal(err)
			}
			page.Owner, page.Revision, page.Fence = f.owner, f.r.revision, f.c.source.fence
			if err := a.CommitPage(ctx, page); err == nil {
				t.Fatal("accepted an account retired during authorization")
			}
			if _, ok, err := a.HistoryState(f.c.id); ok || err != nil || a.HasArchive(f.c.id) {
				t.Fatal("account switch wrote a body or checkpoint", err)
			}
		})
	}
}

func TestStepCompetingPublications(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		transition := rapid.SampledFrom([]string{"none", "stop and resume", "account", "generation", "selection"}).Draw(rt, "during identity lookup")
		replay := rapid.Bool().Draw(rt, "body already durable")
		f := newStepFixture(t, "dm")
		ctx, a := t.Context(), f.h.assets
		op := f.issue(t)
		page, err := f.r.pending.prove(op)
		if err != nil {
			rt.Fatal(err)
		}
		page.Owner, page.Revision = f.owner, f.r.revision
		if replay {
			if n, err := a.WriteHistory(ctx, page.Read, page.Messages, page.Window); err != nil || n != 1 {
				rt.Fatal("archive before checkpoint", n, err)
			}
		}
		change := sync.OnceValue(func() error {
			switch transition {
			case "stop and resume":
				if err := a.WriteStop(assistantwire.KBHistoryStop{Code: "asked"}); err != nil {
					return err
				}
				return a.RemoveStop()
			case "account":
				f.owner = "replacement"
			case "generation":
				f.generation++
			case "selection":
				f.store.ChangeHistoryConsent()()
			}
			return nil
		})
		page.Fence = func(fn func() error) error {
			if fn == nil {
				if err := change(); err != nil {
					return err
				}
			}
			return f.c.source.fence(fn)
		}
		// Both attempts use the same observed checkpoint. Neither can
		// inherit a later approval, even if STOP has already disappeared.
		var writers sync.WaitGroup
		var results [2]error
		for i := range results {
			writers.Go(func() { results[i] = a.CommitPage(ctx, page) })
		}
		writers.Wait()
		if err := change(); err != nil {
			rt.Fatal(err)
		}
		want := transition == "none"
		st, ok, err := a.HistoryState(f.c.id)
		if err != nil || ok != want || (results[0] == nil || results[1] == nil) != want || results[0] == nil && results[1] == nil {
			rt.Fatal("unexpected publication", results, ok, err)
		}
		if ok && (st.Cursor != "raw-cursor" || st.Read != 1 || st.Written != 0 && replay || st.Written != 1 && !replay) {
			rt.Fatal("incorrect checkpoint")
		}
		chat, found := f.store.Chat(f.c.id)
		if found != (replay || want) || found && (chat.Messages != 1 || chat.Pending != 0) {
			rt.Fatal("lost or duplicated the body")
		}
	})
}

func TestStepWaitPreservesCursor(t *testing.T) {
	f := newStepFixture(t, "dm")
	if err := f.send(t.Context(), f.issue(t)); err != nil {
		t.Fatal(err)
	}
	f.h.answer = history.HistoryPage{Deferred: true, DeferredReason: "private-details", Retry: true, Remaining: 3}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref, Before: f.c.view.Before}); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	if p.Reason != "" || f.send(t.Context(), stepResponse{Op: "commit", Page: p.Ref, Finish: true}) == nil {
		t.Fatal("accepted deferred finish")
	}
	wake := f.now.Add(time.Hour)
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: p.Ref, UntilWait: wake}); err != nil {
		t.Fatal(err)
	}
	if st := f.c.previous; st.Read != 1 || st.Written != 1 || st.Cursor != "raw-cursor" || !st.RetryAt.Equal(wake) || st.Retries != 1 {
		t.Fatal("wait changed progress")
	}
}

func TestStepAnchorPaging(t *testing.T) {
	f := newStepFixture(t, "group")
	c := f.c
	q := stepResponse{Op: "anchors", Source: c.source.view.Ref, Since: c.view.Cutoff, Until: f.now}
	f.h.hits = history.HistoryAnchors{More: true, Next: "secret", Anchors: []history.HistoryAnchor{{Chat: "raw-thread", Position: "55", Mine: true, At: f.now}}}
	if err := f.send(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	if p.Next == "secret" || p.Next == "" {
		t.Fatal("raw next")
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: p.Ref}); err != nil {
		t.Fatal(err)
	}
	q.Before = "secret"
	if f.send(t.Context(), q) == nil {
		t.Fatal("raw cursor accepted")
	}
	q.Before = p.Next
	q.Since = q.Since.Add(time.Second)
	if f.send(t.Context(), q) == nil {
		t.Fatal("mismatched window")
	}
	q.Since = c.view.Cutoff
	f.h.hits = history.HistoryAnchors{}
	if err := f.send(t.Context(), q); err != nil || f.h.search.Cursor != "secret" {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil || !c.complete() {
		t.Fatal("missing search proof", err)
	}
	rapid.Check(t, func(rt *rapid.T) {
		pos := rapid.Int64Range(0, 200).Draw(rt, "position")
		_, err := c.query(stepResponse{Position: &pos, Direction: "around"})
		if (err == nil) != (max(55-pos, pos-55) <= int64(c.view.Plan.Context)) {
			rt.Fatal("escaped approved window")
		}
	})
}

func (h *pageHost) Lang(context.Context) i18n.Lang { return "en" }
func (h *pageHost) Archives(context.Context) ([]history.ArchiveSource, error) {
	return []history.ArchiveSource{{ID: "private-source", History: true, Media: true}}, nil
}

type ownerTools struct {
	knowledgeuihost.Controls
	resumes int
}

func (o *ownerTools) Call(_ context.Context, name string, _ json.RawMessage) (string, error) {
	if name == "kb_history_resume" {
		o.resumes++
	}
	return "owner action", nil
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
	tools := &ownerTools{}
	call := func(name string) string {
		text, err := s.review(ctx, f.h, tools, name, json.RawMessage(`{"source":"private-source"}`), func(context.Context, string) (string, func(func() error) error, error) {
			return f.owner, f.c.source.fence, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	disclosure := i18n.T("en", "assistant-kb_history.step_review")
	if call("kb_history_resume") != disclosure || tools.resumes != 0 {
		t.Fatal("resume silently approved delegation")
	}
	if !strings.Contains(call("kb_history_plan"), disclosure) {
		t.Fatal("plan omitted disclosure")
	}
	if ok, _ := a.Handoff(ctx, "private-source", f.owner, true, nil); ok {
		t.Fatal("listing approved delegation")
	}
	if call("kb_history_resume") != i18n.T("en", "assistant-kb_history.step_confirmed") || tools.resumes != 0 {
		t.Fatal("confirmation ran importer")
	}
	if _, stop := a.ReadStop(); !stop {
		t.Fatal("confirmation cleared stop")
	}
	if strings.Contains(call("kb_history_plan"), disclosure) {
		t.Fatal("asked again after confirmation")
	}
	if call("kb_history_resume") != "owner action" || tools.resumes != 1 {
		t.Fatal("explicit resume was lost")
	}
}

func TestStepWriterDrain(t *testing.T) {
	f := newStepFixture(t, "dm")
	op := f.issue(t)
	entered, release := make(chan struct{}), make(chan struct{})
	f.final = func() { close(entered); <-release }
	result := make(chan error, 1)
	go func() { result <- f.send(t.Context(), op) }()
	select {
	case <-entered:
	case err := <-result:
		t.Fatal(err)
	}
	stop := make(chan error, 1)
	go func() { stop <- f.h.assets.WriteStop(assistantwire.KBHistoryStop{Code: "asked"}) }()
	select {
	case <-stop:
		close(release)
		t.Fatal("stop bypassed the writer")
	default:
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if err := <-stop; err != nil {
		t.Fatal(err)
	}
	if st, ok, _ := f.store.HistoryState(f.c.id); !ok || st.Written != 1 {
		t.Fatal("stop returned without a complete prior checkpoint")
	}
	if f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref, Before: f.c.view.Before}) == nil {
		t.Fatal("read after stop")
	}
}

func TestStepReplayBetweenArchiveAndProgress(t *testing.T) {
	f := newStepFixture(t, "dm")
	op := f.issue(t)
	page, err := f.r.pending.prove(op)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.h.assets.WriteHistory(t.Context(), page.Read, page.Messages, page.Window); err != nil || n != 1 {
		t.Fatalf("archive %d %v", n, err)
	}
	if err := f.send(t.Context(), op); err != nil {
		t.Fatal(err)
	}
	st, exists, err := f.h.assets.HistoryState(f.c.id)
	if !exists || err != nil || st.Read != 1 || st.Written != 0 || st.Cursor != "raw-cursor" {
		t.Fatalf("checkpoint %+v, error %v", st, err)
	}
	if c, _ := f.store.Chat(f.c.id); c == nil || c.Messages != 1 || c.Pending != 0 {
		t.Fatal("repeated or lost body")
	}
}
