package okrwire

import "time"

// ArtifactID is the stable producer identity of one structured report.
type ArtifactID string

// ArtifactKind identifies a deterministic, structured measurement report produced outside the Hub. It deliberately
// has no shell command, script or arbitrary payload: the Hub accepts only the typed fields below.
type ArtifactKind string

const (
	// ArtifactCodeScaleReport is a source-code size report tied to a mainline commit range and file scope.
	ArtifactCodeScaleReport ArtifactKind = "code_scale_report"
	// ArtifactBenchmarkReport is a repeated performance benchmark with one environment fingerprint and P50/P95
	// readings. Quantiles from separate runs stay separate; the server never averages P95 values into a new P95.
	ArtifactBenchmarkReport ArtifactKind = "benchmark_report"
)

// ArtifactIngestRequest imports one verified build or benchmark artifact. The producer submits facts only; the
// server derives observation IDs, trust, reconciliation, windows and attribution. There is no self/delta field.
//
// MeasuredAt is required for artifacts so timed windows remain meaningful even when MainlineOrder is present.
// SourceRef is the report's human-readable or canonical artifact reference. Code reports additionally require the
// mainline commit range and file scope; benchmark reports require a matching environment and a positive sample count.
type ArtifactIngestRequest struct {
	DirectionID    DirectionID  `json:"direction_id,omitempty"`
	TenureID       TenureID     `json:"tenure_id,omitempty"`
	CycleID        CycleID      `json:"cycle_id"`
	ArtifactID     ArtifactID   `json:"artifact_id"`
	IdempotencyKey string       `json:"idempotency_key,omitempty"`
	SourceRef      string       `json:"source_ref"`
	Kind           ArtifactKind `json:"kind"`
	MeasuredAt     time.Time    `json:"measured_at"`
	MainCommit     string       `json:"main_commit,omitempty"`
	BaseCommit     string       `json:"base_commit,omitempty"`
	MainlineOrder  *uint64      `json:"mainline_order,omitempty"`
	// DefinitionVersion, when supplied, must equal each target metric's current definition version.
	DefinitionVersion string           `json:"definition_version,omitempty"`
	CodeScale         *CodeScaleReport `json:"code_scale,omitempty"`
	Benchmark         *BenchmarkReport `json:"benchmark,omitempty"`
}

// CodeScaleReport carries deterministic size readings keyed by target series ID. Values are raw counts in the
// metric's configured unit (lines, protocol shells, dependencies, and so on), never a claimed contribution.
type CodeScaleReport struct {
	FileScope string               `json:"file_scope"`
	Values    map[SeriesID]float64 `json:"values"`
}

// BenchmarkReport carries repeated-run quantile readings keyed by target series ID. A P50 map and a P95 map may
// target different series, but one series may appear only once. The same environment fingerprint and sample count
// apply to every reading in the report.
type BenchmarkReport struct {
	EnvFingerprint string               `json:"env_fingerprint"`
	SampleCount    int                  `json:"sample_count"`
	Dispersion     *float64             `json:"dispersion,omitempty"`
	P50            map[SeriesID]float64 `json:"p50,omitempty"`
	P95            map[SeriesID]float64 `json:"p95,omitempty"`
}

// ArtifactIngestResult returns each persisted observation's authoritative reconciliation. Replayed is true when
// the durable artifact idempotency receipt answered an identical retry.
type ArtifactIngestResult struct {
	ArtifactID ArtifactID               `json:"artifact_id"`
	Replayed   bool                     `json:"replayed,omitempty"`
	Results    []ObservationWriteResult `json:"results"`
}
