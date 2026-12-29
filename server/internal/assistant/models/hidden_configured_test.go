package models

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func hiddenLauncherMachine(t *testing.T) (*Component, assistantwire.Device) {
	t.Helper()
	h := newHealthCleanupHost(t)
	h.standalone = true
	dev := assistantwire.Device{ID: "box", Online: true, Reachable: true}
	h.SetDevices(dev)
	if err := h.MemStore().PutSetting(t.Context(), LaunchersHiddenKey, []string{"work", "removed"}); err != nil {
		t.Fatal(err)
	}
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == dev.ID && method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": []proto.Launcher{{Name: "work", Source: "zshrc"}, {Name: "other", Source: "zshrc"}}}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	c := New(h)
	c.discoveredAllowAll = true
	return c, dev
}

func TestHiddenConfiguredAgentStart(t *testing.T) {
	c, dev := hiddenLauncherMachine(t)
	ctx := t.Context()
	if err := c.ExplicitAgentLauncherRefusal(ctx, dev.ID, "work"); err != nil {
		t.Errorf("installed hidden launcher refused: %v", err)
	}
	err := c.ExplicitAgentLauncherRefusal(ctx, dev.ID, "removed")
	refusal, ok := err.(*rpc.Error)
	if !ok || refusal.Code != proto.CodeLauncherMissing {
		t.Fatalf("missing launcher refusal = %v", err)
	}
	var payload struct {
		Available []string `json:"available_launchers"`
	}
	if err := json.Unmarshal(refusal.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(payload.Available, []string{"other"}) {
		t.Fatalf("alternatives = %v", payload.Available)
	}
}

func TestHiddenConfiguredHealth(t *testing.T) {
	c, dev := hiddenLauncherMachine(t)
	ctx := t.Context()
	for _, name := range []string{"work", "removed"} {
		c.RecordHealth(ctx, dev.ID, name, HealthResult{Source: HealthSourceStart, Kind: ErrKindAuth, Err: "sign-in failed"})
	}
	_, eligible := c.CheckMachine(ctx, dev, HealthConfig{Interval: time.Hour}, false, "")
	if slices.Contains(eligible, "work") {
		t.Error("hidden launcher entered automatic repair")
	}
	if _, ok := c.LauncherHealth(ctx, dev.ID, "removed"); ok {
		t.Error("removed launcher retained")
	}
	if r, ok := c.LauncherHealth(ctx, dev.ID, "work"); !ok || r.Kind != ErrKindAuth {
		t.Fatal("lost the hidden launcher's start failure")
	}
}

func TestHiddenConfiguredRecovery(t *testing.T) {
	for _, mode := range []string{"read", "prune", "listed", "partial", "channel", "alternatives"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			h := newHealthCleanupHost(t)
			h.standalone = true
			dev := assistantwire.Device{ID: "box", Online: true, Reachable: true}
			h.SetDevices(dev)
			if err := h.MemStore().PutSetting(ctx, LaunchersHiddenKey, []string{"work", "off"}); err != nil {
				t.Fatal(err)
			}
			if err := h.MemStore().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
				Version: discoveredOptInVersion, Initialized: true,
				Enabled: []discoveredOptInEntry{{
					Key:     discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "work"),
					Machine: dev.ID, Source: "zshrc", Launcher: "work", Enabled: true,
				}},
			}); err != nil {
				t.Fatal(err)
			}
			h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
				switch method {
				case assistantwire.DeviceLaunchersList:
					list := []proto.Launcher{}
					if mode == "listed" {
						list = append(list, proto.Launcher{Name: "work", Source: "zshrc"})
					}
					return map[string]any{"launchers": list, "partial": mode != "listed"}, nil
				case assistantwire.DeviceLaunchersCheck:
					if params.(map[string]any)["name"] != "work" {
						t.Errorf("unexpected probe: %v", params)
					}
					return proto.LauncherCheck{OK: true}, nil
				}
				return nil, assistantwire.ErrNoDevice
			})
			c := New(h)
			c.discoveredAllowAll = false
			for _, name := range []string{"work", "off"} {
				c.RecordHealth(ctx, dev.ID, name, HealthResult{Source: HealthSourceStart, Kind: ErrKindAuth, Err: "sign-in failed"})
			}
			switch mode {
			case "read", "prune":
				if mode == "prune" {
					if n := c.pruneDisallowedHealthRecords(ctx, dev.ID); n != 1 {
						t.Fatalf("pruned %d records, want only the opted-out tool", n)
					}
				}
				if got := c.HealthRecords(ctx, "", dev.ID); len(got) != 1 || got[0].Launcher != "work" || got[0].Kind != ErrKindAuth {
					t.Fatalf("retained failures = %+v", got)
				}
				reloaded := New(h)
				if _, ok := reloaded.LauncherHealth(ctx, dev.ID, "off"); ok {
					t.Error("opted-out failure still stored")
				}
				if r, ok := reloaded.LauncherHealth(ctx, dev.ID, "work"); !ok || r.Source != HealthSourceStart {
					t.Error("hidden start failure lost on reload")
				}
			case "alternatives":
				c.RecordHealth(ctx, dev.ID, "work", HealthResult{Source: HealthSourceCheck, Ok: true})
				if got := c.HealthyLauncherAlternatives(ctx, dev.ID, ""); slices.Contains(got, "work") {
					t.Errorf("hidden alternative: %v", got)
				}
			default:
				if _, eligible := c.CheckMachine(ctx, dev, HealthConfig{Interval: time.Hour}, false, ""); slices.Contains(eligible, "work") {
					t.Fatal("hidden launcher eligible for repair")
				}
				if got, _ := c.CheckMachine(ctx, dev, HealthConfig{}, false, "off"); len(got) != 0 {
					t.Fatal("probed an opted-out tool")
				}
				var got []LauncherHealth
				if mode == "channel" {
					got = c.checkMachineChannel(ctx, dev, HealthConfig{}, proto.ShellChannel("work"))
				} else {
					got, _ = c.CheckMachine(ctx, dev, HealthConfig{}, false, "work")
				}
				if len(got) != 1 || got[0].Launcher != "work" || got[0].State != HealthOK {
					t.Fatalf("explicit start recovery = %+v", got)
				}
			}
		})
	}
}
