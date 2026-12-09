package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/runtimebusy"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The built-in resource lines for Agent placement. Plan and tool starts enforce
// them. Other pinned starts record the same readings without claiming a slot.
// A retained machine needs fresh metrics. An absent optional reading skips its line.

// admissionMessage builds an *i18n.Message; i18n.Err always returns one, so the gate can keep its typed reasons and
// render them in the request's language without re-looking the key up.
func admissionMessage(key string, args ...i18n.Args) *i18n.Message {
	return i18n.Err(key, args...).(*i18n.Message)
}

const admissionSettingsKey = "assistant.admission"

// Default thresholds. The hub's own computer (the one the assistant's settings route the main conversation to) gets
// the tighter memory line and its own process cap; every other computer gets the generic line. All are overridable in
// the setting, per machine, without naming any machine in code.
const (
	admissionLoadPerCore         = admissionline.DefaultLoadPerCore
	admissionMaxSwapPercent      = admissionline.DefaultMaxSwapPercent
	admissionDarwinSwapBudgetNum = admissionline.DarwinSwapBudgetNum
	admissionDarwinSwapBudgetDen = admissionline.DarwinSwapBudgetDen
	admissionDirectionCap        = 0
	admissionMinMemoryBytes      = admissionline.DefaultMinMemoryBytes
	admissionHubMinMemory        = admissionline.DefaultHubMinMemoryBytes
	// recommendMinMemoryBytes is the healthy-candidate available memory floor (4 GiB) for automatic selection
	// when the effective admission floor is lower.
	recommendMinMemoryBytes = int64(4) * 1024 * 1024 * 1024 // 4 GiB
	// placementSlotMemoryBytes is the memory budget per target concurrent Agent slot (2.5 GiB).
	placementSlotMemoryBytes = int64(2.5 * float64(1024*1024*1024))
	// placementRatioBucketScale quantizes working/(available/2.5GiB) to 0.01 steps so near-equal ratios break
	// ties toward higher available memory while preserving a strict weak ordering for sorting.
	placementRatioBucketScale  = 100.0
	admissionMaxClaudeProcs    = 20
	admissionHubMaxClaudeProcs = 20
	admissionSettingsFresh     = 5 * time.Second
	// admissionSampleFresh matches devices.metricsFresh (3 samples): an older sample means the node stopped reporting.
	admissionSampleFresh = 30 * time.Second
)

// AdmissionSettings is the assistant.admission setting. Pointer fields leave the code default in place when nil.
// Non-positive lines are invalid except DirectionCap, where zero explicitly leaves direction concurrency unlimited.
type AdmissionSettings struct {
	// Enabled nil means on. Set it false to switch the whole gate off without redeploying.
	Enabled *bool `json:"enabled,omitempty"`
	// LoadPerCore refuses non-macOS starts when load1 exceeds cores times this (4 by default); macOS skips the hard
	// 1-minute load gate and uses load per core only as a low-priority tie-breaker (#22207).
	LoadPerCore *float64 `json:"load_per_core,omitempty"`
	// MaxSwapPercent refuses when swap usage reaches this percent (80 by default) while less than a quarter of memory
	// is available. Fixed-swap systems compare swap_used against swap_total; macOS compares swap_used against 40% of
	// physical memory (32% of RAM at the default 80) because its swapfiles grow and shrink dynamically (#18742). Values
	// outside (0, 100] keep the default; a computer reporting no swap skips the line.
	MaxSwapPercent *float64 `json:"max_swap_percent,omitempty"`
	// DirectionCap is the most running execution Agents one direction may have. Nil or zero means unlimited; only a
	// positive value imposes a limit. DirectionCapByDirection overrides it for one supervising conversation id or the
	// direction's displayed name, and DirectionCapByProject for a knowledge-base project slug; the direction map wins
	// over the project map.
	DirectionCap            *int           `json:"direction_cap,omitempty"`
	DirectionCapByDirection map[string]int `json:"direction_cap_by_direction,omitempty"`
	DirectionCapByProject   map[string]int `json:"direction_cap_by_project,omitempty"`
	// Generic machine lines. MaxClaudeProcs bounds sessions working a turn at once on one computer (the fleet's working
	// count); only a computer without a fleet snapshot falls back to its OS claude process count.
	MinMemoryBytes *int64 `json:"min_memory_bytes,omitempty"`
	MaxClaudeProcs *int   `json:"max_claude_procs,omitempty"`
	// HubMachine* override the generic lines for the hub's own computer.
	HubMinMemoryBytes *int64 `json:"hub_min_memory_bytes,omitempty"`
	HubMaxClaudeProcs *int   `json:"hub_max_claude_procs,omitempty"`
	// MinFreeDiskBytes refuses a start while any writable disk the computer's latest sample reports has less free
	// space than this; nil means no line, and an older node that sends no disks skips the line rather than reading
	// it as "no space". Machines.<id>.MinFreeDiskBytes overrides it for one computer.
	MinFreeDiskBytes *int64 `json:"min_free_disk_bytes,omitempty"`
	// Machines overrides any machine's lines by its id.
	Machines map[string]MachineAdmission `json:"machines,omitempty"`
	// LauncherGroups caps tasks across launchers that draw on one shared resource (one subscription account pool behind
	// several launchers, say). Empty, the default: no launcher line at all.
	LauncherGroups []models.LauncherGroup `json:"launcher_groups,omitempty"`
	// RuntimeBusyMaxWaitMinutes bounds how long a task whose start a busy runtime refused (agy_pool_full and its kind)
	// waits in the queue before its start fails (runtime_busy_queue.go); nil means one hour.
	RuntimeBusyMaxWaitMinutes *int `json:"runtime_busy_max_wait_minutes,omitempty"`
}

// launcherGroup is the group launcher belongs to; false when no group names it.
func (cfg AdmissionSettings) launcherGroup(launcher string) (models.LauncherGroup, bool) {
	return models.LauncherGroupOf(cfg.LauncherGroups, launcher)
}

