package historyadapt

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (h *pageHost) Location(context.Context) *time.Location { return h.zone }
func (h *pageHost) Logf(string, ...any)                     { h.logs++ }
func (h *pageHost) HostPressure(context.Context) (int64, int, int64, int64, int64) {
	return h.waiting, 0, 0, 0, 0
}

type resultExamples struct {
	Refused          []string
	ContinuationOnly []string `json:"continuation_only"`
	Cases            []struct {
		Name     string
		Request  stepRequest
		Response stepResponse
		Accept   bool
		After    struct{ Scope, State string }
	}
}

func readResults(t *testing.T) resultExamples {
	t.Helper()
	b, err := os.ReadFile("testdata/step_results.json")
	if err != nil {
		t.Fatal(err)
	}
	var r resultExamples
	if err = json.Unmarshal(b, &r); err != nil || len(r.Cases) == 0 {
		t.Fatal(err)
	}
	return r
}

func connectorFailure(code string, retry bool) error {
	e := &rpc.Error{Code: strings.ToUpper(strings.ReplaceAll(code, "_", "-")), Message: "private-diagnostic"}
	if retry {
		e.Data = json.RawMessage(`{"retry_after_ms":30000}`)
	}
	return e
}

// Issue the page through the real adapter, then replay the shared response
// against the actual search and chat checkpoints.
func TestStepResultExamples(t *testing.T) {
	for _, tc := range readResults(t).Cases {
		t.Run(tc.Name, func(t *testing.T) {
			ctx := t.Context()
			v := tc.Request.Page
			if v == nil {
				f := pairedSources(t)
				f.pause(t, 0, f.now.Add(time.Minute))
				req, err := f.r.request(ctx, f.now)
				if err != nil || len(req.Sources) != 2 || req.Sources[0].State != tc.Request.Sources[0].State || req.Sources[1].State != tc.Request.Sources[1].State {
					t.Fatal("source order or pause changed", err)
				}
				op := tc.Response
				if op.Chat != tc.Request.Sources[1].Chats[0].Ref {
					t.Fatal("expected a read on the second source")
				}
				op.Chat = req.Sources[1].Chats[0].Ref
				if err := f.send(ctx, op); err != nil || !tc.Accept || f.r.pending.view.Chat != op.Chat || f.c.source.view.State != tc.After.State {
					t.Fatal("active read changed the paused source", err)
				}
				return
			}
			f := newStepFixture(t, "group", history.HistoryChat{ID: "peer", Kind: "group"})
			chat := tc.Request.Sources[0].Chats[0]
			if chat.Positions != nil {
				f = filteredStep(t)
				hit := history.HistoryAnchor{Chat: "raw-thread", Position: "40", At: f.now, Mine: true}
				if v.Position != nil && *v.Position == 42 {
					hit.Mine = false
					hit.Position = "42"
					hit.Message = &history.SourceMessage{ID: "x", At: f.now, Text: "reaction", Reactions: []history.SourceReaction{{Mine: true, Key: "ok"}}}
				} else if len(v.Messages) > 0 {
					hit.Mine = false
					hit.Mention = true
				}
				f.searchPage(t, f.anchors(), hit)
			}
			q := stepResponse{Op: "read", Chat: f.c.view.Ref, Direction: v.Direction, Position: v.Position}
			if v.Op == "anchors" {
				if v.Reason != "" {
					f.h.searchErr = connectorFailure(v.Reason, false)
				} else {
					f.h.hits.Anchors = []history.HistoryAnchor{{Chat: "raw-thread", Position: "40", Mine: true, At: f.now}}
				}
				q = f.anchors()
			} else if v.Reason != "" && !v.Deferred {
				f.h.readErr = connectorFailure(v.Reason, v.RetryAfterMS > 0)
			} else {
				out := history.HistoryPage{More: v.More, Unreadable: v.Unreadable, Deferred: v.Deferred, DeferredReason: v.Reason, Retry: v.Retry, Remaining: v.Remaining, ProvenLo: v.ProvenLo, ProvenHi: v.ProvenHi}
				if v.Stop || v.RetryAfterMS > 0 {
					out.Pace = &history.Pace{Stop: v.Stop, RetryAfterMS: v.RetryAfterMS}
				}
				if v.Stuck && v.More {
					st := f.c.checkpoint().Next
					st.Cursor = "same"
					if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
						t.Fatal(err)
					}
					f.reopen(t)
					q.Chat, q.Before = f.c.view.Ref, f.c.view.Before
					out.Older = st.Cursor
				}
				for _, row := range v.Messages {
					m := history.SourceMessage{ID: "x", At: f.now, Text: "item", Position: "40", Mentioned: row.Excluded}
					if row.Excluded {
						m.SenderType = "bot"
					}
					if row.Reacted {
						m.Position = "42"
						m.Reactions = []history.SourceReaction{{Mine: true, Key: "ok"}}
					}
					out.Messages = append(out.Messages, m)
				}
				f.h.answer = out
			}
			if err := f.send(ctx, q); err != nil {
				t.Fatal("no issued page", err)
			}
			page := f.r.pending.view
			if v.Op == "anchors" && v.Reason == "" && (len(page.Messages) != 1 || page.Messages[0].Kind != v.Messages[0].Kind || page.Messages[0].Chat != f.c.view.Ref) {
				t.Fatal("wrong search hit", page.Messages)
			}
			if page.Reason != v.Reason || page.RetryAfterMS != v.RetryAfterMS || page.Stop != v.Stop || page.Unreadable != v.Unreadable || page.Deferred != v.Deferred {
				t.Fatalf("wrong page %+v", page)
			}
			if (f.h.readErr != nil || f.h.searchErr != nil) && (len(page.Messages) != 0 || f.send(ctx, stepResponse{Op: "commit", Page: page.Ref, Finish: true}) == nil) {
				t.Fatal("a failed read supplied usable rows")
			}
			op := tc.Response
			op.Page = page.Ref
			if !op.UntilWait.IsZero() {
				op.UntilWait = f.now.Add(op.UntilWait.Sub(tc.Request.Now))
			}
			if len(op.Keep) != 0 {
				op.Keep = []string{page.Messages[0].Ref}
			}
			if len(op.Drop) != 0 {
				op.Drop = []string{page.Messages[0].Ref}
			}
			err := f.send(ctx, op)
			if (err == nil) != tc.Accept {
				t.Fatalf("accept=%v error=%v", tc.Accept, err)
			}
			if !tc.Accept {
				if f.r.pending == nil || f.c.previous.Read != 0 {
					t.Fatal("consumed rejected page")
				}
				return
			}
			if f.r.pending != nil || f.r.closed {
				t.Fatal("did not release page for the next chat")
			}
			s := f.c.source
			switch tc.After.Scope {
			case "search":
				f.reopen(t)
				search := f.c.source.view.Search
				if len(search) != 1 || search[0].Partial != (tc.After.State == "partial") || search[0].Next != "" || f.c.complete() != (tc.After.State == "done") {
					t.Fatal("wrong search coverage", search)
				}
			case "source":
				if s.view.State != tc.After.State || f.send(ctx, stepResponse{Op: "read", Chat: s.chats[1].view.Ref}) == nil {
					t.Fatal("source still dispatched")
				}
				f.reopen(t)
				if f.c.source.view.State != tc.After.State || f.send(ctx, f.anchors()) == nil {
					t.Fatal("lost source pause across rounds")
				}
				if op.UntilWait.IsZero() {
					want := v.Reason
					if v.Stop {
						want = "source_stop"
					}
					if f.c.previous.LastError != want {
						t.Fatal("lost stop code", f.c.previous)
					}
				} else {
					f.now = op.UntilWait
					if err := f.send(ctx, stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
						t.Fatal("source did not resume", err)
					}
				}
			case "chat":
				if f.c.previous.State != tc.After.State || !f.c.previous.RetryAt.Equal(op.UntilWait) {
					t.Fatalf("wrong checkpoint %+v", f.c.previous)
				}
				if v.Stuck && f.c.previous.LastError != "cursor_stuck" {
					t.Fatal("wrong backward cursor error", f.c.previous.LastError)
				}
				if len(s.chats) > 1 {
					if f.send(ctx, q) == nil {
						t.Fatal("dispatched blocked chat")
					}
					if err := f.send(ctx, stepResponse{Op: "read", Chat: s.chats[1].view.Ref}); err != nil {
						t.Fatal("blocked sibling", err)
					}
				}
			}
		})
	}
}

