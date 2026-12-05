package visual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/visualanswers"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const MaxViewBytes = 32 * 1024

var (
	ErrInvalid          = errors.New("invalid todo visual")
	ErrStoreUnavailable = errors.New("todo visual storage unavailable")
)

// Input is the Agent-facing write helper's payload. Generate View with persona-views Skill v3.5;
// refresh after meaningful progress or verification, rather than on every turn. SourceRev defaults
// to the latest available to-do freshness. Summary is the required plain-text conclusion.
type Input = assistantwire.TodoVisualInput

type Store interface {
	GetTodo(context.Context, string) (*db.TodoRow, error)
	UpsertTodoVisual(context.Context, db.TodoVisualRow) error
}

type ReadStore interface {
	GetTodoVisual(context.Context, string) (db.TodoVisualRow, bool, error)
}

func validate(in Input) (wire.View, json.RawMessage, string, error) {
	if len(in.View) == 0 || len(in.View) > MaxViewBytes {
		return wire.View{}, nil, "", fmt.Errorf("%w: view must be 1..%d bytes", ErrInvalid, MaxViewBytes)
	}
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		return wire.View{}, nil, "", fmt.Errorf("%w: summary is required", ErrInvalid)
	}
	view, err := wire.DecodeCheckedViewJSON(in.View)
	if err != nil {
		return wire.View{}, nil, "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(view.Pages) > 0 {
		return wire.View{}, nil, "", fmt.Errorf("%w: pages are not supported in the single todo canvas", ErrInvalid)
	}
	for i, section := range view.Sections {
		for j, item := range section.Items {
			if item.Type == "html" {
				return wire.View{}, nil, "", fmt.Errorf("%w: sections[%d].items[%d]: raw html is not supported", ErrInvalid, i, j)
			}
		}
	}
	checked := view
	checked.Fallback = summary
	if err := wire.CheckAssistantView(&checked); err != nil {
		return wire.View{}, nil, "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return view, json.RawMessage(in.View), summary, nil
}

// Put is the internal Agent helper behind PUT /todos/{id}/visual. It validates the native UI v14
// JSON, classifies sensitivity fail-closed, requires the text fallback, and upserts only todo_visuals.
func Put(ctx context.Context, store Store, todoID string, in Input, now time.Time) (*assistantwire.TodoAdaptiveVisual, error) {
	view, raw, summary, err := validate(in)
	if err != nil {
		return nil, err
	}
	if store == nil {
		return nil, ErrStoreUnavailable
	}
	todo, err := store.GetTodo(ctx, strings.TrimSpace(todoID))
	if err != nil {
		return nil, err
	}
	if todo == nil {
		return nil, db.ErrTodoNotFound
	}
	now = now.UTC()
	sourceRev := in.SourceRev.UTC()
	if sourceRev.IsZero() {
		sourceRev = latestFreshness(&todo.UpdatedAt, todo.LastReviewedAt, externalRunTime(todo))
		if sourceRev.IsZero() {
			sourceRev = now
		}
	} else if !now.IsZero() && sourceRev.After(now) {
		return nil, fmt.Errorf("%w: source_rev cannot be in the future", ErrInvalid)
	}
	generatedBy := strings.TrimSpace(in.GeneratedBy)
	if generatedBy == "" {
		generatedBy = "agent"
	}
	conversation := strings.TrimSpace(stringValue(in.SourceConversationID))
	row := db.TodoVisualRow{TodoID: todo.ID, View: raw, Summary: summary, SourceRev: sourceRev,
		GeneratedBy: generatedBy, UpdatedAt: now}
	if conversation != "" {
		row.SourceConversationID = &conversation
	}
	if err := store.UpsertTodoVisual(ctx, row); err != nil {
		if errors.Is(err, db.ErrInvalidTodoVisual) {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return nil, err
	}
	return project(row, &view, &todo.UpdatedAt, todo.LastReviewedAt, externalRunTime(todo)), nil
}

// ReadAuxiliary logs and omits an unavailable or invalid generated visual without failing deterministic journey facts.
func ReadAuxiliary(ctx context.Context, base any, todo assistantwire.TodoJourneyTodo, include bool, logf func(string, ...any)) *assistantwire.TodoAdaptiveVisual {
	out, err := Read(ctx, base, todo, include)
	if err == nil {
		return out
	}
	if logf != nil {
		logf("todo %s: adaptive visual omitted: %v", todo.ID, err)
	}
	return nil
}

// Read adds the optional full-credential journey projection. A false include always omits it.
func Read(ctx context.Context, base any, todo assistantwire.TodoJourneyTodo, include bool) (*assistantwire.TodoAdaptiveVisual, error) {
	store, _ := base.(ReadStore)
	if !include || store == nil {
		return nil, nil
	}
	row, found, err := store.GetTodoVisual(ctx, string(todo.ID))
	if err != nil || !found {
		return nil, err
	}
	view, _, _, err := validate(Input{View: assistantwire.UIV14ViewJSON(row.View), Summary: row.Summary})
	if err != nil {
		return nil, err
	}
	freshness := []*time.Time{&todo.UpdatedAt, &todo.LastReviewedAt, externalRunTimeValue(todo.ExternalRun)}
	if todo.PRStatus != nil {
		freshness = append(freshness, &todo.PRStatus.CheckedAt)
	}
	for i := range todo.OtherPRs {
		freshness = append(freshness, &todo.OtherPRs[i].CheckedAt)
	}
	return project(row, &view, freshness...), nil
}

func latestFreshness(freshness ...*time.Time) time.Time {
	latest := time.Time{}
	for _, at := range freshness {
		if at != nil && at.After(latest) {
			latest = at.UTC()
		}
	}
	return latest
}

func project(row db.TodoVisualRow, view *wire.View, freshness ...*time.Time) *assistantwire.TodoAdaptiveVisual {
	latest := latestFreshness(freshness...)
	return &assistantwire.TodoAdaptiveVisual{View: *view, Summary: row.Summary, Stale: row.SourceRev.Before(latest),
		UpdatedAt: row.UpdatedAt.UTC(), Sensitivity: visualanswers.ClassifyViewSensitivityForView(view)}
}

func externalRunTime(todo *db.TodoRow) *time.Time {
	if todo == nil || todo.ExternalRun == nil {
		return nil
	}
	at := todo.ExternalRun.UpdatedAt.UTC()
	return &at
}

func externalRunTimeValue(run *assistantwire.TodoExternalRun) *time.Time {
	if run == nil {
		return nil
	}
	at := run.UpdatedAt.UTC()
	return &at
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
