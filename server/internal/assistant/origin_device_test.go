package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestConnectorCallContextOriginDeviceLifecycle(t *testing.T) {
	ctx := context.Background()
	s, _, _ := infoUseService(t)

	// Initially empty
	check := func(want string) {
		t.Helper()
		if got := s.connectorCallContext(ctx, "qa-main"); got.OriginDeviceID != want || got.Track != "main" {
			t.Fatalf("call context = %+v, want main with device %q", got, want)
		}
	}
	send := func(text string, device wireids.DeviceID, want string) {
		t.Helper()
		params := map[string]any{}
		if text != "" {
			params["text"] = text
		}
		_, err := s.SendParams(ctx, SendParams{MachineID: "m1", SessionID: "qa-main", Params: params, Human: device != "", OriginDeviceID: device})
		mustDo(t, err)
		check(want)
	}
	check("")

	// Turn 1 from Android phone A via SendParams
	send("check battery", "dev_android_a", "dev_android_a")

	// Node empty-params probe (!said) must NOT clobber the current turn's origin device
	send("", "", "dev_android_a")

	// Turn 2 from Android phone B replaces phone A immediately
	send("take screenshot", "dev_android_b", "dev_android_b")

	// Turn 3 from Web (paired non-Android device) replaces phone B so Android-only connectors fall back to default_device
	send("run task on default phone", "dev_web_browser1", "dev_web_browser1")

	// Turn 4 from channel / non-device trigger (OriginDeviceID == "") clears previous device (zero staleness)
	send("message from channel", "", "")

	// Re-set to phone A, then simulate background/scheduled/supervision relay clearing it
	s.setConversationOriginDevice("qa-main", "dev_android_a")
	check("dev_android_a")
	s.clearConversationOriginDevice("qa-main")
	check("")

	// Unknown conversation still returns empty CallContext even if an ID was set
	s.setConversationOriginDevice("qa-nowhere", "dev_android_a")
	if got := s.connectorCallContext(ctx, "qa-nowhere"); got.Track != "" || got.OriginDeviceID != "" {
		t.Fatalf("unknown conversation: %+v", got)
	}
}

func TestConnectorCallerRoles(t *testing.T) {
	e := directionEnv(t, &memStore{})
	s, f, ctx, now := e.s, e.f, t.Context(), time.Now()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	e.leaders("lead", "closed", "unbound", "misrouted")
	setDirections(t, s, map[string]*directionowner.Direction{
		"unbound": {}, "misrouted": {MachineID: "other"},
		"lead": {MachineID: "server", Project: "alpha"}, "closed": {MachineID: "server", Project: "beta", EndedAt: &now},
	})
	check := func(machine, id, origin string, mainTrack bool, want ...string) {
		t.Helper()
		if got := s.connectorCallerRoles(ctx, machine, id, origin, mainTrack); !slices.Equal(got, want) {
			t.Fatalf("roles for %q on %q from %q = %v, want %v", id, machine, origin, got, want)
		}
	}
	s.originSet(ctx, "server", "conv1", conversationhistory.OriginUser, "", "")
	channels := []string{"larkx", "wechat", "voice"}
	scheduletest.CheckConnectorSources(t, "conv1", channels, s.SendParams, f.setItems, s.connectorCallerRoles, "main")
	check("server", "conv1", conversationhistory.OriginUser, true, "main")
	check("server", "conv1", conversationhistory.OriginTask, true)
	check("server", "conv1", "", false)
	check("other", "conv1", "", true)
	s.schedule().NoteRound("server", "conv1", "follow-up", "", now)
	check("server", "conv1", "", true)
	s.schedule().EndRound("server", "conv1", "follow-up")
	check("server", "conv1", "", true, "main")
	for _, source := range []string{conversationhistory.OriginChannel, conversationhistory.OriginLarkAgent, conversationhistory.OriginInbox, conversationhistory.OriginTask, conversationhistory.OriginExtension, OriginMeeting, conversationhistory.OriginWeeklyReview, conversationhistory.OriginSpawned, conversationhistory.OriginAside, conversationhistory.OriginSubagent, "unknown"} {
		s.originSet(ctx, "server", "conv1", source, "", "")
		check("server", "conv1", "", true)
	}
	s.originSet(ctx, "server", "lead", conversationhistory.OriginUser, "", "")
	scheduletest.CheckConnectorSources(t, "lead", channels, s.SendParams, f.setItems, s.connectorCallerRoles, "leader", "leader:lead", "leader:alpha")
	check("other", "lead", "", true)
	for _, id := range []string{"unbound", "misrouted", "closed", "server/lead", " lead", "ordinary"} {
		attestScheduleOwnerTurn(t, s, f, "server", id, "Update the list")
		check("server", id, "", true)
	}
	check("server", "missing", "", true)
	f.setItems()
	check("server", "lead", "", true)
	attestScheduleOwnerTurn(t, s, f, "server", "conv1", "Check the list")
	s.originSet(ctx, "other", "conv1", conversationhistory.OriginUser, "foreign", "")
	check("server", "conv1", "", true)
	s.originSet(ctx, "server", "conv1", conversationhistory.OriginUser, "", "")
	f.setHello(func(h *Hello) { h.Assistant.MachineID = "" })
	setSettings(t, s, func(v *Settings) { v.MachineID, v.MainMachineID = "", "" })
	check("server", "conv1", "", true)
	for _, o := range []origins.Origin{origins.New("", "", "").OpenedBy("sample"), origins.New("", "", "").HeldBy(true, ""), origins.New("", "", "").HeldBy(false, "visitor")} {
		s, f = directionRouteEnv(t)
		f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Update the list"})
		mustDo(t, s.noteOrigin(ctx, "conv1", o))
		check("server", "conv1", "", true)
	}
}

