//go:build !assistant_shard || assistant_todo

package assistant

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRepoGateInputsUseExplicitDeliveryLinks(t *testing.T) {
	const repoURL = "https://github.com/org/core"
	delivery := TodoPRStatus{URL: repoURL + "/pull/1", State: "merged"}
	reference := TodoPRStatus{URL: repoURL + "/pull/2", State: "open", Checks: "failure"}
	unlinked := TodoPRStatus{URL: repoURL + "/pull/3", State: "open", Checks: "failure"}
	bound := []repository.TaskRepository{{
		SourceSnapshot: repository.SourceSnapshot{Identity: repository.Identity{CanonicalURL: repoURL}},
		Links: []repository.TaskLink{
			{Kind: "pull_request", CanonicalURL: delivery.URL, Role: repository.LinkRoleDelivery},
			{Kind: "pull_request", CanonicalURL: reference.URL, Role: repository.LinkRoleReference},
		},
	}}
	want := []repoGatePR{{URL: delivery.URL, State: "merged"}}

	for _, tc := range []struct {
		name string
		todo Todo
	}{
		{"unlinked current observation", Todo{PRStatus: &unlinked, OtherPRs: []TodoPRStatus{delivery, reference}}},
		{"unlinked earlier observation", Todo{PRStatus: &delivery, OtherPRs: []TodoPRStatus{unlinked, reference}}},
		{"unlinked URL without observation", Todo{PRURL: unlinked.URL, OtherPRs: []TodoPRStatus{delivery, reference}}},
		{"same-repo reference", Todo{PRStatus: &delivery, OtherPRs: []TodoPRStatus{reference}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := buildRepoGateInputs(tc.todo, bound)
			if len(inputs) != 1 || !inputs[0].IsTarget || !reflect.DeepEqual(inputs[0].PRs, want) {
				t.Fatalf("repo gate inputs = %+v, want one target with PRs %+v", inputs, want)
			}
		})
	}
}

func TestRepoGateEmptyInput(t *testing.T) {
	if got := aggregateRepoGate(nil); got != nil {
		t.Fatalf("aggregateRepoGate(nil) = %+v, want nil", got)
	}
	if got := aggregateRepoGate([]repoGateRepo{}); got != nil {
		t.Fatalf("aggregateRepoGate(empty) = %+v, want nil", got)
	}
}

