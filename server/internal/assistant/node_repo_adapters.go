package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"golang.org/x/sync/singleflight"
)

const (
	nodeRepoInventoryTTL     = 30 * time.Second
	nodeRepoInventoryTimeout = 2 * time.Second
)

type nodeRepoInventoryCache struct {
	mu        sync.Mutex
	byMachine map[string]nodeRepoInventory
	refresh   singleflight.Group
}

type nodeRepoInventory struct {
	connected time.Time
	expires   time.Time
	adapters  []repositorywire.AdapterInfo
}

type nodeRepoRegistration struct {
	machine   string
	connected time.Time
	online    bool
	info      repositorywire.AdapterInfo
}

type nodeRepositoryAdapters struct {
	devs       Devices
	cache      *nodeRepoInventoryCache
	cachedOnly bool
}

func (s *Service) nodeRepositoryAdapters() nodeRepositoryAdapters {
	return nodeRepositoryAdapters{devs: s.physicalDevices(), cache: &s.nodeRepoInventory}
}

// connections uses live transports as well as the advertised capabilities. A warm device can still be shown as online.
func (n nodeRepositoryAdapters) connections() map[string]time.Time {
	if n.devs == nil {
		return nil
	}
	live := make(map[string]bool)
	for _, id := range n.devs.ConnectedNodeIDs() {
		live[id] = true
	}
	online := make(map[string]time.Time)
	for _, machine := range n.devs.List() {
		if machine.Online && machine.RepoAdapters && live[machine.ID] {
			online[machine.ID] = n.devs.ConnectedAt(machine.ID)
		}
	}
	return online
}

func (n nodeRepositoryAdapters) missingInventory(online map[string]time.Time) map[string]time.Time {
	n.cache.mu.Lock()
	defer n.cache.mu.Unlock()
	now := time.Now()
	var missing map[string]time.Time
	for machine, connected := range online {
		entry := n.cache.byMachine[machine]
		if entry.connected != connected || !now.Before(entry.expires) {
			if missing == nil {
				missing = make(map[string]time.Time)
			}
			missing[machine] = connected
		}
	}
	return missing
}

func (n nodeRepositoryAdapters) refreshInventory(ctx context.Context, machine string, connected time.Time) {
	_, _, _ = n.cache.refresh.Do(machine+"\x00"+connected.String(), func() (any, error) {
		n.cache.mu.Lock()
		entry := n.cache.byMachine[machine]
		n.cache.mu.Unlock()
		if entry.connected == connected && time.Now().Before(entry.expires) {
			return nil, nil
		}
		call, cancel := context.WithTimeout(ctx, nodeRepoInventoryTimeout)
		defer cancel()
		raw, err := n.devs.CallNode(call, machine, repositorywire.MethodRepoAdapterInventory, nil)
		if err != nil {
			return nil, err
		}
		var reply repositorywire.AdapterInventoryResponse
		if err := json.Unmarshal(raw, &reply); err != nil {
			return nil, err
		}
		// A duplicate id on one node is ambiguous. A bad registration does not hide another node's good one.
		seen := make(map[repositorywire.AdapterID]int)
		for _, info := range reply.Adapters {
			seen[info.ID]++
		}
		valid := slices.DeleteFunc(reply.Adapters, func(info repositorywire.AdapterInfo) bool {
			return seen[info.ID] != 1 || !info.Valid()
		})
		n.cache.mu.Lock()
		defer n.cache.mu.Unlock()
		if n.devs.ConnectedAt(machine) != connected {
			return nil, nil
		}
		if n.cache.byMachine == nil {
			n.cache.byMachine = make(map[string]nodeRepoInventory)
		}
		n.cache.byMachine[machine] = nodeRepoInventory{connected: connected, expires: time.Now().Add(nodeRepoInventoryTTL), adapters: valid}
		return nil, nil
	})
}

func (n nodeRepositoryAdapters) registrations(ctx context.Context) []nodeRepoRegistration {
	online := n.connections()
	if !n.cachedOnly {
		if missing := n.missingInventory(online); len(missing) != 0 {
			var pending sync.WaitGroup
			for machine, connected := range missing {
				pending.Go(func() { n.refreshInventory(ctx, machine, connected) })
			}
			pending.Wait()
			online = n.connections()
		}
	}
	n.cache.mu.Lock()
	now := time.Now()
	maps.DeleteFunc(n.cache.byMachine, func(_ string, entry nodeRepoInventory) bool { return !now.Before(entry.expires) })
	var out []nodeRepoRegistration
	for machine, entry := range n.cache.byMachine {
		connected, live := online[machine]
		for _, info := range entry.adapters {
			out = append(out, nodeRepoRegistration{machine: machine, connected: entry.connected, online: live && connected == entry.connected, info: info})
		}
	}
	n.cache.mu.Unlock()
	slices.SortFunc(out, func(a, b nodeRepoRegistration) int { return cmp.Compare(a.machine, b.machine) })
	return out
}

