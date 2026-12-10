package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	socketCheckEvery = 15 * time.Second
	socketProbeWait  = 300 * time.Millisecond
	socketLockWait   = 2 * time.Second
	keptPoll         = 250 * time.Millisecond
)

// socketOwner serializes writes to the local endpoints. A resident holds the
// run lock until exit. Standalone takes the same lock for each write transaction.
type socketOwner struct {
	mu       sync.Mutex
	lockPath string
	lock     *os.File
	closed   bool
	kept     map[string]*keptSocket // Unix residents retain listeners across views and exec
}

func lockSocketRun(ctx context.Context, path string, wait time.Duration) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := link.LockFileHandle(path, false)
		if !errors.Is(err, link.ErrLocked) || !time.Now().Before(deadline) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (o *socketOwner) write(ctx context.Context, wait time.Duration, change func() error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return net.ErrClosed
	}
	if o.lock == nil {
		f, err := lockSocketRun(ctx, o.lockPath, wait)
		if err != nil {
			return fmt.Errorf("node socket write lock %s: %w", o.lockPath, err)
		}
		defer f.Close()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return change()
}

// socketBinding records the directory entry created by bind. A view and every
// connection it accepts keep this identity even after the path changes.
type socketBinding struct {
	path          string
	ln            *osproc.UnixListener
	boundFileInfo os.FileInfo
}

type socketView struct {
	net.Listener
	*socketBinding
}

// socketEntry never follows the final path component. Snapshot the identity
// before probing, including on Windows where SameFile first loads it lazily.
func socketEntry(path string) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case fi.Mode()&os.ModeSocket == 0:
		return nil, fmt.Errorf("preserving %s: path is not a socket (%s)", path, fi.Mode())
	case !os.SameFile(fi, fi):
		return nil, fmt.Errorf("cannot identify socket at %s", path)
	default:
		return fi, nil
	}
}

func (b *socketBinding) matchesPath() bool {
	fi, err := socketEntry(b.path)
	return err == nil && os.SameFile(fi, b.boundFileInfo)
}

// probeSocket checks only an unfamiliar entry. The optional application probe
// is for standby's ping contract. Any other socket must explicitly refuse.
func probeSocket(ctx context.Context, path string, ping func(net.Conn) bool) error {
	dialer := net.Dialer{Timeout: socketProbeWait}
	c, err := dialer.DialContext(ctx, "unix", path)
	if connectionRefused(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("preserving %s: probing socket: %w", path, err)
	}
	defer c.Close()
	if ping != nil {
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		defer stop()
		if !ping(c) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("preserving %s: a node is already listening", path)
}

// removeSocketEntry changes only the entry observed under the run lock. The
// second lookup also detects changes by programs that do not take the lock.
func removeSocketEntry(path string, observed os.FileInfo) error {
	now, err := socketEntry(path)
	if err != nil {
		return err
	}
	if (observed == nil && now != nil) || (observed != nil && !os.SameFile(observed, now)) {
		return fmt.Errorf("preserving %s: socket path changed during check", path)
	}
	if now != nil {
		return os.Remove(path)
	}
	return nil
}

// bindSocket runs inside the write gate. A failed bind or permission check
// never publishes a binding. A listener close must never unlink a later entry.
func bindSocket(ctx context.Context, path string, observed os.FileInfo, hook bool) (*socketBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hook {
		if err := prepareNodeSocketDir(path); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := removeSocketEntry(path, observed); err != nil {
		return nil, err
	}
	raw, err := osproc.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	ln := raw.(*osproc.UnixListener)
	ln.SetUnlinkOnClose(false)
	fi, err := socketEntry(path)
	if err == nil && fi == nil {
		err = os.ErrNotExist
	}
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("recording binding at %s: %w", path, err)
	}
	b := &socketBinding{path: path, ln: ln, boundFileInfo: fi}
	err = os.Chmod(path, 0o600)
	if err == nil && hook {
		err = verifyNodeSocketDACL(path)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		b.discard()
		return nil, err
	}
	if !b.matchesPath() {
		_ = ln.Close()
		return nil, fmt.Errorf("socket path %s changed during bind", path)
	}
	return b, nil
}

// discard rolls back an unpublished binding, still under the write gate.
func (b *socketBinding) discard() {
	_ = b.ln.Close()
	_ = removeSocketEntry(b.path, b.boundFileInfo)
}

func (o *socketOwner) listenLocked(ctx context.Context, path string, hook bool, current *socketView, ping func(net.Conn) bool, afterProbe func()) (*socketView, error) {
	fi, err := socketEntry(path)
	if err != nil {
		return nil, err
	}
	if current != nil && os.SameFile(fi, current.boundFileInfo) {
		return current, nil
	}
	if k := o.kept[path]; k != nil && os.SameFile(fi, k.boundFileInfo) {
		return &socketView{Listener: k.view(), socketBinding: k.socketBinding}, nil
	}
	if fi != nil {
		if err := probeSocket(ctx, path, ping); err != nil {
			return nil, err
		}
	}
	if afterProbe != nil {
		afterProbe()
	}
	b, err := bindSocket(ctx, path, fi, hook)
	if err != nil {
		return nil, err
	}
	return o.keepLocked(b), nil
}

func (o *socketOwner) keepLocked(b *socketBinding) *socketView {
	if o.kept == nil {
		return &socketView{Listener: b.ln, socketBinding: b}
	}
	k := &keptSocket{socketBinding: b}
	old := o.kept[b.path]
	o.kept[b.path] = k
	if old != nil {
		old.close()
	}
	return &socketView{Listener: k.view(), socketBinding: b}
}

// claimStandaloneSockets checks both paths before binding either, and rolls
// back a partial bind before releasing the lock. The live pair claims the
// endpoints while standalone serves, leaving the run lock available to a
// resident that starts later.
func claimStandaloneSockets(hook, runtime *socketWatch) error {
	return hook.owner.write(hook.ctx, socketLockWait, func() error {
		watches := [2]*socketWatch{hook, runtime}
		var existing [2]os.FileInfo
		for i, w := range watches {
			fi, err := socketEntry(w.path)
			if err != nil {
				return err
			}
			if fi != nil {
				if err := probeSocket(w.ctx, w.path, nil); err != nil {
					return err
				}
			}
			existing[i] = fi
		}
		h, err := bindSocket(hook.ctx, hook.path, existing[0], true)
		if err != nil {
			return err
		}
		r, err := bindSocket(runtime.ctx, runtime.path, existing[1], false)
		if err != nil {
			h.discard()
			return err
		}
		hook.view = hook.owner.keepLocked(h)
		runtime.view = runtime.owner.keepLocked(r)
		return nil
	})
}

// socketWatch gives the periodic check and requests from other goroutines a
// single worker. Replacing a view stops its accept loop. Its accepted streams
// still run with the service context and their own binding.
type socketWatch struct {
	ctx   context.Context
	owner *socketOwner
	path  string
	hook  bool
	view  *socketView // set at startup, then owned by run
	wake  chan struct{}
	logf  func(string, ...any)
}

func (w *socketWatch) check(wait time.Duration) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if w.view != nil && w.view.matchesPath() {
		return nil
	}
	return w.owner.write(w.ctx, wait, func() error {
		view, err := w.owner.listenLocked(w.ctx, w.path, w.hook, w.view, nil, nil)
		if err != nil {
			return err
		}
		if w.view != nil && w.view != view {
			_ = w.view.Close()
		}
		w.view = view
		return nil
	})
}

