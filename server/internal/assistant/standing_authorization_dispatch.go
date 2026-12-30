package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Read grants at dispatch, not while a plan waits to start, so changes made in between apply.
func (s *Service) withStandingAuthorizations(ctx context.Context, machine, cwd, text string, repositories ...string) (string, error) {
	list, err := standing.Read(ctx, s)
	if err != nil {
		return "", fmt.Errorf("read standing authorizations: %w", err)
	}
	return s.withStandingAuthorizationsFromList(ctx, list, machine, cwd, text, repositories...)
}

func (s *Service) withStandingAuthorizationsFromList(ctx context.Context, list standing.StandingAuthorizations, machine, cwd, text string, repositories ...string) (string, error) {
	seen := map[string]bool{}
	var grants []standing.StandingAuthorization
	for _, dir := range append([]string{cwd}, repositories...) {
		scoped, err := standing.InDirectory(ctx, s, list, machine, dir)
		if err != nil {
			return "", fmt.Errorf("read standing authorizations: %w", err)
		}
		for _, g := range scoped {
			if !seen[g.ID] {
				grants, seen[g.ID] = append(grants, g), true
			}
		}
	}
	if len(grants) == 0 {
		return text, nil
	}
	in := prompts.StandingAuthorizations{Text: text, Grants: make([]prompts.StandingAuthorization, 0, len(grants))}
	for _, g := range grants {
		in.Grants = append(in.Grants, prompts.StandingAuthorization{
			ID: g.ID, MachineID: g.MachineID, Directory: g.Directory, Actions: g.Actions, Conditions: g.Conditions,
			Quote: g.Quote, Source: g.Source, GrantedAt: g.GrantedAt.Format(time.RFC3339), Reversible: g.Reversible,
		})
	}
	return prompts.RenderStandingAuthorizations(in), nil
}

var (
	errStandingRequiresCard = errors.New("standing authorizations changed; owner confirmation is required")
	errLaunchClaimMismatch  = errors.New("planned launch target changed before dispatch")
)

func (s *Service) setStandingAuthorizations(ctx context.Context, value json.RawMessage) (*ownChange, error) {
	change, err := standing.Prepare(ctx, s, value)
	if err != nil {
		return nil, err
	}
	if change == nil {
		return &ownChange{summary: "Standing authorizations are unchanged."}, nil
	}
	oldJSON, newJSON, machines, class := change.Preview()
	names := s.machineApprovalNames(ctx, machines)
	cardGroup := func(l i18n.Lang) settings.CardDiffGroup { return change.Card(l, names) }
	return &ownChange{
		applyChecksProposal: true,
		decisionClass:       class,
		preview:             &settingChangePreview{before: settings.RedactJSONForPreview(json.RawMessage(oldJSON)), after: settings.RedactJSONForPreview(json.RawMessage(newJSON))},
		proposalDigest:      settingProposalDigest(standing.Key, "set", oldJSON, newJSON),
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			return settings.NewCardDiff(l, []settings.CardDiffGroup{cardGroup(l)})
		},
		cardText: func(l i18n.Lang) string { return change.Text(l, names) },
		apply: func(ctx context.Context) (string, error) {
			return s.standing.Apply(ctx, s, change)
		},
	}, nil
}

func (s *Service) setAgentCommunication(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var enabled bool
	if json.Unmarshal(raw, &enabled) != nil || string(raw) == "null" {
		return nil, errors.New("agent communication must be true or false")
	}
	before, err := standing.Enabled(ctx, s)
	if err != nil {
		return nil, err
	}
	if before == enabled {
		return &ownChange{summary: "assistant.agent_communication is unchanged."}, nil
	}
	return &ownChange{decisionClass: "outward", cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-agent_communication.setting_change", i18n.Args{"enabled": fmt.Sprint(enabled)})
	}, apply: func(ctx context.Context) (string, error) {
		return s.standing.SetCommunication(ctx, s, enabled)
	}}, nil
}

func (s *Service) standingAuthorizationRoutes() {
	s.handle("GET /api/v1/assistant/standing-authorizations", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-standing_authorizations.full_access"))
			return
		}
		list, err := standing.Read(r.Context(), s)
		if s.store() == nil || err != nil {
			s.logf("standing authorizations: list: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, list)
	})
	s.handle("DELETE /api/v1/assistant/standing-authorizations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-standing_authorizations.full_access"))
			return
		}
		s.standing.Revoke(s, w, r)
	})
}

