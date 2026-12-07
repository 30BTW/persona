package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// ownedRunners holds the conversations whose runner this node process launched or adopted and has not finished with: from
// prepareRunnerProcess (or a runtime's restore after a handover) until the runner's cleanup (its gate socket closed, or handed to the next
// process). Reclaim never touches one of these.
var ownedRunners sync.Map // conversation id -> struct{}

type assistantCacheProxy interface {
	BaseURL() string
	Input()
	Confirm(string)
	Forget()
	Close()
	CloseListener()
	Discarded() bool
	Tripped() bool
	Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool)
}

// runnerInputs is the last input sequence each runner-hosted conversation's runner wrote to its CLI, as far as this
// process knows: runnerProcess.Write numbers each input one above it, and the runner writes a sequence at most once,
// so an input a handover or a rollback replays never reaches the CLI twice. A node that takes a session over restores
// it from the handover's cursor and the runner's own watermark (runnerRuntime.restore).
var runnerInputs = handover.NewInSeqTracker()

// runnerProcess is the common stdio/wait/signal adapter for hosted runtimes. It has one event reader. A node process
// that ends for a hot update hands it over (handOff) instead of stopping it, and the next one takes it over through
// the handover state machine, re-dialing with the applied cursor (runner_handover.go).
type runnerProcess struct {
	conv           string               // the conversation it hosts ("" numbers no input)
	runtime        string               // what its child is (runnerRuntimes), recorded in the runner's metadata
	inputMu        sync.Mutex           // one input numbered and written at a time
	prepared       *noderunner.Prepared // nil for a runner taken over
	client         *noderunner.Client
	meta           runnerproto.Metadata
	ends           runnerproto.Endpoints
	childPID       int
	runnerPID      int
	streams        *runnerStreams
	stdout, stderr io.ReadCloser
	done           chan struct{}
	childDone      chan struct{}
	childOnce      sync.Once
	handedOff      atomic.Bool
	cacheDiscarded bool
	cacheTripped   bool
	onCacheTrip    func()
	mu             sync.Mutex
	err            error
	exitCode       int
	cleanup        func()
	retire         func() // removes its handover record once it ended here (runner_handover.go); nil for none
	cacheSeq       uint64
	cachePending   map[string]chan struct{}
}

func (r *runnerProcess) Write(b []byte) (int, error) {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()
	if r.conv == "" {
		if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Data: b}); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	conv := sessionhost.ConvID(r.conv)
	seq := runnerInputs.Written(conv) + 1
	if err := r.client.Send(runnerproto.Request{Type: runnerproto.RequestInput, Seq: seq, Data: b}); err != nil {
		return 0, err
	}
	runnerInputs.Restore(conv, seq)
	return len(b), nil
}
func (r *runnerProcess) Close() error { return r.signal(false) }
func (r *runnerProcess) signal(force bool) error {
	signal := "term"
	if force {
		signal = "kill"
	}
	return r.client.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: signal})
}
func (r *runnerProcess) wait() error { <-r.childDone; r.mu.Lock(); defer r.mu.Unlock(); return r.err }
func (r *runnerProcess) start(ctx context.Context, child runnerproto.Child) error {
	if child.Runtime == "" {
		child.Runtime = r.runtime
	}
	c, meta, err := r.prepared.Launch(ctx, child)
	if err != nil {
		return err
	}
	r.attach(c, meta, 0)
	return nil
}

