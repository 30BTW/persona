package integration_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type piVisitorDevices struct{ busDevices }

func (piVisitorDevices) NodeAnnounced(string, string) bool { return true }

// The disk companion prepares the session. The live Pi extension asks for tools
// on another connection as soon as it receives the first message.
func TestPiVisitorFirstTurn(t *testing.T) {
	w := newVisitorWorld(t)
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"],
		proto.Launcher{Name: "pi-web", Source: "pi-files", Agent: "pi", Assistant: true, PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")},
		proto.Launcher{Name: "pi", Source: "path", Agent: "pi"})
	w.hub.fleetTestHub.mu.Unlock()
	must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": []proto.DiscoveredOptInEntry{
		{Machine: "server", Launcher: "pi-web", Enabled: true}, {Machine: "server", Launcher: "pi", Enabled: true},
	}}))
	must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.pi-web"}}))
	devices := busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	const full, child = "pi-full", "pi-child"
	turn := func(sender string) error {
		var out map[string]any
		return peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
			RequestID: "req_pi", MessageID: "msg_pi", ChatID: "oc_pi", SenderID: assistantwire.LarkxDMSenderID(sender),
			Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, ExpiresAt: time.Now().Add(time.Hour)}, &out)
	}
	sent := make(chan string, 4)
	w.hub.node(assistant.DeviceSessionSendOnce, func(p map[string]any) (any, error) {
		id, _ := p["session_id"].(string)
		text, _ := p["text"].(string)
		if p["visitor"] != true || p["client_msg_id"] == "" || w.keptStart(id) == "" || text == "" {
			t.Errorf("first send was unbound: %v", p)
		}
		c := w.on("first Pi turn", id, id == full)
		tools := c.Tools()
		if slices.Contains(tools, "mail_list") || !refusedMail(w, c) || slices.Contains(tools, "larkx_guest_reply") != (id == full) {
			t.Errorf("wrong tools for %s: %v", id, tools)
		}
		if id == full {
			if out, denied := c.Call("larkx_guest_reply", `{"request_id":"req_pi","text":"On track."}`); denied {
				t.Errorf("first reply: %s", out)
			}
		}
		sent <- id
		return map[string]any{"ok": true}, nil
	})
	checkSent := func(id string) {
		t.Helper()
		select {
		case got := <-sent:
			if got != id {
				t.Fatalf("sent to %q, want %q", got, id)
			}
		default:
			t.Fatalf("no first message to %s", id)
		}
	}
	w.answersUnder(full)
	must(t, turn("ou_pi"))
	checkSent(full)
	w.hub.settle()
	w.answersUnder(child)
	if out, denied := w.on("Pi root", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/pi","launcher":"pi","prompt":"check the project"}`); denied || !strings.Contains(out, child) {
		t.Fatalf("Pi child: %s", out)
	}
	checkSent(child)
	starts := w.hub.agentStarts()
	p := starts[len(starts)-1]
	if p["visitor"] != true || p["session_id"] == nil || p["prompt"] != nil || p["task_instructions"] != nil || p["images"] != nil {
		t.Fatalf("input escaped before adoption: %v", p)
	}
	w.answersUnder(w.ownAgent)
	stopped := len(w.stoppedNow())
	if err := turn("ou_collision"); err == nil || len(w.stoppedNow()) != stopped || w.keptStart(w.ownAgent) != "" || len(sent) != 0 {
		t.Fatal("owner session was taken, stopped or sent to")
	}
	w.hub.settle()
	w.restart(w.db)
	for _, id := range []string{full, child} {
		c := w.on("reloaded Pi visitor", id, id == full)
		if !refusedMail(w, c) || slices.Contains(c.Tools(), "larkx_guest_reply") != (id == full) {
			t.Errorf("wrong tools after restart: %s", id)
		}
	}
	// A node with the original visitor mark but no Pi prepare capability
	// could overwrite an owner record before the manager sees its answer.
	w.devices = func() assistant.Devices { return noVisitorIsolationBusDevices{busDevices: devices} }
	w.restart(w.db)
	before := len(w.hub.agentStarts())
	if _, refused := w.on("old node", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/old","launcher":"pi","prompt":"check the project"}`); !refused || len(w.hub.agentStarts()) != before {
		t.Fatal("started Pi on a node without visitor preparation")
	}

}
