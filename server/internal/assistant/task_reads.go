package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type taskReadProjection struct {
	summary      assistantwire.TaskSummary
	nextChangeAt time.Time
	listed       bool
}

func (s *Service) taskReadRoutes() {
	routes.Register(s.handle, s.tasksKernelEnabled, s.readTaskList, s.readTaskRevision, s.readTaskDetail, s.readTaskTimeline, s.todoImageHandler(writeTaskNotFound))
}

func (s *Service) tasksKernelEnabled(ctx context.Context) bool {
	cfg, _ := s.settingsLastGood(ctx)
	return cfg.tasksKernelOn()
}

func (s *Service) taskManagerID() assistantwire.TaskManagerID {
	return assistantwire.TaskManagerID(cmp.Or(s.id, assistantwire.AssistantID))
}

func (s *Service) readTaskListProjection(ctx context.Context, cfg Settings) ([]listedTodo, todoProjection, error) {
	rows, err := s.collectTodoReadRows(ctx, false, false, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return nil, todoProjection{}, err
	}
	p := s.projectTodoReads(ctx, rows, s.todoViewNow(), nil, cfg, false, false)
	if p.err != nil {
		return nil, todoProjection{}, p.err
	}
	if p.taskListErr != nil {
		return nil, todoProjection{}, p.taskListErr
	}
	applyTodoProjection(rows, p)
	tasks := rows[:0]
	for i, row := range rows {
		if p.tasks[i].listed {
			tasks = append(tasks, row)
		}
	}
	return tasks, p, nil
}

func (s *Service) readTaskList(w http.ResponseWriter, r *http.Request) {
	page, err := assistantwire.ReadTaskPage(r.URL.Query())
	if err != nil {
		apierr.WriteCode(w, http.StatusBadRequest, assistantwire.TaskPageErrorCode(err), err)
		return
	}
	ctx := r.Context()
	cfg, _ := s.settingsLastGood(ctx)
	gen, writes := s.todoViewGen(), s.trevision.writes.Load()
	rows, p, err := s.readTaskListProjection(ctx, cfg)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	var revision string
	if r.Header.Get(RoleHeader) == roleExtension {
		var partial bool
		rows, partial, err = s.extensionRows(ctx, rows, p)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		if partial {
			writeTodoUntold(w)
			return
		}
	} else {
		if s.todoViewsSeen(gen, p, nil) {
			s.todoViewDiffers()
		}
		revision = s.taskListRevision(cfg, p, writes)
	}
	tasks := make([]assistantwire.TaskSummary, 0, len(rows))
	counts := assistantwire.TaskListCounts{}
	for _, row := range rows {
		summary := *row.taskSummary
		taskview.Count(&counts, summary.Phase)
		if page.Shows(summary.Phase, row.Title, row.Notes) {
			tasks = append(tasks, summary)
		}
	}
	tasks, next := page.Slice(tasks, false)
	routes.List(w, r, assistantwire.TaskList{Tasks: tasks, Counts: counts, NextCursor: next}, revision)
}

// With the legacy view disabled, persisted gates supply a Core wait for rows
// whose own view is idle.
func (s *Service) readTaskGateWaits(ctx context.Context, ids []string) map[string]*assistantwire.CoreTaskWait {
	st := s.todoBlockerDB()
	if st == nil {
		return nil
	}
	edges, err := st.ListTodoReadinessBlockers(ctx, ids)
	waits := make(map[string]*assistantwire.CoreTaskWait)
	if err != nil {
		rejectTodoListCache(ctx)
		s.logf("task projection: read prerequisites: %v", err)
		checking := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindExternal,
			Reason: assistantwire.TaskWaitReason(s.checkingTodoPrerequisites(ctx).WaitingOn)}
		for _, id := range ids {
			waits[id] = checking
		}
		return waits
	}
	dependency := &assistantwire.CoreTaskWait{Kind: assistantwire.TaskWaitKindDependency}
	for _, edge := range edges {
		if edge.State == db.TodoBlockerStateActive {
			waits[edge.TodoID] = dependency
		}
	}
	return waits
}

