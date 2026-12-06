package node

import (
	"errors"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// A discovered home can be on an offline mount or waiting for a folder permission.
// The OS may leave its open pending indefinitely. Keep one scan per home and bound
// the number of blocked filesystem workers across connections.
var codexHomeScanSlots = make(chan struct{}, 16)

const (
	codexHomeScanWait = 100 * time.Millisecond
	codexHomeListWait = 300 * time.Millisecond
)

// Give a slow rollout scan of a large home time to finish while lists use the last completed snapshot.
// A filesystem block still makes the home unavailable within seconds (#21661).
const rolloutRefreshGrace = 15 * time.Second

type codexHomeRun struct {
	done    chan struct{}
	started time.Time
	ok      bool
	absent  bool
}

type codexHomeScan struct {
	run    *codexHomeRun
	fresh  time.Time
	ok     bool
	absent bool
	misses int
}

type codexHomeIndex struct {
	mu           sync.Mutex
	homes        map[string]*codexHomeScan
	probes       map[string]*codexHomeRun
	scanWait     time.Duration // 0 uses codexHomeScanWait
	listWait     time.Duration // 0 uses codexHomeListWait
	refreshGrace time.Duration // 0 uses rolloutRefreshGrace
}

func (i *codexHomeIndex) listBudget() time.Duration {
	if i == nil {
		return codexHomeListWait
	}
	i.mu.Lock()
	d := i.listWait
	i.mu.Unlock()
	if d > 0 {
		return d
	}
	return codexHomeListWait
}

func (n *Node) codexHomeListBudget() time.Duration {
	if n == nil || n.codices == nil {
		return codexHomeListWait
	}
	return n.codices.index.listBudget()
}

func (n *Node) codexAbsentBackoff(home string, misses int) time.Duration {
	// Recheck the default home quickly (e.g. before first Codex use); back off
	// remembered non-default absent homes so vanished temporary directories do not
	// churn scan slots every second.
	if sameDir(home, n.codexHome()) || misses <= 1 {
		return time.Second
	}
	switch misses {
	case 2:
		return 5 * time.Second
	case 3:
		return 15 * time.Second
	default:
		return 60 * time.Second
	}
}

// indexCodexHome registers both the rollouts and the App's sidebar threads (including
// threads without a rollout). Neither file source can hold up a different home.
func (n *Node) indexCodexHome(home string, deadline time.Time) bool {
	ok, _ := n.codexHomeStatus(home, deadline)
	return ok
}

// codexHomeStatus indexes home within deadline and reports whether it completed cleanly
// and whether the directory was absent (os.ErrNotExist).
func (n *Node) codexHomeStatus(home string, deadline time.Time) (ok, absent bool) {
	if n == nil || n.codices == nil {
		return true, false
	}
	return n.codices.index.scan(home, deadline, func(run *codexHomeRun, misses int) (time.Duration, bool, bool) {
		st, err := os.Stat(home)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return n.codexAbsentBackoff(home, misses+1), true, true
			}
			// Propagate permission, mount, or I/O failures as unavailable without caching a fresh failure.
			return 0, false, false
		}
		if !st.IsDir() {
			return 0, false, false
		}
		n.registerRollouts(home, run)
		n.registerCodexAppThreads(home, nil)
		// Warm session_index.jsonl inside the bounded worker so a stalled title read cannot stall session lists.
		threadTitle(home, "")
		return time.Second, true, false
	})
}

// codexHomeReadable reports whether home completed bounded indexing and exists on disk.
// Callers that open files or directories inside discovered Codex homes use this guard so a
// folder waiting on OS permission or an offline mount cannot stall RPCs or background sweeps.
func (n *Node) codexHomeReadable(home string, deadline time.Time) bool {
	ok, absent := n.codexHomeStatus(home, deadline)
	return ok && !absent
}

// A list can use a previously verified home while its rollout refresh is within the grace period.
// A confirmed absent home is a completed check (ok=true, absent=true). A live pane can still use its app-server.
// App DB reads, title reads and other index work still go through the bounded worker.
func (n *Node) codexListHomeStatus(home string, deadline time.Time, pass *codexListPass) (ok, absent bool) {
	if pass == nil || n == nil || n.codices == nil {
		return n.codexHomeStatus(home, deadline)
	}
	if pass.homeUnavailable(home) {
		return false, false
	}
	c := rolloutCacheFor(home)
	if refresh := c.refresh.Load(); refresh != nil {
		// A fresh index timestamp cannot clear a rollout refresh that has itself stalled.
		return pass.useRolloutRefresh(home, refresh), false
	}
	ok, absent = n.codexHomeStatus(home, deadline)
	if !ok {
		// The bounded call can start a rollout refresh itself and return while it is still running.
		ok = pass.useRolloutRefresh(home, c.refresh.Load())
	}
	return ok, absent
}

