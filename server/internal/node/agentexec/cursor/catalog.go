package cursor

import (
	"context"
	"os"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/proto"
)

// Catalog is the Cursor CLI's model source: what `cursor-agent models` prints, with only the efforts it lists.
type Catalog struct{ shell agentexec.LauncherShell }

var _ agentexec.ModelCatalog = Catalog{}

// NewCatalog is the source of one node.
func NewCatalog(shell agentexec.LauncherShell) Catalog { return Catalog{shell: shell} }

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	defer os.RemoveAll(dir)
	script := c.shell.Launcher(ask.Launcher)
	if runtime.GOOS != "windows" {
		if ask.Launcher == string(agentexec.FamilyCursor) {
			script = "cursor-agent" // not the Cursor editor's "cursor" CLI on PATH
		}
		script = `builtin printf '\036'; NO_COLOR=1 ` + script + ` models`
	}
	cmd, err := c.shell.Command(ctx, agentexec.CatalogCommand{Script: script, Dir: dir})
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	out, err := catalogsupport.Framed(ctx, ask.Launcher, cmd, c.shell.ErrorDetail)
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	models, err := modelList(out)
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	return agentexec.CatalogAnswer{Models: proto.LauncherModels{Agent: string(agentexec.FamilyCursor), Models: models, EffortRule: proto.EffortRuleListed}}, nil
}
