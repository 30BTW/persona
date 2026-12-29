package main

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	windowToday = "today"
	window7d    = "7d"
	window30d   = "30d"

	runtimeFilterCodex  = "codex"
	runtimeFilterClaude = "claude"
	runtimeFilterAgy    = "agy"

	sortBySteps         = "steps"
	sortByTTFT          = "ttft"
	sortByTPS           = "tps"
	sortByReasoning     = "reasoning"
	sortByParallelTools = "parallel_tools"
)

func runtimeFilterLabel(code string) (string, bool) {
	switch code {
	case runtimeFilterCodex:
		return RuntimeCodex, true
	case runtimeFilterClaude:
		return RuntimeClaudeCode, true
	case runtimeFilterAgy:
		return RuntimeAntigravity, true
	default:
		return "", false
	}
}

func windowDays(window string) (int, bool) {
	switch window {
	case windowToday:
		return 1, true
	case window7d:
		return 7, true
	case window30d:
		return 30, true
	default:
		return 0, false
	}
}

// shiftYMD moves a civil date by delta days using UTC calendar arithmetic so window
// boundaries never depend on daylight-saving transitions or the host timezone.
func shiftYMD(ymd string, delta int) (string, bool) {
	if !isValidYMD(ymd) {
		return "", false
	}
	t, err := time.Parse("2006-01-02", ymd)
	if err != nil {
		return "", false
	}
	return t.AddDate(0, 0, delta).Format("2006-01-02"), true
}

type windowBounds struct {
	Window       string
	Days         int
	Today        string
	Cutoff       string
	CurrentFrom  string
	CurrentTo    string
	PreviousFrom string
	PreviousTo   string
}

func resolveWindowBounds(today, window string) (windowBounds, bool) {
	days, ok := windowDays(window)
	if !ok || !isValidYMD(today) {
		return windowBounds{}, false
	}
	cutoff, ok := shiftYMD(today, -(RetentionDays - 1))
	if !ok {
		return windowBounds{}, false
	}
	curFrom, ok := shiftYMD(today, -(days - 1))
	if !ok {
		return windowBounds{}, false
	}
	prevTo, ok := shiftYMD(today, -days)
	if !ok {
		return windowBounds{}, false
	}
	prevFrom, ok := shiftYMD(today, -(2*days - 1))
	if !ok {
		return windowBounds{}, false
	}
	return windowBounds{
		Window:       window,
		Days:         days,
		Today:        today,
		Cutoff:       cutoff,
		CurrentFrom:  curFrom,
		CurrentTo:    today,
		PreviousFrom: prevFrom,
		PreviousTo:   prevTo,
	}, true
}

// countersConsistent reports whether a row's counters satisfy the parser invariants so
// derived rates stay within [0, 1]. Malformed rows from a corrupted state file are ignored
// instead of producing impossible ratios.
func countersConsistent(c Counters) bool {
	if !c.Valid() {
		return false
	}
	if c.OutN > c.Steps || c.ReasonN > c.Steps || c.Active > c.ReasonN || c.Long4 > c.Active || c.Long8 > c.Long4 {
		return false
	}
	if c.VisibleN > c.Steps || c.Visible > c.VisibleN {
		return false
	}
	if c.ToolN > c.Steps || c.ToolSteps > c.ToolN || c.Multi > c.ToolSteps || c.TimedMulti > c.Multi || c.Overlap > c.TimedMulti {
		return false
	}
	if c.Peak > c.Tools || c.EstimateN > c.Steps {
		return false
	}
	if c.EstimateN > 0 && c.EstimateMs <= 0 {
		return false
	}
	if c.EstimateN == 0 && (c.EstimateMs != 0 || c.EstimateTokens != 0) {
		return false
	}
	if c.TTFTN > 0 && c.TTFTMs <= 0 {
		return false
	}
	if c.TTFTN == 0 && c.TTFTMs != 0 {
		return false
	}
	return true
}

