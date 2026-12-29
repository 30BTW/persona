package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// connectorID must match the hub's connector id rule (^[a-z][a-z0-9]*$). Tool names carry
	// this id as their "<id>_" prefix, so "model" keeps the public model_vitals_* tool names.
	connectorID = "model"

	toolSummary = "model_vitals_summary"
	toolModels  = "model_vitals_models"
	toolNodes   = "model_vitals_nodes"

	maxToolArgsBytes      = 8 << 10
	maxToolTextBytes      = 60_000
	maxMachineFilterRunes = 128
	maxRuntimeFilterRunes = 32
	maxWindowFilterRunes  = 16
	maxSortFilterRunes    = 32
	maxNodeEntries        = 64
	maxStatusHealthItems  = 32
	toolCallTimeout       = 20 * time.Second
)

var metricNotes = []string{
	"est_step_tps is estimated step TPS: estimated output tokens divided by total step elapsed time (including queueing and setup), not measured decode-only TPS.",
	"reasoning_explicit uses provider-reported reasoning token counts; visible_thinking_proxy uses visible thinking text markers only. They are reported separately and never combined.",
	"parallel_overlap_rate is overlap_steps divided by timed_multi_tool_steps, counting only multi-tool steps where every tool call has independent trusted start and end timestamps; it is null when none are measurable.",
	"ttft_median_ms and ttft_p95_ms are weighted quantiles over daily (model, runtime, effort) bucket mean TTFT values weighted by TTFT sample count; raw per-step TTFT samples are not stored.",
	"All values come from derived numeric aggregates; no prompts, message text, or file paths are included.",
}

var nodeNotes = []string{
	"Error summaries are generated from parse error counts, partial-snapshot flags, and classified sync outcomes only; host paths and raw log text are never included.",
}

func invalidArgs(msg string) error {
	return &ext.Error{Code: "invalid_params", Message: msg}
}

func mustToolSchema(schema map[string]any) json.RawMessage {
	raw, err := json.Marshal(schema)
	if err != nil {
		panic("model-vitals: invalid tool schema: " + err.Error())
	}
	return raw
}

var connectorToolList = []wire.ConnectorTool{
	{
		Name:        toolSummary,
		Description: "Read-only Model Vitals summary for one time window across selected computers. Returns total steps, covered models and computers, TTFT median/P95 (weighted quantiles over daily bucket means), estimated step TPS (not measured decode TPS), explicit reasoning trigger rate and long-reasoning counts kept separate from the visible thinking proxy rate, and tool usage rates including measurable parallel overlap rate. Compares with the previous equal-length period when a baseline exists; 30d has no earlier baseline because only 30 days are retained. Never reads prompts or file paths.",
		InputSchema: mustToolSchema(map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"window": map[string]any{
					"type":        "string",
					"enum":        []string{windowToday, window7d, window30d},
					"default":     window7d,
					"description": "Time window: today, 7d (default), or 30d. 30d has no earlier baseline because only 30 days are retained.",
				},
				"runtime": map[string]any{
					"type":        "string",
					"enum":        []string{runtimeFilterCodex, runtimeFilterClaude, runtimeFilterAgy},
					"description": "Optional runtime filter: codex, claude, or agy.",
				},
				"machine": map[string]any{
					"type":        "string",
					"maxLength":   maxMachineFilterRunes,
					"description": "Optional computer name or machine ID from model_vitals_nodes; omit for all selected computers.",
				},
			},
		}),
	},
	{
		Name:        toolModels,
		Description: "Read-only ranked model comparison over one time window across selected computers. sort_by chooses steps (default, highest first), ttft (median TTFT fastest first; models without TTFT samples sort last), tps (estimated step TPS highest first), reasoning (explicit reasoning trigger rate highest first, never the visible thinking proxy), or parallel_tools (measurable parallel overlap rate highest first). Ties sort deterministically by model name. Metric definitions follow Model Vitals honesty rules: estimated step TPS is not measured decode TPS, explicit reasoning and visible proxy rates stay separate, and overlap rate is null when no multi-tool step has complete trusted timestamps.",
		InputSchema: mustToolSchema(map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"window": map[string]any{
					"type":        "string",
					"enum":        []string{windowToday, window7d, window30d},
					"default":     window7d,
					"description": "Time window: today, 7d (default), or 30d.",
				},
				"sort_by": map[string]any{
					"type":        "string",
					"enum":        []string{sortBySteps, sortByTTFT, sortByTPS, sortByReasoning, sortByParallelTools},
					"default":     sortBySteps,
					"description": "Ranking metric: steps (default), ttft (fastest first), tps, reasoning (explicit trigger rate), or parallel_tools (measurable overlap rate).",
				},
				"limit": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     50,
					"default":     10,
					"description": "Maximum number of models to return, 1..50 (default 10).",
				},
				"runtime": map[string]any{
					"type":        "string",
					"enum":        []string{runtimeFilterCodex, runtimeFilterClaude, runtimeFilterAgy},
					"description": "Optional runtime filter: codex, claude, or agy.",
				},
				"machine": map[string]any{
					"type":        "string",
					"maxLength":   maxMachineFilterRunes,
					"description": "Optional computer name or machine ID from model_vitals_nodes; omit for all selected computers.",
				},
			},
		}),
	},
	{
		Name:        toolNodes,
		Description: "Read-only list of each selected computer's Model Vitals collection status: online, offline, or pending, last sync time, latest sync attempt time, consecutive sync failure count, steps today and retained, parse error count, partial snapshot flag, and a sanitized error summary. Host paths and raw log text are never included.",
		InputSchema: mustToolSchema(map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"include_offline": map[string]any{
					"type":        "boolean",
					"default":     true,
					"description": "Include offline computers (default true). Pending computers are always listed.",
				},
			},
		}),
	},
}

