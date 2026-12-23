package taskworkspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func pilotCommit(n int) string { return fmt.Sprintf("%040x", n) }

func uint64Ptr(value uint64) *uint64 { return &value }

func codeArtifactRequest(direction, tenure, cycle, artifactID string, at time.Time, order uint64, value float64) okrwire.ArtifactIngestRequest {
	return okrwire.ArtifactIngestRequest{
		DirectionID:   okrwire.DirectionID(direction),
		TenureID:      okrwire.TenureID(tenure),
		CycleID:       okrwire.CycleID(cycle),
		ArtifactID:    okrwire.ArtifactID(artifactID),
		SourceRef:     "artifact://code-scale/" + artifactID,
		Kind:          okrwire.ArtifactCodeScaleReport,
		MeasuredAt:    at,
		MainCommit:    pilotCommit(int(order)),
		BaseCommit:    pilotCommit(int(order) - 1),
		MainlineOrder: uint64Ptr(order),
		CodeScale: &okrwire.CodeScaleReport{
			FileScope: "server/internal/assistant/**/*.go",
			Values:    map[okrwire.SeriesID]float64{"s_loc": value},
		},
	}
}

func benchmarkArtifactRequest(direction, tenure, cycle, artifactID, env string, at time.Time, seriesID okrwire.SeriesID, value float64) okrwire.ArtifactIngestRequest {
	return okrwire.ArtifactIngestRequest{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		CycleID:     okrwire.CycleID(cycle),
		ArtifactID:  okrwire.ArtifactID(artifactID),
		SourceRef:   "artifact://benchmark/" + artifactID,
		Kind:        okrwire.ArtifactBenchmarkReport,
		MeasuredAt:  at,
		Benchmark: &okrwire.BenchmarkReport{
			EnvFingerprint: env,
			SampleCount:    120,
			P95:            map[okrwire.SeriesID]float64{seriesID: value},
		},
	}
}

func requireOKRFloat(t *testing.T, name string, got, want float64) {
	t.Helper()
	diff := math.Abs(got - want)
	if diff > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func requireWindow(t *testing.T, state okrwire.SeriesState, window string, wantDelta float64, wantEvents int) okrwire.WindowSummary {
	t.Helper()
	for _, summary := range state.Windows {
		if summary.Window != window {
			continue
		}
		if !summary.Available || !summary.HasTimestamps {
			t.Fatalf("window %s unavailable: %+v", window, summary)
		}
		requireOKRFloat(t, window+" delta", summary.NetChange, wantDelta)
		if summary.EventCount != wantEvents {
			t.Fatalf("%s events = %d, want %d", window, summary.EventCount, wantEvents)
		}
		return summary
	}
	t.Fatalf("window %s missing from %+v", window, state.Windows)
	return okrwire.WindowSummary{}
}

func boardSeries(t *testing.T, store *okrStore, direction, tenure, metricID, seriesID string) okrwire.SeriesState {
	t.Helper()
	board, err := store.board(t.Context(), okrwire.DirectionQuery{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure)})
	if err != nil {
		t.Fatal(err)
	}
	for _, metric := range board.Metrics {
		if string(metric.Metric.ID) != metricID {
			continue
		}
		for _, state := range metric.Series {
			if string(state.Series.ID) == seriesID {
				return state
			}
		}
	}
	t.Fatalf("series %s/%s not found on board", metricID, seriesID)
	return okrwire.SeriesState{}
}

