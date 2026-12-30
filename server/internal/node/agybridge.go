package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// The Antigravity (agy) companion runtime (docs/integrations/runtimes.md "Antigravity CLI"). When the machine has
// Antigravity CLI (`agy`) installed and no external `agy` runtime is connected on runtime.sock, a production RuntimeHost
// writes out the embedded persona-antigravity-runtime package and supervises `antigravity/companion.mjs` itself so the
// Persona assistant and Agents work out of the box without a manual launchd/systemd setup.

const (
	agyPackage    = "persona-antigravity-runtime"
	agyRuntimeID  = "agy"
	agyYieldGrace = 5 * time.Second
)

var (
	agyBridgeRestartMin   = time.Second
	agyBridgeRestartMax   = time.Minute
	agyBridgeProbeEvery   = 30 * time.Second
	agyBridgeSteady       = 5 * time.Minute
	agyBridgeStopWait     = 3 * time.Second
	agyBridgeDrainMax     = 2 * time.Minute
	agyBridgeWaitLogEvery = time.Minute
	agyBridgeNow          = time.Now
	agyBridgeOnProbe      func()
)

var agyInstanceSeq atomic.Uint64

type agyBridge struct {
	// lifecycleMu serializes setAgyBridge start/stop transitions across unlocked waits (<-done,
	// expectAgyCompanion, companion stop); always acquired before mu.
	lifecycleMu sync.Mutex
	disabled    atomic.Bool // fixed at cancellation, before the parent can also end
	pkgDraining atomic.Bool // true while an adopted companion with an outdated package is draining to restart
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	pid         int
	bin         string
	hello       companionHello
	childStart  string
	reconnectBy time.Time
	wakeCh      chan struct{}
	yieldGrace  time.Duration
	takeover    sync.Mutex
	// expected is the runner of the companion the generation this node takes over lists (expectAgyCompanion), until
	// the bridge took it over or the take over ended without it; adopted hands the bridge that companion
	// (restoreAgyCompanion). Both only while the bridge runs.
	expected string
	adopted  chan *agyCompanion
	// lastErr is the bridge loop's latest startup/supervision failure (e.g. the embedded Antigravity runtime package
	// was not built with go generate). It is guarded by mu and surfaced on a bounded start refusal so the dispatching
	// task shows the real reason instead of hanging (#24107). Cleared once a companion is connected.
	lastErr string
}

// setLastError records the bridge's latest failure; a nil error clears it.
func (b *agyBridge) setLastError(err error) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.lastErr = err.Error()
	} else {
		b.lastErr = ""
	}
}

// lastError returns the bridge's latest recorded failure reason.
func (b *agyBridge) lastError() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastErr
}

// agyChannelSpec carries per-session / per-probe channel routing and credentials to the Antigravity companion over
// the local runtime socket so each (channel_id, auth_mode, channel_rev) runs in its own isolated ACP process pool.
// Credentials stay in memory and are never placed in companion process env, arguments, files, or logs.
type agyChannelSpec = panebind.ChannelSpec

// agyChannelFor resolves the isolated channel pool spec for an Antigravity launcher on demand. Native `agy` (or a
// managed agy launcher without API-key provider settings) returns nil so the companion routes it to the native OAuth pool.
func (n *Node) agyChannelFor(ctx context.Context, launcher string) (*agyChannelSpec, error) {
	if n != nil && strings.HasPrefix(launcher, agyProfilePrefix) {
		id := strings.TrimPrefix(launcher, agyProfilePrefix)
		env, err := enabledAgyProfileEnv(n.home, id)
		if err != nil {
			return nil, err
		}
		identity, signedIn, err := readAgyProfileSignIn(n.home, id)
		if err != nil {
			return nil, err
		}
		if !signedIn {
			return nil, errors.New("agy-profile: sign in before starting a conversation")
		}
		return buildAgyChannelSpec(launcher, agyChannelEnvHash(env)+":"+agyProfileBinding(identity, signedIn), env), nil
	}
	if n == nil || launcher == "" || shellLauncherNames()[launcher] {
		return nil, nil
	}
	cat, ok := n.managed.Catalog(launcher)
	if !ok || cat.AgentType() != agyAgent {
		return nil, nil
	}
	if err := n.ensureManaged(ctx, launcher); err != nil {
		return nil, err
	}
	l, ok := n.managed.Launcher(launcher)
	if !ok || l.AgentType() != agyAgent {
		return nil, nil
	}
	rawEnv := managedEnv(l)
	if len(rawEnv) == 0 && l.APIKey == "" {
		return nil, nil
	}
	return panebind.NewChannelSpecFromEnvList(l.Name, l.Rev, rawEnv), nil
}