func TestStepAdvancingDeferred(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.answer = history.HistoryPage{Deferred: true, DeferredReason: "history_cursor_unknown", More: true, Older: "older"}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	p := f.r.pending.view
	if p.Reason != "" || p.Deferred || p.Next == "" {
		t.Fatal("advance looked like a failure", p)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: p.Ref}); err != nil || f.c.previous.Cursor != "older" {
		t.Fatal(err)
	}
}

func TestStepSearchClasses(t *testing.T) {
	f := filteredStep(t)
	m := history.SourceMessage{ID: "hit", At: f.now, Text: "reaction", Reactions: []history.SourceReaction{{Mine: true, Key: "ok"}}}
	f.h.hits.Anchors = []history.HistoryAnchor{
		{Chat: "raw-thread", Position: "1", Mine: true, At: f.now},
		{Chat: "raw-thread", Position: "2", Mention: true, At: f.now},
		{Chat: "raw-thread", Position: "3", Message: &m, At: f.now},
	}
	if err := f.send(t.Context(), f.anchors()); err != nil {
		t.Fatal(err)
	}
	rows := f.r.pending.view.Messages
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	for i, kind := range []string{"mine", "mention", "reaction"} {
		if rows[i].Kind != kind || f.c.view.Positions.Anchors[i].Kind != kind {
			t.Fatal("lost class", kind)
		}
	}
}