func (n nodeRepositoryAdapters) NodeProviders(ctx context.Context) []repository.ProviderInfo {
	byID := make(map[string]repository.ProviderInfo)
	for _, reg := range n.registrations(ctx) {
		id := repositorywire.NodeAdapterProvider(string(reg.info.ID))
		p := byID[id]
		// Retain offline metadata only to explain unavailability. Live routes and hosts use online registrations.
		if !reg.online && p.State == repository.ProviderAvailable {
			continue
		}
		if p.ID == "" || p.State == repository.ProviderOff && reg.online {
			p = repository.ProviderInfo{ID: id, Name: reg.info.Name, LinkKinds: slices.Clone(reg.info.LinkKinds),
				State: repository.ProviderOff, SourceKind: repositorywire.ProviderSourceNodeAdapter}
		}
		if reg.online {
			p.State = repository.ProviderAvailable
			p.Machines = append(p.Machines, reg.machine)
		}
		p.Hosts = append(p.Hosts, reg.info.Hosts...)
		byID[id] = p
	}
	out := make([]repository.ProviderInfo, 0, len(byID))
	for _, p := range byID {
		slices.Sort(p.Hosts)
		p.Hosts = slices.Compact(p.Hosts)
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b repository.ProviderInfo) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

type taskRepoMachineKey struct{}

func (s *Service) withTaskRepoMachine(ctx context.Context, taskID string) context.Context {
	if task, ok := s.todoNow(taskID); ok {
		if machine := lastAgent(task).MachineID; machine != "" {
			return context.WithValue(ctx, taskRepoMachineKey{}, machine)
		}
	}
	return ctx
}

func (n nodeRepositoryAdapters) CallAdapter(ctx context.Context, hosts []string, req repositorywire.AdapterCallRequest) (repositorywire.AdapterInfo, repositorywire.AdapterCallResponse, error) {
	// The registry already discovered the provider. Read live presence again before using its inventory.
	n.cachedOnly = true
	registrations := n.registrations(ctx)
	taskMachine, _ := ctx.Value(taskRepoMachineKey{}).(string)
	if n.devs != nil && (toolCallerMachine(ctx) != "" || taskMachine != "") {
		preferred, task := n.devs.Canonical(toolCallerMachine(ctx)), n.devs.Canonical(taskMachine)
		rank := func(machine string) int {
			switch machine {
			case preferred:
				return 0
			case task:
				return 1
			default:
				return 2
			}
		}
		slices.SortStableFunc(registrations, func(a, b nodeRepoRegistration) int { return cmp.Compare(rank(a.machine), rank(b.machine)) })
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return repositorywire.AdapterInfo{}, repositorywire.AdapterCallResponse{}, err
	}
	info := repositorywire.AdapterInfo{}
	for _, reg := range registrations {
		if reg.info.ID != req.AdapterID {
			continue
		}
		info = reg.info
		if !reg.online || !reg.info.Allows(req.Op) || slices.ContainsFunc(hosts, func(host string) bool { return !slices.Contains(reg.info.Hosts, host) }) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return info, repositorywire.AdapterCallResponse{}, err
		}
		data, err := n.devs.CallNode(ctx, reg.machine, repositorywire.MethodRepoAdapterCall, raw)
		if err != nil || n.devs.ConnectedAt(reg.machine) != reg.connected {
			continue
		}
		var reply repositorywire.AdapterCallResponse
		if json.Unmarshal(data, &reply) != nil {
			return info, reply, &repository.AnswerError{Why: "invalid adapter response"}
		}
		return info, reply, nil
	}
	if err := ctx.Err(); err != nil {
		return info, repositorywire.AdapterCallResponse{}, err
	}
	return info, repositorywire.AdapterCallResponse{}, &repository.ProviderError{
		Code: "provider_off", Provider: info.Name, SourceKind: repositorywire.ProviderSourceNodeAdapter,
	}
}
