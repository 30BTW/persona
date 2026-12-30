package node

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/claudemodels"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// A managed Claude Code provider's gateway models, as Claude Code's /model menu adds them when its gateway model
// discovery is on (modelswitch.GatewayDiscoveryVar), read by the node itself (#8417). Claude Code keeps the discovered list in one
// file per config directory (<config dir>/cache/gateway-models.json) for the base URL it fetched last, and its menu
// shows that list only while it is the running gateway's. It fetches in the background at startup, so the initialize
// answer claudemodels reads holds the list as the previous run left it: on a computer with two providers, each
// probe overwrote the other's, and a provider's gateway models showed on one computer and not on another. The node
// asks the gateway the way Claude Code does, so the picker shows the same list whichever provider was asked last.

// gatewayModelsTimeout bounds the node's own /v1/models request; it runs beside the CLI's start, which takes longer.
var gatewayModelsTimeout = 10 * time.Second

// gatewayEnv reads discovery settings from the node's environment, the user's settings env, and then the launcher's
// own env. A custom gateway using the default Claude profile takes custom headers only from its launcher.
func (n *Node) gatewayEnv(l proto.ManagedLauncher) map[string]string {
	ours := providerEnv(l, "", "", false)
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for k, v := range n.userSettingsEnv(map[string]any{"CLAUDE_CONFIG_DIR": ours["CLAUDE_CONFIG_DIR"]}) {
		if s, ok := settingsEnvString(v); ok {
			env[k] = s
		}
	}
	if claudemodels.UsesDefaultProfile(l) {
		// Inherited headers can include credentials for another gateway or replace this launcher's credentials.
		delete(env, "ANTHROPIC_CUSTOM_HEADERS")
	}
	for k, v := range ours {
		env[k] = v
	}
	return env
}

// settingsEnvString is a settings env value as Claude Code puts it in the environment.
func settingsEnvString(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case bool:
		if v {
			return "true", true
		}
		return "false", true
	case float64:
		b, _ := json.Marshal(v)
		return string(b), true
	}
	return "", false
}

// gatewayModels is what l's gateway lists for Claude Code's /model menu, nil when its discovery is off, it has no
// gateway or credential, or the gateway does not answer with a list (the CLI's own answer then stands alone).
func (n *Node) gatewayModels(ctx context.Context, l proto.ManagedLauncher) []proto.AgentModel {
	if l.Local || !l.MessagesBase() {
		return nil
	}
	base := modelswitch.GatewayModelsBaseURL(managedBaseURL(l))
	if base == "" || modelswitch.FirstPartyHost(base) {
		return nil
	}
	env := n.gatewayEnv(l)
	if !modelswitch.GatewayEnvOn(env[modelswitch.GatewayDiscoveryVar]) {
		return nil
	}
	// Discovery requires the provider's own credential (its key or one its env sets). A withheld provider has none
	// until its settings are pulled.
	ours := providerEnv(l, "", "", false)
	token, key := ours["ANTHROPIC_AUTH_TOKEN"], ours["ANTHROPIC_API_KEY"]
	if token == "" && key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, gatewayModelsTimeout)
	defer cancel()
	return modelswitch.FetchGatewayModels(ctx, gatewayClient(env), base, token, key, env["ANTHROPIC_CUSTOM_HEADERS"], func(msg string) {
		n.logf("launcher %s: %s", l.Name, nodekit.RedactSecrets(msg))
	})
}

// gatewayClient sends the request through the proxy env names for it (lower case first, as the runtime under Claude
// Code reads them) and follows no redirect, as Claude Code's own request does not.
func gatewayClient(env map[string]string) *http.Client {
	dt, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Client{Transport: http.DefaultTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	cfg := httpproxy.Config{
		HTTPProxy:  cmp.Or(env["http_proxy"], env["HTTP_PROXY"]),
		HTTPSProxy: cmp.Or(env["https_proxy"], env["HTTPS_PROXY"]),
		NoProxy:    cmp.Or(env["no_proxy"], env["NO_PROXY"]),
	}
	proxy := cfg.ProxyFunc()
	t := dt.Clone()
	t.Proxy = func(r *http.Request) (*url.URL, error) { return proxy(r.URL) }
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