func (i *codexHomeIndex) canUseRolloutSnapshot(home string, refresh *rolloutRefresh) bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	grace := i.refreshGrace
	if grace <= 0 {
		grace = rolloutRefreshGrace
	}
	now := time.Now()
	s := i.homes[home]
	if now.Sub(refresh.started) >= grace || s == nil || !s.ok || s.absent || i.probes[home] != nil {
		return false
	}
	if s.run == nil {
		return now.Before(s.fresh)
	}
	if s.run == refresh.indexRun {
		// The index is doing this rollout work. Its caller's wait may be over while the snapshot is still usable.
		return true
	}
	wait := i.scanWait
	if wait <= 0 {
		wait = codexHomeScanWait
	}
	return now.Sub(s.run.started) < wait
}

// codexHomeStalled reports whether home already has a scan or probe that overran its wait
// budget and has not completed yet.
func (n *Node) codexHomeStalled(home string) bool {
	if n == nil || n.codices == nil || home == "" {
		return false
	}
	return n.codices.index.stalled(home)
}

// codexHomeKnownAbsent reports whether a fresh bounded scan already confirmed home does not exist.
func (n *Node) codexHomeKnownAbsent(home string) bool {
	if n == nil || n.codices == nil || home == "" {
		return false
	}
	i := &n.codices.index
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	return s != nil && s.ok && s.absent && time.Now().Before(s.fresh)
}

// codexHomeOf returns the registered home for id, falling back to the node's default Codex home.
func (n *Node) codexHomeOf(id string) string {
	if src, ok := n.codexSource(id); ok && src.home != "" {
		return src.home
	}
	return n.codexHome()
}

// A live pane is decorated before the history rows, sometimes between host refreshes.
// Do not re-enter a filesystem read that is stalled or held by an unverified reader.
// A rollout refresh within the grace period defers pane decoration without making history unavailable.
func (n *Node) liveCodexHomeReady(id string, deadline time.Time, pass *codexListPass) bool {
	src, ok := n.codexSource(id)
	if !ok {
		// A pane can already have its own transcript before its home is in
		// the Codex registry. The normal transcript lookup revalidates that
		// path; it needs no inferred home or new public identity here.
		n.mu.Lock()
		path := n.paths[id]
		n.mu.Unlock()
		return path != ""
	}
	if pass.homeUnavailable(src.home) {
		return false
	}
	c := rolloutCacheFor(src.home)
	busy := func() bool {
		if !pass.useRolloutRefresh(src.home, c.refresh.Load()) {
			pass.markHomeUnavailable(src.home)
		}
		return false
	}
	if !c.mu.TryLock() {
		return busy()
	}
	fresh := src.path != "" && time.Since(c.at) < rolloutScanInterval
	c.mu.Unlock()
	if fresh {
		return true // the pane lookup just read this home; unrelated history work cannot take its slot
	}
	if ok, _ := n.codexListHomeStatus(src.home, deadline, pass); !ok {
		pass.markHomeUnavailable(src.home)
		return false
	}
	if !c.mu.TryLock() {
		return busy()
	}
	c.mu.Unlock()
	return true
}

// firstMessageRollouts reads the completed index. A start polls until its first
// message appears, so it can pass a busy home and check again on the next look.
func (n *Node) firstMessageRollouts(home string, deadline time.Time) []codexRollout {
	if n.codices == nil {
		return rollouts(home)
	}
	c := rolloutCacheFor(home)
	if !c.mu.TryLock() {
		return nil
	}
	if c.completed != nil && time.Since(c.at) < rolloutScanInterval {
		list := c.completed.rollouts
		c.mu.Unlock()
		return list
	}
	c.mu.Unlock()
	// The rollout cache may have been invalidated since the last catalog check.
	// Reusing an older, incomplete list could turn two candidate threads into one.
	i := &n.codices.index
	i.mu.Lock()
	if s := i.homes[home]; s != nil && s.run == nil {
		s.fresh = time.Time{}
	}
	i.mu.Unlock()
	if !n.indexCodexHome(home, deadline) {
		return nil
	}
	if !c.mu.TryLock() {
		return nil
	}
	defer c.mu.Unlock()
	if c.completed == nil {
		return nil
	}
	return c.completed.rollouts
}

