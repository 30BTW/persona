package acceptance

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// VisualEvidence carries structured visual acceptance artifacts for a needs_user decision.
type VisualEvidence struct {
	Screenshots []VisualScreenshot   `json:"screenshots,omitempty"`
	Metrics     []VisualMetricRow    `json:"metrics,omitempty"`
	Links       []proto.TodoCardLink `json:"links,omitempty"`
}

// VisualScreenshot is one visual capture attached to a decision.
// ImgKey renders directly as a Feishu Card JSON 2.0 img element inside the collapsed panel;
// Path triggers a bounded, fail-open upload to Feishu before card send; PreviewURL serves as
// both an optional web preview link and the graceful fallback link when upload is unavailable.
// Rejection policy/path hygiene live in internal/assistant/visualevidence (#28548).
type VisualScreenshot struct {
	Label       string `json:"label,omitempty"`
	Caption     string `json:"caption,omitempty"`
	ImgKey      string `json:"img_key,omitempty"`
	Path        string `json:"path,omitempty"`
	MachineID   string `json:"machine_id,omitempty"`
	PreviewURL  string `json:"preview_url,omitempty"`
	UploadError string `json:"upload_error,omitempty"`
	// TodoImage is the to-do image id to read from private storage and upload. It is persisted with
	// the manager's private acceptance book for retries, but task_review validation drops it and the
	// client view omits it; readTodoImageScreenshot requires the id on this to-do. The card carries
	// only the resulting Feishu img_key or a text label, never the id as a local path.
	TodoImage string `json:"todo_image,omitempty"`
	// EvidenceID references a pending task-scoped import (todo_evidence_add). It is accepted
	// only from the review tool and only for the same task; committed bytes use the ask time
	// and screenshot position, so this id never becomes a client path or URL.
	EvidenceID string `json:"evidence_id,omitempty"`
	// Bytes validated by this review's preflight, reused by the immediate card send. Never
	// serialized: a restart retries from durable ask/review state or the legacy source.
	preflightName string
	preflightData []byte
}

// WithPreflight is ss with the bytes its review's preflight read as name.
func (ss VisualScreenshot) WithPreflight(name string, data []byte) VisualScreenshot {
	ss.preflightName, ss.preflightData = name, data
	return ss
}

// Preflight is what WithPreflight kept (no data: nothing).
func (ss VisualScreenshot) Preflight() (name string, data []byte) {
	return ss.preflightName, ss.preflightData
}

// VisualMetricRow is one before/after verification metric comparison row.
type VisualMetricRow struct {
	Metric string `json:"metric"`
	Before string `json:"before"`
	After  string `json:"after"`
	Delta  string `json:"delta,omitempty"`
	Status string `json:"status,omitempty"`
}

// HasAny reports whether ve carries at least one screenshot, metric comparison row, or valid link.
func (ve *VisualEvidence) HasAny() bool {
	if ve == nil {
		return false
	}
	return len(ve.Screenshots) > 0 || len(ve.Metrics) > 0 || len(ve.Links) > 0
}

// Clone returns a deep copy of ve (nil when ve is nil).
func (ve *VisualEvidence) Clone() *VisualEvidence {
	if ve == nil {
		return nil
	}
	cp := &VisualEvidence{}
	if len(ve.Screenshots) > 0 {
		cp.Screenshots = append([]VisualScreenshot(nil), ve.Screenshots...)
	}
	if len(ve.Metrics) > 0 {
		cp.Metrics = append([]VisualMetricRow(nil), ve.Metrics...)
	}
	if len(ve.Links) > 0 {
		cp.Links = append([]proto.TodoCardLink(nil), ve.Links...)
	}
	return cp
}

// PolicyText returns all user-visible text carried by ve for exitPolicy / redaction checks.
func (ve *VisualEvidence) PolicyText() string {
	if !ve.HasAny() {
		return ""
	}
	var parts []string
	for _, ss := range ve.Screenshots {
		if ss.Label != "" {
			parts = append(parts, ss.Label)
		}
		if ss.Caption != "" {
			parts = append(parts, ss.Caption)
		}
		if ss.PreviewURL != "" {
			parts = append(parts, ss.PreviewURL)
		}
	}
	for _, m := range ve.Metrics {
		parts = append(parts, m.Metric, m.Before, m.After, m.Delta)
	}
	for _, lk := range ve.Links {
		parts = append(parts, lk.Label, lk.URL)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}
