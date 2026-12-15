package setuproutes

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

// snapshot reads stored configuration and the host's last known inventory. It never probes a launcher, writes
// readiness, or repairs a channel. A relayed request proves the hub and its built-in push capability are online;
// WorkQueued matters only for an offline hub, which cannot serve this request.
func snapshot(ctx context.Context, host Host) assistantwire.CapabilityMatrixSnapshot {
	out := assistantwire.CapabilityMatrixSnapshot{HubOnline: true, PushEnabled: true}
	store := host.Store()
	if store == nil {
		return out
	}
	var profile struct {
		MachineID     string `json:"machine_id"`
		MainMachineID string `json:"main_machine_id"`
		Launcher      string `json:"launcher"`
	}
	profileFound, profileErr := store.Setting(ctx, settings.ProfileKey, &profile)
	var override models.ModelRecord
	overrideFound, overrideErr := store.Setting(ctx, models.ModelRecordKey(models.PurposeMain), &override)
	if profileErr != nil || overrideErr != nil {
		return out
	}
	launcher := profile.Launcher
	out.ModelConfigured = profileFound && launcher != ""
	if overrideFound && override.Binding.Provider != "" {
		launcher = strings.TrimPrefix(override.Binding.Provider, "launcher.")
		out.ModelConfigured = true
	}
	hello := host.Hello(ctx)
	if launcher == "" {
		launcher = hello.Assistant.Launcher
		out.ModelConfigured = launcher != ""
	}
	if launcher == "" {
		launcher = "claude"
	}
	machine := profile.MainMachineID
	if machine == "" {
		machine = profile.MachineID
	}
	if machine == "" {
		machine = hello.Assistant.MachineID
	}
	for _, device := range host.DeviceList(ctx) {
		if device.ID != machine {
			continue
		}
		if launcher == "claude" {
			out.LauncherInstalled = device.ClaudeVersion != ""
		} else {
			for _, configured := range hello.Models.Launchers[machine] {
				if configured.Name == launcher {
					out.LauncherInstalled = true
					break
				}
			}
		}
		break
	}
	var listed struct {
		Channels []channel.View `json:"channels"`
	}
	if err := host.AppCall(ctx, assistantwire.AppChannels, assistantwire.ChannelsList, map[string]any{}, &listed); err == nil {
		for _, item := range listed.Channels {
			if item.State == channel.StateConnected {
				out.ChannelConnected = true
				break
			}
		}
	}
	return out
}
