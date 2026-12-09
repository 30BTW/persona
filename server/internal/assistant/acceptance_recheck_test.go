//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/db"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChangedDeliveryPassPersistsReviewRequest(t *testing.T) {
	store := repositorystore.New(todoTestDB(t))
	s, _, todo := changedDeliveryFixture(t, store, store)
	asked := askOf(s, todo.ID).AskedAt.Format(timeKeyLayout)
	for range 2 {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
		if rec.Code != 422 || !strings.Contains(rec.Body.String(), "todo_accept_delivery_changed") {
			t.Fatalf("refusal: %d %s", rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	var body struct {
		Todos []struct {
			ID          string `json:"id"`
			Supervision struct {
				Status  *acceptanceRecheckStatus `json:"acceptance_recheck"`
				Reviews []struct {
					DeliveryReview json.RawMessage `json:"delivery_recheck"`
				} `json:"reviews"`
			} `json:"supervision"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, task := range body.Todos {
		if task.ID == todo.ID {
			if task.Supervision.Status == nil || task.Supervision.Status.Reason != "repository" || !task.Supervision.Status.Queued {
				t.Fatalf("missing waiting projection: %+v", task.Supervision.Status)
			}
			reviews := task.Supervision.Reviews
			if len(reviews) == 0 || len(reviews[len(reviews)-1].DeliveryReview) == 0 {
				t.Fatalf("waiting state absent from task read projection: %s", rec.Body.String())
			}
			compact := httptest.NewRecorder()
			s.ServeHTTP(compact, httptest.NewRequest(http.MethodGet, "/api/v1/todos?fields=list", nil))
			body.Todos = nil
			if err := json.Unmarshal(compact.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			for _, row := range body.Todos {
				if row.ID == todo.ID {
					if got := row.Supervision.Status; got == nil || *got != *task.Supervision.Status {
						t.Fatalf("compact list lost waiting status: got %+v, want %+v", got, task.Supervision.Status)
					}
					if reviews := row.Supervision.Reviews; len(reviews) == 0 || len(reviews[len(reviews)-1].DeliveryReview) != 0 {
						t.Fatal("compact list must keep the review without its delivery recheck ledger")
					}
					return
				}
			}
			t.Fatal("task absent from compact list")
		}
	}
	t.Fatalf("task absent from read projection: %s", rec.Body.String())
}

func TestChangedDeliveryPassRequestsAssignedSupervisorOnce(t *testing.T) {
	for _, target := range []string{"conv1", "lead"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			store := repositorystore.New(todoTestDB(t))
			s, f, todo, _, _ := conclusionServiceOn(t, store, false)
			s.deploy.forge = &fakeForge{merged: true}
			const pr = "https://github.com/example/app/pull/42"
			if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, todo.ID, []repository.LinkInput{{URL: pr, Role: repository.LinkRoleDelivery}}, "explicit"); err != nil {
				t.Fatal(err)
			}
			s.setTaskStage(ctx, todo.ID, "deploy", pr)
			waitsForReview(t, s, f, todo.ID, "Ready for owner verification")
			f.judge = `{"changed":"Updated layout","link":"","how":"Inspect task"}`
			reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "user_check": true, "checks": completeReviewChecks(todoNow(s, todo.ID))})
			saved, err := store.TodoRepositories(ctx, todo.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.SetTodoRepositoryLinks(ctx, todo.ID, saved.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &saved.Revision, Links: []repository.LinkInput{{URL: pr, Title: "Updated delivery", Role: repository.LinkRoleDelivery}}}); err != nil {
				t.Fatal(err)
			}

			f.mu.Lock()
			f.known["lead"] = true
			f.mu.Unlock()
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, proto.Session{SessionID: "lead", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.Supervisor = target; return true }); err != nil {
				t.Fatal(err)
			}
			asked := askOf(s, todo.ID).AskedAt.Format(timeKeyLayout)
			for range 3 {
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
				if rec.Code != 422 {
					t.Fatalf("Pass=%d %s", rec.Code, rec.Body.String())
				}
			}
			if target == "conv1" {
				var group sync.WaitGroup
				statuses := make(chan int, 10)
				for range 10 {
					group.Go(func() {
						r := httptest.NewRecorder()
						s.ServeHTTP(r, httptest.NewRequest("POST", "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
						statuses <- r.Code
					})
				}
				group.Wait()
				close(statuses)
				for code := range statuses {
					if code != 422 {
						t.Fatalf("concurrent Pass=%d", code)
					}
				}
			}
			s.sendDigest(ctx)
			requests := func(sid string) []string {
				var found []string
				for _, text := range sendsToConversation(f, sid) {
					if strings.Contains(text, "delivery_review_key") && strings.Contains(text, todo.ID) {
						found = append(found, text)
					}
				}
				return found
			}
			waitFor(t, "review request delivered", func() bool { return len(requests(target)) > 0 })
			s.sendDigest(ctx)
			if got := len(requests(target)); got != 1 {
				t.Fatalf("same change sent %d review requests", got)
			}
			other := "lead"
			if target == "lead" {
				other = "conv1"
			}
			if got := len(requests(other)); got != 0 {
				t.Fatalf("request went to wrong supervisor: %s", other)
			}
		})
	}
}

func readDeliveryRecheck(t *testing.T, s *Service, id string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil))
	var body struct {
		Todos []struct {
			ID          string `json:"id"`
			Supervision struct {
				Reviews []map[string]any `json:"reviews"`
			} `json:"supervision"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, task := range body.Todos {
		if task.ID == id {
			for i := len(task.Supervision.Reviews) - 1; i >= 0; i-- {
				r := task.Supervision.Reviews[i]
				if r["verdict"] == "accepted" {
					v, _ := r["delivery_recheck"].(map[string]any)
					return v
				}
			}
		}
	}
	return nil
}

func TestChangedDeliveryRequiresFreshReviewAndOwnerPass(t *testing.T) {
	ctx := t.Context()
	store := repositorystore.New(todoTestDB(t))
	s, f, todo, _, _ := conclusionServiceOn(t, store, false)
	s.deploy.forge = &fakeForge{merged: true}
	const pr = "https://github.com/example/app/pull/42"
	if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, todo.ID, []repository.LinkInput{{URL: pr, Role: repository.LinkRoleDelivery}}, "explicit"); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, todo.ID, "deploy", pr)
	waitsForReview(t, s, f, todo.ID, "Ready for owner verification")
	f.judge = `{"changed":"Updated layout","link":"","how":"Inspect task"}`
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "user_check": true, "checks": completeReviewChecks(todoNow(s, todo.ID))})
	saved, err := store.TodoRepositories(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SetTodoRepositoryLinks(ctx, todo.ID, saved.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &saved.Revision, Links: []repository.LinkInput{{URL: pr, Title: "Updated delivery", Role: repository.LinkRoleDelivery}}}); err != nil {
		t.Fatal(err)
	}

	asked := askOf(s, todo.ID).AskedAt.Format(timeKeyLayout)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
	waiting := readDeliveryRecheck(t, s, todo.ID)
	if waiting == nil {
		t.Fatal("review wait missing")
	}
	key := waiting["key"].(string)
	args := map[string]any{"todo_id": todo.ID, "verdict": "accepted", "checks": completeReviewChecks(todoNow(s, todo.ID))}
	if _, err := runJSON(t, s, "conv1", "task_review", args); err == nil || !strings.Contains(err.Error(), "delivery_review_key") {
		t.Fatalf("unconfirmed review accepted or wrong refusal: %v", err)
	}
	args["delivery_review_key"] = key
	saved, err = store.TodoRepositories(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SetTodoRepositoryLinks(ctx, todo.ID, saved.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &saved.Revision, Links: []repository.LinkInput{{URL: pr, Title: "Changed again", Role: repository.LinkRoleDelivery}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := runJSON(t, s, "conv1", "task_review", args); err == nil {
		t.Fatal("old review cleared a newer delivery")
	}
	latest := readDeliveryRecheck(t, s, todo.ID)
	if latest == nil || latest["key"] == key {
		t.Fatal("new delivery did not retain a fresh waiting request")
	}
	args["delivery_review_key"] = latest["key"]
	if _, err := runJSON(t, s, "conv1", "task_review", args); err != nil {
		t.Fatalf("latest re-review: %v", err)
	}
	if readDeliveryRecheck(t, s, todo.ID) != nil {
		t.Fatal("fresh acceptance did not clear waiting state")
	}
	if todoNow(s, todo.ID).DoneAt != nil {
		t.Fatal("supervisor consumed the owner's Pass")
	}
	asked = askOf(s, todo.ID).AskedAt.Format(timeKeyLayout)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
	if rec.Code != 200 || todoNow(s, todo.ID).DoneAt == nil {
		t.Fatalf("owner Pass was not restored: %d %s", rec.Code, rec.Body.String())
	}
}

// changedDeliveryFixture uses the same persistent store for repository metadata and the review ledger.
func changedDeliveryFixture(t *testing.T, st Store, store *repositorystore.Store) (*Service, *fakeHub, Todo) {
	t.Helper()
	ctx := t.Context()
	s, f, todo, _, _ := conclusionServiceOn(t, st, false)
	s.deploy.forge = &fakeForge{merged: true}
	const pr = "https://github.com/example/app/pull/42"
	if _, _, err := store.ImportTodoRepositoryLinkDetails(ctx, todo.ID, []repository.LinkInput{{URL: pr, Role: repository.LinkRoleDelivery}}, "explicit"); err != nil {
		t.Fatal(err)
	}
	s.setTaskStage(ctx, todo.ID, "deploy", pr)
	waitsForReview(t, s, f, todo.ID, "Ready for owner verification")
	f.judge = `{"changed":"Updated layout","link":"","how":"Inspect task"}`
	reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "user_check": true, "checks": completeReviewChecks(todoNow(s, todo.ID))})
	saved, err := store.TodoRepositories(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.SetTodoRepositoryLinks(ctx, todo.ID, saved.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &saved.Revision, Links: []repository.LinkInput{{URL: pr, Title: "Updated delivery", Role: repository.LinkRoleDelivery}}}); err != nil {
		t.Fatal(err)
	}
	return s, f, todo
}

func rejectChangedPass(t *testing.T, s *Service, id string) {
	t.Helper()
	asked := askOf(s, id).AskedAt.Format(timeKeyLayout)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
	if rec.Code != 422 {
		t.Fatalf("Pass=%d %s", rec.Code, rec.Body.String())
	}
}

func TestChangedDeliveryRetryAndRestartDoNotDuplicate(t *testing.T) {
	ctx := t.Context()
	store := repositorystore.New(todoTestDB(t))
	s, f, todo := changedDeliveryFixture(t, store, store)
	putSupervisionMode(t, s, "off")
	rejectChangedPass(t, s, todo.ID)
	p := pendingDeliveryRecheck(todoNow(s, todo.ID).Supervision)
	if p == nil || p.QueuedAt != nil {
		t.Fatal("refused queue must retain an unsent wait")
	}
	stopSupervisionTimers(s)
	next, nf := restartedService(t, store)
	if err := next.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	if pendingDeliveryRecheck(todoNow(next, todo.ID).Supervision) == nil {
		t.Fatal("restart lost waiting record")
	}
	putSupervisionMode(t, next, "all")
	next.sweepAcceptanceRechecks(ctx)
	next.sendDigest(ctx)
	count := func(f *fakeHub) int {
		n := 0
		for _, msg := range sendsToConversation(f, "conv1") {
			if strings.Contains(msg, "delivery_review_key") && strings.Contains(msg, todo.ID) {
				n++
			}
		}
		return n
	}
	waitFor(t, "restarted review request", func() bool { return count(nf) == 1 })
	// Simulate a crash after the durable send but before its ledger receipt was stored.
	_, _, err := next.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		r := ownerDeliveryReview(v)
		copy := *r.DeliveryRecheck
		copy.QueuedAt = nil
		r.DeliveryRecheck = &copy
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	stopSupervisionTimers(next)
	last, lf := restartedService(t, store)
	if err := last.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	last.sweepAcceptanceRechecks(ctx)
	last.sendDigest(ctx)
	if count(f)+count(nf)+count(lf) != 1 {
		t.Fatal("same delivery was sent twice after restart")
	}
	if pendingDeliveryRecheck(todoNow(last, todo.ID).Supervision).QueuedAt == nil {
		t.Fatal("retry did not recover durable queue receipt")
	}
}

type recheckRaceStore struct {
	*repositorystore.Store
	armed atomic.Bool
}

func (d *recheckRaceStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if r.StateGuard.Delivery != nil && d.armed.CompareAndSwap(true, false) {
		saved, err := d.TodoRepositories(ctx, r.TodoID)
		if err != nil {
			return err
		}
		_, err = d.SetTodoRepositoryLinks(ctx, r.TodoID, saved.Repositories[0].RepoID, repository.LinksInput{ExpectedRevision: &saved.Revision, Links: []repository.LinkInput{{URL: "https://github.com/example/app/pull/42", Title: "Changed during commit", Role: repository.LinkRoleDelivery}}})
		if err != nil {
			return err
		}
	}
	return d.Store.PutTodoSupervision(ctx, r)
}
func TestChangedDeliveryReviewCommitRejectsConcurrentChange(t *testing.T) {
	store := repositorystore.New(todoTestDB(t))
	race := &recheckRaceStore{Store: store}
	s, _, todo := changedDeliveryFixture(t, race, store)
	rejectChangedPass(t, s, todo.ID)
	key := pendingDeliveryRecheck(todoNow(s, todo.ID).Supervision).Key
	race.armed.Store(true)
	_, err := runJSON(t, s, "conv1", "task_review", map[string]any{"todo_id": todo.ID, "verdict": "accepted", "delivery_review_key": key, "checks": completeReviewChecks(todoNow(s, todo.ID))})
	if err == nil {
		t.Fatal("concurrent delivery change cleared review wait")
	}
	p := pendingDeliveryRecheck(todoNow(s, todo.ID).Supervision)
	if p == nil || p.Key == key || todoNow(s, todo.ID).DoneAt != nil {
		t.Fatal("latest delivery must retain a new wait and owner Pass")
	}
}

type recheckFaultStore struct {
	*repositorystore.Store
	fail atomic.Bool
}

func (d *recheckFaultStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if d.fail.Load() && strings.Contains(string(r.Reviews), `"delivery_recheck"`) {
		return errors.New("review ledger unavailable")
	}
	return d.Store.PutTodoSupervision(ctx, r)
}
func TestChangedDeliveryRequestWriteFailureRemainsRetryable(t *testing.T) {
	store := repositorystore.New(todoTestDB(t))
	fault := &recheckFaultStore{Store: store}
	s, _, todo := changedDeliveryFixture(t, fault, store)
	fault.fail.Store(true)
	rec := httptest.NewRecorder()
	asked := askOf(s, todo.ID).AskedAt.Format(timeKeyLayout)
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/todos/"+todo.ID+"/accept", strings.NewReader(`{"asked_at":"`+asked+`"}`)))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "todo_accept_store_unavailable") {
		t.Fatalf("lost request must be retryable: %d %s", rec.Code, rec.Body.String())
	}
	if todoNow(s, todo.ID).DoneAt != nil || pendingDeliveryRecheck(todoNow(s, todo.ID).Supervision) != nil {
		t.Fatal("failed save must not pretend a request was recorded")
	}
	fault.fail.Store(false)
	rejectChangedPass(t, s, todo.ID)
	if pendingDeliveryRecheck(todoNow(s, todo.ID).Supervision) == nil {
		t.Fatal("retry did not persist recheck")
	}
}
