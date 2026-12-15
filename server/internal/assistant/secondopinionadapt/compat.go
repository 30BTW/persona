package secondopinionadapt

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	ID         = "second-opinion"
	Alias      = "second_opinion"
	Tool       = "secondopinion_review"
	reviewPath = assistantwire.SecondOpinionPath + "/review"
)

type installationHost interface {
	BuiltinInstallation(context.Context, string) (extmgr.Installation, error)
}

func Bind(host Host, extensions func() any, lang func(context.Context) i18n.Lang, register func(string, http.HandlerFunc)) *Client {
	// Routes are sealed before the extension manager starts. Resolve the provider on each request.
	client := &Client{host: host, language: lang, extensions: extensions}
	for _, route := range []string{"POST " + reviewPath, "GET " + assistantwire.SecondOpinionPath + "/status", "GET " + assistantwire.SecondOpinionPath + "/policy", "PUT " + assistantwire.SecondOpinionPath + "/policy"} {
		register(route, client.serve)
	}
	return client
}

func (client *Client) installation(ctx context.Context) (extmgr.Installation, bool) {
	slot, ok := client.provider(ctx)
	return slot, ok && slot.Enabled()
}

func (client *Client) provider(ctx context.Context) (extmgr.Installation, bool) {
	if client != nil && client.extensions != nil {
		if host, ok := client.extensions().(installationHost); ok {
			slot, err := host.BuiltinInstallation(ctx, ID)
			return slot, err == nil
		}
	}
	return extmgr.Installation{}, false
}

func (client *Client) Available(ctx context.Context) bool {
	_, ok := client.Tool(ctx)
	return ok
}

// AssistantTool is the review tool for the assistant's main-conversation list, which never waits for the extension host
// (#30586, #32110): until the host is ready it offers no review tool, and the host's tool-change notice once it is ready
// lists the tool again. Tool, for a supervised Agent's list, still waits: most Agents never list their tools again.
func (client *Client) AssistantTool(ctx context.Context) (proto.Tool, bool) {
	if !client.hostReady() {
		return proto.Tool{}, false
	}
	return client.Tool(ctx)
}

// hostReady asks the host without waiting; a host that cannot say is asked for the installation as before.
func (client *Client) hostReady() bool {
	if client == nil || client.extensions == nil {
		return true
	}
	host, ok := client.extensions().(interface{ Available() bool })
	return !ok || host.Available()
}

func (client *Client) Tool(ctx context.Context) (proto.Tool, bool) {
	slot, ok := client.installation(ctx)
	if !ok {
		return proto.Tool{}, false
	}
	definition, ok := slot.ReviewTool(ctx, Tool)
	definition.Name = Alias
	return definition, ok && client.configured(ctx)
}

func HideNative(tools []proto.Tool) []proto.Tool {
	return slices.DeleteFunc(tools, func(def proto.Tool) bool { return def.Name == Tool })
}

// Pin policy, quotas and results to the provider that admitted this request,
// including the review.run callback made by its tool.
type reviewInstallation struct{}

func settingKey(ctx context.Context, key string) string {
	slot, _ := ctx.Value(reviewInstallation{}).(extmgr.Installation)
	return slot.ReviewSettingKey(key)
}

type callKey struct{}
type callState struct {
	request assistantwire.SecondOpinionRequest
	lang    i18n.Lang
	receipt chan receipt
}
type receipt struct {
	key             string
	quota           assistantwire.SecondOpinionQuota
	hash            string
	provider, model string
	files           []assistantwire.SecondOpinionFileReceipt
	cached          *assistantwire.SecondOpinionResponse
}

func (record *receipt) bind(result wire.ReviewRunResult) {
	record.provider, record.model = result.Provider, result.Model
	record.quota.Used, record.quota.Limit, record.quota.ResetsAt = result.Used, result.Limit, result.ResetsAt
}

