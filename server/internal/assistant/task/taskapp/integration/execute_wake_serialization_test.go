package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type execWakeStore struct {
	*larkGrantStore
}

func newExecWakeStore() *execWakeStore {
	return &execWakeStore{larkGrantStore: newLarkGrantStore()}
}

func (s *execWakeStore) ReviewTodo(_ context.Context, id, reason string, accepted bool, at time.Time, sup *db.TodoSupervisionRow, feed *db.FeedRow, _ db.TodoReviewGuard, beforeCommit func() error) (*db.TodoRow, bool, error) {
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return nil, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.todos[id]
	if !ok {
		return nil, false, db.ErrTodoNotFound
	}
	if row.DoneAt != nil {
		cp := row
		return &cp, false, nil
	}
	row.DoneAt = &at
	row.DoneBy = db.DoneByCancelled
	if accepted {
		row.DoneBy = db.DoneByReview
	}
	row.DoneReason = reason
	row.UpdatedAt = at
	s.todos[id] = row
	if sup != nil {
		s.sups[id] = *sup
	}
	if feed != nil {
		s.feed = append(s.feed, *feed)
	}
	cp := row
	return &cp, true, nil
}

func setupExecWakeService(t *testing.T) (*permTestHub, *assistant.Service, *execWakeStore) {
	t.Helper()
	hub := newPermTestHub()
	store := newExecWakeStore()
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"main":         "conv1",
		"machine_id":   "server",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  safeTestLogf(t),
	})
	t.Cleanup(svc.Close)
	return hub, svc, store
}

func sendsForSession(hub *permTestHub, sessionID string) int {
	hub.resumeFakeHub.mu.Lock()
	defer hub.resumeFakeHub.mu.Unlock()
	n := 0
	for _, m := range hub.sends {
		if sid, _ := m["session_id"].(string); sid == sessionID {
			n++
		}
	}
	return n
}

func startWritablePRWorker(t *testing.T, svc *assistant.Service, hub *permTestHub, sid, cwd, title string) string {
	t.Helper()
	now := time.Now().UTC()
	hub.resumeFakeHub.mu.Lock()
	existing := append([]proto.Session(nil), hub.sessions["box"]...)
	hub.resumeFakeHub.mu.Unlock()
	existing = append(existing, proto.Session{
		SessionID:      sid,
		MachineID:      "box",
		Agent:          "claude",
		Launcher:       "claude",
		Cwd:            cwd,
		PermissionMode: proto.ModeDefault,
		Status:         proto.StatusIdle,
		State:          proto.StateIdle,
		UpdatedAt:      now,
	})
	hub.setSessions("box", existing...)

	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine":    "box",
		"session_id": sid,
		"text":       "Implement " + title + " and open PR",
		"task": map[string]any{
			"title":     title,
			"done_when": []string{"PR created and CI green"},
		},
	}); err != nil {
		t.Fatalf("agent_send %s: %v", sid, err)
	}

	rawTodos := permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK)
	var list struct {
		Todos []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rawTodos, &list); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	for _, td := range list.Todos {
		if td.Title == title {
			return td.ID
		}
	}
	t.Fatalf("todo %q not found in %s", title, rawTodos)
	return ""
}

