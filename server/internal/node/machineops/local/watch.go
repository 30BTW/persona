package local

import (
	"context"
	"sort"
	"sync"
	"time"
)

// WatchHost supplies the filesystem/git signature calculations the watcher
// polls; the root keeps the path resolution and Git command ownership.
type WatchHost interface {
	GitSignature(ctx context.Context, cwd string) string
}

// DirSigner computes a directory listing signature for the watcher.
type DirSigner interface {
	DirSignature(path, cwd string) string
}

const (
	maxFsWatchDirs = 32
	maxFsWatchGit  = 8

	fsWatchEvery  = 2 * time.Second
	gitWatchEvery = 5 * time.Second
)

// fsWatchDir is one folder to watch, as the browser names it (path and cwd).
type fsWatchDir struct {
	Path string `json:"path"`
	Cwd  string `json:"cwd"`
}

// fsWatchParams is the fs.watch request: the whole watched set replaced each call.
type fsWatchParams struct {
	Dirs       []fsWatchDir `json:"dirs"`
	Git        []string     `json:"git"`
	Generation uint64       `json:"generation,omitempty"`
}

// changedEvent is the fs.changed event.
type changedEvent struct {
	Dirs []string `json:"dirs,omitempty"`
	Git  []string `json:"git,omitempty"`
}

type dirSig struct {
	sig string
	ver uint64
}
type gitSig struct {
	sig     string
	checked time.Time
	ver     uint64
}

// Watcher holds the watched folders and the one polling goroutine.
type Watcher struct {
	host WatchHost
	dir  DirSigner

	mu   sync.Mutex
	ctx  context.Context
	emit func(changedEvent)

	dirs    map[fsWatchDir]dirSig
	git     map[string]gitSig
	stop    chan struct{}
	exited  chan struct{}
	running bool

	every, gitEvery  time.Duration
	generation       uint64
	epoch            uint64
	nextVer          uint64
	beforeSet        func()
	beforePollCommit func()
}

// NewWatcher builds a watcher over the host.
func NewWatcher(host WatchHost, dir DirSigner) *Watcher {
	return &Watcher{host: host, dir: dir}
}

// Start binds a connection: ctx ending ends any run, emit sends events.
func (w *Watcher) Start(ctx context.Context, emit func(changedEvent)) {
	w.mu.Lock()
	w.endLocked()
	w.dirs, w.git = nil, nil
	w.epoch++
	w.ctx, w.emit, w.generation = ctx, emit, 0
	if w.every == 0 {
		w.every, w.gitEvery = fsWatchEvery, gitWatchEvery
	}
	w.mu.Unlock()
}

// Set replaces the watched set.
func (w *Watcher) Set(p fsWatchParams) {
	dirs := p.Dirs
	if len(dirs) > maxFsWatchDirs {
		dirs = dirs[:maxFsWatchDirs]
	}
	gits := p.Git
	if len(gits) > maxFsWatchGit {
		gits = gits[:maxFsWatchGit]
	}
	w.mu.Lock()
	if w.ctx == nil || w.ctx.Err() != nil {
		w.mu.Unlock()
		return
	}
	if p.Generation > 0 && p.Generation < w.generation {
		w.mu.Unlock()
		return
	}
	epoch := w.epoch
	runCtx := w.ctx
	beforeSet := w.beforeSet
	nd := make(map[fsWatchDir]dirSig, len(dirs))
	ng := make(map[string]gitSig, len(gits))
	for _, d := range dirs {
		nd[fsWatchDir{Path: d.Path, Cwd: d.Cwd}] = w.dirs[fsWatchDir{Path: d.Path, Cwd: d.Cwd}]
	}
	for _, g := range gits {
		ng[g] = w.git[g]
	}
	w.mu.Unlock()

	for key, s := range nd {
		if s.sig == "" {
			nd[key] = dirSig{sig: w.dir.DirSignature(key.Path, key.Cwd)}
		}
	}
	for g, s := range ng {
		if s.sig == "" {
			ng[g] = gitSig{sig: w.host.GitSignature(runCtx, g), checked: time.Now()}
		}
	}

	if beforeSet != nil {
		beforeSet()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.epoch != epoch || w.ctx == nil || w.ctx.Err() != nil {
		return
	}
	if p.Generation > 0 && p.Generation < w.generation {
		return
	}
	if p.Generation > 0 {
		w.generation = p.Generation
	}
	for key, s := range nd {
		if s.ver == 0 {
			w.nextVer++
			s.ver = w.nextVer
			nd[key] = s
		} else if cur, ok := w.dirs[key]; ok {
			nd[key] = cur
		}
	}
	for g, s := range ng {
		if s.ver == 0 {
			w.nextVer++
			s.ver = w.nextVer
			ng[g] = s
		} else if cur, ok := w.git[g]; ok {
			ng[g] = cur
		}
	}
	w.dirs, w.git = nd, ng
	if len(nd) == 0 && len(ng) == 0 {
		w.endLocked()
		return
	}
	if !w.running {
		w.running = true
		w.stop, w.exited = make(chan struct{}), make(chan struct{})
		go w.run(w.ctx, w.stop, w.exited, w.every, w.gitEvery)
	}
}

func (w *Watcher) endLocked() {
	if w.running {
		close(w.stop)
		w.running = false
	}
}

// Close drops the set and ends the run.
func (w *Watcher) Close() {
	w.mu.Lock()
	w.ctx, w.emit = nil, nil
	w.dirs, w.git, w.generation = nil, nil, 0
	w.epoch++
	w.endLocked()
	w.mu.Unlock()
}

func (w *Watcher) run(ctx context.Context, stop <-chan struct{}, exited chan<- struct{}, every, gitEvery time.Duration) {
	defer close(exited)
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			w.mu.Lock()
			if w.running && w.stop == stop {
				w.endLocked()
			}
			w.mu.Unlock()
			return
		case <-stop:
			return
		case <-tick.C:
		}
		w.poll(ctx, stop, every, gitEvery)
	}
}

