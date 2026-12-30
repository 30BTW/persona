package node

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// The models a launcher's agent offers, for "New Agent"'s model picker (docs/assistant/model-config.md "Choosing a model for a new Agent"): the
// list its own /model menu shows. That list is in no config file — settings.json and config.toml hold the default
// model and the gateway; the CLI makes the list from its aliases and what the gateway's /models answers — so the node
// asks the CLI itself, run the way the launcher runs it. Each CLI has a source that knows how (model_adapters.go); this
// file picks it once, keeps its answer and sets its deadline. Nothing is sent to a model.

// launcherModelsTTL: a list is kept this long per launcher (and managed launcher's settings); refresh skips it.
const launcherModelsTTL = 10 * time.Minute

// launcherModelsStale: a list older than launcherModelsTTL but younger than this is still answered at once, while the CLI
// is asked again in the background for the next ask (#1501): asking takes seconds (the login shell, the CLI's start,
// the gateway's /models) and the picker would wait for it every ten minutes. A changed launcher has a new key
// (catalogFingerprint), so it is never answered with its old list.
const launcherModelsStale = 24 * time.Hour

// launcherModelsTimeout covers a slow ~/.zshrc, the CLI's start and the gateway's /models.
var launcherModelsTimeout = 45 * time.Second

// Only the direct model probe asks personad launch to use the npm script's paired interpreter.
const managedModelProbeEnv = "PERSONA_MANAGED_MODEL_PROBE"

// modelCheckProbe is the model the override check asks the launcher to pass on (model_probe.go): any name the
// launcher does not fix itself.
const modelCheckProbe = "persona-model-override-check"

var launcherModelsCache = struct {
	sync.Mutex
	at     map[string]time.Time
	got    map[string]proto.LauncherModels
	flight singleflight.Group
}{at: map[string]time.Time{}, got: map[string]proto.LauncherModels{}}

// launcherModels is the launcher's model list. agentType is the agent the user said the launcher runs (the hub's
// machine config); empty: what it runs. A launcher whose agent has no list to ask for (a compatible CLI, a runtime's) answers
// with its agent and no models.
func (n *Node) launcherModels(ctx context.Context, name, agentType string, refresh bool) (proto.LauncherModels, error) {
	if !validNodeLauncherName(name) && n.runtimeOf(name) == nil {
		return proto.LauncherModels{}, fmt.Errorf("invalid launcher %q", name)
	}
	if proto.IsExternalLauncher(name) {
		return n.externalLauncherModels(ctx, name, refresh)
	}
	if strings.HasPrefix(name, agyProfilePrefix) {
		if _, err := n.agyChannelFor(ctx, name); err != nil {
			return proto.LauncherModels{}, err
		}
		result := proto.LauncherModels{Agent: agyAgent, Models: []proto.AgentModel{}}
		if h := n.runtimeOf(name); h != nil {
			return n.liveRuntimeModels(ctx, h, agyAgent, name, refresh, result)
		}
		return result, nil
	}
	if isDesktopLauncher(name) {
		return n.claudeDesktopLauncherModels(ctx, refresh)
	}
	if isCodexAppLauncher(name) {
		return n.codexAppLauncherModels(ctx, refresh)
	}
	// A runtime's launcher, as a start in ctx's host runs it (where that host's engine runs only its own launchers, its
	// provider of the name, #8140): static advertisement or native discovery.
	h, runtimeName := n.runtimeOfIn(ctx, name), name
	if h == nil {
		h = n.modelCatalogRuntime(name)
	}
	if h == nil {
		if m, ok := n.managed.Launcher(name); ok && m.AgentType() == agyAgent {
			h, runtimeName = n.runtimes.launcherRuntime(agyAgent), agyAgent
		}
	}
	if h != nil && !n.usesAgyPane(ctx, name, agentType) {
		res, _ := launcherModelsOf(h, runtimeName)
		if assistantLauncherPurpose(ctx) && h.id() == agyAgent && hasDiscoveredAgyWrapperEnv(name) {
			runtimeName = agyAgent
			// The native catalog belongs to a different account when live discovery is unavailable.
			res = proto.LauncherModels{Agent: agyAgent}
		}
		res, err := n.liveRuntimeModels(ctx, h, runtimeName, name, refresh, res)
		if err != nil {
			return res, err
		}
		return n.withLocalDefault(ctx, name, true, res), nil
	}
	return n.catalogModels(ctx, name, n.launcherModelsAgent(ctx, name, agentType), refresh)
}

