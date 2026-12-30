package assistant

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Wave 12-2 write-boundary path spellings, sandbox prefixes and runtime
// profile decisions. Root keeps process/runtime lookup, environment mutation
// and the policy store; these functions own the pure assembly.

// W122BoundaryPathDeps supplies node paths and the launch policy roots.
type W122BoundaryPathDeps interface {
	W122BoundarySnapshot(ctx context.Context) W122BoundarySnapshot
	W122BoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string
	W122BoundaryHome() string
	W122BoundaryBin() string
	W122BoundaryDir() string
	W122BoundaryInvalid() bool
	W122BoundaryKnownAgyDirs() []string
	W122BoundaryMain(id string) (cwd string, main bool)
	W122BoundaryApprovalProc(ctx context.Context) *Process
	W122BoundaryProcess(session string) *Process
	W122BoundaryRuntimeConfinement(session string) string
	W122BoundaryRuntimeCaps(runtime any) (supported, agy, assistantEnv bool)
}

// W122BoundaryTarget resolves the conversation cwd and whether the write
// boundary applies directly (main conversation) or through a vouched hook.
func W122BoundaryTarget(d W122BoundaryPathDeps, ctx context.Context, session string) (cwd string, vouched, ok bool) {
	if cwd, main := d.W122BoundaryMain(session); main {
		return cwd, false, true
	} else if W122BoundaryProtectedHook(ctx) {
		return cwd, true, true
	}
	return "", false, false
}

// W122BoundaryConfinementKey builds the sandbox confinement key for a local
// process or a runtime-owned conversation.
func W122BoundaryConfinementKey(d W122BoundaryPathDeps, ctx context.Context, session, convCwd string) string {
	process := d.W122BoundaryApprovalProc(ctx)
	if process == nil {
		process = d.W122BoundaryProcess(session)
	}
	if process != nil {
		started := process.StartedWith() // the caller's roots are a list of its own
		policy, cwd := started.WritePolicy, started.Cwd
		return writeboundary.ConfinementKey(d.W122BoundaryHome(), !policy.IsZero(), policy.OSSandbox,
			d.W122BoundaryRoots(policy, cmp.Or(cwd, convCwd)))
	}
	return d.W122BoundaryRuntimeConfinement(session)
}

// W122BoundarySandboxPrefix builds the OS sandbox prefix for one engine's
// roots, failing closed on an invalid policy.
func W122BoundarySandboxPrefix(d W122BoundaryPathDeps, cfg proto.AssistantWriteBoundary, cwd string, engineRoots []string) ([]string, error) {
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if d.W122BoundaryInvalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.BuildSandboxPrefix(d.W122BoundaryBin(), d.W122BoundaryHome(),
		filepath.Join(cwd, ".persona-runtime-tmp"), d.W122BoundaryRoots(cfg, cwd), engineRoots)
}

// W122AgyWriteSandbox builds the Antigravity sandbox prefix.
func W122AgyWriteSandbox(d W122BoundaryPathDeps, cfg proto.AssistantWriteBoundary, cwd string) ([]string, error) {
	if !cfg.OSSandbox || cfg.IsZero() {
		return nil, nil
	}
	return W122BoundarySandboxPrefix(d, cfg, cwd, writeboundary.AgyEngineRoots(d.W122BoundaryKnownAgyDirs()))
}

// W122AgyReadonlySandbox builds the read-only sandbox prefix for an Agy channel.
func W122AgyReadonlySandbox(d W122BoundaryPathDeps, env map[string]string) ([]string, error) {
	return writeboundary.AgyReadonlySandboxPrefix(d.W122BoundaryBin(), d.W122BoundaryDir(), d.W122BoundaryHome(),
		d.W122BoundaryKnownAgyDirs(), writeboundary.AgyChannelExtraDirs(env))
}

// W122BoundaryRuntimeProfile assembles the runtime write profile for a main
// Antigravity conversation.
func W122BoundaryRuntimeProfile(d W122BoundaryPathDeps, ctx context.Context, runtime any, cwd string, main bool) (writeboundary.RuntimeProfile, error) {
	if !main {
		return writeboundary.RuntimeProfile{}, nil
	}
	snapshot := d.W122BoundarySnapshot(ctx)
	cfg := snapshot.Config()
	active := !cfg.IsZero()
	profile := writeboundary.NewRuntimeProfile(active, snapshot.Verified(), snapshot.Generation(), nil)
	if !active {
		return profile, nil
	}
	if runtime == nil {
		return profile, errors.New("main conversation write policy requires a connected runtime")
	}
	supported, agy, assistantEnv := d.W122BoundaryRuntimeCaps(runtime)
	if !agy || !assistantEnv || !supported {
		return profile, errors.New("main conversation write boundary requires a compatible local Antigravity runtime")
	}
	sandbox, err := W122AgyWriteSandbox(d, cfg, cwd)
	if err != nil {
		return profile, err
	}
	key := writeboundary.ConfinementKey(d.W122BoundaryHome(), true, cfg.OSSandbox && len(sandbox) > 0, d.W122BoundaryRoots(cfg, cwd))
	return writeboundary.NewRuntimeProfile(true, snapshot.Verified(), snapshot.Generation(), sandbox).WithConfinementKey(key), nil
}
