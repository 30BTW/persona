// Package agymodels is the Antigravity CLI's model list on this computer: what `agy models` prints for a terminal
// pane, and what the local companion lists when the CLI cannot say and both are signed in to the same account.
//
//persona:layer library
package agymodels

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

const family = string(agentexec.FamilyAgy)

// Host reads the Antigravity facts only the node has, and keeps what a list says of context windows and efforts.
type Host interface {
	// CompanionOnly: the request is for the companion's account, which no terminal list may stand in for.
	CompanionOnly(ctx context.Context) bool
	// OwnConfig: launcher runs on the user's own configuration here.
	OwnConfig(launcher string) bool
	// DataRoot is the CLI's data folder: its sign-in and settings.
	DataRoot() string
	// Window reads a context window from a column of the list.
	Window(column string) int
	// Record keeps a list's efforts and windows for the rows of running panes and says whether that changed any.
	Record(models []proto.AgentModel, windows map[string]int) bool
	// PaneLive: an agy pane runs now.
	PaneLive() bool
}

// NativeAccount proves that the CLI and the companion are signed in to this node's one account.
type NativeAccount interface {
	// LauncherVerified: `agy` is the installed CLI itself, with no alias, wrapper or startup file that picks an account.
	LauncherVerified(ctx context.Context, refresh bool) bool
	// LauncherStamp is the state of the shell's startup files, and LauncherUnchanged that `agy` is still so under it.
	LauncherStamp() string
	LauncherUnchanged(stamp string) bool
	// Companion is the local companion that uses dataRoot.
	Companion(dataRoot string) (Companion, bool)
}

// Companion is one connection of the local companion at one generation of its account.
type Companion interface {
	ID() string
	Models(ctx context.Context, refresh bool) (proto.LauncherModels, error)
	// Same: the connection and its account are still those that were found.
	Same() bool
}

// native orders the companion's lists against the CLI's and remembers a sign-out, per data folder.
var native agy.NativeFallbackCoordinator

// Catalog answers with the CLI's list.
type Catalog struct {
	shell   agentexec.LauncherShell
	host    Host
	account NativeAccount
}

var (
	_ agentexec.ModelCatalog      = Catalog{}
	_ agentexec.ScopedCatalog     = Catalog{}
	_ agentexec.DefaultingCatalog = Catalog{}
	_ agentexec.CatalogFallback   = Catalog{}
)

// NewCatalog is the source of one node.
func NewCatalog(shell agentexec.LauncherShell, host Host, account NativeAccount) Catalog {
	return Catalog{shell: shell, host: host, account: account}
}

func (c Catalog) Scope(ctx context.Context, _ string) agentexec.CatalogScope {
	return agentexec.CatalogScope{Unkept: c.host.CompanionOnly(ctx)}
}

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	if ask.Scope.Unkept {
		// The companion is unavailable on this path. Its catalog must stay separate from the pane's cached list.
		return agentexec.CatalogAnswer{Models: proto.LauncherModels{Agent: family, Models: []proto.AgentModel{}}}, nil
	}
	root := c.host.DataRoot()
	bare := ask.Launcher == family && filepath.IsAbs(root)
	verified := bare && c.account.LauncherVerified(ctx, false)
	stamp, signedIn, gen := "", false, uint64(0)
	if bare {
		gen = native.CLISuccessGen(root)
		if verified {
			stamp, signedIn = agy.NativeSignInState(root, nil)
		}
	}
	models, err := c.list(ctx, ask.Launcher)
	switch {
	case err != nil && !bare:
		return agentexec.CatalogAnswer{}, err
	case err != nil && !verified:
		return agentexec.CatalogAnswer{}, agy.WrapModelsNonNativeError(err)
	case err != nil:
		if agy.IsModelsSignOutError(err) {
			native.MarkSignedOut(root, stamp, signedIn)
		}
		return agentexec.CatalogAnswer{}, agy.WrapModelsCLIGen(err, gen)
	}
	if bare {
		native.NoteCLISuccess(root, verified, func() { c.host.Record(models, agy.ModelWindowsOf(models)) })
	}
	// What the rows of running panes show is recorded before this looks for one, so a pane that starts later reads it.
	return agentexec.CatalogAnswer{Models: proto.LauncherModels{Agent: family, Models: models}, Notify: c.host.PaneLive()}, nil
}

// list waits for the command to exit so a failed discovery cannot leave a partial list.
func (c Catalog) list(ctx context.Context, launcher string) ([]proto.AgentModel, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	command, err := c.Command(ctx, launcher, dir)
	if err != nil {
		return nil, err
	}
	cmd, err := c.shell.Command(ctx, command)
	if err != nil {
		return nil, err
	}
	models, windows, err := agy.DiscoverModels(ctx, cmd, launcher, true, modelpool.DropShellStartupNoise, c.shell.ErrorDetail, c.host.Window)
	if err != nil {
		return nil, err
	}
	c.host.Record(models, windows)
	return models, nil
}

