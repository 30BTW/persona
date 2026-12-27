package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestCoverageUsesAllUniqueItemsOverMultipleCursors(t *testing.T) {
	data := func(first, last int) []map[string]any {
		var photos []map[string]any
		for id := first; id <= last; id++ {
			photos = append(photos, photo(id, time.Date(2028, 1, 1, 1, id, 0, 0, time.UTC).Format(time.RFC3339), id%3 == 0))
		}
		return photos
	}
	a, calls := coverageFixture(t, func(step int, id, cursor string, details bool) any {
		first, last := 1, 130
		if id == selectionID {
			first, last = 71, 180
		}
		if details {
			meta := albumFixture(last - first + 1)
			meta["id"] = id
			return meta
		}
		if cursor == "" {
			return metadataPage(data(first, first+99), "independent")
		}
		if cursor != "independent" {
			t.Error("unexpected cursor")
		}
		return metadataPage(data(first+100, last), "")
	})
	summary := readCoverage(t, a, "")
	if !summary.Verified || summary.Summary == nil || summary.Summary.SourceOnly != 70 || summary.Summary.SelectionOnly != 50 || summary.Summary.Shared != 60 ||
		summary.Source.Pages != 2 || summary.Selection.Pages != 2 || calls.Load() != 9 {
		t.Fatal(summary, calls.Load())
	}
	if summary.Summary.SourceOnly+summary.Summary.Shared != summary.Source.Unique || summary.Summary.SelectionOnly+summary.Summary.Shared != summary.Selection.Unique {
		t.Fatal("inconsistent membership totals")
	}
}

func TestCoverageRefusesToContinueWhenOneAlbumBecomesPartial(t *testing.T) {
	raw := []map[string]any{}
	for i := range 18 {
		raw = append(raw, photo(i+1, fmt.Sprintf("2026-11-%02dT12:00:00Z", i+1), false))
	}
	stable := coverageData(raw, []map[string]any{})
	a, _ := coverageFixture(t, stable)
	report := readCoverage(t, a, "")
	if report.Next != 14 {
		t.Fatal(report)
	}
	b, _ := coverageFixture(t, func(n int, id, cursor string, meta bool) any {
		out := stable(n, id, cursor, meta)
		if meta && id == selectionID {
			out.(map[string]any)["assetCount"] = 1
		}
		return out
	})
	output, err := callCoverageForTest(t.Context(), b, fmt.Sprintf(`,"offset":%d,"revision":%q`, report.Next, report.Revision))
	if err == nil || output != "" {
		t.Fatal("continued a now incomplete comparison")
	}
}

func TestCoveragePortableClocksAndLocalMidnight(t *testing.T) {
	for _, tc := range []struct{ zone, stamp, label string }{
		{"Asia/Tokyo", "2028-02-28T15:00:00Z", "2028-02-29"},
		{"America/New_York", "2028-03-12T07:01:00Z", "2028-03-12"},
		{"Pacific/Apia", "2011-12-30T12:01:00Z", "2011-12-31"},
		{"Asia/Kathmandu", "2028-01-01T18:15:00Z", "2028-01-02"},
		{"Pacific/Honolulu", "2028-01-01T03:00:00Z", "2027-12-31"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			rows := []map[string]any{photo(1, tc.stamp, false)}
			a, _ := coverageFixture(t, coverageData(rows, rows))
			q := fmt.Sprintf(`,"time_zone":%q,"from":%q,"through":%q`, tc.zone, tc.label, tc.label)
			report := readCoverage(t, a, q)
			if len(report.Days) != 1 || report.Days[0].Date != tc.label || report.Days[0].Shared != 1 || !report.Summary.DatesComplete {
				t.Fatal(report)
			}
		})
	}
}

func TestUntrustedCoverageInputsDoNotReachActions(t *testing.T) {
	a, calls := coverageFixture(t, coverageData(nil, nil))
	args := json.RawMessage(fmt.Sprintf(`{"contribution":"immich","name":%q,"args":%s,"request_id":"coverage"}`, coverageTool, coverageArgs("")))
	for _, method := range []string{"actions.describe", "actions.do"} {
		if _, err := a.connector(t.Context(), method, args); err == nil {
			t.Fatal(method)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if text, err := callCoverageForTest(canceled, a, ""); err == nil || text != "" || calls.Load() != 0 {
		t.Fatal(text, err, calls.Load())
	}
}