// attach makes c the runner's control connection and reads its events, the first one after cursor base.
func (r *runnerProcess) attach(c *noderunner.Client, meta runnerproto.Metadata, base uint64) {
	r.client = c
	r.meta = meta
	r.childPID = meta.ChildPID
	r.runnerPID = meta.PID
	r.streams = newRunnerStreams(base)
	r.stdout, r.stderr = r.streams.reader(runnerStdout), r.streams.reader(runnerStderr)
	r.done = make(chan struct{})
	r.childDone = make(chan struct{})
	go func() {
		defer func() {
			if r.handedOff.Load() {
				// The runner, its CLI and its names belong to the next node process now: no exit, no stop, no cleanup
				// of anything but this process's own gate listener and ownership.
				_ = c.Close()
				r.cleanup()
				close(r.done)
				return
			}
			if r.conv != "" {
				// Before the cleanup frees the conversation for a new runner, whose inputs start again from 1.
				runnerInputs.Forget(sessionhost.ConvID(r.conv))
			}
			r.cleanup()
			r.streams.closeWrite()
			_ = c.Close()
			if r.prepared != nil {
				r.prepared.Wait()
			} else {
				noderunner.Settle(r.meta)
			}
			r.finishChild()
			if r.retire != nil {
				r.retire() // after finishChild: no record write of this runner follows (handoverCapable)
			}
			close(r.done)
		}()
		heartbeat := time.NewTicker(30 * time.Second)
		defer heartbeat.Stop()
		heartbeatDone := make(chan struct{})
		defer close(heartbeatDone)
		go func() {
			for {
				select {
				case <-heartbeat.C:
					_ = c.Send(runnerproto.Request{Type: runnerproto.RequestHeartbeat})
				case <-heartbeatDone:
					return
				}
			}
		}()
		for {
			event, err := c.Next()
			if r.handedOff.Load() {
				return
			}
			if err != nil {
				r.mu.Lock()
				if !r.childFinished() {
					r.err = err
				}
				r.mu.Unlock()
				return
			}
			switch event.Type {
			case runnerproto.EventCache:
				r.mu.Lock()
				ch := r.cachePending[event.Token]
				delete(r.cachePending, event.Token)
				r.cacheDiscarded = event.Discarded
				var onTrip func()
				if event.Tripped && !r.cacheTripped {
					r.cacheTripped = true
					onTrip = r.onCacheTrip
				}
				r.mu.Unlock()
				if ch != nil {
					close(ch)
				}
				if onTrip != nil {
					onTrip()
				}
			case runnerproto.EventOutput:
				stream := runnerStdout
				if event.Stream == "stderr" {
					stream = runnerStderr
				}
				if err = r.streams.hand(stream, event.Seq, append(event.Data, '\n')); err != nil {
					if !r.handedOff.Load() {
						_ = r.signal(true)
					}
					return
				}
			case runnerproto.EventExit:
				r.mu.Lock()
				r.exitCode = event.ExitCode
				if event.Message != "" {
					r.err = errors.New("runner child ended")
				}
				r.mu.Unlock()
				if r.endpoints().CacheBase == "" {
					return
				}
				r.finishChild()
				if r.retire != nil {
					r.retire() // only its cache goes on: nothing to hand over any more
				}
			// Keep reading cache acknowledgements after the CLI is released.
			case runnerproto.EventError:
				r.mu.Lock()
				r.err = errors.New("runner protocol failed")
				r.mu.Unlock()
				return
			}
		}
	}()
}

// handOff leaves the runner, its CLI and its journal running for the next node process and stops this one reading
// it: the control connection closes (the runner just loses its controller), whatever was read but not handed to the
// line readers is dropped (it stays in the runner's journal), and the readers get no end. It returns the applied
// cursor the next process re-dials with, and false when there is nothing to hand over: the CLI already ended, or the
// control connection is gone. The process ends right after (a hot update's exec); nothing of this runner is used again.
func (r *runnerProcess) handOff(within time.Duration) (uint64, bool) {
	if r.client == nil || r.childFinished() || r.handedOff.Swap(true) {
		return 0, false
	}
	select {
	case <-r.done:
		return 0, false // the event reader had already ended: the runner is gone or failed
	default:
	}
	deadline := time.Now().Add(within)
	_ = r.client.Close()
	timer := time.NewTimer(within)
	select {
	case <-r.done:
	case <-timer.C:
	}
	timer.Stop()
	r.streams.settle(deadline) // the readers finish the lines they hold, so those count as applied
	r.streams.halt()
	return r.streams.cursor(), true
}

// appliedCursor is how far this process applied the runner's output so far (runner_handover.go records it).
func (r *runnerProcess) appliedCursor() uint64 {
	if r.streams == nil {
		return 0
	}
	return r.streams.cursor()
}

