package settings_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

func TestReviewReloadReadsPastAFreshProfile(t *testing.T) {
	cache := new(settings.ProfileCache[string])
	old := "before"
	cache.Replace(&old, time.Now())
	mem := new(platformtest.MemStore)
	if err := mem.PutSetting(t.Context(), settings.ProfileKey, "after"); err != nil {
		t.Fatal(err)
	}
	identity := func(v string, _ *int) string { return v }
	got, ok := cache.Reload(t.Context(), func() platform.Store { return mem }, identity, t.Logf)
	if !ok || got == nil || *got != "after" {
		t.Fatal("review used an earlier profile")
	}
	retained, ok := cache.Reload(t.Context(), func() platform.Store { return nil }, identity, t.Logf)
	if !ok || retained != got {
		t.Fatal("storeless reload lost the authoritative profile")
	}
}