// admissionLauncherGroups are the admission setting's launcher groups, and whether the admission gate is on: the
// models read the gateways' quota pools from them.
func (s *Service) admissionLauncherGroups(ctx context.Context) ([]models.LauncherGroup, bool) {
	cfg := s.admissionSettings(ctx)
	return cfg.LauncherGroups, cfg.Enabled == nil || *cfg.Enabled
}

// MachineAdmission is one machine's line overrides.
type MachineAdmission struct {
	MinMemoryBytes   *int64   `json:"min_memory_bytes,omitempty"`
	MaxClaudeProcs   *int     `json:"max_claude_procs,omitempty"`
	LoadPerCore      *float64 `json:"load_per_core,omitempty"`
	MaxSwapPercent   *float64 `json:"max_swap_percent,omitempty"`
	MinFreeDiskBytes *int64   `json:"min_free_disk_bytes,omitempty"`
}

// admissionLimits is the resolved line for one start decision.
type admissionLimits struct {
	minMemory    int64
	maxProcs     int
	loadPerCore  float64
	maxSwap      float64 // percent
	directionCap int
	minFreeDisk  int64 // 0 when the setting carries no free-disk line
	// group is the launcher group of the start's launcher; grouped is false when none names it (no launcher line).
	group   models.LauncherGroup
	grouped bool
	// launcher is the start's launcher, for the runtime-pool line; "" when the decision is not about one start.
	launcher string
}

// withLauncher adds the launcher line of the start's launcher (already resolved by startLauncher) to lim.
func (lim admissionLimits) withLauncher(cfg AdmissionSettings, launcher string) admissionLimits {
	lim.group, lim.grouped = cfg.launcherGroup(launcher)
	lim.launcher = strings.TrimSpace(launcher)
	return lim
}

// admissionBook keeps the setting cache and the in-flight claims that make check-then-start atomic: a start counts
// against its machine, direction and launcher group from the moment it passes until its agent is linked into the todo
// (or the start fails), so neither concurrent admits nor the 10-second metrics gap can let two starts take the last slot.
type admissionBook struct {
	mu              sync.Mutex
	cached          *AdmissionSettings
	at              time.Time
	gen             uint64
	machineClaims   map[string]int
	directionClaims map[string]int
	groupClaims     map[string]int // by launcher group name
}

func (s *Service) groupClaims(groupName string) int {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.admission.groupClaims[groupName]
}

// tryClaimGroup atomically checks active plus in-flight claims for group against capVal and, when capacity remains,
// increments groupClaims[group] and returns an idempotent release function.
func (s *Service) tryClaimGroup(group string, active, capVal int) (func(), int, bool) {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	inFlight := active + s.admission.groupClaims[group]
	if inFlight >= capVal {
		return nil, inFlight, false
	}
	if s.admission.groupClaims == nil {
		s.admission.groupClaims = map[string]int{}
	}
	s.admission.groupClaims[group]++
	var done bool
	release := func() {
		s.admission.mu.Lock()
		defer s.admission.mu.Unlock()
		if done {
			return
		}
		done = true
		if s.admission.groupClaims[group] > 0 {
			s.admission.groupClaims[group]--
		}
	}
	return release, inFlight, true
}

// readAdmissionSettings reads the setting with the same short cache and write-generation fencing as the assistant's
// own settings (profile.go savedSettings). Store read errors are returned without overwriting or poisoning the cache;
// a storeless hub uses the code defaults.
func (s *Service) readAdmissionSettings(ctx context.Context) (AdmissionSettings, error) {
	b := &s.admission
	st := s.store()
	b.mu.Lock()
	if b.cached != nil && (st == nil || time.Since(b.at) < admissionSettingsFresh) {
		v := *b.cached
		b.mu.Unlock()
		return v, nil
	}
	gen := b.gen
	b.mu.Unlock()
	var v AdmissionSettings
	if st != nil {
		if _, err := st.Setting(ctx, admissionSettingsKey, &v); err != nil {
			s.logf("admission: settings: %v", err)
			return AdmissionSettings{}, err
		}
	}
	b.mu.Lock()
	if b.gen == gen {
		cp := v
		b.cached, b.at = &cp, time.Now()
	} else if b.cached != nil {
		v = *b.cached
	}
	b.mu.Unlock()
	return v, nil
}

// admissionSettings reads the setting with last-good fallback on transient store errors (matching settingsLastGood):
// a failed read never caches the zero value over previously loaded settings or poisons the cache for healthy callers.
func (s *Service) admissionSettings(ctx context.Context) AdmissionSettings {
	if v, err := s.readAdmissionSettings(ctx); err == nil {
		return v
	}
	b := &s.admission
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cached != nil {
		return *b.cached
	}
	return AdmissionSettings{}
}

func (s *Service) admissionEnabled(ctx context.Context) bool {
	v := s.admissionSettings(ctx)
	return v.Enabled == nil || *v.Enabled
}

// limitsFor resolves the lines for machineID and the starting task's direction and project.
func (s *Service) limitsFor(ctx context.Context, machineID, direction, project string, cfg AdmissionSettings) admissionLimits {
	hubMachine := s.settings(ctx).MachineID
	var osName string
	if s.devs != nil {
		if m, _, _ := s.devs.MachineResources(machineID); m != nil {
			osName = machinePlatformOS(m)
		}
	}
	over, hasOver := cfg.Machines[machineID]
	minMemory := admissionline.ResolveMinMemoryBytes(osName, machineID == hubMachine, cfg.MinMemoryBytes, cfg.HubMinMemoryBytes, over.MinMemoryBytes)
	maxProcs := admissionline.PositiveOrInt(cfg.MaxClaudeProcs, admissionMaxClaudeProcs)
	if machineID == hubMachine {
		maxProcs = admissionline.PositiveOrInt(cfg.HubMaxClaudeProcs, admissionHubMaxClaudeProcs)
	}
	directionCap := s.directionCap(ctx, direction, project, cfg)
	loadPerCore := admissionline.PositiveOrFloat(cfg.LoadPerCore, admissionLoadPerCore)
	maxSwap := admissionline.PercentOr(cfg.MaxSwapPercent, admissionMaxSwapPercent)
	minFreeDisk := admissionline.PositiveOr64(cfg.MinFreeDiskBytes, 0)
	if hasOver {
		maxProcs = admissionline.PositiveOrInt(over.MaxClaudeProcs, maxProcs)
		loadPerCore = admissionline.PositiveOrFloat(over.LoadPerCore, loadPerCore)
		maxSwap = admissionline.PercentOr(over.MaxSwapPercent, maxSwap)
		minFreeDisk = admissionline.PositiveOr64(over.MinFreeDiskBytes, minFreeDisk)
	}
	return admissionLimits{minMemory: minMemory, maxProcs: maxProcs, loadPerCore: loadPerCore, maxSwap: maxSwap,
		directionCap: directionCap, minFreeDisk: minFreeDisk}
}

