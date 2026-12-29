package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func toolCallParams(t *testing.T, name, args string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contribution": connectorID,
		"name":         name,
		"args":         json.RawMessage(args),
	})
	if err != nil {
		t.Fatalf("marshal tool params: %v", err)
	}
	return raw
}

func mustToolCall(t *testing.T, a *app, name, args string) (string, error) {
	t.Helper()
	res, err := a.connectorMethods()(context.Background(), "tools.call", toolCallParams(t, name, args))
	if err != nil {
		return "", err
	}
	callRes, ok := res.(wire.ConnectorCallResult)
	if !ok {
		t.Fatalf("tools.call result type = %T", res)
	}
	return callRes.Text, nil
}

func callToolOK(t *testing.T, a *app, name, args string) string {
	t.Helper()
	text, err := mustToolCall(t, a, name, args)
	if err != nil {
		t.Fatalf("%s %s: %v", name, args, err)
	}
	return text
}

func decodeJSONMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("decode tool output: %v\n%s", err, text)
	}
	return m
}

func subMap(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	sub, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("key %q is %T, want object", key, v)
	}
	return sub
}

func numOf(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, m)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("key %q is %T, want number", key, v)
	}
	return f
}

func numPtrOf(t *testing.T, m map[string]any, key string) *float64 {
	t.Helper()
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("key %q is %T, want number or null", key, v)
	}
	return &f
}

func approx(t *testing.T, got, want, eps float64, label string) {
	t.Helper()
	if math.Abs(got-want) > eps {
		t.Fatalf("%s = %v, want %v (±%v)", label, got, want, eps)
	}
}

func assertNoPathLeak(t *testing.T, text string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if strings.Contains(text, n) {
			t.Fatalf("output leaks %q: %s", n, text)
		}
	}
	if strings.Contains(text, "NaN") || strings.Contains(text, "Inf") {
		t.Fatalf("output contains non-finite number: %s", text)
	}
}

func newInsightApp(now time.Time, tz string, selected []string, known []hubMachine, records map[string]machineRecord) *app {
	a := newApp("")
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: selected, Timezone: tz}
	a.known = known
	a.knownAt = now
	a.state = newHubState()
	for id, rec := range records {
		a.state.Machines[id] = rec
	}
	return a
}

func recSnap(now time.Time, name string, rows ...AggRow) machineRecord {
	return machineRecord{
		ID:       name,
		Name:     name,
		SyncedAt: now,
		Snapshot: Snapshot{
			Version:     1,
			GeneratedAt: now.Format(time.RFC3339),
			Today:       now.Format("2006-01-02"),
			Zone:        "UTC",
			Days:        RetentionDays,
			Rows:        rows,
		},
	}
}

func row(date, runtime, model, effort string, c Counters) AggRow {
	return AggRow{Date: date, Runtime: runtime, Model: model, Effort: effort, Counters: c}
}

func TestSummaryWindowMetricsAndTrend(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "m-a", Name: "Workstation A", Online: true},
		{ID: "m-b", Name: "Laptop B", Online: true},
	}
	records := map[string]machineRecord{
		"m-a": recSnap(now, "Workstation A",
			row("2026-12-27", RuntimeCodex, "model-alpha", "high", Counters{
				Steps: 6, OutN: 6, Out: 600, ReasonN: 6, Active: 4, Reason: 2400, Long4: 1,
				ToolN: 6, ToolSteps: 3, Tools: 8, Multi: 2, TimedMulti: 1, Overlap: 1, Peak: 3,
				EstimateN: 6, EstimateTokens: 600, EstimateMs: 12000, TTFTN: 2, TTFTMs: 2000,
			}),
			row("2026-12-27", RuntimeClaudeCode, "model-beta", "medium", Counters{
				Steps: 4, ReasonN: 4, Active: 2, Reason: 1200, Long4: 1, Long8: 1,
				VisibleN: 4, Visible: 1, ToolN: 4, ToolSteps: 2, Tools: 4, Multi: 1, TimedMulti: 1, Peak: 2,
				EstimateN: 4, EstimateTokens: 400, EstimateMs: 8000, TTFTN: 2, TTFTMs: 4000,
			}),
			row("2026-12-26", RuntimeCodex, "model-alpha", "high", Counters{
				Steps: 5, ReasonN: 5, Active: 2, Reason: 1000,
				ToolN: 5, ToolSteps: 2, Tools: 3, Multi: 1, TimedMulti: 1, Peak: 2,
				EstimateN: 5, EstimateTokens: 500, EstimateMs: 10000, TTFTN: 2, TTFTMs: 2400,
			}),
			row("2026-12-19", RuntimeCodex, "model-alpha", "high", Counters{Steps: 4, ReasonN: 4, Active: 1, Reason: 100}),
			row("2026-11-28", RuntimeCodex, "model-alpha", "high", Counters{Steps: 1}),
			row("2026-11-27", RuntimeCodex, "model-alpha", "high", Counters{Steps: 7}),
		),
		"m-b": recSnap(now, "Laptop B",
			row("2026-12-27", RuntimeCodex, "model-alpha", "high", Counters{
				Steps: 2, ReasonN: 2, Active: 1, Reason: 400,
				ToolN: 2, ToolSteps: 1, Tools: 2, Multi: 1, Peak: 2,
				EstimateN: 2, EstimateTokens: 200, EstimateMs: 4000, TTFTN: 1, TTFTMs: 1100,
			}),
			row("2026-12-27", RuntimeAntigravity, "model-gamma", "low", Counters{
				Steps: 3, VisibleN: 3, Visible: 1,
				ToolN: 3, ToolSteps: 1, Tools: 2, Multi: 1, Peak: 2,
				EstimateN: 3, EstimateTokens: 300, EstimateMs: 5000,
			}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-a", "m-b"}, known, records)

	text := callToolOK(t, a, toolSummary, `{"window":"today"}`)
	assertNoPathLeak(t, text, "/home", "C:\\", "m-a", "Workstation A")
	out := decodeJSONMap(t, text)
	if out["window"] != "today" || out["today"] != "2026-12-27" || out["timezone"] != "UTC" {
		t.Fatalf("unexpected header: %v", out)
	}
	period := subMap(t, out, "period")
	if period["from"] != "2026-12-27" || period["to"] != "2026-12-27" || numOf(t, period, "days") != 1 {
		t.Fatalf("unexpected period: %v", period)
	}
	prevPeriod := subMap(t, out, "previous_period")
	if prevPeriod["from"] != "2026-12-26" || prevPeriod["to"] != "2026-12-26" {
		t.Fatalf("unexpected previous period: %v", prevPeriod)
	}
	cur := subMap(t, out, "current")
	if numOf(t, cur, "steps") != 15 || numOf(t, cur, "models") != 3 || numOf(t, cur, "machines") != 2 {
		t.Fatalf("unexpected counts: %v", cur)
	}
	if numOf(t, cur, "ttft_samples") != 5 {
		t.Fatalf("ttft_samples = %v, want 5", cur["ttft_samples"])
	}
	approx(t, *numPtrOf(t, cur, "ttft_median_ms"), 1033.3, 0.05, "ttft_median_ms")
	approx(t, *numPtrOf(t, cur, "ttft_p95_ms"), 2000.0, 0.05, "ttft_p95_ms")
	approx(t, *numPtrOf(t, cur, "est_step_tps"), 51.72, 0.01, "est_step_tps")
	if numOf(t, cur, "est_step_tps_samples") != 15 {
		t.Fatalf("est_step_tps_samples = %v", cur["est_step_tps_samples"])
	}
	explicit := subMap(t, cur, "reasoning_explicit")
	if numOf(t, explicit, "sampled_steps") != 12 || numOf(t, explicit, "triggered_steps") != 7 {
		t.Fatalf("explicit reasoning counters: %v", explicit)
	}
	approx(t, *numPtrOf(t, explicit, "trigger_rate"), 0.5833, 0.0001, "trigger_rate")
	approx(t, *numPtrOf(t, explicit, "active_mean_tokens"), 571.4, 0.05, "active_mean_tokens")
	if numOf(t, explicit, "long_4k_steps") != 2 || numOf(t, explicit, "long_8k_steps") != 1 {
		t.Fatalf("long reasoning counts: %v", explicit)
	}
	proxy := subMap(t, cur, "visible_thinking_proxy")
	if numOf(t, proxy, "sampled_steps") != 7 || numOf(t, proxy, "visible_steps") != 2 {
		t.Fatalf("visible proxy counters: %v", proxy)
	}
	approx(t, *numPtrOf(t, proxy, "rate"), 0.2857, 0.0001, "proxy rate")
	if numOf(t, cur, "tool_telemetry_steps") != 15 || numOf(t, cur, "tool_steps") != 7 {
		t.Fatalf("tool step counters: %v", cur)
	}
	approx(t, *numPtrOf(t, cur, "tool_step_rate"), 0.4667, 0.0001, "tool_step_rate")
	approx(t, *numPtrOf(t, cur, "tools_per_tool_step"), 2.29, 0.01, "tools_per_tool_step")
	if numOf(t, cur, "multi_tool_steps") != 5 {
		t.Fatalf("multi_tool_steps = %v", cur["multi_tool_steps"])
	}
	approx(t, *numPtrOf(t, cur, "multi_tool_step_rate"), 0.7143, 0.0001, "multi_tool_step_rate")
	if numOf(t, cur, "timed_multi_tool_steps") != 2 || numOf(t, cur, "overlap_steps") != 1 {
		t.Fatalf("parallel counters: %v", cur)
	}
	approx(t, *numPtrOf(t, cur, "parallel_overlap_rate"), 0.5, 0.0001, "parallel_overlap_rate")
	if numOf(t, cur, "peak_tools") != 3 {
		t.Fatalf("peak_tools = %v", cur["peak_tools"])
	}

	trend := subMap(t, out, "trend")
	if trend["available"] != true {
		t.Fatalf("trend should be available: %v", trend)
	}
	stepsDelta := subMap(t, trend, "steps")
	if numOf(t, stepsDelta, "current") != 15 || numOf(t, stepsDelta, "previous") != 5 || numOf(t, stepsDelta, "delta") != 10 {
		t.Fatalf("steps delta: %v", stepsDelta)
	}
	approx(t, *numPtrOf(t, stepsDelta, "delta_pct"), 200.0, 0.01, "steps delta_pct")
	ttftDelta := subMap(t, trend, "ttft_median_ms")
	approx(t, *numPtrOf(t, ttftDelta, "delta"), -166.7, 0.05, "ttft delta")
	approx(t, *numPtrOf(t, ttftDelta, "delta_pct"), -13.89, 0.02, "ttft delta_pct")
	tpsDelta := subMap(t, trend, "est_step_tps")
	approx(t, *numPtrOf(t, tpsDelta, "delta_pct"), 3.44, 0.02, "tps delta_pct")
	if _, ok := trend["visible_thinking_proxy_rate"]; ok {
		t.Fatalf("proxy rate trend should be omitted when previous has no proxy samples: %v", trend)
	}
	overlapDelta := subMap(t, trend, "parallel_overlap_rate")
	if numOf(t, overlapDelta, "previous") != 0 {
		t.Fatalf("overlap previous = %v, want 0", overlapDelta["previous"])
	}
	if numPtrOf(t, overlapDelta, "delta_pct") != nil {
		t.Fatalf("delta_pct must be null when previous is 0: %v", overlapDelta)
	}

	// Runtime filter selects only Claude Code rows.
	claude := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today","runtime":"claude"}`))
	curClaude := subMap(t, claude, "current")
	if numOf(t, curClaude, "steps") != 4 || numOf(t, curClaude, "models") != 1 || numOf(t, curClaude, "machines") != 1 {
		t.Fatalf("claude filter counts: %v", curClaude)
	}
	approx(t, *numPtrOf(t, subMap(t, curClaude, "reasoning_explicit"), "trigger_rate"), 0.5, 0.0001, "claude trigger")
	approx(t, *numPtrOf(t, subMap(t, curClaude, "visible_thinking_proxy"), "rate"), 0.25, 0.0001, "claude proxy")
	if subMap(t, claude, "filters")["runtime"] != "claude" {
		t.Fatalf("filters runtime: %v", claude["filters"])
	}

	// Machine filter by display name and by ID selects the same computer.
	byName := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today","machine":"Laptop B"}`))
	byID := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today","machine":"m-b"}`))
	for label, got := range map[string]map[string]any{"name": byName, "id": byID} {
		c := subMap(t, got, "current")
		if numOf(t, c, "steps") != 5 || numOf(t, c, "models") != 2 || numOf(t, c, "machines") != 1 {
			t.Fatalf("machine filter %s counts: %v", label, c)
		}
		tr := subMap(t, got, "trend")
		if tr["available"] != false || tr["reason"] != "no_baseline_data" {
			t.Fatalf("machine filter %s trend: %v", label, tr)
		}
		f := subMap(t, got, "filters")
		if f["machine"] != "Laptop B" || f["machine_id"] != "m-b" {
			t.Fatalf("machine filter %s filters: %v", label, f)
		}
	}

	// 7d window includes today plus the 12-19 previous-period row in the comparison.
	week := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"7d"}`))
	weekCur := subMap(t, week, "current")
	if numOf(t, weekCur, "steps") != 20 {
		t.Fatalf("7d current steps = %v, want 20", weekCur["steps"])
	}
	weekTrend := subMap(t, week, "trend")
	if weekTrend["available"] != true || numOf(t, subMap(t, weekTrend, "steps"), "previous") != 4 {
		t.Fatalf("7d trend: %v", weekTrend)
	}

	// 30d keeps only 30 days: previous 30d period has no baseline, and no delta is fabricated.
	month := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"30d"}`))
	monthCur := subMap(t, month, "current")
	if numOf(t, monthCur, "steps") != 25 {
		t.Fatalf("30d current steps = %v, want 25", monthCur["steps"])
	}
	monthTrend := subMap(t, month, "trend")
	if monthTrend["available"] != false || monthTrend["reason"] != "retention_window" {
		t.Fatalf("30d trend: %v", monthTrend)
	}
	if len(monthTrend) != 3 {
		t.Fatalf("30d trend must carry only available/reason/message: %v", monthTrend)
	}
	if msg, _ := monthTrend["message"].(string); !strings.Contains(msg, "30 days") {
		t.Fatalf("30d trend message: %q", msg)
	}
}

