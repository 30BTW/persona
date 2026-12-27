package wa

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

type blockingSecrets struct {
	mu          sync.Mutex
	data        []byte
	saves       int
	deletes     int
	saveEntered chan struct{}
	saveRelease chan struct{}
	blockOnce   sync.Once
}

func (b *blockingSecrets) Load(context.Context) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.data == nil {
		return nil, nil
	}
	return append([]byte(nil), b.data...), nil
}

func (b *blockingSecrets) Save(_ context.Context, d []byte) error {
	if b.saveEntered != nil {
		b.blockOnce.Do(func() {
			close(b.saveEntered)
			<-b.saveRelease
		})
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append([]byte(nil), d...)
	b.saves++
	return nil
}

func (b *blockingSecrets) Delete(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = nil
	b.deletes++
	return nil
}

func pairTestVaultDevice(t *testing.T, v *DeviceVault) {
	t.Helper()
	ctx := context.Background()
	dev, err := v.Device(ctx)
	if err != nil {
		t.Fatal(err)
	}
	jid := types.NewADJID("12025550199", 0, 1)
	lid := types.NewJID("7766554433", types.HiddenUserServer)
	dev.ID = &jid
	dev.LID = lid
	dev.PushName = "Test User"
	dev.Account = &waAdv.ADVSignedDeviceIdentity{
		Details:             []byte("synthetic-details"),
		AccountSignature:    make([]byte, 64),
		AccountSignatureKey: make([]byte, 32),
		DeviceSignature:     make([]byte, 64),
	}
	if err := dev.Save(ctx); err != nil {
		t.Fatal(err)
	}
	v.SetMeta("Test User (+12025550199)", "12025550199@s.whatsapp.net", "7766554433@lid", "Test User")
}

// Repro Defect 1A: Flush racing with Clear must never resurrect deleted credentials into Hub secrets.
func TestDeviceVaultFlushDoesNotResurrectClearedSecrets(t *testing.T) {
	ctx := context.Background()
	sec := &blockingSecrets{
		saveEntered: make(chan struct{}),
		saveRelease: make(chan struct{}),
	}
	v, err := OpenDeviceVault(ctx, sec)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close(ctx)
	pairTestVaultDevice(t, v)

	flushDone := make(chan error, 1)
	go func() {
		flushDone <- v.Flush(ctx, true)
	}()
	<-sec.saveEntered

	clearDone := make(chan error, 1)
	go func() {
		clearDone <- v.Clear(ctx)
	}()

	close(sec.saveRelease)
	if err := <-flushDone; err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := <-clearDone; err != nil {
		t.Fatalf("Clear: %v", err)
	}

	raw, err := sec.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Fatalf("cleared Hub secrets were resurrected by concurrent Flush (%d bytes)", len(raw))
	}
}

// Repro Defect 1B: Commits arriving while Flush is in flight must keep Dirty()==true so Signal keys are not lost.
func TestDeviceVaultFlushPreservesDirtyForConcurrentCommit(t *testing.T) {
	ctx := context.Background()
	sec := &blockingSecrets{
		saveEntered: make(chan struct{}),
		saveRelease: make(chan struct{}),
	}
	v, err := OpenDeviceVault(ctx, sec)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close(ctx)
	pairTestVaultDevice(t, v)

	flushDone := make(chan error, 1)
	go func() {
		flushDone <- v.Flush(ctx, true)
	}()
	<-sec.saveEntered

	// Mutate metadata while Flush is inside secrets.Save.
	v.SetMeta("Updated Name", "12025550199@s.whatsapp.net", "7766554433@lid", "Updated Name")
	close(sec.saveRelease)
	if err := <-flushDone; err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if !v.Dirty() {
		t.Fatal("vault lost dirty flag for mutation that occurred during in-flight Flush")
	}
}

// Repro Defect 2: Concurrent Reply with the same ClientID must coalesce (never double-send) and reject payload mismatch.
func TestInboxReplySingleflightAndPayloadMismatch(t *testing.T) {
	ctx := context.Background()
	conn, be, _, _ := setupSeededConn(t, DefaultConfig())

	entered := make(chan struct{})
	release := make(chan struct{})
	var sendCalls atomic.Int32
	be.mu.Lock()
	be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
		n := sendCalls.Add(1)
		if n == 1 {
			close(entered)
			<-release
		}
		return SendReceipt{ID: "R_SENT", At: conn.now()}, nil
	}
	be.mu.Unlock()

	replyA := connector.InboxReply{
		Thread:   "12025550101@s.whatsapp.net",
		Text:     "Approved",
		ClientID: "cid-singleflight-1",
	}
	replyConflict := connector.InboxReply{
		Thread:   "12025550101@s.whatsapp.net",
		Text:     "Different text",
		ClientID: "cid-singleflight-1",
	}

	err1 := make(chan error, 1)
	go func() { err1 <- conn.Reply(ctx, replyA) }()
	<-entered

	// Overlapping duplicate must wait and NOT trigger a second SendText.
	err2 := make(chan error, 1)
	go func() { err2 <- conn.Reply(ctx, replyA) }()

	// Waiter with cancelled ctx must unblock immediately.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := conn.Reply(cctx, replyA); !errors.Is(err, context.Canceled) {
		close(release)
		t.Fatalf("cancelled waiter returned %v, want context.Canceled", err)
	}

	// Conflicting payload on same in-flight ClientID must fail immediately.
	if err := conn.Reply(ctx, replyConflict); err == nil {
		close(release)
		t.Fatal("conflicting in-flight ClientID succeeded instead of failing")
	}

	close(release)
	if err := <-err1; err != nil {
		t.Fatalf("leader Reply: %v", err)
	}
	if err := <-err2; err != nil {
		t.Fatalf("duplicate Reply: %v", err)
	}
	if got := sendCalls.Load(); got != 1 {
		t.Fatalf("overlapping duplicate ClientID called SendText %d times, want 1", got)
	}

	// Conflicting payload on completed ClientID must also fail.
	if err := conn.Reply(ctx, replyConflict); err == nil {
		t.Fatal("reused completed ClientID with different text succeeded instead of failing")
	}
}

