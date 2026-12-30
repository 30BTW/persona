//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// A refused final edit leaves the progress card's original Stop button visible.
// Its callback must not stop a later turn in the same conversation.
func TestFeishuStaleStopAfterRefusedFinalEdit(t *testing.T) {
	needsLarkLayer(t)
	s, f, r, posts := endHub(t)
	ctx := context.Background()
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "c1", Assistant: true, State: proto.StateWorking, Status: proto.StatusWorking})
	old := r.Ext["card"]
	if old == "" || !strings.Contains((*posts)[0]["card"].(string), `"a":"stop"`) {
		t.Fatal("normal progress did not send a Stop card")
	}
	f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return nil, feishuAPIError(230001) })
	before := len(*posts)
	finishRun(s, r, &channel.Result{Answer: "Synthetic final answer"})
	if runWaits(s, r.ID) {
		t.Fatal("finished run remains current")
	}
	if len(*posts) != before+1 || !strings.Contains((*posts)[before]["card"].(string), "Synthetic final answer") {
		t.Fatalf("answer fallback did not post: %v", *posts)
	}
	next := bareCotRun(s, func(r *channel.Run) { r.ID = "fb_new" })
	f.answerApp(AppFeishu, FeishuPost, func(p json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(p, &m)
		*posts = append(*posts, m)
		return map[string]any{"message_id": "om_current"}, nil
	})
	feishuSink{s}.progress(ctx, next, time.Second, nil, "")
	if next.Ext["card"] != "om_current" {
		t.Fatal("new progress message was not recorded")
	}
	a := stopCardAction(channelpace.BotTargetOf(r))
	a.Context.MessageID = old
	result := s.larkModule().Action(ctx, a, "")
	if got := f.interrupted(); len(got) != 0 {
		t.Fatalf("stale progress card interrupted the newer working turn: %v (toast %+v)", got, result.Toast)
	}
	a = stopCardAction(channelpace.BotTargetOf(next))
	a.Context.MessageID = "om_current"
	result = s.larkModule().Action(ctx, a, "")
	if result.Toast == nil || result.Toast.Type != "success" {
		t.Fatalf("current progress card rejected: %+v", result)
	}
	s.larkModule().Action(ctx, a, "") // redelivery of the current card is harmless too
	if got := f.interrupted(); len(got) != 1 || got[0] != "server/c1" {
		t.Fatalf("current card interrupts %v", got)
	}
}

// Keep callbacks in the same old wire shape: no new run identifier is required.
func staleStopAction(target botTarget, mid string) *botcard.CardAction {
	a := stopCardAction(target)
	a.Context.MessageID = mid
	return a
}

// currentStopCard registers the watched ownership that a normal progress send keeps.
func currentStopCard(s *Service, target botTarget, edit ...func(*channel.Run)) *botcard.CardAction {
	r := &channel.Run{ID: "fb_stop", Channel: channel.Feishu, MachineID: target.MachineID, SessionID: target.SessionID, TargetKind: target.Kind, Ext: map[string]string{"card": "om_stop"}}
	a := staleStopAction(channelpace.BotTargetOf(r), r.Ext["card"])
	for _, f := range edit {
		f(r)
	}
	runs := []*channel.Run{r}
	for _, o := range s.channels().Runs("") {
		runs = append(runs, &o)
	}
	keepRuns(s, time.Now, runs...)
	return a
}

