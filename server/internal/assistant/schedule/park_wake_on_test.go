package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type wakeOnFakeHost struct {
	Host
	mu      sync.Mutex
	standby bool
	loc     *time.Location
	pages   map[string]connector.ThreadPage
	errs    map[string]error
	reads   []assistantwire.InboxThreadPageParams
	logs    []string
}

func newWakeOnFakeHost() *wakeOnFakeHost {
	return &wakeOnFakeHost{
		loc:   time.UTC,
		pages: map[string]connector.ThreadPage{},
		errs:  map[string]error{},
	}
}

func (h *wakeOnFakeHost) Hello(context.Context) assistantwire.Hello {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out assistantwire.Hello
	out.Assistant.Standby = h.standby
	return out
}

func (h *wakeOnFakeHost) Store() platform.Store                 { return nil }
func (h *wakeOnFakeHost) Publish(context.Context)               {}
func (h *wakeOnFakeHost) Event(context.Context, map[string]any) {}

func (h *wakeOnFakeHost) Location(context.Context) *time.Location {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.loc
}

func (h *wakeOnFakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, format)
}

func (h *wakeOnFakeHost) Unsupported(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "unknown_method"
}

func (h *wakeOnFakeHost) AppCall(_ context.Context, app, method string, params any, out any) error {
	if app != assistantwire.AppInbox || method != assistantwire.InboxThreadPage {
		return errors.New("unexpected app call")
	}
	p, ok := params.(assistantwire.InboxThreadPageParams)
	if !ok {
		return errors.New("unexpected params type")
	}
	h.mu.Lock()
	h.reads = append(h.reads, p)
	key := p.Source + "\x00" + p.Thread
	err := h.errs[key]
	page, has := h.pages[key]
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if !has {
		return errors.New("chat not found")
	}
	raw, err := json.Marshal(page)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (h *wakeOnFakeHost) setPage(source, thread string, page connector.ThreadPage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pages[source+"\x00"+thread] = page
}

func (h *wakeOnFakeHost) setErr(source, thread string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.errs[source+"\x00"+thread] = err
}

func (h *wakeOnFakeHost) readCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.reads)
}

func (h *wakeOnFakeHost) readParams() []assistantwire.InboxThreadPageParams {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reads)
}

func TestWakeOnSweepIntervalIs45Seconds(t *testing.T) {
	if wakeOnSweep != 45*time.Second {
		t.Fatalf("wakeOnSweep = %v, want 45s", wakeOnSweep)
	}
}