// directionCap resolves one start's direction line. The count is taken per supervising conversation, so the first and
// exact match is DirectionCapByDirection keyed by that conversation id; the same map also accepts the direction's
// displayed name for a hand-written setting. A task's knowledge-base project stays as the fallback the original gate
// shipped with, then the global DirectionCap. Nil and zero mean unlimited; only a positive value imposes a limit.
func (s *Service) directionCap(ctx context.Context, direction, project string, cfg AdmissionSettings) int {
	if direction != "" {
		if cap, ok := cfg.DirectionCapByDirection[direction]; ok && cap > 0 {
			return cap
		}
		if name, ok := s.directionDisplayName(ctx, direction); ok {
			if cap, ok := cfg.DirectionCapByDirection[name]; ok && cap > 0 {
				return cap
			}
		}
	}
	if cap, ok := cfg.DirectionCapByProject[project]; ok && cap > 0 {
		return cap
	}
	if cfg.DirectionCap != nil && *cfg.DirectionCap > 0 {
		return *cfg.DirectionCap
	}
	return admissionDirectionCap
}

// directionDisplayName is the displayed name of a current leader conversation (the directions tree's name), so a
// direction_cap_by_direction entry written with a name resolves to the same line as one written with the id. False
// for a conversation that is not a current leader (the main conversation): configure its line by id.
func (s *Service) directionDisplayName(ctx context.Context, id string) (string, bool) {
	_, names := s.currentLeaders(ctx, s.settings(ctx))
	name, ok := names[id]
	return name, ok && strings.TrimSpace(name) != ""
}

// admissionMachineFacts is the resource view the gate uses for one machine.
type admissionMachineFacts struct {
	os        string // lowercase OS from machinePlatformOS ("darwin", "linux", "windows", or "")
	cores     int
	load1     *float64 // nil: the node did not report a load average (e.g. Windows), so the load condition is skipped
	available int64
	memTotal  int64
	// swapUsed and swapTotal are the swap reading; swapTotal 0 means none to judge (no swap configured, a platform
	// that cannot read it, or a reading out of range), so the swap condition is skipped
	swapUsed, swapTotal int64
	// claudeProcs nil: the node did not report a count, so the process condition is skipped; replaced by the fleet's
	// working-session count when a snapshot exists
	claudeProcs *int
	// problems are the node's machine problems (#20496); an older node reports none, which skips the health line
	problems []proto.MachineProblem
	// pools are the worker pools the computer's runtimes reported (#23413); an older node or runtime reports none,
	// which skips the runtime-pool line
	pools []proto.RuntimePool
	disks []proto.DiskSpace // writable disks from the latest sample; empty skips min_free_disk_bytes
}

// machineFacts is what the gate reads for one machine. managed=false means the resource layer does not retain this
// computer at all (no fleet bus, or a machine outside it): the caller skips machine-level checks rather than inventing
// a reason. A managed computer whose metrics are missing or stale returns a message: it denies. A fresh sample that
// simply lacks a load average (Windows has none) is not a reason to deny: the load condition is skipped for it, the
// same way a missing claude process count skips the process condition.
func (s *Service) machineFacts(machineID string) (facts admissionMachineFacts, managed bool, why *i18n.Message) {
	if s.devs == nil {
		return admissionMachineFacts{}, false, nil // no fleet manager: the caller treats this as inert
	}
	m, sample, _ := s.devs.MachineResources(machineID)
	if m == nil {
		return admissionMachineFacts{}, false, nil // not retained by the resource layer: nothing to decide on
	}
	if sample == nil {
		return admissionMachineFacts{}, true, admissionMessage("assistant-tasks.admission_no_metrics")
	}
	if time.Since(time.Unix(sample.T, 0)) > admissionSampleFresh {
		return admissionMachineFacts{}, true, admissionMessage("assistant-tasks.admission_stale")
	}
	if m.System == nil || m.System.Cores <= 0 {
		return admissionMachineFacts{}, true, admissionMessage("assistant-tasks.admission_no_cores")
	}
	if sample.MemTotal <= 0 || sample.MemUsed < 0 || sample.MemUsed > sample.MemTotal {
		return admissionMachineFacts{}, true, admissionMessage("assistant-tasks.admission_memory_ambiguous")
	}
	facts = admissionMachineFacts{
		os:          machinePlatformOS(m),
		cores:       m.System.Cores,
		load1:       sample.Load, // nil on nodes without a load average, such as Windows: the load check skips it
		available:   sample.MemTotal - sample.MemUsed,
		memTotal:    sample.MemTotal,
		claudeProcs: sample.ClaudeProcs,
		problems:    sample.Problems,
		pools:       sample.RuntimePools,
		disks:       sample.Disks,
	}
	// Unlike memory, swap is optional: a computer without swap, or a reading that makes no sense, skips the swap line
	// rather than failing admission.
	if sample.SwapTotal > 0 && sample.SwapUsed >= 0 && sample.SwapUsed <= sample.SwapTotal {
		facts.swapUsed, facts.swapTotal = sample.SwapUsed, sample.SwapTotal
	}
	return facts, true, nil
}

