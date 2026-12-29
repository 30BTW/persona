package memguard

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Linux systemd cgroup memory protection (control plane + Agent slice + one-click protect/undo).
//
// Control-plane services (hub, resident node, built-in manager) stay in the default user app.slice with
// OOMPolicy=continue, MemoryLow, CPUWeight/IOWeight=1000 and OOMScoreAdjust=100 (upgraded to -900 by
// `protect`). Heavy coding Agent sessions run in a dedicated user slice (`app-persona-agents.slice`, under
// `app-persona.slice`) with low CPU/IO weights and a TasksMax computed at startup as 25% of the smaller of
// /proc/sys/kernel/pid_max and threads-max (an absolute integer passed to `systemctl set-property`; the persistent
// protect drop-in keeps TasksMax=25%, which unit files read correctly), plus dynamic MemoryHigh/MemoryMax derived from
// host RAM and swap. systemd 255 rewrites a runtime percentage TasksMax into a scaled 50-TasksMaxScale.conf that
// daemon-reload reapplies with a wrong value, so after a successful runtime apply Persona removes that one legacy file.
// Assistant runner scopes (`persona-runner-*.scope`) live in a separate sibling slice
// (`app-persona-assistant.slice`) so a runaway build inside an Agent session cannot take down the assistant
// conversation or control plane.
//
// On legacy cgroup v1 hosts (where user systemd cannot enforce MemoryLow/MemoryMax in user space), slice
// memory limits degrade cleanly without failing startup, and Agent shells raise their own Linux
// /proc/$$/oom_score_adj (unprivileged) so the kernel OOM killer still evicts runaway Agents first.

const (
	// PersonaParentSlice is the common user slice for Persona workload slices.
	PersonaParentSlice = "app-persona.slice"
	// AgentSlice is the dedicated user slice for coding Agent transient scopes.
	AgentSlice = "app-persona-agents.slice"
	// AssistantSlice is the dedicated user slice for detached assistant runner scopes.
	AssistantSlice = "app-persona-assistant.slice"

	// AgentMemoryMaxEnv overrides the dynamic MemoryMax on AgentSlice (e.g. "12G", "8192M", "infinity", "off").
	AgentMemoryMaxEnv = "PERSONA_AGENT_MEMORY_MAX"
	// AgentMemoryHighEnv overrides the dynamic MemoryHigh on AgentSlice.
	AgentMemoryHighEnv = "PERSONA_AGENT_MEMORY_HIGH"
	// AgentOOMScoreAdjEnv overrides the unprivileged oom_score_adj raised for Agent shells (default 500; 0/off disables).
	AgentOOMScoreAdjEnv = "PERSONA_AGENT_OOM_SCORE_ADJ"

	// DefaultAgentOOMScoreAdj is the default unprivileged /proc/$$/oom_score_adj for Agent shells on Linux
	// (primary fallback on cgroup v1; harmless hint on cgroup v2).
	DefaultAgentOOMScoreAdj = 500
	// MaxAgentOOMScoreAdj is the maximum valid Linux oom_score_adj value.
	MaxAgentOOMScoreAdj = 1000

	// ServiceOOMPolicyVersion is the first systemd release supporting OOMPolicy= in service units.
	ServiceOOMPolicyVersion = 243
	// ScopeOOMPolicyVersion is the first systemd release supporting OOMPolicy= in scope units.
	ScopeOOMPolicyVersion = 253

	// ProtectDropinName is the systemd drop-in filename managed by `protect` and `--undo`.
	ProtectDropinName = "90-persona-protect.conf"

	// Default control-plane systemd unit MemoryLow values.
	HubMemoryLow         = "1536M"
	ManagerMemoryLow     = "1536M"
	NodeMemoryLow        = "512M"
	ControlCPUWeight     = "1000"
	ControlIOWeight      = "1000"
	ControlOOMScore      = "100"
	ProtectedOOMScore    = "-900"
	DefaultUserOOMAdj    = "200"
	AncestorMemoryLow    = "2G"
	SystemSliceMemoryLow = "512M"
	InitScopeMemoryLow   = "256M"
	OptionalSvcMemLow    = "256M"
	AgentSliceCPU        = "10"
	AgentSliceIO         = "10"
	// agentSliceTasksMaxPercent is the share of the kernel task/thread ceiling applied to the Agent slice.
	// The persistent protect drop-in writes AgentSliceTasksMax literally (systemd reads unit-file percentages
	// correctly); runtime `set-property --runtime` must instead receive the computed absolute integer.
	AgentSliceTasksMax = "25%"
	// agentSliceTasksMaxPercent is the integer share used when computing the runtime TasksMax value.
	agentSliceTasksMaxPercent = 25
	// agentSliceTasksMaxScaleDropin is the runtime drop-in systemd 255 writes for a percentage TasksMax.
	// It stores a rescaled absolute value and overrides the integer drop-in on daemon-reload because its
	// filename sorts after 50-TasksMax.conf; older Persona versions left it behind and startup removes it.
	agentSliceTasksMaxScaleDropin = "50-TasksMaxScale.conf"

	// Cgroup mode identifiers (plain strings to keep library layer free of app-named-primitive).
	CgroupModeUnknown     = "unknown"
	CgroupModeV2          = "v2"
	CgroupModeV1          = "v1"
	CgroupModeUnavailable = "unavailable"

	// Protection readiness states (plain strings).
	ProtectStateProtectedV2  = "protected_v2"
	ProtectStateProtectedV1  = "protected_v1"
	ProtectStateUnprotected  = "unprotected"
	ProtectStateUnavailable  = "unavailable"
	ProtectStateNotLinux     = "not_linux"
	ProtectStateNoUserSystem = "no_user_systemd"

	gib = int64(1) << 30
)

// ControlPlaneUnitLines returns the systemd [Service] protection directives for a control-plane unit.
// memoryLow is e.g. HubMemoryLow ("1536M") or NodeMemoryLow ("512M").
// When systemdVersion is > 0 and < ServiceOOMPolicyVersion (243), OOMPolicy=continue is omitted so
// older systemd releases do not reject or warn on an unknown directive. When systemdVersion == 0
// (unknown / static template generation), OOMPolicy=continue is included.
func ControlPlaneUnitLines(memoryLow string, systemdVersion int) []string {
	lines := make([]string, 0, 5)
	if systemdVersion == 0 || systemdVersion >= ServiceOOMPolicyVersion {
		lines = append(lines, "OOMPolicy=continue")
	}
	if memoryLow != "" {
		lines = append(lines, "MemoryLow="+memoryLow)
	}
	lines = append(lines,
		"CPUWeight="+ControlCPUWeight,
		"IOWeight="+ControlIOWeight,
		"OOMScoreAdjust="+ControlOOMScore,
	)
	return lines
}