func (client *Client) Call(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) proto.ToolResult {
	slot, ok := client.installation(ctx)
	if !ok || !client.configured(ctx) {
		return proto.TextResult("unknown tool "+Alias, true)
	}
	var input assistantwire.SecondOpinionRequest
	if json.Unmarshal(args, &input) != nil || input.DraftTasks != nil || input.Lang != "" {
		return proto.TextResult("invalid review request", true)
	}
	ctx = context.WithValue(ctx, reviewInstallation{}, slot)
	state := callState{input, client.language(ctx), make(chan receipt, 1)}
	result := slot.CallReviewTool(context.WithValue(ctx, callKey{}, state), machine, session, Tool, args, assistant)
	if result.IsError || len(result.Content) != 1 {
		return result
	}
	unavailable := proto.TextResult("review unavailable", true)
	var record receipt
	select {
	case record = <-state.receipt:
	default:
		return unavailable
	}
	var report assistantwire.SecondOpinionResponse
	if _, live := slot.ReviewTool(ctx, Tool); !live || json.Unmarshal([]byte(result.Content[0].Text), &report) != nil {
		return unavailable
	}
	caller := assistantwire.SecondOpinionCaller{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session)}
	report, err := client.complete(ctx, caller, input, record, report)
	if err != nil {
		return unavailable
	}
	raw, _ := json.Marshal(report)
	return proto.TextResult(string(raw), false)
}

func (record receipt) accepts(input assistantwire.SecondOpinionRequest, report assistantwire.SecondOpinionResponse) bool {
	return report.AdvisoryOnly && report.Outcome.Valid() && report.Kind == input.Kind && report.PlanID == input.PlanID && report.TodoID == input.TodoID && report.ContentHash == record.hash && report.OpinionID != ""
}

func (p *Client) lookup(ctx context.Context, input assistantwire.SecondOpinionRequest, target reviewTarget, fingerprint string, lang i18n.Lang) (receipt, error) {
	var files []assistantwire.SecondOpinionFileReceipt
	for _, f := range target.snapshot.Files {
		files = append(files, assistantwire.SecondOpinionFileReceipt{Path: f.Path, SHA256: f.Sha256, BytesRead: f.BytesRead, Truncated: f.Truncated})
	}
	key := computeCacheKey(assistantwire.SecondOpinionKind(target.snapshot.Kind), target.document, files, fingerprint, input.Focus, lang)
	p.mu.Lock()
	defer p.mu.Unlock()
	budget, err := p.reviewBudgetLocked(ctx, target.direction)
	var failure *rpc.Error
	if err != nil && (!errors.As(err, &failure) || failure.Code != "review_quota_exceeded") {
		return receipt{}, err
	}
	record := receipt{key: key, hash: target.snapshot.ContentHash, files: files, quota: assistantwire.SecondOpinionQuota{
		DirectionID: target.direction, Used: budget.quotas[budget.key], Limit: budget.policy.DailyLimit, ResetsAt: budget.reset,
	}}
	if !input.ForceRefresh {
		if cached, ok := p.lookupCacheLocked(ctx, key, p.now()); ok && record.accepts(input, cached) {
			record.cached = &cached
			return record, nil
		}
	}
	return record, err
}

func (p *Client) complete(ctx context.Context, caller assistantwire.SecondOpinionCaller, input assistantwire.SecondOpinionRequest, record receipt, report assistantwire.SecondOpinionResponse) (assistantwire.SecondOpinionResponse, error) {
	if !record.accepts(input, report) {
		return assistantwire.SecondOpinionResponse{}, unavailableReviewer()
	}
	now := p.now()
	p.mu.Lock()
	if record.cached != nil {
		report = *record.cached
		report.Cached = true
		report.Quota = record.quota
	} else {
		report.Provider, report.Model, report.ContextFiles = record.provider, record.model, record.files
		report.Quota, report.Cached = record.quota, false
		p.saveCacheLocked(ctx, record.key, report, now)
	}
	p.rememberReviewedLocked(ctx, targetReviewedKey(report.Kind, report.PlanID, report.TodoID), reviewedRecord{report.OpinionID, report.Kind, report.Quota.DirectionID, report.ContentHash, now})
	p.mu.Unlock()
	p.emitRequestedEvent(ctx, caller, report)
	return report, nil
}

