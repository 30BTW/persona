package assistant

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The multi-role stage pipeline (docs/assistant/collaboration-roles.md "Collaboration roles", Labs: collaboration_roles). One
// ordered document per to-do, kept in Postgres and served to the apps. A stage's agent reports through
// report_to_supervisor (head, artifact_ref, verdict); the manager accepts a receipt only when the stage's contract
// holds, advances to the next stage, or sends the work back for at most max_rework_rounds rounds. The final stage's
// accepted receipt moves the pipeline to pending_review; nothing is inferred from an agent merely stopping.

var (
	errRolePipelineOff      = errors.New("collaboration roles are off")
	errRolePipelineNotFound = errors.New("this to-do has no role pipeline")
	errRolePipelineConflict = errors.New("the role pipeline changed; reload and try again")
	errRolePipelineInvalid  = errors.New("the role pipeline is not valid")
)

const (
	rolePipelineStagesMost   = 6
	rolePipelineReworksMost  = 10
	rolePipelineBodyMost     = 64 << 10
	rolePipelinePromptMost   = 2000
	rolePipelineFindingsMost = 12
)

// rolePipelineBook caches the pipeline documents of this process. The database is the durable copy; a storeless
// manager (unit tests) keeps them here alone.
type rolePipelineBook struct {
	mu     sync.Mutex
	byTodo map[string]*assistantwire.RolePipeline
}

// rolePipelineStore is the database's part of the pipeline; a Store without it keeps the documents in memory.
type rolePipelineStore interface {
	TodoRolePipeline(ctx context.Context, todoID string) (*db.TodoRolePipelineRow, error)
	PutTodoRolePipeline(ctx context.Context, todoID string, pipeline json.RawMessage, expectedRevision int64, at time.Time) (*db.TodoRolePipelineRow, error)
	DeleteTodoRolePipeline(ctx context.Context, todoID string) error
}

// collaborationRoles is the resolved role catalog the apps show (Settings › Models › Collaboration roles). The names
// are generic collaboration roles; a runtime is the standard agent it starts on.
// defaultCollaborationRoles are the generic roles a new assistant starts with. A configured catalog overrides their
// metadata and may add any number of custom @roles.
func defaultCollaborationRoles() []assistantwire.CollaborationRole {
	return []assistantwire.CollaborationRole{
		{Role: "@codeinsight", Name: "Code Insight", Purpose: "Read-only investigation that hands on an artifact.", Kind: assistantwire.RoleStageInvestigate,
			Capability: assistantwire.RoleStageInvestigate, DefaultKind: assistantwire.RoleStageInvestigate, Runtime: "claude", ReadOnly: true,
			DefaultContract: assistantwire.RolePipelineStageContract{Artifact: true}},
		{Role: "@dev", Name: "Developer", Purpose: "Implements the change in an isolated worktree.", Kind: assistantwire.RoleStageImplement,
			Capability: assistantwire.RoleStageImplement, DefaultKind: assistantwire.RoleStageImplement, Runtime: "claude", Worktree: true,
			DefaultContract: assistantwire.RolePipelineStageContract{Commit: true}},
		{Role: "@fast", Name: "Fast Fixer", Purpose: "Small, well-scoped changes on the faster runtime.", Kind: assistantwire.RoleStageImplement,
			Capability: assistantwire.RoleStageImplement, DefaultKind: assistantwire.RoleStageImplement, Runtime: "codex", Worktree: true,
			DefaultContract: assistantwire.RolePipelineStageContract{Commit: true}},
		{Role: "@review", Name: "Reviewer", Purpose: "Checks the exact commit and passes it or sends it back.", Kind: assistantwire.RoleStageReview,
			Capability: assistantwire.RoleStageReview, DefaultKind: assistantwire.RoleStageReview, Runtime: "claude", ReadOnly: true,
			DefaultContract: assistantwire.RolePipelineStageContract{Commit: true, Verdict: true}},
	}
}

func roleStageKind(kind string) bool {
	switch kind {
	case assistantwire.RoleStageInvestigate, assistantwire.RoleStageDesign, assistantwire.RoleStageImplement,
		assistantwire.RoleStageVerify, assistantwire.RoleStageReview, assistantwire.RoleStageCustom:
		return true
	}
	return false
}

// roleContractForKind is the contract a stage of this kind keeps unless its role or the request names another.
func roleContractForKind(kind string) assistantwire.RolePipelineStageContract {
	switch kind {
	case assistantwire.RoleStageInvestigate, assistantwire.RoleStageDesign:
		return assistantwire.RolePipelineStageContract{Artifact: true}
	case assistantwire.RoleStageImplement:
		return assistantwire.RolePipelineStageContract{Commit: true}
	case assistantwire.RoleStageVerify:
		return assistantwire.RolePipelineStageContract{Commit: true, Verdict: true}
	case assistantwire.RoleStageReview:
		return assistantwire.RolePipelineStageContract{Commit: true, Verdict: true}
	default:
		return assistantwire.RolePipelineStageContract{Summary: true}
	}
}

func contractIsZero(c assistantwire.RolePipelineStageContract) bool {
	return !c.Commit && !c.Artifact && !c.Verdict && !c.Summary
}

