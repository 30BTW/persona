package syncsucc_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

// The test binary is also the extension program these tests run.
func TestMain(m *testing.M) {
	if os.Getenv("SYNCSUCC_TEST_PLUGIN") == "" {
		os.Exit(m.Run())
	}
	if at := os.Getenv("SYNCSUCC_TEST_SPEAKS"); at != "" {
		_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, speaking(at))
		return
	}
	_ = serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{ID: "example", Version: "1.0.0",
		Namespaces: map[string]serve.Handler{"lark_tokens": func(context.Context, string, json.RawMessage) (any, error) {
			return wire.LarkTenantTokenResult{AccessToken: "synthetic", ExpiresIn: 7200}, nil
		}}})
}

// callStarted is a manager whose one extension runs only while something calls or holds it, as the successor does while
// the hub has the sync.
type callStarted struct {
	command string
	proc    *host.Proc
	ctx     context.Context
}

func (r *callStarted) Record(_ context.Context, id string) (extension.Record, bool) {
	return extension.Record{ID: id, Source: extension.SourceBuiltin, Granted: extension.Permissions{Storage: &extension.StoragePermission{}}}, true
}
func (r *callStarted) Proc(string) *host.Proc { return r.proc }
func (r *callStarted) Apply(context.Context, string) error {
	r.proc = host.Start(r.ctx, host.Spec{ID: "example", Name: "Example", RPC: true, OnCall: true, Command: r.command,
		Env: []string{"SYNCSUCC_TEST_PLUGIN=1"}})
	return nil
}
func (r *callStarted) StopRuntime(context.Context, string) error { r.proc.Stop(); return nil }
func (r *callStarted) Backend() syncsucc.Backend                 { return (*db.DB)(nil) }
func (r *callStarted) VerifyToken(context.Context) error         { return nil }

var errMissing = errors.New("no successor")

func newCallStarted(t *testing.T, command string) *callStarted {
	ctx, cancel := context.WithCancel(context.Background())
	r := &callStarted{command: command, ctx: ctx}
	t.Cleanup(func() {
		cancel()
		if r.proc != nil {
			r.proc.Stop()
		}
	})
	return r
}

// Nothing else starts the program while the hub has the connector, so Start does and waits until it is ready.
func TestStartRunsAProgramThatOnlyCallsStart(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := newCallStarted(t, self)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	records, err := syncsucc.New(r, "example", errMissing).Start(ctx)
	if err != nil || records == nil {
		t.Fatalf("start: %v", err)
	}
}

// A program that does not come up is an answer, not a minute's wait; one that does not run has no records.
func TestStartSaysWhenTheProgramFails(t *testing.T) {
	r := newCallStarted(t, "/nonexistent/program")
	s := syncsucc.New(r, "example", errMissing)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := s.Start(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("start: %v (%v)", err, ctx.Err())
	}
	if _, err := s.Records(ctx); !errors.Is(err, errMissing) {
		t.Fatalf("records of a stopped program: %v", err)
	}
}
