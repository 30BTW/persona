package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestNodeRPCErrorDoesNotLeakHostPaths drives a real filesystem failure (state directory
// created beneath a regular file) through the RPC handler and asserts no host path is returned.
func TestNodeRPCErrorDoesNotLeakHostPaths(t *testing.T) {
	home := t.TempDir()
	blocker := filepath.Join(home, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	dataDir := filepath.Join(blocker, "state-data")
	w := newNodeWorker(home, dataDir, configSpec{})

	_, err := w.rpc(context.Background(), "sync", []byte(`{}`))
	if err == nil {
		t.Fatalf("expected scan failure for uncreatable state path")
	}
	msg := err.Error()
	for _, leaked := range []string{home, blocker, dataDir, "not-a-directory"} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("RPC error leaks path component %q: %s", leaked, msg)
		}
	}
	if !strings.Contains(msg, "local scan failed") {
		t.Fatalf("expected sanitized operation prefix, got %q", msg)
	}
}

func TestSanitizeNodeErrorStripsWrappedPathErrors(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "secret", "state.gob")
	absErr := fmt.Errorf("save: %w", &os.PathError{Op: "rename", Path: abs, Err: errors.New("permission denied")})
	got := sanitizeNodeError(absErr)
	if got == nil || strings.Contains(got.Error(), abs) || strings.Contains(got.Error(), "secret") {
		t.Fatalf("absolute path leaked: %v", got)
	}
	if !strings.Contains(got.Error(), "permission denied") {
		t.Fatalf("expected safe errno reason, got %v", got)
	}

	relErr := &os.LinkError{Op: "rename", Old: "relative/trace.jsonl", New: "relative/state.gob", Err: errors.New("no such file or directory")}
	got = sanitizeNodeError(relErr)
	if strings.Contains(got.Error(), "relative/") || strings.Contains(got.Error(), "trace.jsonl") {
		t.Fatalf("relative path leaked: %v", got)
	}

	// Unknown errors must not be echoed verbatim because their text may contain a path.
	got = sanitizeNodeError(errors.New("/home/user/.codex/secret.jsonl: malformed"))
	if got.Error() != "local scan failed" {
		t.Fatalf("unexpected fallback: %v", got)
	}
}

func TestNodeWorkerSyncBusyRefusesWrongTimezoneCachedSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 30, 0, 0, time.UTC)
	home := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "node-busy")
	writeCodexSample(t, home, "2026-12-27T01:00:00Z", "s-busy", "gpt-busy", "high", 100, 10, 400)

	w := newNodeWorker(home, dataDir, configSpec{Timezone: "UTC"})
	w.now = func() time.Time { return now }

	res1, err := w.rpc(context.Background(), "sync", []byte(`{"timezone":"UTC"}`))
	if err != nil {
		t.Fatalf("initial UTC sync: %v", err)
	}
	snap1 := res1.(*Snapshot)
	if snap1.Zone != "UTC" || snap1.Today != "2026-12-27" || len(snap1.Rows) != 1 {
		t.Fatalf("unexpected initial snapshot: %+v", snap1)
	}

	lockFile, err := acquireScanLock(w.stateDir)
	if err != nil {
		t.Fatalf("acquire external scan lock: %v", err)
	}
	defer releaseScanLock(lockFile)

	resDiff, err := w.rpc(context.Background(), "sync", []byte(`{"timezone":"UTC-08:00"}`))
	if !errors.Is(err, ErrScanBusy) {
		t.Fatalf("vitals.sync with different timezone under lock = (%+v, %v), want ErrScanBusy", resDiff, err)
	}

	resSame, err := w.rpc(context.Background(), "sync", []byte(`{"timezone":"UTC"}`))
	if err != nil {
		t.Fatalf("vitals.sync with matching timezone under lock: %v", err)
	}
	snapSame := resSame.(*Snapshot)
	if snapSame.Zone != "UTC" || snapSame.Today != "2026-12-27" || len(snapSame.Rows) != 1 {
		t.Fatalf("unexpected same-zone cached snapshot: %+v", snapSame)
	}
	snapSame.Rows[0].Model = "mutated-by-caller"
	if w.lastSnap.Rows[0].Model == "mutated-by-caller" {
		t.Fatalf("cached snapshot returned aliased Rows slice to caller")
	}
}

func TestNodeWorkerRPCStrictValidationAndA6Compatibility(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	w := newNodeWorker(t.TempDir(), filepath.Join(t.TempDir(), "node-rpc"), configSpec{Timezone: "UTC"})
	w.now = func() time.Time { return now }

	_, err := w.rpc(context.Background(), "bogus", json.RawMessage(`{not-json`))
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unknown method error = %v, want unknown_method", err)
	}

	invalidParams := []struct {
		name string
		raw  []byte
	}{
		{"invalid utf-8", []byte("{\"timezone\":\"\xff\"}")},
		{"lone high surrogate", []byte(`{"timezone":"UTC\uD800"}`)},
		{"lone low surrogate", []byte(`{"timezone":"\uDC00"}`)},
		{"duplicate key", []byte(`{"timezone":"UTC","timezone":"UTC+08:00"}`)},
		{"wrong case collision", []byte(`{"timezone":"UTC","Timezone":"UTC+08:00"}`)},
		{"array", []byte(`[]`)},
		{"trailing json", []byte(`{} {}`)},
		{"oversized", []byte(`{"timezone":"` + strings.Repeat("a", maxToolArgsBytes+1) + `"}`)},
		{"wrong type", []byte(`{"budget_mib":"fast"}`)},
	}
	for _, tc := range invalidParams {
		_, err := w.rpc(context.Background(), "sync", tc.raw)
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("node rpc(%s): error = %v, want invalid_params", tc.name, err)
		}
	}

	res, err := w.rpc(context.Background(), "sync", []byte(`{"timezone":"UTC","future_flag":true,"future_obj":{"v":1}}`))
	if err != nil {
		t.Fatalf("node rpc with additive future fields failed (A6 violation): %v", err)
	}
	if snap := res.(*Snapshot); snap.Zone != "UTC" {
		t.Fatalf("unexpected zone %q", snap.Zone)
	}
}
