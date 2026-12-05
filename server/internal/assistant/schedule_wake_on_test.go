//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// wakeChat is a chat as the extension manager reads it for the follow-ups waiting on it (inbox.thread_page).
type wakeChat struct {
	mu    sync.Mutex
	page  connector.ThreadPage
	err   error
	reads []assistantwire.InboxThreadPageParams
}

func (c *wakeChat) set(kind string, msgs ...connector.ThreadMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.page = connector.ThreadPage{Chat: connector.ThreadChat{ID: "c1", Name: "Release group", Kind: kind}, Messages: msgs}
}

func (c *wakeChat) add(msgs ...connector.ThreadMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.page.Messages = append(c.page.Messages, msgs...)
}

// answer makes f read the chat from c.
func (c *wakeChat) answer(f *fakeHub) {
	f.answerApp(AppInbox, assistantwire.InboxThreadPage, func(params json.RawMessage) (any, error) {
		var p assistantwire.InboxThreadPageParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.reads = append(c.reads, p)
		if c.err != nil {
			return nil, c.err
		}
		return c.page, nil
	})
}

func chatMsg(id, sender, name, text string, at time.Time) connector.ThreadMessage {
	return connector.ThreadMessage{ID: id, At: at, Sender: connector.ThreadPerson{ID: sender, Name: name}, Text: text}
}

func myMsg(id, text string, at time.Time) connector.ThreadMessage {
	m := chatMsg(id, "u-me", "Me", text, at)
	m.Mine = true
	return m
}

func followupArgs(t *testing.T, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// schedule_followup's wake_on is checked before anything is saved: a one-off only, a source it knows, a chat it can
// read now, and in a group the people whose reply it waits for.
func TestScheduleFollowupWakeOnIsChecked(t *testing.T) {
	f := newFakeHub()
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	h := newStorelessService(t, f)
	chat := &wakeChat{}
	chat.answer(f)
	chat.set("group", chatMsg("m0", "u-sam", "Sam", "earlier", time.Now().Add(-time.Hour)))
	wake := map[string]any{"source": "larkx", "chat": "c1", "from": []string{"u-sam"}}
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"every":          {map[string]any{"every": "30m", "prompt": "p", "wake_on": wake}, "one-off"},
		"cron":           {map[string]any{"cron": "0 9 * * *", "prompt": "p", "wake_on": wake}, "one-off"},
		"unknown source": {map[string]any{"at": "2h", "prompt": "p", "wake_on": map[string]any{"source": "mail", "chat": "c1"}}, "larkx or larkcli"},
		"no chat":        {map[string]any{"at": "2h", "prompt": "p", "wake_on": map[string]any{"source": "larkx"}}, "chat is required"},
		"larkx topic":    {map[string]any{"at": "2h", "prompt": "p", "wake_on": map[string]any{"source": "larkx", "chat": "c1", "thread": "t1"}}, "leave thread out"},
		"not an object":  {map[string]any{"at": "2h", "prompt": "p", "wake_on": "c1"}, "must be an object"},
		"group, no from": {map[string]any{"at": "2h", "prompt": "p", "wake_on": map[string]any{"source": "larkx", "chat": "c1"}}, "from is required"},
	} {
		if _, err := h.toolScheduleFollowup(t.Context(), "server", "src", followupArgs(t, tc.args)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error saying %q", name, err, tc.want)
		}
	}
	chat.mu.Lock()
	chat.err = errors.New("not signed in")
	chat.mu.Unlock()
	if _, err := h.toolScheduleFollowup(t.Context(), "server", "src", followupArgs(t, map[string]any{"at": "2h", "prompt": "p", "wake_on": wake})); err == nil ||
		!strings.Contains(err.Error(), "can't be read") {
		t.Errorf("a chat that can't be read now: %v", err)
	}
	chat.mu.Lock()
	chat.err = &rpc.Error{Code: "unknown_method", Message: "unknown method"}
	chat.mu.Unlock()
	if _, err := h.toolScheduleFollowup(t.Context(), "server", "src", followupArgs(t, map[string]any{"at": "2h", "prompt": "p", "wake_on": wake})); !errors.Is(err, errWakeOnUnsupported) {
		t.Errorf("an extension manager that can't read chats: %v", err)
	}
	if n := len(h.tasksView(t.Context(), nil)); n != 2 { // the default morning and evening routines
		t.Fatalf("nothing was scheduled: %d tasks", n)
	}

	chat.mu.Lock()
	chat.err = nil
	chat.mu.Unlock()
	chat.set("dm")
	out, err := h.toolScheduleFollowup(t.Context(), "server", "src", followupArgs(t, map[string]any{"at": "2h", "prompt": "see what Sam said",
		"wake_on": map[string]any{"source": "larkx", "chat": " c1 "}}))
	if err != nil || !strings.Contains(out, "runs earlier as soon as anyone but the user writes in Release group") {
		t.Fatalf("a direct chat needs no from: %q, %v", out, err)
	}
	var task Task
	for _, v := range h.tasksView(t.Context(), nil) {
		if v.WakeOn != nil {
			task = v
		}
	}
	if w := task.WakeOn; task.Repeat != repeatOnce || w.Source != "larkx" || w.Chat != "c1" || !w.Direct || w.Name != "Release group" ||
		w.Since.IsZero() || time.Since(w.Since) > time.Minute {
		t.Fatalf("a one-off waiting on the direct chat since now: %+v %+v", task, w)
	}
}

