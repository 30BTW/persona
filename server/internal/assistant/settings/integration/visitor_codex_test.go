package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type visitorCodexDevices struct{ busDevices }

func (visitorCodexDevices) NodeAnnounced(string, string) bool { return true }

func TestVisitorCodexFullSessionAndChild(t *testing.T) {
	w := newVisitorWorld(t)
	ctx := t.Context()
	must(t, w.db.PutSetting(ctx, models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.codex"}}))
	w.picking(true)
	peer := overBusWithDevices(w, visitorCodexDevices{busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}})
	var out map[string]any
	must(t, peer.Call(ctx, assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
		RequestID: "req_codex", MessageID: "req_codex", ChatID: "oc_codex", SenderID: "ou_codex",
		Question: "Review the parser", Mode: "auto", Review: "rules", FullSession: true, MaxAnswer: 500, IdleHours: 24,
		ExpiresAt: time.Now().Add(time.Hour),
	}, &out))
	var book map[string]struct {
		Session string `json:"session_id"`
		Given   string `json:"tool_session"`
	}
	_, err := w.db.Setting(ctx, "assistant.larkx_dm_sessions", &book)
	must(t, err)
	dm := book["ou_codex/oc_codex"]
	if dm.Given == "" || dm.Session != "picked-"+dm.Given || w.keptStart(dm.Session) != dm.Given {
		t.Fatalf("DM binding: %+v", dm)
	}
	w.hub.settle()
	root := w.on("Codex", dm.Session, true)
	if !refusedMail(w, root) || !refusedMail(w, w.on("prebound", dm.Given, true)) {
		t.Fatal("visitor could call owner tools")
	}
	result, refused := root.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/codex","launcher":"codex","prompt":"Review the parser"}`)
	if refused {
		t.Fatalf("visitor child refused: %s", result)
	}
	starts := w.hub.agentStarts()
	p := starts[len(starts)-1]
	child := w.hub.last("server")
	if p["launcher"] != "codex" || p["visitor"] != true || !strings.HasPrefix(child, "picked-") || w.keptStart(child) == "" {
		t.Fatalf("child not marked: %s %+v", child, p)
	}
	reply := `{"request_id":"req_codex","text":"Reviewed"}`
	w.hub.app(assistant.AppChannels, assistant.ChannelsSend, func(json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil })
	if c := w.on("child", child, false); !refusedMail(w, c) {
		t.Fatal("child could call owner tools")
	} else if _, denied := c.Call("larkx_guest_reply", reply); !denied {
		t.Fatal("child could answer for parent")
	}
	if res, denied := w.on("prebound", dm.Given, true).Call("larkx_guest_reply", reply); denied {
		t.Fatalf("prebound reply refused: %s", res)
	}
	if !ranMail(w.on("owner", "owner-main", true)) {
		t.Fatal("owner lost tools")
	}
}
