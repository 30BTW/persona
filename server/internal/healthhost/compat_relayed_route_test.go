package healthhost

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	gproto "google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/telemetry"
)

func collectHealthSpans(t *testing.T, fn func()) []*tracepb.Span {
	t.Helper()
	var mu sync.Mutex
	var spans []*tracepb.Span
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req coltrace.ExportTraceServiceRequest
		if gproto.Unmarshal(body, &req) == nil {
			mu.Lock()
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					spans = append(spans, ss.Spans...)
				}
			}
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	run := telemetry.Start("persona-manager", "v2.0.0", map[string]string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": srv.URL + "/v1/traces",
		"OTEL_TRACES_SAMPLER":                "always_on",
	}, nil, t.Logf)
	if run == nil {
		t.Fatal("telemetry did not start")
	}
	fn()
	run.Stop()
	mu.Lock()
	defer mu.Unlock()
	return spans
}

func TestCompatNamesRelayedSpan(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	spans := collectHealthSpans(t, func() {
		tr := &recordingCompatTransport{}
		// Exact route under CLAIMED authority.
		ctx, done := telemetry.Relayed(t.Context(), tp)
		r := compatRequest("full", http.MethodGet, "/api/v1/assistant/health/intake", nil, false, true).WithContext(ctx)
		if !Compat(httptest.NewRecorder(), r, func() Projection { return Projection{Authority: AuthorityClaimed} }, tr) {
			t.Fatal("exact route not handled")
		}
		done(http.StatusOK)

		// Prefix {id} route under CLAIMED authority must not leak the real batch id.
		ctx2, done2 := telemetry.Relayed(t.Context(), tp)
		r2 := compatRequest("full", http.MethodGet, "/api/v1/assistant/health/archive/batches/secret-batch-99", nil, false, true).WithContext(ctx2)
		if !Compat(httptest.NewRecorder(), r2, func() Projection { return Projection{Authority: AuthorityClaimed} }, tr) {
			t.Fatal("prefix route not handled")
		}
		done2(http.StatusOK)

		// LEGACY authority passes through untouched (remains relayed.unmatched until downstream names it).
		ctx3, done3 := telemetry.Relayed(t.Context(), tp)
		r3 := compatRequest("full", http.MethodGet, "/api/v1/assistant/health/intake", nil, false, true).WithContext(ctx3)
		if Compat(httptest.NewRecorder(), r3, func() Projection { return Projection{Authority: AuthorityLegacy} }, tr) {
			t.Fatal("legacy route should not be handled")
		}
		done3(http.StatusOK)
	})

	if len(spans) != 3 {
		t.Fatalf("got %d spans, want 3", len(spans))
	}
	want := []string{
		"GET /api/v1/assistant/health/intake",
		"GET /api/v1/assistant/health/archive/batches/{id}",
		"relayed.unmatched",
	}
	for i, w := range want {
		if spans[i].Name != w {
			t.Errorf("span[%d].Name = %q, want %q", i, spans[i].Name, w)
		}
		if strings.Contains(spans[i].Name, "secret-batch-99") {
			t.Errorf("span[%d].Name leaked real id: %q", i, spans[i].Name)
		}
	}
}