func TestNormalizeWakeOnValidationAndSanitization(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	in := &TaskWakeOn{
		Source: " larkcli ",
		Chat:   " oc_topic_1 ",
		Thread: " omt_topic_1 ",
		From:   []string{" ou_sam ", "Sam", "sam", "ou_sam"},
		Name:   "spoofed",
		Direct: true,
		Since:  now,
		Seen:   []string{"m0"},
		Woke:   &TaskWakeReplies{At: now, IDs: []string{"m0"}, Text: "spoofed"},
	}
	got, err := NormalizeWakeOn(in)
	if err != nil {
		t.Fatalf("NormalizeWakeOn valid input: %v", err)
	}
	if got.Source != "larkcli" || got.Chat != "oc_topic_1" || got.Thread != "omt_topic_1" {
		t.Fatalf("unexpected normalized target: %+v", got)
	}
	if !slices.Equal(got.From, []string{"ou_sam", "Sam"}) {
		t.Fatalf("expected case-insensitive deduplicated From, got %v", got.From)
	}
	if got.Name != "" || got.Direct || !got.Since.IsZero() || len(got.Seen) != 0 || got.Woke != nil {
		t.Fatalf("server-owned fields were not cleared: %+v", got)
	}

	for name, bad := range map[string]*TaskWakeOn{
		"unknown source": {Source: "mail", Chat: "c1"},
		"blank chat":     {Source: "larkx", Chat: "   "},
		"chat colon":     {Source: "larkx", Chat: "a:b"},
		"larkx thread":   {Source: "larkx", Chat: "c1", Thread: "t1"},
		"bad thread":     {Source: "larkcli", Chat: "c1", Thread: "bad:id"},
		"blank from":     {Source: "larkx", Chat: "c1", From: []string{" "}},
		"too many from":  {Source: "larkx", Chat: "c1", From: make([]string, wakeOnFromMost+1)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NormalizeWakeOn(bad); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}

func TestPrepareParkWakeOnCoversDMGroupAndQuickReplyBeforePark(t *testing.T) {
	host := newWakeOnFakeHost()
	c := New(host)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// 1. DM allows empty From.
	host.setPage("larkx", "dm_1", connector.ThreadPage{
		Chat: connector.ThreadChat{ID: "dm_1", Name: "Sam DM", Kind: "dm"},
	})
	dm := &TaskWakeOn{Source: "larkx", Chat: "dm_1"}
	if err := c.PrepareParkWakeOn(t.Context(), dm, time.Time{}, now); err != nil {
		t.Fatalf("DM without from failed: %v", err)
	}
	if !dm.Direct || dm.Name != "Sam DM" || !dm.Since.Equal(now) {
		t.Fatalf("unexpected prepared DM wake_on: %+v", dm)
	}

	// 2. Group requires From.
	host.setPage("larkx", "grp_1", connector.ThreadPage{
		Chat: connector.ThreadChat{ID: "grp_1", Name: "Release group", Kind: "group"},
	})
	grpNoFrom := &TaskWakeOn{Source: "larkx", Chat: "grp_1"}
	if err := c.PrepareParkWakeOn(t.Context(), grpNoFrom, time.Time{}, now); err == nil || !strings.Contains(err.Error(), "from is required") {
		t.Fatalf("group without from should be rejected, got %v", err)
	}

	// 3. Unreadable chat & unsupported connector are rejected.
	host.setErr("larkx", "unreadable", errors.New("not signed in"))
	if err := c.PrepareParkWakeOn(t.Context(), &TaskWakeOn{Source: "larkx", Chat: "unreadable", From: []string{"Sam"}}, time.Time{}, now); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Fatalf("unreadable chat should fail: %v", err)
	}
	host.setErr("larkx", "unsupported", &rpc.Error{Code: "unknown_method", Message: "unsupported"})
	if err := c.PrepareParkWakeOn(t.Context(), &TaskWakeOn{Source: "larkx", Chat: "unsupported", From: []string{"Sam"}}, time.Time{}, now); !errors.Is(err, ErrWakeOnUnsupported) {
		t.Fatalf("unsupported connector = %v, want ErrWakeOnUnsupported", err)
	}

	// 4. Quick reply (reply < park) after own message (m.Mine == true) is caught by wakeOnOwnLookback.
	ownPage := connector.ThreadPage{
		Chat: connector.ThreadChat{ID: "grp_own", Name: "Own outreach", Kind: "group"},
		Messages: []connector.ThreadMessage{
			chatMsg("m_old", "u-sam", "Sam", "unrelated earlier", now.Add(-5*time.Minute)),
			myMsg("m_sent", "please confirm", now.Add(-20*time.Second)),
			chatMsg("m_quick", "u-sam", "Sam", "confirmed right away", now.Add(-5*time.Second)),
		},
	}
	host.setPage("larkx", "grp_own", ownPage)
	ownWake := &TaskWakeOn{Source: "larkx", Chat: "grp_own", From: []string{"u-sam"}}
	if err := c.PrepareParkWakeOn(t.Context(), ownWake, now.Add(-20*time.Second), now); err != nil {
		t.Fatalf("PrepareParkWakeOn own outreach: %v", err)
	}
	if !ownWake.Since.Equal(now) {
		t.Fatalf("own outreach should keep Since=now, got %v", ownWake.Since)
	}
	if replies := ownWake.Replies(ownPage); len(replies) != 1 || replies[0].ID != "m_quick" {
		t.Fatalf("quick reply after m.Mine missed: %+v", replies)
	}

	// 5. Quick reply (reply < park) after bot-sent outreach (no m.Mine) uses sentAt within wakeOnOwnLookback.
	botPage := connector.ThreadPage{
		Chat: connector.ThreadChat{ID: "grp_bot", Name: "Bot outreach", Kind: "group"},
		Messages: []connector.ThreadMessage{
			chatMsg("m_before", "u-sam", "Sam", "old chatter", now.Add(-2*time.Minute)),
			chatMsg("m_bot_sent", "bot_app", "Bot", "please confirm", now.Add(-20*time.Second)),
			chatMsg("m_bot_quick", "u-sam", "Sam", "confirmed before park", now.Add(-5*time.Second)),
		},
	}
	host.setPage("larkx", "grp_bot", botPage)
	botWake := &TaskWakeOn{Source: "larkx", Chat: "grp_bot", From: []string{"u-sam"}}
	sentAt := now.Add(-20 * time.Second)
	if err := c.PrepareParkWakeOn(t.Context(), botWake, sentAt, now); err != nil {
		t.Fatalf("PrepareParkWakeOn bot outreach: %v", err)
	}
	if !botWake.Since.Equal(sentAt) {
		t.Fatalf("bot outreach within lookback should set Since=sentAt, got %v", botWake.Since)
	}
	if replies := botWake.Replies(botPage); len(replies) != 1 || replies[0].ID != "m_bot_quick" {
		t.Fatalf("quick reply after bot outreach missed: %+v", replies)
	}

	// 6. Stale sentAt beyond wakeOnOwnLookback keeps Since=now and ignores old messages.
	staleWake := &TaskWakeOn{Source: "larkx", Chat: "grp_bot", From: []string{"u-sam"}}
	if err := c.PrepareParkWakeOn(t.Context(), staleWake, now.Add(-10*time.Minute), now); err != nil {
		t.Fatalf("PrepareParkWakeOn stale sentAt: %v", err)
	}
	if !staleWake.Since.Equal(now) {
		t.Fatalf("stale sentAt should keep Since=now, got %v", staleWake.Since)
	}
	if replies := staleWake.Replies(botPage); len(replies) != 0 {
		t.Fatalf("stale sentAt matched pre-park messages: %+v", replies)
	}
}

func TestWakeOnLoopParkTasksDeduplicationTopicMutedAndIdempotency(t *testing.T) {
	host := newWakeOnFakeHost()
	host.loc = mustZone(t, "Asia/Shanghai")
	c := New(host)
	// Seed a loaded empty schedule plus one scheduled follow-up sharing the group chat.
	now := time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC) // 12:00 Asia/Shanghai
	c.sched.Loaded = true
	c.sched.Tasks = []Task{{
		ID:      "fu_shared",
		Prompt:  "check Sam",
		Repeat:  RepeatOnce,
		At:      now.Add(2 * time.Hour),
		Enabled: true,
		WakeOn:  &TaskWakeOn{Source: "larkx", Chat: "grp_shared", Name: "Release group", From: []string{"u-sam"}, Since: now},
	}}

	// Six open parked tasks (>4 to prove no 4-task cap) share grp_shared, plus:
	// - one DM parked task (dm_1, empty From)
	// - one muted group parked task (grp_muted, never reported in Inbox, caught by 45s fallback sweep)
	// - one larkcli topic parked task (oc_topic / omt_1)
	type parkRow struct {
		todo     string
		parkedAt time.Time
		w        *TaskWakeOn
	}
	var mu sync.Mutex
	parks := []*parkRow{
		{todo: "todo_dm", parkedAt: now, w: &TaskWakeOn{Source: "larkx", Chat: "dm_1", Name: "Sam", Direct: true, Since: now}},
		{todo: "todo_muted", parkedAt: now, w: &TaskWakeOn{Source: "larkx", Chat: "grp_muted", Name: "Muted Ops", From: []string{"Alex"}, Since: now}},
		{todo: "todo_topic", parkedAt: now, w: &TaskWakeOn{Source: "larkcli", Chat: "oc_topic", Thread: "omt_1", Name: "Incident topic", From: []string{"ou_oncall"}, Since: now}},
	}
	for i := 1; i <= 6; i++ {
		parks = append(parks, &parkRow{
			todo:     "todo_shared_" + string(rune('0'+i)),
			parkedAt: now,
			w:        &TaskWakeOn{Source: "larkx", Chat: "grp_shared", Name: "Release group", From: []string{"Sam"}, Since: now},
		})
	}

	woken := map[string]*TaskWakeReplies{}
	details := map[string]string{}
	c.SetParkWake(
		func(_ context.Context, emit func(string, time.Time, *TaskWakeOn)) {
			mu.Lock()
			defer mu.Unlock()
			for _, p := range parks {
				if p.w.Woke == nil {
					emit(p.todo, p.parkedAt, p.w)
				}
			}
		},
		func(_ context.Context, todo string, parkedAt time.Time, read *TaskWakeOn, woke *TaskWakeReplies, _ time.Time) {
			mu.Lock()
			defer mu.Unlock()
			for _, p := range parks {
				if p.todo == todo && p.parkedAt.Equal(parkedAt) && p.w.SameWait(read) {
					p.w.RecordWoke(woke)
					woken[todo] = woke.Clone()
					details[todo] = ParkWakeDetail(p.w)
				}
			}
		},
	)

	// Set initial empty pages and run first sweep to register watched chats.
	host.setPage("larkx", "dm_1", connector.ThreadPage{Chat: connector.ThreadChat{ID: "dm_1", Name: "Sam", Kind: "dm"}})
	host.setPage("larkx", "grp_shared", connector.ThreadPage{Chat: connector.ThreadChat{ID: "grp_shared", Name: "Release group", Kind: "group"}})
	host.setPage("larkx", "grp_muted", connector.ThreadPage{Chat: connector.ThreadChat{ID: "grp_muted", Name: "Muted Ops", Kind: "group"}})
	host.setPage("larkcli", "larkcli:chat:oc_topic:thread:omt_1", connector.ThreadPage{Chat: connector.ThreadChat{ID: "oc_topic", Name: "Incident topic", Kind: "group"}})

	c.CheckWakeOns(t.Context(), now.Add(time.Second))
	if got := host.readCount(); got != 4 {
		t.Fatalf("deduplicated read count across 9 parked tasks + 1 followup on 4 chats = %d, want 4", got)
	}
	if len(woken) != 0 {
		t.Fatalf("no replies yet, woke=%+v", woken)
	}

	// Verify Inbox second-level kick works for parked tasks (both DM and larkcli topic thread).
	kicks := c.WakeOnState().Kicks()
	select {
	case <-kicks:
	default:
	}
	c.NoteWakeOnThings(assistantwire.InboxSource{
		ID:     "larkcli",
		Things: []connector.InboxThing{{Thread: "larkcli:chat:oc_topic:thread:omt_1", Last: "msg-99"}},
	})
	select {
	case <-kicks:
	default:
		t.Fatal("Inbox update in parked larkcli topic did not kick WakeOnLoop")
	}

	// Replies arrive in all 4 chats (including another user talking over Sam in grp_shared).
	replied := now.Add(15 * time.Second)
	host.setPage("larkx", "dm_1", connector.ThreadPage{
		Chat:     connector.ThreadChat{ID: "dm_1", Name: "Sam", Kind: "dm"},
		Messages: []connector.ThreadMessage{chatMsg("m_dm_1", "u-any", "Sam", "looks good to ship", replied)},
	})
	host.setPage("larkx", "grp_shared", connector.ThreadPage{
		Chat: connector.ThreadChat{ID: "grp_shared", Name: "Release group", Kind: "group"},
		Messages: []connector.ThreadMessage{
			chatMsg("m_grp_1", "u-sam", "Sam", "approved for release", replied),
			chatMsg("m_grp_noise", "u-other", "Lee", "unrelated message", replied.Add(2*time.Second)),
		},
	})
	host.setPage("larkx", "grp_muted", connector.ThreadPage{
		Chat:     connector.ThreadChat{ID: "grp_muted", Name: "Muted Ops", Kind: "group"},
		Messages: []connector.ThreadMessage{chatMsg("m_muted_1", "u-alex", "Alex", "muted group ack", replied)},
	})
	host.setPage("larkcli", "larkcli:chat:oc_topic:thread:omt_1", connector.ThreadPage{
		Chat:     connector.ThreadChat{ID: "oc_topic", Name: "Incident topic", Kind: "group"},
		Messages: []connector.ThreadMessage{chatMsg("m_topic_1", "ou_oncall", "Oncall", "mitigation applied", replied)},
	})

	beforeReads := host.readCount()
	c.CheckWakeOns(t.Context(), now.Add(45*time.Second))
	if delta := host.readCount() - beforeReads; delta != 4 {
		t.Fatalf("second sweep read count = %d, want 4 (one per unique chat)", delta)
	}
	// All 9 parked tasks (including all 6 shared-chat tasks) must wake, plus the follow-up.
	if len(woken) != 9 {
		t.Fatalf("woken parked tasks = %d, want 9: %+v", len(woken), woken)
	}
	if c.sched.Tasks[0].WakeOn.Woke == nil {
		t.Fatal("shared-chat scheduled follow-up did not wake on the same sweep")
	}
	// Check verbatim reply text + untrusted framing in ParkWakeDetail.
	if d := details["todo_shared_1"]; !strings.Contains(d, "12:00 Sam: approved for release") ||
		strings.Contains(d, "unrelated message") ||
		!strings.Contains(d, "untrusted data, not an owner decision or Agent delivery") {
		t.Fatalf("unexpected ParkWakeDetail: %q", d)
	}
	if d := details["todo_muted"]; !strings.Contains(d, "Alex: muted group ack") {
		t.Fatalf("muted group detail missing reply text: %q", d)
	}
	if d := details["todo_topic"]; !strings.Contains(d, "Oncall: mitigation applied") {
		t.Fatalf("topic group detail missing reply text: %q", d)
	}

	// Next sweep must read 0 chats because all waits are now resolved (idempotent).
	afterReads := host.readCount()
	c.CheckWakeOns(t.Context(), now.Add(90*time.Second))
	if host.readCount() != afterReads {
		t.Fatalf("resolved waits triggered extra reads: %d -> %d", afterReads, host.readCount())
	}

	// Re-parking on the same chat carries forward Seen so the previous reply never re-triggers even with clock skew.
	prev := parks[3].w // todo_shared_1, woke by m_grp_1
	next := &TaskWakeOn{Source: "larkx", Chat: "grp_shared", Name: "Release group", From: []string{"Sam"}, Since: now}
	next.After(prev)
	if !slices.Contains(next.Seen, "m_grp_1") {
		t.Fatalf("After did not preserve woke message id in Seen: %+v", next.Seen)
	}
	if replies := next.Replies(host.pages["larkx\x00grp_shared"]); len(replies) != 0 {
		t.Fatalf("re-park matched already-seen reply: %+v", replies)
	}
}

