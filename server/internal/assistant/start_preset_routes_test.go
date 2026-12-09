//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

// GET /api/v1/assistant/worker-presets lists runnable presets and marks failed launcher health checks.
func TestWorkerPresetsRoute(t *testing.T) {
	s, _ := defaultsHub(t)
	ctx := t.Context()
	const path = "/api/v1/assistant/worker-presets?machine="
	saveTiers(t, s, map[string]models.ModelTier{
		"deep":      {Launcher: "gateway", Model: "gw-deep", Effort: "high", Description: "the deep one"},
		"elsewhere": {Launcher: "other", Model: "o-1"}, // l4's launcher, not box's
		"plain":     {Launcher: "claude", Model: "claude-plain"},
	})
	resets := time.Now().Add(2 * time.Hour)
	s.models().RecordHealth(ctx, "box", "gateway", models.HealthResult{Err: "usage limit reached", Source: models.HealthSourceSession,
		Kind: models.ErrKindUsageLimit, ResetsAt: &resets})

	presets := func() map[string]workerPreset {
		t.Helper()
		rec := request(s, http.MethodGet, path+"box", "")
		var body struct {
			Presets []workerPreset `json:"presets"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
		}
		byName := map[string]workerPreset{}
		for _, p := range body.Presets {
			byName[p.Name] = p
		}
		return byName
	}
	got := presets()
	if len(got) != 2 { // "elsewhere" is unavailable on box and Labs is off by default.
		t.Fatalf("presets = %+v", got)
	}
	deep, plain := got["deep"], got["plain"]
	if deep.Launcher != "gateway" || deep.Model != "gw-deep" || deep.Effort != "high" || !deep.Unavailable {
		t.Fatalf("deep = %+v", deep)
	}
	if plain.Launcher != "claude" || plain.Unavailable {
		t.Fatalf("plain = %+v", plain)
	}

	if rec := request(s, http.MethodGet, path+"nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown machine: code %d", rec.Code)
	}

	if err := s.store().PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{}); err != nil {
		t.Fatal(err)
	}
	if rec := request(s, http.MethodGet, path+"box", ""); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"presets":[]}` {
		t.Fatalf("no profile with Labs off: %d %s", rec.Code, rec.Body.String())
	}
	setCollaborationRoles(t, s, true)
	if got := presets(); got["dev"].Launcher == "" || got[models.SuperviseRole].Launcher == "" {
		t.Fatalf("standalone presets = %+v", got)
	}
}
