package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Antigravity Desktop companion runtime (docs/integrations/runtimes.md "Antigravity Desktop (macOS and Linux)").
// On macOS and Linux, when Antigravity Desktop is running (a live private descriptor under ~/.gemini/antigravity/daemon/hub_<port>.json)
// and no external antigravity-desktop runtime is connected on runtime.sock, a production RuntimeHost writes out the embedded
// persona-antigravity-runtime package and supervises `antigravity/desktop.mjs` itself so Desktop conversations appear in
// Persona automatically without manual setup.
//
// The supervisor loop and one-run state machine live in agentexec/agy/desktopbridge.go behind the DesktopBridgeDeps port.
// All root vars, the agyDesktopHub/agyDesktopRun records, the command constructor and the registry/host state stay here;
// the moved engine reads the reassignable vars through live closures.

const (
	agyDesktopYieldGrace    = 5 * time.Second
	agyDesktopMissingToStop = 2 // consecutive missing probes before stopping the built-in companion
)

var (
	agyDesktopBridgePlatform   = runtime.GOOS
	agyDesktopBridgeRestartMin = time.Second
	agyDesktopBridgeRestartMax = time.Minute
	// agyDesktopBridgeFailedMax caps the wait after a companion that exited without ever saying hello on runtime.sock.
	agyDesktopBridgeFailedMax  = time.Hour
	agyDesktopBridgeProbeEvery = 15 * time.Second
	agyDesktopBridgeSteady     = 5 * time.Minute
	agyDesktopBridgeStopWait   = 3 * time.Second
	// agyDesktopBridgeStartSettle gives a reconnecting external LaunchAgent a brief window to connect on startup
	// before spawning the first built-in companion (avoiding spawn-then-yield EPIPE churn).
	agyDesktopBridgeStartSettle = 2 * time.Second

	// The restart loop's clock, replaced in tests so they need not wait.
	agyDesktopBridgeNow   = time.Now
	agyDesktopBridgeAfter = time.After
)

var agyDesktopInstanceSeq atomic.Uint64

type agyDesktopBridge struct {
	// lifecycleMu serializes setAgyDesktopBridge start/stop transitions across unlocked waits (<-done);
	// always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	pid         int
	hello       companionHello
	wakeCh      chan struct{}
	yieldGrace  time.Duration
	takeover    sync.Mutex
}

// agyDesktopHub describes a live local Antigravity Desktop hub discovered from
// ~/.gemini/antigravity/daemon/hub_<port>.json (without retaining csrfToken).
type agyDesktopHub struct {
	Dir      string
	PID      int
	HTTPPort int
}

func (rh *RuntimeHost) builtinAgyDesktopInstance() string {
	rh.agyDesktop().mu.Lock()
	defer rh.agyDesktop().mu.Unlock()
	return rh.agyDesktop().instance
}

func (rh *RuntimeHost) builtinAgyDesktopPID() int {
	rh.agyDesktop().mu.Lock()
	defer rh.agyDesktop().mu.Unlock()
	return rh.agyDesktop().pid
}

// noteAgyDesktopHello records that the built-in desktop companion's current instance reached runtime.sock,
// so its exit is not mistaken for one that never started up.
func (rh *RuntimeHost) noteAgyDesktopHello(instance string) {
	rh.agyDesktop().mu.Lock()
	if rh.agyDesktop().instance == instance {
		rh.agyDesktop().hello.receive()
	}
	rh.agyDesktop().mu.Unlock()
}

