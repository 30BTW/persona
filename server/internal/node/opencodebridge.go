package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The opencode ACP companion runtime (docs/integrations/opencode.md). When the machine has `opencode` installed and no
// external `opencode` companion or active `opencode serve` plugin is connected on runtime.sock, a production
// RuntimeHost writes out the embedded persona-opencode-runtime package and supervises `opencode/companion.mjs` itself
// so opencode Agent and Assistant sessions work out of the box without a manual companion or daemon setup. The
// supervision loop lives in server/internal/node/agentexec/light/supervisor.go; this file keeps the RuntimeHost
// lifecycle and peer-registry wiring.

const (
	opencodePackage    = "persona-opencode-runtime"
	opencodeRuntimeID  = "opencode"
	opencodeYieldGrace = 5 * time.Second
)

type opencodeBridge struct {
	// lifecycleMu serializes setOpencodeBridge start/stop transitions across unlocked waits (<-done);
	// always acquired before mu.
	lifecycleMu sync.Mutex
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	hello       companionHello
	wakeCh      chan struct{}
	yieldGrace  time.Duration
	takeover    sync.Mutex
	seq         atomic.Uint64
	opts        []light.CompanionOption
}

func (rh *RuntimeHost) builtinOpencodeInstance() string {
	rh.opencode().mu.Lock()
	defer rh.opencode().mu.Unlock()
	return rh.opencode().instance
}

// noteOpencodeHello records that the built-in companion's current instance reached runtime.sock, so its exit is not
// mistaken for one that never started up.
func (rh *RuntimeHost) noteOpencodeHello(instance string) {
	if instance == "" {
		return
	}
	rh.opencode().mu.Lock()
	if rh.opencode().instance == instance {
		rh.opencode().hello.receive()
	}
	rh.opencode().mu.Unlock()
}

