package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/nodeproto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type workDirTestHost struct {
	Host
	offLimits func(string) error
	scope     func(string) bool
}

func (h workDirTestHost) RealPath(p string) (string, error) { return filepath.EvalSymlinks(p) }
func (h workDirTestHost) VisiblePath(p string) string       { return p }
func (h workDirTestHost) OffLimits(p string) error          { return h.OffLimitsResolved(p) }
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
func (h workDirTestHost) AgentRunningIn(string) (string, string, bool)      { return "", "", false }
func (h workDirTestHost) WorkspaceTerminalIn(string) bool                   { return false }
func (h workDirTestHost) ProcessBusy(context.Context, string) (bool, error) { return false, nil }

func testRPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return real
}

func TestWorkDirOverrideRoutesManagedDirectories(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	work := filepath.Join(realTempDir(t), "persona-work")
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
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	work := filepath.Join(realTempDir(t), "persona-work")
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

func TestWorkDirLegacyWholeTreePinCleanupAndSharedLock(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	work := filepath.Join(realTempDir(t), "persona-work")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	host := workDirTestHost{}
	t.Setenv(identity.WorkDirEnv, work)

	// Prepare a valid legacy plan and non-empty legacy task-workspaces dir with a ready receipt.
	repo := initLocalTestRepo(t, "main")
	legacySvc := New(&State{}, home, state, nil, false, host)
	rawSrc, err := json.Marshal(taskworkspace.LocalSourceRequest{Cwd: repo})
	if err != nil {
		t.Fatal(err)
	}
	srcRes, err := legacySvc.WorkspaceLocalSource(context.Background(), rawSrc)
	if err != nil {
		t.Fatal(err)
	}
	src := srcRes.(taskworkspace.LocalSource)
	if src.Error != "" || src.Repository == nil {
		t.Fatalf("local source = %+v", src)
	}
	snap, err := repository.LocalSnapshot("example", "todo_leg1", *src.Repository)
	if err != nil {
		t.Fatal(err)
	}
	source := workspacenaming.Source{
		Manager: "example", TodoID: "todo_leg1", MachineID: "node_example", Title: "Legacy cleanup",
		PlannedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Timezone: "UTC",
		Rules: workspacenaming.Defaults(), Layout: repository.LayoutRoot, Repositories: snap,
	}
	// Resolve using legacy service (workDir not yet active).
	preview := legacySvc.ResolveWorkspacePlan(source)
	if preview.Plan == nil {
		t.Fatalf("ResolveWorkspacePlan failed: %+v", preview)
	}
	plan := *preview.Plan
	wsID := "ws_legacy_cleanup_1"
	opID := "op_legacy_cleanup_1"
	key := taskworkspace.Hash(wsID)
	legacyTW := filepath.Join(state, "task-workspaces")
	receiptPath := filepath.Join(legacyTW, key, "receipt.json")
	if err := os.MkdirAll(filepath.Dir(receiptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	j := journal{
		Record: taskworkspace.Record{
			SchemaVersion:   1,
			WorkspaceID:     wsID,
			OperationID:     opID,
			NodeOperationID: opID,
			Plan:            plan,
			InputDigest:     taskworkspace.InputKey(plan),
			State:           "ready",
			Repositories:    []taskworkspace.Instance{},
			Uses:            []string{},
		},
		Identities: map[string]string{},
		Tombstones: []string{},
	}
	if err := WriteReceipt(receiptPath, j); err != nil {
		t.Fatal(err)
	}

	// Startup-pinned service keeps task-workspaces on legacy state dir while empty repos moves to workDir.
	svc := New(&State{}, home, state, nil, false, host).WithWorkDirResolved(work, nil, true, false)

	// 1. Fresh repos dir (absent in legacy state) goes to workDir.
	reposDir, err := svc.ControlDir("repos")
	if err != nil {
		t.Fatalf("ControlDir(repos): %v", err)
	}
	if reposDir != filepath.Join(work, "repos") {
		t.Fatalf("fresh repos=%q, want under %q", reposDir, work)
	}

	// 2. Legacy task-workspaces dir stays pinned to state dir; LockBackendReceipt and Execute share the same lock file.
	twDir, err := svc.ControlDir("task-workspaces")
	if err != nil {
		t.Fatalf("ControlDir(task-workspaces): %v", err)
	}
	if twDir != legacyTW {
		t.Fatalf("pinned task-workspaces=%q, want legacy %q", twDir, legacyTW)
	}
	heldLock, err := link.LockFileHandle(filepath.Join(twDir, "workspace-"+key+".lock"), false)
	if err != nil {
		t.Fatalf("acquire executor lock: %v", err)
	}
	if _, _, err := svc.LockBackendReceipt(wsID, "resume", ""); err == nil {
		heldLock.Close()
		t.Fatal("LockBackendReceipt must fail with operation_busy while executor holds lock")
	} else {
		var p *taskworkspace.Problem
		if !errors.As(err, &p) || p.Code != "operation_busy" {
			heldLock.Close()
			t.Fatalf("expected operation_busy, got %v", err)
		}
	}
	heldLock.Close()

	// 3. cleanup executes against the pinned legacy receipt and marks it removed.
	params, err := jsonRaw(taskworkspace.Request{
		WorkspaceID: wsID,
		OperationID: opID,
		Plan:        plan,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.Execute(context.Background(), "cleanup", params, nil)
	if err != nil {
		t.Fatalf("Execute(cleanup): %v", err)
	}
	rec, ok := out.(taskworkspace.Record)
	if !ok {
		t.Fatalf("unexpected Execute result type %T", out)
	}
	if rec.Error != nil || rec.State != "removed" {
		t.Fatalf("cleanup record=%+v, want state=removed error=nil", rec)
	}
	if _, err := os.Stat(filepath.Join(work, "task-workspaces", key)); !os.IsNotExist(err) {
		t.Fatalf("cleanup must not split state into workDir: %v", err)
	}
}

func jsonRaw(v any) ([]byte, error) {
	return json.Marshal(v)
}

func TestWorkDirFailsClosedOnUnsafeValuesAndLinks(t *testing.T) {
	home := realTempDir(t)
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
	work := filepath.Join(realTempDir(t), "secret-work")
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
		realWork := filepath.Join(realTempDir(t), "real-work")
		other := filepath.Join(realTempDir(t), "other")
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
