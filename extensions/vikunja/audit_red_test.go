package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAuditStrictJSONRejectsDuplicateFoldAndStateKeys(t *testing.T) {
	cases := map[string]string{
		"duplicate argument key": `{"project_id":7,"project_id":8}`,
		"folded argument key":    `{"project_id":7,"deſcription":"x"}`,
		"duplicate state key":    `{"m":"","m":"detail"}`,
		"folded state key":       `{"M":"detail"}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "duplicate state key" || name == "folded state key" {
				_, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
				if err == nil {
					t.Fatalf("accepted duplicate or folded state JSON: %s", raw)
				}
				return
			}
			var in createArgs
			if err := decode(json.RawMessage(raw), &in); err == nil {
				t.Fatalf("accepted duplicate or folded argument JSON: %s", raw)
			}
		})
	}

	f := newFakeVikunja(t)
	a := f.app()
	raw := json.RawMessage(`{"method":"tools.call","name":"vikunja_projects","name":"vikunja_tasks","args":{}}`)
	if _, err := a.connector(t.Context(), "tools.call", raw); err == nil {
		t.Fatal("connector envelope accepted duplicate name keys")
	}
}

func TestAuditEmptyUpdateResponsesSucceedButReadsAndCreatesFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"204 no content", http.StatusNoContent, ""},
		{"200 empty body", http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var completes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+testToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v1/tasks/42" && r.Method == http.MethodPost {
					completes.Add(1)
					w.WriteHeader(tc.status)
					if tc.body != "" {
						_, _ = io.WriteString(w, tc.body)
					}
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(srv.Close)

			a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
			args := json.RawMessage(`{"task_id":42}`)
			if _, err := a.doAction(t.Context(), "complete-empty-"+tc.name, "vikunja_complete_task", args); err != nil {
				t.Fatalf("empty update response failed: %v", err)
			}
			if _, err := a.doAction(t.Context(), "complete-empty-"+tc.name, "vikunja_complete_task", args); err != nil {
				t.Fatalf("done receipt did not replay: %v", err)
			}
			if got := completes.Load(); got != 1 {
				t.Fatalf("complete requests = %d, want 1", got)
			}
		})
	}

	t.Run("create empty body fails closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/projects/7/tasks" || r.Method != http.MethodPut {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusCreated)
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		if _, err := c.createTask(t.Context(), 7, "Title", "", ""); err == nil {
			t.Fatal("create accepted an empty response without a task ID")
		}
	})

	t.Run("read empty body fails closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "")
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testToken)
		if _, err := c.task(t.Context(), 42); err == nil {
			t.Fatal("task read accepted an empty response")
		}
	})
}

func TestAuditDetailViewFitsAndDisclosesOmittedContent(t *testing.T) {
	item := sampleTask()
	item.Description = strings.Repeat("description line\n", 220)
	for i := range 300 {
		item.Comments = append(item.Comments, comment{
			ID:      int64(i + 100),
			Comment: fmt.Sprintf("comment %d", i),
			Author:  user{Username: "reader"},
		})
	}
	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", TaskID: 42, DraftID: "d1"}, item)
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("detail view exceeded wire limit: %v", err)
	}
	var commentsFooter, descriptionFooter string
	for _, section := range v.Sections {
		switch section.Title {
		case "Comments":
			commentsFooter = section.Footer
		case "Description":
			descriptionFooter = section.Footer
		}
	}
	if commentsFooter == "" {
		t.Fatal("comments truncation was not disclosed")
	}
	if descriptionFooter == "" {
		t.Fatal("description truncation was not disclosed")
	}
}

func TestAuditProjectsPaginationDisclosesCap(t *testing.T) {
	const totalProjects = 260
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		page := 1
		fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Pagination-Total", fmt.Sprint(totalProjects))
		w.Header().Set("X-Pagination-Total-Pages", "3")
		start := (page - 1) * 100
		var items []project
		for i := start; i < min(start+100, totalProjects); i++ {
			items = append(items, project{ID: int64(i + 1), Title: fmt.Sprintf("Project %d", i+1), Identifier: fmt.Sprintf("P%d", i+1)})
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}

	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State:  ext.EncodeState(pageState{Mode: "projects", Page: 2}),
		Values: map[string]string{"page": "3"},
	}}
	result, err := a.action(t.Context(), r)
	if err != nil || result.View == nil {
		t.Fatalf("projects page 3: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatalf("projects view: %v", err)
	}
	var rows int
	var footer string
	for _, section := range result.View.Sections {
		if section.Title == "Choose a project" {
			for _, component := range section.Items {
				if component.Type == wire.ComponentRow {
					rows++
				}
			}
			footer = section.Footer
		}
	}
	if rows != 250 {
		t.Fatalf("project rows = %d, want 250", rows)
	}
	if footer == "" {
		t.Fatal("project cap was not disclosed")
	}
}

func TestAuditWriteDoneFailureRollsMemoryBackToPending(t *testing.T) {
	dir := t.TempDir()
	s := newWriteStore(filepath.Join(dir, "receipts.json"))
	calls := 0
	_, err := s.commit("rollback-done", "key", func() (string, error) {
		calls++
		blocker := filepath.Join(dir, "parent-is-file")
		if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
			return "", err
		}
		s.path = filepath.Join(blocker, "receipts.json")
		return "created", nil
	})
	if err == nil {
		t.Fatal("done persistence failure was not reported")
	}
	s.mu.Lock()
	got := s.entries["rollback-done"]
	s.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory status = %q, want pending after failed done write", got.Status)
	}
	if _, err := s.commit("rollback-done", "key", func() (string, error) {
		calls++
		return "second write", nil
	}); err == nil {
		t.Fatal("a persisted-pending receipt was replayed after rollback")
	}
	if calls != 1 {
		t.Fatalf("external write calls = %d, want 1", calls)
	}

	blockerDir := t.TempDir()
	blocker := filepath.Join(blockerDir, "parent-is-file")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	pendingStore := newWriteStore(filepath.Join(blocker, "receipts.json"))
	calls = 0
	if _, err := pendingStore.commit("pending-fail", "key", func() (string, error) {
		calls++
		return "ok", nil
	}); err == nil {
		t.Fatal("pending persistence failure was not reported")
	}
	if calls != 0 {
		t.Fatalf("external write ran after pending persistence failure: %d calls", calls)
	}
	pendingStore.mu.Lock()
	_, exists := pendingStore.entries["pending-fail"]
	pendingStore.mu.Unlock()
	if exists {
		t.Fatal("failed pending receipt remained in memory")
	}
}

func TestAuditCreateDraftPreservesProjectSelectionOnBack(t *testing.T) {
	f := newFakeVikunja(t)
	a := f.app()

	create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "create",
		Values: map[string]string{"project_id": "7"},
	}})
	if err != nil || create.View == nil {
		t.Fatalf("open create form: %v %+v", err, create)
	}
	var draft pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: create.View.State}}).DecodeState(&draft); err != nil {
		t.Fatal(err)
	}
	if draft.ProjectID != 7 || draft.DraftID == "" {
		t.Fatalf("project selection not stored: %+v", draft)
	}

	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create", State: create.View.State,
		Values: map[string]string{"title": "Keep selection", "description": "Draft text"},
	}})
	if err != nil || review.View == nil {
		t.Fatalf("review draft: %v %+v", err, review)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "create", State: review.View.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("back to form: %v %+v", err, back)
	}
	var preserved pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&preserved); err != nil {
		t.Fatal(err)
	}
	if preserved.ProjectID != 7 || preserved.DraftID != draft.DraftID || preserved.Title != "Keep selection" || preserved.Description != "Draft text" {
		t.Fatalf("draft state changed after back: %+v", preserved)
	}
}

func TestAuditTruncationCopyInAllLocales(t *testing.T) {
	item := sampleTask()
	item.Description = strings.Repeat("description line\n", 220)
	for i := range 300 {
		item.Comments = append(item.Comments, comment{ID: int64(i + 100), Comment: fmt.Sprintf("comment %d", i), Author: user{Username: "reader"}})
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, text := range []string{tx.tasksTruncated, tx.tasksTruncatedEmpty, tx.projectsTruncated, tx.projectsTruncatedEmpty, tx.descriptionTruncated, tx.commentsTruncated} {
			if text == "" {
				t.Fatalf("%s has an empty truncation string", locale)
			}
			if text == tx.tasksTruncatedEmpty || text == tx.projectsTruncatedEmpty {
				if strings.ContainsAny(text, "0123456789") {
					t.Fatalf("%s empty-list notice contains a count: %q", locale, text)
				}
			}
		}
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "detail", TaskID: 42, DraftID: "d1"}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s detail view: %v", locale, err)
		}
	}
}

func TestAuditTransportCancellationAndStatusRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := newClient(srv.URL, testToken).currentUser(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request error = %v, want context.Canceled", err)
	}

	a := newApp()
	secret := "audit-token-secret-value"
	a.record(fmt.Errorf(`Post "https://user:pass@vikunja.example/api/v1/user": proxyconnect http://proxyuser:proxypass@proxy.example:8080 failed, Authorization: Bearer %s`, secret))
	errorText, _ := a.status()["error"].(string)
	for _, leaked := range []string{secret, "proxypass", "user:pass", "proxyuser:proxypass"} {
		if strings.Contains(errorText, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, errorText)
		}
	}
}
