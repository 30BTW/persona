package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type visitorAgyDevices struct {
	busDevices
	w *visitorWorld
}

func (visitorAgyDevices) NodeAnnounced(_ string, cap string) bool {
	return cap == nodeproto.VisitorIsolation || cap == nodeproto.StartSessionID || cap == nodeproto.VisitorBinding
}

// Emulate the verified companion after allocation and before it loads tools.
// Exercise the manager on the same bus used by the DM turn.
func (d visitorAgyDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	var p struct {
		Visitor  bool   `json:"visitor"`
		Bind     string `json:"visitor_bind"`
		Given    string `json:"new_session_id"`
		Session  string `json:"session_id"`
		Host     string `json:"host"`
		Launcher string `json:"launcher"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.Visitor && p.Launcher == "agy" && (method == assistant.DeviceSessionStart || method == assistant.DeviceAssistantSend && p.Session == "") {
		conversation := method == assistant.DeviceAssistantSend
		given := p.Given
		if !conversation {
			if p.Host != "agy" {
				return nil, errors.New("visitor Agent not on companion")
			}
			given = p.Session
		}
		id := "agy-" + given
		if given == "" || p.Bind == "" || d.w.keptStart(given) == "" {
			return nil, errors.New("no pre-dispatch claim")
		}
		q, _ := json.Marshal(assistantwire.VisitorBinding{Start: p.Bind, RuntimeID: wireids.SessionID(id)})
		out, handled, err := d.w.s.NodeRequest(ctx, machine, assistantwire.NodeVisitorBind, q)
		if err != nil {
			return nil, err
		}
		if !handled || out != true || d.w.keptStart(id) != d.w.keptStart(given) {
			return nil, errors.New("missing durable visitor binding")
		}
		c := d.w.on("starting visitor", id, conversation)
		tools := c.Tools()
		if slices.Contains(tools, "mail_list") || slices.Contains(tools, "larkx_guest_reply") != conversation || !refusedMail(d.w, c) {
			return nil, errors.New("wrong first-turn tools")
		}
	}
	return d.busDevices.CallNode(ctx, machine, method, raw)
}

func TestVisitorAgyAttestationBeforeFirstTurn(t *testing.T) {
	w := newVisitorWorld(t)
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], proto.Launcher{Name: "agy", Agent: "agy", Source: "agy", BuiltinCompanion: true, GuestIsolation: true, Assistant: true, PermissionModes: proto.PermissionModeSetOf("default")})
	w.hub.fleetTestHub.mu.Unlock()
	must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.agy"}}))
	d := visitorAgyDevices{busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}, w}
	peer := overBusWithDevices(w, d)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	must(t, w.bus.(*assistant.BusHub).WaitConnected(ctx))
	w.hub.app(assistant.AppChannels, assistant.ChannelsSend, func(json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	w.hub.vmu.Lock()
	w.hub.pick = func(id string) string { return "agy-" + id }
	w.hub.vmu.Unlock()
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "request-one", MessageID: "request-one", ChatID: "chat", SenderID: "visitor",
		Question: "Any updates?", FullSession: true, Mode: "auto", Review: "rules", MaxAnswer: 500, ExpiresAt: time.Now().Add(time.Hour)}
	var result map[string]any
	must(t, peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, turn, &result))
	var book map[string]struct {
		Session string `json:"session_id"`
	}
	_, err := w.db.Setting(t.Context(), "assistant.larkx_dm_sessions", &book)
	must(t, err)
	id := book["visitor/chat"].Session
	if id == "" || id != "agy-"+w.keptStart(id) {
		t.Fatalf("unbound conversation %q", id)
	}
	w.hub.settle()
	root := w.on("agy conversation", id, true)
	if out, refused := root.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/part","launcher":"agy","prompt":"review changes"}`); refused {
		t.Fatal(out)
	}
	child := w.hub.last("server")
	if child == id || w.keptStart(child) == "" {
		t.Fatalf("missing visitor Agent %q", child)
	}
	args := `{"request_id":"request-one","text":"Review is in progress."}`
	if _, refused := w.on("child", child, false).Call("larkx_guest_reply", args); !refused {
		t.Fatal("child replied for the DM")
	}
	if out, refused := root.Call("larkx_guest_reply", args); refused {
		t.Fatal(out)
	}
	if !refusedMail(w, w.on("child", child, false)) || !refusedMail(w, root) {
		t.Fatal("visitor got mail")
	}
}