type runnerCache struct {
	process *runnerProcess
	base    string
}

func (p *runnerCache) BaseURL() string { return p.base }
func (p *runnerCache) send(c runnerproto.CacheControl) {
	p.process.mu.Lock()
	client := p.process.client
	p.process.mu.Unlock()
	if client != nil {
		data, _ := json.Marshal(c)
		_ = client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Data: data})
	}
}
func (p *runnerCache) Input() { p.send(runnerproto.CacheControl{Action: "input"}) }
func (p *runnerCache) Confirm(id string) {
	p.send(runnerproto.CacheControl{Action: "confirm", Message: id})
}
func (p *runnerCache) Forget() {
	p.send(runnerproto.CacheControl{Action: "forget"})
}
func (p *runnerCache) Close() {
	if p.process.client == nil || p.process.handedOff.Load() {
		return
	}
	p.send(runnerproto.CacheControl{Action: "close"})
	select {
	case <-p.process.done:
	case <-time.After(10 * time.Second):
	}
}
func (p *runnerCache) CloseListener() { p.send(runnerproto.CacheControl{Action: "close-listener"}) }
func (p *runnerCache) Discarded() bool {
	p.process.mu.Lock()
	defer p.process.mu.Unlock()
	select {
	case <-p.process.done:
		return true
	default:
	}
	return p.process.cacheDiscarded
}
func (p *runnerCache) Tripped() bool {
	p.process.mu.Lock()
	defer p.process.mu.Unlock()
	return p.process.cacheTripped
}
func (p *runnerCache) Tick(ctx context.Context, now time.Time, policy *assistantwire.CacheKeepalive, idle bool) {
	r := p.process
	r.mu.Lock()
	if r.client == nil {
		r.mu.Unlock()
		return
	}
	r.cacheSeq++
	token := strconv.FormatUint(r.cacheSeq, 10)
	ch := make(chan struct{})
	if r.cachePending == nil {
		r.cachePending = map[string]chan struct{}{}
	}
	r.cachePending[token] = ch
	r.mu.Unlock()
	defer func() { r.mu.Lock(); delete(r.cachePending, token); r.mu.Unlock() }()
	data, _ := json.Marshal(runnerproto.CacheControl{Action: "tick", Now: now, Policy: policy, Idle: idle})
	if r.client.Send(runnerproto.Request{Type: runnerproto.RequestCache, Token: token, Data: data}) != nil {
		return
	}
	timer := time.NewTimer(2*time.Minute + 10*time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-r.done:
	case <-ctx.Done():
	case <-timer.C:
	}
}

// runnerPathsFit refuses a launch none of whose directories can hold conv's runner socket names
// (noderunner.CheckSocketPaths), in words the user can act on: the data folder's path is too long. It runs before
// anything binds a name, the gate socket included; that bind would only fail with "invalid argument".
func runnerPathsFit(dataDir, conv string) error {
	err := noderunner.CheckSocketPaths(dataDir, conv)
	if errors.Is(err, noderunner.ErrSocketPathTooLong) {
		return refusal("data_dir_too_long", i18n.Err("rpc-errors.data_dir_too_long", i18n.Args{"folder": dataDir}).Error(), map[string]any{"folder": dataDir})
	}
	return err
}