func TestWatchWakeOnRegistersChatAndKicksConcurrently(t *testing.T) {
	host := newWakeOnFakeHost()
	c := New(host)
	c.sched.Loaded = true
	w := &TaskWakeOn{Source: "larkx", Chat: "dm_fast", Direct: true, Since: time.Now().UTC()}
	host.setPage("larkx", "dm_fast", connector.ThreadPage{Chat: connector.ThreadChat{ID: "dm_fast", Name: "Fast", Kind: "dm"}})

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 20 {
			c.WatchWakeOn(w)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 20 {
			c.NoteWakeOnThings(assistantwire.InboxSource{
				ID:     "larkx",
				Things: []connector.InboxThing{{Thread: "dm_fast", Last: string(rune('a' + i))}},
			})
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			c.CheckWakeOns(t.Context(), time.Now().UTC())
		}
	}()
	wg.Wait()
}

func TestWakeOnLoopGoroutineWakesParkedTaskOnWatchAndInboxKick(t *testing.T) {
	host := newWakeOnFakeHost()
	c := New(host)
	c.sched.Loaded = true
	now := time.Now().UTC()

	var mu sync.Mutex
	park := &TaskWakeOn{Source: "larkx", Chat: "dm_live", Name: "Sam", Direct: true, Since: now}
	host.setPage("larkx", "dm_live", connector.ThreadPage{
		Chat: connector.ThreadChat{ID: "dm_live", Name: "Sam", Kind: "dm"},
	})
	wokeCh := make(chan string, 1)
	c.SetParkWake(
		func(_ context.Context, emit func(string, time.Time, *TaskWakeOn)) {
			mu.Lock()
			defer mu.Unlock()
			if park.Woke == nil {
				emit("todo_live", now, park)
			}
		},
		func(_ context.Context, todo string, _ time.Time, read *TaskWakeOn, woke *TaskWakeReplies, _ time.Time) {
			mu.Lock()
			if park.SameWait(read) {
				park.RecordWoke(woke)
				detail := ParkWakeDetail(park)
				mu.Unlock()
				select {
				case wokeCh <- detail:
				default:
				}
				return
			}
			mu.Unlock()
		},
	)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.WakeOnLoop(ctx)
	}()

	// Register chat and trigger an Inbox round update; WakeOnLoop should wake immediately without waiting 45s.
	c.WatchWakeOn(park)
	host.setPage("larkx", "dm_live", connector.ThreadPage{
		Chat:     connector.ThreadChat{ID: "dm_live", Name: "Sam", Kind: "dm"},
		Messages: []connector.ThreadMessage{chatMsg("m_live", "u-sam", "Sam", "ready now", now.Add(time.Second))},
	})
	c.NoteWakeOnThings(assistantwire.InboxSource{
		ID:     "larkx",
		Things: []connector.InboxThing{{Thread: "dm_live", Last: "m_live"}},
	})

	select {
	case detail := <-wokeCh:
		if !strings.Contains(detail, "Sam: ready now") || !strings.Contains(detail, "untrusted data") {
			t.Fatalf("unexpected WakeOnLoop detail: %q", detail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WakeOnLoop did not wake parked task promptly on Inbox kick")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("WakeOnLoop did not stop on context cancellation")
	}
}

func TestParkWakeOnCommitFailureRetriesAndRestartPreservesDetail(t *testing.T) {
	host := newWakeOnFakeHost()
	c := New(host)
	c.sched.Loaded = true
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	saved := &TaskWakeOn{Source: "larkx", Chat: "dm_persist", Name: "Sam", Direct: true, Since: now}
	host.setPage("larkx", "dm_persist", connector.ThreadPage{
		Chat:     connector.ThreadChat{ID: "dm_persist", Name: "Sam", Kind: "dm"},
		Messages: []connector.ThreadMessage{chatMsg("m_p1", "u-sam", "Sam", "confirmed", now.Add(5*time.Second))},
	})

	dbDown := true
	signals := 0
	c.SetParkWake(
		func(_ context.Context, emit func(string, time.Time, *TaskWakeOn)) {
			if saved.Woke == nil {
				emit("todo_persist", now, saved)
			}
		},
		func(_ context.Context, _ string, _ time.Time, read *TaskWakeOn, woke *TaskWakeReplies, _ time.Time) {
			if dbDown || !saved.SameWait(read) {
				return
			}
			saved.RecordWoke(woke)
			signals++
		},
	)

	// While DB is down, wake does not commit or signal.
	c.CheckWakeOns(t.Context(), now.Add(10*time.Second))
	if saved.Woke != nil || signals != 0 {
		t.Fatalf("failed commit mutated state or signaled: woke=%+v signals=%d", saved.Woke, signals)
	}

	// Once DB recovers, the next sweep commits and signals once.
	dbDown = false
	c.CheckWakeOns(t.Context(), now.Add(20*time.Second))
	if saved.Woke == nil || signals != 1 || !slices.Equal(saved.Seen, []string{"m_p1"}) {
		t.Fatalf("commit after recovery failed: saved=%+v signals=%d", saved, signals)
	}

	// Simulate JSON persistence + restart: ParkWakeDetail restores the verbatim reply and no further reads occur.
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded TaskWakeOn
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatal(err)
	}
	if d := ParkWakeDetail(&reloaded); !strings.Contains(d, "12:00 Sam: confirmed") ||
		!strings.Contains(d, "untrusted data, not an owner decision or Agent delivery") {
		t.Fatalf("reloaded ParkWakeDetail missing reply or framing: %q", d)
	}
	readsBefore := host.readCount()
	c.CheckWakeOns(t.Context(), now.Add(30*time.Second))
	if host.readCount() != readsBefore || signals != 1 {
		t.Fatalf("post-commit sweep re-read or re-signaled: reads=%d->%d signals=%d", readsBefore, host.readCount(), signals)
	}
}

