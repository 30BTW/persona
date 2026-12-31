package node

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func processExecPath(pid int) (string, error) { return doctor.ProcessExecPath(pid) }

func (n *Node) observeUpdateRetained(ctx context.Context, target nodeclient.UpdateInventoryTarget) (string, error) {
	states, loading, err := n.state.Retained()
	if err != nil {
		return "", err
	}
	if loading {
		return "", errors.New("retained session state is loading")
	}
	return doctor.ObserveRetainedInventory(ctx, target, states,
		func(id, launcher string) bool {
			_, codex := n.codexSource(id)
			return codex || launcherAgentType(launcher) == "codex"
		}, n.subagentDir)
}

func (n *Node) observeUpdateAssistant(ctx context.Context, p *nodeassistant.Process) ([]nodeclient.UpdateActivity, string, error) {
	c := p.Codex()
	if c == nil {
		return nil, "", errors.New("live assistant lacks synchronous background inventory authority")
	}
	key := "owned:" + strconv.Itoa(p.PID())
	reader := &codexRemote{spec: proto.CodexServer{ID: key}, generation: doctor.UpdateDigest([]any{p.PID(), p.StartedWith().Born}), wire: c, ready: true}
	return doctor.ObserveAssistantInventory(ctx, key, c,
		func() (bool, bool) {
			busy, compacting, _, _ := p.Activity()
			return busy, compacting
		}, p.Alive, doctor.CodexThreadObserverFunc(reader.observeUpdateThreads))
}

func (n *Node) updateInventory(ctx context.Context, target nodeclient.UpdateInventoryTarget) (nodeclient.UpdateInventory, error) {
	return n.collectUpdateInventory(ctx, target, func(ctx context.Context) ([]doctor.UpdateProcess, error) {
		return doctor.UpdateProcessCensus(ctx, updateProcessArgv)
	})
}