func standingRevocationBlocksTask(ctx context.Context, s *Service, t PlanTask, extra ...string) (bool, int64, error) {
	list, err := standing.Read(ctx, s)
	if err != nil {
		return true, 0, err
	}
	blocked, _ := standing.Revoked(ctx, s, list, t.Machine, t.Skipped, standingTaskPaths(t, extra...), nil, nil)
	return blocked, list.Revision, nil
}

func standingRevocationBlocksAutoStart(ctx context.Context, s *Service, tasks []PlanTask) (bool, int64) {
	list, err := standing.Read(ctx, s)
	if err != nil || len(list.RevokedScopes) == 0 {
		return err != nil, list.Revision
	}
	blocked := false
	for i := range tasks {
		if b, matched := standing.Revoked(ctx, s, list, tasks[i].Machine, tasks[i].Skipped, standingTaskPaths(tasks[i]), nil, nil); b {
			blocked, tasks[i].StandingConfirmedScopes = true, matched
		}
	}
	return blocked, list.Revision
}

func standingTaskPaths(t PlanTask, extra ...string) []string {
	var repos []string
	targetDir := ""
	if t.WorkspaceResolved != nil {
		targetDir = t.WorkspaceResolved.TargetDir
		for _, repo := range t.WorkspaceResolved.Repositories {
			repos = append(repos, repo.AbsolutePath)
		}
	}
	return cardpolicy.StandingTaskPaths(t.containerWorkspace(), t.scratchWorkspace() || t.spaceWorkspace(), t.Cwd, taskRunDir(t), targetDir, repos, extra)
}
func standingTaskUnverifiedAliases(t PlanTask, sourceCwd string) map[string]string {
	if t.Workspace == nil || t.Workspace.Mode != workspaceNew || t.WorkspaceResolved == nil || !t.WorkspaceResolved.Created {
		return nil
	}
	return cardpolicy.WorktreeUnverifiedAliases(t.Machine, sourceCwd, t.WorkspaceResolved.Path, firstNonEmpty(t.WorkspaceResolved.Branch, t.Workspace.Branch))
}

type standingLaunchHoldError struct {
	machine, target, sourceCwd string
	scopes                     []string
	releasedWorktree           bool
}

func (e *standingLaunchHoldError) Error() string {
	return "standing authorization was revoked for the launch directory; owner confirmation is required"
}

// prepareStandingLaunchAttempt checks standing revocations (exempting only owner-confirmed scope or
// unverified-path keys on Start cards), freezes the launch prompt, and claims the target atomically.
func (s *Service) prepareStandingLaunchAttempt(ctx context.Context, t *PlanTask, sourceCwd, sourceRunDir string, buildPrompt func(standing.StandingAuthorizations) (string, error)) (string, error) {
	list, err := standing.Read(ctx, s)
	if err != nil {
		return "", fmt.Errorf("read standing authorizations: %w", err)
	}
	if t.OwnerStarted && t.planID == "" {
		return buildPrompt(list)
	}
	var confirmed []string
	if t.OwnerStarted {
		confirmed = t.StandingConfirmedScopes
	}
	hold := &standingLaunchHoldError{machine: t.Machine, target: taskRunDir(*t), sourceCwd: sourceCwd}
	aliases := standingTaskUnverifiedAliases(*t, sourceCwd)
	for attempt := range 2 {
		if blocked, matched := standing.Revoked(ctx, s, list, t.Machine, t.Skipped, standingTaskPaths(*t, sourceCwd, sourceRunDir), confirmed, aliases); blocked {
			hold.scopes = cardpolicy.MergeScopeKeys(confirmed, matched)
			return "", hold
		}
		builtPrompt, berr := buildPrompt(list)
		if berr != nil {
			return "", berr
		}
		claimID, changed := "lc_"+randomHex(8), false
		if t.planID != "" {
			changed, err = s.editPlanTask(ctx, t.planID, t.planIndex, &list.Revision, func(pt *PlanTask) error {
				if (t.TodoID != "" && pt.TodoID != t.TodoID) || pt.StandingHoldPlanID != "" || (pt.run != nil && t.run != nil && *pt.run != *t.run) {
					return errLaunchClaimMismatch
				}
				pt.Machine, pt.Cwd, pt.Repo, pt.WorkspaceResolved, pt.LaunchClaimID = t.Machine, t.Cwd, t.Repo, t.WorkspaceResolved, claimID
				return nil
			})
		}
		if t.planID == "" || (errors.Is(err, errPlanNotFound) && list.Revision == 0 && len(list.RevokedScopes) == 0) {
			changed, err = s.standing.CheckLaunch(ctx, s, list.Revision)
			if err != nil && !errors.Is(err, db.ErrSettingRevisionConflict) {
				return "", fmt.Errorf("read standing authorizations: %w", err)
			}
		}
		if errors.Is(err, db.ErrSettingRevisionConflict) && attempt == 0 {
			if list, err = standing.Read(ctx, s); err != nil {
				return "", fmt.Errorf("read standing authorizations: %w", err)
			}
			continue
		} else if errors.Is(err, db.ErrSettingRevisionConflict) {
			return "", hold
		} else if err != nil {
			return "", err
		} else if !changed {
			return "", errLaunchClaimMismatch
		}
		t.LaunchClaimID = claimID
		return builtPrompt, nil
	}
	return "", hold
}

