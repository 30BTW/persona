package main

import "math"

const (
	RuntimeCodex       = "Codex"
	RuntimeClaudeCode  = "Claude Code"
	RuntimeAntigravity = "Antigravity"

	UnknownLabel = "unknown"

	MaxIntervalMs = 600_000
	MaxCounterVal = 1_000_000_000_000
	MaxLineBytes  = 16 << 20
	MaxReplyBytes = 440 * 1024
	DefaultChunk  = 128 << 20
	DefaultBudget = 384 << 20
	RetentionDays = 30
)

var KnownRuntimes = []string{
	RuntimeCodex,
	RuntimeClaudeCode,
	RuntimeAntigravity,
}

// Counters holds the derived numeric telemetry counters for a single fact or aggregated row.
// No raw prompts, transcripts, session IDs, or file paths are ever stored here.
type Counters struct {
	Steps          int64 `json:"steps"`
	OutN           int64 `json:"out_n"`
	Out            int64 `json:"out"`
	ReasonN        int64 `json:"reason_n"`
	Active         int64 `json:"active"`
	Reason         int64 `json:"reason"`
	Long4          int64 `json:"long4"`
	Long8          int64 `json:"long8"`
	VisibleN       int64 `json:"visible_n"`
	Visible        int64 `json:"visible"`
	ToolN          int64 `json:"tool_n"`
	ToolSteps      int64 `json:"tool_steps"`
	Tools          int64 `json:"tools"`
	Multi          int64 `json:"multi"`
	TimedMulti     int64 `json:"timed_multi"`
	Overlap        int64 `json:"overlap"`
	Peak           int64 `json:"peak"`
	EstimateN      int64 `json:"estimate_n"`
	EstimateTokens int64 `json:"estimate_tokens"`
	EstimateMs     int64 `json:"estimate_ms"`
	TTFTN          int64 `json:"ttft_n"`
	TTFTMs         int64 `json:"ttft_ms"`
}

// Valid reports whether all counters are within [0, MaxCounterVal].
func (c Counters) Valid() bool {
	vals := [22]int64{
		c.Steps, c.OutN, c.Out, c.ReasonN, c.Active, c.Reason, c.Long4, c.Long8,
		c.VisibleN, c.Visible, c.ToolN, c.ToolSteps, c.Tools, c.Multi, c.TimedMulti,
		c.Overlap, c.Peak, c.EstimateN, c.EstimateTokens, c.EstimateMs, c.TTFTN, c.TTFTMs,
	}
	for _, v := range vals {
		if v < 0 || v > MaxCounterVal {
			return false
		}
	}
	return true
}

func satAddCounter(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	sum := a + b
	if sum > MaxCounterVal {
		return MaxCounterVal
	}
	if sum < -MaxCounterVal {
		return -MaxCounterVal
	}
	return sum
}

// Add accumulates other into c with saturating sums capped at MaxCounterVal (Peak takes max).
func (c *Counters) Add(other Counters) {
	c.Steps = satAddCounter(c.Steps, other.Steps)
	c.OutN = satAddCounter(c.OutN, other.OutN)
	c.Out = satAddCounter(c.Out, other.Out)
	c.ReasonN = satAddCounter(c.ReasonN, other.ReasonN)
	c.Active = satAddCounter(c.Active, other.Active)
	c.Reason = satAddCounter(c.Reason, other.Reason)
	c.Long4 = satAddCounter(c.Long4, other.Long4)
	c.Long8 = satAddCounter(c.Long8, other.Long8)
	c.VisibleN = satAddCounter(c.VisibleN, other.VisibleN)
	c.Visible = satAddCounter(c.Visible, other.Visible)
	c.ToolN = satAddCounter(c.ToolN, other.ToolN)
	c.ToolSteps = satAddCounter(c.ToolSteps, other.ToolSteps)
	c.Tools = satAddCounter(c.Tools, other.Tools)
	c.Multi = satAddCounter(c.Multi, other.Multi)
	c.TimedMulti = satAddCounter(c.TimedMulti, other.TimedMulti)
	c.Overlap = satAddCounter(c.Overlap, other.Overlap)
	if other.Peak > c.Peak {
		c.Peak = other.Peak
	}
	c.EstimateN = satAddCounter(c.EstimateN, other.EstimateN)
	c.EstimateTokens = satAddCounter(c.EstimateTokens, other.EstimateTokens)
	c.EstimateMs = satAddCounter(c.EstimateMs, other.EstimateMs)
	c.TTFTN = satAddCounter(c.TTFTN, other.TTFTN)
	c.TTFTMs = satAddCounter(c.TTFTMs, other.TTFTMs)
}

// AggRow is one aggregated (date, runtime, model, effort) telemetry row returned to the Hub and UI.
type AggRow struct {
	Date    string `json:"date"`
	Runtime string `json:"runtime"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Counters
}

// SourceInfo summarizes scan freshness for one runtime without exposing file paths.
type SourceInfo struct {
	Runtime string `json:"runtime"`
	Files   int64  `json:"files"`
	LastAt  string `json:"last_at,omitempty"`
}

// MachineSummary reports per-computer sync status in the merged Hub snapshot.
type MachineSummary struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	SyncedAt string `json:"synced_at,omitempty"`
	Partial  bool   `json:"partial,omitempty"`
	Errors   int64  `json:"errors,omitempty"`
}

// Snapshot is the derived read-only payload exchanged between nodes, Hub, and the Web UI.
type Snapshot struct {
	Version            int              `json:"version"`
	GeneratedAt        string           `json:"generated_at"`
	Today              string           `json:"today"`
	Zone               string           `json:"zone"`
	Days               int              `json:"days"`
	Partial            bool             `json:"partial"`
	Errors             int64            `json:"errors"`
	ConfiguredMachines int              `json:"configured_machines,omitempty"`
	Machines           []MachineSummary `json:"machines,omitempty"`
	Sources            []SourceInfo     `json:"sources"`
	Rows               []AggRow         `json:"rows"`
}

// EmitFunc receives one upserted fact from a runtime parser.
type EmitFunc func(eventKey string, atMs int64, model, effort string, c Counters)

// ParserFunc decodes one JSONL object and emits zero or more facts.
type ParserFunc func(rec map[string]any, state map[string]any, emit EmitFunc)