// normalizeMachineRows mirrors the Hub merge rules for one computer's snapshot rows:
// valid civil dates inside retention, consistent counters, sanitized labels, placeholder
// guard, and deterministic ordering.
func normalizeMachineRows(rows []AggRow, cutoff, today string) []AggRow {
	grouped := map[aggKey]*Counters{}
	for _, row := range rows {
		if !isValidYMD(row.Date) || row.Date < cutoff || row.Date > today || !countersConsistent(row.Counters) {
			continue
		}
		k := aggKey{
			Date:    row.Date,
			Runtime: SafeRuntime(row.Runtime),
			Model:   SafeLabel(row.Model, false),
			Effort:  SafeLabel(row.Effort, true),
		}
		acc := grouped[k]
		if acc == nil {
			acc = &Counters{}
			grouped[k] = acc
		}
		acc.Add(row.Counters)
	}
	out := make([]AggRow, 0, len(grouped))
	for k, c := range grouped {
		row := AggRow{
			Date:     k.Date,
			Runtime:  k.Runtime,
			Model:    k.Model,
			Effort:   k.Effort,
			Counters: *c,
		}
		out = append(out, row)
	}
	sortAggRows(out)
	return out
}

type machineState struct {
	ID               string
	Name             string
	HasKnown         bool
	KnownOnline      bool
	Online           bool
	HasRecord        bool
	SyncedAt         time.Time
	LastAttemptAt    time.Time
	FailureSince     time.Time
	SyncFailures     int64
	SyncErrorCode    wire.SyncReadCode
	SyncErrorSummary string
	Errors           int64
	Partial          bool
	Rows             []AggRow // normalized rows inside retention, labels sanitized, placeholder guard applied
}

func (m machineState) status() string {
	switch {
	case m.HasRecord && m.Online:
		return "online"
	case m.HasRecord && !m.Online:
		return "offline"
	case !m.HasRecord && m.HasKnown && !m.KnownOnline:
		return "offline"
	default:
		return "pending"
	}
}

type modelDataset struct {
	Now        time.Time
	Loc        *time.Location
	Today      string
	Zone       string
	Cutoff     string
	Selected   []string
	Machines   []machineState
	LastSyncAt time.Time
	Configured int
}

// buildModelDataset copies the selected computer records under the app lock and derives
// per-computer state without network access. known is the caller's cached machine list.
func (a *app) buildModelDataset(known []hubMachine) modelDataset {
	a.mu.Lock()
	selected := slices.Clone(a.cfg.Machines)
	tz := a.cfg.Timezone
	now := a.now()
	records := map[string]machineRecord{}
	if a.state != nil {
		records = make(map[string]machineRecord, len(a.state.Machines))
		for id, rec := range a.state.Machines {
			cp := rec
			cp.Snapshot.Rows = slices.Clone(rec.Snapshot.Rows)
			records[id] = cp
		}
	}
	syncStatuses := map[string]machineSyncStatus{}
	if len(a.syncStatus) > 0 {
		syncStatuses = make(map[string]machineSyncStatus, len(a.syncStatus))
		for id, st := range a.syncStatus {
			syncStatuses[id] = st
		}
	}
	lastSync := a.lastSyncAt
	a.mu.Unlock()

	loc, zone := resolveLocationAt(tz, now)
	today := now.In(loc).Format("2006-01-02")
	cutoff := today
	if shifted, ok := shiftYMD(today, -(RetentionDays - 1)); ok {
		cutoff = shifted
	}
	knownMap := make(map[string]hubMachine, len(known))
	for _, km := range known {
		knownMap[km.ID] = km
	}
	ds := modelDataset{
		Now:        now,
		Loc:        loc,
		Today:      today,
		Zone:       zone,
		Cutoff:     cutoff,
		Selected:   selected,
		LastSyncAt: lastSync,
		Configured: len(selected),
	}
	for _, id := range selected {
		km, hasKnown := knownMap[id]
		rec, hasRec := records[id]
		ms := machineState{
			ID:          id,
			HasKnown:    hasKnown,
			KnownOnline: hasKnown && km.Online,
			HasRecord:   hasRec,
		}
		name := ""
		if hasKnown {
			name = strings.TrimSpace(km.Name)
		}
		if name == "" && hasRec {
			name = strings.TrimSpace(rec.Name)
		}
		if name == "" {
			name = id
		}
		ms.Name = name
		if hasRec {
			ms.SyncedAt = rec.SyncedAt
			ms.Errors = min(max(rec.Snapshot.Errors, int64(0)), MaxCounterVal)
			ms.Partial = rec.Snapshot.Partial
			ms.Rows = normalizeMachineRows(rec.Snapshot.Rows, cutoff, today)
		}
		if st, hasSync := syncStatuses[id]; hasSync {
			ms.LastAttemptAt = st.LastAttemptAt
			ms.FailureSince = st.FailureSince
			ms.SyncFailures = min(max(st.ConsecutiveFailures, int64(0)), MaxCounterVal)
			ms.SyncErrorCode = st.LastErrorCode
			ms.SyncErrorSummary = st.LastErrorSummary
		}
		ms.Online = hasKnown && km.Online
		ds.Machines = append(ds.Machines, ms)
	}
	return ds
}

