package serve

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/github"
	"github.com/nwverse/persona-extensions/extensions/github/internal/proto"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type mcallStub struct {
	name    string
	err     error
	until   time.Time
	message string
}

func (m *mcallStub) ID() string   { return "github" }
func (m *mcallStub) Name() string { return "GitHub" }
func (m *mcallStub) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapTools}}
}
func (m *mcallStub) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (m *mcallStub) Tools() []proto.Tool {
	return []proto.Tool{{Name: github.SnapshotTool}}
}
func (m *mcallStub) Call(_ context.Context, name string, _ json.RawMessage) (string, error) {
	m.name = name
	if m.err != nil {
		return "", m.err
	}
	return "snapshot", nil
}
func (m *mcallStub) RateLimit() (time.Time, string) { return m.until, m.message }

func callTool(t *testing.T, s *server, name string) (any, error) {
	t.Helper()
	return s.handle(context.Background(), MCall, json.RawMessage(`{"name":"`+name+`"}`))
}

// A failed snapshot while the connector is limited answers with the protocol rate-limit code and retry_after,
// using the same sentence Status shows.
func TestMCallSnapshotRateLimitCodeAndRetryAfter(t *testing.T) {
	stub := &mcallStub{err: errors.New("GitHub rate limit low"), until: time.Now().Add(180 * time.Second), message: "limited"}
	s := &server{c: stub}
	_, err := callTool(t, s, github.SnapshotTool)
	if err == nil {
		t.Fatal("expected the snapshot error")
	}
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != wire.ConnectorErrorCodeRateLimited {
		t.Fatalf("want rate_limited ext.Error, got %v", err)
	}
	var data struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(coded.Data, &data); err != nil || data.RetryAfter < 120 || data.RetryAfter > 240 {
		t.Fatalf("retry_after=%v data=%s err=%v", data.RetryAfter, coded.Data, err)
	}
	if coded.Message != "limited" {
		t.Fatalf("message=%q, want the existing rate-limit sentence", coded.Message)
	}
}

// Other read tools keep their raw errors even while the connector is limited.
func TestMCallOtherToolsAreNotRewrapped(t *testing.T) {
	stub := &mcallStub{err: errors.New("boom"), until: time.Now().Add(time.Minute)}
	s := &server{c: stub}
	_, err := callTool(t, s, "github_read")
	var coded *ext.Error
	if errors.As(err, &coded) {
		t.Fatalf("other tool error was wrapped: %v", err)
	}
}

// A snapshot failure outside an active window keeps the original error (no code, no retry_after).
func TestMCallSnapshotFailureWithoutWindowStaysRaw(t *testing.T) {
	stub := &mcallStub{err: errors.New("boom")}
	s := &server{c: stub}
	_, err := callTool(t, s, github.SnapshotTool)
	var coded *ext.Error
	if errors.As(err, &coded) {
		t.Fatalf("unlimited failure was wrapped: %v", err)
	}
}

func TestMCallSnapshotSuccess(t *testing.T) {
	stub := &mcallStub{}
	s := &server{c: stub}
	out, err := callTool(t, s, github.SnapshotTool)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(CallResult).Text; got != "snapshot" {
		t.Fatalf("text=%q", got)
	}
}