// workingSessions counts a machine's sessions the fleet last saw working a turn. ok is false only when the fleet has no
// snapshot for the machine at all (the fleet bus is off, or it never reported a list): a reporting machine with an
// empty or all-idle list is ok with the true count, including zero. It reads the same snapshot setSessions keeps for
// the session lists, so it costs one short lock and no node RPC.
func (s *Service) workingSessions(machineID string) (count int, ok bool) {
	if s.devs == nil {
		return 0, false
	}
	machineID = s.devs.Canonical(machineID)
	s.fleet.mu.Lock()
	prev, has := s.fleet.prev[machineID]
	s.fleet.mu.Unlock()
	if !has {
		return 0, false
	}
	for _, p := range prev {
		if p.Status == proto.StatusWorking {
			count++
		}
	}
	return count, true
}

// machineViolation checks the machine-level lines for machineID against the claims held right now, WITHOUT taking a
// claim. It is the read-only view used when ranking recommendations and on the pre-confirmation agent_start check.
// nil means it passes, including when the resource layer does not retain the machine (nothing to read, nothing to deny).
func (s *Service) machineViolation(ctx context.Context, machineID string, lim admissionLimits) *i18n.Message {
	s.admission.mu.Lock()
	claims := s.admission.machineClaims[machineID]
	s.admission.mu.Unlock()
	return s.machineViolationWith(placementOf(ctx), machineID, lim, claims)
}

// machineViolationWith applies the lines to facts plus an explicit claim count. The shared facts read happens outside
// the admission lock; only the claim count is shared state and is passed in by the caller that holds the lock.
func (s *Service) machineViolationWith(p *placement, machineID string, lim admissionLimits, claims int) *i18n.Message {
	facts, managed, why := s.machineFacts(machineID)
	if !managed {
		return nil
	}
	if why != nil {
		p.violation(machineID, why)
		return why
	}
	var first *i18n.Message
	hit := func(msg *i18n.Message) {
		p.violation(machineID, msg)
		if first == nil {
			first = msg
		}
	}
	if facts.available < lim.minMemory {
		// Memory is the measured available bytes, not a reservation counter: several in-flight starts read the same
		// sample, so claims deliberately do not decrement it the way they do the process and direction caps.
		hit(admissionMessage("assistant-tasks.admission_memory", i18n.Args{
			"available": humanBytes(facts.available), "limit": humanBytes(lim.minMemory)}))
	}
	if key, args := admissionline.Swap(facts.os, facts.available, facts.memTotal, facts.swapUsed, facts.swapTotal, lim.maxSwap); key != "" {
		hit(admissionMessage(key, args))
	}
	// The line bounds agents actually working a turn, not OS processes: a session that finished, parks or stays idle
	// keeps its claude process alive for hours, and counting those fills the machine while nothing runs. The fleet's
	// last session snapshot says how many sessions are working; only when it has no snapshot for this machine (the
	// fleet bus is off or the machine never reported a list) does the node's process count stand in.
	if working, has := s.workingSessions(machineID); has {
		facts.claudeProcs = &working
	}
	if facts.claudeProcs != nil && *facts.claudeProcs+claims >= lim.maxProcs {
		hit(admissionMessage("assistant-tasks.admission_procs", i18n.Args{
			"count": *facts.claudeProcs + claims, "limit": lim.maxProcs}))
	}
	if admissionline.EnforcesLoadGate(facts.os) && facts.load1 != nil && *facts.load1 > float64(facts.cores)*lim.loadPerCore {
		hit(admissionMessage("assistant-tasks.admission_load", i18n.Args{
			"load": fmt.Sprintf("%.1f", *facts.load1), "cores": facts.cores, "multiplier": lim.loadPerCore}))
	}
	// The health line (#20496): a problem the node would refuse every start for (a full disk holding Persona's data or
	// the home directory, processes or open files at their limit) waits or moves the task here instead.
	for _, pr := range facts.problems {
		if key := admissionProblemKeys[pr.Kind]; key != "" && pr.RefusesStarts() { // a newer node's kind: its own refusal
			hit(admissionMessage(key, apierr.MachineProblemArgs(pr)))
		}
	}
	if key, args := admissionline.FreeDisk(facts.disks, lim.minFreeDisk); key != "" {
		hit(admissionMessage(key, args))
	}
	if msg := runtimePoolViolation(facts.pools, lim.launcher); msg != nil {
		hit(msg)
	}
	return first
}

// admissionRuntimePoolFullKey is the refusal of a start whose launcher's runtime pool on the computer is full.
const admissionRuntimePoolFullKey = "assistant-tasks.admission_runtime_pool_full"

// runtimePoolViolation is the runtime-pool line (#23413): a start on a launcher whose runtime reported a full worker
// pool (the Antigravity companion's shared pool at PERSONA_AGY_SHARED_MAX) would only wait on the computer and then be
// refused with agy_pool_full, so the gate waits here instead, or moves a flexible task. Without a launcher, or a pool
// that names it, the line is skipped.
func runtimePoolViolation(pools []proto.RuntimePool, launcher string) *i18n.Message {
	busy, limit, full := runtimebusy.FullPool(pools, launcher)
	if !full {
		return nil
	}
	return admissionMessage(admissionRuntimePoolFullKey, i18n.Args{"launcher": launcher, "busy": busy, "limit": limit})
}

// admissionProblemKeys word the health line by the problem's kind (proto.MachineProblem.RefusesStarts).
var admissionProblemKeys = map[proto.MachineProblemKind]string{
	proto.ProblemDisk:      "assistant-tasks.admission_disk_full",
	proto.ProblemProcesses: "assistant-tasks.admission_out_of_processes",
	proto.ProblemOpenFiles: "assistant-tasks.admission_out_of_files",
}

// hasExplicitRecommendMinMemory reports whether machineID has a hub or per-machine minimum memory line that
// automatic selection must respect instead of raising to the generic 4 GiB recommendation floor.
func (s *Service) hasExplicitRecommendMinMemory(ctx context.Context, machineID string, cfg AdmissionSettings) bool {
	if hubMachine := s.settings(ctx).MachineID; hubMachine != "" && machineID == hubMachine {
		return true
	}
	if over, ok := cfg.Machines[machineID]; ok && over.MinMemoryBytes != nil && *over.MinMemoryBytes > 0 {
		return true
	}
	return false
}

