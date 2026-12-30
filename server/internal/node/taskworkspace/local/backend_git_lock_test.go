//go:build linux || darwin

package local

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type gitLockHost struct {
	testHost
	entered chan struct{}
	release chan struct{}
	cwd     string
}

func (h *gitLockHost) GitCall(_ context.Context, _ string, raw json.RawMessage) (any, error) {
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	h.cwd, _ = in["cwd"].(string)
	close(h.entered)
	<-h.release
	return map[string]any{"ok": true}, nil
}

// The workspace lock BackendGit takes stays held for the whole Git call, and a call naming another repository cannot
// enter while the first Git operation runs.
func TestBackendGitCannotChangeRepoWhileLocked(t *testing.T) {
	s, _, ready, req := reclaimLocalFixture(t)
	repo := ready.Repositories[0]
	host := &gitLockHost{entered: make(chan struct{}), release: make(chan struct{})}
	s.host = host

	args, err := json.Marshal(map[string]any{
		"backend_workspace_id": req.WorkspaceID,
		"repo_id":              repo.RepoID,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.BackendGit(context.Background(), "status", args)
		done <- err
	}()
	<-host.entered

	control, err := s.ControlDir("task-workspaces")
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(control, "workspace-"+taskworkspace.Hash(req.WorkspaceID)+".lock")
	if f, err := link.LockFileHandle(lockPath, false); err == nil {
		_ = f.Close()
		t.Fatal("the workspace lock was not held while GitCall ran")
	}

	other, err := json.Marshal(map[string]any{
		"backend_workspace_id": req.WorkspaceID,
		"repo_id":              "another-repo",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.BackendGit(context.Background(), "status", other)
	var problem *taskworkspace.Problem
	if !errors.As(err, &problem) || problem.Code != "operation_busy" {
		t.Fatalf("a second repository changed the locked workspace: %v", err)
	}

	close(host.release)
	if err := <-done; err != nil {
		t.Fatalf("backend git failed: %v", err)
	}
	if host.cwd != repo.Path {
		t.Fatalf("GitCall cwd = %q, want %q", host.cwd, repo.Path)
	}
}