func TestFeishuStaleStopOwnership(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, name := range []string{"current", "missing message", "unknown message", "missing target", "wrong machine", "wrong session", "wrong kind", "unknown kind", "wrong channel", "entity only", "unwatched", "removed", "recalled", "finished", "answering", "answer retry", "held waiting", "held continuation", "finished turn"} {
		t.Run(name, func(t *testing.T) {
			s, f := stopCardHub(t, FeishuFeatures{Main: true, Agents: true})
			target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"}
			var edit func(*channel.Run)
			switch name {
			case "wrong channel":
				edit = func(r *channel.Run) { r.Channel = "example" }
			case "entity only":
				edit = func(r *channel.Run) { r.Ext = map[string]string{"card_id": "om_stop"} }
			case "recalled":
				edit = func(r *channel.Run) { r.Recalled = true }
			case "held waiting":
				edit = func(r *channel.Run) { r.Held = true }
			case "held continuation":
				edit = func(r *channel.Run) { r.Held, r.Seen = true, true }
			case "finished turn":
				edit = func(r *channel.Run) { r.Seen = true }
			default:
				edit = func(*channel.Run) {}
			}
			a := currentStopCard(s, target, edit)
			turn := liveTurn(s, &channel.Run{ID: "fb_stop"})
			sess := proto.Session{MachineID: "server", SessionID: "conv0001", Assistant: true, State: proto.StateWorking, Status: proto.StatusWorking}
			switch name {
			case "missing message":
				a.Context.MessageID = ""
			case "unknown message":
				a.Context.MessageID = "om_unknown"
			case "missing target":
				a.Action.Value["s"] = ""
			case "wrong machine":
				a.Action.Value["m"] = "elsewhere"
			case "wrong session":
				a.Action.Value["s"] = "another"
			case "wrong kind":
				a.Action.Value["k"] = targetAgent
			case "unknown kind":
				a.Action.Value["k"] = "unknown"
			case "unwatched":
				driveChannels(s, time.Now).Runs("") // taken over from the store, and not followed yet
			case "removed":
				if err := s.channels().StopRuns(channelpace.NewBinding(channel.Feishu, "", 0, 0, 0), target.SessionID); err != nil {
					t.Fatal(err)
				}
			case "finished":
				turn.Answered(&channel.Result{}, time.Now())
			case "answering":
				turn.BeginAnswer()
			case "answer retry":
				turn.TryAgain(time.Now(), time.Hour)
			case "held waiting", "finished turn":
				sess.State = proto.StateIdle
				sess.Status = proto.StatusIdle
			}
			f.setSessions("server", sess)
			out := s.larkModule().Action(context.Background(), a, "")
			want := 0
			if name == "current" || name == "held continuation" {
				want = 1
			}
			if got := len(f.interrupted()); got != want {
				t.Fatalf("interrupts=%d want %d; toast=%+v", got, want, out.Toast)
			}
			if out.Toast == nil || (out.Toast.Type == "success") != (want == 1) {
				t.Fatalf("toast=%+v", out.Toast)
			}
		})
	}
}

// A lookup can yield while lifecycle state changes. Even an identical run ID and
// card string on a replacement object must not authorize the original callback.
func TestFeishuStaleStopRechecksAfterResolution(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, name := range []string{"remove", "replace card", "answer starts", "recall", "finish"} {
		t.Run(name, func(t *testing.T) {
			s, f := stopCardHub(t, FeishuFeatures{Main: true})
			a := currentStopCard(s, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"}, func(r *channel.Run) { r.ReplyTo = "om_asked" })
			turn := liveTurn(s, &channel.Run{ID: "fb_stop"})
			f.beforeSessionGet = func() {
				release, _ := turn.HoldProgress()
				defer release()
				switch name {
				case "remove":
					_ = s.channels().StopRuns(channelpace.NewBinding(channel.Feishu, "", 0, 0, 0), "conv0001")
				case "replace card":
					r := turn.Run()
					s.channels().SetExt(&r, "card", "om_replacement")
				case "answer starts":
					turn.BeginAnswer()
				case "recall":
					s.channels().Recall(channel.Feishu, "om_asked", "")
				case "finish":
					turn.Answered(&channel.Result{}, time.Now())
				}
			}
			out := s.larkModule().Action(context.Background(), a, "")
			if got := f.interrupted(); len(got) != 0 {
				t.Fatalf("changed owner interrupted %v; toast=%+v", got, out.Toast)
			}
		})
	}
}

func TestFeishuStaleStopConcurrentCurrentPresses(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	s, f := stopCardHub(t, FeishuFeatures{Main: true})
	a := currentStopCard(s, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"})
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; s.larkModule().Action(context.Background(), a, "") }()
	}
	close(start)
	wg.Wait()
	if got := f.interrupted(); len(got) != 1 {
		t.Fatalf("concurrent presses interrupted %v", got)
	}
}

