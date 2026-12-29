package orcahost

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the Orca desktop app (docs/integrations/orca.md "Orca source"), through its runtime's unix socket. A pane
// is one of Orca's terminals, its id Orca's pane key "<tabId>:<leafId>" — what worktree.ps names agents by and what
// Orca puts in the terminal's processes as ORCA_PANE_KEY; the terminal's handle and incarnation (what the runtime's
// terminal.* calls take) are looked up from it. Spaces are worktrees, slots their tabs.
//
// Phase 1: listing, state (Orca's own hooks, polled), plain-text reads, typing, keys, prompts, process → session,
// closing, starting and explicit worktree/tab renames. No colors, no history, no live stream. The socket pushes nothing: no Watcher, the
// node polls every second.
//
// Orca writes whatever it is sent into the terminal, and pastes a prompt only when it recognises an agent in front:
// so every write that carries text first makes sure the agent is in front (front), and refuses with nothing typed
// when it cannot tell.
type Host struct {
	groupWrites chan struct{} // one project group writer, independent of terminal polls

	c        *orcart.Client
	local    Local
	goos     string // "" uses runtime.GOOS; tests set "windows" or "linux" to exercise platform branches anywhere
	mu       sync.Mutex
	terms    map[string]orcart.Terminal    // pane key -> terminal, from the last terminal.list
	termsAt  time.Time                     // when that list came
	cwds     map[string]orcaCwdObservation // macOS backend pane observations
	failedAt time.Time                     // when the last terminal.list failed (failErr), for Agents right after a failed Snapshot
	failErr  error
	// The layouts (tabs) are costly for Orca: asked for only when the terminals or a worktree's topology changed, or
	// every orcaLayoutMaxAge.
	tabs     []orcart.Tab
	tabsAt   time.Time
	topology string // the terminal set and topology revisions the tabs were read for
	// worktree.ps answers "unchanged" to its last snapshot id: the worktrees are kept from the last full answer.
	trees    []orcart.Worktree
	treesID  string
	fallback map[string]orcaFallback // pane key -> terminal.agentStatus, for agent panes without a row
	view     *orcaView               // the last look, reused by Agents right after a Snapshot
	viewAt   time.Time
	launches map[string]orcaLaunch // fresh panes whose shell may receive one launch command
	// made are the terminals this host created, by the pane key creation gave them (the node's name for the pane):
	// Orca re-keys one its UI does not adopt (orphaned, a new tabId and leafId, the same handle and incarnation,
	// #5547), and it is still found by its handle under that key. rekeyed: such a key -> the pane key Orca gives it now.
	made    map[string]orcart.Terminal
	rekeyed map[string]string
	// missing are the methods the runtime missingIn (its id) answered method_not_found to (panes.go).
	missing   map[string]bool
	missingIn string
	// listSeq / listApplied keep delayed older terminal.list responses from clobbering newer cached terminals (#2133).
	listSeq     uint64
	listApplied uint64
	// treesSeq / treesApplied / treesGen guard overlapping worktree.ps updates and unchanged baseline checks.
	treesSeq     uint64
	treesApplied uint64
	treesGen     uint64
	// viewSeq / viewApplied keep older looks from overwriting newer cached views.
	viewSeq     uint64
	viewApplied uint64
	// lookFlight shares one in-flight read-only full look among concurrent Snapshot/Agents callers on this host.
	lookFlight *orcaLookFlight
	// lookEpoch advances after host writes and fresh/strict reads so older looks cannot commit or resurrect stale state.
	lookEpoch          uint64
	clock              func() time.Time // nil uses time.Now; tests inject a deterministic clock
	onLookWaiterChange func(int)        // optional test hook notified outside h.mu on look waiter join/leave
}

type lookWaiter struct {
	ctx context.Context
}

type orcaLookFlight struct {
	done        chan struct{}
	cancel      context.CancelFunc
	epoch       uint64
	seq         uint64
	listSeq     uint64
	waiters     []*lookWaiter
	finished    bool
	invalidated bool
	superseded  bool
	view        *orcaView
	err         error
}

func (f *orcaLookFlight) hasLiveWaiterLocked() bool {
	for _, w := range f.waiters {
		if w.ctx.Err() == nil {
			return true
		}
	}
	return false
}

func (f *orcaLookFlight) removeWaiterLocked(target *lookWaiter) {
	for i, w := range f.waiters {
		if w == target {
			f.waiters = slices.Delete(f.waiters, i, i+1)
			return
		}
	}
}

type lookCommit struct {
	flight     *orcaLookFlight
	epoch      uint64
	checkEpoch bool
}

type listOpts struct {
	fresh  bool // skip failErr read/write, force layouts, fail on Truncated (SnapshotForUpdate)
	strict bool // CloseInventory (fresh PTY liveness), skip failErr read/write, force layouts, fail on InventoryIncomplete
}

type terminalListing struct {
	terms     []orcart.Terminal
	tabs      []orcart.Tab
	rekeyed   map[string]string
	committed bool
}

func (h *Host) now() time.Time {
	if h.clock != nil {
		return h.clock()
	}
	return time.Now()
}

func (h *Host) canCommitLocked(ctx context.Context, commit lookCommit) bool {
	if ctx.Err() != nil {
		return false
	}
	if commit.flight != nil {
		if commit.flight.invalidated || commit.flight.superseded || h.lookFlight != commit.flight || !commit.flight.hasLiveWaiterLocked() {
			return false
		}
	}
	if commit.checkEpoch && h.lookEpoch != commit.epoch {
		return false
	}
	return true
}

func (h *Host) invalidateLookLocked() context.CancelFunc {
	h.lookEpoch++
	var cancel context.CancelFunc
	if f := h.lookFlight; f != nil {
		f.invalidated = true
		f.superseded = true
		h.lookFlight = nil
		if !f.finished {
			cancel = f.cancel
		}
	}
	h.view = nil
	h.viewAt = time.Time{}
	return cancel
}