// available waits only for the first short look. Once a scan overruns its budget,
// later lists pass it immediately. A completed scan is used by the next list.
func (i *codexHomeIndex) available(home string, deadline time.Time, scan func() (time.Duration, bool)) bool {
	ok, _ := i.scan(home, deadline, func(*codexHomeRun, int) (time.Duration, bool, bool) {
		freshFor, ok := scan()
		return freshFor, ok, false
	})
	return ok
}

func (i *codexHomeIndex) scan(home string, deadline time.Time, fn func(*codexHomeRun, int) (time.Duration, bool, bool)) (ok, absent bool) {
	i.mu.Lock()
	if i.homes == nil {
		i.homes = make(map[string]*codexHomeScan)
	}
	s := i.homes[home]
	if s == nil {
		s = &codexHomeScan{}
		i.homes[home] = s
	}
	now := time.Now()
	if p := i.probes[home]; p != nil {
		i.mu.Unlock()
		return false, false
	}
	if now.Before(s.fresh) {
		ok, absent := s.ok, s.absent
		i.mu.Unlock()
		return ok, absent
	}
	if s.run == nil {
		select {
		case codexHomeScanSlots <- struct{}{}:
		default:
			i.mu.Unlock()
			return false, false
		}
		prevMisses := s.misses
		run := &codexHomeRun{done: make(chan struct{}), started: now}
		s.run = run
		go func() {
			defer func() { <-codexHomeScanSlots }()
			freshFor, ok, absent := fn(run, prevMisses)
			run.ok = ok
			run.absent = absent
			i.mu.Lock()
			if ok && freshFor > 0 {
				if absent {
					s.misses = prevMisses + 1
				} else {
					s.misses = 0
				}
				s.fresh = time.Now().Add(freshFor)
			} else {
				// Never cache failed scans as fresh: a transient error must recover on the next bounded scan.
				s.fresh = time.Time{}
				s.misses = 0
			}
			s.ok = ok
			s.absent = absent
			if s.run == run {
				s.run = nil
			}
			close(run.done)
			i.mu.Unlock()
		}()
	}
	run := s.run
	scanWait := i.scanWait
	i.mu.Unlock()
	if scanWait <= 0 {
		scanWait = codexHomeScanWait
	}
	if !waitCodexScanWithin(run.done, run.started, deadline, scanWait) {
		return false, false
	}
	return run.ok, run.absent
}

func (i *codexHomeIndex) stalled(home string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	scanWait := i.scanWait
	if scanWait <= 0 {
		scanWait = codexHomeScanWait
	}
	now := time.Now()
	if s := i.homes[home]; s != nil && s.run != nil && now.Sub(s.run.started) >= scanWait {
		return true
	}
	if p := i.probes[home]; p != nil && now.Sub(p.started) >= scanWait {
		return true
	}
	return false
}

// probe runs one read-only filesystem probe for home inside the shared bounded worker pool
// without mutating the Codex thread registry. If a previous scan or probe for home is already
// blocked, probe returns immediately so callers never accumulate stuck workers per home.
func (i *codexHomeIndex) probe(home string, deadline time.Time, fn func() []string) ([]string, bool) {
	i.mu.Lock()
	scanWait := i.scanWait
	if scanWait <= 0 {
		scanWait = codexHomeScanWait
	}
	if s := i.homes[home]; s != nil && s.run != nil {
		run := s.run
		i.mu.Unlock()
		if !waitCodexScanWithin(run.done, run.started, deadline, scanWait) || !run.ok {
			return nil, false
		}
		i.mu.Lock()
	}
	if i.probes == nil {
		i.probes = make(map[string]*codexHomeRun)
	}
	if p := i.probes[home]; p != nil {
		i.mu.Unlock()
		return nil, false
	}
	select {
	case codexHomeScanSlots <- struct{}{}:
	default:
		i.mu.Unlock()
		return nil, false
	}
	run := &codexHomeRun{done: make(chan struct{}), started: time.Now()}
	i.probes[home] = run
	i.mu.Unlock()
	var out []string
	go func() {
		defer func() { <-codexHomeScanSlots }()
		out = fn()
		i.mu.Lock()
		if i.probes[home] == run {
			delete(i.probes, home)
		}
		close(run.done)
		i.mu.Unlock()
	}()
	if !waitCodexScanWithin(run.done, run.started, deadline, scanWait) {
		return nil, false
	}
	return out, true
}

