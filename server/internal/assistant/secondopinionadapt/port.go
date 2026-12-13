// Package secondopinionadapt implements modapi.SecondOpinionPort with authoritative
// server-side assembly, 4-layer fail-closed context_files security, content-hash LRU caching,
// per-direction daily quotas, and session_work_events adoption telemetry.
//
//persona:layer application
package secondopinionadapt

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	PolicySettingKey   = "second_opinion.policy"
	cacheSettingKey    = "second_opinion.cache.v1"
	quotaSettingKey    = "second_opinion.quota.v1"
	reviewedSettingKey = "second_opinion.reviewed.v1"

	defaultDailyLimit = 10
	minDailyLimit     = 1
	maxDailyLimit     = 100
	cacheTTL          = 24 * time.Hour
	cacheMaxEntries   = 200
	reviewedMaxItems  = 200
	maxContextFiles   = 8

	workEventRequested = "second_opinion_requested"
	workEventOutcome   = "second_opinion_outcome"
)

// Host provides the narrow core dependencies required by secondopinionadapt.
type Host interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
	ResolveReviewPlan(ctx context.Context) (assistantwire.ModelBinding, ai.Config, string, error)
	AIClient(cfg ai.Config) *ai.Client
	Fleet() isolatedreview.Fleet
	Location(ctx context.Context) *time.Location
	Lang(ctx context.Context) i18n.Lang
	LoadPlan(ctx context.Context, id assistantwire.PlanID, scope *ReviewScope) (assistantwire.SecondOpinionPlanInput, bool, error)
	LoadDecision(ctx context.Context, id wireids.TodoID, scope *ReviewScope) (assistantwire.SecondOpinionDecisionInput, bool, error)
	SessionWorktree(ctx context.Context, machine wireids.MachineID, session wireids.SessionID) (assistantwire.SecondOpinionSessionWorktree, bool)
	GitIdentity(ctx context.Context, machine wireids.MachineID, cwd string) (proto.RepositoryIdentity, error)
	ReadTrackedFiles(ctx context.Context, machine wireids.MachineID, params proto.WorktreeReadTrackedParams) (proto.WorktreeReadTrackedResult, error)
	RecordWorkEvent(ctx context.Context, e db.WorkEvent)
	Now() time.Time
}

type cacheEntry struct {
	Key        string                       `json:"key"`
	Response   modapi.SecondOpinionResponse `json:"response"`
	CreatedAt  time.Time                    `json:"created_at"`
	LastUsedAt time.Time                    `json:"last_used_at"`
}

type reviewedRecord struct {
	OpinionID   modapi.SecondOpinionID          `json:"opinion_id"`
	Kind        modapi.SecondOpinionKind        `json:"kind"`
	DirectionID modapi.SecondOpinionDirectionID `json:"direction_id"`
	ContentHash string                          `json:"content_hash"`
	At          time.Time                       `json:"at"`
}

// Port implements modapi.SecondOpinionPort and exposes adoption telemetry hooks.
type Port struct {
	host     Host
	mu       sync.Mutex
	inFlight map[string]int
}

// NewPort builds a SecondOpinionPort backed by host.
func NewPort(host Host) *Port {
	return &Port{host: host, inFlight: map[string]int{}}
}

// ClassifyDecisionAcceptAction categorizes a decision acceptance for adoption telemetry.
func ClassifyDecisionAcceptAction(option, response, recommend string, hasAnswers bool) modapi.SecondOpinionAction {
	if response == "not_what_i_asked" {
		return modapi.SecondOpinionActionRejected
	}
	if response != "" || hasAnswers {
		return modapi.SecondOpinionActionEdited
	}
	if opt := strings.TrimSpace(option); opt != "" {
		if rec := strings.TrimSpace(recommend); rec != "" && !strings.EqualFold(opt, rec) {
			return modapi.SecondOpinionActionEdited
		}
	}
	return modapi.SecondOpinionActionApprovedAsIs
}