// collaborationRoles resolves the generic roles and the owner's configured catalog. A configured role with the same
// slug overrides the generic one; another slug is appended as a custom role. A readonly role never advertises worktree
// support.
func (s *Service) collaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	base := defaultCollaborationRoles()
	var configs []assistantwire.CollaborationRoleConfig
	if v, ok := s.settingsLastGood(ctx); ok {
		configs = v.CollaborationRoleCatalog
	}
	if len(configs) == 0 {
		return base
	}
	bySlug := make(map[string]int, len(base)+len(configs))
	out := make([]assistantwire.CollaborationRole, 0, len(base)+len(configs))
	for _, r := range base {
		bySlug[strings.ToLower(string(r.Role))] = len(out)
		out = append(out, r)
	}
	for _, cfg := range configs {
		slug := strings.ToLower(strings.TrimSpace(string(cfg.Role)))
		if !roleSlug.MatchString(slug) {
			continue
		}
		if slug == "@codeinsight" || slug == "@dev" || slug == "@fast" || slug == "@review" {
			cfg.Role = assistantwire.CollaborationRoleSlug(slug)
		}
		idx, exists := bySlug[slug]
		var r assistantwire.CollaborationRole
		if exists {
			r = out[idx]
		} else {
			r = assistantwire.CollaborationRole{Role: assistantwire.CollaborationRoleSlug(slug), Kind: assistantwire.RoleStageCustom, Capability: assistantwire.RoleStageCustom,
				DefaultKind: assistantwire.RoleStageCustom, Runtime: "claude", Custom: true}
		}
		if n := strings.TrimSpace(cfg.Name); n != "" {
			r.Name = n
		}
		if p := strings.TrimSpace(cfg.Purpose); p != "" {
			r.Purpose = p
		}
		if a := strings.TrimSpace(cfg.Avoid); a != "" {
			r.Avoid = a
		}
		kind := strings.TrimSpace(string(cfg.Kind))
		if kind == "" {
			kind = strings.TrimSpace(cfg.Capability)
		}
		if roleStageKind(kind) {
			r.Kind, r.Capability, r.DefaultKind = assistantwire.RolePipelineStageKind(kind), kind, assistantwire.RolePipelineStageKind(kind)
		}
		if rt := strings.TrimSpace(cfg.Runtime); rt != "" {
			r.Runtime = rt
		}
		if m := strings.TrimSpace(cfg.Model); m != "" {
			r.Model = m
		}
		if d := strings.TrimSpace(cfg.DelegationMode); d != "" {
			r.DelegationMode = d
		}
		if cfg.ReadOnly != nil {
			r.ReadOnly = bool(*cfg.ReadOnly)
		}
		if cfg.Worktree != nil {
			r.Worktree = bool(*cfg.Worktree)
		}
		if cfg.DefaultContract != nil {
			r.DefaultContract = *cfg.DefaultContract
		} else if contractIsZero(r.DefaultContract) {
			r.DefaultContract = roleContractForKind(string(r.Kind))
		}
		if r.ReadOnly || r.Kind == assistantwire.RoleStageReview || r.Kind == assistantwire.RoleStageVerify {
			r.ReadOnly, r.Worktree = true, false
		}
		if exists {
			out[idx] = r
		} else {
			bySlug[slug] = len(out)
			out = append(out, r)
		}
	}
	return out
}

func collaborationRoleFor(roles []assistantwire.CollaborationRole, role string) (assistantwire.CollaborationRole, bool) {
	for _, r := range roles {
		if strings.EqualFold(string(r.Role), role) {
			return r, true
		}
	}
	return assistantwire.CollaborationRole{}, false
}

var roleSlug = lazyre.New(`^@[a-z][a-z0-9-]{0,31}$`)

// rolePipelineOn is the Labs switch that gates every route and every automatic advance.
func (s *Service) rolePipelineOn(ctx context.Context) bool {
	v := s.settings(ctx)
	return v.CollaborationRoles != nil && *v.CollaborationRoles
}

// defaultRoleStageTemplate is the three-stage bug-fix pipeline a plan asks for when it enables a pipeline without
// naming its stages. The prompts are the agent-facing instructions of each stage.
func defaultRoleStageTemplate() []assistantwire.RolePipelineStage {
	return []assistantwire.RolePipelineStage{
		{ID: "investigate", Kind: assistantwire.RoleStageInvestigate, Role: "@codeinsight", Runtime: "claude",
			Prompt:   "Find the failing path, the smallest safe fix and the tests that prove it. Hand on your findings as an artifact.",
			Contract: assistantwire.RolePipelineStageContract{Artifact: true}},
		{ID: "implement", Kind: assistantwire.RoleStageImplement, Role: "@dev", Runtime: "claude",
			Prompt:   "Implement the fix in this task's isolated worktree, add the regression test, and commit it. Report the full commit SHA.",
			Contract: assistantwire.RolePipelineStageContract{Commit: true}},
		{ID: "review", Kind: assistantwire.RoleStageReview, Role: "@review", Runtime: "claude",
			Prompt:   "Review exactly the reported commit: correctness, regressions, tests and scope. Pass it, or list every blocking problem and send it back.",
			Contract: assistantwire.RolePipelineStageContract{Commit: true, Verdict: true}},
	}
}

// defaultRoleStageTemplateFor picks the default bug-fix stages from the configured roles: the generic three when
// they exist, else the best available readonly, writing and verdict roles.
func defaultRoleStageTemplateFor(roles []assistantwire.CollaborationRole) []assistantwire.RolePipelineStage {
	if has := func(slug string) bool { _, ok := collaborationRoleFor(roles, slug); return ok }; has("@codeinsight") && has("@dev") && has("@review") {
		return defaultRoleStageTemplate()
	}
	var read, write, check *assistantwire.CollaborationRole
	for i := range roles {
		r := &roles[i]
		switch {
		case read == nil && r.ReadOnly && r.DefaultContract.Verdict == false:
			read = r
		case write == nil && !r.ReadOnly:
			write = r
		case check == nil && r.DefaultContract.Verdict:
			check = r
		}
	}
	out := make([]assistantwire.RolePipelineStage, 0, 3)
	add := func(r *assistantwire.CollaborationRole, kind assistantwire.RolePipelineStageKind, prompt string) {
		if r == nil {
			return
		}
		contract := r.DefaultContract
		if contractIsZero(contract) {
			contract = roleContractForKind(string(kind))
		}
		out = append(out, assistantwire.RolePipelineStage{ID: assistantwire.RolePipelineStageID(r.Role), Kind: kind, Role: r.Role, Runtime: r.Runtime, Model: r.Model,
			ReadOnly: r.ReadOnly, Worktree: r.Worktree && !r.ReadOnly, Prompt: prompt, Contract: contract})
	}
	if read != nil {
		add(read, read.Kind, "Investigate the task read-only and hand on the findings as an artifact.")
	}
	if write != nil && (read == nil || write.Role != read.Role) {
		add(write, assistantwire.RoleStageImplement, "Implement the change, prove it with the tests, and commit it.")
	}
	if check != nil && (read == nil || check.Role != read.Role) && (write == nil || check.Role != write.Role) {
		add(check, check.Kind, "Check the exact produced work and pass it or send it back with findings.")
	}
	if len(out) == 0 {
		return defaultRoleStageTemplate()
	}
	return out
}

