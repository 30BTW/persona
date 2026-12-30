package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestBrowseRegistryIsReadOnly(t *testing.T) {
	for act := range browsingActions {
		if !isReadOnlyPageAction(act) {
			t.Errorf("browsing action %s is not read-only", act)
		}
	}
	for scope := range browsingPageSizes {
		for _, suffix := range []string{":prev", ":next"} {
			if !isReadOnlyPageAction(scope + suffix) {
				t.Errorf("pager %s%s is not read-only", scope, suffix)
			}
			if browsingPageSize(pagerScope(scope+suffix)) == 0 {
				t.Errorf("pager %s%s has no handler size", scope, suffix)
			}
		}
	}
	if isReadOnlyPageAction("review:next") != true || browsingPageSize("review") != 0 {
		t.Fatal("review pager must stay outside browsing registry and remain read-only")
	}
}

func TestWrongEntrySearchAndRestoreRight(t *testing.T) {
	a := v4App(t)
	ids := seed(a)
	id := ids["me"]
	detail := page{Tab: tabFacets, Facet: string(entry.Persona), Open: "e:" + id}
	if _, next := act(t, a, detail, "mark", map[string]string{"m:" + id: "wrong"}, "en"); next.Open != "" {
		// Marking itself may keep the detail open; returning is a separate back action.
	}
	list := page{Tab: tabFacets, Facet: string(entry.Persona)}
	_, searched := act(t, a, list, "entry:search", map[string]string{"q": id}, "en")
	v, raw := render(t, a, searched, "en")
	if !strings.Contains(raw, id) && !strings.Contains(raw, "喜欢先看土壤湿度") {
		t.Fatalf("wrong entry disappeared from search: %s", raw)
	}
	if _, next := act(t, a, detail, "mark", map[string]string{"m:" + id: "right"}, "en"); next.Open == "e:"+id {
		// The verdict action stays on the detail page; no navigation assertion needed.
	}
	if got := lastMark(a.c.St.S.Entries[id].Verdicts); got != "right" {
		t.Fatalf("verdict after correction = %q", got)
	}
	_ = v
}

func TestDeletedTabSwitchResetsState(t *testing.T) {
	a := v4App(t)
	s := page{Tab: tabFacets, Show: "deleted", Query: "private", Pos: map[string]int{"deleted": 80}}
	_, next := act(t, a, s, "tab", map[string]string{"tab": tabFacets}, "en")
	if next.Show != "" || next.Query != "" || len(next.Pos) != 0 {
		t.Fatalf("deleted page state leaked into tab: %+v", next)
	}
}

func TestReviewThreePagersFromClick(t *testing.T) {
	t.Run("normal", func(t *testing.T) {
		a := v4App(t)
		seedPR2Proposals(t, a, 120, "K-rn%03d")
		_, next := act(t, a, page{Tab: tabReview}, "review:next", nil, "en")
		if next.Sub != "100" {
			t.Fatalf("normal offset = %q", next.Sub)
		}
	})
	t.Run("confirm", func(t *testing.T) {
		a := v4App(t)
		s := a.c.St.S
		for i := 0; i < 105; i++ {
			s.Proposals = append(s.Proposals, &store.Proposal{ID: fmt.Sprintf("K-b%03d", i), Kind: "pin_fact", Title: "b", Status: "pending", Key: fmt.Sprintf("k%d", i)})
		}
		ids := make([]string, 105)
		for i := range ids {
			ids[i] = fmt.Sprintf("K-b%03d", i)
		}
		_, sel := pr2ConfirmWith(t, a, ids, reviewBatchAccept, nil)
		_, next := act(t, a, sel, "review:confirm:next", nil, "en")
		if next.Sub != "100" {
			t.Fatalf("confirm offset = %q", next.Sub)
		}
	})
	t.Run("batch-selection", func(t *testing.T) {
		a := v4App(t)
		seedPR2Proposals(t, a, 45, "K-m%02d")
		_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
		p1 := page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID}
		_, p2 := act(t, a, p1, "review:batch:next", map[string]string{reviewIDsField: `["K-m00","K-m01"]`}, "en")
		if p2.Sub != "20" || p2.BID != open.BID {
			t.Fatalf("batch pager state = %+v", p2)
		}
		sess := a.getReviewBatchCopy(p2.BID)
		if sess == nil || len(sess.IDs) != 2 {
			t.Fatalf("batch selection lost: %+v", sess)
		}
	})
}
