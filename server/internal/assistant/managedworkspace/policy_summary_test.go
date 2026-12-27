package managedworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
)

type noopMirrors struct{}

func (noopMirrors) StorageInventory(context.Context, *proto.MachineGitStorageReport) {}
func (noopMirrors) RemoveStorageMirror(context.Context, string, repositorywire.StorageTarget, repositorywire.RepoMirrorRemovalOutcome, time.Time) repositorywire.StorageRemoval {
	return repositorywire.StorageRemoval{}
}

type usageBlockingHost struct {
	workspaceTestHost
	blocked map[string]string
}

func (h usageBlockingHost) OwnedWorktreeBlocked(_ context.Context, machine, path, ignoreSession string) string {
	return h.blocked[machine+"|"+path+"|"+ignoreSession]
}

func TestPolicyEditAndIncludesMerged(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	st := &platformtest.MemStore{}
	base := platformtest.NewBase(t)
	base.SetStore(st)
	c := New(workspaceTestHost{FakeBase: base})

	ret, onPR, onArchive := c.ReclaimPolicy(ctx)
	if ret != "24h" || onPR || onArchive {
		t.Fatalf("default policy = (%q, %t, %t), want (24h, false, false)", ret, onPR, onArchive)
	}

	on := true
	saved, err := c.PolicyEdit(ctx, st, taskworkspace.PolicyPatch{ReclaimOnPRMerged: &on, ReclaimOnArchive: &on}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, saved); err != nil {
		t.Fatal(err)
	}
	ret, onPR, onArchive = c.ReclaimPolicy(ctx)
	if ret != "24h" || !onPR || !onArchive {
		t.Fatalf("updated policy = (%q, %t, %t), want (24h, true, true)", ret, onPR, onArchive)
	}

	// Retention override keeps boolean switches intact.
	r72 := taskworkspace.Retention("72h")
	saved2, err := c.PolicyEdit(ctx, st, taskworkspace.PolicyPatch{Retention: &r72}, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if saved2.Override != "72h" || !saved2.ReclaimOnPRMerged || !saved2.ReclaimOnArchive {
		t.Fatalf("retention edit dropped switches: %+v", saved2)
	}

	// IncludesMerged skips the 24h wait window only when PR merge proof is verified and retention is enabled.
	window := taskworkspace.ReclaimWindow{
		Setting: saved,
		Cutoff:  now.Add(-24 * time.Hour),
		Now:     now.Add(10 * time.Minute),
	}
	recentClose := now.Add(5 * time.Minute)
	if window.Includes(recentClose) {
		t.Fatal("recent closure should not pass standard 24h cutoff")
	}
	if !window.IncludesMerged(recentClose, true) {
		t.Fatal("recent merged closure should bypass grace window when reclaim_on_pr_merged is enabled")
	}
	if window.IncludesMerged(recentClose, false) {
		t.Fatal("unmerged closure must not bypass grace window")
	}
	if window.IncludesMerged(now.Add(-time.Minute), true) {
		t.Fatal("pre-activation closure must stay excluded even with merge proof")
	}
	windowOff := taskworkspace.ReclaimWindow{
		Setting: saved,
		Cutoff:  time.Time{}, // retention=off
		Now:     now.Add(10 * time.Minute),
	}
	if windowOff.IncludesMerged(recentClose, true) {
		t.Fatal("retention=off must never reclaim even with merge proof")
	}
}

func TestReclaimArchivedSessionWorktreeRespectsPolicyAndOccupancy(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	st := &platformtest.MemStore{}
	base := platformtest.NewBase(t)
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "box", Reachable: true})

	var calls int
	base.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		if method != repositorywire.MethodReclaimOwnedWorktree {
			t.Fatalf("unexpected RPC %s", method)
		}
		calls++
		req := params.(repositorywire.ReclaimOwnedWorktreeRequest)
		if req.Path != "/home/example/.herdr/worktrees/app/feat-a" {
			t.Fatalf("unexpected path: %+v", req)
		}
		return repositorywire.StorageRemoval{
			ResourceID: repositorywire.StorageResourceID(strings.Repeat("a", 64)),
			Kind:       repositorywire.StorageOwnedWorktree,
			Removed:    true,
		}, nil
	})
	host := usageBlockingHost{
		workspaceTestHost: workspaceTestHost{FakeBase: base},
		blocked:           map[string]string{},
	}
	c := New(host)

	// Disabled by default -> no node call.
	if reason, removed := c.ReclaimArchivedSessionWorktree(ctx, "box", "sess_1", "/home/example/.herdr/worktrees/app/feat-a"); removed || reason != "policy_disabled" || calls != 0 {
		t.Fatalf("disabled policy: reason=%q removed=%t calls=%d", reason, removed, calls)
	}

	on := true
	saved, err := c.PolicyEdit(ctx, st, taskworkspace.PolicyPatch{ReclaimOnArchive: &on}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, saved); err != nil {
		t.Fatal(err)
	}

	// Blocked by open to-do or another session -> skipped without node call.
	host.blocked["box|/home/example/.herdr/worktrees/app/feat-a|sess_1"] = "task_open"
	if reason, removed := c.ReclaimArchivedSessionWorktree(ctx, "box", "sess_1", "/home/example/.herdr/worktrees/app/feat-a"); removed || reason != "task_open" || calls != 0 {
		t.Fatalf("blocked worktree: reason=%q removed=%t calls=%d", reason, removed, calls)
	}

	// Unblocked -> node RPC executes and removes cleanly.
	delete(host.blocked, "box|/home/example/.herdr/worktrees/app/feat-a|sess_1")
	if reason, removed := c.ReclaimArchivedSessionWorktree(ctx, "box", "sess_1", "/home/example/.herdr/worktrees/app/feat-a"); !removed || reason != "" || calls != 1 {
		t.Fatalf("clean worktree: reason=%q removed=%t calls=%d", reason, removed, calls)
	}
}

