package historyadapt

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func (f *stepFixture) reopen(t *testing.T) {
	t.Helper()
	cfg := f.h.config.Sources[0]
	p, ok, err := f.h.assets.LoadPlan(cfg.Name)
	if err != nil || !ok {
		t.Fatal("listing", err)
	}
	r := &stepRound{host: f.h, assets: f.h.assets, id: "new-round", revision: f.h.assets.HistoryRevision(), chats: map[string]*boundChat{}}
	if err := r.offer(t.Context(), history.ArchiveSource{ID: cfg.Name, HistoryFill: f.h.fill, History: true, HistoryAnchors: true, HistoryLocalAnchors: true, HistoryPageLimit: 10}, cfg, p, f.owner, f.bind()); err != nil {
		t.Fatal(err)
	}
	f.r, f.c = r, r.sources[0].chats[0]
}

func (f *stepFixture) anchors() stepResponse {
	return stepResponse{Op: "anchors", Source: f.c.source.view.Ref, Since: f.c.view.Cutoff, Until: f.now, Limit: 10}
}

func (f *stepFixture) sourceView(t *testing.T) stepSource {
	t.Helper()
	req, err := f.r.request(t.Context(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(req)
	if err != nil || strings.Contains(string(b), "private-") || strings.Contains(string(b), "raw-") {
		t.Fatal("source request leaked a private field", err)
	}
	return req.Sources[0]
}

func TestStepSourceHits(t *testing.T) {
	f := newStepFixture(t, "group", history.HistoryChat{ID: "second", Kind: "group"})
	ctx := t.Context()
	f.h.hits = history.HistoryAnchors{Anchors: []history.HistoryAnchor{
		{Chat: "raw-thread", Position: "17", At: f.now, Mine: true},
		{Chat: "second", Position: "17", At: f.now, Mention: true},
		{Chat: "raw-thread", Position: "17", At: f.now, Mine: true},
	}}
	if err := f.send(ctx, f.anchors()); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	s := f.c.source
	if p.Direction != "" || p.Position != nil || f.h.search.Chat != "" || p.Source != s.view.Ref || p.Chat != "" || len(p.Messages) != 3 || p.Messages[0].Chat != s.chats[0].view.Ref || p.Messages[1].Chat != s.chats[1].view.Ref {
		t.Fatal("wrong source or hit owner")
	}
	if f.send(ctx, stepResponse{Op: "commit", Page: p.Ref, Finish: true}) == nil {
		t.Fatal("search finished a chat")
	}
	if err := f.send(ctx, stepResponse{Op: "commit", Page: p.Ref}); err != nil {
		t.Fatal(err)
	}
	for i, c := range s.chats {
		st, ok, err := f.h.assets.HistoryState(c.id)
		if err != nil || !ok || st.Positions == nil || len(st.Positions.Anchors) != 1 || st.Positions.Anchors[0].Pos != 17 || st.Positions.Anchors[0].Mine != (i == 0) || st.Read != 0 {
			t.Fatalf("chat %d: %+v, %v", i, st, err)
		}
	}
}

func TestStepIgnoresUnapprovedHits(t *testing.T) {
	f := newStepFixture(t, "group")
	q := f.anchors()
	f.h.hits = history.HistoryAnchors{More: true, Next: "private-next", Anchors: []history.HistoryAnchor{
		{Chat: "private-unknown", Position: "opaque", Mine: true},
		{Chat: "raw-thread", Source: "private-wrong-filing", Position: "88", At: f.now, Mine: true},
		{Chat: "raw-thread", Position: "4", At: f.now, Mine: true},
	}}
	if err := f.send(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	if len(p.Messages) != 1 || *p.Messages[0].Position != 4 || p.Messages[0].Chat != f.c.view.Ref {
		t.Fatal("an unapproved hit escaped")
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: p.Ref}); err != nil {
		t.Fatal(err)
	}
	if len(f.c.view.Positions.Anchors) != 1 {
		t.Fatal("unapproved hit stored")
	}
	f.sourceView(t)
}

func TestStepResumeSourceSearch(t *testing.T) {
	f := newStepFixture(t, "group")
	ctx := t.Context()
	q := f.anchors()
	if f.send(ctx, stepResponse{Op: "anchors", Chat: f.c.view.Ref, Since: q.Since, Until: q.Until}) == nil {
		t.Fatal("accepted chat-scoped search")
	}
	f.h.hits = history.HistoryAnchors{More: true, Next: "private-boundary", MonotonicOrder: "desc"}
	if err := f.send(ctx, q); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	if err := f.send(ctx, stepResponse{Op: "commit", Page: p.Ref}); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	s := f.sourceView(t)
	if len(s.Search) != 1 || s.Search[0].Done || s.Search[0].Order != "desc" || s.Search[0].Next == "" || s.Search[0].Next == p.Next {
		t.Fatal("missing durable search or reused reference", s.Search)
	}
	q = f.anchors()
	for _, bad := range []string{"", p.Next, "private-boundary"} {
		q.Before = bad
		if f.send(ctx, q) == nil {
			t.Fatal("accepted missing, retired or raw cursor")
		}
	}
	q.Before = s.Search[0].Next
	q.Local = true
	if f.send(ctx, q) == nil {
		t.Fatal("cross-mode cursor")
	}
	q.Local = false
	f.h.hits = history.HistoryAnchors{More: true, Next: "private-boundary"}
	if err := f.send(ctx, q); err != nil || f.h.search.Cursor != "private-boundary" {
		t.Fatal("lost persisted cursor", err)
	}
	op := stepResponse{Op: "commit", Page: f.r.pending.view.Ref}
	if f.send(ctx, op) == nil {
		t.Fatal("stalled page advanced")
	}
	op.Partial = true
	if err := f.send(ctx, op); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	s = f.sourceView(t)
	if len(s.Search) != 1 || !s.Search[0].Partial || !s.Search[0].Done || s.Search[0].Next != "" || f.c.complete() {
		t.Fatal("partial credited as coverage", s.Search)
	}
	if err := f.send(ctx, stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal("partial prevented backward read", err)
	}
}

func TestStepLegacySearch(t *testing.T) {
	for _, format := range []int{0, 1} {
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			f := newStepFixture(t, "group")
			q := f.anchors()
			file := filepath.Join(f.store.Dir, "history", "anchors-private-source.json")
			bounds := fmt.Sprintf(`"since":%q,"until":%q`, q.Since.Format(time.RFC3339), q.Until.Format(time.RFC3339))
			year := fmt.Sprintf(`"year":%d,%s`, f.now.Year(), bounds)
			raw := fmt.Sprintf(`{"format":%d,"source":"private-source","local_seed":{"cursor":"private-local"},"years":[{%s,"cursor":"private-legacy"}],"anchors":[{"chat":"raw-thread","position":"5","at":%q,"mine":true}]}`+"\n", format, year, f.now.Format(time.RFC3339))
			want := "private-legacy"
			if format == 1 {
				raw += fmt.Sprintf(`{"v":1,"years":[{%s,"periods":[{%s,"cursor":"private-continued","descending":true}]}]}`+"\n", year, bounds)
				want = "private-continued"
				raw += `{"v":1,"years":[`
			}
			if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			s := f.sourceView(t)
			if len(s.Search) != 2 || f.c.view.Positions == nil || len(f.c.view.Positions.Anchors) != 1 || f.c.view.Positions.Anchors[0].Pos != 5 {
				t.Fatal("lost an older search or cached hit")
			}
			for _, w := range s.Search {
				q = f.anchors()
				q.Local, q.Since, q.Until, q.Before = w.Local, w.Since, w.Until, w.Next
				cursor := want
				if w.Local {
					cursor = "private-local"
					f.h.hits.Fill = "local"
				} else if format == 1 && w.Order != "desc" {
					t.Fatal("lost order")
				}
				if err := f.send(t.Context(), q); err != nil || f.h.search.Cursor != cursor {
					t.Fatal("did not continue old file", err)
				}
				if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil {
					t.Fatal(err)
				}
			}
			f.reopen(t)
			s = f.sourceView(t)
			if len(s.Search) != 2 || !s.Search[0].Done || !s.Search[1].Done || f.c.view.Positions == nil {
				t.Fatal("lost search after saving old file")
			}
		})
	}
}