func (w *socketWatch) run(serve func(*socketView)) {
	defer func() {
		if w.view != nil {
			_ = w.view.Close()
		}
	}()
	tick := time.NewTicker(socketCheckEvery)
	defer tick.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-tick.C:
		case <-w.wake:
		}
		// A tick and an early request already waiting share this check.
		select {
		case <-tick.C:
		default:
		}
		select {
		case <-w.wake:
		default:
		}
		previous := w.view
		if err := w.check(0); err != nil {
			if w.ctx.Err() == nil {
				w.logf("check socket %s: %v", w.path, err)
			}
		} else if w.view != previous {
			serve(w.view)
			w.logf("recovered socket listener at %s", w.path)
		}
	}
}

// Kept sockets stay listening between standby and hub connections. Closing a
// view stops that owner accepting and leaves the backlog for the next owner.
type keptSocket struct {
	*socketBinding
	accept  sync.Mutex // one Accept at a time, across every view
	mu      sync.Mutex // pending, closed
	pending []net.Conn // accepted for a view that closed meanwhile, for the next view
	closed  bool
}

// quiesceKept runs with the writer gate held. It stops all views accepting
// and keeps new connections in the kernel backlog while the image changes.
func (o *socketOwner) quiesceKept() (release func()) {
	for _, k := range o.kept {
		k.accept.Lock()
		k.mu.Lock()
		for _, c := range k.pending {
			_ = c.Close()
		}
		k.pending = nil
		k.mu.Unlock()
	}
	return func() {
		for _, k := range o.kept {
			k.accept.Unlock()
		}
	}
}

func (k *keptSocket) canHandover() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return !k.closed && k.matchesPath()
}

func (k *keptSocket) close() {
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		return
	}
	k.closed = true
	pending := k.pending
	k.pending = nil
	k.mu.Unlock()
	for _, c := range pending {
		_ = c.Close()
	}
	_ = k.ln.Close()
}

func (k *keptSocket) view() *keptListenerView {
	return &keptListenerView{k: k, done: make(chan struct{})}
}

// keptListenerView is one owner's listener on a kept socket.
type keptListenerView struct {
	k    *keptSocket
	once sync.Once
	done chan struct{}
}

func (v *keptListenerView) isClosed() bool {
	select {
	case <-v.done:
		return true
	default:
		return false
	}
}

func (v *keptListenerView) Accept() (net.Conn, error) {
	for {
		c, err := v.acceptOnce()
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return c, err
		}
	}
}

func (v *keptListenerView) acceptOnce() (net.Conn, error) {
	k := v.k
	k.accept.Lock()
	defer k.accept.Unlock()
	k.mu.Lock()
	if k.closed || v.isClosed() {
		k.mu.Unlock()
		return nil, net.ErrClosed
	}
	if len(k.pending) > 0 {
		c := k.pending[0]
		k.pending = k.pending[1:]
		k.mu.Unlock()
		return c, nil
	}
	k.mu.Unlock()
	_ = k.ln.SetDeadline(time.Now().Add(keptPoll))
	c, err := k.ln.Accept()
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case k.closed:
		_ = c.Close()
	case v.isClosed():
		k.pending = append(k.pending, c)
	default:
		return c, nil
	}
	return nil, net.ErrClosed
}

// Close stops this view; the socket keeps listening for the next one.
func (v *keptListenerView) Close() error {
	v.once.Do(func() { close(v.done) })
	return nil
}

func (v *keptListenerView) Addr() net.Addr { return v.k.ln.Addr() }
