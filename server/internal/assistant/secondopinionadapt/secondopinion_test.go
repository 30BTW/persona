package secondopinionadapt_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeHost struct {
	mu          sync.Mutex
	settings    map[string][]byte
	binding     assistantwire.ModelBinding
	cfg         ai.Config
	fingerprint string
	plans       map[assistantwire.PlanID]assistantwire.SecondOpinionPlanInput
	decisions   map[wireids.TodoID]assistantwire.SecondOpinionDecisionInput
	worktrees   map[string]assistantwire.SecondOpinionSessionWorktree
	identities  map[string]proto.RepositoryIdentity
	trackedRes  proto.WorktreeReadTrackedResult
	trackedErr  error
	readCalls   int
	events      []db.WorkEvent
	now         time.Time
	loc         *time.Location
	lang        i18n.Lang
}

func newFakeHost(serverURL string) *fakeHost {
	return &fakeHost{
		settings: map[string][]byte{},
		binding:  assistantwire.ModelBinding{Provider: "launcher.reviewer", Model: "review-model"},
		cfg: ai.Config{
			API:                  "messages",
			BaseURL:              serverURL,
			APIKey:               "fixture-key",
			Model:                "review-model",
			ModelMaxOutputTokens: 4096,
		},
		fingerprint: "fp-1",
		plans:       map[assistantwire.PlanID]assistantwire.SecondOpinionPlanInput{},
		decisions:   map[wireids.TodoID]assistantwire.SecondOpinionDecisionInput{},
		worktrees:   map[string]assistantwire.SecondOpinionSessionWorktree{},
		identities:  map[string]proto.RepositoryIdentity{},
		now:         time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC),
		loc:         time.UTC,
		lang:        i18n.En,
	}
}

func (h *fakeHost) Setting(_ context.Context, key string, dst any) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, ok := h.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (h *fakeHost) PutSetting(_ context.Context, key string, value any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	h.settings[key] = raw
	return nil
}

func (h *fakeHost) ResolveReviewPlan(context.Context) (assistantwire.ModelBinding, ai.Config, string, error) {
	return h.binding, h.cfg, h.fingerprint, nil
}

func (h *fakeHost) AIClient(cfg ai.Config) *ai.Client { return ai.New(cfg) }
func (h *fakeHost) Fleet() isolatedreview.Fleet       { return nil }
func (h *fakeHost) Location(context.Context) *time.Location {
	return h.loc
}
func (h *fakeHost) Lang(context.Context) i18n.Lang { return h.lang }

func (h *fakeHost) LoadPlan(_ context.Context, id assistantwire.PlanID, scope *secondopinionadapt.ReviewScope) (assistantwire.SecondOpinionPlanInput, bool, error) {
	p, ok := h.plans[id]
	return p, ok && (scope == nil || scope.Owns("conversation")), nil
}

func (h *fakeHost) LoadDecision(_ context.Context, id wireids.TodoID, scope *secondopinionadapt.ReviewScope) (assistantwire.SecondOpinionDecisionInput, bool, error) {
	d, ok := h.decisions[id]
	return d, ok && (scope == nil || scope.AllowsDecision("conversation", func(machine, session string) bool { return machine == "local" && session == "agent" })), nil
}

func (h *fakeHost) SessionWorktree(_ context.Context, machine wireids.MachineID, session wireids.SessionID) (assistantwire.SecondOpinionSessionWorktree, bool) {
	wt, ok := h.worktrees[string(machine)+":"+string(session)]
	return wt, ok
}

func (h *fakeHost) GitIdentity(_ context.Context, _ wireids.MachineID, cwd string) (proto.RepositoryIdentity, error) {
	id, ok := h.identities[cwd]
	if !ok {
		return proto.RepositoryIdentity{IsRepo: false}, nil
	}
	return id, nil
}