func (a *app) connectorMethods() ext.Handler {
	return ext.Methods{
		"status": ext.Method(func(ctx context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
			if ctx == nil {
				ctx = context.Background()
			}
			return a.connectorStatus(ctx), nil
		}),
		"tools.list": ext.Method(func(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorTools, error) {
			return wire.ConnectorTools{Tools: slices.Clone(connectorToolList)}, nil
		}),
		"tools.call": ext.Method(func(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
			if ctx == nil {
				ctx = context.Background()
			}
			cctx, cancel := context.WithTimeout(ctx, toolCallTimeout)
			defer cancel()
			text, err := a.callConnectorTool(cctx, p.Name, p.Args)
			if err != nil {
				return wire.ConnectorCallResult{}, err
			}
			return wire.ConnectorCallResult{Text: text}, nil
		}),
	}.For(connectorID)
}

var (
	summaryArgKeys = map[string]bool{"window": true, "runtime": true, "machine": true}
	modelsArgKeys  = map[string]bool{"window": true, "sort_by": true, "limit": true, "runtime": true, "machine": true}
	nodesArgKeys   = map[string]bool{"include_offline": true}
)

func (a *app) callConnectorTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	switch name {
	case toolSummary:
		var args summaryArgs
		if err := decodeStrictObject(raw, summaryArgKeys, &args); err != nil {
			return "", err
		}
		return a.toolSummary(ctx, args)
	case toolModels:
		var args modelsArgs
		if err := decodeStrictObject(raw, modelsArgKeys, &args); err != nil {
			return "", err
		}
		return a.toolModels(ctx, args)
	case toolNodes:
		var args nodesArgs
		if err := decodeStrictObject(raw, nodesArgKeys, &args); err != nil {
			return "", err
		}
		return a.toolNodes(ctx, args)
	default:
		return "", &ext.Error{Code: wire.ErrorCodeUnknownMethod, Message: "unknown model vitals tool"}
	}
}

type summaryArgs struct {
	Window  *string `json:"window"`
	Runtime *string `json:"runtime"`
	Machine *string `json:"machine"`
}

type modelsArgs struct {
	Window  *string `json:"window"`
	SortBy  *string `json:"sort_by"`
	Limit   *int    `json:"limit"`
	Runtime *string `json:"runtime"`
	Machine *string `json:"machine"`
}

type nodesArgs struct {
	IncludeOffline *bool `json:"include_offline"`
}

type parsedQuery struct {
	Window         string
	RuntimeCode    string
	RuntimeLabel   string
	MachineRaw     string
	SortBy         string
	Limit          int
	IncludeOffline bool
}

