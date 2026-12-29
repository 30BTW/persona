package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

type reconnectSyncNode struct {
	sessions   []proto.Session
	connected  time.Time
	generation *byte
	away       bool
	unlisted   bool
	incomplete bool
}

type reconnectSyncDevices struct {
	mu    sync.Mutex
	nodes map[string]*reconnectSyncNode
}

var (
	_ assistant.Devices                       = (*reconnectSyncDevices)(nil)
	_ fleetinventory.AtomicSessionSnapshotter = (*reconnectSyncDevices)(nil)
)

func (d *reconnectSyncDevices) Hello(json.RawMessage) {}
func (d *reconnectSyncDevices) BusUp()                {}
func (d *reconnectSyncDevices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}
func (d *reconnectSyncDevices) Event(string, json.RawMessage) bool     { return false }
func (d *reconnectSyncDevices) Handler(next http.Handler) http.Handler { return next }
func (d *reconnectSyncDevices) SetKeep(map[string][]string)            {}
func (d *reconnectSyncDevices) Canonical(id string) string             { return id }
func (d *reconnectSyncDevices) Watched(string, string) bool            { return false }
func (d *reconnectSyncDevices) Usage() assistantwire.UsageSummary {
	return assistantwire.UsageSummary{}
}
func (d *reconnectSyncDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *reconnectSyncDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *reconnectSyncDevices) UsageGatewayAccounts() proto.GatewayAccounts {
	return proto.GatewayAccounts{}
}
func (d *reconnectSyncDevices) UsageGatewaySourceForURL(string) (string, bool) { return "", false }
func (d *reconnectSyncDevices) GatewayRetryAt(string, string, time.Time) time.Time {
	return time.Time{}
}
func (d *reconnectSyncDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *reconnectSyncDevices) SetAttention(link.Attention)                        {}
func (d *reconnectSyncDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *reconnectSyncDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *reconnectSyncDevices) HeldRetry(context.Context, string, string) (bool, error) {
	return false, nil
}
func (d *reconnectSyncDevices) HeldDelete(context.Context, string, string) (bool, error) {
	return false, nil
}
func (d *reconnectSyncDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, nil
}
func (d *reconnectSyncDevices) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (d *reconnectSyncDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}

func (d *reconnectSyncDevices) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.nodes[id]
	return ok
}

func (d *reconnectSyncDevices) List() []devices.Summary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]devices.Summary, 0, len(d.nodes))
	for id, n := range d.nodes {
		out = append(out, devices.Summary{ID: id, Name: id, Home: "/home/u", Online: !n.away, Reachable: !n.away})
	}
	return out
}

func (d *reconnectSyncDevices) ConnectedNodeIDs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for id, n := range d.nodes {
		if !n.away {
			out = append(out, id)
		}
	}
	return out
}

func (d *reconnectSyncDevices) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, ok := d.nodes[id]
	if !ok {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Home: "/home/u", Online: !n.away, Reachable: !n.away}, true
}

func (d *reconnectSyncDevices) Shown(id string) (devices.Shown, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, ok := d.nodes[id]
	if !ok {
		return devices.Shown{}, false
	}
	return devices.Shown{Listed: !n.unlisted, Generation: n.generation}, true
}

func (d *reconnectSyncDevices) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n, ok := d.nodes[id]; ok {
		return n.connected
	}
	return time.Time{}
}

func (d *reconnectSyncDevices) AtomicSessionsSnapshot(dst []proto.Session, id string) ([]proto.Session, bool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, ok := d.nodes[id]
	if !ok {
		return dst, false, false
	}
	complete := !n.away && !n.unlisted && !n.incomplete
	return append(dst, n.sessions...), true, complete
}

func (d *reconnectSyncDevices) Sessions(id string) ([]proto.Session, bool) {
	list, ok, _ := d.AtomicSessionsSnapshot(nil, id)
	return list, ok
}

func (d *reconnectSyncDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok, _ := d.AtomicSessionsSnapshot(dst, id)
	return list, ok
}

func (d *reconnectSyncDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	out := list[:0]
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

func (d *reconnectSyncDevices) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, s := range list {
		if s.SessionID == sid {
			return s, true
		}
	}
	return proto.Session{}, false
}