func (h *fakeHost) ReadTrackedFiles(_ context.Context, _ wireids.MachineID, _ proto.WorktreeReadTrackedParams) (proto.WorktreeReadTrackedResult, error) {
	h.mu.Lock()
	h.readCalls++
	h.mu.Unlock()
	return h.trackedRes, h.trackedErr
}

func (h *fakeHost) RecordWorkEvent(_ context.Context, e db.WorkEvent) {
	h.mu.Lock()
	h.events = append(h.events, e)
	h.mu.Unlock()
}

func (h *fakeHost) Now() time.Time { return h.now }

func TestSecondOpinionLifecycleCacheQuotaAntiRubberStampAndTelemetry(t *testing.T) {
	var calls int
	var nextBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, nextBody)
	}))
	defer srv.Close()

	h := newFakeHost(srv.URL)
	plan := assistantwire.SecondOpinionPlanInput{
		PlanID:        "plan-1",
		DirectionID:   "dir-alpha",
		DirectionName: "Alpha",
		DirectionGoal: "Keep reliability high",
		Tasks: []assistantwire.SecondOpinionPlanTaskInput{
			{Title: "Deploy <v2> & verify", Prompt: "Run rollout", Machine: "m1", Cwd: "/repo", Permission: "default"},
		},
	}
	h.plans["plan-1"] = plan
	port := secondopinionadapt.NewPort(h)

	// Unconfigured fails closed with not_configured.
	h.binding = assistantwire.ModelBinding{}
	if port.Available(t.Context()) {
		t.Fatal("expected Available=false when review.plan is empty")
	}
	if _, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindPlan, PlanID: "plan-1",
	}); !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrNotConfigured) {
		t.Fatalf("unconfigured err = %v, want not_configured", err)
	}

	// Restore review.plan binding.
	h.binding = assistantwire.ModelBinding{Provider: "launcher.reviewer", Model: "review-model"}
	if !port.Available(t.Context()) {
		t.Fatal("expected Available=true when configured")
	}

	// Reject disallowed kind ("diff_summary").
	if _, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKind("diff_summary"), PlanID: "plan-1",
	}); !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrInvalidRequest) {
		t.Fatalf("diff_summary err = %v, want invalid_request", err)
	}

	// Anti-rubber-stamp: model returns "approve", 7 findings (none blocking), empty uncovered_scope.
	nextBody = `{"outcome":"approve","summary":"Looks good","findings":[` +
		`{"severity":"concern","title":"F1","detail":"D1","evidence_ref":"T1","what_would_change_decision":"W1"},` +
		`{"severity":"note","title":"F2","detail":"D2","evidence_ref":"T1","what_would_change_decision":"W2"},` +
		`{"severity":"note","title":"F3","detail":"D3","evidence_ref":"T1","what_would_change_decision":"W3"},` +
		`{"severity":"note","title":"F4","detail":"D4","evidence_ref":"T1","what_would_change_decision":"W4"},` +
		`{"severity":"note","title":"F5","detail":"D5","evidence_ref":"T1","what_would_change_decision":"W5"},` +
		`{"severity":"note","title":"F6","detail":"D6","evidence_ref":"T1","what_would_change_decision":"W6"},` +
		`{"severity":"note","title":"F7","detail":"D7","evidence_ref":"T1","what_would_change_decision":"W7"}` +
		`],"uncovered_scope":[]}`

	res1, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindPlan, PlanID: "plan-1",
	})
	if err != nil {
		t.Fatalf("first Review: %v", err)
	}
	if res1.Outcome != modapi.SecondOpinionNoBlockingFound {
		t.Fatalf("outcome = %q, want no_blocking_found (never approve)", res1.Outcome)
	}
	if len(res1.Findings) != 5 {
		t.Fatalf("findings = %d, want hard cap 5", len(res1.Findings))
	}
	if len(res1.UncoveredScope) == 0 {
		t.Fatal("uncovered_scope must be non-empty when no_blocking_found")
	}
	if !res1.AdvisoryOnly || res1.Cached || res1.Quota.Used != 1 || res1.Quota.Limit != 10 {
		t.Fatalf("unexpected res1 metadata: %+v", res1)
	}
	if res1.ContentHash != secondopinionadapt.PlanContentHash(plan) {
		t.Fatalf("content_hash mismatch: %q vs %q", res1.ContentHash, secondopinionadapt.PlanContentHash(plan))
	}

	// Second identical request hits cache: cached=true, no model call, no quota increment.
	res2, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindPlan, PlanID: "plan-1",
	})
	if err != nil {
		t.Fatalf("cached Review: %v", err)
	}
	if !res2.Cached || calls != 1 || res2.Quota.Used != 1 {
		t.Fatalf("cache hit failed: cached=%v calls=%d used=%d", res2.Cached, calls, res2.Quota.Used)
	}

	// Quota enforcement: lower daily limit to 1 and force refresh -> quota_exceeded.
	if _, err := port.UpdatePolicy(t.Context(), modapi.SecondOpinionPolicy{DailyLimit: 1}); err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	_, err = port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindPlan, PlanID: "plan-1", ForceRefresh: true,
	})
	if !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrQuotaExceeded) {
		t.Fatalf("over-quota err = %v, want quota_exceeded", err)
	}

	// Advance to next local day -> quota resets and blocking finding forces outcome=blocking_found.
	h.now = h.now.Add(24 * time.Hour)
	nextBody = `{"outcome":"no_blocking_found","summary":"Risky","findings":[{"severity":"blocking","title":"Missing rollback","detail":"No rollback step","evidence_ref":"Task 1","what_would_change_decision":"Add rollback"}],"uncovered_scope":[]}`
	res3, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindPlan, PlanID: "plan-1", ForceRefresh: true,
	})
	if err != nil {
		t.Fatalf("next-day Review: %v", err)
	}
	if res3.Outcome != modapi.SecondOpinionBlockingFound || res3.Quota.Used != 1 {
		t.Fatalf("next-day outcome=%q used=%d", res3.Outcome, res3.Quota.Used)
	}

	// Telemetry outcome: editing plan before Start upgrades approved_as_is -> edited with stale=true.
	editedPlan := plan
	editedPlan.Tasks = []assistantwire.SecondOpinionPlanTaskInput{
		{Title: "Deploy <v2> & verify", Prompt: "Run rollout with rollback", Machine: "m1", Cwd: "/repo", Permission: "default"},
	}
	editedHash := secondopinionadapt.PlanContentHash(editedPlan)
	port.RecordPlanOutcome(t.Context(), "plan-1", modapi.SecondOpinionActionApprovedAsIs, editedHash)

	var gotOutcome *db.WorkEvent
	for i := range h.events {
		if h.events[i].Kind == "second_opinion_outcome" {
			gotOutcome = &h.events[i]
		}
	}
	if gotOutcome == nil {
		t.Fatalf("expected second_opinion_outcome work event, got %+v", h.events)
	}
	if gotOutcome.Detail["action"] != string(modapi.SecondOpinionActionEdited) || gotOutcome.Detail["stale"] != true {
		t.Fatalf("unexpected outcome telemetry: %+v", gotOutcome.Detail)
	}
}

