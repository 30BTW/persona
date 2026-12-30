package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// runtimeModelSource is a machine-local runtime launcher, not a stored provider. Each flag describes
// eligibility in that machine's current picker, not merely a capability advertised by a driver.
type runtimeModelSource struct {
	assistantwire.ConfiguredLauncher
	AgentStart bool
	Assistant  bool
	ModelRun   bool
}

func (r runtimeModelSource) provider(machine string) ModelProvider {
	// A runtime's launcher-level Model can be a display label. Only launchers.models declares its model IDs.
	return ModelProvider{ID: LauncherProvider(r.Name), Name: cmp.Or(r.DisplayName, r.Name), Kind: "launcher",
		Source: r.Source, Agent: cmp.Or(r.AgentType, r.Agent), Machines: []string{machine}, PermissionModes: r.PermissionModes}
}

func runtimePickerLauncher(l assistantwire.ConfiguredLauncher) bool {
	return l.Name != "" && l.External == nil && !proto.IsExternalLauncher(l.Name) && l.Source != proto.ExternalLauncherSource &&
		RuntimeSource(l.Source) && validProfileOrigin(l.Launcher, cmp.Or(l.AgentType, l.Agent))
}

// runtimeModelSources shares the online machine's picker projection, including its scoped registrations, hidden
// launchers and discovered-source opt-ins. Assistant and model.run use the native catalog; agent.new uses the
// computer's configured start host. A failed read on one host doesn't grant a capability on the other.
// This may read online launcher and own-service facts; it doesn't discover models, reconcile saved gateways,
// run inference or start a health probe.
func (c *Component) runtimeModelSources(ctx context.Context, machine string) ([]runtimeModelSource, error) {
	if machine == "" {
		return nil, ErrUnknownMachine
	}
	if _, snapshot := inheritanceSnapshotFrom(ctx); snapshot {
		return nil, nil // retained snapshots cannot prove a runtime is connected
	}
	d, ok := c.host.Device(ctx, machine)
	if !ok {
		return nil, ErrUnknownMachine
	}
	if !d.Online {
		return nil, apierr.ErrOffline
	}
	if d.ExternalInventory {
		return nil, nil // external adapter discovery is a separate, handshake-gated lane
	}
	ctx, cancel := context.WithTimeout(WithSettingsMemo(ctx), LauncherSyncTimeout+2*PickerSlack())
	defer cancel()
	deadline, _ := ctx.Deadline()
	ctx = context.WithValue(ctx, PickerDiscoveryDeadline{}, deadline)
	host := AgentStartHost(d, "")
	var native, agent []assistantwire.ConfiguredLauncher
	var agentErr error
	var agentComplete bool
	var wg sync.WaitGroup
	if host != "" {
		wg.Go(func() { agent, _, agentComplete, agentErr = c.runtimePickerLaunchers(ctx, d, host, false) })
	}
	native, _, nativeComplete, nativeErr := c.runtimePickerLaunchers(ctx, d, "", false)
	wg.Wait()
	if host == "" {
		agent, agentComplete, agentErr = native, nativeComplete, nativeErr
	}
	if nativeErr != nil && agentErr != nil {
		return nil, nativeErr
	}
	fit, err := c.AssistantLaunchersOf(ctx, machine, native)
	if err != nil {
		return nil, err
	}
	type identity struct{ name, source, agent string }
	var out []runtimeModelSource
	seen := map[identity]int{}
	add := func(l assistantwire.ConfiguredLauncher, assistant, agentStart, modelRun bool) {
		l.Source = compat.Source(l.Source)
		key := identity{l.Name, l.Source, cmp.Or(l.AgentType, l.Agent)}
		if i, ok := seen[key]; ok {
			out[i].Assistant = out[i].Assistant || assistant
			out[i].AgentStart = out[i].AgentStart || agentStart
			out[i].ModelRun = out[i].ModelRun || modelRun
			return
		}
		seen[key] = len(out)
		out = append(out, runtimeModelSource{ConfiguredLauncher: l, AgentStart: agentStart, Assistant: assistant, ModelRun: modelRun})
	}
	usableNames := func(list []assistantwire.ConfiguredLauncher) map[string]bool {
		shown, _ := c.WithHealth(ctx, machine, list, "")
		names := make(map[string]bool, len(shown))
		for _, l := range shown {
			names[l.Name] = true
		}
		return names
	}
	nativeUsable := usableNames(native)
	for _, l := range native {
		assistant := nativeComplete && nativeUsable[l.Name] && slices.ContainsFunc(fit, func(f assistantwire.ConfiguredLauncher) bool { return f == l })
		add(l, assistant, false, nativeComplete && nativeUsable[l.Name] && modelRunLauncherSupported(l.Launcher))
	}
	agentUsable := nativeUsable
	if host != "" {
		agentUsable = usableNames(agent)
	}
	for _, l := range agent {
		add(l, false, agentComplete && agentUsable[l.Name], false)
	}
	return out, nil
}