func TestSummaryEmptyDataAndZeroSamples(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, map[string]machineRecord{})
	out := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{}`))
	if out["window"] != "7d" {
		t.Fatalf("default window = %v, want 7d", out["window"])
	}
	cur := subMap(t, out, "current")
	if numOf(t, cur, "steps") != 0 || numOf(t, cur, "models") != 0 || numOf(t, cur, "machines") != 0 {
		t.Fatalf("empty current: %v", cur)
	}
	for _, key := range []string{"ttft_median_ms", "ttft_p95_ms", "est_step_tps", "tool_step_rate", "tools_per_tool_step", "multi_tool_step_rate", "parallel_overlap_rate"} {
		if numPtrOf(t, cur, key) != nil {
			t.Fatalf("empty window %s should be null, got %v", key, cur[key])
		}
	}
	if numPtrOf(t, subMap(t, cur, "reasoning_explicit"), "trigger_rate") != nil {
		t.Fatalf("empty explicit trigger rate should be null")
	}
	if numPtrOf(t, subMap(t, cur, "visible_thinking_proxy"), "rate") != nil {
		t.Fatalf("empty proxy rate should be null")
	}
	tr := subMap(t, out, "trend")
	if tr["available"] != false || tr["reason"] != "no_baseline_data" {
		t.Fatalf("empty trend: %v", tr)
	}
}

func TestSummaryExplicitReasoningAndVisibleProxyStaySeparate(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeClaudeCode, "proxy-only", "high", Counters{Steps: 5, VisibleN: 5, Visible: 3}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	cur := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	explicit := subMap(t, cur, "reasoning_explicit")
	if numOf(t, explicit, "sampled_steps") != 0 || numOf(t, explicit, "triggered_steps") != 0 {
		t.Fatalf("proxy-only row leaked into explicit reasoning: %v", explicit)
	}
	if numPtrOf(t, explicit, "trigger_rate") != nil || numPtrOf(t, explicit, "active_mean_tokens") != nil {
		t.Fatalf("explicit reasoning rates must be null when no reasoning tokens sampled: %v", explicit)
	}
	proxy := subMap(t, cur, "visible_thinking_proxy")
	if numOf(t, proxy, "sampled_steps") != 5 || numOf(t, proxy, "visible_steps") != 3 {
		t.Fatalf("proxy counters: %v", proxy)
	}
	approx(t, *numPtrOf(t, proxy, "rate"), 0.6, 0.0001, "proxy rate")

	records["m-1"] = recSnap(now, "Box",
		row("2026-12-27", RuntimeClaudeCode, "both", "high", Counters{Steps: 4, ReasonN: 4, Active: 1, Reason: 500, VisibleN: 2, Visible: 2}),
	)
	a = newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	cur = subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	explicit = subMap(t, cur, "reasoning_explicit")
	proxy = subMap(t, cur, "visible_thinking_proxy")
	approx(t, *numPtrOf(t, explicit, "trigger_rate"), 0.25, 0.0001, "explicit trigger")
	approx(t, *numPtrOf(t, proxy, "rate"), 1.0, 0.0001, "proxy rate")
}

func TestSummaryParallelOverlapHonesty(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "untimed", "high", Counters{Steps: 4, ToolN: 4, ToolSteps: 4, Tools: 8, Multi: 4, TimedMulti: 0, Overlap: 0, Peak: 2}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	cur := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	if numOf(t, cur, "multi_tool_steps") != 4 || numOf(t, cur, "timed_multi_tool_steps") != 0 {
		t.Fatalf("multi/timed counters: %v", cur)
	}
	if numPtrOf(t, cur, "parallel_overlap_rate") != nil {
		t.Fatalf("overlap rate must be null when no timed multi-tool step exists: %v", cur["parallel_overlap_rate"])
	}

	records["m-1"] = recSnap(now, "Box",
		row("2026-12-27", RuntimeCodex, "timed", "high", Counters{Steps: 4, ToolN: 4, ToolSteps: 4, Tools: 8, Multi: 4, TimedMulti: 3, Overlap: 2, Peak: 2}),
	)
	a = newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	cur = subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	approx(t, *numPtrOf(t, cur, "parallel_overlap_rate"), 0.6667, 0.0001, "parallel_overlap_rate")
}

func TestSummaryTTFTQuantileWeightedAndInvalidSamplesIgnored(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "m1", "high", Counters{Steps: 5, TTFTN: 1, TTFTMs: 100}),
			row("2026-12-27", RuntimeCodex, "m2", "high", Counters{Steps: 5, TTFTN: 3, TTFTMs: 600}),
			row("2026-12-27", RuntimeCodex, "m3", "high", Counters{Steps: 5, TTFTN: 1, TTFTMs: 300}),
			row("2026-12-27", RuntimeCodex, "bad", "high", Counters{Steps: 2, TTFTN: 2, TTFTMs: 0}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	cur := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	if numOf(t, cur, "ttft_samples") != 5 {
		t.Fatalf("ttft_samples = %v, want 5 (zero-duration samples ignored)", cur["ttft_samples"])
	}
	approx(t, *numPtrOf(t, cur, "ttft_median_ms"), 200.0, 0.05, "median")
	approx(t, *numPtrOf(t, cur, "ttft_p95_ms"), 300.0, 0.05, "p95")
}

func TestModelsRankingMissingSamplesLastAndDeterministicTies(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "fast", "high", Counters{
				Steps: 5, TTFTN: 1, TTFTMs: 500, EstimateN: 1, EstimateTokens: 100, EstimateMs: 1000,
				ReasonN: 2, Active: 1, ToolN: 5, ToolSteps: 5, Tools: 2, Multi: 2, TimedMulti: 2, Overlap: 1, Peak: 2,
			}),
			row("2026-12-27", RuntimeCodex, "slow", "high", Counters{
				Steps: 10, TTFTN: 1, TTFTMs: 2000, EstimateN: 1, EstimateTokens: 50, EstimateMs: 1000,
				ReasonN: 5, Active: 4, ToolN: 10, ToolSteps: 10, Tools: 5, Multi: 5, TimedMulti: 5, Overlap: 1, Peak: 5,
			}),
			row("2026-12-27", RuntimeCodex, "nottft", "high", Counters{
				Steps: 20, EstimateN: 1, EstimateTokens: 200, EstimateMs: 1000,
				VisibleN: 3, Visible: 1, ToolN: 2, ToolSteps: 2, Tools: 2, Multi: 2, Peak: 2,
			}),
			row("2026-12-27", RuntimeCodex, "proxyonly", "high", Counters{
				Steps: 2, VisibleN: 2, Visible: 2,
			}),
			row("2026-12-27", RuntimeCodex, "tie-b", "high", Counters{Steps: 1}),
			row("2026-12-27", RuntimeCodex, "tie-a", "high", Counters{Steps: 1}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)

	modelNames := func(sortBy string, limit int) []string {
		t.Helper()
		args := map[string]any{"window": "today", "sort_by": sortBy}
		if limit > 0 {
			args["limit"] = limit
		}
		raw, _ := json.Marshal(args)
		text := callToolOK(t, a, toolModels, string(raw))
		out := decodeJSONMap(t, text)
		rows, ok := out["models"].([]any)
		if !ok {
			t.Fatalf("models not array: %v", out)
		}
		names := make([]string, 0, len(rows))
		for _, r := range rows {
			names = append(names, r.(map[string]any)["model"].(string))
		}
		return names
	}
	expect := func(label string, got, want []string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s order = %v, want %v", label, got, want)
		}
	}
	expect("steps", modelNames("steps", 0), []string{"nottft", "slow", "fast", "proxyonly", "tie-a", "tie-b"})
	expect("ttft", modelNames("ttft", 0), []string{"fast", "slow", "nottft", "proxyonly", "tie-a", "tie-b"})
	expect("tps", modelNames("tps", 0), []string{"nottft", "fast", "slow", "proxyonly", "tie-a", "tie-b"})
	expect("reasoning", modelNames("reasoning", 0), []string{"slow", "fast", "nottft", "proxyonly", "tie-a", "tie-b"})
	expect("parallel_tools", modelNames("parallel_tools", 0), []string{"fast", "slow", "nottft", "proxyonly", "tie-a", "tie-b"})

	// Limit and deterministic output.
	raw, _ := json.Marshal(map[string]any{"window": "today", "sort_by": "ttft", "limit": 2})
	first := callToolOK(t, a, toolModels, string(raw))
	second := callToolOK(t, a, toolModels, string(raw))
	if first != second {
		t.Fatalf("models output is not deterministic across identical calls")
	}
	out := decodeJSONMap(t, first)
	if numOf(t, out, "total_models") != 6 || numOf(t, out, "returned") != 2 || numOf(t, out, "limit") != 2 {
		t.Fatalf("models limit metadata: %v", out)
	}
	rows := out["models"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["model"] != "fast" || rows[1].(map[string]any)["model"] != "slow" {
		t.Fatalf("limited rows: %v", rows)
	}
	// Proxy-only model must not expose an explicit trigger rate.
	full := decodeJSONMap(t, callToolOK(t, a, toolModels, `{"window":"today","sort_by":"steps","limit":50}`))
	for _, r := range full["models"].([]any) {
		m := r.(map[string]any)
		if m["model"] == "proxyonly" {
			if numPtrOf(t, subMap(t, m, "reasoning_explicit"), "trigger_rate") != nil {
				t.Fatalf("proxy-only model has explicit trigger_rate: %v", m)
			}
			approx(t, *numPtrOf(t, subMap(t, m, "visible_thinking_proxy"), "rate"), 1.0, 0.0001, "proxy rate")
		}
		if m["model"] == "nottft" {
			if numPtrOf(t, m, "ttft_median_ms") != nil {
				t.Fatalf("nottft has median: %v", m)
			}
		}
	}

	// Empty window returns an empty list with a clear message.
	emptyApp := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, map[string]machineRecord{})
	emptyOut := decodeJSONMap(t, callToolOK(t, emptyApp, toolModels, `{}`))
	if numOf(t, emptyOut, "total_models") != 0 || numOf(t, emptyOut, "returned") != 0 || emptyOut["message"] == "" {
		t.Fatalf("empty models output: %v", emptyOut)
	}
}

func TestNodesStatusesFilteringAndPathRedaction(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "m-online", Name: "Workstation A", Online: true},
		{ID: "m-offline", Name: "Laptop B", Online: false},
		{ID: "m-pending", Name: "New Box", Online: true},
		{ID: "m-old", Name: "Old Box", Online: false},
		{ID: "m-unix", Name: "/home/user/.codex/sessions", Online: true},
		{ID: "m-win", Name: `C:\Users\user\AppData\Local`, Online: true},
	}
	offlineRec := recSnap(now.Add(-2*time.Hour), "Laptop B",
		row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 3}),
		row("2026-12-25", RuntimeCodex, "model-a", "high", Counters{Steps: 5}),
	)
	offlineRec.Snapshot.Errors = 2
	offlineRec.Snapshot.Partial = true
	onlineRec := recSnap(now.Add(-time.Hour), "Workstation A",
		row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 5}),
		row("2026-12-26", RuntimeCodex, "model-a", "high", Counters{Steps: 3}),
	)
	unixRec := recSnap(now, "/home/user/.codex/sessions", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1}))
	winRec := recSnap(now, `C:\Users\user\AppData\Local`, row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1}))
	records := map[string]machineRecord{
		"m-online":  onlineRec,
		"m-offline": offlineRec,
		"m-unix":    unixRec,
		"m-win":     winRec,
	}
	a := newInsightApp(now, "UTC", []string{"m-online", "m-offline", "m-pending", "m-old", "m-unix", "m-win"}, known, records)

	text := callToolOK(t, a, toolNodes, `{}`)
	assertNoPathLeak(t, text, "/home", "user", "C:\\", "Users", "AppData", "\\")
	out := decodeJSONMap(t, text)
	if numOf(t, out, "configured") != 6 || numOf(t, out, "online") != 3 || numOf(t, out, "synced") != 4 {
		t.Fatalf("nodes summary counts: %v", out)
	}
	if numOf(t, out, "listed") != 6 || out["include_offline"] != true {
		t.Fatalf("nodes listed metadata: %v", out)
	}
	byID := map[string]map[string]any{}
	for _, item := range out["computers"].([]any) {
		m := item.(map[string]any)
		byID[m["id"].(string)] = m
	}
	online := byID["m-online"]
	if online["status"] != "online" || online["synced"] != true || online["errors"] != float64(0) || online["error_summary"] != nil {
		t.Fatalf("online entry: %v", online)
	}
	if numOf(t, online, "steps_today") != 5 || numOf(t, online, "steps_retained") != 8 {
		t.Fatalf("online steps: %v", online)
	}
	if online["synced_at"] != "2026-12-27T13:00:00Z" {
		t.Fatalf("online synced_at: %v", online["synced_at"])
	}
	offline := byID["m-offline"]
	if offline["status"] != "offline" || offline["partial"] != true || numOf(t, offline, "errors") != 2 {
		t.Fatalf("offline entry: %v", offline)
	}
	summary, _ := offline["error_summary"].(string)
	if !strings.Contains(summary, "2 parse error") || !strings.Contains(summary, "offline") || !strings.Contains(summary, "partial") {
		t.Fatalf("offline error summary: %q", summary)
	}
	pending := byID["m-pending"]
	if pending["status"] != "pending" || pending["synced"] != false || pending["synced_at"] != nil {
		t.Fatalf("pending entry: %v", pending)
	}
	if s, _ := pending["error_summary"].(string); !strings.Contains(s, "Waiting for the first sync") {
		t.Fatalf("pending error summary: %q", s)
	}
	old := byID["m-old"]
	if old["status"] != "offline" || old["synced"] != false {
		t.Fatalf("never-synced offline entry: %v", old)
	}
	if s, _ := old["error_summary"].(string); !strings.Contains(s, "offline") {
		t.Fatalf("old error summary: %q", s)
	}
	if byID["m-unix"]["name"] != "[path]" || byID["m-win"]["name"] != "[path]" {
		t.Fatalf("path names not redacted: %q / %q", byID["m-unix"]["name"], byID["m-win"]["name"])
	}

	// include_offline=false hides offline entries but keeps online and pending.
	noOffline := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{"include_offline":false}`))
	if noOffline["include_offline"] != false {
		t.Fatalf("include_offline not echoed: %v", noOffline)
	}
	for _, item := range noOffline["computers"].([]any) {
		m := item.(map[string]any)
		if m["status"] == "offline" {
			t.Fatalf("offline entry listed with include_offline=false: %v", m)
		}
	}
	if numOf(t, noOffline, "listed") != 4 {
		t.Fatalf("include_offline=false listed = %v, want 4", noOffline["listed"])
	}
}