func TestStepUnreadableSearchBody(t *testing.T) {
	f := filteredStep(t)
	m := history.SourceMessage{ID: "hit", At: f.now, Text: "kept search body", Mine: true}
	f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "14", At: f.now, Mine: true, Message: &m})
	f.reopen(t)
	f.h.answer = history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if f.c.previous.Written != 1 || f.c.previous.State != history.HistoryUnreadable || !strings.Contains(f.day(t), m.Text) {
		t.Fatal("lost search hit", f.c.previous)
	}
}

func (f *stepFixture) day(t *testing.T) string {
	t.Helper()
	day := f.now.In(f.store.Zone()).Format("2006-01-02") + ".md"
	b, err := os.ReadFile(f.store.Path(kb.KindChat, f.c.id, "messages", day))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStepOmissionPages(t *testing.T) {
	f := positionStep(t, 0, 0)
	f.searchPage(t, f.anchors())
	for i, rows := range [][]string{{"b", "c", "mine-new"}, {"mine-old", "a"}} {
		f.h.answer = history.HistoryPage{More: i == 0}
		if i == 0 {
			f.h.answer.Older = "next"
		}
		for _, id := range rows {
			f.h.answer.Messages = append(f.h.answer.Messages, history.SourceMessage{ID: id, Text: id, At: f.now, Mine: strings.HasPrefix(id, "mine")})
		}
		if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref, Before: f.c.view.Before}); err != nil {
			t.Fatal("backward read after empty search", err)
		}
		p := f.r.pending.view
		op := stepResponse{Op: "commit", Page: p.Ref, Finish: i == 1}
		for _, m := range p.Messages {
			if m.Mine {
				op.Keep = append(op.Keep, m.Ref)
			} else {
				op.Drop = append(op.Drop, m.Ref)
			}
		}
		if err := f.send(t.Context(), op); err != nil {
			t.Fatal(err)
		}
		f.reopen(t)
		if i == 0 && f.c.previous.Filter.Omitted != 2 {
			t.Fatal("lost pending count", f.c.previous.Filter)
		}
	}
	if strings.Count(f.day(t), history.OmissionLine(f.now, 3).Text) != 1 || f.c.previous.Filter.Omitted != 0 || f.c.previous.State != history.HistoryDone {
		t.Fatal("wrong cross-page gap", f.day(t))
	}
}

func TestStepSearchNestedPeriods(t *testing.T) {
	f := filteredStep(t)
	f.h.searchErr = connectorFailure("range_too_large", false)
	q := f.anchors()
	if err := f.send(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil {
		t.Fatal(err)
	}
	f.h.searchErr = nil
	mid := q.Since.Add(q.Until.Sub(q.Since) / 2)
	q.Until = mid
	f.searchPage(t, q)
	if f.c.complete() {
		t.Fatal("unfinished children")
	}
	q.Since, q.Until = mid, f.now
	f.searchPage(t, q)
	f.reopen(t)
	if len(f.c.source.view.Search) != 3 || !f.c.complete() {
		t.Fatal("lost parent or child", f.c.source.view.Search)
	}
}

func TestStepRefusedCodes(t *testing.T) {
	examples := readResults(t)
	for _, code := range append(slices.Clone(examples.Refused), "error", "timeout", "busy", "") {
		for _, next := range []bool{false, true} {
			f := filteredStep(t)
			q := f.anchors()
			if next {
				f.h.hits = history.HistoryAnchors{More: true, Next: "second"}
				if err := f.send(t.Context(), q); err != nil {
					t.Fatal(err)
				}
				q.Before = f.r.pending.view.Next
				if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil {
					t.Fatal(err)
				}
			}
			f.h.hits = history.HistoryAnchors{}
			if code != "" {
				f.h.searchErr = connectorFailure(code, false)
			}
			if err := f.send(t.Context(), q); err != nil {
				t.Fatal(code, err)
			}
			err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref, Partial: true})
			if (err == nil) != (slices.Contains(examples.Refused, code) || next && slices.Contains(examples.ContinuationOnly, code)) {
				t.Fatalf("code=%s next=%t err=%v", code, next, err)
			}
		}
	}
}

