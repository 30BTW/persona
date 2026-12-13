package secondopinionadapt

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	reviewFileBytes  = 64 << 10
	reviewFilesBytes = 192 << 10
	reviewInputBytes = 256 << 10
	reviewReplyBytes = 128 << 10
)

type pendingMachines interface {
	PendingMachineIDs(context.Context) ([]string, error)
}

type reviewFleet struct {
	ports.Devices
	pendingMachines
}

func ReviewFleet(devices ports.Devices, trust pendingMachines) isolatedreview.Fleet {
	if trust == nil {
		trust, _ = devices.(pendingMachines)
	}
	if devices == nil || trust == nil {
		return nil
	}
	return reviewFleet{devices, trust}
}

type ReviewScope struct {
	machine wireids.MachineID
	session wireids.SessionID
	owner   bool
	current func() bool
}

func (scope *ReviewScope) Owns(conversation string) bool {
	return scope.owner && conversation != "" && conversation == string(scope.session)
}

func (scope *ReviewScope) AllowsDecision(origin string, linked func(string, string) bool) bool {
	return scope.Owns(origin) || !scope.owner && linked(string(scope.machine), string(scope.session))
}

var (
	reviewDenied      = &rpc.Error{Code: "permission_denied", Message: "review source is not available to this caller"}
	reviewUnavailable = &rpc.Error{Code: "review_unavailable", Message: "review is unavailable"}
	reviewTooLarge    = &rpc.Error{Code: "review_budget_exceeded", Message: "review exceeds its size or token limit"}
)

func validInstructions(request wire.ReviewRunParams) bool {
	return len(request.Instructions) <= 8192 && strings.TrimSpace(request.Instructions) != "" && request.MaxOutputTokens >= 512 && request.MaxOutputTokens <= 16384
}

func (p *Client) RunScopedReview(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, owner bool, source wire.ReviewSource, request wire.ReviewRunParams, current func() bool) (wire.ReviewRunResult, error) {
	var empty wire.ReviewRunResult
	if p == nil || p.host == nil || machine == "" || session == "" || current == nil || !current() ||
		(source.PlanID == "") == (source.TodoID == "") || source.PlanID != "" && !owner {
		return empty, reviewDenied
	}
	if len(source.ContextFiles) > maxContextFiles || !validInstructions(request) {
		return empty, reviewTooLarge
	}
	for index, path := range source.ContextFiles {
		if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\x00\r\n\\:") || len(path) > 512 || slices.Contains(source.ContextFiles[:index], path) {
			return empty, reviewDenied
		}
	}
	scope := &ReviewScope{machine, session, owner, current}
	target := assistantwire.SecondOpinionRequest{Kind: assistantwire.SecondOpinionKindDecision, TodoID: wireids.TodoID(source.TodoID)}
	if source.PlanID != "" {
		target.Kind, target.PlanID = assistantwire.SecondOpinionKindPlan, assistantwire.PlanID(source.PlanID)
	}
	state, legacy := ctx.Value(callKey{}).(callState)
	if legacy {
		target.Focus = state.request.Focus
	}
	document, hash, direction, err := p.assembleTarget(ctx, target, scope)
	if err != nil || !current() {
		return empty, reviewDenied
	}
	if len(document)+len(request.Instructions) > reviewInputBytes {
		return empty, reviewTooLarge
	}
	binding, cfg, fingerprint, err := p.host.ResolveReviewPlan(ctx)
	if err != nil || binding.Provider == "" || cfg.RunLauncher != "" || !cfg.Configured() {
		return empty, reviewUnavailable
	}
	var files []proto.WorktreeTrackedFile
	var allowed []string
	if len(source.ContextFiles) != 0 {
		p.mu.Lock()
		budget, err := p.reviewBudgetLocked(ctx, direction)
		p.mu.Unlock()
		if err != nil {
			return empty, err
		}
		allowed = budget.policy.ProviderRepoAllowlist[binding.Provider]
		if len(allowed) == 0 || !current() {
			return empty, reviewDenied
		}
		files, err = p.trackedFiles(ctx, scope, source.ContextFiles, allowed)
		if err != nil || len(files) != len(source.ContextFiles) {
			return empty, reviewDenied
		}
	}
	snapshot := wire.ReviewSnapshot{Kind: wire.ReviewSourceKind(target.Kind), ContentHash: hash, Files: make([]wire.ReviewFileReceipt, len(files))}
	total := 0
	for index, file := range files {
		total += len(file.Content)
		if len(file.Content) > reviewFileBytes || total > reviewFilesBytes {
			return empty, reviewTooLarge
		}
		digest := sha256.Sum256([]byte(file.Content))
		if file.Path != source.ContextFiles[index] || len(file.Content) != file.BytesRead || file.SHA256 != hex.EncodeToString(digest[:]) {
			return empty, reviewDenied
		}
		snapshot.Files[index] = wire.ReviewFileReceipt{Path: file.Path, Sha256: file.SHA256, BytesRead: file.BytesRead, Truncated: file.Truncated}
	}
	input := buildUserPayload(document, files)
	if len(input)+len(request.Instructions) > reviewInputBytes {
		return empty, reviewTooLarge
	}
	var record receipt
	if legacy {
		receipts := make([]assistantwire.SecondOpinionFileReceipt, len(files))
		for index, file := range files {
			receipts[index] = assistantwire.SecondOpinionFileReceipt{Path: file.Path, SHA256: file.SHA256, BytesRead: file.BytesRead, Truncated: file.Truncated}
		}
		key := computeCacheKey(target.Kind, document, receipts, fingerprint, target.Focus, state.lang)
		record, err = p.lookup(ctx, state.request, key, hash, direction)
		if err != nil {
			return empty, err
		}
		record.files = receipts
		if cached := record.cached; cached != nil {
			state.receipt <- record
			text, _ := json.Marshal(map[string]any{"outcome": cached.Outcome, "summary": cached.Summary, "findings": cached.Findings, "uncovered_scope": cached.UncoveredScope})
			return wire.ReviewRunResult{Snapshot: snapshot, Text: string(text), Provider: cached.Provider, Model: cached.Model, Used: record.quota.Used, Limit: record.quota.Limit, ResetsAt: record.quota.ResetsAt}, nil
		}
	}
	result, err := p.runModel(ctx, scope, direction, binding, cfg, allowed, snapshot, input, request)
	if legacy && err == nil && !result.Truncated {
		record.bind(result)
		state.receipt <- record
	}
	return result, err
}