// reconnectCaptureHub mirrors the Hub's fleet.sessions / fleet.sessions_patch /
// fleet.archived ingestion using the production sessioncache merge and patch
// state machine.
type reconnectCaptureHub struct {
	mu                 sync.Mutex
	epoch              *byte
	incompleteSessions bool
	mutes              *assistantwire.Mutes
	pins               *assistantwire.Pins
	fleetList          sessioncache.FleetList
	retainedSpaces     sessioncache.RetainedSpaces
	sessions           []proto.Session
	archived           []proto.Session
	archivedAt         map[string]int
	muted              map[string][]string
	spaces             map[string][]assistantwire.FleetSpace
	events             []string
	payloads           []json.RawMessage
}

var _ assistant.Hub = (*reconnectCaptureHub)(nil)

func (h *reconnectCaptureHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return assistant.Hello{
		SessionsPatch:      true,
		ArchivedApart:      true,
		IncompleteSessions: h.incompleteSessions,
		Mutes:              h.mutes,
		Pins:               h.pins,
	}, nil
}
func (*reconnectCaptureHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*reconnectCaptureHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (*reconnectCaptureHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{OK: true}, nil
}
func (*reconnectCaptureHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*reconnectCaptureHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*reconnectCaptureHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*reconnectCaptureHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (h *reconnectCaptureHub) markDisconnectedUnknown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	mark := func(list []proto.Session) []proto.Session {
		out := slices.Clone(list)
		for i := range out {
			if out[i].Status != proto.StatusOffline {
				out[i].Status = proto.StatusUnknown
				out[i].State = proto.StateUnknown
			}
		}
		return out
	}
	h.sessions = mark(h.sessions)
	h.archived = mark(h.archived)
}

func (h *reconnectCaptureHub) Tell(event string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, event)
	h.payloads = append(h.payloads, raw)
	switch event {
	case assistantwire.EventFleetArchived:
		var p assistantwire.FleetArchived
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		list := p.Sessions
		if p.Incomplete {
			list = sessioncache.MergeIncompleteArchived(list, h.archived)
		}
		h.archived, h.archivedAt = list, sessioncache.ArchivedIndex(list)
	case assistantwire.EventFleetSessions:
		p, rows, err := sessioncache.DecodeFleetList(raw)
		if err != nil {
			return err
		}
		var raws []string
		if rows != nil {
			p.Sessions = make([]proto.Session, len(rows))
			raws = make([]string, len(rows))
			for i, r := range rows {
				if err := json.Unmarshal(r, &p.Sessions[i]); err != nil {
					return err
				}
				raws[i] = string(r)
			}
		}
		h.fleetList.Take(h.epoch, p, raws, 0)
		incoming := p.Sessions
		kept := incoming
		if p.Incomplete && h.incompleteSessions {
			kept, _, h.archived, h.archivedAt = sessioncache.MergeIncompleteMachineLists(incoming, raws, h.sessions, h.archived, h.archivedAt)
		}
		var pinned []string
		if h.pins != nil {
			pinned = h.pins.Sessions
		}
		h.sessions = kept
		h.muted, h.spaces, _ = sessioncache.KeepFleetMetadata(&h.retainedSpaces, h.muted, h.spaces, string(p.MachineID), incoming, kept, p.Muted, p.Spaces, pinned, p.Incomplete && h.incompleteSessions)
	case assistantwire.EventFleetSessionsPatch:
		var patch assistantwire.FleetSessionsPatch
		if err := json.Unmarshal(raw, &patch); err != nil {
			return err
		}
		full, order, patches := h.fleetList.Apply(h.epoch, patch, 1<<20)
		if full == nil {
			return nil
		}
		p, rows, err := sessioncache.DecodeFleetList(full)
		if err != nil {
			return err
		}
		var raws []string
		if rows != nil {
			p.Sessions = make([]proto.Session, len(rows))
			raws = make([]string, len(rows))
			for i, r := range rows {
				if err := json.Unmarshal(r, &p.Sessions[i]); err != nil {
					return err
				}
				raws[i] = string(r)
			}
		}
		if order != nil && !sessioncache.InOrder(p.Sessions, order) {
			return nil
		}
		h.fleetList.Take(h.epoch, p, raws, patches)
		h.sessions = p.Sessions
		h.muted, h.spaces, _ = sessioncache.KeepFleetMetadata(&h.retainedSpaces, h.muted, h.spaces, string(p.MachineID), p.Sessions, p.Sessions, p.Muted, p.Spaces, nil, false)
	}
	return nil
}

