package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
)

func TestLocalDayBoundsDSTMidnightGap(t *testing.T) {
	cases := []struct {
		zone string
		day  string
	}{
		{"America/Santiago", "2026-09-06"},
		{"America/Havana", "2026-03-08"},
		{"Atlantic/Azores", "2026-03-29"},
	}
	for _, tc := range cases {
		t.Run(tc.zone, func(t *testing.T) {
			z := zoneOf(tc.zone)
			parsed, err := time.Parse(time.DateOnly, tc.day)
			if err != nil {
				t.Fatal(err)
			}
			start, end := localDayBounds(parsed.Year(), parsed.Month(), parsed.Day(), z)
			if start.In(z).Format(time.DateOnly) != tc.day || start.In(z).Hour() != 1 {
				t.Fatalf("day start = %v", start.In(z))
			}
			if prev := start.Add(-time.Millisecond).In(z); prev.Format(time.DateOnly) == tc.day {
				t.Fatalf("day start is not the first instant of %s: prev=%v", tc.day, prev)
			}
			next := parsed.AddDate(0, 0, 1)
			if end.In(z).Format(time.DateOnly) != next.Format(time.DateOnly) || end.In(z).Hour() != 0 || end.Sub(start) != 23*time.Hour {
				t.Fatalf("day end = %v (span %v)", end.In(z), end.Sub(start))
			}
			if start, end := localDayBounds(2026, 9, 7, z); end.Sub(start) != 24*time.Hour {
				t.Fatalf("normal day span = %v", end.Sub(start))
			}
		})
	}
	apia := zoneOf("Pacific/Apia")
	start, end := localDayBounds(2011, 12, 30, apia)
	if !start.Equal(end) {
		t.Fatalf("skipped local date has a non-empty window: %v to %v", start, end)
	}
}

func TestCalendarAvoidsDSTMidnightGap(t *testing.T) {
	havana := zoneOf("America/Havana")
	today := time.Date(2026, 3, 20, 0, 0, 0, 0, havana)
	filter := calendar(today, today)
	if len(filter.Choices) != timelineKeep {
		t.Fatalf("choices = %d", len(filter.Choices))
	}
	seen := map[string]bool{}
	for _, c := range filter.Choices {
		if seen[c.Value] {
			t.Fatalf("duplicate calendar date %s", c.Value)
		}
		seen[c.Value] = true
	}
	if !seen["2026-03-08"] || !seen["2026-03-20"] || filter.Value != "2026-03-20" {
		t.Fatalf("calendar lost dates: %v", seen)
	}
	tabs := weekTabs(today, today)
	for _, item := range tabs.Items {
		if !seen[item.Value] {
			t.Fatalf("week tab %s outside retention", item.Value)
		}
	}
}

func TestReadDayDSTGapWindow(t *testing.T) {
	z := zoneOf("America/Santiago")
	base := filepath.Join(t.TempDir(), "journal")
	start := time.Date(2026, 9, 6, 1, 0, 0, 0, z)
	inside := line{Key: hashID("inside-gap-day"), At: time.Date(2026, 9, 6, 23, 30, 0, 0, z).UnixMilli(), End: time.Date(2026, 9, 6, 23, 30, 1, 0, z).UnixMilli(), Text: "inside", Session: "session"}
	outside := line{Key: hashID("outside-gap-day"), At: time.Date(2026, 9, 7, 0, 30, 0, 0, z).UnixMilli(), End: time.Date(2026, 9, 7, 0, 30, 1, 0, z).UnixMilli(), Text: "outside", Session: "session"}
	if err := saveLine(base, inside); err != nil {
		t.Fatal(err)
	}
	if err := saveLine(base, outside); err != nil {
		t.Fatal(err)
	}
	rows, err := readDay(base, start, map[string]annotation{})
	if err != nil || len(rows) != 1 || rows[0].Key != inside.Key {
		t.Fatalf("DST day window: rows=%d err=%v", len(rows), err)
	}
}

func TestGatewayReaderDayDSTGapWindow(t *testing.T) {
	z := zoneOf("America/Santiago")
	s := &importer{dir: t.TempDir()}
	s.cfg.Gateway = true
	s.portal.kb, s.portal.client, s.portal.since = true, func(context.Context, int, *string) (transport.Page, *ext.Error) { return transport.Page{}, nil }, 1
	start := time.Date(2026, 9, 6, 1, 0, 0, 0, z)
	writeRecord := func(name string, at time.Time) string {
		id := hashID("rayneo/lifelog/v1/" + name)
		key := hashID(id + "/clip")
		rec := gatewayRecord{Clips: map[string]gatewayClip{key: {Row: line{
			Key: key, Session: id, Speaker: "unknown", Text: "合成片段",
			At: at.UnixMilli(), End: at.Add(time.Second).UnixMilli(),
		}}}}
		if err := writePrivate(filepath.Join(s.gatewayBase(), id+".json"), rec); err != nil {
			t.Fatal(err)
		}
		return id
	}
	inside := writeRecord("inside", time.Date(2026, 9, 6, 23, 30, 0, 0, z))
	writeRecord("outside", time.Date(2026, 9, 7, 0, 30, 0, 0, z))
	groups, err := s.readerDay(start)
	if err != nil || len(groups) != 1 || groups[0].Key != inside {
		t.Fatalf("gateway DST day window: groups=%d err=%v", len(groups), err)
	}
}

func TestPreviewDayBoundsDSTGap(t *testing.T) {
	z := zoneOf("America/Santiago")
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, z)
	start, end := previewDayBounds(now, z)
	wantStart := time.Date(2026, 9, 6, 1, 0, 0, 0, z).UnixMilli()
	wantEnd := time.Date(2026, 9, 7, 0, 0, 0, 0, z).UnixMilli()
	if start != wantStart || end != wantEnd || end-start != int64(23*time.Hour/time.Millisecond) {
		t.Fatalf("preview day bounds = %d..%d", start, end)
	}
}
