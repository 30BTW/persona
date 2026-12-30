package turnresume

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSweepEmptyFirstPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, empty := range []bool{false, true} {
			now := time.Now()
			h, _ := unreadInput(now)
			if empty {
				h.fh.items = []proto.Item{}
			}
			h.sweepTwice(t, now)
			h.expect(t, db.TurnPending, 0, 0)
			<-time.After(turnResumeInputGrace + time.Minute)
			h.sweepTwice(t, time.Now())
			t.Logf("empty=%v", empty)
			h.expect(t, db.TurnNeedsManual, 0, 1)
		}
	})
}

type historyPageHost struct {
	*rapidFenceHost
	reads []int
	page  func(int) ([]proto.Item, bool, transcript.Span)
}

func (p *historyPageHost) ReadOnlyPhysical(ctx context.Context, m, method string, params any) (json.RawMessage, error) {
	if method != assistantwire.DeviceSessionItems {
		return p.rapidFenceHost.ReadOnlyPhysical(ctx, m, method, params)
	}
	before, _ := params.(map[string]any)["before_seq"].(int)
	p.reads = append(p.reads, before)
	items, more, span := p.page(before)
	out := map[string]any{"items": items, "has_more": more}
	span.WritePosition(out, false)
	return json.Marshal(out)
}

func TestSweepEmptyPageCursor(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	p := &historyPageHost{rapidFenceHost: h.host}
	p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
		if before == 13 {
			return h.fh.items, false, transcript.Span{History: "same", To: 12}
		}
		return []proto.Item{}, true, transcript.Span{History: "same", To: 14, NextBefore: 13}
	}
	New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), now)
	t.Logf("before_seq=%v", p.reads)
	if !slices.Equal(p.reads, []int{0, 13}) {
		t.Fatalf("expected one tail and one prefix read, got %v", p.reads)
	}
	h.expect(t, db.TurnPending, 0, 0)
}

func TestSweepHistoryRewriteBetweenPages(t *testing.T) {
	now := time.Now()
	h := longTurn(now, 2*time.Minute, time.Minute)
	p := &historyPageHost{rapidFenceHost: h.host}
	// A rewrite replaces the tail at the same sequence with the final answer.
	// The second read can only return the prefix, because before_seq is exclusive.
	n := transcript.TurnPageRawLimit(nil)
	tail := make([]proto.Item, n)
	for i := range tail {
		tail[i] = proto.Item{ID: "thinking-" + strconv.Itoa(i), Seq: 13 + i, Role: "assistant", Kind: proto.KindThinking, Text: "Checking", TS: now.Add(-time.Second)}
	}
	p.page = func(before int) ([]proto.Item, bool, transcript.Span) {
		if before == 13 {
			return h.fh.items, false, transcript.Span{History: "new", To: 12}
		}
		version := "old"
		if len(p.reads) > 1 {
			version = "new"
			tail[n-1] = proto.Item{ID: "final", Seq: 12 + n, Role: "assistant", Kind: proto.KindText, Text: "Finished.", TS: now.Add(-time.Second)}
		}
		return tail, true, transcript.Span{History: version, To: 12 + n}
	}
	New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), now)
	t.Logf("before_seq=%v", p.reads)
	h.expect(t, db.TurnDone, 0, 0)
}

func TestSweepIncompleteHistoryWaits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		page  func(int) ([]proto.Item, bool, transcript.Span)
	}{
		{"unreadable", 1, func(int) ([]proto.Item, bool, transcript.Span) {
			return nil, false, transcript.Span{}
		}},
		{"stalled cursor", 2, func(int) ([]proto.Item, bool, transcript.Span) {
			return []proto.Item{}, true, transcript.Span{NextBefore: 13}
		}},
		{"empty pages", turnResumeScopePages, func(before int) ([]proto.Item, bool, transcript.Span) {
			if before == 0 {
				before = 100
			}
			return []proto.Item{}, true, transcript.Span{NextBefore: before - 1}
		}},
		{"repeated rewrites", turnResumeScopePages, func(before int) ([]proto.Item, bool, transcript.Span) {
			return []proto.Item{{Seq: 13}}, true, transcript.Span{History: strconv.Itoa(before)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			h := longTurn(now, 2*time.Minute, time.Minute)
			p := &historyPageHost{rapidFenceHost: h.host, page: tc.page}
			New(p, WithFinishRestart(h.fh.FinishRestart)).Sweep(t.Context(), now)
			if len(p.reads) != tc.reads || h.row().Reason != "" {
				t.Fatalf("reads=%v reason=%q", p.reads, h.row().Reason)
			}
			h.expect(t, db.TurnPending, 0, 0)
		})
	}
}
