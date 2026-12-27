package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

type stubDirectionPort struct {
	isLead  func(ctx context.Context, sid string) bool
	leads   func(ctx context.Context) []string
	pinPick func(ctx context.Context, machine, sid string) (ModelPick, bool)
}

func (p stubDirectionPort) IsDirectionLead(ctx context.Context, sid string) bool {
	return p.isLead != nil && p.isLead(ctx, sid)
}

func (p stubDirectionPort) DirectionLeads(ctx context.Context) []string {
	if p.leads == nil {
		return nil
	}
	return p.leads(ctx)
}

func (p stubDirectionPort) DirectionPinPick(ctx context.Context, machine, sid string) (ModelPick, bool) {
	if p.pinPick == nil {
		return ModelPick{}, false
	}
	return p.pinPick(ctx, machine, sid)
}

type stubConversationPolicyPort struct {
	purposeAllowed  func(ctx context.Context, purpose string) bool
	isVisitor       func(ctx context.Context, machine, sid string) bool
	pickChanged     func(ctx context.Context, sid string)
	switchAllConv   func(ctx context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string)
	followAcross    func(ctx context.Context) bool
	reportedChanged func(ctx context.Context, launcher string)
}

func (p stubConversationPolicyPort) ModelPurposeAllowed(ctx context.Context, purpose string) bool {
	if p.purposeAllowed == nil {
		return true
	}
	return p.purposeAllowed(ctx, purpose)
}

func (p stubConversationPolicyPort) IsVisitorConversation(ctx context.Context, machine, sid string) bool {
	return p.isVisitor != nil && p.isVisitor(ctx, machine, sid)
}

func (p stubConversationPolicyPort) ModelPickChanged(ctx context.Context, sid string) {
	if p.pickChanged != nil {
		p.pickChanged(ctx, sid)
	}
}

func (p stubConversationPolicyPort) SwitchAllConversation(ctx context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
	if p.switchAllConv == nil {
		return "", assistantwire.ModelConversationRoleOther, "assistant"
	}
	return p.switchAllConv(ctx, machine, sid)
}

func (p stubConversationPolicyPort) FollowAcrossAgents(ctx context.Context) bool {
	return p.followAcross != nil && p.followAcross(ctx)
}

func (p stubConversationPolicyPort) ReportedModelsChanged(ctx context.Context, launcher string) {
	if p.reportedChanged != nil {
		p.reportedChanged(ctx, launcher)
	}
}

type stubWorkflowBudgetPort struct {
	controller func() *workflowbudget.Controller
	onResumed  func(ctx context.Context, workflowID assistantwire.WorkflowID)
}

func (p stubWorkflowBudgetPort) WorkflowBudgetController() *workflowbudget.Controller {
	if p.controller == nil {
		return nil
	}
	return p.controller()
}

func (p stubWorkflowBudgetPort) OnWorkflowBudgetResumed(ctx context.Context, workflowID assistantwire.WorkflowID) {
	if p.onResumed != nil {
		p.onResumed(ctx, workflowID)
	}
}

func TestExplicitPolicyPortDeniesDisallowedPurpose(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.ownModels = true
	st := newMemStoreL3()
	_ = newServiceOn(t, f, st)

	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":       "claude-sonnet-4-6",
			"stop_reason": "end_turn",
			"content":     []map[string]string{{"type": "text", "text": "ok"}},
		})
	}))
	defer srv.Close()

	var allowed atomic.Bool
	allowed.Store(false)
	var checkedPurpose atomic.Value
	c := New(f, WithConversationPolicy(stubConversationPolicyPort{
		purposeAllowed: func(_ context.Context, purpose string) bool {
			checkedPurpose.Store(purpose)
			return allowed.Load()
		},
	}))
	c.discoveredAllowAll = true
	c.SetModelsSecret(secretkey.NewWithFallback(""))

	key, err := c.SealKey("secret-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, c, StoredLauncher{
		KeySealed: key,
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw-main",
			Kind:    "api",
			BaseURL: srv.URL,
			Model:   "claude-sonnet-4-6",
		},
	})
	if err := c.SaveModelRecord(ctx, "inbox.triage", 0, assistantwire.ModelBinding{
		Provider: "launcher.gw-main",
		Model:    "claude-sonnet-4-6",
	}); err != nil {
		t.Fatal(err)
	}

	if !c.PurposeDisabled(ctx, "inbox.triage.group") {
		t.Fatal("PurposeDisabled must return true when ModelPurposeAllowed denies the purpose")
	}
	if got, _ := checkedPurpose.Load().(string); got != "inbox.triage.group" {
		t.Fatalf("ModelPurposeAllowed saw %q, want inbox.triage.group", got)
	}

	client := c.PurposeModel("inbox.triage.group")
	_, callErr := client.Chat(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "triage"}}})
	if !IsPurposeDisabled(callErr) {
		t.Fatalf("denied purpose call err = %v, want ErrPurposeDisabled", callErr)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("denied purpose reached upstream %d times, want 0", upstreamHits.Load())
	}

	// Concurrent reads while toggling policy must remain race-free and respect updates immediately.
	allowed.Store(true)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.PurposeDisabled(ctx, "inbox.triage.group")
		}()
	}
	wg.Wait()
	if c.PurposeDisabled(ctx, "inbox.triage.group") {
		t.Fatal("PurposeDisabled must return false once ModelPurposeAllowed permits the purpose")
	}
}

