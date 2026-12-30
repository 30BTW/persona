package historyadapt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func anchorJournalTestCache() *historyAnchorsCache {
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	msg := history.SourceMessage{ID: "m-1", Position: "42", At: at, Mine: true}
	return &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
		Anchors: []history.HistoryAnchor{{Chat: "g", Position: "42", At: at, Mine: true, Message: &msg}},
	}
}

func saveAnchorJournalTestCache(t *testing.T, data string, c *historyAnchorsCache, second int) {
	t.Helper()
	now := time.Date(2026, 12, 10, 12, 0, second, 0, time.UTC)
	if err := saveHistoryAnchors(data, testSource, c, now); err != nil {
		t.Fatalf("save anchors: %v", err)
	}
}

func anchorStateJSON(t *testing.T, c *historyAnchorsCache) []byte {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertAnchorStateEqual(t *testing.T, got, want *historyAnchorsCache) {
	t.Helper()
	g, w := anchorStateJSON(t, got), anchorStateJSON(t, want)
	if !bytes.Equal(g, w) {
		t.Fatalf("anchor state differs:\n got %s\nwant %s", g, w)
	}
}

func TestHistoryAnchorsAppendReloadMatchesFullWrite(t *testing.T) {
	data := t.TempDir()
	c := anchorJournalTestCache()
	saveAnchorJournalTestCache(t, data, c, 0)
	if c.fullWrites != 1 {
		t.Fatalf("first save made %d full writes, want one snapshot", c.fullWrites)
	}

	at := time.Date(2026, 5, 11, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 6; i++ {
		p := &c.Years[0].Periods[0]
		p.Cursor = fmt.Sprintf("page-%d", i)
		p.Hits++
		aggregateHistoryAnchorYear(&c.Years[0])
		c.addAnchor(history.HistoryAnchor{
			Chat: "g", Position: strconv.Itoa(100 + i), At: at.Add(time.Duration(i) * time.Minute), Mine: true,
		})
		saveAnchorJournalTestCache(t, data, c, i)
	}
	if c.fullWrites != 1 {
		t.Fatalf("page saves made %d full writes after the snapshot, want none", c.fullWrites)
	}
	if c.appendBytes == 0 || c.writeBytes <= c.appendBytes {
		t.Fatalf("write accounting: total=%d append=%d", c.writeBytes, c.appendBytes)
	}

	got, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}

	// Write the same expected state through the old whole-file encoder and read it through the compatibility entry.
	fullData := t.TempDir()
	legacy := *c
	legacy.Format = 0
	if err := writeJSONFile(historyAnchorsPath(fullData, testSource), &legacy); err != nil {
		t.Fatal(err)
	}
	want, err := loadHistoryAnchors(fullData, testSource)
	if err != nil {
		t.Fatal(err)
	}
	assertAnchorStateEqual(t, got, want)
	if got.Years[0].Periods[0].Cursor != "page-6" || len(got.Anchors) != 7 {
		t.Fatalf("reload lost progress: cursor=%q anchors=%d", got.Years[0].Periods[0].Cursor, len(got.Anchors))
	}
}

func TestHistoryAnchorsCompactionPreservesState(t *testing.T) {
	data := t.TempDir()
	c := anchorJournalTestCache()
	saveAnchorJournalTestCache(t, data, c, 0)
	for i := 1; i <= 5; i++ {
		p := &c.Years[0].Periods[0]
		p.Cursor = fmt.Sprintf("before-compact-%d", i)
		p.Hits++
		aggregateHistoryAnchorYear(&c.Years[0])
		c.addAnchor(history.HistoryAnchor{
			Chat: "g", Position: strconv.Itoa(200 + i),
			At: time.Date(2026, 5, 11, 12, i, 0, 0, time.UTC), Mine: true,
		})
		saveAnchorJournalTestCache(t, data, c, i)
	}

	before, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	before.needsCompact = true
	saveAnchorJournalTestCache(t, data, before, 9)
	if before.fullWrites != 1 || before.deltaBytes != 0 {
		t.Fatalf("compaction full writes=%d delta bytes=%d", before.fullWrites, before.deltaBytes)
	}

	after, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	// UpdatedAt is the compaction save's new timestamp, so compare the durable progress fields.
	before.UpdatedAt = after.UpdatedAt
	assertAnchorStateEqual(t, after, before)
	if after.Years[0].Periods[0].Cursor != "before-compact-5" || len(after.Anchors) != 6 {
		t.Fatalf("compaction changed state: cursor=%q anchors=%d", after.Years[0].Periods[0].Cursor, len(after.Anchors))
	}
	if after.deltaBytes != 0 {
		t.Fatalf("delta area after compaction = %d bytes, want 0", after.deltaBytes)
	}
}

func TestHistoryAnchorsAutoCompactionAtThreshold(t *testing.T) {
	data := t.TempDir()
	c := anchorJournalTestCache()
	c.compactAfter = 1 // any non-empty delta reaches the threshold; no manual needsCompact flag is set
	saveAnchorJournalTestCache(t, data, c, 0)
	if c.fullWrites != 1 {
		t.Fatalf("initial snapshot writes = %d, want 1", c.fullWrites)
	}

	for i := 1; i <= 2; i++ {
		c.Years[0].Periods[0].Cursor = fmt.Sprintf("auto-%d", i)
		saveAnchorJournalTestCache(t, data, c, i)
	}
	if c.fullWrites != 2 || c.deltaBytes != 0 {
		t.Fatalf("threshold did not trigger one compaction: full=%d delta=%d", c.fullWrites, c.deltaBytes)
	}
	got, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Years[0].Periods[0]; p.Cursor != "auto-2" {
		t.Fatalf("cursor after automatic compaction = %q, want auto-2", p.Cursor)
	}
	if len(got.Anchors) != 1 {
		t.Fatalf("anchors after automatic compaction = %d, want 1", len(got.Anchors))
	}
}

func TestHistoryAnchorsTruncatedTailRecovers(t *testing.T) {
	t.Run("partial JSON line is removed", func(t *testing.T) {
		data := t.TempDir()
		c := anchorJournalTestCache()
		saveAnchorJournalTestCache(t, data, c, 0)
		c.Years[0].Periods[0].Cursor = "complete-cursor"
		saveAnchorJournalTestCache(t, data, c, 1)
		path := historyAnchorsPath(data, testSource)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(`{"v":1,"done":tru`)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		tornInfo, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if tornInfo.Size() <= info.Size() {
			t.Fatalf("torn append did not grow the file: before=%d after=%d", info.Size(), tornInfo.Size())
		}

		beforeLoad, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatalf("a torn tail must be ignored: %v", err)
		}
		if p := got.Years[0].Periods[0]; p.Cursor != "complete-cursor" {
			t.Fatalf("cursor after torn tail = %q, want complete-cursor", p.Cursor)
		}
		if !got.needsCompact {
			t.Fatal("a torn tail must ask the next writer to compact")
		}
		afterLoad, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(afterLoad, beforeLoad) {
			t.Fatal("load changed the file bytes while reading a torn tail")
		}

		got.Years[0].Periods[0].Cursor = "after-recovery"
		saveAnchorJournalTestCache(t, data, got, 2)
		if got.fullWrites != 1 || got.deltaBytes != 0 {
			t.Fatalf("first locked save after torn tail did not compact: full=%d delta=%d", got.fullWrites, got.deltaBytes)
		}
		reloaded, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		if p := reloaded.Years[0].Periods[0]; p.Cursor != "after-recovery" {
			t.Fatalf("append after recovery produced cursor %q", p.Cursor)
		}
	})

	t.Run("complete final record without newline is accepted", func(t *testing.T) {
		data := t.TempDir()
		c := anchorJournalTestCache()
		saveAnchorJournalTestCache(t, data, c, 0)
		c.Years[0].Periods[0].Cursor = "no-newline"
		saveAnchorJournalTestCache(t, data, c, 1)
		path := historyAnchorsPath(data, testSource)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, info.Size()-1); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, info.Size()-1); err != nil {
			t.Fatal(err)
		}
		beforeLoad, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		if p := got.Years[0].Periods[0]; p.Cursor != "no-newline" {
			t.Fatalf("cursor = %q, want no-newline", p.Cursor)
		}
		if !got.needsCompact {
			t.Fatal("a missing final newline must ask the next writer to compact")
		}
		afterLoad, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(afterLoad, beforeLoad) {
			t.Fatal("load changed the file bytes while reading an unterminated final record")
		}
		got.Years[0].Periods[0].Cursor = "next-batch"
		saveAnchorJournalTestCache(t, data, got, 2)
		if got.fullWrites != 1 || got.deltaBytes != 0 {
			t.Fatalf("first locked save after an unterminated record did not compact: full=%d delta=%d", got.fullWrites, got.deltaBytes)
		}
		reloaded, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		if p := reloaded.Years[0].Periods[0]; p.Cursor != "next-batch" {
			t.Fatalf("cursor = %q, want next-batch", p.Cursor)
		}
	})
}

