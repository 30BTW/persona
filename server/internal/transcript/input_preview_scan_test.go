package transcript

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestInputPreviewSelectionAndBoundaries(t *testing.T) {
	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	question := strings.Repeat("界", proto.InputPreviewRunes+1)
	reply := strings.Repeat("答", proto.InputAnswerRunes+1)
	items := []proto.Item{
		{ID: "q#0", Seq: 1, Role: "user", Kind: proto.KindImage},
		{ID: "q#1", Seq: 2, Role: "user", Kind: proto.KindText, TS: at, Text: question},
		{ID: "a", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "First answer"},
		{ID: "review", Seq: 4, Role: "user", Kind: proto.KindText, TS: at, Text: "Review body",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: " Release review "}},
		{ID: "b", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "Review answer"},
		{ID: "other", Seq: 6, Role: "user", Kind: proto.KindText, Text: "Not requested"},
		{ID: "c", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "Other answer"},
		{ID: "image", Seq: 8, Role: "user", Kind: proto.KindImage},
		{ID: "d", Seq: 9, Role: "assistant", Kind: proto.KindText, Text: reply},
	}
	rows := navigationTestRows(items)
	q := proto.UserInputPosition{ID: "q#0", Seq: 1, TS: at, Preview: strings.Repeat("界", proto.InputPreviewRunes-1) + "…", Answer: "First answer"}
	review := proto.UserInputPosition{ID: "review", Seq: 4, TS: at, Preview: "Release review", Answer: "Review answer"}
	image := proto.UserInputPosition{ID: "image", Seq: 8, Attachments: 1, Answer: strings.Repeat("答", proto.InputAnswerRunes)}
	// Requests may be out of order or repeated. A matching ID alone is not enough.
	refs := []proto.UserInputRef{image.Ref(), review.Ref(), q.Ref(), {ID: "other", Seq: 7}, q.Ref()}
	for _, tc := range []struct {
		name               string
		refs               []proto.UserInputRef
		plain, highlighted []proto.UserInputPosition
	}{
		{"selected", refs, []proto.UserInputPosition{q, image}, []proto.UserInputPosition{q, review, image}},
		{"unselected boundary", []proto.UserInputRef{q.Ref()}, []proto.UserInputPosition{q}, []proto.UserInputPosition{q}},
		{"empty", nil, []proto.UserInputPosition{}, []proto.UserInputPosition{}},
		{"miss", []proto.UserInputRef{{ID: "other", Seq: 7}}, []proto.UserInputPosition{}, []proto.UserInputPosition{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(path string, got, want []proto.UserInputPosition) {
				t.Helper()
				if got == nil || !slices.EqualFunc(got, want, proto.UserInputPosition.Equal) {
					t.Errorf("%s: got %#v, want %#v", path, got, want)
				}
			}
			check("items", UserInputPreviewsFor(items, tc.refs), tc.plain)
			check("highlighted items", UserInputPreviewsForWithHighlights(items, tc.refs), tc.highlighted)
			check("rows", NavigationInputPreviews(rows, tc.refs, false), tc.plain)
			check("highlighted rows", NavigationInputPreviews(rows, tc.refs, true), tc.highlighted)
		})
	}
}

func BenchmarkInputPreviewSelection(b *testing.B) {
	// One full preview window with a mix of selected user and non-user turns.
	var items []proto.Item
	var refs []proto.UserInputRef
	for i := range proto.InputPreviewLines / 2 {
		it := proto.Item{ID: fmt.Sprintf("q%d", i), Seq: 2*i + 1, Role: "user", Kind: proto.KindText, Text: "Please check the build."}
		if i%5 == 0 {
			it.Source = &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Build review"}
		}
		if i%4 == 0 {
			refs = append(refs, proto.UserInputRef{ID: proto.UserInputItemID(it.ID), Seq: it.Seq})
		}
		items = append(items, it, proto.Item{ID: fmt.Sprintf("a%d", i), Seq: it.Seq + 1, Role: "assistant", Kind: proto.KindText, Text: "The **build** passed."})
	}
	rows := navigationTestRows(items)
	b.Run("items/plain", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			UserInputPreviewsFor(items, refs)
		}
	})
	b.Run("items/highlights", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			UserInputPreviewsForWithHighlights(items, refs)
		}
	})
	b.Run("rows/plain", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			NavigationInputPreviews(rows, refs, false)
		}
	})
	b.Run("rows/highlights", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			NavigationInputPreviews(rows, refs, true)
		}
	})
}
