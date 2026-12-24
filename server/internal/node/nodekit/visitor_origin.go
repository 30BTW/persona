package nodekit

import (
	"fmt"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// visitorProcess is the process a visitor's session runs in, as the session's record keeps it: the process's id, whether
// the session is alone in it, and its start (procinfo.StartMark). It tells the session's commands while the runtime is not
// connected, as after the node started again; "" none.
func visitorProcess(pid int, alone bool) string {
	if start := procinfo.StartMark(pid); pid > 1 && start != "" {
		return fmt.Sprintf("%d %t %s", pid, alone, start)
	}
	return ""
}

// VisitorProcessRunning is the id of the process kept (visitorProcess) while it runs, 0 once it has ended (another
// process may have its id by then).
func VisitorProcessRunning(kept string) (pid int, alone bool) {
	var start string
	if n, _ := fmt.Sscanf(kept, "%d %t %s", &pid, &alone, &start); n == 3 && procinfo.StartMark(pid) == start {
		return pid, alone
	}
	return 0, false
}

// VisitorProcesses are the visitors' sessions that run now, by the runtime's process they run in.
type VisitorProcesses map[int][]visitorAt

type visitorAt struct {
	session string
	alone   bool
}

// Add notes that session runs in pid, alone there or beside others.
func (v VisitorProcesses) Add(pid int, session string, alone bool) {
	v[pid] = append(v[pid], visitorAt{session, alone})
}

// Keep notes that session still runs where its record says (kept), when the runtime that lists it now, whose process and
// its parents are line, was started from there: a command of the session's does not take it elsewhere.
func (v VisitorProcesses) Keep(kept, session string, line []int) {
	if pid, alone := VisitorProcessRunning(kept); slices.Contains(line[1:], pid) {
		v.Add(pid, session, alone)
	}
}

// Where is the process session runs in, as its record keeps it: where it was (kept) if it still runs there.
func (v VisitorProcesses) Where(session, kept string) string {
	was, _ := VisitorProcessRunning(kept)
	for _, pid := range append([]int{was}, slices.Sorted(maps.Keys(v))...) {
		for _, at := range v[pid] {
			if at.session == session {
				return visitorProcess(pid, at.alone)
			}
		}
	}
	return ""
}

// Of says whose request one from line (its process, then the process's parents) is: session, the visitor's that runs
// alone in one of them; else unsure, the visitors' it may be of, since one of them runs several sessions and a process
// below it does not tell whose it is.
func (v VisitorProcesses) Of(line []int) (session string, unsure []string) {
	for _, pid := range line {
		for _, at := range v[pid] {
			if at.alone {
				return at.session, nil
			} else if !slices.Contains(unsure, at.session) {
				unsure = append(unsure, at.session)
			}
		}
	}
	return "", unsure
}

// Ended says whether an Agent that stopped for cause has no process any more: other causes (a usage limit, the node's
// restart) say why it does not work, not that it is gone.
func Ended(cause proto.StopCause) bool {
	return slices.Contains([]proto.StopCause{proto.StopUser, proto.StopExit, proto.StopIdle, proto.StopTaskCompleted}, cause)
}

// Select are the entries of m whose value ok takes (nil: none).
func Select[K comparable, V any](m map[K]V, ok func(V) bool) (out map[K]V) {
	for k, v := range m {
		if ok(v) {
			if out == nil {
				out = map[K]V{}
			}
			out[k] = v
		}
	}
	return out
}

// OwnPi says whether a runtime is a Pi of its own (a terminal's, or one a program runs), not pi-web, whose one process
// runs many sessions, or its companion.
func OwnPi(agent, runtime string) bool {
	return agent == "pi" && runtime != "pi-web" && runtime != "pi-files"
}

// Below is line up to the first of node.
func Below(line, node []int) []int {
	if i := slices.IndexFunc(line, func(pid int) bool { return slices.Contains(node, pid) }); i >= 0 {
		return line[:i]
	}
	return line
}