func parseWindowArg(v *string) (string, error) {
	if v == nil {
		return window7d, nil
	}
	if len(*v) > maxWindowFilterRunes {
		return "", invalidArgs("window is too long; allowed: today, 7d, 30d")
	}
	switch *v {
	case windowToday, window7d, window30d:
		return *v, nil
	default:
		return "", invalidArgs("window must be one of: today, 7d, 30d")
	}
}

func parseRuntimeArg(v *string) (code, label string, err error) {
	if v == nil {
		return "", "", nil
	}
	if len(*v) > maxRuntimeFilterRunes {
		return "", "", invalidArgs("runtime is too long; allowed: codex, claude, agy")
	}
	label, ok := runtimeFilterLabel(*v)
	if !ok {
		return "", "", invalidArgs("runtime must be one of: codex, claude, agy")
	}
	return *v, label, nil
}

func parseMachineArg(v *string) (string, error) {
	if v == nil {
		return "", nil
	}
	if len(*v) > 512 {
		return "", invalidArgs("machine filter is too long")
	}
	s := strings.TrimSpace(*v)
	if s == "" {
		return "", nil
	}
	if !utf8.ValidString(s) {
		return "", invalidArgs("machine filter must be valid UTF-8")
	}
	if utf8.RuneCountInString(s) > maxMachineFilterRunes {
		return "", invalidArgs("machine filter must be at most 128 characters")
	}
	for _, r := range s {
		if isTextControl(r) {
			return "", invalidArgs("machine filter must not contain control characters")
		}
		if r == '/' || r == '\\' {
			return "", invalidArgs("machine filter must be a computer name or ID, not a path")
		}
	}
	return s, nil
}

func parseSortArg(v *string) (string, error) {
	if v == nil {
		return sortBySteps, nil
	}
	if len(*v) > maxSortFilterRunes {
		return "", invalidArgs("sort_by is too long; allowed: steps, ttft, tps, reasoning, parallel_tools")
	}
	switch *v {
	case sortBySteps, sortByTTFT, sortByTPS, sortByReasoning, sortByParallelTools:
		return *v, nil
	default:
		return "", invalidArgs("sort_by must be one of: steps, ttft, tps, reasoning, parallel_tools")
	}
}

func parseLimitArg(v *int) (int, error) {
	if v == nil {
		return 10, nil
	}
	if *v < 1 || *v > 50 {
		return 0, invalidArgs("limit must be between 1 and 50")
	}
	return *v, nil
}

var (
	errArgsNotObject = errors.New("not an object")
	errArgsUnknown   = errors.New("unknown field")
	errArgsDuplicate = errors.New("duplicate key")
	errArgsNested    = errors.New("nested value")
	errArgsTrailing  = errors.New("trailing data")
)

// checkStrictFlatObject verifies raw is one flat JSON object whose keys match the exact
// lowercase allowed set (encoding/json alone matches struct tags case-insensitively), with
// no duplicate keys and no nested containers (the tool arguments are scalar fields only).
func checkStrictFlatObject(raw []byte, allowed map[string]bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return errArgsNotObject
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errArgsNotObject
	}
	seen := map[string]struct{}{}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return errArgsNotObject
		}
		key, ok := ktok.(string)
		if !ok {
			return errArgsNotObject
		}
		if !allowed[key] {
			return errArgsUnknown
		}
		if _, dup := seen[key]; dup {
			return errArgsDuplicate
		}
		seen[key] = struct{}{}
		vtok, err := dec.Token()
		if err != nil {
			return errArgsNotObject
		}
		if _, nested := vtok.(json.Delim); nested {
			return errArgsNested
		}
	}
	end, err := dec.Token()
	if err != nil {
		return errArgsNotObject
	}
	if d, ok := end.(json.Delim); !ok || d != '}' {
		return errArgsNotObject
	}
	if _, err := dec.Token(); err != io.EOF {
		return errArgsTrailing
	}
	return nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		var d uint16
		c := b[i]
		switch {
		case c >= '0' && c <= '9':
			d = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint16(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}

// hasLoneSurrogateEscape reports whether raw JSON contains an unpaired UTF-16 surrogate
// escape (\uD800-\uDFFF) inside any JSON string literal. Go's encoding/json silently turns
// lone surrogates into U+FFFD rather than failing.
func hasLoneSurrogateEscape(raw []byte) bool {
	inString := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			continue
		}
		if c == '"' {
			inString = false
			continue
		}
		if c != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			return false
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		if i+6 > len(raw) {
			return false
		}
		u1, ok := parseHex4(raw[i+2 : i+6])
		if !ok {
			return false
		}
		i += 5
		switch {
		case u1 >= 0xDC00 && u1 <= 0xDFFF:
			return true
		case u1 >= 0xD800 && u1 <= 0xDBFF:
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return true
			}
			u2, ok2 := parseHex4(raw[i+3 : i+7])
			if !ok2 || u2 < 0xDC00 || u2 > 0xDFFF {
				return true
			}
			i += 6
		}
	}
	return false
}

