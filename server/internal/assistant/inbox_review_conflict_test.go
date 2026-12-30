//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// A persisted publication must resume forwarding after the process-local kick is lost.
func TestReviewConflictRestartBeforeForwardResumesStoredItem(t *testing.T) {
	ctx := t.Context()
	f := newExternalRoutingFixture(t)
	target := f.todo(t, "todo_restart_conflict", "restart_agent")
	const url = "https://github.com/example/repo/pull/304"
	_, _, err := f.store.ImportTodoRepositoryLinkDetails(ctx, string(target.ID), []repository.LinkInput{{URL: url, Role: "delivery"}}, "explicit")
	mustDo(t, err)
	f.Service.followStagePRs(ctx, string(target.ID), []string{url})
	turnInboxTodoForwardOn(t, f.Service)
	// At the crash boundary only the row and head receipt survive. Source collection must not
	// start either of the old service's background passes that can forward the row.
	oldInbox := &f.Service.inbox
	oldInbox.handing.Lock()
	defer oldInbox.handing.Unlock()
	oldInbox.forwarding.Lock()
	defer oldInbox.forwarding.Unlock()
	f.collect(t, w.InboxSource{ID: "github", Extension: true})
	status := stages.TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "restart-head", BaseOID: "base", CheckedAt: time.Now()}
	mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
	if got := f.sent(); len(got) != 0 {
		t.Fatalf("sent before simulated restart: %v", got)
	}
	if storedConflict(t, f, status.HeadOID).TodoForward != nil {
		t.Fatal("undelivered row already has a forwarding receipt")
	}
	restart := func() {
		f.Service = New(Options{Hub: f.hub, Store: func() Store { return f.store }, Logf: testLogf(t)})
		f.hub.inbox.svc = f.Service
		mustDo(t, f.Service.ensureTodosLoaded(ctx))
	}
	restart()
	// Only the existing PR observer runs: no new Inbox collection or direct
	// manual forwarding call is allowed to conceal a lost wake.
	status.CheckedAt = time.Now().Add(deployRecheck)
	mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
	waitFor(t, "persisted conflict delivery after restart", func() bool { return len(f.sent()) > 0 })
	f.Service.inbox.forwarding.Lock()
	f.Service.inbox.forwarding.Unlock()
	if got := f.sent(); len(got) != 1 || got[0] != "restart_agent" {
		t.Fatalf("recovered sends: %v", got)
	}
	if got := storedConflict(t, f, status.HeadOID).TodoForward; got == nil || got.Status != TodoForwardQueued || got.SessionID != "restart_agent" {
		t.Fatal("working Agent's accepted queue receipt was not persisted")
	}
	// A second process restart must load the completed/queued ledger instead
	// of duplicating the accepted input while the bound Agent is working.
	restart()
	for range 3 {
		mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
	}
	f.Service.inbox.forwarding.Lock()
	f.Service.inbox.forwarding.Unlock()
	if got := f.sent(); len(got) != 1 {
		t.Fatalf("restart replayed a queued delivery: %v", got)
	}
}