// agyChannelForRuntime keeps shell account settings on the local companion selected for Assistant.
func (n *Node) agyChannelForRuntime(ctx context.Context, h *runtimeConn, launcher string) (*agyChannelSpec, error) {
	var ch *agyChannelSpec
	var err error
	if strings.HasPrefix(launcher, agyProfilePrefix) {
		if h != nil && !n.isBuiltinAgyRuntime(h) && !h.localAgyRuntime() {
			return nil, errors.New("agy-profile: a local Antigravity companion is required")
		}
		ch, err = n.agyChannelFor(ctx, launcher)
	} else if env, ok := discoveredAgyWrapperEnv(launcher); ok {
		if h == nil || h != n.runtimes.discoveredAgyAssistant() {
			return nil, nil
		}
		ch = buildAgyChannelSpec(launcher, "", env)
	} else {
		ch, err = n.agyChannelFor(ctx, launcher)
	}
	if err != nil || ch == nil {
		return ch, err
	}
	if src := sourceproxy.SourceFrom(ctx); src.Role != "" && h.supportsChannelScope() {
		return panebind.ApplyChannelSource(n.sourceProxyLazy(), ch, src), nil
	}
	return ch, nil
}

func buildAgyChannelSpec(id, rev string, envMap map[string]string) *agyChannelSpec {
	return panebind.NewChannelSpec(id, rev, envMap)
}

func agyChannelEnvHash(env map[string]string) string { return panebind.ChannelEnvHash(env) }
func (rh *RuntimeHost) builtinAgyInstance() string {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	return rh.agy().instance
}

func (rh *RuntimeHost) noteAgyHello(instance string) {
	rh.agy().mu.Lock()
	if rh.agy().instance == instance {
		rh.agy().hello.receive()
		select {
		case rh.agy().wakeCh <- struct{}{}:
		default:
		}
	}
	rh.agy().mu.Unlock()
}

func (rh *RuntimeHost) agyHelloReceived(instance string) bool {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	return rh.agy().instance == instance && rh.agy().hello.received
}

// Only the inherited process may vouch for its MCP descendants before its first hello.
func (rh *RuntimeHost) reconnectingAgy(line []int) bool {
	b := rh.agy()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cancel != nil && !b.hello.received && b.pid > 1 && b.childStart != "" &&
		time.Now().Before(b.reconnectBy) && slices.Contains(line, b.pid) && procStartMarkOf(b.pid) == b.childStart
}

func (rh *RuntimeHost) builtinAgyPID() int {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	return rh.agy().pid
}

func (rh *RuntimeHost) builtinAgyExecutable() string {
	rh.agy().mu.Lock()
	bin := rh.agy().bin
	rh.agy().mu.Unlock()
	if bin != "" {
		return bin
	}
	return findAgyExecutable()
}

func (rh *RuntimeHost) wakeAgyBridge() {
	rh.agy().mu.Lock()
	wake := rh.agy().wakeCh
	rh.agy().mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// EnableAutoCompanions turns on automatic supervision of built-in companions (Antigravity `agy`, `opencode`, Kiro CLI, and
// Antigravity Desktop on macOS) once Listen runs. Production nodes (`personad node --attach` and `personad node --stdio`)
// enable this; unit test fixtures leave it off so the host machine's installed CLIs and desktop apps never join
// synthetic runtime tests.
func (rh *RuntimeHost) EnableAutoCompanions() {
	rh.autoCompanions = true
}

func (rh *RuntimeHost) setAgyBridge(on bool) {
	b := rh.agy()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if on == (b.cancel != nil) {
		return
	}
	if !on {
		b.disabled.Store(rh.ctx == nil || rh.ctx.Err() == nil)
		b.cancel()
		b.cancel = nil
		b.wakeCh = nil
		done := b.done
		b.mu.Unlock()
		<-done
		b.mu.Lock()
		// A companion taken over after the bridge stopped looking: handed on at a hot exit, released otherwise.
		select {
		case c := <-b.adopted:
			if armed, _, _ := runnerHandoverArmed(); armed {
				c.supervise(rh.dataDir, rh.dialPath())
			} else {
				b.mu.Unlock()
				// An immediate disable may beat the log readers. Drain
				// final output so the controller can consume the exit.
				if c.slotAdopted {
					go io.Copy(io.Discard, c.runner.Stdout())
					go io.Copy(io.Discard, c.runner.Stderr())
					c.supervise(rh.dataDir, rh.dialPath())
				}
				if !rh.releaseSlotAgy(c) {
					c.stop(rh.dataDir)
				}
				b.mu.Lock()
			}
		default:
		}
		b.adopted, b.expected, b.childStart = nil, "", ""
		return
	}
	b.disabled.Store(false)
	ctx, cancel := rh.bridgeContext()
	done := make(chan struct{})
	wakeCh := make(chan struct{}, 1)
	b.cancel, b.done = cancel, done
	b.wakeCh = wakeCh
	b.adopted = make(chan *agyCompanion, 1)
	b.mu.Unlock()
	var recovery error
	if rh.slotRelease == nil {
		rh.expectAgyCompanion()
	} else {
		recovery = rh.recoverSlotAgy(ctx)
	}
	b.mu.Lock()
	go rh.agyBridgeLoop(ctx, done, wakeCh, recovery)
}

// findAgyExecutable finds an installed `agy` CLI binary without spawning a login shell.
var findAgyExecutable = func() string {
	bin := "agy"
	if runtime.GOOS == "windows" {
		bin = "agy.exe"
	}
	if p, err := exec.LookPath(bin); err == nil {
		return p
	}
	home := userHome()
	candidates := []string{filepath.Join(home, ".local", "bin", bin)}
	for _, dir := range agentSystemDirs {
		candidates = append(candidates, filepath.Join(dir, bin))
	}
	candidates = append(candidates, filepath.Join(home, ".volta", "bin", bin))
	candidates = append(candidates, nvmBinPaths(filepath.Join(home, ".nvm", "versions", "node"), bin)...)
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && (st.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
			return p
		}
	}
	return ""
}