// Only a node advertisement proves a runtime exists. The ordinary picker also accepts a configured wrapper not
// present in the node list; don't turn such a wrapper's optional fields into attested runtime capabilities.
func (c *Component) runtimePickerLaunchers(ctx context.Context, d assistantwire.Device, host string, requireComplete bool) (runtime, all []assistantwire.ConfiguredLauncher, complete bool, err error) {
	var listing MachineLauncherListing
	if requireComplete {
		// The ordinary picker can serve an older answer during a failed refresh. A global identity needs a current
		// reply from each host; bypass the manager's cache, without asking the node to rescan its shell.
		err = c.readMachineLauncherListing(ctx, d.ID, launcherlist.ReadIn(host).WithBypass(true), &listing)
	} else {
		listing, err = c.machineLauncherListing(ctx, d.ID, host)
	}
	if err != nil {
		return nil, nil, false, err
	}
	stored, known := c.StoredLaunchersKnown(ctx)
	if !known {
		return nil, nil, false, errManagedLaunchersRead
	}
	list, _ := c.MachineLaunchersFrom(ctx, d.ID, listing, true, d)
	hidden := c.HiddenLaunchers(ctx)
	all = c.pickerLaunchersFrom(ctx, d.ID, list)
	runtime = slices.DeleteFunc(slices.Clone(all), func(l assistantwire.ConfiguredLauncher) bool {
		if !runtimePickerLauncher(l) || slices.Contains(hidden, l.Name) || l.Name == "claude" {
			return true
		}
		// The settings binding names a launcher, not an adapter key. Never offer a runtime under a registered
		// provider's ID, even if the start host itself would dispatch that name to its own provider.
		if slices.ContainsFunc(stored, func(s StoredLauncher) bool { return s.Name == l.Name }) {
			return true
		}
		first := slices.IndexFunc(list, func(p proto.Launcher) bool { return p.Name == l.Name })
		if first < 0 || list[first].Source != l.Source {
			return true
		}
		return slices.ContainsFunc(list[first+1:], func(advertised proto.Launcher) bool {
			// An ambiguous namesake can't be passed to a name-only model RPC or saved in a purpose.
			return advertised.Name == l.Name && (advertised.Source != l.Source || advertised.Agent != list[first].Agent)
		})
	})
	return runtime, all, listing.Launchers != nil && !listing.Partial, nil
}

