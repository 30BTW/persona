package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPageDisclosesOmittedListsAndAllowsBrowsingBeyondCap(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-page-cap", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	// 65 valid lists plus 1 invalid ID that must not be counted as a valid list.
	allLists := make([]taskList, 0, 66)
	for i := 0; i < 65; i++ {
		allLists = append(allLists, taskList{
			ID:    fmt.Sprintf("list-%03d", i),
			Title: fmt.Sprintf("List %03d", i),
		})
	}
	allLists = append(allLists, taskList{ID: "..", Title: "Bad Traversal List"})

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": allLists})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/lists/") && strings.HasSuffix(r.URL.Path, "/tasks") {
			listID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/lists/"), "/tasks")
			title := "Task in " + listID
			if listID == "list-055" {
				title = "Omitted List 55 Task"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{
					ID:     "task-" + listID,
					Title:  title,
					Status: "needsAction",
				}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()

	// 1. English "all" view must disclose 50/65 partial scan and mark counts with "+".
	vEN, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: ext.EncodeState(pageState{View: "all"}),
	}})
	if err != nil {
		t.Fatalf("render en all: %v", err)
	}
	if err := wire.CheckView(vEN); err != nil {
		t.Fatalf("en all failed wire.CheckView: %v", err)
	}
	rawENBytes, _ := json.Marshal(vEN)
	rawEN := string(rawENBytes)
	for _, want := range []string{"All (50+)", "50 of 65", "15 omitted", "Browse all lists (65)"} {
		if !strings.Contains(rawEN, want) {
			t.Fatalf("en all view missing partial disclosure %q:\n%s", want, rawEN)
		}
	}

	// 2. Chinese "all" view must disclose 50/65 partial scan in Chinese and mark counts with "+".
	vZH, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "zh-CN", TZ: "UTC", State: ext.EncodeState(pageState{View: "all"}),
	}})
	if err != nil {
		t.Fatalf("render zh all: %v", err)
	}
	if err := wire.CheckView(vZH); err != nil {
		t.Fatalf("zh all failed wire.CheckView: %v", err)
	}
	rawZHBytes, _ := json.Marshal(vZH)
	rawZH := string(rawZHBytes)
	for _, want := range []string{"全部 (50+)", "50 / 共 65", "已省略 15", "查看全部清单（65）"} {
		if !strings.Contains(rawZH, want) {
			t.Fatalf("zh all view missing partial disclosure %q:\n%s", want, rawZH)
		}
	}

	// 3. Lists view paginates beyond 50 and loads tasks from omitted list-055 when selected.
	vPage0, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: ext.EncodeState(pageState{View: "lists"}),
	}})
	if err != nil {
		t.Fatalf("render lists page 0: %v", err)
	}
	if err := wire.CheckView(vPage0); err != nil {
		t.Fatalf("lists page 0 failed wire.CheckView: %v", err)
	}
	rawPage0Bytes, _ := json.Marshal(vPage0)
	if !strings.Contains(string(rawPage0Bytes), "Lists (1–50 of 65)") || !strings.Contains(string(rawPage0Bytes), "list-page") {
		t.Fatalf("lists page 0 missing pagination controls:\n%s", rawPage0Bytes)
	}

	resPage1, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: vPage0.State,
		Action: "list-page", Values: map[string]string{"page": "1"},
	}})
	if err != nil {
		t.Fatalf("action list-page 1: %v", err)
	}
	if err := wire.CheckView(resPage1.View); err != nil {
		t.Fatalf("lists page 1 failed wire.CheckView: %v", err)
	}
	rawPage1Bytes, _ := json.Marshal(resPage1.View)
	rawPage1 := string(rawPage1Bytes)
	if !strings.Contains(rawPage1, "Lists (51–65 of 65)") || !strings.Contains(rawPage1, "list-055") {
		t.Fatalf("lists page 1 missing omitted list-055:\n%s", rawPage1)
	}

	resSelect55, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: resPage1.View.State,
		Action: "select-list", Values: map[string]string{"id": "list-055"},
	}})
	if err != nil {
		t.Fatalf("action select-list list-055: %v", err)
	}
	if err := wire.CheckView(resSelect55.View); err != nil {
		t.Fatalf("select-list list-055 failed wire.CheckView: %v", err)
	}
	rawSelect55Bytes, _ := json.Marshal(resSelect55.View)
	if !strings.Contains(string(rawSelect55Bytes), "Omitted List 55 Task") {
		t.Fatalf("selecting omitted list-055 did not render its tasks:\n%s", rawSelect55Bytes)
	}

	// 4. Upstream list pagination cap (6 pages with nextPageToken remaining, <=50 lists) must also be disclosed.
	var pageNum atomic.Int32
	pagedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			n := pageNum.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         []taskList{{ID: fmt.Sprintf("p%d", n), Title: fmt.Sprintf("Paged %d", n)}},
				"nextPageToken": fmt.Sprintf("tok-%d", n+1),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
	}))
	defer pagedSrv.Close()

	aPaged, _ := newTestApp(t, oauthSrv.URL, pagedSrv.URL)
	vPaged, err := aPaged.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: ext.EncodeState(pageState{View: "all"}),
	}})
	if err != nil {
		t.Fatalf("render paged lists: %v", err)
	}
	if err := wire.CheckView(vPaged); err != nil {
		t.Fatalf("paged lists view failed wire.CheckView: %v", err)
	}
	rawPagedBytes, _ := json.Marshal(vPaged)
	if !strings.Contains(string(rawPagedBytes), "All (0+)") || !strings.Contains(string(rawPagedBytes), "upstream list pagination stopped") {
		t.Fatalf("upstream list pagination truncation not disclosed:\n%s", rawPagedBytes)
	}
}

