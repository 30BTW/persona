package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func readCoverage(t *testing.T, a *app, opts string) coverageReport {
	t.Helper()
	raw, err := callCoverageForTest(t.Context(), a, opts)
	var report coverageReport
	if err != nil || json.Unmarshal([]byte(raw), &report) != nil {
		t.Fatal(err, raw)
	}
	return report
}

func TestCoverageExplicitSectionsAndSkippedTimestamps(t *testing.T) {
	source := []map[string]any{
		photo(1, "2026-12-03T23:30:00Z", true),
		photo(2, "2026-12-03T16:00:00Z", false),
		photo(3, "2026-12-01T00:00:00Z", false),
		photo(4, "", true),
		photo(5, "2026-12-04T09:00:00Z", false),
	}
	source[1]["type"] = "VIDEO"
	source[4]["isTrashed"] = true
	picked := []map[string]any{source[1], photo(6, "2026-12-04T00:00:00Z", false)}
	a, _ := coverageFixture(t, coverageData(source, picked))
	opts := `,"time_zone":"Asia/Shanghai","from":"2026-12-04","through":"2026-12-05"`
	days := readCoverage(t, a, opts)
	if !days.Verified || days.Summary.SourceOnly != 1 || days.Summary.SelectionOnly != 1 || days.Summary.Shared != 1 ||
		days.Summary.Outside != 1 || days.Summary.Undated != 1 || days.Summary.Excluded != 1 || days.Summary.DatesComplete || len(days.Days) != 2 {
		t.Fatal(days)
	}
	for _, want := range []struct {
		section  string
		id       int
		kind     string
		favorite bool
	}{{"source_only", 1, "IMAGE", true}, {"selection_only", 6, "IMAGE", false}, {"shared", 2, "VIDEO", false}} {
		report := readCoverage(t, a, opts+fmt.Sprintf(`,"section":%q`, want.section))
		if len(report.Items) != 1 || report.Items[0].ID != timelineID(want.id) || report.Items[0].Kind != want.kind || report.Items[0].Favorite != want.favorite ||
			len(report.Days) != 0 || report.Items[0].Date != "2026-12-04" || *report.Summary != *days.Summary {
			t.Fatal(report)
		}
	}
}

func TestCoveragePagesRequireTheSameTwoSnapshots(t *testing.T) {
	var changed atomic.Bool
	data := func(n int) []map[string]any {
		var rows []map[string]any
		for i := range n {
			at := time.Date(2028, 2, i+1, 12, 0, 0, 0, time.UTC)
			rows = append(rows, photo(i+1, at.Format(time.RFC3339), false))
		}
		return rows
	}
	source := data(29)
	a, calls := coverageFixture(t, func(step int, id, cursor string, meta bool) any {
		rows := []map[string]any{photo(100, "2028-02-15T13:00:00Z", changed.Load())}
		return coverageData(source, rows)(step, id, cursor, meta)
	})
	const side = `,"section":"source_only"`
	r := readCoverage(t, a, side)
	if !r.Verified || r.Matches != 29 || len(r.Items) != timelinePageSize || r.Next != timelinePageSize || len(r.Revision) != 64 {
		t.Fatal(r)
	}
	follow := fmt.Sprintf(`,"offset":%d,"revision":%q`, r.Next, r.Revision)
	slices.Reverse(source)
	second := readCoverage(t, a, side+follow)
	if second.Items[0].ID != timelineID(15) || second.Next != 28 || second.Revision != r.Revision {
		t.Fatal(second)
	}
	third := readCoverage(t, a, side+fmt.Sprintf(`,"offset":28,"revision":%q`, r.Revision))
	if len(third.Items) != 1 || third.Items[0].ID != timelineID(29) || third.Next != 0 {
		t.Fatal(third)
	}
	for _, other := range []string{`,"section":"selection_only"`, `,"section":"days"`, side + `,"time_zone":"Asia/Tokyo"`} {
		if text, err := callCoverageForTest(t.Context(), a, other+follow); err == nil || text != "" {
			t.Fatal("cross-query page was accepted")
		}
	}
	changed.Store(true)
	if text, err := callCoverageForTest(t.Context(), a, side+follow); err == nil || text != "" {
		t.Fatal("missed an edit on the second side")
	}
	if calls.Load() > 7*8 {
		t.Fatal("unexpected request count", calls.Load())
	}
}

func TestCoverageReadDiscoveryIncludesNoWrites(t *testing.T) {
	a, calls := coverageFixture(t, coverageData([]map[string]any{}, []map[string]any{}))
	for _, method := range []string{"tools.list", "actions.list"} {
		response, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := response.(map[string]any)["tools"].([]tool)
		found := false
		for _, v := range tools {
			if v.Name == coverageTool {
				found = true
				if v.InputSchema["additionalProperties"] != false || strings.TrimSpace(v.Description) == "" {
					t.Fatal(v)
				}
			}
		}
		if found != (method == "tools.list") {
			t.Fatal(method)
		}
	}
	args := json.RawMessage(fmt.Sprintf(`{"contribution":"immich","name":%q,"args":%s}`, coverageTool, coverageArgs("")))
	reply, err := a.connector(t.Context(), "tools.call", args)
	if err != nil {
		t.Fatal(err)
	}
	var result coverageReport
	if json.Unmarshal([]byte(reply.(map[string]any)["text"].(string)), &result) != nil || !result.Verified || result.Matches != 0 || result.Summary == nil || calls.Load() != 7 {
		t.Fatal(result)
	}
}