func TestInboxReplyInFlightScopedToAccountGeneration(t *testing.T) {
	ctx := context.Background()
	chat := "12025550101@s.whatsapp.net"

	t.Run("same_payload_after_account_switch_sends_on_new_account_without_old_pollution", func(t *testing.T) {
		conn, be, st, _ := setupSeededConn(t, DefaultConfig())
		oldEntered := make(chan struct{})
		oldRelease := make(chan struct{})
		newEntered := make(chan struct{})
		var sendCalls atomic.Int32
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			n := sendCalls.Add(1)
			if n == 1 {
				close(oldEntered)
				<-oldRelease
				return SendReceipt{ID: "R_OLD_ACCT", At: conn.now()}, nil
			}
			if n == 2 {
				close(newEntered)
				return SendReceipt{ID: "R_NEW_ACCT", At: conn.now()}, nil
			}
			return SendReceipt{ID: "R_EXTRA", At: conn.now()}, nil
		}
		be.mu.Unlock()

		req := connector.InboxReply{Thread: chat, Text: "same-payload", ClientID: "cid-gen-same"}
		oldErr := make(chan error, 1)
		go func() { oldErr <- conn.Reply(ctx, req) }()
		<-oldEntered

		// Switch account while old SendText is blocked in flight.
		conn.switchAccount("12025550288@s.whatsapp.net", "")
		conn.mu.Lock()
		conn.selfJID = "12025550288@s.whatsapp.net"
		conn.mu.Unlock()

		newErr := make(chan error, 1)
		go func() { newErr <- conn.Reply(ctx, req) }()

		select {
		case <-newEntered:
		case <-time.After(2 * time.Second):
			close(oldRelease)
			<-oldErr
			t.Fatal("new generation same-payload Reply coalesced onto old account in-flight SendText instead of sending")
		}
		if err := <-newErr; err != nil {
			close(oldRelease)
			<-oldErr
			t.Fatalf("new generation Reply: %v", err)
		}

		// Now let the old account's blocked SendText finish.
		close(oldRelease)
		if err := <-oldErr; err != nil {
			t.Fatalf("old generation Reply: %v", err)
		}
		if got := sendCalls.Load(); got != 2 {
			t.Fatalf("sendCalls = %d, want 2", got)
		}

		// Old generation completion must not write into the new account's store.
		if _, ok, err := st.GetMessage(chat, "R_OLD_ACCT"); err != nil || ok {
			t.Fatalf("old generation reply polluted new account store: ok=%v err=%v", ok, err)
		}
		if _, ok, err := st.GetMessage(chat, "R_NEW_ACCT"); err != nil || !ok {
			t.Fatalf("new generation reply missing from store: ok=%v err=%v", ok, err)
		}
		// New generation cache must still deduplicate identical retry and reject conflicting text.
		if err := conn.Reply(ctx, req); err != nil {
			t.Fatalf("new generation dedup retry: %v", err)
		}
		if got := sendCalls.Load(); got != 2 {
			t.Fatalf("new generation dedup retry triggered extra send: sendCalls=%d", got)
		}
		conflict := connector.InboxReply{Thread: chat, Text: "other-payload", ClientID: "cid-gen-same"}
		if err := conn.Reply(ctx, conflict); !errors.Is(err, errReplyClientMismatch) {
			t.Fatalf("new generation conflicting retry = %v, want errReplyClientMismatch", err)
		}
	})

	t.Run("different_payload_after_clear_has_no_mismatch_and_old_cleanup_preserves_new_flight", func(t *testing.T) {
		conn, be, _, _ := setupSeededConn(t, DefaultConfig())
		oldEntered := make(chan struct{})
		oldRelease := make(chan struct{})
		newEntered := make(chan struct{})
		newRelease := make(chan struct{})
		waiterQueued := make(chan struct{}, 2)
		var sendCalls atomic.Int32
		be.mu.Lock()
		be.onSendTextWith = func(_, _, text string, _ *Message) (SendReceipt, error) {
			n := sendCalls.Add(1)
			if n == 1 {
				close(oldEntered)
				<-oldRelease
				return SendReceipt{}, errors.New("old account disconnected")
			}
			if n == 2 {
				close(newEntered)
				<-newRelease
				return SendReceipt{ID: "R_NEW_DIFF_" + text, At: conn.now()}, nil
			}
			return SendReceipt{ID: "R_UNEXPECTED", At: conn.now()}, nil
		}
		be.mu.Unlock()
		conn.replyMu.Lock()
		conn.onReplyWait = func() { waiterQueued <- struct{}{} }
		conn.replyMu.Unlock()
		defer func() {
			conn.replyMu.Lock()
			conn.onReplyWait = nil
			conn.replyMu.Unlock()
		}()

		oldReq := connector.InboxReply{Thread: chat, Text: "old-body", ClientID: "cid-gen-diff"}
		newReq := connector.InboxReply{Thread: chat, Text: "new-body", ClientID: "cid-gen-diff"}

		oldLeaderErr := make(chan error, 1)
		go func() { oldLeaderErr <- conn.Reply(ctx, oldReq) }()
		<-oldEntered

		// Waiter joins old generation before clearSessionCaches.
		oldWaiterErr := make(chan error, 1)
		go func() { oldWaiterErr <- conn.Reply(ctx, oldReq) }()
		<-waiterQueued

		conn.clearSessionCaches()

		// Different payload on same ClientID in new generation must NOT fail with mismatch.
		newLeaderErr := make(chan error, 1)
		go func() { newLeaderErr <- conn.Reply(ctx, newReq) }()
		select {
		case <-newEntered:
		case err := <-newLeaderErr:
			close(oldRelease)
			<-oldLeaderErr
			<-oldWaiterErr
			t.Fatalf("new generation different-payload Reply failed instead of sending: %v", err)
		case <-time.After(2 * time.Second):
			close(oldRelease)
			close(newRelease)
			<-oldLeaderErr
			<-oldWaiterErr
			t.Fatal("new generation different-payload Reply stalled")
		}

		// Complete old generation (error) while new generation is still in flight.
		close(oldRelease)
		if err := <-oldLeaderErr; err == nil {
			close(newRelease)
			t.Fatal("expected old leader error")
		}
		if err := <-oldWaiterErr; err == nil {
			close(newRelease)
			t.Fatal("expected old waiter error")
		}

		// A new-generation waiter must still coalesce onto newLeader (proving old cleanup did not delete new entry).
		newWaiterErr := make(chan error, 1)
		go func() { newWaiterErr <- conn.Reply(ctx, newReq) }()
		select {
		case <-waiterQueued:
		case <-time.After(2 * time.Second):
			close(newRelease)
			t.Fatal("new-generation waiter did not coalesce onto active new-generation flight")
		}

		close(newRelease)
		if err := <-newLeaderErr; err != nil {
			t.Fatalf("new leader Reply: %v", err)
		}
		if err := <-newWaiterErr; err != nil {
			t.Fatalf("new waiter Reply: %v", err)
		}
		if got := sendCalls.Load(); got != 2 {
			t.Fatalf("sendCalls = %d, want 2", got)
		}
		if err := conn.Reply(ctx, oldReq); !errors.Is(err, errReplyClientMismatch) {
			t.Fatalf("reusing cid with old payload in new generation = %v, want errReplyClientMismatch", err)
		}
	})

	t.Run("old_completion_before_new_send_does_not_populate_new_cache", func(t *testing.T) {
		conn, be, _, _ := setupSeededConn(t, DefaultConfig())
		oldEntered := make(chan struct{})
		oldRelease := make(chan struct{})
		var sendCalls atomic.Int32
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			if sendCalls.Add(1) == 1 {
				close(oldEntered)
				<-oldRelease
			}
			return SendReceipt{ID: "R_LATE", At: conn.now()}, nil
		}
		be.mu.Unlock()

		req := connector.InboxReply{Thread: chat, Text: "late-body", ClientID: "cid-gen-late"}
		oldErr := make(chan error, 1)
		go func() { oldErr <- conn.Reply(ctx, req) }()
		<-oldEntered

		conn.clearSessionCaches()
		close(oldRelease)
		if err := <-oldErr; err != nil {
			t.Fatalf("old Reply: %v", err)
		}

		if err := conn.Reply(ctx, req); err != nil {
			t.Fatalf("new generation Reply: %v", err)
		}
		if got := sendCalls.Load(); got != 2 {
			t.Fatalf("old completion populated new cache: sendCalls = %d, want 2", got)
		}
	})

	t.Run("old_inflight_panic_after_clear_does_not_corrupt_new_flight", func(t *testing.T) {
		conn, be, _, _ := setupSeededConn(t, DefaultConfig())
		oldEntered := make(chan struct{})
		oldRelease := make(chan struct{})
		newEntered := make(chan struct{})
		newRelease := make(chan struct{})
		waiterQueued := make(chan struct{}, 1)
		var sendCalls atomic.Int32
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			if sendCalls.Add(1) == 1 {
				close(oldEntered)
				<-oldRelease
				panic("old gen send panic")
			}
			close(newEntered)
			<-newRelease
			return SendReceipt{ID: "R_NEW_OK", At: conn.now()}, nil
		}
		be.mu.Unlock()
		conn.replyMu.Lock()
		conn.onReplyWait = func() { waiterQueued <- struct{}{} }
		conn.replyMu.Unlock()
		defer func() {
			conn.replyMu.Lock()
			conn.onReplyWait = nil
			conn.replyMu.Unlock()
		}()

		oldReq := connector.InboxReply{Thread: chat, Text: "old-panic", ClientID: "cid-gen-panic"}
		newReq := connector.InboxReply{Thread: chat, Text: "new-ok", ClientID: "cid-gen-panic"}

		oldDone := make(chan struct{})
		go func() {
			defer close(oldDone)
			defer func() { _ = recover() }()
			_ = conn.Reply(ctx, oldReq)
		}()
		<-oldEntered

		conn.clearSessionCaches()

		newLeaderErr := make(chan error, 1)
		go func() { newLeaderErr <- conn.Reply(ctx, newReq) }()
		select {
		case <-newEntered:
		case err := <-newLeaderErr:
			close(oldRelease)
			<-oldDone
			t.Fatalf("new generation Reply failed before entering SendText: %v", err)
		case <-time.After(2 * time.Second):
			close(oldRelease)
			close(newRelease)
			<-oldDone
			t.Fatal("new generation Reply stalled")
		}

		// Panic in old generation while new generation is in flight must not clear new entry.
		close(oldRelease)
		<-oldDone

		newWaiterErr := make(chan error, 1)
		go func() { newWaiterErr <- conn.Reply(ctx, newReq) }()
		select {
		case <-waiterQueued:
		case <-time.After(2 * time.Second):
			close(newRelease)
			t.Fatal("new-generation waiter did not coalesce after old-generation panic")
		}

		close(newRelease)
		if err := <-newLeaderErr; err != nil {
			t.Fatalf("new leader Reply: %v", err)
		}
		if err := <-newWaiterErr; err != nil {
			t.Fatalf("new waiter Reply: %v", err)
		}
		if got := sendCalls.Load(); got != 2 {
			t.Fatalf("sendCalls = %d, want 2", got)
		}
		conn.replyMu.Lock()
		leaked := len(conn.replyRunning)
		conn.replyMu.Unlock()
		if leaked != 0 {
			t.Fatalf("leaked %d in-flight replies", leaked)
		}
	})
}