func agyJSVersion(ctx context.Context, js jsRuntime) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, js.Path, "-e", "import('node:sqlite').then(()=>process.stdout.write(process.versions.node),()=>process.exit(1))")
	cmd.Env = js.env(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("Node.js 22.5+ with node:sqlite required")
	}
	v := strings.TrimSpace(string(out))
	if v == "" {
		return "", errors.New("no version")
	}
	return v, nil
}

func findAgyJSRuntime(ctx context.Context) (jsRuntime, error) {
	var cands []jsRuntime
	if p := strings.TrimSpace(os.Getenv("PERSONA_NODEJS")); p != "" {
		cands = append(cands, jsRuntime{Path: p, Electron: !isNodeBinary(p), From: "PERSONA_NODEJS"})
	}
	if p, err := exec.LookPath("node"); err == nil {
		cands = append(cands, jsRuntime{Path: p, From: "PATH"})
	}
	for _, p := range commonNodePaths() {
		cands = append(cands, jsRuntime{Path: p, From: "installed"})
	}
	seen := map[string]bool{}
	var tried []string
	for _, c := range cands {
		if seen[c.Path] {
			continue
		}
		seen[c.Path] = true
		if st, err := os.Stat(c.Path); err != nil || st.IsDir() {
			continue
		}
		v, err := agyJSVersion(ctx, c)
		if err != nil {
			tried = append(tried, c.Path+": "+err.Error())
			continue
		}
		c.Version = v
		return c, nil
	}
	if len(tried) > 0 {
		return jsRuntime{}, fmt.Errorf("no usable Node.js (%s)", strings.Join(tried, "; "))
	}
	return jsRuntime{}, errors.New("no Node.js found (set PERSONA_NODEJS)")
}