func TestReviewConflictExternalCaptureAdmission(t *testing.T) {
	for _, tc := range []struct {
		scoped, collected, extension bool
		newer                        string
	}{
		{false, true, false, ""}, {true, true, false, ""}, {true, false, false, ""}, {false, true, true, ""}, {true, true, true, ""},
		{true, true, true, "clean"}, {true, true, true, "changed"},
	} {
		t.Run(fmt.Sprintf("scoped=%t/collected=%t/extension=%t/newer=%s", tc.scoped, tc.collected, tc.extension, tc.newer), func(t *testing.T) {
			ctx := t.Context()
			f := newExternalRoutingFixture(t)
			target := f.todo(t, "todo_conflict", "conflict_agent")
			const url = "https://github.com/example/repo/pull/303"
			_, _, err := f.store.ImportTodoRepositoryLinkDetails(ctx, string(target.ID), []repository.LinkInput{{URL: url, Role: "delivery"}}, "explicit")
			mustDo(t, err)
			setTodoPRURL(f.Service, url, Todo{ID: string(target.ID)})
			turnInboxTodoForwardOn(t, f.Service)
			// An ordinary collection enables production external-source capture.
			if tc.collected {
				f.collect(t, w.InboxSource{ID: "github", Extension: tc.extension})
			}
			if tc.scoped {
				path, err := externalbindingadapt.Path(source.GitHubRef(connector.InboxThing{URL: url}))
				mustDo(t, err)
				f.bind(t, path[0], target, externalRealtime())
			}
			status := stages.TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "conflict-head", BaseOID: "base-one", CheckedAt: time.Now()}
			s := f.Service
			if tc.newer != "" {
				other := f.todo(t, "todo_other", "other_agent")
				newer := stages.TodoPRStatus{URL: url, State: "open", HeadOID: status.HeadOID, BaseOID: status.BaseOID, Mergeable: true, CheckedAt: status.CheckedAt.Add(time.Second)}
				if tc.newer == "changed" {
					newer.HeadOID = "new"
				}
				s.todos.mu.Lock()
				s.todos.todos[string(other.ID)].PRURL, s.todos.todos[string(other.ID)].PRStatus = url, &newer
				s.todos.mu.Unlock()
				mustDo(t, s.publishReviewConflict(ctx, string(other.ID), newer))
			}
			mustDo(t, s.publishReviewConflict(ctx, string(target.ID), status))
			s.inbox.forwarding.Lock()
			s.inbox.forwarding.Unlock()
			row := storedConflict(t, f, status.HeadOID)
			if item, ok := s.inbox.Live(row.ID); !ok || item.CheckingRoute() || tc.scoped && item.ExternalRouteOf != status.HeadOID {
				t.Fatal("unexpected synthetic conflict admission")
			}
			s.forwardInboxToTodos(ctx)
			f.sweep(t, time.Now())
			if tc.newer != "" {
				if len(f.sent()) != 0 {
					t.Fatal("stale scoped conflict reached Agent")
				}
				for range 2 {
					status.CheckedAt = status.CheckedAt.Add(2 * time.Second)
					obs := status
					s.todos.mu.Lock()
					s.todos.todos[string(target.ID)].PRStatus = &obs
					s.todos.mu.Unlock()
					mustDo(t, s.publishReviewConflict(ctx, string(target.ID), status))
					f.sweep(t, time.Now().Add(time.Minute))
				}
			}
			waitFor(t, "conflict delivery", func() bool { return len(f.sent()) > 0 })
			if got := f.sent(); len(got) != 1 || got[0] != "conflict_agent" {
				t.Fatalf("want one linked Agent delivery, got %v", got)
			}
			for range 3 {
				status.BaseOID = "base-two"
				mustDo(t, f.Service.publishReviewConflict(ctx, string(target.ID), status))
				f.Service.forwardInboxToTodos(ctx)
				f.sweep(t, time.Now().Add(time.Minute))
			}
			if got := f.sent(); len(got) != 1 {
				t.Fatalf("same head redelivered: %v", got)
			}
		})
	}
}

