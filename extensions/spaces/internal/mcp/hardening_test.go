package mcp

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestHardeningServeRejectsOversizedLine(t *testing.T) {
	// Stream > 8 MiB without a newline; Serve must fail promptly instead of buffering unboundedly.
	big := io.LimitReader(strings.NewReader(strings.Repeat("x", (9<<20))), 9<<20)
	var out bytes.Buffer
	err := Serve(context.Background(), big, &out, store.Open(""), time.Now)
	if err == nil {
		t.Fatalf("expected Serve to reject oversized (>8 MiB) JSON-RPC line")
	}
}

func TestHardeningQueryHidesInternalTravelFields(t *testing.T) {
	s, tripID := travelSession(t, t.TempDir())

	// Import a calendar booking so booking_link and booking_calendar are populated.
	imp := map[string]any{"trip_id": tripID, "calendar": "OwnerCal", "icalendar": icsBookings(1)}
	prev := s.done("trip_import_preview", rawArgs(t, imp))
	imp["preview"] = get(t, prev, "preview")
	imp["selections"] = []any{map[string]any{"row": 1, "decision": "accept"}}
	applied := s.done("trip_import_apply", rawArgs(t, imp))
	planID := asStr(t, get(t, applied, "changed", 0, "plan_id"))
	s.done("entity_write", rawArgs(t, map[string]any{"id": planID, "values": map[string]any{"cost": 40}}))

	// Configure private shared costs (visible_in_costs defaults to false), assign expense, and record a repayment.
	setup := previewSplit(t, s, tripID, map[string]any{
		"setup": map[string]any{"names": []string{"Secret Alice", "Secret Bob"}, "places": 2},
	})
	s.done("trip_split_apply", rawArgs(t, setup))
	assign := previewSplit(t, s, tripID, map[string]any{
		"assignments": []map[string]any{{"plan_id": planID, "payer": 1, "method": "equal"}},
	})
	s.done("trip_split_apply", rawArgs(t, assign))
	repay := previewSplit(t, s, tripID, map[string]any{
		"repayment": map[string]any{"from": 2, "to": 1, "amount": "5.00"},
	})
	s.done("trip_split_apply", rawArgs(t, repay))

	// Group, where, and sort on internal bookkeeping fields must be refused so raw payloads never leak.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"group trip_split_group", map[string]any{"type": "trip", "group": "trip_split_group"}},
		{"group trip_repayments", map[string]any{"type": "trip", "group": "trip_repayments"}},
		{"group trip_cost_share", map[string]any{"type": "plan", "group": "trip_cost_share"}},
		{"group booking_link", map[string]any{"type": "plan", "group": "booking_link"}},
		{"where trip_split_group", map[string]any{"type": "trip", "where": []map[string]any{{"field": "trip_split_group", "op": "has", "value": "Secret Alice"}}}},
		{"where trip_repayments", map[string]any{"type": "trip", "where": []map[string]any{{"field": "trip_repayments", "op": "empty", "value": false}}}},
		{"where trip_cost_share", map[string]any{"type": "plan", "where": []map[string]any{{"field": "trip_cost_share", "op": "has", "value": "spaces-cost-v1/"}}}},
		{"where booking_link", map[string]any{"type": "plan", "where": []map[string]any{{"field": "booking_link", "op": "has", "value": "spaces-booking-v1/"}}}},
		{"sort trip_split_group", map[string]any{"type": "trip", "sort": []map[string]any{{"by": "trip_split_group"}}}},
		{"sort trip_repayments", map[string]any{"type": "trip", "sort": []map[string]any{{"by": "trip_repayments"}}}},
		{"sort trip_cost_share", map[string]any{"type": "plan", "sort": []map[string]any{{"by": "trip_cost_share"}}}},
		{"sort booking_link", map[string]any{"type": "plan", "sort": []map[string]any{{"by": "booking_link"}}}},
	} {
		msg := s.failed("query", rawArgs(t, tc.args))
		if msg == "" {
			t.Fatalf("%s: expected non-empty error message", tc.name)
		}
	}

	// Full-text search must never match private traveler names or internal serialization markers.
	for _, needle := range []string{"Secret Alice", "Secret Bob", "spaces-cost-v1/", "spaces-booking-v1/"} {
		for _, typ := range []string{"", "trip", "plan"} {
			args := map[string]any{"text": needle}
			if typ != "" {
				args["type"] = typ
			}
			res := s.done("query", rawArgs(t, args))
			if total := get(t, res, "total"); total != 0.0 {
				t.Fatalf("query text=%q type=%q leaked hidden field: %v", needle, typ, res)
			}
		}
	}

	// Owner-inspectable calendar source field remains queryable and visible.
	byCal := s.done("query", rawArgs(t, map[string]any{
		"type":  "plan",
		"where": []map[string]any{{"field": "booking_calendar", "op": "eq", "value": "OwnerCal"}},
	}))
	if get(t, byCal, "total") != 1.0 {
		t.Fatalf("expected booking_calendar query to find imported plan, got %v", byCal)
	}
	raw := rawArgs(t, map[string]any{"res": byCal})
	for _, secret := range []string{"spaces-cost-v1/", "spaces-booking-v1/", "Secret Alice", "Secret Bob"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("query response leaked %q: %s", secret, raw)
		}
	}
}