// ParseSystemdVersion parses the major version from `systemctl --version` output
// (e.g. "systemd 252 (252.30-1~deb12u2)"), returning 0 when unparseable.
func ParseSystemdVersion(out string) int {
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "systemd" {
		return 0
	}
	v, err := strconv.Atoi(f[1])
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// ParseMeminfo reads MemTotal and SwapTotal (in bytes) from Linux /proc/meminfo text.
func ParseMeminfo(raw []byte) (memTotalBytes, swapTotalBytes int64, ok bool) {
	var seenMem bool
	for _, line := range strings.Split(string(raw), "\n") {
		k, rest, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || val < 0 {
			continue
		}
		mult := int64(1)
		if len(fields) >= 2 && strings.EqualFold(fields[1], "kB") {
			mult = 1024
		}
		switch strings.TrimSpace(k) {
		case "MemTotal":
			memTotalBytes = val * mult
			seenMem = memTotalBytes > 0
		case "SwapTotal":
			swapTotalBytes = val * mult
		}
	}
	return memTotalBytes, swapTotalBytes, seenMem
}

// sliceLimits holds computed systemd MemoryHigh and MemoryMax values for AgentSlice.
type sliceLimits struct {
	memoryHigh string
	memoryMax  string
	hasSwap    bool
	memTotal   int64
	swapTotal  int64
	overridden bool
}

// SliceLimits is an alias so callers can inspect computed limits without adding an app-exported-record.
type SliceLimits = sliceLimits

// MemoryHigh returns the computed systemd MemoryHigh property string (e.g. "24G" or "infinity").
func (l sliceLimits) MemoryHigh() string { return l.memoryHigh }

// MemoryMax returns the computed systemd MemoryMax property string (e.g. "28G" or "infinity").
func (l sliceLimits) MemoryMax() string { return l.memoryMax }

// HasSwap reports whether host swap was detected.
func (l sliceLimits) HasSwap() bool { return l.hasSwap }

// MemTotalBytes returns the host MemTotal in bytes.
func (l sliceLimits) MemTotalBytes() int64 { return l.memTotal }

// SwapTotalBytes returns the host SwapTotal in bytes.
func (l sliceLimits) SwapTotalBytes() int64 { return l.swapTotal }

// Overridden reports whether an environment variable overrode either limit.
func (l sliceLimits) Overridden() bool { return l.overridden }

// ComputeAgentSliceLimits computes dynamic MemoryHigh and MemoryMax for app-persona-agents.slice.
//
// Default formula (when total > 0):
//   - MemoryMax  = max(total - 4 GiB, total * 3 / 4)
//   - MemoryHigh = max(total - 6 GiB, total / 2) when swapTotal > 0;
//     "infinity" when swapTotal == 0 (avoids memory.high throttling deadlock without swap).
//
// Environment overrides (getenv may be nil):
//   - PERSONA_AGENT_MEMORY_MAX: explicit systemd memory value (e.g. "16G", "8192M", "infinity", "off"/"none" -> "infinity")
//   - PERSONA_AGENT_MEMORY_HIGH: explicit systemd memory value
func ComputeAgentSliceLimits(memTotalBytes, swapTotalBytes int64, getenv func(string) string) SliceLimits {
	res := sliceLimits{
		hasSwap:   swapTotalBytes > 0,
		memTotal:  memTotalBytes,
		swapTotal: swapTotalBytes,
	}
	if memTotalBytes > 0 {
		maxBytes := max(memTotalBytes-4*gib, (memTotalBytes*3)/4)
		res.memoryMax = FormatSystemdBytes(maxBytes)
		if swapTotalBytes > 0 {
			highBytes := max(memTotalBytes-6*gib, memTotalBytes/2)
			if highBytes > maxBytes {
				highBytes = maxBytes
			}
			res.memoryHigh = FormatSystemdBytes(highBytes)
		} else {
			res.memoryHigh = "infinity"
		}
	}
	if getenv != nil {
		if v, ok := normalizeMemoryOverride(LookupEnvPrefixed(getenv, AgentMemoryMaxEnv)); ok {
			res.memoryMax = v
			res.overridden = true
		}
		if v, ok := normalizeMemoryOverride(LookupEnvPrefixed(getenv, AgentMemoryHighEnv)); ok {
			res.memoryHigh = v
			res.overridden = true
		}
	}
	return res
}

// normalizeMemoryOverride validates and normalizes a user-provided memory limit override.
func normalizeMemoryOverride(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", false
	}
	switch strings.ToLower(v) {
	case "off", "none", "unlimited", "infinity":
		return "infinity", true
	}
	// Accept systemd memory literals like "12G", "8192M", "512K", "75%", or plain bytes.
	for i := 0; i < len(v); i++ {
		c := v[i]
		ok := (c >= '0' && c <= '9') || c == '.' || c == '%' ||
			c == 'K' || c == 'M' || c == 'G' || c == 'T' || c == 'B' ||
			c == 'k' || c == 'm' || c == 'g' || c == 't' || c == 'b'
		if !ok {
			return "", false
		}
	}
	if v[0] < '0' || v[0] > '9' {
		return "", false
	}
	return v, true
}

// FormatSystemdBytes formats a byte count for systemd MemoryHigh/MemoryMax (in MiB, rounded down to whole MiB,
// minimum 64M when positive).
func FormatSystemdBytes(b int64) string {
	if b <= 0 {
		return "infinity"
	}
	mi := b / mib
	if mi < 64 {
		mi = 64
	}
	if mi%1024 == 0 {
		return strconv.FormatInt(mi/1024, 10) + "G"
	}
	return strconv.FormatInt(mi, 10) + "M"
}

// AgentOOMScoreAdj returns the unprivileged Linux oom_score_adj value (0..1000) to raise for Agent shells.
// Default is DefaultAgentOOMScoreAdj (500); setting PERSONA_AGENT_OOM_SCORE_ADJ=0 or "off" disables it.
func AgentOOMScoreAdj(getenv func(string) string) int {
	if getenv == nil {
		return DefaultAgentOOMScoreAdj
	}
	raw := LookupEnvPrefixed(getenv, AgentOOMScoreAdjEnv)
	if raw == "" {
		return DefaultAgentOOMScoreAdj
	}
	switch strings.ToLower(raw) {
	case "off", "false", "no", "disabled":
		return 0
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return DefaultAgentOOMScoreAdj
	}
	if v <= 0 {
		return 0
	}
	if v > MaxAgentOOMScoreAdj {
		return MaxAgentOOMScoreAdj
	}
	return v
}

// DetectCgroupMode classifies the Linux cgroup hierarchy from the root directory and /proc/self/cgroup.
//
//   - CgroupModeV2: root/cgroup.controllers exists (unified cgroup v2 hierarchy).
//   - CgroupModeV1: root/memory exists or /proc/self/cgroup lists a legacy "memory" controller without unified root.
//   - CgroupModeUnavailable: neither unified cgroup v2 nor a memory controller is present.
func DetectCgroupMode(cgroupRoot string, procSelfCgroup []byte, stat func(string) (os.FileInfo, error)) string {
	if stat == nil {
		stat = os.Stat
	}
	if _, err := stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err == nil {
		return CgroupModeV2
	}
	if _, err := stat(filepath.Join(cgroupRoot, "memory")); err == nil {
		return CgroupModeV1
	}
	for _, line := range strings.Split(string(procSelfCgroup), "\n") {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 {
			continue
		}
		if f[0] == "0" && f[1] == "" {
			return CgroupModeV2
		}
		for _, c := range strings.Split(f[1], ",") {
			if c == "memory" {
				return CgroupModeV1
			}
		}
	}
	return CgroupModeUnavailable
}