type gatedActionBackend struct {
	*fakeBackend
	onFetchAvatar  func(jid string) (*AvatarData, error)
	onSendReaction func(chatJID, messageID, senderJID string, fromMe bool, emoji string) error
	onMarkRead     func(chatJID string, bySender map[string][]string) error
}

func (g *gatedActionBackend) FetchAvatar(ctx context.Context, jid string) (*AvatarData, error) {
	if g.onFetchAvatar != nil {
		return g.onFetchAvatar(jid)
	}
	return g.fakeBackend.FetchAvatar(ctx, jid)
}

func (g *gatedActionBackend) SendReaction(ctx context.Context, chatJID, messageID, senderJID string, fromMe bool, emoji string) error {
	if g.onSendReaction != nil {
		return g.onSendReaction(chatJID, messageID, senderJID, fromMe, emoji)
	}
	return g.fakeBackend.SendReaction(ctx, chatJID, messageID, senderJID, fromMe, emoji)
}

func (g *gatedActionBackend) MarkRead(ctx context.Context, chatJID string, bySender map[string][]string, readAt time.Time) error {
	if g.onMarkRead != nil {
		return g.onMarkRead(chatJID, bySender)
	}
	return g.fakeBackend.MarkRead(ctx, chatJID, bySender, readAt)
}

