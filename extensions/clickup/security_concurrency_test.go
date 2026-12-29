package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDueToolErrorsRecordedAndRedacted(t *testing.T) {
	clickupClearProxyEnv(t)
	token := "synthetic-token-abc123"

	t.Run("unauthorized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		if _, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`)); !errors.Is(err, errToken) {
			t.Fatalf("err = %v, want errToken", err)
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("status state = %v", got)
		}
	})

	t.Run("rate limited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		if _, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`)); !errors.Is(err, errRateLimited) {
			t.Fatalf("err = %v, want errRateLimited", err)
		}
		if got := a.status()["state"]; got != "rate_limited" {
			t.Fatalf("status state = %v", got)
		}
	})

	t.Run("http 500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		_, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`))
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("err = %v", err)
		}
		if got := a.status()["state"]; got != "error" {
			t.Fatalf("status state = %v", got)
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{bad`))
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), now: dueTestNow}
		if _, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`)); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("transport error keeps chain and redacts", func(t *testing.T) {
		original := errors.New("dial http://user:secretpass@proxy.example failed token=" + token)
		c := newClient("https://api.clickup.com/api/v2", token)
		c.http = &http.Client{Transport: regressionRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, original
		})}
		a := &app{client: c, receipts: newWriteStore(""), now: dueTestNow}
		_, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`))
		if !errors.Is(err, errUnavailable) || !errors.Is(err, original) {
			t.Fatalf("error chain lost: %v", err)
		}
		for _, leaked := range []string{token, "secretpass", "user:secretpass"} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("due error leaked %q: %s", leaked, err)
			}
		}
		st := a.status()
		msg, _ := st["error"].(string)
		for _, leaked := range []string{token, "secretpass", "user:secretpass"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("status error leaked %q: %s", leaked, msg)
			}
		}
		if st["state"] != "error" {
			t.Fatalf("status state = %v", st)
		}
	})
}

func TestConcurrentDuePageAndRedaction(t *testing.T) {
	clickupClearProxyEnv(t)
	items := []task{
		dueTestItem("task-1", "Overdue "+testToken, "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open"),
		dueTestItem("task-2", "Today", "list-1", "Reading", dueTestDueMS(0, 9, 0), "open"),
		dueTestItem("task-3", "Upcoming", "list-1", "Reading", dueTestDueMS(2, 9, 0), "open"),
		dueTestItem("task-4", "Undated", "list-1", "Reading", "", "open"),
	}
	items[1].Description = "Body " + testToken + "\nAuthorization: Bearer abc123456789"
	f := newFocusClickUpTasks(t, items...)
	a := f.app(dueTestNow())
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for worker := 0; worker < 12; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := 0; iter < 20; iter++ {
				switch (worker + iter) % 6 {
				case 0:
					bucket := []string{"all", "overdue", "today", "upcoming"}[iter%4]
					args := fmt.Sprintf(`{"team_id":"team-1","bucket":%q,"pages":%d,"limit":%d}`, bucket, 1+iter%3, 1+iter%10)
					out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(args))
					if err != nil {
						errs <- fmt.Errorf("due: %w", err)
						return
					}
					if strings.Contains(out, testToken) || strings.Contains(out, "abc123456789") {
						errs <- fmt.Errorf("due leaked secret")
						return
					}
				case 1:
					v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "overdue"})
					if err != nil || wire.CheckView(v) != nil {
						errs <- fmt.Errorf("tasks page: %v %v", err, wire.CheckView(v))
						return
					}
					raw, _ := json.Marshal(v)
					if strings.Contains(string(raw), testToken) {
						errs <- fmt.Errorf("tasks page leaked token")
						return
					}
				case 2:
					v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "detail", TeamID: "team-1", TeamName: "Personal", TaskID: "task-2", ShowMarkdown: true})
					if err != nil || wire.CheckView(v) != nil {
						errs <- fmt.Errorf("detail page: %v %v", err, wire.CheckView(v))
						return
					}
					raw, _ := json.Marshal(v)
					if strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "abc123456789") {
						errs <- fmt.Errorf("detail page leaked secret")
						return
					}
				case 3:
					text := "Bearer " + testToken + " https://user:pass@clickup.example/x Authorization: Bearer abc123456789"
					out := redactSecretsMultiline(text, testToken)
					if strings.Contains(out, testToken) || strings.Contains(out, "abc123456789") || strings.Contains(out, "user:pass") || !strings.Contains(out, "[redacted]") {
						errs <- fmt.Errorf("redaction wrong: %q", out)
						return
					}
				case 4:
					_ = a.status()
					a.recordFor(a.api(), errors.New("dial http://user:secret@clickup.example failed"))
				case 5:
					res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "due-filter", State: ext.EncodeState(pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"}), Values: map[string]string{"due": "overdue"}}})
					if err != nil || res.View == nil || wire.CheckView(res.View) != nil {
						errs <- fmt.Errorf("filter action: %v %v", err, res)
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// The recorded error is redacted when status is rendered.
	st := a.status()
	msg, _ := st["error"].(string)
	if strings.Contains(msg, "secret") || strings.Contains(msg, "user:") {
		t.Fatalf("status leaked secret after concurrent run: %q", msg)
	}
}

func TestSanitizeTransportErrorConcurrent(t *testing.T) {
	clickupClearProxyEnv(t)
	token := "synthetic-token-abc123"
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			raw := fmt.Errorf("dial http://user:secret%d@clickup.example: token=%s", i, token)
			err := sanitizeTransportError(t.Context(), raw, token)
			if !errors.Is(err, errUnavailable) || !errors.Is(err, raw) {
				errs <- fmt.Errorf("chain lost: %v", err)
				return
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "secret") {
				errs <- fmt.Errorf("leaked secret: %v", err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
