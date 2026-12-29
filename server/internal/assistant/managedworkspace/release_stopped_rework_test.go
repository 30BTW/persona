package managedworkspace

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func TestComponentReleaseStoppedUsesReworkWindowsAndLiveSafety(t *testing.T) {
	const (
		todoID    = "todo_ea038e7951b00201"
		opID      = "op_7b22f5c8ab779294bcbc7daf"
		machine   = "windows-local"
		sessionID = "01a2bbe9-30c8-7b41-b420-f5206d8896b7"
		oldUse    = "launch_impl_stage_0"
		keepUse   = "launch_rework_stage_0"
		winRoot   = `E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`
	)

	base := platformtest.NewBase(t)
	h := workspaceTestHost{FakeBase: base}
	plan := workspacenaming.Plan{
		RootPath: winRoot,
		Source: workspacenaming.Source{
			Manager:   h.ManagerIdentity(),
			TodoID:    todoID,
			MachineID: machine,
			Layout:    repositorywire.LayoutRoot,
			Repositories: repositorywire.PreparationSnapshot{
				Repositories: []repositorywire.PreparationRepository{{
					RepoID:       "local",
					RequestedRef: repositorywire.RequestedRef{Kind: "branch", Value: "main"},
					Local:        &repositorywire.LocalCheckout{CommonDir: `E:\AI_Data\repo\.git`, Commit: strings.Repeat("a", 40)},
				}},
			},
		},
		Repositories: []workspacenaming.RepositoryPlan{{
			RepoID: "local", RelativePath: ".", AbsolutePath: winRoot, TaskBranch: "fix/46158",
		}},
	}
	rec := taskworkspace.Record{
		SchemaVersion:   1,
		WorkspaceID:     "ws_" + todoID,
		OperationID:     opID,
		NodeOperationID: opID,
		Plan:            plan,
		InputDigest:     taskworkspace.InputKey(plan),
		State:           "ready",
		Uses:            []string{oldUse, keepUse},
		Launch:          &taskworkspace.Launch{UseID: oldUse, SessionID: sessionID, TaskDispatch: true},
		Revision:        2,
	}
	store := &memoryWorkspaceStore{Store: base.Store(), plan: plan, record: &rec}
	base.SetStore(store)

	liveHolder := true
	var released []string
	base.HandleCalls(func(_ context.Context, _ string, method string, params any) (any, error) {
		switch method {
		case taskworkspace.MethodPrefix + "inspect":
			return *store.record, nil
		case taskworkspace.MethodPrefix + "release":
			req, _ := params.(taskworkspace.Request)
			if liveHolder {
				obs := *store.record
				obs.Error = taskworkspace.FailureReason("worktree_in_use", "release", opID, "", winRoot,
					fmt.Errorf("agent %s still holds workspace %s", sessionID, winRoot))
				return obs, nil
			}
			released = append(released, req.UseID)
			obs := *store.record
			obs.Launch = nil
			obs.Uses = slices.DeleteFunc(slices.Clone(obs.Uses), func(u string) bool { return u == req.UseID })
			return obs, nil
		default:
			return nil, fmt.Errorf("unexpected method %s", method)
		}
	})

	comp := New(h)

	// 1. Live holder must stay strictly blocked with the full owner/op/path diagnostic.
	err := comp.ReleaseStoppedUses(t.Context(), &rec, keepUse, true)
	if err == nil {
		t.Fatal("live holder released workspace")
	}
	for _, want := range []string{"task_workspace_worktree_in_use", sessionID, machine + "/" + sessionID, opID, winRoot} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("live refusal = %q, missing %q", err.Error(), want)
		}
	}

	// 2. Once the prior stopped launch releases on the node, ReleaseStoppedUses clears oldUse
	// while keeping keepUse untouched.
	liveHolder = false
	if err := comp.ReleaseStoppedUses(t.Context(), &rec, keepUse, true); err != nil {
		t.Fatalf("stopped launch release failed: %v", err)
	}
	if !slices.Equal(released, []string{oldUse}) {
		t.Fatalf("released uses = %v, want [%s]", released, oldUse)
	}
}