func sameTerminal(a, b orcart.Terminal) bool {
	a.LastOutputAt, b.LastOutputAt = 0, 0
	return a == b
}

func sameTerminalInventory(prev, next map[string]orcart.Terminal, prevRekeyed, nextRekeyed map[string]string) bool {
	if len(prev) != len(next) || len(prevRekeyed) != len(nextRekeyed) {
		return false
	}
	for k, v := range next {
		p, ok := prev[k]
		if !ok || !sameTerminal(p, v) {
			return false
		}
	}
	for k, v := range nextRekeyed {
		if prevRekeyed[k] != v {
			return false
		}
	}
	return true
}

// supersedeOlderLookLocked clears cached shared views and detaches any in-flight shared look whose terminal listing
// started before seq, so an independent fresher terminal listing never leaves a stale shared flight or view alive.
func (h *Host) supersedeOlderLookLocked(seq uint64) context.CancelFunc {
	h.view = nil
	h.viewAt = time.Time{}
	if f := h.lookFlight; f != nil && f.listSeq > 0 && f.listSeq < seq {
		f.invalidated = true
		f.superseded = true
		h.lookFlight = nil
		if !f.finished {
			return f.cancel
		}
	}
	return nil
}

func (h *Host) invalidateLook() {
	h.mu.Lock()
	cancel := h.invalidateLookLocked()
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// writeOutcomeUnknown reports whether an error from an Orca write RPC cannot rule out that the mutation took effect
// (such as a transport disconnect, context cancellation/deadline, or an ambiguous runtime error like runtime_error or
// runtime_timeout), as opposed to a definite pre-execution refusal (orcart.Refused / orcart.ErrRefused) or
// pre-dispatch failure.
func writeOutcomeUnknown(err error) bool {
	if err == nil || errors.Is(err, host.ErrNotDelivered) || errors.Is(err, orcart.ErrNotRunning) ||
		errors.Is(err, orcart.ErrIncompatible) || errors.Is(err, orcart.ErrRefused) || orcart.Refused(err) {
		return false
	}
	return true
}

func (h *Host) clearFallbackLocked(key string) {
	delete(h.fallback, key)
}

// track remembers a terminal this host created (h.mu held), to find it by handle if Orca re-keys it.
// The caller must invoke the returned cancel function, if non-nil, after releasing h.mu.
func (h *Host) track(t orcart.Terminal) context.CancelFunc {
	if h.made == nil {
		h.made = map[string]orcart.Terminal{}
	}
	h.local.ForgetOwner(t.PaneKey())
	h.made[t.PaneKey()] = t
	h.clearFallbackLocked(t.PaneKey())
	return h.invalidateLookLocked()
}

// madeAs is the pane key this host created t under, when t is one of its terminals that Orca re-keyed or orphaned
// since (the same handle and incarnation); made is a copy of h.made.
func madeAs(made map[string]orcart.Terminal, t orcart.Terminal) (string, orcart.Terminal, bool) {
	for key, m := range made {
		if m.Handle == t.Handle && (m.IncarnationID == "" || m.IncarnationID == t.IncarnationID) {
			return key, m, true
		}
	}
	return "", orcart.Terminal{}, false
}

// rekeyedKey: key is a terminal this host made that Orca orphaned and re-keyed (as of the last listing).
func (h *Host) rekeyedKey(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rekeyed[key] != ""
}

// paneKeys are the keys a pane's processes and agent row may carry: the node's, then the one Orca re-keyed it to.
func (h *Host) paneKeys(key string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if now := h.rekeyed[key]; now != "" {
		return []string{key, now}
	}
	return []string{key}
}

// procsIn are the agent processes in a pane, under any of its keys (paneKeys).
func (h *Host) procsIn(procs map[string][]Process, key string) []Process {
	for _, k := range h.paneKeys(key) {
		if ps := procs[k]; len(ps) > 0 {
			return ps
		}
	}
	return nil
}

var (
	_ host.Host        = (*Host)(nil)
	_ host.PlainScreen = (*Host)(nil)
	_ host.Organizer   = (*Host)(nil)
	_ host.Launcher    = (*Host)(nil)
	_ host.EnvLauncher = (*Host)(nil)
)

func New(client *orcart.Client, local Local) *Host {
	return &Host{c: client, local: local, groupWrites: make(chan struct{}, 1)}
}

// Orca's pane variables in the processes of its terminals: the pane key, and the alias Claude Code does not scrub.
const (
	orcaPaneEnv       = nodeclient.OrcaPaneEnv
	orcaLegacyPaneEnv = nodeclient.OrcaLegacyPaneEnv
)

const (
	// ProcessesMaxAge: how long one scan of the processes serves the listing (it polls every second).
	ProcessesMaxAge = 1500 * time.Millisecond
	// orcaLayoutMaxAge: the layouts are read again at least this often (a tab renamed changes no revision).
	orcaLayoutMaxAge = 30 * time.Second
	// orcaFallbackMaxAge: how long a terminal.agentStatus answer serves a pane without a worktree.ps row.
	orcaFallbackMaxAge = 3 * time.Second
	// orcaViewReuse: Agents right after a Snapshot reuses its look instead of asking Orca again.
	orcaViewReuse = 500 * time.Millisecond
	// orcaRowSlack: a worktree.ps row last updated this long before its pane's agent started is the previous agent's.
	orcaRowSlack = 2 * time.Second
)

func (h *Host) Kind() string      { return host.Orca }
func (h *Host) PaneEnv() string   { return orcaPaneEnv }
func (h *Host) PlainScreen() bool { return true }

func (h *Host) Version(ctx context.Context) string { return h.c.Version(ctx) }

// RuntimeError marks Orca not running as host.ErrNotRunning: it then has no terminals.
func RuntimeError(err error) error {
	if errors.Is(err, orcart.ErrNotRunning) {
		return host.Mark(err, host.ErrNotRunning)
	}
	return err
}

// terminals are this machine's terminals in Orca (it also lists terminals on SSH targets, which are not here), with
// the layout's tabs (read again only when something changed). A list that failed a moment ago fails again at once:
// the node asks for Agents right after a failed Snapshot, and a wedged Orca must not cost it twice.
func (h *Host) terminals(ctx context.Context) ([]orcart.Terminal, []orcart.Tab, error) {
	return h.listTerminals(ctx, false)
}

// listTerminals is terminals. fresh (the update inventory's read, hostorca_launch.go) takes no failure from a moment
// ago and keeps none of its own, reads the layouts in the same call instead of reusing them, and fails on a list Orca
// cut short.
func (h *Host) listTerminals(ctx context.Context, fresh bool) ([]orcart.Terminal, []orcart.Tab, error) {
	listing, err := h.listTerminalsCommit(ctx, listOpts{fresh: fresh}, lookCommit{})
	if err != nil {
		return nil, nil, err
	}
	return listing.terms, listing.tabs, nil
}

func (h *Host) listTerminalsCommit(ctx context.Context, opts listOpts, commit lookCommit) (terminalListing, error) {
	skipCooldown := opts.fresh || opts.strict
	h.mu.Lock()
	if !skipCooldown && h.failErr != nil && !h.failedAt.IsZero() && h.now().Sub(h.failedAt) < time.Second {
		err := h.failErr
		h.mu.Unlock()
		return terminalListing{}, err
	}
	if !commit.checkEpoch {
		commit.epoch = h.lookEpoch
		commit.checkEpoch = true
	}
	// Taken before the list: a terminal created while it is asked for is not taken for gone.
	made := maps.Clone(h.made)
	h.listSeq++
	seq := h.listSeq
	if commit.flight != nil {
		commit.flight.listSeq = seq
	}
	h.mu.Unlock()

	recordListFailure := func(cooldownErr error) {
		var staleCancel context.CancelFunc
		h.mu.Lock()
		if h.canCommitLocked(ctx, commit) && seq >= h.listApplied {
			h.listApplied = seq
			if cooldownErr != nil {
				h.failedAt, h.failErr = h.now(), cooldownErr
			}
			if commit.flight == nil {
				staleCancel = h.supersedeOlderLookLocked(seq)
			}
		}
		h.mu.Unlock()
		if staleCancel != nil {
			staleCancel()
		}
	}

	layouts := skipCooldown
	var (
		l   *orcart.TerminalList
		err error
	)
	if opts.strict {
		l, err = h.c.CloseInventory(ctx, true)
	} else {
		l, err = h.c.Terminals(ctx, layouts)
	}
	if err == nil && !layouts {
		key := orcaTopology(l)
		h.mu.Lock()
		stale := key != h.topology || h.tabsAt.IsZero() || h.now().Sub(h.tabsAt) > orcaLayoutMaxAge
		h.mu.Unlock()
		if stale {
			layouts = true
			l, err = h.c.Terminals(ctx, true)
		}
	}
	if err != nil {
		err = RuntimeError(err)
		if !skipCooldown {
			recordListFailure(err)
		} else {
			recordListFailure(nil)
		}
		return terminalListing{}, err
	}
	if (opts.strict && l.InventoryIncomplete) || (opts.fresh && l.Truncated) {
		recordListFailure(nil)
		return terminalListing{}, orcart.ErrPartial // a terminal left out could be an agent's
	}
	var named []orcart.Tab
	if layouts {
		named = h.namedTabs(ctx, l.Tabs) // the names renames gave them (panes.go)
		if err := ctx.Err(); err != nil {
			return terminalListing{}, err
		}
	}
	var terms []orcart.Terminal
	byPane := map[string]orcart.Terminal{}
	rekeyed := map[string]string{}
	listed := map[string]bool{}
	for _, t := range l.Terminals {
		if !t.IsLocal() {
			continue
		}
		// A terminal this host made that Orca orphaned and re-keyed keeps the pane key it was made under (#5547). One
		// the user moved to another tab is still in Orca's UI: it is listed where it is now.
		key, m, ok := madeAs(made, t)
		if ok {
			listed[key] = true
		}
		if now := t.PaneKey(); ok && t.Orphaned && now != key {
			rekeyed[key] = now
			t.TabID, t.LeafID = m.TabID, m.LeafID
		} else if t.Orphaned || t.TabID == "" || t.LeafID == "" {
			continue
		}
		terms = append(terms, t)
		byPane[t.PaneKey()] = t
	}
	h.mu.Lock()
	tabs := h.tabs
	if layouts {
		tabs = named
	}
	if seq < h.listApplied || !h.canCommitLocked(ctx, commit) {
		h.mu.Unlock()
		return terminalListing{terms: terms, tabs: tabs, rekeyed: rekeyed, committed: false}, nil
	}
	prevApplied := h.listApplied
	inventoryChanged := h.termsAt.IsZero() || !sameTerminalInventory(h.terms, byPane, h.rekeyed, rekeyed) || (layouts && !slices.Equal(h.tabs, named))
	h.listApplied = seq
	if layouts {
		h.tabs, h.tabsAt, h.topology = named, h.now(), orcaTopology(l)
	}
	for key := range made {
		if !listed[key] {
			delete(h.made, key) // gone
			h.local.ForgetOwner(key)
		}
	}
	for key := range h.cwds {
		if _, live := byPane[key]; !live {
			delete(h.cwds, key)
		}
	}
	for key, fb := range h.fallback {
		live, ok := byPane[key]
		if !ok || live.Handle != fb.id.handle || live.IncarnationID != fb.id.incarnation {
			delete(h.fallback, key)
		}
	}
	h.failErr, h.terms, h.rekeyed, h.termsAt = nil, byPane, maps.Clone(rekeyed), h.now()
	var staleCancel context.CancelFunc
	if commit.flight == nil {
		if inventoryChanged {
			staleCancel = h.supersedeOlderLookLocked(seq)
		} else if f := h.lookFlight; f != nil && f.listSeq > 0 && f.listSeq < seq && prevApplied < f.listSeq {
			// The older shared flight has not committed its own listing yet; supersede it so an older wire reply
			// cannot overtake this fresher listing.
			staleCancel = h.supersedeOlderLookLocked(seq)
		}
	}
	h.mu.Unlock()
	if staleCancel != nil {
		staleCancel()
	}
	return terminalListing{terms: terms, tabs: tabs, rekeyed: rekeyed, committed: true}, nil
}

// orcaTopology is what decides whether the layouts must be read again: the terminals (by pane) and each worktree's
// topology revision.
func orcaTopology(l *orcart.TerminalList) string {
	var parts []string
	for _, t := range l.Terminals {
		parts = append(parts, t.WorktreeID+"|"+t.PaneKey())
	}
	for _, w := range slices.Sorted(maps.Keys(l.TopologyRevisions)) {
		parts = append(parts, w+"#"+strconv.FormatInt(l.TopologyRevisions[w], 10))
	}
	slices.Sort(parts)
	return strings.Join(parts, "\n")
}

// A folder project's repository ID may itself be "folder". Its checkout still has a "::" separator.
func standaloneFolder(id string) bool {
	return strings.HasPrefix(id, "folder:") && !strings.Contains(id, "::")
}

func localFolderID(w Worktree) string {
	id := strings.TrimPrefix(w.WorktreeID, "folder:")
	if !standaloneFolder(w.WorktreeID) || w.HostID != "local" || !FolderWorkspace(w) || w.Removing || strings.TrimSpace(id) != id {
		return ""
	}
	return id
}

// A worktree created under a folder has no parentWorktreeId. Its workspaceLineage
// carries both instance ids. Join that edge only within this fresh display snapshot,
// before the terminal and chat readers cache it. Mutation checks still use the raw rows.
func displayWorktrees(ctx context.Context, c *orcart.Client, after string) ([]Worktree, string, bool, error) {
	trees, snapshot, same, err := c.Worktrees(ctx, after)
	if err != nil || same {
		return trees, snapshot, same, err
	}
	folders := map[string]string{}
	for i := range trees {
		w := &trees[i]
		if !standaloneFolder(w.WorktreeID) {
			continue
		}
		if _, duplicate := folders[w.WorktreeID]; duplicate {
			folders[w.WorktreeID] = ""
		} else {
			folders[w.WorktreeID] = localFolderID(*w)
		}
	}
	if len(folders) > 0 {
		for i := range trees {
			w := &trees[i]
			l := w.WorkspaceLineage
			if l == nil || w.ParentWorktreeID != "" || w.HostID != "local" || w.Removing || FolderWorkspace(*w) {
				continue
			}
			if l.ChildInstanceID != "" && l.ChildInstanceID == w.InstanceID &&
				l.ParentInstanceID != "" && l.ParentInstanceID == folders[l.ParentWorkspaceKey] {
				w.ParentWorktreeID = l.ParentWorkspaceKey
			}
		}
	}
	return trees, snapshot, false, nil
}

// worktrees is worktree.ps, the last full answer when Orca says nothing changed since. In non-strict mode an error
// leaves the rows out so the panes are still listed with fallback states; strict mode returns the error.
func (h *Host) worktrees(ctx context.Context, commit lookCommit, strict bool) ([]orcart.Worktree, error) {
	h.mu.Lock()
	after := ""
	baseGen := uint64(0)
	var prev []orcart.Worktree
	if !strict {
		after = h.treesID
		baseGen = h.treesGen
		prev = h.trees
	}
	h.treesSeq++
	seq := h.treesSeq
	h.mu.Unlock()

	trees, id, unchanged, err := displayWorktrees(ctx, h.c, after)
	if err == nil && unchanged {
		h.mu.Lock()
		baselineMatch := after != "" && h.treesID == after && h.treesGen == baseGen
		if baselineMatch {
			if h.canCommitLocked(ctx, commit) && seq >= h.treesApplied {
				h.treesApplied = seq
				if id != "" && id != h.treesID {
					h.treesID = id
					h.treesGen++
				}
			}
			cur := h.trees
			h.mu.Unlock()
			return cur, nil
		}
		if !h.canCommitLocked(ctx, commit) {
			h.mu.Unlock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return prev, nil
		}
		// The cached baseline changed while this request was in flight; re-read a full snapshot instead of writing back.
		h.treesSeq++
		seq = h.treesSeq
		h.mu.Unlock()
		trees, id, unchanged, err = displayWorktrees(ctx, h.c, "")
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		if h.canCommitLocked(ctx, commit) && seq >= h.treesApplied {
			h.treesApplied = seq
			if h.treesID != "" {
				h.treesID = ""
				h.treesGen++
			}
		}
		if strict {
			return nil, RuntimeError(err)
		}
		return nil, nil
	}
	if unchanged {
		if strict {
			return nil, orcart.ErrPartial
		}
		return prev, nil
	}
	if h.canCommitLocked(ctx, commit) && seq >= h.treesApplied {
		h.treesApplied = seq
		h.trees, h.treesID = trees, id
		h.treesGen++
		return h.trees, nil
	}
	return trees, nil
}

// orcaView is Orca's state at one moment: its terminals and the agents its hooks report, by pane key.
type orcaView struct {
	terms []orcart.Terminal
	tabs  []orcart.Tab
	trees []orcart.Worktree
	// known are the worktrees of the last answer, also when this look's read of them failed (trees is nil then).
	known []orcart.Worktree
	rows  map[string]orcart.AgentRow
	procs map[string][]Process
	// procsKnown: the process scan worked (else the agent rows and Orca's agentIdentity are all there is).
	procsKnown bool
	// fallback: terminal.agentStatus of agent panes without a usable row.
	fallback map[string]string
	// rekeyed: a pane key this host created a terminal under -> the one Orca re-keyed it to (Host.rekeyed).
	rekeyed map[string]string
}

func cloneProcs(src map[string][]Process) map[string][]Process {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string][]Process, len(src))
	for k, ps := range src {
		dst[k] = slices.Clone(ps)
	}
	return dst
}

