package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (docs/assistant/collaboration-roles.md, Labs: collaboration_roles). One ordered
// document per to-do, kept in Postgres. A stage's agent reports through report_to_supervisor; the manager accepts a
// receipt only when the stage's contract holds, advances or reworks within max_rework_rounds, and moves the final
// pass to pending_review; nothing is inferred from an agent merely stopping.

var (
	errRolePipelineOff      = errors.New("collaboration roles are off")
	errRolePipelineNotFound = rolepipeline.ErrNotFound
	errRolePipelineConflict = rolepipeline.ErrConflict
	errRolePipelineInvalid  = rolepipeline.ErrInvalid
)

const rolePipelineBodyMost = 64 << 10

// rolePipelineBook caches the pipeline documents of this process. The database is the durable copy; a storeless
// manager (unit tests) keeps them here alone.
type rolePipelineBook struct {
	mu       sync.Mutex
	byTodo   map[string]*assistantwire.RolePipeline
	starting map[string]bool
}

// rolePipelineStore is the database's part of the pipeline; a Store without it keeps the documents in memory.
type rolePipelineStore interface {
	TodoRolePipeline(ctx context.Context, todoID string) (*db.TodoRolePipelineRow, error)
	PutTodoRolePipeline(ctx context.Context, todoID string, pipeline json.RawMessage, expectedRevision int64, at time.Time) (*db.TodoRolePipelineRow, error)
	DeleteTodoRolePipeline(ctx context.Context, todoID string) error
}

// collaborationRoles projects the live worker roles of /model-roles into the stage catalog the apps read
// (Settings › Models › Collaboration roles). Those model roles are the one source: display name, the read-only
// contract, the real launcher/runtime/channel/model/effort, the ordered candidates and the role's own pipeline
// defaults all come from there. System roles such as @supervise are not dispatchable and are left out. A worker role
// that states no pipeline metadata takes the defaults of its handle (rolepipeline.FromTier), so a new hub needs no
// second catalog.
func (s *Service) collaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	if !s.collaborationRolesEnabled(ctx) {
		return nil
	}
	profile, err := s.models().RoleSnapshot(ctx)
	if err != nil || profile == nil {
		return nil
	}
	out := make([]assistantwire.CollaborationRole, 0, len(profile.Tiers))
	for _, id := range rolepipeline.Order(profile.Tiers) {
		if id != models.SuperviseRole {
			out = append(out, rolepipeline.FromTier(id, profile.Tiers[id]))
		}
	}
	return out
}

// rolePipelineOn is the Labs switch that gates every route and every automatic advance.
func (s *Service) rolePipelineOn(ctx context.Context) bool {
	v := s.settings(ctx)
	return v.CollaborationRoles != nil && *v.CollaborationRoles
}

