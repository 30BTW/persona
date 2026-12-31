package localext

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	externalAdapterConfigEnv   = "PERSONA_LAUNCHER_ADAPTER_CONFIG"
	externalAdapterStdoutLimit = 1 << 20
	externalAdapterStderrLimit = 8 << 10
	externalAdapterTimeout     = 5 * time.Second
	externalAdapterTTL         = time.Minute
	externalAdapterRetryMin    = 5 * time.Second
	externalAdapterRetryMax    = time.Minute
	externalAdapterPipeGrace   = 100 * time.Millisecond
	externalAdapterGroupSweep  = time.Second
)

// A registration is read once, from the node's startup environment, never from the hub.
// Its executable paths and fixed arguments remain local even when its inventory is advertised.
type externalAdapterConfig struct {
	Version       int      `json:"version"`
	ID            string   `json:"id"`
	Command       []string `json:"command"`
	NativeProgram string   `json:"native_program"`
}

type externalAdapterRefresh struct {
	done       chan struct{}
	cancel     context.CancelFunc
	waiters    int
	background bool
	err        error // published by closing done
}

// ExternalAdapters is the machine-local launcher adapter registration and its cached inventory. A nil one is a
// computer without a registration.
type ExternalAdapters struct {
	config externalAdapterConfig
	dir    string
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	targets  []proto.ExternalTarget // immutable until replaced, only read under mu
	byName   map[string]int
	at       time.Time
	lastErr  error
	failures uint
	nextTry  time.Time
	flight   *externalAdapterRefresh
	closed   bool
	onChange func()
	workers  sync.WaitGroup
	now      func() time.Time
	timeout  time.Duration
	ttl      time.Duration
}

// LoadExternalAdapters has no discovery fallback. In particular, a disabled adapter
// neither opens a file nor looks for an executable on PATH.
func LoadExternalAdapters() (*ExternalAdapters, error) {
	name := os.Getenv(externalAdapterConfigEnv)
	if name == "" {
		return nil, nil
	}
	if !externalAdapterPlatformSupported() {
		return nil, ExternalAdapterFailure("adapter_platform_unsupported")
	}
	data, canonical, err := readExternalAdapterConfig(name)
	if err != nil {
		return nil, err
	}
	var config externalAdapterConfig
	if err := DecodeExternalAdapterJSON(data, &config); err != nil || config.Version != 1 ||
		!ExternalAdapterToken(config.ID, 64, "_-.") || len(config.Command) == 0 || len(config.Command) > 32 {
		return nil, ExternalAdapterFailure("adapter_config_conflict")
	}
	if err := externalAdapterPaths(&config, true); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &ExternalAdapters{
		config: config, dir: filepath.Dir(canonical), ctx: ctx, cancel: cancel,
		byName: make(map[string]int), now: time.Now, timeout: externalAdapterTimeout, ttl: externalAdapterTTL,
	}, nil
}

// readExternalAdapterConfig reads a trusted file through its opened descriptor and rejects changes during the read.
func readExternalAdapterConfig(name string) ([]byte, string, error) {
	f, canonical, err := OpenTrustedConfig(name)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || before.Size() > ExternalAdapterConfigLimit {
		return nil, "", ExternalAdapterFailure("adapter_config_conflict")
	}
	data, err := io.ReadAll(io.LimitReader(f, ExternalAdapterConfigLimit+1))
	if err != nil || len(data) > ExternalAdapterConfigLimit {
		return nil, "", ExternalAdapterFailure("adapter_config_conflict")
	}
	after, err := f.Stat()
	if err != nil || before.Size() != after.Size() || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
		return nil, "", ExternalAdapterFailure("adapter_config_conflict")
	}
	return data, canonical, nil
}

// SetOnChange installs a nonblocking directory notification. It is called without mu held,
// after a changed snapshot (including a failure's stale status) has been published.
func (r *ExternalAdapters) SetOnChange(fn func()) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.onChange = fn
	r.mu.Unlock()
}

// Close cancels and joins inventory work. Commands returned by Command belong to their
// caller, which owns native initialization, the process lifetime and session-scope checks.
func (r *ExternalAdapters) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	r.cancel()
	r.mu.Unlock()
	r.workers.Wait()
}