func (p *Port) now() time.Time {
	if p != nil && p.host != nil {
		if t := p.host.Now(); !t.IsZero() {
			return t
		}
	}
	return time.Now()
}

// loc is the owner's time zone for the daily quota; UTC when the host gives none, never the machine's (tzguard).
func (p *Port) loc(ctx context.Context) *time.Location {
	if p != nil && p.host != nil {
		if loc := p.host.Location(ctx); loc != nil {
			return loc
		}
	}
	return time.UTC
}

// Available reports whether review.plan is explicitly configured with a direct HTTP API model.
func (p *Port) Available(ctx context.Context) bool {
	if p == nil || p.host == nil {
		return false
	}
	binding, cfg, _, err := p.host.ResolveReviewPlan(ctx)
	return err == nil && binding.Provider != "" && cfg.RunLauncher == "" && cfg.Configured()
}

// Status reports current review.plan readiness and policy summary.
func (p *Port) Status(ctx context.Context) (modapi.SecondOpinionStatus, error) {
	if p == nil || p.host == nil {
		return modapi.SecondOpinionStatus{DailyLimit: defaultDailyLimit}, nil
	}
	pol := p.loadPolicy(ctx)
	allowCount := 0
	for _, repos := range pol.ProviderRepoAllowlist {
		allowCount += len(repos)
	}
	binding, cfg, _, err := p.host.ResolveReviewPlan(ctx)
	configured := err == nil && binding.Provider != "" && cfg.RunLauncher == "" && cfg.Configured()
	st := modapi.SecondOpinionStatus{
		Configured:                 configured,
		DailyLimit:                 pol.DailyLimit,
		ProviderRepoAllowlistCount: allowCount,
	}
	if configured {
		st.Provider = binding.Provider
		st.Model = cmp.Or(cfg.Model, binding.Model)
	}
	return st, nil
}

