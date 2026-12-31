package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type workDirTestHost struct {
	Host
	offLimits func(string) error
	scope     func(string) bool
}

func (h workDirTestHost) RealPath(p string) (string, error)     { return filepath.EvalSymlinks(p) }
func (h workDirTestHost) VisiblePath(p string) string           { return p }
func (h workDirTestHost) OffLimits(p string) error              { return h.OffLimitsResolved(p) }
func (h workDirTestHost) OffLimitsResolved(p string) error {
	if h.offLimits != nil {
		return h.offLimits(p)
	}
	return nil
}
func (h workDirTestHost) SessionScopeAllows(p string) bool {
	if h.scope != nil {
		return h.scope(p)
	}
	return true
}
func (h workDirTestHost) GuardAgentDirectory(context.Context, string) error { return nil }
func (h workDirTestHost) HomeSpelling(p string) string                      { return p }

func testRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func TestWorkDirOverrideRoutesManagedDirectories(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	work := filepath.Join(t.TempDir(), "persona-work")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(identity.WorkDirEnv, work)

	host := workDirTestHost{}
	svc := New(&State{}, home, state, nil, false, host)

	// Managed control dirs for task-workspaces and repos move to workDir; others stay in state.
	tw, err := svc.ControlDir("task-workspaces")
	if err != nil {
		t.Fatalf("ControlDir(task-workspaces): %v", err)
	}
	if tw != filepath.Join(work, "task-workspaces") {
		t.Fatalf("task-workspaces=%q, want under %q", tw, work)
	}
	repos, err := svc.ControlDir("repos")
	if err != nil {
		t.Fatalf("ControlDir(repos): %v", err)
	}
	if repos != filepath.Join(work, "repos") {
		t.Fatalf("repos=%q, want under %q", repos, work)
	}
	other, err := svc.ControlDir("other")
	if err != nil {
		t.Fatalf("ControlDir(other): %v", err)
	}
	if !strings.HasPrefix(other, state) {
		t.Fatalf("other control dir=%q, want under state %q", other, state)
	}

	// workspacePathInScope rejects paths inside workDir and stateDir.
	if svc.workspacePathInScope(filepath.Join(work, "repos", "r1"), state) {
		t.Fatal("workspacePathInScope must reject paths inside workDir")
	}
	if svc.workspaceLocalCommonAllowed(filepath.Join(work, "task-workspaces", "stores", "r1.git")) {
		t.Fatal("workspaceLocalCommonAllowed must reject paths inside workDir")
	}

	// PrepareScratch creates under <work>/scratch/<todo_id>.
	res, err := svc.PrepareScratch(context.Background(), host, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_new1"})
	if err != nil {
		t.Fatalf("PrepareScratch: %v", err)
	}
	wantPath := filepath.Join(work, ScratchDirName, "todo_new1")
	if !res.Created || res.Path != wantPath {
		t.Fatalf("got %+v, want path=%q created=true", res, wantPath)
	}
	if _, err := os.Stat(filepath.Join(state, ScratchDirName, "todo_new1")); !os.IsNotExist(err) {
		t.Fatalf("unexpected scratch created under state dir: %v", err)
	}
}

func TestWorkDirLegacyScratchAndReceiptCompatibility(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	work := filepath.Join(t.TempDir(), "persona-work")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	host := workDirTestHost{}

	// 1. Create a legacy scratch workspace before PERSONA_WORK_DIR is set.
	_ = os.Unsetenv(identity.WorkDirEnv)
	_ = os.Unsetenv("JARVIS_WORK_DIR")
	legacySvc := New(&State{}, home, state, nil, false, host)
	legRes, err := legacySvc.PrepareScratch(context.Background(), host, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_legacy1"})
	if err != nil {
		t.Fatalf("legacy PrepareScratch: %v", err)
	}
	if !strings.HasPrefix(legRes.Path, filepath.Join(state, ScratchDirName)) {
		t.Fatalf("legacy path=%q", legRes.Path)
	}

	// 2. Enable PERSONA_WORK_DIR: continuation of todo_legacy1 reuses legacy path; new todo goes to workDir.
	t.Setenv(identity.WorkDirEnv, work)
	svc := New(&State{}, home, state, nil, false, host)
	reused, err := svc.PrepareScratch(context.Background(), host, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_legacy1"})
	if err != nil {
		t.Fatalf("legacy reuse PrepareScratch: %v", err)
	}
	if !reused.Reused || reused.Created || reused.Path != legRes.Path {
		t.Fatalf("expected legacy reuse at %q, got %+v", legRes.Path, reused)
	}

	// 3. GuardBackendDeletion still guards a legacy task-workspaces/stores directory.
	legacyStores := filepath.Join(state, "task-workspaces", managedworkspace.StoreDirectory)
	if err := os.MkdirAll(legacyStores, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := svc.GuardBackendDeletion(filepath.Join(legacyStores, "repo.git")); err == nil {
		t.Fatal("GuardBackendDeletion must continue protecting legacy task-workspaces/stores")
	}

	// 4. Write a legacy receipt and ensure LockBackendReceipt still finds it when workDir is set.
	legacyWSID := "ws-legacy-test"
	legacyKey := taskworkspace.Hash(legacyWSID)
	legacyReceipt := filepath.Join(state, "task-workspaces", legacyKey, "receipt.json")
	if err := os.MkdirAll(filepath.Dir(legacyReceipt), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteReceipt(legacyReceipt, journal{WorkspaceID: legacyWSID, State: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, lock, err := svc.LockBackendReceipt(legacyWSID, "cleanup", "")
	if err != nil {
		t.Fatalf("LockBackendReceipt missed legacy receipt: %v", err)
	}
	lock.Close()
	if e.journal.WorkspaceID != legacyWSID {
		t.Fatalf("unexpected workspace ID %q", e.journal.WorkspaceID)
	}
}

func TestWorkDirFailsClosedOnUnsafeValuesAndLinks(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	host := workDirTestHost{}

	// Relative path rejected by both ControlDir and PrepareScratch.
	t.Setenv(identity.WorkDirEnv, "relative/work")
	svc := New(&State{}, home, state, nil, false, host)
	if _, err := svc.ControlDir("task-workspaces"); err == nil {
		t.Fatal("ControlDir accepted relative PERSONA_WORK_DIR")
	}
	if _, err := svc.PrepareScratch(context.Background(), host, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_bad1"}); testRPCCode(err) != "scratch_path_unsafe" {
		t.Fatalf("PrepareScratch relative workDir: err=%v code=%q", err, testRPCCode(err))
	}

	// OffLimits workDir rejected.
	work := filepath.Join(t.TempDir(), "secret-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(identity.WorkDirEnv, work)
	offHost := workDirTestHost{offLimits: func(p string) error {
		if filepath.Clean(p) == filepath.Clean(work) {
			return errors.New("off limits")
		}
		return nil
	}}
	offSvc := New(&State{}, home, state, nil, false, offHost)
	if _, err := offSvc.ControlDir("repos"); err == nil {
		t.Fatal("ControlDir accepted off-limits PERSONA_WORK_DIR")
	}
	if _, err := offSvc.PrepareScratch(context.Background(), offHost, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_off1"}); testRPCCode(err) != "scratch_path_unsafe" {
		t.Fatalf("PrepareScratch off-limits workDir: err=%v code=%q", err, testRPCCode(err))
	}

	// Windows NTFS junction at scratch target is rejected by CheckManagedContainer / NoLinks.
	if runtime.GOOS == "windows" {
		realWork := filepath.Join(t.TempDir(), "real-work")
		other := filepath.Join(t.TempDir(), "other")
		if err := os.MkdirAll(filepath.Join(realWork, ScratchDirName), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(other, 0o700); err != nil {
			t.Fatal(err)
		}
		junction := filepath.Join(realWork, ScratchDirName, "todo_junc1")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, other).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = os.Remove(junction) })
		t.Setenv(identity.WorkDirEnv, realWork)
		jSvc := New(&State{}, home, state, nil, false, host)
		if _, err := jSvc.PrepareScratch(context.Background(), host, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_junc1"}); testRPCCode(err) != "scratch_path_unsafe" {
			t.Fatalf("PrepareScratch accepted NTFS junction target: err=%v code=%q", err, testRPCCode(err))
		}
	}
}