func TestExplicitPolicyPortEnforcesVisitorIsolationAndPickChanged(t *testing.T) {
	ctx := t.Context()
	s, f := pickFixtureM8(t)
	f.setSessions("server",
		proto.Session{SessionID: "visitor-1", Assistant: true, Launcher: "claude"},
		proto.Session{SessionID: "owner-1", Assistant: true, Launcher: "claude"},
	)

	var mu sync.Mutex
	var changed []string
	s.policy = stubConversationPolicyPort{
		isVisitor: func(_ context.Context, machine, sid string) bool {
			return machine == "server" && sid == "visitor-1"
		},
		pickChanged: func(_ context.Context, sid string) {
			mu.Lock()
			changed = append(changed, sid)
			mu.Unlock()
		},
	}

	// Visitor conversation cannot switch to a different launcher.
	_, err := s.PlanModelPick(ctx, "visitor-1", "server", proto.ModelPick{
		Launcher: "gw", Model: "m1",
	}, i18n.En, assistantwire.ModelPickSourceApp)
	var localized *i18n.Message
	if !errors.As(err, &localized) || localized.Key != "assistant-conversation_segments.visitor_switch_unsupported" {
		t.Fatalf("visitor cross-launcher pick err = %v, want visitor_switch_unsupported", err)
	}

	// Visitor conversation may still keep its current launcher and adjust model/effort.
	sameLauncherPick, err := s.PlanModelPick(ctx, "visitor-1", "server", proto.ModelPick{
		Launcher: "claude", Model: "sonnet", Effort: "low",
	}, i18n.En, assistantwire.ModelPickSourceApp)
	if err != nil {
		t.Fatalf("visitor same-launcher pick failed: %v", err)
	}
	if err := s.SetModelPick(ctx, "visitor-1", &sameLauncherPick); err != nil {
		t.Fatalf("SetModelPick(visitor-1): %v", err)
	}

	// Non-visitor conversation can switch launchers and triggers ModelPickChanged.
	ownerPick, err := s.PickModelWithSource(ctx, "owner-1", "server", proto.ModelPick{
		Launcher: "gw", Model: "m1",
	}, i18n.En, assistantwire.ModelPickSourceApp)
	if err != nil || ownerPick.Launcher != "gw" {
		t.Fatalf("owner cross-launcher pick = %+v err=%v, want gw", ownerPick, err)
	}

	mu.Lock()
	gotChanged := append([]string(nil), changed...)
	mu.Unlock()
	if len(gotChanged) != 2 || gotChanged[0] != "visitor-1" || gotChanged[1] != "owner-1" {
		t.Fatalf("ModelPickChanged callbacks = %v, want [visitor-1 owner-1]", gotChanged)
	}
}

func TestExplicitWorkflowBudgetPortWiresControllerAndResumeCallback(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }))

	f := newFakeHub().withMachine()
	f.ownModels = true
	st := &workflowBudgetMemStore{memStoreL3: newMemStoreL3()}
	_ = newServiceOn(t, f, st)
	f.mux = http.NewServeMux()

	injectedCtrl := workflowbudget.NewController(st, workflowbudget.WithDigest(st, time.Hour))
	var mu sync.Mutex
	var resumedIDs []assistantwire.WorkflowID

	c := New(f, WithWorkflowBudget(stubWorkflowBudgetPort{
		controller: func() *workflowbudget.Controller { return injectedCtrl },
		onResumed: func(_ context.Context, wf assistantwire.WorkflowID) {
			mu.Lock()
			resumedIDs = append(resumedIDs, wf)
			mu.Unlock()
		},
	}))
	c.SpendingCapRoutesWith(lim)

	var wg sync.WaitGroup
	for _, wf := range []string{"todo:wf-a", "todo:wf-b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/budgets/"+id+"/resume", strings.NewReader(`{}`))
			f.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("POST resume %s status=%d body=%s", id, rec.Code, rec.Body.String())
			}
		}(wf)
	}
	wg.Wait()

	mu.Lock()
	got := append([]assistantwire.WorkflowID(nil), resumedIDs...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("OnWorkflowBudgetResumed count = %d (%v), want 2", len(got), got)
	}
	seen := map[assistantwire.WorkflowID]bool{}
	for _, id := range got {
		seen[id] = true
	}
	if !seen["todo:wf-a"] || !seen["todo:wf-b"] {
		t.Fatalf("OnWorkflowBudgetResumed saw %v, want todo:wf-a and todo:wf-b", got)
	}
}