func decodeStrictObject(raw json.RawMessage, allowed map[string]bool, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte("{}")
	}
	if len(trimmed) > maxToolArgsBytes {
		return invalidArgs("arguments are too large")
	}
	if !utf8.Valid(trimmed) {
		return invalidArgs("arguments must be valid UTF-8 JSON")
	}
	if hasLoneSurrogateEscape(trimmed) {
		return invalidArgs("arguments must not contain unpaired UTF-16 surrogates")
	}
	if err := checkStrictFlatObject(trimmed, allowed); err != nil {
		switch {
		case errors.Is(err, errArgsUnknown):
			return invalidArgs("invalid arguments: unknown field")
		case errors.Is(err, errArgsDuplicate):
			return invalidArgs("invalid arguments: duplicate key")
		case errors.Is(err, errArgsNested):
			return invalidArgs("invalid arguments: nested values are not supported")
		case errors.Is(err, errArgsTrailing):
			return invalidArgs("arguments must contain a single JSON object")
		default:
			return invalidArgs("arguments must be a single flat JSON object")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return invalidArgs("invalid arguments: wrong value type or out-of-range value")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return invalidArgs("arguments must contain a single JSON object")
	}
	return nil
}

func parseSummaryQuery(args summaryArgs) (parsedQuery, error) {
	q := parsedQuery{}
	var err error
	if q.Window, err = parseWindowArg(args.Window); err != nil {
		return parsedQuery{}, err
	}
	if q.RuntimeCode, q.RuntimeLabel, err = parseRuntimeArg(args.Runtime); err != nil {
		return parsedQuery{}, err
	}
	if q.MachineRaw, err = parseMachineArg(args.Machine); err != nil {
		return parsedQuery{}, err
	}
	return q, nil
}

func parseModelsQuery(args modelsArgs) (parsedQuery, error) {
	q := parsedQuery{}
	var err error
	if q.Window, err = parseWindowArg(args.Window); err != nil {
		return parsedQuery{}, err
	}
	if q.RuntimeCode, q.RuntimeLabel, err = parseRuntimeArg(args.Runtime); err != nil {
		return parsedQuery{}, err
	}
	if q.MachineRaw, err = parseMachineArg(args.Machine); err != nil {
		return parsedQuery{}, err
	}
	if q.SortBy, err = parseSortArg(args.SortBy); err != nil {
		return parsedQuery{}, err
	}
	if q.Limit, err = parseLimitArg(args.Limit); err != nil {
		return parsedQuery{}, err
	}
	return q, nil
}

func (a *app) toolSummary(ctx context.Context, args summaryArgs) (string, error) {
	q, err := parseSummaryQuery(args)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ds := a.buildModelDataset(a.fetchKnownMachines(ctx))
	selection, err := ds.resolveMachineSelection(q.MachineRaw)
	if err != nil {
		return "", err
	}
	bounds, ok := resolveWindowBounds(ds.Today, q.Window)
	if !ok {
		return "", &ext.Error{Code: "unavailable", Message: "unable to resolve the requested time window"}
	}
	merged := mergeDatasetRows(ds.Machines, selection.IDs, q.RuntimeLabel)
	curAgg := aggregateMergedRows(merged, bounds.CurrentFrom, bounds.CurrentTo, q.RuntimeLabel)
	curAgg.Machines = coveredMachineCount(ds.Machines, selection.IDs, bounds.CurrentFrom, bounds.CurrentTo, q.RuntimeLabel)
	prevAgg := aggregateMergedRows(merged, bounds.PreviousFrom, bounds.PreviousTo, q.RuntimeLabel)
	prevAgg.Machines = coveredMachineCount(ds.Machines, selection.IDs, bounds.PreviousFrom, bounds.PreviousTo, q.RuntimeLabel)
	cur := buildMetricSet(curAgg)
	prev := buildMetricSet(prevAgg)
	filters := selection.Filters
	filters.Runtime = q.RuntimeCode
	out := summaryOutput{
		Window:         q.Window,
		Today:          ds.Today,
		Timezone:       ds.Zone,
		Period:         periodFromBounds(bounds.CurrentFrom, bounds.CurrentTo, bounds.Days),
		PreviousPeriod: periodFromBounds(bounds.PreviousFrom, bounds.PreviousTo, bounds.Days),
		Filters:        filters,
		Current:        cur,
		Trend:          buildSummaryTrend(cur, prev, bounds),
		Notes:          slices.Clone(metricNotes),
	}
	return encodeToolOutput(out)
}