func TestToolListWildcardDisclosesOmittedListsAndUpstreamTruncation(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-tool-cap", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	allLists := make([]taskList, 0, 66)
	for i := 0; i < 65; i++ {
		allLists = append(allLists, taskList{
			ID:    fmt.Sprintf("list-%03d", i),
			Title: fmt.Sprintf("List %03d", i),
		})
	}
	allLists = append(allLists, taskList{ID: "..", Title: "Bad Traversal List"})

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": allLists})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/lists/") && strings.HasSuffix(r.URL.Path, "/tasks") {
			listID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/lists/"), "/tasks")
			title := "Task in " + listID
			if listID == "list-055" {
				title = "Omitted List 55 Task"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{ID: "t-" + listID, Title: title, Status: "needsAction"}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()
	req := &ext.UIRequest{UIParams: wire.UIParams{TZ: "UTC"}}

	// 1. tasklist_id:"*" with 65 valid lists must disclose truncation, scanned/total counts, and omission count.
	out, err := a.callTool(ctx, req, "gtasks_list", json.RawMessage(`{"mode":"tasks","tasklist_id":"*","limit":100}`))
	if err != nil {
		t.Fatalf("gtasks_list wildcard: %v", err)
	}
	for _, want := range []string{"truncated", "50 of 65", "15 omitted", "tasklist_id"} {
		if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
			t.Fatalf("gtasks_list wildcard output missing %q:\n%s", want, out)
		}
	}

	// 2. Omitted list remains directly accessible by tasklist_id.
	out55, err := a.callTool(ctx, req, "gtasks_list", json.RawMessage(`{"mode":"tasks","tasklist_id":"list-055"}`))
	if err != nil {
		t.Fatalf("gtasks_list omitted list-055: %v", err)
	}
	if !strings.Contains(out55, "Omitted List 55 Task") {
		t.Fatalf("direct query of omitted list-055 missing task:\n%s", out55)
	}
	if strings.Contains(strings.ToLower(out55), "truncated") {
		t.Fatalf("non-truncated direct list query should not claim truncation:\n%s", out55)
	}

	// 3. Upstream list pagination cap (6 pages with nextPageToken) must be disclosed in both mode=lists and tasklist_id=*.
	var pageNum atomic.Int32
	pagedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			n := pageNum.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         []taskList{{ID: fmt.Sprintf("p%d", n), Title: fmt.Sprintf("Paged %d", n)}},
				"nextPageToken": fmt.Sprintf("tok-%d", n+1),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
	}))
	defer pagedSrv.Close()

	aPaged, _ := newTestApp(t, oauthSrv.URL, pagedSrv.URL)
	outLists, err := aPaged.callTool(ctx, req, "gtasks_list", json.RawMessage(`{"mode":"lists"}`))
	if err != nil {
		t.Fatalf("gtasks_list lists paged: %v", err)
	}
	if !strings.Contains(strings.ToLower(outLists), "truncated") {
		t.Fatalf("mode=lists did not disclose upstream list pagination truncation:\n%s", outLists)
	}
	outWildcard, err := aPaged.callTool(ctx, req, "gtasks_list", json.RawMessage(`{"mode":"tasks","tasklist_id":"*"}`))
	if err != nil {
		t.Fatalf("gtasks_list wildcard paged: %v", err)
	}
	if !strings.Contains(strings.ToLower(outWildcard), "truncated") {
		t.Fatalf("wildcard scan did not disclose upstream list pagination truncation:\n%s", outWildcard)
	}
}