func TestFeishuStopHoldsProgressLockDuringInterrupt(t *testing.T) {
	needsLarkLayer(t)
	s, f := stopCardHub(t, FeishuFeatures{Main: true})
	a := currentStopCard(s, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"})
	turn := liveTurn(s, &channel.Run{ID: "fb_stop"})
	f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) {
		if release, ok := turn.TryProgress(); ok {
			release()
			t.Error("progress lock was released before interrupt delivery")
		}
		read := make(chan struct{})
		go func() { defer close(read); turn.Run() }()
		select {
		case <-read:
		case <-time.After(5 * time.Second):
			t.Error("channel state lock was held during interrupt delivery")
		}
		return nil, nil
	})
	out := s.larkModule().Action(t.Context(), a, "")
	if out.Toast == nil || out.Toast.Type != "success" || len(f.interrupted()) != 1 {
		t.Fatalf("current card did not interrupt once: %+v / %v", out.Toast, f.interrupted())
	}
}

// stopWatcherHub gates only the first device list after this test's message send returned. Other device lists before
// that send belong to routing, not the run watcher.
type stopWatcherHub struct {
	Hub      Hub
	sent     atomic.Bool
	watching chan struct{}
	release  chan struct{}
	once     sync.Once
	hold     bool
}

func (h *stopWatcherHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Device == DeviceAll && p.Method == DeviceDevicesList && h.sent.Load() {
		h.once.Do(func() { close(h.watching) })
		if h.hold {
			<-h.release
		}
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	raw, err := h.Hub.DeviceCall(ctx, p)
	if p.Method == DeviceSessionSendOnce && err == nil {
		h.sent.Store(true)
	}
	return raw, err
}

// A test that posts progress directly can beat the asynchronous watcher's initial devices.list. Exercise that exact
// ordering: the unregistered card cannot interrupt; after registration the same current card acts once. Production's
// progress tick already requires the watcher, so this preserves its ownership guard rather than adding a bypass.
func TestFeishuStopBeforeTheRunWatcher(t *testing.T) {
	needsLarkLayer(t)
	delivered := make(chan struct{})
	testFeishuStopBeforeTheRunWatcher(t, delivered, nil)
	<-delivered
}

// holdDelivery is non-nil only for the early-failure regression: delivery waits
// before calling the real e.deliver, so only cleanup can release it.
func testFeishuStopBeforeTheRunWatcher(t *testing.T, delivered chan struct{}, holdDelivery chan struct{}) {
	f := newFakeHub().withMachine()
	h := &stopWatcherHub{Hub: f, watching: make(chan struct{}), release: make(chan struct{}), hold: holdDelivery != nil}
	s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: h.deviceCall}, Logf: testLogf(t)}))
	e := withFeishuThread(&todoEnv{t: t, s: s, f: f})
	e.topicTodo("发版")
	go func() {
		defer close(delivered)
		if holdDelivery != nil {
			<-holdDelivery
		}
		e.deliver(topicEvent("om_watched", "开始"))
	}()
	defer func() {
		select {
		case <-h.release:
		default:
			close(h.release)
		}
		if holdDelivery != nil {
			close(holdDelivery)
		}
		select {
		case <-delivered:
			if holdDelivery != nil {
				fmt.Fprintln(os.Stderr, "STOP_WATCHER_DELIVERY_RELEASED")
			}
		case <-time.After(5 * time.Second):
			t.Error("topic delivery did not finish after the watcher was released")
		}
	}()
	select {
	case <-h.watching:
	case <-time.After(5 * time.Second):
		t.Fatal("run watcher did not start its initial devices.list")
	}
	ctx := context.Background()
	runs := e.s.channels().Runs(channel.Feishu)
	if len(runs) != 1 {
		t.Fatalf("topic runs = %d, want 1", len(runs))
	}
	r := &runs[0]
	if _, watched := e.s.channels().Turn(r.ID); watched {
		t.Fatal("the run is watched before its initial devices.list returned")
	}
	feishuSink{e.s}.progress(ctx, r, time.Second, nil, "")
	if r.Ext["card"] == "" {
		t.Fatal("progress was not posted")
	}
	a := staleStopAction(channelpace.BotTargetOf(r), r.Ext["card"])
	out := e.s.larkModule().Action(ctx, a, "")
	wantExpired := i18n.T(e.s.botLang(ctx), "assistant-feishu_cards.card_expired")
	if out.Toast == nil || out.Toast.Content != wantExpired || len(e.f.interrupted()) != 0 {
		t.Fatalf("unwatched current card acted: %+v / %v", out.Toast, e.f.interrupted())
	}
	close(h.release)
	select {
	case <-delivered:
	case <-time.After(5 * time.Second):
		t.Fatal("topic delivery did not finish after the watcher was released")
	}
	waitFor(t, "registered topic run watcher", func() bool { _, ok := e.s.channels().Turn(r.ID); return ok })
	out = e.s.larkModule().Action(ctx, a, "")
	if out.Toast == nil || out.Toast.Type != "success" || len(e.f.interrupted()) != 1 {
		t.Fatalf("watched current card did not interrupt once: %+v / %v", out.Toast, e.f.interrupted())
	}
}

