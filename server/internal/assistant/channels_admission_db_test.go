//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPluginChannelRecoversCommittedAdmission(t *testing.T) {
	dsn := newMigratedDatabase(t, db.ManagerSet)
	firstStore := openChannelDB(t, dsn)
	before, _, _ := admissionChannelService(t, true, firstStore)
	accepted, err := before.admitChannelMessage(t.Context(), "examplechat", channel.Message{
		ID: "queued", Thread: "topic", Text: "Recover this message.",
	}, "")
	if err != nil || accepted == nil {
		t.Fatalf("admission failed: %v", err)
	}
	firstStore.Close()

	store := openChannelDB(t, dsn)
	after, f, node := admissionChannelService(t, true, store)
	close(node.release)
	after.channelsReconnected(t.Context())
	waitAdmissionDrained(t, after)
	if row := channelReceipt(t, store, accepted.seq); row.State != assistantwire.ChannelDelivered || f.sent() != 1 || boundThread(after, "topic") == "" {
		t.Fatalf("recovered receipt state %q, sent %d", row.State, f.sent())
	}
}

func TestPluginChannelCrashReplaysTopicInOrder(t *testing.T) {
	dsn := newMigratedDatabase(t, db.ManagerSet)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, bin, "-test.run=^TestPluginChannelAdmissionCrashHelper$")
	child.Env = append(os.Environ(), "PERSONA_CHANNEL_CRASH_TEST_DSN="+dsn)
	out, err := child.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != channelAdmissionCrashExit {
		t.Fatalf("the assistant did not crash after signing for the queue: %v\n%s", err, out)
	}
	store := openChannelDB(t, dsn)
	pending, err := store.PendingChannelAdmissions(t.Context())
	if err != nil || len(pending) != 5 {
		t.Fatalf("restore queue: %v, %v", pending, err)
	}
	topic := pending[0].Topic
	for i, want := range []string{"first", "bridge", "reset", "after", "failure"} {
		row := channelReceipt(t, store, pending[i].Seq)
		if row.State != assistantwire.ChannelAccepted || row.Topic == "" || row.Topic != topic || row.Generation != 1 || row.MessageID != want {
			t.Fatalf("queued receipt %d = %q, %q, generation %d, topic %q", i, row.MessageID, row.State, row.Generation, row.Topic)
		}
		var payload channelAdmissionPayload
		if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.Message.ID != want || payload.Action != "original-owner-action" {
			t.Fatalf("pending message %q did not retain its payload and action: %v", want, err)
		}
	}

	after, f, node := admissionChannelService(t, true, store)
	close(node.release)
	var notes []string
	var notesMu sync.Mutex
	f.answerApp(AppChannels, ChannelsSend, func(raw json.RawMessage) (any, error) {
		var p struct {
			ReplyTo string `json:"reply_to"`
		}
		_ = json.Unmarshal(raw, &p)
		notesMu.Lock()
		notes = append(notes, p.ReplyTo)
		notesMu.Unlock()
		return map[string]any{}, nil
	})
	f.answerNode(DeviceSessionSendOnce, func(_ string, raw json.RawMessage) (any, error) {
		if strings.Contains(string(raw), "examplechat-failure") {
			return nil, errors.New("synthetic node refusal")
		}
		return map[string]any{}, nil
	})
	// Live ingress reaches the new process before its reconnect hook. It must
	// reserve behind the restored tail, even when an upstream retry comes first.
	receiveDBAdmission(t, after, channel.Message{ID: "bridge", Thread: testLegacyThreadKey, Text: "duplicate text"})
	arrival := testDualThreadMessage()
	arrival.Thread, arrival.ID, arrival.Text = "", "new-arrival", "New arrival."
	receiveDBAdmission(t, after, arrival)
	after.channelsReconnected(t.Context())
	waitAdmissionDrained(t, after)
	after.recoverChannelAdmissions(t.Context())
	for i, want := range []assistantwire.ChannelAdmissionState{assistantwire.ChannelDelivered, assistantwire.ChannelDelivered, assistantwire.ChannelDelivered, assistantwire.ChannelDelivered, assistantwire.ChannelFailed} {
		row := channelReceipt(t, store, pending[i].Seq)
		wantGeneration := uint64(1)
		if i >= 2 {
			wantGeneration = 2
		}
		if row.State != want || row.Generation != wantGeneration || row.Payload != nil || row.Checkpoint != nil {
			t.Fatalf("receipt %q: state %q, generation %d, payload retained %t", row.MessageID, row.State, row.Generation, row.Payload != nil)
		}
	}
	notesMu.Lock()
	gotNotes := slices.Clone(notes)
	notesMu.Unlock()
	if !slices.Equal(gotNotes, []string{"failure"}) {
		t.Fatalf("failure notices = %v", gotNotes)
	}
	if fromLegacy, fromStructured := boundThread(after, testLegacyThreadKey), boundThread(after, testTopicThreadKey); fromLegacy != "s2" || fromStructured != fromLegacy {
		t.Fatalf("topic bindings after reset = %q and %q", fromLegacy, fromStructured)
	}
	var order []string
	f.mu.Lock()
	for _, call := range f.calls {
		var params struct {
			Text        string `json:"text"`
			SessionID   string `json:"session_id"`
			ClientMsgID string `json:"client_msg_id"`
		}
		if call.Method != DeviceAssistantSend && call.Method != DeviceSessionSendOnce {
			continue
		}
		_ = json.Unmarshal(call.Params, &params)
		if call.Method == DeviceAssistantSend {
			switch {
			case strings.Contains(params.Text, "First request."):
				order = append(order, "first")
			case strings.Contains(params.Text, "Fresh request.") && !strings.Contains(params.Text, "/new"):
				order = append(order, "reset")
			default:
				order = append(order, "unexpected start")
			}
		} else {
			order = append(order, params.ClientMsgID+"@"+params.SessionID)
		}
	}
	f.mu.Unlock()
	want := []string{"first", "examplechat-bridge@s1", "reset", "examplechat-after@s2", "examplechat-failure@s2", "examplechat-new-arrival@s2"}
	if !slices.Equal(order, want) {
		t.Fatalf("node call order = %v, want %v", order, want)
	}
}