// Command asks launcher for its models in dir, with the file sign-in of its data folder.
func (c Catalog) Command(_ context.Context, launcher, dir string) (agentexec.CatalogCommand, error) {
	root := c.host.DataRoot()
	script := c.shell.Launcher(launcher) + " models"
	if runtime.GOOS == "windows" {
		script = "[Console]::Out.Write([char]30); [Console]::Error.Write([char]30); " + agy.PowerShellFileSignIn(root, script)
	} else {
		if a := agy.FileSignInAssignment(root); a != "" {
			script = "export " + a + "; " + script
		}
		script = `builtin printf '\036'; builtin printf '\036' >&2; ` + script
	}
	return agentexec.CatalogCommand{Script: script, Dir: dir}, nil
}

// Fallback finds the companion that lists the same account: only for the CLI itself, only while nothing says it is
// signed out, and only when the launcher and the companion are both verified to use this data folder.
func (c Catalog) Fallback(ctx context.Context, ask agentexec.CatalogAsk, failed error) agentexec.CatalogRetry {
	if ask.Launcher != family || agy.IsModelsNoFallbackError(failed) {
		return nil
	}
	root := c.host.DataRoot()
	gen, ok := agy.ModelsCLIGen(failed)
	if !ok {
		gen = native.CLISuccessGen(root)
	}
	stamp, signedIn := agy.NativeSignInState(root, nil)
	if !filepath.IsAbs(root) || native.IsSignedOut(root, stamp, signedIn) || !c.account.LauncherVerified(ctx, ask.Refresh) {
		return nil
	}
	launcher := c.account.LauncherStamp()
	companion, ok := c.account.Companion(root)
	if !ok {
		return nil
	}
	return retry{catalog: c, companion: companion, root: root, signIn: stamp, launcher: launcher, gen: gen, refresh: ask.Refresh}
}

// retry reads the companion's list under the identity checked in Fallback.
type retry struct {
	catalog                Catalog
	companion              Companion
	root, signIn, launcher string
	gen                    uint64
	refresh                bool
}

func (r retry) Key() string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%t", r.root, r.signIn, r.gen, r.companion.ID(), r.refresh)
}

func (r retry) Models(ctx context.Context) (agentexec.CatalogAnswer, error) {
	models, changed, ok := native.Fetch(ctx, r.root, r.gen,
		func(ctx context.Context) (proto.LauncherModels, error) { return r.companion.Models(ctx, r.refresh) },
		r.same,
		func(got proto.LauncherModels) bool {
			return r.catalog.host.Record(got.Models, agy.ModelWindowsOf(got.Models))
		})
	if !ok {
		return agentexec.CatalogAnswer{}, errors.New("agy: the companion's model list was not taken")
	}
	return agentexec.CatalogAnswer{Models: models, Notify: changed && r.catalog.host.PaneLive()}, nil
}

// same: the companion, the sign-in, the launcher and the data folder are all still what Fallback checked.
func (r retry) same() bool {
	same := r.companion.Same()
	stamp, signedIn := agy.NativeSignInState(r.root, nil)
	return same && stamp == r.signIn && r.catalog.account.LauncherUnchanged(r.launcher) &&
		!native.IsSignedOut(r.root, stamp, signedIn)
}

// LocalDefault is what the CLI's own settings.json selects.
func (c Catalog) LocalDefault(_ context.Context, listed agentexec.CatalogListed) proto.LauncherModels {
	res := listed.Models
	res.LocalDefault = nil
	if !c.host.OwnConfig(listed.Launcher) {
		return res
	}
	settings, err := claude.ReadSettingsRaw(filepath.Join(c.host.DataRoot(), "settings.json"))
	if err != nil {
		settings = map[string]json.RawMessage{}
	}
	var model string
	_ = json.Unmarshal(settings["model"], &model)
	model = strings.TrimSpace(model)
	var row *proto.AgentModel
	for i := range res.Models {
		if model != "" && (res.Models[i].ID == model || res.Models[i].Name == model) {
			row = &res.Models[i]
			break
		}
	}
	if row == nil {
		row = catalogsupport.DefaultRow(res.Models, "")
	}
	local := &proto.LocalCLIDefault{Model: model, OriginFile: "~/.gemini/antigravity-cli/settings.json", SettingsTarget: family}
	if row != nil {
		local.Model = cmp.Or(row.ID, model)
		if row.Name != "" && row.Name != local.Model {
			local.ModelName = row.Name
		}
		local.Effort = row.DefaultEffort
	}
	if proto.IsOrchestratorModelID(local.Model) {
		local.Effort = ""
		raw, _ := json.Marshal(settings)
		local.Orchestrator = panebind.ParseAgyOrchestratorJSON(raw, res.Models)
	}
	res.LocalDefault = local
	return res
}