// rolePipelineStartRequest turns a planned task's spec into the pipeline creation request. False keeps the ordinary
// single-agent start (no spec, or enabled false).
func rolePipelineStartRequest(spec *assistantwire.RolePipelinePlanSpec, roles []assistantwire.CollaborationRole) (assistantwire.RolePipelineStartRequest, bool) {
	if spec == nil || !spec.Enabled {
		return assistantwire.RolePipelineStartRequest{}, false
	}
	stages := spec.Stages
	if len(stages) == 0 {
		stages = defaultRoleStageTemplateFor(roles)
	}
	return assistantwire.RolePipelineStartRequest{Stages: stages, MaxReworkRounds: spec.MaxReworkRounds}, true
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

// normalizeRolePipeline validates a creation request into the ready document. Stage kinds may be any of the six
// capabilities; the role's metadata supplies its kinds, runtime, readonly ceiling, worktree support and default
// contract when the request omits them. One to six stages are allowed, with no special final review requirement.
func normalizeRolePipeline(todoID string, title string, in assistantwire.RolePipelineStartRequest, maxRework int, now time.Time, roles []assistantwire.CollaborationRole) (*assistantwire.RolePipeline, error) {
	if len(in.Stages) == 0 || len(in.Stages) > rolePipelineStagesMost {
		return nil, fmt.Errorf("%w: give between 1 and %d stages", errRolePipelineInvalid, rolePipelineStagesMost)
	}
	stages := make([]assistantwire.RolePipelineStage, 0, len(in.Stages))
	for i, st := range in.Stages {
		pos := i + 1
		st.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(st.Role))))
		if !roleSlug.MatchString(string(st.Role)) {
			return nil, fmt.Errorf("%w: stage %d needs a role such as @dev", errRolePipelineInvalid, pos)
		}
		role, known := collaborationRoleFor(roles, string(st.Role))
		if !known {
			return nil, fmt.Errorf("%w: stage %d role %s is not in the configured collaboration roles", errRolePipelineInvalid, pos, st.Role)
		}
		kind := strings.TrimSpace(string(st.Kind))
		if kind == "" {
			kind = string(role.Kind)
		}
		if kind == "" {
			kind = role.Capability
		}
		if kind == "" {
			kind = assistantwire.RoleStageCustom
		}
		if !roleStageKind(kind) {
			return nil, fmt.Errorf("%w: stage %d kind must be investigate, design, implement, verify, review or custom", errRolePipelineInvalid, pos)
		}
		st.Kind = assistantwire.RolePipelineStageKind(kind)
		if role.ReadOnly {
			if st.Worktree || kind == assistantwire.RoleStageImplement {
				return nil, fmt.Errorf("%w: stage %d role %s is read-only and cannot write in a worktree", errRolePipelineInvalid, pos, st.Role)
			}
			st.ReadOnly, st.Worktree = true, false
		} else if st.Worktree && !role.Worktree {
			return nil, fmt.Errorf("%w: stage %d role %s does not support a worktree", errRolePipelineInvalid, pos, st.Role)
		}
		if st.ReadOnly && (st.Worktree || kind == assistantwire.RoleStageImplement) {
			return nil, fmt.Errorf("%w: stage %d is read-only and cannot write", errRolePipelineInvalid, pos)
		}
		if kind == assistantwire.RoleStageImplement && !st.ReadOnly {
			st.Worktree = true
		}
		if st.ID == "" {
			st.ID = assistantwire.RolePipelineStageID(fmt.Sprintf("stage-%d-%s", pos, kind))
		}
		st.Prompt = strings.TrimSpace(st.Prompt)
		if st.Prompt == "" {
			return nil, fmt.Errorf("%w: stage %d needs a prompt", errRolePipelineInvalid, pos)
		}
		if len([]rune(st.Prompt)) > rolePipelinePromptMost {
			return nil, fmt.Errorf("%w: stage %d prompt is too long", errRolePipelineInvalid, pos)
		}
		if contractIsZero(st.Contract) {
			if !contractIsZero(role.DefaultContract) {
				st.Contract = role.DefaultContract
			} else {
				st.Contract = roleContractForKind(kind)
			}
		}
		if st.Runtime == "" {
			st.Runtime = role.Runtime
		}
		if st.Model == "" {
			st.Model = role.Model
		}
		stages = append(stages, st)
	}
	rounds := maxRework
	if in.MaxReworkRounds != nil {
		rounds = *in.MaxReworkRounds
	}
	if rounds < 0 || rounds > rolePipelineReworksMost {
		return nil, fmt.Errorf("%w: max_rework_rounds must be 0 to %d", errRolePipelineInvalid, rolePipelineReworksMost)
	}
	return &assistantwire.RolePipeline{
		TodoID: assistantwire.RolePipelineTodoID(todoID), Title: title, Stages: stages, MaxReworkRounds: rounds,
		State: assistantwire.RolePipelineRunning, Current: 0, CreatedAt: now, UpdatedAt: now,
	}, nil
}