func TestHistoryAnchorsMultiBatchCursorsSurviveRestart(t *testing.T) {
	data := t.TempDir()
	c := anchorJournalTestCache()
	oldYear := c.Years[0]
	oldYear.Year = 2025
	oldYear.Since = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	oldYear.Until = time.Date(2025, 12, 31, 23, 59, 59, 0, time.UTC)
	oldYear.Periods = []historyAnchorPeriod{{Since: oldYear.Since, Until: oldYear.Until}}
	c.Years = append(c.Years, oldYear)
	saveAnchorJournalTestCache(t, data, c, 0)

	const batches = 10
	for i := 1; i <= batches; i++ {
		// Reload before every batch, as a restart between pages would.
		c, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		for yi := range c.Years {
			y := &c.Years[yi]
			y.Periods[0].Cursor = fmt.Sprintf("year-%d-batch-%d", y.Year, i)
			y.Periods[0].Hits = i
			aggregateHistoryAnchorYear(y)
		}
		c.addAnchor(history.HistoryAnchor{
			Chat: "g", Position: strconv.Itoa(500 + i), At: time.Date(2026, 5, 12, 12, i, 0, 0, time.UTC), Mine: true,
		})
		saveAnchorJournalTestCache(t, data, c, i)
	}

	got, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Years) != 2 {
		t.Fatalf("years = %d, want 2", len(got.Years))
	}
	for _, y := range got.Years {
		want := fmt.Sprintf("year-%d-batch-%d", y.Year, batches)
		if len(y.Periods) != 1 || y.Periods[0].Cursor != want || y.Periods[0].Hits != batches || y.Hits != batches {
			t.Fatalf("year %d progress = %+v, want cursor %q hits %d", y.Year, y, want, batches)
		}
	}
	if len(got.Anchors) != 1+batches {
		t.Fatalf("anchors = %d, want %d unique records", len(got.Anchors), 1+batches)
	}
}