func (h *reconnectCaptureHub) setPinnedSessions(ctx context.Context, svc *assistant.Service, sessions []string) {
	h.mu.Lock()
	h.pins = &assistantwire.Pins{Spaces: []string{}, Sessions: slices.Clone(sessions)}
	h.retainedSpaces.ReconcilePins(h.spaces, sessions)
	raw, _ := json.Marshal(assistantwire.FleetPins{Pins: h.pins})
	h.mu.Unlock()
	svc.FleetEvent(ctx, assistantwire.EventPins, raw)
}

func (h *reconnectCaptureHub) mutedFor(machine string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.muted[machine])
}

func (h *reconnectCaptureHub) spaceGroupsFor(machine string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var all []sessioncache.ToldSpace
	for mid, spaces := range h.spaces {
		for _, sp := range spaces {
			all = append(all, sessioncache.ToldSpace{Machine: mid, Space: sp})
		}
	}
	refs := sessioncache.OrderSpaces(all, func(mid string) bool { return mid == machine })
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.ID)
	}
	return out
}

func (h *reconnectCaptureHub) sessionByID() map[string]proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]proto.Session, len(h.sessions))
	for _, s := range h.sessions {
		out[s.SessionID] = s
	}
	return out
}

func (h *reconnectCaptureHub) fleetSessionUpdates() []assistantwire.FleetSessions {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []assistantwire.FleetSessions
	for i, ev := range h.events {
		if ev != assistantwire.EventFleetSessions {
			continue
		}
		var msg assistantwire.FleetSessions
		if err := json.Unmarshal(h.payloads[i], &msg); err == nil {
			out = append(out, msg)
		}
	}
	return out
}

func (h *reconnectCaptureHub) patchCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, ev := range h.events {
		if ev == assistantwire.EventFleetSessionsPatch {
			n++
		}
	}
	return n
}