// recommendMachine names the reachable computer best able to take work now: fresh metrics, every machine line
// passing (including at least 4 GiB available memory unless the hub or per-machine floor applies), lowest working-to-slot ratio
// ((working_agents + claims) / (available_memory / 2.5 GiB)), breaking ties toward more available memory and then
// lower load1-per-core. except and the optional suitable filter narrow the field.
func (s *Service) recommendMachine(ctx context.Context, except string, suitable func(Device) bool) (Device, bool) {
	candidates := s.rankedAdmissionMachines(ctx, except, suitable)
	if len(candidates) == 0 {
		return Device{}, false
	}
	return candidates[0], true
}

func (s *Service) rankedAdmissionMachines(ctx context.Context, except string, suitable func(Device) bool) []Device {
	if s.devs == nil {
		return nil
	}
	cfg := s.admissionSettings(ctx)
	type candidate struct {
		d           Device
		ratioBucket int64
		free        int64
		loadRate    float64
	}
	var candidates []candidate
	for _, d := range s.devices(ctx) {
		if d.ID == except {
			continue
		}
		p := placementOf(ctx)
		if p != nil {
			p.candidate(d.ID)
		}
		if !d.Reachable {
			p.hit(d.ID, "offline", nil)
			continue
		}
		if suitable != nil && !suitable(d) {
			continue
		}
		facts, managed, why := s.machineFacts(d.ID)
		if !managed {
			p.hit(d.ID, "no_resources", nil)
			continue
		}
		if why != nil {
			p.violation(d.ID, why)
			continue
		}
		lim := s.limitsFor(ctx, d.ID, "", "", cfg)
		if !s.hasExplicitRecommendMinMemory(ctx, d.ID, cfg) && lim.minMemory < recommendMinMemoryBytes {
			lim.minMemory = recommendMinMemoryBytes
		}
		s.admission.mu.Lock()
		claims := s.admission.machineClaims[d.ID]
		s.admission.mu.Unlock()
		if s.machineViolationWith(p, d.ID, lim, claims) != nil {
			continue
		}
		active := claims
		if working, has := s.workingSessions(d.ID); has {
			active += working
		} else if facts.claudeProcs != nil && *facts.claudeProcs > 0 {
			active += *facts.claudeProcs
		}
		targetSlots := float64(facts.available) / float64(placementSlotMemoryBytes)
		if targetSlots <= 0 {
			continue
		}
		slotRatio := float64(active) / targetSlots
		ratioBucket := int64(math.Round(slotRatio * placementRatioBucketScale))
		// A machine without a load average cannot show measured pressure: rank it at a zero rate so it stays eligible
		// for a reroute, and let the slot-ratio and free-memory keys order it against machines that do report a load.
		loadRate := 0.0
		if facts.load1 != nil {
			loadRate = *facts.load1 / float64(facts.cores)
		}
		if p != nil {
			c := p.candidate(d.ID)
			c.LoadPerCore, c.FreeBytes, c.SlotRatio = &loadRate, &facts.available, &slotRatio
		}
		candidates = append(candidates, candidate{d: d, ratioBucket: ratioBucket, free: facts.available, loadRate: loadRate})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].ratioBucket != candidates[j].ratioBucket {
			return candidates[i].ratioBucket < candidates[j].ratioBucket
		}
		if candidates[i].free != candidates[j].free {
			return candidates[i].free > candidates[j].free
		}
		if candidates[i].loadRate != candidates[j].loadRate {
			return candidates[i].loadRate < candidates[j].loadRate
		}
		return candidates[i].d.ID < candidates[j].d.ID
	})
	var ranked []Device
	for _, c := range candidates {
		ranked = append(ranked, c.d)
	}
	return ranked
}

// admitTaskStart is the gate for startTaskAgent. A fixed task that fails is refused. A flexible task is moved to the
// recommended machine when one can host its directory (its plan row records the reroute); when no machine can, it is
// refused too. The direction cap cannot be fixed by moving machines, so it refuses either policy. The returned release
// is idempotent and must run once the agent is linked into its todo or the start has failed for good — not when the
// session.start RPC returns — so the slot stays counted through the metrics/ledger gap.
func (s *Service) admitTaskStart(ctx context.Context, t *PlanTask) (func(), error) {
	return s.placeStart(ctx, t, placementPlan)
}

// reroutePlanTask moves t to alt and records the trail, the same fields healthyPlace writes.
func (s *Service) reroutePlanTask(ctx context.Context, t *PlanTask, from, alt Device, reason string) {
	if p := placementOf(ctx); p != nil {
		p.ReasonKey = "lowest_load"
	}
	note := i18n.T(s.lang(ctx), "assistant-tasks.admission_reroute", i18n.Args{
		"from": firstNonEmpty(from.Name, from.ID), "to": firstNonEmpty(alt.Name, alt.ID), "reason": reason})
	if t.Reroute == nil {
		t.Reroute = &PlanReroute{FromMachine: firstNonEmpty(from.Name, from.ID)}
	}
	reroute := *t.Reroute
	t.Reroute = &reroute
	t.Reroute.ToMachine = firstNonEmpty(alt.Name, alt.ID)
	t.Reroute.Reason = note
	if t.scratchWorkspace() {
		t.Machine, t.Cwd, t.WorkspaceResolved = alt.ID, "", nil
	} else {
		t.Machine, t.Cwd = alt.ID, models.Rehome(t.Cwd, from, alt)
	}
	t.noteWhy(note)
}

// admissionDeniedError marks a refusal made by the admission gate (machine resources or direction capacity), as
// against a launcher or shell failure. A plan task that hits one is queued and retried by the admission queue loop
// instead of being failed (task_queue.go, #6909); an agent_start tool call still returns it to the caller directly.
type admissionDeniedError struct {
	// msg is the user-facing admission_refused sentence for the request's language.
	msg *i18n.Message
	// reason is the specific gate line (load, memory, process or direction cap) the task is waiting on.
	reason *i18n.Message
	// recommended is the ID of the healthy computer named in msg, if one was found.
	recommended string
}

func (e *admissionDeniedError) Error() string { return e.msg.Error() }
func (e *admissionDeniedError) Unwrap() error { return e.msg }

