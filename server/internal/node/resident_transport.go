package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/link"
)

// ResidentTransport owns the attach listener and its run lock independently of a connection's Node.
// Keeping duplicates through exec leaves the same socket and accept backlog available to reconnecting relays.
type ResidentTransport struct {
	Listener net.Listener
	sockets  *socketOwner
	reload   *ResidentReload
}

// SetReload attaches the resident's reload coordinator so standby mode can also serve bundle_update.* socket calls.
func (t *ResidentTransport) SetReload(reload *ResidentReload) {
	if t != nil {
		t.reload = reload
	}
}

func newResidentTransport(path string, ln net.Listener, lock *os.File) *ResidentTransport {
	o := &socketOwner{lockPath: path + ".run", lock: lock}
	if SocketHandoverSupported {
		o.kept = make(map[string]*keptSocket)
	}
	return &ResidentTransport{Listener: ln, sockets: o}
}

func OpenResidentTransport(ctx context.Context) (*ResidentTransport, error) {
	path := AttachSocketPath()
	if transport, inherited, err := inheritedResidentTransport(path); inherited || err != nil {
		return transport, err
	}
	lock, err := lockSocketRun(ctx, path+".run", socketLockWait)
	if errors.Is(err, link.ErrLocked) {
		return nil, fmt.Errorf("a resident node is already running (%s.run is locked)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("resident node lock: %w", err)
	}
	if err := prepareResidentSocketDirs(filepath.Dir(path)); err != nil {
		_ = lock.Close()
		return nil, err
	}
	// The transport does not exist yet. This owner holds the run lock while
	// inspecting and binding attach, and while cleaning up the legacy Windows path.
	initial := &socketOwner{lock: lock}
	view, err := initial.listenLocked(ctx, path, false, nil, nil, nil)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	sweepLegacyResidentSocket(ctx)
	return newResidentTransport(path, view.Listener, lock), nil
}

func (t *ResidentTransport) Close() { t.close(nil) }

func (t *ResidentTransport) close(sweep func()) {
	o := t.sockets
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return
	}
	o.closed = true
	_ = t.Listener.Close()
	for _, k := range o.kept {
		k.close()
	}
	if sweep != nil {
		sweep()
	}
	_ = o.lock.Close()
}