func raisePRDecisionCard(t *testing.T, svc *assistant.Service, todoID, prURL string, grantsExecute bool) string {
	t.Helper()
	mergeOpt := map[string]any{
		"label":    "Merge and release",
		"leads_to": "Merge PR into master and release to staging",
	}
	if grantsExecute {
		mergeOpt["grants_execute"] = true
	}
	args := map[string]any{
		"todo_id":         todoID,
		"verdict":         "needs_user",
		"why_owner":       "priority",
		"prior_decision":  "none",
		"new_context":     "PR is ready with green CI: " + prURL,
		"headline":        "Ready to merge and release",
		"recommend":       "Merge and release",
		"cost_of_waiting": "Release waits on owner confirmation",
		"link":            prURL,
		"options": []map[string]any{
			mergeOpt,
			{"label": "Hold PR", "leads_to": "Keep PR open without merging"},
		},
	}
	if _, err := runToolOn(t, svc, "server", "conv1", "task_review", args); err != nil {
		t.Fatalf("task_review needs_user %s: %v", todoID, err)
	}
	rawTodo := permHTTP(t, svc, http.MethodGet, "/api/v1/todos/"+todoID, nil, "", http.StatusOK)
	var resp struct {
		Todo struct {
			Ask *struct {
				AskedAt string `json:"asked_at"`
			} `json:"ask"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rawTodo, &resp); err != nil || resp.Todo.Ask == nil || resp.Todo.Ask.AskedAt == "" {
		t.Fatalf("missing ask on %s: %v (%s)", todoID, err, rawTodo)
	}
	return resp.Todo.Ask.AskedAt
}

// TestIssue49282ConcurrentSiblingPRGrantCardsRouteToMainCoordinator reproduces #49282:
// two parallel PR-only worker tasks targeting the same repository (in separate worktrees)
// both have pending needs_user cards with grants_execute: true. Answering both cards
// concurrently must route exclusively to the supervising coordinator (conv1) without waking
// either worker, allowing the coordinator to serialize merge/release and accept both tasks.
func TestIssue49282ConcurrentSiblingPRGrantCardsRouteToMainCoordinator(t *testing.T) {
	hub, svc, store := setupExecWakeService(t)

	todoA := startWritablePRWorker(t, svc, hub, "workerA", "/wt/example-pr-101", "PR A")
	todoB := startWritablePRWorker(t, svc, hub, "workerB", "/wt/example-pr-102", "PR B")

	beforeA := sendsForSession(hub, "workerA")
	beforeB := sendsForSession(hub, "workerB")

	askedA := raisePRDecisionCard(t, svc, todoA, "https://github.com/nwverse/example/pull/101", true)
	askedB := raisePRDecisionCard(t, svc, todoB, "https://github.com/nwverse/example/pull/102", true)

	// Answer both sibling cards concurrently from separate goroutines.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoA+"/accept", map[string]string{
			"asked_at": askedA, "option": "Merge and release",
		}, "", http.StatusOK)
	}()
	go func() {
		defer wg.Done()
		permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoB+"/accept", map[string]string{
			"asked_at": askedB, "option": "Merge and release",
		}, "", http.StatusOK)
	}()
	wg.Wait()

	// Neither worker may be woken concurrently.
	if gotA := sendsForSession(hub, "workerA") - beforeA; gotA != 0 {
		t.Fatalf("workerA received %d concurrent execution wakes, want 0", gotA)
	}
	if gotB := sendsForSession(hub, "workerB") - beforeB; gotB != 0 {
		t.Fatalf("workerB received %d concurrent execution wakes, want 0", gotB)
	}

	// Both decisions are persisted with GrantsExecute and Delivery="none" (coordinator-handled).
	for _, id := range []string{todoA, todoB} {
		rows, err := store.ListTodoDecisions(t.Context(), id, false)
		if err != nil || len(rows) != 1 || !rows[0].GrantsExecute {
			t.Fatalf("todo %s decisions = %+v (err=%v), want 1 grants_execute decision", id, rows, err)
		}
	}
	var asks map[string]struct {
		Receipt struct {
			Delivery      string `json:"delivery"`
			GrantsExecute bool   `json:"grants_execute"`
		} `json:"answer_receipt"`
	}
	if ok, err := store.Setting(t.Context(), "assistant.acceptance", &asks); !ok || err != nil {
		t.Fatalf("read acceptance: ok=%v err=%v", ok, err)
	}
	for _, id := range []string{todoA, todoB} {
		if asks[id].Receipt.Delivery != "none" || !asks[id].Receipt.GrantsExecute {
			t.Fatalf("todo %s receipt = %+v, want delivery=none grants_execute=true", id, asks[id].Receipt)
		}
	}

	// Supervisor relay contains coordinated execution handoffs for both tasks.
	var relay json.RawMessage
	if ok, err := store.Setting(t.Context(), "assistant.relay", &relay); !ok || err != nil ||
		!strings.Contains(string(relay), "execute_coord|") ||
		!strings.Contains(string(relay), todoA) || !strings.Contains(string(relay), todoB) {
		t.Fatalf("expected coordinated handoff in assistant.relay, got: %s (ok=%v err=%v)", relay, ok, err)
	}

	// Main coordinator can accept both tasks without being blocked by an unjudged new worker round.
	for _, id := range []string{todoA, todoB} {
		if _, err := runToolOn(t, svc, "server", "conv1", "task_review", map[string]any{
			"todo_id": id,
			"verdict": "accepted",
			"note":    "Merged and released serially by coordinator.",
			"checks":  []map[string]any{{"criterion": "PR created and CI green", "met": true, "evidence": "PR merged and verified."}},
		}); err != nil {
			t.Fatalf("task_review accepted %s failed: %v", id, err)
		}
	}
}

// TestIssue49282SequentialSameRepoWorkersSerializeAndPromoteOnRelease verifies that when
// Worker A is already executing on a shared repo after a solo grants_execute card, a second
// grants_execute card on the same repo queues without waking Worker B until Task A releases,
// at which point Worker B is automatically promoted and woken.
func TestIssue49282SequentialSameRepoWorkersSerializeAndPromoteOnRelease(t *testing.T) {
	hub, svc, _ := setupExecWakeService(t)

	todoA := startWritablePRWorker(t, svc, hub, "workerSeqA", "/wt/seq-pr-201", "Seq PR A")
	todoB := startWritablePRWorker(t, svc, hub, "workerSeqB", "/wt/seq-pr-202", "Seq PR B")

	beforeA := sendsForSession(hub, "workerSeqA")
	beforeB := sendsForSession(hub, "workerSeqB")

	// Only Task A has a pending decision card when answered -> solo Worker A wakes immediately.
	askedA := raisePRDecisionCard(t, svc, todoA, "https://github.com/nwverse/example/pull/201", true)
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoA+"/accept", map[string]string{
		"asked_at": askedA, "option": "Merge and release",
	}, "", http.StatusOK)
	if gotA := sendsForSession(hub, "workerSeqA") - beforeA; gotA != 1 {
		t.Fatalf("workerSeqA wakes = %d, want 1", gotA)
	}

	// Task B enters needs_user on the same repository while Worker A is still active.
	askedB := raisePRDecisionCard(t, svc, todoB, "https://github.com/nwverse/example/pull/202", true)
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoB+"/accept", map[string]string{
		"asked_at": askedB, "option": "Merge and release",
	}, "", http.StatusAccepted)
	if gotB := sendsForSession(hub, "workerSeqB") - beforeB; gotB != 0 {
		t.Fatalf("workerSeqB woke concurrently while workerSeqA held target: sends=%d", gotB)
	}

	// Reviewing/closing Task A releases the shared target and promotes queued Task B.
	if _, err := runToolOn(t, svc, "server", "conv1", "task_review", map[string]any{
		"todo_id": todoA,
		"verdict": "accepted",
		"note":    "PR A merged.",
		"checks":  []map[string]any{{"criterion": "PR created and CI green", "met": true, "evidence": "PR A merged and verified."}},
	}); err != nil {
		t.Fatalf("task_review accepted todoA: %v", err)
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for sendsForSession(hub, "workerSeqB")-beforeB != 1 {
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("queued workerSeqB was not promoted after todoA released; sends=%d", sendsForSession(hub, "workerSeqB")-beforeB)
		}
	}
}

// TestIssue49282DisjointReposAndNonGrantDecisionsStayParallel confirms that independent
// repositories and ordinary non-grants_execute decisions remain fully parallel and unblocked.
func TestIssue49282DisjointReposAndNonGrantDecisionsStayParallel(t *testing.T) {
	t.Run("disjoint repositories with grants_execute stay parallel", func(t *testing.T) {
		hub, svc, _ := setupExecWakeService(t)

		todoAlpha := startWritablePRWorker(t, svc, hub, "workerAlpha", "/wt/alpha-1", "Alpha PR")
		todoBeta := startWritablePRWorker(t, svc, hub, "workerBeta", "/wt/beta-2", "Beta PR")

		beforeAlpha := sendsForSession(hub, "workerAlpha")
		beforeBeta := sendsForSession(hub, "workerBeta")

		askedAlpha := raisePRDecisionCard(t, svc, todoAlpha, "https://github.com/nwverse/alpha/pull/1", true)
		askedBeta := raisePRDecisionCard(t, svc, todoBeta, "https://github.com/nwverse/beta/pull/2", true)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoAlpha+"/accept", map[string]string{
				"asked_at": askedAlpha, "option": "Merge and release",
			}, "", http.StatusOK)
		}()
		go func() {
			defer wg.Done()
			permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoBeta+"/accept", map[string]string{
				"asked_at": askedBeta, "option": "Merge and release",
			}, "", http.StatusOK)
		}()
		wg.Wait()

		if got := sendsForSession(hub, "workerAlpha") - beforeAlpha; got != 1 {
			t.Fatalf("workerAlpha wakes = %d, want 1", got)
		}
		if got := sendsForSession(hub, "workerBeta") - beforeBeta; got != 1 {
			t.Fatalf("workerBeta wakes = %d, want 1", got)
		}
	})

	t.Run("same repository non-grants_execute decisions stay parallel", func(t *testing.T) {
		hub, svc, _ := setupExecWakeService(t)

		todo1 := startWritablePRWorker(t, svc, hub, "workerPlain1", "/wt/plain-1", "Plain PR 1")
		todo2 := startWritablePRWorker(t, svc, hub, "workerPlain2", "/wt/plain-2", "Plain PR 2")

		before1 := sendsForSession(hub, "workerPlain1")
		before2 := sendsForSession(hub, "workerPlain2")

		asked1 := raisePRDecisionCard(t, svc, todo1, "https://github.com/nwverse/example/pull/301", false)
		asked2 := raisePRDecisionCard(t, svc, todo2, "https://github.com/nwverse/example/pull/302", false)

		permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todo1+"/accept", map[string]string{
			"asked_at": asked1, "option": "Merge and release",
		}, "", http.StatusOK)
		permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todo2+"/accept", map[string]string{
			"asked_at": asked2, "option": "Merge and release",
		}, "", http.StatusOK)

		if got := sendsForSession(hub, "workerPlain1") - before1; got != 1 {
			t.Fatalf("workerPlain1 wakes = %d, want 1", got)
		}
		if got := sendsForSession(hub, "workerPlain2") - before2; got != 1 {
			t.Fatalf("workerPlain2 wakes = %d, want 1", got)
		}
	})
}

// TestIssue49282MainChatConfirmationDoesNotWakeGrantWorker verifies that when the owner
// replies in the supervising main conversation matching a pending grants_execute card,
// the supervisor chat path neither silently wakes the worker nor allows a subsequent card
// press to wake the worker concurrently with the main coordinator.
func TestIssue49282MainChatConfirmationDoesNotWakeGrantWorker(t *testing.T) {
	hub, svc, _ := setupExecWakeService(t)

	todoID := startWritablePRWorker(t, svc, hub, "workerMainChat", "/wt/mainchat-pr-401", "Main Chat PR")
	before := sendsForSession(hub, "workerMainChat")
	askedAt := raisePRDecisionCard(t, svc, todoID, "https://github.com/nwverse/example/pull/401", true)

	// Simulate owner typing the exact grants_execute option label in main chat (conv1)
	// and the hub confirming delivery to conv1.
	svc.UserSpokeMessage(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "conv1"}, "Merge and release", "msg-grant-1", true)
	svc.ConversationSent(t.Context(), assistant.ConversationSent{
		MachineID:   "server",
		SessionID:   "conv1",
		ClientMsgID: "msg-grant-1",
		Outcome:     w.ConversationDelivered,
	})

	if got := sendsForSession(hub, "workerMainChat") - before; got != 0 {
		t.Fatalf("main-chat confirmation woke workerMainChat %d times, want 0", got)
	}

	// Even if the owner clicks the pending card right after confirming in main chat,
	// the coordinator already holds the target -> card routes to conv1 and never wakes worker.
	permHTTP(t, svc, http.MethodPost, "/api/v1/todos/"+todoID+"/accept", map[string]string{
		"asked_at": askedAt, "option": "Merge and release",
	}, "", http.StatusOK)
	if got := sendsForSession(hub, "workerMainChat") - before; got != 0 {
		t.Fatalf("card click after main-chat confirmation woke workerMainChat %d times, want 0", got)
	}
}
