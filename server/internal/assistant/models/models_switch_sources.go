package models

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// switchSourceGroup is where provider runs: a launcher on your computers, a launcher or channel added in Persona
// (managed), or a direct API or extension connection. Plugins have their own models and are not a source.
func switchSourceGroup(p ModelProvider) (assistantwire.ModelSwitchSourceGroup, bool) {
	switch {
	case p.Hidden || p.Kind == "plugin" || p.ID == "":
		return "", false
	case p.Kind == "api":
		return assistantwire.ModelSwitchSourceGroupAPI, true
	case p.Kind == "launcher" && p.Source == "persona":
		return assistantwire.ModelSwitchSourceGroupManaged, true
	case p.Kind == "launcher":
		return assistantwire.ModelSwitchSourceGroupLauncher, true
	}
	return "", false
}

func switchSourceGroupOrder(g assistantwire.ModelSwitchSourceGroup) int {
	return slices.Index(assistantwire.ModelSwitchSourceGroups, g)
}

// A switch target is a persisted launcher name, not a runtime/channel tuple. Only unambiguous
// native Assistant sources can use that spelling, and an existing catalogued provider keeps it.
func switchRuntimeSources(machine string, sources []runtimeModelSource, providers []ModelProvider) map[string]runtimeModelSource {
	rows := make(map[string]runtimeModelSource)
	counts := make(map[string]int)
	for _, source := range sources {
		id := source.provider(machine).ID
		counts[id]++
		if source.Assistant {
			rows[id] = source
		}
	}
	for id := range rows {
		p := overrideProvider(id, providers)
		if counts[id] != 1 || p.ID != "" {
			delete(rows, id)
		}
	}
	return rows
}

// switchRuntimeCatalog projects only real rows on this node and launch path. A launcher's
// display label, global connection defaults, inferred effort levels and remembered custom IDs
// do not establish what this runtime accepts.
func switchRuntimeCatalog(p ModelProvider, catalog proto.LauncherModels) ModelProvider {
	seen := make(map[string]bool)
	for _, m := range catalog.Models {
		if catalog.Locked != "" || m.Custom || m.ID == "" || seen[m.ID] || CheckModelID(m.ID) != nil {
			continue
		}
		seen[m.ID] = true
		row := proto.ProviderModel{ID: m.ID, Name: m.Name, NoEffort: m.NoEffort || catalog.EffortRule == proto.EffortRuleNone}
		if !row.NoEffort {
			add := func(level string) {
				if ValidPickEffort(level) && !slices.Contains(row.Efforts, level) {
					row.Efforts = append(row.Efforts, level)
				}
			}
			if len(m.EffortOptions) != 0 {
				for _, level := range m.EffortOptions {
					add(string(level.ID))
				}
			} else {
				for _, level := range m.Efforts {
					add(level)
				}
			}
			if slices.Contains(row.Efforts, m.DefaultEffort) {
				row.DefaultEffort = m.DefaultEffort
			}
		}
		if m.Default && p.Model == "" {
			p.Model = m.ID
		}
		p.Models = append(p.Models, row)
	}
	if catalog.LocalDefault != nil && slices.ContainsFunc(p.Models, func(m proto.ProviderModel) bool { return m.ID == catalog.LocalDefault.Model }) {
		p.Model = catalog.LocalDefault.Model
	}
	return p
}

func (c *Component) readSwitchRuntimeCatalog(ctx context.Context, machine string, source runtimeModelSource, purpose string) (ModelProvider, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	switch purpose {
	case "assistant":
		ctx = WithLauncherPurpose(ctx, "assistant")
	case "agent.new":
		if d, ok := c.host.Device(ctx, machine); ok && d.Online {
			ctx = context.WithValue(ctx, LauncherModelHostKey{}, AgentStartHost(d, ""))
		} else {
			return ModelProvider{}, apierr.ErrOffline
		}
	}
	p := source.provider(machine)
	catalog, err := c.LauncherModelRows(ctx, machine, source.Name, false)
	if err != nil || catalog.Agent != "" && catalog.Agent != p.Agent {
		return ModelProvider{}, i18n.Err("assistant-models.err_switch_runtime_catalog")
	}
	return switchRuntimeCatalog(p, catalog), nil
}