func TestSecondOpinionContextFilesFourLayerSecurity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":"{\"outcome\":\"no_blocking_found\",\"summary\":\"Checked\",\"findings\":[],\"uncovered_scope\":[\"Runtime not run\"]}"}]}`)
	}))
	defer srv.Close()

	h := newFakeHost(srv.URL)
	h.decisions["todo-1"] = assistantwire.SecondOpinionDecisionInput{
		TodoID:      "todo-1",
		Title:       "Switch DB driver",
		DirectionID: "dir-beta",
		AskedAt:     time.Date(2026, 12, 6, 12, 0, 0, 500, time.UTC),
		Question:    "Approve driver swap?",
		Options:     []assistantwire.SecondOpinionDecisionOptionInput{{Label: "Approve", LeadsTo: "Swap driver"}},
	}
	port := secondopinionadapt.NewPort(h)

	// Layer 1a: HTTP caller rejected with worktree_required.
	_, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindDecision, TodoID: "todo-1", ContextFiles: []string{"README.md"},
	})
	if !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrWorktreeRequired) {
		t.Fatalf("HTTP context_files err = %v, want worktree_required", err)
	}

	// Layer 1b: non-worktree MCP caller rejected with worktree_required.
	caller := modapi.SecondOpinionCaller{MachineID: "m1", SessionID: "s1", FromHTTP: false}
	_, err = port.Review(t.Context(), caller, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindDecision, TodoID: "todo-1", ContextFiles: []string{"README.md"},
	})
	if !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrWorktreeRequired) {
		t.Fatalf("no-worktree MCP err = %v, want worktree_required", err)
	}

	// Bind session to a valid git worktree; default allowlist is empty -> Layer 2 fails closed BEFORE ReadTrackedFiles!
	h.worktrees["m1:s1"] = assistantwire.SecondOpinionSessionWorktree{MachineID: "m1", Cwd: "/code/persona"}
	h.identities["/code/persona"] = proto.RepositoryIdentity{
		IsRepo: true, Root: "/code/persona", Origin: "github.com/nwverse/persona",
	}
	_, err = port.Review(t.Context(), caller, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindDecision, TodoID: "todo-1", ContextFiles: []string{"README.md"},
	})
	if !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrProviderRepoNotAllowed) {
		t.Fatalf("empty allowlist err = %v, want provider_repo_not_allowed", err)
	}
	if h.readCalls != 0 {
		t.Fatalf("ReadTrackedFiles must not be called before allowlist passes, got %d calls", h.readCalls)
	}

	// Allowlist owner/repo for launcher.reviewer -> succeeds and emits receipts + Markdown footer.
	if _, err := port.UpdatePolicy(t.Context(), modapi.SecondOpinionPolicy{
		DailyLimit: 10,
		ProviderRepoAllowlist: map[string][]string{
			"launcher.reviewer": {"nwverse/persona"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.trackedRes = proto.WorktreeReadTrackedResult{
		Root:   "/code/persona",
		Origin: "github.com/nwverse/persona",
		Files: []proto.WorktreeTrackedFile{
			{Path: "README.md", Content: "# Persona\n", SHA256: strings.Repeat("b", 64), BytesRead: 10, Truncated: false},
		},
	}
	res, err := port.Review(t.Context(), caller, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindDecision, TodoID: "todo-1", ContextFiles: []string{"README.md"},
	})
	if err != nil {
		t.Fatalf("allowlisted context_files Review: %v", err)
	}
	if h.readCalls != 1 || len(res.ContextFiles) != 1 || res.ContextFiles[0].SHA256 != strings.Repeat("b", 64) {
		t.Fatalf("unexpected receipts: calls=%d files=%+v", h.readCalls, res.ContextFiles)
	}
	if !strings.Contains(res.ReportMarkdown, "README.md") || !strings.Contains(res.ReportMarkdown, strings.Repeat("b", 64)) {
		t.Fatalf("ReportMarkdown missing receipt footer:\n%s", res.ReportMarkdown)
	}
}

func TestMCPDraftTasksRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream model must not be called when MCP caller supplies draft_tasks")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	h := newFakeHost(srv.URL)
	h.plans["plan-mcp"] = assistantwire.SecondOpinionPlanInput{
		PlanID:      "plan-mcp",
		DirectionID: "dir-1",
		Tasks:       []assistantwire.SecondOpinionPlanTaskInput{{Title: "Deploy", Prompt: "Ship", Machine: "m1", Cwd: "/repo"}},
	}
	port := secondopinionadapt.NewPort(h)
	_, err := port.Review(t.Context(), modapi.SecondOpinionCaller{MachineID: "m1", SessionID: "s1", FromHTTP: false}, modapi.SecondOpinionRequest{
		Kind:       modapi.SecondOpinionKindPlan,
		PlanID:     "plan-mcp",
		DraftTasks: []modapi.SecondOpinionDraftTask{{Title: "Forged", Prompt: "Tampered"}},
	})
	if !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrInvalidRequest) {
		t.Fatalf("MCP draft_tasks err = %v, want invalid_request", err)
	}
}

func TestConcurrentDailyLimitQuotaReservation(t *testing.T) {
	var calls int
	var callsMu sync.Mutex
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	failUpstream := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callsMu.Lock()
		calls++
		fail := failUpstream
		callsMu.Unlock()
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		if fail {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"upstream rejected"}`))
			return
		}
		reply := `{"outcome":"no_blocking_found","summary":"Clean","findings":[],"uncovered_scope":["runtime"]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "review-model",
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	defer srv.Close()

	h := newFakeHost(srv.URL)
	h.plans["plan-q"] = assistantwire.SecondOpinionPlanInput{
		PlanID:      "plan-q",
		DirectionID: "dir-race",
		Tasks:       []assistantwire.SecondOpinionPlanTaskInput{{Title: "Deploy", Prompt: "Run", Machine: "m1", Cwd: "/repo"}},
	}
	port := secondopinionadapt.NewPort(h)
	if _, err := port.UpdatePolicy(t.Context(), modapi.SecondOpinionPolicy{DailyLimit: 1}); err != nil {
		t.Fatal(err)
	}

	// First verify upstream failure releases the in-flight reservation without consuming persistent quota.
	callsMu.Lock()
	failUpstream = true
	callsMu.Unlock()
	close(release)
	if _, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindPlan, PlanID: "plan-q", ForceRefresh: true,
	}); !secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrReviewerUnavailable) {
		t.Fatalf("expected reviewer_unavailable on upstream 502, got %v", err)
	}

	// Now race 8 concurrent ForceRefresh calls under DailyLimit=1: strictly 1 must pass, 7 must get quota_exceeded.
	started = make(chan struct{}, 1)
	release = make(chan struct{})
	callsMu.Lock()
	failUpstream = false
	calls = 0
	callsMu.Unlock()

	const n = 8
	winnerErr := make(chan error, 1)
	go func() {
		_, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
			Kind:         modapi.SecondOpinionKindPlan,
			PlanID:       "plan-q",
			Focus:        "focus-winner",
			ForceRefresh: true,
		})
		winnerErr <- err
	}()
	// Winner is now blocked inside upstream HTTP call with inFlight[dayKey] == 1.
	<-started

	challengerErrs := make(chan error, n-1)
	var wg sync.WaitGroup
	for i := range n - 1 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
				Kind:         modapi.SecondOpinionKindPlan,
				PlanID:       "plan-q",
				Focus:        fmt.Sprintf("focus-%d", idx),
				ForceRefresh: true,
			})
			challengerErrs <- err
		}(i)
	}
	wg.Wait()
	close(challengerErrs)
	close(release)

	okCount, quotaCount := 0, 0
	if err := <-winnerErr; err == nil {
		okCount++
	} else {
		t.Fatalf("winner error: %v", err)
	}
	for err := range challengerErrs {
		if secondopinionadapt.ErrSecondOpinion(err, modapi.SecondOpinionErrQuotaExceeded) {
			quotaCount++
		} else {
			t.Fatalf("unexpected challenger error under concurrent quota limit: %v", err)
		}
	}
	if okCount != 1 || quotaCount != n-1 {
		t.Fatalf("concurrent quota race: ok=%d quota_exceeded=%d, want 1 and %d", okCount, quotaCount, n-1)
	}
	callsMu.Lock()
	gotCalls := calls
	callsMu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("upstream model calls = %d, want 1", gotCalls)
	}
}

func TestDecisionAcceptTelemetryPreHashAndClassification(t *testing.T) {
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "", "10% first", false); got != modapi.SecondOpinionActionApprovedAsIs {
		t.Fatalf("plain accept = %q, want approved_as_is", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("10% first", "", "10% first", false); got != modapi.SecondOpinionActionApprovedAsIs {
		t.Fatalf("recommended option = %q, want approved_as_is", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("Everyone now", "", "10% first", false); got != modapi.SecondOpinionActionEdited {
		t.Fatalf("non-recommended option = %q, want edited", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "not_what_i_asked", "10% first", false); got != modapi.SecondOpinionActionRejected {
		t.Fatalf("not_what_i_asked = %q, want rejected", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "explain_first", "10% first", false); got != modapi.SecondOpinionActionEdited {
		t.Fatalf("explain_first = %q, want edited", got)
	}
	if got := secondopinionadapt.ClassifyDecisionAcceptAction("", "", "10% first", true); got != modapi.SecondOpinionActionEdited {
		t.Fatalf("custom answers = %q, want edited", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := `{"outcome":"no_blocking_found","summary":"Looks solid","findings":[],"uncovered_scope":["prod metrics"]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "review-model",
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	defer srv.Close()

	h := newFakeHost(srv.URL)
	dec := assistantwire.SecondOpinionDecisionInput{
		TodoID:      "todo-accept",
		Title:       "Ship rollout",
		DirectionID: "dir-1",
		AskedAt:     time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Question:    "Roll out to 10%?",
		Recommend:   "10% first",
		Options:     []assistantwire.SecondOpinionDecisionOptionInput{{Label: "10% first", LeadsTo: "Canary"}},
	}
	h.decisions["todo-accept"] = dec
	port := secondopinionadapt.NewPort(h)
	res, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind: modapi.SecondOpinionKindDecision, TodoID: "todo-accept",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Passing the pre-mutation hash keeps stale=false and action=approved_as_is even after the Ask is closed.
	preHash := secondopinionadapt.DecisionContentHash(dec)
	if preHash != res.ContentHash {
		t.Fatalf("preHash %s != res.ContentHash %s", preHash, res.ContentHash)
	}
	port.RecordDecisionOutcome(t.Context(), "todo-accept", modapi.SecondOpinionActionApprovedAsIs, preHash)

	h.mu.Lock()
	defer h.mu.Unlock()
	var outcomeEvent *db.WorkEvent
	for i := range h.events {
		if h.events[i].Kind == "second_opinion_outcome" {
			outcomeEvent = &h.events[i]
		}
	}
	if outcomeEvent == nil {
		t.Fatalf("expected second_opinion_outcome event, got %+v", h.events)
	}
	if outcomeEvent.Detail["action"] != string(modapi.SecondOpinionActionApprovedAsIs) || outcomeEvent.Detail["stale"] != false {
		t.Fatalf("unexpected decision outcome telemetry: %+v", outcomeEvent.Detail)
	}
}

