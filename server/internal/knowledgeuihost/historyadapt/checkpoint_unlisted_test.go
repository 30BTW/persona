package historyadapt

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestHistoryAnchorsSummaryMatchesFullUnlistedAndCompletion(t *testing.T) {
	data := t.TempDir()

	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	c := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Source: testSource, Position: "1", At: at, Mine: true},
			// Empty source first followed by non-empty source must preserve legacy first-anchor semantics.
			{Chat: "unlisted-empty-first", Source: "", Position: "2", At: at, Mine: true},
			{Chat: "unlisted-empty-first", Source: "later-archive", Position: "3", At: at, Mine: true},
			{Chat: "unlisted-other", Source: "other-archive", Position: "4", At: at, Mine: true},
			// Unusable empty-position anchor must be ignored consistently by both summary and full load.
			{Chat: "unusable-no-pos", Source: "other-archive", Position: "", At: at, Mine: true},
		},
	}
	saveAnchorJournalTestCache(t, data, c, 0)
	c.Done = true
	c.Years[0].Done = true
	c.Years[0].Periods[0].Done = true
	c.addAnchor(history.HistoryAnchor{Chat: "unlisted-delta", Source: testSource, Position: "5", At: at, Mention: true})
	saveAnchorJournalTestCache(t, data, c, 1)

	summary, err := loadHistoryAnchorsSummary(data, testSource)
	if err != nil {
		t.Fatalf("loadHistoryAnchorsSummary: %v", err)
	}
	full, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatalf("loadHistoryAnchors: %v", err)
	}
	if !summary.Done || !summary.Since.Equal(since) || summary.Done != full.Done {
		t.Fatalf("summary completion mismatch: summary.done=%v full.done=%v covers=%v", summary.Done, full.Done, summary.Since.Equal(since))
	}
	want := []string{"g", "unlisted-empty-first", "unlisted-other", "unlisted-delta"}
	if !slices.Equal(summary.chatOrder, want) || !slices.Equal(full.chatOrder, want) {
		t.Fatalf("journal order mismatch: summary=%v full=%v", summary.chatOrder, full.chatOrder)
	}
	for _, sources := range []map[string]string{summary.chatSources, full.chatSources} {
		if sources["unlisted-empty-first"] != "" || sources["unlisted-other"] != "other-archive" || sources["unlisted-delta"] != testSource {
			t.Fatal("first source changed", sources)
		}
	}

	// Trailing garbage on a Format 1 snapshot line must fail loudly instead of silently truncating deltas.
	corruptData := t.TempDir()
	saveAnchorJournalTestCache(t, corruptData, c, 2)
	raw, err := os.ReadFile(historyAnchorsPath(corruptData, testSource))
	if err != nil {
		t.Fatal(err)
	}
	nl := strings.IndexByte(string(raw), '\n')
	corrupt := string(raw[:nl]) + " trailing-garbage\n" + string(raw[nl+1:])
	if err := os.WriteFile(historyAnchorsPath(corruptData, testSource), []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHistoryAnchors(corruptData, testSource); err == nil {
		t.Fatal("expected error for trailing garbage on Format 1 snapshot line")
	}

	m := history.SourceMessage{ID: "g-100", Position: "100", Mine: true, At: time.Now().UTC().Add(-124 * time.Hour).Truncate(time.Hour),
		SenderID: "u1", SenderName: "Alice Example", Type: "TEXT", Text: "SECRET text g #100."}
	evictYear := m.At.UTC().Year()
	evictSince := time.Date(evictYear, 1, 1, 0, 0, 0, 0, time.UTC)
	evictUntil := time.Date(evictYear, 12, 31, 23, 59, 59, 0, time.UTC)
	evictSeed := &historyAnchorsCache{
		Source: testSource,
		Since:  evictSince,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: evictYear, Since: evictSince, Until: evictUntil, Done: true,
			Periods: []historyAnchorPeriod{{Since: evictSince, Until: evictUntil, Done: true, Hits: 3}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: m.Position, At: m.At, Mine: true, Message: &m},
			{Chat: "other-1", Position: "1", At: m.At, Mine: true},
			{Chat: "other-2", Position: "2", At: m.At, Mine: true},
		},
	}
	saveAnchorJournalTestCache(t, data, evictSeed, 3)
	bounded, err := loadHistoryAnchorsWithLimits(data, testSource, 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !bounded.evicted {
		t.Fatal("expected evicted cache in syncPositions/unreadableHits check")
	}

	hits, err := bounded.anchorsForChat("g")
	if err != nil || len(hits) != 1 || hits[0].Message == nil || hits[0].Position != "100" || hits[0].Message.Text != m.Text || bounded.fullScanReloads != 0 {
		t.Fatal(hits, err)
	}
}
