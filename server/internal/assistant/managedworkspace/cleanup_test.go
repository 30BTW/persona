package managedworkspace

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestScheduledBackendWorkspaceCleanupResumesPartialReceipt(t *testing.T) {
	ctx := t.Context()
	var receipt taskworkspace.Record
	var removalAttempts []string
	c, store := workspaceFixture(t, func(_ context.Context, machine, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case taskworkspace.MethodPrefix + "prepare":
			receipt = readyReceipt(req)
		case taskworkspace.MethodPrefix + "inspect":
			// Inspect checks Git only in worktrees that are still present.
			// The Node clears the last RPC error and reports its saved progress.
			obs := receipt
			obs.IdleChecked = req.CheckIdle
			obs.Error = nil
			obs.Repositories = slices.Clone(receipt.Repositories)
			for i := range obs.Repositories {
				if !obs.Repositories[i].Removed {
					obs.Repositories[i].Error = nil
				}
			}
			return obs, nil
		case taskworkspace.MethodPrefix + "cleanup":
			if req.OperationID != receipt.OperationID || req.WorkspaceID != receipt.WorkspaceID || req.Plan.Digest != receipt.Plan.Digest ||
				machine != receipt.Plan.Source.MachineID || req.Force || req.DeleteBranch {
				t.Fatalf("cleanup changed the receipt identity or deletion options: %+v", req)
			}
			firstPass := receipt.Cleanup == nil
			receipt.Cleanup = &taskworkspace.CleanupResult{}
			for i := range receipt.Repositories {
				repo := &receipt.Repositories[i]
				if !repo.Removed {
					removalAttempts = append(removalAttempts, repo.RepoID)
					if i == 1 && firstPass {
						receipt.State = "failed"
						receipt.Error = taskworkspace.Failure("cleanup_failed", "cleanup", req.OperationID, repo.RepoID, repo.Path)
						repo.Error = receipt.Error
						return receipt, nil
					}
					repo.Removed = true
					repo.Error = nil
				}
				receipt.Cleanup.RetainedPaths = append(receipt.Cleanup.RetainedPaths, repo.CommonDir)
			}
			receipt.State, receipt.Error, receipt.Cleanup.Removed = "removed", nil, true
		default:
			t.Fatalf("unexpected Node request %s", method)
		}
		return receipt, nil
	})
	in := NewNamingRequest("op_cleanup_retry", "box", repositorywire.LayoutContainer, []string{"web", "api"}, nil)
	ready, err := c.PrepareIntent(ctx, testTodoID, in)
	if err != nil || ready.State != "ready" || len(ready.Repositories) != 2 {
		t.Fatalf("prepare = %+v, %v", ready, err)
	}
	cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
	var closed string
	if err := store.QueryRow(ctx, "UPDATE todos SET done_at=$1 WHERE id=$2 RETURNING id", cutoff.Add(-time.Hour), testTodoID).Scan(&closed); err != nil {
		t.Fatal(err)
	}
	pass := func() (*taskworkspace.Record, error) {
		heads, err := store.ExpiredWorkspaceHeads(ctx, ready.Plan.Source.Manager, cutoff)
		if err != nil || heads[testTodoID] != ready.OperationID {
			t.Fatalf("expired heads = %v, %v; want %s", heads, err, ready.OperationID)
		}
		return c.Cleanup(ctx, testTodoID, heads[testTodoID], false, false, cutoff)
	}
	partial, err := pass()
	if err != nil || partial.Error == nil || partial.Error.Code != "cleanup_failed" || partial.Cleanup == nil || partial.Cleanup.Removed ||
		!partial.Repositories[0].Removed || partial.Repositories[1].Removed {
		t.Fatalf("first pass = %+v, %v; want partial removal", partial, err)
	}
	if _, err := c.inspectCrossHostWorkspace(ctx, ready); err == nil {
		t.Fatal("a partial Node receipt was accepted for cross-machine continuation")
	}
	removed, err := pass()
	if err != nil || removed.State != "removed" || removed.Error != nil || removed.Cleanup == nil || !removed.Cleanup.Removed ||
		!removed.Repositories[0].Removed || !removed.Repositories[1].Removed {
		t.Fatalf("second pass = %+v, %v; want completed removal", removed, err)
	}
	first, second := ready.Repositories[0].RepoID, ready.Repositories[1].RepoID
	if !slices.Equal(removalAttempts, []string{first, second, second}) {
		t.Fatalf("removal attempts = %v; want [%s %s %s]", removalAttempts, first, second, second)
	}
}