func TestSanitizeDisplayTextPaths(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/home/user/.codex/sessions", "[path]"},
		{"see /home/user/secret/file.jsonl now", "see [path]"},
		{"/Users/alice/My Documents/Secret File.pdf", "[path]"},
		{"name /home/user/My Secret Document.txt", "name [path]"},
		{`C:\Users\John Doe`, "[path]"},
		{"/home/user/it's secret.txt", "[path]"},
		{"prefix (C:\\Users\\John Doe)", "prefix [path]"},
		{"Box\u0085Hidden", "Box Hidden"},
		{"Box\u202eRTL", "Box RTL"},
		{"Box\u2028Hidden", "Box Hidden"},
		{"see ~/My Documents/secret.txt", "see [path]"},
		{"~/secret/notes.txt", "[path]"},
		{"../up/secret", "[path]"},
		{"./local/secret", "[path]"},
		{`C:\Users\user\AppData\Roaming`, "[path]"},
		{`C:/Users/user/AppData`, "[path]"},
		{`\\server\share\secret`, "[path]"},
		{`dir\secret.txt`, "[path]"},
		{"file:///home/user/secret", "[path]"},
		{"Workstation A", "Workstation A"},
		{"box\nline\x00name", "box line name"},
		{"path=/home/user/x", "path=[path]"},
		{"mixed C:\\Users\\x and /tmp/y", "mixed [path]"},
	}
	for _, tc := range cases {
		got := sanitizeDisplayText(tc.in, 200)
		if got != tc.want {
			t.Errorf("sanitizeDisplayText(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.ContainsAny(got, "\\") {
			t.Errorf("sanitizeDisplayText(%q) left a backslash: %q", tc.in, got)
		}
	}
	if got := sanitizeDisplayText("abcdefghij", 5); len([]rune(got)) != 5 || !strings.HasSuffix(got, "…") {
		t.Fatalf("maxRuneText result = %q", got)
	}
}