// decideRolePipeline is the pure progression rule: contract, then pass, rework or wait. It appends the attempt and
// returns what changed; a refused receipt (a bad stage, a commit that is not the one reviewed) leaves the document
// untouched and says why.
func decideRolePipeline(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt, now time.Time) (assistantwire.RolePipelineDecision, error) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
		return decision, fmt.Errorf("%w: the pipeline is %s", errRolePipelineInvalid, p.State)
	}
	if in.StageIndex != p.Current {
		return decision, fmt.Errorf("%w: stage_index must be the current stage %d", errRolePipelineInvalid, p.Current)
	}
	if in.Kind != assistantwire.RoleReceiptDone && in.Kind != assistantwire.RoleReceiptBlocked {
		return decision, fmt.Errorf("%w: kind must be done or blocked", errRolePipelineInvalid)
	}
	stage := p.Stages[p.Current]
	in.Head = strings.ToLower(strings.TrimSpace(in.Head))
	in.ArtifactRef = strings.TrimSpace(in.ArtifactRef)
	in.Verdict = strings.TrimSpace(in.Verdict)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Findings = cleanRoleFindings(in.Findings)
	attempt := assistantwire.RolePipelineAttempt{
		StageIndex: p.Current, Role: stage.Role, Kind: in.Kind, Round: p.ReworkRounds + 1,
		Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: in.Verdict, Summary: in.Summary,
		Findings: in.Findings, At: now,
	}
	refuse := func(reason string) (assistantwire.RolePipelineDecision, error) {
		attempt.Accepted, attempt.Reason = false, reason
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return decision, fmt.Errorf("%w: %s", errRolePipelineInvalid, reason)
	}
	if in.Kind == assistantwire.RoleReceiptBlocked {
		attempt.Accepted, attempt.Reason = false, "blocked"
		p.Attempts = appendAttempt(p.Attempts, attempt)
		p.State = assistantwire.RolePipelineNeedsUser
		p.UpdatedAt = now
		decision.State, decision.Reason = p.State, "blocked"
		return decision, nil
	}
	if stage.Contract.Commit {
		if !fullCommitID(in.Head) {
			return refuse("a full commit head (40 or 64 hex characters) is required")
		}
		if stage.Contract.Verdict {
			want := lastProducedHead(p)
			if want != "" && want != in.Head {
				return refuse(fmt.Sprintf("the stage must name the exact produced commit %s", want))
			}
		}
	}
	if stage.Contract.Artifact && in.ArtifactRef == "" {
		return refuse("an artifact_ref is required")
	}
	if stage.Contract.Summary || !stage.Contract.Commit && !stage.Contract.Artifact && !stage.Contract.Verdict {
		if in.Summary == "" && in.ArtifactRef == "" {
			return refuse("a summary or artifact_ref is required")
		}
	}
	if stage.Contract.Verdict {
		if in.Verdict != assistantwire.RoleVerdictPass && in.Verdict != assistantwire.RoleVerdictChanges {
			return refuse("verdict must be pass or changes")
		}
	}
	if stage.Contract.Verdict && in.Verdict == assistantwire.RoleVerdictChanges {
		attempt.Accepted = true
		if p.ReworkRounds >= p.MaxReworkRounds {
			attempt.Reason = "rework budget exhausted"
			p.Attempts = appendAttempt(p.Attempts, attempt)
			p.State = assistantwire.RolePipelineNeedsUser
			p.UpdatedAt = now
			decision.State, decision.Reason = p.State, attempt.Reason
			return decision, nil
		}
		to := -1
		if in.ReworkToStage != nil {
			if *in.ReworkToStage < 0 || *in.ReworkToStage >= p.Current {
				return refuse("rework_to_stage must name an earlier stage")
			}
			to = *in.ReworkToStage
		}
		if to < 0 {
			to = previousProducingStage(p, p.Current)
		}
		p.ReworkRounds++
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{
			FromStage: p.Current, ToStage: to, Round: p.ReworkRounds, Findings: in.Findings,
			Head: in.Head, ArtifactRef: in.ArtifactRef, Summary: in.Summary, At: now,
		})
		p.Current = to
		p.State = assistantwire.RolePipelineStateRework
		p.Attempts = appendAttempt(p.Attempts, attempt)
		p.UpdatedAt = now
		decision.Accepted, decision.Rework, decision.NextStage = true, true, to
		decision.State, decision.ReworkRound = p.State, p.ReworkRounds
		return decision, nil
	}
	// Passed this stage.
	attempt.Accepted = true
	p.Attempts = appendAttempt(p.Attempts, attempt)
	if stage.Contract.Commit && !stage.Contract.Verdict {
		p.StageHeads = ensureStageHeads(p.StageHeads, len(p.Stages))
		p.StageHeads[p.Current] = in.Head
	}
	p.UpdatedAt = now
	decision.Accepted = true
	if p.Current == len(p.Stages)-1 {
		p.State = assistantwire.RolePipelinePendingReview
		decision.State, decision.WaitReview, decision.NextStage = p.State, true, p.Current
		return decision, nil
	}
	p.Current++
	p.State = assistantwire.RolePipelineRunning
	decision.NextStage, decision.State = p.Current, p.State
	return decision, nil
}

func appendAttempt(list []assistantwire.RolePipelineAttempt, a assistantwire.RolePipelineAttempt) []assistantwire.RolePipelineAttempt {
	list = append(list, a)
	if len(list) > 40 {
		list = list[len(list)-40:]
	}
	return list
}

func ensureStageHeads(heads []string, n int) []string {
	if len(heads) >= n {
		return heads
	}
	return append(heads, make([]string, n-len(heads))...)
}

// lastProducedHead is the newest accepted commit from a stage that produces one (commit without a verdict). A
// reviewing or verifying stage may name only that commit.
func lastProducedHead(p *assistantwire.RolePipeline) string {
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if !a.Accepted || a.Head == "" || a.StageIndex >= len(p.Stages) {
			continue
		}
		st := p.Stages[a.StageIndex]
		if st.Contract.Commit && !st.Contract.Verdict {
			return a.Head
		}
	}
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if i < len(p.Stages) && p.StageHeads[i] != "" && p.Stages[i].Contract.Commit && !p.Stages[i].Contract.Verdict {
			return p.StageHeads[i]
		}
	}
	return ""
}

// previousProducingStage is the stage a changes verdict returns to: the nearest earlier commit-producing stage, else
// the stage immediately before it (never below zero).
func previousProducingStage(p *assistantwire.RolePipeline, current int) int {
	for i := current - 1; i >= 0; i-- {
		st := p.Stages[i]
		if st.Contract.Commit && !st.Contract.Verdict {
			return i
		}
	}
	if current > 0 {
		return current - 1
	}
	return 0
}

func fullCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func cleanRoleFindings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, f := range in {
		f = strings.TrimSpace(f)
		if f == "" || slices.Contains(out, f) {
			continue
		}
		out = append(out, clip(f, 500))
		if len(out) == rolePipelineFindingsMost {
			break
		}
	}
	return out
}

// ---- Service state ----

func (s *Service) rolePipelineStore() rolePipelineStore {
	st, _ := s.store().(rolePipelineStore)
	return st
}

func cloneRolePipeline(p *assistantwire.RolePipeline) *assistantwire.RolePipeline {
	if p == nil {
		return nil
	}
	b, _ := json.Marshal(p)
	var out assistantwire.RolePipeline
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return &out
}

// rolePipelineBatchStore is a store that can read several to-dos' pipelines in one query. The list projection uses
// it so a page of to-dos never makes one read per row; a store without it simply has no summaries for rows this
// manager has not loaded yet.
type rolePipelineBatchStore interface {
	TodoRolePipelines(ctx context.Context, todoIDs []string) ([]*db.TodoRolePipelineRow, error)
}

// rolePipelineSummaryOf projects the durable document into the compact form a to-do carries.
func rolePipelineSummaryOf(p *assistantwire.RolePipeline) *assistantwire.RolePipelineSummary {
	if p == nil {
		return nil
	}
	acceptedDone := map[int]bool{}
	for _, a := range p.Attempts {
		if a.Accepted && a.Kind == assistantwire.RoleReceiptDone {
			acceptedDone[a.StageIndex] = true
		}
	}
	// A sent-back stage and its finding are an active rework signal, not history: once the rework passes and the
	// pipeline waits in pending review, the compact rail must show every stage done and no failing review.
	reworkActive := p.State == assistantwire.RolePipelineStateRework || p.State == assistantwire.RolePipelineNeedsUser
	sentBack := map[int]bool{}
	var reworkFinding string
	if reworkActive {
		if n := len(p.Reworks); n > 0 {
			last := p.Reworks[n-1]
			sentBack[last.FromStage] = true
			if len(last.Findings) > 0 {
				reworkFinding = last.Findings[0]
			}
		}
	}
	live := p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework || p.State == assistantwire.RolePipelineReady
	stages := make([]assistantwire.RolePipelineSummaryStage, len(p.Stages))
	for i, st := range p.Stages {
		done := acceptedDone[i] || (p.State != assistantwire.RolePipelineCancelled && i < p.Current)
		if (p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted) && i == p.Current {
			done = true
		}
		stages[i] = assistantwire.RolePipelineSummaryStage{ID: st.ID, Kind: st.Kind, Role: st.Role, Runtime: st.Runtime,
			Done: done, Current: live && i == p.Current, SentBack: sentBack[i]}
	}
	lastHead := ""
	for i := len(p.StageHeads) - 1; i >= 0; i-- {
		if p.StageHeads[i] != "" {
			lastHead = p.StageHeads[i]
			break
		}
	}
	lastArtifact := ""
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := &p.Attempts[i]
		if lastHead == "" {
			lastHead = a.Head
		}
		if lastArtifact == "" {
			lastArtifact = a.ArtifactRef
		}
	}
	lastFinding := reworkFinding
	var lastSwap *assistantwire.RolePipelineSummarySwap
	if len(p.HotSwaps) > 0 {
		h := p.HotSwaps[len(p.HotSwaps)-1]
		lastSwap = &assistantwire.RolePipelineSummarySwap{FromRole: h.FromRole, ToRole: h.ToRole}
	}
	return &assistantwire.RolePipelineSummary{State: p.State, Current: p.Current, Total: len(p.Stages),
		ReworkRounds: p.ReworkRounds, MaxReworkRounds: p.MaxReworkRounds, Stages: stages,
		LastHead: lastHead, LastArtifact: lastArtifact, LastFinding: lastFinding, LastSwap: lastSwap,
		UpdatedAt: p.UpdatedAt}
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
			summaries[id] = rolePipelineSummaryOf(p)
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
					summaries[row.TodoID] = rolePipelineSummaryOf(&p)
				}
				if len(loaded) > 0 {
					s.rolePipelines.mu.Lock()
					if s.rolePipelines.byTodo == nil {
						s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
					}
					for id, p := range loaded {
						if s.rolePipelines.byTodo[id] == nil {
							s.rolePipelines.byTodo[id] = cloneRolePipeline(p)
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
		out := cloneRolePipeline(p)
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
	s.rolePipelines.byTodo[todoID] = cloneRolePipeline(&p)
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
		if expected != 0 && expected != p.Revision {
			return nil, errRolePipelineConflict
		}
		p.Revision++
	}
	s.rolePipelines.mu.Lock()
	if s.rolePipelines.byTodo == nil {
		s.rolePipelines.byTodo = map[string]*assistantwire.RolePipeline{}
	}
	s.rolePipelines.byTodo[string(p.TodoID)] = cloneRolePipeline(p)
	s.rolePipelines.mu.Unlock()
	// The rollout plane reads the compact projection on the to-do list; a stage change is a to-do change, so every
	// open Main chat, direction tray, task board and /todos row follows without a per-row request.
	s.todosChanged(ctx)
	return cloneRolePipeline(p), nil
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
	p, err := normalizeRolePipeline(todo.ID, cmpOr(in.Title, todo.Title), in, maxReworkRoundsOf(s.settings(ctx)), now, s.collaborationRoles(ctx))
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

// applyRolePipelineReceipt decides one receipt and saves the result; a conflict is retried once on a fresh read.
func (s *Service) applyRolePipelineReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	for attempt := 0; attempt < 2; attempt++ {
		p, err := s.loadRolePipeline(ctx, todoID)
		if err != nil {
			return nil, assistantwire.RolePipelineDecision{}, err
		}
		if p == nil {
			return nil, assistantwire.RolePipelineDecision{}, errRolePipelineNotFound
		}
		if expected != 0 && p.Revision != expected {
			return nil, assistantwire.RolePipelineDecision{}, errRolePipelineConflict
		}
		decision, err := decideRolePipeline(p, in, now)
		if err != nil {
			return p, decision, err
		}
		saved, err := s.saveRolePipeline(ctx, p, p.Revision, now)
		if errors.Is(err, errRolePipelineConflict) {
			continue
		}
		if err != nil {
			return nil, decision, err
		}
		return saved, decision, nil
	}
	return nil, assistantwire.RolePipelineDecision{}, errRolePipelineConflict
}

// rolePipelineBlocksReview is true while a pipeline still runs and its final contract has not passed. An agent that
// stops in the middle of a stage is not a finished task, and must not wake the supervisor for task_review.
func (s *Service) rolePipelineBlocksReview(ctx context.Context, t Todo) (bool, string) {
	if !s.rolePipelineOn(ctx) {
		return false, ""
	}
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil || p == nil || rolePipelineFinalPassed(p) {
		return false, ""
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework && p.State != assistantwire.RolePipelineReady {
		return false, ""
	}
	stage := "the current stage"
	if p.Current >= 0 && p.Current < len(p.Stages) {
		stage = fmt.Sprintf("stage %d (%s)", p.Current+1, p.Stages[p.Current].Role)
	}
	return true, "Collaboration pipeline: " + stage + " has not passed its contract yet; it is not ready for task_review."
}

// rolePipelineReportOutcome says what a report receipt did, so reportToSupervisor does not mistake an intermediate
// stage's receipt for the whole task finishing.
type rolePipelineReportOutcome struct {
	Note         string
	Handled      bool
	Refused      bool
	WaitReview   bool
	NeedsUser    bool
	Intermediate bool
}

// rolePipelineFinalPassed reports whether the final stage has an accepted done receipt; pending_review and completed
// are settled by definition once a supervisor accepts.
func rolePipelineFinalPassed(p *assistantwire.RolePipeline) bool {
	if p == nil {
		return false
	}
	if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted {
		return true
	}
	final := len(p.Stages) - 1
	for _, a := range p.Attempts {
		if a.StageIndex == final && a.Accepted && a.Kind == assistantwire.RoleReceiptDone {
			return true
		}
	}
	return false
}

// rolePipelineWaitsForVerdict reports a pipeline whose own review/verify stage owns acceptance.
func rolePipelineHasVerdictStage(p *assistantwire.RolePipeline) bool {
	if p == nil || p.State == assistantwire.RolePipelineCancelled {
		return false
	}
	for _, st := range p.Stages {
		if st.Contract.Verdict || st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify {
			return true
		}
	}
	return false
}

// syncRolePipelineTaskReview makes task_review authoritative over a pipeline that reached pending_review: an
// acceptance settles it, a cancellation cancels it, and a supervisor rework reopens the previous producing stage with
// that note so the rail follows the real review instead of lingering.
func (s *Service) syncRolePipelineTaskReview(ctx context.Context, t Todo, verdict, note string, now time.Time) {
	p, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil || p == nil || p.State == assistantwire.RolePipelineCancelled {
		return
	}
	switch verdict {
	case reviewAccepted:
		if p.State == assistantwire.RolePipelineCompleted {
			return
		}
		p.State = assistantwire.RolePipelineCompleted
	case reviewCancelled:
		p.State = assistantwire.RolePipelineCancelled
	case reviewRework:
		if p.State != assistantwire.RolePipelinePendingReview && p.State != assistantwire.RolePipelineNeedsUser && p.State != assistantwire.RolePipelineCompleted {
			return
		}
		from := p.Current
		target := previousProducingStage(p, from)
		if target < 0 {
			return
		}
		p.ReworkRounds++
		findings := []string{}
		if strings.TrimSpace(note) != "" {
			findings = append(findings, clip(oneLine(note), 300))
		}
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{FromStage: from, ToStage: target, Round: p.ReworkRounds,
			Findings: findings, Head: lastProducedHead(p), At: now})
		p.Current, p.State = target, assistantwire.RolePipelineStateRework
	default:
		return
	}
	saved, err := s.saveRolePipeline(ctx, p, p.Revision, now)
	if err != nil {
		s.logf("task %s: task_review pipeline sync: %v", t.ID, err)
		return
	}
	if verdict == reviewRework {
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
func (s *Service) bindRoleStageSession(ctx context.Context, todoID string, stageIndex int, machineID, sessionID, agent, model, cwd string, readonly, worktree bool, now time.Time) {
	if sessionID == "" {
		return
	}
	p, err := s.loadRolePipeline(ctx, todoID)
	if err != nil || p == nil || stageIndex < 0 || stageIndex >= len(p.Stages) {
		return
	}
	for _, prev := range p.StageSessions {
		if prev.StageIndex == stageIndex && prev.SessionID == assistantwire.RolePipelineSessionID(sessionID) && prev.MachineID == assistantwire.RolePipelineMachineID(machineID) {
			return
		}
	}
	stage := p.Stages[stageIndex]
	p.StageSessions = append(p.StageSessions, assistantwire.RolePipelineStageSession{StageIndex: stageIndex,
		MachineID: assistantwire.RolePipelineMachineID(machineID), SessionID: assistantwire.RolePipelineSessionID(sessionID), Agent: agent, Model: cmpOr(model, stage.Model), Cwd: cwd,
		ReadOnly: readonly, Worktree: worktree, At: now})
	if _, err := s.saveRolePipeline(ctx, p, p.Revision, now); err != nil {
		s.logf("task %s: bind stage %d session: %v", todoID, stageIndex+1, err)
	}
}

// stageBoundToAgent says the current stage's prompt was delivered as the first prompt of this exact session.
func stageBoundToAgent(p *assistantwire.RolePipeline, agent TodoAgent) bool {
	if p == nil || p.Current < 0 || p.Current >= len(p.Stages) {
		return false
	}
	for _, ss := range p.StageSessions {
		if ss.StageIndex == p.Current && ss.MachineID == assistantwire.RolePipelineMachineID(agent.MachineID) && ss.SessionID == assistantwire.RolePipelineSessionID(agent.SessionID) {
			return true
		}
	}
	return false
}

// stageSessionFor returns the Agent metadata a stage started on.
func stageSessionFor(p *assistantwire.RolePipeline, index int) (assistantwire.RolePipelineStageSession, bool) {
	for i := len(p.StageSessions) - 1; i >= 0; i-- {
		if p.StageSessions[i].StageIndex == index {
			return p.StageSessions[i], true
		}
	}
	return assistantwire.RolePipelineStageSession{}, false
}

// liveRoleStageSession is the newest recorded stage session for the Agent currently linked to the to-do, or a synthetic
// one from the link itself when that session predates stage-session recording. Stage advances and rework must compare
// this live session, not whichever stage the document happens to name.
func liveRoleStageSession(p *assistantwire.RolePipeline, agent TodoAgent) assistantwire.RolePipelineStageSession {
	if p != nil {
		for i := len(p.StageSessions) - 1; i >= 0; i-- {
			ss := p.StageSessions[i]
			if ss.MachineID == assistantwire.RolePipelineMachineID(agent.MachineID) && ss.SessionID == assistantwire.RolePipelineSessionID(agent.SessionID) {
				return ss
			}
		}
	}
	return assistantwire.RolePipelineStageSession{MachineID: assistantwire.RolePipelineMachineID(agent.MachineID), SessionID: assistantwire.RolePipelineSessionID(agent.SessionID),
		Agent: agent.Agent, Cwd: agent.Cwd}
}

// existingPipelineWorktree is the worktree a pipeline already created, preferring one recorded for the target stage.
func existingPipelineWorktree(p *assistantwire.RolePipeline, stageIndex int) string {
	if p != nil {
		for i := len(p.StageSessions) - 1; i >= 0; i-- {
			ss := p.StageSessions[i]
			if ss.StageIndex == stageIndex && ss.Worktree && ss.Cwd != "" {
				return ss.Cwd
			}
		}
		for i := len(p.StageSessions) - 1; i >= 0; i-- {
			ss := p.StageSessions[i]
			if ss.Worktree && ss.Cwd != "" {
				return ss.Cwd
			}
		}
	}
	return ""
}

// roleStageNeedsNewAgent compares the stage's launch requirements with the session that ran the previous stage. A
// read-only review keeps the writable worktree it must inspect; a writable stage needs an isolated worktree when the
// previous session only read. A runtime or model change is always incompatible.
func roleStageNeedsNewAgent(prev assistantwire.RolePipelineStageSession, stage assistantwire.RolePipelineStage) bool {
	if prev.SessionID == "" {
		return false
	}
	if stage.Runtime != "" && prev.Agent != "" && !strings.EqualFold(stage.Runtime, prev.Agent) {
		return true
	}
	if stage.Model != "" && prev.Model != "" && stage.Model != prev.Model {
		return true
	}
	if stage.ReadOnly != prev.ReadOnly {
		return true
	}
	if stage.Worktree && !prev.Worktree {
		return true
	}
	return false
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
	agent, linked := rolePipelineAgent(t)
	if !linked {
		return
	}
	prev := liveRoleStageSession(p, agent)
	stage := p.Stages[stageIndex]
	if !roleStageNeedsNewAgent(prev, stage) {
		s.sendRoleStageMessage(ctx, t, p, stageIndex)
		return
	}
	cwd := prev.Cwd
	if cwd == "" {
		cwd = agent.Cwd
	}
	if stage.Worktree {
		switch {
		case prev.Worktree && prev.Cwd != "":
			cwd = prev.Cwd
		case existingPipelineWorktree(p, stageIndex) != "":
			cwd = existingPipelineWorktree(p, stageIndex)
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
	if stage.ReadOnly {
		permission = "plan"
	}
	params := map[string]any{"cwd": cwd, "prompt": s.roleStageMessage(ctx, t, p, stageIndex), "tab_name": localTabName(t.Title),
		"launcher": stage.Runtime, "runtime": stage.Runtime, "model": stage.Model, "permission_mode": permission}
	if stage.ReadOnly {
		params["readonly"] = true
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
	sid, runtime := res.Session.SessionID, cmpOr(res.Session.Agent, stage.Runtime)
	s.bindRoleStageSession(ctx, t.ID, stageIndex, string(prev.MachineID), sid, runtime, stage.Model, cwd, stage.ReadOnly, stage.Worktree, time.Now())
	if err := s.linkTodoAgentMembership(ctx, t.ID, string(prev.MachineID), sid, t.Title, cwd, runtime, "", "role-stage", "", todoAgentLinkMode{}); err != nil {
		s.logf("task %s: stage %d handoff link: %v", t.ID, stageIndex+1, err)
		return
	}
	s.releaseRoleStageAgent(ctx, t.ID, string(prev.MachineID), string(prev.SessionID))
}

// roleStageMessage is the compact handoff an advancing stage receives on an existing or newly started Agent.
func (s *Service) roleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) string {
	stage := p.Stages[stageIndex]
	var rework *assistantwire.RolePipelineRework
	if len(p.Reworks) > 0 && p.Reworks[len(p.Reworks)-1].Round == p.ReworkRounds && p.ReworkRounds > 0 {
		rework = &p.Reworks[len(p.Reworks)-1]
	}
	prompt := prompts.RoleStagePrompt{
		Language: string(s.lang(ctx)), Index: stageIndex + 1, Total: len(p.Stages), Role: string(stage.Role), Kind: string(stage.Kind),
		Prompt: stage.Prompt, Commit: stage.Contract.Commit, Artifact: stage.Contract.Artifact, Verdict: stage.Contract.Verdict,
	}
	if rework != nil {
		prompt.Rework, prompt.Round, prompt.Findings, prompt.Head = true, rework.Round, strings.Join(rework.Findings, "; "), rework.Head
	}
	return prompts.RenderRoleStage(prompt)
}

func (s *Service) sendRoleStageMessage(ctx context.Context, t Todo, p *assistantwire.RolePipeline, stageIndex int) {
	agent, ok := rolePipelineAgent(t)
	if !ok {
		return
	}
	var sent agentSendReply
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.call(sendCtx, agent.MachineID, DeviceSessionSend, map[string]any{"session_id": agent.SessionID, "text": s.roleStageMessage(ctx, t, p, stageIndex)}, &sent); err != nil {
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
	agent, ok := rolePipelineAgent(t)
	if !ok {
		return
	}
	if stageBoundToAgent(p, agent) {
		return
	}
	if live := liveRoleStageSession(p, agent); roleStageNeedsNewAgent(live, p.Stages[p.Current]) {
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
func (s *Service) rolePipelineReport(ctx context.Context, t Todo, kind, head, artifactRef, verdict, summary string, findings, evidence []string, now time.Time) rolePipelineReportOutcome {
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
	saved, decision, err := s.applyRolePipelineReceipt(ctx, t.ID, in, p.Revision, now)
	if err != nil {
		return rolePipelineReportOutcome{Note: "Collaboration pipeline: receipt not accepted: " + err.Error(), Handled: true, Refused: true}
	}
	if cur, ok := s.todoNow(t.ID); ok && (decision.Rework || (decision.Accepted && decision.State == assistantwire.RolePipelineRunning)) {
		s.dispatchRoleStage(ctx, cur, saved)
	}
	out := rolePipelineReportOutcome{Handled: true}
	switch {
	case decision.WaitReview:
		out.WaitReview = true
		out.Note = "Collaboration pipeline: the final stage passed. The task is now in pending review; the supervisor reviews it with task_review."
		if cur, ok := s.todoNow(t.ID); ok {
			s.markRolePipelineReview(ctx, cur, saved, now)
		}
	case decision.State == assistantwire.RolePipelineNeedsUser:
		out.NeedsUser = true
		out.Note = "Collaboration pipeline: it now needs the user (" + decision.Reason + ")."
	case decision.Rework:
		out.Intermediate = true
		out.Note = fmt.Sprintf("Collaboration pipeline: rework round %d sent back to stage %d with the review's findings.", decision.ReworkRound, decision.NextStage+1)
	case decision.Accepted:
		out.Intermediate = true
		out.Note = fmt.Sprintf("Collaboration pipeline: stage accepted; stage %d is next.", decision.NextStage+1)
	default:
		out.Note = "Collaboration pipeline: recorded."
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
			if decision.Rework || (decision.Accepted && decision.State == assistantwire.RolePipelineRunning) {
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
		if len(in.Roles) > 32 {
			apierr.Write(w, http.StatusBadRequest, errors.New("at most 32 collaboration roles"))
			return
		}
		seen := make(map[string]bool, len(in.Roles))
		for i := range in.Roles {
			cfg := &in.Roles[i]
			cfg.Role = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(cfg.Role))))
			if !roleSlug.MatchString(string(cfg.Role)) {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("role %d needs a slug such as @architect", i+1))
				return
			}
			if seen[string(cfg.Role)] {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("role %s appears twice", cfg.Role))
				return
			}
			seen[string(cfg.Role)] = true
			cfg.Name = strings.TrimSpace(cfg.Name)
			if cfg.Name == "" {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("role %s needs a name", cfg.Role))
				return
			}
			capability := strings.TrimSpace(cfg.Capability)
			if capability == "" {
				capability = strings.TrimSpace(string(cfg.Kind))
			}
			if capability != "" && !roleStageKind(capability) {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("role %s capability must be investigate, design, implement, verify, review or custom", cfg.Role))
				return
			}
			readonly := cfg.ReadOnly != nil && bool(*cfg.ReadOnly)
			if readonly && ((cfg.Worktree != nil && bool(*cfg.Worktree)) || capability == assistantwire.RoleStageImplement) {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("role %s is read-only and cannot write in a worktree", cfg.Role))
				return
			}
		}
		ctx := r.Context()
		if _, err := s.updateSettings(ctx, func(v *Settings) error {
			v.CollaborationRoleCatalog = append([]assistantwire.CollaborationRoleConfig(nil), in.Roles...)
			return nil
		}); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.collaborationRoles(ctx)})
	})
}