// dispatchRolePipelineForTodo sends the current stage's prompt after an Agent links to the to-do. A plan's pipeline is
// created before its Agent starts; this is the dispatch half of that atomic start.
func (s *Service) dispatchRolePipelineForTodo(ctx context.Context, todoID string) {
	if !s.rolePipelineOn(ctx) {
		return
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil {
		return
	}
	if t, ok := s.todoNow(todoID); ok {
		s.dispatchRoleStage(ctx, t, p)
	}
}

// ---- Service state ----

func (s *Service) rolePipelineStore() rolePipelineStore {
	st, _ := s.store().(rolePipelineStore)
	return st
}

// rolePipelineBatchStore is a store that can read several to-dos' pipelines in one query. The list projection uses
// it so a page of to-dos never makes one read per row; a store without it simply has no summaries for rows this
// manager has not loaded yet.
type rolePipelineBatchStore interface {
	TodoRolePipelines(ctx context.Context, todoIDs []string) ([]*db.TodoRolePipelineRow, error)
}

// hydrateTodoRolePipelines puts the compact pipeline on each listed to-do while the Labs switch is on. It reads the
// book and then at most one batch of rows: no per-to-do DB or HTTP call.
func (s *Service) hydrateTodoRolePipelines(ctx context.Context, list []listedTodo) {
	if !s.rolePipelineOn(ctx) {
		for i := range list {
			list[i].RolePipeline = nil
		}
		return
	}
	ids := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for i := range list {
		if id := list[i].ID; id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	summaries := make(map[string]*assistantwire.RolePipelineSummary, len(ids))
	var missing []string
	s.rolePipelines.mu.Lock()
	for _, id := range ids {
		if p := s.rolePipelines.byTodo[id]; p != nil {
			summaries[id] = rolepipeline.SummaryOf(p)
		} else {
			missing = append(missing, id)
		}
	}
	s.rolePipelines.mu.Unlock()
	if len(missing) > 0 {
		if st, ok := s.rolePipelineStore().(rolePipelineBatchStore); ok {
			rows, err := st.TodoRolePipelines(ctx, missing)
			if err != nil {
				s.logf("collaboration pipelines: read the list projection: %v", err)
			} else {
				loaded := make(map[string]*assistantwire.RolePipeline, len(rows))
				for _, row := range rows {
					var p assistantwire.RolePipeline
					if row == nil || json.Unmarshal(row.Pipeline, &p) != nil {
						continue
					}
					p.Revision = row.Revision
					loaded[row.TodoID] = &p
					summaries[row.TodoID] = rolepipeline.SummaryOf(&p)
				}
				if len(loaded) > 0 {
					s.rolePipelines.mu.Lock()
					if s.rolePipelines.byTodo == nil {
						s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
					}
					for id, p := range loaded {
						if s.rolePipelines.byTodo[id] == nil {
							s.rolePipelines.byTodo[id] = rolepipeline.Clone(p)
						}
					}
					s.rolePipelines.mu.Unlock()
				}
			}
		}
	}
	for i := range list {
		list[i].RolePipeline = summaries[list[i].ID]
	}
}

// loadRolePipeline reads the pipeline from this process's book, the store's row first time. A missing document is
// (nil, 0, nil).
func (s *Service) loadRolePipeline(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	s.rolePipelines.mu.Lock()
	if p := s.rolePipelines.byTodo[todoID]; p != nil {
		out := rolepipeline.Clone(p)
		s.rolePipelines.mu.Unlock()
		return out, nil
	}
	s.rolePipelines.mu.Unlock()
	st := s.rolePipelineStore()
	if st == nil {
		return nil, nil
	}
	row, err := st.TodoRolePipeline(ctx, todoID)
	if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(row.Pipeline, &p); err != nil {
		return nil, err
	}
	p.Revision = row.Revision
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.byTodo == nil {
		s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	s.rolePipelines.byTodo[todoID] = rolepipeline.Clone(&p)
	s.rolePipelines.mu.Unlock()
	return &p, nil
}

// saveRolePipeline writes with compare-and-set: expected is the revision the change was decided on. The returned
// document carries the new revision.
func (s *Service) saveRolePipeline(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	p.UpdatedAt = now
	if st := s.rolePipelineStore(); st != nil {
		data, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		row, err := st.PutTodoRolePipeline(ctx, string(p.TodoID), data, expected, now)
		if errors.Is(err, db.ErrTodoRolePipelineConflict) {
			return nil, errRolePipelineConflict
		}
		if err != nil {
			return nil, err
		}
		p.Revision = row.Revision
	} else {
		s.rolePipelines.mu.Lock()
		if s.rolePipelines.byTodo == nil {
			s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
		}
		cur := s.rolePipelines.byTodo[string(p.TodoID)]
		if expected == 0 && cur != nil || expected != 0 && (cur == nil || cur.Revision != expected) {
			s.rolePipelines.mu.Unlock()
			return nil, errRolePipelineConflict
		}
		p.Revision = expected + 1
		s.rolePipelines.byTodo[string(p.TodoID)] = rolepipeline.Clone(p)
		s.rolePipelines.mu.Unlock()
		s.todosChanged(ctx)
		return rolepipeline.Clone(p), nil
	}
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.byTodo == nil {
		s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	s.rolePipelines.byTodo[string(p.TodoID)] = rolepipeline.Clone(p)
	s.rolePipelines.mu.Unlock()
	// The rollout plane reads the compact projection on the to-do list; a stage change is a to-do change, so every
	// open Main chat, direction tray, task board and /todos row follows without a per-row request.
	s.todosChanged(ctx)
	return rolepipeline.Clone(p), nil
}

func (s *Service) deleteRolePipeline(ctx context.Context, todoID string) {
	if st := s.rolePipelineStore(); st != nil {
		if err := st.DeleteTodoRolePipeline(ctx, todoID); err != nil {
			s.logf("task %s: deleting its collaboration pipeline: %v", todoID, err)
		}
	}
	s.rolePipelines.mu.Lock()
	delete(s.rolePipelines.byTodo, todoID)
	s.rolePipelines.mu.Unlock()
}

// createRolePipeline validates and stores the document, then dispatches its first stage to the to-do's agent (when
// one is working). A ready pipeline is replaced only before its first receipt, so two taps cannot fork it.
func (s *Service) createRolePipeline(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	p, err := s.createRolePipelineDocument(ctx, todo, in, now)
	if err != nil {
		return nil, err
	}
	s.dispatchRoleStage(ctx, todo, p)
	return p, nil
}

// createRolePipelineDocument writes the durable pipeline without sending its first prompt. agent_start uses it because
// it starts the Agent on the first stage's prompt itself; every other path uses createRolePipeline.
func (s *Service) createRolePipelineDocument(ctx context.Context, todo Todo, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	prev, err := s.loadRolePipeline(ctx, todo.ID)
	if err != nil {
		return nil, err
	}
	if prev != nil && len(prev.Attempts) > 0 && prev.State != assistantwire.RolePipelineCancelled {
		return nil, fmt.Errorf("%w: it already has receipts; cancel it first", errRolePipelineConflict)
	}
	p, err := rolepipeline.Normalize(todo.ID, cmpOr(in.Title, todo.Title), in, maxReworkRoundsOf(s.settings(ctx)), now, s.collaborationRoles(ctx))
	if err != nil {
		return nil, err
	}
	expected := int64(0)
	if prev != nil {
		expected = prev.Revision
	}
	// The document's own revision is the one the write is based on: a storeless manager compares it, and the row
	// store answers with the database's next revision either way.
	p.Revision = expected
	saved, err := s.saveRolePipeline(ctx, p, expected, now)
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// applyRolePipelineReceipt decides one receipt and saves it through compare-and-set retries.
func (s *Service) applyRolePipelineReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	saved, decision, err := rolepipeline.ApplyReceipt(
		func() (*assistantwire.RolePipeline, error) { return s.loadRolePipeline(ctx, todoID) },
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return s.saveRolePipeline(ctx, p, expected, now)
		}, in, expected, now)
	if err != nil {
		return saved, decision, err
	}
	s.releaseResolvedSeats(ctx, todoID, saved, in.StageIndex, decision)
	return saved, decision, nil
}

// rolePipelineBlocksReview is true while a pipeline still runs and its final contract has not passed. An agent that
// stops in the middle of a stage is not a finished task, and must not wake the supervisor for task_review.
func (s *Service) rolePipelineBlocksReview(ctx context.Context, t Todo) (bool, string) {
	if !s.rolePipelineOn(ctx) {
		return false, ""
	}
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		return false, ""
	}
	return rolepipeline.BlocksReview(p)
}

type rolePipelineReportOutcome = rolepipeline.ReportOutcome

// syncRolePipelineTaskReview makes task_review authoritative over a pipeline that reached pending_review: an
// acceptance settles it, a cancellation cancels it, and a supervisor rework reopens the previous producing stage with
// that note so the rail follows the real review instead of lingering.
func (s *Service) syncRolePipelineTaskReview(ctx context.Context, t Todo, verdict, note string, now time.Time) {
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil || p == nil || p.State == assistantwire.RolePipelineCancelled {
		return
	}
	changed, dispatch := rolepipeline.SyncTaskReview(p, verdict, oneLine(note), now)
	if !changed {
		return
	}
	saved, err := s.saveRolePipeline(ctx, p, p.Revision, now)
	if err != nil {
		s.logf("task %s: task_review pipeline sync: %v", t.ID, err)
		return
	}
	if dispatch {
		if cur, ok := s.todoNow(t.ID); ok {
			s.dispatchRoleStage(ctx, cur, saved)
		}
	}
}

// markRolePipelineReview moves the real supervision ledger to pending_review and wakes the supervisor for task_review;
// no ordinary done report is sent by a stage receipt.
func (s *Service) markRolePipelineReview(ctx context.Context, t Todo, p *assistantwire.RolePipeline, now time.Time) {
	if p == nil || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return
	}
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		if v == nil {
			return false
		}
		switch v.State {
		case reviewAccepted, reviewCancelled, reviewUserCheck:
			return false
		}
		if v.State == reviewPending && v.Waits == nil {
			return false
		}
		v.State, v.Waits = reviewPending, nil
		return true
	})
	if err != nil {
		s.logf("task %s: role pipeline review state: %v", t.ID, err)
		return
	}
	if !changed {
		return
	}
	s.todosChanged(ctx)
	s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: fmt.Sprintf("role-pipeline:%s:%d", t.ID, p.Revision),
		Detail: "Collaboration pipeline: the final stage passed; review the result with task_review.", At: now})
}

