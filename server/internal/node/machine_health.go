package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// Machine health (#20496, docs/server/machines.md "Health problems"): what keeps this computer from running Agents, a
// disk nearly full, the user's processes or the node's open files near their limit (sysmon.Health). It is read inside
// the metrics loop at most every healthEvery and goes out with the sample; nothing else polls. An Agent start reads it
// again, with the start's directory, and is refused with the reason when a critical problem would break it.

const (
	healthEvery = 30 * time.Second
	// healthWorkspaces is how many directories of the latest starts the disks are checked for.
	healthWorkspaces = 8
)

type machineHealth struct {
	mu         sync.Mutex
	at         time.Time
	problems   []proto.MachineProblem
	disks      []proto.DiskSpace // the writable disks of the same read, for the hub's free-disk line
	workspaces []string          // the directories of the latest Agent starts, newest first
	// read and readDisk read the system (sysmon.HealthDisks, sysmon.DiskProblem when nil); tests fake them.
	read     func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace)
	readDisk func(dir, holds string) (proto.MachineProblem, bool)
}

func (h *machineHealth) readers() (func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace), func(string, string) (proto.MachineProblem, bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	read, readDisk := h.read, h.readDisk
	if read == nil {
		read = sysmon.HealthDisks
	}
	if readDisk == nil {
		readDisk = sysmon.DiskProblem
	}
	return read, readDisk
}

// healthPaths are the directories whose disks matter, the most important first: Persona's runtime directory, the
// directories of the latest starts, the home directory, the temporary directory and, on Linux, the root filesystem
// (the system's services and containers' data, the database of a hub on this computer among them).
func (n *Node) healthPaths() []sysmon.HealthPath {
	home := n.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	data := n.dir
	if data == "" && home != "" {
		data = filepath.Join(home, ".persona")
	}
	n.health.mu.Lock()
	workspaces := slices.Clone(n.health.workspaces)
	n.health.mu.Unlock()
	return HealthPaths(home, data, workspaces)
}

// HealthPaths are the directories whose disks a node checks (Node.healthPaths), for home, Persona's runtime directory
// data and the directories of the latest starts; personad sysmon shows the same.
func HealthPaths(home, data string, workspaces []string) []sysmon.HealthPath {
	out := []sysmon.HealthPath{sysmon.DirHolding(data, proto.DiskHoldsPersona)}
	for _, w := range workspaces {
		out = append(out, sysmon.DirHolding(w, proto.DiskHoldsWorkspace))
	}
	out = append(out, sysmon.DirHolding(home, proto.DiskHoldsHome),
		sysmon.DirHolding(os.TempDir(), proto.DiskHoldsTemp))
	if runtime.GOOS == "linux" {
		out = append(out, sysmon.DirHolding("/", proto.DiskHoldsSystem))
	}
	return out
}

// machineProblems is the health for the sample taken at now: read again when older than healthEvery.
func (n *Node) machineProblems(now time.Time) []proto.MachineProblem {
	n.health.mu.Lock()
	if !n.health.at.IsZero() && now.Sub(n.health.at) < healthEvery {
		p := n.health.problems
		n.health.mu.Unlock()
		return p
	}
	n.health.mu.Unlock()
	return n.refreshHealth(now)
}

// machineDisks are the writable disks the latest health read saw, with their free space: they go out with the sample
// for the hub's free-disk line, and cost no read of their own.
func (n *Node) machineDisks() []proto.DiskSpace {
	n.health.mu.Lock()
	defer n.health.mu.Unlock()
	return n.health.disks
}

// refreshHealth reads the health now, keeps it for the samples, and logs what appeared, changed or went away.
func (n *Node) refreshHealth(now time.Time) []proto.MachineProblem {
	read, _ := n.health.readers()
	got, disks := read(n.healthPaths())
	n.health.mu.Lock()
	before := n.health.problems
	n.health.problems, n.health.disks, n.health.at = got, disks, now
	n.health.mu.Unlock()
	for _, line := range healthChanges(before, got) {
		n.logf("%s", line)
	}
	return got
}

// noteWorkspace puts dir first among the directories whose disk is checked.
func (n *Node) noteWorkspace(dir string) {
	if dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	n.health.mu.Lock()
	defer n.health.mu.Unlock()
	ws := slices.DeleteFunc(n.health.workspaces, func(d string) bool { return d == dir })
	ws = append([]string{dir}, ws...)
	n.health.workspaces = ws[:min(len(ws), healthWorkspaces)]
}

// startHealthRefusal is the refusal of an Agent start in cwd that a critical problem would break (processes or open
// files at their limit, a full disk holding Persona's data, the home directory or cwd itself); nil when none would.
func (n *Node) startHealthRefusal(ctx context.Context, cwd string) error {
	if cwd != "" && !filepath.IsAbs(cwd) {
		cwd = "" // a launcher's own default directory: the home directory's disk speaks for it
	}
	n.noteWorkspace(cwd)
	problems := n.refreshHealth(time.Now())
	var blocking *proto.MachineProblem
	for i := range problems {
		if problems[i].RefusesStarts() {
			blocking = &problems[i]
			break
		}
	}
	if blocking == nil && cwd != "" {
		_, readDisk := n.health.readers()
		if p, ok := readDisk(cwd, proto.DiskHoldsWorkspace); ok && p.Severity == proto.ProblemCritical {
			blocking = &p
		}
	}
	if blocking == nil {
		return nil
	}
	return refusal(proto.MachineUnhealthy, apierr.MachineProblemText(i18n.From(ctx), *blocking), apierr.MachineProblemData(*blocking))
}

// healthChanges are the log lines for the problems that appeared, changed severity or went away between before and
// after (one per kind and disk), so a node log says when a computer stopped being able to run Agents and why.
func healthChanges(before, after []proto.MachineProblem) []string {
	key := func(p proto.MachineProblem) string { return string(p.Kind) + " " + p.Mount }
	find := func(ps []proto.MachineProblem, k string) (proto.MachineProblem, bool) {
		for _, p := range ps {
			if key(p) == k {
				return p, true
			}
		}
		return proto.MachineProblem{}, false
	}
	var out []string
	for _, p := range after {
		if old, ok := find(before, key(p)); !ok || old.Severity != p.Severity {
			out = append(out, "machine health: "+healthLine(p))
		}
	}
	for _, p := range before {
		if _, ok := find(after, key(p)); !ok {
			out = append(out, "machine health: "+strings.TrimSpace(key(p))+" is fine again")
		}
	}
	return out
}

// healthLine is p for the log, in English (the node's log is not the reader's).
func healthLine(p proto.MachineProblem) string {
	switch p.Kind {
	case proto.ProblemDisk:
		return fmt.Sprintf("disk %s (%s) has %d MiB free of %d MiB, %s", p.Mount, strings.Join(p.Holds, ", "),
			max(p.Limit-p.Used, 0)>>20, p.Limit>>20, p.Severity)
	case proto.ProblemProcesses:
		line := fmt.Sprintf("processes %d of their limit %d, %s", p.Used, p.Limit, p.Severity)
		if p.Culprit != "" {
			line += fmt.Sprintf("; %s holds %d ended processes it never reaped", p.Culprit, p.CulpritCount)
		}
		return line
	default:
		return fmt.Sprintf("%s %d of the limit %d, %s", strings.ReplaceAll(string(p.Kind), "_", " "), p.Used, p.Limit, p.Severity)
	}
}