// UserCgroupV2MemoryDelegated reports whether the current user's cgroup v2 subtree has the memory controller delegated.
func UserCgroupV2MemoryDelegated(cgroupRoot string, uid int, readFile func(string) ([]byte, error)) bool {
	if readFile == nil {
		readFile = os.ReadFile
	}
	p := filepath.Join(cgroupRoot, "user.slice", fmt.Sprintf("user-%d.slice", uid), fmt.Sprintf("user@%d.service", uid), "cgroup.controllers")
	b, err := readFile(p)
	if err != nil {
		return false
	}
	return slices.Contains(strings.Fields(string(b)), "memory")
}

// ParseSystemdShowBytes parses a numeric byte property from `systemctl show -p MemoryLow --value`
// (returning 0, false for "0", "", "infinity", or unparseable text).
func ParseSystemdShowBytes(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" || s == "infinity" || s == "[not set]" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n >= unlimitedV1 {
		return 0, false
	}
	return n, true
}

// ParseSystemdShowInt parses an integer property from `systemctl show --value` (e.g. OOMScoreAdjust).
func ParseSystemdShowInt(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "[not set]" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// hostEnv abstracts OS / systemd operations so probing, runtime slice setup, and protect/undo stay deterministic in tests.
type hostEnv struct {
	goos         string
	uid          int
	home         string
	xdgConf      string
	xdgRt        string
	cgRoot       string
	getenv       func(string) string
	readFile     func(string) ([]byte, error)
	removeFile   func(string) error
	stat         func(string) (os.FileInfo, error)
	evalSymlinks func(string) (string, error)
	lookPath     func(string) (string, error)
	run          func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func defaultHostEnv() hostEnv {
	home, _ := os.UserHomeDir()
	return hostEnv{
		goos:         runtime.GOOS,
		uid:          os.Getuid(),
		home:         home,
		xdgConf:      os.Getenv("XDG_CONFIG_HOME"),
		xdgRt:        os.Getenv("XDG_RUNTIME_DIR"),
		cgRoot:       cgroupRoot,
		getenv:       os.Getenv,
		readFile:     os.ReadFile,
		removeFile:   os.Remove,
		stat:         os.Stat,
		evalSymlinks: filepath.EvalSymlinks,
		lookPath:     exec.LookPath,
		run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = append(os.Environ(), "LC_ALL=C")
			return cmd.CombinedOutput()
		},
	}
}

func (e hostEnv) configDir() string {
	if e.xdgConf != "" {
		return e.xdgConf
	}
	return filepath.Join(e.home, ".config")
}

func (e hostEnv) userSystemdDir() string {
	return filepath.Join(e.configDir(), "systemd", "user")
}

func (e hostEnv) userConfDropinDir() string {
	return filepath.Join(e.configDir(), "systemd", "user.conf.d")
}

func (e hostEnv) userManagerAvailable() bool {
	if e.goos != "linux" {
		return false
	}
	if e.xdgRt != "" {
		if _, err := e.stat(filepath.Join(e.xdgRt, "systemd", "private")); err == nil {
			return true
		}
	}
	return false
}

// runtimeDir returns the per-user systemd runtime directory, falling back to /run/user/<uid> when
// XDG_RUNTIME_DIR is empty (the directory a user manager normally sets, but a node started without it may lack).
func (e hostEnv) runtimeDir() string {
	if e.xdgRt != "" {
		return e.xdgRt
	}
	return filepath.Join("/run/user", strconv.Itoa(e.uid))
}

// AgentSliceTasksMaxValue computes the absolute task/thread ceiling for AgentSlice from the smaller of the kernel
// pid_max and threads-max, scaled by AgentSliceTasksMaxPercent. It returns "" when either sysctl is missing or
// unparseable so callers omit TasksMax from set-property while applying the remaining properties.
func AgentSliceTasksMaxValue(readFile func(string) ([]byte, error)) string {
	if readFile == nil {
		readFile = os.ReadFile
	}
	ceiling := int64(0)
	for _, path := range []string{"/proc/sys/kernel/pid_max", "/proc/sys/kernel/threads-max"} {
		raw, err := readFile(path)
		if err != nil {
			return ""
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || n <= 0 {
			return ""
		}
		if ceiling == 0 || n < ceiling {
			ceiling = n
		}
	}
	value := ceiling * int64(agentSliceTasksMaxPercent) / 100
	if value <= 0 {
		return ""
	}
	return strconv.FormatInt(value, 10)
}

// removeLegacyTasksMaxScaleDropin deletes the stale runtime 50-TasksMaxScale.conf left by older Persona versions
// (and written by systemd 255 for percentage TasksMax). Only that single file is removed; a missing file is fine.
// It must run after a successful integer set-property, because the stale file otherwise keeps overriding it on
// daemon-reload thanks to its later filename sort order.
func (e hostEnv) removeLegacyTasksMaxScaleDropin() {
	remove := e.removeFile
	if remove == nil {
		remove = os.Remove
	}
	path := filepath.Join(e.runtimeDir(), "systemd", "user.control", AgentSlice+".slice.d", agentSliceTasksMaxScaleDropin)
	// Best effort: a missing file is the normal case, and any removal failure must not block startup;
	// the next successful configure retries the cleanup. Only this one legacy file is ever touched.
	_ = remove(path)
}

func (e hostEnv) systemdVersion(ctx context.Context) int {
	bin, err := e.lookPath("systemctl")
	if err != nil {
		return 0
	}
	out, err := e.run(ctx, bin, "--version")
	if err != nil {
		return 0
	}
	return ParseSystemdVersion(string(out))
}

func (e hostEnv) showProperty(ctx context.Context, user bool, unit, prop string) (string, bool) {
	bin, err := e.lookPath("systemctl")
	if err != nil {
		return "", false
	}
	args := []string{}
	if user {
		args = append(args, "--user")
	}
	args = append(args, "show", "-p", prop, "--value", "--", unit)
	out, err := e.run(ctx, bin, args...)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// protectionStatus is a read-only snapshot of Linux systemd memory protection on this machine.
type protectionStatus struct {
	state            string
	cgroupMode       string
	systemdVersion   int
	userManager      bool
	memoryDelegated  bool
	agentSlice       string
	limits           sliceLimits
	oomPolicy        string
	missingAncestors []string
	ancestorLowOK    bool
	controlOOMOK     bool
	agentOOMScoreAdj int
	controlUnits     []string
}

// ProtectionStatus is an alias for read-only inspection by doctor and startup logging.
type ProtectionStatus = protectionStatus

func (s protectionStatus) State() string              { return s.state }
func (s protectionStatus) CgroupMode() string         { return s.cgroupMode }
func (s protectionStatus) SystemdVersion() int        { return s.systemdVersion }
func (s protectionStatus) UserManager() bool          { return s.userManager }
func (s protectionStatus) MemoryDelegated() bool      { return s.memoryDelegated }
func (s protectionStatus) AgentSlice() string         { return s.agentSlice }
func (s protectionStatus) Limits() SliceLimits        { return s.limits }
func (s protectionStatus) OOMPolicy() string          { return s.oomPolicy }
func (s protectionStatus) MissingAncestors() []string { return slices.Clone(s.missingAncestors) }
func (s protectionStatus) AncestorMemoryLowOK() bool  { return s.ancestorLowOK }
func (s protectionStatus) ControlOOMScoreOK() bool    { return s.controlOOMOK }
func (s protectionStatus) AgentOOMScoreAdj() int      { return s.agentOOMScoreAdj }
func (s protectionStatus) ControlUnits() []string     { return slices.Clone(s.controlUnits) }

// InspectProtection performs a read-only probe of Linux systemd memory protection on the current machine.
func InspectProtection(ctx context.Context) ProtectionStatus {
	return inspectProtectionWith(ctx, defaultHostEnv())
}

func inspectProtectionWith(ctx context.Context, e hostEnv) protectionStatus {
	st := protectionStatus{
		agentSlice:       AgentSlice,
		agentOOMScoreAdj: AgentOOMScoreAdj(e.getenv),
	}
	if e.goos != "linux" {
		st.state = ProtectStateNotLinux
		st.cgroupMode = CgroupModeUnavailable
		return st
	}
	selfCG, _ := e.readFile(cgroupFile)
	st.cgroupMode = DetectCgroupMode(e.cgRoot, selfCG, e.stat)
	if memRaw, err := e.readFile("/proc/meminfo"); err == nil {
		if total, swap, ok := ParseMeminfo(memRaw); ok {
			st.limits = ComputeAgentSliceLimits(total, swap, e.getenv)
		}
	}
	st.userManager = e.userManagerAvailable()
	if !st.userManager {
		if st.cgroupMode == CgroupModeUnavailable {
			st.state = ProtectStateUnavailable
		} else {
			st.state = ProtectStateNoUserSystem
		}
		return st
	}
	st.systemdVersion = e.systemdVersion(ctx)
	if st.systemdVersion >= ScopeOOMPolicyVersion {
		st.oomPolicy = "continue"
	} else if st.systemdVersion >= ServiceOOMPolicyVersion {
		st.oomPolicy = "continue (services)"
	} else {
		st.oomPolicy = "unsupported"
	}
	if st.cgroupMode == CgroupModeUnavailable {
		st.state = ProtectStateUnavailable
		return st
	}

	st.controlUnits = discoverControlUnits(e)

	userSlice := fmt.Sprintf("user-%d.slice", e.uid)
	userService := fmt.Sprintf("user@%d.service", e.uid)

	// Check system-level OOMScoreAdjust on user@<uid>.service and user-level drop-ins.
	userSvcOOM := false
	if raw, ok := e.showProperty(ctx, false, userService, "OOMScoreAdjust"); ok {
		if v, vok := ParseSystemdShowInt(raw); vok && v <= -500 {
			userSvcOOM = true
		}
	}
	userConfProtected := fileHasLine(e.readFile, filepath.Join(e.userConfDropinDir(), ProtectDropinName), "DefaultOOMScoreAdjust=")
	controlUnitOOM := false
	if len(st.controlUnits) > 0 {
		allOK := true
		for _, u := range st.controlUnits {
			if raw, ok := e.showProperty(ctx, true, u, "OOMScoreAdjust"); ok {
				if v, vok := ParseSystemdShowInt(raw); vok && v <= -500 {
					continue
				}
			}
			// Fallback: inspect drop-in file on disk if unit is not currently loaded.
			if fileHasLine(e.readFile, filepath.Join(e.userSystemdDir(), u+".d", ProtectDropinName), "OOMScoreAdjust=-900") {
				continue
			}
			allOK = false
			break
		}
		controlUnitOOM = allOK
	} else {
		controlUnitOOM = userConfProtected
	}
	st.controlOOMOK = userSvcOOM && controlUnitOOM

	if st.cgroupMode == CgroupModeV2 {
		st.memoryDelegated = UserCgroupV2MemoryDelegated(e.cgRoot, e.uid, e.readFile)
		if !st.memoryDelegated {
			st.missingAncestors = append(st.missingAncestors, userService+" (memory delegation)")
		}
		// Verify MemoryLow ancestor chain: user.slice -> user-<uid>.slice -> user@<uid>.service -> app.slice.
		ancestors := []struct {
			user bool
			unit string
		}{
			{false, "user.slice"},
			{false, userSlice},
			{false, userService},
			{true, "app.slice"},
		}
		for _, a := range ancestors {
			raw, ok := e.showProperty(ctx, a.user, a.unit, "MemoryLow")
			if !ok {
				st.missingAncestors = append(st.missingAncestors, a.unit)
				continue
			}
			if _, hasLow := ParseSystemdShowBytes(raw); !hasLow {
				st.missingAncestors = append(st.missingAncestors, a.unit)
			}
		}
		st.ancestorLowOK = st.memoryDelegated && len(st.missingAncestors) == 0
		if st.ancestorLowOK && st.controlOOMOK {
			st.state = ProtectStateProtectedV2
		} else {
			if !userSvcOOM && !slices.Contains(st.missingAncestors, userService) {
				st.missingAncestors = append(st.missingAncestors, userService+" (OOMScoreAdjust)")
			}
			st.state = ProtectStateUnprotected
		}
		return st
	}

	// cgroup v1: user-space MemoryLow/MemoryMax cannot be enforced, so protection relies on OOMScoreAdjust + DefaultOOMScoreAdjust.
	if !userSvcOOM {
		st.missingAncestors = append(st.missingAncestors, userService)
	}
	if !userConfProtected {
		st.missingAncestors = append(st.missingAncestors, "user.conf.d/"+ProtectDropinName)
	}
	if st.controlOOMOK && userConfProtected {
		st.state = ProtectStateProtectedV1
	} else {
		st.state = ProtectStateUnprotected
	}
	return st
}

func fileHasLine(readFile func(string) ([]byte, error), path, prefix string) bool {
	b, err := readFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return true
		}
	}
	return false
}

// discoverControlUnits returns the Persona control-plane systemd user units installed on this machine,
// including legacy unit names for rolling-upgrade compatibility.
func discoverControlUnits(e hostEnv) []string {
	candidates := []string{
		"personad.service",
		compat.HubService + ".service",
		"personad-node.service",
		compat.HubService + "-node.service",
		managerconf.BuiltinService + ".service",
		compat.LegacyManagerUnit("assistant"),
	}
	dir := e.userSystemdDir()
	var found []string
	seen := map[string]bool{}
	for _, u := range candidates {
		if seen[u] {
			continue
		}
		if _, err := e.stat(filepath.Join(dir, u)); err == nil {
			seen[u] = true
			found = append(found, u)
		}
	}
	return found
}

// discoverOptionalSystemUnits checks which optional remote-access system services exist on this host.
// Alias symlinks (e.g. /etc/systemd/system/sshd.service -> /lib/systemd/system/ssh.service on Debian/Ubuntu)
// are resolved via evalSymlinks so only the canonical unit basename is emitted once.
func discoverOptionalSystemUnits(e hostEnv) []string {
	candidates := []string{"sshd.service", "ssh.service", "tailscaled.service"}
	searchDirs := []string{"/etc/systemd/system", "/lib/systemd/system", "/usr/lib/systemd/system"}
	var found []string
	seen := map[string]bool{}
	for _, u := range candidates {
		for _, d := range searchDirs {
			p := filepath.Join(d, u)
			if _, err := e.stat(p); err != nil {
				continue
			}
			canonical := u
			if e.evalSymlinks != nil {
				if resolved, err := e.evalSymlinks(p); err == nil {
					if base := filepath.Base(resolved); strings.HasSuffix(base, ".service") {
						canonical = base
					}
				}
			}
			if !seen[canonical] {
				seen[canonical] = true
				found = append(found, canonical)
			}
			break
		}
	}
	return found
}

// ConfigureAgentSlice ensures app-persona.slice, app-persona-agents.slice, and app-persona-assistant.slice
// have their runtime systemd properties applied when running on Linux with a reachable user systemd manager.
//
// On cgroup v2 with delegated memory, it applies CPUWeight, IOWeight, an absolute-integer TasksMax, MemoryHigh, and
// MemoryMax via `systemctl --user set-property --runtime`, then removes the stale runtime 50-TasksMaxScale.conf.
// On cgroup v1 (where user-space memory limits are unavailable), it degrades gracefully without returning
// a fatal error and relies on Agent shell oom_score_adj fallback.
func ConfigureAgentSlice(ctx context.Context) (ProtectionStatus, error) {
	return configureAgentSliceWith(ctx, defaultHostEnv())
}

func configureAgentSliceWith(ctx context.Context, e hostEnv) (ProtectionStatus, error) {
	st := inspectProtectionWith(ctx, e)
	if !st.userManager || st.cgroupMode == CgroupModeUnavailable {
		return st, nil
	}
	bin, err := e.lookPath("systemctl")
	if err != nil {
		return st, nil
	}

	// Always apply low-weight CPU/IO properties to app-persona-agents.slice when possible;
	// on cgroup v1 ignore unsupported property errors so startup is never blocked.
	// TasksMax is an absolute integer: systemd 255 persists a percentage runtime value as a
	// scaled 50-TasksMaxScale.conf that daemon-reload later reapplies with the wrong ceiling.
	props := []string{
		"CPUWeight=" + AgentSliceCPU,
		"IOWeight=" + AgentSliceIO,
	}
	if tasksMax := AgentSliceTasksMaxValue(e.readFile); tasksMax != "" {
		props = append(props, "TasksMax="+tasksMax)
	}
	if st.cgroupMode == CgroupModeV2 && st.memoryDelegated {
		if st.limits.memoryHigh != "" {
			props = append(props, "MemoryHigh="+st.limits.memoryHigh)
		}
		if st.limits.memoryMax != "" {
			props = append(props, "MemoryMax="+st.limits.memoryMax)
		}
	}
	args := append([]string{"--user", "set-property", "--runtime", AgentSlice}, props...)
	out, runErr := e.run(ctx, bin, args...)
	if runErr != nil && st.cgroupMode == CgroupModeV2 && st.memoryDelegated {
		return st, fmt.Errorf("systemctl --user set-property %s: %w (%s)", AgentSlice, runErr, strings.TrimSpace(string(out)))
	}
	// Only after a successful apply remove the stale scaled drop-in; its later filename order would
	// otherwise override the integer TasksMax on the next daemon-reload.
	if runErr == nil {
		e.removeLegacyTasksMaxScaleDropin()
	}
	// Protect the assistant runner slice so it stays separated from AgentSlice.
	if st.cgroupMode == CgroupModeV2 && st.memoryDelegated {
		_, _ = e.run(ctx, bin, "--user", "set-property", "--runtime", AssistantSlice,
			"CPUWeight="+ControlCPUWeight, "IOWeight="+ControlIOWeight)
	}
	return st, nil
}

// LookupEnvPrefixed reads canonical envName first and falls back to its legacy alias.
func LookupEnvPrefixed(getenv func(string) string, envName string) string {
	if getenv == nil {
		return ""
	}
	cur, old := compat.EnvNames(envName)
	if v := strings.TrimSpace(getenv(cur)); v != "" {
		return v
	}
	if old != cur {
		return strings.TrimSpace(getenv(old))
	}
	return ""
}

// StartupLogLine formats a concise single-line startup summary of Linux systemd memory protection
// suitable for node and hub startup logs. Returns "" on non-Linux hosts.
func StartupLogLine(role string, st ProtectionStatus, protectCmd string) string {
	if st.state == ProtectStateNotLinux {
		return ""
	}
	if protectCmd == "" {
		protectCmd = "personad node protect"
	}
	switch st.state {
	case ProtectStateUnavailable:
		return fmt.Sprintf("memory protection (%s): cgroup memory controller unavailable; running without cgroup limits", role)
	case ProtectStateNoUserSystem:
		return fmt.Sprintf("memory protection (%s): cgroup=%s, no reachable systemd --user manager (oom_score_adj fallback=%d)",
			role, st.cgroupMode, st.agentOOMScoreAdj)
	case ProtectStateProtectedV2:
		return fmt.Sprintf("memory protection (%s): active (cgroup=v2, slice=%s, MemoryHigh=%s, MemoryMax=%s, OOMPolicy=%s, ancestor MemoryLow=ok, OOMScoreAdjust=ok)",
			role, st.agentSlice, orNone(st.limits.memoryHigh), orNone(st.limits.memoryMax), orNone(st.oomPolicy))
	case ProtectStateProtectedV1:
		return fmt.Sprintf("memory protection (%s): active (cgroup=v1 degraded, slice=%s, OOMScoreAdjust=ok, agent oom_score_adj=%d; user-space MemoryLow/MemoryMax unavailable on v1)",
			role, st.agentSlice, st.agentOOMScoreAdj)
	default:
		missing := strings.Join(st.missingAncestors, ", ")
		if st.cgroupMode == CgroupModeV1 {
			return fmt.Sprintf("memory protection (%s): unprotected (cgroup=v1 degraded, slice=%s, agent oom_score_adj=%d, missing=%s; run `%s` to protect control-plane OOMScoreAdjust)",
				role, st.agentSlice, st.agentOOMScoreAdj, orNone(missing), protectCmd)
		}
		return fmt.Sprintf("memory protection (%s): unprotected (cgroup=v2, slice=%s, MemoryHigh=%s, MemoryMax=%s, OOMPolicy=%s, missing=%s; run `%s` to enable full protection)",
			role, st.agentSlice, orNone(st.limits.memoryHigh), orNone(st.limits.memoryMax), orNone(st.oomPolicy), orNone(missing), protectCmd)
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// --- One-click protect / --undo plan & execution ---------------------------------------------------------------

type dropinFile struct {
	path    string
	content string
	system  bool // true: requires sudo (/etc/systemd/system/...), false: user-owned (~/.config/systemd/...)
	shared  bool // true: shared across UIDs (e.g. user.slice, system.slice, ssh.service); only removed on --undo when no other user@*.service drop-in remains
}

// DropinFile is an alias for inspecting a planned systemd drop-in file.
type DropinFile = dropinFile

func (f dropinFile) Path() string    { return f.path }
func (f dropinFile) Content() string { return f.content }
func (f dropinFile) System() bool    { return f.system }
func (f dropinFile) Shared() bool    { return f.shared }

type protectPlan struct {
	undo           bool
	cgroupMode     string
	systemdVersion int
	uid            int
	userFiles      []dropinFile
	systemFiles    []dropinFile
	controlUnits   []string
	optionalUnits  []string
	notes          []string
}

// ProtectPlan describes the exact drop-in files and shell commands for `protect` or `protect --undo`.
type ProtectPlan = protectPlan

func (p protectPlan) Undo() bool                { return p.undo }
func (p protectPlan) CgroupMode() string        { return p.cgroupMode }
func (p protectPlan) SystemdVersion() int       { return p.systemdVersion }
func (p protectPlan) UID() int                  { return p.uid }
func (p protectPlan) UserFiles() []DropinFile   { return slices.Clone(p.userFiles) }
func (p protectPlan) SystemFiles() []DropinFile { return slices.Clone(p.systemFiles) }
func (p protectPlan) ControlUnits() []string    { return slices.Clone(p.controlUnits) }
func (p protectPlan) OptionalUnits() []string   { return slices.Clone(p.optionalUnits) }
func (p protectPlan) Notes() []string           { return slices.Clone(p.notes) }

// BuildProtectPlan builds the drop-in plan for installing (undo=false) or removing (undo=true)
// Linux systemd memory protection on the current machine. Read-only: writes nothing.
func BuildProtectPlan(ctx context.Context, undo bool) (ProtectPlan, error) {
	return buildProtectPlanWith(ctx, defaultHostEnv(), undo)
}

func buildProtectPlanWith(ctx context.Context, e hostEnv, undo bool) (protectPlan, error) {
	if e.goos != "linux" {
		return protectPlan{}, fmt.Errorf("systemd memory protection is only supported on Linux (current OS: %s)", e.goos)
	}
	selfCG, _ := e.readFile(cgroupFile)
	mode := DetectCgroupMode(e.cgRoot, selfCG, e.stat)
	ver := e.systemdVersion(ctx)

	plan := protectPlan{
		undo:           undo,
		cgroupMode:     mode,
		systemdVersion: ver,
		uid:            e.uid,
		controlUnits:   discoverControlUnits(e),
		optionalUnits:  discoverOptionalSystemUnits(e),
	}

	// If no installed Persona units were detected yet, still target the canonical control-plane unit names
	// so drop-ins take effect as soon as services are installed or started.
	targetUnits := plan.controlUnits
	if len(targetUnits) == 0 {
		targetUnits = []string{"personad.service", "personad-node.service", managerconf.BuiltinService + ".service"}
	}

	userSlice := fmt.Sprintf("user-%d.slice", e.uid)
	userService := fmt.Sprintf("user@%d.service", e.uid)

	// --- System-level drop-ins (require sudo) ---
	sysDir := "/etc/systemd/system"
	plan.systemFiles = append(plan.systemFiles,
		dropinFile{
			path:    filepath.Join(sysDir, "user.slice.d", ProtectDropinName),
			content: renderSliceDropin(AncestorMemoryLow, false),
			system:  true,
			shared:  true,
		},
		dropinFile{
			path:    filepath.Join(sysDir, userSlice+".d", ProtectDropinName),
			content: renderSliceDropin(AncestorMemoryLow, false),
			system:  true,
		},
		dropinFile{
			path:    filepath.Join(sysDir, userService+".d", ProtectDropinName),
			content: renderUserServiceDropin(AncestorMemoryLow, mode == CgroupModeV2),
			system:  true,
		},
	)
	if len(plan.optionalUnits) > 0 {
		// On cgroup v2, MemoryLow on system services (e.g. ssh.service / tailscaled.service)
		// requires ancestor MemoryLow on system.slice.
		plan.systemFiles = append(plan.systemFiles, dropinFile{
			path:    filepath.Join(sysDir, "system.slice.d", ProtectDropinName),
			content: renderSliceDropin(SystemSliceMemoryLow, false),
			system:  true,
			shared:  true,
		})
	}
	for _, svc := range plan.optionalUnits {
		plan.systemFiles = append(plan.systemFiles, dropinFile{
			path:    filepath.Join(sysDir, svc+".d", ProtectDropinName),
			content: renderOptionalSystemServiceDropin(OptionalSvcMemLow),
			system:  true,
			shared:  true,
		})
	}

	// --- User-level drop-ins (~/.config/systemd/...) ---
	plan.userFiles = append(plan.userFiles,
		dropinFile{
			path:    filepath.Join(e.userConfDropinDir(), ProtectDropinName),
			content: renderUserManagerConfDropin(),
			system:  false,
		},
		dropinFile{
			path:    filepath.Join(e.userSystemdDir(), "app.slice.d", ProtectDropinName),
			content: renderSliceDropin(AncestorMemoryLow, false),
			system:  false,
		},
		dropinFile{
			path:    filepath.Join(e.userSystemdDir(), "init.scope.d", ProtectDropinName),
			content: renderInitScopeDropin(ver),
			system:  false,
		},
	)

	// Agent and Assistant user slices (persist baseline weights; dynamic MemoryHigh/MemoryMax are applied at node start).
	plan.userFiles = append(plan.userFiles,
		dropinFile{
			path:    filepath.Join(e.userSystemdDir(), AgentSlice+".d", ProtectDropinName),
			content: renderAgentSliceDropin(),
			system:  false,
		},
		dropinFile{
			path:    filepath.Join(e.userSystemdDir(), AssistantSlice+".d", ProtectDropinName),
			content: renderAssistantSliceDropin(),
			system:  false,
		},
	)

	for _, unit := range targetUnits {
		plan.userFiles = append(plan.userFiles, dropinFile{
			path:    filepath.Join(e.userSystemdDir(), unit+".d", ProtectDropinName),
			content: renderControlUnitDropin(unitMemoryLow(unit), ver),
			system:  false,
		})
	}

	switch mode {
	case CgroupModeV2:
		plan.notes = append(plan.notes,
			"Detected cgroup v2 (unified hierarchy): ancestor MemoryLow delegation, Agent slice MemoryHigh/MemoryMax, and OOMScoreAdjust protection will all take effect.")
	case CgroupModeV1:
		plan.notes = append(plan.notes,
			"Detected cgroup v1 (legacy hierarchy): user-space MemoryLow and MemoryMax do not take effect on cgroup v1, but OOMScoreAdjust=-900 on Persona control-plane units, user@"+strconv.Itoa(e.uid)+".service, and optional sshd/tailscaled + DefaultOOMScoreAdjust="+DefaultUserOOMAdj+" + Agent oom_score_adj="+strconv.Itoa(AgentOOMScoreAdj(e.getenv))+" take effect immediately and strongly shield the control plane from OOM kills.")
	default:
		plan.notes = append(plan.notes,
			"Kernel memory cgroup controller was not detected: OOMScoreAdjust drop-ins can still be installed, while cgroup memory limits will remain inactive.")
	}
	return plan, nil
}

func unitMemoryLow(unit string) string {
	if strings.Contains(unit, "-node.service") {
		return NodeMemoryLow
	}
	return HubMemoryLow
}

func renderSliceDropin(memoryLow string, _ bool) string {
	return "# Managed by Persona (`personad node protect` / `--undo`).\n[Slice]\nMemoryLow=" + memoryLow + "\n"
}

func renderUserServiceDropin(memoryLow string, delegateMemory bool) string {
	lines := []string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Service]",
		"MemoryLow=" + memoryLow,
		"OOMScoreAdjust=" + ProtectedOOMScore,
	}
	if delegateMemory {
		lines = append(lines, "Delegate=cpu cpuset io memory pids")
	}
	return strings.Join(lines, "\n") + "\n"
}

func renderOptionalSystemServiceDropin(memoryLow string) string {
	return strings.Join([]string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Service]",
		"MemoryLow=" + memoryLow,
		"OOMScoreAdjust=" + ProtectedOOMScore,
	}, "\n") + "\n"
}

