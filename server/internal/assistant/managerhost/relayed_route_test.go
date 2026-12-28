package managerhost

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	gproto "google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

func TestServeRelayedHTTPNamesPlainServeMuxRoute(t *testing.T) {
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

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/items/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	hubSide, mgrSide := net.Pipe()
	defer hubSide.Close()
	defer mgrSide.Close()
	hub, mgr := rpc.New("hub", hubSide), rpc.New("mgr", mgrSide)
	mgr.AcceptTrace = true
	mgr.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
		var p assistantwire.HTTPRequest
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return ServeRelayedHTTP(ctx, mux, p, nil, nil)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = hub.Serve(ctx, hubSide) }()
	go func() { _ = mgr.Serve(ctx, mgrSide) }()

	var resp assistantwire.HTTPResponse
	callCtx := rpc.WithTrace(ctx, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if err := hub.Call(callCtx, "http.request", assistantwire.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/items/secret-item-42",
	}, &resp); err != nil || resp.Status != http.StatusOK {
		t.Fatalf("ServeRelayedHTTP = (%d, %v)", resp.Status, err)
	}
	run.Stop()

	mu.Lock()
	defer mu.Unlock()
	if len(spans) != 1 || spans[0].Name != "GET /api/v1/items/{id}" || strings.Contains(spans[0].Name, "secret-item-42") {
		t.Fatalf("spans = %v, want single static route span", spans)
	}
}
