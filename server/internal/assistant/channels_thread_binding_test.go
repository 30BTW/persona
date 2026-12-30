//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/channelroute/routetest"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestChannelReceiveDualTopicContinuesFromLegacyKeyAfterReload(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	assertChannelDualTopicContinuesFromLegacyKeyAfterReload(t, s, f)
}

func TestChannelReceiveDualTopicPersistenceInPostgres(t *testing.T) {
	store := todoTestDB(t)
	_, f, _ := threadsChannelService(t, true)
	s := newServiceOn(t, f, store)
	assertChannelDualTopicContinuesFromLegacyKeyAfterReload(t, s, f)
}

func assertChannelDualTopicContinuesFromLegacyKeyAfterReload(t *testing.T, s *Service, f *fakeHub) {
	t.Helper()
	send := func(s *Service, m channel.Message) {
		t.Helper()
		receiveThreadMessage(t, s, m)
		waitAdmissionDrained(t, s)
	}
	dual := testDualThreadMessage()
	dual.ID, dual.Text = "first", "first topic message"
	send(s, dual)
	session := boundThread(s, testTopicThreadKey)
	if session == "" {
		t.Fatal("dual-format message has no binding")
	}
	registerAssistantSession(f, session)
	reloaded := newServiceOn(t, f, s.store())
	send(reloaded, channel.Message{ID: "second", Text: "legacy follow-up", Thread: testLegacyThreadKey})
	if f.sent() != 1 || lastSendOnceSession(f) != session {
		t.Fatalf("legacy follow-up after reload: starts=%d continuation=%q, want one start and %q", f.sent(), lastSendOnceSession(f), session)
	}

	// Structured coordinates still isolate topics if a plugin reuses an opaque key in another chat.
	dual.ID, dual.Text, dual.ChatID = "other", "different topic", "other_chat"
	send(reloaded, dual)
	if other := boundThread(reloaded, channelroute.TopicKey(dual.ChatID, dual.TopicID)); other == "" || other == session ||
		f.sent() != 2 || boundThread(reloaded, testLegacyThreadKey) != session {
		t.Fatalf("reused opaque key moved a different topic: first=%q other=%q", session, other)
	}
}