func renderUserManagerConfDropin() string {
	return strings.Join([]string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Manager]",
		"DefaultOOMScoreAdjust=" + DefaultUserOOMAdj,
	}, "\n") + "\n"
}

func renderInitScopeDropin(systemdVersion int) string {
	// systemd [Scope] units do not support exec-time OOMScoreAdjust=; protect the user manager's
	// init.scope with MemoryLow= (and OOMPolicy=continue on systemd >= 253).
	lines := []string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Scope]",
		"MemoryLow=" + InitScopeMemoryLow,
	}
	if systemdVersion == 0 || systemdVersion >= ScopeOOMPolicyVersion {
		lines = append(lines, "OOMPolicy=continue")
	}
	return strings.Join(lines, "\n") + "\n"
}

func renderAgentSliceDropin() string {
	return strings.Join([]string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Slice]",
		"CPUWeight=" + AgentSliceCPU,
		"IOWeight=" + AgentSliceIO,
		"TasksMax=" + AgentSliceTasksMax,
	}, "\n") + "\n"
}

func renderAssistantSliceDropin() string {
	return strings.Join([]string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Slice]",
		"CPUWeight=" + ControlCPUWeight,
		"IOWeight=" + ControlIOWeight,
	}, "\n") + "\n"
}

func renderControlUnitDropin(memoryLow string, systemdVersion int) string {
	lines := []string{
		"# Managed by Persona (`personad node protect` / `--undo`).",
		"[Service]",
	}
	if systemdVersion == 0 || systemdVersion >= ServiceOOMPolicyVersion {
		lines = append(lines, "OOMPolicy=continue")
	}
	lines = append(lines,
		"MemoryLow="+memoryLow,
		"CPUWeight="+ControlCPUWeight,
		"IOWeight="+ControlIOWeight,
		"OOMScoreAdjust="+ProtectedOOMScore,
	)
	return strings.Join(lines, "\n") + "\n"
}

