package setuproutes

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSnapshotReadsKnownStateWithoutWritesOrDeviceCalls(t *testing.T) {
	base := platformtest.NewBase(t)
	store := base.MemStore()
	if err := store.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"machine_id": "m1", "launcher": "claude"}); err != nil {
		t.Fatal(err)
	}
	base.SetDevices(assistantwire.Device{ID: "m1", ClaudeVersion: "1.2.3", Reachable: true})
	base.HandleCalls(func(context.Context, string, string, any) (any, error) {
		t.Fatal("snapshot made a device call")
		return nil, nil
	})
	var appCalls int
	base.HandleAppCalls(func(_ context.Context, app, method string, _ any) (any, error) {
		appCalls++
		if app != assistantwire.AppChannels || method != assistantwire.ChannelsList {
			t.Fatalf("unexpected app call %s %s", app, method)
		}
		return map[string]any{"channels": []channel.View{{State: channel.StateConnected}}}, nil
	})
	got := snapshot(t.Context(), base)
	want := assistantwire.CapabilityMatrixSnapshot{
		ModelConfigured: true, LauncherInstalled: true, HubOnline: true, PushEnabled: true, ChannelConnected: true,
	}
	if got != want {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
	if appCalls != 1 {
		t.Fatalf("app calls = %d, want 1", appCalls)
	}
	if puts := store.Puts(); puts != 1 {
		t.Fatalf("snapshot changed the store: puts = %d, want only the fixture write", puts)
	}
}

func TestSnapshotUsesExplicitMainModelOverride(t *testing.T) {
	base := platformtest.NewBase(t)
	store := base.MemStore()
	if err := store.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"machine_id": "m1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeMain), models.ModelRecord{
		Binding: assistantwire.ModelBinding{Provider: "launcher.custom"},
	}); err != nil {
		t.Fatal(err)
	}
	base.SetHello(assistantwire.Hello{Models: assistantwire.HubModels{Launchers: map[string][]assistantwire.ConfiguredLauncher{
		"m1": {{Launcher: proto.Launcher{Name: "custom"}}},
	}}})
	base.SetDevices(assistantwire.Device{ID: "m1"})
	base.HandleAppCalls(func(context.Context, string, string, any) (any, error) {
		return map[string]any{"channels": []channel.View{}}, nil
	})
	got := snapshot(t.Context(), base)
	if !got.ModelConfigured || !got.LauncherInstalled || got.ChannelConnected {
		t.Fatalf("override snapshot = %+v", got)
	}
}
