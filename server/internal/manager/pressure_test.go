package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extension/hostpressure"
	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
)

// noticeWriter closes seen once the output has contained want.
type noticeWriter struct {
	want string
	seen chan struct{}
	mu   sync.Mutex
	buf  strings.Builder
	once sync.Once
}

func (w *noticeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if strings.Contains(w.buf.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

// waitForFile waits for path to exist, polling (no sleep) for up to five seconds.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("%s was never written", path)
		}
	}
}

// noSamplerRuns fails unless no sampler is installed in this process: Current answers a fresh Unavailable.
func noSamplerRuns(t *testing.T, when string) {
	t.Helper()
	later := time.Now().Add(time.Hour)
	if c := hostpressure.Current(later); c.SampledAtUnix != later.Unix() || len(c.Reasons) != 1 || c.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("%s: a sampler still runs: %+v", when, c)
	}
}

// The service's sampler runs only while its assistant does: a superseded one has stopped it before it stands by, so
// the standby never replaces the snapshot the connected process writes.
func TestBuiltinStandbyStopsSampling(t *testing.T) {
	home := isolate(t)
	t.Setenv(hostpressure.EnvSnapshot, "")
	data := filepath.Join(home, ".persona")
	dir := managerconf.DefaultDir(data)
	if err := managerconf.WriteBinding(data, managerconf.Binding{Hub: "http://127.0.0.1:1", Token: "tok-old"}); err != nil {
		t.Fatal(err)
	}
	origAssist, origRestart, origPoll := runAssistant, restart, revokedPoll
	t.Cleanup(func() { runAssistant, restart, revokedPoll = origAssist, origRestart, origPoll })
	revokedPoll = 15 * time.Millisecond
	restart = nil

	snapshot := filepath.Join(data, pressurewire.SnapshotName)
	runAssistant = func(ctx context.Context, _ update.Build, _ io.Reader, _ assistant.MainHooks) error {
		waitForFile(t, snapshot) // the sampler runs while the assistant does
		return fmt.Errorf("%w: replaced:epoch=7;prev=6;by=other", bus.ErrSuperseded)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &noticeWriter{want: "superseded by a newer bus connection", seen: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- runBuiltinBound(ctx, update.Build{Version: "test"}, out, data, dir, nil, nil) }()
	select {
	case <-out.seen:
	case err := <-done:
		t.Fatalf("runBuiltinBound returned %v instead of standing by", err)
	case <-time.After(5 * time.Second):
		t.Fatal("never stood by")
	}
	noSamplerRuns(t, "standing by")
	if leftovers, _ := filepath.Glob(snapshot + ".tmp-*"); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("after cancel: %v", err)
	}
}

// A start that is refused (not admitted, not bound) never samples, so it writes no snapshot before it exits.
func TestBuiltinRefusedStartWritesNoSnapshot(t *testing.T) {
	refused := errors.New("not admitted")
	for _, c := range []struct {
		name  string
		bound bool
		admit func() error
		run   func(ctx context.Context, data, dir string, admit func() error) error
	}{
		{"not admitted", true, func() error { return refused }, func(ctx context.Context, data, dir string, admit func() error) error {
			return runBuiltinBound(ctx, update.Build{Version: "test"}, io.Discard, data, dir, admit, nil)
		}},
		{"not admitted as a service", true, func() error { return refused }, func(ctx context.Context, _, _ string, admit func() error) error {
			return RunBuiltinWithCutover(ctx, update.Build{Version: "test"}, io.Discard, admit, nil)
		}},
		{"not bound", false, nil, func(ctx context.Context, data, dir string, admit func() error) error {
			return runBuiltinBound(ctx, update.Build{Version: "test"}, io.Discard, data, dir, admit, nil)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := isolate(t)
			t.Setenv(hostpressure.EnvSnapshot, "")
			data := filepath.Join(home, ".persona")
			dir := managerconf.DefaultDir(data)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if c.bound {
				if err := managerconf.WriteBinding(data, managerconf.Binding{Hub: "http://127.0.0.1:1", Token: "tok"}); err != nil {
					t.Fatal(err)
				}
			}
			origAssist := runAssistant
			t.Cleanup(func() { runAssistant = origAssist })
			runAssistant = func(context.Context, update.Build, io.Reader, assistant.MainHooks) error {
				t.Error("a refused start ran the assistant")
				return nil
			}
			err := c.run(t.Context(), data, dir, c.admit)
			var ce ConfigError
			if err == nil || !errors.Is(err, refused) && !errors.As(err, &ce) {
				t.Fatalf("refused start: %v", err)
			}
			entries, _ := filepath.Glob(filepath.Join(data, pressurewire.SnapshotName+"*"))
			if len(entries) != 0 {
				t.Fatalf("a refused start wrote %v", entries)
			}
			noSamplerRuns(t, "after a refused start")
		})
	}
}