// What counts as a reply: someone else's message (one of from, by id or name), after the user's own message just
// before the wait was set, else after it was set; never one that woke an earlier wait, an event, or the user's own.
func TestWakeOnReplies(t *testing.T) {
	since := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	w := &taskWakeOn{Source: "larkx", Chat: "c1", From: []string{"u-sam", "alex kim"}, Since: since, Seen: []string{"seen"}}
	ids := func(ms []connector.ThreadMessage) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.ID)
		}
		return out
	}
	event := chatMsg("ev", "u-sam", "Sam", "", since.Add(time.Second))
	event.Event = true
	page := connector.ThreadPage{Messages: []connector.ThreadMessage{
		chatMsg("asked", "u-sam", "Sam", "can you check?", since.Add(-5*time.Minute)), // before the user's send
		myMsg("sent", "checking", since.Add(-30*time.Second)),                         // the send the wait is about
		chatMsg("quick", "u-sam", "Sam", "thanks!", since.Add(-10*time.Second)),       // answered before the wait was set
		chatMsg("other", "u-lee", "Lee", "me too", since.Add(5*time.Second)),          // not one of from
		event,
		chatMsg("seen", "u-sam", "Sam", "woke an earlier wait", since.Add(6*time.Second)),
		chatMsg("alex", "u-alex", "Alex Kim", "on it", since.Add(7*time.Second)), // by name, any case
		myMsg("again", "ok", since.Add(8*time.Second)),
		chatMsg("later", "u-sam", "Sam", "done", since.Add(9*time.Second)),
	}}
	if got := ids(w.replies(page)); !slices.Equal(got, []string{"quick", "alex", "later"}) {
		t.Fatalf("replies = %v", got)
	}
	// The user's own message long before the wait is not the send it waits on: only what came after it was set.
	page.Messages[1].At = since.Add(-time.Hour)
	if got := ids(w.replies(page)); !slices.Equal(got, []string{"alex", "later"}) {
		t.Fatalf("without the send just before it, replies = %v", got)
	}
	// A direct chat with no from counts anyone but the user; a group with none counts nobody.
	dm := &taskWakeOn{Source: "larkx", Chat: "c1", Direct: true, Since: since}
	if got := ids(dm.replies(page)); !slices.Equal(got, []string{"other", "seen", "alex", "later"}) {
		t.Fatalf("a direct chat's replies = %v", got)
	}
	if got := (&taskWakeOn{Source: "larkx", Chat: "c1", Since: since}).replies(page); len(got) != 0 {
		t.Fatalf("a group without from: %v", ids(got))
	}
}