func TestWindowBoundsAcrossDSTAndTZUTC(t *testing.T) {
	// Civil date arithmetic is independent of DST and year boundaries.
	checks := []struct {
		date  string
		delta int
		want  string
	}{
		{"2026-03-09", -6, "2026-03-03"},
		{"2026-03-09", -7, "2026-03-02"},
		{"2026-11-02", -1, "2026-11-01"},
		{"2026-01-01", -29, "2025-12-03"},
		{"2026-03-08", -1, "2026-03-07"},
	}
	for _, tc := range checks {
		got, ok := shiftYMD(tc.date, tc.delta)
		if !ok || got != tc.want {
			t.Errorf("shiftYMD(%s,%d) = %q,%v want %q", tc.date, tc.delta, got, ok, tc.want)
		}
	}
	for _, window := range []string{windowToday, window7d, window30d} {
		b, ok := resolveWindowBounds("2026-03-09", window)
		if !ok {
			t.Fatalf("resolveWindowBounds(%s) failed", window)
		}
		prevTo, _ := time.Parse("2006-01-02", b.PreviousTo)
		curFrom, _ := time.Parse("2006-01-02", b.CurrentFrom)
		if curFrom.Sub(prevTo) != 24*time.Hour {
			t.Fatalf("%s windows not adjacent: %+v", window, b)
		}
		curTo, _ := time.Parse("2006-01-02", b.CurrentTo)
		if int(curTo.Sub(curFrom).Hours()/24)+1 != b.Days {
			t.Fatalf("%s current range length mismatch: %+v", window, b)
		}
		prevFrom, _ := time.Parse("2006-01-02", b.PreviousFrom)
		prevTo = time.Date(prevTo.Year(), prevTo.Month(), prevTo.Day(), 0, 0, 0, 0, time.UTC)
		if int(prevTo.Sub(prevFrom).Hours()/24)+1 != b.Days {
			t.Fatalf("%s previous range length mismatch: %+v", window, b)
		}
	}

	loc, err := time.LoadLocation("America/New_York")
	if err == nil {
		now := time.Date(2026, 3, 9, 4, 30, 0, 0, time.UTC) // 00:30 EDT after spring forward
		records := map[string]machineRecord{
			"m-1": recSnap(now, "Box",
				row("2026-03-09", RuntimeCodex, "m", "high", Counters{Steps: 2, TTFTN: 1, TTFTMs: 400}),
				row("2026-03-08", RuntimeCodex, "m", "high", Counters{Steps: 3, TTFTN: 1, TTFTMs: 600}),
				row("2026-03-02", RuntimeCodex, "m", "high", Counters{Steps: 5}),
			),
		}
		a := newInsightApp(now, "America/New_York", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
		out := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`))
		if out["today"] != "2026-03-09" || out["timezone"] != loc.String() {
			t.Fatalf("DST today header: %v", out)
		}
		if numOf(t, subMap(t, out, "current"), "steps") != 2 || numOf(t, subMap(t, subMap(t, out, "trend"), "steps"), "previous") != 3 {
			t.Fatalf("DST today vs yesterday split: %v", out)
		}
		week := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"7d"}`))
		if numOf(t, subMap(t, week, "current"), "steps") != 5 || numOf(t, subMap(t, subMap(t, week, "trend"), "steps"), "previous") != 5 {
			t.Fatalf("DST 7d split: %v", week)
		}

		// Fall-back day (25 hours) keeps yesterday as one civil date.
		fallNow := time.Date(2026, 11, 2, 5, 30, 0, 0, time.UTC) // 00:30 EST after fall back
		fallRec := map[string]machineRecord{
			"m-1": recSnap(fallNow, "Box",
				row("2026-11-02", RuntimeCodex, "m", "high", Counters{Steps: 1}),
				row("2026-11-01", RuntimeCodex, "m", "high", Counters{Steps: 4}),
			),
		}
		fa := newInsightApp(fallNow, "America/New_York", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, fallRec)
		fout := decodeJSONMap(t, callToolOK(t, fa, toolSummary, `{"window":"today"}`))
		if fout["today"] != "2026-11-02" || numOf(t, subMap(t, fout, "current"), "steps") != 1 || numOf(t, subMap(t, subMap(t, fout, "trend"), "steps"), "previous") != 4 {
			t.Fatalf("fall-back split: %v", fout)
		}
	}

	// Fixed offset zone near midnight: 20:00Z is 01:30 next day in UTC+05:30.
	now := time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-28", RuntimeCodex, "m", "high", Counters{Steps: 6}),
			row("2026-12-27", RuntimeCodex, "m", "high", Counters{Steps: 2}),
		),
	}
	a := newInsightApp(now, "UTC+05:30", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	out := decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`))
	if out["today"] != "2026-12-28" || out["timezone"] != "UTC+05:30" {
		t.Fatalf("fixed-offset header: %v", out)
	}
	if numOf(t, subMap(t, out, "current"), "steps") != 6 || numOf(t, subMap(t, subMap(t, out, "trend"), "steps"), "previous") != 2 {
		t.Fatalf("fixed-offset split: %v", out)
	}

	// TZ=UTC with an empty setting resolves to UTC explicitly.
	t.Setenv("TZ", "UTC")
	b := newInsightApp(time.Date(2026, 12, 27, 23, 30, 0, 0, time.UTC), "", []string{"m-1"}, nil, map[string]machineRecord{})
	ds := b.buildModelDataset(nil)
	if ds.Zone != "UTC" || ds.Today != "2026-12-27" {
		t.Fatalf("TZ=UTC resolution: zone=%q today=%q", ds.Zone, ds.Today)
	}
}

func TestSummaryMultiMachineMergeFiltersAndPlaceholderGuard(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "m-a", Name: "Alpha", Online: true},
		{ID: "m-b", Name: "Beta", Online: true},
		{ID: "m-c", Name: "Gamma", Online: true},
	}
	records := map[string]machineRecord{
		"m-a": recSnap(now, "Alpha",
			row("2026-12-27", RuntimeClaudeCode, "claude-x", "high", Counters{Steps: 3, ReasonN: 1, Active: 0, Reason: 0, VisibleN: 2, Visible: 2}),
			row("2026-12-20", RuntimeCodex, "old", "high", Counters{Steps: 9}), // outside today window
		),
		"m-b": recSnap(now, "Beta",
			row("2026-12-27", RuntimeClaudeCode, "claude-x", "high", Counters{Steps: 2, ReasonN: 1, Active: 1, Reason: 800, VisibleN: 1, Visible: 1}),
		),
		"m-c": recSnap(now, "Gamma",
			row("2026-12-20", RuntimeCodex, "old", "high", Counters{Steps: 4}), // record exists but no today data
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-a", "m-b", "m-c"}, known, records)
	cur := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	if numOf(t, cur, "steps") != 5 || numOf(t, cur, "models") != 1 || numOf(t, cur, "machines") != 2 {
		t.Fatalf("merged counts: %v", cur)
	}
	// Cross-machine merge matches the Hub snapshot order: rows merge first and the Claude
	// placeholder guard runs once on the merged row (Active=1, so both sampled rows remain).
	explicit := subMap(t, cur, "reasoning_explicit")
	if numOf(t, explicit, "sampled_steps") != 2 || numOf(t, explicit, "triggered_steps") != 1 {
		t.Fatalf("merged explicit reasoning: %v", explicit)
	}
	approx(t, *numPtrOf(t, explicit, "trigger_rate"), 0.5, 0.0001, "merged trigger rate")
	proxy := subMap(t, cur, "visible_thinking_proxy")
	if numOf(t, proxy, "sampled_steps") != 3 || numOf(t, proxy, "visible_steps") != 3 {
		t.Fatalf("proxy counters: %v", proxy)
	}
	byMachine := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today","machine":"Alpha"}`)), "current")
	if numOf(t, byMachine, "steps") != 3 || numOf(t, byMachine, "machines") != 1 {
		t.Fatalf("Alpha filter: %v", byMachine)
	}
	// On the single machine the placeholder-zero row is suppressed by the guard.
	alphaExplicit := subMap(t, byMachine, "reasoning_explicit")
	if numOf(t, alphaExplicit, "sampled_steps") != 0 || numPtrOf(t, alphaExplicit, "trigger_rate") != nil {
		t.Fatalf("single-machine placeholder guard: %v", alphaExplicit)
	}
	week := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"7d"}`)), "current")
	if numOf(t, week, "steps") != 5 || numOf(t, week, "machines") != 2 {
		t.Fatalf("7d should exclude 12-20 rows from current window: %v", week)
	}
	month := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"30d"}`)), "current")
	if numOf(t, month, "steps") != 18 || numOf(t, month, "machines") != 3 {
		t.Fatalf("30d merged counts: %v", month)
	}
}

