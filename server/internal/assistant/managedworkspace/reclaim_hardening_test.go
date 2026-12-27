package managedworkspace

import (
	"context"
	"errors"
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

type incompleteSessionsHost struct {
	workspaceTestHost
	sessions []proto.Session
	complete bool
	err      error
}

func (h incompleteSessionsHost) CompleteSessions(_ context.Context, _ string) ([]proto.Session, bool, error) {
	return h.sessions, h.complete, h.err
}

func TestPathInsideOrEqualHandlesWindowsAndPOSIXPaths(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		root      string
		want      bool
	}{
		{"posix exact", "/home/dev/.herdr/worktrees/app/feat-a", "/home/dev/.herdr/worktrees/app/feat-a", true},
		{"posix nested", "/home/dev/.herdr/worktrees/app/feat-a/sub/pkg", "/home/dev/.herdr/worktrees/app/feat-a", true},
		{"posix sibling prefix", "/home/dev/.herdr/worktrees/app/feat-ab", "/home/dev/.herdr/worktrees/app/feat-a", false},
		{"windows exact", `C:\Users\dev\.herdr\worktrees\app\feat-a`, `C:\Users\dev\.herdr\worktrees\app\feat-a`, true},
		{"windows nested backslash", `C:\Users\dev\.herdr\worktrees\app\feat-a\src\pkg`, `C:\Users\dev\.herdr\worktrees\app\feat-a`, true},
		{"windows case insensitive nested", `c:\users\dev\.herdr\worktrees\app\FEAT-A\Sub`, `C:\Users\dev\.herdr\worktrees\app\feat-a`, true},
		{"windows mixed separators", `C:/Users/dev/.herdr/worktrees/app/feat-a/nested`, `C:\Users\dev\.herdr\worktrees\app\feat-a`, true},
		{"windows sibling prefix", `C:\Users\dev\.herdr\worktrees\app\feat-a2`, `C:\Users\dev\.herdr\worktrees\app\feat-a`, false},
		{"empty candidate", "", `/home/dev/wt`, false},
		{"empty root", `/home/dev/wt`, "", false},
	}
	for _, tc := range cases {
		if got := PathInsideOrEqual(tc.candidate, tc.root); got != tc.want {
			t.Errorf("%s: PathInsideOrEqual(%q, %q) = %t, want %t", tc.name, tc.candidate, tc.root, got, tc.want)
		}
	}
}

func TestOwnedWorktreeOccupancyFailsClosedOnErrorOrIncomplete(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	st := &platformtest.MemStore{}
	base := platformtest.NewBase(t)
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "winbox", Reachable: true})

	reclaimCalls := 0
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == repositorywire.MethodReclaimOwnedWorktree {
			reclaimCalls++
		}
		return repositorywire.StorageRemoval{Removed: true}, nil
	})

	on := true
	rows, err := New(workspaceTestHost{FakeBase: base}).PolicyRows(ctx, st, taskworkspace.PolicyPatch{ReclaimOnArchive: &on}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSettings(ctx, rows); err != nil {
		t.Fatal(err)
	}

	// 1. Session read error fails closed (must not call node reclaim).
	cErr := New(incompleteSessionsHost{
		workspaceTestHost: workspaceTestHost{FakeBase: base},
		complete:          false,
		err:               errors.New("bus read failed"),
	})
	if reason, removed := cErr.ReclaimArchivedSessionWorktree(ctx, "winbox", "s1", `C:\Users\dev\.herdr\worktrees\app\wt`); removed || reason != "occupancy_unverified" || reclaimCalls != 0 {
		t.Fatalf("session error should fail closed: reason=%q removed=%t calls=%d", reason, removed, reclaimCalls)
	}

	// 2. Incomplete session list fails closed.
	cInc := New(incompleteSessionsHost{
		workspaceTestHost: workspaceTestHost{FakeBase: base},
		sessions:          []proto.Session{},
		complete:          false,
	})
	if reason, removed := cInc.ReclaimArchivedSessionWorktree(ctx, "winbox", "s1", `C:\Users\dev\.herdr\worktrees\app\wt`); removed || reason != "occupancy_unverified" || reclaimCalls != 0 {
		t.Fatalf("incomplete sessions should fail closed: reason=%q removed=%t calls=%d", reason, removed, reclaimCalls)
	}

	// 3. Stopped unarchived session in a Windows nested subdirectory blocks reclaim.
	cWinNested := New(incompleteSessionsHost{
		workspaceTestHost: workspaceTestHost{FakeBase: base},
		sessions: []proto.Session{
			{
				SessionID: "other_sess",
				Status:    proto.StatusOffline,
				Archived:  false,
				Cwd:       `c:\users\dev\.herdr\worktrees\app\wt\packages\web`,
			},
		},
		complete: true,
	})
	if reason, removed := cWinNested.ReclaimArchivedSessionWorktree(ctx, "winbox", "s1", `C:\Users\dev\.herdr\worktrees\app\wt`); removed || reason != "worktree_in_use" || reclaimCalls != 0 {
		t.Fatalf("windows nested stopped session should block reclaim: reason=%q removed=%t calls=%d", reason, removed, reclaimCalls)
	}
}