func TestConversationOriginDeviceConcurrent(t *testing.T) {
	s := withKnowledge(&Service{})
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for j := 0; j < 100; j++ {
				sid := fmt.Sprintf("conv-%d", j%4)
				dev := fmt.Sprintf("dev_%d_%d", worker, j)
				s.setConversationOriginDevice(sid, dev)
				_ = s.conversationOriginDevice(sid)
				if j%5 == 0 {
					s.clearConversationOriginDevice(sid)
				}
			}
		})
	}
	wg.Wait()
}

func TestDeliverKeptOriginDeviceIDExcludesPairingCode(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "conv1", Space: ""}})

	// 1. Paired device kept message: redelivery sets OriginDeviceID.
	if _, err := s.keptMessages().KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1", Human: true, Code: assistantwire.CodeConversationBusy,
		Params:       map[string]any{"client_msg_id": "kept-dev-1", "text": "from paired phone"},
		CredentialID: "dev_android_kept", OriginDeviceID: "dev_android_kept",
	}); err != nil {
		t.Fatalf("KeepUndelivered paired device: %v", err)
	}
	kDev := undeliveredOf(t, s, "conv1")[0]
	if doubt, err := s.keptMessages().DeliverKeptNow(ctx, kDev); err != nil || doubt {
		t.Fatalf("deliverKept paired device: doubt=%v err=%v", doubt, err)
	}
	if got := s.connectorCallContext(ctx, "conv1"); got.OriginDeviceID != "dev_android_kept" {
		t.Fatalf("after paired device deliverKept: OriginDeviceID = %q, want dev_android_kept", got.OriginDeviceID)
	}

	// 2. Pairing-code kept message (CredentialID = pair_..., OriginDeviceID = ""):
	//    redelivery preserves revocation checks on CredentialID and clears OriginDeviceID.
	if _, err := s.keptMessages().KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1", Human: true, Code: assistantwire.CodeConversationBusy,
		Params:       map[string]any{"client_msg_id": "kept-pair-1", "text": "from pairing token"},
		CredentialID: "pair_deadbeef", OriginDeviceID: "",
	}); err != nil {
		t.Fatalf("KeepUndelivered pairing code: %v", err)
	}
	kPair := undeliveredOf(t, s, "conv1")[1]
	if kPair.CredentialID != "pair_deadbeef" || kPair.OriginDeviceID != "" {
		t.Fatalf("kept pairing message = (cred=%q, origin=%q), want (pair_deadbeef, empty)", kPair.CredentialID, kPair.OriginDeviceID)
	}
	if doubt, err := s.keptMessages().DeliverKeptNow(ctx, kPair); err != nil || doubt {
		t.Fatalf("deliverKept pairing code: doubt=%v err=%v", doubt, err)
	}
	if got := s.connectorCallContext(ctx, "conv1"); got.OriginDeviceID != "" {
		t.Fatalf("after pairing code deliverKept: OriginDeviceID = %q, want empty", got.OriginDeviceID)
	}

	// 3. Revoking the pairing-code CredentialID still blocks redelivery (errKeptSignedOut).
	s.keptMessages().RecordRevocationOnly("pair_deadbeef")
	if _, err := s.keptMessages().DeliverKeptNow(ctx, kPair); !errors.Is(err, s.keptMessages().KeptSignedOutErr()) {
		t.Fatalf("deliverKept revoked pairing code err = %v, want errKeptSignedOut", err)
	}
}