// recordRoleStageProgress keeps the task card's runtime as working after an intermediate stage or a rework dispatch,
// without a done report or a supervisor wake-up.
func (s *Service) recordRoleStageProgress(ctx context.Context, t Todo, machine, session, note string, now time.Time) error {
	if err := s.recordTaskRuntimeReport(ctx, t, machine, session, upReportProgress, assistantwire.TaskPhaseWorking, nil, "", nil, now); err != nil {
		return err
	}
	s.noteProgress(ctx, t.ID, TaskProgress{Kind: upReportProgress, Text: clip(oneLine(note), 200), At: now.UTC(),
		machine: s.canonical(machine), session: session})
	return nil
}

// bindRoleStageSession records the Agent a stage was started on. A second bind for the same stage/session is a no-op.
func (s *Service) bindRoleStageSession(ctx context.Context, todoID string, session assistantwire.RolePipelineStageSession, now time.Time) {
	if session.SessionID == "" {
		return
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil || !rolepipeline.BindStageSession(p, session, now) {
		return
	}
	if _, err := s.saveRolePipeline(ctx, p, p.Revision, now); err != nil {
		s.logf("task %s: bind stage %d session: %v", todoID, session.StageIndex+1, err)
	}
}

// stageLaunch resolves a stage's role through the live /model-roles catalog on machine, the same tier and ordered
// candidate chain a task dispatch uses. An unknown role or a resolution failure keeps the stage's own fields, so a
// pipeline recorded before the role changed still runs something explainable.
func (s *Service) stageLaunch(ctx context.Context, machine string, stage assistantwire.RolePipelineStage) rolepipeline.StageLaunch {
	pick, err := s.models().PickTierCandidate(ctx, string(stage.Role), models.TierFacts{Machine: machine, TaskDispatch: true})
	if err != nil {
		s.logf("pipeline: resolve role %s on %s: %v", stage.Role, machine, err)
		return rolepipeline.MergeLaunch(stage, assistantwire.ModelTier{})
	}
	return rolepipeline.MergeLaunch(stage, pick.Tier)
}

// releaseRoleStageAgent unlinks the agent a finished stage ran on, leaving its terminal and worktree intact.
func (s *Service) releaseRoleStageAgent(ctx context.Context, todoID, machine, session string) {
	if machine == "" || session == "" {
		return
	}
	if st := s.todoDB(); st != nil {
		if err := st.UnlinkTodoAgent(ctx, todoID, machine, session); err != nil {
			// The row may already be gone (a manual unlink or an older manager); the in-memory link still has to go,
			// or the finished stage's Agent stays active and the next dispatch talks to it.
			s.logf("task %s: unlink finished stage agent: %v", todoID, err)
		}
	}
	now := time.Now().UTC()
	s.todos.mu.Lock()
	if target := s.todos.todos[todoID]; target != nil {
		for i := range target.Agents {
			if target.Agents[i].MachineID == machine && target.Agents[i].SessionID == session {
				target.Agents[i].ReleasedAt = &now
				target.Agents[i].DismissedAt = &now
				break
			}
		}
		target.UpdatedAt = now
	}
	if s.todos.activeBySession[[2]string{machine, session}] == todoID {
		delete(s.todos.activeBySession, [2]string{machine, session})
	}
	s.todos.mu.Unlock()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
}

// handoffRoleStage starts a fresh Agent for a stage whose runtime, model or write/worktree ceiling the live session
// cannot satisfy, links it to the same to-do and records the stage session. A failure falls back to the compact handoff
// message on the live session so the task never stalls on a provisioning error.
func (s *Service) handoffRoleStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) {
	agent, active := rolePipelineAgent(t)
	var prev assistantwire.RolePipelineStageSession
	if active {
		prev = rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
	} else {
		var found bool
		prev, found = rolepipeline.PriorStageSession(p, stageIndex)
		if !found {
			return
		}
	}
	stage := p.Stages[stageIndex]
	launch := s.stageLaunch(ctx, string(prev.MachineID), stage)
	if active && !rolepipeline.StageNeedsNewAgent(prev, launch) {
		s.sendRoleStageMessage(ctx, t, p, stageIndex)
		return
	}
	cwd := prev.Cwd
	if cwd == "" && active {
		cwd = agent.Cwd
	}
	if launch.Worktree {
		switch {
		case prev.Worktree && prev.Cwd != "":
			cwd = prev.Cwd
		case rolepipeline.ExistingPipelineWorktree(p, stageIndex) != "":
			cwd = rolepipeline.ExistingPipelineWorktree(p, stageIndex)
		default:
			wt, err := s.newWorktree(ctx, string(prev.MachineID), cwd, fmt.Sprintf("role-%s-%d", short(t.ID), stageIndex+1))
			if err != nil {
				s.logf("task %s: stage %d worktree: %v; keeping the current session", t.ID, stageIndex+1, err)
				s.sendRoleStageMessage(ctx, t, p, stageIndex)
				return
			}
			cwd = wt.Path
		}
	}
	permission := "bypassPermissions"
	if launch.ReadOnly {
		permission = "plan"
	}
	params := map[string]any{"cwd": cwd, "prompt": rolepipeline.StageMessage(p, stageIndex, string(s.lang(ctx))), "tab_name": localTabName(t.Title),
		"launcher": launch.Launcher, "runtime": launch.Runtime, "channel": launch.Channel, "model": launch.Model,
		"effort": launch.Effort, "permission_mode": permission}
	if launch.ReadOnly {
		params["readonly"] = true
	}
	if launch.Orchestrator != (proto.OrchestratorConfig{}) {
		params["orchestrator"] = launch.Orchestrator
	}
	// The node takes service_tier only from Codex; another runtime refuses the start. A fast-speed non-Codex role
	// keeps its own native speed, as a task dispatch does (models.ApplyResolvedToParams).
	if proto.FasterSpeed(launch.Speed) && s.models().LauncherAgent(ctx, string(prev.MachineID), launch.Launcher) == "codex" {
		params["service_tier"] = proto.CodexServiceTier(launch.Speed)
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	if err := s.call(startCtx, string(prev.MachineID), DeviceSessionStart, params, &res); err != nil || res.Session.SessionID == "" {
		s.logf("task %s: stage %d handoff start: %v; keeping the current session", t.ID, stageIndex+1, err)
		s.sendRoleStageMessage(ctx, t, p, stageIndex)
		return
	}
	sid, runtime := res.Session.SessionID, cmpOr(res.Session.Agent, launch.Runtime)
	s.bindRoleStageSession(ctx, t.ID, assistantwire.RolePipelineStageSession{StageIndex: stageIndex, MachineID: prev.MachineID, SessionID: assistantwire.RolePipelineSessionID(sid),
		Agent: runtime, Launcher: launch.Launcher, Model: launch.Model, Effort: launch.Effort, Channel: launch.Channel,
		Cwd: cwd, ReadOnly: launch.ReadOnly, Worktree: launch.Worktree}, time.Now())
	if err := s.linkTodoAgentMembership(ctx, t.ID, string(prev.MachineID), sid, t.Title, cwd, runtime, "", "role-stage", "", todoAgentLinkMode{}); err != nil {
		s.logf("task %s: stage %d handoff link: %v", t.ID, stageIndex+1, err)
		return
	}
	if active {
		s.releaseRoleStageAgent(ctx, t.ID, string(prev.MachineID), string(prev.SessionID))
	}
}

// updateRolePipeline applies mutate through compare-and-set retries.
func (s *Service) updateRolePipeline(ctx context.Context, todoID string, now time.Time, mutate func(*assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error)) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return rolepipeline.Update(
		func() (*assistantwire.RolePipeline, error) { return s.loadRolePipeline(ctx, todoID) },
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return s.saveRolePipeline(ctx, p, expected, now)
		}, now, mutate)
}

