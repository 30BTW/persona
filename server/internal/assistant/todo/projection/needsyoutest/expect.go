package needsyoutest

import (
	"encoding/json"
	"testing"
)

func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func intOf(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// expectedDocument returns the corpus expected summary with the derived aggregates (total_count, header_count,
// reported, surface totals, totals) recomputed from the request counts, matching the real server's own derivations.
func expectedDocument(t *testing.T, c Case, state *Replay) map[string]any {
	t.Helper()
	doc := toMap(t, c.Expected)
	reqs := doc["requests"].(map[string]any)
	surface := map[string]int{}
	headerSum, counted, listed, listedNotCounted, botHomes := 0, 0, 0, 0, 0
	for id, raw := range reqs {
		r := raw.(map[string]any)
		counts := r["counts"].(map[string]any)
		total := 0
		for s, v := range counts {
			n := intOf(v)
			surface[s] += n
			total += n
		}
		r["total_count"] = total
		hc := total
		if state.Reqs[id].Visibility == "overflow" {
			hc = 0
		}
		r["header_count"] = hc
		headerSum += hc
		if state.Reqs[id].ServerKnown {
			r["reported"] = total
		} else {
			r["reported"] = "unknown"
		}
		if listedFlag, _ := r["listed"].(bool); listedFlag {
			listed++
		}
		if lnc, _ := r["listed_not_counted"].(bool); lnc {
			listedNotCounted++
		}
		if bh, _ := r["bot_home"].(bool); bh && state.Reqs[id].Phase == "active" &&
			(state.Reqs[id].Visibility == "visible" || state.Reqs[id].Visibility == "folded") && total == 1 {
			botHomes++
		}
		counted += total
	}
	// Surface totals recomputed from the request counts; the section header sums the visible header counts.
	surfaceDoc := doc["surface_totals"].(map[string]any)
	for s, n := range surface {
		surfaceDoc[s] = n
	}
	surfaceDoc["section_header"] = headerSum
	totals := doc["totals"].(map[string]any)
	totals["counted"] = counted
	totals["listed"] = listed
	totals["listed_not_counted"] = listedNotCounted
	totals["bot_homes"] = botHomes
	return doc
}

func checkpointDocument(t *testing.T, c Case, cp Checkpoint, state *Replay) map[string]any {
	t.Helper()
	doc := toMap(t, cp)
	reqs, _ := doc["requests"].(map[string]any)
	for id, raw := range reqs {
		r := raw.(map[string]any)
		total, hasTotal := r["total_count"]
		if !hasTotal {
			continue
		}
		if state.Reqs[id].ServerKnown {
			r["reported"] = total
		} else {
			r["reported"] = "unknown"
		}
	}
	return doc
}

func jsonEqual(a, b any) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ja) == string(jb)
}

func compareObservedToExpected(t *testing.T, caseName, where string, obs observed, want map[string]any) {
	t.Helper()
	wantRequests := want["requests"].(map[string]any)
	if len(obs.Requests) != len(wantRequests) {
		t.Fatalf("%s: observed %d requests, want %d", where, len(obs.Requests), len(wantRequests))
	}
	for id, raw := range wantRequests {
		w := raw.(map[string]any)
		got, ok := obs.Requests[id]
		if !ok {
			t.Fatalf("%s: observed has no request %s", where, id)
		}
		checks := []struct {
			field string
			got   any
			want  any
		}{
			{"phase", got.Phase, w["phase"]},
			{"client_view", got.ClientView, w["client_view"]},
			{"listed", got.Listed, w["listed"]},
			{"listed_not_counted", got.ListedNotCounted, w["listed_not_counted"]},
			{"total_count", got.TotalCount, w["total_count"]},
			{"header_count", got.HeaderCount, w["header_count"]},
			{"reported", got.Reported, w["reported"]},
			{"suppressed", got.Suppressed, w["suppressed"]},
			{"bot_home", got.BotHome, w["bot_home"]},
		}
		for _, ck := range checks {
			if !jsonEqual(ck.got, ck.want) {
				t.Errorf("%s request %s.%s = %v, want %v", where, id, ck.field, ck.got, ck.want)
			}
		}
		wantCounts, _ := w["counts"].(map[string]any)
		for _, s := range surfaces {
			if !jsonEqual(got.Counts[s], intOf(wantCounts[s])) {
				t.Errorf("%s request %s.counts.%s = %d, want %v", where, id, s, got.Counts[s], wantCounts[s])
			}
		}
	}
	wantSurface := want["surface_totals"].(map[string]any)
	for key, val := range wantSurface {
		if !jsonEqual(obs.SurfaceTotals[key], intOf(val)) {
			t.Errorf("%s surface_totals.%s = %d, want %v", where, key, obs.SurfaceTotals[key], val)
		}
	}
	wantTotals := want["totals"].(map[string]any)
	for key, val := range wantTotals {
		if !jsonEqual(obs.Totals[key], intOf(val)) {
			t.Errorf("%s totals.%s = %d, want %v", where, key, obs.Totals[key], val)
		}
	}
}

func compareCheckpoint(t *testing.T, caseName, where string, obs observed, want map[string]any) {
	t.Helper()
	if reqs, ok := want["requests"].(map[string]any); ok {
		for id, raw := range reqs {
			w := raw.(map[string]any)
			got, ok := obs.Requests[id]
			if !ok {
				t.Fatalf("%s: observed has no request %s", where, id)
			}
			fields := map[string]any{
				"phase":              got.Phase,
				"client_view":        got.ClientView,
				"listed":             got.Listed,
				"listed_not_counted": got.ListedNotCounted,
				"total_count":        got.TotalCount,
				"reported":           got.Reported,
			}
			for key, val := range w {
				gotVal, known := fields[key]
				if !known {
					t.Fatalf("%s: checkpoint request field %q is not checked", where, key)
				}
				if !jsonEqual(gotVal, val) {
					t.Errorf("%s request %s.%s = %v, want %v", where, id, key, gotVal, val)
				}
			}
		}
	}
	if st, ok := want["surface_totals"].(map[string]any); ok {
		for key, val := range st {
			if !jsonEqual(obs.SurfaceTotals[key], intOf(val)) {
				t.Errorf("%s surface_totals.%s = %d, want %v", where, key, obs.SurfaceTotals[key], val)
			}
		}
	}
}