func unavailableReviewer() *assistantwire.SecondOpinionError {
	return &assistantwire.SecondOpinionError{Code: assistantwire.SecondOpinionErrReviewerUnavailable, Message: "review unavailable", HTTPStatus: http.StatusServiceUnavailable}
}

func (client *Client) Review(ctx context.Context, caller assistantwire.SecondOpinionCaller, input assistantwire.SecondOpinionRequest) (assistantwire.SecondOpinionResponse, error) {
	var report assistantwire.SecondOpinionResponse
	if !caller.FromHTTP || len(input.ContextFiles) != 0 {
		return report, &assistantwire.SecondOpinionError{Code: assistantwire.SecondOpinionErrWorktreeRequired, Message: "context files require a worktree session", HTTPStatus: http.StatusBadRequest}
	}
	slot, ok := client.installation(ctx)
	if !ok {
		return report, unavailableReviewer()
	}
	ctx = context.WithValue(ctx, reviewInstallation{}, slot)
	current := func() bool {
		if _, live := slot.ReviewTool(ctx, Tool); live {
			return true
		}
		next, ok := client.installation(ctx)
		if !ok || !slot.SamePackage(next) {
			return false
		}
		slot = next
		_, live := slot.ReviewTool(ctx, Tool)
		return live
	}
	if !current() {
		return report, unavailableReviewer()
	}
	model, ok := client.directModel(ctx)
	if !ok {
		return report, &assistantwire.SecondOpinionError{Code: assistantwire.SecondOpinionErrNotConfigured, Message: "configure a direct review.plan model first", HTTPStatus: http.StatusPreconditionFailed}
	}
	target, err := client.assembleTarget(ctx, input, nil)
	if err != nil {
		return report, err
	}
	lang := i18n.FromAcceptLanguage(input.Lang).Or(client.language(ctx))
	record, err := client.lookup(ctx, input, target, model.fingerprint, lang)
	if err != nil {
		return report, cardFailure(err, record.quota)
	}
	if record.cached != nil {
		if !current() {
			return report, unavailableReviewer()
		}
		return client.complete(ctx, caller, input, record, *record.cached)
	}
	card := map[string]any{"kind": input.Kind, "plan_id": input.PlanID, "todo_id": input.TodoID, "lang": lang}
	raw, _ := json.Marshal(card)
	var request wire.ReviewRunParams
	if _, err = slot.CallJSON(ctx, http.MethodPost, reviewPath, raw, "", &request); err != nil || !current() {
		return report, unavailableReviewer()
	}
	if !validInstructions(request) || len(target.document)+len(request.Instructions) > reviewInputBytes {
		return report, cardFailure(reviewTooLarge, record.quota)
	}
	result, err := client.runModel(ctx, &ReviewScope{current: current}, target, model, nil, request)
	if err != nil {
		return report, cardFailure(err, record.quota)
	}
	card["result"] = result
	raw, _ = json.Marshal(card)
	if _, err = slot.CallJSON(ctx, http.MethodPost, reviewPath, raw, "", &report); err != nil || !current() {
		return assistantwire.SecondOpinionResponse{}, unavailableReviewer()
	}
	record.bind(result)
	return client.complete(ctx, caller, input, record, report)
}

func cardFailure(err error, quota assistantwire.SecondOpinionQuota) error {
	var failure *rpc.Error
	if errors.As(err, &failure) && failure.Code == "review_quota_exceeded" {
		quota.Used = quota.Limit
		return &assistantwire.SecondOpinionError{Code: assistantwire.SecondOpinionErrQuotaExceeded, Message: failure.Message, HTTPStatus: http.StatusTooManyRequests, Quota: &quota}
	}
	if err == reviewTooLarge {
		return invalidRequest(reviewTooLarge.Message)
	}
	return &assistantwire.SecondOpinionError{Code: assistantwire.SecondOpinionErrReviewerUnavailable, Message: "review unavailable", HTTPStatus: http.StatusBadGateway}
}