// Launchers lists the advertised targets. A failed first load is an error, not a successful empty directory; a warm
// read without refresh returns the cached entries at once, stale ones too, while a background load renews them.
func (r *ExternalAdapters) Launchers(ctx context.Context, refresh bool) ([]proto.Launcher, error) {
	if r == nil {
		return nil, nil
	}
	r.mu.Lock()
	cold := r.at.IsZero()
	r.mu.Unlock()
	if err := r.refresh(ctx, refresh || cold); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.launchersLocked(r.now()), nil
}

func (r *ExternalAdapters) launchersLocked(now time.Time) []proto.Launcher {
	out := make([]proto.Launcher, 0, len(r.targets))
	for _, target := range r.targets {
		external := r.externalLocked(target, now)
		out = append(out, proto.Launcher{
			Name: proto.ExternalLauncherName(r.config.ID, target.ID), Source: proto.ExternalLauncherSource,
			Agent: "claude", External: &external,
			Assistant: target.Engine == "claude-code" && slices.Contains(target.Capabilities.Contexts, "main-chat") &&
				slices.Contains(target.Capabilities.Runtimes, "cli") && slices.Contains(target.Capabilities.Platforms, "posix"),
		})
	}
	return out
}

func (r *ExternalAdapters) externalLocked(target proto.ExternalTarget, now time.Time) proto.ExternalLauncher {
	return proto.ExternalLauncher{
		AdapterID: r.config.ID, ExternalTarget: CloneExternalTarget(target),
		Stale: r.closed || r.lastErr != nil || r.at.IsZero() || !now.Before(r.at.Add(r.ttl)),
	}
}

