package node

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/quota"
)

// launcherQuotaDo sends a quota request to a launcher's gateway (quota.Do in production; a test substitutes a fake).
type launcherQuotaDo func(ctx context.Context, client *http.Client, base, key string, req quota.Request) (quota.Response, error)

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
		return launcherQuotaProbeAnswer(err)
	}
	return launcherQuotaAnswer(ctx, p, req, quota.Do)
}

// launcherQuotaProbeAnswer maps a probe failure to the quota RPC answer. errProbeUnseen means the launcher reaches an
// agent through a script/absolute path the probe could not stand in for: nothing is known of its gateway, which is
// the same unsupported condition as an empty base. Any other probe failure stays a hard error.
func launcherQuotaProbeAnswer(err error) (any, error) {
	if errors.Is(err, errProbeUnseen) {
		return launcherQuotaUnsupported(), nil
	}
	return nil, err
}

// launcherQuotaAnswer is the decision after a successful probe, split out so the gateway call can be faked in tests.
func launcherQuotaAnswer(ctx context.Context, p Probe, req *quota.Request, do launcherQuotaDo) (any, error) {
	base := firstNonEmpty(p.Env["ANTHROPIC_BASE_URL"], p.Env["OPENAI_BASE_URL"])
	key := firstNonEmpty(p.Env["ANTHROPIC_AUTH_TOKEN"], p.Env["ANTHROPIC_API_KEY"], p.Env["OPENAI_API_KEY"])
	if base == "" {
		return launcherQuotaUnsupported(), nil
	}
	if req == nil {
		root, err := quota.Root(base)
		if err != nil {
			return nil, err
		}
		return map[string]any{"base_url": root.String(), "has_key": key != ""}, nil
	}
	if key == "" {
		return nil, errors.New("这个启动器没有 Key")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return do(ctx, &http.Client{Timeout: 25 * time.Second}, base, key, *req)
}

// launcherQuotaUnsupported is the req==nil metadata shape with no gateway: the manager (assistant/models/models_hub.go) turns
// the empty base into the structured no_gateway answer, and the web shows the unsupported state.
func launcherQuotaUnsupported() map[string]any {
	return map[string]any{"base_url": "", "has_key": false}
}
