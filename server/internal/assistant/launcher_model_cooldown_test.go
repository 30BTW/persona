//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

func TestAGYPartialQuotaRecoveryNotifiesModelCatalog(t *testing.T) {
	s, f := launcherHealthHub(t)
	fail := models.HealthResult{Agent: "agy", Model: "carbon", Kind: models.ErrKindUsageLimit, Err: "usage limit reached", Source: models.HealthSourceSession}
	s.models().RecordHealth(t.Context(), "l4", "agy", fail)
	fail.Model = "hydrogen"
	s.models().RecordHealth(t.Context(), "l4", "agy", fail)
	before := strings.Count(f.eventTypes(), "launcher_health")
	s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Ok: true, Agent: "agy", Model: "carbon", Source: models.HealthSourceCheck})
	if got := strings.Count(f.eventTypes(), "launcher_health"); got != before+1 {
		t.Fatalf("partial recovery events %d, want %d", got, before+1)
	}
}