func TestSummaryIgnoresMalformedRowsAndSanitizesLabels(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("not-a-date", RuntimeCodex, "ok-model", "high", Counters{Steps: 99}),
			row("2026-12-27", RuntimeCodex, "ok-model", "high", Counters{Steps: 2}),
			row("2026-12-27", RuntimeCodex, "sk-secret999", "high", Counters{Steps: 3}),
			row("2026-12-27", RuntimeCodex, "/home/user/model", "high", Counters{Steps: 4}),
			row("2026-12-27", RuntimeCodex, "bad-counter", "high", Counters{Steps: -5}),
			row("2026-12-27", RuntimeCodex, "bad-invariant", "high", Counters{Steps: 1, ReasonN: 1, Active: 2}),
			row("2026-12-27", RuntimeCodex, "ok-model", "high", Counters{Steps: 1}),
			row("2026-12-27", "/home/user/secret", "ok-model", "high", Counters{Steps: 1}),
			row("2026-12-27", strings.Repeat("r", 3000), "ok-model", "high", Counters{Steps: 1}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	text := callToolOK(t, a, toolSummary, `{"window":"today"}`)
	assertNoPathLeak(t, text, "sk-secret999", "/home", "user", strings.Repeat("r", 50))
	cur := subMap(t, decodeJSONMap(t, text), "current")
	if numOf(t, cur, "steps") != 12 {
		t.Fatalf("valid rows should sum to 12 (2+3+4+1+1+1), got %v", cur["steps"])
	}
	if numOf(t, cur, "models") != 2 {
		t.Fatalf("sanitized models should be ok-model and unknown, got %v", cur["models"])
	}
	modelsText := callToolOK(t, a, toolModels, `{"window":"today"}`)
	assertNoPathLeak(t, modelsText, "/home", "user", strings.Repeat("r", 50))
	models := decodeJSONMap(t, modelsText)
	var names []string
	for _, r := range models["models"].([]any) {
		row := r.(map[string]any)
		names = append(names, row["model"].(string))
		for _, rt := range row["runtimes"].([]any) {
			if rt != RuntimeCodex && rt != UnknownLabel {
				t.Fatalf("unsanitized runtime in models output: %v", rt)
			}
		}
	}
	if strings.Join(names, ",") != "unknown,ok-model" {
		t.Fatalf("sanitized model names = %v", names)
	}
	v, err := a.renderSummary(context.Background(), extUIRequest("en-US", 1))
	if err != nil {
		t.Fatalf("renderSummary with unsanitized runtime: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("renderSummary CheckView: %v", err)
	}
	assertNoPathLeak(t, viewText(v), "/home", "user", strings.Repeat("r", 50))
}

func TestConnectorStatusHealthAndKnownMachines(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "m-online", Name: "Online Box", Online: true},
		{ID: "m-offline", Name: "Offline Box", Online: false},
		{ID: "m-pending", Name: "Pending Box", Online: true},
	}
	offlineRec := recSnap(now.Add(-time.Hour), "Offline Box", row("2026-12-27", RuntimeCodex, "m", "high", Counters{Steps: 3}))
	offlineRec.Snapshot.Errors = 4
	offlineRec.Snapshot.Partial = true
	onlineRec := recSnap(now, "Online Box",
		row("2026-12-27", RuntimeCodex, "m", "high", Counters{Steps: 6}),
		row("2026-12-26", RuntimeCodex, "m", "high", Counters{Steps: 2}),
	)
	a := newInsightApp(now, "UTC", []string{"m-online", "m-offline", "m-pending"}, known, map[string]machineRecord{
		"m-online":  onlineRec,
		"m-offline": offlineRec,
	})
	a.knownAt = time.Time{}
	lister := &countingLister{machines: known}
	a.lister = lister
	a.nodes = panicNodes{}

	st := a.connectorStatus(context.Background())
	if lister.calls != 0 {
		t.Fatalf("memory-only status must not query machines API, calls = %d", lister.calls)
	}
	_ = a.connectorStatus(context.Background())
	if lister.calls != 0 {
		t.Fatalf("memory-only status must keep lister calls at 0, calls = %d", lister.calls)
	}
	if st.State != wire.ConnectorStateOk {
		t.Fatalf("state = %q, want ok", st.State)
	}
	if !strings.Contains(st.Account, "3 configured, 1 online, 2 synced") || !strings.Contains(st.Account, "9 steps today") || !strings.Contains(st.Account, "11 steps retained") || !strings.Contains(st.Account, "1 with scan errors") {
		t.Fatalf("account summary = %q", st.Account)
	}
	if !st.LastSync.Equal(now) {
		t.Fatalf("last_sync = %v, want %v", st.LastSync, now)
	}
	if len(st.SyncHealth) != 3 {
		t.Fatalf("sync_health len = %d, want 3", len(st.SyncHealth))
	}
	states := map[string]wire.SyncState{}
	for _, sh := range st.SyncHealth {
		if sh.Stage != wire.SyncStageIncremental || sh.State == "" || !sh.State.Valid() {
			t.Fatalf("invalid sync_health entry: %+v", sh)
		}
		subject := sh.Subject.String()
		if !strings.HasPrefix(subject, "mv_") || len(subject) != len("mv_")+12 {
			t.Fatalf("subject not opaque hash: %q", subject)
		}
		for _, raw := range []string{"m-online", "m-offline", "m-pending", "Online Box", "Offline Box", "Pending Box"} {
			if strings.Contains(subject, raw) {
				t.Fatalf("subject leaks raw id/name %q: %q", raw, subject)
			}
		}
		states[subject] = sh.State
	}
	counts := map[wire.SyncState]int{}
	for _, state := range states {
		counts[state]++
	}
	if counts[wire.SyncStateHealthy] != 1 || counts[wire.SyncStatePartialFailure] != 1 || counts[wire.SyncStateDegraded] != 1 {
		t.Fatalf("sync health states = %v", counts)
	}
	if strings.ContainsAny(st.Account, `/\`) {
		t.Fatalf("status account leaks path separators: %q", st.Account)
	}

	empty := newInsightApp(now, "UTC", nil, nil, nil)
	est := empty.connectorStatus(context.Background())
	if est.State != wire.ConnectorStateNotConfigured || est.Error == "" || len(est.Guide) == 0 {
		t.Fatalf("empty status = %+v", est)
	}
	if !strings.Contains(est.Account, "0 configured, 0 online, 0 synced") {
		t.Fatalf("empty account = %q", est.Account)
	}
}

type countingLister struct {
	mu       sync.Mutex
	machines []hubMachine
	calls    int
}

func (l *countingLister) Machines(context.Context) ([]hubMachine, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	return l.machines, nil
}

type panicNodes struct{}

func (panicNodes) Call(context.Context, string, string, any, any) error {
	panic("status must not call nodes")
}

func TestConnectorToolsReadCachedStateWithoutWrites(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 3, TTFTN: 1, TTFTMs: 500}),
			row("2026-12-26", RuntimeCodex, "model-a", "high", Counters{Steps: 2}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	lister := &countingLister{machines: []hubMachine{{ID: "m-1", Name: "Box", Online: true}}}
	a.lister = lister
	a.nodes = panicNodes{}
	before, err := json.Marshal(a.state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	for _, tc := range []struct{ tool, args string }{
		{toolSummary, `{"window":"today"}`},
		{toolModels, `{"window":"7d","sort_by":"ttft"}`},
		{toolNodes, `{}`},
	} {
		if text := callToolOK(t, a, tc.tool, tc.args); text == "" {
			t.Fatalf("%s returned empty text", tc.tool)
		}
	}
	st := a.connectorStatus(context.Background())
	if st.State != wire.ConnectorStateOk {
		t.Fatalf("status = %+v", st)
	}
	after, err := json.Marshal(a.state)
	if err != nil {
		t.Fatalf("marshal state after reads: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("read-only connector tools mutated hub state")
	}
	if lister.calls != 0 {
		t.Fatalf("fresh known-machine cache should be reused, calls = %d", lister.calls)
	}
}

func TestDeclarativeUITrilangTrendUIVersionAndBudget(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "model-alpha", "high", Counters{
				Steps: 12, ReasonN: 12, Active: 6, Reason: 3600,
				EstimateN: 12, EstimateTokens: 1200, EstimateMs: 24000,
				TTFTN: 4, TTFTMs: 4800, ToolN: 12, ToolSteps: 6, Tools: 15, Multi: 3, Peak: 4,
			}),
			row("2026-12-26", RuntimeCodex, "model-alpha", "high", Counters{
				Steps: 10, EstimateN: 10, EstimateTokens: 1000, EstimateMs: 25000, TTFTN: 4, TTFTMs: 5200,
			}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)

	jaSpacing := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9]|[A-Za-z0-9][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
	trendExpect := map[string]string{
		"en-US":   "Vs yesterday: steps +20.0%",
		"zh-Hans": "对比昨日：步数 +20.0%",
		"ja-JP":   "昨日比：ステップ+20.0%",
	}
	for _, locale := range []string{"en-US", "zh-Hans", "ja-JP"} {
		for _, version := range []int{0, 1, 2, 3} {
			req := extUIRequest(locale, version)
			summary, err := a.renderSummary(context.Background(), req)
			if err != nil {
				t.Fatalf("renderSummary(%s,v%d): %v", locale, version, err)
			}
			if err := wire.CheckView(summary); err != nil {
				t.Fatalf("renderSummary(%s,v%d) CheckView: %v", locale, version, err)
			}
			countComponents := 0
			joined := ""
			for _, sec := range summary.Sections {
				countComponents += len(sec.Items)
				for _, item := range sec.Items {
					joined += item.Text + "\n"
				}
			}
			if countComponents > wire.ItemsMost {
				t.Fatalf("renderSummary(%s,v%d) components = %d > %d", locale, version, countComponents, wire.ItemsMost)
			}
			if !strings.Contains(joined, trendExpect[locale]) {
				t.Fatalf("renderSummary(%s) missing trend %q in:\n%s", locale, trendExpect[locale], joined)
			}
			if locale == "ja-JP" {
				if m := jaSpacing.FindString(joined); m != "" {
					t.Fatalf("ja summary violates spacing rule: %q", m)
				}
			}
			card, err := a.renderCard(context.Background(), req)
			if err != nil {
				t.Fatalf("renderCard(%s,v%d): %v", locale, version, err)
			}
			if err := wire.CheckView(card); err != nil {
				t.Fatalf("renderCard(%s,v%d) CheckView: %v", locale, version, err)
			}
			cardText := ""
			for _, sec := range card.Sections {
				for _, item := range sec.Items {
					cardText += item.Text + "\n"
				}
			}
			if !strings.Contains(cardText, trendExpect[locale]) {
				t.Fatalf("renderCard(%s) missing trend: %s", locale, cardText)
			}
			if locale == "ja-JP" {
				if m := jaSpacing.FindString(cardText); m != "" {
					t.Fatalf("ja card violates spacing rule: %q", m)
				}
			}
		}
	}

	// Japanese locale strings must not place spaces between Japanese and Latin/digits.
	for lang, strs := range uiLocaleStrings {
		if lang != "ja" {
			continue
		}
		all := strings.Join([]string{
			strs.title, strs.cardTitle, strs.noMachines, strs.waitingForSync, strs.todayHeader,
			strs.noStepsToday, strs.stepsUnit, strs.reasonLabel, strs.visibleLabel, strs.activeMeanLabel,
			strs.estTPSLabel, strs.ttftLabel, strs.multiToolLabel, strs.perToolStepLabel, strs.callsLabel,
			strs.footnote, strs.trendLine, strs.trendNoBaseline, strs.cardEmpty, strs.cardSummary,
			strs.cardTopModel, strs.cardMachines,
		}, "\n")
		// Replace format verbs and placeholders so only literal text is checked.
		literal := strings.NewReplacer("%s", "X", "%d", "1", "{steps}", "+1.0%", "{ttft}", "-1.0%", "{tps}", "+1.0%").Replace(all)
		if m := jaSpacing.FindString(literal); m != "" {
			t.Fatalf("ja locale string violates spacing rule: %q", m)
		}
	}

	// No baseline: summary shows the truthful note, never a fabricated 0%; the card hides the trend.
	noBaseRecords := map[string]machineRecord{
		"m-1": recSnap(now, "Box", row("2026-12-27", RuntimeCodex, "model-alpha", "high", Counters{
			Steps: 5, EstimateN: 5, EstimateTokens: 500, EstimateMs: 10000, TTFTN: 2, TTFTMs: 1000,
		})),
	}
	nb := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, noBaseRecords)
	for _, tc := range []struct{ locale, wantNote string }{
		{"en-US", "no earlier baseline recorded yet"},
		{"zh-Hans", "暂无更早基线数据"},
		{"ja-JP", "比較できる過去データがまだありません"},
	} {
		v, err := nb.renderSummary(context.Background(), extUIRequest(tc.locale, 1))
		if err != nil {
			t.Fatalf("no-baseline renderSummary(%s): %v", tc.locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("no-baseline CheckView(%s): %v", tc.locale, err)
		}
		text := viewText(v)
		if !strings.Contains(text, tc.wantNote) {
			t.Fatalf("no-baseline summary(%s) = %s", tc.locale, text)
		}
		if strings.Contains(text, "0.0%") || strings.Contains(text, "+0%") {
			t.Fatalf("no-baseline summary fabricated zero comparison: %s", text)
		}
		card, err := nb.renderCard(context.Background(), extUIRequest(tc.locale, 1))
		if err != nil {
			t.Fatalf("no-baseline renderCard(%s): %v", tc.locale, err)
		}
		if err := wire.CheckView(card); err != nil {
			t.Fatalf("no-baseline card CheckView(%s): %v", tc.locale, err)
		}
		if strings.Contains(viewText(card), "Vs yesterday") || strings.Contains(viewText(card), "对比昨日") || strings.Contains(viewText(card), "昨日比") {
			t.Fatalf("card should hide trend when baseline is missing: %s", viewText(card))
		}
	}

	// Baseline exists but yesterday has no TTFT/TPS samples: those fields show "—", not 0%.
	partialBase := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "model-alpha", "high", Counters{Steps: 5, TTFTN: 2, TTFTMs: 1000, EstimateN: 5, EstimateTokens: 500, EstimateMs: 10000}),
			row("2026-12-26", RuntimeCodex, "model-alpha", "high", Counters{Steps: 4}),
		),
	}
	pb := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, partialBase)
	pv, err := pb.renderSummary(context.Background(), extUIRequest("en-US", 1))
	if err != nil {
		t.Fatalf("partial baseline summary: %v", err)
	}
	pt := viewText(pv)
	if !strings.Contains(pt, "Vs yesterday: steps +25.0% · TTFT — · est. TPS —") {
		t.Fatalf("partial baseline trend = %s", pt)
	}
	if strings.Contains(pt, "0.0%") {
		t.Fatalf("partial baseline fabricated 0%%: %s", pt)
	}

	// Component budget stays under 300 even with many variants.
	var manyRows []AggRow
	for i := 0; i < 80; i++ {
		manyRows = append(manyRows, row("2026-12-27", RuntimeCodex, "model-"+string(rune('a'+i%26))+string(rune('0'+i/26)), "high", Counters{Steps: int64(i + 1)}))
	}
	many := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, map[string]machineRecord{
		"m-1": recSnap(now, "Box", manyRows...),
	})
	mv, err := many.renderSummary(context.Background(), extUIRequest("en-US", 1))
	if err != nil {
		t.Fatalf("many variants summary: %v", err)
	}
	if err := wire.CheckView(mv); err != nil {
		t.Fatalf("many variants CheckView: %v", err)
	}
	total := 0
	for _, sec := range mv.Sections {
		total += len(sec.Items)
	}
	if total > wire.ItemsMost {
		t.Fatalf("many variants components = %d > %d", total, wire.ItemsMost)
	}
}

func extUIRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: summaryUI, Locale: locale, UIVersion: version}}
}

func viewText(v *wire.View) string {
	var b strings.Builder
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			b.WriteString(item.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func TestManifestL10nAndWebBundleIntegrity(t *testing.T) {
	var m struct {
		ID          string `json:"id"`
		Version     string `json:"version"`
		Description string `json:"description"`
		Contributes struct {
			Connectors []struct {
				ID           string   `json:"id"`
				Name         string   `json:"name"`
				Capabilities []string `json:"capabilities"`
				AgentTools   []string `json:"agent_tools"`
			} `json:"connectors"`
			Skills []struct {
				ID  string `json:"id"`
				Dir string `json:"dir"`
			} `json:"skills"`
			UI []struct {
				ID        string `json:"id"`
				Title     string `json:"title"`
				WebBundle *struct {
					Tier  string `json:"tier"`
					Files []struct {
						Path   string `json:"path"`
						SHA256 string `json:"sha256"`
						Bytes  int    `json:"bytes"`
					} `json:"files"`
				} `json:"web_bundle"`
			} `json:"ui"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.ID != "model-vitals" || m.Version != "0.2.0" {
		t.Fatalf("manifest id/version = %q %q", m.ID, m.Version)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %d, want 1", len(m.Contributes.Connectors))
	}
	c := m.Contributes.Connectors[0]
	if c.ID != connectorID || !regexp.MustCompile(`^[a-z][a-z0-9]*$`).MatchString(c.ID) {
		t.Fatalf("connector id = %q, want %q", c.ID, connectorID)
	}
	if c.Name == "" {
		t.Fatalf("connector name empty")
	}
	if strings.Join(c.Capabilities, ",") != "status,tools" {
		t.Fatalf("capabilities = %v", c.Capabilities)
	}
	if len(c.AgentTools) != 1 || c.AgentTools[0] != "model_vitals_*" {
		t.Fatalf("agent_tools = %v", c.AgentTools)
	}
	if len(m.Contributes.Skills) != 1 || m.Contributes.Skills[0].ID != "model-vitals" || m.Contributes.Skills[0].Dir != "skills/model-vitals" {
		t.Fatalf("skills = %+v", m.Contributes.Skills)
	}
	skillRaw, err := os.ReadFile(filepath.Join("skills", "model-vitals", "SKILL.md"))
	if err != nil {
		t.Fatalf("read skill: %v", err)
	}
	skillText := string(skillRaw)
	for _, want := range []string{"name: model-vitals", toolSummary, toolModels, toolNodes, "estimated step TPS", "visible_thinking_proxy", "parallel_overlap_rate"} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("SKILL.md missing %q", want)
		}
	}
	// Tool names follow <connector id>_ and match the declared agent_tools glob.
	if len(connectorToolList) != 3 {
		t.Fatalf("tool count = %d, want 3", len(connectorToolList))
	}
	for _, tool := range connectorToolList {
		if !strings.HasPrefix(tool.Name, connectorID+"_") {
			t.Fatalf("tool %q lacks prefix %q", tool.Name, connectorID+"_")
		}
		matched, err := filepath.Match(c.AgentTools[0], tool.Name)
		if err != nil || !matched {
			t.Fatalf("agent_tools glob %q does not match %q", c.AgentTools[0], tool.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("tool %s schema invalid: %v", tool.Name, err)
		}
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Fatalf("tool %s schema must be a strict object: %v", tool.Name, schema)
		}
	}

	// Trilingual l10n files carry the same keys and manifest ui ids.
	uiIDs := map[string]bool{}
	for _, u := range m.Contributes.UI {
		uiIDs[u.ID] = true
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		raw, err := os.ReadFile(filepath.Join("l10n", lang+".json"))
		if err != nil {
			t.Fatalf("read l10n/%s.json: %v", lang, err)
		}
		var doc struct {
			Name          string            `json:"name"`
			Description   string            `json:"description"`
			Tags          []string          `json:"tags"`
			Configuration map[string]any    `json:"configuration"`
			UI            map[string]string `json:"ui"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse l10n/%s.json: %v", lang, err)
		}
		if doc.Name == "" || doc.Description == "" || len(doc.Tags) == 0 {
			t.Fatalf("l10n/%s.json missing base fields", lang)
		}
		for key := range doc.Configuration {
			if key != "machines" && key != "timezone" {
				t.Fatalf("l10n/%s.json unexpected config key %q", lang, key)
			}
		}
		for id := range uiIDs {
			if doc.UI[id] == "" {
				t.Fatalf("l10n/%s.json missing ui.%s", lang, id)
			}
		}
		if lang == "en" && doc.Description != m.Description {
			t.Fatalf("l10n/en.json description differs from manifest description")
		}
		if lang == "ja" {
			spacing := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}][ \t]+[A-Za-z0-9]|[A-Za-z0-9][ \t]+[\p{Hiragana}\p{Katakana}\p{Han}]`)
			var stringsToCheck []string
			stringsToCheck = append(stringsToCheck, doc.Name, doc.Description)
			for _, v := range doc.UI {
				stringsToCheck = append(stringsToCheck, v)
			}
			for _, raw := range doc.Configuration {
				if m, ok := raw.(map[string]any); ok {
					for _, k := range []string{"title", "description"} {
						if s, ok := m[k].(string); ok {
							stringsToCheck = append(stringsToCheck, s)
						}
					}
				}
			}
			for _, s := range stringsToCheck {
				if hit := spacing.FindString(s); hit != "" {
					t.Fatalf("l10n/ja.json violates Japanese spacing rule %q in %q", hit, s)
				}
			}
		}
	}

	// Web bundle files stay byte-identical to the manifest hashes.
	foundBundle := false
	for _, u := range m.Contributes.UI {
		if u.ID != "overview" || u.WebBundle == nil {
			continue
		}
		foundBundle = true
		if u.WebBundle.Tier != "privileged" {
			t.Fatalf("overview web_bundle tier = %q", u.WebBundle.Tier)
		}
		for _, f := range u.WebBundle.Files {
			raw, err := os.ReadFile(filepath.Join("web", "privileged", "overview", f.Path))
			if err != nil {
				t.Fatalf("read web bundle file %s: %v", f.Path, err)
			}
			sum := sha256.Sum256(raw)
			if hex.EncodeToString(sum[:]) != f.SHA256 || len(raw) != f.Bytes {
				t.Fatalf("web bundle %s changed: bytes=%d sha=%s, manifest bytes=%d sha=%s", f.Path, len(raw), hex.EncodeToString(sum[:]), f.Bytes, f.SHA256)
			}
		}
	}
	if !foundBundle {
		t.Fatalf("overview web_bundle missing from manifest")
	}
}