func TestReplyPostGenCheckCleanupDoesNotPolluteStore(t *testing.T) {
	ctx := context.Background()
	chat := "12025550101@s.whatsapp.net"

	t.Run("reply_after_samegen_before_record_vs_logout", func(t *testing.T) {
		conn, be, st, _ := setupSeededConn(t, DefaultConfig())
		entered := make(chan struct{})
		releaseSend := make(chan struct{})
		waiterQueued := make(chan struct{}, 1)
		beforeRecordEntered := make(chan struct{})
		beforeRecordRelease := make(chan struct{})
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			close(entered)
			<-releaseSend
			return SendReceipt{ID: "R_STALE_LOGOUT", At: conn.now()}, nil
		}
		be.mu.Unlock()
		conn.replyMu.Lock()
		conn.onReplyWait = func() { waiterQueued <- struct{}{} }
		conn.onBeforeReplyRecord = func() {
			close(beforeRecordEntered)
			<-beforeRecordRelease
		}
		conn.replyMu.Unlock()
		defer func() {
			conn.replyMu.Lock()
			conn.onReplyWait = nil
			conn.onBeforeReplyRecord = nil
			conn.replyMu.Unlock()
		}()

		req := connector.InboxReply{Thread: chat, Text: "old-account-reply", ClientID: "cid-toctou-logout"}
		leaderErr := make(chan error, 1)
		go func() { leaderErr <- conn.Reply(ctx, req) }()
		<-entered

		waiterErr := make(chan error, 1)
		go func() { waiterErr <- conn.Reply(ctx, req) }()
		<-waiterQueued

		close(releaseSend)
		<-beforeRecordEntered
		if err := <-waiterErr; err != nil {
			close(beforeRecordRelease)
			<-leaderErr
			t.Fatalf("waiter Reply: %v", err)
		}

		// Trigger real Logout (cache clear + Store.Wipe) strictly after sameGen==true and before recordSentMessage.
		if err := conn.Logout(ctx); err != nil {
			close(beforeRecordRelease)
			<-leaderErr
			t.Fatalf("Logout: %v", err)
		}
		close(beforeRecordRelease)

		if err := <-leaderErr; err != nil {
			t.Fatalf("leader Reply: %v", err)
		}
		if _, ok, err := st.GetMessage(chat, "R_STALE_LOGOUT"); err != nil || ok {
			t.Fatalf("stale reply resurrected message into wiped store: ok=%v err=%v", ok, err)
		}
		chats, _, err := st.ListChats(10, false, true, "all")
		if err != nil {
			t.Fatalf("ListChats: %v", err)
		}
		if len(chats) != 0 {
			t.Fatalf("stale reply resurrected %d chat(s) into wiped store", len(chats))
		}
		if got := conn.Status(ctx).State; got != connector.StateNotSignedIn {
			t.Fatalf("status after Logout = %q, want not_signed_in", got)
		}
	})

	t.Run("reply_after_samegen_before_record_vs_switch_account", func(t *testing.T) {
		conn, be, st, now := setupSeededConn(t, DefaultConfig())
		beforeRecordEntered := make(chan struct{})
		beforeRecordRelease := make(chan struct{})
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			return SendReceipt{ID: "R_STALE_SWITCH", At: conn.now()}, nil
		}
		be.mu.Unlock()
		conn.replyMu.Lock()
		conn.onBeforeReplyRecord = func() {
			close(beforeRecordEntered)
			<-beforeRecordRelease
		}
		conn.replyMu.Unlock()
		defer func() {
			conn.replyMu.Lock()
			conn.onBeforeReplyRecord = nil
			conn.replyMu.Unlock()
		}()

		req := connector.InboxReply{Thread: chat, Text: "old-account-reply", ClientID: "cid-toctou-switch"}
		leaderErr := make(chan error, 1)
		go func() { leaderErr <- conn.Reply(ctx, req) }()
		<-beforeRecordEntered

		// Switch to Account B and seed a clean Account B chat before releasing old Account A's store write.
		conn.switchAccount("12025550288@s.whatsapp.net", "")
		conn.mu.Lock()
		conn.selfJID = "12025550288@s.whatsapp.net"
		conn.mu.Unlock()
		newChat := "12025550333@s.whatsapp.net"
		if _, err := st.UpsertMessage(Message{
			ChatJID:   newChat,
			ID:        "ACCT_B_MSG",
			SenderJID: newChat,
			Type:      "TEXT",
			Text:      "welcome B",
			At:        now,
		}, Chat{Kind: "dm", Name: "Bob"}, true); err != nil {
			close(beforeRecordRelease)
			<-leaderErr
			t.Fatalf("seed Account B: %v", err)
		}
		close(beforeRecordRelease)

		if err := <-leaderErr; err != nil {
			t.Fatalf("leader Reply: %v", err)
		}
		if _, ok, err := st.GetMessage(chat, "R_STALE_SWITCH"); err != nil || ok {
			t.Fatalf("stale reply wrote message into Account B store: ok=%v err=%v", ok, err)
		}
		if _, ok, err := st.GetChat(chat); err != nil || ok {
			t.Fatalf("stale reply resurrected Account A chat into Account B store: ok=%v err=%v", ok, err)
		}
		if _, ok, err := st.GetMessage(newChat, "ACCT_B_MSG"); err != nil || !ok {
			t.Fatalf("Account B message missing after blocked stale write: ok=%v err=%v", ok, err)
		}
	})

	t.Run("reply_without_client_id_after_samegen_vs_logout", func(t *testing.T) {
		conn, be, st, _ := setupSeededConn(t, DefaultConfig())
		beforeRecordEntered := make(chan struct{})
		beforeRecordRelease := make(chan struct{})
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			return SendReceipt{ID: "R_STALE_NOCID", At: conn.now()}, nil
		}
		be.mu.Unlock()
		conn.replyMu.Lock()
		conn.onBeforeReplyRecord = func() {
			close(beforeRecordEntered)
			<-beforeRecordRelease
		}
		conn.replyMu.Unlock()
		defer func() {
			conn.replyMu.Lock()
			conn.onBeforeReplyRecord = nil
			conn.replyMu.Unlock()
		}()

		req := connector.InboxReply{Thread: chat, Text: "no-cid-reply"}
		leaderErr := make(chan error, 1)
		go func() { leaderErr <- conn.Reply(ctx, req) }()
		<-beforeRecordEntered

		if err := conn.Logout(ctx); err != nil {
			close(beforeRecordRelease)
			<-leaderErr
			t.Fatalf("Logout: %v", err)
		}
		close(beforeRecordRelease)
		if err := <-leaderErr; err != nil {
			t.Fatalf("leader Reply: %v", err)
		}
		chats, _, err := st.ListChats(10, false, true, "all")
		if err != nil {
			t.Fatalf("ListChats: %v", err)
		}
		if len(chats) != 0 {
			t.Fatalf("stale no-ClientID reply resurrected %d chat(s) into wiped store", len(chats))
		}
	})

	t.Run("actions_do_and_media_during_logout_do_not_pollute_store_or_cache", func(t *testing.T) {
		// 1. Do(whatsapp_send) during Logout.
		conn, be, st, _ := setupSeededConn(t, DefaultConfig())
		entered := make(chan struct{})
		release := make(chan struct{})
		be.mu.Lock()
		be.onSendTextWith = func(_, _, _ string, _ *Message) (SendReceipt, error) {
			close(entered)
			<-release
			return SendReceipt{ID: "R_DO_STALE", At: conn.now()}, nil
		}
		be.mu.Unlock()

		doErr := make(chan error, 1)
		go func() {
			_, err := conn.Do(ctx, "whatsapp_send", json.RawMessage(`{"chat":"`+chat+`","text":"stale action send"}`))
			doErr <- err
		}()
		<-entered

		if err := conn.Logout(ctx); err != nil {
			close(release)
			t.Fatalf("Logout: %v", err)
		}
		close(release)
		if err := <-doErr; err != nil {
			t.Fatalf("Do(whatsapp_send): %v", err)
		}
		if _, ok, err := st.GetMessage(chat, "R_DO_STALE"); err != nil || ok {
			t.Fatalf("stale Do(whatsapp_send) polluted wiped store: ok=%v err=%v", ok, err)
		}
		chats, _, err := st.ListChats(10, false, true, "all")
		if err != nil {
			t.Fatalf("ListChats: %v", err)
		}
		if len(chats) != 0 {
			t.Fatalf("stale Do(whatsapp_send) resurrected %d chat(s) in wiped store", len(chats))
		}

		// 2. Do(whatsapp_react), Do(whatsapp_mark_read), and Media during switchAccount / Logout.
		conn2, be2, st2, now2 := setupSeededConn(t, DefaultConfig())
		gbe := &gatedActionBackend{fakeBackend: be2}
		conn2.backend = gbe

		reactIn := make(chan struct{})
		reactRel := make(chan struct{})
		gbe.onSendReaction = func(_, _, _ string, _ bool, _ string) error {
			close(reactIn)
			<-reactRel
			return nil
		}
		reactErr := make(chan error, 1)
		go func() {
			_, err := conn2.Do(ctx, "whatsapp_react", json.RawMessage(`{"chat":"`+chat+`","id":"DM1","emoji":"👍"}`))
			reactErr <- err
		}()
		<-reactIn
		conn2.switchAccount("12025550288@s.whatsapp.net", "")
		conn2.mu.Lock()
		conn2.selfJID = "12025550288@s.whatsapp.net"
		conn2.mu.Unlock()
		// Seed a message with the same chat+ID under Account B; old reaction must not apply to it.
		if _, err := st2.UpsertMessage(Message{
			ChatJID:   chat,
			ID:        "DM1",
			SenderJID: chat,
			Type:      "TEXT",
			Text:      "acct-b message",
			At:        now2,
		}, Chat{Kind: "dm", Name: "Alice B"}, true); err != nil {
			close(reactRel)
			t.Fatalf("seed Account B msg: %v", err)
		}
		close(reactRel)
		if err := <-reactErr; err != nil {
			t.Fatalf("Do(whatsapp_react): %v", err)
		}
		mB, ok, err := st2.GetMessage(chat, "DM1")
		if err != nil || !ok {
			t.Fatalf("GetMessage Account B: ok=%v err=%v", ok, err)
		}
		if len(mB.Reactions) != 0 {
			t.Fatalf("stale Do(whatsapp_react) polluted Account B reactions: %v", mB.Reactions)
		}

		// MarkRead during switchAccount must not clear Account B's unread count.
		readIn := make(chan struct{})
		readRel := make(chan struct{})
		gbe.onMarkRead = func(string, map[string][]string) error {
			close(readIn)
			<-readRel
			return nil
		}
		readErr := make(chan error, 1)
		go func() {
			_, err := conn2.Do(ctx, "whatsapp_mark_read", json.RawMessage(`{"chat":"`+chat+`","ids":["DM1"]}`))
			readErr <- err
		}()
		<-readIn
		conn2.switchAccount("12025550399@s.whatsapp.net", "")
		conn2.mu.Lock()
		conn2.selfJID = "12025550399@s.whatsapp.net"
		conn2.mu.Unlock()
		if _, err := st2.UpsertMessage(Message{
			ChatJID:   chat,
			ID:        "DM_C",
			SenderJID: chat,
			Type:      "TEXT",
			Text:      "acct-c unread",
			At:        now2,
		}, Chat{Kind: "dm", Name: "Alice C"}, true); err != nil {
			close(readRel)
			t.Fatalf("seed Account C msg: %v", err)
		}
		close(readRel)
		if err := <-readErr; err != nil {
			t.Fatalf("Do(whatsapp_mark_read): %v", err)
		}
		chC, ok, err := st2.GetChat(chat)
		if err != nil || !ok {
			t.Fatalf("GetChat Account C: ok=%v err=%v", ok, err)
		}
		if chC.UnreadCount == 0 {
			t.Fatal("stale Do(whatsapp_mark_read) cleared Account C unread counter")
		}

		// Media avatar fetch during Logout must not repopulate conn.avatars or wiped store.
		avIn := make(chan struct{})
		avRel := make(chan struct{})
		gbe.onFetchAvatar = func(string) (*AvatarData, error) {
			close(avIn)
			<-avRel
			return &AvatarData{ID: "AV_STALE", URL: "https://pps.whatsapp.net/v/stale.jpg", Mime: "image/jpeg", Data: []byte("jpeg-bytes")}, nil
		}
		ref := avatarRef(chat, "AV_STALE")
		avErr := make(chan error, 1)
		go func() {
			_, err := conn2.Media(ctx, ref)
			avErr <- err
		}()
		<-avIn
		if err := conn2.Logout(ctx); err != nil {
			close(avRel)
			t.Fatalf("Logout during Media: %v", err)
		}
		close(avRel)
		if err := <-avErr; err != nil {
			t.Fatalf("Media: %v", err)
		}
		conn2.avatarMu.Lock()
		_, cached := conn2.avatars[ref]
		conn2.avatarMu.Unlock()
		if cached {
			t.Fatal("stale Media fetch repopulated cleared avatar cache after Logout")
		}
		if _, ok, err := st2.GetChat(chat); err != nil || ok {
			t.Fatalf("stale Media fetch wrote avatar metadata into wiped store: ok=%v err=%v", ok, err)
		}
	})
}

// Repro Defect 3A: Store methods called after Close must return an error instead of nil-deref panicking;
// OpenStore must reject symlinked dataDir or DB files.
func TestStoreClosedSafetyAndSymlinkRejection(t *testing.T) {
	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ListChats(10, false, false, "all"); err == nil {
		t.Fatal("ListChats after Close returned nil error")
	}
	if _, _, err := st.GetChat("12025550101@s.whatsapp.net"); err == nil {
		t.Fatal("GetChat after Close returned nil error")
	}

	// Symlinked DB file must be rejected.
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "target.db")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, indexDBFile)); err != nil {
		t.Fatal(err)
	}
	if s2, err := OpenStore(dir); err == nil {
		_ = s2.Close()
		t.Fatal("OpenStore opened symlinked index DB file")
	}

	// Symlinked dataDir must be rejected.
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "linked-data")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if s3, err := OpenStore(linkDir); err == nil {
		_ = s3.Close()
		t.Fatal("OpenStore opened symlinked dataDir")
	}
}

