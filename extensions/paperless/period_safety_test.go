package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPeriodRequestRefusesBroadSearchAndUnclearDates(t *testing.T) {
	a, calls := periodFixture(t, func(int, url.Values) any { return 500 })
	appendField := func(value string) string { return strings.TrimSuffix(periodInput, "}") + "," + value + "}" }
	cases := []string{
		`{}`, `null`, `[]`, periodInput + "{}",
		`{"from_month":"2028-01","through_month":"2028-12"}`,
		`{"from_month":"2028-01","through_month":"2028-12","tag_id":null}`,
		`{"from_month":"2028-01","through_month":"2028-12","Tag_ID":1}`,
		strings.Replace(periodInput, "2027-12", "2028-13", 1),
		strings.Replace(periodInput, "2027-12", "2028-06", 1),
		strings.Replace(periodInput, "2027-12", "2022-01", 1),
		strings.Replace(periodInput, "2027-12", "0000-01", 1),
		strings.Replace(periodInput, "2027-12", "2027-1", 1),
		strings.Replace(periodInput, `"tag_id":4`, `"tag_id":0`, 1),
		strings.Replace(periodInput, `"correspondent_id":7`, `"correspondent_id":-7`, 1),
		strings.Replace(periodInput, `"document_type_id":3`, `"document_type_id":2.8`, 1),
		appendField(`"tag_id":7`), appendField(`"query":"sensitive"`), appendField(`"title":"read"`),
		appendField(`"period_months":2`), appendField(`"period_months":12`),
		appendField(`"expected_per_period":21`), appendField(`"expected_per_period":0`),
		appendField(`"detail_period":"2028-06"`), appendField(`"period_months":3,"detail_period":"2028-01"`),
		appendField(`"detail_period":"2028-01","offset":15`),
		appendField(`"offset":0`), appendField(`"revision":"missing"`),
	}
	for i, raw := range cases {
		text, err := a.callTool(t.Context(), periodTool, json.RawMessage(raw))
		if !errors.Is(err, errInvalidInput) || text != "" {
			t.Errorf("invalid case %d, %v", i, err)
		}
	}
	if calls.Load() != 0 || a.status()["state"] != "ok" {
		t.Fatal("invalid inputs reached the provider")
	}
}

func TestPeriodReadValidatesScopeAndAllPageMetadata(t *testing.T) {
	for _, mode := range []string{"missing_count", "negative", "excess", "null", "missing_next", "broken_next", "extra_page", "short", "skipped", "repeated_page", "duplicate", "unsorted", "wrong_date", "malformed_date", "no_change_stamp", "malformed_stamp", "tag", "correspondent", "type", "no_id", "missing_results", "more_rows", "hidden_alias"} {
		t.Run(mode, func(t *testing.T) {
			a, calls := periodFixture(t, func(step int, q url.Values) any {
				doc := recordForPeriod(20, "2028-01-03")
				data := periodPage([]map[string]any{doc}, 1, nil)
				switch mode {
				case "missing_count":
					delete(data, "count")
				case "negative":
					data["count"] = -1
				case "excess":
					data["count"] = maxPeriodMatches + 1
				case "null":
					return "null"
				case "missing_next":
					delete(data, "next")
				case "broken_next":
					data["next"] = "bad"
				case "extra_page":
					data["next"] = "?page=2"
				case "short":
					data["count"] = 2
				case "skipped":
					data["count"] = 2
					data["next"] = "?page=3"
				case "repeated_page":
					data["count"] = 2
					data["next"] = "?page=1"
				case "duplicate":
					return periodPage([]map[string]any{doc, doc}, 2, nil)
				case "unsorted":
					return periodPage([]map[string]any{doc, recordForPeriod(2, "2028-02-01")}, 2, nil)
				case "wrong_date":
					doc["created"] = "2028-06-01"
				case "malformed_date":
					doc["created"] = "2028-02-31"
				case "no_change_stamp":
					delete(doc, "modified")
				case "malformed_stamp":
					doc["modified"] = "private timestamp"
				case "tag":
					doc["tags"] = []int{3}
				case "correspondent":
					doc["correspondent"] = nil
				case "type":
					doc["document_type"] = 4
				case "no_id":
					delete(doc, "id")
				case "missing_results":
					delete(data, "results")
				case "more_rows":
					var many []map[string]any
					for i := range periodPageSize + 1 {
						many = append(many, recordForPeriod(i+1, "2028-02-01"))
					}
					return periodPage(many, len(many), nil)
				case "hidden_alias":
					doc["Created"] = "2028-02-01"
				}
				return data
			})
			output, err := a.callTool(t.Context(), periodTool, json.RawMessage(periodInput))
			if err == nil || output != "" || strings.Contains(err.Error(), "private") || calls.Load() != 1 {
				t.Fatal(output, err, calls.Load())
			}
		})
	}
}

