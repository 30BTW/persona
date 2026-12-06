//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

func TestExternalHistoricalHealthCannotRepairOrRelocate(t *testing.T) {
	s, _, launcher := externalPickFixture(t)
	ctx := context.Background()
	if s.models().LauncherOn(ctx, "server", launcher.Name) {
		t.Fatal("external target became an automatic relocation candidate")
	}
	d, ok := s.device(ctx, "server")
	if !ok {
		t.Fatal("missing fixture computer")
	}
	s.models().HealthState().Mu.Lock()
	s.models().HealthLoadLocked(ctx)
	s.models().HealthState().Recs[models.HealthKey(d.ID, launcher.Name)] = &models.LauncherHealth{
		Machine: d.ID, Launcher: launcher.Name, Agent: "claude", State: models.HealthFailing,
		Kind: models.ErrKindAuth, Fails: 3, CheckedAt: time.Now(),
	}
	s.models().HealthState().Mu.Unlock()
	s.models().RepairMachine(ctx, d, models.HealthConfig{}, []string{launcher.Name})
	if record, ok := s.models().LauncherHealth(ctx, d.ID, launcher.Name); !ok || record.State != models.HealthFailing || record.Repairs != 0 {
		t.Fatalf("historical external record entered automatic repair: %+v", record)
	}

	s.models().HealthState().Mu.Lock()
	s.models().HealthState().Recs[models.HealthKey(d.ID, launcher.Name)].State = models.HealthOK
	s.models().HealthState().Recs[models.HealthKey(d.ID, "broken")] = &models.LauncherHealth{
		Machine: d.ID, Launcher: "broken", Agent: "claude", State: models.HealthFailing,
		Kind: models.ErrKindAuth, Fails: 3, CheckedAt: time.Now(),
	}
	s.models().HealthState().Mu.Unlock()
	cfg := models.HealthConfig{}
	cfg.Repair.Machine, cfg.Repair.Launcher = d.ID, "broken"
	err := s.models().StartRepairAgent(ctx, d, []models.LauncherHealth{{Machine: d.ID, Launcher: "broken"}}, cfg)
	if err == nil || !strings.Contains(err.Error(), "no launcher works") {
		t.Fatalf("historical external success was eligible to run a repair: %v", err)
	}
}