func TestStepReadHints(t *testing.T) {
	f := newStepFixture(t, "group")
	for _, reason := range []string{"stopped", "source_stop", "pace"} {
		st := f.c.checkpoint().Next
		st.Read, st.LastError, st.State = 23, reason, history.HistoryPaused
		if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
			t.Fatal(err)
		}
		f.reopen(t)
		c := f.sourceView(t).Chats[0]
		if c.Kind != "group" || c.Estimate != 37 || c.Read != 23 || c.Interrupted != (reason != "pace") {
			t.Fatal("incorrect scheduling facts", c)
		}
	}
}

func TestStepReactionKeep(t *testing.T) {
	f := newStepFixture(t, "group")
	f.h.answer = history.HistoryPage{Messages: []history.SourceMessage{
		{ID: "first", Text: "reaction only", At: f.now, Reactions: []history.SourceReaction{{Key: "yes", Mine: true}}},
		{ID: "second", Text: "unrelated", At: f.now},
	}}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	if !p.Messages[0].Reacted || p.Messages[1].Reacted {
		t.Fatal("wrong reaction facts")
	}
	op := stepResponse{Op: "commit", Page: p.Ref, Keep: []string{p.Messages[0].Ref}, Context: []string{p.Messages[1].Ref}, Finish: true}
	if f.send(t.Context(), op) == nil {
		t.Fatal("reaction opened a context window")
	}
	op.Drop, op.Context = op.Context, nil
	if err := f.send(t.Context(), op); err != nil {
		t.Fatal(err)
	}
	day := f.day(t)
	if f.c.previous.Written != 2 || !strings.Contains(day, "reaction only") || !strings.Contains(day, history.OmissionLine(f.now, 1).Text) || strings.Contains(day, "unrelated") {
		t.Fatal("expected one reaction and the gap marker", day)
	}
}

