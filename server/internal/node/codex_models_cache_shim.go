package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodels"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Codex model-cache/config persistence and reconciliation core lives in
// agentexec/codex/codexmodel (node-free). This file keeps the node refusal
// payload for invalid config and the Node/process launcher/CLI probes.

// validateCodexConfigModel fails fast when <home>/config.toml sets a non-empty `model` that is not a valid slug.
func validateCodexConfigModel(home string) error {
	raw := codexmodel.ReadConfigRawModel(home)
	if raw == "" || proto.ValidModelID(raw) {
		return nil
	}
	data := map[string]any{"model": raw}
	sug := codexmodel.SuggestSlug(home, raw)
	var msg string
	if sug != "" {
		data["suggestion"] = sug
		msg = fmt.Sprintf("Codex config.toml sets invalid model %q (use slug %q instead). Fix it in Settings › Codex Settings or pick an explicit model.", raw, sug)
	} else {
		msg = fmt.Sprintf("Codex config.toml sets invalid model %q. Fix it in Settings › Codex Settings or pick an explicit model.", raw)
	}
	return refusal(proto.CodeCodexInvalidConfigModel, msg, data)
}

// readCodexHomeModelEfforts reads effort metadata (including hidden models) from <home>/models_cache.json.
func readCodexHomeModelEfforts(home string) (map[string]agentexec.CodexModelEfforts, bool) {
	leaf, ok := codexmodel.ReadHomeModelEfforts(home)
	if !ok {
		return nil, false
	}
	out := make(map[string]agentexec.CodexModelEfforts, len(leaf))
	for k, v := range leaf {
		out[k] = agentexec.CodexModelEfforts{Levels: v.Levels, Def: v.Def, Tiers: v.Tiers}
	}
	return out, len(out) > 0
}

func (n *Node) codexAppLauncherModels(ctx context.Context, refresh bool) (proto.LauncherModels, error) {
	home := n.codexHome()
	_, model, effort, stamp := modelswitch.CodexCatalogConfig(nil, []string{"CODEX_HOME=" + home}, n.home)
	key := n.home + "\x00" + codexAppLauncher + "\x00codex\x00" + home + "\x00" + stamp
	res, err := readLauncherModelsCache(key, refresh, nil, func() (proto.LauncherModels, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), launcherModelsTimeout)
		defer cancel()
		var models []proto.AgentModel
		if cli, err := codexAppCLI(); err == nil && cli != "" {
			models, _ = queryCodexCLIModels(ctx, cli, home)
		}
		if len(models) == 0 {
			models = codexmodel.ReadHomeModels(home)
		}
		if models == nil {
			models = []proto.AgentModel{}
		}
		return proto.LauncherModels{Agent: "codex", Models: modelswitch.ConfiguredCodexModelDefault(model, effort, models)}, nil
	})
	if err != nil {
		return proto.LauncherModels{}, err
	}
	if home != "" {
		if model != "" {
			res.Models = modelswitch.ConfiguredCodexModelDefault(model, effort, res.Models)
		} else {
			res.Models = codexmodel.ApplyConfigDefaults(home, res.Models)
		}
		res.LocalDefault = codexmodel.LocalDefault(home, res.Models)
	}
	if !codexdesktop.CodexDesktopBusAvailable(home) {
		res.Locked = codexAppModelLocked
	}
	return res, nil
}

func queryCodexCLIModels(ctx context.Context, cli, home string) ([]proto.AgentModel, error) {
	cmd := exec.CommandContext(ctx, cli, "app-server")
	cmd.Dir = os.TempDir()
	if home != "" {
		cmd.Env = append(desktopSeedEnv(os.Environ()), "CODEX_HOME="+home)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		_ = in.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	return codexmodels.List(in, out)
}
