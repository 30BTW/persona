package imessage

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const machineStatusTimeout = 5 * time.Second

type nameLoad struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	aborted bool
	name    string
}

// machineNameResolver resolves the selected Mac's display name outside the status mutex with a bounded timeout,
// singleflight coalescing, caller-cancellation support and panic recovery. Cached is non-blocking.
type machineNameResolver struct {
	machineID string
	allowed   bool
	initCtx   context.Context
	call      func(ctx context.Context, method string, params, out any) error

	mu      sync.Mutex
	cached  string
	loading *nameLoad
}

func newMachineNameResolver(machineID string, allowed bool, initCtx context.Context,
	call func(ctx context.Context, method string, params, out any) error) *machineNameResolver {
	return &machineNameResolver{machineID: machineID, allowed: allowed, initCtx: initCtx, call: call}
}

func (r *machineNameResolver) Cached() string {
	r.mu.Lock()
	name := r.cached
	r.mu.Unlock()
	if name != "" {
		return name
	}
	return r.machineID
}

func (r *machineNameResolver) Resolve(reqCtx context.Context, machine string) string {
	if machine != r.machineID {
		return machine
	}
	r.mu.Lock()
	if r.cached != "" {
		name := r.cached
		r.mu.Unlock()
		return name
	}
	if !r.allowed {
		r.cached = r.machineID
		r.mu.Unlock()
		return r.machineID
	}
	if reqCtx != nil && reqCtx.Err() != nil {
		r.mu.Unlock()
		return r.machineID
	}
	load := r.loading
	if load != nil {
		load.waiters++
		r.mu.Unlock()
	} else {
		baseCtx := r.initCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		loadCtx, cancel := context.WithTimeout(baseCtx, machineStatusTimeout)
		load = &nameLoad{done: make(chan struct{}), cancel: cancel, waiters: 1}
		r.loading = load
		r.mu.Unlock()
		go r.runLoad(load, loadCtx)
	}

	var reqDone <-chan struct{}
	if reqCtx != nil {
		reqDone = reqCtx.Done()
	}
	select {
	case <-load.done:
		if load.name != "" {
			return load.name
		}
		return r.machineID
	case <-reqDone:
		var cancelLoad context.CancelFunc
		r.mu.Lock()
		load.waiters--
		if load.waiters == 0 {
			load.aborted = true
			cancelLoad = load.cancel
			if r.loading == load {
				r.loading = nil
			}
		}
		r.mu.Unlock()
		if cancelLoad != nil {
			cancelLoad()
		}
		return r.Cached()
	}
}

func (r *machineNameResolver) runLoad(load *nameLoad, loadCtx context.Context) {
	defer load.cancel()
	// Wake waiters even if the load panics; the panic itself is left to surface as a process defect
	// rather than being swallowed at an unlisted recover site.
	defer func() {
		r.mu.Lock()
		if r.loading == load {
			r.loading = nil
		}
		r.mu.Unlock()
		close(load.done)
	}()

	var machine wire.MachinesStatusResult
	var resolved string
	if err := r.call(loadCtx, "machines.status", wire.MachinesStatusParams{MachineID: r.machineID}, &machine); err == nil &&
		machine.MachineID == r.machineID {
		resolved = sanitizeDisplayName(machine.Name)
	}

	r.mu.Lock()
	if !load.aborted && resolved != "" {
		if r.cached == "" {
			r.cached = resolved
		}
		load.name = r.cached
	}
	r.mu.Unlock()
}
