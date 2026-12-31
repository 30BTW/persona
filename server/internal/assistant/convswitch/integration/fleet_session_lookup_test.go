package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fleetLookupBus struct {
	ctx  context.Context
	peer *rpc.Peer
	told *fleetTold
}

func fleetLookupPeer(t *testing.T, store assistant.Store, devs assistant.Devices, deleted ...assistantwire.DeletedSession) fleetLookupBus {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	up := make(chan *rpc.Peer, 1)
	hub, told := &lookupTestHub{}, &fleetTold{changed: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnEvent = told.take
		peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case up <- peer:
				default:
				}
				return assistant.Hello{
					Owner: "owner", Locale: "en", ArchivedApart: true, IncompleteSessions: true,
					Assistant:       assistant.Placement{MachineID: "box", Machines: []string{"box", "remote"}},
					DeletedSessions: &assistantwire.DeletedSessions{Sessions: deleted},
				}, nil
			case assistantwire.MethodDevice:
				var call assistant.DeviceCall
				if err := json.Unmarshal(raw, &call); err != nil {
					return nil, err
				}
				return hub.DeviceCall(ctx, call)
			}
			return struct{}{}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	dirs, _ := devs.(assistant.AgentDirs)
	link := assistant.NewBusHub(assistant.BusOptions{ID: "assistant", Hub: server.URL, Token: "test"})
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: link, Devices: devs, AgentDirs: dirs, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
	served := make(chan error, 1)
	go func() { served <- link.Serve(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		<-served
		server.Close()
		svc.Close()
	})
	if err := link.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	return fleetLookupBus{ctx, <-up, told}
}

func (b fleetLookupBus) lookup(t *testing.T, machine wireids.MachineID, id wireids.SessionID) *proto.Session {
	t.Helper()
	key := assistantwire.FleetSessionLookupParams{MachineID: machine, SessionID: id}
	got, err := buswire.Call(b.ctx, b.peer, assistantwire.FleetSessionLookupMethod, key)
	if err != nil {
		t.Fatalf("lookup %s/%s: %v", machine, id, err)
	}
	row := got.Session
	if !got.Found {
		if row != nil || got.Archived {
			t.Fatalf("miss for %s/%s returned session data: %+v", machine, id, got)
		}
		return nil
	}
	if row == nil || row.MachineID != string(machine) || row.SessionID != string(id) || row.View() == nil || row.View().Phase == "" {
		t.Fatalf("lookup %s/%s needs an exact row with a view, got %+v", machine, id, row)
	}
	if got.Archived != (row.Archived && !row.Assistant) {
		t.Fatalf("lookup %s/%s archive flag %t disagrees with row %+v", machine, id, got.Archived, row)
	}
	return row
}

func lookupAssistantDir(d *lookupTestDevices, machine string) string {
	summary, _ := d.Summary(machine)
	return identity.StateDirOn(summary.Home, summary.DataDir, identity.AssistantDirName("assistant"))
}

type pausedInventory struct {
	*lookupTestDevices
	pause, entered, release chan struct{}
}

func (d *pausedInventory) AtomicSessionsSnapshotState(dst []proto.Session, machine string) ([]proto.Session, bool, bool, bool) {
	if machine == "remote" {
		select {
		case <-d.pause:
			close(d.entered)
			<-d.release
		default:
		}
	}
	rows, ok := d.AppendSessions(dst, machine)
	return rows, ok, ok, ok
}

func TestFleetSessionLookupDuringPublication(t *testing.T) {
	store := newHandoffTestStore()
	seedLookupArchives(t, store, proto.Session{MachineID: "box", SessionID: "old", Archived: true})
	devs := &pausedInventory{
		lookupTestDevices: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
			"box":    {{MachineID: "box", SessionID: "live", Status: proto.StatusIdle}},
			"remote": nil,
		}},
		pause: make(chan struct{}, 1), entered: make(chan struct{}), release: make(chan struct{}),
	}
	b := fleetLookupPeer(t, store, devs)
	defer close(devs.release)
	// Hold the publisher inside its snapshot read while both lookups build their views.
	devs.pause <- struct{}{}
	if err := b.peer.Notify(assistantwire.EventFleetSessionsResync, assistantwire.FleetSessionsResync{MachineID: "remote"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-devs.entered:
	case <-b.ctx.Done():
		t.Fatal("the publisher did not read the inventory")
	}
	if b.lookup(t, "box", "live") == nil || b.lookup(t, "box", "old") == nil {
		t.Fatal("expected both live and archived rows during publication")
	}
}