func TestReviewConflictInboxDedupAndForward(t *testing.T) {
	ctx := context.Background()
	h := newInboxHub(t)
	s, f := h.Service, h.f
	task := agentTask(t, s, f)
	const url = "https://github.com/example/repo/pull/303"
	setTodoPRURL(s, url, task)
	f.setSessions("box", proto.Session{SessionID: "sec00001", MachineID: "box", Cwd: "/code/desk", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()})
	status := stages.TodoPRStatus{URL: url, Title: "Review conflict", State: "open", Own: true, Conflicts: true, HeadOID: "head-one", BaseOID: "base-one", CheckedAt: time.Now()}
	before := len(sentToAgent(f))
	// Ingestion works with forwarding off; it must never opt the owner in.
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	item := openItem(t, h)
	for _, want := range []string{url, "head-one", "base-one"} {
		if !strings.Contains(item.Context, want) {
			t.Fatalf("missing evidence %q in %q", want, item.Context)
		}
	}
	if len(sentToAgent(f)) != before {
		t.Fatal("forwarded while disabled")
	}
	turnInboxTodoForwardOn(t, s)
	s.forwardInboxToTodos(ctx)
	if got := len(sentToAgent(f)) - before; got != 1 {
		t.Fatalf("want one Agent wake via existing forwarding, got %d", got)
	}
	// Repeated polls, a changed base tip and recovery to this same head cannot repeat.
	for range 3 {
		status.BaseOID = "base-two"
		mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	}
	s.forwardInboxToTodos(ctx)
	if len(openItems(h)) != 1 || len(sentToAgent(f))-before != 1 {
		t.Fatal("duplicate event or wake")
	}
	// Receipt survives the service's in-memory Inbox forgetting the activity.
	s.inbox.Hold()
	s.inbox.Drop(item.ID)
	s.inbox.Release()
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	if len(openItems(h)) != 0 {
		t.Fatal("forgotten activity was synthesized again")
	}
	// A new head after resolving conflicts can raise its own notification.
	status.Conflicts = false
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	status.Conflicts = true
	status.HeadOID = "head-two"
	mustDo(t, s.publishReviewConflict(ctx, task.ID, status))
	openItem(t, h)
}

func TestReviewConflictInboxScope(t *testing.T) {
	for _, tc := range []string{"not-owned", "closed-pr", "clean", "unknown-head", "unknown-base", "unbound", "closed-task"} {
		t.Run(tc, func(t *testing.T) {
			h := newInboxHub(t)
			task := agentTask(t, h.Service, h.f)
			const url = "https://github.com/example/repo/pull/304"
			setTodoPRURL(h.Service, url, task)
			st := stages.TodoPRStatus{URL: url, State: "open", Own: tc != "not-owned", Conflicts: tc != "clean", HeadOID: "head", BaseOID: "base", CheckedAt: time.Now()}
			switch tc {
			case "closed-pr":
				st.State = "closed"
			case "unknown-head":
				st.HeadOID = ""
			case "unknown-base":
				st.BaseOID = ""
			case "unbound":
				st.URL = "https://github.com/example/repo/pull/305"
			case "closed-task":
				closeTodo(t, h.Service, task.ID)
			}
			mustDo(t, h.Service.publishReviewConflict(context.Background(), task.ID, st))
			if len(openItems(h)) != 0 {
				t.Fatal("out-of-scope notification")
			}
		})
	}
}

