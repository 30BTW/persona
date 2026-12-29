package wa

import (
	"context"
	"sync/atomic"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

func newTestWhatsmeowClient(user string) *whatsmeow.Client {
	jid := types.NewJID(user, types.DefaultUserServer)
	return whatsmeow.NewClient(&store.Device{ID: &jid}, waLog.Noop)
}

func TestHandleEventFencesStaleClientDisconnectedStreamReplacedAndDataEvents(t *testing.T) {
	cliOld := newTestWhatsmeowClient("12025550101")
	cliNew := newTestWhatsmeowClient("12025550102")
	wc := &waClient{cli: cliNew, connected: true}

	var (
		disconnectedCalls   atomic.Int32
		streamReplacedCalls atomic.Int32
		messageCalls        atomic.Int32
		chatReadCalls       atomic.Int32
		chatMuteCalls       atomic.Int32
		chatArchiveCalls    atomic.Int32
		contactCalls        atomic.Int32
		groupCalls          atomic.Int32
	)
	cb := BackendCallbacks{
		OnDisconnected:   func(error) { disconnectedCalls.Add(1) },
		OnStreamReplaced: func() { streamReplacedCalls.Add(1) },
		OnMessage:        func(Message, Chat, bool) { messageCalls.Add(1) },
		OnChatRead:       func(string, bool) { chatReadCalls.Add(1) },
		OnChatMute:       func(string, int64) { chatMuteCalls.Add(1) },
		OnChatArchive:    func(string, bool) { chatArchiveCalls.Add(1) },
		OnContact:        func(Contact) { contactCalls.Add(1) },
		OnGroup:          func(string, string, int) { groupCalls.Add(1) },
	}

	peerJID := types.NewJID("12025550999", types.DefaultUserServer)
	groupJID := types.NewJID("120363000000001", types.GroupServer)

	staleEvents := []any{
		&events.Disconnected{},
		&events.StreamReplaced{},
		&events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{Chat: peerJID, Sender: peerJID},
				ID:            "msg-stale-1",
			},
			Message: &waE2E.Message{Conversation: proto.String("stale hello")},
		},
		&events.Receipt{
			MessageSource: types.MessageSource{Chat: peerJID, IsFromMe: true},
			Type:          types.ReceiptTypeRead,
		},
		&events.MarkChatAsRead{
			JID:    peerJID,
			Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(true)},
		},
		&events.Mute{
			JID:    peerJID,
			Action: &waSyncAction.MuteAction{Muted: proto.Bool(true)},
		},
		&events.Archive{
			JID:    peerJID,
			Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)},
		},
		&events.Contact{
			JID:    peerJID,
			Action: &waSyncAction.ContactAction{FullName: proto.String("Stale Contact")},
		},
		&events.PushName{
			JID:         peerJID,
			NewPushName: "Stale Push",
		},
		&events.GroupInfo{
			JID:  groupJID,
			Name: &types.GroupName{Name: "Stale Group"},
		},
		&events.JoinedGroup{
			GroupInfo: types.GroupInfo{JID: groupJID, GroupName: types.GroupName{Name: "Stale Joined"}},
		},
	}

	var streamReplacedFinish error
	for _, ev := range staleEvents {
		wc.handleEvent(t.Context(), cliOld, true, cb, ev, func(err error) {
			if _, ok := ev.(*events.StreamReplaced); ok {
				streamReplacedFinish = err
			}
		})
	}

	if streamReplacedFinish == nil {
		t.Fatal("stale StreamReplaced did not signal finish for old client loop")
	}
	if disconnectedCalls.Load() != 0 {
		t.Fatalf("stale Disconnected fired OnDisconnected %d times", disconnectedCalls.Load())
	}
	if streamReplacedCalls.Load() != 0 {
		t.Fatalf("stale StreamReplaced fired OnStreamReplaced %d times", streamReplacedCalls.Load())
	}
	if messageCalls.Load() != 0 || chatReadCalls.Load() != 0 || chatMuteCalls.Load() != 0 ||
		chatArchiveCalls.Load() != 0 || contactCalls.Load() != 0 || groupCalls.Load() != 0 {
		t.Fatalf("stale client data events fired callbacks: msg=%d read=%d mute=%d archive=%d contact=%d group=%d",
			messageCalls.Load(), chatReadCalls.Load(), chatMuteCalls.Load(),
			chatArchiveCalls.Load(), contactCalls.Load(), groupCalls.Load())
	}
	wc.mu.Lock()
	stillCurrent := wc.cli == cliNew && wc.connected
	wc.mu.Unlock()
	if !stillCurrent {
		t.Fatal("stale client events clobbered active client state")
	}

	// Active client events must still deliver callbacks and update connected state.
	wc.handleEvent(t.Context(), cliNew, true, cb, &events.Disconnected{}, func(error) {})
	if disconnectedCalls.Load() != 1 {
		t.Fatalf("active Disconnected fired %d times, want 1", disconnectedCalls.Load())
	}
	wc.mu.Lock()
	if wc.connected {
		wc.mu.Unlock()
		t.Fatal("active Disconnected did not clear wc.connected")
	}
	wc.connected = true
	wc.mu.Unlock()

	var activeReplacedErr error
	wc.handleEvent(t.Context(), cliNew, true, cb, &events.StreamReplaced{}, func(err error) { activeReplacedErr = err })
	if streamReplacedCalls.Load() != 1 || activeReplacedErr == nil {
		t.Fatalf("active StreamReplaced calls=%d err=%v, want 1 and non-nil err", streamReplacedCalls.Load(), activeReplacedErr)
	}
	wc.mu.Lock()
	if wc.connected {
		wc.mu.Unlock()
		t.Fatal("active StreamReplaced did not clear wc.connected")
	}
	wc.mu.Unlock()
}