func TestChannelReceiveTopicBridgeRetriesUntilOldQueuesDrain(t *testing.T) {
	_, f, _ := threadsChannelService(t, true)
	store := &memStore{}
	now := time.Now().UTC()
	// Earlier managers could store the two aliases with different bindings.
	if err := store.PutSetting(t.Context(), channelbook.Key, map[string]any{"examplechat": map[string]any{"threads": map[string]*assistantwire.ChannelThreadBinding{
		testLegacyThreadKey: {MachineID: "server", SessionID: "legacy", At: now},
		testTopicThreadKey:  {MachineID: "server", SessionID: "structured", At: now},
	}}}); err != nil {
		t.Fatal(err)
	}
	s := newServiceOn(t, f, store)
	registerAssistantSession(f, "legacy")
	registerAssistantSession(f, "structured")
	dual := testDualThreadMessage()
	dual.ID, dual.Text = "bridge", "cross-format delivery"
	structured := dual
	structured.ID, structured.Thread = "prior", ""
	held, err := s.channels().Admit(t.Context(), "examplechat", structured, "", 0)
	if err != nil || held == nil {
		t.Fatalf("reserve the old structured route: %v", err)
	}
	receive := routetest.Receive(t, s.ChannelReceive, dual)
	var retry *rpc.Error
	if err := receive(); !errors.As(err, &retry) || retry.Code != CodeTryAgain {
		t.Fatalf("merge while a formerly independent queue is active = %v, want try_again", err)
	}
	held.Deliver()
	if err := receive(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	if boundThread(s, testTopicThreadKey) != "structured" || boundThread(s, testLegacyThreadKey) != "structured" || lastSendOnceSession(f) != "structured" {
		t.Fatal("redelivered bridge did not consolidate both aliases on the live structured binding")
	}
}

func TestChannelReceiveAliasWriteFailureCanRetry(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	store := s.store().(*memStore)
	dual := testDualThreadMessage()
	dual.ID, dual.Text = "retryable", "first topic message"
	receive := routetest.Receive(t, s.ChannelReceive, dual)
	store.FailPuts(errors.New("synthetic alias write failure"))
	var retry *rpc.Error
	if err := receive(); !errors.As(err, &retry) || retry.Code != CodeTryAgain {
		t.Fatalf("failed alias write = %v, want try_again", err)
	}
	if _, found := store.Raw(channelbook.StateKey); found {
		t.Fatal("a failed alias write consumed the message ID")
	}
	for _, key := range []string{testLegacyThreadKey, testTopicThreadKey} {
		if s.storedThreadBindingForTest("examplechat", key).IsThread() {
			t.Fatalf("failed write left a topic for %q", key)
		}
	}
	store.FailPuts(nil)
	if err := receive(); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	if session := boundThread(s, testLegacyThreadKey); session == "" || boundThread(s, testTopicThreadKey) != session || f.sent() != 1 {
		t.Fatalf("redelivery did not bind both keys to the same conversation: %q", session)
	}
}

func TestThreadBindingLookupPriorityAndExpiry(t *testing.T) {
	routetest.Lookup(t, testLegacyThreadKey, testTopicThreadKey, func(t *testing.T, now time.Time, hours int, stored map[string]*assistantwire.ChannelThreadBinding) string {
		_, f, _ := threadsChannelService(t, true)
		store := &memStore{}
		if err := store.PutSetting(t.Context(), channelbook.Key, map[string]any{"examplechat": map[string]any{"thread_idle_hours": hours, "threads": stored}}); err != nil {
			t.Fatal(err)
		}
		s := newServiceOn(t, f, store)
		s.setChannelTestClock(func() time.Time { return now })
		ref, err := s.threadBindingForTest(t.Context(), "examplechat", testDualThreadMessage())
		if err != nil {
			t.Fatal(err)
		}
		return routedManager{s}.Bound(ref)
	})
}

func TestThreadBindingRefreshAndResetPersistence(t *testing.T) {
	routetest.Reset(t, testDualThreadMessage(), testTopicThreadKey, channelbook.ErrSettingsWrite, freshRoutes(t))
}

func TestThreadRoutesRapid(t *testing.T) { routetest.Routes(t, freshRoutes(t)) }

// routedManager is a Service as routetest drives it.
type routedManager struct{ s *Service }

func freshRoutes(t *testing.T) routetest.Fresh[channelpace.Binding] {
	return func(c *routetest.Computer, now func() time.Time) (*platformtest.MemStore, func() routetest.Manager[channelpace.Binding]) {
		f, st := newFakeHub().withMachine(), &memStore{}
		f.ownModels, f.settings = true, &Settings{MachineID: "server", Main: routetest.Main}
		f.setSessions("server", c.Sessions()...)
		c.Listed = func(sess proto.Session) { f.sessions["server"] = append(f.sessions["server"], sess) }
		f.answerNode(DeviceSessionStart, c.StartAgent)
		f.assistantAnswer = c.StartAssistant
		f.onSendOnce = func(_ *fakeHub, p map[string]any) { c.Send(p) }
		f.answerApp(AppChannels, ChannelsList, routetest.Channels)
		return &st.MemStore, func() routetest.Manager[channelpace.Binding] {
			s := newServiceOn(t, f, st)
			s.setChannelTestClock(now)
			return routedManager{s}
		}
	}
}

func (m routedManager) Admit(id string, msg channel.Message) (channelpace.Binding, error) {
	return m.s.threadBindingForTest(context.Background(), id, msg)
}

func (m routedManager) Deliver(id string, msg channel.Message) error {
	admission, err := m.s.channels().Admit(context.Background(), id, msg, "", 0)
	if err == nil {
		admission.Deliver()
	}
	return err
}

func (m routedManager) Receive(ref channelpace.Binding, msg channel.Message) error {
	run, err := m.s.receiveChannelMessage(context.Background(), ref, msg, "", nil)
	if run == nil {
		return err
	}
	to := channel.Target{Kind: channel.TargetConversation, MachineID: run.MachineID, SessionID: run.SessionID}
	if ref.IsThread() { // /new in the message can have moved its thread on
		var all map[string]storedChannelPrefs
		_, _ = m.s.store().Setting(context.Background(), channelbook.Key, &all)
		ref = ref.At(all[ref.Channel()].ThreadTopics.Entities[assistantwire.ChannelTopicID(ref.Topic())].Generation)
		if m.Route(&ref, to) != nil {
			return err
		}
	} else if target, _ := m.s.channelTarget(context.Background(), ref.Channel()); target.isNew && !target.main {
		_ = m.Route(&ref, to)
	}
	m.s.channels().Start(run, &ref)
	return err
}

func (m routedManager) Route(ref *channelpace.Binding, target channel.Target) error {
	var err error
	*ref, err = m.s.channels().Route(context.Background(), *ref, nil, target)
	return err
}

func (m routedManager) Bound(ref channelpace.Binding) string {
	_, session, _ := m.s.channels().ThreadConversation(ref)
	return session
}

// Settings has the manager write what it has in memory: a conversation noted in a channel's recent list does.
func (m routedManager) Settings() []byte {
	m.s.channels().NoteConversation("examplechat", "server", routetest.Main)
	raw, _ := m.s.store().(*memStore).Raw(channelbook.Key)
	return raw
}

func (m routedManager) Close() { endLoops(m.s) }

func TestThreadBindingQueuedNewKeepsAdmittedRoute(t *testing.T) {
	s, _, hub := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(hub.release) })
	ctx := context.Background()
	receive := func(id, text string) {
		t.Helper()
		m := testDualThreadMessage()
		m.ID, m.Text, m.Thread, m.Owner = id, text, "", new(true)
		receiveThreadMessage(t, s, m)
	}
	receive("first", "First topic message")
	select {
	case <-hub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first topic message never reached the node")
	}
	receive("reset", "/new Start this topic over")
	channelUpdateDetail(t, channelAPIRequest(t, s, "PUT", "/api/v1/channels/examplechat", "full", `{"thread_mode":"channel_default","thread_idle_hours":1}`))
	release.Do(func() { close(hub.release) })
	waitAdmissionDrained(t, s)

	if got := boundThread(s, testTopicThreadKey); got != "s2" {
		t.Errorf("topic binding after the queued reset = %q, want the new topic conversation s2", got)
	}
	if rt, err := s.channelTarget(ctx, "examplechat"); err != nil || !rt.main {
		t.Errorf("queued topic reset changed the default target to %q: %v", rt.session.SessionID, err)
	}
}

