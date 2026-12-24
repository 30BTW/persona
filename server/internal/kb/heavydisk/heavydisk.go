// Package heavydisk is the cooperative lock that heavy disk work on a knowledge data directory takes before it starts:
// a full-archive scan, a compression pass, a search index build, a disk-use walk. Tools outside Persona that load the
// same disk (a host backup or snapshot of the directory) take the same lock with flock(2) on the same file, so the two
// never saturate the disk together.
//
// The lock file's inode is the contract shared with those tools: two processes exclude each other only while they
// lock the same inode. So the file is opened without O_TRUNC, created only when missing (mode 0600), never renamed,
// recreated or removed, and its mode is never changed; release is LOCK_UN and close, nothing else. An existing
// read-only file owned by the same user is opened read-only, which is all flock(2) needs for an exclusive lock.
//
// Taking the lock never waits: a holder elsewhere is ErrBusy, and the caller defers its work to a later round.
// Holders inside one process share one hold (Lock counts them), so the process's own concurrency limits still decide
// how much of its heavy work runs at once; the lock only keeps other processes out. On platforms without flock(2)
// the lock counts holders in-process and never excludes another process.
//
//persona:layer library
package heavydisk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// FileName is the lock file's name at the top of a data directory.
const FileName = ".heavy-disk.lock"

// EnvPath overrides the lock file's path, for a host whose backup tool locks one file of its own choosing.
const EnvPath = "PERSONA_HEAVY_DISK_LOCK"

// ErrBusy is another process holding the lock. It is a deferral, never a failure: the work stays due.
var ErrBusy = errors.New("heavy-disk lock is held by another process")

// PathFor is the lock file for dataDir: EnvPath when getenv gives it a value, else FileName in dataDir. A nil getenv
// reads no override.
func PathFor(dataDir string, getenv func(string) string) string {
	if getenv != nil {
		if p := getenv(EnvPath); p != "" {
			return filepath.Clean(p)
		}
	}
	return filepath.Join(dataDir, FileName)
}

// Lock is one lock file and this process's holders of it. Its zero value is not usable; New makes one.
type Lock struct {
	path string

	mu      sync.Mutex
	f       *os.File // the locked descriptor while holders > 0; nil on platforms without flock(2)
	holders int
}

// New is the lock at path. It touches nothing on disk until the first TryAcquire.
func New(path string) *Lock { return &Lock{path: path} }

// Path is the lock file's path.
func (l *Lock) Path() string { return l.path }

// TryAcquire takes the lock without waiting: ErrBusy when another process holds it, ctx's error when ctx is done,
// the open or flock error otherwise (the caller decides whether to run without the lock). Each Hold it returns must
// be released once; the file is unlocked when the last holder in this process releases.
func (l *Lock) TryAcquire(ctx context.Context) (*Hold, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holders == 0 {
		f, err := tryLock(l.path)
		if err != nil {
			return nil, err
		}
		l.f = f
	}
	l.holders++
	return &Hold{l: l}, nil
}

func (l *Lock) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders--
	if l.holders == 0 {
		unlock(l.f)
		l.f = nil
	}
}

// Hold is one holder's share of the lock.
type Hold struct {
	l    *Lock
	once sync.Once
}

// Release gives the share back; a second call does nothing. A nil Hold does nothing.
func (h *Hold) Release() {
	if h == nil {
		return
	}
	h.once.Do(h.l.release)
}

// Session is one heavy job's claim on the lock that it can give back while it waits (for a quiet moment, at a safe
// boundary) and must take again before it touches the disk again. It is safe for concurrent use; a nil Session
// does nothing, so code that runs both with and without the lock calls it unconditionally.
type Session struct {
	l  *Lock
	mu sync.Mutex
	h  *Hold
}

// Begin takes the lock for a job: TryAcquire's errors, or a Session that holds it.
func (l *Lock) Begin(ctx context.Context) (*Session, error) {
	h, err := l.TryAcquire(ctx)
	if err != nil {
		return nil, err
	}
	return &Session{l: l, h: h}, nil
}

// Pause gives the lock back while the job waits; it does nothing when the session holds nothing.
func (s *Session) Pause() {
	if s == nil {
		return
	}
	s.mu.Lock()
	h := s.h
	s.h = nil
	s.mu.Unlock()
	h.Release()
}

// Resume takes the lock back after Pause: nil when the session holds it again (or never paused), TryAcquire's error
// otherwise, ErrBusy when another process took it meanwhile. The job stops at once on an error.
func (s *Session) Resume(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.h != nil {
		return nil
	}
	h, err := s.l.TryAcquire(ctx)
	if err != nil {
		return err
	}
	s.h = h
	return nil
}

// End releases what the session still holds; the session holds nothing after it.
func (s *Session) End() { s.Pause() }

// Held reports whether the session holds its share now.
func (s *Session) Held() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h != nil
}

type sessionKey struct{}

// WithSession carries s to the yield points deeper in a job (an index update's batch boundaries).
func WithSession(ctx context.Context, s *Session) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionKey{}, s)
}

// SessionFrom is the session WithSession put on ctx, or nil.
func SessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}