// releaseResolvedSeats releases every read-only seat session once a parallel verification round has resolved.
func (s *Service) releaseResolvedSeats(ctx context.Context, todoID string, p *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision) {
	if p == nil || stageIndex < 0 || stageIndex >= len(p.Stages) || len(p.Stages[stageIndex].ParallelRoles) == 0 || decision.Waiting {
		return
	}
	if p.Current == stageIndex && p.State == assistantwire.RolePipelineRunning && !decision.WaitReview && !decision.Rework && decision.State != assistantwire.RolePipelineNeedsUser {
		return
	}
	s.releaseSeats(ctx, todoID, p.Stages[stageIndex].VerifySeats)
}

func (s *Service) releaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) {
	for _, seat := range seats {
		if seat.MachineID != "" && seat.SessionID != "" {
			s.releaseRoleStageAgent(ctx, todoID, string(seat.MachineID), string(seat.SessionID))
		}
	}
}

// verifySeatStart is one concurrent seat start's outcome.
type verifySeatStart struct {
	role    assistantwire.CollaborationRoleSlug
	machine assistantwire.RolePipelineMachineID
	session assistantwire.RolePipelineSessionID
	runtime string
	cwd     string
	err     error
}

// dispatchParallelVerify starts one independent read-only session per seat, locked to the same upstream commit and
// releasing the previous stage's Agent; a persisted seat with a session (a restart) is not started again.
func (s *Service) dispatchParallelVerify(ctx context.Context, todoID string, stageIndex int) {
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.starting == nil {
		s.rolePipelines.starting = map[string]bool{}
	}
	if s.rolePipelines.starting[todoID] {
		s.rolePipelines.mu.Unlock()
		return
	}
	s.rolePipelines.starting[todoID] = true
	s.rolePipelines.mu.Unlock()
	defer func() {
		s.rolePipelines.mu.Lock()
		delete(s.rolePipelines.starting, todoID)
		s.rolePipelines.mu.Unlock()
	}()
	now := time.Now()
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current != stageIndex || stageIndex < 0 || stageIndex >= len(p.Stages) || len(p.Stages[stageIndex].ParallelRoles) == 0 {
		return
	}
	t, ok := s.todoNow(todoID)
	if !ok {
		return
	}
	head := rolepipeline.LastProducedHead(p)
	if head == "" {
		s.failParallelSeats(ctx, todoID, stageIndex, "there is no upstream commit to verify")
		return
	}
	p, _, err = s.updateRolePipeline(ctx, todoID, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if p.Current != stageIndex || len(p.Stages[stageIndex].ParallelRoles) == 0 {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := rolepipeline.LockParallelHead(p, stageIndex, head)
		if len(p.Stages[stageIndex].VerifySeats) == 0 {
			p.Stages[stageIndex].VerifySeats = rolepipeline.InitialSeats(p.Stages[stageIndex].ParallelRoles)
			changed = true
		}
		return assistantwire.RolePipelineDecision{}, changed, nil
	})
	if err != nil || p == nil || p.Current != stageIndex || stageIndex >= len(p.Stages) {
		return
	}
	stage := p.Stages[stageIndex]
	var pending []assistantwire.CollaborationRoleSlug
	for _, seat := range stage.VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending && seat.SessionID == "" {
			pending = append(pending, seat.Role)
		}
	}
	if len(pending) == 0 {
		s.scheduleSeatTimeout(todoID, stageIndex, p)
		return
	}
	ref, ok := rolepipeline.PriorStageSession(p, stageIndex)
	if !ok || ref.MachineID == "" || ref.Cwd == "" {
		if agent, active := rolePipelineAgent(t); active {
			ref = rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
			ok = ref.MachineID != "" && ref.Cwd != ""
		}
	}
	cwd := ref.Cwd
	if wt := rolepipeline.ExistingPipelineWorktree(p, stageIndex); wt != "" {
		cwd = wt
	}
	if !ok || ref.MachineID == "" || cwd == "" {
		s.failParallelSeats(ctx, todoID, stageIndex, "no workspace is available for the verification seats")
		return
	}
	results := make([]verifySeatStart, len(pending))
	var wg sync.WaitGroup
	for i, role := range pending {
		wg.Go(func() {
			results[i] = s.startVerifySeat(ctx, t, p, stage, role, ref.MachineID, cwd, head)
		})
	}
	wg.Wait()
	startedAt := time.Now()
	starts := make([]rolepipeline.SeatStartResult, len(results))
	for i, r := range results {
		starts[i] = rolepipeline.SeatStartResult{Role: r.role, MachineID: r.machine, SessionID: r.session}
		if r.err != nil {
			starts[i].Err = r.err.Error()
		}
	}
	updated, decision, err := s.updateRolePipeline(ctx, todoID, startedAt, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		dec, changed := rolepipeline.ApplySeatStarts(p, stageIndex, starts, startedAt)
		return dec, changed, nil
	})
	if err != nil || updated == nil {
		s.logf("task %s: parallel verification seats: %v", todoID, err)
		for _, r := range results {
			if r.err == nil && r.session != "" {
				s.releaseRoleStageAgent(ctx, todoID, string(r.machine), string(r.session))
			}
		}
		return
	}
	live := make(map[assistantwire.RolePipelineSessionID]bool)
	if stageIndex < len(updated.Stages) {
		for _, seat := range updated.Stages[stageIndex].VerifySeats {
			if seat.SessionID != "" {
				live[seat.SessionID] = true
			}
		}
	}
	for _, r := range results {
		if r.err != nil || r.session == "" {
			continue
		}
		if !live[r.session] {
			s.releaseRoleStageAgent(ctx, todoID, string(r.machine), string(r.session))
			continue
		}
		if err := s.linkTodoAgentMembership(ctx, todoID, string(r.machine), string(r.session), t.Title, r.cwd, r.runtime, "", "role-seat", "", todoAgentLinkMode{}); err != nil {
			s.logf("task %s: verification seat %s link: %v", todoID, r.role, err)
		}
	}
	if cur, ok := s.todoNow(todoID); ok {
		for _, a := range cur.Agents {
			if a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil || live[assistantwire.RolePipelineSessionID(a.SessionID)] {
				continue
			}
			s.releaseRoleStageAgent(ctx, todoID, a.MachineID, a.SessionID)
		}
	}
	if !decision.Waiting {
		s.releaseResolvedSeats(ctx, todoID, updated, stageIndex, decision)
		if cur, ok := s.todoNow(todoID); ok {
			s.afterParallelDecision(ctx, cur, updated, decision, startedAt)
		}
		return
	}
	s.scheduleSeatTimeout(todoID, stageIndex, updated)
}