func TestDisconnectClearsHandlerIDAndIgnoresStaleClient(t *testing.T) {
	wc := &waClient{}
	cli1 := newTestWhatsmeowClient("12025550201")
	hid1 := cli1.AddEventHandler(func(any) {})
	cli2 := newTestWhatsmeowClient("12025550202")
	hid2 := cli2.AddEventHandler(func(any) {})

	prevCli, prevHID := wc.installClient(cli1, hid1, ProxyConfig{})
	if prevCli != nil || prevHID != 0 {
		t.Fatalf("first install returned prev=(%v, %d), want (nil, 0)", prevCli, prevHID)
	}
	prevCli, prevHID = wc.installClient(cli2, hid2, ProxyConfig{})
	if prevCli != cli1 || prevHID != hid1 {
		t.Fatalf("second install returned prev=(%v, %d), want (cli1, %d)", prevCli, prevHID, hid1)
	}
	wc.mu.Lock()
	wc.connected = true
	wc.mu.Unlock()

	// Disconnecting superseded cli1 must not clear cli2 or hid2.
	wc.disconnectClient(cli1, hid1)
	wc.mu.Lock()
	if wc.cli != cli2 || wc.handlerID != hid2 {
		wc.mu.Unlock()
		t.Fatalf("disconnecting stale cli1 clobbered cli2: cli=%v hid=%d", wc.cli, wc.handlerID)
	}
	wc.mu.Unlock()

	wc.Disconnect()
	wc.mu.Lock()
	if wc.cli != nil || wc.handlerID != 0 || wc.connected {
		wc.mu.Unlock()
		t.Fatalf("Disconnect did not clear client/handlerID/connected: cli=%v hid=%d connected=%v", wc.cli, wc.handlerID, wc.connected)
	}
	wc.mu.Unlock()
}