func (rh *RuntimeHost) wakeAgyDesktopBridge() {
	rh.agyDesktop().mu.Lock()
	wake := rh.agyDesktop().wakeCh
	rh.agyDesktop().mu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func agyDesktopBridgeSupportedPlatform(plat string) bool {
	return plat == "darwin" || plat == "linux"
}

func (rh *RuntimeHost) setAgyDesktopBridge(on bool) {
	b := rh.agyDesktop()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if on && !agyDesktopBridgeSupportedPlatform(agyDesktopBridgePlatform) {
		return
	}
	if on == (b.cancel != nil) {
		return
	}
	if !on {
		b.cancel()
		b.cancel = nil
		b.wakeCh = nil
		done := b.done
		b.mu.Unlock()
		<-done
		b.mu.Lock()
		return
	}
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	wakeCh := make(chan struct{}, 1)
	b.cancel, b.done = cancel, done
	b.wakeCh = wakeCh
	go rh.agyDesktopBridgeLoop(ctx, done, wakeCh)
}

func agyDesktopDataDirs() []string {
	return panebind.DesktopDataDirs(os.Getenv("ANTIGRAVITY_APP_DATA_DIR"), userHome())
}

// agyDesktopHubAlive verifies that the PID recorded in hub_<port>.json is a live process owned by the current user
// and that 127.0.0.1:<port> is accepting TCP connections. Swapped in unit tests when needed.
var agyDesktopHubAlive = func(pid, port int) bool {
	if !osproc.AliveMine(pid) {
		return false
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// findAgyDesktopHub reports whether Antigravity Desktop has a live local hub on macOS or Linux.
var findAgyDesktopHub = func() (agyDesktopHub, bool) {
	if !agyDesktopBridgeSupportedPlatform(agyDesktopBridgePlatform) {
		return agyDesktopHub{}, false
	}
	for _, dir := range agyDesktopDataDirs() {
		if hub, ok := readLiveAgyDesktopHub(dir); ok {
			return hub, true
		}
	}
	return agyDesktopHub{}, false
}

func readAgyDesktopHubFile(path string, linfo os.FileInfo) ([]byte, bool) {
	return panebind.ReadHubFileBytes(path, linfo, os.SameFile, agyDesktopFileOwnedByCurrentUser)
}

// readLiveAgyDesktopHub reads <dir>/daemon/hub_<port>.json using the same ownership, permission, size, and filename
// invariants as the desktop companion, selecting the newest live descriptor, then the highest HTTP port for equal mtimes.
func readLiveAgyDesktopHub(dir string) (agyDesktopHub, bool) {
	h, ok := panebind.ReadLiveDesktopHub(dir, agyDesktopFileOwnedByCurrentUser, agyDesktopHubAlive)
	return agyDesktopHub{Dir: h.Dir, PID: h.PID, HTTPPort: h.HTTPPort}, ok
}

var agyDesktopBridgeCommand = func(ctx context.Context, rh *RuntimeHost, hub agyDesktopHub, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := writePackageWithReservation(filepath.Join(rh.dataDir, "runtime-packages", agyPackage+"-builtin"), pkg, true)
	if err != nil {
		return nil, fmt.Errorf("write Antigravity runtime: %w", err)
	}
	js, err := findAgyJSRuntime(ctx)
	if err != nil {
		return nil, err
	}
	args := []string{
		filepath.Join(dir, "antigravity", "desktop.mjs"),
		"--socket", rh.dialPath(),
		"--desktop-dir", hub.Dir,
		"--parent-stdin",
	}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	cmd := exec.Command(js.Path, args...)
	cmd.Env = withOpGuardEnv(js.env(setEnvVar(slices.Clone(os.Environ()), "PERSONA_RUNTIME_SOCKET", rh.dialPath())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

// isAgyDesktopRuntimeHello reports whether hello is an Antigravity Desktop companion runtime.
func isAgyDesktopRuntimeHello(hello runtimeHello) bool {
	return hello.Runtime == agyDesktopRuntimeID || hello.Agent == agyDesktopRuntimeID
}

// admit: an external desktop companion takes over from the built-in one, and the rows that one listed go with it.
func (b *agyDesktopBridge) admit(ctx context.Context, rh *RuntimeHost, h *runtimeConn, hello runtimeHello) (a companionAdmission, err error) {
	if h.isDaemon() || !isAgyDesktopRuntimeHello(hello) {
		return a, nil
	}
	named, instance := hello.Runtime == agyDesktopRuntimeID, rh.builtinAgyDesktopInstance()
	builtin := named && instance != "" && hello.Instance == instance && h.startedAs(rh.builtinAgyDesktopPID())
	if instance != "" && !builtin {
		if named {
			a.replaces = replacesInstance(instance)
		}
		err = a.takeOver(ctx, "antigravity-desktop", &b.takeover, func() (*runtimeConn, bool) { return rh.agyDesktopPeers(instance) }, cmp.Or(b.yieldGrace, agyDesktopYieldGrace), func(old *runtimeConn, drain context.Context) { _ = old.peer.WaitPending(drain) })
	}
	yielded := a.yielded
	a.registered = func() []string {
		if builtin {
			rh.noteAgyDesktopHello(hello.Instance)
		}
		if yielded == nil {
			return nil
		}
		return rh.reg.purgeReplacedDesktop(yielded)
	}
	return a, err
}

func (b *agyDesktopBridge) joined(rh *RuntimeHost, h *runtimeConn, _ runtimeHello) {
	if !b.left(rh, h) {
		return
	}
	if n := rh.current(); n != nil {
		go n.ensureAgyDesktopMCPForRuntime()
	}
}

func (b *agyDesktopBridge) left(rh *RuntimeHost, h *runtimeConn) bool {
	if !h.isAgyDesktopRuntime() {
		return false
	}
	rh.wakeAgyDesktopBridge()
	return true
}

func (h *runtimeConn) isAgyDesktopRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && isAgyDesktopRuntimeHello(h.hello)
}

func (rh *RuntimeHost) agyDesktopConnected() bool {
	_, external := rh.agyDesktopPeers("")
	return external || rh.reservedID(agyDesktopRuntimeID)
}

func (rh *RuntimeHost) agyDesktopStarting() bool {
	if rh == nil {
		return false
	}
	return agy.DesktopBridgeStarting(rh.desktopBridgeDeps())
}

func (rh *RuntimeHost) agyDesktopBridgeLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	agy.DesktopBridgeLoop(rh.desktopBridgeDeps(), ctx, done, wake)
}

// agyDesktopRun describes how one run of the built-in Antigravity Desktop companion ended.
type agyDesktopRun struct {
	yielded   bool   // stopped for an external antigravity-desktop runtime
	offline   bool   // stopped because Antigravity Desktop exited
	restarted bool   // stopped so a fresh companion reconnects after Antigravity Desktop restarted
	connected bool   // said hello on runtime.sock at some point
	exit      string // the process's exit status, set once it ran and exited by itself
}

func evictRuntimeConn(conn *runtimeConn, reason string) {
	if conn == nil {
		return
	}
	conn.mu.Lock()
	drop := conn.drop
	conn.mu.Unlock()
	if conn.peer != nil {
		conn.peer.Close(errors.New(reason))
	}
	if drop != nil {
		drop()
	}
}

func (rh *RuntimeHost) runAgyDesktopBridge(ctx context.Context, hub agyDesktopHub, wake <-chan struct{}) (agyDesktopRun, error) {
	run, err := agy.DesktopBridgeRun(rh.desktopBridgeDeps(), ctx, agy.DesktopBridgeHub{
		Dir: hub.Dir, PID: hub.PID, HTTPPort: hub.HTTPPort,
	}, wake)
	return agyDesktopRun{
		yielded:   run.Yielded,
		offline:   run.Offline,
		restarted: run.Restarted,
		connected: run.Connected,
		exit:      run.Exit,
	}, err
}

func (rh *RuntimeHost) agyDesktopPeers(instance string) (builtin *runtimeConn, external bool) {
	if rh.reg == nil {
		return nil, false
	}
	rh.reg.mu.Lock()
	defer rh.reg.mu.Unlock()
	for _, conn := range rh.reg.conns {
		if conn.peer != nil {
			select {
			case <-conn.peer.Done():
				continue
			default:
			}
		}
		conn.mu.Lock()
		ready, hello, isDaemon := conn.ready, conn.hello, conn.daemon != ""
		conn.mu.Unlock()
		if !ready {
			continue
		}
		if isDaemon {
			if hello.Runtime == agyDesktopRuntimeID {
				external = true
			}
			continue
		}
		if !isAgyDesktopRuntimeHello(hello) {
			continue
		}
		if hello.Runtime == agyDesktopRuntimeID && instance != "" && hello.Instance == instance {
			if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		} else {
			external = true
		}
	}
	return builtin, external
}

// desktopBridgeProcess adapts *exec.Cmd to the agy bridge process port.
type desktopBridgeProcess struct {
	cmd *exec.Cmd
}

func (p desktopBridgeProcess) StdoutPipe() (io.ReadCloser, error) { return p.cmd.StdoutPipe() }

func (p desktopBridgeProcess) StdinPipe() (io.WriteCloser, error) { return p.cmd.StdinPipe() }

func (p desktopBridgeProcess) RedirectStderr() { p.cmd.Stderr = p.cmd.Stdout }

func (p desktopBridgeProcess) Start() error { return p.cmd.Start() }

func (p desktopBridgeProcess) Wait() error { return p.cmd.Wait() }

func (p desktopBridgeProcess) Pid() int { return p.cmd.Process.Pid }

func (p desktopBridgeProcess) StateString() string {
	if p.cmd.ProcessState != nil {
		return p.cmd.ProcessState.String()
	}
	return ""
}

// desktopBridgeConn adapts a runtimeConn to the agy peer drain port.
type desktopBridgeConn struct {
	c *runtimeConn
}

func (p desktopBridgeConn) SuspendCalls() { p.c.peer.SuspendCalls() }

func (p desktopBridgeConn) Pending() int { return p.c.peer.Pending() }

func (p desktopBridgeConn) ResumeCalls() { p.c.peer.ResumeCalls() }

// desktopBridgeDeps binds the live package vars, host state and root helpers the
// supervisor engine reads. Timing/clock vars are read through closures so test
// reassignment after construction stays visible.
func (rh *RuntimeHost) desktopBridgeDeps() agy.DesktopBridgeDeps {
	return agy.DesktopBridgeDeps{
		Now:   func() time.Time { return agyDesktopBridgeNow() },
		After: func(d time.Duration) <-chan time.Time { return agyDesktopBridgeAfter(d) },

		RestartMin:    func() time.Duration { return agyDesktopBridgeRestartMin },
		RestartMax:    func() time.Duration { return agyDesktopBridgeRestartMax },
		FailedMax:     func() time.Duration { return agyDesktopBridgeFailedMax },
		ProbeEvery:    func() time.Duration { return agyDesktopBridgeProbeEvery },
		Steady:        func() time.Duration { return agyDesktopBridgeSteady },
		StopTimeout:   func() time.Duration { return agyDesktopBridgeStopWait },
		StartSettle:   func() time.Duration { return agyDesktopBridgeStartSettle },
		MissingToStop: func() int { return agyDesktopMissingToStop },

		Logger: func(format string, args ...any) { rh.logger.Printf(format, args...) },
		Path:   func() string { return rh.path },

		FindHub: func() (agy.DesktopBridgeHub, bool) {
			hub, ok := findAgyDesktopHub()
			if !ok {
				return agy.DesktopBridgeHub{}, false
			}
			return agy.DesktopBridgeHub{Dir: hub.Dir, PID: hub.PID, HTTPPort: hub.HTTPPort}, true
		},
		Connected: rh.agyDesktopConnected,
		State: func() (string, bool, bool) {
			b := rh.agyDesktop()
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.instance, b.hello.received, b.cancel != nil
		},
		NewInstance: func() string {
			return fmt.Sprintf("builtin-agydesktop-%d-%d-%s", os.Getpid(), agyDesktopInstanceSeq.Add(1), randHex(8))
		},
		BeginInstance: func(instance string) {
			b := rh.agyDesktop()
			b.mu.Lock()
			b.instance = instance
			b.pid = 0
			b.hello = companionHello{}
			b.mu.Unlock()
		},
		EndInstance: func(instance string) {
			b := rh.agyDesktop()
			b.mu.Lock()
			if b.instance == instance {
				b.instance = ""
				b.pid = 0
				b.hello = companionHello{}
			}
			b.mu.Unlock()
		},
		StartHelloWatch: func(ctx context.Context, instance string, pid int) func() {
			b := rh.agyDesktop()
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.instance == instance {
				b.pid = pid
			}
			return b.hello.watch(ctx, rh, nil)
		},
		ConnectedInstance: func(instance string) bool {
			b := rh.agyDesktop()
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.instance == instance && b.hello.received
		},

		StartCommand: func(ctx context.Context, hub agy.DesktopBridgeHub, instance string) (agy.DesktopBridgeProcess, error) {
			cmd, err := agyDesktopBridgeCommand(ctx, rh, agyDesktopHub{
				Dir: hub.Dir, PID: hub.PID, HTTPPort: hub.HTTPPort,
			}, instance)
			if err != nil {
				return nil, err
			}
			cmd.SysProcAttr = osproc.GroupAttr()
			return desktopBridgeProcess{cmd: cmd}, nil
		},
		LogLines:    func(r io.Reader, emit func(string)) { logLines(r, emit) },
		StopProcess: func(pid int, force bool) error { return osproc.StopGroup(pid, force) },

		Peers: func(instance string) (agy.DesktopBridgePeer, bool) {
			builtin, external := rh.agyDesktopPeers(instance)
			if builtin == nil {
				return nil, external
			}
			return desktopBridgeConn{c: builtin}, external
		},
		Evict: func(conn agy.DesktopBridgePeer, reason string) {
			if conn == nil {
				return
			}
			evictRuntimeConn(conn.(desktopBridgeConn).c, reason)
		},
	}
}
