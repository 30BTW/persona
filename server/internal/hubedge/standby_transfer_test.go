//go:build linux || darwin

package hubedge

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestStandbyTransferProofLifetime(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	if err := os.Mkdir(run, 0700); err != nil {
		t.Fatal(err)
	}
	pid := os.Getppid()
	active, err := json.Marshal(map[string]any{"PID": pid, "Start": osproc.Identify(pid).Start})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "slot-active"), active, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		proofs, err := filepath.Glob(filepath.Join(run, "slot-offer-*"))
		if err != nil || len(proofs) != want {
			t.Fatalf("want %d proofs, got %v, %v", want, proofs, err)
		}
	}
	s := &Slot{out: &lineWriter{w: io.Discard}, activate: make(chan struct{}), released: make(chan struct{})}
	close(s.released)
	if err := s.CheckedStandby(t.Context(), dir); err != ErrReleased {
		t.Fatalf("abandon: %v", err)
	}
	check(0)
	s.released = make(chan struct{})
	close(s.activate)
	if err := s.CheckedStandby(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	_, stop := s.ServingContext(t.Context(), dir, "")
	check(1)
	stop()
	check(0)
}