// catalogModels asks the source of the CLI launcher name runs, or answers with what it kept of it. Which CLI that is
// decides nothing here.
func (n *Node) catalogModels(ctx context.Context, name, agent string, refresh bool) (proto.LauncherModels, error) {
	source, ok := n.modelCatalog(agent)
	if !ok {
		return n.withLocalDefault(ctx, name, false, proto.LauncherModels{Agent: agent, Models: []proto.AgentModel{}}), nil
	}
	ask := agentexec.CatalogAsk{Launcher: name, Refresh: refresh}
	if scoped, ok := source.(agentexec.ScopedCatalog); ok {
		ask.Scope = scoped.Scope(ctx, name)
	}
	if ask.Scope.Unkept {
		answer, err := source.Models(ctx, ask)
		return answer.Models, err
	}
	key := n.home + "\x00" + name + "\x00" + agent + "\x00" + n.catalogFingerprint(name) + ask.Scope.Key
	var notify bool
	stored := func() {
		if notify {
			n.notifySessionsSoon()
		}
	}
	res, err := readLauncherModelsCache(key, refresh, stored, func() (proto.LauncherModels, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), launcherModelsTimeout)
		defer cancel()
		answer, err := source.Models(ctx, ask)
		if errors.Is(err, agentexec.ErrCatalogSilent) {
			err = fmt.Errorf("%s 在 %d 秒内没有给出模型列表", name, int(launcherModelsTimeout.Seconds()))
		}
		notify = answer.Notify
		return answer.Models, err
	})
	if err != nil {
		fallback, ok := source.(agentexec.CatalogFallback)
		if !ok || ctx.Err() != nil {
			return proto.LauncherModels{}, err
		}
		retry := fallback.Fallback(ctx, ask, err)
		if retry == nil {
			return proto.LauncherModels{}, err
		}
		if res, ok = n.retryLauncherModels(ctx, key, refresh, retry); !ok {
			return proto.LauncherModels{}, err
		}
	}
	return n.withLocalDefault(ctx, name, false, res), nil
}

