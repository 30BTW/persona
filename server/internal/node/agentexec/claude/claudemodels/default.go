package claudemodels

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// settingsDefault marks what a launch with no override uses. Claude's initialize catalog marks its account
// recommendation as "default", even when the launcher's own --settings selects another model: that native alias and its
// resolution stay, and an uncertain match leaves the catalog alone and supplies no profile metadata.
func (c Catalog) settingsDefault(ctx context.Context, launcher, cwd string, models []proto.AgentModel) ([]proto.AgentModel, *proto.LocalCLIDefault) {
	own, shown, known := c.host.OwnSettings(ctx, launcher)
	models = c.filterGatewayTiers(ctx, launcher, cwd, own, known, models)
	m, managed := c.facts.Managed(launcher)
	if own == "" || managed && m.Local { // a local launcher is never probed
		return models, nil
	}
	settings, err := c.settings(own, cwd)
	if err != nil || modelswitch.ClaudeSettingsModel(settings.Model, settings.Env["ANTHROPIC_MODEL"]) == "" {
		return models, nil
	}
	// A wrapper we cannot inspect may add a model/effort flag or inherit a different environment. Its native
	// catalog stays authoritative; a settings file alone cannot establish what a new conversation will run.
	run, ok := c.run(ctx, launcher, true)
	if !ok {
		return models, nil
	}
	env, ok := modelswitch.ResolveDiscoveredClaudeEnv(run.Shell, run.Env, run.Unset, c.host.Home(), "", modelswitch.AbsConfigDir, c.settingsEnv(cwd))
	if !ok {
		return models, nil
	}
	models, selected := modelswitch.ConfiguredClaudeModelDefault(settings, claude.SettingsEffortLevels(), env, run.Args, models)
	if selected < 0 {
		return models, nil
	}
	model := models[selected]
	local := &proto.LocalCLIDefault{Model: model.Resolved, Effort: model.DefaultEffort}
	if model.ID != "default" {
		local.Model = cmp.Or(local.Model, model.ID)
		if model.Name != local.Model {
			local.ModelName = model.Name
		}
	}
	if strings.HasPrefix(shown, "~/") {
		local.OriginFile = shown
	}
	return models, local
}

// filterGatewayTiers prunes unconfigured built-in Claude Code tier fallbacks on custom gateways.
func (c Catalog) filterGatewayTiers(ctx context.Context, launcher, cwd, own string, known bool, models []proto.AgentModel) []proto.AgentModel {
	if _, managed := c.facts.Managed(launcher); len(models) == 0 || launcher == family || !known || managed {
		return models
	}
	run, ok := c.run(ctx, launcher, false)
	if !ok {
		return models
	}
	return modelswitch.ResolveAndFilterDiscoveredGatewayTiers(run.Shell, run.Env, run.Unset, c.host.Home(),
		modelswitch.PickOwnSettings(run.Args, own), modelswitch.AbsConfigDir, c.settingsEnv(cwd), models)
}

// run is what launcher starts, when that is a Claude Code whose environment is known.
func (c Catalog) run(ctx context.Context, launcher string, fresh bool) (agentexec.LauncherRun, bool) {
	run, ok := c.facts.Run(ctx, launcher, fresh)
	return run, ok && run.Agent == family && !run.EnvUnknown
}

func (c Catalog) settings(arg, cwd string) (modelswitch.ClaudeDefaultSettings, error) {
	raw, err := c.host.SettingsFile(arg, cwd)
	if err != nil {
		return modelswitch.ClaudeDefaultSettings{}, err
	}
	// Claude Code's keys are case-sensitive; a struct decoder's are not.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return modelswitch.ClaudeDefaultSettings{}, err
	}
	exact := map[string]json.RawMessage{}
	for _, key := range []string{"model", "env", "effortLevel", "modelSettings"} {
		if v, ok := keys[key]; ok {
			exact[key] = v
		}
	}
	raw, err = json.Marshal(exact)
	if err != nil {
		return modelswitch.ClaudeDefaultSettings{}, err
	}
	return modelswitch.ParseClaudeDefaultSettingsJSON(raw)
}

func (c Catalog) settingsEnv(cwd string) func(string) (map[string]string, error) {
	return func(path string) (map[string]string, error) {
		s, err := c.settings(path, cwd)
		return s.Env, err
	}
}

// LocalDefault adds the user's own settings.json where the launcher's settings named no default.
func (c Catalog) LocalDefault(_ context.Context, listed agentexec.CatalogListed) proto.LauncherModels {
	res := listed.Models
	if listed.Connected || res.LocalDefault != nil || !c.facts.OwnConfig(listed.Launcher) {
		return res
	}
	model, effort := c.host.UserChoice()
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	row := catalogsupport.DefaultRow(res.Models, model)
	local := &proto.LocalCLIDefault{Model: model, OriginFile: "~/.claude/settings.json", SettingsTarget: family}
	var rowEffort string
	if row != nil {
		rowEffort = row.DefaultEffort
		if local.Model == "" {
			local.Model = row.Resolved
			if row.ID != "default" {
				local.Model = cmp.Or(row.Resolved, row.ID)
			}
		}
		if row.ID != "default" && row.Name != "" && row.Name != local.Model {
			local.ModelName = row.Name
		}
	}
	switch effort {
	case "max":
		local.Warning = i18n.T(i18n.Lang("en"), "claude-settings.effort_max_ignored")
		local.Effort = rowEffort
	case "", "auto":
		local.Effort = rowEffort
	default:
		local.Effort = effort
	}
	res.LocalDefault = local
	return res
}