func TestRepoGateReferenceOnlyDoesNotBlock(t *testing.T) {
	repos := []repoGateRepo{
		{
			RepoKey:   "https://github.com/org/docs-ref",
			RepoLabel: "org/docs-ref",
			IsTarget:  false,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/docs-ref/pull/1", State: "open", Checks: "failure", Conflicts: true},
			},
		},
		{
			RepoKey:   "https://github.com/org/upstream-ref",
			RepoLabel: "org/upstream-ref",
			IsTarget:  false,
		},
	}
	want := &assistantwire.RepoGate{
		State:          repoGateReferenceOnly,
		TargetCount:    0,
		ReadyCount:     0,
		ReferenceCount: 2,
		Reason:         "reference_only",
	}
	if got := aggregateRepoGate(repos); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestRepoGateIgnoresFailingReferenceReposWhenTargetsReady(t *testing.T) {
	repos := []repoGateRepo{
		{
			RepoKey:   "https://github.com/org/api",
			RepoLabel: "org/api",
			IsTarget:  true,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/api/pull/10", State: "merged"},
			},
		},
		{
			RepoKey:   "https://github.com/org/web",
			RepoLabel: "org/web",
			IsTarget:  true,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/web/pull/20", State: "open", Review: "approved", Checks: "success"},
			},
		},
		{
			RepoKey:   "https://github.com/org/reference-red",
			RepoLabel: "org/reference-red",
			IsTarget:  false,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/reference-red/pull/99", State: "open", Checks: "failure", Conflicts: true, Review: "changes_requested"},
			},
		},
		{
			RepoKey:   "https://github.com/org/reference-empty",
			RepoLabel: "org/reference-empty",
			IsTarget:  false,
		},
	}
	want := &assistantwire.RepoGate{
		State:          repoGateReady,
		TargetCount:    2,
		ReadyCount:     2,
		ReferenceCount: 2,
		Reason:         "all_targets_ready",
	}
	if got := aggregateRepoGate(repos); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestRepoGateWeakestLinkPriorityOrder(t *testing.T) {
	repoMissing := repoGateRepo{
		RepoKey: "k-missing", RepoLabel: "org/a-missing", IsTarget: true,
	}
	repoClosedOnly := repoGateRepo{
		RepoKey: "k-closed", RepoLabel: "org/b-closed", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/b-closed/pull/1", State: "closed"}},
	}
	repoOpen := repoGateRepo{
		RepoKey: "k-open", RepoLabel: "org/c-open", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/c-open/pull/2", State: "open"}},
	}
	repoChecksPending := repoGateRepo{
		RepoKey: "k-pending", RepoLabel: "org/d-pending", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/d-pending/pull/3", State: "open", Review: "approved", Checks: "pending"}},
	}
	repoDraft := repoGateRepo{
		RepoKey: "k-draft", RepoLabel: "org/e-draft", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/e-draft/pull/4", State: "open", Draft: true}},
	}
	repoReviewReq := repoGateRepo{
		RepoKey: "k-review", RepoLabel: "org/f-review", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/f-review/pull/5", State: "open", Review: "required", Checks: "success"}},
	}
	repoChanges := repoGateRepo{
		RepoKey: "k-changes", RepoLabel: "org/g-changes", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/g-changes/pull/6", State: "open", Review: "changes_requested", Checks: "success"}},
	}
	repoConflict := repoGateRepo{
		RepoKey: "k-conflict", RepoLabel: "org/h-conflict", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/h-conflict/pull/7", State: "open", Conflicts: true, Review: "changes_requested"}},
	}
	repoCIFail := repoGateRepo{
		RepoKey: "k-ci", RepoLabel: "org/i-ci", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/i-ci/pull/8", State: "open", Checks: "failure", Conflicts: true}},
	}
	repoReady := repoGateRepo{
		RepoKey: "k-ready", RepoLabel: "org/j-ready", IsTarget: true,
		PRs: []repoGatePR{{URL: "https://github.com/org/j-ready/pull/9", State: "merged"}},
	}

	cases := []struct {
		name         string
		repos        []repoGateRepo
		wantState    assistantwire.TodoRepoGateState
		wantRepo     string
		wantPR       string
		wantReason   string
		wantTarget   int
		wantReady    int
		wantRefCount int
	}{
		{
			name:       "blocked_ci beats conflict and all others",
			repos:      []repoGateRepo{repoReady, repoMissing, repoChecksPending, repoReviewReq, repoChanges, repoConflict, repoCIFail},
			wantState:  repoGateBlockedCI,
			wantRepo:   "org/i-ci",
			wantPR:     "https://github.com/org/i-ci/pull/8",
			wantReason: "ci_failed",
			wantTarget: 7,
			wantReady:  1,
		},
		{
			name:       "blocked_conflict beats changes_requested",
			repos:      []repoGateRepo{repoReady, repoMissing, repoChecksPending, repoReviewReq, repoChanges, repoConflict},
			wantState:  repoGateBlockedConflict,
			wantRepo:   "org/h-conflict",
			wantPR:     "https://github.com/org/h-conflict/pull/7",
			wantReason: "merge_conflicts",
			wantTarget: 6,
			wantReady:  1,
		},
		{
			name:       "blocked_changes beats awaiting_review",
			repos:      []repoGateRepo{repoReady, repoMissing, repoChecksPending, repoDraft, repoReviewReq, repoChanges},
			wantState:  repoGateBlockedChanges,
			wantRepo:   "org/g-changes",
			wantPR:     "https://github.com/org/g-changes/pull/6",
			wantReason: "changes_requested",
			wantTarget: 6,
			wantReady:  1,
		},
		{
			name:       "awaiting_review draft beats checks_pending",
			repos:      []repoGateRepo{repoReady, repoMissing, repoChecksPending, repoDraft},
			wantState:  repoGateAwaitingReview,
			wantRepo:   "org/e-draft",
			wantPR:     "https://github.com/org/e-draft/pull/4",
			wantReason: "draft_pr",
			wantTarget: 4,
			wantReady:  1,
		},
		{
			name:       "awaiting_review required beats checks_pending",
			repos:      []repoGateRepo{repoReady, repoMissing, repoChecksPending, repoReviewReq},
			wantState:  repoGateAwaitingReview,
			wantRepo:   "org/f-review",
			wantPR:     "https://github.com/org/f-review/pull/5",
			wantReason: "review_required",
			wantTarget: 4,
			wantReady:  1,
		},
		{
			name:       "checks_pending beats missing_pr",
			repos:      []repoGateRepo{repoReady, repoMissing, repoChecksPending},
			wantState:  repoGateChecksPending,
			wantRepo:   "org/d-pending",
			wantPR:     "https://github.com/org/d-pending/pull/3",
			wantReason: "checks_pending",
			wantTarget: 3,
			wantReady:  1,
		},
		{
			name:       "open pr without approval counts as checks_pending over missing_pr",
			repos:      []repoGateRepo{repoReady, repoMissing, repoOpen},
			wantState:  repoGateChecksPending,
			wantRepo:   "org/c-open",
			wantPR:     "https://github.com/org/c-open/pull/2",
			wantReason: "pr_open",
			wantTarget: 3,
			wantReady:  1,
		},
		{
			name:       "missing_pr when target has no PRs",
			repos:      []repoGateRepo{repoReady, repoMissing},
			wantState:  repoGateMissingPR,
			wantRepo:   "org/a-missing",
			wantPR:     "",
			wantReason: "missing_pr",
			wantTarget: 2,
			wantReady:  1,
		},
		{
			name:       "closed-only PR treated as missing_pr",
			repos:      []repoGateRepo{repoReady, repoClosedOnly},
			wantState:  repoGateMissingPR,
			wantRepo:   "org/b-closed",
			wantPR:     "",
			wantReason: "missing_pr",
			wantTarget: 2,
			wantReady:  1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := aggregateRepoGate(tc.repos)
			want := &assistantwire.RepoGate{
				State:          tc.wantState,
				TargetCount:    tc.wantTarget,
				ReadyCount:     tc.wantReady,
				ReferenceCount: tc.wantRefCount,
				BlockingRepo:   tc.wantRepo,
				BlockingPr:     tc.wantPR,
				Reason:         tc.wantReason,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestRepoGateDeterministicTieBreakingAcrossOrders(t *testing.T) {
	repos := []repoGateRepo{
		{
			RepoKey:   "https://github.com/org/z-service",
			RepoLabel: "org/z-service",
			IsTarget:  true,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/z-service/pull/1", State: "open", Checks: "failure"},
			},
		},
		{
			RepoKey:   "https://github.com/org/a-service",
			RepoLabel: "org/a-service",
			IsTarget:  true,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/a-service/pull/9", State: "open", Checks: "failure"},
				{URL: "https://github.com/org/a-service/pull/2", State: "open", Checks: "failure"},
			},
		},
		{
			RepoKey:   "https://github.com/org/m-service",
			RepoLabel: "org/m-service",
			IsTarget:  true,
			PRs: []repoGatePR{
				{URL: "https://github.com/org/m-service/pull/5", State: "merged"},
			},
		},
	}

	want := &assistantwire.RepoGate{
		State:          repoGateBlockedCI,
		TargetCount:    3,
		ReadyCount:     1,
		ReferenceCount: 0,
		BlockingRepo:   "org/a-service",
		BlockingPr:     "https://github.com/org/a-service/pull/2",
		Reason:         "ci_failed",
	}

	if got := aggregateRepoGate(repos); !reflect.DeepEqual(got, want) {
		t.Fatalf("forward order: got %+v, want %+v", got, want)
	}

	reversed := slices.Clone(repos)
	slices.Reverse(reversed)
	if got := aggregateRepoGate(reversed); !reflect.DeepEqual(got, want) {
		t.Fatalf("reverse order: got %+v, want %+v", got, want)
	}
}

func TestTodosV2RepoGateTracksDeliveryAcrossTargets(t *testing.T) {
	const apiPR = "https://github.com/org/api/pull/1"
	const webPR = "https://github.com/org/web/pull/2"
	bound := []repository.TaskRepository{
		{
			RepoID:         "api",
			SourceSnapshot: repository.SourceSnapshot{Identity: repository.Identity{Path: "org/api"}},
			Links:          []repository.TaskLink{{Kind: "pull_request", CanonicalURL: apiPR, Role: repository.LinkRoleDelivery}},
		},
		{
			RepoID:         "web",
			SourceSnapshot: repository.SourceSnapshot{Identity: repository.Identity{Path: "org/web"}},
		},
	}
	for _, tc := range []struct {
		name     string
		pr       *TodoPRStatus
		want     assistantwire.TodoRepoGateState
		blocking bool
		ready    int
	}{
		{name: "binding only", want: repoGateMissingPR, ready: 1},
		{name: "closed without merging", pr: &TodoPRStatus{URL: webPR, State: "closed", Checks: "failure"}, want: repoGateMissingPR, ready: 1},
		{name: "checks running", pr: &TodoPRStatus{URL: webPR, State: "open", Checks: "pending"}, want: repoGateChecksPending, blocking: true, ready: 1},
		{name: "checks failed", pr: &TodoPRStatus{URL: webPR, State: "open", Checks: "failure"}, want: repoGateBlockedCI, blocking: true, ready: 1},
		{name: "review required", pr: &TodoPRStatus{URL: webPR, State: "open", Review: "required", Checks: "success"}, want: repoGateAwaitingReview, blocking: true, ready: 1},
		{name: "merged", pr: &TodoPRStatus{URL: webPR, State: "merged"}, want: repoGateReady, ready: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bindings := slices.Clone(bound)
			if tc.pr != nil {
				bindings[1].Links = []repository.TaskLink{{Kind: "pull_request", CanonicalURL: webPR, Role: repository.LinkRoleDelivery}}
			}
			todo := Todo{PRStatus: tc.pr, OtherPRs: []TodoPRStatus{{URL: apiPR, State: "merged"}}}
			gate := snapshotRepoGate(todo, bindings, true)
			if gate == nil || gate.State != tc.want || gate.ReadyCount != tc.ready || gate.TargetCount != 2 {
				t.Fatalf("repo gate = %+v, want %s with %d/2 targets ready", gate, tc.want, tc.ready)
			}
			wantRepo, wantPR := "", ""
			if tc.blocking {
				wantRepo, wantPR = "org/web", webPR
			}
			if gate.BlockingRepo != wantRepo || gate.BlockingPr != wantPR || (repoGateProjection(gate) != nil) != tc.blocking {
				t.Fatalf("repo gate = %+v, want blocker %q %q", gate, wantRepo, wantPR)
			}
		})
	}
}

func TestTodosV2MergedPrerequisiteUsesTargetDeliveryBindings(t *testing.T) {
	st := &todoReadyRepoStore{memStore: &memStore{}}
	s, _ := newTodoReadyService(t, st)
	ctx := t.Context()
	setTodosV2Enabled(t, s, true)

	root := createRequestAndPiece(t, s, "conv1", "Rollout", "", "", nil)
	pre := createRequestAndPiece(t, s, "conv1", "Two-repository delivery", "", root.ID, nil)
	dep := createRequestAndPiece(t, s, "conv1", "Downstream work", "", root.ID, []string{pre.ID})
	const api = "https://github.com/example/api/pull/1"
	const web = "https://github.com/example/web/pull/2"
	const reference = "https://github.com/example/docs/pull/3"
	bound := []repository.TaskRepository{
		{RepoID: "api", Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: api}}},
		{RepoID: "web"},
		{RepoID: "docs", Links: []repository.TaskLink{{Kind: "pull_request", CanonicalURL: reference, Role: repository.LinkRoleReference}}},
	}
	st.setRepo(pre.ID, repository.TaskSet{Repositories: bound})
	s.setTaskStage(ctx, pre.ID, "review", api)
	if _, err := s.updateTaskRuntime(ctx, pre.ID, func(_ Todo, stage *todoStage) (bool, error) {
		stage.Phase = assistantwire.TaskPhaseReviewing
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	observe := func(url, state string) {
		t.Helper()
		if err := s.applyPRStatus(ctx, todoNow(s, pre.ID), TodoPRStatus{
			URL: url, State: state, CheckedAt: time.Now(), Review: "approved", Checks: "success",
		}); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(wantGate assistantwire.TodoRepoGateState, wantMerged bool) {
		t.Helper()
		current := todoNow(s, pre.ID)
		if gate := projectRepoGate(current, bound); gate == nil || gate.State != wantGate {
			t.Fatalf("repo gate = %+v, want %s", gate, wantGate)
		}
		for _, task := range []PlanTask{{}, {UnlockStage: "merged"}} {
			got, err := s.taskTodoReadiness(ctx, dep, task)
			if err != nil || got.ready() != wantMerged {
				t.Fatalf("after readiness for unlock_stage %q = %+v, %v, want %v", task.UnlockStage, got, err, wantMerged)
			}
			if wantMerged && (len(got.prerequisites) != 1 || !slices.Equal(got.prerequisites[0].MergedPRs, []string{api, web})) {
				t.Fatalf("delivery evidence = %+v, want both target PRs", got.prerequisites)
			}
		}
	}
	observe(api, "merged")
	assert(repoGateMissingPR, false)
	if current := todoNow(s, pre.ID); current.Stage != "review" || current.Delivery == nil || current.Delivery.State != deliveryPR {
		t.Fatalf("single PR advanced partial delivery: stage=%q, delivery=%+v", current.Stage, current.Delivery)
	}

	// Old progress markers and an approved green PR still cannot establish a merge.
	s.setTaskStage(ctx, pre.ID, "verify", api)
	bound = slices.Clone(bound)
	bound[1].Links = []repository.TaskLink{{Kind: "pull_request", CanonicalURL: web}}
	st.setRepo(pre.ID, repository.TaskSet{Repositories: bound})
	s.setTaskStage(ctx, pre.ID, "review", web)
	observe(web, "open")
	assert(repoGateReady, false)
	observe(web, "closed")
	assert(repoGateMissingPR, false)
	observe(web, "open")
	observe(web, "merged")
	assert(repoGateReady, true)
}
