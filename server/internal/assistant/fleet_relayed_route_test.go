//go:build !assistant_shard || assistant_fleet

package assistant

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

func TestFleetHandlerNamesRelayedRoutes(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ft := newFleetTestNoStore(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telemetry.RelayedRoute(r.Context(), "GET /api/v1/todos")
		w.WriteHeader(http.StatusOK)
	})
	h := ft.s.fleetHandler(next)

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

	cases := []struct {
		method string
		path   string
		want   string
	}{
		{http.MethodPost, "/api/v1/sessions/mac/secret-sid-789/seen", "POST /api/v1/sessions/{mid}/{sid}/seen"},
		{http.MethodPost, "/api/v1/interactions/secret-ix-789/seen", "POST /api/v1/interactions/{id}/seen"},
		{http.MethodGet, "/api/v1/todos", "GET /api/v1/todos"},
	}
	for _, tc := range cases {
		ctx, done := telemetry.Relayed(t.Context(), tp)
		req := httptest.NewRequest(tc.method, tc.path, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		done(rec.Code)
	}
	run.Stop()

	mu.Lock()
	defer mu.Unlock()
	if len(spans) != len(cases) {
		t.Fatalf("got %d spans, want %d", len(spans), len(cases))
	}
	for i, tc := range cases {
		if spans[i].Name != tc.want {
			t.Errorf("%s %s: span name = %q, want %q", tc.method, tc.path, spans[i].Name, tc.want)
		}
		if strings.Contains(spans[i].Name, "secret-sid-789") || strings.Contains(spans[i].Name, "secret-ix-789") {
			t.Errorf("%s %s: span name leaked real id: %q", tc.method, tc.path, spans[i].Name)
		}
	}
}