func (p *Client) runModel(ctx context.Context, scope *ReviewScope, direction assistantwire.SecondOpinionDirectionID, binding assistantwire.ModelBinding, cfg ai.Config, allowed []string, snapshot wire.ReviewSnapshot, input string, request wire.ReviewRunParams) (wire.ReviewRunResult, error) {
	var empty wire.ReviewRunResult
	current := scope.current
	result, err := p.reserveReview(ctx, direction, binding.Provider, allowed, current)
	if err != nil {
		return empty, err
	}
	reviewer := isolatedreview.NewAPIReviewer(p.host.Fleet(), func(context.Context) (ai.Config, error) {
		if !current() {
			return ai.Config{}, reviewDenied
		}
		return cfg, nil
	}, p.host.AIClient)
	reply, err := reviewer.Review(ctx, assistantwire.IsolatedReviewRequest{
		System: request.Instructions, User: input, BoundOutput: true,
		MaxTokens: min(request.MaxOutputTokens, isolatedreview.DynamicMaxTokens(cfg, 4096, 16384)),
	})
	if !current() {
		return empty, reviewDenied
	}
	if err != nil || strings.TrimSpace(reply.Text) == "" {
		return empty, reviewUnavailable
	}
	if len(reply.Text) > reviewReplyBytes {
		return empty, reviewTooLarge
	}
	result.Snapshot, result.Text, result.Truncated = snapshot, reply.Text, reply.Truncated
	result.Provider, result.Model = binding.Provider, cmp.Or(reply.Model, cfg.Model, binding.Model)
	p.host.RecordWorkEvent(ctx, db.WorkEvent{At: p.now(), MachineID: string(scope.machine), SessionID: string(scope.session), Kind: "review_completed",
		Detail: map[string]any{"kind": snapshot.Kind, "content_hash": snapshot.ContentHash, "file_count": len(snapshot.Files), "truncated": reply.Truncated}})
	return result, nil
}

type reviewBudget struct {
	policy assistantwire.SecondOpinionPolicy
	key    string
	reset  time.Time
	quotas map[string]int
}

func (p *Client) reviewBudgetLocked(ctx context.Context, direction assistantwire.SecondOpinionDirectionID) (reviewBudget, error) {
	var budget reviewBudget
	found, err := p.setting(ctx, PolicySettingKey, &budget.policy)
	if err != nil || found && (budget.policy.DailyLimit < minDailyLimit || budget.policy.DailyLimit > maxDailyLimit) {
		return budget, reviewUnavailable
	}
	if !found {
		budget.policy = defaultPolicy()
	}
	now, loc := p.now(), p.loc(ctx)
	budget.key, budget.reset = quotaBucket(direction, now, loc)
	found, err = p.setting(ctx, quotaSettingKey, &budget.quotas)
	if err != nil || found && (budget.quotas == nil || budget.quotas[budget.key] < 0) {
		return budget, reviewUnavailable
	}
	if budget.quotas[budget.key] >= budget.policy.DailyLimit {
		return budget, &rpc.Error{Code: "review_quota_exceeded", Message: "daily review limit reached"}
	}
	budget.quotas = recentQuotas(budget.quotas, now, loc)
	return budget, nil
}

func (p *Client) reserveReview(ctx context.Context, direction assistantwire.SecondOpinionDirectionID, provider string, allowed []string, current func() bool) (wire.ReviewRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var result wire.ReviewRunResult
	budget, err := p.reviewBudgetLocked(ctx, direction)
	if err != nil {
		return result, err
	}
	if len(allowed) != 0 && !slices.Equal(allowed, budget.policy.ProviderRepoAllowlist[provider]) {
		return result, reviewDenied
	}
	if !current() || ctx.Err() != nil {
		return result, reviewDenied
	}
	budget.quotas[budget.key]++
	if err := p.putSetting(ctx, quotaSettingKey, budget.quotas); err != nil {
		return result, reviewUnavailable
	}
	result.Used, result.Limit, result.ResetsAt = budget.quotas[budget.key], budget.policy.DailyLimit, budget.reset
	return result, nil
}