// The failing subtest has its own process. Cleanup writes a completion marker
// only after releasing and joining the real delivery; the old cleanup order never
// runs, so a matching timeout without that marker fails this regression.
func TestFeishuStopWatcherTimeoutReleasesDelivery(t *testing.T) {
	testkit.Slow(t, "re-runs the test binary, whose child waits out a 5 s watcher timeout")
	needsLarkLayer(t) // the chat is the lark module's
	const childEnv = "PERSONA_TEST_STOP_WATCHER_TIMEOUT"
	if os.Getenv(childEnv) == "1" {
		testFeishuStopBeforeTheRunWatcher(t, make(chan struct{}), make(chan struct{}))
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestFeishuStopWatcherTimeoutReleasesDelivery$", "-test.count=1", "-test.timeout=30s")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("watcher-start timeout did not fail: %s", output)
	}
	for _, want := range []string{"run watcher did not start its initial devices.list", "--- FAIL: TestFeishuStopWatcherTimeoutReleasesDelivery", "STOP_WATCHER_DELIVERY_RELEASED"} {
		if !strings.Contains(string(output), want) {
			t.Fatalf("child output missing %q: %s", want, output)
		}
	}
	for _, unwanted := range []string{"topic delivery did not finish", "goroutine after test has completed", "test timed out"} {
		if strings.Contains(string(output), unwanted) {
			t.Fatalf("delivery was not released by the early-timeout cleanup: %s", output)
		}
	}
}

func TestFeishuStaleStopFailedInterruptCanRetry(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	s, f := stopCardHub(t, FeishuFeatures{Main: true})
	a := currentStopCard(s, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"})
	f.failInterrupt = errors.New("synthetic node refusal")
	if out := s.larkModule().Action(context.Background(), a, ""); out.Toast == nil || out.Toast.Type != "error" {
		t.Fatalf("failure=%+v", out.Toast)
	}
	f.mu.Lock()
	f.failInterrupt = nil
	f.mu.Unlock()
	if out := s.larkModule().Action(context.Background(), a, ""); out.Toast == nil || out.Toast.Type != "success" {
		t.Fatalf("retry=%+v", out.Toast)
	}
	s.larkModule().Action(context.Background(), a, "")
	if got := f.interrupted(); len(got) != 2 {
		t.Fatalf("want one failed attempt and one successful attempt, got %v", got)
	}
}

// Stored historical routing is not restored by pressing a card. Only after the
// ordinary channel-state load and watcher restore can its current message act.
func TestFeishuStaleStopRestoredOwnership(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	s, f := stopCardHub(t, FeishuFeatures{Main: true})
	target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"}
	r := &channel.Run{ID: "fb_restored", Channel: channel.Feishu, MachineID: target.MachineID, SessionID: target.SessionID, Ext: map[string]string{"card": "om_restored"}, Started: time.Now()}
	if err := s.store().PutSetting(context.Background(), channelbook.StateKey, map[string]any{"runs": []*channel.Run{r}}); err != nil {
		t.Fatal(err)
	}
	s.channelBook.Store(nil)
	a := staleStopAction(target, "om_restored")
	s.larkModule().Action(context.Background(), a, "")
	if runWaits(s, r.ID) || len(f.interrupted()) != 0 {
		t.Fatal("callback restored historical state")
	}
	restored := s.channels().Lost()[0]
	s.larkModule().Action(context.Background(), a, "")
	if len(f.interrupted()) != 0 {
		t.Fatal("unwatched stored run acted")
	}
	done := make(chan struct{})
	go func() { defer close(done); s.watchChannelRun(restored) }()
	waitFor(t, "restored watcher", func() bool { _, ok := s.channels().Turn(r.ID); return ok })
	defer func() {
		_ = s.channels().StopRuns(channelpace.NewBinding(channel.Feishu, "", 0, 0, 0), target.SessionID)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("restored watcher did not exit")
		}
	}()
	out := s.larkModule().Action(context.Background(), a, "")
	if out.Toast == nil || out.Toast.Type != "success" || len(f.interrupted()) != 1 {
		t.Fatalf("restored current owner: %+v / %v", out.Toast, f.interrupted())
	}
}