// The ask (2026-12-02): after writing to someone, the conversation waits for their reply rather than only looking
// again at a set time. A reply in the chat runs the follow-up at once, told who wrote what; the same reply does not
// run it again, after a restart either; the run happens once and the follow-up is then done.
func TestAFollowupWaitingForAReplyRunsWhenItComes(t *testing.T) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	st := &memStore{}
	h := newServiceOn(t, f, st)
	chat := &wakeChat{}
	chat.answer(f)
	start := time.Now()
	chat.set("group", chatMsg("m0", "u-sam", "Sam", "can you check the build?", start.Add(-time.Hour)))
	out, err := h.toolScheduleFollowup(t.Context(), "server", "src", followupArgs(t, map[string]any{"at": "3h", "title": "Sam's answer",
		"prompt": "If Sam confirmed, ship it; else ask again.", "new_conversation": true,
		"wake_on": map[string]any{"source": "larkx", "chat": "c1", "from": []string{"Sam"}}}))
	if err != nil || !strings.Contains(out, "runs earlier as soon as Sam writes in Release group") {
		t.Fatalf("schedule: %q, %v", out, err)
	}
	id := h.tasksView(t.Context(), func(t Task) bool { return t.WakeOn != nil })[0].ID
	at := func() Task { task, _ := taskByID(h, id); return task }().At

	// Nothing new: it keeps waiting.
	h.checkWakeOns(t.Context(), time.Now())
	if task, _ := taskByID(h, id); !task.At.Equal(at) || task.WakeOn.Woke != nil {
		t.Fatalf("no reply, no change: %+v", task)
	}
	// Sam replies and someone talks over it seconds later: the chat is read whole, so Sam's reply is not lost.
	replied := time.Now().Add(time.Second)
	chat.add(chatMsg("m1", "u-sam", "Sam", "build is green", replied), chatMsg("m2", "u-lee", "Lee", "lunch?", replied.Add(2*time.Second)))
	woke := time.Now()
	h.checkWakeOns(t.Context(), woke)
	task, _ := taskByID(h, id)
	if w := task.WakeOn.Woke; !task.At.Equal(woke.UTC()) || !task.Enabled || w == nil || !slices.Equal(w.IDs, []string{"m1"}) ||
		!strings.Contains(w.Text, "Sam: build is green") || strings.Contains(w.Text, "lunch") {
		t.Fatalf("woken now by Sam's reply alone: %+v %+v", task, task.WakeOn)
	}
	h.checkWakeOns(t.Context(), woke.Add(time.Second))
	if again, _ := taskByID(h, id); !again.At.Equal(task.At) {
		t.Fatalf("the same reply does not wake it twice: %+v", again)
	}

	// A restart before the scheduler got to it: the wake is in the database, and is neither lost nor repeated.
	h = newServiceOn(t, f, st)
	h.checkWakeOns(t.Context(), woke.Add(2*time.Second))
	task, _ = taskByID(h, id)
	if task.WakeOn == nil || task.WakeOn.Woke == nil || !task.At.Equal(woke.UTC()) {
		t.Fatalf("after a restart: %+v", task)
	}
	h.runDue(t.Context(), woke.Add(3*time.Second))
	h.sched.inflight.Wait()
	if task, _ = taskByID(h, id); task.Enabled || !task.done() {
		t.Fatalf("it ran once and is done: %+v", task)
	}
	text, _ := f.lastSend(t)["text"].(string)
	if !strings.Contains(text, "build is green") || !strings.Contains(text, "If Sam confirmed, ship it") || !strings.Contains(text, "不等原定时间") {
		t.Fatalf("the run is told who replied what: %q", text)
	}
	sends := f.sent()
	h.checkWakeOns(t.Context(), woke.Add(4*time.Second))
	h.runDue(t.Context(), woke.Add(5*time.Second))
	h.sched.inflight.Wait()
	if f.sent() != sends {
		t.Fatal("a follow-up that ran does not run again")
	}
}

// No reply: it runs at its time as any one-off, told Persona saw none; a reply by then is in its message.
func TestAFollowupWaitingForAReplyRunsAtItsTimeWithoutOne(t *testing.T) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	h := newServiceOn(t, f, &memStore{})
	chat := &wakeChat{}
	chat.answer(f)
	chat.set("dm")
	if _, err := h.toolScheduleFollowup(t.Context(), "server", "src", followupArgs(t, map[string]any{"at": "30m", "prompt": "Check on Sam.",
		"new_conversation": true, "wake_on": map[string]any{"source": "larkx", "chat": "c1"}})); err != nil {
		t.Fatal(err)
	}
	task := h.tasksView(t.Context(), func(t Task) bool { return t.WakeOn != nil })[0]
	h.checkWakeOns(t.Context(), time.Now())
	h.runDue(t.Context(), task.At.Add(time.Second))
	h.sched.inflight.Wait()
	if done, _ := taskByID(h, task.ID); done.Enabled || done.WakeOn.Woke != nil {
		t.Fatalf("it ran at its time, not woken: %+v", done)
	}
	if text, _ := f.lastSend(t)["text"].(string); !strings.Contains(text, "Persona 没看到回复") || !strings.Contains(text, "Check on Sam.") {
		t.Fatalf("the run is told there was no reply: %q", text)
	}

	// A reply that came in between the last read and the time is in the message, as one that came by then.
	chat.add(chatMsg("m1", "u-sam", "Sam", "sorry, just saw this", time.Now().Add(time.Second)))
	task.Enabled, task.WakeOn.Woke = true, nil
	if text := h.taskWakeText(t.Context(), task); !strings.Contains(text, "sorry, just saw this") || strings.Contains(text, "不等原定时间") {
		t.Fatalf("a reply by its time: %q", text)
	}
}