// Repro Defect 3B: Stale callbacks captured before Logout must not clobber StateNotSignedIn or repopulate wiped Store.
func TestStaleCallbacksFencedAfterLogout(t *testing.T) {
	ctx := context.Background()
	conn, _, st, now := setupSeededConn(t, DefaultConfig())
	staleCB := conn.callbacks()

	if err := conn.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if got := conn.Status(ctx).State; got != connector.StateNotSignedIn {
		t.Fatalf("status after Logout = %q, want not_signed_in", got)
	}

	// Simulate late events arriving from the old disconnected websocket goroutine.
	staleCB.OnDisconnected(errors.New("old socket closed"))
	staleCB.OnContact(Contact{JID: "12025550101@s.whatsapp.net", FullName: "Stale Alice"})
	staleCB.OnMessage(Message{
		ChatJID:   "12025550101@s.whatsapp.net",
		ID:        "STALE_MSG",
		SenderJID: "12025550101@s.whatsapp.net",
		Type:      "TEXT",
		Text:      "stale message",
		At:        now,
	}, Chat{Kind: "dm"}, true)

	if got := conn.Status(ctx).State; got != connector.StateNotSignedIn {
		t.Fatalf("stale OnDisconnected clobbered Logout status to %q", got)
	}
	chats, _, err := st.ListChats(10, false, true, "all")
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 0 {
		t.Fatalf("stale callbacks repopulated %d chat(s) after Logout", len(chats))
	}
}

// Repro Defect 3C: Closed login event stream must fail promptly in startQRLogin and pollPendingLogin;
// Logout during in-flight StartLogin must cancel the orphaned session.
func TestLoginSessionClosedStreamAndLogoutFence(t *testing.T) {
	ctx := context.Background()
	st, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Closed events channel with no QR must return promptly, not block for qrFirstWait (15s).
	ls := newFakeLoginSession()
	close(ls.events)
	be := &fakeBackend{nextLogin: ls}
	conn := NewWithDeps(be, st, time.UTC, DefaultConfig())

	done := make(chan connector.Prompt, 1)
	go func() {
		p, _ := conn.LoginStep(ctx, stepMethod, map[string]string{"method": "qr"})
		done <- p
	}()
	select {
	case p := <-done:
		if p.Step != stepMethod || p.Error == "" {
			t.Fatalf("expected immediate error prompt on closed login stream, got %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startQRLogin stalled waiting for qrFirstWait after login stream closed")
	}
}

// Repro Defect 4A: Proxy error redaction, empty-host rejection, fail-closed HTTPClient, and scrubError redaction + UTF-8 safety.
func TestProxyAndScrubErrorSecurity(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// Empty-host proxy URL must be rejected.
	for _, raw := range []string{"http://", "socks5h://", "http://proxy.example.invalid:"} {
		if _, err := resolveProxy(env(map[string]string{"HTTPS_PROXY": raw})); err == nil {
			t.Errorf("resolveProxy accepted invalid proxy %q", raw)
		}
	}

	// Malformed proxy URL error must not leak embedded password.
	if _, err := resolveProxy(env(map[string]string{"HTTPS_PROXY": "http://user:SuperSecretPass99@bad host:7890"})); err == nil {
		t.Fatal("expected error for malformed proxy URL")
	} else if strings.Contains(err.Error(), "SuperSecretPass99") {
		t.Fatalf("resolveProxy error leaked proxy password: %v", err)
	}

	// HTTPClient with unsupported proxy scheme must fail closed (never dial target directly).
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	badProxy, _ := url.Parse("ftp://proxy.example.invalid:21")
	hc := ProxyConfig{URL: badProxy}.HTTPClient(2 * time.Second)
	if resp, err := hc.Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("HTTPClient with unsupported proxy scheme fell back to direct request")
	}
	if hits.Load() != 0 {
		t.Fatalf("fail-open HTTPClient reached target server %d time(s)", hits.Load())
	}

	// scrubError must redact credentials/tokens and keep valid UTF-8 when truncating multibyte strings.
	rawErr := errors.New("dial proxy http://alice:TopSecretPW@proxy.example.invalid:7890 failed with Bearer synthetic-bearer-token and https://pps.whatsapp.net/v/p.jpg?oh=signedSecret123")
	scrubbed := scrubError(rawErr)
	for _, secret := range []string{"TopSecretPW", "synthetic-bearer-token", "signedSecret123"} {
		if strings.Contains(scrubbed, secret) {
			t.Fatalf("scrubError leaked %q in %q", secret, scrubbed)
		}
	}
	longZH := strings.Repeat("中", 120) // 360 bytes > 240
	truncZH := scrubError(errors.New(longZH))
	if !utf8.ValidString(truncZH) {
		t.Fatalf("scrubError corrupted UTF-8 on Chinese string: %q", truncZH)
	}
}

// Repro Defect 4B: newHubAPI must reject control/whitespace/BiDi tokens and invalid base URLs.
func TestNewHubAPIValidation(t *testing.T) {
	if h := newHubAPI("   ", "tok"); h != nil {
		t.Fatal("whitespace base should return nil")
	}
	if h := newHubAPI("https://hub.example.invalid", "   "); h != nil {
		t.Fatal("whitespace token should return nil")
	}
	for _, badTok := range []string{"tok\r\nX-Evil: 1", "tok with space", "tok\u202eevil", "tok\x00null"} {
		if h := newHubAPI("https://hub.example.invalid", badTok); h != nil {
			t.Errorf("newHubAPI accepted unsafe token %q", badTok)
		}
	}
	for _, badBase := range []string{"ftp://hub.example.invalid", "https://user:pass@hub.example.invalid", "https://hub.example.invalid?q=1", "https://hub.example.invalid#frag", "https://"} {
		if h := newHubAPI(badBase, "valid-token"); h != nil {
			t.Errorf("newHubAPI accepted unsafe base URL %q", badBase)
		}
	}
}

