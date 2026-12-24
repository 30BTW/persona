package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// refusalWorld is newVisitorWorld with launchers for visitors as their computers list them: OpenCode runs no assistant
// conversation, Codex and Pi do.
func refusalWorld(t *testing.T) (w *visitorWorld, devices busDevices, on func(provider string)) {
	w = newVisitorWorld(t)
	modes := proto.PermissionModeSetOf("default", "bypassPermissions")
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], proto.Launcher{Name: "opencode", Source: "opencode", Agent: "opencode"},
		proto.Launcher{Name: "codex", Source: "path", Agent: "codex", Assistant: true, PermissionModes: modes},
		proto.Launcher{Name: "pi-web", Source: "pi-files", Agent: "pi", Assistant: true, PermissionModes: modes})
	w.hub.fleetTestHub.mu.Unlock()
	must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": []proto.DiscoveredOptInEntry{
		{Machine: "server", Launcher: "opencode", Enabled: true}, {Machine: "server", Launcher: "codex", Enabled: true}, {Machine: "server", Launcher: "pi-web", Enabled: true}}}))
	return w, busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}, func(provider string) {
		must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: provider}}))
	}
}

// refusedTurn asks peer for a turn of sender's, and is what the channel's extension is answered.
func refusedTurn(t *testing.T, peer *rpc.Peer, sender, question string, full bool) *rpc.Error {
	t.Helper()
	err := peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
		RequestID: assistantwire.LarkxDMRequestID("req_" + sender), MessageID: "om_1", ChatID: assistantwire.LarkxDMRequestChatID("oc_" + sender), SenderID: assistantwire.LarkxDMSenderID(sender),
		Question: question, Mode: "auto", Review: "rules", FullSession: full, ReadOnlyTools: !full, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("%s: answered %v, no error of the manager's", sender, err)
	}
	return re
}

