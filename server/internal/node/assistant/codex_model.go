// Wave 12-3 managed Codex default model resolution. When a managed custom-gateway
// Codex launcher starts with no explicit model and no configured default model,
// this selects a usable chat model from the gateway/launcher catalog (or fails
// fast when the catalog is empty or unusable) instead of letting Codex CLI fall
// back to an unrecognized built-in OpenAI model name.
package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// liveCodexCatalogTimeout bounds live app-server model/list probing so a slow
// or stalled gateway cannot exhaust the full startup handshake budget.
const liveCodexCatalogTimeout = 12 * time.Second

var codexModelValueFlags = map[string]bool{
	"-m": true, "--model": true,
	"-c": true, "--config": true,
	"-p": true, "--profile": true,
	"-C": true, "--cd": true,
	"-a": true, "--ask-for-approval": true,
	"-s": true, "--sandbox": true,
	"-i": true, "--image": true,
	"--add-dir": true, "--enable": true, "--disable": true,
	"--local-provider": true, "-o": true, "--output-last-message": true,
	"--output-schema": true, "--color": true,
	"--remote": true, "--remote-auth-token-env": true,
}

func isOfficialOpenAIGateway(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	switch host {
	case "api.openai.com", "chatgpt.com", "chat.openai.com":
		return true
	default:
		return false
	}
}

// envLookup returns the first matching entry for key in env, matching POSIX
// getenv and node envValue semantics.
func envLookup(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, kv := range env {
		if after, ok := strings.CutPrefix(kv, prefix); ok {
			return after, true
		}
	}
	return "", false
}

func codexHasLocalProviderFlag(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return false
		}
		if a == "--local-provider" || strings.HasPrefix(a, "--local-provider=") {
			return true
		}
		if codexModelValueFlags[a] && i+1 < len(args) {
			i++
		}
	}
	return false
}

// NeedsManagedCodexCatalogModel reports whether l is a managed custom-gateway
// Codex launcher whose configuration leaves the default model unset.
func NeedsManagedCodexCatalogModel(l proto.ManagedLauncher, env []string) bool {
	if l.Local || l.Kind == "api" || l.Kind == proto.KindFallback || l.AgentType() != "codex" {
		return false
	}
	if strings.TrimSpace(l.Model) != "" || codexstart.ChoosesProvider(l.Args) || codexstart.HasModelOrProfile(l.Args, codexModelValueFlags) || codexHasLocalProviderFlag(l.Args) {
		return false
	}
	base, ok := envLookup(env, "OPENAI_BASE_URL")
	if !ok {
		base = l.LaunchBaseURL()
	}
	base = strings.TrimSpace(base)
	return base != "" && !isOfficialOpenAIGateway(base)
}

// PickManagedCodexCatalogModel returns the first usable chat model ID from models.
func PickManagedCodexCatalogModel(models []proto.ProviderModel) string {
	for _, m := range models {
		if id := strings.TrimSpace(m.ID); proto.GatewayChatModelID(id) {
			return id
		}
	}
	return ""
}

// PickLiveCodexCatalogModel queries Codex app-server model/list (when backed by
// a gateway model_catalog_url) with a bounded sub-timeout and selects the
// gateway's default usable chat model, or the first usable visible chat model
// if none is marked default.
func PickLiveCodexCatalogModel(ctx context.Context, call codex.ModelCall) (string, error) {
	return pickLiveCodexCatalogModel(ctx, call, liveCodexCatalogTimeout)
}

func pickLiveCodexCatalogModel(ctx context.Context, call codex.ModelCall, timeout time.Duration) (string, error) {
	listCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	first := ""
	cursor := ""
	for page := 0; page < 20; page++ {
		if err := listCtx.Err(); err != nil {
			if ctx.Err() == nil && first != "" {
				return first, nil
			}
			return "", err
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res struct {
			Data []struct {
				Model     string `json:"model"`
				ID        string `json:"id"`
				Hidden    bool   `json:"hidden"`
				IsDefault bool   `json:"isDefault"`
			} `json:"data"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := call(listCtx, "model/list", params, &res); err != nil {
			if ctx.Err() == nil && first != "" {
				return first, nil
			}
			return "", err
		}
		for _, m := range res.Data {
			if m.Hidden {
				continue
			}
			id := strings.TrimSpace(m.Model)
			if id == "" {
				id = strings.TrimSpace(m.ID)
			}
			if !proto.GatewayChatModelID(id) {
				continue
			}
			if m.IsDefault {
				return id, nil
			}
			if first == "" {
				first = id
			}
		}
		if res.NextCursor == nil || *res.NextCursor == "" || *res.NextCursor == cursor {
			break
		}
		cursor = *res.NextCursor
	}
	return first, nil
}

func codexCmdHasCatalogURL(cmd *exec.Cmd) bool {
	if cmd == nil {
		return false
	}
	for _, arg := range cmd.Args {
		if strings.Contains(arg, "model_catalog_url=") {
			return true
		}
	}
	return false
}

// ResolveCodexStartModel validates native Codex config.toml defaults and, for
// new threads on a managed custom-gateway Codex launcher with omitted model,
// dynamically selects a usable catalog model or fails fast with a structured
// refusal when no usable model exists.
func ResolveCodexStartModel(
	ctx context.Context,
	agent, launcher, requestedModel string,
	resume bool,
	codexHome string,
	cmd *exec.Cmd,
	validateConfig func(string) error,
	managed func(string) (proto.ManagedLauncher, bool),
	managedEnv func(proto.ManagedLauncher) []string,
	call codex.ModelCall,
) (string, error) {
	if requestedModel != "" {
		return requestedModel, nil
	}
	if agent != "codex" {
		return "", nil
	}
	if launcher == "" || launcher == "codex" {
		if validateConfig != nil {
			return "", validateConfig(codexHome)
		}
		return "", nil
	}
	if resume || managed == nil {
		return "", nil
	}
	provider, ok := managed(launcher)
	if !ok {
		return "", nil
	}
	var env []string
	if managedEnv != nil {
		env = managedEnv(provider)
	}
	if !NeedsManagedCodexCatalogModel(provider, env) {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var liveErr error
	if call != nil && codexCmdHasCatalogURL(cmd) {
		picked, err := PickLiveCodexCatalogModel(ctx, call)
		if err == nil && picked != "" {
			return picked, nil
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			liveErr = err
		}
	}
	if picked := PickManagedCodexCatalogModel(provider.Models); picked != "" {
		return picked, nil
	}
	if liveErr != nil {
		return "", fmt.Errorf("codex model/list: %w", liveErr)
	}
	data, _ := json.Marshal(map[string]any{"launcher": provider.Name, "retryable": false, "delivered": "none"})
	return "", &rpc.Error{
		Code:    "codex_default_model_unavailable",
		Message: i18n.T(i18n.From(ctx), "rpc-errors.codex_default_model_unavailable", i18n.Args{"launcher": provider.Name}),
		Data:    data,
	}
}