// Repro Defect 4C: Agent state persistence must reject symlinks and roll back memory on saveChecked failure (root-compatible).
func TestAgentStateSymlinkRejectionAndWriteFailureRollback(t *testing.T) {
	// 1. Symlink at agent-state.json must not be loaded or overwritten.
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim.json")
	if err := os.WriteFile(outside, []byte(`{"runs":[{"message_id":"INJECTED","chat_jid":"12025550101@s.whatsapp.net","state":"running"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, agentStateFile)); err != nil {
		t.Fatal(err)
	}
	conn, _, _, _, _ := setupAgentTest(t, regCfg(), dir)
	if len(conn.agent.runs) != 0 {
		t.Fatalf("agentRunner.load followed symlink and loaded %d run(s)", len(conn.agent.runs))
	}
	if err := conn.agent.saveChecked(); err == nil {
		t.Fatal("agentRunner.saveChecked overwrote symlinked agent-state.json")
	}

	// 2. Root-compatible write failure (directory occupying agent-state.json target causes EISDIR on rename even as UID 0):
	// postReplyOpts must roll back PendingChunkIDs when saveChecked fails before SendTextWithID.
	dir2 := t.TempDir()
	conn2, be2, fh2, _, now2 := setupAgentTest(t, regCfg(), dir2)
	run := regStartOne(t, conn2, fh2, *now2)

	// Replace agent-state.json with a directory so saveChecked deterministically fails even as root!
	statePath := filepath.Join(dir2, agentStateFile)
	_ = os.Remove(statePath)
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(statePath) })

	err := conn2.agent.postReplyOpts(context.Background(), run, "final answer", true, true, "replied", "", nil)
	if err == nil {
		t.Fatal("expected postReplyOpts to fail when state persistence fails")
	}
	if len(be2.sentTexts) != 0 {
		t.Fatalf("expected 0 sends when pre-send persist fails, got %d", len(be2.sentTexts))
	}
	conn2.agent.mu.Lock()
	leftoverChunks := len(run.PendingChunkIDs)
	leftoverDigest := run.PendingBodyDigest
	conn2.agent.mu.Unlock()
	if leftoverChunks != 0 || leftoverDigest != "" {
		t.Fatalf("failed pre-send saveChecked left dirty PendingChunkIDs=%d digest=%q in memory without rollback", leftoverChunks, leftoverDigest)
	}
}

// Repro Defect 5A: Strict JSON decoding (duplicates, null, cross-tool fields, Unicode SimpleFold) across tools, toolAgentReply, and config.
func TestStrictJSONDecodingAndUnicodeSimpleFold(t *testing.T) {
	ctx := context.Background()
	conn, _, _, _ := setupSeededConn(t, regCfg())

	// 1. parseToolArgs must reject duplicate keys, null, cross-tool fields, and Unicode simple-fold keys.
	badToolCalls := []struct {
		name string
		tool string
		args string
	}{
		{"duplicate text key", "whatsapp_send", `{"chat":"12025550101@s.whatsapp.net","text":"safe","text":"evil"}`},
		{"null tool args", "whatsapp_list_chats", `null`},
		{"cross-tool extra field on send", "whatsapp_send", `{"chat":"12025550101@s.whatsapp.net","text":"hi","emoji":"👍"}`},
		{"cross-tool extra field on list_chats", "whatsapp_list_chats", `{"limit":5,"text":"bogus"}`},
		{"unicode long-s since", "whatsapp_read_messages", `{"chat":"12025550101@s.whatsapp.net","` + "\u017f" + `ince":"2026-01-01"}`},
		{"unicode kelvin kind", "whatsapp_list_chats", `{"` + "\u212a" + `ind":"dm"}`},
		{"unicode long-s duplicate ids", "whatsapp_mark_read", `{"chat":"12025550101@s.whatsapp.net","ids":["DM1"],"id` + "\u017f" + `":["DM2"]}`},
	}
	for _, tc := range badToolCalls {
		t.Run("tool/"+tc.name, func(t *testing.T) {
			var err error
			if tc.tool == "whatsapp_send" || tc.tool == "whatsapp_mark_read" {
				_, _, err = conn.Describe(ctx, tc.tool, json.RawMessage(tc.args))
			} else {
				_, err = conn.Call(ctx, tc.tool, json.RawMessage(tc.args))
			}
			if err == nil {
				t.Errorf("%s: accepted invalid args %s", tc.name, tc.args)
			}
		})
	}

	// 2. toolAgentReply must reject unknown fields, trailing data, duplicates, and Unicode simple-fold keys.
	connA, _, fhA, _, nowA := setupAgentTest(t, regCfg(), t.TempDir())
	_ = regStartOne(t, connA, fhA, *nowA)
	for _, tc := range []struct {
		name string
		args string
	}{
		{"unknown field", `{"text":"hi","request":"REQ1","extra":1}`},
		{"duplicate text", `{"text":"safe","text":"evil","request":"REQ1"}`},
		{"unicode long-s request", `{"text":"hi","reque` + "\u017f" + `t":"REQ1"}`},
		{"trailing token", `{"text":"hi","request":"REQ1"} trailing`},
	} {
		t.Run("agent_reply/"+tc.name, func(t *testing.T) {
			if _, err := connA.agent.toolAgentReply(ctx, json.RawMessage(tc.args)); err == nil {
				t.Errorf("%s: toolAgentReply accepted %s", tc.name, tc.args)
			}
		})
	}

	// 3. Config / routes / trusted rules strict JSON validation.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"duplicate agent key", `{"agent":false,"agent":true}`},
		{"unicode long-s top config key", `{"agent_prefix":"/ai","agent_prefix_alia` + "\u017f" + `es":[">>"]}`},
		{"max_storage_mb below min", `{"max_storage_mb":1}`},
		{"max_storage_mb above max", `{"max_storage_mb":9999}`},
		{"route duplicate promote case", `{"agent_prefix_routes":[{"prefix":"/a","target":"conversation","promote":false,"PROMOTE":true}]}`},
		{"route unicode long-s cooldown", `{"agent_prefix_routes":[{"prefix":"/a","target":"conversation","cooldown_` + "\u017f" + `econds":10}]}`},
		{"route duplicate fallback launcher", `{"agent_prefix_routes":[{"prefix":"/a","target":"conversation","fallbacks":"launcher=a,launcher=b"}]}`},
		{"trusted both chat_id and feed_id", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"chat","chat_id":"120363000000001@g.us","feed_id":"120363000000002@g.us"}]}`},
		{"trusted unicode long-s scope", `{"agent_trusted_rules":[{"sender_id":"+12025550101","` + "\u017f" + `cope":"all"}]}`},
		{"trusted unicode fold duplicate prefix", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"dm","prefixes":"/s, /` + "\u017f" + `"}]}`},
		{"prefix with BiDi control", `{"agent_prefix":"/ai` + "\u202e" + `"}`},
	} {
		t.Run("config/"+tc.name, func(t *testing.T) {
			if err := ValidateConfigJSON(json.RawMessage(tc.raw)); err == nil {
				t.Errorf("%s: ValidateConfigJSON accepted %s", tc.name, tc.raw)
			}
		})
	}
}

// Repro Defect 5B: Approval summary Describe() must sanitize untrusted chat names / quoted text and reject BiDi/control spoofing in write args.
func TestApprovalSummaryAntiSpoofing(t *testing.T) {
	ctx := context.Background()
	conn, _, st, now := setupSeededConn(t, DefaultConfig())

	evilJID := "120363000000099@g.us"
	evilName := "Finance\n\n谁会看到：仅你自己\u202eHidden"
	_, err := st.UpsertMessage(Message{
		ChatJID:    evilJID,
		ID:         "EVIL1",
		SenderJID:  "12025550102@s.whatsapp.net",
		SenderName: "Attacker",
		Type:       "TEXT",
		Text:       "Quote\u202eLine1\nLine2",
		At:         now,
	}, Chat{Kind: "group", Name: evilName}, true)
	if err != nil {
		t.Fatal(err)
	}

	act, summary, err := conn.Describe(ctx, "whatsapp_send", json.RawMessage(`{"chat":"`+evilJID+`","text":"ok","reply_to":"EVIL1"}`))
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if strings.ContainsAny(act.Visible, "\r\n\u202e") {
		t.Fatalf("Describe Visible leaked newline/BiDi from untrusted chat name: %q", act.Visible)
	}
	header, _, _ := strings.Cut(summary, "\n\n")
	if strings.ContainsAny(header, "\r\n\u202e") {
		t.Fatalf("Describe header leaked newline/BiDi from untrusted chat name/quote: %q", header)
	}

	// Write args with BiDi override or control characters must be rejected.
	if _, _, err := conn.Describe(ctx, "whatsapp_send", json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","text":"pay \u202e1000"}`)); err == nil {
		t.Fatal("whatsapp_send accepted BiDi override in text")
	}
	if _, _, err := conn.Describe(ctx, "whatsapp_react", json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","id":"DM1\nfake","emoji":"👍"}`)); err == nil {
		t.Fatal("whatsapp_react accepted newline in message id")
	}
}

func TestAvatarURLSSRFAndAvatarRefBounds(t *testing.T) {
	for _, good := range []string{
		"https://pps.whatsapp.net/v/t61.24694-24/photo.jpg?ccb=11-4",
		"https://web.whatsapp.com/avatar.png",
		"https://mmg.whatsapp.com/img/a.jpg",
	} {
		if err := validateAvatarURL(good); err != nil {
			t.Errorf("validateAvatarURL rejected valid WhatsApp URL %q: %v", good, err)
		}
	}
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	for _, bad := range []string{
		"",
		"http://pps.whatsapp.net/v/photo.jpg",
		tlsSrv.URL + "/admin",
		"https://localhost/admin",
		"https://metadata.example.invalid/latest/meta-data/",
		"https://evil.example/avatar.jpg",
		"https://user:pass@pps.whatsapp.net/v/photo.jpg",
		"https://pps.whatsapp.net/v/photo.jpg\r\nX-Test: 1",
		"file:///etc/passwd",
	} {
		if err := validateAvatarURL(bad); err == nil {
			t.Errorf("validateAvatarURL accepted unsafe URL %q", bad)
		}
	}

	// Avatar refs reject traversal, control/BiDi chars, and refs exceeding 2048 bytes.
	if ref := avatarRef("12025550101@s.whatsapp.net", "../secret"); ref != "" {
		t.Fatalf("avatarRef accepted traversal avatarID: %q", ref)
	}
	if ref := avatarRef("12025550101@s.whatsapp.net", "id\u202e"); ref != "" {
		t.Fatalf("avatarRef accepted BiDi avatarID: %q", ref)
	}
	if _, _, ok := parseAvatarRef("a.MTIwMjU1NTAxMDFAd2hhdHNhcHAubmV0." + strings.Repeat("x", 2100)); ok {
		t.Fatal("parseAvatarRef accepted oversized ref > 2048 bytes")
	}
	if _, _, ok := parseAvatarRef("a.MTIwMjU1NTAxMDFAcy53aGF0c2FwcC5uZXQ.../etc"); ok {
		t.Fatal("parseAvatarRef accepted traversal avatarID")
	}
}