func (s *Service) buildStandingHoldTask(ctx context.Context, conversation string, t PlanTask, target string, scopes []string, releasedWorktree bool, sourceCwd string) (string, PlanTask) {
	holdConv := conversation
	if t.Parent != "" {
		if parent, ok := s.todoNow(t.Parent); ok && parent.Origin != "" {
			holdConv = parent.Origin
		}
	}
	if holdConv == "" {
		holdConv = s.settings(ctx).Main
	}
	holdTask := t
	holdTask.ReuseTodo, holdTask.TodoID, holdTask.ReservedTodoID, holdTask.MachinePolicy = t.TodoID, "", "", machineFixed
	holdTask.Queue, holdTask.Placement, holdTask.StartOpID, holdTask.startAttempt, holdTask.WorkspaceError, holdTask.LaunchClaimID, holdTask.StandingHoldPlanID = nil, nil, "", nil, nil, "", ""
	holdTask.StandingConfirmedScopes = slices.Clone(scopes)
	holdTask.Error, holdTask.ErrorCode, holdTask.ErrorArgs, holdTask.RetryWith = "", "", nil, nil
	holdTask.OwnerStarted, holdTask.UserRequested, holdTask.OwnerRequestedVerified = false, false, false
	if releasedWorktree && sourceCwd != "" {
		holdTask.Cwd, holdTask.WorkspaceResolved = sourceCwd, nil
	} else if t.usesPreparedWorkspace() {
		holdTask.WorkspaceResolved = nil
	}
	holdTask.noteWhy(fmt.Sprintf("Owner confirmation required for %s:%s", t.Machine, firstNonEmpty(target, t.Cwd)))
	return holdConv, holdTask
}

// createStandingHoldPlan holds t's launch for the owner on a card; false, with *err the refusal, when no card could start it.
func (s *Service) createStandingHoldPlan(ctx context.Context, planID, conversation string, i int, t PlanTask, hold *standingLaunchHoldError, release func(), err *error) bool {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	holdID := cardpolicy.StandingHoldPlanID(planID, i, t.TodoID)
	holdConv, holdTask := s.buildStandingHoldTask(wctx, conversation, t, hold.target, hold.scopes, hold.releasedWorktree, hold.sourceCwd)
	if *err = s.refuseUnstartableCard(wctx, &TaskPlan{Tasks: []PlanTask{holdTask}}, permconfirm.OutcomeStartFailed); *err != nil {
		_ = s.patchPlanTask(wctx, planID, i, func(pt *PlanTask) { // its launch is let go, and a released worktree's directory restored
			if pt.StartOpID, pt.LaunchClaimID = "", ""; hold.releasedWorktree && hold.sourceCwd != "" {
				pt.Cwd, pt.WorkspaceResolved = hold.sourceCwd, nil
			}
		})
		return false // the start fails with it, as any other start failure
	}
	if planID != "" {
		if err := s.patchPlanTask(wctx, planID, i, func(pt *PlanTask) {
			if pt.TodoID == t.TodoID || pt.TodoID == "" {
				pt.StartOpID, pt.startAttempt, pt.LaunchClaimID, pt.Queue = "", nil, "", nil
				pt.StandingHoldPlanID, pt.StandingConfirmedScopes = holdID, slices.Clone(hold.scopes)
				if hold.releasedWorktree && hold.sourceCwd != "" {
					pt.Cwd, pt.WorkspaceResolved = hold.sourceCwd, nil
				}
			}
		}); err != nil {
			s.logf("task %s: bind standing hold plan %s: %v", t.TodoID, holdID, err)
		}
	}
	if t.Queue != nil {
		s.todosChanged(wctx)
	}
	if release != nil {
		release()
	}
	s.saveStandingHoldPlanIfAbsent(wctx, holdID, holdConv, holdTask)
	return true
}

