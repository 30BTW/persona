// Package managerweb runs the extension manager behind the hub's real web relay in tests.
//
//persona:layer testkit
package managerweb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/rpc"
)

func Start(t *testing.T, srv *httptest.Server, token string, opts extmgr.Options, dial func(rpc.Handler) extmgr.Host) *extmgr.Manager {
	t.Helper()
	var manager atomic.Pointer[extmgr.Manager]
	peer := dial(func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if m := manager.Load(); m != nil {
			if out, handled, err := m.Request(ctx, method, params); handled {
				return out, err
			}
		}
		return nil, errors.New("unexpected manager call")
	})
	opts.Config = &extmgr.Config{}
	opts.Hub = peer
	opts.Modules = moduleswitch.Off(moduleswitch.Modules("builtinext.RegisterStandard")...)
	opts.DialRelay = func(ctx context.Context, q string) (*websocket.Conn, error) {
		return bus.DialAt(ctx, srv.URL, token, srv.Client(), devicewire.RelayPath, q)
	}
	m := extmgr.New(opts)
	manager.Store(m)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("manager did not stop")
		}
	})
	select {
	case <-m.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("manager did not start")
	}
	return m
}