func TestStepReactionProof(t *testing.T) {
	if _, err := decodeStep([]byte(`{"version":1,"round":"r","op":"commit","page":"p","reacted":true}`), "r"); err == nil {
		t.Fatal("accepted invented reaction field")
	}
	rapid.Check(t, func(rt *rapid.T) {
		owner := rapid.Bool().Draw(rt, "owner")
		enabled := rapid.Bool().Draw(rt, "mine plan")
		key := rapid.SampledFrom([]string{"", "  ", "heart"}).Draw(rt, "reaction key")
		c := &boundChat{view: stepChat{Plan: history.ReadPlan{Personal: true, Read: true, Mine: enabled, Mentions: true}}, rules: history.KBHistoryAnchors{Mention: func(history.SourceMessage) bool { return false }}}
		row := history.SourceMessage{At: time.Unix(123, 0), Reactions: []history.SourceReaction{{Key: key, Mine: owner}}}
		m := c.message(row)
		want := enabled && owner && strings.TrimSpace(key) != ""
		p := issuedPage{chat: c, view: stepPage{Ref: "p", Messages: []stepMessage{m}}, body: []history.SourceMessage{row}}
		_, err := p.prove(stepResponse{Page: "p", Keep: []string{m.Ref}, Finish: true})
		if m.Reacted != want || (err == nil) != want {
			rt.Fatal("reaction authority differs from source")
		}
	})
}

func TestStepIdentityBudget(t *testing.T) {
	for _, op := range []string{"read", "anchors"} {
		t.Run(op, func(t *testing.T) {
			f := newStepFixture(t, "group")
			s := f.c.source
			n := 0
			fence := s.fence
			s.fence = func(write func() error) error {
				if write == nil {
					n++
				}
				return fence(write)
			}
			f.sourceView(t)
			q := f.anchors()
			if op == "read" {
				q = stepResponse{Op: op, Chat: f.c.view.Ref}
				f.h.answer.Messages[0].Mine = true
			}
			if err := f.send(t.Context(), q); err != nil {
				t.Fatal(err)
			}
			f.sourceView(t)
			if n != 1 {
				t.Fatalf("identity calls before commit %d, want 1", n)
			}
			p := f.r.pending.view
			commit := stepResponse{Op: "commit", Page: p.Ref}
			if op == "read" {
				commit.Keep = []string{p.Messages[0].Ref}
			}
			if err := f.send(t.Context(), commit); err != nil {
				t.Fatal(err)
			}
			f.sourceView(t)
			if n != 2 {
				t.Fatalf("identity calls %d, want 2", n)
			}
		})
	}
}

func TestStepSearchStaleWriter(t *testing.T) {
	for _, change := range []string{"account during read", "revoked", "replaced", "cursor"} {
		t.Run(change, func(t *testing.T) {
			f := newStepFixture(t, "group")
			ctx := t.Context()
			if change == "account during read" {
				f.h.beforeReturn = func() { f.owner = "changed" }
			}
			f.h.hits = history.HistoryAnchors{More: true, Next: "private-next", Anchors: []history.HistoryAnchor{{Chat: "raw-thread", Position: "8", At: f.now, Mine: true}}}
			if err := f.send(ctx, f.anchors()); err != nil {
				t.Fatal(err)
			}
			op := stepResponse{Op: "commit", Page: f.r.pending.view.Ref}
			switch change {
			case "revoked":
				f.store.ChangeHistoryConsent()()
			case "replaced":
				f.final = func() { f.generation++ }
			case "cursor":
				other := *f
				other.reopen(t)
				other.h.hits = history.HistoryAnchors{}
				if err := other.send(ctx, other.anchors()); err != nil {
					t.Fatal(err)
				}
				if err := other.send(ctx, stepResponse{Op: "commit", Page: other.r.pending.view.Ref}); err != nil {
					t.Fatal(err)
				}
			}
			if f.send(ctx, op) == nil {
				t.Fatal("published a stale search page")
			}
			if _, ok, err := f.h.assets.HistoryState(f.c.id); err != nil || ok {
				t.Fatal("changed positions", err)
			}
			if _, err := os.Stat(filepath.Join(f.store.Dir, "history", "anchors-private-source.json")); change != "cursor" && !os.IsNotExist(err) {
				t.Fatal("wrote stale cursor")
			}
		})
	}
}