type modelAggregate struct {
	model    string
	counters Counters
	samples  []weightedSample
	runtimes map[string]struct{}
	variants map[string]struct{}
}

type rankedModel struct {
	row         modelRow
	steps       int64
	ttft        float64
	hasTTFT     bool
	tps         float64
	hasTPS      bool
	reasoning   float64
	hasReason   bool
	parallel    float64
	hasParallel bool
}

func modelLess(a, b rankedModel, sortBy string) bool {
	switch sortBy {
	case sortByTTFT:
		if a.hasTTFT != b.hasTTFT {
			return a.hasTTFT
		}
		if a.hasTTFT && a.ttft != b.ttft {
			return a.ttft < b.ttft
		}
	case sortByTPS:
		if a.hasTPS != b.hasTPS {
			return a.hasTPS
		}
		if a.hasTPS && a.tps != b.tps {
			return a.tps > b.tps
		}
	case sortByReasoning:
		if a.hasReason != b.hasReason {
			return a.hasReason
		}
		if a.hasReason && a.reasoning != b.reasoning {
			return a.reasoning > b.reasoning
		}
	case sortByParallelTools:
		if a.hasParallel != b.hasParallel {
			return a.hasParallel
		}
		if a.hasParallel && a.parallel != b.parallel {
			return a.parallel > b.parallel
		}
	default:
		if a.steps != b.steps {
			return a.steps > b.steps
		}
	}
	return a.row.Model < b.row.Model
}

