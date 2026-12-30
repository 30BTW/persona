package decisionbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "hub.token")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBridgeTokenFiles(t *testing.T) {
	okFile := writeTokenFile(t, "  my-valid-token\n", 0o600)
	tok, err := readTokenFile(okFile)
	if err != nil || tok != "my-valid-token" {
		t.Fatalf("readTokenFile valid = %q, %v", tok, err)
	}

	wideFile := writeTokenFile(t, "secret-value", 0o644)
	if _, err := readTokenFile(wideFile); err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("expected permission error without leaking token, got %v", err)
	}

	linkPath := filepath.Join(t.TempDir(), "link.token")
	if err := os.Symlink(okFile, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := readTokenFile(linkPath); err == nil {
		t.Fatal("expected symlink token_file to be rejected")
	}

	if _, err := readTokenFile(t.TempDir()); err == nil {
		t.Fatal("expected directory token_file to be rejected")
	}

	emptyFile := writeTokenFile(t, "   \n", 0o600)
	if _, err := readTokenFile(emptyFile); err == nil {
		t.Fatal("expected empty token_file to be rejected")
	}
}

func TestDecisionBridgeEndpointValidation(t *testing.T) {
	valid := []string{
		"https://bridge.example.test/api/decision",
		"https://127.0.0.1:8790/api/decision",
		"http://127.0.0.1:8790/api/decision",
		"http://localhost:8790/api/decision",
		"http://[::1]:8790/api/decision",
	}
	for _, endpoint := range valid {
		if !endpointAllowed(endpoint) {
			t.Errorf("expected endpoint to be allowed: %s", endpoint)
		}
	}
	invalid := []string{
		"http://bridge.example.test/api/decision",
		"http://127.0.0.1.example.test/api/decision",
		"http://192.0.2.10:8790/api/decision",
		"http://[2001:db8::1]:8790/api/decision",
		"ftp://127.0.0.1/api/decision",
		"://not-a-url",
	}
	for _, endpoint := range invalid {
		if endpointAllowed(endpoint) {
			t.Errorf("expected endpoint to be rejected: %s", endpoint)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDecisionBridgeRejectsNonLoopbackHTTPBeforeSending(t *testing.T) {
	for _, endpoint := range []string{
		"http://bridge.example.test/api/decision",
		"http://127.0.0.1.example.test/api/decision",
	} {
		called := false
		b := New(nil, nil, nil, t.Logf, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			called = true
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
		})})
		b.post(&wire.DecisionBridgeConfig{TimeoutMS: 1000}, endpoint, "test", []byte(`{}`))
		if called {
			t.Fatalf("bridge sent token-bearing request to forbidden plaintext endpoint %s", endpoint)
		}
	}
}

func TestDecisionBridgeDoesNotFollowRedirects(t *testing.T) {
	const secretToken = "redirect-test-lead-token"
	tokenPath := writeTokenFile(t, secretToken, 0o600)

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var muLock sync.Mutex
			var firstTokens []string
			targetRequests := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				muLock.Lock()
				targetRequests++
				muLock.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer target.Close()

			redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				muLock.Lock()
				firstTokens = append(firstTokens, r.Header.Get(tokenHeader))
				muLock.Unlock()
				http.Redirect(w, r, target.URL+"/collect", status)
			}))
			defer redirect.Close()

			b := New(nil, nil, nil, t.Logf, nil)
			b.post(&wire.DecisionBridgeConfig{TokenFile: tokenPath, TimeoutMS: 1000},
				redirect.URL+"/start", "test", []byte(`{}`))

			muLock.Lock()
			tokens := append([]string(nil), firstTokens...)
			hits := targetRequests
			muLock.Unlock()
			if hits != 0 {
				t.Fatalf("redirect target received %d requests; CheckRedirect must stop following %d", hits, status)
			}
			if len(tokens) != 1 || tokens[0] != secretToken {
				t.Fatalf("original request tokens = %v, want exactly the configured token", tokens)
			}
		})
	}
}