// switchSource is p as the source picker shows it. Health comes from the provider's own status only: a source with
// a status message is down, one without is ok once it is usable (a launcher on a computer, a connection with a key),
// else unknown. Nothing is probed.
func (c *Component) switchSource(p ModelProvider, group assistantwire.ModelSwitchSourceGroup) assistantwire.ModelSwitchSource {
	out := assistantwire.ModelSwitchSource{
		Provider: p.ID, Name: cmp.Or(p.Name, p.ID), Group: group, Agent: p.Agent, Machines: slices.Clone(p.Machines),
		Health: assistantwire.ModelSwitchSourceHealthUnknown, DefaultModel: p.Model, Models: []assistantwire.ModelSwitchSourceModel{},
	}
	switch {
	case p.Status != "":
		out.Health, out.HealthNote = assistantwire.ModelSwitchSourceHealthDown, p.Status
	case p.Kind == "launcher" && (len(p.Machines) != 0 || p.Source == "builtin"), p.HasKey:
		out.Health = assistantwire.ModelSwitchSourceHealthOk
	}
	for _, m := range p.Models {
		row := assistantwire.ModelSwitchSourceModel{ID: assistantwire.ModelSwitchModelID(m.ID), Name: m.Name, DefaultEffort: m.DefaultEffort}
		if !m.NoEffort {
			row.Efforts = slices.Clone(m.Efforts)
		}
		out.Models = append(out.Models, row)
	}
	return out
}

func (c *Component) serveSwitchSources(w http.ResponseWriter, r *http.Request) {
	ctx := c.host.WithRequestDeviceMemo(r.Context())
	out := assistantwire.ModelSwitchSources{Sources: []assistantwire.ModelSwitchSource{}, Balanced: true, BackgroundOptIn: true}
	// A source detail doesn't need to refresh any saved provider catalog (or to read voice plugins).
	query := r.URL.Query()
	runtimeEnabled := query.Get("runtime_sources") == "1" && assistantPickerFullRequest(r)
	id := strings.TrimSpace(query.Get("provider"))
	if id != "" && !runtimeEnabled {
		apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models.err_switch_all_provider"))
		return
	}
	var providers []ModelProvider
	if id != "" {
		providers = c.launcherProviders(WithManagedSnapshot(ctx, c.StoredLaunchers(ctx)))
	} else {
		providers = c.ModelProviders(ctx)
	}
	machine := c.host.Settings(ctx).machineID
	// The existing read surface keeps its existing redacted providers. Live runtime discovery and
	// its model list are only for an owner; a provider query never supplies a machine or a host.
	var runtimes map[string]runtimeModelSource
	if runtimeEnabled && machine != "" {
		listed, _ := c.runtimeModelSources(ctx, machine)
		runtimes = switchRuntimeSources(machine, listed, providers)
	}
	if id != "" {
		source, ok := runtimes[id]
		if !ok {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models.err_switch_all_provider"))
			return
		}
		p, err := c.readSwitchRuntimeCatalog(ctx, machine, source, "assistant")
		if err != nil {
			apierr.Write(w, http.StatusBadGateway, err)
			return
		}
		row := c.switchSource(p, assistantwire.ModelSwitchSourceGroupLauncher)
		row.SingleSourceOnly = true
		out.Sources = append(out.Sources, row)
		apierr.WriteJSON(w, out)
		return
	}
	for _, p := range providers {
		if group, ok := switchSourceGroup(p); ok {
			out.Sources = append(out.Sources, c.switchSource(p, group))
		}
	}
	for _, source := range runtimes {
		row := c.switchSource(source.provider(machine), assistantwire.ModelSwitchSourceGroupLauncher)
		row.SingleSourceOnly = true
		out.Sources = append(out.Sources, row)
	}
	slices.SortStableFunc(out.Sources, func(a, b assistantwire.ModelSwitchSource) int {
		if order := cmp.Compare(switchSourceGroupOrder(a.Group), switchSourceGroupOrder(b.Group)); order != 0 {
			return order
		}
		if a.SingleSourceOnly && b.SingleSourceOnly {
			return cmp.Compare(a.Provider, b.Provider)
		}
		if b.SingleSourceOnly {
			return -1
		}
		if a.SingleSourceOnly {
			return 1
		}
		return 0
	})
	apierr.WriteJSON(w, out)
}
