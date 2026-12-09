package histguard_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestIsAgyHistorySession(t *testing.T) {
	const uuid = "11111111-2222-4333-8444-555555555555"
	cases := []struct {
		sid  string
		want bool
	}{
		{"agy-" + uuid, true},
		{"desktop-agy-" + uuid, true},
		{"agyr-" + uuid, true},
		{"agy-ABCDEF01-2345-4678-9abc-def012345678", true},
		{uuid, false},
		{"codex-" + uuid, false},
		{"desktop-claude-" + uuid, false},
		{"desktop-agyr-" + uuid, false},
		{"agy-w1-p1", false},
		{"agy-deadbeef", false},
		{"main-chat", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := histguard.IsAgyHistorySession(tc.sid); got != tc.want {
			t.Errorf("IsAgyHistorySession(%q) = %v, want %v", tc.sid, got, tc.want)
		}
	}
}

func TestNeedsLiveImageHydration(t *testing.T) {
	const (
		agyCLI     = "agy-11111111-2222-4333-8444-555555555555"
		agyDesktop = "desktop-agy-11111111-2222-4333-8444-555555555555"
		agyRemote  = "agyr-11111111-2222-4333-8444-555555555555"
		claudeSID  = "11111111-2222-4333-8444-555555555555"
		codexSID   = "codex-11111111-2222-4333-8444-555555555555"
	)

	bound := func(t *testing.T, it proto.Item) conversationlog.Item {
		t.Helper()
		row, err := conversationlog.Bound(it)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}

	lazyImg := bound(t, proto.Item{
		ID: "step-1#media0", Seq: 1, Role: "user", Kind: proto.KindImage,
		Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true},
	})
	if lazyImg.Complete {
		t.Fatal("precondition: lazy image row must be Complete=false")
	}

	overflowImg := bound(t, proto.Item{
		ID: "step-2#media0", Seq: 2, Role: "user", Kind: proto.KindImage,
		Image: &proto.Image{Mime: "image/png", Data: strings.Repeat("a", conversationlog.MaxItemBytes)},
	})
	if overflowImg.Complete || overflowImg.SourceBytes <= conversationlog.MaxItemBytes {
		t.Fatalf("precondition: overflow image row must exceed MaxItemBytes: complete=%v bytes=%d", overflowImg.Complete, overflowImg.SourceBytes)
	}

	truncatedImg := bound(t, proto.Item{
		ID: "step-3#media0", Seq: 3, Role: "user", Kind: proto.KindImage,
		FullSize: 12000,
		Image:    &proto.Image{Mime: "image/png", Data: "", Lazy: true},
	})

	foldedImg := bound(t, proto.Item{
		ID: "step-4#media0", Seq: 4, Role: "assistant", Kind: proto.KindImage,
		Fold:  &proto.Fold{Tools: 2},
		Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true},
	})

	textWithLazyImg := bound(t, proto.Item{
		ID: "step-5#0", Seq: 5, Role: "user", Kind: proto.KindText, Text: "caption",
		Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true},
	})

	nonLazyEmptyImg := bound(t, proto.Item{
		ID: "step-6#media0", Seq: 6, Role: "user", Kind: proto.KindImage,
		Image: &proto.Image{Mime: "image/png", Data: "", Lazy: false},
	})

	completeInlineImg := bound(t, proto.Item{
		ID: "step-7#media0", Seq: 7, Role: "user", Kind: proto.KindImage,
		Image: &proto.Image{Mime: "image/png", Data: "eA=="},
	})

	incompleteNonImg := bound(t, proto.Item{
		ID: "step-8#0", Seq: 8, Role: "user", Kind: proto.KindToolResult, Text: "preview", FullSize: 90000,
	})

	lazyWithDataImg := bound(t, proto.Item{
		ID: "step-9#media0", Seq: 9, Role: "user", Kind: proto.KindImage,
		Image: &proto.Image{Mime: "image/png", Data: "eA==", Lazy: true},
	})

	cases := []struct {
		name       string
		sid        string
		lazyImages bool
		row        conversationlog.Item
		maxBytes   int
		want       bool
	}{
		{"agy cli lazy image without lazy_images hits postgres", agyCLI, false, lazyImg, conversationlog.MaxItemBytes, false},
		{"agy desktop lazy image without lazy_images hits postgres", agyDesktop, false, lazyImg, conversationlog.MaxItemBytes, false},
		{"agy remote lazy image without lazy_images hits postgres", agyRemote, false, lazyImg, conversationlog.MaxItemBytes, false},
		{"claude lazy image without lazy_images bypasses postgres", claudeSID, false, lazyImg, conversationlog.MaxItemBytes, true},
		{"codex lazy image without lazy_images bypasses postgres", codexSID, false, lazyImg, conversationlog.MaxItemBytes, true},
		{"claude lazy image with lazy_images=true hits postgres", claudeSID, true, lazyImg, conversationlog.MaxItemBytes, false},
		{"agy overflow skeleton image bypasses postgres", agyCLI, false, overflowImg, conversationlog.MaxItemBytes, true},
		{"agy image with FullSize>0 bypasses postgres", agyCLI, false, truncatedImg, conversationlog.MaxItemBytes, true},
		{"agy image with Fold!=nil bypasses postgres", agyCLI, false, foldedImg, conversationlog.MaxItemBytes, true},
		{"agy non-image kind carrying lazy image bypasses postgres", agyCLI, false, textWithLazyImg, conversationlog.MaxItemBytes, true},
		{"agy non-lazy empty image bypasses postgres", agyCLI, false, nonLazyEmptyImg, conversationlog.MaxItemBytes, true},
		{"agy complete inline image hits postgres", agyCLI, false, completeInlineImg, conversationlog.MaxItemBytes, false},
		{"agy incomplete row with non-empty image data bypasses postgres", agyCLI, false, lazyWithDataImg, conversationlog.MaxItemBytes, true},
		{"agy fail-closed when maxItemBytes<=0", agyCLI, false, lazyImg, 0, true},
		{"non-image incomplete row does not trigger image hydration bailout", agyCLI, false, incompleteNonImg, conversationlog.MaxItemBytes, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := histguard.NeedsLiveImageHydration(tc.sid, tc.lazyImages, tc.row.Complete, tc.row.SourceBytes, tc.maxBytes, tc.row.Item)
			if got != tc.want {
				t.Fatalf("NeedsLiveImageHydration = %v, want %v", got, tc.want)
			}
		})
	}

	for _, badSourceBytes := range []int{0, -1} {
		if !histguard.NeedsLiveImageHydration(agyCLI, false, false, badSourceBytes, conversationlog.MaxItemBytes, lazyImg.Item) {
			t.Fatalf("NeedsLiveImageHydration with sourceBytes=%d must fail closed to true", badSourceBytes)
		}
	}
}
