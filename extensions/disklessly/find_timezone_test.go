package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func seedFindTimezoneState(t *testing.T, a *app) {
	t.Helper()
	yes := true
	if err := a.db().update(func(st *State, now time.Time) error {
		st.setCold("local", &ColdCatalog{
			MachineID: "local", State: ColdReady, RefreshedAt: now, CheckedAt: now, Total: 2,
			Backend: ColdBackend{ID: "main", Type: "rclone", Reachable: &yes, CheckedAt: now},
			Entries: []ColdEntry{
				{ID: "entry-late", Tool: "claude", Title: "late night", State: "archived", Local: true,
					Mtime: "2026-11-09T23:00:00Z", Segment: "s1"},
				{ID: "entry-next", Tool: "claude", Title: "next day", State: "archived", Local: true,
					Mtime: "2026-11-10T02:00:00Z", Segment: "s1"},
			},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func findIDs(t *testing.T, srv *mcpServer, raw string) []string {
	t.Helper()
	out, err := srv.call(context.Background(), "disklessly_sessions_find", json.RawMessage(raw))
	if err != nil {
		t.Fatalf("find %s: %v", raw, err)
	}
	ans, ok := out.(*findAnswer)
	if !ok {
		t.Fatalf("find %s: result %T", raw, out)
	}
	var ids []string
	for _, c := range ans.Candidates {
		ids = append(ids, c.ID)
	}
	return ids
}

func TestFindDateBoundariesUseUTCNotHostTimeZone(t *testing.T) {
	a := newTestApp(t)
	seedFindTimezoneState(t, a)
	srv := &mcpServer{store: a.db(), runner: func(context.Context, *Machine, string, time.Duration) (string, error) {
		t.Fatal("find ran something on a computer")
		return "", nil
	}}
	prev := time.Local
	t.Cleanup(func() { time.Local = prev })

	for _, tc := range []struct {
		name string
		zone *time.Location
		raw  string
		want string
	}{
		{"after UTC-8", time.FixedZone("UTC-8", -8*3600), `{"after":"2026-11-10"}`, "entry-next"},
		{"before UTC+9", time.FixedZone("UTC+9", 9*3600), `{"before":"2026-11-09"}`, "entry-late"},
	} {
		time.Local = tc.zone
		ids := findIDs(t, srv, tc.raw)
		if len(ids) != 1 || ids[0] != tc.want {
			t.Fatalf("%s: got %v, want [%s] (date-only windows must be UTC midnight, not host local)", tc.name, ids, tc.want)
		}
	}
}

func TestFindDateAcceptsFractionalTimestamp(t *testing.T) {
	got, err := parseFindDate("2026-11-10T02:00:00.500Z", time.UTC, false)
	if err != nil {
		t.Fatalf("fractional RFC3339 rejected: %v", err)
	}
	want := time.Date(2026, 11, 10, 2, 0, 0, 500_000_000, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("parseFindDate = %v, want %v", got, want)
	}
}
