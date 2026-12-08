//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGYManualQuotaBypassesCooldownAndDebouncesBothSurfaces(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	reset := time.Now().Add(48 * time.Hour)
	s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Agent: "agy", Model: "carbon", Err: "usage limit reached", Kind: models.ErrKindUsageLimit, ResetsAt: &reset})
	f.checks["l4/agy"] = proto.LauncherCheck{QuotaRefreshed: true, OK: true, Agent: "agy", Model: "carbon"}
	postJSON(t, s, "/api/v1/launchers/health/quota/check?machine=l4&launcher=agy")
	if h := healthState(s, "l4", "agy"); h.State != models.HealthOK {
		t.Fatalf("manual action did not bypass cooldown: %+v", h)
	}
	postJSON(t, s, "/api/v1/launchers/health/quota/check?machine=l4&launcher=agy")
	if n := checkedCount(f, "l4/agy"); n != 1 {
		t.Fatalf("30-second duplicate checks: %d", n)
	}
	s.models().HealthState().Mu.Lock()
	s.models().HealthState().ManualQuota[models.HealthKey("l4", "agy")].At = time.Now().Add(-31 * time.Second)
	s.models().HealthState().Mu.Unlock()
	postJSON(t, s, "/api/v1/launchers/health/quota/check?machine=l4&launcher=agy")
	if n := checkedCount(f, "l4/agy"); n != 2 {
		t.Fatalf("manual check not enabled after debounce: %d", n)
	}
}

func TestAGYManualQuotaUpdatesEstimateAndRestartsInitialCooldown(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	reset := time.Now().Add(48 * time.Hour)
	for i := 0; i < 5; i++ {
		s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Agent: "agy", Model: "carbon", Err: "usage limit reached", Kind: models.ErrKindUsageLimit, ResetsAt: &reset})
	}
	f.checks["l4/agy"] = proto.LauncherCheck{QuotaRefreshed: true, Agent: "agy", Model: "carbon", Error: "Individual quota reached. Resets in 1h."}
	if _, err := s.models().ManualAGYQuota(t.Context(), "l4", "agy"); err != nil {
		t.Fatal(err)
	}
	h := healthState(s, "l4", "agy")
	if _, blocked := h.AgyModelQuota("carbon"); !blocked {
		t.Fatal("failed manual check cleared quota")
	}
	if h.ResetsAt == nil || !h.ResetsAt.Before(time.Now().Add(2*time.Hour)) || !h.ResetsAt.After(time.Now().Add(50*time.Minute)) {
		t.Fatalf("latest estimate not used: %+v", h.ResetsAt)
	}
	if c := h.ModelCooldowns["model:carbon"]; c.Failures != 1 || c.Delay() != 5*time.Minute {
		t.Fatalf("manual check did not restart initial cooldown: %+v", c)
	}
}

func TestAGYManualQuotaChecksEveryFailedModel(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	reset := time.Now().Add(time.Hour)
	for _, model := range []string{"carbon", "hydrogen"} {
		s.models().RecordHealth(t.Context(), "l4", "agy", models.HealthResult{Agent: "agy", Model: model, Err: "usage limit reached", Kind: models.ErrKindUsageLimit, ResetsAt: &reset})
	}
	// This fixture's response keeps the models failing, so both remain visible with quota evidence.
	f.checks["l4/agy"] = proto.LauncherCheck{QuotaRefreshed: true, Agent: "agy", Error: "Individual quota reached. Resets in 1h."}
	if _, err := s.models().ManualAGYQuota(t.Context(), "l4", "agy"); err != nil {
		t.Fatal(err)
	}
	if n := checkedCount(f, "l4/agy"); n != 2 {
		t.Fatalf("manual queries checked %d models, want both", n)
	}
}

func TestAGYManualQuotaRequestsNativeRefresh(t *testing.T) {
	s, f := launcherHealthHub(t)
	var refresh bool
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Refresh bool `json:"refresh_quota"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		refresh = p.Refresh
		return proto.LauncherCheck{QuotaRefreshed: true, OK: true, Agent: "agy", Model: "carbon"}, nil
	})
	if err := s.models().ManualAGYQuotaLauncher(t.Context(), "l4", "agy"); err != nil {
		t.Fatal(err)
	}
	if !refresh {
		t.Fatal("manual action did not request a native quota read")
	}
}

func TestAGYManualQuotaDoesNotClaimOldRuntimeQueriedQuota(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.checks["l4/agy"] = proto.LauncherCheck{OK: true, Agent: "agy", Model: "carbon"}
	if err := s.models().ManualAGYQuotaLauncher(t.Context(), "l4", "agy"); err == nil {
		t.Fatal("health-only response was incorrectly called a quota read")
	}
	if h := healthState(s, "l4", "agy"); h.State != models.HealthOK {
		t.Fatal("a real health success was discarded")
	}
}

func TestAGYManualQuotaAcceptsNonNativeWrapperWithoutNativeQuotaRefreshed(t *testing.T) {
	s, f := launcherHealthHub(t)
	wrapper := proto.Launcher{Name: "agy-work", Agent: "agy", Source: "path"}
	f.launcherList = append(f.launcherList, agyRuntimeLauncher, wrapper)
	f.checks["l4/agy"] = proto.LauncherCheck{QuotaRefreshed: true, OK: true, Agent: "agy", Model: "carbon"}
	f.checks["l4/agy-work"] = proto.LauncherCheck{QuotaRefreshed: false, OK: true, Agent: "agy", Model: "carbon"}

	records, err := s.models().ManualAGYQuota(t.Context(), "l4", "")
	if err != nil {
		t.Fatalf("ManualAGYQuota with wrapper launcher failed: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("ManualAGYQuota returned %d records, want 2", len(records))
	}
	if h := healthState(s, "l4", "agy-work"); h.State != models.HealthOK {
		t.Fatalf("wrapper health not recorded: %+v", h)
	}

	// Single-launcher Check quota on the wrapper itself also succeeds after debounce expires.
	s.models().HealthState().Mu.Lock()
	s.models().HealthState().ManualQuota[models.HealthKey("l4", "agy-work")].At = time.Now().Add(-31 * time.Second)
	s.models().HealthState().Mu.Unlock()
	single, err := s.models().ManualAGYQuota(t.Context(), "l4", "agy-work")
	if err != nil {
		t.Fatalf("single-wrapper ManualAGYQuota failed: %v", err)
	}
	if len(single) != 1 || single[0].State != models.HealthOK {
		t.Fatalf("unexpected single-wrapper result: %+v", single)
	}
}
