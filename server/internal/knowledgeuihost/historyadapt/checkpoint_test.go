package historyadapt

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestAnchorDeltaOnlyChanges(t *testing.T) {
	data := t.TempDir()
	c := &historyAnchorsCache{Source: testSource}
	a := history.HistoryAnchor{Chat: "room", Position: "1"}
	now := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	save := func() {
		t.Helper()
		if err := saveHistoryAnchors(data, testSource, c, now); err != nil {
			t.Fatal(err)
		}
	}
	if add, up := c.addAnchor(a); !add || up {
		t.Fatal("new key")
	}
	save()
	for _, update := range []history.HistoryAnchor{
		{Mine: true}, {Mention: true}, {At: now}, {Source: "archive"}, {Message: &history.SourceMessage{At: now}},
	} {
		update.Chat, update.Position = a.Chat, a.Position
		if add, up := c.addAnchor(update); add || !up {
			t.Fatalf("missing upgrade: %+v", update)
		}
		if add, up := c.addAnchor(update); add || up {
			t.Fatal("unchanged hit counted")
		}
	}
	if len(c.pendingAnchors) != 1 || c.pendingAnchors[0] != c.Anchors[0] {
		t.Fatal("pending upgrades were not merged")
	}
	save()
	for range 250 {
		if add, up := c.addAnchor(c.Anchors[0]); add || up {
			t.Fatal("duplicate reported as changed")
		}
	}
	if len(c.pendingAnchors) != 0 {
		t.Fatal("repeated hits queued")
	}
	save()
	raw, err := os.ReadFile(historyAnchorsPath(data, testSource))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if strings.Contains(lines[len(lines)-1], `"anchors"`) {
		t.Fatal("unchanged anchors written to delta")
	}
	got, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Anchors) != 1 || !got.Anchors[0].Mine || !got.Anchors[0].Mention || got.Anchors[0].Message == nil || got.Anchors[0].Source != "archive" || !got.Anchors[0].At.Equal(now) {
		t.Fatal("upgrade lost on replay")
	}
}

func TestAnchorCheckpointEquality(t *testing.T) {
	for _, p := range []historyAnchorPeriod{{CursorPeak: 1}, {Pages: 1}, {MinSeenAt: time.Unix(1, 0)}, {MaxSeenAt: time.Unix(1, 0)}, {Descending: true}} {
		if historyAnchorYearEqual(historyAnchorYear{Periods: []historyAnchorPeriod{p}}, historyAnchorYear{Periods: []historyAnchorPeriod{{}}}) {
			t.Fatalf("missed checkpoint change %+v", p)
		}
	}
	if historyAnchorYearEqual(historyAnchorYear{Split: true}, historyAnchorYear{}) {
		t.Fatal("missed split flag")
	}
}
func writeLegacyAnchorCache(t *testing.T, data string, c *historyAnchorsCache) {
	t.Helper()
	if err := writeJSONFile(historyAnchorsPath(data, testSource), c); err != nil {
		t.Fatal(err)
	}
}
func TestHistoryAnchorsFiftyPageWritesStayProportionalToNewData(t *testing.T) {
	const pages = 50
	var appendBySize []int64
	for _, initialAnchors := range []int{200, 4000} {
		t.Run(fmt.Sprintf("existing-%d", initialAnchors), func(t *testing.T) {
			at := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
			since := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			until := time.Date(2026, 3, 31, 23, 59, 59, 0, time.UTC)
			var newBytes int64
			calls := 0
			answer := func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
				i := calls
				if i == 0 && q.Cursor != "" || i > 0 && q.Cursor != fmt.Sprintf("next-page-%d", i) || !q.Since.Equal(since) || !q.Until.Equal(until) {
					t.Fatal("paging", i, q)
				}
				calls++
				a := history.HistoryAnchor{
					Chat: "g", Position: strconv.Itoa(10000 + i), At: at.Add(time.Duration(i) * time.Minute), Mine: true,
				}
				raw, err := json.Marshal(a)
				if err != nil {
					t.Fatal(err)
				}
				newBytes += int64(len(raw))
				ans := history.HistoryAnchors{Anchors: []history.HistoryAnchor{a}}
				if i < pages-1 {
					ans.More = true
					ans.Next = fmt.Sprintf("next-page-%d", i+1)
					newBytes += int64(len(ans.Next))
				}
				return ans, nil
			}

			data := t.TempDir()
			c := &historyAnchorsCache{
				Source: testSource,
				Since:  since,
				Years: []historyAnchorYear{{
					Year: 2026, Since: since, Until: until,
					Periods: []historyAnchorPeriod{{Since: since, Until: until}},
				}},
			}
			for i := 0; i < initialAnchors; i++ {
				pos := strconv.Itoa(i)
				msg := history.SourceMessage{
					ID: "old-" + pos, Position: pos, At: at, Mine: true, Text: strings.Repeat("x", 256),
				}
				c.Anchors = append(c.Anchors, history.HistoryAnchor{
					Chat: "old", Position: pos, At: at, Mine: true, Message: &msg,
				})
			}
			writeLegacyAnchorCache(t, data, c)
			info, err := os.Stat(historyAnchorsPath(data, testSource))
			if err != nil {
				t.Fatal(err)
			}
			baseSize := info.Size()

			loaded, err := loadHistoryAnchors(data, testSource)
			if err != nil {
				t.Fatal(err)
			}
			err = searchJournal(t, data, c.Years[0], loaded, answer, func(c *historyAnchorsCache, op engineOp) bool {
				return op.Op == "saveIndex" && c.Years[0].Done
			})
			if err != nil || !loaded.Years[0].Done || loaded.Years[0].Hits != initialAnchors+pages {
				t.Fatal("journal", err, loaded.Years[0])
			}
			if calls != pages {
				t.Fatalf("search calls = %d, want %d", calls, pages)
			}
			if loaded.fullWrites != 1 {
				t.Fatalf("full snapshot writes = %d, want exactly the one migration write", loaded.fullWrites)
			}
			finalInfo, err := os.Stat(historyAnchorsPath(data, testSource))
			if err != nil {
				t.Fatal(err)
			}
			if want := loaded.fullBytes + loaded.appendBytes; finalInfo.Size() != want {
				t.Fatalf("final file size = %d, snapshot %d + appends %d = %d",
					finalInfo.Size(), loaded.fullBytes, loaded.appendBytes, want)
			}
			if loaded.maxAppendBytes > 64<<10 {
				t.Fatalf("largest page delta = %d bytes, want <= 64KiB independent of the %d-byte store", loaded.maxAppendBytes, baseSize)
			}

			// Each page contributes its anchor and cursor bytes plus a bounded allowance for its period/year
			// metadata. Total writes may be one old-size snapshot plus a constant factor of that new progress data;
			// it must not be N full rewrites of the existing anchor store.
			newProgressBudget := newBytes + pages*1024
			if got, limit := loaded.writeBytes, baseSize+4*newProgressBudget; got > limit {
				t.Fatalf("wrote %d bytes for %d pages, limit %d (snapshot %d, new progress %d, appends %d)",
					got, pages, limit, baseSize, newProgressBudget, loaded.appendBytes)
			}
			t.Logf("pages=%d base=%d total_written=%d appended=%d max_delta=%d new_progress=%d",
				pages, baseSize, loaded.writeBytes, loaded.appendBytes, loaded.maxAppendBytes, newProgressBudget)
			appendBySize = append(appendBySize, loaded.appendBytes)
		})
	}
	if len(appendBySize) != 2 {
		t.Fatalf("scaling cases = %d, want 2", len(appendBySize))
	}
	small, large := appendBySize[0], appendBySize[1]
	if large > small+small/5+4096 {
		t.Fatalf("page deltas grew with the existing store: small=%d large=%d", small, large)
	}
}