func TestReclaimOwnedWorktreesRespectsPolicySwitchSinceAndGrace(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	since := now.Add(-48 * time.Hour)
	wtEligible := "/home/dev/.herdr/worktrees/app/eligible"
	wtTooRecent := "/home/dev/.herdr/worktrees/app/too-recent"
	wtPreSince := "/home/dev/.herdr/worktrees/app/pre-since"
	wtUnattributed := "/home/dev/.herdr/worktrees/app/unattributed"

	makeItem := func(path string, ch string) repositorywire.StorageResource {
		return repositorywire.StorageResource{
			StorageTarget: repositorywire.StorageTarget{
				ResourceID:       repositorywire.StorageResourceID(strings.Repeat(ch, 64)),
				Kind:             repositorywire.StorageOwnedWorktree,
				RepoID:           "app",
				PhysicalIdentity: "phys-" + ch,
				ExpectedVersion:  "ver-" + ch,
				ExpectedHead:     repositorywire.CommitOID(strings.Repeat("1", 40)),
			},
			Path:           path,
			EstimatedBytes: 1024,
			CanReclaim:     true,
		}
	}

	archivedEligibleAt := now.Add(-30 * time.Hour) // after Since (-48h) and before Cutoff (-24h)
	archivedRecentAt := now.Add(-2 * time.Hour)    // inside 24h grace window -> must NOT be swept
	archivedPreSinceAt := since.Add(-time.Hour)    // before Since -> must NOT be swept

	sessions := []proto.Session{
		{SessionID: "s_elig", Status: proto.StatusOffline, Archived: true, ArchiveChangedAt: &archivedEligibleAt, Cwd: wtEligible},
		{SessionID: "s_recent", Status: proto.StatusOffline, Archived: true, ArchiveChangedAt: &archivedRecentAt, Cwd: wtTooRecent},
		{SessionID: "s_old", Status: proto.StatusOffline, Archived: true, ArchiveChangedAt: &archivedPreSinceAt, Cwd: wtPreSince},
	}

	st := &platformtest.MemStore{}
	base := platformtest.NewBase(t)
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "box", Reachable: true})

	var reclaimed []string
	base.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
		switch method {
		case proto.MethodMachineGitStorage:
			return proto.MachineGitStorageReport{
				MachineID: wireids.MachineID(machine),
				ManagedWorktrees: []repositorywire.StorageResource{
					makeItem(wtEligible, "a"),
					makeItem(wtTooRecent, "b"),
					makeItem(wtPreSince, "c"),
					makeItem(wtUnattributed, "d"),
				},
			}, nil
		case repositorywire.MethodReclaimOwnedWorktree:
			req := params.(repositorywire.ReclaimOwnedWorktreeRequest)
			reclaimed = append(reclaimed, req.Path)
			return repositorywire.StorageRemoval{ResourceID: req.Target.ResourceID, Kind: req.Target.Kind, Removed: true}, nil
		default:
			t.Fatalf("unexpected RPC %s", method)
			return nil, nil
		}
	})

	host := incompleteSessionsHost{
		workspaceTestHost: workspaceTestHost{FakeBase: base},
		sessions:          sessions,
		complete:          true,
	}
	c := New(host)

	// 1. Retention enabled (24h) with reclaim_on_archive=false -> NOTHING is swept automatically.
	if err := st.PutSetting(ctx, taskworkspace.RetentionSettingKey, taskworkspace.RetentionSetting{Override: "24h", Since: since}); err != nil {
		t.Fatal(err)
	}
	c.ReclaimOwnedWorktrees(ctx, now)
	if len(reclaimed) != 0 {
		t.Fatalf("sweep deleted worktrees while reclaim_on_archive=false: %v", reclaimed)
	}

	// 2. Enable reclaim_on_archive=true with incomplete sessions -> fails closed, NOTHING swept.
	if err := st.PutSetting(ctx, taskworkspace.ReclaimPolicySettingKey, taskworkspace.ReclaimPolicySetting{ReclaimOnArchive: true}); err != nil {
		t.Fatal(err)
	}
	host.complete = false
	New(host).ReclaimOwnedWorktrees(ctx, now)
	if len(reclaimed) != 0 {
		t.Fatalf("sweep deleted worktrees with incomplete sessions: %v", reclaimed)
	}

	// 3. Complete sessions + reclaim_on_archive=true -> ONLY wtEligible (after Since, past 24h grace) is swept.
	host.complete = true
	New(host).ReclaimOwnedWorktrees(ctx, now)
	if len(reclaimed) != 1 || reclaimed[0] != wtEligible {
		t.Fatalf("reclaimed = %v, want only [%s]", reclaimed, wtEligible)
	}
}

