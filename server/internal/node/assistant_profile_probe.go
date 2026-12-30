package node

import (
	"context"
	"fmt"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
)

// The launcher probes on a message's path are kept in nodeassistant.ProfileProbeCache instead of taken again before
// every message (#8947) and at every start of its conversation's process (#9097). This root file keeps only the *Node
// adapters that execute probes, supply discovery script paths to ShellStamp, and run background renewal.

// keptProbe caches the launcher probe, or just the login shell environment when launcher is empty. The mprobe.Probe is
// shared: read it, never change it. ctx bounds only the wait: the shell is not stopped with it.
func (n *Node) keptProbe(ctx context.Context, launcher string, args ...string) (mprobe.Probe, error) {
	if err := ctx.Err(); err != nil {
		return mprobe.Probe{}, err
	}
	stamp, settled := shellStamp(n.home, launcher)
	val, err := nodeassistant.DefaultProfileProbeCache().Get(
		ctx, n.home, launcher, args, stamp, settled,
		func(probeCtx context.Context) (any, bool, error) {
			return n.takeProbeValue(probeCtx, launcher, args)
		},
	)
	p, _ := val.(mprobe.Probe) // with an error, the partial probe as the probe gave it (a caller reads its Shell)
	return p, err
}

func (n *Node) takeProbeValue(ctx context.Context, launcher string, args []string) (any, bool, error) {
	var p mprobe.Probe
	var err error
	if launcher == "" {
		p, err = mprobe.ShellEnvProbe(ctx, runLoginShellOutput)
	} else {
		p, err = n.launcherProbe(ctx, launcher, args...)
	}
	if err != nil {
		return p, false, err
	}
	accept := p.File == "" || (p.FileFP != "" && scriptProbeFingerprint(p.File, n.home) == p.FileFP)
	return p, accept, nil
}

// keepProbesFresh renews this node's kept probes in the background while it runs.
func (n *Node) keepProbesFresh(ctx context.Context) {
	nodeassistant.RunProfileProbeRenewLoop(ctx, n.renewKeptProbes)
}

// renewKeptProbes refreshes every due kept probe belonging to this node's home and returns how many it took.
func (n *Node) renewKeptProbes(ctx context.Context) int {
	return nodeassistant.DefaultProfileProbeCache().Renew(
		ctx, n.home,
		func(launcher string) (string, bool) { return shellStamp(n.home, launcher) },
		func(probeCtx context.Context, launcher string, args []string) (any, bool, error) {
			return n.takeProbeValue(probeCtx, launcher, args)
		},
	)
}

// launcherProfileEnv returns the environment the probe saw launcher set for the agent (mprobe.Probe.Env), or its failure. The map is shared: read it, never change it.
func (n *Node) launcherProfileEnv(ctx context.Context, launcher string) (map[string]string, error) {
	p, err := n.keptProbe(ctx, launcher)
	if err != nil {
		return nil, fmt.Errorf("launcher %q probe did not answer; refusing to select a profile or start a session: %w", launcher, err)
	}
	return p.Env, nil
}

// shellStamp hashes the node environment, shell startup files, and launcher wrapper scripts so edits invalidate cached
// probes immediately.
func shellStamp(home, launcher string) (stamp string, settled bool) {
	var extraScripts []string
	extraScripts = mprobe.DefaultDiscovery.StampScriptPaths(launcher)
	return nodeassistant.ShellStamp(home, launcher, extraScripts, func(p string) string {
		return scriptProbeFingerprint(p, home)
	})
}