// Policy returns the stored second-opinion policy with defaults applied.
func (p *Port) Policy(ctx context.Context) (modapi.SecondOpinionPolicy, error) {
	if p == nil || p.host == nil {
		return defaultPolicy(), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.loadPolicy(ctx), nil
}

// UpdatePolicy validates and persists the second-opinion policy in settings KV.
func (p *Port) UpdatePolicy(ctx context.Context, in modapi.SecondOpinionPolicy) (modapi.SecondOpinionPolicy, error) {
	if p == nil || p.host == nil {
		return modapi.SecondOpinionPolicy{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrReviewerUnavailable,
			Message:    "second opinion host unavailable",
			HTTPStatus: http.StatusServiceUnavailable,
		}
	}
	if in.DailyLimit < minDailyLimit || in.DailyLimit > maxDailyLimit {
		return modapi.SecondOpinionPolicy{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    fmt.Sprintf("daily_limit must be between %d and %d", minDailyLimit, maxDailyLimit),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	cleanAllow := map[string][]string{}
	for provider, repos := range in.ProviderRepoAllowlist {
		prov := strings.TrimSpace(provider)
		if prov == "" {
			return modapi.SecondOpinionPolicy{}, &modapi.SecondOpinionError{
				Code:       modapi.SecondOpinionErrInvalidRequest,
				Message:    "provider_repo_allowlist keys must be non-empty",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		var list []string
		for _, repo := range repos {
			r := strings.TrimSpace(repo)
			if r == "" {
				continue
			}
			if strings.Contains(r, "*") {
				return modapi.SecondOpinionPolicy{}, &modapi.SecondOpinionError{
					Code:       modapi.SecondOpinionErrInvalidRequest,
					Message:    "wildcard entries are not allowed in provider_repo_allowlist",
					HTTPStatus: http.StatusBadRequest,
				}
			}
			if !slices.Contains(list, r) {
				list = append(list, r)
			}
		}
		if len(list) > 0 {
			cleanAllow[prov] = list
		}
	}
	saved := modapi.SecondOpinionPolicy{
		DailyLimit:            in.DailyLimit,
		ProviderRepoAllowlist: cleanAllow,
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.host.PutSetting(ctx, PolicySettingKey, saved); err != nil {
		return modapi.SecondOpinionPolicy{}, err
	}
	return saved, nil
}

// Review executes an isolated, quota-gated, content-hash-cached second opinion on a plan or decision.
func (p *Port) Review(ctx context.Context, caller modapi.SecondOpinionCaller, req modapi.SecondOpinionRequest) (modapi.SecondOpinionResponse, error) {
	if p == nil || p.host == nil {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrReviewerUnavailable,
			Message:    "second opinion host unavailable",
			HTTPStatus: http.StatusServiceUnavailable,
		}
	}
	if !req.Kind.Valid() {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    "kind must be 'plan' or 'decision'",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	if len(req.ContextFiles) > maxContextFiles {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    fmt.Sprintf("at most %d context_files may be attached", maxContextFiles),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	if len(req.ContextFiles) > 0 && caller.FromHTTP {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrWorktreeRequired,
			Message:    "HTTP requests cannot attach context_files; call second_opinion from a git worktree session",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	if !caller.FromHTTP && len(req.DraftTasks) > 0 {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    "draft_tasks is only allowed on interactive HTTP requests",
			HTTPStatus: http.StatusBadRequest,
		}
	}

	binding, cfg, fingerprint, err := p.host.ResolveReviewPlan(ctx)
	if err != nil || binding.Provider == "" || cfg.RunLauncher != "" || !cfg.Configured() {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrNotConfigured,
			Message:    fmt.Sprintf("configure model purpose %q with a direct HTTP API provider first", models.PurposeReviewPlan),
			HTTPStatus: http.StatusPreconditionFailed,
		}
	}

	lang := reviewLanguage(cmp.Or(req.Lang, string(p.host.Lang(ctx))))
	assembled, contentHash, directionID, planID, todoID, err := p.assembleTarget(ctx, req, nil)
	if err != nil {
		return modapi.SecondOpinionResponse{}, err
	}

	p.mu.Lock()
	pol := p.loadPolicy(ctx)
	p.mu.Unlock()

	var trackedFiles []proto.WorktreeTrackedFile
	var receipts []modapi.SecondOpinionFileReceipt
	if len(req.ContextFiles) > 0 {
		trackedFiles, receipts, err = p.readAuthorizedContextFiles(ctx, caller, binding.Provider, pol, req.ContextFiles, nil)
		if err != nil {
			return modapi.SecondOpinionResponse{}, err
		}
	}

	cacheKey := computeCacheKey(req.Kind, assembled, receipts, fingerprint, req.Focus, lang)
	now := p.now()
	loc := p.loc(ctx)
	dayKey, resetsAt := quotaBucket(directionID, now, loc)

	// Check cache first (cache hits do NOT consume quota and do NOT call the model).
	p.mu.Lock()
	quotas := p.loadQuotas(ctx, now, loc)
	used := quotas[dayKey]
	if !req.ForceRefresh {
		if cached, ok := p.lookupCacheLocked(ctx, cacheKey, now); ok {
			cached.Cached = true
			cached.AdvisoryOnly = true
			cached.ContentHash = contentHash
			cached.Quota = modapi.SecondOpinionQuota{
				DirectionID: directionID,
				Used:        used,
				Limit:       pol.DailyLimit,
				ResetsAt:    resetsAt,
			}
			p.rememberReviewedLocked(ctx, targetReviewedKey(req.Kind, planID, todoID), reviewedRecord{
				OpinionID:   cached.OpinionID,
				Kind:        req.Kind,
				DirectionID: directionID,
				ContentHash: contentHash,
				At:          now,
			})
			p.mu.Unlock()
			p.emitRequestedEvent(ctx, caller, cached)
			return cached, nil
		}
	}
	reserved := p.inFlight[dayKey]
	if used+reserved >= pol.DailyLimit {
		q := modapi.SecondOpinionQuota{
			DirectionID: directionID,
			Used:        used + reserved,
			Limit:       pol.DailyLimit,
			ResetsAt:    resetsAt,
		}
		p.mu.Unlock()
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrQuotaExceeded,
			Message:    fmt.Sprintf("daily second-opinion limit reached (%d/%d) for direction %s", used+reserved, pol.DailyLimit, directionID),
			HTTPStatus: http.StatusTooManyRequests,
			Quota:      &q,
		}
	}
	if p.inFlight == nil {
		p.inFlight = map[string]int{}
	}
	p.inFlight[dayKey]++
	p.mu.Unlock()

	inFlightHeld := true
	releaseInFlightLocked := func() {
		if !inFlightHeld {
			return
		}
		inFlightHeld = false
		p.inFlight[dayKey]--
		if p.inFlight[dayKey] <= 0 {
			delete(p.inFlight, dayKey)
		}
	}
	defer func() {
		if !inFlightHeld {
			return
		}
		p.mu.Lock()
		releaseInFlightLocked()
		p.mu.Unlock()
	}()

	// Execute zero-tool isolated review via isolatedreview.NewAPIReviewer.
	reviewer := isolatedreview.NewAPIReviewer(p.host.Fleet(), func(context.Context) (ai.Config, error) {
		return cfg, nil
	}, p.host.AIClient)
	reply, err := reviewer.Review(ctx, assistantwire.IsolatedReviewRequest{
		System:         buildSystemPrompt(req.Kind, lang),
		User:           buildUserPayload(assembled, trackedFiles),
		FallbackTokens: 4096,
		CeilingTokens:  16384,
		BoundOutput:    true,
	})
	if err != nil {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrReviewerUnavailable,
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
		}
	}

	outcome, summary, findings, uncovered, err := parseModelReview(reply.Text, lang)
	if err != nil {
		return modapi.SecondOpinionResponse{}, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrReviewerUnavailable,
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
		}
	}

	modelName := cmp.Or(reply.Model, cfg.Model, binding.Model)
	reportMD := renderReportMarkdown(outcome, summary, findings, uncovered, receipts, binding.Provider, modelName, lang)
	opinionID := newOpinionID()

	p.mu.Lock()
	releaseInFlightLocked()
	quotas = p.loadQuotas(ctx, now, loc)
	used = quotas[dayKey] + 1
	quotas[dayKey] = used
	_ = p.host.PutSetting(ctx, quotaSettingKey, quotas)
	resp := modapi.SecondOpinionResponse{
		OpinionID:      opinionID,
		Kind:           req.Kind,
		PlanID:         planID,
		TodoID:         todoID,
		Outcome:        outcome,
		Summary:        summary,
		Findings:       findings,
		UncoveredScope: uncovered,
		ContentHash:    contentHash,
		ReportMarkdown: reportMD,
		Provider:       binding.Provider,
		Model:          modelName,
		Cached:         false,
		AdvisoryOnly:   true,
		ContextFiles:   receipts,
		Quota: modapi.SecondOpinionQuota{
			DirectionID: directionID,
			Used:        used,
			Limit:       pol.DailyLimit,
			ResetsAt:    resetsAt,
		},
	}
	p.saveCacheLocked(ctx, cacheKey, resp, now)
	p.rememberReviewedLocked(ctx, targetReviewedKey(req.Kind, planID, todoID), reviewedRecord{
		OpinionID:   opinionID,
		Kind:        req.Kind,
		DirectionID: directionID,
		ContentHash: contentHash,
		At:          now,
	})
	p.mu.Unlock()

	p.emitRequestedEvent(ctx, caller, resp)
	return resp, nil
}

// RecordPlanOutcome records a second_opinion_outcome work event if planID had a recorded second opinion.
func (p *Port) RecordPlanOutcome(ctx context.Context, planID assistantwire.PlanID, action modapi.SecondOpinionAction, finalHash string) {
	p.recordOutcome(ctx, targetReviewedKey(modapi.SecondOpinionKindPlan, planID, ""), planID, "", action, finalHash)
}

// RecordDecisionOutcome records a second_opinion_outcome work event if todoID had a recorded second opinion.
func (p *Port) RecordDecisionOutcome(ctx context.Context, todoID wireids.TodoID, action modapi.SecondOpinionAction, finalHash string) {
	p.recordOutcome(ctx, targetReviewedKey(modapi.SecondOpinionKindDecision, "", todoID), "", todoID, action, finalHash)
}

func (p *Port) recordOutcome(ctx context.Context, key string, planID assistantwire.PlanID, todoID wireids.TodoID, action modapi.SecondOpinionAction, finalHash string) {
	if p == nil || p.host == nil || key == "" {
		return
	}
	p.mu.Lock()
	m := p.loadReviewedLocked(ctx)
	rec, ok := m[key]
	if !ok {
		p.mu.Unlock()
		return
	}
	delete(m, key)
	_ = p.host.PutSetting(ctx, reviewedSettingKey, m)
	p.mu.Unlock()

	stale := finalHash != "" && rec.ContentHash != "" && finalHash != rec.ContentHash
	if action == modapi.SecondOpinionActionApprovedAsIs && stale {
		action = modapi.SecondOpinionActionEdited
	}
	detail := map[string]any{
		"opinion_id":    string(rec.OpinionID),
		"kind":          string(rec.Kind),
		"direction_id":  string(rec.DirectionID),
		"action":        string(action),
		"reviewed_hash": rec.ContentHash,
		"final_hash":    finalHash,
		"stale":         stale,
	}
	if planID != "" {
		detail["plan_id"] = string(planID)
	}
	if todoID != "" {
		detail["todo_id"] = string(todoID)
	}
	p.host.RecordWorkEvent(ctx, db.WorkEvent{
		At:     p.now(),
		Kind:   workEventOutcome,
		Detail: detail,
	})
}

func (p *Port) emitRequestedEvent(ctx context.Context, caller modapi.SecondOpinionCaller, resp modapi.SecondOpinionResponse) {
	blocking := 0
	for _, f := range resp.Findings {
		if f.Severity == modapi.FindingSeverityBlocking {
			blocking++
		}
	}
	detail := map[string]any{
		"opinion_id":         string(resp.OpinionID),
		"kind":               string(resp.Kind),
		"direction_id":       string(resp.Quota.DirectionID),
		"outcome":            string(resp.Outcome),
		"finding_count":      len(resp.Findings),
		"blocking_count":     blocking,
		"content_hash":       resp.ContentHash,
		"provider":           resp.Provider,
		"model":              resp.Model,
		"cached":             resp.Cached,
		"context_file_count": len(resp.ContextFiles),
		"from_http":          caller.FromHTTP,
	}
	if resp.PlanID != "" {
		detail["plan_id"] = string(resp.PlanID)
	}
	if resp.TodoID != "" {
		detail["todo_id"] = string(resp.TodoID)
	}
	p.host.RecordWorkEvent(ctx, db.WorkEvent{
		At:        p.now(),
		MachineID: string(caller.MachineID),
		SessionID: string(caller.SessionID),
		Kind:      workEventRequested,
		Detail:    detail,
	})
}

func (p *Port) assembleTarget(ctx context.Context, req modapi.SecondOpinionRequest, scope *ReviewScope) (
	assembled, contentHash string,
	directionID modapi.SecondOpinionDirectionID,
	planID assistantwire.PlanID,
	todoID wireids.TodoID,
	err error,
) {
	switch req.Kind {
	case modapi.SecondOpinionKindPlan:
		if req.PlanID == "" || req.TodoID != "" {
			return "", "", "", "", "", &modapi.SecondOpinionError{
				Code:       modapi.SecondOpinionErrInvalidRequest,
				Message:    "plan review requires plan_id and forbids todo_id",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		plan, ok, loadErr := p.host.LoadPlan(ctx, req.PlanID, scope)
		if loadErr != nil {
			return "", "", "", "", "", loadErr
		}
		if !ok || scope != nil && plan.PlanID != req.PlanID {
			return "", "", "", "", "", &modapi.SecondOpinionError{
				Code:       modapi.SecondOpinionErrTargetNotFound,
				Message:    "task plan not found",
				HTTPStatus: http.StatusNotFound,
			}
		}
		merged, mergeErr := mergeDraftTasks(plan, req.DraftTasks)
		if mergeErr != nil {
			return "", "", "", "", "", &modapi.SecondOpinionError{
				Code:       modapi.SecondOpinionErrInvalidRequest,
				Message:    mergeErr.Error(),
				HTTPStatus: http.StatusBadRequest,
			}
		}
		return assemblePlanDocument(merged, req.Focus),
			PlanContentHash(merged),
			modapi.SecondOpinionDirectionID(cmp.Or(strings.TrimSpace(string(merged.DirectionID)), "default")),
			merged.PlanID, "", nil

	case modapi.SecondOpinionKindDecision:
		if req.TodoID == "" || req.PlanID != "" {
			return "", "", "", "", "", &modapi.SecondOpinionError{
				Code:       modapi.SecondOpinionErrInvalidRequest,
				Message:    "decision review requires todo_id and forbids plan_id",
				HTTPStatus: http.StatusBadRequest,
			}
		}
		dec, ok, loadErr := p.host.LoadDecision(ctx, req.TodoID, scope)
		if loadErr != nil {
			return "", "", "", "", "", loadErr
		}
		if !ok || scope != nil && (dec.TodoID != req.TodoID || dec.AskedAt.IsZero()) {
			return "", "", "", "", "", &modapi.SecondOpinionError{
				Code:       modapi.SecondOpinionErrTargetNotFound,
				Message:    "decision todo not found",
				HTTPStatus: http.StatusNotFound,
			}
		}
		return assembleDecisionDocument(dec, req.Focus),
			DecisionContentHash(dec),
			modapi.SecondOpinionDirectionID(cmp.Or(strings.TrimSpace(string(dec.DirectionID)), "default")),
			"", dec.TodoID, nil
	default:
		return "", "", "", "", "", &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrInvalidRequest,
			Message:    "kind must be 'plan' or 'decision'",
			HTTPStatus: http.StatusBadRequest,
		}
	}
}

func (p *Port) readAuthorizedContextFiles(
	ctx context.Context,
	caller modapi.SecondOpinionCaller,
	provider string,
	pol modapi.SecondOpinionPolicy,
	paths []string,
	scope *ReviewScope,
) ([]proto.WorktreeTrackedFile, []modapi.SecondOpinionFileReceipt, error) {
	if caller.FromHTTP || caller.MachineID == "" || caller.SessionID == "" {
		return nil, nil, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrWorktreeRequired,
			Message:    "context_files require an active session bound to a git worktree",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	wt, ok := p.host.SessionWorktree(ctx, caller.MachineID, caller.SessionID)
	if !ok || wt.MachineID == "" || strings.TrimSpace(wt.Cwd) == "" {
		return nil, nil, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrWorktreeRequired,
			Message:    "caller session is not bound to a git worktree",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	identity, err := p.host.GitIdentity(ctx, wt.MachineID, wt.Cwd)
	if err != nil || !identity.IsRepo || strings.TrimSpace(identity.Root) == "" {
		return nil, nil, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrWorktreeRequired,
			Message:    "caller working directory is not a valid git worktree",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	allowed := pol.ProviderRepoAllowlist[provider]
	if !repoAllowed(allowed, identity.Origin, identity.Root) || scope != nil && !scope.current() {
		return nil, nil, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrProviderRepoNotAllowed,
			Message:    fmt.Sprintf("repository is not allowlisted for provider %s", provider),
			HTTPStatus: http.StatusForbidden,
		}
	}
	res, err := p.host.ReadTrackedFiles(ctx, wt.MachineID, proto.WorktreeReadTrackedParams{
		Cwd: wt.Cwd, Paths: paths, MaxFileBytes: reviewFileBytes, MaxTotalBytes: reviewFilesBytes,
	})
	if err != nil {
		code := modapi.SecondOpinionErrContextFileDenied
		if strings.Contains(strings.ToLower(err.Error()), "worktree required") {
			code = modapi.SecondOpinionErrWorktreeRequired
		}
		return nil, nil, &modapi.SecondOpinionError{
			Code:       code,
			Message:    err.Error(),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	// Defense in depth: verify the repository identity reported by the read RPC itself still matches the allowlist.
	if !repoAllowed(allowed, res.Origin, res.Root) || scope != nil && (identity.Root != res.Root || identity.Origin != res.Origin || !scope.current()) {
		return nil, nil, &modapi.SecondOpinionError{
			Code:       modapi.SecondOpinionErrProviderRepoNotAllowed,
			Message:    fmt.Sprintf("repository identity changed and is not allowlisted for provider %s", provider),
			HTTPStatus: http.StatusForbidden,
		}
	}
	receipts := make([]modapi.SecondOpinionFileReceipt, len(res.Files))
	for i, f := range res.Files {
		receipts[i] = modapi.SecondOpinionFileReceipt{
			Path:      f.Path,
			SHA256:    f.SHA256,
			BytesRead: f.BytesRead,
			Truncated: f.Truncated,
		}
	}
	return res.Files, receipts, nil
}

func defaultPolicy() modapi.SecondOpinionPolicy {
	return modapi.SecondOpinionPolicy{
		DailyLimit:            defaultDailyLimit,
		ProviderRepoAllowlist: map[string][]string{},
	}
}

func (p *Port) loadPolicy(ctx context.Context) modapi.SecondOpinionPolicy {
	pol := defaultPolicy()
	var stored modapi.SecondOpinionPolicy
	if ok, err := p.host.Setting(ctx, PolicySettingKey, &stored); err == nil && ok {
		if stored.DailyLimit >= minDailyLimit && stored.DailyLimit <= maxDailyLimit {
			pol.DailyLimit = stored.DailyLimit
		}
		if stored.ProviderRepoAllowlist != nil {
			pol.ProviderRepoAllowlist = stored.ProviderRepoAllowlist
		}
	}
	return pol
}

func quotaBucket(directionID modapi.SecondOpinionDirectionID, now time.Time, loc *time.Location) (key string, resetsAt time.Time) {
	local := now.In(loc)
	day := local.Format("2006-01-02")
	nextMidnight := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	return string(directionID) + "|" + day, nextMidnight
}

func (p *Port) loadQuotas(ctx context.Context, now time.Time, loc *time.Location) map[string]int {
	var raw map[string]int
	if _, err := p.host.Setting(ctx, quotaSettingKey, &raw); err != nil || raw == nil {
		return map[string]int{}
	}
	return recentQuotas(raw, now, loc)
}

func recentQuotas(raw map[string]int, now time.Time, loc *time.Location) map[string]int {
	cutoff := now.In(loc).AddDate(0, 0, -7).Format("2006-01-02")
	clean := make(map[string]int, len(raw))
	for key, count := range raw {
		if separator := strings.LastIndexByte(key, '|'); separator >= 0 && key[separator+1:] >= cutoff && count > 0 {
			clean[key] = count
		}
	}
	return clean
}

func (p *Port) loadCacheLocked(ctx context.Context, now time.Time) []cacheEntry {
	var entries []cacheEntry
	if _, err := p.host.Setting(ctx, cacheSettingKey, &entries); err != nil {
		return nil
	}
	cutoff := now.Add(-cacheTTL)
	out := make([]cacheEntry, 0, len(entries))
	for _, e := range entries {
		if e.Key != "" && !e.CreatedAt.Before(cutoff) {
			out = append(out, e)
		}
	}
	return out
}

func (p *Port) lookupCacheLocked(ctx context.Context, key string, now time.Time) (modapi.SecondOpinionResponse, bool) {
	entries := p.loadCacheLocked(ctx, now)
	for i := range entries {
		if entries[i].Key == key {
			entries[i].LastUsedAt = now
			_ = p.host.PutSetting(ctx, cacheSettingKey, entries)
			return entries[i].Response, true
		}
	}
	return modapi.SecondOpinionResponse{}, false
}

func (p *Port) saveCacheLocked(ctx context.Context, key string, resp modapi.SecondOpinionResponse, now time.Time) {
	entries := p.loadCacheLocked(ctx, now)
	updated := false
	for i := range entries {
		if entries[i].Key == key {
			entries[i].Response = resp
			entries[i].CreatedAt = now
			entries[i].LastUsedAt = now
			updated = true
			break
		}
	}
	if !updated {
		entries = append(entries, cacheEntry{
			Key:        key,
			Response:   resp,
			CreatedAt:  now,
			LastUsedAt: now,
		})
	}
	if len(entries) > cacheMaxEntries {
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].LastUsedAt.After(entries[j].LastUsedAt)
		})
		entries = entries[:cacheMaxEntries]
	}
	_ = p.host.PutSetting(ctx, cacheSettingKey, entries)
}

func (p *Port) loadReviewedLocked(ctx context.Context) map[string]reviewedRecord {
	var m map[string]reviewedRecord
	if _, err := p.host.Setting(ctx, reviewedSettingKey, &m); err != nil || m == nil {
		return map[string]reviewedRecord{}
	}
	return m
}

func (p *Port) rememberReviewedLocked(ctx context.Context, key string, rec reviewedRecord) {
	if key == "" {
		return
	}
	m := p.loadReviewedLocked(ctx)
	m[key] = rec
	if len(m) > reviewedMaxItems {
		type kv struct {
			k  string
			at time.Time
		}
		list := make([]kv, 0, len(m))
		for k, v := range m {
			list = append(list, kv{k: k, at: v.At})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].at.After(list[j].at) })
		trimmed := make(map[string]reviewedRecord, reviewedMaxItems)
		for _, item := range list[:reviewedMaxItems] {
			trimmed[item.k] = m[item.k]
		}
		m = trimmed
	}
	_ = p.host.PutSetting(ctx, reviewedSettingKey, m)
}

func targetReviewedKey(kind modapi.SecondOpinionKind, planID assistantwire.PlanID, todoID wireids.TodoID) string {
	switch kind {
	case modapi.SecondOpinionKindPlan:
		if planID != "" {
			return "plan:" + string(planID)
		}
	case modapi.SecondOpinionKindDecision:
		if todoID != "" {
			return "decision:" + string(todoID)
		}
	}
	return ""
}

func computeCacheKey(
	kind modapi.SecondOpinionKind,
	assembled string,
	receipts []modapi.SecondOpinionFileReceipt,
	reviewerFingerprint, focus string,
	lang i18n.Lang,
) string {
	h := sha256.New()
	_, _ = h.Write([]byte(kind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(assembled))
	_, _ = h.Write([]byte{0})
	sorted := slices.Clone(receipts)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	for _, r := range sorted {
		_, _ = h.Write([]byte(r.Path))
		_, _ = h.Write([]byte{':'})
		_, _ = h.Write([]byte(r.SHA256))
		if r.Truncated {
			_, _ = h.Write([]byte(":1"))
		} else {
			_, _ = h.Write([]byte(":0"))
		}
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write([]byte(reviewerFingerprint))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(focus)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(lang))
	return hex.EncodeToString(h.Sum(nil))
}

func newOpinionID() modapi.SecondOpinionID {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "so_opinion"
	}
	return modapi.SecondOpinionID("so_" + hex.EncodeToString(raw[:]))
}

var _ modapi.SecondOpinionPort = (*Port)(nil)

// ErrSecondOpinion returns true when err wraps a typed *modapi.SecondOpinionError with code.
func ErrSecondOpinion(err error, code modapi.SecondOpinionErrorCode) bool {
	var se *modapi.SecondOpinionError
	return errors.As(err, &se) && se.Code == code
}