func TestFetchOpenTasksAcrossListsPreservesTriggeringErrorOverSiblingCancel(t *testing.T) {
	t.Run("errAuth_index1_not_masked_by_index0_cancel", func(t *testing.T) {
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-err-auth", "expires_in": 3600})
		}))
		defer oauthSrv.Close()

		list0Started := make(chan struct{})
		list0Canceled := make(chan struct{})
		tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/users/@me/lists":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []taskList{
						{ID: "list-0", Title: "First"},
						{ID: "list-1", Title: "Second"},
					},
				})
			case "/lists/list-0/tasks":
				close(list0Started)
				<-r.Context().Done()
				close(list0Canceled)
			case "/lists/list-1/tasks":
				<-list0Started
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":401,"message":"Invalid Credentials"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer tasksSrv.Close()

		a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
		_, _, _, err := a.fetchOpenTasksAcrossListsFor(context.Background(), a.client, false)
		if !errors.Is(err, errAuth) {
			t.Fatalf("fetchOpenTasksAcrossListsFor err = %v, want errAuth (not masked by sibling cancel)", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("returned error must not be context.Canceled: %v", err)
		}
		select {
		case <-list0Canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected list-0 sibling request to be canceled")
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("connector status = %+v, want state=not_signed_in", st)
		}
	})

	t.Run("errRateLimited_index1_applies_reminder_rate_limit_backoff", func(t *testing.T) {
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-err-429", "expires_in": 3600})
		}))
		defer oauthSrv.Close()

		list0Started := make(chan struct{})
		tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/users/@me/lists":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []taskList{
						{ID: "list-0", Title: "First"},
						{ID: "list-1", Title: "Second"},
					},
				})
			case "/lists/list-0/tasks":
				close(list0Started)
				<-r.Context().Done()
			case "/lists/list-1/tasks":
				<-list0Started
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Rate Limit Exceeded"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer tasksSrv.Close()

		now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
		a.now = func() time.Time { return now }
		a.timezone = "UTC"
		a.reminderCfg = defaultReminderConfig()
		a.reminderCfg.Interval = 5 * time.Minute
		a.reminderCfg.Quiet = quietWindow{}
		a.eventHub = &fakeEventHub{}
		a.reminders = newReminderStore(filepath.Join(t.TempDir(), reminderStateFileName))

		if out := a.pollRemindersOnce(context.Background()); out != pollFetchError {
			t.Fatalf("pollRemindersOnce outcome = %q, want %q", out, pollFetchError)
		}
		if st := a.status(); st["state"] != "rate_limited" {
			t.Fatalf("connector status = %+v, want state=rate_limited", st)
		}
		wantBackoff := now.Add(30 * time.Minute)
		if !a.reminders.state.BackoffUntil.Equal(wantBackoff) {
			t.Fatalf("reminder BackoffUntil = %v, want %v (rate-limit backoff)", a.reminders.state.BackoffUntil, wantBackoff)
		}
	})

	t.Run("parent_context_canceled_still_returns_canceled_without_backoff", func(t *testing.T) {
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-parent-cancel", "expires_in": 3600})
		}))
		defer oauthSrv.Close()

		started := make(chan struct{}, 2)
		tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/users/@me/lists":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []taskList{
						{ID: "list-0", Title: "First"},
						{ID: "list-1", Title: "Second"},
					},
				})
			case "/lists/list-0/tasks", "/lists/list-1/tasks":
				started <- struct{}{}
				<-r.Context().Done()
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer tasksSrv.Close()

		a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
		a.record(nil) // Establish healthy status before cancel.
		a.now = func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }
		a.timezone = "UTC"
		a.reminderCfg = defaultReminderConfig()
		a.reminderCfg.Quiet = quietWindow{}
		a.eventHub = &fakeEventHub{}
		a.reminders = newReminderStore(filepath.Join(t.TempDir(), reminderStateFileName))

		parentCtx, cancelParent := context.WithCancel(context.Background())
		done := make(chan pollOutcome, 1)
		go func() {
			done <- a.pollRemindersOnce(parentCtx)
		}()
		<-started
		<-started
		cancelParent()

		if out := <-done; out != pollFetchError {
			t.Fatalf("pollRemindersOnce outcome = %q, want %q", out, pollFetchError)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("parent cancel must not poison status: %+v", st)
		}
		if !a.reminders.state.BackoffUntil.IsZero() {
			t.Fatalf("parent cancel must not persist reminder backoff: %v", a.reminders.state.BackoffUntil)
		}
	})
}