func TestGitHubConflictObservationIncludesOwnerAndBase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/example/repo/pulls/304":
			fmt.Fprint(w, `{"state":"open","mergeable":false,"mergeable_state":"dirty","user":{"login":"owner"},"head":{"sha":"head"},"base":{"sha":"base"}}`)
		case "/user":
			fmt.Fprint(w, `{"login":"owner"}`)
		case "/repos/example/repo/pulls/304/reviews":
			fmt.Fprint(w, `[]`)
		case "/repos/example/repo/commits/head/status":
			fmt.Fprint(w, `{"total_count":0}`)
		case "/repos/example/repo/commits/head/check-runs":
			fmt.Fprint(w, `{"check_runs":[]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.Error(w, "unexpected", 404)
		}
	}))
	defer srv.Close()
	st, err := (githubForge{base: srv.URL, client: srv.Client()}).PRStatus(context.Background(), "example/repo", 304)
	mustDo(t, err)
	if !st.Own || !st.Conflicts || st.BaseOID != "base" || st.HeadOID != "head" {
		t.Fatalf("incomplete conflict observation: %+v", st)
	}
}

func TestReviewConflictStatusClaimUsesInboxWithoutSecondWake(t *testing.T) {
	st := newInboxMemStore()
	session := proto.Session{SessionID: "agent-one", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
	s, f, task := newBoundPRTask(t, st, session)
	forwardInbox(t, s, f, nil)
	turnPREventsRouteOn(t, s)
	before := len(sentToAgent(f))
	status := stages.TodoPRStatus{URL: task.PRURL, State: "open", Own: true, Conflicts: true, HeadOID: "head-one", BaseOID: "base-one", CheckedAt: time.Now()}
	s.inbox.forwarding.Lock()
	defer s.inbox.forwarding.Unlock()
	for _, step := range []struct {
		second int
		base   string
		clean  bool
		want   int
	}{
		{0, "one", false, 1}, {0, "one", false, 1}, // replay
		{1, "one", true, 1}, {2, "one", false, 1}, // isolated clean
		{3, "two", true, 1}, {4, "three", false, 2}, {5, "four", false, 2}, // recurrence then continuous conflict
	} {
		obs := status
		obs.CheckedAt = status.CheckedAt.Add(time.Duration(step.second) * time.Second)
		obs.Conflicts, obs.Mergeable, obs.BaseOID = !step.clean, step.clean, step.base
		mustDo(t, s.applyPRStatus(t.Context(), todoNow(s, task.ID), obs))
		s.forwardInboxToTodos(t.Context())
		s.inbox.Hold()
		count := len(s.inbox.look().Items())
		s.inbox.Release()
		if got := len(sentToAgent(f)) - before; got != step.want || count != step.want {
			t.Fatalf("step %v: rows=%d sends=%d", step, count, got)
		}
		if _, ok := pendingPRConflict(s, task.ID); ok {
			t.Fatal("legacy conflict wake duplicates Inbox routing")
		}
	}
}

func TestReviewConflictInboxRetriesFailedPersistence(t *testing.T) {
	h := newInboxHub(t)
	task := agentTask(t, h.Service, h.f)
	const url = "https://github.com/example/repo/pull/306"
	setTodoPRURL(h.Service, url, task)
	status := stages.TodoPRStatus{URL: url, State: "open", Own: true, Conflicts: true, HeadOID: "head", BaseOID: "base", CheckedAt: time.Now()}
	mustDo(t, h.Service.inboxReady(context.Background()))
	h.st.imu.Lock()
	h.st.down = fmt.Errorf("database unavailable")
	h.st.imu.Unlock()
	if err := h.Service.publishReviewConflict(context.Background(), task.ID, status); err == nil {
		t.Fatal("failed write was acknowledged")
	}
	if len(openItems(h)) != 0 {
		t.Fatal("failed item was not rolled back")
	}
	h.st.imu.Lock()
	h.st.down = nil
	h.st.imu.Unlock()
	mustDo(t, h.Service.publishReviewConflict(context.Background(), task.ID, status))
	openItem(t, h)
}

type conflictFactsHost struct{ facts stages.TodoPRStatus }

func (conflictFactsHost) Name() string { return "Another forge" }
func (conflictFactsHost) ReviewStatus(context.Context, string) (repository.ReviewStatus, error) {
	panic("state-only method should not run")
}
func (h conflictFactsHost) ReviewFacts(context.Context, string) (stages.TodoPRStatus, error) {
	return h.facts, nil
}
func TestReviewConflictProviderFactsSeam(t *testing.T) {
	want := stages.TodoPRStatus{State: "open", Own: true, Conflicts: true, HeadOID: "h", BaseOID: "b"}
	got, err := otherPRStatus(context.Background(), conflictFactsHost{want}, "https://gitlab.com/example/repo/-/merge_requests/7")
	if err != nil || got != want {
		t.Fatalf("provider facts lost: %+v %v", got, err)
	}
}

func TestParkedTaskSkipsResolvedReviewConflict(t *testing.T) {
	ctx := t.Context()
	s, f, task := newBoundPRTask(t, newInboxMemStore(), proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude", Cwd: "/code/app"})
	forwardInbox(t, s, f, nil)
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	s.inbox.forwarding.Lock()
	defer s.inbox.forwarding.Unlock()
	at := time.Now().UTC().Add(-time.Minute)
	st := stages.TodoPRStatus{URL: task.PRURL, State: "open", Own: true, Conflicts: true, HeadOID: "old-head", BaseOID: "base", CheckedAt: at}
	mustDo(t, s.applyPRStatus(ctx, task, st))
	id := source.ItemID("github", "review-conflict:"+task.PRURL+"@"+st.HeadOID, st.HeadOID)
	if it, ok := s.inbox.Live(id); !ok || !it.Open() || it.TodoForward != nil {
		t.Fatal("expected an unsent conflict")
	}
	st.HeadOID, st.Conflicts, st.CheckedAt = "new-head", false, at.Add(time.Second)
	mustDo(t, s.applyPRStatus(ctx, todoNow(s, task.ID), st))
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Supervision = &Supervision{Supervisor: "conv1", State: reviewParked, Reviews: []TaskReview{{At: at.Add(2 * time.Second), Verdict: reviewParked, WaitingOn: parkExternalEvent}}}
	s.todos.mu.Unlock()
	s.forwardInboxToTodos(ctx)
	if hasFallbackDelivery(s, f, "conv1", id) {
		t.Fatal("resolved conflict reached parked supervisor")
	}
}

func storedConflict(t *testing.T, f externalRoutingFixture, head string) record.InboxItem {
	t.Helper()
	var matches []record.InboxItem
	mustDo(t, f.store.InboxItems(t.Context(), time.Time{}, func(raw []byte) error {
		var it record.InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if it.Kind == "review_conflict" && it.Last == head {
			matches = append(matches, it)
		}
		return nil
	}))
	if len(matches) != 1 {
		t.Fatalf("stored conflict count = %d, want 1", len(matches))
	}
	return matches[0]
}

func TestDeploymentSkipOlderThanRecordedHead(t *testing.T) {
	for _, state := range []string{"unbound", "open", "merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			s, f, task := newBoundPRTask(t, newInboxMemStore(), proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude", Cwd: "/code/app"})
			forwardInbox(t, s, f, nil)
			const url = "https://github.com/nwverse/persona/pull/777"
			s.setTaskStage(t.Context(), task.ID, "review", url)
			now, head := time.Now().UTC(), strings.Repeat("a", 40)
			s.agentWaitSweep.Lock()
			defer s.agentWaitSweep.Unlock()
			s.inbox.forwarding.Lock()
			defer s.inbox.forwarding.Unlock()
			s.deploy.hubBuild = (&runningHub{commit: strings.Repeat("c", 40)}).build
			s.deploy.listPaths = []string{t.TempDir() + "/manifest"}
			s.todos.mu.Lock()
			td := s.todos.todos[task.ID]
			td.PRStatus = &stages.TodoPRStatus{URL: url, State: state, HeadOID: strings.Repeat("b", 40), CheckedAt: now}
			if state == "unbound" {
				td.PRStatus.State = "open"
			} else {
				td.Supervision.State = reviewParked
				td.Supervision.Reviews = []TaskReview{{At: now.Add(-time.Minute), Verdict: reviewParked, WaitingOn: parkExternalEvent, Evidence: &ParkEvidence{Deploy: &parkDeployment{Environment: "local_hub", Repository: "nwverse/persona", Commit: head}}, AgentWait: &agentWaitState{ID: "wait", Machine: "box", Session: "worker"}}}
			}
			s.todos.mu.Unlock()
			r := w.DeploymentFailure{Batch: "batch", Log: "example.log", Skip: &w.DeploymentSkip{CanonicalURL: url, Head: head, Reason: w.DeploymentMainConflict, ObservedAt: now.Add(-time.Second).Format(time.RFC3339Nano)}}
			before := len(sentToAgent(f))
			if result, err := s.publishDeploymentSkip(t.Context(), r, now); err != nil || result != "inbox_recorded" {
				t.Fatalf("publish: %s %v", result, err)
			}
			s.forwardInboxToTodos(t.Context())
			if len(sentToAgent(f)) != before {
				t.Fatal("late skip woke the worker outside the exact wait")
			}
			if state != "unbound" && todoParking(todoNow(s, task.ID)).AgentWait.Outcome != agentWaitOutcomeDeploySkipped {
				t.Fatal("exact wait missed skip")
			}
		})
	}
}