func TestWorkspaceReclaimSummaryCacheAndRunRoutes(t *testing.T) {
	st := &platformtest.MemStore{}
	base := platformtest.NewBase(t)
	base.SetStore(st)
	base.SetDevices(
		assistantwire.Device{ID: "box-online", Name: "Workstation", Reachable: true},
		assistantwire.Device{ID: "box-offline", Name: "Laptop", Reachable: false},
	)

	resID := repositorywire.StorageResourceID(strings.Repeat("b", 64))
	ownedPath := "/home/example/.herdr/worktrees/proj/persona-old"
	var inventoryCalls, reclaimCalls int
	var removed bool
	base.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		switch method {
		case proto.MethodMachineGitStorage:
			inventoryCalls++
			items := []repositorywire.StorageResource{}
			if !removed {
				items = append(items,
					repositorywire.StorageResource{
						StorageTarget: repositorywire.StorageTarget{
							ResourceID:       resID,
							Kind:             repositorywire.StorageOwnedWorktree,
							RepoID:           "proj",
							PhysicalIdentity: "phys-1",
							ExpectedVersion:  "ver-1",
							ExpectedHead:     repositorywire.CommitOID(strings.Repeat("1", 40)),
						},
						Path:           ownedPath,
						EstimatedBytes: 4096,
						CanReclaim:     true,
					},
					repositorywire.StorageResource{
						StorageTarget: repositorywire.StorageTarget{
							ResourceID: repositorywire.StorageResourceID(strings.Repeat("c", 64)),
							Kind:       repositorywire.StorageOwnedWorktree,
							RepoID:     "proj",
						},
						Path:           "/home/example/.herdr/worktrees/proj/dirty-branch",
						EstimatedBytes: 8192,
						CanReclaim:     false,
						SkipReason:     "dirty_files",
					},
				)
			}
			return proto.MachineGitStorageReport{
				MachineID:        wireids.MachineID(machine),
				ManagedWorktrees: items,
			}, nil
		case repositorywire.MethodReclaimOwnedWorktree:
			reclaimCalls++
			removed = true
			freed := int64(4096)
			return repositorywire.StorageRemoval{
				ResourceID: resID,
				Kind:       repositorywire.StorageOwnedWorktree,
				Removed:    true,
				FreedBytes: &freed,
			}, nil
		default:
			t.Fatalf("unexpected RPC %s", method)
			return nil, nil
		}
	})

	c := New(workspaceTestHost{FakeBase: base})
	mux := http.NewServeMux()
	c.registerStorageRoutes(func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, h) }, noopMirrors{})

	// Read-only role is rejected.
	rRO := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/workspace-reclaim/summary", nil)
	rRO.Header.Set("X-Persona-Role", "answer")
	wRO := httptest.NewRecorder()
	mux.ServeHTTP(wRO, rRO)
	if wRO.Code != http.StatusForbidden {
		t.Fatalf("readonly summary = %d, want 403", wRO.Code)
	}

	// First full summary hits node and aggregates only safe reclaimable worktrees.
	callSummary := func(query string) assistantwire.WorkspaceReclaimSummaryReport {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/workspace-reclaim/summary"+query, nil)
		r.Header.Set("X-Persona-Role", "full")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("summary = %d %s", w.Code, w.Body)
		}
		var rep assistantwire.WorkspaceReclaimSummaryReport
		if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}

	first := callSummary("")
	if first.WorktreeCount != 1 || first.EstimatedBytes != 4096 || first.OnlineMachines != 1 || first.OfflineMachines != 1 || first.Cached {
		t.Fatalf("first summary: %+v", first)
	}
	// Second call within TTL uses cache without calling the node again.
	second := callSummary("")
	if !second.Cached || inventoryCalls != 1 {
		t.Fatalf("expected cached summary: %+v (calls=%d)", second, inventoryCalls)
	}
	// refresh=1 bypasses cache.
	refreshed := callSummary("?refresh=1")
	if refreshed.Cached || inventoryCalls != 2 {
		t.Fatalf("expected fresh summary: %+v (calls=%d)", refreshed, inventoryCalls)
	}

	// Confirmed run removes only the safe worktree and invalidates the cache.
	rRun := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/workspace-reclaim/run", strings.NewReader(`{"confirm":true}`))
	rRun.Header.Set("X-Persona-Role", "full")
	wRun := httptest.NewRecorder()
	mux.ServeHTTP(wRun, rRun)
	if wRun.Code != http.StatusOK {
		t.Fatalf("run = %d %s", wRun.Code, wRun.Body)
	}
	var runRep assistantwire.WorkspaceReclaimRunReport
	if err := json.Unmarshal(wRun.Body.Bytes(), &runRep); err != nil {
		t.Fatal(err)
	}
	if runRep.RemovedCount != 1 || runRep.SkippedCount != 0 || runRep.FreedBytes == nil || *runRep.FreedBytes != 4096 || reclaimCalls != 1 {
		t.Fatalf("run report: %+v (reclaimCalls=%d)", runRep, reclaimCalls)
	}

	// Post-run summary reflects the removal (cache was invalidated).
	after := callSummary("")
	if after.WorktreeCount != 0 || after.EstimatedBytes != 0 || after.Cached {
		t.Fatalf("post-run summary: %+v", after)
	}
}