// RenderSudoScript renders the privileged shell script executed via `sudo sh` for the system-level drop-ins.
// Besides writing/removing drop-ins and running `systemctl daemon-reload`, it synchronizes
// `/proc/<MainPID>/oom_score_adj` for running system services (`user@<uid>.service` and optional
// remote-access services) so protection and rollback take effect immediately without restarting them.
func (p protectPlan) RenderSudoScript() string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -eu\n")
	userService := fmt.Sprintf("user@%d.service", p.uid)
	syncOOM := func(unit, scoreExpr string) {
		qUnit := shSingleQuote(unit)
		fmt.Fprintf(&b, "_pid=$(systemctl show -p MainPID --value -- %s 2>/dev/null || true)\n", qUnit)
		fmt.Fprintf(&b, "if [ -n \"$_pid\" ] && [ \"$_pid\" -gt 1 ] 2>/dev/null && [ -w \"/proc/$_pid/oom_score_adj\" ]; then\n")
		fmt.Fprintf(&b, "  _score=%s\n", scoreExpr)
		fmt.Fprintf(&b, "  case \"$_score\" in ''|'[not set]') _score=0 ;; esac\n")
		fmt.Fprintf(&b, "  printf '%%s\\n' \"$_score\" >\"/proc/$_pid/oom_score_adj\" 2>/dev/null || true\n")
		fmt.Fprintf(&b, "fi\n")
	}
	if p.undo {
		var shared []dropinFile
		for _, f := range p.systemFiles {
			if f.shared {
				shared = append(shared, f)
				continue
			}
			q := shSingleQuote(f.path)
			dir := shSingleQuote(filepath.Dir(f.path))
			b.WriteString("rm -f " + q + "\n")
			b.WriteString("rmdir " + dir + " 2>/dev/null || true\n")
		}
		if len(shared) > 0 {
			// Only remove shared host-level drop-ins (user.slice, system.slice, ssh/tailscaled) when no
			// other user's `user@*.service.d/90-persona-protect.conf` remains on this machine.
			b.WriteString("_other_users=0\n")
			fmt.Fprintf(&b, "for _f in /etc/systemd/system/user@*.service.d/%s; do\n", ProtectDropinName)
			b.WriteString("  [ -e \"$_f\" ] && _other_users=1 && break\n")
			b.WriteString("done\n")
			b.WriteString("if [ \"$_other_users\" -eq 0 ]; then\n")
			for _, f := range shared {
				q := shSingleQuote(f.path)
				dir := shSingleQuote(filepath.Dir(f.path))
				b.WriteString("  rm -f " + q + "\n")
				b.WriteString("  rmdir " + dir + " 2>/dev/null || true\n")
			}
			b.WriteString("fi\n")
		}
		b.WriteString("systemctl daemon-reload\n")
		// Restore live /proc/<MainPID>/oom_score_adj to the reloaded unit's configured value (default 0).
		syncOOM(userService, fmt.Sprintf("$(systemctl show -p OOMScoreAdjust --value -- %s 2>/dev/null || true)", shSingleQuote(userService)))
		if len(p.optionalUnits) > 0 {
			b.WriteString("if [ \"${_other_users:-0}\" -eq 0 ]; then\n")
			for _, svc := range p.optionalUnits {
				qSvc := shSingleQuote(svc)
				fmt.Fprintf(&b, "  _pid=$(systemctl show -p MainPID --value -- %s 2>/dev/null || true)\n", qSvc)
				fmt.Fprintf(&b, "  if [ -n \"$_pid\" ] && [ \"$_pid\" -gt 1 ] 2>/dev/null && [ -w \"/proc/$_pid/oom_score_adj\" ]; then\n")
				fmt.Fprintf(&b, "    _score=$(systemctl show -p OOMScoreAdjust --value -- %s 2>/dev/null || true)\n", qSvc)
				fmt.Fprintf(&b, "    case \"$_score\" in ''|'[not set]') _score=0 ;; esac\n")
				fmt.Fprintf(&b, "    printf '%%s\\n' \"$_score\" >\"/proc/$_pid/oom_score_adj\" 2>/dev/null || true\n")
				fmt.Fprintf(&b, "  fi\n")
			}
			b.WriteString("fi\n")
		}
		return b.String()
	}
	for _, f := range p.systemFiles {
		dir := shSingleQuote(filepath.Dir(f.path))
		q := shSingleQuote(f.path)
		b.WriteString("mkdir -p " + dir + "\n")
		b.WriteString("cat <<'EOF' > " + q + "\n")
		b.WriteString(f.content)
		if !strings.HasSuffix(f.content, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("EOF\n")
		b.WriteString("chmod 0644 " + q + "\n")
	}
	b.WriteString("systemctl daemon-reload\n")
	// Immediately apply OOMScoreAdjust to already-running user@<uid>.service and optional remote-access services
	// so protection is active right away without restarting SSH or user@.service.
	syncOOM(userService, shSingleQuote(ProtectedOOMScore))
	for _, svc := range p.optionalUnits {
		syncOOM(svc, shSingleQuote(ProtectedOOMScore))
	}
	return b.String()
}