// startVerifySeat resolves one seat role through /model-roles and starts its independent read-only session.
func (s *Service) startVerifySeat(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stage assistantwire.RolePipelineStage,
	role assistantwire.CollaborationRoleSlug, machine assistantwire.RolePipelineMachineID, cwd, head string) verifySeatStart {
	out := verifySeatStart{role: role, machine: machine, cwd: cwd}
	roleDef, _ := rolepipeline.Find(s.collaborationRoles(ctx), string(role))
	seatStage := assistantwire.RolePipelineStage{Role: role, Kind: stage.Kind, ReadOnly: true, Worktree: false,
		Runtime: roleDef.Runtime, Launcher: roleDef.Launcher, Model: roleDef.Model}
	launch := s.stageLaunch(ctx, string(machine), seatStage)
	launch.ReadOnly, launch.Worktree = true, false
	params := map[string]any{"cwd": cwd, "prompt": rolepipeline.VerifySeatMessage(p, p.Current, string(stage.Kind), role, head, string(s.lang(ctx))),
		"tab_name": localTabName(t.Title + " · " + string(role)), "launcher": launch.Launcher, "runtime": launch.Runtime,
		"channel": launch.Channel, "model": launch.Model, "effort": launch.Effort, "permission_mode": "plan", "readonly": true}
	if launch.Orchestrator != (proto.OrchestratorConfig{}) {
		params["orchestrator"] = launch.Orchestrator
	}
	if proto.FasterSpeed(launch.Speed) && s.models().LauncherAgent(ctx, string(machine), launch.Launcher) == "codex" {
		params["service_tier"] = proto.CodexServiceTier(launch.Speed)
	}
	var res struct {
		Session proto.Session `json:"session"`
	}
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	if err := s.call(startCtx, string(machine), DeviceSessionStart, params, &res); err != nil {
		out.err = err
		return out
	}
	if res.Session.SessionID == "" {
		out.err = errors.New("no session was started")
		return out
	}
	out.session = assistantwire.RolePipelineSessionID(res.Session.SessionID)
	out.runtime = cmpOr(res.Session.Agent, launch.Runtime)
	return out
}

