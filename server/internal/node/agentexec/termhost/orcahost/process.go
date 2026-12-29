package orcahost

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Process is an agent process in front in one of Orca's terminals.
type Process struct {
	pid   int
	agent string // claude | codex | traex | omp | agy
	cwd   string
	start time.Time // when it started (to the second; zero when unknown)
	birth string    // macOS process identity for a later directory lookup
}

func NewProcess(pid int, agent, cwd string, start time.Time, birth string) Process {
	return Process{pid: pid, agent: agent, cwd: cwd, start: start, birth: birth}
}

// ProcessCache keeps the latest process scan result ordered by scan initiation sequence
// and guarded by an optional refresh-validity predicate so slower or invalidated scans
// never overwrite newer cached state or refresh the cached timestamp.
type ProcessCache struct {
	mu      sync.Mutex
	procs   map[string][]Process
	err     error
	seq     uint64
	applied uint64
	clock   func() time.Time
}

func (c *ProcessCache) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// Read returns cached processes when *atPtr is within maxAge; otherwise it runs scan and
// commits the result only if no newer scan has already committed and commitGuard permits it.
// When mu is non-nil, mu guards *atPtr and the cache state (preserving caller lock ownership
// when tests reset *atPtr under mu); commitGuard, if non-nil, invokes its callback while
// holding any outer refresh lock so lock ordering stays outer -> mu.
func (c *ProcessCache) Read(
	mu *sync.Mutex,
	maxAge time.Duration,
	atPtr *time.Time,
	scan func() (map[string][]Process, error),
	commitGuard func(func()),
) (map[string][]Process, error) {
	if mu == nil {
		mu = &c.mu
	}
	mu.Lock()
	if maxAge > 0 && atPtr != nil && !atPtr.IsZero() && c.now().Sub(*atPtr) <= maxAge {
		procs, err := c.procs, c.err
		mu.Unlock()
		return procs, err
	}
	c.seq++
	seq := c.seq
	mu.Unlock()

	procs, err := scan()

	commit := func() {
		mu.Lock()
		defer mu.Unlock()
		if seq >= c.applied {
			c.applied = seq
			c.procs, c.err = procs, err
			if atPtr != nil {
				*atPtr = c.now()
			}
		}
	}
	if commitGuard != nil {
		commitGuard(commit)
	} else {
		commit()
	}
	return procs, err
}

// PaneProcesses are the agent processes in front whose ORCA_PANE_KEY is the pane, claude first.
func (h *Host) PaneProcesses(ctx context.Context, pane host.PaneRef) ([]int, error) {
	procs, err := h.local.Processes(ProcessesMaxAge)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, p := range h.procsIn(procs, pane.ID) {
		pids = append(pids, p.pid)
	}
	return pids, nil
}
