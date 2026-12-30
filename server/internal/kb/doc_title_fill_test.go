package kb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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

func TestFillDocTitlesCapsAttemptsAndBacksOffUnreadableURLs(t *testing.T) {
	e := testEngine(t, nil)
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	// 4 newest URL-fallback docs fail lookup (exceeding max=3), followed by 2 older readable URL-fallback docs,
	// plus 1 older untitled doc that must be tried first ahead of URL-fallback docs.
	seed := []*Item{
		{
			Kind: KindDoc, ID: "untitled-0", Source: "example",
			URL: "https://docs.example.com/docx/untitled-0",
			At:  base.Add(-10 * time.Minute),
		},
		{
			Kind: KindDoc, ID: "good-0", Source: "example",
			URL: "https://docs.example.com/docx/good-0", Title: "https://docs.example.com/docx/good-0",
			At: base.Add(-2 * time.Minute),
		},
		{
			Kind: KindDoc, ID: "good-1", Source: "example",
			URL: "https://docs.example.com/docx/good-1", Title: "https://docs.example.com/docx/good-1",
			At: base.Add(-1 * time.Minute),
		},
	}
	for i := range 4 {
		id := fmt.Sprintf("bad-%d", i)
		url := "https://docs.example.com/docx/" + id
		seed = append(seed, &Item{
			Kind: KindDoc, ID: id, Source: "example",
			URL: url, Title: url,
			At: base.Add(time.Duration(i+1) * time.Minute),
		})
	}
	for _, it := range seed {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-populate connector backoff keys (both named source and empty source) to prove keepPrefix isolation.
	e.retries().docTitles.fail("example\x00connector-doc", "https://docs.example.com/docx/connector-doc")
	e.retries().docTitles.fail("\x00empty-source-doc", "https://docs.example.com/docx/empty-source-doc")

	failBad := true
	var asked []string
	lookup := func(_ context.Context, url string) (string, error) {
		asked = append(asked, url)
		id := url[len("https://docs.example.com/docx/"):]
		if failBad && strings.HasPrefix(id, "bad-") {
			switch id {
			case "bad-3":
				return "", errors.New("permission denied")
			case "bad-2":
				return url, nil
			default:
				return "", nil
			}
		}
		return "Resolved " + id, nil
	}

	// Round 1 (max=3): tries untitled-0 (succeeds), then newest bad-3 and bad-2 (both fail).
	// Total attempts capped at 3; returned count is 1 (only filled docs).
	filled := e.FillDocTitles(context.Background(), 3, lookup, nil)
	wantRound1 := []string{
		"https://docs.example.com/docx/untitled-0",
		"https://docs.example.com/docx/bad-3",
		"https://docs.example.com/docx/bad-2",
	}
	if !slices.Equal(asked, wantRound1) {
		t.Fatalf("round 1 asked = %v, want %v", asked, wantRound1)
	}
	if filled != 1 {
		t.Fatalf("round 1 filled = %d, want 1", filled)
	}
	if got, _ := e.Store.Item(KindDoc, "untitled-0"); got.Title != "Resolved untitled-0" {
		t.Fatalf("untitled-0 title = %q, want Resolved untitled-0", got.Title)
	}
	if !e.retries().docTitles.waits("example\x00connector-doc", "https://docs.example.com/docx/connector-doc", time.Now()) {
		t.Fatal("FillDocTitles pruned named connector docTitles backoff")
	}
	if !e.retries().docTitles.waits("\x00empty-source-doc", "https://docs.example.com/docx/empty-source-doc", time.Now()) {
		t.Fatal("FillDocTitles pruned empty-source connector docTitles backoff")
	}

	// Interleaving FillCollectDocTitles (with empty and named sources) must not prune FillDocTitles retries.
	e.FillCollectDocTitles(context.Background(), &scriptedTitleSource{}, "")
	e.FillCollectDocTitles(context.Background(), &scriptedTitleSource{}, "other")
	if !e.retries().docTitles.waits(fillDocTitlesRetryPrefix+"bad-3", "https://docs.example.com/docx/bad-3", time.Now()) {
		t.Fatal("FillCollectDocTitles pruned FillDocTitles backoff")
	}

	// Round 2 (max=3): skips backed-off bad-3 and bad-2; tries bad-1, bad-0 (both fail) and good-1 (succeeds).
	asked = nil
	filled = e.FillDocTitles(context.Background(), 3, lookup, nil)
	wantRound2 := []string{
		"https://docs.example.com/docx/bad-1",
		"https://docs.example.com/docx/bad-0",
		"https://docs.example.com/docx/good-1",
	}
	if !slices.Equal(asked, wantRound2) {
		t.Fatalf("round 2 asked = %v, want %v", asked, wantRound2)
	}
	if filled != 1 {
		t.Fatalf("round 2 filled = %d, want 1", filled)
	}
	if got, _ := e.Store.Item(KindDoc, "good-1"); got.Title != "Resolved good-1" {
		t.Fatalf("good-1 title = %q, want Resolved good-1", got.Title)
	}

	// Round 3 (max=3): skips all 4 backed-off bad-* docs and fills good-0.
	asked = nil
	filled = e.FillDocTitles(context.Background(), 3, lookup, nil)
	wantRound3 := []string{"https://docs.example.com/docx/good-0"}
	if !slices.Equal(asked, wantRound3) {
		t.Fatalf("round 3 asked = %v, want %v", asked, wantRound3)
	}
	if filled != 1 {
		t.Fatalf("round 3 filled = %d, want 1", filled)
	}
	if got, _ := e.Store.Item(KindDoc, "good-0"); got.Title != "Resolved good-0" {
		t.Fatalf("good-0 title = %q, want Resolved good-0", got.Title)
	}

	// Round 4 (immediate): all remaining docs are backed off, so zero lookups occur.
	asked = nil
	filled = e.FillDocTitles(context.Background(), 3, lookup, nil)
	if len(asked) != 0 || filled != 0 {
		t.Fatalf("round 4 asked=%v filled=%d, want none", asked, filled)
	}

	// Once backoff expires and the lookup succeeds, the 4 bad-* docs recover (capped at 3 then 1).
	failBad = false
	e.retries().docTitles.over()
	asked = nil
	if filled = e.FillDocTitles(context.Background(), 3, lookup, nil); filled != 3 || len(asked) != 3 {
		t.Fatalf("recovery round 1 asked=%d filled=%d, want 3/3", len(asked), filled)
	}
	asked = nil
	if filled = e.FillDocTitles(context.Background(), 3, lookup, nil); filled != 1 || len(asked) != 1 {
		t.Fatalf("recovery round 2 asked=%d filled=%d, want 1/1", len(asked), filled)
	}
	for i := range 4 {
		id := fmt.Sprintf("bad-%d", i)
		if got, _ := e.Store.Item(KindDoc, id); got.Title != "Resolved "+id {
			t.Fatalf("%s title = %q, want Resolved %s", id, got.Title, id)
		}
	}
}

func TestFillCollectDocTitlesPersistsLegacySourceOnFailedLookup(t *testing.T) {
	e := testEngine(t, nil)
	if err := e.Store.PutChat(&Chat{ID: "feed-chat", Source: "feed", Connector: "example"}); err != nil {
		t.Fatal(err)
	}
	for _, it := range []*Item{
		{
			Kind: KindDoc, ID: "legacy-empty", Where: "feed-chat",
			URL: "https://docs.example.com/docx/legacy-empty",
		},
		{
			Kind: KindDoc, ID: "legacy-url", Where: "feed-chat",
			URL:   "https://docs.example.com/docx/legacy-url",
			Title: "https://docs.example.com/docx/legacy-url",
		},
	} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}

	src := &scriptedTitleSource{fn: func(_ context.Context, url string) string {
		if strings.HasSuffix(url, "/legacy-url") {
			return url // raw URL echo must still count as failed lookup
		}
		return ""
	}}

	e.FillCollectDocTitles(context.Background(), src, "example")
	if len(src.asked) != 2 {
		t.Fatalf("round 1 asked %d docs, want 2 (%v)", len(src.asked), src.asked)
	}

	if got, _ := e.Store.Item(KindDoc, "legacy-empty"); got.Source != "example" || got.Title != "" {
		t.Fatalf("legacy-empty after failed lookup = %+v, want Source=example and empty Title", got)
	}
	if got, _ := e.Store.Item(KindDoc, "legacy-url"); got.Source != "example" || got.Title != got.URL {
		t.Fatalf("legacy-url after failed lookup = %+v, want Source=example and unchanged URL Title", got)
	}
	if !e.retries().docTitles.waits("example\x00legacy-empty", "https://docs.example.com/docx/legacy-empty", time.Now()) {
		t.Fatal("legacy-empty not backed off after failed lookup")
	}
	if !e.retries().docTitles.waits("example\x00legacy-url", "https://docs.example.com/docx/legacy-url", time.Now()) {
		t.Fatal("legacy-url not backed off after failed lookup")
	}

	// Immediate second round skips both backed-off legacy docs.
	src.asked = nil
	e.FillCollectDocTitles(context.Background(), src, "example")
	if len(src.asked) != 0 {
		t.Fatalf("round 2 asked %v, want none while backed off", src.asked)
	}
}