func mergeDatasetRows(machines []machineState, ids map[string]bool, runtimeLabel string) []AggRow {
	grouped := map[aggKey]*Counters{}
	for _, ms := range machines {
		if ids != nil && !ids[ms.ID] {
			continue
		}
		for _, row := range ms.Rows {
			if runtimeLabel != "" && row.Runtime != runtimeLabel {
				continue
			}
			k := aggKey{Date: row.Date, Runtime: row.Runtime, Model: row.Model, Effort: row.Effort}
			acc := grouped[k]
			if acc == nil {
				acc = &Counters{}
				grouped[k] = acc
			}
			acc.Add(row.Counters)
		}
	}
	rows := make([]AggRow, 0, len(grouped))
	for k, c := range grouped {
		row := AggRow{
			Date:     k.Date,
			Runtime:  k.Runtime,
			Model:    k.Model,
			Effort:   k.Effort,
			Counters: *c,
		}
		applyClaudePlaceholderGuard(&row)
		rows = append(rows, row)
	}
	sortAggRows(rows)
	return rows
}

type weightedSample struct {
	value  float64
	weight int64
}

// weightedQuantile returns the nearest-rank weighted quantile (rank = ceil(q * total weight))
// over positive-weight finite samples. It returns false when none exist.
func weightedQuantile(samples []weightedSample, q float64) (float64, bool) {
	if len(samples) == 0 || q <= 0 || q > 1 || math.IsNaN(q) {
		return 0, false
	}
	valid := make([]weightedSample, 0, len(samples))
	for _, s := range samples {
		if s.weight > 0 && !math.IsNaN(s.value) && !math.IsInf(s.value, 0) {
			valid = append(valid, s)
		}
	}
	if len(valid) == 0 {
		return 0, false
	}
	slices.SortStableFunc(valid, func(a, b weightedSample) int {
		switch {
		case a.value < b.value:
			return -1
		case a.value > b.value:
			return 1
		default:
			return 0
		}
	})
	var total int64
	for _, s := range valid {
		if total > math.MaxInt64-s.weight {
			total = math.MaxInt64
		} else {
			total += s.weight
		}
	}
	if q >= 1 {
		return valid[len(valid)-1].value, true
	}
	r := math.Ceil(q * float64(total))
	rank := int64(r)
	switch {
	case r >= float64(total):
		rank = total
	case r < 1:
		rank = 1
	}
	var cum int64
	for _, s := range valid {
		if cum > math.MaxInt64-s.weight {
			cum = math.MaxInt64
		} else {
			cum += s.weight
		}
		if cum >= rank {
			return s.value, true
		}
	}
	return valid[len(valid)-1].value, true
}