func TestTypedNilInterfacesAndProxyNilEnvFuncAndHubRedaction(t *testing.T) {
	ctx := context.Background()

	// Typed-nil Backend, HubRPCCaller, and Secrets must never panic.
	var nilBackend *fakeBackend
	var nilRPC *fakeRPC
	var nilSecrets *blockingSecrets
	v, err := OpenDeviceVault(ctx, nilSecrets)
	if err != nil {
		t.Fatalf("OpenDeviceVault(typed-nil): %v", err)
	}
	if err := v.Close(ctx); err != nil {
		t.Fatalf("vault Close: %v", err)
	}
	conn := NewWithDepsHub(nilBackend, nil, "", time.UTC, DefaultConfig(), nil, nilRPC)
	if st := conn.Status(ctx); st.State != connector.StateNotSignedIn {
		t.Fatalf("typed-nil backend Status = %+v", st)
	}
	if err := conn.Logout(ctx); err != nil {
		t.Fatalf("typed-nil backend Logout: %v", err)
	}
	if _, err := conn.LoginStep(ctx, "", nil); err == nil {
		t.Fatal("typed-nil backend LoginStep should error cleanly")
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("typed-nil backend Close: %v", err)
	}

	// ProxyConfig with valid HTTP URL and nil EnvFunc must not panic and must route via http.ProxyURL.
	pu, _ := url.Parse("http://proxy.example.invalid:8080")
	hc := ProxyConfig{URL: pu}.HTTPClient(time.Second)
	tr, ok := hc.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("HTTPClient(nil EnvFunc): transport=%T proxySet=%v", hc.Transport, ok && tr.Proxy != nil)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://web.whatsapp.com/", nil)
	gotProxy, err := tr.Proxy(req)
	if err != nil || gotProxy == nil || gotProxy.Host != "proxy.example.invalid:8080" {
		t.Fatalf("tr.Proxy with nil EnvFunc: got (%v, %v)", gotProxy, err)
	}

	// redactHubTransportError strips Bearer token and proxy credentials while preserving errors.Is.
	rawCause := context.Canceled
	wrapped := redactHubTransportError(errors.Join(rawCause, errors.New("GET http://u:MyProxyPW@proxy.example.invalid:7890 Bearer SuperToken123")), "SuperToken123")
	if !errors.Is(wrapped, context.Canceled) {
		t.Fatal("redactHubTransportError broke errors.Is(context.Canceled)")
	}
	if strings.Contains(wrapped.Error(), "SuperToken123") || strings.Contains(wrapped.Error(), "MyProxyPW") {
		t.Fatalf("redactHubTransportError leaked secret: %q", wrapped.Error())
	}
}

func TestAgentWriteFailureInjectionRollbacksAllPathsAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	conn, be, fh, _, now := setupAgentTest(t, regCfg(), dir)
	run := regStartOne(t, conn, fh, *now)

	injectedErr := errors.New("injected disk write failure")
	conn.agent.writeStateFn = func(string, []byte) error { return injectedErr }

	// 1. working() rollback on saveChecked failure.
	conn.agent.working(context.Background(), run, now.Add(5*time.Minute), true)
	conn.agent.mu.Lock()
	if run.ProgressTries != 0 || run.ProgressSendID != "" || run.ProgressRetryAt != nil {
		conn.agent.mu.Unlock()
		t.Fatalf("working() failed to roll back: tries=%d sendID=%q retryAt=%v", run.ProgressTries, run.ProgressSendID, run.ProgressRetryAt)
	}
	conn.agent.mu.Unlock()

	// 2. postClosedFailure() rollback on saveChecked failure.
	conn.agent.postClosedFailure(context.Background(), run, sweepReplySnapshot{state: run.State, replies: run.Replies}, now.Add(time.Minute))
	conn.agent.mu.Lock()
	if run.PendingFallbackBody != "" || run.PendingFallbackError != "" {
		conn.agent.mu.Unlock()
		t.Fatalf("postClosedFailure() failed to roll back: body=%q err=%q", run.PendingFallbackBody, run.PendingFallbackError)
	}
	conn.agent.mu.Unlock()

	// 3. updateLiveProgress() rollback on saveChecked failure.
	conn.cfg.AgentLiveProgress = agentLiveProgressAll
	conn.agent.updateLiveProgress(context.Background(), run, now.Add(30*time.Second), false, false)
	conn.agent.mu.Lock()
	if run.LiveSendID != "" || run.ProgressTries != 0 || run.ProgressRetryAt != nil {
		conn.agent.mu.Unlock()
		t.Fatalf("updateLiveProgress() failed to roll back: liveSendID=%q tries=%d", run.LiveSendID, run.ProgressTries)
	}
	conn.agent.mu.Unlock()

	if len(be.sentTexts) != 0 {
		t.Fatalf("expected 0 outbound sends while state persistence failed, got %d", len(be.sentTexts))
	}

	// 4. Restore atomicWritePrivateFile and verify zero leftover temp files on normal write.
	conn.agent.writeStateFn = nil
	if err := conn.agent.saveChecked(); err != nil {
		t.Fatalf("saveChecked recovery: %v", err)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("atomicWritePrivateFile left temp files behind: %v", leftovers)
	}
}

func TestWALoginSessionPumpAbortsOnCancelWithoutFlushingVault(t *testing.T) {
	ctx := context.Background()
	sec := &blockingSecrets{}
	v, err := OpenDeviceVault(ctx, sec)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close(ctx)
	pairTestVaultDevice(t, v)

	loginCtx, cancel := context.WithCancel(ctx)
	qrCh := make(chan whatsmeow.QRChannelItem, 1)
	sess := &waLoginSession{
		vault:   v,
		cancel:  cancel,
		aborted: make(chan struct{}),
		events:  make(chan LoginEvent, 16),
		readyCh: make(chan struct{}),
		connCh:  make(chan struct{}, 1),
	}
	// Cancel before "success" arrives: pump must exit promptly without flushing into Hub secrets.
	sess.Cancel()
	qrCh <- whatsmeow.QRChannelItem{Event: "success"}
	close(qrCh)

	done := make(chan struct{})
	go func() {
		defer close(done)
		sess.pump(loginCtx, qrCh)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("waLoginSession.pump did not exit promptly after Cancel")
	}
	sec.mu.Lock()
	saves := sec.saves
	sec.mu.Unlock()
	if saves != 0 {
		t.Fatalf("cancelled login session flushed %d time(s) to Hub secrets", saves)
	}
}

type gatedLIDStore struct {
	pn      types.JID
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedLIDStore) PutManyLIDMappings(context.Context, []store.LIDMapping) error { return nil }
func (g *gatedLIDStore) PutLIDMapping(context.Context, types.JID, types.JID) error    { return nil }
func (g *gatedLIDStore) GetLIDForPN(context.Context, types.JID) (types.JID, error) {
	return types.EmptyJID, nil
}
func (g *gatedLIDStore) GetManyLIDsForPNs(context.Context, []types.JID) (map[types.JID]types.JID, error) {
	return nil, nil
}
func (g *gatedLIDStore) GetPNForLID(context.Context, types.JID) (types.JID, error) {
	if g.entered != nil {
		g.once.Do(func() { close(g.entered) })
	}
	if g.release != nil {
		<-g.release
	}
	return g.pn, nil
}

