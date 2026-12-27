package hub

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
)

// The hub's update source (docs/operations/hub-update.md "Update source", #4522): where it reads latest.json and
// downloads releases from, and through which proxy. The build says where (-X main.updateURL); hub.json's update.url
// says otherwise without a new build, and update.proxy sends these requests alone through a proxy: the rest of what
// the hub talks to never goes through it.

const officialReleaseUpdateURL = updateprogram.OfficialReleaseUpdateURL

// Where the update source came from (updateView.UpdateFrom).
const (
	updateFromConfig = updateprogram.UpdateFromConfig
	updateFromBuild  = updateprogram.UpdateFromBuild
)

// updateSource is the effective release source and where it came from. Resolution and fields live in updateprogram;
// the root keeps this short alias for its channel selection and tests.
type updateSource = updateprogram.Source

// updateSource is read again at every use: the tests give the hub its build after it was made.
func (h *Hub) updateSource() updateSource {
	in := updateprogram.SourceInput{
		Build: h.build, Version: h.version,
		PrivateOnly: h.cfg != nil && h.cfg.Security.PrivateNetworkOnly,
		HasConfig:   h.cfg != nil,
	}
	if h.cfg != nil {
		in.ConfiguredURL, in.ConfiguredProxy = h.cfg.Update.URL, h.cfg.Update.Proxy
	}
	return updateprogram.ResolveSource(in)
}

// updateURL is where this hub looks for releases, or empty when there is no source.
func (h *Hub) updateURL() string { return h.updateSource().URL }

// selfUpdates is Build.SelfUpdates with the update source hub.json may give.
func (h *Hub) selfUpdates() bool {
	b := h.build
	b.UpdateURL = h.updateURL()
	return b.SelfUpdates()
}

// proxyFor is the update client's Proxy: update.proxy for every request; one that does not read fails the request;
// none, the environment's as before.
func (u *coordinator) proxyFor(r *http.Request) (*url.URL, error) {
	return updateprogram.ProxyFor(u.hub.Source(), r)
}

// logSource says at the start what hub.json's update section changes, and what in it does not read.
func (u *coordinator) logSource() {
	updateprogram.LogSource(u.hub.Source(), u.hub.Logf)
}

// hubPorts is all the updater sees of h.
func (u *updater) hubPorts(h *Hub) updateprogram.HubPorts {
	return updateprogram.HubPorts{
		Activity: hubActivity{h}, Writers: hubWriters{h}, Notifier: hubNotifier{h}, Clients: h,
		Store: func() updateprogram.SettingsStore { return h.store }, Config: func() updateprogram.HubConfig { return updateConfig(h.cfg) },
		Version: func() string { return h.version }, Build: func() update.Build { return h.build }, Logf: h.logf, Lang: h.userLang,
		RequestLang: h.requestLang, Lifetime: func() context.Context { return h.deployCtx }, Process: h.process, Layers: h.layerInputs,
		Source: h.updateSource, SelfUpdates: h.selfUpdates, Admission: h.admissionPolicy,
		ManagerPlatforms: h.developmentManagerPlatforms, ComputerPlatforms: h.developmentComputerPlatforms,
		Slot: func() *hubedge.Slot { return h.slot }, ControlPath: ControlPath,
		Stopping: u.cutoverShutdown.Store, Stop: func() context.CancelFunc { return u.requestCutoverStop },
		ManagerReady: h.builtinManagerReady, ChildFailed: h.bus.childProbation.WakeIf,
		ChildStep: func(gen int64, deadline time.Time, dbOK bool) (bool, string) {
			return h.bus.childProbation.EvaluateConfirmStep(time.Now(), gen, deadline, dbOK, h.busConnOf(busAssistant) != nil, h.bus.handover.IsHolding(busAssistant))
		},
		MirrorSent: func(ctx context.Context) error {
			if h.push == nil {
				return nil
			}
			return h.push.mirrorSent(ctx)
		},
		NodesDue: h.queueDevicesConfig, ReloadLocalNode: syncLocalNode,
	}
}

func updateConfig(c *Config) updateprogram.HubConfig {
	if c == nil {
		return updateprogram.HubConfig{}
	}
	return updateprogram.HubConfig{
		Present: true, Listen: c.Listen, PrivateOnly: c.Security.PrivateNetworkOnly, AutoUpdateNodes: c.AutoUpdateNodes, Development: c.Update.Development,
		DatabaseConfig: updateprogram.DatabaseConfig{Dir: c.dir, DatabaseURL: c.DatabaseURL, AssistantExternal: c.Assistant.External,
			AssistantStartsBuiltin: c.Assistant.StartsBuiltin(), AssistantServiceBound: c.Assistant.ServiceBound()},
	}
}

type (
	hubActivity struct{ h *Hub }
	hubWriters  struct{ h *Hub }
	hubNotifier struct{ h *Hub }
)

func (a hubActivity) Busy() []busyItem { return a.h.updateBusy() }
func (a hubActivity) RefusalBusy(refusal error, shown []busyItem) []busyItem {
	return a.h.idleRefusalBusy(refusal, shown)
}
func (a hubActivity) CheckIdle(reserve bool) error { return a.h.verifyIdleRoster(reserve) }
func (a hubActivity) CheckAssistantIdle() error {
	return a.h.assistantProc.Ask(func() error {
		return a.h.verifyIdleOf(true, func(owner string) bool { return owner == busAssistant })
	})
}

func (w hubWriters) PauseForSwitch(ctx context.Context) error { return w.h.pauseForSwitch(ctx) }
func (w hubWriters) PauseAll(ctx context.Context) error       { return w.h.pauseDevelopmentWriters(ctx) }
func (w hubWriters) Resume()                                  { w.h.resumeDevelopmentWriters() }

func (n hubNotifier) Broadcast(view updateView) { n.h.broadcast(newHubUpdateEvent(view)) }
func (n hubNotifier) Push(title, body string) {
	n.h.push.send(map[string]any{"aps": map[string]any{
		"alert": map[string]any{"title": title, "body": body}, "sound": "default", "thread-id": "hub_update",
	}}, "hub_update", nil)
}

// nodesEnabled is false without an updater: the persisted deployment policy has not been read.
func (u *updater) nodesEnabled() bool { return u != nil && u.coordinator.nodesEnabled() }

func (u *updater) start(ctx context.Context) { u.coordinator.start(ctx, u.controlledBoot != nil) }

func (u *updater) freshRelease(ctx context.Context) {
	if u != nil {
		u.coordinator.freshRelease(ctx)
	}
}