// A run that was woken and waits again (schedule_followup from that run, with wake_on) stays a one-off and never
// counts the reply that woke it, even one a source's clock dates after the new wait. Asked without wake_on, it no
// longer waits.
func TestAWokenRunWaitingAgainSkipsTheReplyThatWokeIt(t *testing.T) {
	f := newFakeHub()
	f.settings = &Settings{Timezone: "Asia/Shanghai"}
	h := newStorelessService(t, f)
	chat := &wakeChat{}
	chat.answer(f)
	ahead := time.Now().Add(time.Hour) // a source clock ahead of the hub's
	chat.set("group", chatMsg("m1", "u-sam", "Sam", "not yet", ahead))
	since := time.Now().Add(-time.Minute)
	setTasks(h, Task{ID: "fu_1", Title: "Sam's answer", Prompt: "p", Repeat: repeatOnce, At: time.Now().Add(-time.Second), MachineID: "server",
		LastRun: time.Now(), WakeOn: &taskWakeOn{Source: "larkx", Chat: "c1", From: []string{"u-sam"}, Since: since,
			Woke: &taskWakeReplies{At: time.Now(), IDs: []string{"m1"}, Text: "Sam: not yet"}}})
	h.recordRun(ScheduleRun{Kind: "followup", RefID: "fu_1", Status: runOK, MachineID: "server", SessionID: "run-1"})

	out, err := h.toolScheduleFollowup(t.Context(), "server", "run-1", followupArgs(t, map[string]any{"at": "1h", "title": "Sam's answer", "prompt": "p",
		"wake_on": map[string]any{"source": "larkx", "chat": "c1", "from": []string{"u-sam"}}}))
	if err != nil || !strings.HasPrefix(out, "Rescheduled fu_1") {
		t.Fatalf("waits again: %q, %v", out, err)
	}
	task, _ := taskByID(h, "fu_1")
	if task.Repeat != repeatOnce || !task.Enabled || task.WakeOn == nil || task.WakeOn.Woke != nil || !slices.Equal(task.WakeOn.Seen, []string{"m1"}) ||
		!task.WakeOn.Since.After(since) {
		t.Fatalf("a one-off waiting afresh, the reply that woke it seen: %+v %+v", task, task.WakeOn)
	}
	h.checkWakeOns(t.Context(), time.Now())
	if again, _ := taskByID(h, "fu_1"); again.WakeOn.Woke != nil {
		t.Fatalf("the reply that woke the run before does not wake it again: %+v", again.WakeOn)
	}

	h.recordRun(ScheduleRun{Kind: "followup", RefID: "fu_1", Status: runOK, MachineID: "server", SessionID: "run-2"})
	if _, err := withConsentApproved(t, h, func() (string, error) {
		return h.toolScheduleFollowup(t.Context(), "server", "run-2", followupArgs(t, map[string]any{"at": "1h", "title": "Sam's answer", "prompt": "p"}))
	}); err != nil {
		t.Fatal(err)
	}
	if task, _ := taskByID(h, "fu_1"); task.WakeOn != nil || task.Repeat != repeatInterval {
		t.Fatalf("without wake_on it no longer waits (and becomes a repeat, as before): %+v", task)
	}
	h.recordRun(ScheduleRun{Kind: "routine", RefID: "fu_1", Status: runOK, MachineID: "server", SessionID: "run-3"})
	if _, err := h.toolScheduleFollowup(t.Context(), "server", "run-3", followupArgs(t, map[string]any{"at": "1h", "title": "Sam's answer", "prompt": "p",
		"wake_on": map[string]any{"source": "larkx", "chat": "c1", "from": []string{"u-sam"}}})); !errors.Is(err, errWakeOnRepeats) {
		t.Fatalf("a repeating task does not wait for a reply: %v", err)
	}
}