// Lookup uses the reserved identity, not a display name or any other launcher's source.
func (r *ExternalAdapters) Lookup(name string) (proto.ExternalLauncher, bool) {
	if r == nil {
		return proto.ExternalLauncher{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := r.byName[name]
	if !ok {
		return proto.ExternalLauncher{}, false
	}
	return r.externalLocked(r.targets[i], r.now()), true
}

// Target resolves only a reserved identity of this registration. A cold miss, or an explicit refresh, joins one bounded
// inventory load; the exact local adapter and target identity are still checked after the load.
func (r *ExternalAdapters) Target(ctx context.Context, name string, refresh bool) (proto.ExternalLauncher, error) {
	target, ok := r.Lookup(name)
	if refresh || !ok {
		if err := r.refresh(ctx, true); err != nil {
			return proto.ExternalLauncher{}, err
		}
		target, ok = r.Lookup(name)
	}
	if !ok || target.AdapterID != r.config.ID || proto.ExternalLauncherName(target.AdapterID, target.ID) != name {
		return proto.ExternalLauncher{}, ExternalAdapterFailure("adapter_target_not_found")
	}
	return target, nil
}

// Models lists one target's models. A failed explicit refresh is an error; otherwise the cached models answer.
func (r *ExternalAdapters) Models(ctx context.Context, name string, refresh bool) (proto.LauncherModels, error) {
	if r == nil {
		return proto.LauncherModels{}, ExternalAdapterFailure("adapter_target_not_found")
	}
	if err := r.refresh(ctx, refresh); err != nil && refresh {
		return proto.LauncherModels{}, err
	}
	target, ok := r.Lookup(name)
	if !ok {
		return proto.LauncherModels{}, ExternalAdapterFailure("adapter_target_not_found")
	}
	return proto.LauncherModels{Agent: "claude", Models: target.Models}, nil
}

// Command only prepares a new process. A saved binding must still match the local
// registration and latest revision; it is never silently upgraded to a new target.
func (r *ExternalAdapters) Command(name string, binding *proto.ExternalExecution, model, cwd string, args, env []string) (*exec.Cmd, error) {
	if r == nil || !externalAdapterPlatformSupported() {
		return nil, ExternalAdapterFailure("adapter_unavailable")
	}
	if binding == nil || binding.Scope != proto.ExternalMainChatScope || binding.SessionID == "" {
		return nil, ExternalAdapterFailure("adapter_purpose_unsupported")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := r.byName[name]
	if !ok {
		return nil, ExternalAdapterFailure("adapter_target_not_found")
	}
	target := r.externalLocked(r.targets[i], r.now())
	if binding.AdapterID != r.config.ID || binding.TargetID != target.ID ||
		name != proto.ExternalLauncherName(binding.AdapterID, binding.TargetID) {
		return nil, ExternalAdapterFailure("adapter_target_not_found")
	}
	if binding.Revision != target.Revision {
		return nil, ExternalAdapterFailure("adapter_revision_mismatch")
	}
	if target.Stale {
		return nil, ExternalAdapterFailure("adapter_unavailable")
	}
	if target.UnavailableCode != "" {
		return nil, ExternalAdapterFailure(target.UnavailableCode)
	}
	if target.CredentialState == "missing" {
		return nil, ExternalAdapterFailure("adapter_credentials_missing")
	}
	if !slices.ContainsFunc(target.Models, func(m proto.AgentModel) bool { return m.ID == model }) {
		return nil, ExternalAdapterFailure("adapter_model_not_found")
	}
	config := r.config
	if err := externalAdapterPaths(&config, false); err != nil {
		return nil, err
	}
	argv := append(slices.Clone(config.Command[1:]), "exec", "--protocol", "1", "--context", "main-chat",
		"--runtime", "cli", "--target", target.ID, "--model", model, "--revision", binding.Revision,
		"--native-program", config.NativeProgram, "--")
	argv = append(argv, args...)
	cmd := exec.Command(config.Command[0], argv...)
	cmd.Dir, cmd.Env = cwd, slices.Clone(env)
	return cmd, nil
}

// refresh is a single flight with stale-while-revalidate reads and bounded failure
// backoff. Explicit refresh bypasses TTL/backoff but still joins an existing flight.
// A canceled sole waiter cancels and joins its process; background work belongs to Close.
func (r *ExternalAdapters) refresh(ctx context.Context, wait bool) error {
	if err := ctx.Err(); err != nil {
		return externalAdapterContextError(err)
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ExternalAdapterFailure("adapter_unavailable")
	}
	now := r.now()
	if !wait && r.lastErr == nil && !r.at.IsZero() && now.Before(r.at.Add(r.ttl)) {
		r.mu.Unlock()
		return nil
	}
	f := r.flight
	if f == nil {
		if !wait && now.Before(r.nextTry) {
			err := r.lastErr
			r.mu.Unlock()
			return err
		}
		fctx, cancel := context.WithCancel(r.ctx)
		f = &externalAdapterRefresh{done: make(chan struct{}), cancel: cancel}
		r.flight = f
		r.workers.Add(1)
		go r.readInventory(fctx, f)
	}
	if wait {
		f.waiters++
	} else {
		f.background = true
	}
	r.mu.Unlock()
	if !wait {
		return nil
	}
	var err error
	select {
	case <-f.done:
		err = f.err
	case <-ctx.Done():
		err = externalAdapterContextError(ctx.Err())
	}
	r.mu.Lock()
	f.waiters--
	join := r.flight == f && f.waiters == 0 && !f.background
	if join {
		f.cancel()
	}
	r.mu.Unlock()
	if join {
		<-f.done
	}
	return err
}

func (r *ExternalAdapters) readInventory(ctx context.Context, f *externalAdapterRefresh) {
	defer r.workers.Done()
	defer f.cancel()
	targets, err := r.inventory(ctx)
	r.mu.Lock()
	now := r.now()
	before := r.launchersLocked(now)
	if err == nil {
		r.targets, r.byName = targets, make(map[string]int, len(targets))
		for i, t := range targets {
			r.byName[proto.ExternalLauncherName(r.config.ID, t.ID)] = i
		}
		r.at, r.lastErr, r.failures, r.nextTry = now, nil, 0, time.Time{}
	} else {
		r.lastErr = err
		r.failures++
		delay := min(externalAdapterRetryMin*time.Duration(1<<min(r.failures-1, 4)), externalAdapterRetryMax)
		r.nextTry = now.Add(delay)
	}
	changed := !reflect.DeepEqual(before, r.launchersLocked(now))
	fn := r.onChange
	if !changed || r.closed {
		fn = nil
	}
	f.err = err
	r.flight = nil
	close(f.done)
	r.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (r *ExternalAdapters) inventory(parent context.Context) ([]proto.ExternalTarget, error) {
	config := r.config
	if err := externalAdapterPaths(&config, false); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, r.timeout)
	defer cancel()
	args := append(slices.Clone(config.Command[1:]), "inventory", "--protocol", "1", "--offline")
	cmd := exec.CommandContext(ctx, config.Command[0], args...)
	cmd.Dir = r.dir
	cmd.SysProcAttr = osproc.GroupAttr()
	cmd.Cancel = func() error { return osproc.StopGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = externalAdapterPipeGrace
	stdout := &externalAdapterBuffer{limit: externalAdapterStdoutLimit, cancel: cancel}
	stderr := &externalAdapterBuffer{limit: externalAdapterStderrLimit}
	defer func() { clear(stderr.data) }()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// nil Stdin is the null device: inventory never consumes the conversation's input.
	if err := cmd.Start(); err != nil {
		return nil, externalAdapterContextError(ctx.Err())
	}
	err := cmd.Wait()
	// A successful parent must not leave a child holding its output or other resources.
	if !osproc.SweepGroup(cmd.Process.Pid, externalAdapterGroupSweep) {
		return nil, ExternalAdapterFailure("adapter_unavailable")
	}
	if stdout.overflow {
		return nil, ExternalAdapterFailure("adapter_inventory_invalid")
	}
	if ctx.Err() != nil {
		return nil, externalAdapterContextError(ctx.Err())
	}
	if err != nil {
		return nil, ExternalAdapterFailure("adapter_unavailable")
	}
	var inventory proto.ExternalInventory
	if DecodeExternalAdapterJSON(stdout.data, &inventory) != nil {
		return nil, ExternalAdapterFailure("adapter_inventory_invalid")
	}
	if inventory.Protocol != proto.ExternalAdapterProtocol {
		return nil, ExternalAdapterFailure("adapter_protocol_unsupported")
	}
	if err := ValidateExternalInventory(&inventory); err != nil {
		return nil, err
	}
	return inventory.Targets, nil
}

// externalAdapterBuffer drains both pipes without retaining unbounded output. Stderr is
// deliberately never made part of a returned error, log, or public advertisement.
type externalAdapterBuffer struct {
	data     []byte
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (b *externalAdapterBuffer) Write(p []byte) (int, error) {
	n := len(p)
	keep := min(n, b.limit-len(b.data))
	b.data = append(b.data, p[:keep]...)
	if keep < n && !b.overflow {
		b.overflow = true
		if b.cancel != nil {
			b.cancel()
		}
	}
	return n, nil
}

func externalAdapterContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ExternalAdapterFailure("adapter_timeout")
	}
	return ExternalAdapterFailure("adapter_unavailable")
}

// Paths are canonicalized once and rechecked before each process is prepared. A later
// symlink replacement cannot redirect an already loaded registration to a different path.
func externalAdapterPaths(config *externalAdapterConfig, normalize bool) error {
	check := func(path string, executable bool) (string, error) {
		canonical, err := externalAdapterTrustedPath(path, executable, true)
		if err != nil || (!normalize && path != canonical) {
			return "", ExternalAdapterFailure("adapter_config_conflict")
		}
		return canonical, nil
	}
	// Clone before normalizing: the registry's argv is immutable and shared by readers.
	config.Command = slices.Clone(config.Command)
	var err error
	config.NativeProgram, err = check(config.NativeProgram, true)
	if err != nil {
		return err
	}
	for i, arg := range config.Command {
		if arg == "" || len(arg) > 4096 || strings.ContainsFunc(arg, unicode.IsControl) || !utf8.ValidString(arg) {
			return ExternalAdapterFailure("adapter_config_conflict")
		}
		if i == 0 || filepath.IsAbs(arg) {
			config.Command[i], err = check(arg, i == 0)
			if err != nil {
				return err
			}
		} else if strings.ContainsAny(arg, `/\`) { // a script must be absolute, not relative to the node's cwd
			return ExternalAdapterFailure("adapter_config_conflict")
		}
	}
	return nil
}