// hotSwapRole changes the current stage's role in place: no new session, so the workspace, worktree and permission
// ceiling stay. The handoff message carries the previous stage's compact result to the agent already working.
func (s *Service) hotSwapRole(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	in.Role = assistantwire.CollaborationRoleSlug(strings.TrimSpace(string(in.Role)))
	if !roleSlug.MatchString(string(in.Role)) {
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
	from := stage.Role
	role, known := collaborationRoleFor(s.collaborationRoles(ctx), string(in.Role))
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
	runtimeChanged := false
	if in.Runtime != "" {
		runtimeChanged = in.Runtime != stage.Runtime
		stage.Runtime = in.Runtime
	} else {
		runtimeChanged = role.Runtime != stage.Runtime
		stage.Runtime = role.Runtime
	}
	if in.Model != "" {
		stage.Model = in.Model
	} else if runtimeChanged || stage.Model == "" {
		stage.Model = role.Model
	}
	if in.Launcher != "" {
		stage.Launcher = in.Launcher
	}
	swap := assistantwire.RolePipelineHotSwap{
		StageIndex: idx, FromRole: from, ToRole: in.Role, Runtime: stage.Runtime, Model: stage.Model,
		Launcher: stage.Launcher, Reason: clip(strings.TrimSpace(in.Reason), 300), At: now,
	}
	summary, findings := rolePipelineHandoffEvidence(p, idx)
	if t, ok := s.todoNow(todoID); ok {
		if agent, working := rolePipelineAgent(t); working {
			live := liveRoleStageSession(p, agent)
			swapNeedsNew := roleStageNeedsNewAgent(live, *stage)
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

// rolePipelineHandoffEvidence is the compact handoff for a role switch: the stage's last accepted result, and the
// findings still open from a rework.
func rolePipelineHandoffEvidence(p *assistantwire.RolePipeline, idx int) (string, []string) {
	var summary string
	for i := len(p.Attempts) - 1; i >= 0; i-- {
		a := p.Attempts[i]
		if a.StageIndex == idx && a.Accepted {
			summary = a.Summary
			break
		}
	}
	var findings []string
	if len(p.Reworks) > 0 {
		findings = p.Reworks[len(p.Reworks)-1].Findings
	}
	return summary, findings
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