var agyBridgeCommand = func(ctx context.Context, rh *RuntimeHost, agyBin, instance string) (*exec.Cmd, error) {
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
	socketArg := rh.dialPath()
	if rh.usesPipeDiscovery() {
		socketArg = ""
	}
	// The companion attaches `<this program> mcp` to its chats for Persona's tools (#14582).
	cmd := exec.Command(js.Path, agy.BridgeArgs(dir, rh.dataDir, socketArg, agyBin, instance, ownProgram())...)
	cmd.Env = withOpGuardEnv(js.env(agyBridgeEnv(ctx, rh, os.Environ())), rh.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

// agyBridgeEnv constructs the companion control-plane environment from base, applying only the runtime socket and
// OS/login-shell proxy settings. Channel credentials are never injected into the companion process environment; they
// are delivered per session/probe to isolated ACP pools over the local runtime socket.
func agyBridgeEnv(ctx context.Context, rh *RuntimeHost, base []string) []string {
	env := slices.Clone(base)
	if rh != nil {
		env = agy.ApplyRuntimeEndpointEnv(env, rh.dialPath(), rh.dataDir, rh.usesPipeDiscovery())
	}
	env = withSystemProxyEnv(ctx, env)
	return withShellProxyEnv(ctx, env)
}

func (rh *RuntimeHost) agyConnected() bool {
	if rh.reg == nil {
		return false
	}
	builtin, external := rh.agyPeers(rh.builtinAgyInstance())
	return builtin != nil || external
}

// A rollback can own the sockets without being able to offer a future
// transfer. After generation adoption settles, check for a completed slot
// transfer even when its original launcher is still draining. Ordinary
// crash records keep their reconnect grace and busy-turn protection (#35545).
func (rh *RuntimeHost) replaceLeftAgy(ctx context.Context, began time.Time) (wait time.Duration) {
	for conv, rec := range readCompanionRecords(rh.dataDir, rh.logger.Printf) {
		if _, ours := liveCompanions.Load(conv); ours {
			return agyBridgeProbeEvery
		}
		if rec.Slot != nil {
			continue
		}
		state, err := agy.DecodeCompanionState(rec.State)
		if err != nil {
			continue
		}
		var pid int
		if _, err := fmt.Sscanf(state.Instance, "builtin-agy-%d-", &pid); err == nil && pid > 0 && processAlive(pid, "") && !rec.Exited() {
			return agyBridgeProbeEvery
		}
		var again time.Duration
		if left, _ := rh.agyPeers(state.Instance); left != nil && left.agyBusy() {
			again = agyBridgeProbeEvery // at work: replaced once it is idle
		} else if left == nil {
			again = agyYieldGrace - time.Since(began) // not back yet: it may be in the middle of a turn
		}
		if again > 0 && (wait == 0 || again < wait) {
			wait = again
		}
	}
	// Even without a receipt, reconcile runners and occupied endpoints before launch.
	if wait == 0 && !rh.slotTransfer().AwaitRecovery(ctx, rh.recoverSlotAgy(ctx), rh.recoverSlotAgy) {
		return agyBridgeProbeEvery
	}
	return wait
}

func (rh *RuntimeHost) agyBridgeLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}, recovery error) {
	defer close(done)
	if recovery != nil && !rh.slotTransfer().AwaitRecovery(ctx, recovery, rh.recoverSlotAgy) {
		return
	}
	wait, began := agyBridgeRestartMin, time.Now()
	loggedMissingJS := false
	for ctx.Err() == nil {
		if c, ok := rh.takeAdoptedAgy(ctx); ok {
			// The companion the node process before this one handed over: supervised as if launched here.
			yielded, err := rh.superviseAgyCompanion(ctx, c, wake)
			if ctx.Err() != nil {
				return
			}
			if err != nil && !yielded {
				rh.logger.Printf("agy runtime: the companion taken over ended: %v", err)
			}
			wait = agyBridgeRestartMin
			continue
		}
		if again := rh.replaceLeftAgy(ctx, began); again > 0 {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(again):
			}
			continue
		}
		if ctx.Err() != nil || len(rh.agy().adopted) != 0 {
			continue // consume the recovered companion before considering a launch
		}
		agyBin := findAgyExecutable()
		if agyBin == "" || rh.agyConnected() {
			if rh.agyConnected() {
				rh.agy().setLastError(nil)
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(agyBridgeProbeEvery):
			}
			continue
		}
		started := time.Now()
		yielded, err := rh.runAgyBridge(ctx, agyBin, wake)
		if ctx.Err() != nil {
			return
		}
		if yielded {
			rh.agy().setLastError(nil)
			wait = agyBridgeRestartMin
			continue
		}
		if time.Since(started) > agyBridgeSteady {
			wait = agyBridgeRestartMin
		}
		if err != nil {
			rh.agy().setLastError(err)
			if strings.Contains(err.Error(), "Node.js") {
				if !loggedMissingJS {
					loggedMissingJS = true
					rh.logger.Printf("agy runtime: %v", err)
				}
			} else {
				rh.logger.Printf("agy runtime: %v (again in %s)", err, wait)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, agyBridgeRestartMax)
	}
}

func (rh *RuntimeHost) runAgyBridge(ctx context.Context, agyBin string, wake <-chan struct{}) (bool, error) {
	instance := fmt.Sprintf("builtin-agy-%d-%d-%s", os.Getpid(), agyInstanceSeq.Add(1), randHex(8))
	rh.agy().mu.Lock()
	rh.agy().instance, rh.agy().pid, rh.agy().bin = instance, 0, agyBin
	rh.agy().hello = companionHello{}
	rh.agy().mu.Unlock()
	c, err := rh.launchAgyCompanion(ctx, agyBin, instance)
	if err != nil {
		rh.clearAgyCompanion(instance)
		return false, err
	}
	return rh.superviseAgyCompanion(ctx, c, wake)
}

// clearAgyCompanion forgets instance as the node's own companion once it is no longer supervised.
func (rh *RuntimeHost) clearAgyCompanion(instance string) {
	rh.agy().mu.Lock()
	defer rh.agy().mu.Unlock()
	if rh.agy().instance == instance {
		rh.agy().instance, rh.agy().pid, rh.agy().bin, rh.agy().childStart = "", 0, "", ""
		rh.agy().hello = companionHello{}
	}
}