// TestBridgeRealHTTPTimeout verifies the public entry returns before the blocked HTTP call, the token is absent from
// logs and the in-flight group drains after the client timeout.
func TestBridgeRealHTTPTimeout(t *testing.T) {
	const secretToken = "timeout-test-lead-token"
	tokenPath := writeTokenFile(t, secretToken, 0o600)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() { close(release); server.Close() }()

	var logsMu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		logsMu.Lock()
		logs = append(logs, format)
		logsMu.Unlock()
	}

	cfg := &wire.TodosConfig{DecisionBridge: &wire.DecisionBridgeConfig{
		Enabled:           boolPtr(true),
		Endpoint:          server.URL,
		TokenFile:         tokenPath,
		TimeoutMS:         80,
		SyncApprovals:     boolPtr(true),
		SyncTodoDecisions: boolPtr(true),
	}}
	b := New(func(context.Context) *wire.TodosConfig { return cfg },
		func(string, string) (string, string) { return "todo-1", "Title" },
		func(string) string { return "Title" }, logf, nil)

	start := time.Now()
	b.Approval(context.Background(), wire.InteractionResolved{
		Status: "resolved",
		Interaction: proto.Interaction{
			ID: "ix_1", MachineID: "box", SessionID: "s1", Kind: proto.IxPlan,
		},
	})
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Approval blocked for %v, want it to return after scheduling", elapsed)
	}
	b.wg.Wait()

	logsMu.Lock()
	defer logsMu.Unlock()
	for _, line := range logs {
		if strings.Contains(line, secretToken) {
			t.Fatalf("token leaked into logs: %q", line)
		}
	}
}

func boolPtr(v bool) *bool { return &v }

// A card without machine/session still forwards: the active lookup is empty, but the interaction's own TodoID and
// title identify the to-do (collab_send cards can carry neither id).
func TestApprovalWithoutMachineOrSessionUsesCardTodoID(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	var got Payload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		_ = json.NewDecoder(r.Body).Decode(&got)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &wire.TodosConfig{DecisionBridge: &wire.DecisionBridgeConfig{
		Enabled:       boolPtr(true),
		Endpoint:      srv.URL,
		SyncApprovals: boolPtr(true),
	}}
	b := New(func(context.Context) *wire.TodosConfig { return cfg },
		func(string, string) (string, string) { return "", "" },
		func(id string) string {
			if id == "td_card" {
				return "Card title"
			}
			return ""
		},
		t.Logf, srv.Client())

	b.Approval(context.Background(), wire.InteractionResolved{
		Status:      "resolved",
		Interaction: proto.Interaction{ID: "ix_empty", TodoID: "td_card"},
	})
	b.wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Fatalf("bridge requests = %d, want 1 even without machine/session", requests)
	}
	if got.TodoID != "td_card" || got.TodoTitle != "Card title" {
		t.Fatalf("forwarded todo = %q/%q, want the card's TodoID and title", got.TodoID, got.TodoTitle)
	}
}

func TestBridgeTokenFileSizeBoundaryAndInvalidFile(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	b := New(func(context.Context) *wire.TodosConfig { return nil }, nil, nil, logf, srv.Client())

	// Exactly the maximum size is accepted.
	okPath := writeTokenFile(t, strings.Repeat("a", maxTokenBytes), 0o600)
	b.post(&wire.DecisionBridgeConfig{TokenFile: okPath, TimeoutMS: 1000}, srv.URL, "test", []byte(`{}`))
	if got := requestCount(&mu, &requests); got != 1 {
		t.Fatalf("4096-byte token file sent %d requests, want 1", got)
	}

	// One byte over is rejected before any request.
	bigPath := writeTokenFile(t, strings.Repeat("b", maxTokenBytes+1), 0o600)
	b.post(&wire.DecisionBridgeConfig{TokenFile: bigPath, TimeoutMS: 1000}, srv.URL, "test", []byte(`{}`))
	if got := requestCount(&mu, &requests); got != 1 {
		t.Fatalf("4097-byte token file sent %d requests total, want still 1", got)
	}

	// An over-permissive file is logged and sends nothing.
	widePath := writeTokenFile(t, "secret-value", 0o644)
	b.post(&wire.DecisionBridgeConfig{TokenFile: widePath, TimeoutMS: 1000}, srv.URL, "test", []byte(`{}`))
	if got := requestCount(&mu, &requests); got != 1 {
		t.Fatalf("invalid token file sent %d requests total, want still 1", got)
	}

	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "file too large") {
		t.Fatalf("missing size rejection log: %q", joined)
	}
	if !strings.Contains(joined, "token file invalid") {
		t.Fatalf("missing invalid-file log: %q", joined)
	}
}

func requestCount(mu *sync.Mutex, n *int) int {
	mu.Lock()
	defer mu.Unlock()
	return *n
}