func TestHistoryAnchorsCacheEvictedRescanDoesNotInflateHits(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Hits: 5}},
		}},
	}
	for i := range 5 {
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     fmt.Sprintf("c-%d", i),
			Position: "1",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
		})
	}
	aggregateHistoryAnchorYear(&seed.Years[0])
	saveAnchorJournalTestCache(t, data, seed, 0)

	c, err := loadHistoryAnchorsWithLimits(data, testSource, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted {
		t.Fatal("expected evicted cache")
	}

	first := history.HistoryAnchor{Chat: "c-0", Position: "1", At: at, Mine: true}
	pages := [][]history.HistoryAnchor{
		{first, first}, {{Chat: "c-0", Position: "1", At: at, Mention: true}}, {{Chat: "c-0", Position: "2", At: at.Add(time.Hour), Mine: true}},
	}
	sent, logged := 0, 0
	var reloads int64
	err = searchJournal(t, data, seed.Years[0], c, func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
		reloads = c.reloadCount
		if sent >= len(pages) {
			t.Fatal("extra search")
		}
		ans := history.HistoryAnchors{Anchors: pages[sent]}
		sent++
		if sent < len(pages) {
			ans.More = true
			ans.Next = strconv.Itoa(sent)
		}
		return ans, nil
	}, func(c *historyAnchorsCache, op engineOp) bool {
		if op.Op == "stageHits" && sent == 1 && (len(c.pendingAnchors) != 0 || c.reloadCount-reloads > 1 || c.fullScanReloads != 0) {
			t.Fatal("rescan amplification", c.reloadCount, c.fullScanReloads, len(c.pendingAnchors))
		}
		if l, ok := searchLog(t, op); ok {
			want := [3][2]int{{0, 0}, {0, 1}, {1, 0}}
			if logged >= len(want) || [2]int{l.New, l.Upgraded} != want[logged] {
				t.Fatalf("merge %d %+v", logged, l)
			}
			logged++
		}
		if op.Op == "saveIndex" && c.Years[0].Hits != []int{5, 5, 5, 6}[sent] {
			t.Fatal("inflated", sent, c.Years[0])
		}
		return logged == 3 && c.Years[0].Hits == 6
	})
	if err != nil || logged != 3 || sent != 3 || c.Years[0].Hits != 6 {
		t.Fatal(err, sent, logged, c.Years)
	}
}