func TestSafeLabelAndRuntimeRejectPathsAndSecrets(t *testing.T) {
	rejected := []string{
		"C:/Users/user/AppData/Roaming/x.jsonl",
		"home/user/secret",
		"foo/home/alice/secret",
		"model:sk-ant-12345",
		"foo.sk-secret",
		"sk-secret12345",
		"users/alice",
		"foo//bar",
		"a/b/c",
		"foo..bar",
		"user@example.com",
	}
	for _, v := range rejected {
		if got := SafeLabel(v, false); got != UnknownLabel {
			t.Errorf("SafeLabel(%q) = %q, want %q", v, got, UnknownLabel)
		}
	}
	allowed := []string{
		"openai/gpt-5",
		"anthropic/claude-sonnet-4",
		"claude@20261220",
		"gpt-5.1-codex",
	}
	for _, v := range allowed {
		if got := SafeLabel(v, false); got != v {
			t.Errorf("SafeLabel(%q) = %q, want unchanged", v, got)
		}
	}
	if got := SafeRuntime("/home/user/secret"); got != UnknownLabel {
		t.Fatalf("SafeRuntime path = %q", got)
	}
	if got := SafeRuntime(strings.Repeat("r", 3000)); got != UnknownLabel {
		t.Fatalf("SafeRuntime long = %q", got)
	}
	if got := SafeRuntime(RuntimeCodex); got != RuntimeCodex {
		t.Fatalf("SafeRuntime Codex = %q", got)
	}
}