func (s *Service) saveStandingHoldPlanIfAbsent(ctx context.Context, holdID, conv string, holdTask PlanTask) {
	if existing, err := s.loadPlan(ctx, holdID); err == nil && existing != nil {
		return
	}
	now := time.Now().UTC()
	holdPlan := &TaskPlan{ID: holdID, Conversation: conv, Tasks: []PlanTask{holdTask}, State: planOpen, CreatedAt: now, UpdatedAt: now}
	if err := s.savePlan(ctx, holdPlan); err != nil {
		s.logf("task %s: save standing hold plan %s: %v", holdTask.ReuseTodo, holdID, err)
		return
	}
	s.appendPlanFeed(ctx, conv, holdPlan, now)
	s.broadcastEvent(ctx, assistantwire.TaskPlanEvent[*TaskPlan]{Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(ctx, s.planWithSuggestion(ctx, holdPlan, s.lang(ctx)))})
	s.scheduleOpenPlanSuspectedRefresh(conv)
}

func persistOpenPlanStandingConfirmedScopes(ctx context.Context, s *Service, id string, tasks []PlanTask) {
	cardpolicy.RetryOpenPlanStandingKeyWrite(id, func() (bool, bool, error) {
		cur, err := s.loadPlan(ctx, id)
		if err != nil {
			return false, false, err
		}
		if cur.State != planOpen || len(cur.Tasks) != len(tasks) {
			return true, false, nil
		}
		changed := false
		for i := range cur.Tasks {
			if merged := cardpolicy.MergeScopeKeys(cur.Tasks[i].StandingConfirmedScopes, tasks[i].StandingConfirmedScopes); !slices.Equal(cur.Tasks[i].StandingConfirmedScopes, merged) {
				cur.Tasks[i].StandingConfirmedScopes, changed = merged, true
			}
		}
		if !changed {
			return true, false, nil
		}
		prev := cur.UpdatedAt
		moved, err := s.movePlanVersion(ctx, cur, planOpen, &prev)
		return moved, !moved, err
	}, s.logf)
}

func (s *Service) ensureStandingHoldPlan(ctx context.Context, p *TaskPlan, i int, pt PlanTask) {
	if existing, err := s.loadPlan(ctx, pt.StandingHoldPlanID); pt.StandingHoldPlanID == "" || (err == nil && existing != nil) {
		return
	}
	if todo, ok := s.todoNow(pt.TodoID); !ok || todo.DoneAt != nil || len(todo.Agents) > 0 {
		return
	}
	holdConv, holdTask := s.buildStandingHoldTask(ctx, p.Conversation, pt, firstNonEmpty(taskRunDir(pt), pt.Cwd), pt.StandingConfirmedScopes, false, "")
	if err := s.refuseUnstartableCard(ctx, &TaskPlan{Tasks: []PlanTask{holdTask}}, permconfirm.OutcomeStartFailed); err != nil { // no card nobody can start
		_, ferr := s.failStartAttempt(ctx, p.ID, i, pt, err.Error())
		s.logf("task %s: standing hold refused: %v (failing it: %v)", pt.TodoID, err, ferr)
		_ = s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) { t.Error, t.StandingHoldPlanID = err.Error(), "" })
		return
	}
	s.saveStandingHoldPlanIfAbsent(ctx, pt.StandingHoldPlanID, holdConv, holdTask)
}
