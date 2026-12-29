package codexhome

import (
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
)

// PaneQuery is the resolved identity question for one Codex pane. Fields are
// unexported; the node builds it through NewPaneQuery and the core reads them.
type PaneQuery struct {
	home     string
	reported string
	bound    string
	title    string
	hook     string

	waiting  bool
	verified bool
	moved    bool
}

// NewPaneQuery builds a pane identity query.
func NewPaneQuery(home, reported, bound, title, hook string, waiting, verified, moved bool) PaneQuery {
	return PaneQuery{
		home: home, reported: reported, bound: bound, title: title, hook: hook,
		waiting: waiting, verified: verified, moved: moved,
	}
}

// PaneMatch is the resolved pane identity.
type PaneMatch struct {
	id     string
	named  string
	titled string
	// register is the thread id or named stands for. The node must register it
	// at the original point in the read, its rollout written or not; the pure
	// decision never writes the registry itself.
	register OwnerThread
}

// NewPaneMatch builds a pane match.
func NewPaneMatch(id, named, titled string) PaneMatch {
	return PaneMatch{id: id, named: named, titled: titled}
}

// ID is the resolved public thread id.
func (m PaneMatch) ID() string { return m.id }

// Named is the thread name the pane reported.
func (m PaneMatch) Named() string { return m.named }

// Titled is the thread id discovered from the pane title.
func (m PaneMatch) Titled() string { return m.titled }

// Registration is the thread the caller should register, ok false when there is none. path is empty while its rollout
// is not known: the thread still needs its home on record.
func (m PaneMatch) Registration() (home, thread, path string, ok bool) {
	return m.register.home, m.register.thread, m.register.path, m.register.thread != ""
}

// PaneEvidence is the directory/registry snapshot collected once by the node
// before the pure pane identity decision. It carries values only. The reads
// the rewrite and title branches alone need are passed to ResolvePane as
// individual step functions rather than collected into a port, reader struct
// or interface.
type PaneEvidence struct {
	legacyHome string // the pre-canonicalization Codex home
	// rolloutByID and rolloutByForkParent are one immutable rollout snapshot.
	rolloutByID         map[string]string
	rolloutByForkParent map[string][]string
	pids                []int       // the pane's foreground/known writer pids, to inspect for open rollouts
	reported            OwnerThread // what the pane's reported id stands for
	hook, bound         OwnerThread // the home-local sources the registry resolves for the query's hook and bound ids
}

// NewPaneEvidence builds the evidence. A thread the node did not find is the zero OwnerThread.
func NewPaneEvidence(legacyHome string, rolloutByID map[string]string, rolloutByForkParent map[string][]string, pids []int,
	reported, hook, bound OwnerThread,
) PaneEvidence {
	return PaneEvidence{legacyHome: legacyHome, rolloutByID: rolloutByID, rolloutByForkParent: rolloutByForkParent,
		pids: pids, reported: reported, hook: hook, bound: bound}
}