func TestReconnectWithPersistentlyIncompleteListSyncsNewSessionsToHub(t *testing.T) {
	// The publish coalescing gate can defer a trailing whole-list publish past the synchronous assertions of this
	// reconnect state-machine test; the gate has its own coverage in fleetinventory.
	t.Setenv(fleetinventory.EnvDirectionTreeBGThrottle, "0")
	for _, tc := range []struct {
		name           string
		extRecovers    bool
		wantFinalIDs   []string
		wantFinalMuted []string
		wantFinalSpace []string
	}{
		{
			name:           "missing_runtime_recovers_with_session",
			extRecovers:    true,
			wantFinalIDs:   []string{"s-ext", "s-healthy", "s-new"},
			wantFinalMuted: []string{"s-ext"},
			wantFinalSpace: []string{"w-ext", "w-healthy", "w-new"},
		},
		{
			name:           "missing_runtime_recovers_empty_same_rows",
			extRecovers:    false,
			wantFinalIDs:   []string{"s-healthy", "s-new"},
			wantFinalMuted: nil,
			wantFinalSpace: []string{"w-healthy", "w-new"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			gen1, gen2 := new(byte), new(byte)
			devs := &reconnectSyncDevices{
				nodes: map[string]*reconnectSyncNode{
					"box": {
						generation: gen1,
						connected:  now,
						sessions: []proto.Session{
							{MachineID: "box", SessionID: "s-healthy", Agent: "claude", SpaceID: "w-healthy", SpaceName: "Healthy", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now},
							{MachineID: "box", SessionID: "s-ext", Agent: "opencode", SpaceID: "w-ext", SpaceName: "External", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now},
						},
					},
				},
			}
			hub := &reconnectCaptureHub{
				epoch:              new(byte),
				incompleteSessions: true,
				mutes:              &assistantwire.Mutes{Spaces: []string{"box/External"}},
			}
			st := &platformtest.MemStore{}
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Devices: devs,
				Store:   func() assistant.Store { return st },
				Logf:    func(string, ...any) {},
			})
			svc.FleetEvent(t.Context(), assistantwire.EventMutes, json.RawMessage(`{"mutes":{"spaces":["box/External"],"sessions":[]}}`))

			emitSessionsChanged := func() {
				t.Helper()
				devs.mu.Lock()
				rows := slices.Clone(devs.nodes["box"].sessions)
				devs.mu.Unlock()
				raw, err := json.Marshal(map[string]any{"sessions": rows})
				if err != nil {
					t.Fatal(err)
				}
				if svc.NodeEvent("box", "sessions.changed", raw) {
					t.Fatal("manager did not consume sessions.changed")
				}
			}

			// 1. Initial complete publication on connection 1.
			emitSessionsChanged()
			updates := hub.fleetSessionUpdates()
			if len(updates) != 1 || updates[0].Incomplete || len(updates[0].Sessions) != 2 {
				t.Fatalf("initial publish = %d updates (%+v), want 1 complete update with 2 sessions", len(updates), updates)
			}

			// 2. Node disconnects: Hub marks known sessions unknown; unready same-gen publish stays silent.
			hub.markDisconnectedUnknown()
			devs.mu.Lock()
			devs.nodes["box"].away = true
			devs.mu.Unlock()
			emitSessionsChanged()
			if got := len(hub.fleetSessionUpdates()); got != 1 {
				t.Fatalf("offline same-generation publish emitted %d updates, want 1", got)
			}
			byID := hub.sessionByID()
			if byID["s-healthy"].Status != proto.StatusUnknown || byID["s-ext"].Status != proto.StatusUnknown {
				t.Fatalf("offline publish overwrote Hub unknown states: %+v", byID)
			}

			// 3. Node reconnects on connection 2 before initial list arrives (unready): retained rows must not publish.
			devs.mu.Lock()
			devs.nodes["box"].away = false
			devs.nodes["box"].generation = gen2
			devs.nodes["box"].connected = now.Add(time.Minute)
			devs.nodes["box"].unlisted = true
			devs.nodes["box"].incomplete = true
			devs.mu.Unlock()
			emitSessionsChanged()
			if got := len(hub.fleetSessionUpdates()); got != 1 {
				t.Fatalf("unready replacement connection published %d updates, want 1", got)
			}
			byID = hub.sessionByID()
			if byID["s-healthy"].Status != proto.StatusUnknown || byID["s-ext"].Status != proto.StatusUnknown {
				t.Fatalf("unready replacement cleared Hub unknown states: %+v", byID)
			}

			// 4. Connection 2 supplies its partial list (external runtime still unlisted, s-ext absent).
			devs.mu.Lock()
			devs.nodes["box"].unlisted = false
			devs.nodes["box"].incomplete = true
			devs.nodes["box"].sessions = []proto.Session{
				{MachineID: "box", SessionID: "s-healthy", Agent: "claude", SpaceID: "w-healthy", SpaceName: "Healthy", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute)},
			}
			devs.mu.Unlock()
			emitSessionsChanged()
			updates = hub.fleetSessionUpdates()
			if len(updates) != 2 || !updates[1].Incomplete {
				t.Fatalf("partial reconnect publish = %d updates (%+v), want 2 with Incomplete=true", len(updates), updates)
			}
			byID = hub.sessionByID()
			if byID["s-healthy"].Status != proto.StatusIdle {
				t.Fatalf("healthy runtime session did not recover on Hub: %+v", byID["s-healthy"])
			}
			if extRow, kept := byID["s-ext"]; !kept || extRow.Status != proto.StatusUnknown {
				t.Fatalf("previously known Hub session s-ext was evicted or altered under Incomplete=true: kept=%v row=%+v", kept, extRow)
			}
			if gotMuted := hub.mutedFor("box"); !slices.Equal(gotMuted, []string{"s-ext"}) {
				t.Fatalf("muted sessions after partial reconnect = %v, want [s-ext]", gotMuted)
			}
			gotSpaces := hub.spaceGroupsFor("box")
			slices.Sort(gotSpaces)
			if !slices.Equal(gotSpaces, []string{"w-ext", "w-healthy"}) {
				t.Fatalf("space order groups after partial reconnect = %v, want [w-ext w-healthy]", gotSpaces)
			}

			// 5. A new session is created on a healthy runtime while the node remains persistently incomplete.
			devs.mu.Lock()
			devs.nodes["box"].sessions = []proto.Session{
				{MachineID: "box", SessionID: "s-healthy", Agent: "claude", SpaceID: "w-healthy", SpaceName: "Healthy", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute)},
				{MachineID: "box", SessionID: "s-new", Agent: "claude", SpaceID: "w-new", SpaceName: "New", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now.Add(2 * time.Minute)},
			}
			devs.mu.Unlock()
			emitSessionsChanged()
			updates = hub.fleetSessionUpdates()
			if len(updates) != 3 || !updates[2].Incomplete || hub.patchCount() != 0 {
				t.Fatalf("new session under persistent incomplete produced whole=%d incomplete=%v patches=%d, want 3/true/0",
					len(updates), updates[len(updates)-1].Incomplete, hub.patchCount())
			}
			byID = hub.sessionByID()
			if newRow, ok := byID["s-new"]; !ok || newRow.Status != proto.StatusWorking {
				t.Fatalf("Hub never received newly created session s-new after reconnect: %+v", byID)
			}
			if extRow, kept := byID["s-ext"]; !kept || extRow.Status != proto.StatusUnknown {
				t.Fatalf("s-ext evicted after new session update under Incomplete=true: kept=%v row=%+v", kept, extRow)
			}
			if gotMuted := hub.mutedFor("box"); !slices.Equal(gotMuted, []string{"s-ext"}) {
				t.Fatalf("muted sessions after new session under incomplete = %v, want [s-ext]", gotMuted)
			}
			gotSpaces = hub.spaceGroupsFor("box")
			slices.Sort(gotSpaces)
			if !slices.Equal(gotSpaces, []string{"w-ext", "w-healthy", "w-new"}) {
				t.Fatalf("space order groups after new session under incomplete = %v, want [w-ext w-healthy w-new]", gotSpaces)
			}

			// 6. Missing runtime recovers (Incomplete: false): Hub converges to exact complete list.
			devs.mu.Lock()
			devs.nodes["box"].incomplete = false
			if tc.extRecovers {
				devs.nodes["box"].sessions = append(slices.Clone(devs.nodes["box"].sessions), proto.Session{
					MachineID: "box", SessionID: "s-ext", Agent: "opencode", SpaceID: "w-ext", SpaceName: "External", State: proto.StateIdle, Status: proto.StatusDone, UpdatedAt: now.Add(3 * time.Minute),
				})
			}
			devs.mu.Unlock()
			emitSessionsChanged()
			updates = hub.fleetSessionUpdates()
			if len(updates) != 4 || updates[3].Incomplete {
				t.Fatalf("complete recovery publish = %d updates (last incomplete=%v), want 4 with Incomplete=false",
					len(updates), updates[len(updates)-1].Incomplete)
			}
			byID = hub.sessionByID()
			gotIDs := make([]string, 0, len(byID))
			for id := range byID {
				gotIDs = append(gotIDs, id)
			}
			slices.Sort(gotIDs)
			if !slices.Equal(gotIDs, tc.wantFinalIDs) {
				t.Fatalf("converged Hub session IDs = %v, want %v", gotIDs, tc.wantFinalIDs)
			}
			if tc.extRecovers && byID["s-ext"].Status != proto.StatusDone {
				t.Fatalf("recovered s-ext status = %q, want done", byID["s-ext"].Status)
			}
			if gotMuted := hub.mutedFor("box"); !slices.Equal(gotMuted, tc.wantFinalMuted) {
				t.Fatalf("converged muted sessions = %v, want %v", gotMuted, tc.wantFinalMuted)
			}
			gotSpaces = hub.spaceGroupsFor("box")
			slices.Sort(gotSpaces)
			if !slices.Equal(gotSpaces, tc.wantFinalSpace) {
				t.Fatalf("converged space order groups = %v, want %v", gotSpaces, tc.wantFinalSpace)
			}

			// 7. Subsequent update after complete convergence resumes incremental fleet.sessions_patch.
			devs.mu.Lock()
			devs.nodes["box"].sessions[1].Title = "patched-after-recovery"
			devs.nodes["box"].sessions[1].UpdatedAt = now.Add(4 * time.Minute)
			devs.mu.Unlock()
			emitSessionsChanged()
			if hub.patchCount() != 1 {
				t.Fatalf("post-recovery patch count = %d, want 1", hub.patchCount())
			}
			if got := hub.sessionByID()["s-new"].Title; got != "patched-after-recovery" {
				t.Fatalf("patched s-new title on Hub = %q, want patched-after-recovery", got)
			}
		})
	}
}