// TestPilotCodeScaleConcurrentRevertAndLateData covers the deterministic slimming pilot: authoritative mainline
// evidence, another direction's contribution, a revert, a late intermediate observation and a ledger longer than
// the eight-entry recent list.
func TestPilotCodeScaleConcurrentRevertAndLateData(t *testing.T) {
	records := newMemoryRecords()
	store := newOKRStore(records)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	ctx := t.Context()
	const direction, tenure, cycle = "dir-slim", "tenure-1", "cycle-slim"
	okrAuthorize(t, store, direction, tenure)

	request := okrCycleRequest(direction, tenure, cycle, okrwire.CycleStatusActive)
	request.Metrics = []okrwire.MetricSpec{
		{
			ID:                "loc",
			DirectionID:       okrwire.DirectionID(direction),
			Title:             "Production Go lines",
			Unit:              "LOC",
			Direction:         okrwire.LowerIsBetter,
			Baseline:          okrFloat(36840),
			Target:            okrFloat(34000),
			DefinitionVersion: "loc-v1",
			MeasurementScope:  "server/internal/assistant/**/*.go",
		},
		{
			ID:                "shells",
			DirectionID:       okrwire.DirectionID(direction),
			Title:             "Legacy protocol shells",
			Unit:              "shells",
			Direction:         okrwire.LowerIsBetter,
			Baseline:          okrFloat(420),
			Target:            okrFloat(300),
			DefinitionVersion: "shell-v1",
			MeasurementScope:  "server/internal/assistant/**/*.go",
		},
	}
	request.Series = []okrwire.MetricSeries{
		{
			ID:              "s_loc",
			MetricID:        "loc",
			EnvFingerprint:  "ci-linux-amd64",
			Role:            okrwire.SeriesPrimary,
			ExpectedCadence: 24 * time.Hour,
			StaleAfter:      48 * time.Hour,
		},
		{
			ID:              "s_shells",
			MetricID:        "shells",
			EnvFingerprint:  "ci-linux-amd64",
			Role:            okrwire.SeriesControl,
			ExpectedCadence: 24 * time.Hour,
			StaleAfter:      48 * time.Hour,
		},
	}
	if _, err := store.saveCycle(ctx, request); err != nil {
		t.Fatal(err)
	}

	changes := []okrwire.Change{
		{ID: "c-self", State: okrwire.StateVerifiedSelf, DirectionID: direction, Order: 11, ParentOrder: uint64Ptr(10), Commit: pilotCommit(11), ParentCommit: pilotCommit(10), SourceRefs: []string{"pr-101"}},
		{ID: "c-other", State: okrwire.StateVerifiedExternal, Order: 12, ParentOrder: uint64Ptr(11), Commit: pilotCommit(12), ParentCommit: pilotCommit(11), SourceRefs: []string{"pr-102"}},
		{ID: "c-revert", State: okrwire.StateVerifiedSelf, DirectionID: direction, Order: 13, ParentOrder: uint64Ptr(12), Commit: pilotCommit(13), ParentCommit: pilotCommit(12), SourceRefs: []string{"pr-103"}, RevertsChangeID: "c-self"},
		{ID: "c-late-a", State: okrwire.StateVerifiedSelf, DirectionID: direction, Order: 14, ParentOrder: uint64Ptr(13), Commit: pilotCommit(14), ParentCommit: pilotCommit(13), SourceRefs: []string{"pr-104"}},
		{ID: "c-late-b", State: okrwire.StateVerifiedExternal, Order: 15, ParentOrder: uint64Ptr(14), Commit: pilotCommit(15), ParentCommit: pilotCommit(14), SourceRefs: []string{"pr-105"}},
	}
	evidence := make([]okrwire.Evidence, 0, len(changes))
	for _, change := range changes {
		change := change
		evidence = append(evidence, okrwire.Evidence{ID: okrwire.EvidenceID(change.ID), Kind: okrwire.EvidenceChange, Change: &change})
	}
	if err := store.recordEvidence(ctx, direction, tenure, cycle, evidence); err != nil {
		t.Fatal(err)
	}

	base := now.Add(-30 * time.Hour)
	ingest := func(order uint64, at time.Time, value float64, id string) okrwire.ArtifactIngestRequest {
		request := codeArtifactRequest(direction, tenure, cycle, id, at, order, value)
		request.CodeScale.Values["s_shells"] = 420 + (value-36840)/10
		return request
	}
	mustIngest := func(req okrwire.ArtifactIngestRequest) okrwire.ArtifactIngestResult {
		t.Helper()
		result, err := store.ingestArtifact(ctx, req)
		if err != nil {
			t.Fatalf("ingest %s: %v", req.ArtifactID, err)
		}
		return result
	}

	mustIngest(ingest(10, base, 36840, "loc-10"))
	mustIngest(ingest(11, now.Add(-20*time.Hour), 34200, "loc-11"))
	mustIngest(ingest(12, now.Add(-19*time.Hour), 35350, "loc-12"))
	mustIngest(ingest(13, now.Add(-18*time.Hour), 37990, "loc-13"))
	mustIngest(ingest(15, now.Add(-17*time.Hour), 37000, "loc-15"))

	state := boardSeries(t, store, direction, tenure, "loc", "s_loc")
	requireOKRFloat(t, "current before late data", state.Current, 37000)
	foundGap := false
	for _, breakpoint := range state.Breakpoints {
		if breakpoint.Reason == okrwire.BreakpointMissingIntermediate {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("jump from order 13 to 15 must remain unverified with a missing-intermediate breakpoint: %+v", state.Breakpoints)
	}

	late := ingest(14, now.Add(-16*time.Hour), 37500, "loc-14")
	mustIngest(late)
	for _, extra := range []struct {
		order uint64
		value float64
	}{{16, 37010}, {17, 37020}, {18, 37030}, {19, 37040}} {
		mustIngest(ingest(extra.order, now.Add(time.Duration(int(extra.order)-31)*time.Hour), extra.value, fmt.Sprintf("loc-%d", extra.order)))
	}

	state = boardSeries(t, store, direction, tenure, "loc", "s_loc")
	requireOKRFloat(t, "current", state.Current, 37040)
	requireOKRFloat(t, "net", state.NetChange, 200)
	requireOKRFloat(t, "self", state.VerifiedSelf, -490)
	requireOKRFloat(t, "external", state.VerifiedExternal, 650)
	requireOKRFloat(t, "unverified", state.Unverified, 40)
	if !state.Conserves() {
		t.Fatalf("reconciliation does not conserve: %+v", state.Reconciliation)
	}
	if len(state.RecentEntries) != okrRecentEntries {
		t.Fatalf("recent entries = %d, want capped %d", len(state.RecentEntries), okrRecentEntries)
	}
	for _, breakpoint := range state.Breakpoints {
		if breakpoint.Reason == okrwire.BreakpointMissingIntermediate {
			t.Fatalf("late order 14 should split the jump and remove the missing-intermediate breakpoint: %+v", state.Breakpoints)
		}
	}
	revertLinked := false
	for _, entry := range state.RecentEntries {
		if entry.RevertsEntryID != "" {
			revertLinked = true
		}
	}
	if !revertLinked {
		t.Fatalf("revert entry was not linked to the original interval: %+v", state.RecentEntries)
	}
	all := requireWindow(t, state, "all", 200, 9)
	requireOKRFloat(t, "all self", all.VerifiedSelf, -490)
	requireOKRFloat(t, "all external", all.VerifiedExternal, 650)
	requireOKRFloat(t, "all unverified", all.Unverified, 40)
	requireWindow(t, state, "24h", 200, 9)
	if state.FreshnessState != okrwire.FreshnessFresh || state.CollectionState != okrwire.CollectionActive {
		t.Fatalf("freshness/collection = %s/%s, want fresh/active", state.FreshnessState, state.CollectionState)
	}
	shellState := boardSeries(t, store, direction, tenure, "shells", "s_shells")
	requireOKRFloat(t, "protocol shells current", shellState.Current, 440)
	requireOKRFloat(t, "protocol shells net", shellState.NetChange, 20)
	if !shellState.Conserves() {
		t.Fatalf("protocol-shell reconciliation does not conserve: %+v", shellState.Reconciliation)
	}

	// A restarted store with the same durable records must replay the artifact receipt without a second write.
	restarted := newOKRStore(records)
	replayed, err := restarted.ingestArtifact(ctx, late)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Replayed || len(replayed.Results) != 2 || !replayed.Results[0].Replayed {
		t.Fatalf("artifact replay = %+v, want replayed results", replayed)
	}
	observations, err := restarted.loadObservations(ctx, direction, tenure, cycle)
	if err != nil {
		t.Fatal(err)
	}
	if len(observations) != 20 {
		t.Fatalf("observations after replay = %d, want 20", len(observations))
	}
	conflict := late
	conflict.CodeScale = &okrwire.CodeScaleReport{FileScope: late.CodeScale.FileScope, Values: map[okrwire.SeriesID]float64{"s_loc": 1}}
	if _, err := restarted.ingestArtifact(ctx, conflict); !errors.Is(err, errOKRConflict) {
		t.Fatalf("same artifact key with different content error = %v, want conflict", err)
	}
}

// TestPilotBenchmarkNoisePersistentBudgetEnvironmentAndOffline covers the volatile P95 pilot.
func TestPilotBenchmarkNoisePersistentBudgetEnvironmentAndOffline(t *testing.T) {
	records := newMemoryRecords()
	store := newOKRStore(records)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	ctx := t.Context()
	const direction, tenure, cycle = "dir-perf", "tenure-1", "cycle-perf"
	okrAuthorize(t, store, direction, tenure)

	request := okrCycleRequest(direction, tenure, cycle, okrwire.CycleStatusActive)
	request.Metrics = []okrwire.MetricSpec{{
		ID:                "p95",
		DirectionID:       okrwire.DirectionID(direction),
		Title:             "Cold start P95",
		Unit:              "ms",
		Statistic:         "P95",
		Direction:         okrwire.LowerIsBetter,
		Baseline:          okrFloat(870),
		Target:            okrFloat(800),
		BudgetLimit:       okrFloat(1000),
		DefinitionVersion: "p95-v1",
		NoisePolicy: okrwire.NoisePolicy{
			AbsoluteThreshold:   30,
			RelativeThreshold:   0.05,
			MinSampleCount:      20,
			ConfirmationWindows: 2,
		},
	}}
	request.Series = []okrwire.MetricSeries{
		{ID: "s-a", MetricID: "p95", EnvFingerprint: "chrome-linux", Role: okrwire.SeriesPrimary, ExpectedCadence: 24 * time.Hour, StaleAfter: 48 * time.Hour},
		{ID: "s-b", MetricID: "p95", EnvFingerprint: "chrome-mac", Role: okrwire.SeriesControl, ExpectedCadence: 24 * time.Hour, StaleAfter: 48 * time.Hour},
	}
	if _, err := store.saveCycle(ctx, request); err != nil {
		t.Fatal(err)
	}

	baseline := benchmarkArtifactRequest(direction, tenure, cycle, "p95-base", "chrome-linux", now.Add(-26*time.Hour), "s-a", 870)
	if _, err := store.ingestArtifact(ctx, baseline); err != nil {
		t.Fatal(err)
	}
	bBefore := boardSeries(t, store, direction, tenure, "p95", "s-b")
	if bBefore.FreshnessState != okrwire.FreshnessMissing || bBefore.CollectionState != okrwire.CollectionOffline {
		t.Fatalf("unmeasured configured series = %s/%s, want missing/offline", bBefore.FreshnessState, bBefore.CollectionState)
	}

	first := benchmarkArtifactRequest(direction, tenure, cycle, "p95-run-1", "chrome-linux", now.Add(-2*time.Hour), "s-a", 1040)
	firstResult, err := store.ingestArtifact(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if firstResult.Results[0].ChangeSignificance != okrwire.SignificancePendingRetest {
		t.Fatalf("single noisy regression = %s, want pending_retest", firstResult.Results[0].ChangeSignificance)
	}
	if firstResult.Results[0].BudgetAnomaly != okrwire.BudgetAnomalyPendingRetest {
		t.Fatalf("single over-budget reading anomaly = %s, want pending_retest", firstResult.Results[0].BudgetAnomaly)
	}
	state := boardSeries(t, store, direction, tenure, "p95", "s-a")
	if state.BudgetStatus != okrwire.BudgetExceeded || state.BudgetAnomaly != okrwire.BudgetAnomalyPendingRetest {
		t.Fatalf("first over-budget state = %s/%s, want exceeded/pending", state.BudgetStatus, state.BudgetAnomaly)
	}

	second := benchmarkArtifactRequest(direction, tenure, cycle, "p95-run-2", "chrome-linux", now.Add(-time.Hour), "s-a", 1050)
	if _, err := store.ingestArtifact(ctx, second); err != nil {
		t.Fatal(err)
	}
	state = boardSeries(t, store, direction, tenure, "p95", "s-a")
	if state.ChangeSignificance != okrwire.SignificanceConfirmedChange || state.Noise.ConsecutiveWindows < 2 {
		t.Fatalf("confirmed regression = %s (%d windows), want confirmed with >=2", state.ChangeSignificance, state.Noise.ConsecutiveWindows)
	}
	if state.BudgetAnomaly != okrwire.BudgetAnomalyPersistentExceeded {
		t.Fatalf("confirmed budget anomaly = %s, want persistent_exceeded", state.BudgetAnomaly)
	}

	otherEnv := benchmarkArtifactRequest(direction, tenure, cycle, "p95-mac", "chrome-mac", now.Add(-90*time.Minute), "s-b", 1200)
	if _, err := store.ingestArtifact(ctx, otherEnv); err != nil {
		t.Fatal(err)
	}
	stateA := boardSeries(t, store, direction, tenure, "p95", "s-a")
	requireOKRFloat(t, "environment A current", stateA.Current, 1050)
	stateB := boardSeries(t, store, direction, tenure, "p95", "s-b")
	requireOKRFloat(t, "environment B current", stateB.Current, 1200)
	wrongEnv := benchmarkArtifactRequest(direction, tenure, cycle, "p95-wrong-env", "chrome-mac", now.Add(-30*time.Minute), "s-a", 900)
	if _, err := store.ingestArtifact(ctx, wrongEnv); !errors.Is(err, errOKRInvalid) {
		t.Fatalf("wrong environment error = %v, want invalid", err)
	}

	page, err := store.history(ctx, direction, tenure, cycle, "s-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) == 0 {
		t.Fatal("selected-series history has no entries")
	}
	allObservations, err := store.loadObservations(ctx, direction, tenure, cycle)
	if err != nil {
		t.Fatal(err)
	}
	seriesAObservations := map[okrwire.ObservationID]bool{}
	for _, observation := range allObservations {
		if observation.SeriesID == "s-a" {
			seriesAObservations[observation.ID] = true
		}
	}
	for _, entry := range page.Entries {
		if !seriesAObservations[entry.ToObsID] {
			t.Fatalf("series-filtered history leaked entry %+v from another series", entry)
		}
	}

	recovery := benchmarkArtifactRequest(direction, tenure, cycle, "p95-recovery", "chrome-linux", now.Add(-30*time.Minute), "s-a", 890)
	if _, err := store.ingestArtifact(ctx, recovery); err != nil {
		t.Fatal(err)
	}
	state = boardSeries(t, store, direction, tenure, "p95", "s-a")
	requireOKRFloat(t, "recovered current", state.Current, 890)
	if state.BudgetStatus != okrwire.BudgetWithin || state.BudgetAnomaly != okrwire.BudgetAnomalyNone {
		t.Fatalf("recovery budget = %s/%s, want within/none", state.BudgetStatus, state.BudgetAnomaly)
	}
	if state.ChangeSignificance != okrwire.SignificanceNormalJitter {
		t.Fatalf("recovered significance = %s, want normal_jitter", state.ChangeSignificance)
	}
	lastMeasured := recovery.MeasuredAt

	now = now.Add(73 * time.Hour)
	state = boardSeries(t, store, direction, tenure, "p95", "s-a")
	if state.FreshnessState != okrwire.FreshnessStale || state.CollectionState != okrwire.CollectionOffline {
		t.Fatalf("expired collector = %s/%s, want stale/offline", state.FreshnessState, state.CollectionState)
	}
	if !state.LastMeasuredAt.Equal(lastMeasured) {
		t.Fatalf("last_measured_at = %s, want real observation time %s (updated_at is %s)", state.LastMeasuredAt, lastMeasured, state.UpdatedAt)
	}
	if state.BudgetStatus != okrwire.BudgetWithin || state.TargetStatus != okrwire.TargetNotAchieved {
		t.Fatalf("staleness changed business progress: budget=%s target=%s", state.BudgetStatus, state.TargetStatus)
	}

	restarted := newOKRStore(records)
	restarted.now = func() time.Time { return now }
	if _, err := restarted.ingestArtifact(ctx, recovery); err != nil {
		t.Fatal(err)
	}
	state = boardSeries(t, restarted, direction, tenure, "p95", "s-a")
	if state.FreshnessState != okrwire.FreshnessStale {
		t.Fatalf("replayed old measurement changed freshness to %s, want stale", state.FreshnessState)
	}
	fresh := benchmarkArtifactRequest(direction, tenure, cycle, "p95-recovered-collector", "chrome-linux", now, "s-a", 880)
	if _, err := restarted.ingestArtifact(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	state = boardSeries(t, restarted, direction, tenure, "p95", "s-a")
	if state.FreshnessState != okrwire.FreshnessFresh || state.CollectionState != okrwire.CollectionActive {
		t.Fatalf("recovered collector = %s/%s, want fresh/active", state.FreshnessState, state.CollectionState)
	}
}

func TestOKRArtifactHTTPRouteReplaysAndConflicts(t *testing.T) {
	records := newMemoryRecords()
	store := newOKRStore(records)
	ctx := t.Context()
	const direction, tenure, cycle = "dir-http", "tenure-1", "cycle-http"
	okrAuthorize(t, store, direction, tenure)
	if _, err := store.saveCycle(ctx, okrCycleRequest(direction, tenure, cycle, okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}
	request := codeArtifactRequest(direction, tenure, cycle, "http-artifact", time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), 1, 100)
	request.CodeScale.Values = map[okrwire.SeriesID]float64{"primary": 100}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	h := newOKRAPIHost(t, records)
	path := modapi.TaskWorkspacePath + "/okr/directions/" + direction + "/artifacts"
	response := okrHTTP(t, h, http.MethodPost, path, string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("artifact ingest = %d %s", response.Code, response.Body.String())
	}
	var first okrwire.ArtifactIngestResult
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || len(first.Results) != 1 {
		t.Fatalf("artifact response = %s, err %v", response.Body.String(), err)
	}
	response = okrHTTP(t, h, http.MethodPost, path, string(body))
	if response.Code != http.StatusOK {
		t.Fatalf("artifact replay = %d %s", response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || !first.Replayed {
		t.Fatalf("artifact replay body = %s, err %v", response.Body.String(), err)
	}

	request.CodeScale.Values = map[okrwire.SeriesID]float64{"primary": 99}
	changed, _ := json.Marshal(request)
	response = okrHTTP(t, h, http.MethodPost, path, string(changed))
	if response.Code != http.StatusConflict {
		t.Fatalf("changed artifact = %d %s, want 409", response.Code, response.Body.String())
	}
}

func TestOKRWindowSummariesUseCompleteLedgerAndRejectTimedEventTails(t *testing.T) {
	base := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	at := func(day int, hour int) time.Time {
		return time.Date(2026, 1, day, hour, 0, 0, 0, time.UTC)
	}
	entries := []okrwire.AttributionEntry{
		{ID: "e1", Delta: -10, State: okrwire.StateVerifiedSelf, ToMeasuredAt: at(31, 10)},
		{ID: "e2", Delta: 5, State: okrwire.StateVerifiedExternal, ToMeasuredAt: at(29, 10)},
		{ID: "e3", Delta: 7, State: okrwire.StateUnverified, ToMeasuredAt: at(10, 10)},
		{ID: "e4", Delta: 20, State: okrwire.StateUnverified, ToMeasuredAt: time.Date(2025, 12, 1, 10, 0, 0, 0, time.UTC)},
	}
	hasTimestamps, windows := okrWindowSummaries(entries, at(31, 10), base)
	if !hasTimestamps {
		t.Fatal("complete timestamped ledger should report timestamps")
	}
	byName := map[string]okrwire.WindowSummary{}
	for _, window := range windows {
		byName[window.Window] = window
	}
	if got := byName["24h"]; got.NetChange != -10 || got.EventCount != 1 {
		t.Fatalf("24h = %+v, want -10/1", got)
	}
	if got := byName["7d"]; got.NetChange != -5 || got.EventCount != 2 || got.VerifiedSelf != -10 || got.VerifiedExternal != 5 {
		t.Fatalf("7d = %+v, want -5/2 with attribution", got)
	}
	if got := byName["30d"]; got.NetChange != 2 || got.EventCount != 3 {
		t.Fatalf("30d = %+v, want 2/3", got)
	}
	if got := byName["all"]; got.NetChange != 22 || got.EventCount != 4 {
		t.Fatalf("all = %+v, want 22/4", got)
	}

	entries[1].ToMeasuredAt = time.Time{}
	hasTimestamps, windows = okrWindowSummaries(entries, at(31, 10), base)
	if hasTimestamps {
		t.Fatal("ledger with a missing interval timestamp must not claim timed windows")
	}
	for _, window := range windows {
		if window.Window == "all" {
			if !window.Available || window.NetChange != 22 {
				t.Fatalf("all window should remain available: %+v", window)
			}
			continue
		}
		if window.Available || window.HasTimestamps || window.NetChange != 0 || window.EventCount != 0 {
			t.Fatalf("timed window %s must be explicitly unavailable: %+v", window.Window, window)
		}
	}
}