func TestWeightedQuantileEdgeCases(t *testing.T) {
	if got, ok := weightedQuantile([]weightedSample{{2, 1}, {math.NaN(), 1}, {1, 1}}, 0.5); !ok || got != 1 {
		t.Fatalf("NaN sample ordering: got %v ok=%v, want 1", got, ok)
	}
	if got, ok := weightedQuantile([]weightedSample{{1, math.MaxInt64}, {2, 1}}, 1); !ok || got != 2 {
		t.Fatalf("q=1 max weight: got %v ok=%v, want 2", got, ok)
	}
	if got, ok := weightedQuantile([]weightedSample{{1, math.MaxInt64}, {2, 1}}, 0.5); !ok || got != 1 {
		t.Fatalf("median max weight: got %v ok=%v, want 1", got, ok)
	}
	if _, ok := weightedQuantile(nil, 0.5); ok {
		t.Fatalf("empty samples should be unavailable")
	}
	if _, ok := weightedQuantile([]weightedSample{{1, 0}, {2, -1}, {math.Inf(1), 1}}, 0.5); ok {
		t.Fatalf("invalid samples should be unavailable")
	}
	if _, ok := weightedQuantile([]weightedSample{{1, 1}}, 0); ok {
		t.Fatalf("q=0 should be refused")
	}
	if _, ok := weightedQuantile([]weightedSample{{1, 1}}, 1.1); ok {
		t.Fatalf("q>1 should be refused")
	}
}

func TestMachineFilterPrefersExactID(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "alpha", Name: "Beta", Online: true},
		{ID: "beta", Name: "Gamma", Online: true},
	}
	records := map[string]machineRecord{
		"alpha": recSnap(now, "Beta", row("2026-12-27", RuntimeCodex, "m", "high", Counters{Steps: 1})),
		"beta":  recSnap(now, "Gamma", row("2026-12-27", RuntimeCodex, "m", "high", Counters{Steps: 2})),
	}
	a := newInsightApp(now, "UTC", []string{"alpha", "beta"}, known, records)
	cases := []struct {
		filter    string
		steps     float64
		machineID string
		name      string
	}{
		{"beta", 2, "beta", "Gamma"},
		{"Beta", 1, "alpha", "Beta"},
		{"Gamma", 2, "beta", "Gamma"},
		{"ALPHA", 1, "alpha", "Beta"},
		{"gamma", 2, "beta", "Gamma"},
	}
	for _, tc := range cases {
		raw, _ := json.Marshal(map[string]any{"window": "today", "machine": tc.filter})
		out := decodeJSONMap(t, callToolOK(t, a, toolSummary, string(raw)))
		cur := subMap(t, out, "current")
		f := subMap(t, out, "filters")
		if numOf(t, cur, "steps") != tc.steps || f["machine_id"] != tc.machineID || f["machine"] != tc.name {
			t.Fatalf("filter %q: steps=%v filters=%v", tc.filter, cur["steps"], f)
		}
	}
}