func TestOlderHubWithoutIncompleteCapabilityRejectsPartialReconnect(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	gen1, gen2 := new(byte), new(byte)
	devs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: gen1,
				connected:  now,
				sessions: []proto.Session{
					{MachineID: "box", SessionID: "s-healthy", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now},
					{MachineID: "box", SessionID: "s-ext", Agent: "opencode", Status: proto.StatusIdle, UpdatedAt: now},
				},
			},
		},
	}
	// Simulate an older Hub that does not negotiate incomplete-list merging and
	// ignores the unknown incomplete field by replacing its whole list.
	hub := &reconnectCaptureHub{epoch: new(byte), incompleteSessions: false}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})

	emitSessionsChanged := func() {
		t.Helper()
		devs.mu.Lock()
		rows := slices.Clone(devs.nodes["box"].sessions)
		devs.mu.Unlock()
		raw, err := json.Marshal(map[string]any{"sessions": rows})
		if err != nil {
			t.Fatal(err)
		}
		if svc.NodeEvent("box", "sessions.changed", raw) {
			t.Fatal("manager did not consume sessions.changed")
		}
	}

	// 1. Initial complete publish populates both sessions on the older Hub.
	emitSessionsChanged()
	if updates := hub.fleetSessionUpdates(); len(updates) != 1 || len(updates[0].Sessions) != 2 || updates[0].Incomplete {
		t.Fatalf("initial publish = %+v, want 1 complete update with 2 sessions", updates)
	}

	// 2. Node disconnects and reconnects on gen2 with a partial live list omitting s-ext.
	hub.markDisconnectedUnknown()
	devs.mu.Lock()
	devs.nodes["box"].generation = gen2
	devs.nodes["box"].connected = now.Add(time.Minute)
	devs.nodes["box"].unlisted = false
	devs.nodes["box"].incomplete = true
	devs.nodes["box"].sessions = []proto.Session{
		{MachineID: "box", SessionID: "s-healthy", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute)},
	}
	devs.mu.Unlock()
	emitSessionsChanged()

	// Without hub capability negotiation, the manager must reject the partial replacement
	// snapshot so the older Hub does not overwrite its list and evict s-ext.
	if updates := hub.fleetSessionUpdates(); len(updates) != 1 {
		t.Fatalf("older hub received %d fleet.sessions updates after partial reconnect, want 1 (rejected)", len(updates))
	}
	byID := hub.sessionByID()
	if ext, ok := byID["s-ext"]; !ok || ext.Status != proto.StatusUnknown {
		t.Fatalf("older hub lost s-ext during partial reconnect: ok=%v row=%+v", ok, ext)
	}

	// 3. Once the node supplies a complete snapshot, delivery succeeds without setting incomplete.
	devs.mu.Lock()
	devs.nodes["box"].incomplete = false
	devs.nodes["box"].sessions = []proto.Session{
		{MachineID: "box", SessionID: "s-healthy", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now.Add(2 * time.Minute)},
		{MachineID: "box", SessionID: "s-ext", Agent: "opencode", Status: proto.StatusDone, UpdatedAt: now.Add(2 * time.Minute)},
		{MachineID: "box", SessionID: "s-new", Agent: "claude", Status: proto.StatusWorking, UpdatedAt: now.Add(2 * time.Minute)},
	}
	devs.mu.Unlock()
	emitSessionsChanged()
	updates := hub.fleetSessionUpdates()
	if len(updates) != 2 || updates[1].Incomplete {
		t.Fatalf("complete recovery on older hub = %+v, want 2 updates with Incomplete=false", updates)
	}
	byID = hub.sessionByID()
	if len(byID) != 3 || byID["s-ext"].Status != proto.StatusDone || byID["s-new"].Status != proto.StatusWorking {
		t.Fatalf("older hub did not converge after complete snapshot: %+v", byID)
	}
}