// RenderSummary renders a human-readable preview of the plan (files, contents, sudo script, and notes).
func (p protectPlan) RenderSummary() string {
	var b strings.Builder
	action := "Install"
	if p.undo {
		action = "Remove (--undo)"
	}
	fmt.Fprintf(&b, "Persona Linux systemd memory protection plan: %s\n", action)
	fmt.Fprintf(&b, "  cgroup mode: %s | systemd version: %d | uid: %d\n", p.cgroupMode, p.systemdVersion, p.uid)
	for _, note := range p.notes {
		fmt.Fprintf(&b, "  Note: %s\n", note)
	}
	b.WriteString("\nSystem-level drop-ins (requires sudo):\n")
	for _, f := range p.systemFiles {
		fmt.Fprintf(&b, "  - %s\n", f.path)
	}
	b.WriteString("\nUser-level drop-ins (no sudo required):\n")
	for _, f := range p.userFiles {
		fmt.Fprintf(&b, "  - %s\n", f.path)
	}
	if !p.undo {
		b.WriteString("\nUser-level drop-in contents:\n")
		for _, f := range p.userFiles {
			fmt.Fprintf(&b, "--- %s ---\n%s", f.path, f.content)
		}
	}
	b.WriteString("\nSystem-level sudo script:\n")
	b.WriteString(p.RenderSudoScript())
	return b.String()
}

