package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCoverageWithholdsResultsOnUnverifiedMembership(t *testing.T) {
	for _, mode := range []string{"duplicates", "missing_stamp", "partial", "cursor_limit", "zero_stamp"} {
		t.Run(mode, func(t *testing.T) {
			a, calls := coverageFixture(t, func(seq int, id, cursor string, details bool) any {
				if details {
					row := albumFixture(1)
					row["id"] = id
					if id == selectionID {
						switch mode {
						case "missing_stamp":
							delete(row, "updatedAt")
						case "zero_stamp":
							row["updatedAt"] = "0001-01-01T00:00:00Z"
						case "partial":
							row["assetCount"] = 3
						case "cursor_limit":
							row["assetCount"] = 10000
						}
					}
					return row
				}
				item := photo(1, "2028-02-28T18:12:00Z", true)
				if id == selectionID && mode == "duplicates" {
					return metadataPage([]map[string]any{item, item}, "")
				}
				if id == selectionID && mode == "cursor_limit" {
					return metadataPage([]map[string]any{photo(seq, "2028-02-28T09:00:00Z", false)}, fmt.Sprint(seq))
				}
				return metadataPage([]map[string]any{item}, "")
			})
			raw, err := a.callTool(t.Context(), coverageTool, coverageArgs(""))
			var report coverageReport
			if err != nil || json.Unmarshal([]byte(raw), &report) != nil || report.Verified || report.Summary != nil || len(report.Days) != 0 ||
				len(report.Items) != 0 || report.Selection.Complete || report.Selection.Issue == "" || calls.Load() > maxTimelinePages+7 {
				t.Fatal(raw, err, calls.Load())
			}
			if strings.Contains(raw, "private") || strings.Contains(raw, timelineID(1)) {
				t.Fatal("private membership in incomplete output")
			}
		})
	}
}

func TestCoverageRejectsChangedAlbumsAtEveryBoundary(t *testing.T) {
	for _, mode := range []string{"source_changed_during_selection", "selection_changed", "incompatible_asset", "connection", "denied", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var active *app
			a, _ := coverageFixture(t, func(seq int, id, cursor string, details bool) any {
				if details {
					row := albumFixture(1)
					row["id"] = id
					if mode == "source_changed_during_selection" && id == albumID && seq >= 7 {
						row["updatedAt"] = "2027-01-04T10:02:00Z"
					}
					if mode == "selection_changed" && id == selectionID && seq >= 6 {
						row["assetCount"] = 2
					}
					return row
				}
				if id == selectionID {
					switch mode {
					case "incompatible_asset":
						return metadataPage([]map[string]any{photo(1, "2028-02-28T19:00:00Z", true)}, "")
					case "connection":
						active.mu.Lock()
						active.client = newClient("", "")
						active.mu.Unlock()
					case "denied":
						return 403
					case "canceled":
						cancel()
					}
				}
				return metadataPage([]map[string]any{photo(1, "2028-02-28T18:00:00Z", true)}, "")
			})
			active = a
			text, err := callCoverageForTest(ctx, a, "")
			if text != "" || err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), testToken) {
				t.Fatal(text, err)
			}
			if mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func callCoverageForTest(ctx context.Context, a *app, options string) (string, error) {
	return a.callTool(ctx, coverageTool, coverageArgs(options))
}

func TestCoverageRejectsInconsistentArgumentsWithoutReadingAlbums(t *testing.T) {
	a, calls := coverageFixture(t, func(int, string, string, bool) any { return 500 })
	for _, bad := range []string{
		`,"from":"2028-02-01"`, `,"through":"2028-03-02"`,
		`,"from":"2028-02-30","through":"2028-03-02"`,
		`,"from":"2028-01-01","through":"2029-01-01"`, `,"from":null`, `,"through":""`,
		`,"time_zone":"Local"`, `,"time_zone":"../bad"`, `,"time_zone":""`, `,"time_zone":null`,
		`,"Source_album":"bad"`, `,"section":"all"`, `,"section":null`, `,"offset":14`,
		`,"offset":1,"revision":"bad"`, `,"revision":null`, `,"shortlist":4`,
	} {
		if _, err := callCoverageForTest(t.Context(), a, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	same := strings.Replace(string(coverageArgs("")), selectionID, strings.ToUpper(albumID), 1)
	if _, err := a.callTool(t.Context(), coverageTool, json.RawMessage(same)); err == nil || calls.Load() != 0 {
		t.Fatal("invalid request reached server", calls.Load())
	}
}
