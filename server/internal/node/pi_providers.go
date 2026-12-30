package node

// pi and Persona's model providers (#8194). The pure catalog-to-pi mapping lives in
// server/internal/node/agentexec/light/provider.go; this file keeps the Node-side secret pulls (ensureManaged) and the
// manager default lookup over the node's peer.

import (
	"context"
	"slices"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/machineops"
)

var (
	piProviderPull      = 20 * time.Second
	piAgentsDefaultWait = 5 * time.Second
)

// piProvidersFor answers launcher.pi: the providers for a request that carries the launch key, the same refusal as
// launcher.env's for any other.
func (n *Node) piProvidersFor(ctx context.Context, req sockRequest) any {
	if refused := n.launchKeyRefusal(req); refused != nil {
		return refused
	}
	return n.piProviders(ctx)
}

// piProviders are the catalog's providers pi can use, with their secrets, pulled where they were not yet. A provider
// the manager refuses (its own-service rule, a key that did not resolve) or cannot be asked for is skipped with why;
// one out of this computer's scope was never named to this node, so it is not even skipped.
func (n *Node) piProviders(ctx context.Context) light.ProvidersAnswer {
	names := make([]string, 0)
	for _, l := range n.managed.CatalogEntries() {
		if l.PiAPI() != "" {
			names = append(names, l.Name)
		}
	}
	slices.Sort(names)
	out := light.PullProviders(ctx, names, light.ProviderPullDeps{
		EnsureManaged:   n.ensureManaged,
		ManagedLauncher: n.managed.Launcher,
		AwayError:       machineops.ManagerAwayError,
		PullTimeout:     piProviderPull,
	})
	if len(out.Providers) > 0 {
		out.Default = n.piAgentsDefault(ctx, out.Providers)
	}
	return out
}

// piAgentsDefault is Model Settings › Agents for pi: the manager names the provider and model (names only), and it
// counts when that provider is one of providers. nil otherwise (an older manager, Agents on another launcher).
func (n *Node) piAgentsDefault(ctx context.Context, providers []light.Provider) *light.Default {
	peer := n.peer
	if peer == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, piAgentsDefaultWait)
	defer cancel()
	var res struct {
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
		Effort   string `json:"effort"`
	}
	if err := peer.Call(ctx, "launchers.agents_default", map[string]any{}, &res); err != nil || res.Launcher == "" {
		return nil
	}
	return light.DefaultOf(providers, res.Launcher, res.Model, res.Effort)
}