func TestOlderHubWithoutIncompleteCapabilityRejectsSameGenerationPartial(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	gen1 := new(byte)
	devs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: gen1,
				connected:  now,
				sessions: []proto.Session{
					{MachineID: "box", SessionID: "s-healthy", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now},
					{MachineID: "box", SessionID: "s-codex", Agent: "codex", Status: proto.StatusIdle, UpdatedAt: now},
				},
			},
		},
	}
	hub := &reconnectCaptureHub{epoch: new(byte), incompleteSessions: false}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})

	emitSessionsChanged := func() {
		t.Helper()
		devs.mu.Lock()
		rows := slices.Clone(devs.nodes["box"].sessions)
		devs.mu.Unlock()
		raw, err := json.Marshal(map[string]any{"sessions": rows})
		if err != nil {
			t.Fatal(err)
		}
		if svc.NodeEvent("box", "sessions.changed", raw) {
			t.Fatal("manager did not consume sessions.changed")
		}
	}

	// 1. Initial complete publish populates both sessions on the older Hub.
	emitSessionsChanged()
	if updates := hub.fleetSessionUpdates(); len(updates) != 1 || len(updates[0].Sessions) != 2 || updates[0].Incomplete {
		t.Fatalf("initial publish = %+v, want 1 complete update with 2 sessions", updates)
	}

	// 2. Same connection generation degrades to partial (e.g. Codex home becomes unreadable).
	devs.mu.Lock()
	devs.nodes["box"].incomplete = true
	devs.nodes["box"].sessions = []proto.Session{
		{MachineID: "box", SessionID: "s-healthy", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute)},
	}
	devs.mu.Unlock()
	emitSessionsChanged()

	if updates := hub.fleetSessionUpdates(); len(updates) != 1 || hub.patchCount() != 0 {
		t.Fatalf("older hub received updates during same-generation partial: whole=%d patches=%d, want 1/0", len(updates), hub.patchCount())
	}
	byID := hub.sessionByID()
	if codex, ok := byID["s-codex"]; !ok || codex.Status != proto.StatusIdle {
		t.Fatalf("older hub pruned s-codex on same-generation partial snapshot: ok=%v row=%+v", ok, codex)
	}

	// 3. Same connection recovers completeness: older Hub receives the update and converges.
	devs.mu.Lock()
	devs.nodes["box"].incomplete = false
	devs.nodes["box"].sessions = []proto.Session{
		{MachineID: "box", SessionID: "s-healthy", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now.Add(2 * time.Minute)},
		{MachineID: "box", SessionID: "s-codex", Agent: "codex", Status: proto.StatusDone, UpdatedAt: now.Add(2 * time.Minute)},
		{MachineID: "box", SessionID: "s-new", Agent: "claude", Status: proto.StatusWorking, UpdatedAt: now.Add(2 * time.Minute)},
	}
	devs.mu.Unlock()
	emitSessionsChanged()
	byID = hub.sessionByID()
	if len(byID) != 3 || byID["s-codex"].Status != proto.StatusDone || byID["s-new"].Status != proto.StatusWorking {
		t.Fatalf("older hub did not converge after same-generation recovery: %+v", byID)
	}
}

