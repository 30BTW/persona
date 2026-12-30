package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// deliver asks for one sentence the way the plugin does, received now.
func deliver(t *testing.T, c *Component, id string) (ClaimedDelivery, error) {
	t.Helper()
	return c.DeliverClaimed(t.Context(), id, "text of "+id, "health-tell:"+id, time.Now())
}

// openTrainingChat points today at session and keeps it open.
func openTrainingChat(t *testing.T, c *Component, h *fakeHost, session string) {
	t.Helper()
	h.open["mac/"+session] = true
	day := time.Now().In(h.Location(t.Context())).Format("2006-01-02")
	c.KeepTrainingChat(t.Context(), day, assistantwire.SessionRef{MachineID: "mac", SessionID: session}, true)
}

func TestDeliverStartsOneChatAndLaterSentencesContinueIt(t *testing.T) {
	c, h, st := newFake(t)
	first, err := deliver(t, c, "tell-1")
	if err != nil || !first.accepted || first.deliveryID != "health-tell:tell-1" || first.machineID != "mac" {
		t.Fatalf("first = %+v err=%v", first, err)
	}
	if len(h.starts) != 1 || h.starts[0].Space != identity.SpaceHealth || h.starts[0].MachineID != "mac" ||
		h.starts[0].Text != "text of tell-1" {
		t.Fatalf("starts = %+v", h.starts)
	}
	if r, _ := st.receipt(t, "health-tell:tell-1"); r.State != db.SendStateDelivered || r.MachineID != "mac" || r.SessionID != "" {
		t.Fatalf("receipt = %+v", r)
	}
	h.open["mac/"+first.sessionID] = true
	second, err := deliver(t, c, "tell-2")
	if err != nil || !second.accepted || second.sessionID != first.sessionID || len(h.starts) != 1 {
		t.Fatalf("second = %+v err=%v starts=%d", second, err, len(h.starts))
	}
	if len(h.sent) != 1 || h.sent[0] != "mac/"+first.sessionID+" text of tell-2 health-tell:tell-2" {
		t.Fatalf("sent = %v", h.sent)
	}
	if len(h.spoke) != 1 || len(h.reported) != 2 || h.reported[1] != first.sessionID {
		t.Fatalf("spoke %v, reported %v", h.spoke, h.reported)
	}
	// The plugin lost both answers: the receipts answer, whatever the pointer names now. A start's names no conversation.
	openTrainingChat(t, c, h, "another-chat")
	for id, session := range map[string]string{"tell-1": "", "tell-2": first.sessionID} {
		if again, err := deliver(t, c, id); err != nil || !again.accepted || again.sessionID != session {
			t.Fatalf("replay of %s = %+v err=%v", id, again, err)
		}
	}
	if len(h.starts) != 1 || len(h.sent) != 1 {
		t.Fatalf("a replay sent again: starts=%d sent=%v", len(h.starts), h.sent)
	}
}

// The receipt time, not the delivery time, picks the training day.
func TestDeliverUsesTheReceiptDay(t *testing.T) {
	c, h, _ := newFake(t)
	openTrainingChat(t, c, h, "today")
	yesterday := time.Now().Add(-24 * time.Hour)
	out, err := c.DeliverClaimed(t.Context(), "tell-late", "late", "health-tell:late", yesterday)
	if err != nil || !out.accepted || out.sessionID == "today" || len(h.starts) != 1 {
		t.Fatalf("yesterday's sentence = %+v err=%v starts=%d", out, err, len(h.starts))
	}
	if ref, ok := c.TrainingChat(t.Context(), time.Now().In(h.Location(t.Context())).Format("2006-01-02")); !ok || ref.SessionID != "today" {
		t.Fatalf("a late sentence took over today's chat: %+v %v", ref, ok)
	}
}

