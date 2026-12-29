// Package codexmodels is the Codex CLI's models on this computer: which it lists, what a start uses by default, and one
// isolated request to one of them.
//
//persona:layer library
package codexmodels

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	family  = string(agentexec.FamilyCodex)
	homeEnv = "CODEX_HOME"
)

// Host reads the Codex configuration only the node has.
type Host interface {
	// AppServer is the script that starts an unmanaged launcher's app-server.
	AppServer(launcher string) string
	// CodexHome is the user's Codex directory, UserHome their own.
	CodexHome() string
	UserHome() string
}

// Catalog answers with the app-server's model/list and the config.toml of the launcher's own Codex home.
type Catalog struct {
	shell agentexec.LauncherShell
	facts agentexec.LauncherFacts
	host  Host
}

var (
	_ agentexec.ModelCatalog      = Catalog{}
	_ agentexec.ScopedCatalog     = Catalog{}
	_ agentexec.DefaultingCatalog = Catalog{}
)

// NewCatalog is the source of one node.
func NewCatalog(shell agentexec.LauncherShell, facts agentexec.LauncherFacts, host Host) Catalog {
	return Catalog{shell: shell, facts: facts, host: host}
}

// Scope is the Codex home launcher runs in and what its config.toml selects: another account's home, or an edited
// file, is another list.
func (c Catalog) Scope(ctx context.Context, launcher string) agentexec.CatalogScope {
	home, model, effort, stamp := c.config(ctx, launcher)
	return agentexec.CatalogScope{Key: "\x00" + home + "\x00" + model + "\x00" + stamp, Home: home, Model: model, Effort: effort}
}

func (c Catalog) config(ctx context.Context, launcher string) (home, model, effort, stamp string) {
	run, ok := c.facts.Run(ctx, launcher, false)
	if !ok || run.Agent != family || run.Shell == nil {
		return "", "", "", ""
	}
	env := maps.Clone(run.Shell)
	for _, key := range run.Unset {
		delete(env, key)
	}
	maps.Copy(env, run.Env)
	if _, managed := c.facts.Managed(launcher); !managed && env[homeEnv] != "" && !filepath.IsAbs(env[homeEnv]) {
		return "", "", "", ""
	}
	list := make([]string, 0, len(env))
	for k, v := range env {
		list = append(list, k+"="+v)
	}
	return modelswitch.CodexCatalogConfig(append([]string{family}, run.Args...), list, c.host.UserHome())
}

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	res, err := catalogsupport.WithModelCheck(
		func() error { return c.facts.PassesModel(ctx, ask.Launcher) },
		func() (proto.LauncherModels, error) { return c.list(ctx, ask.Launcher) },
	)
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	if ask.Launcher == family && len(res.Models) == 0 {
		res.Models = codexmodel.ReadHomeModels(cmp.Or(ask.Scope.Home, c.host.CodexHome()))
	}
	res.Models = modelswitch.ConfiguredCodexModelDefault(ask.Scope.Model, ask.Scope.Effort, res.Models)
	return agentexec.CatalogAnswer{Models: res}, nil
}

// list asks the CLI in an empty directory.
func (c Catalog) list(ctx context.Context, launcher string) (proto.LauncherModels, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return proto.LauncherModels{}, err
	}
	defer os.RemoveAll(dir)
	command, err := c.Command(ctx, launcher, dir)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	cmd, err := c.shell.Command(ctx, command)
	if err != nil {
		return proto.LauncherModels{}, err
	}
	models, err := catalogsupport.Dialog(ctx, launcher, cmd, c.shell.ErrorDetail, List)
	return proto.LauncherModels{Agent: family, Models: models}, err
}

// Command starts launcher's app-server in dir. A managed launcher skips the shell when the CLI and its interpreter are
// already available; a local one goes through it, whose rc files may export the credentials it uses.
func (c Catalog) Command(ctx context.Context, launcher, dir string) (agentexec.CatalogCommand, error) {
	m, managed := c.facts.Managed(launcher)
	out := agentexec.CatalogCommand{Dir: dir}
	if managed && !m.Local && c.shell.Direct(family) {
		out.Managed, out.Args = launcher, []string{"app-server"}
		run, _ := c.facts.Run(ctx, launcher, false)
		if _, own := run.Env[homeEnv]; m.BaseURL != "" && !own {
			// The user's own home can hold another gateway's account and model cache.
			home := filepath.Join(dir, "codex-home")
			if err := os.Mkdir(home, 0o700); err != nil {
				return out, fmt.Errorf("create temporary Codex home: %w", err)
			}
			out.Env = []string{homeEnv + "=" + home}
		}
		return out, nil
	}
	if managed || runtime.GOOS == "windows" {
		out.Script = c.shell.Launcher(launcher) + " app-server"
	} else {
		out.Script = c.host.AppServer(launcher)
	}
	return out, nil
}

// LocalDefault applies the config.toml of the launcher's home as it is now, also to a connected runtime's list.
func (c Catalog) LocalDefault(ctx context.Context, listed agentexec.CatalogListed) proto.LauncherModels {
	res := listed.Models
	_, managed := c.facts.Managed(listed.Launcher)
	home, model, effort, _ := c.config(ctx, listed.Launcher)
	home = cmp.Or(home, c.host.CodexHome())
	switch {
	case model != "":
		res.Models = modelswitch.ConfiguredCodexModelDefault(model, effort, res.Models)
	case !managed:
		res.Models = codexmodel.ApplyConfigDefaults(home, res.Models)
	}
	if !managed && home != "" {
		res.LocalDefault = codexmodel.LocalDefault(home, res.Models)
	}
	return res
}

// AdvertisesTier: the model selected in catalog, else its default one, offers service tier. Codex accepts an
// unadvertised tier without complaining, so its arguments alone are no proof.
func AdvertisesTier(catalog proto.LauncherModels, selected, tier string) bool {
	if catalog.Agent != family {
		return false
	}
	for _, m := range catalog.Models {
		if selected == "" && !m.Default || selected != "" && m.ID != selected && m.Resolved != selected && !slices.Contains(m.Aliases, selected) {
			continue
		}
		return slices.ContainsFunc(m.ServiceTiers, func(t proto.ServiceTier) bool { return t.ID == tier })
	}
	return false
}