type recentStartDevices struct{ *lookupTestDevices }

func (d *recentStartDevices) CallNode(_ context.Context, machine, method string, _ json.RawMessage) (json.RawMessage, error) {
	if machine == "box" && method == assistant.DeviceAssistantPrepare {
		return json.Marshal(map[string]string{"cwd": lookupAssistantDir(d.lookupTestDevices, machine)})
	}
	if machine == "box" && method == assistant.DeviceAssistantSend {
		// Only the acknowledgment arrives. No session list or node event follows.
		return json.RawMessage(`{"session_id":"new-chat"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func TestFleetSessionLookupConversationNew(t *testing.T) {
	store := newHandoffTestStore()
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "box", Main: "main", MainMachineID: "box"}); err != nil {
		t.Fatal(err)
	}
	devs := &recentStartDevices{&lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
		"box":    {{MachineID: "box", SessionID: "main", Assistant: true, Status: proto.StatusIdle}},
		"remote": nil,
	}}}
	devs.rows["box"][0].Cwd = lookupAssistantDir(devs.lookupTestDevices, "box")
	b := fleetLookupPeer(t, store, devs)
	reply, err := buswire.Call(b.ctx, b.peer, assistantwire.ToolMethod, assistantwire.ToolCall{
		Name: "conversation_new", MachineID: "box", SessionID: "main", Arguments: json.RawMessage(`{"text":"Check the trail map."}`),
	})
	if err != nil || reply.IsError || len(reply.Content) == 0 || !strings.Contains(reply.Content[0].Text, "new-chat") {
		t.Fatalf("conversation_new returned %+v, %v", reply, err)
	}
	if _, ok := devs.Session("box", "new-chat"); ok {
		t.Fatal("the physical inventory already lists the new conversation")
	}
	if row := b.lookup(t, "box", "new-chat"); row == nil || !row.Assistant || !row.StartedByPersona ||
		row.Status != proto.StatusWorking || row.View().Phase != agentviewwire.AgentPhaseWorking {
		t.Fatalf("expected the acknowledged conversation, got %+v", row)
	}
	if row := b.lookup(t, "remote", "new-chat"); row != nil {
		t.Fatalf("lookup on another machine returned %+v", row)
	}
}

// The database resolves a point read by a physical segment id to its public root, too.
type segmentLookupStore struct{ *handoffTestStore }

func (s segmentLookupStore) LogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	conversations, err := s.LogicalConversations(ctx)
	if err != nil {
		return nil, err
	}
	for i, c := range conversations {
		if c.MachineID == machine && c.SessionID == sid {
			return &conversations[i], nil
		}
		for _, segment := range c.Segments {
			if segment.MachineID == machine && segment.SessionID == sid {
				return &conversations[i], nil
			}
		}
	}
	return nil, nil
}

func TestFleetSessionLookupFreshSegment(t *testing.T) {
	store := newHandoffTestStore()
	// Stale archive records must not expose either private id on an inventory miss.
	seedLookupArchives(t, store, proto.Session{MachineID: "box", SessionID: "retired-private", Archived: true},
		proto.Session{MachineID: "remote", SessionID: "active-private", Archived: true})
	// A fresh segment replaced the original runtime, then a switch moved execution to another engine.
	store.putConv(&db.LogicalConversation{
		MachineID: "box", SessionID: "chat", Epoch: 3, Revision: 12,
		Segments: []logwire.Segment{
			makeTestSegment("first", 1, "box", "chat", "claude", "claude", "", "", "history-one", "retired"),
			makeTestSegment("second", 2, "box", "retired-private", "claude", "claude", "", "", "history-two", "retired"),
			makeTestSegment("third", 3, "remote", "active-private", "codex", "codex", "", "", "history-three", "active"),
		},
	})
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
		"box": {
			{MachineID: "box", SessionID: "chat", Assistant: true, Agent: "claude", Status: proto.StatusIdle},
			{MachineID: "box", SessionID: "retired-private", Assistant: true, Agent: "claude", Status: proto.StatusIdle},
		},
		"remote": {
			{MachineID: "remote", SessionID: "active-private", Assistant: true, Agent: "codex", Status: proto.StatusWorking},
		},
	}}
	for machine, rows := range devs.rows {
		for i := range rows {
			rows[i].Cwd = lookupAssistantDir(devs, machine)
		}
	}
	b := fleetLookupPeer(t, segmentLookupStore{store}, devs)
	root := func() *proto.Session {
		t.Helper()
		row := b.lookup(t, "box", "chat")
		if row == nil || !row.Assistant || row.ExecutionMachineID() != "remote" || row.Rev != 12 {
			t.Fatalf("expected the public root at the active revision, got %+v", row)
		}
		return row
	}
	if row := root(); row.Status != proto.StatusWorking || row.Agent != "codex" || row.View().Phase != agentviewwire.AgentPhaseWorking {
		t.Fatalf("expected the active engine and status, got %+v", row)
	}
	for _, key := range []assistantwire.FleetSessionLookupParams{
		{MachineID: "box", SessionID: "retired-private"},
		{MachineID: "remote", SessionID: "active-private"},
		{MachineID: "remote", SessionID: "chat"},
		{MachineID: "box", SessionID: "cha"},
		{MachineID: "foreign", SessionID: "chat"},
	} {
		if got := b.lookup(t, key.MachineID, key.SessionID); got != nil {
			t.Errorf("unexpected match for %+v: %+v", key, got)
		}
	}
	// Both retired rows are still listed. Neither can stand in for the missing active segment.
	devs.mu.Lock()
	devs.rows["remote"] = nil
	devs.mu.Unlock()
	if row := root(); row.Status != proto.StatusOffline || row.State != proto.StateOffline {
		t.Fatalf("expected an offline logical placeholder, got %+v", row)
	}
	if row := b.lookup(t, "remote", "active-private"); row != nil {
		t.Fatalf("the archive exposed a missing private segment: %+v", row)
	}
}

func seedLookupArchives(t *testing.T, store *handoffTestStore, rows ...proto.Session) {
	t.Helper()
	records := make(map[string]archiveread.Record)
	for _, row := range rows {
		records[archiveread.RuntimeListID(row.MachineID, row.SessionID)] = archiveread.Record{
			Session: archiveread.KeepSession(row), Archived: row.Archived, ChangedAt: time.Now().UTC(),
		}
	}
	if err := store.PutSetting(t.Context(), "sessions.archived", records); err != nil {
		t.Fatal(err)
	}
}

func TestFleetSessionLookupVisibility(t *testing.T) {
	store := newHandoffTestStore()
	worktree := t.TempDir()
	store.SetRaw("assistant", []byte(`{
		"machine_id":"box","main":"main","main_machine_id":"box",
		"background_supervisor":"supervisor","background_supervisor_machine_id":"box",
		"pinned_conversations":[{"machine_id":"box","conversation_id":"offline-pin"}],
		"pinned_directions_migrated":true
	}`))
	store.SetRaw("assistant.background_round_forks", []byte(`{"fork":{"base":"supervisor","machine":"box"}}`))
	store.SetRaw(db.ConversationDeletionsKey, []byte(`{
		"[\"box\",\"deleted\"]":{"machine_id":"box","session_id":"deleted","at":"2026-01-01T00:00:00Z"}
	}`))
	if err := store.PutSetting(t.Context(), "assistant.session_reviews", map[string]any{
		"reviews": []map[string]string{{
			"id": "review", "machine_id": "box", "session_id": "visible", "reviewer_session_id": "reviewer",
			"worktree": worktree, "state": "running",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	seedLookupArchives(t, store,
		proto.Session{MachineID: "box", SessionID: "archived", Archived: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "box", SessionID: "archived-review", Archived: true, Cwd: worktree, Status: proto.StatusIdle},
		proto.Session{MachineID: "box", SessionID: "restored", Title: "Old project", Status: proto.StatusIdle, UpdatedAt: time.Now().Add(-8 * 24 * time.Hour)},
	)
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
		"box": {
			{MachineID: "box", SessionID: "visible", Status: proto.StatusIdle},
			{MachineID: "box", SessionID: "supervisor", Status: proto.StatusIdle},
			{MachineID: "box", SessionID: "reviewer", Status: proto.StatusWorking},
			{MachineID: "box", SessionID: "review-child", WorkspaceCwd: worktree, Status: proto.StatusWorking},
			{MachineID: "box", SessionID: "fork", Status: proto.StatusWorking},
			{MachineID: "box", SessionID: "hub-deleted", Status: proto.StatusOffline},
		},
		"remote": nil,
	}}
	for _, machine := range []string{"box", "remote"} {
		for _, id := range []string{"main", "deleted"} {
			devs.rows[machine] = append(devs.rows[machine], proto.Session{
				MachineID: machine, SessionID: id, Assistant: true, Cwd: lookupAssistantDir(devs, machine), Status: proto.StatusIdle,
			})
		}
	}
	b := fleetLookupPeer(t, store, devs, assistantwire.DeletedSession{MachineID: "box", SessionID: "hub-deleted", DeletedAt: time.Now().UTC()})
	for _, id := range []wireids.SessionID{"reviewer", "review-child", "archived-review", "fork", "deleted", "hub-deleted"} {
		if row := b.lookup(t, "box", id); row != nil {
			t.Errorf("lookup exposed hidden session %s", id)
		}
	}
	if row := b.lookup(t, "remote", "main"); row != nil {
		t.Error("lookup exposed a shadow copy of the main conversation")
	}
	for _, id := range []wireids.SessionID{"visible", "main", "supervisor"} {
		if b.lookup(t, "box", id) == nil {
			t.Errorf("missing visible session %s", id)
		}
	}
	if row := b.lookup(t, "box", "archived"); row == nil || !row.Archived || row.Assistant {
		t.Fatalf("expected an archived Agent from the ledger, got %+v", row)
	}
	if row := b.lookup(t, "box", "restored"); row == nil || row.Archived || row.Assistant || row.Title != "Old project" {
		t.Fatalf("expected a restored Agent outside the node inventory, got %+v", row)
	}
	if row := b.lookup(t, "box", "offline-pin"); row == nil || !row.Assistant || row.Status != proto.StatusOffline {
		t.Fatalf("expected an offline pinned conversation, got %+v", row)
	}
}

func TestFleetSessionLookupLogicalIndexFailure(t *testing.T) {
	store := &failingLogicalStore{handoffTestStore: newHandoffTestStore()}
	indexErr := errors.New("logical index unavailable")
	store.failErr.Store(&indexErr)
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
		"box": {{MachineID: "box", SessionID: "unverified", Assistant: true, Status: proto.StatusIdle}},
	}}
	b := fleetLookupPeer(t, store, devs)
	key := assistantwire.FleetSessionLookupParams{MachineID: "box", SessionID: "unverified"}
	got, err := buswire.Call(b.ctx, b.peer, assistantwire.FleetSessionLookupMethod, key)
	if err == nil || got.Session != nil || got.Found {
		t.Fatalf("expected a lookup error with no physical fallback, got %+v, %v", got, err)
	}
	store.failErr.Store(nil)
	if b.lookup(t, "box", "unverified") == nil {
		t.Fatal("the visible row was missing after index recovery")
	}
}
