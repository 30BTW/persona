package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func timelineRead(t *testing.T, a *app, args string) timelineReport {
	t.Helper()
	result, err := callTimeline(t.Context(), a, args)
	if err != nil {
		t.Fatal(err)
	}
	var r timelineReport
	if err := json.Unmarshal([]byte(result), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTimelineExhaustionAndUnknownDatesNeverClaimCoverage(t *testing.T) {
	for _, mode := range []string{"normal", "duplicate", "limited", "mismatch", "missing_stamp", "undated", "hidden", "empty"} {
		t.Run(mode, func(t *testing.T) {
			a, calls := timelineApp(t, func(step int, cursor string, album bool) any {
				if album {
					meta := albumFixture(1)
					switch mode {
					case "limited":
						meta["assetCount"] = 5000
					case "mismatch":
						meta["assetCount"] = 3
					case "missing_stamp":
						delete(meta, "updatedAt")
					case "empty":
						meta["assetCount"] = 0
					}
					return meta
				}
				item := photo(1, "2026-10-19T18:05:39-04:00", true)
				switch mode {
				case "empty":
					return metadataPage([]map[string]any{}, "")
				case "duplicate":
					if cursor == "" {
						return metadataPage([]map[string]any{item}, "repeat")
					}
				case "limited":
					return metadataPage([]map[string]any{photo(step, "2026-10-20T01:00:00Z", false)}, fmt.Sprint(step))
				case "hidden":
					item["isTrashed"] = true
				case "undated":
					item["fileCreatedAt"] = ""
				}
				return metadataPage([]map[string]any{item}, "")
			})
			got := timelineRead(t, a, `,"from":"2026-10-19","through":"2026-10-20"`)
			if len(got.Days) != 2 {
				t.Fatal(got)
			}
			switch mode {
			case "normal":
				if !got.Summary.Complete || !got.Summary.GapsReliable || got.Summary.EmptyDays != 1 || got.Summary.Unique != 1 {
					t.Fatal(got)
				}
			case "duplicate":
				if got.Summary.Unique != 1 || got.Summary.Duplicates != 1 || got.Summary.Images != 1 || got.Summary.GapsReliable {
					t.Fatal(got)
				}
			case "limited":
				if !got.Summary.Limited || got.Summary.Complete || calls.Load() != maxTimelinePages+2 || got.Summary.Unique != maxTimelinePages {
					t.Fatal(calls.Load(), got)
				}
			case "empty":
				if !got.Summary.Complete || got.Summary.EmptyDays != 2 || got.Summary.Images != 0 {
					t.Fatal(got)
				}
			default:
				if got.Summary.GapsReliable {
					t.Fatal("overstated certainty", got)
				}
			}
		})
	}
}

func TestTimelineCancelsOrRejectsUnstableReads(t *testing.T) {
	for _, mode := range []string{"album_id", "count", "update", "cursor", "conflict", "malformed", "too_many", "not_found", "bad_id", "changed_connection", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var current *app
			a, calls := timelineApp(t, func(step int, cursor string, album bool) any {
				if album {
					meta := albumFixture(1)
					switch mode {
					case "album_id":
						meta["id"] = assetID
					case "count":
						if step > 1 {
							meta["assetCount"] = 2
						}
					case "update":
						if step > 1 {
							meta["updatedAt"] = "2026-12-12T02:00:00Z"
						}
					}
					return meta
				}
				item := photo(1, "2026-12-01T01:00:00Z", false)
				switch mode {
				case "cancel":
					cancel()
				case "changed_connection":
					current.mu.Lock()
					current.client = newClient("", "")
					current.mu.Unlock()
				case "cursor":
					return metadataPage([]map[string]any{item}, "repeated token")
				case "conflict":
					return metadataPage([]map[string]any{item, photo(1, "2026-12-02T03:00:00Z", true)}, "")
				case "malformed":
					return `{"assets":{"items":[],"items":[]}}`
				case "bad_id":
					item["id"] = "private malformed"
				case "too_many":
					batch := make([]map[string]any, 101)
					for i := range batch {
						batch[i] = item
					}
					return metadataPage(batch, "")
				case "not_found":
					return 404
				}
				return metadataPage([]map[string]any{item}, "")
			})
			current = a
			text, err := callTimeline(ctx, a, "")
			if text != "" || err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), testToken) || calls.Load() > 4 {
				t.Fatal(text, err, calls.Load())
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestTimelineRejectsAmbiguousInputsBeforeSendingRequests(t *testing.T) {
	a, calls := timelineApp(t, func(int, string, bool) any { return 500 })
	for _, bad := range []string{
		`,"album_id":"invalid"`, `,"time_zone":null`, `,"time_zone":"Local"`, `,"time_zone":"../data"`,
		`,"from":"2028-02-01"`, `,"through":"2028-01-10"`,
		`,"from":"2028-01-01","through":"2029-01-01"`, `,"from":"2028-02-30","through":"2028-03-01"`,
		`,"gap_minutes":0`, `,"gap_minutes":361`, `,"gap_minutes":1.5`, `,"Time_zone":"UTC"`,
		`,"cursor":"private cursor"`, `,"offset":-1`, `,"offset":1`, `,"shortlist":25`, `,"shortlist":0`,
	} {
		if _, err := callTimeline(t.Context(), a, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid inputs reached the server", calls.Load())
	}
}