func (n *Node) collectUpdateInventory(ctx context.Context, target nodeclient.UpdateInventoryTarget, census func(context.Context) ([]doctor.UpdateProcess, error)) (nodeclient.UpdateInventory, error) {
	out := nodeclient.UpdateInventory{Schema: 1, Capability: nodeproto.ManagerUpdateInventory, Target: target,
		Instance: doctor.UpdateInventoryInstance(), Version: n.Version, Sources: map[string]string{}, Rows: []nodeclient.UpdateActivity{}}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n.mu.Lock()
	machine, epoch := n.machineID, n.panes.View().Epoch()
	n.mu.Unlock()
	if target.Manager == "" || target.Manager == "assistant" || !validID(target.Main) ||
		target.Machine == "" || machine != target.Machine || n.uid == "" || target.MachineUID != n.uid || !doctor.ValidUpdateRevision(target.AuthorityRevision) {
		return out, errors.New("explicit update inventory identity conflicts or is unavailable")
	}
	if n.sessionScope != nil || n.state == nil || n.stateReady == nil || n.state.IsLoading() {
		return out, errors.New("complete node scope/state authority unavailable")
	}
	select {
	case <-n.stateReady:
	default:
		return out, errors.New("node state has not finished loading")
	}
	before, err := census(ctx)
	if err != nil {
		return out, err
	}
	retained, err := n.observeUpdateRetained(ctx, target)
	if err != nil {
		return out, err
	}
	out.Sources["retained-state"] = retained
	processes, structure := n.Assistants().UpdateSet()
	if err := n.updateSourceCoverage(ctx, processes); err != nil {
		return out, err
	}
	for _, ref := range processes {
		rows, revision, err := n.ObserveUpdate(ctx, ref)
		if err != nil {
			return out, err
		}
		out.Rows = append(out.Rows, rows...)
		pid := 0
		if idn, ok := n.Assistants().Read(ref); ok {
			pid = idn.PID
		}
		out.Sources["assistant:"+strconv.Itoa(pid)] = revision
	}
	r := n.codices
	if r == nil {
		return out, errors.New("Codex source registry unavailable")
	}
	r.mu.Lock()
	config := codexhome.CloneConfig(r.config)
	remotes := map[string]*codexRemote{}
	for id, c := range r.remotes {
		remotes[id] = c
	}
	r.mu.Unlock()
	coveredEndpoints := map[string]bool{}
	authorities := map[string]doctor.UpdateTerminalSource{}
	for _, spec := range config.Servers {
		c := remotes[spec.ID]
		if c == nil || c.spec != spec {
			return out, errors.New("configured app-server inventory is unavailable")
		}
		observation, err := c.observeUpdateThreads(ctx)
		if err != nil {
			return out, err
		}
		if _, duplicate := authorities[spec.Endpoint]; duplicate {
			return out, errors.New("app-server endpoint has conflicting source identities")
		}
		authorities[spec.Endpoint] = doctor.UpdateTerminalSource{Endpoint: spec.Endpoint, Activity: observation}
		out.Sources["app-server:"+spec.ID] = observation.Revision
		for _, row := range observation.Threads {
			row.ID = codexSourceID(spec.Home, row.ID, config.LegacyHome)
			out.Rows = append(out.Rows, doctor.UpdateCodexActivity("app-server:"+spec.ID, row, observation.Revision))
		}
		coveredEndpoints[spec.Endpoint] = true
	}
	if len(remotes) != len(config.Servers) {
		return out, errors.New("app-server source set changed or is incomplete")
	}
	hostSources := map[string]string{}
	terminalPIDs, err := doctor.ObserveUpdateHosts(ctx, n.hosts.All(), before, authorities, hostSources)
	if err != nil {
		return out, err
	}
	for key, revision := range hostSources {
		out.Sources[key] = revision
	}
	owned := map[int]bool{}
	for _, ref := range processes {
		if idn, ok := n.Assistants().Read(ref); ok && idn.PID > 0 {
			owned[idn.PID] = true
		}
	}
	if err := doctor.CheckUnobservedAgentProcesses(before, owned, terminalPIDs, coveredEndpoints); err != nil {
		return out, err
	}
	finalRetained, err := n.observeUpdateRetained(ctx, target)
	if err != nil {
		return out, err
	}
	if finalRetained != retained {
		return out, errors.New("retained session authority changed during read")
	}
	finalSources := map[string]string{}
	if err := n.updateSourceCoverage(ctx, processes); err != nil {
		return out, err
	}
	for _, spec := range config.Servers {
		observation, err := remotes[spec.ID].observeUpdateThreads(ctx)
		if err != nil {
			return out, err
		}
		if observation.Revision != authorities[spec.Endpoint].Activity.Revision {
			return out, errors.New("app-server activity changed during complete read")
		}
	}
	if _, err := doctor.ObserveUpdateHosts(ctx, n.hosts.All(), before, authorities, finalSources); err != nil {
		return out, err
	}
	if len(finalSources) != len(hostSources) {
		return out, errors.New("host source membership is incomplete")
	}
	for key, revision := range finalSources {
		if out.Sources[key] != revision {
			return out, errors.New("host coverage changed during read")
		}
	}
	for key, revision := range out.Sources {
		if revision == "" {
			return out, errors.New("source revision unavailable: " + key)
		}
	}
	after, err := census(ctx)
	if err != nil {
		return out, err
	}
	_, finalStructure := n.Assistants().UpdateSet()
	n.mu.Lock()
	unchanged := n.machineID == machine && n.panes.View().Epoch() == epoch
	n.mu.Unlock()
	r.mu.Lock()
	finalConfig := codexhome.CloneConfig(r.config)
	sameRemotes := len(remotes) == len(r.remotes)
	for id, c := range remotes {
		sameRemotes = sameRemotes && r.remotes[id] == c
	}
	r.mu.Unlock()
	if !unchanged || structure != finalStructure || doctor.UpdateDigest(before) != doctor.UpdateDigest(after) ||
		doctor.UpdateDigest(config) != doctor.UpdateDigest(finalConfig) || !sameRemotes {
		return out, errors.New("node identity or source ownership changed during complete read")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if err := doctor.FinalizeUpdateInventory(&out, target.Main, structure, doctor.UpdateDigest(after), doctor.UpdateDigest(config)); err != nil {
		return out, err
	}
	return out, nil
}

// Check the source owners before and after collecting their activity. Fresh
// host snapshots are read separately, after their runtime authorities answer.
func (n *Node) updateSourceCoverage(ctx context.Context, processes []nodeassistant.Ref) error {
	for _, ref := range processes {
		idn, ok := n.Assistants().Read(ref)
		if !ok || idn.PID == 0 || !idn.Alive {
			return errors.New("assistant process identity is incomplete")
		}
		if ownerOf(ref.Process(), n) != n {
			return errors.New("resident assistant owner is changing")
		}
	}
	n.starts.mu.Lock()
	starting := false
	for _, rec := range n.starts.m {
		starting = starting || rec.ended.IsZero()
	}
	n.starts.mu.Unlock()
	_, codexStarting := n.panes.View().Counts()
	if starting || codexStarting > 0 {
		return errors.New("session launch is pending or unresolved")
	}
	if n.runtimes == nil {
		return errors.New("runtime registry unavailable")
	}
	// The built-in Orca bridge's sessions are Orca's chats: Orca's own update read covers them (it refuses any,
	// hostorca_launch.go), so neither its connection nor the chats it once listed is a runtime of its own here.
	// Update-only external agy connections never register, own no sessions, and can only call runtime.package.
	orcaBridge, orcaRead := n.runtimeHost.orcaBridgeInstance(), n.orcaUpdateRead()
	n.runtimes.mu.Lock()
	runtimes := 0
	for _, c := range n.runtimes.conns {
		c.mu.Lock()
		bridge := orcaRead && orcaBridge != "" && c.ready && c.hello.Runtime == orcaRuntimeID && c.hello.Instance == orcaBridge
		updateOnly := !c.ready && c.updateOnly
		c.mu.Unlock()
		if !bridge && !updateOnly {
			runtimes++
		}
	}
	for _, k := range n.runtimes.known {
		if !orcaRead || k.runtime != orcaRuntimeID {
			runtimes++
		}
	}
	n.runtimes.mu.Unlock()
	if runtimes > 0 {
		return errors.New("connected runtime lacks authoritative update inventory")
	}
	if n.runtimeHost != nil {
		n.runtimeHost.dmu.Lock()
		daemons := len(n.runtimeHost.daemons)
		n.runtimeHost.dmu.Unlock()
		if daemons > 0 {
			return errors.New("configured runtime daemon lacks authoritative update inventory")
		}
	}
	n.eng.mu.Lock()
	ready, configured := n.eng.ready, n.eng.botmux != nil
	n.eng.mu.Unlock()
	if ready == nil || !configured {
		return errors.New("host configuration has not settled")
	}
	select {
	case <-ready:
	default:
		return errors.New("host configuration has not settled")
	}
	if n.hosts == nil {
		return errors.New("host configuration unavailable")
	}
	return nil
}
