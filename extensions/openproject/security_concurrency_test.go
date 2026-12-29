package main

import (
	"context"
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

func TestConcurrentDuePageAndRedaction(t *testing.T) {
	openprojectClearProxyEnv(t)
	items := []workPackage{
		dueTestItem(1, "Overdue "+testToken, "/api/v3/projects/7", "Reading", "New", dueTestDay(-1)),
		dueTestItem(2, "Today", "/api/v3/projects/7", "Reading", "New", dueTestDay(0)),
		dueTestItem(3, "Upcoming", "/api/v3/projects/7", "Reading", "New", dueTestDay(2)),
		dueTestItem(4, "Undated", "/api/v3/projects/7", "Reading", "New", ""),
	}
	items[1].Description.Raw = "Body " + testToken + "\nAuthorization: Bearer abc123456789"
	f := newFocusOpenProjectItems(t, items...)
	a := f.app(dueTestNow())
	var wg sync.WaitGroup
	errs := make(chan error, 128)
	for worker := 0; worker < 12; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := 0; iter < 20; iter++ {
				switch (worker + iter) % 6 {
				case 0:
					bucket := []string{"all", "overdue", "today", "upcoming"}[iter%4]
					args := fmt.Sprintf(`{"bucket":%q,"pages":%d,"limit":%d}`, bucket, 1+iter%3, 1+iter%10)
					out, err := a.callTool(t.Context(), "openproject_due", json.RawMessage(args))
					if err != nil {
						errs <- fmt.Errorf("due: %w", err)
						return
					}
					if strings.Contains(out, testToken) || strings.Contains(out, "abc123456789") {
						errs <- fmt.Errorf("due leaked secret")
						return
					}
				case 1:
					v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{DueFilter: "overdue"})
					if err != nil || wire.CheckView(v) != nil {
						errs <- fmt.Errorf("list page: %v %v", err, wire.CheckView(v))
						return
					}
					raw, _ := json.Marshal(v)
					if strings.Contains(string(raw), testToken) {
						errs <- fmt.Errorf("list page leaked token")
						return
					}
				case 2:
					v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "detail", WorkID: 2, ShowMarkdown: true})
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
					text := "Bearer " + testToken + " https://user:pass@openproject.example/x Authorization: Bearer abc123456789"
					out := redactSecretsMultiline(text, testToken)
					if strings.Contains(out, testToken) || strings.Contains(out, "abc123456789") || strings.Contains(out, "user:pass") {
						errs <- fmt.Errorf("redaction leaked secret: %q", out)
						return
					}
				case 4:
					text, err := a.callTool(t.Context(), "openproject_work_packages", json.RawMessage(`{}`))
					if err != nil || strings.Contains(text, testToken) {
						errs <- fmt.Errorf("work packages leaked secret: %v", err)
						return
					}
				default:
					st := a.status()
					msg, _ := st["error"].(string)
					if strings.Contains(msg, testToken) || strings.Contains(msg, "secret") || strings.Contains(msg, "user:") {
						errs <- fmt.Errorf("status leaked secret: %q", msg)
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
	st := a.status()
	msg, _ := st["error"].(string)
	if strings.Contains(msg, "secret") || strings.Contains(msg, "user:") {
		t.Fatalf("status leaked secret after concurrent run: %q", msg)
	}
}

func TestSanitizeTransportErrorConcurrent(t *testing.T) {
	openprojectClearProxyEnv(t)
	token := "synthetic-token-abc123"
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			raw := fmt.Errorf("dial http://user:secret%d@openproject.example: token=%s", i, token)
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

func TestTransportErrorsRedactAndKeepCancellation(t *testing.T) {
	openprojectClearProxyEnv(t)
	proxySecret := "synthetic-proxy-secret"
	c := newClient("https://openproject.example.com", testToken)
	c.http = &http.Client{Transport: dueRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("HTTP://alice:" + proxySecret + "@proxy.example:8080 failed; token=" + testToken)
	})}
	err := c.do(t.Context(), http.MethodGet, "/api/v3/users/me", nil, nil, nil)
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("chain lost errUnavailable: %v", err)
	}
	for _, secret := range []string{testToken, proxySecret, "alice:"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("transport error leaked %q: %v", secret, err)
		}
	}

	canceled := newClient("https://openproject.example.com", testToken)
	canceled.http = &http.Client{Transport: dueRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.Canceled
	})}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := canceled.do(ctx, http.MethodGet, "/api/v3/users/me", nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("transport cancellation was flattened: %v", err)
	}
}

func TestInvalidUTF8RejectedAtRawJSONEntryPoints(t *testing.T) {
	a := newFakeOpenProject(t).app()
	invalid := []byte("{\"work_package_id\":42,\"offset\":\"\xff\"}")
	for name, call := range map[string]func() error{
		"callTool": func() error {
			_, err := a.callTool(t.Context(), "openproject_work_packages", invalid)
			return err
		},
		"connector": func() error {
			envelope := append([]byte(`{"name":"openproject_projects","args":`), invalid...)
			envelope = append(envelope, '}')
			_, err := a.connector(t.Context(), "tools.call", envelope)
			return err
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s accepted raw JSON containing an invalid UTF-8 byte", name)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/hal+json")
		_, _ = w.Write([]byte("{\"id\":42,\"subject\":\"bad\xff\"}"))
	}))
	t.Cleanup(srv.Close)
	bad := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	// encoding/json replaces an invalid UTF-8 byte inside a JSON string with
	// U+FFFD rather than failing, so display output stays valid UTF-8.
	out, err := bad.callTool(t.Context(), "openproject_work_package", json.RawMessage(`{"work_package_id":42}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\xff") {
		t.Fatalf("tool output kept invalid UTF-8: %q", out)
	}
}