func (w *Watcher) poll(ctx context.Context, stop <-chan struct{}, every, gitEvery time.Duration) {
	type dirSnap struct {
		key fsWatchDir
		ver uint64
	}
	type gitSnap struct {
		g   string
		ver uint64
	}
	w.mu.Lock()
	if !w.running || w.stop != stop || ctx.Err() != nil {
		w.mu.Unlock()
		return
	}
	beforePollCommit := w.beforePollCommit
	dirs := make([]dirSnap, 0, len(w.dirs))
	for key, s := range w.dirs {
		dirs = append(dirs, dirSnap{key: key, ver: s.ver})
	}
	var gits []gitSnap
	for g, s := range w.git {
		if time.Since(s.checked) >= gitEvery-every/2 {
			gits = append(gits, gitSnap{g: g, ver: s.ver})
		}
	}
	w.mu.Unlock()

	var ch changedEvent
	dsig := make(map[fsWatchDir]string, len(dirs))
	for _, snap := range dirs {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		default:
		}
		dsig[snap.key] = w.dir.DirSignature(snap.key.Path, snap.key.Cwd)
	}
	gsig := make(map[string]string, len(gits))
	for _, snap := range gits {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		default:
		}
		gsig[snap.g] = w.host.GitSignature(ctx, snap.g)
	}

	if beforePollCommit != nil {
		beforePollCommit()
	}

	w.mu.Lock()
	if !w.running || w.stop != stop || ctx.Err() != nil {
		w.mu.Unlock()
		return
	}
	for _, snap := range dirs {
		sig, ok := dsig[snap.key]
		if !ok {
			continue
		}
		if old, ok := w.dirs[snap.key]; ok && old.ver == snap.ver && old.sig != sig {
			w.dirs[snap.key] = dirSig{sig: sig, ver: old.ver}
			ch.Dirs = append(ch.Dirs, snap.key.Path)
		}
	}
	for _, snap := range gits {
		sig, ok := gsig[snap.g]
		if !ok {
			continue
		}
		if old, ok := w.git[snap.g]; ok && old.ver == snap.ver {
			if old.sig != sig {
				ch.Git = append(ch.Git, snap.g)
			}
			w.git[snap.g] = gitSig{sig: sig, checked: time.Now(), ver: old.ver}
		}
	}
	emit := w.emit
	w.mu.Unlock()

	select {
	case <-stop:
		return
	default:
	}
	if (len(ch.Dirs) > 0 || len(ch.Git) > 0) && emit != nil && ctx.Err() == nil {
		sort.Strings(ch.Dirs)
		sort.Strings(ch.Git)
		emit(ch)
	}
}
