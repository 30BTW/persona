package node

import (
	"context"
	"maps"
	"os"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

type runtimeCacheExecutionKey struct{}

// agyWarmRuntime is the Antigravity runtime launcher's conversations run on, nil when it is no Antigravity launcher's.
func (n *Node) agyWarmRuntime(launcher string) *runtimeConn {
	if h := n.assistantRuntime(launcher); h != nil && h.agent() == agyAgent {
		return h
	}
	return nil
}

// agyCacheWarmResources resolves the Cloud Code upstream for an agy runtime.
func (n *Node) agyCacheWarmResources(h *runtimeConn, launcher string, c assistantCompaction, e modelExecution, excluded bool) (runnerproto.Resources, nodeassistant.WarmRoute, string, bool) {
	var none nodeassistant.WarmRoute
	if !localAgyCompactionRuntime(h) || !h.assistantEnvironment() || excluded || e.Strict || e.CacheKeepalive == nil || !e.CacheKeepalive.Enabled || !e.CacheKeepalive.Valid() || !e.CacheKeepalive.CloudCode.Enabled || !c.endpointKnown {
		return runnerproto.Resources{}, none, "", false
	}
	b := n.cacheWarmPool()
	b.SetEnabled(true)
	ch, err := n.agyChannelForRuntime(context.Background(), h, launcher)
	if err != nil {
		return runnerproto.Resources{}, none, "", false
	}
	env, authMode := envListToMap(os.Environ()), "oauth"
	if ch != nil {
		authMode = ch.AuthMode
		maps.Copy(env, ch.Env)
	}
	upstream, ok := nodeassistant.AgyWarmUpstream(authMode, env)
	if !ok {
		return runnerproto.Resources{}, none, "", false
	}
	route := nodeassistant.NewWarmRoute(launcher, upstream)
	stamp := n.cacheWarmLauncherStamp(launcher)
	if b.Breaker().Bypassed(route, stamp) {
		return runnerproto.Resources{}, route, stamp, false
	}
	return runnerproto.Resources{CachePolicy: e.CacheKeepalive, CacheUpstream: upstream,
		ProxyEnv: nodeassistant.ResolveProxyEnvFromLayers(nil, env, nodeassistant.ProxyEnvKeys())}, route, stamp, true
}

// agyCacheWarmEnvironment builds the worker environment for an agy session. A lease starts before the runtime assigns
// its id and is bound only after a successful start.
func (n *Node) agyCacheWarmEnvironment(h *runtimeConn, id, launcher string, ch *agyChannelSpec, env map[string]string, excluded bool, e modelExecution) (map[string]string, func(), func(string), bool) {
	keep, bindNone := func() {}, func(string) {}
	b := n.cacheWarmPool()
	c := assistantCompaction{endpointKnown: true}
	resources, _, _, ok := n.agyCacheWarmResources(h, launcher, c, e, excluded)
	if !ok {
		n.forgetCacheWarm(id)
		if proxy := b.Proxy(id); proxy != nil && proxy.Tripped() {
			return env, keep, func(string) { b.Retire(id, proxy) }, true
		}
		return env, keep, bindNone, false
	}
	p := b.Serving(id, launcher, n.executionFingerprint(launcher, modelExecution{}), e.Execution)
	fresh := p == nil
	if fresh {
		started := n.startCacheWarm(id, launcher, c, e, excluded)
		if started == nil {
			return env, keep, bindNone, false
		}
		p = started
	}
	result := maps.Clone(env)
	if result == nil {
		result = map[string]string{}
	}
	result["CLOUD_CODE_URL"] = p.BaseURL()
	upper, lower := addNoProxy(nodeassistant.CacheProxyLoopbackNoProxy, func(k string) string {
		if v := result[k]; v != "" {
			return v
		}
		return resources.ProxyEnv[k]
	})
	result["NO_PROXY"], result["no_proxy"] = upper, lower
	// Channel settings override per-worker settings in the companion. Keep both consistent.
	if ch != nil {
		ch.Env = maps.Clone(ch.Env)
		if ch.Env == nil {
			ch.Env = map[string]string{}
		}
		ch.Env["CLOUD_CODE_URL"] = p.BaseURL()
		ch.Env["NO_PROXY"], ch.Env["no_proxy"] = upper, lower
		ch.Rev = agyChannelEnvHash(ch.Env)
	}
	if !fresh {
		return result, keep, bindNone, false
	}
	bound := false
	release := func() {
		if !bound {
			p.Close()
		}
	}
	bind := func(session string) {
		if session != "" && !bound {
			bound = true
			b.Put(session, p, launcher, e.Execution, n.executionFingerprint(launcher, modelExecution{}))
		}
	}
	if id != "" {
		bind(id)
	}
	return result, release, bind, id != ""
}
