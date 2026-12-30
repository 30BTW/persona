package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Kiro CLI companion runtime (integrations/kiro/README.md). When the machine has `kiro-cli` installed and no
// external Kiro companion is connected on runtime.sock, a production RuntimeHost writes out the embedded
// persona-kiro-runtime package and supervises `kiro/companion.mjs` itself, the way it runs opencode's
// (opencodebridge.go). The supervision loop lives in server/internal/node/agentexec/light/supervisor.go; this file
// keeps the RuntimeHost lifecycle and peer-registry wiring.

const (
	kiroPackage    = "persona-kiro-runtime"
	kiroRuntimeID  = "kiro"
	kiroYieldGrace = 5 * time.Second
)

type kiroBridge struct {
	// lifecycleMu serializes setKiroBridge start/stop transitions across unlocked waits (<-done); always acquired
	// before mu.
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
	findBin     func() string
	command     func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error)
	opts        []light.CompanionOption
}

func (rh *RuntimeHost) builtinKiroInstance() string {
	rh.kiro().mu.Lock()
	defer rh.kiro().mu.Unlock()
	return rh.kiro().instance
}

// noteKiroHello records that the built-in companion's current instance reached runtime.sock, so its exit is not
// mistaken for one that never started up.
func (rh *RuntimeHost) noteKiroHello(instance string) {
	if instance == "" {
		return
	}
	rh.kiro().mu.Lock()
	if rh.kiro().instance == instance {
		rh.kiro().hello.receive()
	}
	rh.kiro().mu.Unlock()
}

func (rh *RuntimeHost) wakeKiroBridge() {
	rh.kiro().mu.Lock()
	wake := rh.kiro().wakeCh
	rh.kiro().mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (rh *RuntimeHost) setKiroBridge(on bool) {
	b := rh.kiro()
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
	b.cancel, b.done, b.wakeCh = cancel, done, wakeCh
	sup := rh.kiroSupervisorLocked(b)
	go func() {
		defer close(done)
		sup.Loop(ctx, wakeCh)
	}()
}

func findKiroExecutable() string {
	return light.FindKiroExecutable(agentSystemDirs, userHome())
}

func kiroBridgeCommand(ctx context.Context, rh *RuntimeHost, kiroBin, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(kiroPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Kiro runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackage(filepath.Join(rh.dataDir, "runtime-packages", kiroPackage), pkg)
	if err != nil {
		return nil, fmt.Errorf("write kiro runtime: %w", err)
	}
	js, err := findAgyJSRuntime(ctx)
	if err != nil {
		return nil, err
	}
	args := light.KiroBridgeArgs(dir, rh.dialPath(), kiroBin, instance, ownProgram())
	cmd := exec.Command(js.Path, args...)
	cmd.Env = withOpGuardEnv(js.env(append(os.Environ(), "PERSONA_RUNTIME_SOCKET="+rh.dialPath())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

func isKiroRuntimeHello(hello runtimeHello) bool { return hello.Runtime == kiroRuntimeID }

// admit: an external Kiro companion takes over from the built-in one.
func (b *kiroBridge) admit(ctx context.Context, rh *RuntimeHost, h *runtimeConn, hello runtimeHello) (a companionAdmission, err error) {
	if h.isDaemon() || !isKiroRuntimeHello(hello) {
		return a, nil
	}
	if instance := rh.builtinKiroInstance(); instance != "" && hello.Instance != instance {
		a.replaces = replacesInstance(instance)
		err = a.takeOver(ctx, "Kiro", &b.takeover, func() (*runtimeConn, bool) { return rh.kiroPeers(instance) }, cmp.Or(b.yieldGrace, kiroYieldGrace), (*runtimeConn).waitAgyIdle)
	}
	a.registered = func() []string {
		rh.noteKiroHello(hello.Instance)
		return nil
	}
	return a, err
}

func (b *kiroBridge) joined(rh *RuntimeHost, h *runtimeConn, _ runtimeHello) { b.left(rh, h) }

func (b *kiroBridge) left(rh *RuntimeHost, h *runtimeConn) bool {
	if !h.isKiroRuntime() {
		return false
	}
	rh.wakeKiroBridge()
	return true
}

func (h *runtimeConn) isKiroRuntime() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.daemon == "" && isKiroRuntimeHello(h.hello)
}

func (rh *RuntimeHost) kiroConnected() bool {
	_, external := rh.kiroPeers("")
	return external
}

func (rh *RuntimeHost) kiroSupervisorLocked(b *kiroBridge) *light.CompanionSupervisor {
	findBin := b.findBin
	if findBin == nil {
		findBin = findKiroExecutable
	}
	buildCmd := b.command
	if buildCmd == nil {
		buildCmd = kiroBridgeCommand
	}
	opts := []light.CompanionOption{
		light.WithCompanionIdentity("kiro runtime", "kiro-cli", "external Kiro companion", "builtin-kiro", "PERSONA_BUILTIN_KIRO", rh.path),
		light.WithCompanionSequence(&b.seq),
		light.WithCompanionFindBin(findBin),
		light.WithCompanionCommand(func(ctx context.Context, kiroBin, instance string) (*exec.Cmd, error) {
			return buildCmd(ctx, rh, kiroBin, instance)
		}),
		light.WithCompanionPeers(rh.kiroConnected, func(instance string) (bool, func()) {
			builtin, external := rh.kiroPeers(instance)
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
				builtin.peer.Close(errors.New("kiro runtime yielded to external runtime"))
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

// kiroPeers is the built-in companion's connection (the newest with instance) and whether any other Kiro runtime is
// connected.
func (rh *RuntimeHost) kiroPeers(instance string) (builtin *runtimeConn, external bool) {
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
		if !ready || isDaemon || !isKiroRuntimeHello(hello) {
			continue
		}
		if instance != "" && hello.Instance == instance {
			if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		} else {
			external = true
		}
	}
	return builtin, external
}