// ApplyProtectPlan applies (or undoes) the user-level and system-level drop-ins of plan.
// runSudo receives the rendered shell script on stdin; when nil, it invokes `sudo sh`.
func ApplyProtectPlan(ctx context.Context, plan ProtectPlan, runSudo func(ctx context.Context, script string) error) error {
	return applyProtectPlanWith(ctx, defaultHostEnv(), plan, runSudo)
}

func applyProtectPlanWith(ctx context.Context, e hostEnv, plan protectPlan, runSudo func(ctx context.Context, script string) error) error {
	if plan.undo {
		for _, f := range plan.userFiles {
			if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove %s: %w", f.path, err)
			}
			_ = os.Remove(filepath.Dir(f.path)) // only removes when empty
		}
	} else {
		for _, f := range plan.userFiles {
			if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
				return fmt.Errorf("mkdir %s: %w", filepath.Dir(f.path), err)
			}
			if err := os.WriteFile(f.path, []byte(f.content), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", f.path, err)
			}
		}
	}

	script := plan.RenderSudoScript()
	if runSudo == nil {
		runSudo = func(ctx context.Context, s string) error {
			cmd := exec.CommandContext(ctx, "sudo", "sh")
			cmd.Stdin = bytes.NewBufferString(s)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			return cmd.Run()
		}
	}
	if err := runSudo(ctx, script); err != nil {
		return fmt.Errorf("apply system drop-ins via sudo: %w", err)
	}

	if bin, err := e.lookPath("systemctl"); err == nil && e.userManagerAvailable() {
		_, _ = e.run(ctx, bin, "--user", "daemon-reload")
		_, _ = e.run(ctx, bin, "--user", "daemon-reexec")
	}
	return nil
}

