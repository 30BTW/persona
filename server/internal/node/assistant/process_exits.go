package assistant

import (
	"log"
	"net/url"
	"strings"
	"time"
)

// RunnerGateEnv rewrites the local gate-proxy base in environment entries
// whose http host equals local; credentials never enter runner resources.
func RunnerGateEnv(env []string, base string, local string) []string {
	out := append([]string(nil), env...)
	for i, entry := range out {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "http" && u.Host == local {
			out[i] = k + "=" + base + u.RequestURI()
		}
	}
	return out
}

// StopAndWait stops procs and returns how many still run after SIGKILL. The caller's process may end right after, with the
// SIGKILL fallback Stop leaves to a goroutine, so it waits, kills the groups of those past grace, and waits again. Within
// the same bounds it waits for their runners to be done with their files too (ReportExit).
func StopAndWait(procs []*Process, grace, killWait time.Duration) int {
	var ends []stoppedProcess
	for _, p := range procs {
		p.Stop()
		if p.Ran() { // never started: nothing to wait for
			ends = append(ends, stoppedProcess{exited: p.Exited(), cleaned: p.Cleaned(), kill: p.kill})
		}
	}
	return awaitEnds(ends, grace, killWait)
}

// stoppedProcess is a stopped process that may still run.
type stoppedProcess struct {
	exited  <-chan struct{} // closes after the process is reaped, so until then its pid/group cannot have been reused
	cleaned <-chan struct{} // closes once its runner is done with its files too; nil has nothing to wait for
	kill    func()          // force-stops the process group
}

// awaitExits waits up to within for every process to exit and returns those still running.
func awaitExits(procs []stoppedProcess, within time.Duration) (left []stoppedProcess) {
	if len(procs) == 0 {
		return nil
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	for i, p := range procs {
		select {
		case <-p.exited:
		case <-timer.C:
			for _, q := range procs[i:] {
				select {
				case <-q.exited:
				default:
					left = append(left, q)
				}
			}
			return left
		}
	}
	return nil
}

// awaitEnds kills the groups of processes that outlive grace and waits again up to killWait, returning the number still
// running after SIGKILL. What is left of the two waits goes to the runners of those that exited, which still write and
// remove their files after they reported the exit.
func awaitEnds(procs []stoppedProcess, grace, killWait time.Duration) int {
	limit := time.NewTimer(grace + killWait)
	defer limit.Stop()
	left := awaitExits(procs, grace)
	for _, p := range left {
		p.kill()
	}
	running := len(awaitExits(left, killWait))
	for _, p := range procs {
		if p.cleaned == nil {
			continue
		}
		select {
		case <-p.cleaned:
		case <-limit.C:
			log.Printf("node: a stopped conversation's runner is not done with its files after %s", grace+killWait)
			return running
		}
	}
	return running
}

// ReportExit closes exited at once, and cleaned when the process's runner is
// done with its files, after forget took the process off what its node waits
// for. runner closes at that point; nil says no end of a runner follows.
func ReportExit(exited, cleaned chan struct{}, runner <-chan struct{}, forget func()) {
	settle := func() { forget(); close(cleaned) }
	if runner == nil {
		settle()
	} else {
		go func() { <-runner; settle() }()
	}
	close(exited)
}

// SignalStop stops a runner or direct child. An interactive shell in its
// startup files ignores TERM and could launch the assistant after teardown.
func SignalStop(force, runner bool, exited <-chan struct{}, signal func(bool)) {
	signal(force)
	if !force && (runner || exited != nil) {
		go func() {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-exited:
			case <-timer.C:
				signal(true)
			}
		}()
	}
}
