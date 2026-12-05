//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGYQuotaIsModelScopedAndSuccessCorrectsItsOwnModel(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := context.Background()
	reset := time.Now().Add(48 * time.Hour)
	failed := healthResult{agent: "agy", model: "gemini-4-carbon", err: "Individual quota reached. Resets in 48h.", kind: errKindUsageLimit, resetsAt: &reset, source: healthSourceSession}
	s.recordHealth(ctx, "l4", "agy", failed)
	if _, bad := s.launcherUnusable(ctx, "l4", "agy"); bad {
		t.Fatal("one model disabled all AGY")
	}
	h := healthState(s, "l4", "agy")
	if _, bad := h.agyModelQuota("gemini-4-carbon"); !bad {
		t.Fatal("exhausted model not blocked")
	}
	if _, bad := h.agyModelQuota("gemini-4-neon-high"); bad {
		t.Fatal("healthy model blocked")
	}
	view := s.launcherModelQuotaView(ctx, "l4", "agy", proto.LauncherModels{Models: []proto.AgentModel{{ID: "gemini-4-carbon"}, {ID: "gemini-4-neon-high"}}})
	if len(view) != 1 || view["gemini-4-carbon"] == nil || !view["gemini-4-carbon"].Equal(reset) {
		t.Fatalf("wrong model projection: %+v", view)
	}
	beforeOtherSuccess := h.CheckedAt
	s.recordHealth(ctx, "l4", "agy", healthResult{ok: true, agent: "agy", model: "gemini-4-neon-high", source: healthSourceCheck})
	h = healthState(s, "l4", "agy")
	if !h.CheckedAt.Equal(beforeOtherSuccess) {
		t.Fatal("another model success postponed recovery of the exhausted model")
	}
	if _, bad := h.agyModelQuota("gemini-4-carbon"); !bad {
		t.Fatal("another model success erased exhausted tier")
	}
	s.recordHealth(ctx, "l4", "agy", healthResult{ok: true, agent: "agy", model: "gemini-4-carbon", source: healthSourceCheck})
	if h = healthState(s, "l4", "agy"); h.State != healthOK || len(h.LimitModels) != 0 {
		t.Fatalf("own success did not recover: %+v", h)
	}
}

func TestAGYUnknownModelAndEstimatedResetNeverDisableOtherModels(t *testing.T) {
	s, _ := launcherHealthHub(t)
	ctx := context.Background()
	reset := time.Now().Add(time.Hour)
	s.recordHealth(ctx, "l4", "agy", healthResult{kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset})
	if _, bad := s.launcherUnusable(ctx, "l4", "agy"); bad {
		t.Fatal("unknown model disabled launcher")
	}
	h := healthState(s, "l4", "agy")
	if _, bad := h.agyModelQuota("gemini-4-neon-high"); bad {
		t.Fatal("unknown evidence guessed a model")
	}
	h.LimitModels = []string{"model:gemini-4-carbon"}
	past := time.Now().Add(-time.Minute)
	h.ResetsAt = &past
	h.LimitResets = map[string]time.Time{"model:gemini-4-carbon": past}
	if _, bad := h.agyModelQuota("gemini-4-carbon"); !bad {
		t.Fatal("an estimated reset incorrectly proved recovery")
	}
}

func TestAGYSessionQuotaKeepsModelAndDoesNotPoisonAccount(t *testing.T) {
	s, _ := launcherHealthHub(t)
	reset := time.Now().Add(time.Hour)
	sess := proto.Session{Launcher: "agy", Agent: "agy", Model: "gemini-4-carbon", UpdatedAt: time.Now(), TurnErrorKind: proto.TurnErrorUsageLimit, TurnError: "Individual quota reached. Resets in 1h.", TurnErrorResetsAt: &reset}
	s.recordLauncherSessionLimit(context.Background(), "l4", sess)
	h := healthState(s, "l4", "agy")
	if _, bad := h.agyModelQuota(sess.Model); !bad {
		t.Fatal("session lost failed model")
	}
	if _, bad := s.launcherUnusable(context.Background(), "l4", "agy"); bad {
		t.Fatal("session disabled launcher")
	}
}

func TestAGYModelQuotaAdmissionAndSettledReply(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	ctx := context.Background()
	reset := time.Now().Add(time.Hour)
	s.recordHealth(ctx, "l4", "agy", healthResult{agent: "agy", model: "gemini-4-carbon", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset, source: healthSourceSession})
	avail := s.availabilityOn("l4")
	if got := avail.checkQuota(ctx, "agy", "gemini-4-carbon"); got.available || !got.reset.IsZero() {
		t.Fatal("exhausted model admitted or estimate leaked into dispatch decisions")
	}
	if got := avail.checkQuota(ctx, "agy", "gemini-4-neon-high"); !got.available {
		t.Fatalf("healthy model refused: %+v", got)
	}
	d := newFleetDevs()
	d.add("l4", "l4")
	s.devs = d
	d.setSessions("l4", []proto.Session{{SessionID: "reply", Launcher: "agy", Agent: "agy", Model: "gemini-4-carbon", Status: proto.StatusIdle, LastText: "Ready", UpdatedAt: time.Now().Add(time.Second)}})
	s.launcherLimitTurnSettled(ctx, "l4", "reply")
	if h := healthState(s, "l4", "agy"); h.State != healthOK {
		t.Fatalf("successful settled reply did not recover: %+v", h)
	}
}

func TestAGYQuotaProbeRequestsTheFailedModel(t *testing.T) {
	s, f := launcherHealthHub(t)
	reset := time.Now().Add(time.Hour)
	s.recordHealth(t.Context(), "l4", "agy", healthResult{agent: "agy", model: "gemini-4-carbon", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset, source: healthSourceSession})
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if p.Model != "gemini-4-carbon" {
			t.Fatalf("probe requested %q instead of the exhausted model", p.Model)
		}
		return proto.LauncherCheck{OK: true, Agent: "agy", Model: p.Model}, nil
	})
	result, ok := s.probeLauncherHealth(t.Context(), "l4", "agy")
	if !ok || !result.ok {
		t.Fatal("probe failed")
	}
	s.recordHealth(t.Context(), "l4", "agy", result)
	if h := healthState(s, "l4", "agy"); h.State != healthOK {
		t.Fatalf("probe did not recover its model: %+v", h)
	}
}