func TestReconnectPartialPinnedOmittedAgentExcludesSpaceFromSpaceOrder(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	gen1, gen2 := new(byte), new(byte)
	devs := &reconnectSyncDevices{
		nodes: map[string]*reconnectSyncNode{
			"box": {
				generation: gen1,
				connected:  now,
				sessions: []proto.Session{
					{MachineID: "box", SessionID: "s-healthy", Agent: "claude", SpaceID: "w-healthy", SpaceName: "Healthy", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now},
					{MachineID: "box", SessionID: "s-ext", Agent: "opencode", SpaceID: "w-ext", SpaceName: "External", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now},
				},
			},
		},
	}
	hub := &reconnectCaptureHub{
		epoch:              new(byte),
		incompleteSessions: true,
		mutes:              &assistantwire.Mutes{Spaces: []string{"box/External"}},
	}
	st := &platformtest.MemStore{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return st },
		Logf:    func(string, ...any) {},
	})
	svc.FleetEvent(t.Context(), assistantwire.EventMutes, json.RawMessage(`{"mutes":{"spaces":["box/External"],"sessions":[]}}`))

	emitSessionsChanged := func() {
		t.Helper()
		devs.mu.Lock()
		rows := slices.Clone(devs.nodes["box"].sessions)
		devs.mu.Unlock()
		raw, err := json.Marshal(map[string]any{"sessions": rows})
		if err != nil {
			t.Fatal(err)
		}
		if svc.NodeEvent("box", "sessions.changed", raw) {
			t.Fatal("manager did not consume sessions.changed")
		}
	}

	// 1. Complete publish populates both spaces and mute for s-ext.
	emitSessionsChanged()
	gotSpaces := hub.spaceGroupsFor("box")
	slices.Sort(gotSpaces)
	if !slices.Equal(gotSpaces, []string{"w-ext", "w-healthy"}) {
		t.Fatalf("initial spaces = %v, want [w-ext w-healthy]", gotSpaces)
	}

	// 2. Partial reconnect omits s-ext while unpinned: w-ext stays carried forward.
	hub.markDisconnectedUnknown()
	devs.mu.Lock()
	devs.nodes["box"].generation = gen2
	devs.nodes["box"].connected = now.Add(time.Minute)
	devs.nodes["box"].incomplete = true
	devs.nodes["box"].sessions = []proto.Session{
		{MachineID: "box", SessionID: "s-healthy", Agent: "claude", SpaceID: "w-healthy", SpaceName: "Healthy", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute)},
	}
	devs.mu.Unlock()
	emitSessionsChanged()
	gotSpaces = hub.spaceGroupsFor("box")
	slices.Sort(gotSpaces)
	if !slices.Equal(gotSpaces, []string{"w-ext", "w-healthy"}) {
		t.Fatalf("partial unpinned spaces = %v, want [w-ext w-healthy]", gotSpaces)
	}

	// 3. Owner pins box/s-ext through fleet.pins while still partial: w-ext leaves space_order immediately,
	// while s-ext keeps its mute suppression.
	hub.setPinnedSessions(t.Context(), svc, []string{"box/s-ext"})
	if got := hub.spaceGroupsFor("box"); !slices.Equal(got, []string{"w-healthy"}) {
		t.Fatalf("spaces after pinning omitted sole agent = %v, want [w-healthy]", got)
	}
	if gotMuted := hub.mutedFor("box"); !slices.Equal(gotMuted, []string{"s-ext"}) {
		t.Fatalf("muted after pinning omitted agent = %v, want [s-ext]", gotMuted)
	}

	// 4. Subsequent partial update adding s-new in w-new still excludes w-ext.
	devs.mu.Lock()
	devs.nodes["box"].sessions = append(slices.Clone(devs.nodes["box"].sessions), proto.Session{
		MachineID: "box", SessionID: "s-new", Agent: "claude", SpaceID: "w-new", SpaceName: "New", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now.Add(2 * time.Minute),
	})
	devs.mu.Unlock()
	emitSessionsChanged()
	gotSpaces = hub.spaceGroupsFor("box")
	slices.Sort(gotSpaces)
	if !slices.Equal(gotSpaces, []string{"w-healthy", "w-new"}) {
		t.Fatalf("spaces after partial update with pinned omitted agent = %v, want [w-healthy w-new]", gotSpaces)
	}
	if gotMuted := hub.mutedFor("box"); !slices.Equal(gotMuted, []string{"s-ext"}) {
		t.Fatalf("muted after partial update with pinned omitted agent = %v, want [s-ext]", gotMuted)
	}

	// 5. Unpinning box/s-ext while still partial restores w-ext to space_order.
	hub.setPinnedSessions(t.Context(), svc, nil)
	gotSpaces = hub.spaceGroupsFor("box")
	slices.Sort(gotSpaces)
	if !slices.Equal(gotSpaces, []string{"w-ext", "w-healthy", "w-new"}) {
		t.Fatalf("spaces after unpinning omitted agent = %v, want [w-ext w-healthy w-new]", gotSpaces)
	}

	// 6. Re-pinning and recovering complete snapshot converges to authoritative manager spaces.
	hub.setPinnedSessions(t.Context(), svc, []string{"box/s-ext"})
	devs.mu.Lock()
	devs.nodes["box"].incomplete = false
	devs.nodes["box"].sessions = append(slices.Clone(devs.nodes["box"].sessions), proto.Session{
		MachineID: "box", SessionID: "s-ext", Agent: "opencode", SpaceID: "w-ext", SpaceName: "External", State: proto.StateIdle, Status: proto.StatusDone, UpdatedAt: now.Add(3 * time.Minute),
	})
	devs.mu.Unlock()
	emitSessionsChanged()
	gotSpaces = hub.spaceGroupsFor("box")
	slices.Sort(gotSpaces)
	if !slices.Equal(gotSpaces, []string{"w-healthy", "w-new"}) {
		t.Fatalf("converged spaces with pinned recovered agent = %v, want [w-healthy w-new]", gotSpaces)
	}
}