// look returns an immutable snapshot of Orca's state. Concurrent read-only Snapshot/Agents callers on the same host
// share one in-flight refresh; cancelling one caller does not interrupt the shared refresh while other live callers
// remain. If a flight is superseded by a write or fresh/strict read, waiting callers automatically re-read the new epoch.
func (h *Host) look(ctx context.Context) (*orcaView, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		waiter := &lookWaiter{ctx: ctx}
		var (
			f           *orcaLookFlight
			staleCancel context.CancelFunc
			joinedW     int
			onChange    func(int)
			startFlight bool
			flightCtx   context.Context
		)
		h.mu.Lock()
		if cur := h.lookFlight; cur != nil {
			if !cur.invalidated && !cur.superseded && cur.hasLiveWaiterLocked() {
				f = cur
				f.waiters = append(f.waiters, waiter)
				joinedW, onChange = len(f.waiters), h.onLookWaiterChange
			} else {
				cur.invalidated = true
				h.lookFlight = nil
				if !cur.finished {
					staleCancel = cur.cancel
				}
			}
		}
		if f == nil {
			if h.failErr != nil && !h.failedAt.IsZero() && h.now().Sub(h.failedAt) < time.Second {
				err := h.failErr
				h.mu.Unlock()
				if staleCancel != nil {
					staleCancel()
				}
				return nil, err
			}
			var cancel context.CancelFunc
			flightCtx, cancel = context.WithCancel(context.Background())
			h.viewSeq++
			f = &orcaLookFlight{
				done:    make(chan struct{}),
				cancel:  cancel,
				epoch:   h.lookEpoch,
				seq:     h.viewSeq,
				waiters: []*lookWaiter{waiter},
			}
			h.lookFlight = f
			joinedW, onChange = len(f.waiters), h.onLookWaiterChange
			startFlight = true
		}
		h.mu.Unlock()
		if staleCancel != nil {
			staleCancel()
		}
		if onChange != nil {
			onChange(joinedW)
		}
		if startFlight {
			go h.runLook(flightCtx, f)
		}

		select {
		case <-f.done:
			h.mu.Lock()
			f.removeWaiterLocked(waiter)
			superseded := f.superseded || f.invalidated || h.lookEpoch != f.epoch
			view, ferr := f.view, f.err
			h.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if superseded {
				continue
			}
			return view, ferr
		case <-ctx.Done():
			var (
				cancel context.CancelFunc
				leftW  int
				cb     func(int)
			)
			h.mu.Lock()
			f.removeWaiterLocked(waiter)
			leftW, cb = len(f.waiters), h.onLookWaiterChange
			if !f.hasLiveWaiterLocked() && !f.finished {
				f.invalidated = true
				if h.lookFlight == f {
					h.lookFlight = nil
				}
				cancel = f.cancel
			}
			h.mu.Unlock()
			if cb != nil {
				cb(leftW)
			}
			if cancel != nil {
				cancel()
			}
			return nil, ctx.Err()
		}
	}
}