func (a *app) toolModels(ctx context.Context, args modelsArgs) (string, error) {
	q, err := parseModelsQuery(args)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ds := a.buildModelDataset(a.fetchKnownMachines(ctx))
	selection, err := ds.resolveMachineSelection(q.MachineRaw)
	if err != nil {
		return "", err
	}
	bounds, ok := resolveWindowBounds(ds.Today, q.Window)
	if !ok {
		return "", &ext.Error{Code: "unavailable", Message: "unable to resolve the requested time window"}
	}
	merged := mergeDatasetRows(ds.Machines, selection.IDs, q.RuntimeLabel)
	byModel := map[string]*modelAggregate{}
	for _, row := range merged {
		if row.Date < bounds.CurrentFrom || row.Date > bounds.CurrentTo {
			continue
		}
		if q.RuntimeLabel != "" && row.Runtime != q.RuntimeLabel {
			continue
		}
		if !countersConsistent(row.Counters) || row.Counters == (Counters{}) {
			continue
		}
		ma := byModel[row.Model]
		if ma == nil {
			ma = &modelAggregate{
				model:    row.Model,
				runtimes: map[string]struct{}{},
				variants: map[string]struct{}{},
			}
			byModel[row.Model] = ma
		}
		ma.counters.Add(row.Counters)
		if row.TTFTN > 0 && row.TTFTMs > 0 {
			ma.samples = append(ma.samples, weightedSample{
				value:  float64(row.TTFTMs) / float64(row.TTFTN),
				weight: row.TTFTN,
			})
		}
		ma.runtimes[row.Runtime] = struct{}{}
		ma.variants[row.Runtime+"\x00"+row.Effort] = struct{}{}
	}
	modelMachines := modelsByMachine(ds.Machines, selection.IDs, bounds.CurrentFrom, bounds.CurrentTo, q.RuntimeLabel)
	ranked := make([]rankedModel, 0, len(byModel))
	for _, ma := range byModel {
		core := buildCoreMetrics(aggregateMetrics{Counters: ma.counters, TTFTSamples: ma.samples})
		row := modelRow{
			Model:       ma.model,
			Runtimes:    sortedStrings(ma.runtimes),
			Variants:    len(ma.variants),
			Machines:    len(modelMachines[ma.model]),
			coreMetrics: core,
		}
		rm := rankedModel{row: row, steps: ma.counters.Steps}
		if len(ma.samples) > 0 {
			if median, ok := weightedQuantile(ma.samples, 0.5); ok {
				rm.ttft, rm.hasTTFT = median, true
			}
		}
		if ma.counters.EstimateN > 0 && ma.counters.EstimateMs > 0 {
			rm.tps = float64(ma.counters.EstimateTokens) * 1000 / float64(ma.counters.EstimateMs)
			rm.hasTPS = true
		}
		if ma.counters.ReasonN > 0 {
			rm.reasoning = float64(ma.counters.Active) / float64(ma.counters.ReasonN)
			rm.hasReason = true
		}
		if ma.counters.TimedMulti > 0 {
			rm.parallel = float64(ma.counters.Overlap) / float64(ma.counters.TimedMulti)
			rm.hasParallel = true
		}
		ranked = append(ranked, rm)
	}
	slices.SortFunc(ranked, func(a, b rankedModel) int {
		switch {
		case modelLess(a, b, q.SortBy):
			return -1
		case modelLess(b, a, q.SortBy):
			return 1
		default:
			return 0
		}
	})
	total := len(ranked)
	rows := make([]modelRow, 0, min(q.Limit, total))
	for i := 0; i < total && i < q.Limit; i++ {
		rows = append(rows, ranked[i].row)
	}
	filters := selection.Filters
	filters.Runtime = q.RuntimeCode
	out := modelsOutput{
		Window:      q.Window,
		Today:       ds.Today,
		Timezone:    ds.Zone,
		Period:      periodFromBounds(bounds.CurrentFrom, bounds.CurrentTo, bounds.Days),
		Filters:     filters,
		SortBy:      q.SortBy,
		Limit:       q.Limit,
		TotalModels: total,
		Returned:    len(rows),
		Models:      rows,
		Notes:       slices.Clone(metricNotes),
	}
	if total == 0 {
		out.Message = "No model telemetry recorded in this window."
	}
	return encodeToolOutput(out)
}

func (a *app) toolNodes(ctx context.Context, args nodesArgs) (string, error) {
	includeOffline := true
	if args.IncludeOffline != nil {
		includeOffline = *args.IncludeOffline
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ds := a.buildModelDataset(a.fetchKnownMachines(ctx))
	entries := make([]nodeEntry, 0, len(ds.Machines))
	onlineCount := 0
	syncedCount := 0
	for _, ms := range ds.Machines {
		status := ms.status()
		if status == "online" {
			onlineCount++
		}
		if ms.HasRecord {
			syncedCount++
		}
		if !includeOffline && status == "offline" {
			continue
		}
		entry := nodeEntry{
			Name:          machineDisplayName(ms),
			ID:            sanitizeDisplayText(ms.ID, 64),
			Status:        status,
			Online:        status == "online",
			Synced:        ms.HasRecord,
			SyncFailures:  ms.SyncFailures,
			StepsToday:    sumRowSteps(ms.Rows, ds.Today),
			StepsRetained: sumRowSteps(ms.Rows, ""),
			Errors:        ms.Errors,
			Partial:       ms.Partial,
			ErrorSummary:  buildNodeErrorSummary(ms),
		}
		if ms.HasRecord && !ms.SyncedAt.IsZero() {
			formatted := ms.SyncedAt.In(ds.Loc).Format(time.RFC3339)
			entry.SyncedAt = &formatted
		}
		if !ms.LastAttemptAt.IsZero() {
			formatted := ms.LastAttemptAt.In(ds.Loc).Format(time.RFC3339)
			entry.LastAttemptAt = &formatted
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b nodeEntry) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.ID, b.ID)
	})
	omitted := 0
	if len(entries) > maxNodeEntries {
		omitted = len(entries) - maxNodeEntries
		entries = entries[:maxNodeEntries]
	}
	out := nodesOutput{
		Today:          ds.Today,
		Timezone:       ds.Zone,
		Configured:     ds.Configured,
		Online:         onlineCount,
		Synced:         syncedCount,
		IncludeOffline: includeOffline,
		Listed:         len(entries),
		Omitted:        omitted,
		Computers:      entries,
		Notes:          slices.Clone(nodeNotes),
	}
	return encodeToolOutput(out)
}