// superviseAgyCompanion supervises the companion c, launched by this node or taken over from the node process before
// it, until it ends, is replaced, or the bridge stops. It never stops the companion for the node's sake: when the
// bridge stops because the node process ends and a hot exit handed the companion over, it keeps running in its runner
// for the next node process, and its agy turns go on. It is released (agyCompanion.stop) only to be replaced (an
// external agy runtime, a new agy, a new proxy, or a companion package this node no longer carries) or when the
// bridge stops without a successor.
func (rh *RuntimeHost) superviseAgyCompanion(ctx context.Context, c *agyCompanion, wake <-chan struct{}) (bool, error) {
	instance := c.instance
	dataDir := rh.dataDir
	rh.agy().mu.Lock()
	if rh.agy().instance != instance {
		rh.agy().hello = companionHello{}
	}
	rh.agy().instance, rh.agy().pid, rh.agy().bin, rh.agy().expected = instance, c.pid(), c.binPath(), ""
	stopHelloWait := rh.agy().hello.watch(ctx, rh, c.runner.Done())
	rh.agy().mu.Unlock()
	defer rh.clearAgyCompanion(instance)
	defer rh.agy().pkgDraining.Store(false)
	defer stopHelloWait()
	c.supervise(dataDir, rh.dialPath())
	stale := agy.NewSocketWatch(c.currentSocket(), rh.dialPath(), c.pipeDiscovery, rh.usesPipeDiscovery())
	defer stale.Stop()
	proxySig := agyProxySignature(ctx)
	bin := c.bin // the file the companion runs; a different one later restarts it once idle (agyChange)
	rh.logger.Printf("agy runtime: running (pid %d, agy %s)", c.pid(), bin.Path)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		var wg sync.WaitGroup
		for _, out := range []io.Reader{c.runner.Stdout(), c.runner.Stderr()} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				logLines(out, func(line string) { rh.logger.Printf("agy runtime: %s", line) })
			}()
		}
		wg.Wait()
	}()
	exited := make(chan error, 1)
	go func() {
		<-c.runner.Done()
		stopHelloWait()
		if c.handedOff() {
			return // the next node process supervises it; nothing of it ends here
		}
		<-logged
		exited <- c.runner.Wait()
	}()
	stopChild := func() {
		stopHelloWait()
		c.stop(dataDir)
	}
	probe := time.NewTicker(agyBridgeProbeEvery)
	defer probe.Stop()
	var change agyChange
	var proxyChange agyProxyChange
	var pkgChange agyPackageChange
	// idleRestart restarts the companion once no turn is at work on it and no call waits on it: admissions are
	// suspended while it checks again, so no turn racing in is cut.
	samePeer := func(peer *runtimeConn) bool {
		if !c.slotAdopted {
			return true
		}
		current, _ := rh.agyPeers(instance)
		return current == peer && peer.listedSessions()
	}
	idleRestart := func(builtin *runtimeConn) bool {
		if builtin == nil {
			return true
		}
		if builtin.agyBusy() {
			return false
		}
		builtin.peer.SuspendCalls()
		if !samePeer(builtin) || builtin.agyBusy() {
			builtin.peer.ResumeCalls()
			return false
		}
		return true
	}
	tryPackageUpgrade := func(builtin *runtimeConn) bool {
		hash := builtinAgyPackageHash()
		if c.pkgHash == "" || hash == "" || c.pkgHash == hash {
			if pkgChange.Draining() {
				pkgChange.Reset()
				rh.agy().pkgDraining.Store(false)
			}
			return false
		}
		if c.slotAdopted && !builtin.listedSessions() {
			return false
		}
		if !samePeer(builtin) {
			return false
		}
		now := agyBridgeNow()
		if idleRestart(builtin) {
			waited := pkgChange.Waited(now)
			wasDraining := pkgChange.Draining()
			pkgChange.Reset()
			rh.agy().pkgDraining.Store(false)
			if wasDraining {
				rh.logger.Printf("agy runtime: companion package %.12s replaced by %.12s after draining %s; restarting", c.pkgHash, hash, waited.Round(time.Millisecond))
			} else {
				rh.logger.Printf("agy runtime: companion package %.12s replaced by %.12s; restarting", c.pkgHash, hash)
			}
			stopChild()
			return true
		}
		if !samePeer(builtin) {
			return false
		}
		waited := pkgChange.ObserveBusy(c.pkgHash, hash, now)
		if pkgChange.LimitReached(now, agyBridgeDrainMax) {
			pkgChange.Reset()
			rh.agy().pkgDraining.Store(false)
			if builtin != nil && builtin.peer != nil {
				builtin.peer.SuspendCalls()
			}
			rh.logger.Printf("agy runtime: companion package %.12s replaced by %.12s; drain limit (%s) reached after %s while sessions remain active; restarting", c.pkgHash, hash, agyBridgeDrainMax.Round(time.Millisecond), waited.Round(time.Millisecond))
			stopChild()
			return true
		}
		rh.agy().pkgDraining.Store(true)
		pkgChange.LogWait(rh.logger, now, agyBridgeDrainMax, agyBridgeWaitLogEvery)
		return false
	}
	for {
		if builtin, external := rh.agyPeers(instance); external {
			rh.logger.Printf("agy runtime: yielding to external agy runtime")
			stopChild()
			return true, nil
		} else if builtin != nil && builtin.quarantined() {
			rh.logger.Printf("agy runtime: liveness quarantined (pid %d); restarting companion", c.pid())
			stopChild()
			return false, errors.New("agy companion liveness quarantined")
		} else if (builtin != nil || rh.agyHelloReceived(instance)) && stale.Connected() {
			c.updateSocket(rh.dialPath())
		}
		select {
		case err := <-exited:
			liveCompanions.Delete(c.runner.Conv())
			retireRunnerRecord(dataDir, c.runner.Conv()) // it ended here: nothing left for a next node to take over
			return false, err
		case <-wake:
			if pkgChange.Draining() {
				builtin, external := rh.agyPeers(instance)
				if !external && (builtin == nil || !builtin.quarantined()) && tryPackageUpgrade(builtin) {
					return true, nil
				}
			}
		case <-stale.Timer():
			if builtin, _ := rh.agyPeers(instance); builtin != nil || rh.agyHelloReceived(instance) {
				if stale.Connected() {
					c.updateSocket(rh.dialPath())
				}
				continue
			}
			rh.logger.Printf("agy runtime: companion bound to %s did not connect to %s within %s; restarting", stale.Recorded(), rh.dialPath(), stale.Grace())
			stopChild()
			return true, nil
		case <-probe.C:
			if agyBridgeOnProbe != nil {
				agyBridgeOnProbe()
			}
			builtin, _ := rh.agyPeers(instance)
			if c.slotAdopted && !builtin.listedSessions() {
				continue
			}
			now := statAgy(findAgyExecutable())
			if change.See(bin, now) {
				if !samePeer(builtin) {
					continue
				}
				if builtin != nil && builtin.agyBusy() {
					if now.Path != "" && builtin.supportsBinaryUpdate() {
						cutCtx, cutCancel := context.WithTimeout(ctx, 5*time.Second)
						err := builtin.peer.Call(cutCtx, "runtime.binary_update", map[string]any{"path": now.Path}, nil)
						cutCancel()
						if err == nil {
							rh.logger.Printf("agy runtime: %s; switched companion live to new binary while active sessions finish", change.Describe(bin))
							bin = now
							change = agyChange{}
							c.updateBin(now)
							rh.agy().mu.Lock()
							if rh.agy().instance == instance {
								rh.agy().bin = now.Path
							}
							rh.agy().mu.Unlock()
							continue
						}
						rh.logger.Printf("agy runtime: live binary cutover failed (%v); restarting once idle", err)
					}
				}
				if !idleRestart(builtin) {
					if change.DrainSince.IsZero() {
						change.DrainSince = time.Now()
					}
					if samePeer(builtin) && agyBridgeDrainMax > 0 && time.Since(change.DrainSince) >= agyBridgeDrainMax {
						rh.logger.Printf("agy runtime: %s; drain limit (%s) reached while sessions remain active; restarting", change.Describe(bin), agyBridgeDrainMax)
						stopChild()
						return true, nil
					}
					change.LogWait(rh.logger, bin)
					continue
				}
				rh.logger.Printf("agy runtime: %s; restarting", change.Describe(bin))
				stopChild()
				return true, nil
			}
			if proxyChange.See(proxySig, agyProxySignature(ctx)) {
				if !samePeer(builtin) {
					continue
				}
				if !idleRestart(builtin) {
					if samePeer(builtin) {
						proxyChange.LogWait(rh.logger)
					}
					continue
				}
				rh.logger.Printf("agy runtime: system proxy changed; restarting")
				stopChild()
				return true, nil
			}
			if tryPackageUpgrade(builtin) {
				return true, nil
			}
		case <-ctx.Done():
			if armed, _, _ := runnerHandoverArmed(); armed || c.handedOff() || rh.releaseSlotAgy(c) {
				// A hot exit: the keeper hands it to the next node process with the runners (handOffCompanions), and
				// it runs on in its runner meanwhile.
				rh.logger.Printf("agy runtime: left running for the next node process (pid %d)", c.pid())
			} else {
				stopChild()
			}
			return false, ctx.Err()
		}
	}
}