func TestPolicyRollingUpgradePreservesSwitchesAcrossLegacyRetentionWrite(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	st := &platformtest.MemStore{}
	base := platformtest.NewBase(t)
	base.SetStore(st)
	c := New(workspaceTestHost{FakeBase: base})

	on := true
	rows, err := c.PolicyRows(ctx, st, taskworkspace.PolicyPatch{ReclaimOnPRMerged: &on, ReclaimOnArchive: &on}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSettings(ctx, rows); err != nil {
		t.Fatal(err)
	}

	// Simulate an older Manager decoding assistant.workspace_cleanup_retention into the
	// legacy two-field struct and writing a retention change without the new fields.
	st.SetRaw(taskworkspace.RetentionSettingKey, []byte(`{"retention":"168h","effective_since":"2026-12-20T00:00:00Z"}`))

	ret, onPR, onArchive := c.ReclaimPolicy(ctx)
	if ret != "168h" || !onPR || !onArchive {
		t.Fatalf("after legacy Manager write: policy=(%q, %t, %t), want (168h, true, true)", ret, onPR, onArchive)
	}

	// Legacy-only rows (written by PR #44412 before the dedicated policy key existed) still load cleanly
	// and migrate their embedded switches to assistant.workspace_reclaim_policy on a retention-only edit.
	stLegacy := &platformtest.MemStore{}
	stLegacy.SetRaw(taskworkspace.RetentionSettingKey, []byte(`{"retention":"12h","effective_since":"2026-12-20T00:00:00Z","reclaim_on_pr_merged":true,"reclaim_on_archive":true}`))
	baseLegacy := platformtest.NewBase(t)
	baseLegacy.SetStore(stLegacy)
	cLegacy := New(workspaceTestHost{FakeBase: baseLegacy})
	retL, onPRL, onArchiveL := cLegacy.ReclaimPolicy(ctx)
	if retL != "12h" || !onPRL || !onArchiveL {
		t.Fatalf("legacy embedded row fallback: policy=(%q, %t, %t), want (12h, true, true)", retL, onPRL, onArchiveL)
	}
	r72 := taskworkspace.Retention("72h")
	migratedRows, err := cLegacy.PolicyRows(ctx, stLegacy, taskworkspace.PolicyPatch{Retention: &r72}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := stLegacy.PutSettings(ctx, migratedRows); err != nil {
		t.Fatal(err)
	}
	retAfter, onPRAfter, onArchiveAfter := cLegacy.ReclaimPolicy(ctx)
	if retAfter != "72h" || !onPRAfter || !onArchiveAfter {
		t.Fatalf("retention-only edit dropped legacy embedded switches: policy=(%q, %t, %t), want (72h, true, true)", retAfter, onPRAfter, onArchiveAfter)
	}
	var migratedPolicy taskworkspace.ReclaimPolicySetting
	if ok, err := stLegacy.Setting(ctx, taskworkspace.ReclaimPolicySettingKey, &migratedPolicy); err != nil || !ok || !migratedPolicy.ReclaimOnPRMerged || !migratedPolicy.ReclaimOnArchive {
		t.Fatalf("dedicated policy row not migrated: %+v ok=%t err=%v", migratedPolicy, ok, err)
	}
}
