//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMachineDoctorChecksStaleSnapshotAndFixRefresh(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	f.devices = []Device{
		{ID: "box", Name: "Workstation", Online: true, Reachable: true, ClaudeVersion: "2.1.322"},
	}
	f.sessions["box"] = nil
	// Live launchers.list has a newly added shell alias "fresh-alias", while persisted launchers.zshrc only has "work".
	f.zshrc = map[string][]proto.Launcher{
		"box": {
			{Name: "work", BaseURL: "https://gw.example.com", Source: "zshrc"},
			{Name: "fresh-alias", BaseURL: "https://gw2.example.com", Source: "zshrc"},
		},
	}
	s.models().ModelsConfigState().ZshrcMu.Lock()
	s.models().ModelsConfigState().Zshrc = map[string][]proto.Launcher{
		"box": {{Name: "work", BaseURL: "https://gw.example.com", Source: "zshrc"}},
	}
	s.models().ModelsConfigState().ZshrcSync = map[string]models.LauncherSync{
		"box": {Machine: "box", Name: "Workstation", State: "ok", SyncedAt: &now},
	}
	s.models().ModelsConfigState().ZshrcMu.Unlock()

	// Read-only check catches the stale snapshot gap (fresh-alias is in picker but not yet in execution catalog).
	checks := s.models().MachineDoctorChecks(ctx, "box", i18n.En, false)
	if len(checks) != 1 || checks[0].Name != models.DoctorExecutionChannelsCheck || checks[0].Status != devicewire.DoctorStatusWarn {
		t.Fatalf("read-only doctor checks = %+v, want warn for fresh-alias", checks)
	}
	if !strings.Contains(checks[0].Detail, "fresh-alias") || !strings.Contains(checks[0].Hint, "fresh-alias") {
		t.Fatalf("read-only doctor detail/hint = %+v", checks[0])
	}

	// Fix refreshes the computer's launcher snapshot and clears the stale-snapshot mismatch (plain claude is also ready).
	fixedChecks := s.models().MachineDoctorChecks(ctx, "box", i18n.En, true)
	if len(fixedChecks) != 1 || fixedChecks[0].Name != models.DoctorExecutionChannelsCheck || fixedChecks[0].Status != devicewire.DoctorStatusOK {
		t.Fatalf("post-fix doctor checks = %+v, want ok", fixedChecks)
	}
}