// agyProxySignature reads only the OS proxy environment, never channel credentials or login-shell settings.
var agyProxySignature = func(ctx context.Context) string {
	env := withSystemProxyEnv(ctx, nil)
	sort.Strings(env)
	return strings.Join(env, "\n")
}

// agyProxyChange confirms a changed signature on two consecutive probes, including removal of a proxy.
type agyProxyChange = agy.ProxyChange

// agyBinary is an agy executable as a companion started on it. The stat/change
// state machines live in node/agentexec/agy (bridgewatch.go); these aliases keep
// the root call sites and white-box tests on their original names.
type agyBinary = agy.Binary

func statAgy(path string) agyBinary { return agy.StatBinary(path) }

// agyChange follows what the probes find in place of the companion's agy.
type agyChange = agy.Change

// agyPackageChange follows a built-in companion package mismatch while waiting to drain.
type agyPackageChange = agy.PackageChange

// maybeWakeAgyPackageDrain wakes the bridge supervisor immediately when a
// draining built-in companion reports no working sessions, avoiding a full
// probe interval where new work could arrive before replacement. Steady state
// (no active package drain) performs only an atomic load.
func (rh *RuntimeHost) maybeWakeAgyPackageDrain(h *runtimeConn) {
	if rh == nil || h == nil || !rh.agy().pkgDraining.Load() {
		return
	}
	if h.isDaemon() {
		return
	}
	inst := rh.builtinAgyInstance()
	if inst == "" {
		return
	}
	if builtin, _ := rh.agyPeers(inst); builtin != h {
		return
	}
	if h.agyWorking() {
		return
	}
	rh.wakeAgyBridge()
}