type aggregateMetrics struct {
	Counters    Counters
	Models      int
	Machines    int
	TTFTSamples []weightedSample
}

func aggregateMergedRows(rows []AggRow, from, to, runtimeLabel string) aggregateMetrics {
	var agg aggregateMetrics
	models := map[string]struct{}{}
	for _, row := range rows {
		if row.Date < from || row.Date > to {
			continue
		}
		if runtimeLabel != "" && row.Runtime != runtimeLabel {
			continue
		}
		if !countersConsistent(row.Counters) || row.Counters == (Counters{}) {
			continue
		}
		agg.Counters.Add(row.Counters)
		if row.TTFTN > 0 && row.TTFTMs > 0 {
			agg.TTFTSamples = append(agg.TTFTSamples, weightedSample{
				value:  float64(row.TTFTMs) / float64(row.TTFTN),
				weight: row.TTFTN,
			})
		}
		if row.Model != "" {
			models[row.Model] = struct{}{}
		}
	}
	agg.Models = len(models)
	return agg
}

func coveredMachineCount(machines []machineState, ids map[string]bool, from, to, runtimeLabel string) int {
	count := 0
	for _, ms := range machines {
		if ids != nil && !ids[ms.ID] {
			continue
		}
		if !ms.HasRecord {
			continue
		}
		for _, row := range ms.Rows {
			if row.Date < from || row.Date > to {
				continue
			}
			if runtimeLabel != "" && row.Runtime != runtimeLabel {
				continue
			}
			if row.Counters != (Counters{}) {
				count++
				break
			}
		}
	}
	return count
}

func modelsByMachine(machines []machineState, ids map[string]bool, from, to, runtimeLabel string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, ms := range machines {
		if ids != nil && !ids[ms.ID] {
			continue
		}
		if !ms.HasRecord {
			continue
		}
		for _, row := range ms.Rows {
			if row.Date < from || row.Date > to {
				continue
			}
			if runtimeLabel != "" && row.Runtime != runtimeLabel {
				continue
			}
			if row.Counters == (Counters{}) {
				continue
			}
			set := out[row.Model]
			if set == nil {
				set = map[string]bool{}
				out[row.Model] = set
			}
			set[ms.ID] = true
		}
	}
	return out
}

func roundedPtr(v float64, places int) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	p := math.Pow(10, float64(places))
	r := math.Round(v*p) / p
	if r == 0 {
		r = 0
	}
	return &r
}

func ratioPtr(num, den float64, places int) *float64 {
	if den <= 0 || math.IsNaN(num) || math.IsNaN(den) || math.IsInf(num, 0) || math.IsInf(den, 0) {
		return nil
	}
	return roundedPtr(num/den, places)
}

type reasoningExplicitMetrics struct {
	SampledSteps     int64    `json:"sampled_steps"`
	TriggeredSteps   int64    `json:"triggered_steps"`
	TriggerRate      *float64 `json:"trigger_rate"`
	ActiveMeanTokens *float64 `json:"active_mean_tokens"`
	Long4kSteps      int64    `json:"long_4k_steps"`
	Long8kSteps      int64    `json:"long_8k_steps"`
}

type visibleThinkingProxyMetrics struct {
	SampledSteps int64    `json:"sampled_steps"`
	VisibleSteps int64    `json:"visible_steps"`
	Rate         *float64 `json:"rate"`
}

