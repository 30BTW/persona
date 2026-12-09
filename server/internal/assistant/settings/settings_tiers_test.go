package settings

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type tierTestHost struct {
	*platformtest.FakeBase
	revision int64
	paths    []string
}

func (h *tierTestHost) ReadTierProfiles(ctx context.Context, _ string) (int64, []assistantwire.ModelProfile, error) {
	var profiles []assistantwire.ModelProfile
	_, err := h.Store().Setting(ctx, "model_profiles", &profiles)
	return h.revision, profiles, err
}

func (h *tierTestHost) ListTierProfiles(ctx context.Context) (string, []assistantwire.ModelProfile, error) {
	_, profiles, err := h.ReadTierProfiles(ctx, "")
	return "economy", profiles, err
}

func (h *tierTestHost) SaveTierProfiles(ctx context.Context, _ bool, edit func(int64, []assistantwire.ModelProfile, time.Time) ([]string, error)) (string, error) {
	revision, profiles, err := h.ReadTierProfiles(ctx, "")
	if err != nil {
		return "", err
	}
	paths, err := edit(revision, profiles, time.Now())
	if err != nil {
		return "", err
	}
	if err := h.Store().PutSetting(ctx, "model_profiles", profiles); err != nil {
		return "", err
	}
	h.revision++
	h.paths = paths
	return "economy", nil
}

func (h *tierTestHost) CheckEditedTiers(context.Context, map[string]assistantwire.ModelTier, string, *assistantwire.ModelTier) error {
	return nil
}

func (h *tierTestHost) ManagedTierLaunchers(context.Context) iter.Seq2[string, bool] {
	return maps.All(map[string]bool{"fast": true, "connection": false})
}

func (h *tierTestHost) ComputerTierLaunchers(_ context.Context, refresh bool) []string {
	if refresh {
		return []string{"codex"}
	}
	return nil
}

func (h *tierTestHost) TierPermissionModes(context.Context, string) []string {
	return []string{"auto"}
}

func TestModelTiersSetting(t *testing.T) {
	h := &tierTestHost{FakeBase: platformtest.NewBase(t), revision: 1}
	profiles := []assistantwire.ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: map[string]assistantwire.ModelTier{"dev": {Launcher: "claude", Aliases: []string{"standard"}}}},
		{ID: "performance", Name: "Performance"},
	}
	ctx := t.Context()
	if err := h.Store().PutSetting(ctx, "model_profiles", profiles); err != nil {
		t.Fatal(err)
	}
	prepare := func(value string) *TierProposal {
		t.Helper()
		p, err := PrepareTierEdit(ctx, h, json.RawMessage(value))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	apply := func(p *TierProposal) string {
		t.Helper()
		text, err := p.Apply(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}

	for _, bad := range []string{
		`{"tier":"review","launcher":"does-not-exist"}`, `{"tier":"review","launcher":"connection"}`,
		`{"tier":"review"}`, `{"tier":"Review","launcher":"fast"}`,
		`{"tier":"review","launcher":"fast","colour":"red"}`, `{"tier":"review","remove":true,"launcher":"fast"}`,
	} {
		if _, err := PrepareTierEdit(ctx, h, json.RawMessage(bad)); err == nil {
			t.Errorf("prepared invalid edit %s", bad)
		}
	}
	add := prepare(`{"tier":"review","launcher":"fast","model":"m-review","effort":"high","description":"Code review","permission_mode":"auto"}`)
	for _, want := range []string{"Economy · review", "Performance · review", "fast · m-review · high · auto — Code review"} {
		if card := add.CardText(i18n.En); !strings.Contains(card, want) {
			t.Errorf("card %q lacks %q", card, want)
		}
	}
	if _, current, err := h.ReadTierProfiles(ctx, ""); err != nil || len(current[0].Tiers) != 1 || len(current[1].Tiers) != 0 {
		t.Fatalf("preview changed the saved profiles: %v, %v", current, err)
	}
	if text := apply(add); !strings.Contains(text, "economy, performance") ||
		!slices.Equal(h.paths, []string{"economy.tiers.review", "performance.tiers.review"}) {
		t.Fatalf("applied edit: %q, paths %v", text, h.paths)
	}
	apply(prepare(`{"tier":"review","description":"Careful review","profiles":["economy"]}`))
	switchLauncher := prepare(`{"tier":"review","launcher":"codex","profiles":["performance"]}`)
	want := assistantwire.ModelTier{Launcher: "codex", Description: "Code review"}
	if got := switchLauncher.ProfilesAfter()["performance"].Tiers["review"]; !got.Equal(want) {
		t.Fatalf("new launcher kept a prior candidate's options: %+v", got)
	}
	apply(switchLauncher)
	if got := prepare(`{"tier":"review","launcher":"codex","profiles":["performance"]}`).Summary(); !strings.Contains(got, "Nothing to change") {
		t.Fatalf("same value: %q", got)
	}
	if _, err := PrepareTierEdit(ctx, h, json.RawMessage(`{"tier":"bulk","model":"m-fast"}`)); err == nil || !strings.Contains(err.Error(), "give its launcher") {
		t.Fatalf("missing launcher: %v", err)
	}
	remove := prepare(`{"tier":"review","remove":true}`)
	apply(prepare(`{"tier":"standard","description":"Default work","profiles":["economy"]}`))
	if _, err := remove.Apply(ctx); !errors.Is(err, approvalops.ErrStale) {
		t.Fatalf("stale removal: %v", err)
	}
	out, err := ListModelTiers(ctx, h)
	if err != nil || !strings.Contains(out, "Careful review") || !strings.Contains(out, "codex") {
		t.Fatalf("stale removal or partial edit changed the wrong profiles: %q, %v", out, err)
	}
	if text := apply(prepare(`{"tier":"review","remove":true}`)); !strings.Contains(text, "Removed") {
		t.Fatalf("remove: %q", text)
	}
	out, err = ListModelTiers(ctx, h)
	if err != nil || !strings.Contains(out, "- Economy (economy), in use:\n  - @dev = claude — Default work (also answers to standard)") ||
		!strings.Contains(out, "- Performance (performance): no tiers") {
		t.Fatalf("list: %q, %v", out, err)
	}
}