func (h *Host) runLook(flightCtx context.Context, f *orcaLookFlight) {
	var (
		v         *orcaView
		err       error
		completed bool
	)
	commit := lookCommit{flight: f, epoch: f.epoch, checkEpoch: true}
	// Omit recover(): archguard TestRecoverOnlyAtListedSites allows recover() only at listed sites
	// (docs/lessons/server.md). Deferred cleanup still detaches the flight and wakes waiters on abnormal exit.
	defer func() {
		if !completed && err == nil {
			v, err = nil, errors.New("orca: look aborted")
		}
		h.mu.Lock()
		stillCurrent := h.canCommitLocked(flightCtx, commit)
		if h.lookFlight == f {
			h.lookFlight = nil
		}
		if err == nil && flightCtx.Err() != nil {
			v, err = nil, flightCtx.Err()
		}
		if err == nil && stillCurrent && f.seq >= h.viewApplied && h.failErr == nil {
			h.viewApplied = f.seq
			h.view, h.viewAt = v, h.now()
		} else if err != nil && stillCurrent && f.seq >= h.viewApplied {
			h.viewApplied = f.seq
		}
		f.view, f.err, f.finished = v, err, true
		close(f.done)
		h.mu.Unlock()
		f.cancel()
	}()
	v, err = h.doLook(flightCtx, commit, false)
	completed = true
}