func TestDeliverWaitsWithoutSending(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*fakeHost)
		at   time.Time
		want error
	}{
		"no receipt time":                {func(*fakeHost) {}, time.Time{}, ErrDeliveryWaits},
		"computer offline":               {func(h *fakeHost) { h.SetDevices(assistantwire.Device{ID: "mac"}) }, time.Now(), ErrDeliveryWaits},
		"computer offline at the start":  {func(h *fakeHost) { h.startErr = apierr.ErrOffline }, time.Now(), ErrDeliveryWaits},
		"no computer":                    {func(h *fakeHost) { h.machine = "" }, time.Now(), ErrDeliveryWaits},
		"disabled wins over all of them": {func(h *fakeHost) { h.machine = "" }, time.Now(), ErrHealthDisabled},
	} {
		t.Run(name, func(t *testing.T) {
			_, h, st := newFake(t)
			c := New(h, WithHealthDisabled(func() bool { return tc.want == ErrHealthDisabled }))
			tc.set(h)
			if _, err := c.DeliverClaimed(t.Context(), "tell-w", "words", "health-tell:w", tc.at); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if r, found := st.receipt(t, "health-tell:w"); found {
				t.Fatalf("a sentence that waits kept a receipt: %+v", r)
			}
			// The plugin is told to keep the row and use no attempt.
			params, _ := json.Marshal(assistantwire.HealthTellDeliverParams{TellID: "w", Text: "words", IdempotencyKey: "health-tell:w", ReceivedAt: tc.at})
			out, handled, err := NewBridge(c, nil, nil).Request(assistantwire.WithExtensionCaller(t.Context(), healthhost.ProviderID),
				assistantwire.HealthTellDeliverMethod, params)
			if res, ok := out.(assistantwire.HealthTellDeliverResult); err != nil || !handled || !ok || !res.Disabled || res.Accepted || res.Unknown {
				t.Fatalf("bridge answer = %+v err=%v", out, err)
			}
		})
	}
}

func TestDeliverAnswersAContinuationByItsProof(t *testing.T) {
	coded := func(code, data string) error {
		return &rpc.Error{Code: code, Message: code, Data: json.RawMessage(data)}
	}
	for name, tc := range map[string]struct {
		err                error
		started, uncertain bool
		waits              bool
	}{
		"deleted chat":             {err: coded("conversation_deleted", ""), started: true},
		"chat is gone":             {err: errors.New("conversation pinned is gone"), started: true},
		"offline":                  {err: apierr.ErrOffline, waits: true},
		"not sent":                 {err: rpc.NotSent(errors.New("no route"))},
		"refused, nothing typed":   {err: coded("dialog_open", `{"delivered":"none"}`)},
		"timed out":                {err: context.DeadlineExceeded, uncertain: true},
		"unknown words":            {err: errors.New("node write uncertain"), uncertain: true},
		"typed, then failed":       {err: coded("internal", `{"delivered":"yes"}`), uncertain: true},
		"the hub is in doubt":      {err: coded("channel_send_in_doubt", `{"delivered":"unknown"}`), uncertain: true},
		"says none, but wrote":     {err: errors.Join(coded("internal", `{"delivered":"none"}`), rpc.ErrDropped), uncertain: true},
		"says none, but in doubt":  {err: coded("start_outcome_unknown", `{"delivered":"none"}`), uncertain: true},
		"launcher named first":     {err: closedAfterStart, uncertain: true},
		"deleted, but maybe typed": {err: coded("conversation_deleted", `{"delivered":"unknown"}`), uncertain: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, h, st := newFake(t)
			openTrainingChat(t, c, h, "pinned")
			h.sendErr = tc.err
			out, err := deliver(t, c, "tell-c")
			r, found := st.receipt(t, "health-tell:tell-c")
			switch {
			case tc.started:
				if err != nil || !out.accepted || len(h.starts) != 1 || out.sessionID == "pinned" || r.State != db.SendStateDelivered {
					t.Fatalf("replacement = %+v err=%v receipt=%+v", out, err, r)
				}
				return
			case tc.uncertain:
				if err != nil || out.accepted || !out.unknown || r.State != db.SendStateUnknown || r.SessionID != "pinned" {
					t.Fatalf("in doubt = %+v err=%v receipt=%+v", out, err, r)
				}
			case tc.waits:
				if !errors.Is(err, ErrDeliveryWaits) || found {
					t.Fatalf("offline = %+v err=%v receipt=%+v", out, err, r)
				}
			default:
				if err == nil || errors.Is(err, ErrDeliveryWaits) || found {
					t.Fatalf("refusal = %+v err=%v receipt=%+v", out, err, r)
				}
			}
			// The chat works again and the pointer moved: only a send proven not to have happened goes out now.
			h.sendErr = nil
			openTrainingChat(t, c, h, "moved-to")
			out, err = deliver(t, c, "tell-c")
			if tc.uncertain {
				if err != nil || !out.unknown || out.sessionID != "pinned" || len(h.sent) != 1 || len(h.starts) != 0 {
					t.Fatalf("a send in doubt went out again: %+v err=%v sent=%v", out, err, h.sent)
				}
				if found, _, accepted, _, err := c.ClaimedReceipt(t.Context(), "health-tell:tell-c"); err != nil || !found || accepted {
					t.Fatalf("receipt = found %v accepted %v err=%v", found, accepted, err)
				}
			} else if err != nil || !out.accepted || out.sessionID != "moved-to" || len(h.sent) != 2 {
				t.Fatalf("retry = %+v err=%v sent=%v", out, err, h.sent)
			}
		})
	}
}