func TestPeriodChangedPagesAndSupersededConnectionNeverReturnTotals(t *testing.T) {
	for _, mode := range []string{"different_count", "duplicate_boundary", "replacement", "metadata_updated", "new_client", "cancel", "denied", "rate_limit", "provider_error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var active *app
			a, calls := periodFixture(t, func(step int, q url.Values) any {
				if mode == "new_client" {
					active.mu.Lock()
					active.gen++
					active.client = newClient("", "")
					active.lastErr = nil
					active.mu.Unlock()
					return 401
				}
				if mode == "cancel" {
					cancel()
					return 429
				}
				if q.Get("page") == "1" {
					return periodPage([]map[string]any{recordForPeriod(1, "2028-02-14")}, 2, "?page=2")
				}
				doc := recordForPeriod(2, "2028-02-20")
				switch mode {
				case "different_count":
					return periodPage([]map[string]any{doc}, 3, nil)
				case "duplicate_boundary":
					doc["id"] = 1
				case "replacement":
					if step == 4 {
						doc["id"] = 9
					}
				case "metadata_updated":
					if step == 4 {
						doc["modified"] = "2028-06-20T09:01:00Z"
					}
				case "denied":
					return 403
				case "rate_limit":
					return 429
				case "provider_error":
					return 500
				}
				return periodPage([]map[string]any{doc}, 2, nil)
			})
			active = a
			output, err := a.callTool(ctx, periodTool, json.RawMessage(periodInput))
			if err == nil || output != "" || strings.Contains(err.Error(), "private") || calls.Load() > 4 {
				t.Fatal(output, err, calls.Load())
			}
			expected := map[string]string{"denied": "not_signed_in", "rate_limit": "rate_limited", "new_client": "not_configured", "cancel": "ok"}
			if state := expected[mode]; state != "" && a.status()["state"] != state {
				t.Fatal(mode, a.status())
			}
		})
	}
}

func TestPeriodToolIsDiscoverableAsAReadOnlyOperation(t *testing.T) {
	a, calls := periodFixture(t, func(int, url.Values) any { return periodPage([]map[string]any{}, 0, nil) })
	for _, method := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		list := result.(map[string]any)["tools"].([]tool)
		present := slices.ContainsFunc(list, func(item tool) bool {
			return item.Name == periodTool && item.InputSchema["additionalProperties"] == false
		})
		if present != (method == "tools.list") {
			t.Fatal(method, present)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("discovery contacted the provider")
	}
	params := json.RawMessage(fmt.Sprintf(`{"name":"paperless_periods","contribution":"paperless","args":%s}`, periodInput))
	raw, err := a.connector(t.Context(), "tools.call", params)
	if err != nil || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
	text := raw.(map[string]any)["text"].(string)
	if !json.Valid([]byte(text)) || strings.Contains(text, "private") || len(text) > 32<<10 {
		t.Fatal(text)
	}
	if _, err := a.connector(t.Context(), "actions.do", params); err == nil {
		t.Fatal("write accepted")
	}
}

func TestPeriodBoundariesAndTargetsConserveCounts(t *testing.T) {
	for _, months := range []int{1, 3, 6, 12} {
		for target := 1; target <= 4; target++ {
			args := fmt.Sprintf(`{"from_month":"2026-07","through_month":"2029-06","period_months":%d,"expected_per_period":%d,"tag_id":9}`, months, target)
			q, err := parsePeriods(json.RawMessage(args))
			if err != nil {
				t.Fatal(err)
			}
			var rows []periodRecord
			for i := range 36 {
				for n := range i % 4 {
					date := q.first.AddDate(0, i+1, -1)
					rows = append(rows, periodRecord{ID: int64(i*4 + n + 1), Date: date, Modified: date.Add(time.Hour)})
				}
			}
			got, err := reportPeriods(q, rows)
			if err != nil || got.Met+got.Short != 36/months || got.Total != 54 || got.Above > got.Met || got.Empty > got.Short {
				t.Fatal(got, err)
			}
			total, need := 0, 0
			for i, p := range got.Periods {
				expected := 0
				for m := range months {
					expected += (i*months + m) % 4
				}
				if expected != p.Matches || p.Matches+p.Missing-p.Extra != target {
					t.Fatal(months, target, p)
				}
				total += p.Matches
				need += p.Missing
			}
			if total != 54 || need != got.Missing {
				t.Fatal(total, need, got)
			}
		}
	}
}