func TestBindFullSessionThread(t *testing.T) {
	routetest.Guest(t, func(t *testing.T, scenario routetest.Scenario) {
		_, f := larkxCrossChatService(t, true)
		st := &memStore{}
		check := scenario.Seed(t, &st.MemStore)
		s := newServiceOn(t, f, st)
		switch scenario {
		case "two_live":
			registerAssistantSession(f, "old")
			fallthrough
		case "alias_live":
			registerAssistantSession(f, "other")
		case "queued":
			// A message of that thread waits for its delivery.
			if _, err := s.channels().Admit(t.Context(), "larkx", channel.Message{ID: "waiting", Text: "wait", Thread: "chat:root"}, "", 0); err != nil {
				t.Fatal(err)
			}
		case "offline", "unknown_device":
			err := errors.New("offline")
			if scenario == "unknown_device" {
				err = ErrNoDevice
			}
			f.answerNode(DeviceSessionGet, func(string, json.RawMessage) (any, error) { return nil, err })
		}
		check(func() bool {
			return (larkxDMHost{s}).BindFullSessionThread(t.Context(), "chat", "root", "server", "new")
		}, func(capture func()) {
			f.beforeSessionGet = func() {
				if !s.seedThreadBinding("larkx", "chat:root", "server", "winner") {
					t.Fatal("concurrent bind failed")
				}
				capture()
			}
		}, func() string {
			registerAssistantSession(f, "new")
			reloaded := newServiceOn(t, f, st)
			if err := reloaded.channelForward(t.Context(), "larkx", channel.Message{ID: "next", Text: "continue", Thread: "chat:root", ChatID: "chat", ChatKind: channel.ChatKindDirect, TopicID: "root"}); err != nil {
				t.Fatal(err)
			}
			return lastSendOnceSession(f)
		})
	})
}

func receiveThreadMessage(t *testing.T, s *Service, m channel.Message) {
	t.Helper()
	if err := routetest.Receive(t, s.ChannelReceive, m)(); err != nil {
		t.Fatal(err)
	}
}
