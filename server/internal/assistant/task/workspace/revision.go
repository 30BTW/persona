package workspace

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
)

// BoardRevisionDigest computes a lightweight revision hash for conditional GET /board validation
// without hydrating todo rows or building the workspace board projection.
func BoardRevisionDigest(
	ctx context.Context,
	source todolist.Source,
	instance string,
	now time.Time,
	loc *time.Location,
	prefs any,
	labels map[string]string,
	views projection.RevisionViews,
) (string, error) {
	sourceKey, _, ok, err := source.ValidatorSnapshot(ctx)
	if err != nil || !ok {
		return "", err
	}
	views.Sort()
	raw, _ := json.Marshal(struct {
		Instance string                   `json:"instance"`
		Source   string                   `json:"source"`
		Day      string                   `json:"day"`
		Lang     i18n.Lang                `json:"lang"`
		Prefs    any                      `json:"prefs"`
		Labels   map[string]string        `json:"labels"`
		Views    projection.RevisionViews `json:"views"`
	}{
		Instance: instance,
		Source:   sourceKey,
		Day:      now.In(loc).Format("2006-01-02"),
		Lang:     i18n.From(ctx),
		Prefs:    prefs,
		Labels:   labels,
		Views:    views,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16]), nil
}

// StaleBoardExcluded reports whether an open board row is still fresh relative to staleAfter
// and registers its upcoming expiry deadline on the active todolist cache context.
func StaleBoardExcluded(
	ctx context.Context,
	facts *projection.Facts,
	reportedAt time.Time,
	progressLine, progressText string,
	hasResponsible bool,
	notes string,
	now time.Time,
	staleAfter time.Duration,
) bool {
	var reported time.Time
	if cmp.Or(strings.TrimSpace(progressLine), strings.TrimSpace(progressText)) != "" {
		reported = reportedAt
	}
	progress := taskapp.WorkspaceBoardProgressAt(facts, reported, hasResponsible && strings.TrimSpace(notes) != "")
	if !progress.Before(now.Add(-staleAfter)) {
		if inputs, ok := todolist.InputsFromContext(ctx); ok {
			inputs.Deadline(progress.Add(staleAfter).Add(time.Nanosecond))
		}
		return true
	}
	return false
}
