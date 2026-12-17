package ext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// TaskListFilter selects Core Task phases on GET /api/v1/tasks. The zero value
// includes every phase.
type TaskListFilter string

const (
	TaskListFilterAll      TaskListFilter = ""
	TaskListFilterActive   TaskListFilter = "active"
	TaskListFilterNeedsYou TaskListFilter = "needs_you"
	TaskListFilterClosed   TaskListFilter = "closed"
)

// TaskSummary is one flat Core Task row as GET /api/v1/tasks returns it. IDs
// are plain strings on the external SDK contract; the hub types them internally.
type TaskSummary struct {
	ID      string `json:"id"`
	Manager string `json:"manager"`
	Title   string `json:"title"`
	Phase   string `json:"phase"`
	// UpdatedAt orders the keyset pages (most recently updated first).
	UpdatedAt time.Time `json:"updated_at"`
	// Wait, Idle and RolePipeline stay raw because the two production callers
	// only need the flat fields; keeping them raw preserves the full contract
	// without modeling the nested projection trees in the public SDK.
	Wait         json.RawMessage `json:"wait,omitempty"`
	Idle         json.RawMessage `json:"idle,omitempty"`
	RolePipeline json.RawMessage `json:"role_pipeline,omitempty"`
	// CreatedAt is absent (zero) when the stored row carries no creation time.
	CreatedAt time.Time `json:"created_at,omitzero"`
	// DoneAt is zero while open or when completion time is not stored.
	DoneAt time.Time `json:"done_at,omitzero"`
	// CancelledAt is zero unless the task was cancelled.
	CancelledAt time.Time `json:"cancelled_at,omitzero"`
	// DueAt is zero when no due time is set.
	DueAt time.Time `json:"due_at,omitzero"`
	// Project is the project slug; empty when the task belongs to none.
	Project string `json:"project,omitempty"`
	// EffectiveDirectionID / Name are the resolved direction pair. The hub blanks
	// both for extension-role tokens.
	EffectiveDirectionID   string `json:"effective_direction_id,omitempty"`
	EffectiveDirectionName string `json:"effective_direction_name,omitempty"`
	// AskPending reports an open ask awaiting the owner.
	AskPending bool `json:"ask_pending,omitempty"`
}

// TaskListCounts are server-computed counts over the visible tasks before
// pagination. NeedsYou is part of open.
type TaskListCounts struct {
	Open     int `json:"open"`
	Closed   int `json:"closed"`
	NeedsYou int `json:"needs_you"`
}

// ListTasksOptions configures one page of GET /api/v1/tasks. Leave Limit zero to
// use the hub default (50); the hub caps Limit at 200. Cursor is the NextCursor
// of the previous page of the same query.
type ListTasksOptions struct {
	Filter TaskListFilter
	Query  string
	Limit  int
	Cursor string
}

// TaskListResult is one page of GET /api/v1/tasks. NextCursor is empty on the
// last page.
type TaskListResult struct {
	Tasks      []TaskSummary  `json:"tasks"`
	Counts     TaskListCounts `json:"counts"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// ListTasks lists Core Tasks visible to this caller via GET /api/v1/tasks
// (scope: todos.read). The list is keyset paginated: page through NextCursor
// until it is empty to read the complete set.
func (c *HubHTTPClient) ListTasks(ctx context.Context, opts ListTasksOptions) (TaskListResult, error) {
	if opts.Limit < 0 {
		return TaskListResult{}, errors.New("ext: limit must be non-negative")
	}
	var q url.Values
	if opts.Filter != "" || opts.Query != "" || opts.Limit > 0 || opts.Cursor != "" {
		q = url.Values{}
		if opts.Filter != "" {
			q.Set("filter", string(opts.Filter))
		}
		if opts.Query != "" {
			q.Set("q", opts.Query)
		}
		if opts.Limit > 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
		if opts.Cursor != "" {
			q.Set("cursor", opts.Cursor)
		}
	}
	var res TaskListResult
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/tasks", q, nil, &res); err != nil {
		return TaskListResult{}, err
	}
	return res, nil
}