type coreMetrics struct {
	Steps               int64                       `json:"steps"`
	TTFTSamples         int64                       `json:"ttft_samples"`
	TTFTMedianMs        *float64                    `json:"ttft_median_ms"`
	TTFTp95Ms           *float64                    `json:"ttft_p95_ms"`
	EstStepTPSSamples   int64                       `json:"est_step_tps_samples"`
	EstStepTPS          *float64                    `json:"est_step_tps"`
	ReasoningExplicit   reasoningExplicitMetrics    `json:"reasoning_explicit"`
	VisibleThinking     visibleThinkingProxyMetrics `json:"visible_thinking_proxy"`
	ToolTelemetrySteps  int64                       `json:"tool_telemetry_steps"`
	ToolSteps           int64                       `json:"tool_steps"`
	ToolStepRate        *float64                    `json:"tool_step_rate"`
	ToolsPerToolStep    *float64                    `json:"tools_per_tool_step"`
	MultiToolSteps      int64                       `json:"multi_tool_steps"`
	MultiToolStepRate   *float64                    `json:"multi_tool_step_rate"`
	TimedMultiToolSteps int64                       `json:"timed_multi_tool_steps"`
	OverlapSteps        int64                       `json:"overlap_steps"`
	ParallelOverlapRate *float64                    `json:"parallel_overlap_rate"`
	PeakTools           int64                       `json:"peak_tools"`
}

type metricSet struct {
	Models   int `json:"models"`
	Machines int `json:"machines"`
	coreMetrics
}

func buildCoreMetrics(agg aggregateMetrics) coreMetrics {
	c := agg.Counters
	out := coreMetrics{
		Steps:             c.Steps,
		EstStepTPSSamples: c.EstimateN,
		ReasoningExplicit: reasoningExplicitMetrics{
			SampledSteps:     c.ReasonN,
			TriggeredSteps:   c.Active,
			TriggerRate:      ratioPtr(float64(c.Active), float64(c.ReasonN), 4),
			ActiveMeanTokens: ratioPtr(float64(c.Reason), float64(c.Active), 1),
			Long4kSteps:      c.Long4,
			Long8kSteps:      c.Long8,
		},
		VisibleThinking: visibleThinkingProxyMetrics{
			SampledSteps: c.VisibleN,
			VisibleSteps: c.Visible,
			Rate:         ratioPtr(float64(c.Visible), float64(c.VisibleN), 4),
		},
		ToolTelemetrySteps:  c.ToolN,
		ToolSteps:           c.ToolSteps,
		ToolStepRate:        ratioPtr(float64(c.ToolSteps), float64(c.ToolN), 4),
		ToolsPerToolStep:    ratioPtr(float64(c.Tools), float64(c.ToolSteps), 2),
		MultiToolSteps:      c.Multi,
		MultiToolStepRate:   ratioPtr(float64(c.Multi), float64(c.ToolSteps), 4),
		TimedMultiToolSteps: c.TimedMulti,
		OverlapSteps:        c.Overlap,
		ParallelOverlapRate: ratioPtr(float64(c.Overlap), float64(c.TimedMulti), 4),
		PeakTools:           c.Peak,
	}
	var ttftWeight int64
	for _, s := range agg.TTFTSamples {
		if s.weight > 0 {
			if ttftWeight > math.MaxInt64-s.weight {
				ttftWeight = math.MaxInt64
			} else {
				ttftWeight += s.weight
			}
		}
	}
	out.TTFTSamples = ttftWeight
	if median, ok := weightedQuantile(agg.TTFTSamples, 0.5); ok {
		out.TTFTMedianMs = roundedPtr(median, 1)
	}
	if p95, ok := weightedQuantile(agg.TTFTSamples, 0.95); ok {
		out.TTFTp95Ms = roundedPtr(p95, 1)
	}
	if c.EstimateN > 0 && c.EstimateMs > 0 {
		out.EstStepTPS = roundedPtr(float64(c.EstimateTokens)*1000/float64(c.EstimateMs), 2)
	}
	return out
}

func buildMetricSet(agg aggregateMetrics) metricSet {
	return metricSet{
		Models:      agg.Models,
		Machines:    agg.Machines,
		coreMetrics: buildCoreMetrics(agg),
	}
}

