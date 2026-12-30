package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestFindCompactBoundaryPagesClaude(t *testing.T) {
	// Build a multi-page stream (>2000 items) so pagination in FindCompactBoundary is exercised.
	items := make([]proto.Item, 0, 2005)
	items = append(items, proto.Item{ID: "before", Seq: 1, Compact: &proto.Compact{Trigger: "manual", PreTokens: 180902}})
	for seq := 2; seq <= 2002; seq++ {
		items = append(items, proto.Item{ID: "msg", Seq: seq, Role: "user", Text: "hello"})
	}
	items = append(items,
		proto.Item{ID: "requested", Seq: 2003, Compact: &proto.Compact{Trigger: "manual", PreTokens: 180902}},
		proto.Item{ID: "later-manual", Seq: 2004, Compact: &proto.Compact{Trigger: "manual", PreTokens: 180902}},
	)
	fetch := func(after, limit int) ([]proto.Item, bool) {
		var page []proto.Item
		for _, it := range items {
			if it.Seq <= after {
				continue
			}
			page = append(page, it)
			if len(page) == limit {
				return page, true
			}
		}
		return page, false
	}

	if got := FindCompactBoundary(1, fetch); got != "requested" {
		t.Fatalf("first boundary after the tail = %q, want requested", got)
	}
	if got := FindCompactBoundary(2003, fetch); got != "later-manual" {
		t.Fatalf("boundary after the found one = %q, want later-manual", got)
	}
	if got := FindCompactBoundary(2004, fetch); got != "" {
		t.Fatalf("boundary past the stream = %q, want empty", got)
	}
	if got := FindCompactBoundary(1, nil); got != "" {
		t.Fatalf("nil page source = %q, want empty", got)
	}
}

func TestFindCompactBoundaryCodexCanonicalNotice(t *testing.T) {
	items := []proto.Item{
		{ID: "before", Seq: 1, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice},
		// A user message quoting the canonical notice text must never be treated as a boundary.
		{ID: "quoted", Seq: 2, Role: "user", Kind: proto.KindText, Text: transcript.CompactedNotice},
		{ID: "requested", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice},
		{ID: "later-manual", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice},
	}
	fetch := func(after, limit int) ([]proto.Item, bool) {
		var page []proto.Item
		for _, it := range items {
			if it.Seq > after && len(page) < limit {
				page = append(page, it)
			}
		}
		return page, false
	}

	// Strictly later than the tail sequence: the boundary at seq 1 is skipped.
	if got := FindCompactBoundary(1, fetch); got != "requested" {
		t.Fatalf("codex boundary = %q, want requested", got)
	}
	if got := FindCompactBoundary(3, fetch); got != "later-manual" {
		t.Fatalf("later codex boundary = %q, want later-manual", got)
	}
}