// agentNewRuntimeProviders sees the same machine-specific sources as a real start. A hub-wide binding only stores a
// launcher name, so do not offer a name that can select different runtime families or sources on different machines.
// Machines on providers never include offline, denied or unhealthy start targets.
func (c *Component) agentNewRuntimeProviders(ctx context.Context, machine string) []ModelProvider {
	if _, snapshot := inheritanceSnapshotFrom(ctx); snapshot {
		return nil
	}
	ctx, cancel := context.WithTimeout(WithSettingsMemo(ctx), LauncherSyncTimeout+2*PickerSlack())
	defer cancel()
	deadline, _ := ctx.Deadline()
	ctx = context.WithValue(ctx, PickerDiscoveryDeadline{}, deadline)
	var machines []assistantwire.Device
	if machine != "" {
		if d, ok := c.host.Device(ctx, machine); ok && d.Online && !d.ExternalInventory {
			machines = []assistantwire.Device{d}
		}
	} else {
		for _, d := range c.host.DeviceList(ctx) {
			if d.Online && !d.ExternalInventory {
				machines = append(machines, d)
			}
		}
	}
	type agentRead struct {
		launchers []assistantwire.ConfiguredLauncher
		all       []assistantwire.ConfiguredLauncher
		complete  bool
	}
	rows := make([]agentRead, len(machines))
	const maxConcurrentMachines = 6
	jobs := make(chan int, len(machines))
	for i := range machines {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(len(machines), maxConcurrentMachines) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				d := machines[i]
				launchers, all, complete, err := c.runtimePickerLaunchers(ctx, d, AgentStartHost(d, ""), machine == "")
				rows[i] = agentRead{launchers: launchers, all: all, complete: complete && err == nil}
			}
		})
	}
	wg.Wait()
	if machine == "" && slices.ContainsFunc(rows, func(row agentRead) bool { return !row.complete }) {
		return nil // a failed or unattempted host could run another provider under the same hub-wide name
	}

	byID := map[string]*ModelProvider{}
	type identity struct{ source, agent string }
	identities := map[string]identity{}
	ambiguous := map[string]bool{}
	unrestricted := map[string]bool{}
	var order []string
	for i, read := range rows {
		if !read.complete {
			continue
		}
		for _, l := range read.all {
			id := LauncherProvider(l.Name)
			key := identity{compat.Source(l.Source), cmp.Or(l.AgentType, l.Agent)}
			if prior, ok := identities[id]; ok && prior != key {
				ambiguous[id] = true // a health refusal doesn't make a conflicting runtime identity disappear
			}
			identities[id] = key
		}
		machineID := machines[i].ID
		shown, _ := c.WithHealth(ctx, machineID, read.launchers, "")
		seenHere := map[string]bool{}
		for _, l := range shown {
			source := runtimeModelSource{ConfiguredLauncher: l.ConfiguredLauncher, AgentStart: true}
			v := source.provider(machineID)
			if seenHere[v.ID] {
				continue
			}
			seenHere[v.ID] = true
			current, ok := byID[v.ID]
			if !ok {
				current = &v
				byID[v.ID] = current
				order = append(order, v.ID)
			} else if current.Agent != v.Agent || current.Source != v.Source {
				ambiguous[v.ID] = true
				continue
			} else {
				current.Machines = append(current.Machines, machineID)
			}
			mergeRuntimePermissionModes(current, v.PermissionModes, unrestricted, v.ID)
		}
	}
	var out []ModelProvider
	for _, id := range order {
		if !ambiguous[id] {
			out = append(out, *byID[id])
		}
	}
	return out
}

// runtimeAgentModelMachine identifies the reader for a hub-wide default in both the UI and validation. If several
// machines advertise the same launcher identity, only the explicitly configured assistant computer can stand in.
func (c *Component) runtimeAgentModelMachine(ctx context.Context, p ModelProvider) string {
	if len(p.Machines) == 1 {
		return p.Machines[0]
	}
	if preferred := c.host.Settings(ctx).machineID; preferred != "" && slices.Contains(p.Machines, preferred) {
		return preferred
	}
	return ""
}

func (c *Component) agentNewRuntimeProvider(ctx context.Context, id string) *ModelProvider {
	if _, launcher := strings.CutPrefix(id, "launcher."); !launcher {
		return nil
	}
	providers := c.agentNewRuntimeProviders(ctx, "")
	if i := slices.IndexFunc(providers, func(p ModelProvider) bool { return p.ID == id }); i >= 0 {
		return &providers[i]
	}
	return nil
}

// An empty set means unrestricted only for an agent with default modes. Pi instead contributes no modes.
func mergeRuntimePermissionModes(provider *ModelProvider, modes proto.PermissionModeSet, unrestricted map[string]bool, id string) {
	switch {
	case unrestricted[id]:
	case modes != 0:
		provider.PermissionModes |= modes
	case len(permissionModesForAgent(provider.Agent, 0)) > 0:
		unrestricted[id], provider.PermissionModes = true, 0
	}
}