// AgentScopeShellPrelude returns the single POSIX shell line that moves the sourcing shell ($$)
// into a transient systemd scope under AgentSlice and raises /proc/$$/oom_score_adj when configured.
// Passing version >= ScopeOOMPolicyVersion adds OOMPolicy=continue on the scope.
func AgentScopeShellPrelude(unit string, systemdVersion int, oomScoreAdj int) string {
	props := []string{
		`PIDs au 1 "$$"`,
		"Slice s " + shSingleQuote(AgentSlice),
		"CollectMode s inactive-or-failed",
		"Description s " + shSingleQuote("Persona Agent session"),
	}
	if systemdVersion >= ScopeOOMPolicyVersion {
		props = append(props, "OOMPolicy s continue")
	}
	call := "command busctl --user call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager " +
		"StartTransientUnit 'ssa(sv)a(sa(sv))' " + shSingleQuote(unit) + " fail " + strconv.Itoa(len(props)) + " " +
		strings.Join(props, " ") + " 0 >/dev/null 2>&1"
	wait := `__persona_scope_try=0; while [ "$__persona_scope_try" -lt 20 ] && ! command grep -q ` + shSingleQuote(unit) +
		` /proc/$$/cgroup 2>/dev/null; do command sleep 0.05 2>/dev/null || break; __persona_scope_try=$((__persona_scope_try+1)); done; unset __persona_scope_try`
	line := call + " && { " + wait + "; }"
	if oomScoreAdj > 0 {
		if oomScoreAdj > MaxAgentOOMScoreAdj {
			oomScoreAdj = MaxAgentOOMScoreAdj
		}
		// Unprivileged raise of /proc/$$/oom_score_adj (inherited by child processes across fork/exec);
		// acts as the primary OOM victim fallback on cgroup v1 and never fails the start.
		line += fmt.Sprintf("; printf '%%d\\n' %d >/proc/$$/oom_score_adj 2>/dev/null || true", oomScoreAdj)
	}
	return line + "\n"
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// TestProtectionStatus constructs a synthetic ProtectionStatus for cross-package unit tests.
func TestProtectionStatus(state, cgMode, memHigh, memMax string, missing []string, agentOOM int) ProtectionStatus {
	return protectionStatus{
		state:            state,
		cgroupMode:       cgMode,
		agentSlice:       AgentSlice,
		limits:           sliceLimits{memoryHigh: memHigh, memoryMax: memMax},
		missingAncestors: slices.Clone(missing),
		agentOOMScoreAdj: agentOOM,
	}
}

// BuildProtectPlanForTest constructs a synthetic ProtectPlan targeting home for cross-package CLI tests.
func BuildProtectPlanForTest(undo bool, cgMode string, sdVer, uid int, home string) (ProtectPlan, error) {
	e := hostEnv{
		goos:    "linux",
		uid:     uid,
		home:    home,
		xdgConf: filepath.Join(home, ".config"),
		xdgRt:   filepath.Join(home, "run"),
		cgRoot:  "/sys/fs/cgroup",
		getenv:  func(string) string { return "" },
		stat: func(p string) (os.FileInfo, error) {
			if cgMode == CgroupModeV2 && p == "/sys/fs/cgroup/cgroup.controllers" {
				return os.Stat(home)
			}
			if cgMode == CgroupModeV1 && p == "/sys/fs/cgroup/memory" {
				return os.Stat(home)
			}
			return os.Stat(p)
		},
		readFile: os.ReadFile,
		lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) == 1 && args[0] == "--version" {
				return []byte(fmt.Sprintf("systemd %d (%d.0)\n", sdVer, sdVer)), nil
			}
			return nil, nil
		},
	}
	return buildProtectPlanWith(context.Background(), e, undo)
}