// lookFresh advances lookEpoch to supersede any older in-flight lookFlight and takes an isolated fresh look.
// When strict is true, it requires fresh PTY liveness (CloseInventory), complete inventory, and propagates
// worktree.ps and Processes(0) errors instead of degrading.
func (h *Host) lookFresh(ctx context.Context, strict bool) (*orcaView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	staleCancel := h.invalidateLookLocked()
	epoch := h.lookEpoch
	h.viewSeq++
	seq := h.viewSeq
	h.mu.Unlock()
	if staleCancel != nil {
		staleCancel()
	}
	commit := lookCommit{epoch: epoch, checkEpoch: true}
	v, err := h.doLook(ctx, commit, strict)
	if err != nil {
		h.mu.Lock()
		if h.canCommitLocked(ctx, commit) && seq >= h.viewApplied {
			h.viewApplied = seq
		}
		h.mu.Unlock()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	if h.canCommitLocked(ctx, commit) && seq >= h.viewApplied && h.failErr == nil {
		h.viewApplied = seq
		h.view, h.viewAt = v, h.now()
	}
	h.mu.Unlock()
	return v, nil
}

func (h *Host) readProcesses(ctx context.Context, commit lookCommit, maxAge time.Duration) (map[string][]Process, error) {
	if gp, ok := h.local.(interface {
		ProcessesIf(time.Duration, func(func())) (map[string][]Process, error)
	}); ok {
		return gp.ProcessesIf(maxAge, func(commitCache func()) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.canCommitLocked(ctx, commit) {
				commitCache()
			}
		})
	}
	return h.local.Processes(maxAge)
}