// scheduleSeatTimeout arms one bounded timer for the earliest outstanding seat of a parallel round.
func (s *Service) scheduleSeatTimeout(todoID string, stageIndex int, p *assistantwire.RolePipeline) {
	deadline, ok := rolepipeline.NextSeatDeadline(p, stageIndex, rolepipeline.SeatTimeout)
	if !ok {
		return
	}
	time.AfterFunc(max(time.Until(deadline), time.Duration(0)), func() { s.expireVerifySeats(context.Background(), todoID, stageIndex) })
}

// expireVerifySeats degrades timed-out seats to failed so a stuck seat never blocks the pipeline forever.
func (s *Service) expireVerifySeats(ctx context.Context, todoID string, stageIndex int) {
	now := time.Now()
	saved, decision, err := s.updateRolePipeline(ctx, todoID, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if p.Current != stageIndex || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		dec, changed := rolepipeline.ExpireSeats(p, now, rolepipeline.SeatTimeout)
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		return dec, true, nil
	})
	if err != nil || saved == nil {
		return
	}
	if !decision.Waiting {
		s.releaseResolvedSeats(ctx, todoID, saved, stageIndex, decision)
		if cur, ok := s.todoNow(todoID); ok {
			s.afterParallelDecision(ctx, cur, saved, decision, now)
		}
		return
	}
	s.scheduleSeatTimeout(todoID, stageIndex, saved)
}

// failParallelSeats fails every outstanding seat with reason (no upstream commit, no workspace) and settles.
func (s *Service) failParallelSeats(ctx context.Context, todoID string, stageIndex int, reason string) {
	now := time.Now()
	saved, decision, err := s.updateRolePipeline(ctx, todoID, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if p.Current != stageIndex || len(p.Stages[stageIndex].ParallelRoles) == 0 {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := false
		for _, seat := range append([]assistantwire.RolePipelineVerifySeat(nil), p.Stages[stageIndex].VerifySeats...) {
			if rolepipeline.SeatFailed(p, stageIndex, seat.Role, reason, now) {
				changed = true
			}
		}
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		if dec, resolved := rolepipeline.SettleSeats(p, now); resolved {
			return dec, true, nil
		}
		return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true, nil
	})
	if err != nil || saved == nil {
		s.logf("task %s: parallel verification failure: %v", todoID, err)
		return
	}
	if !decision.Waiting {
		s.releaseResolvedSeats(ctx, todoID, saved, stageIndex, decision)
		if cur, ok := s.todoNow(todoID); ok {
			s.afterParallelDecision(ctx, cur, saved, decision, now)
		}
	}
}

// afterParallelDecision wakes the supervisor for the final pass or dispatches the next/rework stage.
func (s *Service) afterParallelDecision(ctx context.Context, t Todo, p *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, now time.Time) {
	if decision.WaitReview {
		s.markRolePipelineReview(ctx, t, p, now)
		return
	}
	if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
		s.dispatchRoleStage(ctx, t, p)
	}
}

func (s *Service) sendRoleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) {
	agent, ok := rolePipelineAgent(t)
	if !ok {
		return
	}
	var sent agentSendReply
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.call(sendCtx, agent.MachineID, DeviceSessionSend, map[string]any{"session_id": agent.SessionID, "text": rolepipeline.StageMessage(p, stageIndex, string(s.lang(ctx)))}, &sent); err != nil {
		s.logf("task %s: pipeline stage %d message: %v", t.ID, stageIndex+1, err)
	}
}

// dispatchRoleStage sends the current stage's prompt to the to-do's working agent. No agent yet is not an error: the
// document is durable and the app shows the stage waiting. The agent reports back through report_to_supervisor.
func (s *Service) dispatchRoleStage(ctx context.Context, t Todo, p *assistantwire.RolePipeline) {
	if p == nil || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) ||
		p.Current < 0 || p.Current >= len(p.Stages) {
		return
	}
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		go s.dispatchParallelVerify(context.WithoutCancel(ctx), t.ID, p.Current)
		return
	}
	agent, ok := rolePipelineAgent(t)
	if !ok {
		if _, has := rolepipeline.PriorStageSession(p, p.Current); has {
			go s.handoffRoleStage(context.WithoutCancel(ctx), t, p, p.Current)
		}
		return
	}
	if rolepipeline.StageBoundToAgent(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID)) {
		return
	}
	live := rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
	if rolepipeline.StageNeedsNewAgent(live, s.stageLaunch(ctx, string(live.MachineID), p.Stages[p.Current])) {
		go s.handoffRoleStage(context.WithoutCancel(ctx), t, p, p.Current)
		return
	}
	s.sendRoleStageMessage(ctx, t, p, p.Current)
}