// isAdmissionDenied reports whether err is (or wraps) an admission-gate refusal.
func isAdmissionDenied(err error) bool {
	var denied *admissionDeniedError
	return errors.As(err, &denied)
}

// admissionRefused words a fixed-policy denial, naming the least-loaded compatible alternative when one exists, and
// records one structured log line so a blocked dispatch is visible in the hub log without reading the todo ledger. The
// line carries only the machine id, the direction id (empty for an agent_start check), the reason's stable i18n key and
// its numeric args; the user-facing sentence stays in the returned error.
func (s *Service) admissionRefused(ctx context.Context, task *PlanTask, direction, launcher string, reason *i18n.Message) error {
	machineID := ""
	if task != nil {
		machineID = task.Machine
	}
	if p := placementOf(ctx); p != nil && reason != nil {
		p.ReasonKey = reason.Key
		p.violation(machineID, reason)
	}
	if reason != nil {
		if direction != "" {
			s.logf("admission: refused: machine=%s direction=%s reason=%s args=%v", machineID, direction, reason.Key, reason.Args)
		} else {
			s.logf("admission: refused: machine=%s reason=%s args=%v", machineID, reason.Key, reason.Args)
		}
	}
	machine := machineID
	if d, ok := s.device(ctx, machineID); ok {
		machine = firstNonEmpty(d.Name, machineID)
	}
	recommend, recommended := "", ""
	// Another computer frees no slot in a shared limit (launcher group or direction cap), so name none.
	if reason == nil || !sharedAdmissionLimit(reason) {
		var suitable func(Device) bool
		if task != nil {
			from, _ := s.machineByName(ctx, machineID)
			suitable = func(alt Device) bool {
				if verdict, ok := s.currentPlacementMachineVerdict(alt.ID, s.placementNow()); ok && verdict.Level == placementMachineVerdictBlocked && task.placementForceReason() == "" {
					return false
				}
				return s.admissionRerouteCompatible(ctx, *task, from, alt, launcher)
			}
		}
		if alt, ok := s.recommendMachine(ctx, machineID, suitable); ok {
			recommended = alt.ID
			if p := placementOf(ctx); p != nil {
				p.Recommendation = alt.ID
			}
			recommend = i18n.T(s.lang(ctx), "assistant-tasks.admission_recommend", i18n.Args{
				"machine": firstNonEmpty(alt.Name, alt.ID)})
		}
	}
	return &admissionDeniedError{
		msg: admissionMessage("assistant-tasks.admission_refused", i18n.Args{
			"machine": machine, "reason": reason.Text(s.lang(ctx)), "recommend": recommend}),
		reason: reason, recommended: recommended,
	}
}

// checkAgentStart is the agent_start tool's machine-level and launcher-group check without a claim: run it before the
// phone confirmation card so the user is never asked to approve a start that will be refused. launcher is the one the
// start runs (startLauncher already applied).
func (s *Service) checkAgentStart(ctx context.Context, machineID, launcher string) error {
	return s.checkAgentStartInPool(ctx, machineID, launcher, "")
}

func (s *Service) checkAgentStartInPool(ctx context.Context, machineID, launcher, pool string) error {
	_, err := s.placeStart(ctx, &PlanTask{Machine: machineID, Launcher: launcher, Pool: pool}, placementPreflight)
	return err
}

// admitAgentStart re-checks the (possibly rerouted) target and atomically reserves its machine slot. The release runs
// when the tool call ends, after the start attempt. A full launcher group refuses it at once: a tool call cannot wait in the admission queue.
func (s *Service) admitAgentStart(ctx context.Context, machineID, launcher string) (func(), error) {
	return s.admitAgentStartInPool(ctx, machineID, launcher, "")
}

func (s *Service) admitAgentStartInPool(ctx context.Context, machineID, launcher, pool string) (func(), error) {
	return s.placeStart(ctx, &PlanTask{Machine: machineID, Launcher: launcher, Pool: pool}, placementReserve)
}

// claimIfAllowed evaluates every line against the current claims and, only when they all pass, reserves one slot on
// the machine and direction in the SAME critical section. This is the atomic check-and-claim: no two concurrent starts
// can both read the pre-admit counts and both take the final slot. The machine facts come from the devices manager's
// in-memory snapshots (no node RPC or lock cycle back into this package), so reading them under admission.mu cannot
// stall; only the claim maps are mutable shared state, and every mutation is here.
func (s *Service) claimIfAllowed(ctx context.Context, machineID, direction string, lim admissionLimits) (func(), *i18n.Message) {
	release := func() {}
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	if violation := s.placementViolationLocked(placementOf(ctx), machineID, direction, lim); violation != nil {
		return release, violation
	}
	if s.admission.machineClaims == nil {
		s.admission.machineClaims = map[string]int{}
	}
	if s.admission.directionClaims == nil {
		s.admission.directionClaims = map[string]int{}
	}
	if s.admission.groupClaims == nil {
		s.admission.groupClaims = map[string]int{}
	}
	s.admission.machineClaims[machineID]++
	if direction != "" {
		s.admission.directionClaims[direction]++
	}
	group := ""
	if lim.grouped {
		group = lim.group.Name
		s.admission.groupClaims[group]++
	}
	var done bool
	return func() {
		s.admission.mu.Lock()
		defer s.admission.mu.Unlock()
		if done { // idempotent: link and failure paths can both run
			return
		}
		done = true
		if s.admission.machineClaims[machineID] > 0 {
			s.admission.machineClaims[machineID]--
		}
		if direction != "" && s.admission.directionClaims[direction] > 0 {
			s.admission.directionClaims[direction]--
		}
		if group != "" && s.admission.groupClaims[group] > 0 {
			s.admission.groupClaims[group]--
		}
	}, nil
}

func (s *Service) placementViolation(ctx context.Context, machine, direction string, lim admissionLimits) *i18n.Message {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.placementViolationLocked(placementOf(ctx), machine, direction, lim)
}