// cachedKnownMachines returns a lock-protected copy of the cached Hub machine list
// without any network I/O, for memory-only connector.status reads.
func (a *app) cachedKnownMachines() []hubMachine {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.known)
}

func (a *app) connectorStatus(_ context.Context) wire.ConnectorStatus {
	ds := a.buildModelDataset(a.cachedKnownMachines())
	todaySteps, retainedSteps, online, synced, withErrors, withSyncFailures := stepsByMachine(ds)
	account := fmtAccountSummaryDetailed(ds.Configured, online, synced, todaySteps, retainedSteps, withErrors, withSyncFailures)
	st := wire.ConnectorStatus{Account: account}
	if ds.Configured == 0 {
		st.State = wire.ConnectorStateNotConfigured
		st.Error = "No computers are selected yet."
		st.Guide = []string{"Open Model Vitals settings and select one or more computers to collect local model telemetry."}
		return st
	}
	st.State = wire.ConnectorStateOk
	var newest time.Time
	health := make([]wire.SyncHealth, 0, min(len(ds.Machines), maxStatusHealthItems))
	for _, ms := range ds.Machines {
		if ms.HasRecord && ms.SyncedAt.After(newest) {
			newest = ms.SyncedAt
		}
		if len(health) >= maxStatusHealthItems {
			continue
		}
		sh := wire.SyncHealth{
			Subject: wire.SyncSubject("mv_" + subjectHash(ms.ID)),
			Stage:   wire.SyncStageIncremental,
		}
		attemptAt := ms.SyncedAt
		if !ms.LastAttemptAt.IsZero() {
			attemptAt = ms.LastAttemptAt
		}
		switch {
		case ms.SyncFailures > 0:
			sh.State = wire.SyncStateDegraded
			sh.Code = ms.SyncErrorCode
			if !sh.Code.Valid() {
				sh.Code = wire.SyncReadCodeFailed
			}
			sh.Failures = int(min(ms.SyncFailures, 1_000_000))
			sh.Sustained = isSustainedSyncFailure(ms.SyncFailures, ms.FailureSince, ds.Now)
			sh.LastAttemptAt = attemptAt
			if !ms.FailureSince.IsZero() {
				sh.FailureSince = ms.FailureSince
			}
			if ms.HasRecord {
				sh.LastSuccessAt = ms.SyncedAt
			}
		case ms.HasRecord && (ms.Errors > 0 || ms.Partial):
			sh.State = wire.SyncStatePartialFailure
			if ms.Errors > 0 {
				sh.Code = wire.SyncReadCodeFailed
				fails := min(ms.Errors, 1_000_000)
				sh.Failures = int(fails)
			}
			sh.LastSuccessAt = ms.SyncedAt
			sh.LastAttemptAt = attemptAt
		case ms.status() != "online":
			sh.State = wire.SyncStateDegraded
			if ms.HasRecord {
				sh.LastSuccessAt = ms.SyncedAt
			}
			sh.LastAttemptAt = attemptAt
		default:
			sh.State = wire.SyncStateHealthy
			sh.LastSuccessAt = ms.SyncedAt
			sh.LastAttemptAt = attemptAt
		}
		health = append(health, sh)
	}
	if !newest.IsZero() {
		st.LastSync = newest
	}
	if len(health) > 0 {
		st.SyncHealth = health
	}
	return st
}

func syncSustainedWindow() time.Duration {
	return max(syncSustainedMinDuration, 2*hubSyncInterval)
}

// isSustainedSyncFailure enforces the frequent-source contract in docs/extensions/subscriptions.md:
// a sync outage is sustained only after at least syncSustainedFailureThreshold consecutive failures
// spanning at least max(10m, 2*hubSyncInterval).
func isSustainedSyncFailure(failures int64, failureSince, now time.Time) bool {
	if failures < syncSustainedFailureThreshold || failureSince.IsZero() || now.IsZero() {
		return false
	}
	return now.Sub(failureSince) >= syncSustainedWindow()
}

