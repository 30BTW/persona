package managercli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extension/hostpressure"
	"github.com/nwverse/persona/server/internal/extension/hostpressure/pressurewire"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// noSampler fails unless no sampler is installed in this process: Current answers a fresh Unavailable.
func noSampler(t *testing.T, when string) {
	t.Helper()
	later := time.Now().Add(time.Hour)
	if c := hostpressure.Current(later); c.SampledAtUnix != later.Unix() || len(c.Reasons) != 1 || c.Reasons[0] != pressurewire.ReasonSamplerUnavailable {
		t.Fatalf("%s: a sampler still runs: %+v", when, c)
	}
}

// A child the install state does not admit exits before it samples: no snapshot file, no sampler.
func TestAssistantChildNotAdmittedWritesNoSnapshot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_ASSISTANT_DEPLOY", "child")
	t.Setenv("PERSONA_ASSISTANT_TOKEN", "")
	t.Setenv(hostpressure.EnvSnapshot, "")
	journal := filepath.Dir(upgrade.InstallStateAt(home).DiagnosticPath())
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(journal, "attempt.json"), []byte(`{"version":999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := runAssistantMain
	t.Cleanup(func() { runAssistantMain = orig })
	runAssistantMain = func(context.Context, update.Build, io.Reader) error {
		t.Error("a child that is not admitted ran the assistant")
		return nil
	}
	if err := Assistant(t.Context(), update.Build{Version: "test"}, nil, nil); !errors.Is(err, upgrade.ErrInstallState) {
		t.Fatalf("not admitted: %v", err)
	}
	if entries, _ := filepath.Glob(filepath.Join(home, pressurewire.SnapshotName+"*")); len(entries) != 0 {
		t.Fatalf("a child that is not admitted wrote %v", entries)
	}
	noSampler(t, "not admitted")
}

// logNotice closes seen once the log has contained want.
type logNotice struct {
	want string
	seen chan struct{}
	mu   sync.Mutex
	buf  bytes.Buffer
	once sync.Once
}

func (w *logNotice) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if strings.Contains(w.buf.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

// An admitted child samples while its assistant runs and has stopped by the time a superseded one stands by.
func TestAssistantChildStandbyStopsSampling(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_ASSISTANT_DEPLOY", "child")
	t.Setenv("PERSONA_ASSISTANT_TOKEN", "jb_child")
	t.Setenv(hostpressure.EnvSnapshot, "")
	notice := &logNotice{want: "standing by until stopped", seen: make(chan struct{})}
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(notice)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	snapshot := filepath.Join(home, pressurewire.SnapshotName)
	orig := runAssistantMain
	t.Cleanup(func() { runAssistantMain = orig })
	runAssistantMain = func(context.Context, update.Build, io.Reader) error {
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		deadline := time.After(5 * time.Second)
		for {
			if _, err := os.Lstat(snapshot); err == nil {
				return bus.ErrSuperseded
			}
			select {
			case <-tick.C:
			case <-deadline:
				t.Error("the admitted child never wrote the snapshot")
				return bus.ErrSuperseded
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Assistant(ctx, update.Build{Version: "test"}, nil, nil) }()
	select {
	case <-notice.seen:
	case err := <-done:
		t.Fatalf("the child returned %v instead of standing by", err)
	case <-time.After(5 * time.Second):
		t.Fatal("never stood by")
	}
	noSampler(t, "standing by")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("after cancel: %v", err)
	}
}