// placementViolationLocked runs the same lines for a reservation and a report. The
// first refusal still determines the queue and the error seen by the caller.
func (s *Service) placementViolationLocked(p *placement, machine, direction string, lim admissionLimits) *i18n.Message {
	first := s.groupViolationLocked(lim)
	p.violation(machine, first)
	if why := s.machineViolationWith(p, machine, lim, s.admission.machineClaims[machine]); first == nil {
		first = why
	}
	if direction != "" && lim.directionCap > 0 {
		running := s.directionCountLocked(direction) + s.admission.directionClaims[direction]
		if running >= lim.directionCap {
			why := admissionMessage("assistant-tasks.admission_direction_full", i18n.Args{"running": running, "limit": lim.directionCap})
			p.violation(machine, why)
			if first == nil {
				first = why
			}
		}
	}
	return first
}

// admissionGroupFullKey is the refusal of a full launcher group. The admission queue waits it out without a time
// limit (task_queue.go): a shared pool that is full is expected to free up, and nothing else can be done meanwhile.
const admissionGroupFullKey = "assistant-tasks.admission_launcher_group_full"

// groupViolation is the launcher-group line against the claims held right now, WITHOUT taking a claim.
func (s *Service) groupViolation(lim admissionLimits) *i18n.Message {
	if !lim.grouped {
		return nil
	}
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.groupViolationLocked(lim)
}

// groupViolationLocked is groupViolation for a caller holding admission.mu.
func (s *Service) groupViolationLocked(lim admissionLimits) *i18n.Message {
	if !lim.grouped {
		return nil
	}
	if running := s.groupCountLocked(lim.group) + s.admission.groupClaims[lim.group.Name]; running >= lim.group.Cap {
		return admissionMessage(admissionGroupFullKey, i18n.Args{
			"group": lim.group.Name, "running": running, "limit": lim.group.Cap})
	}
	return nil
}

// taskDirection resolves the direction (supervising conversation) a plan task's running agents count against: its
// todo's stored ledger, else the plan task's own supervisor. "" means the direction cannot be established and the
// direction cap is not evaluated for this start.
func (s *Service) taskDirection(ctx context.Context, t *PlanTask) string {
	if t.TodoID != "" {
		if todo, ok := s.todoNow(t.TodoID); ok && todo.Supervision != nil && todo.Supervision.Supervisor != "" {
			return todo.Supervision.Supervisor
		}
	}
	return t.Supervisor
}

// directionCountLocked is the ledger part of a direction's in-flight count: open tasks of the direction whose linked
// execution Agent is actually working a turn in the fleet's latest session snapshot. A task that is parked, waiting
// for the owner's decision, or finished and held short of live keeps its agent linked but idle, so it occupies no
// direction slot, and neither does an agent whose session is not working. It only reads the todo book (its RLock),
// never the admission lock, so it is safe to call while admission.mu is held. The fleet snapshot is read after the
// todo lock is released, so this never nests the fleet lock under the todo lock.
func (s *Service) directionCountLocked(direction string) int {
	type linkedAgent struct{ machine, session string }
	var candidates []linkedAgent
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || t.Cancelled() || t.Supervision == nil || t.Supervision.Supervisor != direction {
			continue
		}
		if directionIdle(t) {
			continue
		}
		for _, a := range t.Agents {
			if a.active() {
				candidates = append(candidates, linkedAgent{a.MachineID, a.SessionID})
				break // one slot per task, however many agents it links
			}
		}
	}
	s.todos.mu.RUnlock()
	n := 0
	for _, a := range candidates {
		if s.seenWorking(a.machine, a.session) {
			n++
		}
	}
	return n
}

// groupCountLocked is the ledger part of a launcher group's in-flight count, on every computer: open tasks, of any
// direction, whose linked execution Agent is working a turn on one of the group's launchers in the fleet's latest
// session snapshot. A task counts once however many agents it links, and the tasks directionIdle leaves out of a
// direction leave the group too, so "a running task" means the same in both lines. Like directionCountLocked it takes
// only the todo read lock, then reads the fleet snapshot after releasing it.
func (s *Service) groupCountLocked(g models.LauncherGroup) int {
	members := make(map[string]bool, len(g.Launchers))
	for _, name := range g.Launchers {
		if name = strings.TrimSpace(name); name != "" {
			members[name] = true
		}
	}
	type linkedAgent struct{ machine, session string }
	var tasks [][]linkedAgent
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil || t.Cancelled() || directionIdle(t) {
			continue
		}
		var agents []linkedAgent
		for _, a := range t.Agents {
			if a.active() {
				agents = append(agents, linkedAgent{a.MachineID, a.SessionID})
			}
		}
		if len(agents) > 0 {
			tasks = append(tasks, agents)
		}
	}
	s.todos.mu.RUnlock()
	n := 0
	for _, agents := range tasks {
		for _, a := range agents {
			machine := a.machine
			if s.devs != nil {
				machine = s.devs.Canonical(machine)
			}
			if row := s.fleetPrevious(machine)[a.session]; row.Status == proto.StatusWorking && members[row.Launcher] {
				n++
				break // one slot per task
			}
		}
	}
	return n
}

// groupInFlight counts a launcher group's running tasks plus starts admitted but not linked yet (tests, diagnostics).
func (s *Service) groupInFlight(g models.LauncherGroup) int {
	s.admission.mu.Lock()
	defer s.admission.mu.Unlock()
	return s.groupCountLocked(g) + s.admission.groupClaims[g.Name]
}

// directionIdle says an open task's linked agent is not consuming a direction slot: parked tasks, tasks waiting for
// the owner to decide (a needs_user review or the done judge's owner wait), and tasks whose work is finished and held
// short of live (stopped at a PR, merged but not deployed, or deployed off by default).
func directionIdle(t *Todo) bool {
	if v := t.Supervision; v != nil {
		if v.parking() != nil || v.State == reviewNeedsUser || v.Waits != nil {
			return true
		}
	}
	return t.Delivery != nil && t.Delivery.held()
}

// directionInFlight counts a direction's linked active agents plus starts admitted but not linked yet. Used by tests
// and diagnostics; the hot admit path calls directionCountLocked directly while holding the admission lock.
func (s *Service) directionInFlight(ctx context.Context, direction string) int {
	s.admission.mu.Lock()
	claims := s.admission.directionClaims[direction]
	s.admission.mu.Unlock()
	return s.directionCountLocked(direction) + claims
}