// taskBlockedBy names, on each task waiting for other tasks, the tasks it waits for (the wait's blocked_by, #26743):
// from the active blockers the projection read, or from the saved gates when it read none (todos_v2 off).
func (s *Service) taskBlockedBy(ctx context.Context, list []listedTodo, tasks []taskReadProjection) {
	var unread []string
	for i := range tasks {
		if taskview.WaitsOnTasks(tasks[i].summary.Wait) && list[i].ActiveBlockers == nil {
			unread = append(unread, list[i].ID)
		}
	}
	var saved map[string][]assistantwire.TodoActiveBlocker
	if st := s.todoBlockerDB(); st != nil && len(unread) > 0 {
		edges, err := st.ListTodoReadinessBlockers(ctx, unread)
		if err != nil {
			s.logf("task projection: read what tasks wait for: %v", err)
		}
		edge := func(i int) (string, string, string, string) {
			return edges[i].TodoID, edges[i].Kind, edges[i].TargetRef, edges[i].State
		}
		saved = taskview.ActiveTodoBlockers(len(edges), edge, s.resolveBlockerTodos(ctx, taskview.TodoDoneTargets(len(edges), edge)))
	}
	for i := range tasks {
		tasks[i].summary.Wait = taskview.NameBlockedBy(tasks[i].summary.Wait, list[i].ActiveBlockers, saved[list[i].ID])
	}
}

// The revision shares the write counter and the existing live and clock-driven
// view checks. Each row contributes a digest of its Core summary and its
// contribution to the list counts.
func taskFingerprint(task assistantwire.TaskSummary) [32]byte {
	var counts assistantwire.TaskListCounts
	taskview.Count(&counts, task.Phase)
	raw, _ := json.Marshal(struct {
		assistantwire.TaskSummary
		assistantwire.TaskListCounts
	}{task, counts})
	return sha256.Sum256(raw)
}

func (s *Service) taskRevision(cfg Settings, writes uint64, views [][32]byte, stale bool) string {
	slices.SortFunc(views, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	meta, _ := json.Marshal(struct {
		Instance string
		Writes   uint64
		Settings todoRevisionPrefs
		Stale    bool
	}{s.trevision.id(), writes, todoRevisionPrefsOf(cfg), stale})
	digest := sha256.New()
	digest.Write(meta)
	for _, row := range views {
		digest.Write(row[:])
	}
	return `W/"tr-task-v1-` + hex.EncodeToString(digest.Sum(nil)[:16]) + `"`
}

func (s *Service) currentTaskRevision(cfg Settings) string {
	b := &s.tview
	b.mu.Lock()
	writes := s.trevision.writes.Load()
	views := make([][32]byte, 0, len(b.listed))
	stale := b.listed == nil || len(b.machines) != 0 || b.rechecking
	now := b.clock()
	for _, row := range b.listed {
		if row.task == ([32]byte{}) {
			continue
		}
		views = append(views, row.task)
		if !row.taskNextChangeAt.IsZero() && !now.Before(row.taskNextChangeAt) {
			stale = true
		}
	}
	b.mu.Unlock()
	return s.taskRevision(cfg, writes, views, stale)
}

func (s *Service) taskListRevision(cfg Settings, p todoProjection, writes uint64) string {
	if writes != s.trevision.writes.Load() {
		return ""
	}
	views := make([][32]byte, 0, len(p.tasks))
	for _, task := range p.tasks {
		if task.listed {
			views = append(views, taskFingerprint(task.summary))
		}
	}
	tag := s.taskRevision(cfg, writes, views, false)
	if tag == s.currentTaskRevision(cfg) && writes == s.trevision.writes.Load() {
		return tag
	}
	return ""
}

func (s *Service) readTaskRevision(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	cfg, _ := s.settingsLastGood(r.Context())
	routes.Revision(w, r, s.currentTaskRevision(cfg))
}