func TestStepPositionOmissions(t *testing.T) {
	f := positionStep(t, 0, 0)
	f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", At: f.now, Mine: true, Position: "40"}, history.HistoryAnchor{Chat: "raw-thread", At: f.now, Mine: true, Position: "50"})
	f.cover(t, f.positionRead(t, "around", 40, history.HistoryPage{}, 40), 40, 40, false)
	f.reopen(t)
	f.cover(t, f.positionRead(t, "around", 50, history.HistoryPage{}, 50), 50, 50, true)
	day := f.day(t)
	if f.c.previous.Written != 2 || strings.Count(day, history.OmissionLine(f.now, 9).Text) != 1 {
		t.Fatal("wrong positional gap", day)
	}
}

func TestStepNoProgress(t *testing.T) {
	for _, tc := range []struct {
		dir    string
		center int64
		want   string
	}{
		{"around", 40, "history_around_incomplete"},
		{"before", 41, "history_cursor_unknown"},
		{"after", 39, "history_cursor_unknown"},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			f := mentionStep(t, "40")
			f.cover(t, f.positionRead(t, "around", 40, history.HistoryPage{}, 40), 40, 40, false)
			again := f.positionRead(t, tc.dir, tc.center, history.HistoryPage{More: true, Older: "40", Newer: "40"}, 40)
			again.Cover = &[2]int64{40, 40}
			if f.send(t.Context(), again) == nil {
				t.Fatal("committed an unchanged page")
			}
			if err := f.send(t.Context(), stepResponse{Op: "wait", Page: again.Page}); err != nil || f.c.previous.State != history.HistoryError || f.c.previous.LastError != tc.want || f.c.previous.Read != 1 {
				t.Fatal("wrong no-progress outcome", f.c.previous.LastError, err)
			}
		})
	}
}

func TestStepEmptyYearBackward(t *testing.T) {
	f := positionStep(t, 0, 0)
	f.searchPage(t, f.anchors())
	f.reopen(t)
	f.h.answer = history.HistoryPage{Messages: []history.SourceMessage{{ID: "recovered", At: f.now, Text: "recovered hit", Mine: true}}}
	op := f.issue(t)
	op.Finish = true
	if err := f.send(t.Context(), op); err != nil || f.c.previous.State != history.HistoryDone || !strings.Contains(f.day(t), "recovered hit") {
		t.Fatal("empty year blocked backward recovery", err)
	}
}

func TestStepUnreadablePermission(t *testing.T) {
	f := filteredStep(t)
	m := history.SourceMessage{ID: "cached", At: f.now, Text: "invisible", Mine: true}
	f.searchPage(t, f.anchors(), history.HistoryAnchor{Chat: "raw-thread", Position: "14", At: f.now, Mine: true, Message: &m})
	f.h.answer = history.HistoryPage{Unreadable: true}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref}); err != nil || f.c.previous.Written != 0 || f.c.previous.State != history.HistoryUnreadable || f.h.assets.HasArchive(f.c.id) {
		t.Fatal("cached text outlived permission", err)
	}
}

func TestStepSourceResume(t *testing.T) {
	f := filteredStep(t)
	f.h.searchErr = connectorFailure("timeout", false)
	if err := f.send(t.Context(), f.anchors()); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "wait", Page: f.r.pending.view.Ref}); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if f.send(t.Context(), f.anchors()) == nil {
		t.Fatal("restarted stopped source")
	}
	f.requeue(t)
	f.reopen(t)
	f.h.searchErr = nil
	f.searchPage(t, f.anchors())
}

func TestStepZeroYieldPersists(t *testing.T) {
	f := newStepFixture(t, "dm")
	st := f.c.checkpoint().Next
	st.ZeroYieldRetries = 4
	if err := f.h.assets.PutHistoryState(f.c.id, st); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	f.h.answer = history.HistoryPage{More: true, Older: "earlier"}
	if err := f.send(t.Context(), stepResponse{Op: "read", Chat: f.c.view.Ref}); err != nil {
		t.Fatal(err)
	}
	if err := f.send(t.Context(), stepResponse{Op: "commit", Page: f.r.pending.view.Ref}); err != nil || f.c.previous.ZeroYieldRetries != 4 {
		t.Fatal("an empty page reset the budget", err)
	}
}