// builtinAgyPackageHash returns the hash of the node's built-in persona-antigravity-runtime package, or "" when none is loaded.
func builtinAgyPackageHash() string {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil || pkg == nil {
		return ""
	}
	return pkg.Hash
}

// localAgyAccount reports whether an external agy companion that said hello is, for model.run, the node's own local
// agy sign-in (#28936). model.run runs the node's own agy CLI over the node's agy directory and nothing through the
// runtime, so it may answer for that runtime's launcher only when the launcher is that same account on this computer
// (#12120: a runtime on another account or backend never runs on the local sign-in). All of these hold: the runtime's
// own process connected on this node's socket (not a daemon's link, a pipe or a relay, whose peer is not the runtime)
// as the node's user; it is the default agy runtime, not a custom runtime id (another agy directory or wrapper,
// docs/integrations/runtimes.md "Antigravity CLI") nor a remote-agent instance; it runs this node's own companion
// package; and the agy directory it declares (data_dir) is the node's.
func (rh *RuntimeHost) localAgyAccount(h *runtimeConn, hello runtimeHello) bool {
	if hello.Runtime != agyRuntimeID || hello.Caps.RemoteAgent || !filepath.IsAbs(hello.DataDir) {
		return false
	}
	h.mu.Lock()
	local := h.daemon == "" && h.pid > 0 && h.sameUser
	h.mu.Unlock()
	if !local {
		return false
	}
	if hash := builtinAgyPackageHash(); hash == "" || hello.CompanionHash != hash {
		return false
	}
	home := userHome()
	if n := rh.current(); n != nil {
		if dir, _, _ := n.runtimePaths(); dir != "" {
			home = dir
		}
	}
	return sameDir(hello.DataDir, agyDataRootIn(home))
}

// A missing hash identifies a legacy external companion; only compare when a built-in package is available.
func (rh *RuntimeHost) outdatedExternalAgy(hello runtimeHello) bool {
	builtinHash := builtinAgyPackageHash()
	if !runtimeextras.IsOutdatedExternalAgy(hello.CompanionHash, builtinHash) {
		return false
	}
	rh.logger.Printf("agy runtime: preempting outdated external companion (hash %s) with builtin %s", hello.CompanionHash, builtinHash)
	return true
}