func TestDecisionReviewPromptIncludesSupervisionReason(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody = string(raw)
		reply := `{"outcome":"no_blocking_found","summary":"Reviewed with supervision reason","findings":[],"uncovered_scope":["runtime not executed"]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "review-model",
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	defer srv.Close()

	baseDec := assistantwire.SecondOpinionDecisionInput{
		TodoID:      "todo-reason",
		Title:       "Switch retry backoff",
		DirectionID: "dir-1",
		AskedAt:     time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		Question:    "Approve exponential backoff?",
		Reviews: []assistantwire.SecondOpinionDecisionReviewInput{
			{
				Verdict: "needs_user",
				Note:    "Supervisor verified unit tests",
				At:      time.Date(2026, 12, 6, 11, 55, 0, 0, time.UTC),
			},
		},
	}
	withReason := baseDec
	withReason.Reviews = []assistantwire.SecondOpinionDecisionReviewInput{
		{
			Verdict: "needs_user",
			Reason:  "  External billing SLA requires owner sign-off  ",
			Note:    "Supervisor verified unit tests",
			At:      time.Date(2026, 12, 6, 11, 55, 0, 0, time.UTC),
		},
		{
			Verdict: "rework",
			Reason:  "   \t  ",
			Note:    "   ",
			At:      time.Date(2026, 12, 6, 11, 56, 0, 0, time.UTC),
		},
	}

	// Adding or removing supervision Reason must not perturb DecisionContentHash (matches Web's hash).
	if h1, h2 := secondopinionadapt.DecisionContentHash(baseDec), secondopinionadapt.DecisionContentHash(withReason); h1 != h2 {
		t.Fatalf("DecisionContentHash changed when Reason changed: %s != %s", h1, h2)
	}

	h := newFakeHost(srv.URL)
	h.decisions["todo-reason"] = withReason
	port := secondopinionadapt.NewPort(h)
	if _, err := port.Review(t.Context(), modapi.SecondOpinionCaller{FromHTTP: true}, modapi.SecondOpinionRequest{
		Kind:   modapi.SecondOpinionKindDecision,
		TodoID: "todo-reason",
	}); err != nil {
		t.Fatalf("Review: %v", err)
	}
	for _, want := range []string{
		"verdict=needs_user",
		"reason=External billing SLA requires owner sign-off",
		"note=Supervisor verified unit tests",
		"verdict=rework",
	} {
		if !strings.Contains(capturedBody, want) {
			t.Fatalf("decision review prompt missing %q:\n%s", want, capturedBody)
		}
	}
	if strings.Contains(capturedBody, "verdict=rework reason=") || strings.Contains(capturedBody, "verdict=rework note=") {
		t.Fatalf("whitespace-only Reason/Note emitted empty field in prompt:\n%s", capturedBody)
	}
}

type fakeLarkModules struct {
	loaded bool
	port   modapi.SecondOpinionPort
}

func (m *fakeLarkModules) Loaded(id string) bool {
	return m != nil && m.loaded && id == "second-opinion"
}

func (m *fakeLarkModules) SecondOpinion() modapi.SecondOpinionPort {
	if m == nil {
		return nil
	}
	return m.port
}

func TestLarkPortGatesOnModuleLoadAndIsolatesInstances(t *testing.T) {
	if got := secondopinionadapt.NewLarkPort(nil).SecondOpinion(); got != nil {
		t.Fatalf("nil resolver returned %v, want nil", got)
	}
	if got := secondopinionadapt.NewLarkPort(func() secondopinionadapt.LarkModules { return nil }).SecondOpinion(); got != nil {
		t.Fatalf("nil modules returned %v, want nil", got)
	}
	var typedNil *fakeLarkModules
	if got := secondopinionadapt.NewLarkPort(func() secondopinionadapt.LarkModules { return typedNil }).SecondOpinion(); got != nil {
		t.Fatalf("typed-nil modules returned %v, want nil", got)
	}

	p1 := secondopinionadapt.NewPort(newFakeHost("http://127.0.0.1:1"))
	p2 := secondopinionadapt.NewPort(newFakeHost("http://127.0.0.1:2"))
	off := secondopinionadapt.NewLarkPort(func() secondopinionadapt.LarkModules {
		return &fakeLarkModules{loaded: false, port: p1}
	})
	if got := off.SecondOpinion(); got != nil {
		t.Fatalf("unloaded module returned %v, want nil", got)
	}

	lp1 := secondopinionadapt.NewLarkPort(func() secondopinionadapt.LarkModules {
		return &fakeLarkModules{loaded: true, port: p1}
	})
	lp2 := secondopinionadapt.NewLarkPort(func() secondopinionadapt.LarkModules {
		return &fakeLarkModules{loaded: true, port: p2}
	})

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if lp1.SecondOpinion() != p1 {
				t.Errorf("lp1 returned unexpected port")
			}
		}()
		go func() {
			defer wg.Done()
			if lp2.SecondOpinion() != p2 {
				t.Errorf("lp2 returned unexpected port")
			}
		}()
	}
	wg.Wait()
}