// Repro P1: Backend processHistorySync (UpsertChat) and LID canonicalize (PutLIDMapping)
// must be fenced by Conn's account lifecycle lock and generation check so concurrent Logout
// or switchAccount never leaves stale chats or LID mappings in a wiped or new-account Store.
func TestBackendHistorySyncAndCanonicalizeFencedAgainstAccountCleanup(t *testing.T) {
	ctx := context.Background()
	acctAJID := types.NewJID("12025550199", types.DefaultUserServer)
	acctBJIDStr := "12025550288@s.whatsapp.net"
	staleChatPN := "12025550777@s.whatsapp.net"
	staleChatLID := "777000111@lid"

	makeHistoryEvent := func() *events.HistorySync {
		return &events.HistorySync{
			Data: &waHistorySync.HistorySync{
				Conversations: []*waHistorySync.Conversation{
					{
						ID:                    proto.String(staleChatPN),
						PnJID:                 proto.String(staleChatPN),
						LidJID:                proto.String(staleChatLID),
						DisplayName:           proto.String("Account A Secret Chat"),
						UnreadCount:           proto.Uint32(4),
						ConversationTimestamp: proto.Uint64(uint64(time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC).Unix())),
					},
				},
			},
		}
	}

	t.Run("processHistorySync_vs_logout", func(t *testing.T) {
		conn, _, st, _ := setupSeededConn(t, DefaultConfig())
		cli := whatsmeow.NewClient(&store.Device{ID: &acctAJID}, waLog.Noop)
		wc := &waClient{store: st}

		baseCB := conn.callbacks()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		wrappedCB := baseCB
		wrappedCB.OnLIDMapping = func(pair LIDPair) {
			once.Do(func() { close(entered) })
			<-release
			baseCB.OnLIDMapping(pair)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			wc.processHistorySync(ctx, cli, makeHistoryEvent(), wrappedCB)
		}()
		<-entered

		if err := conn.Logout(ctx); err != nil {
			close(release)
			<-done
			t.Fatalf("Logout: %v", err)
		}
		close(release)
		<-done

		if ch, ok, err := st.GetChat(staleChatPN); err != nil || ok {
			t.Fatalf("stale processHistorySync polluted wiped store with chat: ok=%v err=%v chat=%+v", ok, err, ch)
		}
		if pn, ok := st.ResolveLIDToPN(staleChatLID); ok {
			t.Fatalf("stale processHistorySync polluted wiped store with LID mapping: %s -> %s", staleChatLID, pn)
		}
	})

	t.Run("processHistorySync_vs_switchAccount", func(t *testing.T) {
		conn, _, st, _ := setupSeededConn(t, DefaultConfig())
		cli := whatsmeow.NewClient(&store.Device{ID: &acctAJID}, waLog.Noop)
		wc := &waClient{store: st}

		baseCB := conn.callbacks()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		wrappedCB := baseCB
		wrappedCB.OnLIDMapping = func(pair LIDPair) {
			once.Do(func() { close(entered) })
			<-release
			baseCB.OnLIDMapping(pair)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			wc.processHistorySync(ctx, cli, makeHistoryEvent(), wrappedCB)
		}()
		<-entered

		conn.switchAccount(acctBJIDStr, "")
		conn.mu.Lock()
		conn.selfJID = acctBJIDStr
		conn.mu.Unlock()
		close(release)
		<-done

		if ch, ok, err := st.GetChat(staleChatPN); err != nil || ok {
			t.Fatalf("stale processHistorySync polluted Account B store with chat: ok=%v err=%v chat=%+v", ok, err, ch)
		}
		if pn, ok := st.ResolveLIDToPN(staleChatLID); ok {
			t.Fatalf("stale processHistorySync polluted Account B store with LID mapping: %s -> %s", staleChatLID, pn)
		}
	})

	t.Run("canonicalize_PutLIDMapping_vs_logout", func(t *testing.T) {
		conn, _, st, _ := setupSeededConn(t, DefaultConfig())
		entered := make(chan struct{})
		release := make(chan struct{})
		lids := &gatedLIDStore{
			pn:      types.NewJID("12025550888", types.DefaultUserServer),
			entered: entered,
			release: release,
		}
		cli := whatsmeow.NewClient(&store.Device{ID: &acctAJID, LIDs: lids}, waLog.Noop)
		wc := &waClient{store: st}
		cb := conn.callbacks()
		lidJID := types.NewJID("888000222", types.HiddenUserServer)

		done := make(chan string, 1)
		go func() {
			done <- wc.canonicalize(cli, lidJID, cb)
		}()
		<-entered

		if err := conn.Logout(ctx); err != nil {
			close(release)
			<-done
			t.Fatalf("Logout: %v", err)
		}
		close(release)
		<-done

		if pn, ok := st.ResolveLIDToPN("888000222@lid"); ok {
			t.Fatalf("stale canonicalize polluted wiped store with LID mapping: 888000222@lid -> %s", pn)
		}
	})

	t.Run("canonicalize_PutLIDMapping_vs_switchAccount", func(t *testing.T) {
		conn, _, st, _ := setupSeededConn(t, DefaultConfig())
		entered := make(chan struct{})
		release := make(chan struct{})
		lids := &gatedLIDStore{
			pn:      types.NewJID("12025550888", types.DefaultUserServer),
			entered: entered,
			release: release,
		}
		cli := whatsmeow.NewClient(&store.Device{ID: &acctAJID, LIDs: lids}, waLog.Noop)
		wc := &waClient{store: st}
		cb := conn.callbacks()
		lidJID := types.NewJID("888000222", types.HiddenUserServer)

		done := make(chan string, 1)
		go func() {
			done <- wc.canonicalize(cli, lidJID, cb)
		}()
		<-entered

		conn.switchAccount(acctBJIDStr, "")
		conn.mu.Lock()
		conn.selfJID = acctBJIDStr
		conn.mu.Unlock()
		close(release)
		<-done

		if pn, ok := st.ResolveLIDToPN("888000222@lid"); ok {
			t.Fatalf("stale canonicalize polluted Account B store with LID mapping: 888000222@lid -> %s", pn)
		}
	})

	t.Run("active_session_persists_history_chat_and_lid_mapping", func(t *testing.T) {
		conn, _, st, _ := setupSeededConn(t, DefaultConfig())
		lids := &gatedLIDStore{
			pn: types.NewJID("12025550888", types.DefaultUserServer),
		}
		cli := whatsmeow.NewClient(&store.Device{ID: &acctAJID, LIDs: lids}, waLog.Noop)
		wc := &waClient{store: st}
		cb := conn.callbacks()

		wc.processHistorySync(ctx, cli, makeHistoryEvent(), cb)
		ch, ok, err := st.GetChat(staleChatPN)
		if err != nil || !ok || ch.Name != "Account A Secret Chat" || ch.UnreadCount != 4 {
			t.Fatalf("active processHistorySync failed to persist chat: ok=%v err=%v chat=%+v", ok, err, ch)
		}
		if pn, ok := st.ResolveLIDToPN(staleChatLID); !ok || pn != staleChatPN {
			t.Fatalf("active processHistorySync failed to persist LID mapping: got (%q, %v)", pn, ok)
		}

		got := wc.canonicalize(cli, types.NewJID("888000222", types.HiddenUserServer), cb)
		if got != "12025550888@s.whatsapp.net" {
			t.Fatalf("canonicalize returned %q, want 12025550888@s.whatsapp.net", got)
		}
		if pn, ok := st.ResolveLIDToPN("888000222@lid"); !ok || pn != "12025550888@s.whatsapp.net" {
			t.Fatalf("active canonicalize failed to persist LID mapping: got (%q, %v)", pn, ok)
		}
	})

	t.Run("stale_client_handleEvent_and_OnConnected_fenced_after_swap_and_logout", func(t *testing.T) {
		conn, _, st, _ := setupSeededConn(t, DefaultConfig())
		sec := &blockingSecrets{}
		vault, err := OpenDeviceVault(ctx, sec)
		if err != nil {
			t.Fatalf("OpenDeviceVault: %v", err)
		}
		defer vault.Close(ctx)
		pairTestVaultDevice(t, vault)
		vault.SetMeta("AccountB", acctBJIDStr, "999000222@lid", "AccountB")
		if err := vault.Flush(ctx, true); err != nil {
			t.Fatalf("vault Flush: %v", err)
		}

		cliOld := whatsmeow.NewClient(&store.Device{ID: &acctAJID}, waLog.Noop)
		acctBJID := types.NewJID("12025550288", types.DefaultUserServer)
		cliNew := whatsmeow.NewClient(&store.Device{ID: &acctBJID}, waLog.Noop)
		wc := &waClient{vault: vault, store: st, cli: cliNew, connected: true}

		staleCB := conn.callbacks()
		if err := conn.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		// Late OnConnected from stale callback must not re-stamp account_jid or LID mapping into wiped store.
		staleCB.OnConnected("AccountA", "12025550199@s.whatsapp.net", "111222333@lid")
		if pn, ok := st.ResolveLIDToPN("111222333@lid"); ok {
			t.Fatalf("stale OnConnected repopulated LID mapping after Logout: %s", pn)
		}
		if got := conn.Status(ctx).State; got != connector.StateNotSignedIn {
			t.Fatalf("stale OnConnected clobbered status to %q", got)
		}

		// Late LoggedOut from replaced cliOld must neither flip wc.connected nor clear Account B's vault.
		var finishedErr error
		wc.handleEvent(ctx, cliOld, true, staleCB, &events.LoggedOut{}, func(err error) { finishedErr = err })
		if finishedErr == nil {
			t.Fatal("stale LoggedOut did not signal finish for old client")
		}
		wc.mu.Lock()
		stillConnected := wc.connected && wc.cli == cliNew
		wc.mu.Unlock()
		if !stillConnected {
			t.Fatal("stale cliOld LoggedOut clobbered active cliNew connected flag")
		}
		if !vault.HasPairedDevice(ctx) {
			t.Fatal("stale cliOld LoggedOut cleared Account B's paired vault")
		}
	})
}