// humanBytes renders a byte size with binary units for the denial sentences (admissionline.HumanBytes).
var humanBytes = admissionline.HumanBytes

// ---- persona_settings: read and change assistant.admission with the phone approval card ----

// getAdmission renders the whole admission setting for persona_settings (the code defaults fill every nil field, so
// the reader always sees the effective lines).
func (s *Service) getAdmission(ctx context.Context) (string, error) {
	v, err := s.readAdmissionSettings(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// setAdmission replaces the admission setting after the user approves the change card. A half-filled document is
// valid: every pointer field nil means "keep the code default", direction_cap zero means unlimited, and other explicit
// non-positive lines are refused.
func (s *Service) setAdmission(ctx context.Context, v json.RawMessage) (*ownChange, error) {
	var in AdmissionSettings
	if err := json.Unmarshal(v, &in); err != nil {
		return nil, fmt.Errorf("value must be an AdmissionSettings JSON object: %v", err)
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	was, err := s.readAdmissionSettings(ctx)
	if err != nil {
		return nil, err
	}
	before, _ := json.Marshal(was)
	after, _ := json.Marshal(in)
	if bytes.Equal(before, after) {
		return &ownChange{summary: "assistant.admission did not change"}, nil
	}
	hubMachine := s.settings(ctx).MachineID
	return &ownChange{
		preview: &settingChangePreview{
			before: redactJSONForPreview(before),
			after:  redactJSONForPreview(after),
		},
		proposalDigest: settingProposalDigest(admissionSettingsKey, "set", string(before), string(after)),
		cardText:       func(l i18n.Lang) string { return admissionChangeCard(l, was, in, hubMachine) },
		apply: func(ctx context.Context) (string, error) {
			if err := s.models().PutSetting(ctx, admissionSettingsKey, &in); err != nil {
				return "", err
			}
			// Refresh the cache and bump gen so concurrent stale reads cannot overwrite the approved lines.
			cp := in
			s.admission.mu.Lock()
			s.admission.gen++
			s.admission.cached, s.admission.at = &cp, time.Now()
			s.admission.mu.Unlock()
			s.wakePendingPlacement()
			return "assistant.admission updated; the next execution-agent start uses the new lines.", nil
		}}, nil
}

// validate rejects negative direction_cap and other explicitly non-positive lines rather than letting positiveOr*
// silently ignore them, and keeps every map key non-empty so a setting cannot carry dead entries.
func (cfg AdmissionSettings) validate() error {
	bad := func(field string) error { return fmt.Errorf("%s must be a positive number when set", field) }
	if cfg.LoadPerCore != nil && *cfg.LoadPerCore <= 0 {
		return bad("load_per_core")
	}
	if cfg.DirectionCap != nil && *cfg.DirectionCap < 0 {
		return fmt.Errorf("direction_cap must be a non-negative number when set")
	}
	if cfg.MinMemoryBytes != nil && *cfg.MinMemoryBytes <= 0 {
		return bad("min_memory_bytes")
	}
	if cfg.MaxClaudeProcs != nil && *cfg.MaxClaudeProcs <= 0 {
		return bad("max_claude_procs")
	}
	if cfg.MinFreeDiskBytes != nil && *cfg.MinFreeDiskBytes <= 0 {
		return bad("min_free_disk_bytes")
	}
	if cfg.HubMinMemoryBytes != nil && *cfg.HubMinMemoryBytes <= 0 {
		return bad("hub_min_memory_bytes")
	}
	if cfg.HubMaxClaudeProcs != nil && *cfg.HubMaxClaudeProcs <= 0 {
		return bad("hub_max_claude_procs")
	}
	if cfg.RuntimeBusyMaxWaitMinutes != nil && *cfg.RuntimeBusyMaxWaitMinutes <= 0 {
		return bad("runtime_busy_max_wait_minutes")
	}
	for k, cap := range cfg.DirectionCapByDirection {
		if strings.TrimSpace(k) == "" || cap <= 0 {
			return fmt.Errorf("direction_cap_by_direction entries need a non-empty direction id or name and a positive cap")
		}
	}
	for k, cap := range cfg.DirectionCapByProject {
		if strings.TrimSpace(k) == "" || cap <= 0 {
			return fmt.Errorf("direction_cap_by_project entries need a non-empty project slug and a positive cap")
		}
	}
	names, members := map[string]bool{}, map[string]string{}
	for _, g := range cfg.LauncherGroups {
		name := strings.TrimSpace(g.Name)
		if name == "" || g.Cap <= 0 || len(g.Launchers) == 0 {
			return fmt.Errorf("launcher_groups entries need a name, at least one launcher and a positive cap")
		}
		if names[name] {
			return fmt.Errorf("launcher_groups: the name %q is used twice", name)
		}
		names[name] = true
		if g.QuotaPool != nil && !g.QuotaPool.Valid() {
			return fmt.Errorf("launcher_groups: quota_pool needs a usage source ID and provider claude or codex")
		}
		for _, l := range g.Launchers {
			l = strings.TrimSpace(l)
			if l == "" {
				return fmt.Errorf("launcher_groups: %q lists an empty launcher name", name)
			}
			if other, ok := members[l]; ok {
				return fmt.Errorf("launcher_groups: launcher %q is in both %q and %q; a launcher belongs to one group", l, other, name)
			}
			members[l] = name
		}
	}
	for id, m := range cfg.Machines {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("machines entries need a machine id")
		}
		if m.MinMemoryBytes != nil && *m.MinMemoryBytes <= 0 {
			return bad("machines.min_memory_bytes")
		}
		if m.MaxClaudeProcs != nil && *m.MaxClaudeProcs <= 0 {
			return bad("machines.max_claude_procs")
		}
		if m.LoadPerCore != nil && *m.LoadPerCore <= 0 {
			return bad("machines.load_per_core")
		}
		if m.MinFreeDiskBytes != nil && *m.MinFreeDiskBytes <= 0 {
			return bad("machines.min_free_disk_bytes")
		}
	}
	return nil
}
