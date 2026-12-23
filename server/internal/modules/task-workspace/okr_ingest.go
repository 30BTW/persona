package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	okrArtifactMaxMeasurements = 16
	okrArtifactIDMaxLength     = 160
	okrArtifactSourceMaxLength = 1024
	okrArtifactScopeMaxLength  = 512
)

type okrArtifactReading struct {
	seriesID    okrwire.SeriesID
	value       float64
	statistic   string
	observation okrwire.Observation
}

func okrArtifactFingerprint(cycleID string, request okrwire.ArtifactIngestRequest) (string, error) {
	request.MeasuredAt = request.MeasuredAt.UTC()
	request.MainCommit = strings.ToLower(request.MainCommit)
	request.BaseCommit = strings.ToLower(request.BaseCommit)
	raw, err := json.Marshal(struct {
		CycleID string                        `json:"cycle_id"`
		Request okrwire.ArtifactIngestRequest `json:"request"`
	}{CycleID: cycleID, Request: request})
	if err != nil {
		return "", okrInvalidf("encode artifact identity: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func okrValidCommit(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func okrArtifactSeries(snapshot okrwire.CycleSnapshot, seriesID okrwire.SeriesID) (okrwire.MetricSeries, okrwire.MetricSpec, error) {
	for _, series := range snapshot.Series {
		if series.ID == seriesID {
			metric, err := okrMetric(snapshot, series)
			return series, metric, err
		}
	}
	return okrwire.MetricSeries{}, okrwire.MetricSpec{}, okrInvalidf("unknown series %q in cycle %q", seriesID, snapshot.Cycle.ID)
}

func okrArtifactStatisticMatches(metric okrwire.MetricSpec, expected string) bool {
	configured := strings.ToLower(strings.TrimSpace(metric.Statistic))
	if configured == "" {
		return true
	}
	return strings.Contains(configured, expected)
}

// prepareArtifactReadings validates the typed report against the cycle definitions and turns each value into a
// verified observation. No delta, self/other attribution or branch estimate is accepted from the producer.
func okrPrepareArtifactReadings(snapshot okrwire.CycleSnapshot, request okrwire.ArtifactIngestRequest) ([]okrArtifactReading, error) {
	if request.ArtifactID == "" || len(string(request.ArtifactID)) > okrArtifactIDMaxLength {
		return nil, okrInvalidf("artifact_id is required and must be at most %d characters", okrArtifactIDMaxLength)
	}
	if request.SourceRef == "" || len(request.SourceRef) > okrArtifactSourceMaxLength {
		return nil, okrInvalidf("source_ref is required and must be at most %d characters", okrArtifactSourceMaxLength)
	}
	if request.MeasuredAt.IsZero() {
		return nil, okrInvalidf("artifact measured_at is required")
	}
	if request.MainCommit != "" && !okrValidCommit(request.MainCommit) {
		return nil, okrInvalidf("main_commit must be a full lowercase or uppercase hexadecimal commit id")
	}
	if request.BaseCommit != "" && !okrValidCommit(request.BaseCommit) {
		return nil, okrInvalidf("base_commit must be a full lowercase or uppercase hexadecimal commit id")
	}
	readings := make([]okrArtifactReading, 0)
	switch request.Kind {
	case okrwire.ArtifactCodeScaleReport:
		if request.CodeScale == nil || request.Benchmark != nil {
			return nil, okrInvalidf("code_scale_report requires exactly the code_scale payload")
		}
		if request.MainCommit == "" || request.BaseCommit == "" {
			return nil, okrInvalidf("code scale artifacts require both main_commit and base_commit")
		}
		if request.MainCommit == request.BaseCommit {
			return nil, okrInvalidf("code scale artifact commit range must contain two distinct commits")
		}
		scope := request.CodeScale.FileScope
		if scope == "" || len(scope) > okrArtifactScopeMaxLength {
			return nil, okrInvalidf("code scale file_scope is required and must be at most %d characters", okrArtifactScopeMaxLength)
		}
		for seriesID, value := range request.CodeScale.Values {
			readings = append(readings, okrArtifactReading{seriesID: seriesID, value: value})
		}
	case okrwire.ArtifactBenchmarkReport:
		if request.Benchmark == nil || request.CodeScale != nil {
			return nil, okrInvalidf("benchmark_report requires exactly the benchmark payload")
		}
		report := request.Benchmark
		if report.EnvFingerprint == "" {
			return nil, okrInvalidf("benchmark env_fingerprint is required")
		}
		if report.SampleCount <= 0 {
			return nil, okrInvalidf("benchmark sample_count must be positive")
		}
		if report.Dispersion != nil && (!isFiniteNumber(*report.Dispersion) || *report.Dispersion < 0) {
			return nil, okrInvalidf("benchmark dispersion must be finite and non-negative")
		}
		for seriesID, value := range report.P50 {
			readings = append(readings, okrArtifactReading{seriesID: seriesID, value: value, statistic: "p50"})
		}
		for seriesID, value := range report.P95 {
			readings = append(readings, okrArtifactReading{seriesID: seriesID, value: value, statistic: "p95"})
		}
	default:
		return nil, okrInvalidf("unsupported artifact kind %q", request.Kind)
	}

	if len(readings) == 0 {
		return nil, okrInvalidf("artifact contains no measurements")
	}
	if len(readings) > okrArtifactMaxMeasurements {
		return nil, okrInvalidf("artifact contains %d measurements; the limit is %d", len(readings), okrArtifactMaxMeasurements)
	}
	sort.Slice(readings, func(i, j int) bool { return readings[i].seriesID < readings[j].seriesID })
	seen := make(map[okrwire.SeriesID]bool, len(readings))
	for i := range readings {
		reading := &readings[i]
		if seen[reading.seriesID] {
			return nil, okrInvalidf("series %q appears more than once in one artifact", reading.seriesID)
		}
		seen[reading.seriesID] = true
		if !isFiniteNumber(reading.value) {
			return nil, okrInvalidf("measurement for series %q must be finite", reading.seriesID)
		}
		series, metric, err := okrArtifactSeries(snapshot, reading.seriesID)
		if err != nil {
			return nil, err
		}
		if request.DefinitionVersion != "" && metric.DefinitionVersion != request.DefinitionVersion {
			return nil, okrInvalidf("series %q definition version does not match the artifact", reading.seriesID)
		}
		if reading.statistic != "" && !okrArtifactStatisticMatches(metric, reading.statistic) {
			return nil, okrInvalidf("series %q statistic %q cannot accept a %q reading", reading.seriesID, metric.Statistic, reading.statistic)
		}
		if request.Kind == okrwire.ArtifactBenchmarkReport {
			if request.Benchmark.EnvFingerprint != series.EnvFingerprint {
				return nil, okrInvalidf("artifact environment %q does not match series %q environment %q", request.Benchmark.EnvFingerprint, series.ID, series.EnvFingerprint)
			}
		}
		if request.Kind == okrwire.ArtifactCodeScaleReport && metric.MeasurementScope != "" && metric.MeasurementScope != request.CodeScale.FileScope {
			return nil, okrInvalidf("artifact file scope does not match metric %q measurement_scope", metric.ID)
		}

		observation := okrwire.Observation{
			ID:                okrwire.ObservationID("artifact-" + okrIDHash(string(request.ArtifactID)+"\x00"+string(reading.seriesID))),
			SeriesID:          series.ID,
			Value:             reading.value,
			MeasuredAt:        request.MeasuredAt.UTC(),
			MainCommit:        request.MainCommit,
			BaseCommit:        request.BaseCommit,
			MainlineOrder:     request.MainlineOrder,
			IdempotencyKey:    "artifact:" + string(request.ArtifactID) + ":" + string(series.ID),
			Quality:           okrwire.QualityVerified,
			DefinitionVersion: metric.DefinitionVersion,
			ArtifactRef:       request.SourceRef,
			ArtifactKind:      request.Kind,
		}
		if request.Kind == okrwire.ArtifactBenchmarkReport {
			observation.EnvFingerprint = request.Benchmark.EnvFingerprint
			observation.SampleCount = request.Benchmark.SampleCount
			observation.Dispersion = request.Benchmark.Dispersion
		} else {
			observation.EnvFingerprint = series.EnvFingerprint
			observation.MeasurementScope = request.CodeScale.FileScope
		}
		if err := observation.Validate(); err != nil {
			return nil, okrInvalidf("%v", err)
		}
		reading.observation = observation
	}
	return readings, nil
}

func isFiniteNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// ingestArtifact atomically persists all observations from one report, its durable idempotency receipt and the
// recomputed rollups. A retry after a restart therefore cannot settle the same artifact twice.
func (s *okrStore) ingestArtifact(ctx context.Context, in okrwire.ArtifactIngestRequest) (okrwire.ArtifactIngestResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.ArtifactIngestResult{}, err
	}
	direction := string(in.DirectionID)
	if direction == "" {
		return okrwire.ArtifactIngestResult{}, okrInvalidf("direction id is required")
	}
	cycleID := string(in.CycleID)
	if cycleID == "" {
		return okrwire.ArtifactIngestResult{}, okrInvalidf("cycle id is required")
	}
	tenure, err := s.resolveTenure(ctx, direction, string(in.TenureID))
	if err != nil {
		return okrwire.ArtifactIngestResult{}, err
	}
	in.MeasuredAt = in.MeasuredAt.UTC()
	in.MainCommit = strings.ToLower(in.MainCommit)
	in.BaseCommit = strings.ToLower(in.BaseCommit)
	idempotencyKey := in.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = string(in.ArtifactID)
	}
	in.IdempotencyKey = idempotencyKey
	fingerprint, err := okrArtifactFingerprint(cycleID, in)
	if err != nil {
		return okrwire.ArtifactIngestResult{}, err
	}
	if len(idempotencyKey) > 256 {
		return okrwire.ArtifactIngestResult{}, okrInvalidf("idempotency_key must be at most 256 characters")
	}
	receiptKey := okrReceiptKey(direction, tenure, "artifact:"+idempotencyKey)

	for attempt := 0; attempt < 3; attempt++ {
		receiptRecord, err := s.get(ctx, okrStateCollection, receiptKey)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		if receiptRecord != nil {
			receipt, err := okrDecode[okrObservationReceipt](receiptRecord)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			if receipt.Artifact == nil {
				return okrwire.ArtifactIngestResult{}, okrConflictf("idempotency key %q was already used by a different request kind", idempotencyKey)
			}
			if receipt.Fingerprint != fingerprint {
				return okrwire.ArtifactIngestResult{}, okrConflictf("idempotency key %q was reused with different artifact content", idempotencyKey)
			}
			result := *receipt.Artifact
			result.Replayed = true
			for i := range result.Results {
				result.Results[i].Replayed = true
			}
			return result, nil
		}

		permissions, _, err := s.controls(ctx, direction, tenure)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		if !permissions.CollectionAuthorized {
			return okrwire.ArtifactIngestResult{}, fmt.Errorf("%w: collection authorization is required before importing artifacts", errOKRForbidden)
		}
		snapshot, _, err := s.cycle(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		if snapshot.Cycle.ID == "" {
			return okrwire.ArtifactIngestResult{}, okrNotFoundf("cycle %q does not exist", cycleID)
		}
		if snapshot.Cycle.Status == okrwire.CycleStatusCompleted || snapshot.Cycle.Status == okrwire.CycleStatusArchived {
			return okrwire.ArtifactIngestResult{}, okrConflictf("cycle %q is closed for new observations", cycleID)
		}
		readings, err := okrPrepareArtifactReadings(snapshot, in)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		existing, err := s.loadObservations(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		for _, reading := range readings {
			if reading.observation.MeasurementScope == "" {
				continue
			}
			for _, previous := range existing {
				if previous.SeriesID == reading.seriesID && previous.MeasurementScope != "" && previous.MeasurementScope != reading.observation.MeasurementScope {
					return okrwire.ArtifactIngestResult{}, okrInvalidf("series %q file scope changed from %q to %q; create a new series for a definition migration", reading.seriesID, previous.MeasurementScope, reading.observation.MeasurementScope)
				}
			}
		}
		changes, err := s.loadChanges(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		allObservations := append([]okrwire.Observation(nil), existing...)
		for _, reading := range readings {
			allObservations = append(allObservations, reading.observation)
		}
		now := s.now().UTC()
		results := make([]okrwire.ObservationWriteResult, 0, len(readings))
		states := make(map[okrwire.SeriesID]okrwire.SeriesState, len(readings))
		for _, reading := range readings {
			if _, done := states[reading.seriesID]; done {
				continue
			}
			series, _, err := okrArtifactSeries(snapshot, reading.seriesID)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			state, err := s.reconcileSeries(snapshot, series, allObservations, changes, now)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			states[series.ID] = state
		}
		for _, reading := range readings {
			state := states[reading.seriesID]
			results = append(results, okrwire.ObservationWriteResult{
				ObservationID:  reading.observation.ID,
				SeriesID:       reading.seriesID,
				Reconciliation: state.Reconciliation,
				Noise:          state.Noise,
			})
		}
		result := okrwire.ArtifactIngestResult{ArtifactID: in.ArtifactID, Results: results}
		receiptData, err := okrEncode(okrObservationReceipt{Fingerprint: fingerprint, Artifact: &result})
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		ops := make([]modapi.RecordOperation, 0, len(readings)+len(states)+1)
		receiptOp := modapi.RecordOperation{
			Op:         modapi.RecordOpPut,
			Collection: modapi.RecordCollection(okrStateCollection),
			Key:        okrKey(receiptKey),
			Expected:   0,
			SortKey:    []byte("q/" + okrIDHash(direction) + "/" + okrIDHash(tenure)),
			Data:       receiptData,
		}
		ops = append(ops, receiptOp)
		for _, reading := range readings {
			op, err := okrPut(okrObservationCollection,
				okrObservationKey(direction, tenure, cycleID, string(reading.observation.ID)), 0,
				okrObservationSortKey(direction, tenure, cycleID, reading.observation), reading.observation)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			ops = append(ops, op)
		}
		revisions, err := s.rollupRevisions(ctx, direction, tenure, cycleID)
		if err != nil {
			return okrwire.ArtifactIngestResult{}, err
		}
		for seriesID, state := range states {
			op, err := okrPut(okrRollupCollection, okrRollupKey(direction, tenure, cycleID, string(seriesID)), revisions[seriesID], okrRollupSortKey(direction, tenure, cycleID, string(seriesID)), state)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			ops = append(ops, op)
		}
		if err := s.commit(ctx, ops); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return okrwire.ArtifactIngestResult{}, err
		}
		return result, nil
	}
	return okrwire.ArtifactIngestResult{}, okrConflictf("concurrent artifact update; retry with the same idempotency key")
}
