// Package omp is Oh My Pi's model source. The CLI has no list to ask for: a start takes a typed model.
//
//persona:layer library
package omp

import (
	"cmp"
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/proto"
)

const family = string(agentexec.FamilyOmp)

// Host reads the omp configuration only the node has.
type Host interface {
	// OwnConfig: launcher runs on the user's own configuration here.
	OwnConfig(launcher string) bool
	// TakesModel is nil when a new start of launcher on the request's host takes a model.
	TakesModel(ctx context.Context, launcher string) error
	// UserChoice is the default model and thinking level of the user's config.yml.
	UserChoice() (model, effort string)
}

// Catalog says whether a start takes a typed model.
type Catalog struct{ host Host }

var (
	_ agentexec.ModelCatalog      = Catalog{}
	_ agentexec.ScopedCatalog     = Catalog{}
	_ agentexec.DefaultingCatalog = Catalog{}
)

// NewCatalog is the source of one node.
func NewCatalog(host Host) Catalog { return Catalog{host: host} }

// Scope: the answer depends on the host the start would use.
func (Catalog) Scope(context.Context, string) agentexec.CatalogScope {
	return agentexec.CatalogScope{Unkept: true}
}

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	res := proto.LauncherModels{Agent: family, Models: []proto.AgentModel{}}
	if err := c.host.TakesModel(ctx, ask.Launcher); err != nil {
		res.Locked = err.Error()
	} else {
		res.SupportsStartModel = true
	}
	return agentexec.CatalogAnswer{Models: res}, nil
}

// LocalDefault is for a connected runtime's list; the answer above says nothing of a default.
func (c Catalog) LocalDefault(_ context.Context, listed agentexec.CatalogListed) proto.LauncherModels {
	res := listed.Models
	res.LocalDefault = nil
	if !c.host.OwnConfig(listed.Launcher) {
		return res
	}
	model, effort := c.host.UserChoice()
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	local := &proto.LocalCLIDefault{Model: model, OriginFile: "~/.omp/agent/config.yml", SettingsTarget: family}
	if row := catalogsupport.DefaultRow(res.Models, model); row != nil {
		local.Model = cmp.Or(model, row.ID)
		if row.Name != "" && row.Name != local.Model {
			local.ModelName = row.Name
		}
		if effort == "" || effort == "auto" {
			effort = row.DefaultEffort
		}
	}
	local.Effort = effort
	res.LocalDefault = local
	return res
}
