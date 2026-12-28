package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func randCounters(rng *rand.Rand) Counters {
	steps := int64(rng.IntN(6))
	if steps == 0 && rng.IntN(2) == 0 {
		steps = 1
	}
	reasonN := int64(rng.IntN(int(steps) + 1))
	active := int64(rng.IntN(int(reasonN) + 1))
	long4 := int64(rng.IntN(int(active) + 1))
	long8 := int64(rng.IntN(int(long4) + 1))
	reason := active * int64(rng.IntN(3000)+1)
	visibleN := int64(rng.IntN(int(steps) + 1))
	visible := int64(rng.IntN(int(visibleN) + 1))
	toolN := int64(rng.IntN(int(steps) + 1))
	toolSteps := int64(rng.IntN(int(toolN) + 1))
	var tools int64
	if toolSteps > 0 {
		tools = int64(rng.IntN(4) + 1)
	}
	multi := int64(0)
	if toolSteps > 0 {
		multi = int64(rng.IntN(int(toolSteps) + 1))
	}
	if multi > tools {
		tools = multi
	}
	timed := int64(0)
	if multi > 0 {
		timed = int64(rng.IntN(int(multi) + 1))
	}
	overlap := int64(0)
	if timed > 0 {
		overlap = int64(rng.IntN(int(timed) + 1))
	}
	peak := int64(0)
	if tools > 0 {
		peak = int64(rng.IntN(int(tools) + 1))
	}
	estimateN := int64(rng.IntN(int(steps) + 1))
	var tokens, ms int64
	if estimateN > 0 {
		tokens = int64(rng.IntN(500) + 1)
		ms = int64(rng.IntN(10000) + 1)
	}
	var ttftN, ttftMs int64
	if rng.IntN(2) == 0 {
		ttftN = int64(rng.IntN(3) + 1)
		ttftMs = ttftN * int64(rng.IntN(3000)+100)
	}
	return Counters{
		Steps: steps, OutN: steps, Out: steps * 50,
		ReasonN: reasonN, Active: active, Reason: reason, Long4: long4, Long8: long8,
		VisibleN: visibleN, Visible: visible,
		ToolN: toolN, ToolSteps: toolSteps, Tools: tools, Multi: multi, TimedMulti: timed,
		Overlap: overlap, Peak: peak,
		EstimateN: estimateN, EstimateTokens: tokens, EstimateMs: ms,
		TTFTN: ttftN, TTFTMs: ttftMs,
	}
}

func mustMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return m
}