func TestClientFencingStateMachineRapid(t *testing.T) {
	peerJID := types.NewJID("12025550999", types.DefaultUserServer)
	groupJID := types.NewJID("120363000000001", types.GroupServer)

	rapid.Check(t, func(rt *rapid.T) {
		wc := &waClient{}
		type entry struct {
			cli *whatsmeow.Client
			hid uint32
		}
		var history []entry
		var curCli *whatsmeow.Client
		var curHID uint32
		curConnected := false

		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		for i := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // install a new client + handler
				cli := newTestWhatsmeowClient("12025550300")
				hid := cli.AddEventHandler(func(any) {})
				prevCli, prevHID := wc.installClient(cli, hid, ProxyConfig{})
				if prevCli != curCli || prevHID != curHID {
					rt.Fatalf("step %d: install prev=(%v,%d), want (%v,%d)", i, prevCli, prevHID, curCli, curHID)
				}
				if prevCli != nil {
					prevCli.RemoveEventHandler(prevHID)
				}
				history = append(history, entry{cli: cli, hid: hid})
				curCli, curHID, curConnected = cli, hid, false

			case 1: // mark current client connected (simulates Connected event state)
				if curCli == nil {
					continue
				}
				wc.mu.Lock()
				wc.connected = true
				wc.mu.Unlock()
				curConnected = true

			case 2: // Disconnect active client
				wc.Disconnect()
				curCli, curHID, curConnected = nil, 0, false

			case 3: // disconnectClient on any historical client
				if len(history) == 0 {
					continue
				}
				ent := history[rapid.IntRange(0, len(history)-1).Draw(rt, "discIdx")]
				wc.disconnectClient(ent.cli, ent.hid)
				if ent.cli == curCli {
					curCli, curHID, curConnected = nil, 0, false
				}

			case 4: // deliver event from any historical client
				if len(history) == 0 {
					continue
				}
				ent := history[rapid.IntRange(0, len(history)-1).Draw(rt, "evtIdx")]
				kind := rapid.IntRange(0, 4).Draw(rt, "evtKind")
				isCur := ent.cli == curCli
				var fired, finished int
				cb := BackendCallbacks{
					OnDisconnected:   func(error) { fired++ },
					OnStreamReplaced: func() { fired++ },
					OnChatRead:       func(string, bool) { fired++ },
					OnContact:        func(Contact) { fired++ },
					OnGroup:          func(string, string, int) { fired++ },
				}
				finish := func(error) { finished++ }
				switch kind {
				case 0:
					wc.handleEvent(context.Background(), ent.cli, true, cb, &events.Disconnected{}, finish)
					if isCur {
						curConnected = false
					}
				case 1:
					wc.handleEvent(context.Background(), ent.cli, true, cb, &events.StreamReplaced{}, finish)
					if isCur {
						curConnected = false
					}
					if finished != 1 {
						rt.Fatalf("step %d: StreamReplaced finished=%d, want 1", i, finished)
					}
				case 2:
					wc.handleEvent(context.Background(), ent.cli, true, cb, &events.MarkChatAsRead{
						JID:    peerJID,
						Action: &waSyncAction.MarkChatAsReadAction{Read: proto.Bool(true)},
					}, finish)
				case 3:
					wc.handleEvent(context.Background(), ent.cli, true, cb, &events.PushName{
						JID:         peerJID,
						NewPushName: "Peer",
					}, finish)
				case 4:
					wc.handleEvent(context.Background(), ent.cli, true, cb, &events.GroupInfo{
						JID:  groupJID,
						Name: &types.GroupName{Name: "Team"},
					}, finish)
				}
				wantFired := 0
				if isCur {
					wantFired = 1
				}
				if fired != wantFired {
					rt.Fatalf("step %d (kind=%d isCur=%v): callback fired=%d, want %d", i, kind, isCur, fired, wantFired)
				}
			}

			wc.mu.Lock()
			gotCli, gotHID, gotConn := wc.cli, wc.handlerID, wc.connected
			wc.mu.Unlock()
			if gotCli != curCli || gotHID != curHID || gotConn != curConnected {
				rt.Fatalf("step %d: state=(%v,%d,%v), want (%v,%d,%v)", i, gotCli, gotHID, gotConn, curCli, curHID, curConnected)
			}
		}
	})
}