func (rh *RuntimeHost) wakeOpencodeBridge() {
	rh.opencode().mu.Lock()
	wake := rh.opencode().wakeCh
	rh.opencode().mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (rh *RuntimeHost) setOpencodeBridge(on bool) {
	b := rh.opencode()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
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
	sup := rh.opencodeSupervisorLocked(b)
	go func() {
		defer close(done)
		sup.Loop(ctx, wakeCh)
	}()
}

// findOpencodeExecutable finds an installed `opencode` CLI binary without spawning a login shell. Kept as a var for
// existing cross-bridge tests; the search itself lives in node/agentexec/light/discovery.go.
var findOpencodeExecutable = func() string {
	return light.FindOpencodeExecutable(agentSystemDirs, userHome())
}

var opencodeBridgeCommand = func(ctx context.Context, rh *RuntimeHost, opencodeBin, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(opencodePackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no opencode runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackage(filepath.Join(rh.dataDir, "runtime-packages", opencodePackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write opencode runtime: %w", err)
	}
	js, err := findAgyJSRuntime(ctx)
	if err != nil {
		return nil, err
	}
	args := light.OpencodeBridgeArgs(dir, rh.dialPath(), opencodeBin, instance, ownProgram())
	cmd := exec.Command(js.Path, args...)
	cmd.Env = withOpGuardEnv(js.env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+rh.dialPath())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

// isOpencodeRuntimeHello reports whether hello is an opencode companion (`opencode`) or an active `opencode serve`
// plugin (`opencode-<pid>` or agent `opencode`).
func isOpencodeRuntimeHello(hello runtimeHello) bool {
	return hello.Runtime == opencodeRuntimeID ||
		strings.HasPrefix(hello.Runtime, opencodeRuntimeID+"-") ||
		hello.Agent == opencodeAgent
}

// admit: an external opencode companion or plugin takes over from the built-in companion.
func (b *opencodeBridge) admit(ctx context.Context, rh *RuntimeHost, h *runtimeConn, hello runtimeHello) (a companionAdmission, err error) {
	if h.isDaemon() || !isOpencodeRuntimeHello(hello) {
		return a, nil
	}
	named := hello.Runtime == opencodeRuntimeID
	if instance := rh.builtinOpencodeInstance(); instance != "" && !(named && hello.Instance == instance) {
		if named {
			a.replaces = replacesInstance(instance)
		}
		err = a.takeOver(ctx, "opencode", &b.takeover, func() (*runtimeConn, bool) { return rh.opencodePeers(instance) }, cmp.Or(b.yieldGrace, opencodeYieldGrace), (*runtimeConn).waitAgyIdle)
	}
	if named {
		a.registered = func() []string {
			rh.noteOpencodeHello(hello.Instance)
			return nil
		}
	}
	return a, err
}

func (b *opencodeBridge) joined(rh *RuntimeHost, h *runtimeConn, _ runtimeHello) { b.left(rh, h) }

func (b *opencodeBridge) left(rh *RuntimeHost, h *runtimeConn) bool {
	if !h.isOpencodeRuntime() {
		return false
	}
	rh.wakeOpencodeBridge()
	return true
}

func (h *runtimeConn) isOpencodeRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && isOpencodeRuntimeHello(h.hello)
}

func (rh *RuntimeHost) opencodeConnected() bool {
	_, external := rh.opencodePeers("")
	return external
}

func (rh *RuntimeHost) opencodeSupervisorLocked(b *opencodeBridge) *light.CompanionSupervisor {
	opts := []light.CompanionOption{
		light.WithCompanionIdentity("opencode runtime", "opencode", "external opencode runtime", "builtin-opencode", "PERSONA_BUILTIN_OPENCODE", rh.path),
		light.WithCompanionSequence(&b.seq),
		light.WithCompanionFindBin(func() string { return findOpencodeExecutable() }),
		light.WithCompanionCommand(func(ctx context.Context, opencodeBin, instance string) (*exec.Cmd, error) {
			return opencodeBridgeCommand(ctx, rh, opencodeBin, instance)
		}),
		light.WithCompanionPeers(rh.opencodeConnected, func(instance string) (bool, func()) {
			builtin, external := rh.opencodePeers(instance)
			if !external {
				return false, nil
			}
			if builtin == nil {
				return true, nil
			}
			return true, func() {
				builtin.mu.Lock()
				drop := builtin.drop
				builtin.mu.Unlock()
				builtin.peer.Close(errors.New("opencode runtime yielded to external runtime"))
				if drop != nil {
					drop()
				}
			}
		}),
		light.WithCompanionHelloHooks(
			func(instance string) {
				b.mu.Lock()
				b.instance = instance
				b.hello = companionHello{}
				b.mu.Unlock()
			},
			func(instance string) {
				b.mu.Lock()
				if b.instance == instance {
					b.instance = ""
					b.hello = companionHello{}
				}
				b.mu.Unlock()
			},
			func(instance string) bool {
				b.mu.Lock()
				defer b.mu.Unlock()
				return b.instance == instance && b.hello.received
			},
			func(ctx context.Context) func() {
				b.mu.Lock()
				stop := b.hello.watch(ctx, rh, nil)
				b.mu.Unlock()
				return stop
			},
		),
		light.WithCompanionLogger(rh.logger.Printf),
	}
	opts = append(opts, b.opts...)
	return light.NewCompanionSupervisor(opts...)
}

func (rh *RuntimeHost) runOpencodeBridge(ctx context.Context, opencodeBin string, wake <-chan struct{}) (light.CompanionRun, error) {
	b := rh.opencode()
	b.mu.Lock()
	sup := rh.opencodeSupervisorLocked(b)
	b.mu.Unlock()
	return sup.RunOnce(ctx, opencodeBin, wake)
}

func (rh *RuntimeHost) opencodePeers(instance string) (builtin *runtimeConn, external bool) {
	if rh.reg == nil {
		return nil, false
	}
	rh.reg.mu.Lock()
	defer rh.reg.mu.Unlock()
	for _, conn := range rh.reg.conns {
		select {
		case <-conn.peer.Done():
			continue
		default:
		}
		conn.mu.Lock()
		ready, hello, isDaemon := conn.ready, conn.hello, conn.daemon != ""
		conn.mu.Unlock()
		if !ready || isDaemon || !isOpencodeRuntimeHello(hello) {
			continue
		}
		if hello.Runtime == opencodeRuntimeID && instance != "" && hello.Instance == instance {
			if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		} else {
			external = true
		}
	}
	return builtin, external
}