// closedAfterStart is what a computer answers when its launcher took the first words and the link then broke: the
// launcher's name stands before the error, which no longer unwraps to it.
var closedAfterStart = errors.New("codex: " + rpc.ErrClosed.Error())

// Only proof that a start never began frees its key. The conversation it may have made proves nothing: Health lists it
// before its first words are typed.
func TestStartInDoubtIsNeverStartedAgain(t *testing.T) {
	key := "health-tell:tell-s"
	for name, err := range map[string]error{
		"launcher named before the error": closedAfterStart, "timed out": context.DeadlineExceeded, "closed": rpc.ErrClosed,
		"dropped": rpc.ErrDropped, "unexplained": errors.New("start failed"),
		"in doubt though it says none": rpc.NotSent(&rpc.Error{Code: "start_outcome_unknown", Data: json.RawMessage(`{"delivered":"none"}`)}),
	} {
		t.Run(name, func(t *testing.T) {
			c, h, st := newFake(t)
			h.startErr, h.listed = err, true
			for range 3 {
				if out, err := deliver(t, c, "tell-s"); err != nil || !out.unknown || out.accepted {
					t.Fatalf("start in doubt = %+v err=%v", out, err)
				}
				if found, _, accepted, _, err := c.ClaimedReceipt(t.Context(), key); err != nil || !found || accepted {
					t.Fatalf("receipt: found %v accepted %v err=%v", found, accepted, err)
				}
				h.startErr = nil
			}
			if r, _ := st.receipt(t, key); r.State != db.SendStateUnknown || len(h.starts) != 1 {
				t.Fatalf("receipt = %+v starts=%d", r, len(h.starts))
			}
		})
	}
	for name, err := range map[string]error{
		"refused before the start": rpc.NotSent(errors.New("no such launcher")), "offline": apierr.ErrOffline,
		"says none": &rpc.Error{Code: "launcher_missing", Data: json.RawMessage(`{"delivered":"none"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			c, h, st := newFake(t)
			h.startErr = err
			if out, err := deliver(t, c, "tell-s"); err == nil || out.unknown {
				t.Fatalf("a start that never began = %+v err=%v", out, err)
			}
			if r, found := st.receipt(t, key); found {
				t.Fatalf("its receipt stayed: %+v", r)
			}
			h.startErr = nil
			if out, err := deliver(t, c, "tell-s"); err != nil || !out.accepted || len(h.starts) != 2 {
				t.Fatalf("again = %+v err=%v starts=%d", out, err, len(h.starts))
			}
		})
	}
	c, _, _ := newFake(t)
	if found, _, accepted, _, err := c.ClaimedReceipt(t.Context(), "health-tell:never"); err != nil || found || accepted {
		t.Fatalf("a key never sent: found %v accepted %v err=%v", found, accepted, err)
	}
}

// The extension restarts while a new chat starts: the request is cancelled, and the next words still go to that chat.
func TestCancelledRequestStillKeepsTheChatItStarted(t *testing.T) {
	for _, ongoing := range []bool{false, true} {
		t.Run(fmt.Sprintf("ongoing=%v", ongoing), func(t *testing.T) {
			c, h, st := newFake(t)
			h.SetStore(&cancelledStore{st})
			if ongoing {
				enableMainChat(t, c, st)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h.started = cancel
			first, err := c.DeliverClaimed(ctx, "tell-a", "a", "health-tell:tell-a", time.Now())
			if err != nil || !first.accepted {
				t.Fatalf("first = %+v err=%v", first, err)
			}
			h.open["mac/"+first.sessionID] = true
			if next, err := deliver(t, c, "tell-b"); err != nil || next.sessionID != first.sessionID || len(h.starts) != 1 {
				t.Fatalf("next = %+v err=%v starts=%d", next, err, len(h.starts))
			}
		})
	}
}

// A new chat is kept before its send is told as delivered. The extension may restart while that write is stuck, look the
// receipt up and send the next words at once: a success told too early would let them open a second chat.
func TestDeliveredIsToldOnlyOnceTheChatIsKept(t *testing.T) {
	for key, ongoing := range map[string]bool{trainingChatKey: false, mainChatKey: true} {
		t.Run(key, func(t *testing.T) {
			c, h, st := newFake(t)
			if ongoing {
				enableMainChat(t, c, st)
			}
			stuck := &stuckStore{tellStore: st, key: key, entered: make(chan struct{}), free: make(chan struct{})}
			h.SetStore(stuck)
			h.started = func() { h.open["mac/started-1"] = true }
			done := make(chan ClaimedDelivery, 1)
			go func() {
				out, _ := deliver(t, c, "tell-a")
				done <- out
			}()
			<-stuck.entered
			found, _, accepted, _, err := c.ClaimedReceipt(t.Context(), "health-tell:tell-a")
			close(stuck.free)
			if err != nil || !found || accepted {
				t.Errorf("while the chat is being kept: found %v accepted %v err=%v, want a send in doubt", found, accepted, err)
			}
			if first := <-done; !first.accepted || first.sessionID != "started-1" {
				t.Fatalf("first = %+v", first)
			}
			if _, _, accepted, _, err := c.ClaimedReceipt(t.Context(), "health-tell:tell-a"); err != nil || !accepted {
				t.Fatalf("in the end: accepted %v err=%v", accepted, err)
			}
			if next, err := deliver(t, c, "tell-b"); err != nil || next.sessionID != "started-1" || len(h.starts) != 1 {
				t.Fatalf("next = %+v err=%v starts=%d", next, err, len(h.starts))
			}
		})
	}
}

// stuckStore holds the first write of key until it is freed.
type stuckStore struct {
	*tellStore
	key           string
	once          sync.Once
	entered, free chan struct{}
}

func (s *stuckStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == s.key {
		s.once.Do(func() { close(s.entered); <-s.free })
	}
	return s.tellStore.PutSetting(ctx, key, v)
}

// cancelledStore answers a cancelled request as the database does.
type cancelledStore struct{ *tellStore }

func (s *cancelledStore) Setting(ctx context.Context, key string, v any) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return s.tellStore.Setting(ctx, key, v)
}

func (s *cancelledStore) PutSetting(ctx context.Context, key string, v any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.tellStore.PutSetting(ctx, key, v)
}

// An open conversation proves no send: a continuation in doubt stays in doubt.
func TestOpenChatDoesNotProveAContinuation(t *testing.T) {
	c, h, _ := newFake(t)
	openTrainingChat(t, c, h, "pinned")
	h.sendErr = context.DeadlineExceeded
	if _, err := deliver(t, c, "tell-o"); err != nil {
		t.Fatal(err)
	}
	if found, _, accepted, _, err := c.ClaimedReceipt(t.Context(), "health-tell:tell-o"); err != nil || !found || accepted {
		t.Fatalf("receipt = found %v accepted %v err=%v", found, accepted, err)
	}
}

func TestDeliverWithoutReceiptsSendsNothing(t *testing.T) {
	c, h, st := newFake(t)
	h.SetStore(st.MemStore)
	if _, err := deliver(t, c, "tell-n"); !errors.Is(err, errStoreUnavailable) || len(h.starts)+len(h.sent) != 0 {
		t.Fatalf("err = %v starts=%v sent=%v", err, h.starts, h.sent)
	}
}

// Whatever goes wrong, in any order: a sentence reaches a chat at most once, a chat gets only what was sent to it, and
// nothing goes out again once a send may have happened.
func TestDeliverAtMostOnceRapid(t *testing.T) {
	outcomes := map[string]error{
		"ok": nil, "typed, answer lost": context.DeadlineExceeded, "not typed, answer lost": errors.New("link dropped"),
		"offline": apierr.ErrOffline, "refused": rpc.NotSent(errors.New("refused")),
		"deleted":               &rpc.Error{Code: "conversation_deleted", Message: "deleted"},
		"typed, launcher named": closedAfterStart, "listed, not typed": context.DeadlineExceeded,
	}
	names := []string{"ok", "typed, answer lost", "not typed, answer lost", "offline", "refused", "deleted", "typed, launcher named", "listed, not typed"}
	rapid.Check(t, func(r *rapid.T) {
		c, h, st := newFake(t)
		typed, doubt := map[string]int{}, map[string]bool{}
		for step := range rapid.IntRange(1, 30).Draw(r, "steps") {
			id := fmt.Sprintf("tell-%d", rapid.IntRange(0, 3).Draw(r, "tell"))
			switch rapid.SampledFrom([]string{"deliver", "deliver", "deliver", "restart", "switch chat", "look up"}).Draw(r, "op") {
			case "restart":
				c = New(h)
			case "switch chat":
				openTrainingChat(t, c, h, fmt.Sprintf("chat-%d", step))
			case "look up":
				if _, _, accepted, _, err := c.ClaimedReceipt(t.Context(), "health-tell:"+id); err != nil || accepted && typed[id] == 0 {
					r.Fatalf("receipt of %s: accepted %v, typed %d, err %v", id, accepted, typed[id], err)
				}
			case "deliver":
				outcome := rapid.SampledFrom(names).Draw(r, "outcome")
				h.sendErr, h.startErr = outcomes[outcome], outcomes[outcome]
				if outcome == "deleted" {
					h.startErr = nil // a start has no chat to be deleted: it takes over from the deleted one
				}
				h.listed = outcome == "listed, not typed" || outcome == "typed, launcher named"
				st.LoseSettles = rapid.IntRange(0, 1).Draw(r, "lost settle")
				before, starts := len(h.sent)+len(h.starts), len(h.starts)
				out, err := c.DeliverClaimed(t.Context(), id, "text of "+id, "health-tell:"+id, time.Now())
				st.LoseSettles = 0
				went := len(h.sent) + len(h.starts) - before
				if doubt[id] && went > 0 {
					r.Fatalf("%s went out again after a send that may have happened", id)
				}
				switch {
				case went == 0:
				case outcome == "ok" || outcome == "typed, answer lost" || outcome == "typed, launcher named" || outcome == "deleted" && len(h.starts) > starts:
					typed[id]++
					doubt[id] = true
				case outcome == "not typed, answer lost" || outcome == "listed, not typed":
					doubt[id] = true
				}
				if out.accepted && (err != nil || typed[id] != 1) {
					r.Fatalf("%s accepted: typed %d err %v", id, typed[id], err)
				}
			}
			for id, n := range typed {
				if n > 1 {
					r.Fatalf("%s was typed %d times", id, n)
				}
			}
		}
		for _, line := range h.sent {
			parts := strings.SplitN(line, " text of ", 2)
			if fields := strings.Fields(parts[1]); len(fields) != 2 || fields[1] != "health-tell:"+fields[0] {
				r.Fatalf("a chat got another sentence's id: %q", line)
			}
		}
	})
}
