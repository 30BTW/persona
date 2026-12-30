package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (r *rig) pushed() (n int64) { r.node.set(func() { n = int64(len(r.node.pushes)) }); return n }

// refuses has the node turn every message to id away with code, and counts them in sends.
func (r *rig) refuses(id, code string, sends *atomic.Int64) {
	r.node.set(func() {
		r.node.refuse = func(to, _ string) error {
			if to != id {
				return nil
			}
			sends.Add(1)
			return &rpc.Error{Code: code, Message: code, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
		}
	})
}

// free has conversation id take messages, and tells the manager.
func (r *rig) free(id string) {
	r.node.status(id, "idle")
	r.p.svc.SessionsChanged(r.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.node.list()})
}

// queueWaits is a save of the queues that has a message for id.
func queueWaits(value any, id string) bool {
	raw, _ := json.Marshal(value)
	return waitsFor(raw, id)
}

// chatReplies queues what was written in the chats named texts for side. The first goes now, the others in an hour.
func (r *rig) chatReplies(texts ...string) {
	at := r.clock.Now().UTC().Add(-time.Minute)
	var queue []map[string]any
	for i, text := range texts {
		queue = append(queue, map[string]any{"due": at.Add(time.Duration(min(i, 1)) * time.Hour), "tool": "chat_reply", "from": text, "text": text, "at": at, "queued_at": at,
			"chat": map[string]any{"thread": "chat:" + text, "sent": at, "ids": []string{text}, "context": text}})
	}
	r.chatsMuted()
	if key := queueKey("side"); key != relayKey {
		r.seed(key, map[string]any{"queue": queue})
	} else {
		r.seed(key, map[string]any{"queue": map[string]any{"side": queue}})
	}
}

func (r *rig) chatsMuted(chats ...string) {
	muted := []map[string]any{}
	for _, chat := range chats {
		muted = append(muted, map[string]any{"chat": chat})
	}
	r.seed("assistant", map[string]any{"machine_id": "server", "main": "conv_main", "chat_reply_relay": true, "chat_reply_muted_chats": muted})
}

// unconfirmed is an approval result sent twice and found neither time: it is given up.
func unconfirmed(r *rig, sends *atomic.Int64) {
	r.node.onSend = func(string, string) bool { sends.Add(1); return false }
	r.approval(mark)
	r.start().run()
	for i := 0; r.failed.Load() == 0 && i < 1000; i++ {
		r.clock.Advance(20 * time.Second)
		r.p.svc.SessionsChanged(r.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: r.node.list()})
		time.Sleep(20 * time.Millisecond) // sleep-ok: the manager never rests while it tries again and again
	}
}

// A message that is to leave stays while its removal cannot be saved. Whoever is told what came of it is told at once, and
// once. The removal is tried again after a while.
func TestRemovalRefused(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name, to    string
		do          func(r *rig, sends *atomic.Int64)
		sends, told int64
		woken       string // the conversation that has the answer then
	}{
		{"a message is refused, its sender rests", "side", func(r *rig, sends *atomic.Int64) {
			r.start().run()
			r.node.status("side", "working")
			r.pass(0)
			r.refuses("side", "archived", sends)
			conversationMessage.send(r)
			r.waitFor("the message to be queued", func() bool { return len(r.queued("side")) == 1 })
			r.free("side")
		}, 2, 0, "conv_main"}, // the one after the first is only looked for, and sent again when no line of it shows
		{"an approval result is given up", "side", unconfirmed, 2, 1, ""},
		{"a chat reply is refused", "side", func(r *rig, sends *atomic.Int64) {
			r.chatReplies(mark)
			r.refuses("side", "archived", sends)
			r.start().run()
			r.free("side")
		}, 2, 1, ""},
		{"a task's result is refused", "conv_main", func(r *rig, sends *atomic.Int64) {
			r.refuses("conv_main", proto.CodeOrchestratorOverrideUnsupported, sends)
			r.waits(supervision)
			r.free("conv_main")
		}, 2, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				var sends atomic.Int64
				r.hook = r.failSave(kind{to: tc.to}, saveRefused, func(value any) bool { return sends.Load() > 0 && !queueWaits(value, tc.to) })
				tc.do(r, &sends)
				r.waitFor("the removal to be refused", func() bool { return r.failed.Load() > 0 })
				time.Sleep(3 * time.Second) // sleep-ok: how often it is tried in a time is what is measured
				saves, told, left := r.failed.Load(), r.pushed(), len(r.queued(tc.to))
				if saves > 5 || told != tc.told || left != 1 {
					t.Errorf("while it was refused the removal was tried %d times in three seconds, the owner told %d times and %d waited; want at most 5, %d and 1", saves, told, left, tc.told)
				}
				if tc.woken != "" && r.node.arrived(tc.woken, mark) != 1 {
					t.Errorf("%s was given the answer %d times while the removal was refused, want once", tc.woken, r.node.arrived(tc.woken, mark))
				}
				r.p.onSave(func(string, any) string { return "" })
				r.recover(tc.to, 10*time.Minute)
				t.Logf("UNLEFT while refused: %d saves, told %d; in all: %d sends, told %d", saves, told, sends.Load(), r.pushed())
				if left := len(r.queued(tc.to)); left != 0 || sends.Load() != tc.sends || r.pushed() != tc.told {
					t.Errorf("in the end %d wait, it was sent %d times and the owner told %d; want 0, %d and %d", left, sends.Load(), r.pushed(), tc.sends, tc.told)
				}
			})
		})
	}
}