func TestHistoryAnchorJournalKeepsLegacySourcePath(t *testing.T) {
	data := t.TempDir()
	const source = "..a/b..."
	path := filepath.Join(historyDir(data), "anchors-a_b.json")
	c := anchorJournalTestCache()
	c.Source = source
	if err := writeJSONFile(path, c); err != nil {
		t.Fatal(err)
	}
	restored, err := loadHistoryAnchors(data, source)
	if err != nil || restored == nil {
		t.Fatalf("read legacy anchors: %v", err)
	}
	c.Format = 1 // The reader upgrades a legacy snapshot in memory.
	assertAnchorStateEqual(t, restored, c)
	for i, cursor := range []string{"resume", "next/+=="} {
		restored.Years[0].Periods[0].Cursor = cursor
		aggregateHistoryAnchorYear(&restored.Years[0])
		if err := saveHistoryAnchors(data, source, restored, c.Since.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(raw, []byte("next/+==")) || restored.appendBytes == 0 {
		t.Fatalf("expected a journal delta at the original path: %v", err)
	}
	got, err := loadHistoryAnchors(data, source)
	if err != nil {
		t.Fatal(err)
	}
	assertAnchorStateEqual(t, got, restored)
}

func TestReadAnchorMessageFromSpanRejectsKeyMismatchAndMissingMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anchors.json")
	snapOther, err := json.Marshal(history.HistoryAnchor{
		Chat: "other", Position: "1", Mine: true,
		Message: &history.SourceMessage{ID: "m1", Position: "1", Text: "wrong chat"},
	})
	if err != nil {
		t.Fatal(err)
	}
	snapNoMsg, err := json.Marshal(history.HistoryAnchor{
		Chat: "g", Position: "2", Mine: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	deltaNoMsg, err := json.Marshal(historyAnchorDelta{
		V:       historyAnchorDeltaVersion,
		Anchors: []history.HistoryAnchor{{Chat: "g", Position: "2", Mine: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	content := append(append(append(append([]byte{}, snapOther...), '\n'), snapNoMsg...), '\n')
	offSnapNoMsg := int64(len(snapOther) + 1)
	offDelta := int64(len(content))
	content = append(append(content, deltaNoMsg...), '\n')
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var buf []byte
	key := historyAnchorKey{chat: "g", position: "2"}
	for _, tc := range []struct {
		name string
		sp   anchorDiskSpan
	}{
		{"snapshot_wrong_key", anchorDiskSpan{off: 0, length: int32(len(snapOther))}},
		{"snapshot_missing_message", anchorDiskSpan{off: offSnapNoMsg, length: int32(len(snapNoMsg))}},
		{"delta_missing_message", anchorDiskSpan{off: offDelta, length: int32(len(deltaNoMsg)), isDelta: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := readAnchorMessageFromSpan(f, tc.sp, key, &buf)
			if !errors.Is(err, errAnchorMessageUnreadable) || msg != nil {
				t.Fatalf("readAnchorMessageFromSpan(%s) = (%+v, %v), want (nil, errAnchorMessageUnreadable)", tc.name, msg, err)
			}
		})
	}
}

const testSource = "chat"

// aggregateHistoryAnchorYear recomputes the year's old fields from its periods. The year-level cursor is never used
// while periods exist: it belongs to a whole-year query and would be invalid for every child window.
func aggregateHistoryAnchorYear(y *historyAnchorYear) {
	if len(y.Periods) == 0 {
		return
	}
	y.Cursor = ""
	y.Hits, y.Partial, y.Done = 0, false, true
	for i := range y.Periods {
		p := &y.Periods[i]
		y.Hits += max(p.Hits, 0)
		y.Partial = y.Partial || p.Partial
		if !p.Done {
			y.Done = false
		}
	}
}