// Hold keeps the same run object but gives its answered card back. A later
// continuation gets a new message and its own one-use Stop control.
func TestFeishuStaleStopAcrossHeldContinuation(t *testing.T) {
	needsLarkLayer(t)
	s, f, r, _ := endHub(t)
	ctx := context.Background()
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: r.SessionID, Assistant: true, State: proto.StateWorking, Status: proto.StatusWorking})
	old := r.Ext["card"]
	finishRun(s, r, &channel.Result{Answer: "Synthetic initial answer", Held: true})
	if !r.Held || r.Ext["card"] != "" {
		t.Fatal("hold did not retire the answered card")
	}
	s.larkModule().Action(ctx, staleStopAction(channelpace.BotTargetOf(r), old), "")
	if len(f.interrupted()) != 0 {
		t.Fatal("answered held card interrupted work")
	}
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return map[string]any{"message_id": "om_continuation"}, nil })
	feishuSink{s}.progress(ctx, r, time.Second, nil, "")
	a := staleStopAction(channelpace.BotTargetOf(r), "om_continuation")
	if out := s.larkModule().Action(ctx, a, ""); out.Toast == nil || out.Toast.Type != "success" {
		t.Fatalf("continuation toast %+v", out.Toast)
	}
	s.larkModule().Action(ctx, staleStopAction(channelpace.BotTargetOf(r), old), "")
	s.larkModule().Action(ctx, a, "")
	if got := f.interrupted(); len(got) != 1 {
		t.Fatalf("held continuation interrupts %v", got)
	}
}

func TestFeishuStaleStopFeaturePolicy(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	for _, tc := range []struct {
		name     string
		features FeishuFeatures
		target   botTarget
		want     string
	}{
		{"assistant enabled", FeishuFeatures{Main: true}, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"}, "success"},
		{"assistant disabled", FeishuFeatures{Agents: true}, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "conv0001"}, "error"},
		{"agent enabled", FeishuFeatures{Agents: true}, botTarget{Kind: targetAgent, MachineID: "server", SessionID: "agent001"}, "success"},
		{"agent disabled", FeishuFeatures{Main: true}, botTarget{Kind: targetAgent, MachineID: "server", SessionID: "agent001"}, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := stopCardHub(t, tc.features)
			f.setSessions("server", proto.Session{MachineID: "server", SessionID: tc.target.SessionID, Assistant: tc.target.Kind == targetPersona, State: proto.StateWorking, Status: proto.StatusWorking})
			a := currentStopCard(s, tc.target)
			out := s.larkModule().Action(context.Background(), a, "")
			if out.Toast == nil || out.Toast.Type != tc.want {
				t.Fatalf("toast %+v want %s", out.Toast, tc.want)
			}
			if got := len(f.interrupted()); (got == 1) != (tc.want == "success") {
				t.Fatalf("interrupts=%d", got)
			}
		})
	}
}
