package knowledge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestKBSearchInterruptedZeroClassification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		hits   int
		reason string
		want   bool
	}{
		{name: "completed empty", reason: kbwire.SearchStopComplete, want: false},
		{name: "queue timeout", reason: kbwire.SearchStopQueueTimeout, want: true},
		{name: "scan truncated zero", reason: kbwire.SearchStopScanTruncated, want: true},
		{name: "partial results with a hit", hits: 2, reason: kbwire.SearchStopPartialResults, want: true},
		{name: "partial match with no displayable result", reason: kbwire.SearchStopPartialResults, want: true},
		{name: "result cap anomaly with zero results", reason: kbwire.SearchStopResultLimit, want: true},
		{name: "missing reason fails closed", reason: "", want: true},
		{name: "canceled", reason: kbwire.SearchStopCanceled, want: true},
		{name: "unknown incomplete", reason: kbwire.SearchStopIncomplete, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := kbSearchFailed(tc.hits, tc.reason); got != tc.want {
				t.Fatalf("kbSearchFailed(%d, %s) = %v, want %v", tc.hits, tc.reason, got, tc.want)
			}
		})
	}
}

func TestKBSearchHTTPInterruptedZeroIsNotASuccessfulEmptyArray(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	kbEng(t, s)
	s.searchBudget = time.Nanosecond // expires before admission; the request itself stays active

	for _, path := range []string{
		"/api/v1/kb-search?q=synthetic&results=1&tiered=1",
		"/api/v1/kb-search?q=synthetic&results=1",
		"/api/v1/kb-search?q=synthetic",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		serveHTTP(s, rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status %d, body %s", path, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		for _, want := range []string{`"stop_reason":"queue_timeout"`, `"stop_cause":"deadline"`, `"retryable":true`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: response lacks %s: %s", path, want, body)
			}
		}
		for _, empty := range []string{`"results":[]`, `"hits":[]`} {
			if strings.Contains(body, empty) {
				t.Fatalf("%s: interrupted response also contains %s: %s", path, empty, body)
			}
		}
	}
}

func TestKBSearchHTTPCompletedEmptyStillReturnsAnEmptyList(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	kbEng(t, s)
	s.searchBudget = 5 * time.Second

	req := httptest.NewRequest(http.MethodGet, "/api/v1/kb-search?q=synthetic-no-match&results=1&tiered=1", nil)
	rec := httptest.NewRecorder()
	serveHTTP(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"results":[]`) || !strings.Contains(body, `"stop_reason":"complete"`) {
		t.Fatalf("completed empty response changed: %s", body)
	}
	if strings.Contains(body, `"partial":true`) {
		t.Fatalf("completed empty marked partial: %s", body)
	}

	// The default App/Web path (without tiered=1) uses FindContextOutcome and must emit the same closed enum.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/kb-search?q=synthetic-no-match&results=1", nil)
	rec = httptest.NewRecorder()
	serveHTTP(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("default results=1 status %d, body %s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if !strings.Contains(body, `"results":[]`) || !strings.Contains(body, `"stop_reason":"complete"`) ||
		strings.Contains(body, `"stop_reason":""`) {
		t.Fatalf("default completed empty response has an invalid stop enum: %s", body)
	}
}