// The result left the queue, and the manager did not hear that this was saved: the owner is told all the same, once.
func TestRemovalUnheard(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		var sends atomic.Int64
		r.hook = r.failSave(kind{to: "side"}, saveUnheard, r.failsOnce(func(value any) bool { return sends.Load() > 1 && !queueWaits(value, "side") }))
		unconfirmed(r, &sends)
		r.waitFor("the owner to be told", func() bool { return r.pushed() > 0 })
		r.minutes(10)
		if left, told := len(r.queued("side")), r.noticed("unconfirmed"); left != 0 || told != 1 || r.pushed() != 1 {
			t.Fatalf("%d wait and the owner was told %d times, %d pushes; want 0, 1 and 1", left, told, r.pushed())
		}
	})
}

// The model of the receiver is limited for an hour, which the send says before the node is asked. With rows of their own the
// lock is let go while that is saved, and the model is changed then: the message does not wait for the hour.
func TestModelChangedWhileTheWaitIsSaved(t *testing.T) {
	needsRunner(t)
	t.Setenv("PERSONA_RELAY_ROW_WRITES", "1")
	r := newRig(t)
	r.waits(supervision)
	limited := func(text string, reset *time.Time) {
		r.node.set(func() {
			for i := range r.node.sessions {
				if c := &r.node.sessions[i]; c.SessionID == "conv_main" {
					c.Launcher = "claude"
					c.TurnError, c.TurnErrorKind, c.TurnErrorResetsAt = text, map[bool]string{true: proto.TurnErrorTransient}[text != ""], reset
				}
			}
		})
	}
	reset := time.Now().Add(time.Hour)
	limited("API Error: 429 rate limit exceeded", &reset)
	r.p.onSave(func(key string, value any) string {
		var row struct {
			Queue []struct {
				LookAfter time.Time `json:"look_after"`
			}
		}
		raw, _ := json.Marshal(value)
		if key != queueKey("conv_main") || json.Unmarshal(raw, &row) != nil || len(row.Queue) != 1 || !row.Queue[0].LookAfter.After(time.Now()) || r.failed.Add(1) > 1 {
			return ""
		}
		go r.p.svc.ProfileChanged(context.Background())
		time.Sleep(500 * time.Millisecond) // sleep-ok: the change is made while this save is under way, and waits for its end
		return ""
	})
	r.free("conv_main")
	r.waitFor("the wait to be saved", func() bool { return r.failed.Load() > 0 })
	r.quiet()
	if n := r.node.arrived("conv_main", mark); n != 0 {
		t.Fatalf("it arrived %d times while the model was limited", n)
	}
	limited("", nil)
	took := r.recover("conv_main", 10*time.Minute)
	t.Logf("UNLEFT arrived %d times, %s after the change", r.node.arrived("conv_main", mark), took)
	if n := r.node.arrived("conv_main", mark); n != 1 {
		t.Fatalf("%s after the model was changed it arrived %d times, want once; queued: %v", took, n, r.queued("conv_main"))
	}
}

// A chat is muted, so its message is to leave without a word, and that is not saved. The owner lets the chat speak again: the
// message is sent then, and they are told that it was refused.
func TestSilentRemovalRefused(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		var sends atomic.Int64
		var spoken atomic.Bool
		r.chatReplies("oc_muted")
		r.chatsMuted("oc_muted")
		r.refuses("side", "archived", &sends)
		r.hook = r.failSave(kind{to: "side"}, saveRefused, func(value any) bool { return !spoken.Load() && !queueWaits(value, "side") })
		r.start().run()
		r.free("side")
		r.waitFor("the removal to be refused", func() bool { return r.failed.Load() > 0 })
		r.quiet()
		if sends.Load() != 0 || r.pushed() != 0 || len(r.queued("side")) != 1 {
			t.Fatalf("while the chat was muted: %d sends, %d pushes, %d queued; want 0, 0 and 1", sends.Load(), r.pushed(), len(r.queued("side")))
		}
		r.chatsMuted()
		r.p.svc.ProfileChanged(t.Context())
		spoken.Store(true)
		r.recover("side", 10*time.Minute)
		t.Logf("UNLEFT silent: %d sends, told %d", sends.Load(), r.pushed())
		if sends.Load() == 0 || r.pushed() != 1 || len(r.queued("side")) != 0 {
			t.Fatalf("afterwards: %d sends, %d pushes, %d queued; want some, 1 and 0", sends.Load(), r.pushed(), len(r.queued("side")))
		}
	})
}

