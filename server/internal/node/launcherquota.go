package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/quota"
)

// launcherHTTP is how a quota plugin on the hub reads a ~/.zshrc launcher's quota (docs/extensions/extensions.md "Quota"): the probe
// gives the gateway and the key the launcher sets; this machine sends the plugin's request to that gateway only (the
// address is the one this machine reaches it by) with the key put in for ${launcher_key}, and answers with the key
// taken out. The key never leaves the machine and the plugin never sees it. Without a request: the gateway's address,
// for the plugin to know which gateway it is asked about.
//
// A launcher whose gateway cannot be inferred (it uses the default official API, is an Orca/runtime bridge launcher,
// or is a wrapper script the probe's stubs cannot see into) is not a failed call: the metadata answer comes back with
// an empty base_url (and has_key false), which the manager maps to HTTP 200 {unsupported:true} the page renders as a
// graceful "quota cannot be probed" state instead of a 502.
func (n *Node) launcherHTTP(ctx context.Context, name string, req *quota.Request) (any, error) {
	p, err := n.launcherProbe(ctx, name)
	if err != nil {
		meta, handled, perr := usagequota.ProbeAnswer(err)
		if handled {
			return map[string]any{"base_url": meta.BaseURL, "has_key": meta.HasKey}, nil
		}
		return nil, perr
	}
	result, err := usagequota.QuotaAnswer(ctx, p.Env, p.KeyHelper, req, quota.Do,
		func(ctx context.Context, keyHelper string) (string, error) {
			return orchestrator.RunKeyHelper(ctx, keyHelper, p.Env, n.home, orchestrator.DefaultKeyHelperTimeout, killGroupOnCancel)
		})
	if err != nil {
		return nil, err
	}
	if result.Response != nil {
		return *result.Response, nil
	}
	return map[string]any{"base_url": result.Metadata.BaseURL, "has_key": result.Metadata.HasKey}, nil
}