func TestScheduledTurnClearsOriginDeviceOnReusedConversation(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "conv1", Space: ""}})

	// 1. resumeOwn into a conversation previously used by a paired phone clears origin_device_id.
	s.setConversationOriginDevice("conv1", "dev_phone_a")
	if got := s.connectorCallContext(ctx, "conv1"); got.OriginDeviceID != "dev_phone_a" {
		t.Fatalf("setup OriginDeviceID = %q, want dev_phone_a", got.OriginDeviceID)
	}
	mustDo(t, s.schedule().ResumeOwn(ctx, "server", "conv1", map[string]any{"session_id": "conv1", "text": "scheduled follow-up"}, false))
	if got := s.connectorCallContext(ctx, "conv1"); got.OriginDeviceID != "" {
		t.Fatalf("after resumeOwn: OriginDeviceID = %q, want empty", got.OriginDeviceID)
	}

	// 2. Direct DeviceAssistantSend into an existing session_id (e.g. runTask) also clears origin_device_id.
	s.setConversationOriginDevice("conv1", "dev_phone_b")
	mustDo(t, s.call(ctx, "server", DeviceAssistantSend, map[string]any{"session_id": "conv1", "text": "scheduled task run"}, nil))
	if got := s.connectorCallContext(ctx, "conv1"); got.OriginDeviceID != "" {
		t.Fatalf("after DeviceAssistantSend to existing session: OriginDeviceID = %q, want empty", got.OriginDeviceID)
	}
}

func TestVoiceDelegatedTurnAttendedThenClearedByUnattendedTurn(t *testing.T) {
	ctx := context.Background()
	s, _, _ := infoUseService(t)

	// 1. Live voice delegation carries verified paired OriginDeviceID with Human=false (voice is not Human-elevated).
	if _, err := s.SendParams(ctx, SendParams{
		MachineID:      "m1",
		SessionID:      "qa-main",
		Params:         map[string]any{"text": "帮我给 Claude Duet 发消息", "client_msg_id": "voice-1122334455667788"},
		Human:          false,
		OriginDeviceID: "dev_phone_voice",
	}); err != nil {
		t.Fatalf("voice SendParams: %v", err)
	}
	got := s.connectorCallContext(ctx, "qa-main")
	if got.Track != "main" || got.TrackKind != "" || got.OriginDeviceID != "dev_phone_voice" {
		t.Fatalf("after voice turn: connectorCallContext = %+v, want track=main track_kind=\"\" origin_device_id=dev_phone_voice", got)
	}

	// 2. Subsequent unattended / scheduled / channel turn (empty OriginDeviceID) immediately clears origin_device_id
	//    so Ensemble and other connectors continue blocking unattended background writes.
	if _, err := s.SendParams(ctx, SendParams{
		MachineID: "m1",
		SessionID: "qa-main",
		Params:    map[string]any{"text": "定时巡检任务"},
	}); err != nil {
		t.Fatalf("unattended SendParams: %v", err)
	}
	got = s.connectorCallContext(ctx, "qa-main")
	if got.OriginDeviceID != "" {
		t.Fatalf("after unattended turn: OriginDeviceID = %q, want empty", got.OriginDeviceID)
	}
}