type interruptedSearch struct {
	assistantwire.KBHistoryAssets
	writes int
}

func (a *interruptedSearch) PutHistoryState(id string, st history.HistoryState) error {
	a.writes++
	if a.writes == 2 {
		return errors.New("interrupted between chats")
	}
	return a.KBHistoryAssets.PutHistoryState(id, st)
}

func TestStepSearchReplay(t *testing.T) {
	f := newStepFixture(t, "group", history.HistoryChat{ID: "other", Kind: "group"})
	ctx := t.Context()
	f.h.hits = history.HistoryAnchors{More: true, Next: "private-next", Anchors: []history.HistoryAnchor{
		{Chat: "raw-thread", Position: "4", Mine: true, At: f.now},
		{Chat: "other", Position: "8", Mine: true, At: f.now},
	}}
	interrupted := &interruptedSearch{KBHistoryAssets: f.h.assets}
	f.r.assets = interrupted
	commit := func() error {
		if err := f.send(ctx, f.anchors()); err != nil {
			t.Fatal(err)
		}
		return f.send(ctx, stepResponse{Op: "commit", Page: f.r.pending.view.Ref})
	}
	if err := commit(); err == nil || interrupted.writes != 2 {
		t.Fatal("missed interruption", err)
	}
	f.reopen(t)
	if len(f.sourceView(t).Search) != 0 {
		t.Fatal("advanced cursor before writing both chats")
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	s := f.sourceView(t)
	if len(s.Search) != 1 || s.Search[0].Next == "" {
		t.Fatal("missing search progress")
	}
	for _, c := range s.Chats {
		if c.Positions == nil || len(c.Positions.Anchors) != 1 {
			t.Fatal("lost or repeated a position")
		}
	}
}

func TestStepReactionOutsidePosition(t *testing.T) {
	at := time.Unix(22, 0)
	c := boundChat{view: stepChat{Plan: history.ReadPlan{Read: true, Personal: true, Mine: true}, Cutoff: at, Positions: positionsOf(&history.PositionState{Anchors: []history.PositionAnchor{{Pos: 6, Mine: true, At: at}}})}, rules: history.KBHistoryAnchors{Mention: func(history.SourceMessage) bool { return false }}}
	rows := []history.SourceMessage{{Position: "5", At: at, Reactions: []history.SourceReaction{{Key: "heart", Mine: true}}}, {Position: "6", At: at, Mine: true}}
	a, b := c.message(rows[0]), c.message(rows[1])
	p := issuedPage{chat: &c, body: rows, view: stepPage{Direction: "around", Position: new(int64(6)), Ref: "p", Messages: []stepMessage{a, b}}}
	op := stepResponse{Page: "p", Keep: []string{a.Ref, b.Ref}, Cover: &[2]int64{6, 6}}
	page, err := p.prove(op)
	if err != nil || len(page.Messages) != 2 || page.Window.NearMine(rows[0]) {
		t.Fatal("did not retain an isolated reaction", err)
	}
	rows[0].Reactions = nil // the anonymous fact alone cannot authorize a keep
	if _, err := p.prove(op); err == nil {
		t.Fatal("trusted reacted without an owner reaction")
	}
}

func TestStepSearchCoverage(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		end := time.Unix(2000, 0)
		c := boundChat{view: stepChat{Cutoff: time.Unix(100, 0)}, source: &boundSource{view: stepSource{ApprovedAt: end}}}
		mid := time.Unix(rapid.Int64Range(150, 1850).Draw(rt, "split"), 0)
		gap := rapid.IntRange(0, 3).Draw(rt, "gap in seconds")
		partial := rapid.Bool().Draw(rt, "partial")
		local := rapid.Bool().Draw(rt, "local")
		c.source.view.Search = []stepSearch{{Since: c.view.Cutoff, Until: mid, Done: true}, {Since: mid.Add(time.Duration(gap) * time.Second), Until: end, Done: true, Local: local, Partial: partial}}
		if c.complete() != (gap <= 1 && !partial && !local) {
			rt.Fatal("incomplete search credited as full coverage")
		}
	})
}
