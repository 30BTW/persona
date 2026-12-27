package assistant

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// stopped is a process that ends after natural, or after killed once its group is killed, and whose runner needs
// cleanup from then on (negative: no runner's end follows the exit).
type stopped struct {
	natural, killed, cleanup time.Duration

	kill, exited, cleaned chan struct{}
	exitedAt              time.Duration
	forgotten             atomic.Bool
}

func (p *stopped) run(start time.Time) {
	select {
	case <-time.After(p.natural):
	case <-p.kill:
		<-time.After(p.killed)
	}
	var runner chan struct{}
	if p.cleanup >= 0 {
		runner = make(chan struct{})
		time.AfterFunc(p.cleanup, func() { close(runner) })
	}
	p.exitedAt = time.Since(start)
	ReportExit(p.exited, p.cleaned, runner, func() { p.forgotten.Store(true) })
}

func (p *stopped) W123ExitedChan() <-chan struct{}  { return p.exited }
func (p *stopped) W123CleanedChan() <-chan struct{} { return p.cleaned }
func (p *stopped) W123KillGroup()                   { close(p.kill) }
func (p *stopped) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// Whatever the processes and their runners take: the exit is reported when it happens, only a process that outlives the
// grace is killed, and the wait ends once every runner is done with its files, at the latest when its two bounds are
// used up. Then it tells of the processes that still run, not of a runner that is still busy.
func TestStopAndWaitCoversRunnerCleanupWithinItsBounds(t *testing.T) {
	captureRunnerLog(t)
	const grace, killWait = time.Second, 500 * time.Millisecond
	rapid.Check(t, func(rt *rapid.T) {
		// Off the bounds, so that no two events of the wait fall together.
		delay := rapid.Map(rapid.IntRange(0, 180), func(n int) time.Duration { return time.Duration(n)*10*time.Millisecond + 3*time.Millisecond })
		short := rapid.Map(rapid.IntRange(-1, 60), func(n int) time.Duration { return time.Duration(n) * 10 * time.Millisecond })
		procs := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) *stopped {
			return &stopped{natural: delay.Draw(rt, "natural"), killed: delay.Draw(rt, "killed"), cleanup: short.Draw(rt, "cleanup")}
		}), 0, 4).Draw(rt, "procs")
		var wrong []string
		problem := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var waiting []W123WaitProc
			var wantTook time.Duration
			wantRunning := 0
			for _, p := range procs {
				p.kill, p.exited, p.cleaned = make(chan struct{}), make(chan struct{}), make(chan struct{})
				waiting = append(waiting, p)
				go p.run(start)
				exit := p.natural
				if exit > grace {
					exit = grace + p.killed
				}
				if exit > grace+killWait {
					wantRunning++
				}
				wantTook = max(wantTook, min(exit+max(p.cleanup, 0), grace+killWait))
			}
			running := W123StopAndWait(waiting, grace, killWait)
			took := time.Since(start)
			if running != wantRunning || took != wantTook {
				problem("returned %d after %v, want %d after %v", running, took, wantRunning, wantTook)
			}
			synctest.Wait()
			for i, p := range procs {
				exit := p.natural
				killed := false
				select {
				case <-p.kill:
					killed, exit = true, grace+p.killed
				default:
				}
				if killed != (p.natural > grace) {
					problem("process %d: killed %v with an end after %v", i, killed, p.natural)
				}
				if !p.alive() && p.exitedAt != exit {
					problem("process %d: exit reported after %v, want %v", i, p.exitedAt, exit)
				}
				if due := exit + max(p.cleanup, 0); p.forgotten.Load() != (due <= took) {
					problem("process %d: forgotten %v at %v, its runner was done after %v", i, p.forgotten.Load(), took, due)
				}
			}
			for _, p := range procs {
				<-p.cleaned // the bubble's clock stops with this goroutine
			}
		})
		if len(wrong) > 0 {
			rt.Fatalf("%s", strings.Join(wrong, "\n"))
		}
	})
}