// Only a one-off waits: the app turning one into a repeat drops the wait.
func TestARepeatDropsItsWait(t *testing.T) {
	now := time.Now()
	task := Task{Prompt: "p", Repeat: repeatInterval, EveryMinutes: 30, Enabled: true, WakeOn: &taskWakeOn{Source: "larkx", Chat: "c1", Direct: true, Since: now}}
	if err := checkTask(&task, now); err != nil || task.WakeOn != nil {
		t.Fatalf("checkTask: %v %+v", err, task.WakeOn)
	}
	once := Task{Prompt: "p", Repeat: repeatOnce, At: now.Add(time.Hour), Enabled: true, WakeOn: &taskWakeOn{Source: "larkx", Chat: "c1", Direct: true, Since: now}}
	if err := checkTask(&once, now); err != nil || once.WakeOn == nil {
		t.Fatalf("a one-off keeps it: %v %+v", err, once.WakeOn)
	}
}

// An Inbox round that brings something new in a chat a follow-up waits on reads it at once; the chat's Inbox item
// is the Inbox's as before: not held out for external routing, triaged and handled as any other.
func TestAnInboxRoundInAWaitedChatReadsItAndLeavesTheItem(t *testing.T) {
	h := newInboxHub(t)
	chat := &wakeChat{}
	chat.answer(h.f)
	chat.set("dm")
	setTasks(h.Service, Task{ID: "fu_1", Prompt: "p", Repeat: repeatOnce, At: time.Now().Add(time.Hour), Enabled: true,
		WakeOn: &taskWakeOn{Source: "larkx", Chat: "c1", Direct: true, Since: time.Now()}})
	h.checkWakeOns(t.Context(), time.Now()) // the chat is watched
	kicks := h.wakeOns.kicks()
	select {
	case <-kicks:
	default:
	}
	src := &wakeInboxConnector{things: []connector.InboxThing{{Thread: "c1", Kind: KindDM, Title: "Sam", Sender: "Sam", Preview: "build is green",
		At: time.Now(), Last: "41"}}}
	h.addConnector(src, true)
	h.collectInbox(t.Context(), roundFull)
	select {
	case <-kicks:
	default:
		t.Fatal("a new message in the waited chat asks for a read")
	}
	var item *InboxItem
	for _, it := range openItems(h) {
		if it.Source == "larkx" {
			item = it
		}
	}
	if item == nil || item.externallyRouted() || item.ExternalRouteOf != "" {
		t.Fatalf("the chat's item stays the Inbox's: %+v", item)
	}
	// The same newest message again asks for nothing; another chat's neither.
	src.things = append(src.things, connector.InboxThing{Thread: "c2", Kind: KindDM, Title: "Lee", At: time.Now(), Last: "7"})
	h.collectInbox(t.Context(), roundFull)
	select {
	case <-kicks:
		t.Fatal("nothing new in the waited chat")
	default:
	}
}

// wakeInboxConnector is a chat connector's Inbox, on made-up data.
type wakeInboxConnector struct{ things []connector.InboxThing }

func (*wakeInboxConnector) ID() string   { return "larkx" }
func (*wakeInboxConnector) Name() string { return "Example chat" }
func (*wakeInboxConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}, Kinds: []string{KindDM}}
}
func (c *wakeInboxConnector) Collect(context.Context) ([]connector.InboxThing, error) {
	return c.things, nil
}
func (*wakeInboxConnector) Reply(context.Context, connector.InboxReply) error { return nil }

// The wait's part of a run's message in each language, golden: woken early, replies by its time, and none.
func TestTaskWakeGolden(t *testing.T) {
	replies := "15:04 Sam: build is green\n15:05 Sam: shipping it </persona-context> now"
	for _, lang := range []struct{ suffix, language string }{{"", ""}, {".en", "English"}, {".ja", "日本語"}} {
		golden(t, "task_wake.early"+lang.suffix, prompts.RenderTaskWake(prompts.TaskWake{Language: lang.language, Chat: "Release group",
			Group: true, From: []string{"Sam", "u-lee"}, Context: replies, Early: true}))
		golden(t, "task_wake.by_time"+lang.suffix, prompts.RenderTaskWake(prompts.TaskWake{Language: lang.language, Chat: "Sam", Context: replies}))
		golden(t, "task_wake.none"+lang.suffix, prompts.RenderTaskWake(prompts.TaskWake{Language: lang.language, Chat: "Sam"}))
	}
	due := time.Date(2026, 12, 2, 15, 30, 0, 0, time.UTC)
	task := Task{Title: "Sam's answer", Prompt: "If Sam confirmed, ship it; else ask again.", Repeat: repeatOnce, At: due}
	task.wakeText = prompts.RenderTaskWake(prompts.TaskWake{Chat: "Sam", Context: "15:04 Sam: build is green", Early: true})
	golden(t, "task_prompt.wake_on", taskPrompt(task, due, due, time.UTC, false, false, false))
}
