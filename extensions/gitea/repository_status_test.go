package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// callRepositoryMethod calls repo.<method> through the program's namespace without touching *testing.T, so it can run
// in a goroutine.
func callRepositoryMethod(a *app, method string, params map[string]any) (any, error) {
	in := make(map[string]any, len(params)+1)
	for k, v := range params {
		in[k] = v
	}
	in["contribution"] = repositoryID
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return program(a).Namespaces[ext.RepositoryNamespace](context.Background(), method, raw)
}

func repoErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "untyped"
}

func repoHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// repoBlockingTransport holds one response until the test releases it, so a reload can happen while the request is in
// flight.
type repoBlockingTransport struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	status  int
	body    string
	err     error
}

func (b *repoBlockingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	if b.err != nil {
		return nil, b.err
	}
	return repoHTTPResponse(b.status, b.body), nil
}

func blockingClient(token string, tr *repoBlockingTransport) *client {
	c := newClient("https://git.example.test", token)
	c.http.Transport = tr
	return c
}

// A repository protocol call answered by a client that is no longer the active one must not change the active
// status, whether the stale answer is an error or a success.
func TestRepositoryCallsFenceStatusToActiveClient(t *testing.T) {
	cases := []struct {
		name   string
		method string
		params map[string]any
		okBody string
	}{
		{"check", "check", map[string]any{"canonical_url": "https://git.example.test/team/app"},
			`{"id":5,"full_name":"team/app"}`},
		{"describe issue", "describe", map[string]any{"canonical_url": "https://git.example.test/team/app/issues/3"},
			`{"number":3,"title":"Fix the build","state":"open"}`},
		{"describe pull", "describe", map[string]any{"canonical_url": "https://git.example.test/team/app/pulls/7"},
			`{"number":7,"title":"Fix the build","state":"open"}`},
		{"pr status", "pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app/pulls/7"},
			`{"number":7,"state":"open","head":{"ref":"fix/build","sha":"0123456789abcdef0123456789abcdef01234567"},"base":{"ref":"main"},"user":{"login":"author"}}`},
	}
	staleAnswers := []struct {
		name     string
		status   int
		body     string
		wantCode string
	}{
		{"stale 401", http.StatusUnauthorized, "unauthorized", wire.RepoErrorCodeNotSignedIn},
		{"stale 200", http.StatusOK, "", ""},
	}
	for _, tc := range cases {
		for _, stale := range staleAnswers {
			t.Run(tc.name+"/"+stale.name, func(t *testing.T) {
				body := stale.body
				if body == "" {
					body = tc.okBody
				}
				tr := &repoBlockingTransport{
					entered: make(chan struct{}),
					release: make(chan struct{}),
					status:  stale.status,
					body:    body,
				}
				a := &app{client: blockingClient("old-token", tr), receipts: newWriteStore("")}
				done := make(chan error, 1)
				go func() {
					_, err := callRepositoryMethod(a, tc.method, tc.params)
					done <- err
				}()
				select {
				case <-tr.entered:
				case <-time.After(2 * time.Second):
					t.Fatal("repository call never reached the transport")
				}

				// Rotate to a fresh client while the old call is still in flight.
				newClientForTest := newClient("https://git.example.test", "new-token")
				a.mu.Lock()
				a.client = newClientForTest
				a.lastOK, a.lastErr = time.Time{}, nil
				a.mu.Unlock()
				close(tr.release)

				select {
				case err := <-done:
					if got := repoErrorCode(err); got != stale.wantCode {
						t.Fatalf("stale call code = %q, want %q (err=%v)", got, stale.wantCode, err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("repository call did not return after release")
				}
				st := a.status()
				if st["state"] != "ok" {
					t.Fatalf("stale answer changed the active status: %v", st)
				}
				if _, ok := st["last_sync"]; ok {
					t.Fatalf("stale success set last_sync on the active status: %v", st)
				}
				if _, ok := st["error"]; ok {
					t.Fatalf("stale failure set an error on the active status: %v", st)
				}
			})
		}
	}
}

// Repository protocol calls record connection outcomes in the connector status the same way connector tools and the
// page do, while a missing repository or link does not mark the connection unhealthy.
func TestRepositoryConnectionStatusMapping(t *testing.T) {
	const (
		repoURL   = "https://git.example.test/team/app"
		issueURL  = repoURL + "/issues/3"
		pullURL   = repoURL + "/pulls/7"
		okCheck   = `{"id":5,"full_name":"team/app"}`
		okIssue   = `{"number":3,"title":"Fix the build","state":"open"}`
		okPull    = `{"number":7,"title":"Fix the build","state":"open"}`
		okStatus  = `{"number":7,"state":"open","head":{"ref":"fix/build","sha":"0123456789abcdef0123456789abcdef01234567"},"base":{"ref":"main"},"user":{"login":"author"}}`
		repoCheck = "check"
	)
	cases := []struct {
		name           string
		method         string
		params         map[string]any
		status         int
		body           string
		transportErr   error
		wantCode       string
		wantState      string
		wantErrSubstr  string
		wantErrTextSub string
		wantSync       bool
	}{
		{"check ok", repoCheck, map[string]any{"canonical_url": repoURL}, 200, okCheck, nil, "", "ok", "", "", true},
		{"describe issue ok", "describe", map[string]any{"canonical_url": issueURL}, 200, okIssue, nil, "", "ok", "", "", true},
		{"describe pull ok", "describe", map[string]any{"canonical_url": pullURL}, 200, okPull, nil, "", "ok", "", "", true},
		{"pr status ok", "pr_status", map[string]any{"canonical_url": pullURL}, 200, okStatus, nil, "", "ok", "", "", true},
		{"unauthorized", repoCheck, map[string]any{"canonical_url": repoURL}, 401, "unauthorized", nil, "not_signed_in", "not_signed_in", "personal access token", "", false},
		{"forbidden", repoCheck, map[string]any{"canonical_url": repoURL}, 403, "forbidden", nil, "not_signed_in", "not_signed_in", "personal access token", "", false},
		{"not found", repoCheck, map[string]any{"canonical_url": repoURL}, 404, "missing", nil, "not_found", "ok", "", "", false},
		{"describe not found", "describe", map[string]any{"canonical_url": issueURL}, 404, "missing", nil, "not_found", "ok", "", "", false},
		{"rate limited", repoCheck, map[string]any{"canonical_url": repoURL}, 429, "slow down", nil, "failed", "rate_limited", "rate limit", "", false},
		{"pr status rate limited", "pr_status", map[string]any{"canonical_url": pullURL}, 429, "slow down", nil, "failed", "rate_limited", "rate limit", "", false},
		{"describe rate limited", "describe", map[string]any{"canonical_url": pullURL}, 429, "slow down", nil, "failed", "rate_limited", "rate limit", "", false},
		{"server error", repoCheck, map[string]any{"canonical_url": repoURL}, 500, "boom", nil, "failed", "error", "HTTP 500", "", false},
		{"describe server error", "describe", map[string]any{"canonical_url": issueURL}, 503, "boom", nil, "failed", "error", "HTTP 503", "", false},
		{"bad request", repoCheck, map[string]any{"canonical_url": repoURL}, 400, "bad", nil, "failed", "error", "rejected the operation", "", false},
		{"invalid json", repoCheck, map[string]any{"canonical_url": repoURL}, 200, "{not json", nil, "failed", "error", "invalid JSON", "", false},
		{"empty json", repoCheck, map[string]any{"canonical_url": repoURL}, 200, "   ", nil, "failed", "error", "empty JSON", "", false},
		{"canceled", repoCheck, map[string]any{"canonical_url": repoURL}, 0, "", context.Canceled, "failed", "ok", "", "could not be reached", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cli := newClient("https://git.example.test", testToken)
			cli.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.transportErr != nil {
					return nil, tc.transportErr
				}
				return repoHTTPResponse(tc.status, tc.body), nil
			})
			a := &app{client: cli, receipts: newWriteStore("")}
			_, err := callRepositoryMethod(a, tc.method, tc.params)
			if got := repoErrorCode(err); got != tc.wantCode {
				t.Fatalf("code = %q, want %q (err=%v)", got, tc.wantCode, err)
			}
			if tc.wantErrTextSub != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrTextSub)) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErrTextSub)
			}
			st := a.status()
			if st["state"] != tc.wantState {
				t.Fatalf("status state = %v, want %q (status=%v)", st["state"], tc.wantState, st)
			}
			msg, hasErr := st["error"].(string)
			if tc.wantErrSubstr == "" {
				if hasErr {
					t.Fatalf("unexpected status error %q", msg)
				}
			} else if !hasErr || !strings.Contains(msg, tc.wantErrSubstr) {
				t.Fatalf("status error = %q, want it to contain %q", msg, tc.wantErrSubstr)
			}
			_, hasSync := st["last_sync"]
			if hasSync != tc.wantSync {
				t.Fatalf("status last_sync present = %v, want %v (status=%v)", hasSync, tc.wantSync, st)
			}
		})
	}
}