func (h *Host) doLook(ctx context.Context, commit lookCommit, strict bool) (*orcaView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listing, err := h.listTerminalsCommit(ctx, listOpts{strict: strict}, commit)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v := &orcaView{
		terms:    listing.terms,
		tabs:     listing.tabs,
		rekeyed:  listing.rekeyed,
		rows:     map[string]orcart.AgentRow{},
		fallback: map[string]string{},
	}
	trees, err := h.worktrees(ctx, commit, strict)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.trees = trees
	h.mu.Lock()
	v.known = h.trees
	h.mu.Unlock()
	for _, w := range v.trees {
		for _, a := range w.Agents {
			v.rows[a.PaneKey] = a
		}
	}
	maxAge := ProcessesMaxAge
	if strict {
		maxAge = 0
	}
	procs, err := h.readProcesses(ctx, commit, maxAge)
	if err != nil && strict {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.procs, v.procsKnown = cloneProcs(procs), err == nil
	// Agent panes Orca's hooks have no (current) row for: Orca's own reading of the terminal.
	for _, t := range listing.terms {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if a := v.agent(t); a.Agent != "" && a.AgentStatus == proto.StatusUnknown {
			if s := h.fallbackStatus(ctx, t, commit, strict); s != "" {
				v.fallback[t.PaneKey()] = s
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

type orcaPaneIdentity struct {
	handle      string
	incarnation string
}

// orcaFallback is one terminal.agentStatus answer and sequence state, bound to a live terminal identity.
type orcaFallback struct {
	id        orcaPaneIdentity
	status    string
	at        time.Time
	hasStatus bool
	seq       uint64
	applied   uint64
}

// orcaAgentStatus maps terminal.agentStatus's states to the node's.
var orcaAgentStatus = map[string]string{"working": proto.StatusWorking, "permission": proto.StatusBlocked, "idle": proto.StatusDone}

// fallbackStatus is a pane's state from terminal.agentStatus (cached a few seconds), "" when Orca does not know.
func (h *Host) fallbackStatus(ctx context.Context, t orcart.Terminal, commit lookCommit, bypassCache bool) string {
	key := t.PaneKey()
	id := orcaPaneIdentity{handle: t.Handle, incarnation: t.IncarnationID}
	h.mu.Lock()
	if h.fallback == nil {
		h.fallback = map[string]orcaFallback{}
	}
	cur, ok := h.fallback[key]
	if !bypassCache && ok && cur.id == id && cur.hasStatus && !cur.at.IsZero() && h.now().Sub(cur.at) < orcaFallbackMaxAge {
		status := cur.status
		h.mu.Unlock()
		return status
	}
	live, liveOK := h.terms[key]
	stillLive := liveOK && live.Handle == id.handle && live.IncarnationID == id.incarnation
	trackCommit := h.canCommitLocked(ctx, commit) && stillLive
	var seq uint64
	if trackCommit {
		if !ok || cur.id != id {
			cur = orcaFallback{id: id}
		}
		cur.seq++
		seq = cur.seq
		h.fallback[key] = cur
	}
	h.mu.Unlock()

	st, err := h.c.AgentStatus(ctx, t.Target())
	status := ""
	if ctx.Err() == nil && err == nil && st.IsRunningAgent {
		status = orcaAgentStatus[st.Status]
	}

	if trackCommit {
		h.mu.Lock()
		live, liveOK := h.terms[key]
		stillLive := liveOK && live.Handle == id.handle && live.IncarnationID == id.incarnation
		if ctx.Err() == nil && h.canCommitLocked(ctx, commit) && stillLive {
			if latest, exists := h.fallback[key]; exists && latest.id == id && seq >= latest.applied {
				latest.applied = seq
				latest.status = status
				latest.at = h.now()
				latest.hasStatus = true
				h.fallback[key] = latest
			}
		} else if latest, exists := h.fallback[key]; exists && latest.id == id && !latest.hasStatus && latest.seq == seq {
			delete(h.fallback, key)
		}
		h.mu.Unlock()
	}
	if ctx.Err() != nil {
		return ""
	}
	return status
}

func (h *Host) Snapshot(ctx context.Context) (*host.Layout, error) {
	v, err := h.look(ctx)
	if err != nil {
		return nil, err
	}
	return v.layout(), nil
}

// SnapshotForPaneStrict takes a fresh non-cached snapshot without joining any in-flight look.
func (h *Host) SnapshotForPaneStrict(ctx context.Context, _ string) (*host.Layout, error) {
	v, err := h.lookFresh(ctx, true)
	if err != nil {
		return nil, err
	}
	return v.layout(), nil
}

// SnapshotStrictAll takes a fresh non-cached snapshot without joining any in-flight look.
func (h *Host) SnapshotStrictAll(ctx context.Context) (*host.Layout, error) {
	v, err := h.lookFresh(ctx, true)
	if err != nil {
		return nil, err
	}
	return v.layout(), nil
}

// layout is the view as the node's layout: spaces (worktrees), slots (tabs), panes and the agent panes among them.
func (v *orcaView) layout() *host.Layout {
	l := &host.Layout{}
	spaces := map[string]bool{}
	addSpace := func(w orcart.Worktree) {
		if spaces[w.WorktreeID] || w.WorktreeID == "" {
			return
		}
		spaces[w.WorktreeID] = true
		l.Spaces = append(l.Spaces, host.Space{ID: w.WorktreeID, Label: spaceName(w), Number: len(l.Spaces) + 1, Cwd: w.Path,
			Branch: strings.TrimPrefix(w.Branch, "refs/heads/"), ParentID: parent(w.WorktreeID, w.ParentWorktreeID),
			WorkspaceKind: w.WorkspaceKind})
	}
	// Orca's sidebar order (worktree.ps), then any worktree only the terminals name. A worktree on an SSH target is not
	// this computer's (its terminals are left out too): every action here needs a local one, and that computer's node
	// lists it (#17050).
	for _, w := range v.trees {
		if localWorkspace(w) {
			addSpace(w)
		}
	}
	for _, t := range v.terms {
		if spaces[t.WorktreeID] {
			continue
		}
		w := orcart.Worktree{WorktreeID: t.WorktreeID, Path: t.WorktreePath, Branch: t.Branch}
		// A folder workspace's name is only in worktree.ps: it keeps the one it had when that read failed.
		if i := slices.IndexFunc(v.known, func(k orcart.Worktree) bool { return k.WorktreeID == t.WorktreeID }); i >= 0 {
			w.DisplayName, w.WorkspaceKind = v.known[i].DisplayName, v.known[i].WorkspaceKind
		}
		addSpace(w)
	}
	perSpace := map[string]int{}
	seen := map[string]bool{}
	for _, tab := range v.tabs {
		if !spaces[tab.WorktreeID] || seen[tab.ID] {
			continue
		}
		seen[tab.ID] = true
		perSpace[tab.WorktreeID]++
		label := host.StripSpinner(tab.Title)
		if label == "" {
			label = strconv.Itoa(perSpace[tab.WorktreeID])
		}
		l.Slots = append(l.Slots, host.Slot{ID: tab.ID, SpaceID: tab.WorktreeID, Label: label, Number: perSpace[tab.WorktreeID]})
	}
	for _, t := range v.terms {
		a := v.agent(t)
		// listTerminals only includes an orphan when it can map it back to
		// a terminal this host created. Keep its identity for the saved receipt.
		if t.Connected {
			a.Tokens = map[string]string{HandleToken: t.Handle, IncarnationToken: t.IncarnationID}
		}
		l.Panes = append(l.Panes, a)
		if a.Agent != "" {
			l.Agents = append(l.Agents, a)
		}
	}
	return l
}

// Spaces reads the complete worktree catalog, including worktrees with no terminal.
// Unlike agent discovery's best-effort hook rows, catalog failures must reach the caller.
func (h *Host) Spaces(ctx context.Context) ([]host.Space, error) {
	trees, _, _, err := displayWorktrees(ctx, h.c, "")
	if err != nil {
		return nil, RuntimeError(err)
	}
	out := make([]host.Space, 0, len(trees))
	var heads map[string]string
	if slices.ContainsFunc(trees, func(w orcart.Worktree) bool { return w.WorkspaceKind == "git" && w.Branch == "" }) {
		// Optional detached identity metadata is bulk-read, without blocking the main inventory.
		headCtx, cancel := context.WithTimeout(ctx, time.Second)
		heads, _ = h.c.WorktreeHeads(headCtx)
		cancel()
	}
	projectPaths := map[string]string{}
	for _, w := range trees {
		if w.IsMain != nil && *w.IsMain && (w.HostID == "" || w.HostID == "local") {
			projectPaths[orcaProjectID(w)] = w.Path
		}
	}
	for _, w := range trees {
		if w.WorktreeID != "" && localWorkspace(w) { // an SSH target's is that computer's (#17050)
			out = append(out, host.Space{ID: w.WorktreeID, Label: spaceName(w),
				Number: len(out) + 1, Cwd: w.Path, Branch: strings.TrimPrefix(w.Branch, "refs/heads/"), ParentID: parent(w.WorktreeID, w.ParentWorktreeID), DisplayName: w.DisplayName,
				ProjectID: orcaProjectID(w), ProjectName: w.Repo, ProjectPath: projectPaths[orcaProjectID(w)], IsMain: w.IsMain,
				Unread: w.Unread, SidebarStatus: w.SidebarStatus, WorkspaceKind: w.WorkspaceKind, Head: heads[w.WorktreeID],
				Pinned: w.IsPinned})
		}
	}
	h.placeProjects(ctx, out)
	return out, nil
}

func orcaProjectID(w orcart.Worktree) string {
	if w.RepoID != "" {
		return w.RepoID
	}
	// Older Orca versions still use the documented <repo-id>::<path> workspace address.
	if id, _, ok := strings.Cut(w.WorktreeID, "::"); ok {
		return id
	}
	return ""
}

// parent is a worktree's parent space, never itself.
func parent(id, parentID string) string {
	if parentID == id {
		return ""
	}
	return parentID
}

// SpaceLabel is the name a worktree has by its branch, else by its folder. SpaceName is what a workspace is called.
func SpaceLabel(branch, path string) string {
	if b := strings.TrimPrefix(branch, "refs/heads/"); b != "" {
		return b
	}
	name := filepath.Base(path)
	if name == "." || name == "/" {
		return ""
	}
	return name
}

// Agents is the agent panes: from the look a Snapshot just took, else a new one.
func (h *Host) Agents(ctx context.Context) ([]host.Agent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	v := h.view
	if v != nil && (h.viewAt.IsZero() || h.now().Sub(h.viewAt) > orcaViewReuse) {
		v = nil
	}
	h.mu.Unlock()
	if v == nil {
		var err error
		if v, err = h.look(ctx); err != nil {
			return nil, err
		}
	}
	var out []host.Agent
	for _, t := range v.terms {
		if a := v.agent(t); a.Agent != "" {
			out = append(out, a)
		}
	}
	return out, nil
}

// Agent checks one pane using an isolated fresh look so live survival and post-launch checks
// never join a pre-change in-flight refresh.
func (h *Host) Agent(ctx context.Context, pane host.PaneRef) (*host.Agent, error) {
	v, err := h.lookFresh(ctx, false)
	if err != nil {
		return nil, err
	}
	for _, t := range v.terms {
		if t.PaneKey() == pane.ID {
			a := v.agent(t)
			return &a, nil
		}
	}
	return nil, fmt.Errorf("%w %s", ErrNoTerminal, pane.ID)
}

type orcaCwdObservation struct {
	birth, cwd string
	pid        int
	at         time.Time
}

func (h *Host) ForegroundProcessCwd(ctx context.Context, pane, agent string, fresh bool) string {
	procs, err := h.local.Processes(ProcessesMaxAge)
	if err != nil {
		return ""
	}
	ps := h.procsIn(procs, pane)
	if len(ps) == 0 || ps[0].agent != agent || ps[0].birth == "" {
		return ""
	}
	p := ps[0]
	if procinfo.StartMark(p.pid) != p.birth || !h.local.Foreground(p.pid) {
		return ""
	}
	h.mu.Lock()
	cached := h.cwds[pane]
	h.mu.Unlock()
	if !fresh && cached.pid == p.pid && cached.birth == p.birth && !cached.at.IsZero() && h.now().Sub(cached.at) < orcaFallbackMaxAge {
		return cached.cwd
	}
	cwd := h.local.ProcessCwd(ctx, p.pid)
	if procinfo.StartMark(p.pid) != p.birth || !h.local.Foreground(p.pid) {
		return ""
	}
	h.mu.Lock()
	if h.cwds == nil {
		h.cwds = map[string]orcaCwdObservation{}
	}
	h.cwds[pane] = orcaCwdObservation{pid: p.pid, birth: p.birth, cwd: cwd, at: h.now()}
	h.mu.Unlock()
	return cwd
}

// orcaAgents names the agents Orca reports (agentType, agentIdentity) the way the node does.
var orcaAgents = map[string]string{"claude": "claude", "codex": "codex"}

// orcaStatus maps Orca's agent states to the node's: waiting is Orca's word for an agent waiting on the user, as
// blocked is.
var orcaStatus = map[string]string{
	"working": proto.StatusWorking, "blocked": proto.StatusBlocked, "waiting": proto.StatusBlocked, "done": proto.StatusDone,
}

// agent is a terminal as an agent pane. Its agent is the supported agent process in front in it (by its
// ORCA_PANE_KEY; not suspended, not in the background, not inside a herdr nested in the terminal): Orca keeps an
// agent's row (and its identity on the terminal) after the agent exits, so neither alone says one runs there. Only
// when the processes could not be listed do the row and the identity decide (for listing; writes are refused then).
//
// Its state is the row's main agent's own (a claude whose turn ended while its background subagents run is done, as
// herdr would say), except that a row blocked by a subagent waiting on the user is blocked (AgentRow.PaneState), when
// the row is of that agent and not older than its process; else terminal.agentStatus's.
func (v *orcaView) agent(t orcart.Terminal) host.Agent {
	key := t.PaneKey()
	a := host.Agent{
		PaneID: host.PaneRef{Kind: host.Orca, ID: key}.String(), WorkspaceID: t.WorktreeID, TabID: t.TabID,
		Cwd: t.WorktreePath, Title: host.StripSpinner(t.Title), RawTitle: t.Title,
	}
	row, hasRow := v.rows[key]
	ps := v.procs[key]
	// A terminal Orca re-keyed (#5547): its processes may carry either key, and Orca's row is under the new one.
	if now := v.rekeyed[key]; now != "" {
		if !hasRow {
			row, hasRow = v.rows[now]
		}
		if len(ps) == 0 {
			ps = v.procs[now]
		}
	}
	var started time.Time
	if v.procsKnown {
		if len(ps) > 0 {
			a.Agent, a.ForegroundCwd, started = ps[0].agent, ps[0].cwd, ps[0].start
		}
	} else if k := orcaAgents[t.AgentIdentity]; k != "" && hasRow && row.HasLivePty && orcaAgents[row.AgentType] == k {
		a.Agent = k
	}
	if a.Agent == "" {
		return a
	}
	a.AgentStatus = proto.StatusUnknown
	current := hasRow && orcaAgents[row.AgentType] == a.Agent &&
		(started.IsZero() || row.UpdatedAt == 0 || time.UnixMilli(row.UpdatedAt).After(started.Add(-orcaRowSlack)))
	if s := orcaStatus[row.PaneState()]; current && s != "" {
		a.AgentStatus = s
	} else if s := v.fallback[key]; s != "" {
		a.AgentStatus = s
	}
	if current {
		if p := v.paneKeyOf(row.ParentPaneKey); p != "" && p != key {
			a.ParentPaneID = host.PaneRef{Kind: host.Orca, ID: p}.String()
		}
	}
	return a
}

// paneKeyOf is the node's pane key for a pane key Orca reports (a worker's coordinator, AgentRow.ParentPaneKey): the
// key this host created a terminal under when Orca re-keyed it since (#5547), else the key as reported.
func (v *orcaView) paneKeyOf(orcaKey string) string {
	if orcaKey == "" {
		return ""
	}
	for made, now := range v.rekeyed {
		if now == orcaKey {
			return made
		}
	}
	return orcaKey
}

func localWorkspace(w orcart.Worktree) bool { return w.HostID == "" || w.HostID == "local" }

func (h *Host) Created(key string) (orcart.Terminal, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	terminal, ok := h.made[key]
	return terminal, ok
}

func (h *Host) BindCreation(key string, expected orcart.Terminal, bind func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.made[key] == expected {
		bind()
	}
}