func TestMergedCounterOverflowSaturatesConsistently(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	known := []hubMachine{
		{ID: "m-1", Name: "Box One", Online: true},
		{ID: "m-2", Name: "Box Two", Online: true},
	}
	makeRec := func(name string) machineRecord {
		rec := recSnap(now, name, row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: MaxCounterVal}))
		rec.Snapshot.Errors = math.MaxInt64
		rec.Snapshot.Sources = []SourceInfo{{Runtime: RuntimeCodex, Files: math.MaxInt64}}
		return rec
	}
	a := newInsightApp(now, "UTC", []string{"m-1", "m-2"}, known, map[string]machineRecord{
		"m-1": makeRec("Box One"),
		"m-2": makeRec("Box Two"),
	})
	cur := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	if numOf(t, cur, "steps") != float64(MaxCounterVal) || numOf(t, cur, "models") != 1 || numOf(t, cur, "machines") != 2 {
		t.Fatalf("saturated summary: %v", cur)
	}
	models := decodeJSONMap(t, callToolOK(t, a, toolModels, `{"window":"today"}`))
	rows := models["models"].([]any)
	if len(rows) != 1 || numOf(t, rows[0].(map[string]any), "steps") != float64(MaxCounterVal) {
		t.Fatalf("saturated models: %v", models)
	}
	nodes := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	for _, c := range nodes["computers"].([]any) {
		if numOf(t, c.(map[string]any), "errors") != float64(MaxCounterVal) {
			t.Fatalf("node errors not clamped: %v", c)
		}
	}
	st := a.connectorStatus(context.Background())
	if strings.Contains(st.Account, "-") {
		t.Fatalf("status account contains negative number: %q", st.Account)
	}
	if !strings.Contains(st.Account, strconv.FormatInt(MaxCounterVal, 10)+" steps today") {
		t.Fatalf("status account: %q", st.Account)
	}
	for _, sh := range st.SyncHealth {
		if sh.State != wire.SyncStatePartialFailure || sh.Failures != 1_000_000 || sh.Code != wire.SyncReadCodeFailed {
			t.Fatalf("sync health failures not clamped: %+v", sh)
		}
	}
	snap := a.mergedSnapshot(context.Background())
	if snap.Errors != MaxCounterVal {
		t.Fatalf("snapshot errors = %d, want %d", snap.Errors, MaxCounterVal)
	}
	if len(snap.Sources) == 0 || snap.Sources[0].Files != MaxCounterVal {
		t.Fatalf("snapshot source files not saturated: %+v", snap.Sources)
	}
}

func TestConnectorBoundsForNodesStatusAndOutput(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	const machines = 70
	selected := make([]string, 0, machines)
	known := make([]hubMachine, 0, machines)
	records := map[string]machineRecord{}
	for i := 0; i < machines; i++ {
		id := "m-" + strconv.FormatInt(int64(i), 10)
		name := "Box " + strconv.FormatInt(int64(100+i), 10)
		selected = append(selected, id)
		known = append(known, hubMachine{ID: id, Name: name, Online: true})
		rec := recSnap(now, name, row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1}))
		rec.Snapshot.Errors = 1
		records[id] = rec
	}
	a := newInsightApp(now, "UTC", selected, known, records)
	nodes := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	if numOf(t, nodes, "configured") != machines || numOf(t, nodes, "listed") != maxNodeEntries || numOf(t, nodes, "omitted") != machines-maxNodeEntries {
		t.Fatalf("nodes bounds metadata: configured=%v listed=%v omitted=%v", nodes["configured"], nodes["listed"], nodes["omitted"])
	}
	if got := len(nodes["computers"].([]any)); got != maxNodeEntries {
		t.Fatalf("listed computers = %d, want %d", got, maxNodeEntries)
	}
	st := a.connectorStatus(context.Background())
	if len(st.SyncHealth) != maxStatusHealthItems {
		t.Fatalf("sync health len = %d, want %d", len(st.SyncHealth), maxStatusHealthItems)
	}
	if !strings.HasPrefix(st.Account, "70 configured, 70 online, 70 synced") {
		t.Fatalf("status account: %q", st.Account)
	}

	// A partial snapshot with zero parse errors must not claim code=failed or failures=1.
	partialRec := recSnap(now, "Partial Box", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1}))
	partialRec.Snapshot.Partial = true
	pa := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Partial Box", Online: true}}, map[string]machineRecord{"m-1": partialRec})
	pst := pa.connectorStatus(context.Background())
	if len(pst.SyncHealth) != 1 {
		t.Fatalf("partial status health: %+v", pst)
	}
	sh := pst.SyncHealth[0]
	if sh.State != wire.SyncStatePartialFailure || sh.Code != "" || sh.Failures != 0 {
		t.Fatalf("partial-zero-errors sync health = %+v", sh)
	}
	pnodes := decodeJSONMap(t, callToolOK(t, pa, toolNodes, `{}`))
	summary, _ := pnodes["computers"].([]any)[0].(map[string]any)["error_summary"].(string)
	if !strings.Contains(summary, "partial") || strings.Contains(summary, "parse error") {
		t.Fatalf("partial-zero-errors summary = %q", summary)
	}

	// encodeToolOutput falls back to compact JSON when pretty output exceeds the limit and
	// refuses payloads that cannot fit even compact.
	items := make([]map[string]int, 1200)
	for i := range items {
		items[i] = map[string]int{"a": i, "b": i + 1, "c": i + 2, "d": i + 3}
	}
	text, err := encodeToolOutput(map[string]any{"items": items})
	if err != nil {
		t.Fatalf("encodeToolOutput compact fallback: %v", err)
	}
	if len(text) > maxToolTextBytes || strings.Contains(text, "\n") || !json.Valid([]byte(text)) {
		t.Fatalf("compact fallback invalid: len=%d hasNewline=%v", len(text), strings.Contains(text, "\n"))
	}
	_, err = encodeToolOutput(map[string]any{"big": strings.Repeat("x", maxToolTextBytes+1000)})
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "unavailable" {
		t.Fatalf("oversized output error = %v", err)
	}
}

func TestSummaryIgnoresZeroCounterRows(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{}),
			row("2026-12-26", RuntimeCodex, "model-a", "high", Counters{Steps: 2}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	v, err := a.renderSummary(context.Background(), extUIRequest("en-US", 1))
	if err != nil {
		t.Fatalf("renderSummary: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("renderSummary CheckView: %v", err)
	}
	text := viewText(v)
	if !strings.Contains(text, "No model calls recorded today.") || strings.Contains(text, "0 steps") {
		t.Fatalf("zero-counter row leaked into summary: %s", text)
	}
	card, err := a.renderCard(context.Background(), extUIRequest("en-US", 1))
	if err != nil {
		t.Fatalf("renderCard: %v", err)
	}
	if !strings.Contains(viewText(card), "No model calls recorded today.") {
		t.Fatalf("card text: %s", viewText(card))
	}
}

func TestUnknownConnectionStateIsNotReportedOnline(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box", row("2026-12-27", RuntimeCodex, "model-a", "high", Counters{Steps: 1})),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, nil, records)
	nodes := decodeJSONMap(t, callToolOK(t, a, toolNodes, `{}`))
	entry := nodes["computers"].([]any)[0].(map[string]any)
	if entry["status"] != "offline" || entry["online"] != false || entry["synced"] != true {
		t.Fatalf("unknown connection state entry: %v", entry)
	}
	if s, _ := entry["error_summary"].(string); !strings.Contains(s, "Connection state is unknown") {
		t.Fatalf("unknown connection state summary: %q", s)
	}
	st := a.connectorStatus(context.Background())
	if !strings.Contains(st.Account, "1 configured, 0 online, 1 synced") {
		t.Fatalf("unknown connection state status account: %q", st.Account)
	}
	if len(st.SyncHealth) != 1 || st.SyncHealth[0].State != wire.SyncStateDegraded {
		t.Fatalf("unknown connection state sync health: %+v", st.SyncHealth)
	}
}

func TestInconsistentCountersAreIgnoredInSnapshotAndTools(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	records := map[string]machineRecord{
		"m-1": recSnap(now, "Box",
			row("2026-12-27", RuntimeCodex, "model-ok", "high", Counters{Steps: 3, ReasonN: 1, Active: 2}),
			row("2026-12-27", RuntimeCodex, "model-ok", "high", Counters{Steps: 1, EstimateN: 1, EstimateMs: 0}),
			row("2026-12-27", RuntimeCodex, "model-ok", "high", Counters{Steps: 2}),
			row("2026-12-26", RuntimeCodex, "model-ok", "high", Counters{Steps: 4}),
		),
	}
	a := newInsightApp(now, "UTC", []string{"m-1"}, []hubMachine{{ID: "m-1", Name: "Box", Online: true}}, records)
	snap := a.mergedSnapshot(context.Background())
	if len(snap.Rows) != 2 {
		t.Fatalf("snapshot rows = %+v, want only the 2 consistent rows", snap.Rows)
	}
	for _, r := range snap.Rows {
		if !countersConsistent(r.Counters) {
			t.Fatalf("snapshot kept inconsistent counters: %+v", r)
		}
	}
	cur := subMap(t, decodeJSONMap(t, callToolOK(t, a, toolSummary, `{"window":"today"}`)), "current")
	if numOf(t, cur, "steps") != 2 {
		t.Fatalf("tool summary steps = %v, want 2", cur["steps"])
	}
	if numOf(t, subMap(t, cur, "reasoning_explicit"), "sampled_steps") != 0 {
		t.Fatalf("tool summary kept inconsistent reasoning: %v", cur)
	}
	models := decodeJSONMap(t, callToolOK(t, a, toolModels, `{"window":"today"}`))
	rows := models["models"].([]any)
	if len(rows) != 1 || numOf(t, rows[0].(map[string]any), "steps") != 2 {
		t.Fatalf("models tool = %v, want one model with 2 steps", models)
	}
	v, err := a.renderSummary(context.Background(), extUIRequest("en-US", 1))
	if err != nil {
		t.Fatalf("renderSummary: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("renderSummary CheckView: %v", err)
	}
	text := viewText(v)
	if !strings.Contains(text, "2 steps") || strings.Contains(text, "3 steps") || strings.Contains(text, "5 steps") || strings.Contains(text, "7 steps") {
		t.Fatalf("summary did not ignore inconsistent rows: %s", text)
	}
	if !strings.Contains(text, "Vs yesterday: steps -50.0%") {
		t.Fatalf("summary trend did not use consistent rows: %s", text)
	}
}
