package traex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Catalog is the TRAE CLI's model source: its debug catalog, else the public one of an older version.
type Catalog struct {
	shell agentexec.LauncherShell
	facts agentexec.LauncherFacts
}

var _ agentexec.ModelCatalog = Catalog{}

// NewCatalog is the source of one node.
func NewCatalog(shell agentexec.LauncherShell, facts agentexec.LauncherFacts) Catalog {
	return Catalog{shell: shell, facts: facts}
}

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	res, err := catalogsupport.WithModelCheck(
		func() error { return c.facts.PassesModel(ctx, ask.Launcher) },
		func() (proto.LauncherModels, error) {
			models, err := c.list(ctx, ask.Launcher)
			return proto.LauncherModels{Agent: string(agentexec.FamilyTraex), Models: models}, err
		},
	)
	return agentexec.CatalogAnswer{Models: res}, err
}

func (c Catalog) list(ctx context.Context, launcher string) ([]proto.AgentModel, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	models, err := c.ask(ctx, launcher, dir, "debug", "models")
	if err == nil && len(models) > 0 || ctx.Err() != nil {
		return models, err
	}
	// Older versions may only have the public catalog, which omits per-model effort metadata.
	public, publicErr := c.ask(ctx, launcher, dir, "models", "--json")
	if publicErr != nil {
		return nil, errors.Join(err, publicErr)
	}
	return public, nil
}

func (c Catalog) ask(ctx context.Context, launcher, dir string, args ...string) ([]proto.AgentModel, error) {
	// Frame the JSON separately from output printed by the interactive shell's startup files.
	script := `builtin printf '\036'; ` + c.shell.Launcher(launcher) + ` "$@"`
	if runtime.GOOS == "windows" {
		script = "[Console]::Out.Write([char]30); " + c.shell.Launcher(launcher)
	}
	cmd, err := c.shell.Command(ctx, agentexec.CatalogCommand{Script: script, Args: args, Dir: dir})
	if err != nil {
		return nil, err
	}
	out, err := catalogsupport.Framed(ctx, launcher, cmd, c.shell.ErrorDetail)
	if err != nil {
		return nil, err
	}
	return parseCatalog(out)
}

// Both catalogs use config_name for -m. The debug catalog has the visibility and effort fields.
func parseCatalog(out []byte) ([]proto.AgentModel, error) {
	type row struct {
		codexmodel.CachedModel
		ID   string `json:"config_name"`
		Name string `json:"name"`
	}
	var doc struct {
		Models []row `json:"models"`
	}
	var catalog []row
	out = bytes.TrimSpace(out)
	var err error
	if len(out) > 0 && out[0] == '{' {
		err = json.Unmarshal(out, &doc)
		catalog = doc.Models
	} else {
		err = json.Unmarshal(out, &catalog)
	}
	if err != nil {
		return nil, fmt.Errorf("decode TRAE CLI model catalog: %w", err)
	}
	models := []proto.AgentModel{}
	seen := map[string]bool{}
	for _, m := range catalog {
		if !m.Visible() || !proto.ValidModelID(m.ID) || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		efforts, def, _ := m.Efforts()
		efforts = proto.ProjectEfforts(efforts, proto.CodexEffortLevels)
		if !slices.Contains(efforts, def) {
			def = ""
		}
		models = append(models, proto.AgentModel{ID: m.ID, Name: cmp.Or(m.Name, m.DisplayName, m.Slug, m.ID),
			Description: m.Description, Efforts: efforts, DefaultEffort: def})
	}
	return models, nil
}