type metricDelta struct {
	Current  float64  `json:"current"`
	Previous float64  `json:"previous"`
	Delta    float64  `json:"delta"`
	DeltaPct *float64 `json:"delta_pct"`
}

func newMetricDelta(cur, prev float64, places int) *metricDelta {
	curR := roundedPtr(cur, places)
	prevR := roundedPtr(prev, places)
	deltaR := roundedPtr(cur-prev, places)
	if curR == nil || prevR == nil || deltaR == nil {
		return nil
	}
	d := &metricDelta{
		Current:  *curR,
		Previous: *prevR,
		Delta:    *deltaR,
	}
	if prev != 0 {
		d.DeltaPct = roundedPtr((cur-prev)/prev*100, 2)
	}
	return d
}

func deltaForPtrs(cur, prev *float64, places int) *metricDelta {
	if cur == nil || prev == nil {
		return nil
	}
	return newMetricDelta(*cur, *prev, places)
}

type summaryTrend struct {
	Available                bool         `json:"available"`
	Reason                   string       `json:"reason,omitempty"`
	Message                  string       `json:"message,omitempty"`
	Steps                    *metricDelta `json:"steps,omitempty"`
	TTFTMedianMs             *metricDelta `json:"ttft_median_ms,omitempty"`
	TTFTp95Ms                *metricDelta `json:"ttft_p95_ms,omitempty"`
	EstStepTPS               *metricDelta `json:"est_step_tps,omitempty"`
	ReasoningTriggerRate     *metricDelta `json:"reasoning_trigger_rate,omitempty"`
	VisibleThinkingProxyRate *metricDelta `json:"visible_thinking_proxy_rate,omitempty"`
	ToolStepRate             *metricDelta `json:"tool_step_rate,omitempty"`
	MultiToolStepRate        *metricDelta `json:"multi_tool_step_rate,omitempty"`
	ParallelOverlapRate      *metricDelta `json:"parallel_overlap_rate,omitempty"`
}

func buildSummaryTrend(cur, prev metricSet, b windowBounds) summaryTrend {
	if b.PreviousFrom < b.Cutoff {
		return summaryTrend{
			Available: false,
			Reason:    "retention_window",
			Message:   "Model Vitals keeps only the last 30 days of history, so the previous 30-day period has no earlier baseline.",
		}
	}
	if prev.Steps <= 0 {
		return summaryTrend{
			Available: false,
			Reason:    "no_baseline_data",
			Message:   "No steps were recorded in the previous equal-length period, so no comparison is available.",
		}
	}
	return summaryTrend{
		Available:                true,
		Steps:                    newMetricDelta(float64(cur.Steps), float64(prev.Steps), 0),
		TTFTMedianMs:             deltaForPtrs(cur.TTFTMedianMs, prev.TTFTMedianMs, 1),
		TTFTp95Ms:                deltaForPtrs(cur.TTFTp95Ms, prev.TTFTp95Ms, 1),
		EstStepTPS:               deltaForPtrs(cur.EstStepTPS, prev.EstStepTPS, 2),
		ReasoningTriggerRate:     deltaForPtrs(cur.ReasoningExplicit.TriggerRate, prev.ReasoningExplicit.TriggerRate, 4),
		VisibleThinkingProxyRate: deltaForPtrs(cur.VisibleThinking.Rate, prev.VisibleThinking.Rate, 4),
		ToolStepRate:             deltaForPtrs(cur.ToolStepRate, prev.ToolStepRate, 4),
		MultiToolStepRate:        deltaForPtrs(cur.MultiToolStepRate, prev.MultiToolStepRate, 4),
		ParallelOverlapRate:      deltaForPtrs(cur.ParallelOverlapRate, prev.ParallelOverlapRate, 4),
	}
}

type summaryPeriod struct {
	From string `json:"from"`
	To   string `json:"to"`
	Days int    `json:"days"`
}