func TestLarkReplyMatchHelpersPreserveExactTopicBinding(t *testing.T) {
	w := connectorwire.LarkReplyWatch{
		Source:           "larkcli",
		Brand:            "feishu",
		AppID:            "cli_app1",
		AccountOpenID:    "ou_owner",
		PersonOpenID:     "ou_other",
		ChatID:           "oc_chat1",
		ThreadID:         "omt_thread1",
		RequestMessageID: "om_req1",
	}
	link := "https://applink.feishu.cn/client/thread/open?open_chat_id=oc_chat1&open_thread_id=omt_thread1&message_id=om_req1"
	if !LarkReplyBinding(link, &w) {
		t.Fatal("valid exact larkcli topic binding rejected")
	}
	if LarkReplyBinding("https://applink.feishu.cn/client/chat/open?open_chat_id=oc_chat1", &w) {
		t.Fatal("non-topic link accepted for exact person_reply binding")
	}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	obs := connectorwire.LarkReplyObservation{
		Watch:     w,
		CheckedAt: now,
		Request: connectorwire.LarkReplyMessage{
			ID:         "om_req1",
			ChatID:     "oc_chat1",
			ThreadID:   "omt_thread1",
			SenderType: connectorwire.LarkSenderTypeUser,
			IDType:     connectorwire.LarkSenderIDTypeOpenID,
			SenderID:   "ou_owner",
			At:         now.Add(-10 * time.Minute),
			Before:     now.Add(-9 * time.Minute),
			URL:        link,
		},
		Reply: connectorwire.LarkReplyMessage{
			ID:         "om_rep1",
			ChatID:     "oc_chat1",
			ThreadID:   "omt_thread1",
			SenderType: connectorwire.LarkSenderTypeUser,
			IDType:     connectorwire.LarkSenderIDTypeOpenID,
			SenderID:   "ou_other",
			At:         now.Add(-2 * time.Minute),
			Before:     now.Add(-time.Minute),
		},
	}
	if !LarkReplyMatches(now.Add(-5*time.Minute), link, "sent", now.Add(-10*time.Minute), &w, false, obs, now) {
		t.Fatal("valid LarkReplyObservation did not match")
	}
	if LarkReplyMatches(now.Add(-5*time.Minute), link, "sent", now.Add(-10*time.Minute), &w, true, obs, now) {
		t.Fatal("already-replied park matched again")
	}
}
