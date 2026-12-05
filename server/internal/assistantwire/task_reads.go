package assistantwire

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"time"
)

const (
	// CapabilityTaskReadRoutes distinguishes a Manager that serves the read routes
	// from one that only understands the Task Kernel wire contract.
	CapabilityTaskReadRoutes = "tasks_read_routes_v1"

	RouteTaskList     = "GET /api/v1/tasks"
	RouteTaskRevision = "GET /api/v1/tasks/revision"
	RouteTaskDetail   = "GET /api/v1/tasks/{id}"
	RouteTaskTimeline = "GET /api/v1/tasks/{id}/timeline"
	RouteTaskImage    = "GET /api/v1/tasks/{id}/images/{image}"

	TaskRevisionHeader           = "X-Persona-Tasks-Revision"
	CodeTaskNotFound             = "task_not_found"
	CodeTaskContractsUnavailable = "tasks_contracts_unavailable"
	CodeTaskRevisionUnavailable  = "task_revision_unavailable"
)

func init() {
	Routes = append(Routes, RouteTaskList, RouteTaskRevision, RouteTaskDetail, RouteTaskTimeline, RouteTaskImage)
}

type TaskRevision struct {
	Revision string `json:"revision"`
}

type TaskLinkID string
type TaskLinkKind string
type TaskLinkDeliveryState string
type TaskLinkRole string

const (
	TaskLinkRoleDelivery  TaskLinkRole = "delivery"
	TaskLinkRoleReference TaskLinkRole = "reference"
	TaskLinkRoleContext   TaskLinkRole = "context"
)

type TaskGateKind string

const (
	TaskGateTodoDone   TaskGateKind = "todo_done"
	TaskGatePRMerged   TaskGateKind = "pr_merged"
	TaskGateManualWait TaskGateKind = "manual_wait"
)

// TaskListFilter selects Core task phases. The zero value includes every phase.
type TaskListFilter string

const (
	TaskListFilterAll      TaskListFilter = ""
	TaskListFilterActive   TaskListFilter = "active"
	TaskListFilterNeedsYou TaskListFilter = "needs_you"
	TaskListFilterClosed   TaskListFilter = "closed"
)

// Valid reports whether f is a supported filter.
func (f TaskListFilter) Valid() bool {
	switch f {
	case TaskListFilterAll, TaskListFilterActive, TaskListFilterNeedsYou, TaskListFilterClosed:
		return true
	default:
		return false
	}
}

// Matches reports whether phase belongs to f.
func (f TaskListFilter) Matches(phase CoreTaskPhase) bool {
	closed := phase == CoreTaskPhaseDone || phase == CoreTaskPhaseCancelled
	switch f {
	case TaskListFilterAll:
		return true
	case TaskListFilterActive:
		return !closed
	case TaskListFilterNeedsYou:
		return phase == CoreTaskPhaseNeedsYou || phase == CoreTaskPhasePendingReview
	case TaskListFilterClosed:
		return closed
	default:
		return false
	}
}

// TaskPage is the shared filter and keyset for single-manager and merged reads.
type TaskPage struct {
	limit  int
	after  *taskPageKey
	filter TaskListFilter
}

type taskPageKey struct {
	UpdatedAt time.Time     `json:"updated_at"`
	Manager   TaskManagerID `json:"manager"`
	ID        TaskID        `json:"id"`
}

func taskKey(t TaskSummary) taskPageKey {
	return taskPageKey{UpdatedAt: t.UpdatedAt, Manager: t.Manager, ID: t.ID}
}

func compareTaskKeys(a, b taskPageKey) int {
	return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.Manager, b.Manager), cmp.Compare(a.ID, b.ID))
}

var errTaskCursor = errors.New("cursor is invalid")

// The API localizes the standard status text and identifies the field in the error code.
var errTaskFilter = errors.New(http.StatusText(http.StatusBadRequest))

// ReadTaskPage parses the filter and bounds of a page of the flat list.
func ReadTaskPage(q url.Values) (TaskPage, error) {
	page := TaskPage{limit: 50, filter: TaskListFilter(q.Get("filter"))}
	if !page.filter.Valid() {
		return TaskPage{}, errTaskFilter
	}
	if q.Has("limit") {
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 200 {
			return TaskPage{}, errors.New("limit must be an integer from 1 to 200")
		}
		page.limit = limit
	}
	if q.Has("cursor") {
		cursor := q.Get("cursor")
		if len(cursor) > 1024 {
			return TaskPage{}, errTaskCursor
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var key taskPageKey
		if err != nil || json.Unmarshal(raw, &key) != nil || key.ID == "" || key.Manager == "" || key.UpdatedAt.IsZero() {
			return TaskPage{}, errTaskCursor
		}
		page.after = &key
	}
	return page, nil
}

func TaskPageErrorCode(err error) string {
	switch {
	case errors.Is(err, errTaskFilter):
		return "invalid_task_filter"
	case errors.Is(err, errTaskCursor):
		return "invalid_task_cursor"
	default:
		return "invalid_task_limit"
	}
}

// Matches reports whether a row belongs in the page candidates.
func (p TaskPage) Matches(phase CoreTaskPhase) bool {
	return p.filter.Matches(phase)
}

// Slice orders the candidates by most recent update, then by manager and task ID.
// For merged pages, more means one or more managers have additional candidates.
func (p TaskPage) Slice(rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor) {
	slices.SortFunc(rows, func(a, b TaskSummary) int { return compareTaskKeys(taskKey(a), taskKey(b)) })
	if p.after != nil {
		rows = rows[sort.Search(len(rows), func(i int) bool { return compareTaskKeys(taskKey(rows[i]), *p.after) > 0 }):]
	}
	more = more || len(rows) > p.limit
	rows = rows[:min(len(rows), p.limit)]
	if more && len(rows) != 0 {
		key, _ := json.Marshal(taskKey(rows[len(rows)-1]))
		return rows, TaskPageCursor(base64.RawURLEncoding.EncodeToString(key))
	}
	return rows, ""
}

// SliceFiltered advances the cursor over the merged page window before filtering it.
// This preserves pagination when an older Manager returns unfiltered rows.
func (p TaskPage) SliceFiltered(rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor) {
	rows, next := p.Slice(rows, more)
	if p.filter != TaskListFilterAll {
		rows = slices.DeleteFunc(rows, func(row TaskSummary) bool { return !p.Matches(row.Phase) })
	}
	return rows, next
}

func TaskListETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `W/"tasks-v1-` + hex.EncodeToString(sum[:16]) + `"`
}