// prepareRunnerProcess launches a detached runner process and exchanges its
// bootstrap resources before the runtime command is started. Both Claude
// headless sessions (PR-4) and future hosted runtimes (PR-5) share this entry.
func (n *Node) prepareRunnerProcess(parent context.Context, id string, resources runnerproto.Resources, withGate bool) (*runnerProcess, error) {
	if err := runnerPathsFit(n.dir, id); err != nil {
		n.logf("runner conv=%s: %v", short(id), noderunner.CheckSocketPaths(n.dir, id))
		return nil, err
	}
	// One launch per conversation in this process at a time; whatever a runner of another node process left for the
	// conversation is reclaimed first, or its names would fail this launch (noderunner/reclaim.go).
	if _, taken := ownedRunners.LoadOrStore(id, struct{}{}); taken {
		return nil, errors.New("runner conversation still running")
	}
	release := func() { ownedRunners.Delete(id) }
	if r, err := noderunner.Reclaim(parent, n.dir, id); err != nil {
		release()
		return nil, err
	} else if r != noderunner.ReclaimNone {
		n.logf("runner conv=%s: reclaimed what an earlier node left (%s)", short(id), r)
	}
	cleanup := release
	if withGate {
		socket, closeGate, err := n.runnerGateSocket(id)
		if err != nil {
			release()
			return nil, err
		}
		resources.GateSocket = socket
		cleanup = func() { closeGate(); release() }
	}
	binary, err := os.Executable()
	if err != nil {
		cleanup()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	prepared, err := noderunner.Prepare(ctx, binary, n.dir, filepath.Join(n.dir, "logs"), id, resources)
	if err != nil {
		cleanup()
		return nil, err
	}
	dataDir := n.dir
	return &runnerProcess{conv: id, prepared: prepared, cleanup: cleanup, ends: prepared.Endpoints(), retire: func() { retireRunnerRecord(dataDir, id) }}, nil
}

// endpoints returns the local cache/gate addresses announced during bootstrap.
func (r *runnerProcess) endpoints() runnerproto.Endpoints {
	return r.ends
}

// abort tears down an unstarted runner preparation and its gate listener.
func (r *runnerProcess) abort() {
	if r.client != nil || r.prepared == nil {
		return
	}
	_ = r.prepared.Close()
	r.cleanup()
}

// exitStatus returns the hosted child's exit code after wait returns.
func (r *runnerProcess) exitStatus() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exitCode
}

func (n *Node) prepareClaudeRunner(parent context.Context, id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*runnerProcess, assistantCacheProxy, string, string, error) {
	if err := n.retireHostedCache(parent, id); err != nil {
		return nil, nil, "", "", err
	}
	resources, route, stamp, cacheOK := n.cacheWarmResources(id, launcher, cwd, settings, configPath, c, e, excluded)
	process, err := n.prepareRunnerProcess(parent, id, resources, true)
	if err != nil {
		return nil, nil, "", "", err
	}
	process.runtime = runnerRuntimeClaude
	if !cacheOK || process.endpoints().CacheBase == "" {
		return process, nil, "", "", nil
	}
	b := n.cacheWarmPool()
	process.onCacheTrip = func() {
		if b.tripCacheWarm(route, stamp) {
			n.logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, cacheWarmCooldown)
		}
	}
	upper, lower := addNoProxy(cacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return process, &runnerCache{process: process, base: process.endpoints().CacheBase}, upper, lower, nil
}

// Only local gate proxy bases are changed; credentials never enter runner resources.
func runnerGateEnv(env []string, base string, local string) []string {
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

func (r *runnerProcess) childFinished() bool {
	select {
	case <-r.childDone:
		return true
	default:
		return false
	}
}
func (r *runnerProcess) finishChild() {
	r.childOnce.Do(func() { r.streams.closeWrite(); close(r.childDone) })
}

func (n *Node) retireHostedCache(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pool := n.cacheWarmPool()
	pool.mu.Lock()
	entry := pool.entries[id]
	pool.mu.Unlock()
	if entry == nil {
		return nil
	}
	cache, ok := entry.proxy.(*runnerCache)
	if !ok {
		return nil
	}
	if !cache.process.childFinished() {
		return errors.New("runner conversation still running")
	}
	cache.send(runnerproto.CacheControl{Action: "close"})
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-cache.process.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("runner cache retirement timed out")
	}
	pool.mu.Lock()
	if pool.entries[id] == entry {
		delete(pool.entries, id)
	}
	pool.mu.Unlock()
	return nil
}

// reclaimRunnersWait bounds the resident node's startup sweep of runners (AdoptOrReclaimRunners, runner_handover.go):
// each one is given noderunner's own stop window, in parallel, and the sweep never holds up serving for longer than this.
var reclaimRunnersWait = 15 * time.Second