// admit verifies the companion this node started, refuses an outdated external one (or only lets it fetch its update),
// and has any other external one take over. What it verified stays with the connection until its next hello.
func (b *agyBridge) admit(ctx context.Context, rh *RuntimeHost, h *runtimeConn, hello runtimeHello) (a companionAdmission, err error) {
	builtin := false
	a.registered = func() []string {
		if builtin {
			rh.noteAgyHello(hello.Instance)
		}
		local := !builtin && rh.localAgyAccount(h, hello)
		h.mu.Lock()
		h.builtinAgy, h.localAgy = builtin, local
		h.mu.Unlock()
		return nil
	}
	if h.isDaemon() || hello.Runtime != agyRuntimeID {
		return a, nil
	}
	instance := rh.builtinAgyInstance()
	builtin = instance != "" && hello.Instance == instance && h.startedAs(rh.builtinAgyPID())
	if builtin {
		a.replaces = func(old *runtimeConn, _ runtimeHello) bool {
			old.mu.Lock()
			previous := old.hello
			old.mu.Unlock()
			return previous.Instance != instance && !old.isDaemon() && rh.outdatedExternalAgy(previous)
		}
		return a, nil
	}
	if rh.autoCompanions || instance != "" {
		if builtinHash := builtinAgyPackageHash(); runtimeextras.IsOutdatedExternalAgy(hello.CompanionHash, builtinHash) {
			if hello.Package != nil && runtimeextras.CanSelfUpdateExternalAgy(hello.Package.Name, hello.Package.Hash, builtinHash, agyPackage) && h.grantUpdateOnly(hello) {
				runtimeextras.LogRuntime(rh.logger.Printf, "update_only_accept", hello.Runtime, h.serial, hello.CompanionHash, nil)
				a.updateOnly = true
				return a, nil
			}
			runtimeextras.LogRuntime(rh.logger.Printf, "preempt_outdated", hello.Runtime, h.serial, hello.CompanionHash, nil)
			return a, &rpc.Error{Code: "runtime_conflict", Message: "outdated external agy companion; builtin takes precedence"}
		}
	}
	if instance != "" && hello.Instance != instance {
		a.replaces = replacesInstance(instance)
		err = a.takeOver(ctx, "agy", &b.takeover, func() (*runtimeConn, bool) { return rh.agyPeers(instance) }, cmp.Or(b.yieldGrace, agyYieldGrace), (*runtimeConn).waitAgyIdle)
		a.yielded = nil // it has the same runtime id: registering h ends it
	}
	return a, err
}

// builtinCompanionLocked is the one word on whether h is the companion this node started, on which a guest's isolation,
// an Inbox conversation and model.run rest: admit verified it, for this runtime id and on the socket. Callers hold h.mu.
func (h *runtimeConn) builtinCompanionLocked() bool {
	return h != nil && h.builtinAgy && h.daemon == "" && h.hello.Runtime == agyRuntimeID
}

// grantUpdateOnly lets a connection that is not registered yet fetch the update of hello's package.
func (h *runtimeConn) grantUpdateOnly(hello runtimeHello) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready {
		return false
	}
	h.updateOnly, h.updatePackage, h.updateRuntime = true, hello.Package.Name, hello.Runtime
	return true
}

func (b *agyBridge) joined(rh *RuntimeHost, h *runtimeConn, hello runtimeHello) {
	b.left(rh, h)
	if r, ok := rh.current().(interface{ rememberAgyRoot(string) }); ok && !h.isDaemon() && !hello.Caps.RemoteAgent && hello.DataDir != "" && h.agent() == agyAgent {
		r.rememberAgyRoot(hello.DataDir)
	}
}

func (b *agyBridge) left(rh *RuntimeHost, h *runtimeConn) bool {
	if h.id() != agyRuntimeID {
		return false
	}
	rh.wakeAgyBridge()
	return true
}

func (rh *RuntimeHost) agyPeers(instance string) (builtin *runtimeConn, external bool) {
	rh.reg.mu.Lock()
	defer rh.reg.mu.Unlock()
	for _, conn := range rh.reg.conns {
		select {
		case <-conn.peer.Done():
			continue
		default:
		}
		conn.mu.Lock()
		ready, hello := conn.ready, conn.hello
		conn.mu.Unlock()
		if ready && hello.Runtime == agyRuntimeID {
			if instance == "" || hello.Instance != instance {
				if !conn.isDaemon() && rh.outdatedExternalAgy(hello) {
					conn.mu.Lock()
					conn.ready = false
					drop := conn.drop
					conn.mu.Unlock()
					conn.peer.Close(errors.New("outdated external agy companion"))
					if drop != nil {
						drop()
					}
					continue
				}
				external = true
			} else if builtin == nil || conn.serial > builtin.serial {
				builtin = conn
			}
		}
	}
	return builtin, external
}

// waitAgyIdle waits until no call to the companion is pending and agyWorking is false, the companion's connection
// ends, or ctx does: the external-runtime handoff bounds it by its yield grace, so background work that runs longer is
// cut then, as a long turn is.
func (h *runtimeConn) waitAgyIdle(ctx context.Context) {
	if h.peer.WaitPending(ctx) != nil {
		return
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for h.agyWorking() {
		select {
		case <-ctx.Done():
			return
		case <-h.peer.Done():
			return
		case <-tick.C:
		}
	}
}

// agyBusy: the companion has a session at work, or the node waits on a call to it (a start, a check), without waiting.
func (h *runtimeConn) agyBusy() bool {
	return h.peer.Pending() > 0 || h.agyWorking()
}

// agyWorking: one of the companion's sessions has a turn in flight, or its turn ended while finite background work it
// started still runs in the companion's `agy acp` (agyFiniteBackground, #17200): stopping the companion now would cut
// either one.
func (h *runtimeConn) agyWorking() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return panebind.CompanionWorking(h.sessions)
}
