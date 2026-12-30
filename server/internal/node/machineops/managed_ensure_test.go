package machineops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type testPullConn struct {
	peer      *rpc.Peer
	m         *ManagedLaunchers
	swap      func()
	ownCalls  int
	ownAgents []string
}

func (c *testPullConn) Peer() *rpc.Peer { return c.peer }
func (c *testPullConn) OwnService(_ context.Context, agent string) proto.OwnServiceState {
	c.ownCalls++
	c.ownAgents = append(c.ownAgents, agent)
	if c.swap != nil {
		c.swap()
	}
	return proto.OwnServiceState{Agent: agent, Known: true, Own: true}
}

func newPullPeer(t *testing.T, answer func(name string) (any, error)) (*rpc.Peer, *int, *[]map[string]any) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	t.Cleanup(func() { _ = n2hW.Close(); _ = h2nW.Close() })
	peer := rpc.New("node", n2hW)
	hub := rpc.New("hub", h2nW)
	var mu sync.Mutex
	asked := 0
	var params []map[string]any
	hub.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "launchers.pull" {
			return nil, errors.New("unknown method " + method)
		}
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		asked++
		params = append(params, p)
		mu.Unlock()
		name, _ := p["name"].(string)
		return answer(name)
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	return peer, &asked, &params
}

func withheldEntry(name, agent, rev string, skipOwn bool) proto.ManagedLauncher {
	l := proto.ManagedLauncher{
		Name: name, Agent: agent, Rev: rev, Withheld: true,
		BaseURL: "https://gw.example.com", Delivery: proto.DeliveryOnDemand,
	}
	if skipOwn {
		l.OwnService = proto.OwnServiceSkip
	}
	return l
}

// A catalog replacement during the own-service probe must not bind the old pull result to the new
// version, and the request is built from the single catalog read taken before the lock.
func TestEnsureDoesNotApplyOldPullToReplacedVersion(t *testing.T) {
	m := NewManagedLaunchers()
	old := withheldEntry("box", "codex", "r1", true)
	m.SetCatalog([]proto.ManagedLauncher{old})

	var conn *testPullConn
	peer, asked, params := newPullPeer(t, func(name string) (any, error) {
		return map[string]any{"launcher": proto.ManagedLauncher{Name: name, APIKey: "sk-old", BaseURL: "https://gw.example.com"}}, nil
	})
	conn = &testPullConn{peer: peer, m: m, swap: func() {
		// The manager replaces the entry with a new type and version while the node probes own service.
		m.SetCatalog([]proto.ManagedLauncher{withheldEntry("box", "claude", "r2", true)})
	}}

	if err := m.Ensure(context.Background(), "box", conn); err != nil {
		t.Fatal(err)
	}
	if *asked != 1 {
		t.Fatalf("pull calls = %d, want 1", *asked)
	}
	if (*params)[0]["name"] != "box" {
		t.Fatalf("request params %v", *params)
	}
	if conn.ownCalls != 1 || conn.ownAgents[0] != "codex" {
		t.Fatalf("own-service probe = %+v, want the old agent codex once", conn.ownAgents)
	}
	if got, ok := m.Catalog("box"); !ok || got.AgentType() != "claude" || got.Rev != "r2" {
		t.Fatalf("catalog not replaced: %+v ok=%v", got, ok)
	}
	// The old secret must not survive under the new Rev/type.
	got, ok := m.Launcher("box")
	if !ok || !got.Withheld || got.APIKey != "" {
		t.Fatalf("old pull leaked into new catalog entry: %+v ok=%v", got, ok)
	}
	// Directory-only listing never carries the pulled secret.
	for _, l := range m.CatalogEntries() {
		if l.Name == "box" && l.APIKey != "" {
			t.Fatalf("CatalogEntries merged private settings: %+v", l)
		}
	}
}

// An already-present copy is enough: no peer call and no own-service probe.
func TestEnsureSkipsWhenCopyPresent(t *testing.T) {
	m := NewManagedLaunchers()
	m.SetManaged([]proto.ManagedLauncher{{Name: "box", Agent: "claude", APIKey: "sk-present"}})
	peer, asked, _ := newPullPeer(t, func(string) (any, error) {
		t.Fatal("unexpected pull")
		return nil, nil
	})
	conn := &testPullConn{peer: peer, m: m}
	if err := m.Ensure(context.Background(), "box", conn); err != nil {
		t.Fatal(err)
	}
	if *asked != 0 || conn.ownCalls != 0 {
		t.Fatalf("asked=%d ownService=%d, want no remote work", *asked, conn.ownCalls)
	}
}

// With no connection the owner reports away before probing own service.
func TestEnsureNoConnectionDoesNotProbeOwnService(t *testing.T) {
	m := NewManagedLaunchers()
	m.SetCatalog([]proto.ManagedLauncher{withheldEntry("box", "codex", "r1", true)})
	conn := &testPullConn{m: m}
	err := m.Ensure(context.Background(), "box", conn)
	if err == nil || !strings.Contains(err.Error(), "cannot reach the hub") {
		t.Fatalf("err = %v, want manager away", err)
	}
	if conn.ownCalls != 0 {
		t.Fatalf("own service probed before the connection check: %d", conn.ownCalls)
	}
}