func TestConnectorAggregationPropertiesAcrossSeeds(t *testing.T) {
	const numSeeds = 16
	baseTimes := []time.Time{
		time.Date(2026, 3, 9, 4, 30, 0, 0, time.UTC),   // after US spring-forward DST
		time.Date(2026, 11, 2, 5, 30, 0, 0, time.UTC),  // after US fall-back DST
		time.Date(2026, 12, 27, 7, 30, 0, 0, time.UTC), // near midnight in UTC-08:00
		time.Date(2026, 7, 15, 23, 55, 0, 0, time.UTC), // near midnight in UTC+05:30
	}
	zones := []string{"UTC", "Asia/Tokyo", "America/New_York", "UTC+05:30"}
	runtimes := []string{RuntimeCodex, RuntimeClaudeCode, RuntimeAntigravity}
	models := []string{"seed-model-a", "seed-model-b", "seed-model-notTFT", "seed-model-proxy", "extra-model"}
	efforts := []string{"low", "medium", "high"}

	var (
		seedsRun            int
		summariesWithSteps  int
		trendAvailable      int
		trendUnavailable    int
		modelsWithTTFT      int
		modelsMissingTTFT   int
		overlapMeasurable   int
		overlapUnmeasurable int
		explicitSampled     int
		proxySampled        int
		machinesFiltered    int
		nodesWithErrors     int
		nodesPending        int
		deterministicChecks int
		modelsSortedChecks  int
		statusHealthyChecks int
		malformedInjected   int
		distinctZones       = map[string]bool{}
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+29))
		now := baseTimes[int(seed-1)%len(baseTimes)]
		tz := zones[int(seed-1)%len(zones)]
		loc, zone := resolveLocationAt(tz, now)
		distinctZones[zone] = true
		today := now.In(loc).Format("2006-01-02")
		selected := []string{"m-1", "m-2", "m-3", "m-4"}
		known := make([]hubMachine, 0, len(selected))
		records := map[string]machineRecord{}
		for i, id := range selected {
			online := rng.IntN(3) != 0
			known = append(known, hubMachine{ID: id, Name: "Box " + string(rune('A'+i)), Online: online})
			if i == 3 {
				continue // pending machine with no record
			}
			var rows []AggRow
			dayCount := 3 + rng.IntN(10)
			for d := 0; d < dayCount; d++ {
				offset := rng.IntN(36)
				date, ok := shiftYMD(today, -offset)
				if !ok {
					t.Fatalf("seed %d: shiftYMD failed", seed)
				}
				rt := runtimes[rng.IntN(len(runtimes))]
				model := models[rng.IntN(len(models))]
				effort := efforts[rng.IntN(len(efforts))]
				c := randCounters(rng)
				if c == (Counters{}) {
					c.Steps = 1
				}
				if !c.Valid() {
					continue
				}
				rows = append(rows, row(date, rt, model, effort, c))
			}
			if i == 0 {
				// Deterministic coverage rows: today, yesterday, and 7d previous day.
				rows = append(rows,
					row(today, RuntimeCodex, "seed-model-a", "high", Counters{
						Steps: 2, ReasonN: 2, Active: 1, Reason: 100,
						VisibleN: 1, Visible: 0,
						ToolN: 2, ToolSteps: 2, Tools: 4, Multi: 1, TimedMulti: 1, Overlap: 1, Peak: 2,
						EstimateN: 2, EstimateTokens: 200, EstimateMs: 4000, TTFTN: 2, TTFTMs: 800,
					}),
					row(today, RuntimeCodex, "seed-model-notTFT", "low", Counters{
						Steps: 1, Multi: 1, TimedMulti: 0, ToolN: 1, ToolSteps: 1, Tools: 2, Peak: 2,
					}),
					row(today, RuntimeClaudeCode, "seed-model-proxy", "medium", Counters{
						Steps: 2, VisibleN: 2, Visible: 1,
					}),
				)
				if yday, ok := shiftYMD(today, -1); ok {
					rows = append(rows, row(yday, RuntimeCodex, "seed-model-a", "high", Counters{
						Steps: 1, TTFTN: 1, TTFTMs: 500, EstimateN: 1, EstimateTokens: 100, EstimateMs: 2000,
					}))
				}
				if weekPrev, ok := shiftYMD(today, -8); ok {
					rows = append(rows, row(weekPrev, RuntimeCodex, "seed-model-b", "high", Counters{Steps: 1}))
				}
				if monthDay, ok := shiftYMD(today, -20); ok {
					rows = append(rows, row(monthDay, RuntimeCodex, "seed-model-b", "high", Counters{Steps: 1}))
				}
				rows = append(rows, row(today, RuntimeCodex, "bad-row", "high", Counters{Steps: -1}))
				malformedInjected++
			}
			rec := recSnap(now, "Box "+string(rune('A'+i)), rows...)
			rec.Snapshot.Zone = zone
			rec.Snapshot.Today = today
			if rng.IntN(3) == 0 {
				rec.Snapshot.Errors = int64(rng.IntN(5) + 1)
				nodesWithErrors++
			}
			if rng.IntN(4) == 0 {
				rec.Snapshot.Partial = true
			}
			records[id] = rec
		}
		a := newInsightApp(now, tz, selected, known, records)
		seedsRun++

		for _, window := range []string{windowToday, window7d, window30d} {
			runtimeFilter := ""
			machineFilter := ""
			if window != window7d {
				if rng.IntN(2) == 0 {
					runtimeFilter = []string{runtimeFilterCodex, runtimeFilterClaude, runtimeFilterAgy}[rng.IntN(3)]
				}
				if rng.IntN(2) == 0 {
					machineFilter = "Box A"
					machinesFiltered++
				}
			}
			args := map[string]any{"window": window}
			if runtimeFilter != "" {
				args["runtime"] = runtimeFilter
			}
			if machineFilter != "" {
				args["machine"] = machineFilter
			}
			rawArgs, _ := json.Marshal(args)
			text := callToolOK(t, a, toolSummary, string(rawArgs))
			if len(text) > maxToolTextBytes {
				t.Fatalf("seed %d: summary too large: %d", seed, len(text))
			}
			assertNoPathLeak(t, text, "/home", "C:\\", "\\")
			if second := callToolOK(t, a, toolSummary, string(rawArgs)); second != text {
				t.Fatalf("seed %d: summary output not deterministic", seed)
			} else {
				deterministicChecks++
			}
			out := mustMap(t, text)
			cur := subMap(t, out, "current")
			if numOf(t, cur, "steps") > 0 {
				summariesWithSteps++
			}
			if machineFilter != "" && numOf(t, cur, "machines") > 1 {
				t.Fatalf("seed %d: machine filter reported %v machines", seed, cur["machines"])
			}
			for _, key := range []string{"tool_step_rate", "tools_per_tool_step", "multi_tool_step_rate", "parallel_overlap_rate"} {
				if v := numPtrOf(t, cur, key); v != nil && key != "tools_per_tool_step" {
					if *v < 0 || *v > 1 {
						t.Fatalf("seed %d: %s = %v out of [0,1]", seed, key, *v)
					}
				}
			}
			if numPtrOf(t, cur, "ttft_median_ms") != nil {
				if numPtrOf(t, cur, "ttft_p95_ms") == nil || *numPtrOf(t, cur, "ttft_p95_ms") < *numPtrOf(t, cur, "ttft_median_ms") {
					t.Fatalf("seed %d: p95 < median: %v", seed, cur)
				}
			}
			explicit := subMap(t, cur, "reasoning_explicit")
			if numOf(t, explicit, "sampled_steps") > 0 {
				explicitSampled++
			}
			if rate := numPtrOf(t, explicit, "trigger_rate"); rate != nil {
				if *rate < 0 || *rate > 1 {
					t.Fatalf("seed %d: trigger_rate = %v", seed, *rate)
				}
			} else if numOf(t, explicit, "sampled_steps") > 0 {
				t.Fatalf("seed %d: trigger_rate nil with samples", seed)
			}
			proxy := subMap(t, cur, "visible_thinking_proxy")
			if numOf(t, proxy, "sampled_steps") > 0 {
				proxySampled++
			}
			if rate := numPtrOf(t, proxy, "rate"); rate != nil {
				if *rate < 0 || *rate > 1 {
					t.Fatalf("seed %d: proxy rate = %v", seed, *rate)
				}
			} else if numOf(t, proxy, "sampled_steps") > 0 {
				t.Fatalf("seed %d: proxy rate nil with samples", seed)
			}
			timed := numOf(t, cur, "timed_multi_tool_steps")
			overlap := numOf(t, cur, "overlap_steps")
			rate := numPtrOf(t, cur, "parallel_overlap_rate")
			if timed == 0 {
				if rate != nil {
					t.Fatalf("seed %d: overlap rate must be nil when timed_multi_tool_steps=0, got %v", seed, *rate)
				}
			} else {
				if rate == nil {
					t.Fatalf("seed %d: overlap rate nil with timed steps", seed)
				}
				approx(t, *rate, overlap/timed, 0.0001, "overlap rate")
			}
			trend := subMap(t, out, "trend")
			if window == window30d {
				if trend["available"] != false || trend["reason"] != "retention_window" {
					t.Fatalf("seed %d: 30d trend = %v", seed, trend)
				}
			}
			if trend["available"] == true {
				trendAvailable++
				stepsDelta := subMap(t, trend, "steps")
				curSteps := numOf(t, cur, "steps")
				prevSteps := numOf(t, stepsDelta, "previous")
				if prevSteps <= 0 {
					t.Fatalf("seed %d: trend available with previous steps %v", seed, prevSteps)
				}
				approx(t, numOf(t, stepsDelta, "delta"), curSteps-prevSteps, 0.01, "steps delta")
				approx(t, *numPtrOf(t, stepsDelta, "delta_pct"), (curSteps-prevSteps)/prevSteps*100, 0.05, "steps delta_pct")
				if overlapTrend, ok := trend["parallel_overlap_rate"].(map[string]any); ok {
					if v := numPtrOf(t, overlapTrend, "delta_pct"); v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
						t.Fatalf("seed %d: invalid delta_pct", seed)
					}
				}
			} else {
				trendUnavailable++
				if len(trend) != 3 {
					t.Fatalf("seed %d: unavailable trend carries deltas: %v", seed, trend)
				}
				if trend["reason"] == "" || trend["message"] == "" {
					t.Fatalf("seed %d: unavailable trend lacks reason/message: %v", seed, trend)
				}
			}
		}

		// Models ranking across every sort key.
		for _, sortBy := range []string{sortBySteps, sortByTTFT, sortByTPS, sortByReasoning, sortByParallelTools} {
			limit := rng.IntN(15) + 1
			rawArgs, _ := json.Marshal(map[string]any{"window": window7d, "sort_by": sortBy, "limit": limit})
			text := callToolOK(t, a, toolModels, string(rawArgs))
			if len(text) > maxToolTextBytes {
				t.Fatalf("seed %d: models output too large: %d", seed, len(text))
			}
			assertNoPathLeak(t, text, "/home", "C:\\", "\\")
			if second := callToolOK(t, a, toolModels, string(rawArgs)); second != text {
				t.Fatalf("seed %d: models output not deterministic", seed)
			} else {
				deterministicChecks++
			}
			out := mustMap(t, text)
			rows, _ := out["models"].([]any)
			if len(rows) > limit {
				t.Fatalf("seed %d: returned %d > limit %d", seed, len(rows), limit)
			}
			if int(numOf(t, out, "returned")) != len(rows) || int(numOf(t, out, "total_models")) < len(rows) {
				t.Fatalf("seed %d: models metadata mismatch: %v", seed, out)
			}
			for _, r := range rows {
				m := r.(map[string]any)
				timedM := numOf(t, m, "timed_multi_tool_steps")
				multiM := numOf(t, m, "multi_tool_steps")
				overlapM := numOf(t, m, "overlap_steps")
				rateM := numPtrOf(t, m, "parallel_overlap_rate")
				if timedM == 0 {
					if rateM != nil {
						t.Fatalf("seed %d: model overlap rate must be nil without timed steps: %v", seed, m)
					}
					if multiM > 0 {
						overlapUnmeasurable++
					}
				} else {
					if rateM == nil {
						t.Fatalf("seed %d: model overlap rate nil with timed steps: %v", seed, m)
					}
					approx(t, *rateM, overlapM/timedM, 0.0001, "model overlap rate")
					overlapMeasurable++
				}
			}
			// Verify sorted order externally.
			prevMissing := false
			prevKey := 0.0
			prevName := ""
			for _, r := range rows {
				m := r.(map[string]any)
				name := m["model"].(string)
				var key float64
				missing := false
				switch sortBy {
				case sortBySteps:
					key = numOf(t, m, "steps")
				case sortByTTFT:
					if v := numPtrOf(t, m, "ttft_median_ms"); v == nil {
						missing = true
					} else {
						key = *v
						modelsWithTTFT++
					}
					if missing {
						modelsMissingTTFT++
					}
				case sortByTPS:
					if v := numPtrOf(t, m, "est_step_tps"); v == nil {
						missing = true
					} else {
						key = *v
					}
				case sortByReasoning:
					if v := numPtrOf(t, subMap(t, m, "reasoning_explicit"), "trigger_rate"); v == nil {
						missing = true
					} else {
						key = *v
					}
				case sortByParallelTools:
					if v := numPtrOf(t, m, "parallel_overlap_rate"); v == nil {
						missing = true
					} else {
						key = *v
					}
				}
				if prevName != "" {
					if prevMissing && !missing {
						t.Fatalf("seed %d: %s sorted missing sample before present sample", seed, sortBy)
					}
					if prevMissing == missing {
						if sortBy == sortByTTFT {
							if key < prevKey-1e-9 || (math.Abs(key-prevKey) <= 1e-9 && name < prevName) {
								t.Fatalf("seed %d: ttft order violated: %s(%v) after %s(%v)", seed, name, key, prevName, prevKey)
							}
						} else if sortBy != sortBySteps {
							if key > prevKey+1e-9 || (math.Abs(key-prevKey) <= 1e-9 && name < prevName) {
								t.Fatalf("seed %d: %s order violated: %s(%v) after %s(%v)", seed, sortBy, name, key, prevName, prevKey)
							}
						} else if key > prevKey+1e-9 || (math.Abs(key-prevKey) <= 1e-9 && name < prevName) {
							t.Fatalf("seed %d: steps order violated: %s(%v) after %s(%v)", seed, name, key, prevName, prevKey)
						}
					}
				}
				prevMissing, prevKey, prevName = missing, key, name
			}
			if len(rows) > 0 {
				modelsSortedChecks++
			}
		}

		// Nodes and status invariants.
		includeOffline := rng.IntN(2) == 0
		rawNodes, _ := json.Marshal(map[string]any{"include_offline": includeOffline})
		nodesText := callToolOK(t, a, toolNodes, string(rawNodes))
		if len(nodesText) > maxToolTextBytes {
			t.Fatalf("seed %d: nodes output too large", seed)
		}
		assertNoPathLeak(t, nodesText, "/home", "C:\\", "\\")
		if second := callToolOK(t, a, toolNodes, string(rawNodes)); second != nodesText {
			t.Fatalf("seed %d: nodes output not deterministic", seed)
		} else {
			deterministicChecks++
		}
		nodesOut := mustMap(t, nodesText)
		if int(numOf(t, nodesOut, "configured")) != len(selected) {
			t.Fatalf("seed %d: nodes configured = %v", seed, nodesOut["configured"])
		}
		comps, _ := nodesOut["computers"].([]any)
		if int(numOf(t, nodesOut, "listed")) != len(comps) {
			t.Fatalf("seed %d: nodes listed mismatch", seed)
		}
		for _, c := range comps {
			entry := c.(map[string]any)
			status, _ := entry["status"].(string)
			if status != "online" && status != "offline" && status != "pending" {
				t.Fatalf("seed %d: invalid node status %q", seed, status)
			}
			if status == "pending" {
				nodesPending++
			}
			if !includeOffline && status == "offline" {
				t.Fatalf("seed %d: offline entry listed with include_offline=false", seed)
			}
			errs := numOf(t, entry, "errors")
			partial, _ := entry["partial"].(bool)
			if (errs > 0 || partial || status != "online") && entry["error_summary"] == nil {
				t.Fatalf("seed %d: node with issue has nil error summary: %v", seed, entry)
			}
		}
		st := a.connectorStatus(context.Background())
		if st.State != wire.ConnectorStateOk {
			t.Fatalf("seed %d: status state = %q", seed, st.State)
		}
		if len(st.SyncHealth) > maxStatusHealthItems {
			t.Fatalf("seed %d: sync_health exceeds bound", seed)
		}
		if strings.ContainsAny(st.Account, `/\`) {
			t.Fatalf("seed %d: status account leaks path separators: %q", seed, st.Account)
		}
		for _, sh := range st.SyncHealth {
			if !sh.State.Valid() || sh.Stage != wire.SyncStageIncremental {
				t.Fatalf("seed %d: invalid sync health: %+v", seed, sh)
			}
			if sh.State == wire.SyncStateHealthy {
				statusHealthyChecks++
			}
			subject := sh.Subject.String()
			for _, id := range selected {
				if strings.Contains(subject, id) {
					t.Fatalf("seed %d: subject leaks machine id %q", seed, id)
				}
			}
		}
	}

	if seedsRun != numSeeds || malformedInjected != numSeeds {
		t.Fatalf("seeds run = %d (want %d), malformed injected = %d", seedsRun, numSeeds, malformedInjected)
	}
	if summariesWithSteps == 0 || trendAvailable == 0 || trendUnavailable == 0 ||
		modelsWithTTFT == 0 || modelsMissingTTFT == 0 || overlapMeasurable == 0 || overlapUnmeasurable == 0 ||
		explicitSampled == 0 || proxySampled == 0 || machinesFiltered == 0 || nodesPending == 0 ||
		deterministicChecks == 0 || modelsSortedChecks == 0 || statusHealthyChecks == 0 {
		t.Fatalf("anti-vacuity failed: steps=%d trendAvail=%d trendUnavail=%d ttft=%d noTTFT=%d overlapM=%d overlapU=%d explicit=%d proxy=%d machinesFiltered=%d pending=%d det=%d sorted=%d healthy=%d invalid=%d",
			summariesWithSteps, trendAvailable, trendUnavailable, modelsWithTTFT, modelsMissingTTFT,
			overlapMeasurable, overlapUnmeasurable, explicitSampled, proxySampled, machinesFiltered,
			nodesPending, deterministicChecks, modelsSortedChecks, statusHealthyChecks, malformedInjected)
	}
	if len(distinctZones) < 3 {
		t.Fatalf("expected at least 3 distinct resolved timezones, got %v", distinctZones)
	}
	t.Logf("property coverage: seeds=%d zones=%d summariesWithSteps=%d trendAvail=%d trendUnavail=%d ttftModels=%d missingTTFTModels=%d overlapMeasured=%d overlapUnmeasured=%d explicit=%d proxy=%d filtered=%d errors=%d pending=%d det=%d sorted=%d healthy=%d",
		seedsRun, len(distinctZones), summariesWithSteps, trendAvailable, trendUnavailable, modelsWithTTFT,
		modelsMissingTTFT, overlapMeasurable, overlapUnmeasurable, explicitSampled, proxySampled,
		machinesFiltered, nodesWithErrors, nodesPending, deterministicChecks, modelsSortedChecks, statusHealthyChecks)
}

type staticSnapshotNodes struct {
	snap Snapshot
}

func (n staticSnapshotNodes) Call(_ context.Context, _ string, _ string, _ any, out any) error {
	b, err := json.Marshal(n.snap)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func TestConnectorToolsConcurrentReadsWithSyncRace(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	snap := Snapshot{
		Version:     1,
		GeneratedAt: now.Format(time.RFC3339),
		Today:       "2026-12-27",
		Zone:        "UTC",
		Days:        RetentionDays,
		Rows: []AggRow{
			row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{
				Steps: 3, TTFTN: 1, TTFTMs: 500, EstimateN: 3, EstimateTokens: 300, EstimateMs: 6000,
				ReasonN: 3, Active: 1, Reason: 400, ToolN: 3, ToolSteps: 2, Tools: 3, Multi: 1, TimedMulti: 1, Overlap: 1, Peak: 2,
			}),
			row("2026-12-26", RuntimeCodex, "model-a", "high", Counters{Steps: 2}),
		},
	}
	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-a", "m-b"}, Timezone: "UTC"}
	a.nodes = staticSnapshotNodes{snap: snap}
	a.lister = &fakeLister{machines: []hubMachine{
		{ID: "m-a", Name: "Alpha", Online: true},
		{ID: "m-b", Name: "Beta", Online: true},
	}}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	recordErr := func(err error) {
		if err != nil {
			select {
			case errCh <- err:
			default:
			}
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 25; i++ {
			a.syncAll(context.Background(), time.Second)
		}
	}()
	for _, worker := range []string{"summary", "models", "nodes", "status", "ui"} {
		wg.Add(1)
		go func(worker string) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				switch worker {
				case "summary":
					text, err := a.callConnectorTool(context.Background(), toolSummary, json.RawMessage(`{"window":"today"}`))
					if err == nil && text == "" {
						err = errors.New("empty summary")
					}
					recordErr(err)
				case "models":
					text, err := a.callConnectorTool(context.Background(), toolModels, json.RawMessage(`{"window":"7d","sort_by":"ttft"}`))
					if err == nil && text == "" {
						err = errors.New("empty models")
					}
					recordErr(err)
				case "nodes":
					text, err := a.callConnectorTool(context.Background(), toolNodes, json.RawMessage(`{}`))
					if err == nil && text == "" {
						err = errors.New("empty nodes")
					}
					recordErr(err)
				case "status":
					st := a.connectorStatus(context.Background())
					if st.State != wire.ConnectorStateOk {
						recordErr(errors.New("unexpected status state"))
					}
				case "ui":
					req := extUIRequest("en-US", 1)
					if v, err := a.renderSummary(context.Background(), req); err != nil {
						recordErr(err)
					} else if err := wire.CheckView(v); err != nil {
						recordErr(err)
					}
					cardReq := extUIRequest("ja-JP", 1)
					if v, err := a.renderCard(context.Background(), cardReq); err != nil {
						recordErr(err)
					} else if err := wire.CheckView(v); err != nil {
						recordErr(err)
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent worker error: %v", err)
	}
}