func TestFetchOpenTasksAcrossListsErrorPreservationProperty(t *testing.T) {
	var (
		authCases      int
		rateLimitCases int
		forbiddenCases int
		parentCancels  int
	)

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-prop-err", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	for seed := int64(1); seed <= 6; seed++ {
		rng := rand.New(rand.NewSource(91000 + seed*79))
		for step := 0; step < 8; step++ {
			numLists := 2 + rng.Intn(6) // 2..7 lists
			lists := make([]taskList, numLists)
			for i := 0; i < numLists; i++ {
				lists[i] = taskList{ID: fmt.Sprintf("list-%d", i), Title: fmt.Sprintf("L%d", i)}
			}

			kind := step % 4
			if kind == 3 {
				// External parent cancel case.
				started := make(chan struct{}, min(numLists, 4))
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/users/@me/lists" {
						_ = json.NewEncoder(w).Encode(map[string]any{"items": lists})
						return
					}
					started <- struct{}{}
					<-r.Context().Done()
				}))
				a, _ := newTestApp(t, oauthSrv.URL, srv.URL)
				a.record(nil)
				parentCtx, cancelParent := context.WithCancel(context.Background())
				errCh := make(chan error, 1)
				go func() {
					_, _, _, err := a.fetchOpenTasksAcrossListsFor(parentCtx, a.client, false)
					errCh <- err
				}()
				<-started
				cancelParent()
				err := <-errCh
				srv.Close()
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: parent cancel got %v, want context.Canceled", seed, step, err)
				}
				if st := a.status(); st["state"] != "ok" {
					t.Fatalf("seed %d step %d: parent cancel poisoned status: %+v", seed, step, st)
				}
				parentCancels++
				continue
			}

			// Choose any failing list index strictly > 0 across all lists.
			failIdx := 1 + rng.Intn(numLists-1)
			failPath := fmt.Sprintf("/lists/list-%d/tasks", failIdx)

			var (
				wantErr   error
				wantState string
				status    int
				body      string
			)
			switch kind {
			case 0:
				wantErr, wantState = errAuth, "not_signed_in"
				status, body = http.StatusUnauthorized, `{"error":{"code":401,"message":"Invalid Credentials"}}`
				authCases++
			case 1:
				wantErr, wantState = errRateLimited, "rate_limited"
				status, body = http.StatusTooManyRequests, `{"error":{"code":429,"message":"Rate Limit Exceeded"}}`
				rateLimitCases++
			default:
				wantErr, wantState = errServiceDisabled, "error"
				status, body = http.StatusForbidden, `{"error":{"code":403,"message":"Google Tasks API has not been used in project","details":[{"reason":"SERVICE_DISABLED"}]}}`
				forbiddenCases++
			}

			var list0Once sync.Once
			list0Started := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/users/@me/lists":
					_ = json.NewEncoder(w).Encode(map[string]any{"items": lists})
				case "/lists/list-0/tasks":
					list0Once.Do(func() { close(list0Started) })
					<-r.Context().Done()
				case failPath:
					<-list0Started
					w.WriteHeader(status)
					_, _ = w.Write([]byte(body))
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
				}
			}))
			a, _ := newTestApp(t, oauthSrv.URL, srv.URL)
			_, _, _, err := a.fetchOpenTasksAcrossListsFor(context.Background(), a.client, false)
			srv.Close()
			if !errors.Is(err, wantErr) {
				t.Fatalf("seed %d step %d (failIdx=%d/%d): got err=%v, want %v", seed, step, failIdx, numLists, err, wantErr)
			}
			if st := a.status(); st["state"] != wantState {
				t.Fatalf("seed %d step %d: status=%+v, want state=%s", seed, step, st, wantState)
			}
		}
	}

	if authCases < 10 || rateLimitCases < 10 || forbiddenCases < 10 || parentCancels < 10 {
		t.Fatalf("vacuous fetch error property run: auth=%d rate=%d forbidden=%d parentCancel=%d",
			authCases, rateLimitCases, forbiddenCases, parentCancels)
	}
}