// The first chat's message went in and only its removal was not saved. Its transcript does not show it, so it is sent again
// and refused, of which nobody is told. The second chat's is refused then: the owner is told. The third's is too: they know.
func TestRefusalNobodyHeard(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		r.chatReplies("oc_first", "oc_second", "oc_third")
		r.node.lag = 24 * time.Hour
		var first, others atomic.Int64
		r.node.refuse = func(to, text string) error {
			if to != "side" || strings.Contains(text, "oc_first") && first.Add(1) == 1 {
				return nil
			}
			if !strings.Contains(text, "oc_first") {
				others.Add(1)
			}
			return &rpc.Error{Code: "archived", Message: "archived", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
		}
		r.hook = r.failSave(kind{to: "side"}, saveRefused, func(value any) bool {
			raw, _ := json.Marshal(value)
			return first.Load() == 1 && !strings.Contains(string(raw), "oc_first")
		})
		r.start().run()
		r.free("side")
		r.waitFor("the removal to be refused", func() bool { return r.failed.Load() > 0 })
		for i := 0; i < 60 && len(r.queued("side")) > 2; i++ {
			r.pass(11 * time.Second)
		}
		if first.Load() != 2 || others.Load() != 0 || r.pushed() != 0 || len(r.queued("side")) != 2 {
			t.Fatalf("the first was sent %d times, the others %d, %d pushes, %d queued; want 2, 0, 0 and 2", first.Load(), others.Load(), r.pushed(), len(r.queued("side")))
		}
		r.clock.Advance(time.Hour)
		r.recover("side", 10*time.Minute)
		if others.Load() != 2 || r.pushed() != 1 || len(r.queued("side")) != 0 {
			t.Fatalf("the others were sent %d times, %d pushes, %d queued; want 2, 1 and 0", others.Load(), r.pushed(), len(r.queued("side")))
		}
	})
}

// A chat reply was delivered and only its removal was not saved. The owner turns chat replies off, which takes it out, and
// on again. The same message waits once more and is refused: the owner is told, as nobody heard of this one.
func TestSameMessageAgainIsNews(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		at := r.clock.Now().UTC().Add(-time.Minute)
		reply := map[string]any{"due": at, "tool": "chat_reply", "from": mark, "text": mark, "at": at, "queued_at": at}
		other := map[string]any{"due": at.Add(12 * time.Hour), "tool": "conversation_send", "from": "conv_main", "text": "later", "at": at, "queued_at": at}
		if key := queueKey("side"); key != relayKey {
			r.seed(key, map[string]any{"queue": []any{reply, other}})
		} else {
			r.seed(key, map[string]any{"queue": map[string]any{"side": []any{reply, other}}})
		}
		replies := func(on bool) {
			r.seed("assistant", map[string]any{"machine_id": "server", "main": "conv_main", "chat_reply_relay": on})
		}
		replies(true)
		waits := func(value any) bool { raw, _ := json.Marshal(value); return strings.Contains(string(raw), mark) }
		var off atomic.Bool
		r.hook = r.failSave(kind{to: "side"}, saveRefused, func(value any) bool { return !off.Load() && r.node.arrived("side", mark) > 0 && !waits(value) })
		r.start().run()
		r.free("side")
		r.waitFor("the removal to be refused", func() bool { return r.failed.Load() > 0 })
		done := make(chan struct{})
		go func() {
			defer close(done)
			res := r.p.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "side", Name: "persona_settings",
				Arguments: json.RawMessage(`{"action":"set","key":"assistant.chat_reply_relay","value":false}`)})
			t.Logf("UNLEFT off: %.200s", res.Content[0].Text)
		}()
		if _, err := r.p.svc.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: r.pending("persona_settings").ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
			t.Fatal(err)
		}
		<-done
		off.Store(true)
		r.waitFor("the chat reply to be taken out", func() bool { r.pass(3 * time.Second); return !waits(r.queued("side")) })
		if len(r.queued("side")) != 1 {
			t.Fatalf("%d wait, want the other one", len(r.queued("side")))
		}
		replies(true)
		r.p.svc.ProfileChanged(t.Context())
		var sends atomic.Int64
		r.refuses("side", "archived", &sends)
		r.quiet()
		before := r.pushed() // of the card for the setting
		if _, err := r.p.svc.QueueWake(t.Context(), "side", mark, "", "chat_reply", "", mark, at); err != nil {
			t.Fatal(err)
		}
		r.free("side")
		r.waitFor("the message to be refused and gone", func() bool { r.pass(3 * time.Second); return sends.Load() > 0 && !waits(r.queued("side")) })
		r.quiet()
		if told := r.pushed() - before; told != 1 {
			t.Fatalf("the owner was told %d times that it was refused, want once", told)
		}
	})
}