type summaryFilters struct {
	Runtime   string `json:"runtime,omitempty"`
	Machine   string `json:"machine,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
}

type summaryOutput struct {
	Window         string         `json:"window"`
	Today          string         `json:"today"`
	Timezone       string         `json:"timezone"`
	Period         summaryPeriod  `json:"period"`
	PreviousPeriod summaryPeriod  `json:"previous_period"`
	Filters        summaryFilters `json:"filters"`
	Current        metricSet      `json:"current"`
	Trend          summaryTrend   `json:"trend"`
	Notes          []string       `json:"notes"`
}

type modelRow struct {
	Model    string   `json:"model"`
	Runtimes []string `json:"runtimes"`
	Variants int      `json:"variants"`
	Machines int      `json:"machines"`
	coreMetrics
}

type modelsOutput struct {
	Window      string         `json:"window"`
	Today       string         `json:"today"`
	Timezone    string         `json:"timezone"`
	Period      summaryPeriod  `json:"period"`
	Filters     summaryFilters `json:"filters"`
	SortBy      string         `json:"sort_by"`
	Limit       int            `json:"limit"`
	TotalModels int            `json:"total_models"`
	Returned    int            `json:"returned"`
	Message     string         `json:"message,omitempty"`
	Models      []modelRow     `json:"models"`
	Notes       []string       `json:"notes"`
}

type nodeEntry struct {
	Name          string  `json:"name"`
	ID            string  `json:"id"`
	Status        string  `json:"status"`
	Online        bool    `json:"online"`
	Synced        bool    `json:"synced"`
	SyncedAt      *string `json:"synced_at"`
	LastAttemptAt *string `json:"last_attempt_at,omitempty"`
	SyncFailures  int64   `json:"sync_failures,omitempty"`
	StepsToday    int64   `json:"steps_today"`
	StepsRetained int64   `json:"steps_retained"`
	Errors        int64   `json:"errors"`
	Partial       bool    `json:"partial"`
	ErrorSummary  *string `json:"error_summary"`
}

type nodesOutput struct {
	Today          string      `json:"today"`
	Timezone       string      `json:"timezone"`
	Configured     int         `json:"configured"`
	Online         int         `json:"online"`
	Synced         int         `json:"synced"`
	IncludeOffline bool        `json:"include_offline"`
	Listed         int         `json:"listed"`
	Omitted        int         `json:"omitted,omitempty"`
	Computers      []nodeEntry `json:"computers"`
	Notes          []string    `json:"notes"`
}

type resolvedSelection struct {
	IDs     map[string]bool
	Filters summaryFilters
}

func (ds modelDataset) resolveMachineSelection(raw string) (resolvedSelection, error) {
	if raw == "" {
		return resolvedSelection{}, nil
	}
	var matches []machineState
	// 1. Exact machine ID wins over any other computer's display name.
	for _, ms := range ds.Machines {
		if raw == strings.TrimSpace(ms.ID) {
			matches = append(matches, ms)
		}
	}
	// 2. Otherwise match a computer name (case-insensitive, raw or sanitized display).
	if len(matches) == 0 {
		for _, ms := range ds.Machines {
			display := sanitizeDisplayText(ms.Name, 80)
			if strings.EqualFold(raw, strings.TrimSpace(ms.Name)) ||
				(display != "" && strings.EqualFold(raw, display)) {
				matches = append(matches, ms)
			}
		}
	}
	// 3. Finally allow a case-insensitive machine ID match.
	if len(matches) == 0 {
		for _, ms := range ds.Machines {
			if strings.EqualFold(raw, strings.TrimSpace(ms.ID)) {
				matches = append(matches, ms)
			}
		}
	}
	switch len(matches) {
	case 0:
		return resolvedSelection{}, invalidArgs("no selected computer matches the machine filter; use a computer name or ID from model_vitals_nodes")
	case 1:
		ms := matches[0]
		return resolvedSelection{
			IDs: map[string]bool{ms.ID: true},
			Filters: summaryFilters{
				Machine:   sanitizeDisplayText(ms.Name, 80),
				MachineID: sanitizeDisplayText(ms.ID, 64),
			},
		}, nil
	default:
		return resolvedSelection{}, invalidArgs("machine filter matches more than one computer; use the machine ID instead")
	}
}

func periodFromBounds(from, to string, days int) summaryPeriod {
	return summaryPeriod{From: from, To: to, Days: days}
}

func sortedStrings(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func maxRuneText(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	if limit == 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

func isTextControl(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

func oneLine(s string) string {
	s = strings.ToValidUTF8(s, " ")
	var b strings.Builder
	prevSpace := false
	for _, r := range s {
		if isTextControl(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = r == ' '
	}
	return strings.TrimSpace(b.String())
}

func machineDisplayName(ms machineState) string {
	name := sanitizeDisplayText(ms.Name, 80)
	if name == "" {
		name = sanitizeDisplayText(ms.ID, 64)
	}
	if name == "" {
		name = "computer"
	}
	return name
}

func formatSyncFailureSummary(ms machineState) string {
	summary := strings.TrimSpace(ms.SyncErrorSummary)
	if summary == "" {
		summary = "Sync request failed"
	}
	if ms.SyncFailures > 1 {
		summary += " (" + strconv.FormatInt(ms.SyncFailures, 10) + " consecutive failures)"
	}
	return summary
}

func buildNodeErrorSummary(ms machineState) *string {
	var parts []string
	if !ms.HasRecord {
		if ms.SyncFailures > 0 {
			parts = append(parts, formatSyncFailureSummary(ms))
			if ms.status() == "offline" {
				parts = append(parts, "Computer is offline and has not synced yet")
			}
		} else if ms.status() == "offline" {
			parts = append(parts, "Computer is offline and has not synced yet")
		} else {
			parts = append(parts, "Waiting for the first sync from this computer")
		}
	} else {
		if ms.SyncFailures > 0 {
			parts = append(parts, formatSyncFailureSummary(ms))
		}
		if ms.Errors > 0 {
			parts = append(parts, strconv.FormatInt(ms.Errors, 10)+" parse error(s) reported during the local scan")
		}
		if ms.Partial {
			parts = append(parts, "Snapshot is partial; some local data was skipped or truncated")
		}
		if ms.status() == "offline" {
			if ms.HasKnown {
				parts = append(parts, "Computer is offline; showing cached aggregates")
			} else {
				parts = append(parts, "Connection state is unknown; showing cached aggregates")
			}
		} else if ms.SyncFailures > 0 {
			parts = append(parts, "showing cached aggregates")
		}
	}
	if len(parts) == 0 {
		return nil
	}
	text := sanitizeDisplayText(strings.Join(parts, "; "), 240)
	if text == "" {
		return nil
	}
	return &text
}

func sumRowSteps(rows []AggRow, date string) int64 {
	var total int64
	for _, row := range rows {
		if date != "" && row.Date != date {
			continue
		}
		if row.Steps > 0 {
			total = satAddNonNeg(total, row.Steps)
		}
	}
	return total
}

func stepsByMachine(ds modelDataset) (today int64, retained int64, online int, synced int, withErrors int, withSyncFailures int) {
	for _, ms := range ds.Machines {
		if ms.HasRecord {
			synced++
			if ms.Errors > 0 || ms.Partial {
				withErrors++
			}
		}
		if ms.SyncFailures > 0 {
			withSyncFailures++
		}
		if ms.status() == "online" {
			online++
		}
		today = satAddNonNeg(today, sumRowSteps(ms.Rows, ds.Today))
		retained = satAddNonNeg(retained, sumRowSteps(ms.Rows, ""))
	}
	return today, retained, online, synced, withErrors, withSyncFailures
}