// retryLauncherModels reads a list from its source's second place. It is answered and not kept: the CLI is asked first
// again next time, and the list kept under key goes when it was to be refreshed or is too old to show.
func (n *Node) retryLauncherModels(ctx context.Context, key string, refresh bool, retry agentexec.CatalogRetry) (proto.LauncherModels, bool) {
	launcherModelsCache.Lock()
	seen := launcherModelsCache.at[key]
	launcherModelsCache.Unlock()
	got := launcherModelsCache.flight.DoChan("retry\x00"+retry.Key(), func() (any, error) {
		answer, err := retry.Models(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		launcherModelsCache.Lock()
		// A list the CLI gave meanwhile is newer than this one and stays.
		if at, ok := launcherModelsCache.at[key]; ok && at.Equal(seen) && (refresh || time.Since(at) >= launcherModelsStale) {
			delete(launcherModelsCache.at, key)
			delete(launcherModelsCache.got, key)
		}
		launcherModelsCache.Unlock()
		if answer.Notify {
			n.notifySessionsSoon()
		}
		return answer.Models, nil
	})
	select {
	case r := <-got:
		res, ok := r.Val.(proto.LauncherModels)
		return res, ok && r.Err == nil
	case <-ctx.Done():
		return proto.LauncherModels{}, false
	}
}

func readLauncherModelsCache(key string, refresh bool, onStore func(), load func() (proto.LauncherModels, error)) (proto.LauncherModels, error) {
	launcherModelsCache.Lock()
	at, ok := launcherModelsCache.at[key]
	cached := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	ask := func() (any, error) {
		res, err := load()
		if err != nil {
			return nil, err
		}
		launcherModelsCache.Lock()
		if len(launcherModelsCache.got) > 64 {
			launcherModelsCache.at, launcherModelsCache.got = map[string]time.Time{}, map[string]proto.LauncherModels{}
		}
		launcherModelsCache.at[key], launcherModelsCache.got[key] = time.Now(), res
		launcherModelsCache.Unlock()
		if onStore != nil {
			onStore()
		}
		return res, nil
	}
	if ok && !refresh {
		switch age := time.Since(at); {
		case age < launcherModelsTTL:
			return cached, nil
		case age < launcherModelsStale:
			// The kept list now, a fresh one for the next ask; an ask already running is joined, not repeated. A failed
			// one leaves the kept list as it was.
			launcherModelsCache.flight.DoChan(key, ask)
			return cached, nil
		}
	}
	v, err, _ := launcherModelsCache.flight.Do(key, ask)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	return v.(proto.LauncherModels), nil
}

// withLocalDefault completes a list with what its CLI's own configuration on this computer selects. connected: a
// runtime gave the list.
func (n *Node) withLocalDefault(ctx context.Context, name string, connected bool, res proto.LauncherModels) proto.LauncherModels {
	source, _ := n.modelCatalog(res.Agent)
	configured, ok := source.(agentexec.DefaultingCatalog)
	if !ok {
		res.LocalDefault = nil
		return res
	}
	return configured.LocalDefault(ctx, agentexec.CatalogListed{Launcher: name, Connected: connected, Models: res})
}

// knownLauncher: asking a launcher for its models runs it under the login shell, so only what this machine offers as a
// launcher is asked. One the hub's hub.json names (a wrapper the node may not list) is the hub's to vouch for.
// runnableLauncher: what the hub asks about a launcher (its probe, gateway, models, whether it forwards --model) runs it in
// a login shell as `( name … )`, so it is asked only of a launcher this machine offers (knownLauncher) or one the hub's
// hub.json names (configured). Any other word would run as a command: `reboot` (#1185).
func (n *Node) runnableLauncher(ctx context.Context, name string, configured bool) error {
	if strings.HasPrefix(name, agyProfilePrefix) {
		_, err := n.agyChannelFor(ctx, name)
		return err
	}
	if proto.IsExternalLauncher(name) {
		_, err := n.externalInventoryTarget(ctx, name, false)
		return err
	}
	if configured || n.knownLauncher(ctx, name) {
		return nil
	}
	return fmt.Errorf("unknown launcher %q", name)
}

func (n *Node) knownLauncher(ctx context.Context, name string) bool {
	if proto.IsExternalLauncher(name) {
		_, err := n.externalInventoryTarget(ctx, name, false)
		return err == nil
	}
	if name == "claude" || name == traexAgent {
		return true
	}
	if _, ok := n.managed.Launcher(name); ok {
		return true
	}
	if isDesktopLauncher(name) {
		_, offered := n.withDesktopLauncher(nil)
		return offered
	}
	if isCodexAppLauncher(name) {
		_, offered := n.withCodexAppLauncher(nil)
		return offered
	}
	if n.modelCatalogRuntime(name) != nil || shellLauncherNames()[name] {
		return true // a runtime's live catalog or the shell's last list: no shell is needed to learn the models
	}
	list, err := n.launchers(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name })
}

// launcherModelsAgent is the agent the launcher runs: the user's word for it, else what the node knows of it.
func (n *Node) launcherModelsAgent(ctx context.Context, name, agentType string) string {
	switch {
	case agentType != "":
		return agentType
	case name == "claude":
		return "claude"
	case name == traexAgent:
		return traexAgent
	}
	if m, ok := n.managed.Launcher(name); ok {
		return m.AgentType()
	}
	if kind := n.agentKindOf(name, ""); kind == agyAgent || kind == cursorAgent {
		return kind
	}
	if _, ok := n.codexLauncher(ctx, name); ok {
		return "codex"
	}
	if !shellLauncherNames()[name] {
		if h := n.modelCatalogRuntime(name); h != nil {
			launcher, _ := h.launcherNamed(name)
			if launcher.Agent != "" {
				return launcher.Agent
			}
			return h.agent()
		}
	}
	if d, _ := n.launcherProbeCached(ctx, name); d.Agent != "" {
		return d.Agent
	}
	return "claude" // a probe that failed: as claude, like every other start
}