func rolePipelineAgent(t Todo) (TodoAgent, bool) {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		a := t.Agents[i]
		if a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a, true
		}
	}
	return TodoAgent{}, false
}

// rolePipelineReport feeds a report_to_supervisor receipt into an active pipeline. The outcome tells the caller
// whether this receipt was an intermediate stage, the final pass, a refusal, or a pipeline that needs the owner.
func (s *Service) rolePipelineReport(ctx context.Context, t Todo, machine, session, kind, head, artifactRef, verdict, summary string, findings, evidence []string, now time.Time) rolePipelineReportOutcome {
	if !s.rolePipelineOn(ctx) {
		return rolePipelineReportOutcome{}
	}
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		return rolePipelineReportOutcome{Note: "Collaboration pipeline: could not read its state: " + err.Error(), Handled: true, Refused: true}
	}
	if p == nil || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) {
		return rolePipelineReportOutcome{}
	}
	if kind != upReportDone && kind != upReportBlocked {
		return rolePipelineReportOutcome{}
	}
	receiptKind := assistantwire.RoleReceiptDone
	if kind == upReportBlocked {
		receiptKind = assistantwire.RoleReceiptBlocked
	}
	in := assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: receiptKind, Head: head, ArtifactRef: artifactRef, Verdict: verdict,
		Summary: summary, Findings: append(append([]string{}, findings...), evidence...),
	}
	if stage := &p.Stages[p.Current]; len(stage.ParallelRoles) > 0 {
		role, ok := rolepipeline.SeatForSession(stage, assistantwire.RolePipelineMachineID(machine), assistantwire.RolePipelineSessionID(session))
		if !ok {
			return rolePipelineReportOutcome{Note: "Collaboration pipeline: only a verification seat's session may report during a parallel verification stage.", Handled: true, Refused: true}
		}
		in.SeatRole = role
	}
	saved, decision, err := s.applyRolePipelineReceipt(ctx, t.ID, in, 0, now)
	if err != nil {
		return rolePipelineReportOutcome{Note: "Collaboration pipeline: receipt not accepted: " + err.Error(), Handled: true, Refused: true}
	}
	if cur, ok := s.todoNow(t.ID); ok && (decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning)) {
		s.dispatchRoleStage(ctx, cur, saved)
	}
	out := rolepipeline.OutcomeFor(decision, in.SeatRole)
	if out.WaitReview {
		if cur, ok := s.todoNow(t.ID); ok {
			s.markRolePipelineReview(ctx, cur, saved, now)
		}
	}
	return out
}

// ---- HTTP ----

func (s *Service) rolePipelineRoutes() {
	s.handle(assistantwire.RouteTodoRolePipeline, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read a pipeline"))
			return
		}
		if !s.rolePipelineOn(r.Context()) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		p, err := s.loadRolePipeline(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", errRolePipelineNotFound)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.handle(assistantwire.RouteTodoRolePipelineStart, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		var in assistantwire.RolePipelineStartRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		t, ok := s.todoNow(r.PathValue("id"))
		if !ok || t.DoneAt != nil || t.Cancelled() {
			apierr.WriteCode(w, http.StatusConflict, "todo_not_open", errors.New("the to-do is not open"))
			return
		}
		p, err := s.createRolePipeline(ctx, t, in, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.handle(assistantwire.RouteTodoRolePipelineReceipt, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		var in assistantwire.RolePipelineReceiptRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		saved, decision, err := s.applyRolePipelineReceipt(ctx, r.PathValue("id"), in.Receipt, in.ExpectedRevision, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		if t, ok := s.todoNow(r.PathValue("id")); ok {
			if decision.WaitReview {
				s.markRolePipelineReview(ctx, t, saved, time.Now())
			}
			if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
				s.dispatchRoleStage(ctx, t, saved)
			}
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved, Decision: &decision})
	})
	s.handle(assistantwire.RouteTodoRolePipelineHotSwap, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		var in assistantwire.RolePipelineHotSwapRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		p, err := s.hotSwapRole(ctx, r.PathValue("id"), in, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.handle(assistantwire.RouteTodoRolePipelineCancel, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.rolePipelineOn(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", errRolePipelineOff)
			return
		}
		p, err := s.loadRolePipeline(ctx, r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", errRolePipelineNotFound)
			return
		}
		if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
			apierr.WriteCode(w, http.StatusConflict, "pipeline_not_running", errors.New("the pipeline is not running"))
			return
		}
		p.State = assistantwire.RolePipelineCancelled
		saved, err := s.saveRolePipeline(ctx, p, p.Revision, time.Now())
		if err != nil {
			rolePipelineWriteError(w, err)
			return
		}
		if p.Current >= 0 && p.Current < len(saved.Stages) {
			s.releaseSeats(ctx, string(saved.TodoID), saved.Stages[p.Current].VerifySeats)
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
	})
	s.handle(assistantwire.RouteTodoRolePipelineRoleCatalog, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read the role catalog"))
			return
		}
		ctx := r.Context()
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.collaborationRoles(ctx)})
	})
	// The catalog moved to /model-roles (Settings › Models edits the live roles). This route stays for N-1 clients
	// that still write the parallel catalog: it accepts their body (so an older card gets its usual answer) and
	// answers the projection instead of storing a second source. Their edits are visible through the same roles.
	s.handle(assistantwire.RouteTodoRolePipelineRoleConfig, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change the role catalog"))
			return
		}
		var in assistantwire.CollaborationRolesConfigRequest
		if err := decodeBody(w, r, &in, rolePipelineBodyMost); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.collaborationRoles(r.Context())})
	})
}

