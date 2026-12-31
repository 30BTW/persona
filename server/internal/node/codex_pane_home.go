package node

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
)

// Herdr names the raw thread. A running process identifies its home; without one
// use a unique indexed rollout, or verify a legacy rollout before claiming it.
func (n *Node) codexPaneOwner(a host.Agent, reported, bound string) (home string, verified bool) {
	r := n.codices
	if r == nil {
		return n.codexHome(), true
	}
	if kind := host.ParsePane(a.PaneID).Kind; kind != host.Herdr && kind != host.HerdrCore {
		if reported == "" && bound != "" {
			if s, ok := n.codexSource(bound); ok && s.home != "" {
				return s.home, true
			}
		}
		return n.codexPaneHome(a.PaneID), true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	paneHome := r.byPane[a.PaneID]
	var boundHome string
	boundOK, boundUsable := false, false
	if reported == "" && bound != "" {
		if s, ok := r.threads[bound]; ok {
			boundOK = true
			boundUsable = s.path != "" || bound != s.thread
			boundHome = s.home
		}
	}
	var matches []codexhome.OwnerThread
	if reported != "" {
		for _, s := range r.threads {
			if s.thread == reported && s.path != "" {
				matches = append(matches, codexhome.NewOwnerThread(s.home, s.thread, s.path))
			}
		}
	}
	_, _, titleNamed := codexrewrite.TitleName(a.Title)
	decision := codexhome.ResolveHerdrOwner(codexhome.NewHerdrOwnerFacts(
		paneHome, boundHome, boundOK, boundUsable, matches, reported == "",
		len(r.config.Homes) > 1, titleNamed, n.codexHome()))
	return decision.Home(), decision.Verified()
}

type codexPaneQuery struct {
	home, reported, bound, title, taken string
	waiting, verified, moved            bool

	hook string
}

type codexPaneMatch struct {
	id, named, titled string
}

type codexPaneRead struct {
	query   codexPaneQuery
	started time.Time
	done    chan struct{}
	result  codexPaneMatch
}

// codexPaneReadRetry is the cooldown before an unfinished pane lookup may be superseded by a fresh bounded read,
// so a wedged syscall or stale query does not leave a recovered pane unlisted indefinitely.
const codexPaneReadRetry = 5 * time.Second

// codexPaneMaxInflight bounds concurrent unfinished lookups for a single pane so one permanently wedged mount
// cannot exhaust codexPaneReadSlots for healthy panes.
const codexPaneMaxInflight = 2

type codexPaneReads struct {
	sync.Mutex
	pending  map[string]*codexPaneRead
	inflight map[string]int
	retry    time.Duration // zero uses codexPaneReadRetry
}

// Reserve work for live panes even when every history-index worker is already in a slow filesystem.
var codexPaneReadSlots = make(chan struct{}, 8)

// A timed-out observation is consumed by the next refresh, or retired when
// the pane disappears. An unfinished syscall continues to count against the global limit.
func (p *codexPaneReads) retain(panes []host.Agent) {
	p.Lock()
	defer p.Unlock()
	for id, read := range p.pending {
		if !slices.ContainsFunc(panes, func(a host.Agent) bool { return a.PaneID == id }) {
			select {
			case <-read.done:
				delete(p.pending, id)
			default:
				if time.Since(read.started) >= cmp.Or(p.retry, codexPaneReadRetry) {
					delete(p.pending, id)
				}
			}
		}
	}
}

// Even an old/archived thread can be the current pane. Its history and title lookups
// can block in the filesystem. Share one outstanding lookup per pane, limit workers
// across nodes, supersede an expired pending read after a bounded cooldown, and never
// reuse another pane identity's result after a timeout.
func (n *Node) codexPaneIdentity(a host.Agent, bound string, waiting bool, taken map[string]host.Agent, deadline time.Time) (codexPaneMatch, bool) {
	return n.codexPaneIdentityWith(a, bound, waiting, taken, deadline, "")
}

func (n *Node) codexPaneIdentityWith(a host.Agent, bound string, waiting bool, taken map[string]host.Agent, deadline time.Time, ignoreHookID string) (codexPaneMatch, bool) {
	hook, reported := n.codexHookPane(a), a.SessionID()
	if ignoreHookID != "" && hook == ignoreHookID {
		hook = ""
	}
	if reported == "" && hook != "" {
		bound = hook
	} else if n.codices != nil && bound != "" && n.otherProduct(bound) {
		bound = "" // a switch from another engine started this Codex in that session's pane (#34362): not its thread
	}
	q := codexPaneQuery{reported: reported, bound: bound, title: a.Title, waiting: waiting, hook: hook}
	q.home, q.verified = n.codexPaneOwner(a, q.reported, bound)
	if q.home == "" {
		return codexPaneMatch{}, false
	}
	if q.reported == "" && bound != "" {
		if n.state != nil {
			if st, ok := n.state.Get(bound); ok {
				q.moved = st.Pane() != "" && st.Pane() != a.PaneID
			}
		}
		if source, ok := n.codexSource(bound); ok && source.home == q.home {
			q.bound = source.thread // a pane binding is already a public ID
		} else if n.codices != nil && strings.HasPrefix(bound, "c0de-") {
			return codexPaneMatch{}, false
		}
	}
	if _, _, ok := codexrewrite.TitleName(a.Title); ok || (q.reported != "" && n.hasCodexRewriteCandidate(q.home, q.reported, q.hook, q.bound)) {
		q.taken = strings.Join(slices.Sorted(maps.Keys(taken)), "\x00")
	}
	if n.codices == nil {
		return n.readCodexPane(q, a, taken), true
	}
	p := &n.codices.paneReads
	p.Lock()
	if p.pending == nil {
		p.pending = make(map[string]*codexPaneRead)
	}
	read := p.pending[a.PaneID]
	if read != nil {
		select {
		case <-read.done:
			delete(p.pending, a.PaneID)
			if read.query == q {
				p.Unlock()
				return read.result, true
			}
			read = nil
		default:
			if time.Since(read.started) >= cmp.Or(p.retry, codexPaneReadRetry) && p.inflight[a.PaneID] < codexPaneMaxInflight {
				// Cooldown elapsed: allow a fresh bounded lookup while per-pane and global caps hold.
				read = nil
			} else if read.query != q {
				p.Unlock()
				return codexPaneMatch{}, false
			}
		}
	}
	if read == nil {
		if p.inflight[a.PaneID] >= codexPaneMaxInflight {
			p.Unlock()
			return codexPaneMatch{}, false
		}
		select {
		case codexPaneReadSlots <- struct{}{}:
		default:
			p.Unlock()
			return codexPaneMatch{}, false
		}
		if p.inflight == nil {
			p.inflight = make(map[string]int)
		}
		p.inflight[a.PaneID]++
		read = &codexPaneRead{query: q, started: time.Now(), done: make(chan struct{})}
		p.pending[a.PaneID] = read
		var used map[string]host.Agent
		if q.taken != "" {
			used = maps.Clone(taken) // the host merge continues after its wait expires
		}
		paneID := a.PaneID
		go func() {
			defer func() {
				p.Lock()
				if p.inflight[paneID] > 1 {
					p.inflight[paneID]--
				} else {
					delete(p.inflight, paneID)
				}
				p.Unlock()
				<-codexPaneReadSlots
			}()
			read.result = n.readCodexPane(q, a, used)
			close(read.done)
		}()
	}
	p.Unlock()
	if !localpath.WaitWithin(read.done, read.started, deadline, codexhome.DefaultScanWait) {
		return codexPaneMatch{}, false
	}
	p.Lock()
	if p.pending[a.PaneID] == read {
		delete(p.pending, a.PaneID)
	}
	p.Unlock()
	return read.result, true
}

func (n *Node) readCodexPane(q codexPaneQuery, a host.Agent, taken map[string]host.Agent) codexPaneMatch {
	qcore := codexhome.NewPaneQuery(q.home, q.reported, q.bound, q.title, q.hook, q.waiting, q.verified, q.moved)
	legacy, pids := n.legacyCodexHome(), n.codexRewritePIDs(a)
	var reported, hook, bound codexhome.OwnerThread
	if q.reported != "" {
		thread, path := mainThreadRollout(q.home, q.reported)
		reported = codexhome.NewOwnerThread(q.home, thread, path)
	}
	if source, ok := n.codexSource(q.hook); ok && source.home == q.home {
		hook = codexhome.NewOwnerThread(q.home, source.thread, source.path)
	}
	if source, ok := n.codexSource(q.bound); ok && source.home == q.home {
		bound = codexhome.NewOwnerThread(q.home, source.thread, source.path)
	}
	var byID map[string]string
	var byForkParent map[string][]string
	if snap := rolloutCacheFor(q.home).published.Load(); snap != nil {
		byID, byForkParent = snap.byID, snap.byForkParent
	}
	ev := codexhome.NewPaneEvidence(legacy, byID, byForkParent, pids, reported, hook, bound)
	m := codexhome.ResolvePane(qcore, a, taken, ev,
		rolloutPath,
		func(home, path string) (string, bool) {
			meta := metaOf(home, path)
			return meta.forkedFrom, meta.sub
		},
		func(pids []int) (map[int][]string, bool) {
			procs := make([]codexProcess, len(pids))
			for i, pid := range pids {
				procs[i] = codexProcess{pid: pid}
			}
			return scanOpenRolloutsOS(procs)
		},
		n.codexTitleThread,
		n.codexByTitle,
		threadTitle,
		threadFormerlyNamed,
	)
	match := codexPaneMatch{id: m.ID(), named: m.Named(), titled: m.Titled()}
	if home, thread, path, ok := m.Registration(); ok && n.codices != nil {
		// A home the registry refuses names no session.
		if public := n.registerCodex(home, thread, path); match.named != "" {
			match.named = public
		} else {
			match.id = public
		}
	}
	return match
}

func (n *Node) hasCodexRewriteCandidate(home, reported, hook, bound string) bool {
	if snap := rolloutCacheFor(home).published.Load(); snap != nil && len(snap.byForkParent[reported]) > 0 {
		return true
	}
	pub := codexSourceID(home, reported, n.legacyCodexHome())
	return codexhome.RewriteCandidate(pub, hook, bound)
}

func (n *Node) codexRewritePIDs(a host.Agent) []int {
	var pids []int
	add := func(pid int) {
		if pid > 0 && !slices.Contains(pids, pid) {
			pids = append(pids, pid)
		}
	}
	add(a.ForegroundPID)
	if n.codices != nil {
		n.codices.mu.Lock()
		rpid, start := n.codices.byPanePID[a.PaneID], n.codices.byPanePIDStart[a.PaneID]
		n.codices.mu.Unlock()
		if rpid > 0 && (start == "" || procStartMarkOf(rpid) == start) {
			add(rpid)
		}
	}
	n.mu.Lock()
	cached := n.codexPanePIDs[a.PaneID]
	n.mu.Unlock()
	if cached.pid > 0 && (cached.start == "" || procStartMark(cached.pid) == cached.start) {
		add(cached.pid)
	}
	return pids
}