func fmtAccountSummary(configured, online, synced int, todaySteps, retainedSteps int64, withErrors int) string {
	return fmtAccountSummaryDetailed(configured, online, synced, todaySteps, retainedSteps, withErrors, 0)
}

func fmtAccountSummaryDetailed(configured, online, synced int, todaySteps, retainedSteps int64, withErrors, withSyncFailures int) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(configured))
	b.WriteString(" configured, ")
	b.WriteString(strconv.Itoa(online))
	b.WriteString(" online, ")
	b.WriteString(strconv.Itoa(synced))
	b.WriteString(" synced; ")
	b.WriteString(strconv.FormatInt(todaySteps, 10))
	b.WriteString(" steps today, ")
	b.WriteString(strconv.FormatInt(retainedSteps, 10))
	b.WriteString(" steps retained")
	if withErrors > 0 {
		b.WriteString("; ")
		b.WriteString(strconv.Itoa(withErrors))
		b.WriteString(" with scan errors")
	}
	if withSyncFailures > 0 {
		b.WriteString("; ")
		b.WriteString(strconv.Itoa(withSyncFailures))
		b.WriteString(" failing sync")
	}
	return b.String()
}

func subjectHash(id string) string {
	sum := sha256.Sum256([]byte("model-vitals-subject:" + id))
	return hex.EncodeToString(sum[:])[:12]
}

func encodeToolOutput(v any) (string, error) {
	pretty, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", &ext.Error{Code: "unavailable", Message: "failed to encode model vitals result"}
	}
	if len(pretty) <= maxToolTextBytes {
		return string(pretty), nil
	}
	compact, err := json.Marshal(v)
	if err != nil {
		return "", &ext.Error{Code: "unavailable", Message: "failed to encode model vitals result"}
	}
	if len(compact) <= maxToolTextBytes {
		return string(compact), nil
	}
	return "", &ext.Error{Code: "unavailable", Message: "model vitals result is too large"}
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

func isPathBoundary(b byte) bool {
	return isSpaceByte(b) || strings.IndexByte(`"'([{=:,;<>`, b) >= 0
}

func tokenStart(s string, i int) int {
	for i > 0 && !isSpaceByte(s[i-1]) {
		i--
	}
	return i
}

// earliestPathStart returns the byte index where a path-like token begins, or -1.
// Everything from that index onward is redacted because a path may contain spaces or
// punctuation, so trailing components cannot be told apart from prose safely.
func earliestPathStart(s string) int {
	best := -1
	set := func(i int) {
		if i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			set(tokenStart(s, i))
		case '/':
			switch {
			case i > 0 && s[i-1] == ':':
				set(tokenStart(s, i-1)) // drive letter or URL scheme
			case i > 2 && s[i-1] == '.' && s[i-2] == '.' && isPathBoundary(s[i-3]):
				set(i - 2) // ../
			case i == 2 && s[i-1] == '.' && s[i-2] == '.':
				set(0) // leading ../
			case i > 1 && s[i-1] == '.' && isPathBoundary(s[i-2]):
				set(i - 1) // ./
			case i == 1 && s[i-1] == '.':
				set(0) // leading ./
			default:
				set(i)
			}
		case '~':
			if i == 0 || isPathBoundary(s[i-1]) {
				j := i + 1
				for j < len(s) && !isSpaceByte(s[j]) && s[j] != '/' && s[j] != '\\' {
					j++
				}
				if j < len(s) && (s[j] == '/' || s[j] == '\\') {
					set(i)
				}
			}
		}
	}
	return best
}

// sanitizeDisplayText strips control and bidi/format characters and redacts any path-like
// token (Unix absolute, home-relative, dot-relative, Windows drive/UNC, backslash or slash
// tokens) from its start to the end of the string, then bounds the result.
func sanitizeDisplayText(s string, maxRunes int) string {
	s = strings.ToValidUTF8(s, " ")
	s = oneLine(s)
	if cut := earliestPathStart(s); cut >= 0 {
		s = s[:cut] + "[path]"
		s = oneLine(s)
	}
	if maxRunes > 0 {
		s = maxRuneText(s, maxRunes)
	}
	return s
}