// ResolvePane identifies the thread a Codex pane shows, following rollout
// rewrites, title renames and the reported/bound/hook ids. It is the pure
// decision body. The rewrite and title branches receive the node's host reads
// as direct step functions; a rollout registration is returned for the caller
// to write at the same point in the lookup.
func ResolvePane(q PaneQuery, a host.Agent, taken map[string]host.Agent, ev PaneEvidence,
	rolloutPath func(home, id string) string,
	forkParent func(home, path string) (forkedFrom string, sub bool),
	openRollouts func(pids []int) (map[int][]string, bool),
	titleThread func(home string, a host.Agent) string,
	byTitle func(home string, a host.Agent, prefer string, taken map[string]host.Agent) (id string, claimed bool),
	threadTitle func(home, id string) string,
	threadFormerlyNamed func(home, id string, match func(string) bool) bool,
) PaneMatch {
	id, path, rewritten := q.reported, ev.reported.path, false
	if id != "" {
		id = ev.reported.thread
		if nextID, nextPath, ancestors := followRewrite(q, ev, id, path, taken,
			rolloutPath, forkParent, openRollouts, threadTitle, threadFormerlyNamed); len(ancestors) > 0 {
			id, path, rewritten = nextID, nextPath, true
			if _, match, ok := codexrewrite.TitleName(a.Title); ok && codexrewrite.MatchesAncestorTitle(ancestors, match,
				func(t string) string { return threadTitle(q.home, t) },
				func(t string, m func(string) bool) bool { return threadFormerlyNamed(q.home, t, m) }) {
				a.Title = ""
			}
		}
		// A rename can leave the former title on screen. When another thread
		// still uses that name, neither title lookup should take its rollout.
		if _, match, ok := codexrewrite.TitleName(a.Title); ok && path != "" && (id == q.reported || rewritten) &&
			threadFormerlyNamed(q.home, id, match) && (q.hook == "" || q.hook == SourceID(q.home, id, ev.legacyHome)) {
			a.Title = ""
		}
	}
	if q.hook != "" {
		if titled := titleThread(q.home, a); titled != "" && (titled != q.hook || q.reported == "") {
			return PaneMatch{id: titled, titled: titled}
		}
	}
	if id != "" && !q.verified && path == "" {
		return PaneMatch{}
	}
	if q.waiting {
		m := PaneMatch{titled: titleThread(q.home, a)}
		if id != "" {
			m.named, m.register = publicThread(q.home, id, "", ev.legacyHome)
		} else if m.titled == "" {
			m.named = q.hook
		}
		return m
	}
	sub := id != q.reported
	if id == "" {
		id = q.bound
	}
	if named, claimed := byTitle(q.home, a, id, taken); named != "" {
		if id != named && (q.hook == "" || q.reported == "" || SourceID(q.home, named, ev.legacyHome) != q.hook) {
			id, path = named, ""
		}
	} else if claimed {
		return PaneMatch{}
	} else if _, match, ok := codexrewrite.TitleName(a.Title); ok && (q.hook == "" || q.reported != "") {
		if q.moved || (!sub && id != "" && threadTitle(q.home, id) != "" && !threadFormerlyNamed(q.home, id, match)) {
			return PaneMatch{}
		}
	}
	if id == "" {
		return PaneMatch{}
	}
	public, register := publicThread(q.home, id, path, ev.legacyHome)
	return PaneMatch{id: public, register: register}
}

// publicThread is the id a thread lists under and what to register for it. A kept row can report an id that is public
// already: it stands for itself.
func publicThread(home, id, path, legacy string) (string, OwnerThread) {
	if strings.HasPrefix(id, "c0de-") {
		return id, OwnerThread{}
	}
	return SourceID(home, id, legacy), NewOwnerThread(home, id, path)
}

// followRewrite walks the fork/rewrite chain from the reported thread to the
// deepest live descendant, using hook/bound ids, the rollout snapshot and the
// processes holding rollouts open.
func followRewrite(q PaneQuery, ev PaneEvidence, id, path string, taken map[string]host.Agent,
	rolloutPath func(home, id string) string,
	forkParent func(home, path string) (forkedFrom string, sub bool),
	openRollouts func(pids []int) (map[int][]string, bool),
	threadTitle func(home, id string) string,
	threadFormerlyNamed func(home, id string, match func(string) bool) bool,
) (string, string, []string) {
	legacy := ev.legacyHome
	// One immutable published snapshot for the whole walk, matching the node
	// core that loaded it once before resolving path/children.
	byID, byForkParent := ev.rolloutByID, ev.rolloutByForkParent
	hookThread, hookPath := ev.hook.thread, ev.hook.path
	boundThread, boundPath := ev.bound.thread, ev.bound.path
	pathOf := func(tid string) string {
		if cached := byID[tid]; cached != "" {
			return cached
		}
		if tid == hookThread && hookPath != "" {
			return hookPath
		}
		if tid == boundThread && boundPath != "" {
			return boundPath
		}
		return rolloutPath(q.home, tid)
	}
	var probed, readable bool
	var open map[string]bool
	processHolds := func(tid, _ string) (bool, bool) {
		if !probed {
			probed = true
			if len(ev.pids) > 0 {
				open, readable = codexrewrite.CollectOpenThreads(ev.pids, q.home, func() (map[int][]string, bool) {
					return openRollouts(ev.pids)
				})
			}
		}
		return open[tid], readable
	}
	childrenOf := func(parent string) []string { return byForkParent[parent] }
	parentOf := func(tid string) string {
		if candidate := pathOf(tid); candidate != "" {
			if forkedFrom, sub := forkParent(q.home, candidate); !sub && forkedFrom != "" && forkedFrom != tid {
				return forkedFrom
			}
		}
		return ""
	}
	return codexrewrite.Resolve(id, path, hookThread, boundThread, childrenOf, parentOf, pathOf,
		func(tid string) bool { _, used := taken[SourceID(q.home, tid, legacy)]; return used }, processHolds)
}