const channelAdmissionCrashExit = 42

func TestPluginChannelAdmissionCrashHelper(t *testing.T) {
	dsn := os.Getenv("PERSONA_CHANNEL_CRASH_TEST_DSN")
	if dsn == "" {
		return
	}
	s, _, node := admissionChannelService(t, true, openChannelDB(t, dsn))
	receiveDBAdmission(t, s, channel.Message{ID: "first", Thread: testLegacyThreadKey, Text: "First request."})
	waitChannelTestSignal(t, node.entered)
	m := testDualThreadMessage()
	m.ID, m.Text = "bridge", "Bridge request."
	receiveDBAdmission(t, s, m)
	m.Thread, m.ID, m.Text = "", "reset", "/new Fresh request."
	receiveDBAdmission(t, s, m)
	m.ID, m.Text = "after", "After the reset."
	receiveDBAdmission(t, s, m)
	m.ID, m.Text = "failure", "Fail with an explicit receipt."
	receiveDBAdmission(t, s, m)
	os.Exit(channelAdmissionCrashExit) // no worker or database cleanup in the old assistant
}

func TestPluginChannelAdmissionRollsBackReceiptAndAliases(t *testing.T) {
	freshDatabases(t) // adds a constraint that refuses a write
	dsn := newMigratedDatabase(t, db.ManagerSet)
	store := openChannelDB(t, dsn)
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	s, _, node := admissionChannelService(t, true, store)
	if _, err := conn.Exec(t.Context(), "ALTER TABLE settings ADD CONSTRAINT refuse_channel_state CHECK (key <> 'channels.state')"); err != nil {
		t.Fatal(err)
	}
	m := channel.Message{ID: "retry", Text: "Try again.", Thread: "topic"}
	raw, _ := json.Marshal(m)
	request := ChannelReceive{Channel: "examplechat", Message: raw}
	var retry *rpc.Error
	if err := s.ChannelReceive(t.Context(), request); !errors.As(err, &retry) || retry.Code != CodeTryAgain {
		t.Fatalf("rolled-back receipt was acknowledged: %v", err)
	}
	if seen, err := store.HasChannelAdmission(t.Context(), request.Channel, m.ID); err != nil || seen {
		t.Fatalf("failed acceptance left a receipt: %t, %v", seen, err)
	}
	var prefs map[string]*channelPrefs
	if found, err := store.Setting(t.Context(), channelsKey, &prefs); err != nil || found {
		t.Fatalf("failed acceptance left an alias: %t, %v", found, err)
	}
	if _, err := conn.Exec(t.Context(), "ALTER TABLE settings DROP CONSTRAINT refuse_channel_state"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChannelReceive(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	waitChannelTestSignal(t, node.entered)
	close(node.release)
	waitAdmissionDrained(t, s)
}

func TestPluginChannelReplaysDeliveryCheckpoint(t *testing.T) {
	for _, kind := range []string{"first turn after reset", "continuation"} {
		t.Run(kind, func(t *testing.T) {
			dsn := newMigratedDatabase(t, db.ManagerSet)
			store := openChannelDB(t, dsn)
			blocked := &blockedChannelSettlement{Store: store, channelAdmissionStore: store, reached: make(chan int64, 1)}
			f, node := newThreadAdmissionHub(true)
			close(node.release)
			hub := &channelReceiptTestHub{threadAdmissionHub: node, results: make(map[string]json.RawMessage)}
			service := func(st Store) *Service {
				return withSettings(t, f, New(Options{Hub: hub, Store: func() Store { return st }, Logf: testLogf(t)}))
			}
			registerAssistantSession(f, "prior")
			if err := store.PutSetting(t.Context(), channelsKey, map[string]channelPrefs{
				"examplechat": {Threads: map[string]*channelThread{
					"topic": {MachineID: "server", SessionID: "prior", At: time.Now()},
				}},
			}); err != nil {
				t.Fatal(err)
			}
			before := service(blocked)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			before.running.Store(&ctx)
			m := channel.Message{ID: "one", Thread: "topic", Text: "A follow-up."}
			want, generation := "prior", uint64(1)
			if kind == "first turn after reset" {
				m.Text, want, generation = "/new A first turn.", "s1", 2
			}
			receiveDBAdmission(t, before, m)
			var seq int64
			select {
			case seq = <-blocked.reached:
			case <-time.After(5 * time.Second):
				t.Fatal("the node did not take the message")
			}
			stop()
			waitAdmissionDrained(t, before)
			row := channelReceipt(t, store, seq)
			if row.State != assistantwire.ChannelAccepted || row.Generation != generation || len(row.Checkpoint) == 0 {
				t.Fatalf("interrupted commit left receipt %q, generation %d, checkpoint=%t", row.State, row.Generation, len(row.Checkpoint) > 0)
			}

			after := service(openChannelDB(t, dsn))
			after.channelsReconnected(t.Context())
			waitAdmissionDrained(t, after)
			row = channelReceipt(t, store, seq)
			if row.State != assistantwire.ChannelDelivered || row.Generation != generation || boundThread(after, "topic") != want {
				t.Fatalf("recovered receipt %q, generation %d, binding %q", row.State, row.Generation, boundThread(after, "topic"))
			}
			if runs := after.channelRuns("examplechat"); len(runs) != 1 || runs[0].SessionID != want || runs[0].ReplyTo != m.ID {
				t.Fatalf("recovered run: %+v", runs)
			}
			receiveDBAdmission(t, after, m)
			waitAdmissionDrained(t, after)
			f.mu.Lock()
			executions := len(f.sends) + len(f.sentOnce)
			f.mu.Unlock()
			hub.mu.Lock()
			replays := hub.replays
			hub.mu.Unlock()
			if executions != 1 || replays != 1 {
				t.Fatalf("node executions = %d, receipt replays = %d", executions, replays)
			}
		})
	}
}

type blockedChannelSettlement struct {
	Store
	channelAdmissionStore
	reached chan int64
}

func (s *blockedChannelSettlement) UpdateChannelAdmission(ctx context.Context, row db.ChannelAdmission, settings map[string]any) (bool, error) {
	if row.State != assistantwire.ChannelDelivered {
		return s.channelAdmissionStore.UpdateChannelAdmission(ctx, row, settings)
	}
	s.reached <- row.Seq
	<-ctx.Done()
	return false, ctx.Err()
}

// The node/hub survive an assistant restart and return the authoritative
// response only when the same execution identity is reused.
type channelReceiptTestHub struct {
	*threadAdmissionHub
	mu      sync.Mutex
	results map[string]json.RawMessage
	replays int
}

func (h *channelReceiptTestHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	var key string
	switch call.Method {
	case assistantwire.DeviceChannelStart:
		var p assistantwire.ChannelStartRequest
		_ = json.Unmarshal(call.Params, &p)
		if p.ID != "" {
			key = p.Epoch + "/" + string(p.ID)
		}
	case DeviceSessionSendOnce:
		var p struct {
			ID string `json:"client_msg_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		key = p.ID
	}
	if key == "" {
		return h.threadAdmissionHub.DeviceCall(ctx, call)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key = call.Device + "/" + key
	if raw, ok := h.results[key]; ok {
		h.replays++
		return raw, nil
	}
	raw, err := h.threadAdmissionHub.DeviceCall(ctx, call)
	if err == nil {
		h.results[key] = raw
	}
	return raw, err
}

func waitChannelTestSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel worker did not reach its checkpoint")
	}
}
