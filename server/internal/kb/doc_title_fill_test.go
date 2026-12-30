package kb

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

type scriptedTitleSource struct {
	items []kbwire.Item
	fn    func(ctx context.Context, url string) string
	asked []string
}

func (s *scriptedTitleSource) Items(context.Context) ([]kbwire.Item, error) { return s.items, nil }
func (s *scriptedTitleSource) DocTitle(ctx context.Context, url string) string {
	s.asked = append(s.asked, url)
	if s.fn != nil {
		return s.fn(ctx, url)
	}
	return ""
}

func TestFillCollectDocTitlesDoesNotPoisonTitleAndBacksOffFailures(t *testing.T) {
	e := testEngine(t, nil)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	// 12 untitled documents: the newest 10 fail lookup first, while the older 2 succeed once reached.
	for i := range 12 {
		id := fmt.Sprintf("doc-%02d", i)
		if err := e.Store.PutItem(&Item{
			Kind:   KindDoc,
			ID:     id,
			Source: "example",
			URL:    "https://docs.example.com/docx/" + id,
			At:     base.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	failNewest := true
	src := &scriptedTitleSource{fn: func(_ context.Context, url string) string {
		if failNewest && url >= "https://docs.example.com/docx/doc-02" {
			if url == "https://docs.example.com/docx/doc-11" {
				return url // returning the raw URL must count as an unresolved title
			}
			return ""
		}
		return "Readable " + url[len("https://docs.example.com/docx/"):]
	}}

	// Round 1 tries the 10 newest docs (doc-11 .. doc-02), fails all 10, leaves Title empty, and backs them off.
	e.FillCollectDocTitles(context.Background(), src, "example")
	if len(src.asked) != 10 {
		t.Fatalf("round 1 asked %d docs, want 10", len(src.asked))
	}
	for i := 2; i < 12; i++ {
		id := fmt.Sprintf("doc-%02d", i)
		if it, _ := e.Store.Item(KindDoc, id); it.Title != "" {
			t.Fatalf("failed lookup poisoned %s title to %q", id, it.Title)
		}
	}
	if e.retries().docTitles.len() != 10 {
		t.Fatalf("backed off = %d, want 10", e.retries().docTitles.len())
	}

	// Round 2 skips the 10 backed-off docs and fills the remaining 2 readable docs instead of starving them.
	src.asked = nil
	e.FillCollectDocTitles(context.Background(), src, "example")
	if len(src.asked) != 2 {
		t.Fatalf("round 2 asked %d docs, want 2 (%v)", len(src.asked), src.asked)
	}
	for _, id := range []string{"doc-00", "doc-01"} {
		if it, _ := e.Store.Item(KindDoc, id); it.Title != "Readable "+id {
			t.Fatalf("%s title = %q, want %q", id, it.Title, "Readable "+id)
		}
	}

	// Once backoff expires and the connector can resolve titles, the earlier 10 recover cleanly.
	failNewest = false
	e.retries().docTitles.over()
	src.asked = nil
	e.FillCollectDocTitles(context.Background(), src, "example")
	if len(src.asked) != 10 {
		t.Fatalf("round 3 asked %d docs, want 10", len(src.asked))
	}
	if e.retries().docTitles.len() != 0 {
		t.Fatalf("retries after recovery = %d, want 0", e.retries().docTitles.len())
	}
	for i := 2; i < 12; i++ {
		id := fmt.Sprintf("doc-%02d", i)
		if it, _ := e.Store.Item(KindDoc, id); it.Title != "Readable "+id {
			t.Fatalf("recovered %s title = %q, want %q", id, it.Title, "Readable "+id)
		}
	}
}

func TestFillCollectDocTitlesHealsLegacyURLFallbackAndPrioritizesUntitled(t *testing.T) {
	sel := Defaults()
	sel.SetItem(SelectionItem{Source: "example", Kind: ItemDoc, ID: "blocked", Read: false})
	e := docSelEngine(t, &sel)
	var indexed []string
	e.Index = func(kind, id, name string, _ Tagging, _ string, _ time.Time) {
		indexed = append(indexed, kind+"/"+id+"="+name)
	}
	tagged := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	seed := []*Item{
		{
			Kind: KindDoc, ID: "legacy-old", Source: "example",
			URL: "https://docs.example.com/docx/legacy-old", Title: "https://docs.example.com/docx/legacy-old",
			At: base.Add(-2 * time.Hour),
		},
		{
			Kind: KindDoc, ID: "legacy-new", Source: "example",
			URL: "https://docs.example.com/docx/legacy-new", Title: "https://docs.example.com/docx/legacy-new",
			Content: "body", At: base.Add(-time.Hour),
			Tagging: Tagging{TaggedAt: tagged},
		},
		{
			Kind: KindDoc, ID: "fresh-untitled", Source: "example",
			URL: "https://docs.example.com/docx/fresh-untitled",
			At:  base.Add(-3 * time.Hour),
		},
		{
			Kind: KindDoc, ID: "locked-url", Source: "example",
			URL: "https://docs.example.com/docx/locked-url", Title: "https://docs.example.com/docx/locked-url",
			Tagging: Tagging{LockedFields: []string{"title"}},
		},
		{
			Kind: KindDoc, ID: "blocked", Source: "example",
			URL: "https://docs.example.com/docx/blocked", Title: "https://docs.example.com/docx/blocked",
		},
		{
			Kind: KindDoc, ID: "already-readable", Source: "example",
			URL: "https://docs.example.com/docx/already-readable", Title: "Release Checklist",
		},
		{
			Kind: KindDoc, ID: "other-source", Source: "other",
			URL: "https://docs.example.com/docx/other-source",
		},
	}
	for _, it := range seed {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Keep an unrelated source's backoff intact when "example" prunes its own retries.
	e.retries().docTitles.fail("other\x00other-source", "https://docs.example.com/docx/other-source")

	src := &scriptedTitleSource{fn: func(_ context.Context, url string) string {
		return "Title " + url[len("https://docs.example.com/docx/"):]
	}}
	e.FillCollectDocTitles(context.Background(), src, "example")

	wantOrder := []string{
		"https://docs.example.com/docx/fresh-untitled",
		"https://docs.example.com/docx/legacy-new",
		"https://docs.example.com/docx/legacy-old",
	}
	if !slices.Equal(src.asked, wantOrder) {
		t.Fatalf("lookup order = %v, want %v", src.asked, wantOrder)
	}
	if got, _ := e.Store.Item(KindDoc, "legacy-new"); got.Title != "Title legacy-new" || got.Content != "body" || !got.TaggedAt.IsZero() {
		t.Fatalf("legacy-new after heal = %+v", got)
	}
	if got, _ := e.Store.Item(KindDoc, "locked-url"); got.Title != got.URL {
		t.Fatalf("locked-url changed: %+v", got)
	}
	if got, _ := e.Store.Item(KindDoc, "blocked"); got.Title != got.URL {
		t.Fatalf("blocked doc changed: %+v", got)
	}
	if got, _ := e.Store.Item(KindDoc, "already-readable"); got.Title != "Release Checklist" {
		t.Fatalf("readable doc changed: %+v", got)
	}
	if !slices.Contains(indexed, "docs/legacy-new=Title legacy-new") {
		t.Fatalf("index not updated: %v", indexed)
	}
	if !e.retries().docTitles.waits("other\x00other-source", "https://docs.example.com/docx/other-source", time.Now()) {
		t.Fatal("pruning example retries dropped another source's backoff")
	}
}

func TestMergeCanonicalUpgradesMissingOrURLTitleOnSameRevision(t *testing.T) {
	e := testEngine(t, nil)
	tagged := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)

	for _, it := range []*Item{
		{
			Kind: KindDoc, ID: "stub-url", Source: "example", Where: "example-chat",
			URL:   "https://docs.example.com/docx/stub-url",
			Title: "https://docs.example.com/docx/stub-url",
		},
		{
			Kind: KindDoc, ID: "stub-empty", Source: "example", Where: "example-chat",
			URL: "https://docs.example.com/docx/stub-empty",
		},
		{
			Kind: KindDoc, ID: "already-titled", Source: "example",
			URL: "https://docs.example.com/docx/already-titled", Title: "Original Title",
			CanonicalKey: "doc:already-titled", Revision: 2, Content: "body", BodyHash: "h1",
			Tagging: Tagging{TaggedAt: tagged},
		},
		{
			Kind: KindDoc, ID: "locked-stub", Source: "example",
			URL:   "https://docs.example.com/docx/locked-stub",
			Title: "https://docs.example.com/docx/locked-stub",
			Tagging: Tagging{
				LockedFields: []string{"title"},
			},
		},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	_, err := e.IngestItems(context.Background(), "example", []kbwire.Item{
		{
			Kind: KindDoc, ID: "stub-url", Title: "Architecture Design",
			URL: "https://docs.example.com/docx/stub-url", CanonicalKey: "doc:stub-url",
			Signals: []string{kbwire.SignalViewed},
		},
		{
			Kind: KindDoc, ID: "stub-empty", Title: "Launch Runbook",
			URL: "https://docs.example.com/docx/stub-empty", CanonicalKey: "doc:stub-empty",
			Signals: []string{kbwire.SignalAuthored},
		},
		{
			Kind: KindDoc, ID: "already-titled", Title: "Different Same-Rev Title",
			URL: "https://docs.example.com/docx/already-titled", CanonicalKey: "doc:already-titled",
			Revision: 2, Content: "body", BodyHash: "h1",
		},
		{
			Kind: KindDoc, ID: "locked-stub", Title: "Should Not Replace Locked",
			URL: "https://docs.example.com/docx/locked-stub", CanonicalKey: "doc:locked-stub",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got, _ := e.Store.Item(KindDoc, "stub-url"); got.Title != "Architecture Design" || got.CanonicalKey != "doc:stub-url" {
		t.Fatalf("stub-url = %+v, want upgraded title", got)
	}
	if got, _ := e.Store.Item(KindDoc, "stub-empty"); got.Title != "Launch Runbook" || got.CanonicalKey != "doc:stub-empty" {
		t.Fatalf("stub-empty = %+v, want upgraded title", got)
	}
	if got, _ := e.Store.Item(KindDoc, "already-titled"); got.Title != "Original Title" || !got.TaggedAt.Equal(tagged) {
		t.Fatalf("already-titled overwritten on DecideSame: %+v", got)
	}
	if got, _ := e.Store.Item(KindDoc, "locked-stub"); got.Title != got.URL {
		t.Fatalf("locked-stub title replaced: %+v", got)
	}
}

func TestFillDocTitlesRepairsURLFallback(t *testing.T) {
	e := testEngine(t, nil)
	for _, it := range []*Item{
		{
			Kind: KindDoc, ID: "url-title", Source: "example",
			URL: "https://docs.example.com/docx/url-title", Title: "https://docs.example.com/docx/url-title",
		},
		{
			Kind: KindDoc, ID: "locked", Source: "example",
			URL: "https://docs.example.com/docx/locked", Title: "https://docs.example.com/docx/locked",
			Tagging: Tagging{LockedFields: []string{"title"}},
		},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	n := e.FillDocTitles(context.Background(), 10, func(_ context.Context, url string) (string, error) {
		return "Spec Summary", nil
	}, nil)
	if n != 1 {
		t.Fatalf("filled = %d, want 1", n)
	}
	if got, _ := e.Store.Item(KindDoc, "url-title"); got.Title != "Spec Summary" {
		t.Fatalf("url-title = %q, want Spec Summary", got.Title)
	}
	if got, _ := e.Store.Item(KindDoc, "locked"); got.Title != got.URL {
		t.Fatalf("locked title changed: %q", got.Title)
	}
}