func waitCodexScan(done <-chan struct{}, started, deadline time.Time) bool {
	return waitCodexScanWithin(done, started, deadline, codexHomeScanWait)
}

func waitCodexScanWithin(done <-chan struct{}, started, deadline time.Time, scanWait time.Duration) bool {
	now := time.Now()
	wait := min(scanWait-now.Sub(started), deadline.Sub(now))
	if wait <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// A home which is slow to scan retains the identity and context the node last confirmed.
// Historical display data stays separate from current ownership and operation authority.
func (n *Node) unavailableCodexRow(s proto.Session) proto.Session {
	row := proto.Session{
		SessionID: s.SessionID, Agent: s.Agent, AgentName: s.AgentName, AgentSurface: s.AgentSurface,
		Title: s.Title, Cwd: s.Cwd, WorkspaceCwd: s.WorkspaceCwd, RepoRoot: s.RepoRoot, Worktree: s.Worktree,
		Branch: s.Branch, Model: s.Model, Effort: s.Effort, UpdatedAt: s.UpdatedAt, Rev: s.Rev,
		ContextTokens: s.ContextTokens, ContextWindow: s.ContextWindow,
		// A scan gap is not consumption; keep the last confirmed native queue for reloads.
		Queued: s.Queued, QueuedRelayed: s.QueuedRelayed,
		SourceKind: s.SourceKind, SourceInstanceID: s.SourceInstanceID, SourceThreadID: s.SourceThreadID,
		ParentThreadID: s.ParentThreadID, ParentSessionID: s.ParentSessionID, RootSessionID: s.RootSessionID,
		IsSubagent: s.IsSubagent, Status: proto.StatusUnknown, Capabilities: &proto.SessionCapabilities{},
	}
	// A history gap does not remove a live native pane. Only a healthy row for the
	// same pane can retain its controls; a failed revalidation removes that evidence.
	if agent, live := n.agent(s.SessionID); live && agent.Agent == "codex" && s.PaneID != "" && s.PaneID == agent.PaneID {
		kind := host.ParsePane(agent.PaneID).Kind
		if kind == host.Herdr || kind == host.HerdrCore {
			row.PaneID, row.TabID, row.WorkspaceID = agent.PaneID, agent.TabID, agent.WorkspaceID
			row.Status = s.Status
			if agent.AgentStatus != "" {
				row.Status = agent.AgentStatus
			}
			row.Capabilities = nativeCodexPaneCapabilities()
		}
	}
	// History I/O and a live turn are separate sources. A unique connected owner
	// still knows the current turn even when its rollout directory cannot be read.
	// Operation authority comes from that owner, never from the cached capabilities.
	if owner, thread, err := n.codexOwner(s.SessionID); err == nil {
		row.SourceKind, row.SourceInstanceID, row.Status, row.Attached = "codex_app_server", owner.spec.ID, thread.status, thread.joined
		row.Capabilities = &proto.SessionCapabilities{Read: true,
			Send: thread.parent == "", Attach: thread.parent == "",
			Approve: thread.joined, Interrupt: thread.turn != "" && thread.parent == ""}
		if agent, pane := n.agent(s.SessionID); thread.parent == "" && (!pane || agent.Agent != "codex" || thread.joined) {
			row.Capabilities.Model = proto.Bool(true)
		}
		if thread.title != "" {
			row.Title = thread.title
		}
		if thread.cwd != "" {
			row.Cwd = thread.cwd
		}
		if thread.model != "" {
			row.Model = thread.model
		}
		if thread.effort != "" {
			row.Effort = thread.effort
		}
		row.ParentThreadID = firstNonEmpty(thread.parent, row.ParentThreadID)
	}
	// Preserve explicit queue denials without restoring cached operation authority.
	// A missing flag enables legacy client defaults; current owner flags take precedence.
	if s.Capabilities != nil {
		if row.Capabilities.QueueEdit == nil && s.Capabilities.QueueEdit != nil && !*s.Capabilities.QueueEdit {
			row.Capabilities.QueueEdit = s.Capabilities.QueueEdit
		}
		if row.Capabilities.QueueSendNow == nil && s.Capabilities.QueueSendNow != nil && !*s.Capabilities.QueueSendNow {
			row.Capabilities.QueueSendNow = s.Capabilities.QueueSendNow
		}
	}
	return row
}