// hotSwapRole changes the current stage's role in place: no new session, so the workspace, worktree and permission
// ceiling stay. The handoff message carries the previous stage's compact result to the agent already working.
func (s *Service) hotSwapRole(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	in.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.Role))))
	if !rolepipeline.ValidRoleSlug(string(in.Role)) {
		return nil, fmt.Errorf("%w: role must be @name", errRolePipelineInvalid)
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errRolePipelineNotFound
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework && p.State != assistantwire.RolePipelineReady {
		return nil, fmt.Errorf("%w: the pipeline is %s", errRolePipelineInvalid, p.State)
	}
	idx := p.Current
	if in.StageIndex > 0 || (in.StageIndex == 0 && len(p.Stages) > 0 && p.Current == 0) {
		if in.StageIndex < 0 || in.StageIndex >= len(p.Stages) {
			return nil, fmt.Errorf("%w: stage_index is out of range", errRolePipelineInvalid)
		}
		idx = in.StageIndex
	}
	stage := &p.Stages[idx]
	if len(stage.ParallelRoles) > 0 {
		return nil, fmt.Errorf("%w: a parallel verification stage cannot be hot-swapped", errRolePipelineInvalid)
	}
	from := stage.Role
	role, known := rolepipeline.Find(s.collaborationRoles(ctx), string(in.Role))
	if !known {
		return nil, fmt.Errorf("%w: role %s is not in the configured collaboration roles", errRolePipelineInvalid, in.Role)
	}
	if role.ReadOnly && (stage.Worktree || stage.Kind == assistantwire.RoleStageImplement) {
		return nil, fmt.Errorf("%w: %s is read-only and cannot take over a writing stage", errRolePipelineInvalid, in.Role)
	}
	if stage.Worktree && !role.Worktree {
		return nil, fmt.Errorf("%w: %s does not support an isolated worktree", errRolePipelineInvalid, in.Role)
	}
	if strings.EqualFold(string(from), string(in.Role)) && in.Runtime == "" && in.Model == "" && in.Launcher == "" {
		return p, nil
	}
	stage.Role = in.Role
	if role.ReadOnly {
		stage.ReadOnly, stage.Worktree = true, false
	}
	machine := ""
	if t, ok := s.todoNow(todoID); ok {
		if agent, working := rolePipelineAgent(t); working {
			machine = agent.MachineID
		}
	}
	launch := s.stageLaunch(ctx, machine, *stage)
	if in.Launcher != "" {
		launch.Launcher = in.Launcher
	}
	if in.Runtime != "" {
		launch.Runtime = in.Runtime
	}
	if in.Model != "" {
		launch.Model = in.Model
	}
	stage.Launcher, stage.Runtime, stage.Model = launch.Launcher, launch.Runtime, launch.Model
	swap := assistantwire.RolePipelineHotSwap{
		StageIndex: idx, FromRole: from, ToRole: in.Role, Runtime: stage.Runtime, Model: stage.Model,
		Launcher: stage.Launcher, Reason: clip(strings.TrimSpace(in.Reason), 300), At: now,
	}
	summary, findings := rolepipeline.HandoffEvidence(p, idx)
	if t, ok := s.todoNow(todoID); ok {
		if agent, working := rolePipelineAgent(t); working {
			live := rolepipeline.LiveStageSession(p, assistantwire.RolePipelineMachineID(agent.MachineID), assistantwire.RolePipelineSessionID(agent.SessionID), agent.Agent, agent.Cwd)
			swapNeedsNew := rolepipeline.StageNeedsNewAgent(live, launch)
			if swapNeedsNew {
				// The new role runs on another runtime, model, permission ceiling or worktree: start a fresh Agent
				// instead of pretending the old one can take the role; the handoff loads this saved stage.
				swap.HandoffSent = true
				p.HotSwaps = append(p.HotSwaps, swap)
				if len(p.HotSwaps) > 20 {
					p.HotSwaps = p.HotSwaps[len(p.HotSwaps)-20:]
				}
				saved, err := s.saveRolePipeline(ctx, p, p.Revision, now)
				if err != nil {
					return nil, err
				}
				go s.handoffRoleStage(context.WithoutCancel(ctx), t, saved, idx)
				return saved, nil
			}
			message := prompts.RenderRoleHotSwap(prompts.RoleHotSwapPrompt{
				Language: string(s.lang(ctx)), Index: idx + 1, Total: len(p.Stages), FromRole: string(from), ToRole: string(in.Role),
				Summary: summary, Findings: strings.Join(findings, "; "), Reason: swap.Reason, Prompt: stage.Prompt,
			})
			var sent agentSendReply
			sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := s.call(sendCtx, agent.MachineID, DeviceSessionSend, map[string]any{"session_id": agent.SessionID, "text": message}, &sent)
			cancel()
			if err != nil {
				s.logf("task %s: role handoff message: %v", todoID, err)
			} else {
				swap.HandoffSent = sent.OK
			}
		}
	}
	p.HotSwaps = append(p.HotSwaps, swap)
	if len(p.HotSwaps) > 20 {
		p.HotSwaps = p.HotSwaps[len(p.HotSwaps)-20:]
	}
	return s.saveRolePipeline(ctx, p, p.Revision, now)
}

func rolePipelineWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRolePipelineOff):
		apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", err)
	case errors.Is(err, errRolePipelineNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", err)
	case errors.Is(err, errRolePipelineConflict):
		apierr.WriteCode(w, http.StatusConflict, "pipeline_conflict", err)
	case errors.Is(err, errRolePipelineInvalid):
		apierr.WriteCode(w, http.StatusBadRequest, "pipeline_invalid", err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	}
}