// A visitor's turn the manager or their computer refuses reaches the channel's extension as a text for the visitor, over
// the manager's own connection: a launcher that cannot hold their session, a computer too old, one that answers that the
// session is someone else's, and records that cannot be read. Nothing in it names the owner's computer, launcher or session.
func TestVisitorsRefusedTurnIsAnsweredWithAReasonForThem(t *testing.T) {
	w, devices, on := refusalWorld(t)
	mismatch := &rpc.Error{Code: "visitor_session_mismatch", Message: "session owner-main on server belongs to another conversation"}
	for _, c := range []struct {
		name, launcher, key string
		devices             assistant.Devices
		setup               func()
	}{
		{"a launcher that runs no assistant conversation", "launcher.opencode", "_launcher", piVisitorDevices{devices}, nil},
		{"a launcher outside this server", "launcher." + proto.ExternalLauncherName("source", "target"), "_launcher", piVisitorDevices{devices}, nil},
		{"a model with no launcher", "gateway", "_launcher", piVisitorDevices{devices}, nil},
		{"a launcher whose computer cannot hold it", "launcher.codex", "_launcher", noVisitorIsolationBusDevices{busDevices: devices}, nil},
		{"a computer too old", "launcher.claude", "_outdated", noVisitorIsolationBusDevices{busDevices: devices, old: "server"}, nil},
		{"a computer that says it is someone else's", "launcher.claude", "", piVisitorDevices{devices}, func() {
			w.hub.on(nil, func(method, _ string) error {
				return map[bool]error{true: mismatch}[method == assistant.DeviceAssistantSend]
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			on(c.launcher)
			if c.setup != nil {
				c.setup()
			}
			peer := overBusWithDevices(w, c.devices)
			for lang, question := range map[i18n.Lang]string{i18n.En: "How is the project?", i18n.ZhHans: "项目怎么样了？", i18n.Ja: "プロジェクトはどうですか？"} {
				sender := "ou_" + string(lang) + c.key
				told := refusedTurn(t, peer, sender, question, true)
				if told.Code != "guest_start_refused" || told.Message != i18n.T(lang, "assistant-feishu.larkx_dm_start_refused"+c.key) {
					t.Errorf("%s: told %+v", lang, told)
					continue
				}
				raw, _ := json.Marshal(told)
				if slices.ContainsFunc([]string{"server", "owner-main", strings.TrimPrefix(c.launcher, "launcher."), "claude", "/home", "picks its own", "capability"}, func(private string) bool { return strings.Contains(string(raw), private) }) {
					t.Errorf("%s: the answer names something of the owner's: %s", lang, raw)
				}
			}
		})
	}
}

// A computer that is offline, slow or cut off has refused nothing, whichever launcher the visitor's session is for, so
// they are told nothing; one that is too old says so, Pi's too.
func TestAVisitorsTurnThatIsNotRefusedIsNotToldAsOne(t *testing.T) {
	w, devices, on := refusalWorld(t)
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	for _, launcher := range []string{"claude", "codex", "pi-web"} {
		on("launcher." + launcher)
		for name, failed := range map[string]error{"timeout": &rpc.Error{Code: "timeout", Message: "server took too long"},
			"offline": &rpc.Error{Code: "node_unreachable", Message: "server is offline"}, "closed": rpc.ErrClosed} {
			w.hub.on(nil, func(method, _ string) error {
				return map[bool]error{true: failed}[method == assistant.DeviceAssistantSend]
			})
			if told := refusedTurn(t, peer, "ou_"+launcher+name, "How is the project?", true); told.Code == "guest_start_refused" {
				t.Errorf("%s, %s: told %q", launcher, name, told.Message)
			}
		}
		w.hub.on(nil, func(method, _ string) error {
			return map[bool]error{true: &rpc.Error{Code: proto.CodeNodeOutdated, Message: "server is too old"}}[method == assistant.DeviceAssistantSend]
		})
		if told := refusedTurn(t, peer, "ou_"+launcher+"old", "How is the project?", true); told.Message != i18n.T(i18n.En, "assistant-feishu.larkx_dm_start_refused_outdated") {
			t.Errorf("%s: a computer too old is told as %+v", launcher, told)
		}
		// A bare trigger's text is larkx's own, in Chinese: the owner's language here is English.
		if told := refusedTurn(t, peer, "ou_"+launcher+"bare", "（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）", true); told.Message != i18n.T(i18n.En, "assistant-feishu.larkx_dm_start_refused_outdated") { // i18n-ignore: larkx's empty-request text
			t.Errorf("%s: a bare trigger is told as %+v", launcher, told)
		}
	}
}

// The narrow visitor mode is told its refusals too: a launcher that runs no guest, a session that was not confirmed as
// the guest's, and a guest record that cannot be saved.
func TestANarrowVisitorsRefusedTurnIsAnsweredToo(t *testing.T) {
	w, devices, on := refusalWorld(t)
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	told := func(sender, key string) {
		t.Helper()
		if got := refusedTurn(t, peer, sender, "How is the project?", false); got.Code != "guest_start_refused" || got.Message != i18n.T(i18n.En, "assistant-feishu.larkx_dm_start_refused"+key) {
			t.Errorf("%s: told %+v", sender, got)
		}
	}
	on("launcher.opencode")
	told("ou_narrow_opencode", "_launcher")
	on("launcher.claude")
	for code, key := range map[string]string{"visitor_unsupported": "_launcher", "visitor_start_unconfirmed": ""} { // as the node says them (node/guest_runtime_attestation_test.go)
		w.hub.on(nil, func(method, _ string) error {
			return map[bool]error{true: &rpc.Error{Code: code, Message: "on server"}}[method == assistant.DeviceAssistantSend]
		})
		told("ou_narrow_"+code, key)
	}
	w.hub.on(nil, nil)
	w.hub.vmu.Lock()
	w.hub.pick = func(string) string { return "another" }
	w.hub.vmu.Unlock()
	told("ou_narrow_another", "")
	w.hub.vmu.Lock()
	w.hub.pick = nil
	w.hub.vmu.Unlock()
	observer, err := pgx.Connect(t.Context(), os.Getenv(dbtest.Env))
	must(t, err)
	defer observer.Close(context.Background())
	_, err = observer.Exec(t.Context(), `CREATE FUNCTION reject_guests() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.key = 'assistant.guests' THEN RAISE EXCEPTION 'on server'; END IF; RETURN NEW; END $$;
		CREATE TRIGGER reject_guests BEFORE INSERT OR UPDATE ON settings FOR EACH ROW EXECUTE FUNCTION reject_guests()`)
	must(t, err)
	defer func() {
		_, err := observer.Exec(context.Background(), `DROP TRIGGER reject_guests ON settings; DROP FUNCTION reject_guests()`)
		must(t, err)
	}()
	told("ou_narrow_unsaved", "_records")
}
