//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// New Inbox messages about a supervised task reach its supervisor (#4293, supervise_inbox.go).

// A linked message raises one signal: the supervisor's message names the item (its id, title, who wrote it, a line of
// it) and says how many came; the same message taken again is not told again.
func TestInboxSignalOnLink(t *testing.T) {
	s, f := newQuietService(t)
	turnInboxSignalsOn(t, s)
	todo := supervisedTodo(t, s, "修登录崩溃")
	it := linkedItem(s, "lark:f1:12", todo.ID, "12", "登录那个崩溃今天能修好吗？\n下午要发版", 2)
	s.superviseInbox(context.Background(), s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })
	n := f.notices()[0]
	for _, want := range []string{"📋 督办", "任务「修登录崩溃」", "收件箱里有别人发来的新消息说到它（2 条）",
		"收件箱事件 lark:f1:12「客户端发版群」，最新一条是 陈晓 发的：「登录那个崩溃今天能修好吗？ 下午要发版」",
		"signal=inbox"} {
		if !strings.Contains(n, want) {
			t.Errorf("message lacks %q:\n%s", want, n)
		}
	}
	s.superviseInbox(context.Background(), s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
	if g, ok := pendingInbox(s, todo.ID); ok {
		t.Fatalf("the same message raised again: %+v", g.Inbox)
	}

	// The next message is news again, counted from the last one told.
	s.inbox.Hold()
	receive(&s.inbox, it, "13", "好的，那我等你", 1)
	s.inbox.Release()
	s.superviseInbox(context.Background(), s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
	waitFor(t, "the second message", func() bool { return len(f.notices()) == 2 })
	if n := f.notices()[1]; !strings.Contains(n, "收件箱里有别人发来的新消息说到它\n") || !strings.Contains(n, "「好的，那我等你」") {
		t.Fatalf("second message:\n%s", n)
	}
}

func TestInboxSignalAfterJudgeMatchStales(t *testing.T) {
	s, _ := newQuietService(t)
	s.superviseTimes.gather = time.Hour
	turnInboxSignalsOn(t, s)
	turnInboxTodoForwardOn(t, s)
	todo := supervisedTodo(t, s, "Follow up on the release")
	it := linkedItem(s, "lark:f1:12", todo.ID, "12", "Release in progress", 1)
	s.inbox.Hold()
	it.Agent.TaskMatchOf = it.Last
	s.inbox.Release()

	s.superviseInbox(t.Context(), s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
	if _, ok := pendingInbox(s, todo.ID); ok {
		t.Fatal("a hint for the current version raised a supervisor signal")
	}

	s.inbox.Hold()
	receive(&s.inbox, it, "13", "Release needs approval", 1)
	s.inbox.Release()
	// Re-judging did not produce a new match. The old marker must not silence this version.
	s.superviseInbox(t.Context(), s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
	g, ok := pendingInbox(s, todo.ID)
	if !ok || g.Key != it.ID+"@13" || g.Inbox == nil || g.Inbox.Preview != "Release needs approval" {
		t.Fatalf("expected the new version in the supervisor's signal, got %+v", g)
	}
}

// Several messages about one task before the supervisor's message goes out are one entry: the newest item, with how
// many came from all of them.
func TestInboxSignalsCollapse(t *testing.T) {
	s, f := newQuietService(t)
	s.superviseTimes.gather = time.Second // all three come before it goes
	turnInboxSignalsOn(t, s)
	todo := supervisedTodo(t, s, "修登录崩溃")
	ctx := context.Background()
	a := linkedItem(s, "lark:f1:12", todo.ID, "12", "今天能修好吗？", 1)
	s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{a}), inboxRefMap(map[*record.InboxItem]bool{a: true}, &s.inbox))
	s.inbox.Hold()
	receive(&s.inbox, a, "13", "急，下午要发版", 2)
	s.inbox.Release()
	s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{a}), nil)
	other := linkedItem(s, "mail:acc:x:7", todo.ID, "7", "崩溃日志附上了", 1)
	other.Title, other.Sender = "登录崩溃复现", "李雷"
	s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{other}), inboxRefMap(map[*record.InboxItem]bool{other: true}, &s.inbox))
	if g, ok := pendingInbox(s, todo.ID); !ok || g.Inbox.Count != 4 || g.Inbox.Item != other.ID {
		t.Fatalf("pending = %+v", g.Inbox)
	}
	waitFor(t, "the message", func() bool { return len(f.notices()) == 1 })
	n := f.notices()[0]
	if !strings.Contains(n, "有 1 个要你处理") || !strings.Contains(n, "（4 条）") || !strings.Contains(n, "收件箱事件 mail:acc:x:7「登录崩溃复现」，最新一条是 李雷 发的") ||
		strings.Contains(n, "急，下午要发版") {
		t.Fatalf("message:\n%s", n)
	}
}

// Nothing is raised for a task nobody supervises, Persona's own reply, a bot chat, or with the switch off (the default).
func TestInboxSignalsLeftOut(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		set  func(t *testing.T, s *Service, todo *Todo, it *record.InboxItem)
	}{
		{"switch off", func(t *testing.T, s *Service, _ *Todo, _ *record.InboxItem) {
			setSettings(t, s, func(v *Settings) { v.InboxSignals = nil })
		}},
		{"unsupervised task", func(t *testing.T, s *Service, todo *Todo, it *record.InboxItem) {
			plain, err := s.createTodo(ctx, "写周报", "写周报", "conv1", "")
			mustDo(t, err)
			*todo, it.Agent.TodoID = plain, plain.ID
		}},
		{"Persona's own send", func(_ *testing.T, _ *Service, _ *Todo, it *record.InboxItem) { it.Agent.SentOf = it.Last }},
		{"bot chat", func(_ *testing.T, _ *Service, _ *Todo, it *record.InboxItem) { it.Kind = KindBot }},
		{"linked to no task", func(_ *testing.T, _ *Service, _ *Todo, it *record.InboxItem) { it.Agent.TodoID = "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f := newQuietService(t)
			turnInboxSignalsOn(t, s)
			todo := supervisedTodo(t, s, "修登录崩溃")
			it := linkedItem(s, "lark:f1:12", todo.ID, "12", "今天能修好吗？", 1)
			c.set(t, s, &todo, it)
			s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
			if g, ok := pendingInbox(s, todo.ID); ok { // nothing waits, so no message can carry one
				t.Fatalf("raised: %+v", g)
			}
			if n := f.notices(); len(n) != 0 {
				t.Fatalf("told: %q", n)
			}
		})
	}
}

// A signal still waiting is left out of the message when the switch goes off; if the task enters reviewNeedsUser
// meanwhile, it is delivered as non-destructive needs_user_external_info instead of being silently dropped (#13112).
// Hidden content is rechecked when the entry is built, and an unreadable visibility config retains it (#43790).
func TestInboxSignalDroppedMeanwhile(t *testing.T) {
	ctx, s, f, in := signalFixture(t)
	h := &inboxHub{Service: s, f: f, in: in}
	todo := supervisedTodo(t, s, "修登录崩溃")
	it := insertLinkedItem(s, "lark:synthetic-private:1", todo.ID, "12", "今天能修好吗？")
	hide := func() { h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() }) }
	s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
	g, ok := pendingInbox(s, todo.ID)
	if !ok {
		t.Fatal("not raised")
	}
	if e, ok := s.digestEntry(ctx, g, ""); !ok || e.Inbox == nil || e.Inbox.Item != it.ID {
		t.Fatalf("entry while on: %+v %v", e.Inbox, ok)
	}
	setSettings(t, s, func(v *Settings) { off := false; v.InboxSignals = &off })
	if _, ok := s.digestEntry(ctx, g, ""); ok {
		t.Fatal("told after the switch went off")
	}
	turnInboxSignalsOn(t, s)
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = todobook.ReviewNeedsUser; return true }); err != nil {
		t.Fatal(err)
	}
	e, ok := s.digestEntry(ctx, g, "")
	if !ok || e.Kind != sigNeedsUserExternalInfo || e.ExternalInfo == nil {
		t.Fatalf("expected non-destructive needs_user_external_info entry while waiting for owner, got %+v ok=%v", e, ok)
	}
	// Recheck visibility while building the prompt: a read failure retains the signal; hiding drops it (#43790).
	in.configErr = errors.New("synthetic config outage")
	if _, ok, retry := s.digestEntryChecked(ctx, g, ""); ok || !retry {
		t.Fatalf("unreadable config must retain the signal: ok=%v retry=%v", ok, retry)
	}
	in.configErr = nil
	hide()
	if _, ok, _ := s.digestEntryChecked(ctx, g, ""); ok {
		t.Fatal("hidden content entered the prompt")
	}
	// The needs-user external-info wake rechecks the same item: a read error is returned; hiding stops it.
	fresh, ok := s.todoNow(todo.ID)
	if !ok {
		t.Fatal("task gone")
	}
	g2 := superviseSignal{Kind: sigNeedsUserExternalInfo,
		Key:   "inbox:" + it.ID + "@12@round:" + s.needsUserRoundKey(fresh),
		Inbox: &prompts.SuperviseInbox{Item: it.ID}}
	in.configErr = errors.New("synthetic config outage")
	if holds, err := s.needsUserExternalInfoStillHolds(ctx, fresh, g2); holds || err == nil {
		t.Fatalf("config error must return an error: holds=%v err=%v", holds, err)
	}
	in.configErr = nil
	hide()
	if holds, err := s.needsUserExternalInfoStillHolds(ctx, fresh, g2); holds || err != nil {
		t.Fatalf("hidden content must stop the external-info wake: holds=%v err=%v", holds, err)
	}
}

func signalFixture(t *testing.T) (context.Context, *Service, *fakeHub, *fakeInbox) {
	t.Helper()
	ctx := context.Background()
	s, f := newQuietService(t)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	mustDo(t, s.inboxReady(ctx))
	s.superviseTimes.gather = time.Hour
	turnInboxSignalsOn(t, s)
	return ctx, s, f, in
}

// insertLinkedItem puts a linked synthetic-private item into the book, so visibility checks read stored facts.
func insertLinkedItem(s *Service, id, todoID, last, preview string) *record.InboxItem {
	it := linkedItem(s, id, todoID, last, preview, 1)
	it.Lark = &InboxLark{FeedID: "synthetic-private"}
	s.inbox.Hold()
	s.inbox.look().Items()[it.ID] = it
	s.inbox.Release()
	return it
}

// assertSignaled checks the in-memory supervisor cursor of an item's agent.
func assertSignaled(t *testing.T, a *record.InboxAgent, want int, last, why string) {
	t.Helper()
	if c, l := a.Signaled(); c != want || l != last {
		t.Fatalf("%s: signaled = %d %q, want %d %q", why, c, l, want, last)
	}
}

// assertInboxSilent fails when the task keeps a pending inbox signal or the hub emitted a notice.
func assertInboxSilent(t *testing.T, s *Service, f *fakeHub, todoID, why string) {
	t.Helper()
	if _, ok := pendingInbox(s, todoID); ok || len(f.notices()) != 0 {
		t.Fatalf("%s: an inbox signal or notice was raised", why)
	}
}

// An unreadable visibility read before Take leaves the item uncounted and unqueued; the direct-agent route queues the
// supervisor signal on its second read failure; a deny quarantines the live item before Take, whereas a marker-less
// pass snapshot is counted but hidden from the tell; a persistent exclusion marker keeps both routes silent (#43790).
func TestInboxSignalConfigErrorRetries(t *testing.T) {
	for _, mode := range []string{"loop", "agent", "unlinked", "excluded", "agent-excluded"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, f, in := signalFixture(t)
			switch mode {
			case "loop":
				todo := supervisedTodo(t, s, "修登录崩溃")
				it := insertLinkedItem(s, "lark:synthetic-private:1", todo.ID, "12", "今天能修好吗？")
				reads := 0
				in.configHook = func() {
					in.mu.Lock()
					defer in.mu.Unlock()
					// The admission read is #1; arm the outage after it, so the signal read (#2) fails and the next
					// pass fails at admission too until the error is cleared.
					if reads++; reads == 1 {
						in.configErr = errors.New("synthetic config outage")
					}
				}
				for pass := 0; pass < 2; pass++ { // a failed read tells and counts nothing; it waits again
					s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
					assertInboxSilent(t, s, f, todo.ID, "unreadable config")
					if c, last := it.Agent.Signaled(); c != 0 || last != "" {
						t.Fatalf("counted while unreadable: %d %q", c, last)
					}
				}
				in.configErr = nil
				s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
				g, ok := pendingInbox(s, todo.ID)
				if !ok || g.Inbox == nil || g.Inbox.Count != 1 {
					t.Fatalf("after recovery the next pass tells it once: %+v ok=%v", g.Inbox, ok)
				}
				if e, ok, _ := s.digestEntryChecked(ctx, g, ""); !ok || e.Inbox == nil || e.Inbox.Preview != "今天能修好吗？" {
					t.Fatalf("the supervisor entry renders once: ok=%v inbox=%+v", ok, e.Inbox)
				}
				h := &inboxHub{Service: s, f: f, in: in}
				h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
				if e, ok, _ := s.digestEntryChecked(ctx, g, ""); ok || e.Inbox != nil {
					t.Fatalf("recovery to invisible must drop the entry: ok=%v inbox=%+v", ok, e.Inbox)
				}
			case "agent":
				todo := agentTask(t, s, f)
				it := linkedPRItem(s, todo.ID, "c1", "Please merge current main into this branch.")
				s.inbox.Hold()
				s.inbox.look().Items()[it.ID] = it
				s.inbox.Release()
				g, ok := inboxSignalOf(it, true)
				if !ok {
					t.Fatal("the comment was not news")
				}
				before := len(sentToAgent(f))
				in.configErr = errors.New("synthetic config outage")
				s.inboxToAgent(ctx, g)
				if got := len(sentToAgent(f)) - before; got != 0 {
					t.Fatalf("executor sent after a config error: %d", got)
				}
				if _, ok := pendingInbox(s, todo.ID); !ok {
					t.Fatal("the signal should be queued for the supervisor instead of the executor")
				}
				if c, _ := it.Agent.Signaled(); c != 1 {
					t.Fatalf("the count must not be rolled back: %d", c)
				}
				in.configErr = nil
				if e, ok, _ := s.digestEntryChecked(ctx, g, ""); !ok || e.Inbox == nil {
					t.Fatalf("after recovery the supervisor entry renders: ok=%v", ok)
				}
			case "unlinked":
				todo := agentTask(t, s, f)
				it := linkedPRItem(s, todo.ID, "c1", "Please merge current main into this branch.")
				s.inbox.Hold()
				s.inbox.look().Items()[it.ID] = it
				s.inbox.Release()
				blocked, release := make(chan struct{}), make(chan struct{})
				before := len(sentToAgent(f))
				reads := 0
				in.configHook = func() {
					in.mu.Lock()
					reads++
					n := reads
					in.mu.Unlock()
					if n == 2 {
						close(blocked)
						<-release
					}
				}
				done := make(chan struct{})
				go func() {
					s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
					close(done)
				}()
				<-blocked
				s.inbox.Hold() // unlink while the visibility read is in flight
				it.Agent.TodoID = ""
				s.inbox.Release()
				close(release)
				<-done
				if got := len(sentToAgent(f)) - before; got != 0 {
					t.Fatalf("the unlinked item was sent to an executor: %d", got)
				}
				assertInboxSilent(t, s, f, todo.ID, "unlinked item")
			case "excluded":
				todo := supervisedTodo(t, s, "修登录崩溃")
				it := insertLinkedItem(s, "lark:synthetic-private:1", todo.ID, "12", "今天能修好吗？")
				hidden := insertLinkedItem(s, "lark:synthetic-private:hidden", todo.ID, "12", "今天能修好吗？")
				in.mu.Lock()
				// Two passes, two reads each: admission allows, the signal read denies. The deny quarantines every
				// matching stored row, so the clean snapshot pass runs first and the live item pass afterwards.
				deny := assistantwire.InboxConfig{Visibility: visibilityTestConfig()}
				in.configQueue = []assistantwire.InboxConfig{{}, deny, {}, deny}
				in.mu.Unlock()

				// The snapshot copy carries no marker, so the hidden flag suppresses the tell while Take counts it once.
				pass := inboxread.Clone(*hidden)
				s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{&pass}), inboxRefMap(map[*record.InboxItem]bool{&pass: true}, &s.inbox))
				assertInboxSilent(t, s, f, todo.ID, "hidden snapshot")
				assertSignaled(t, pass.Agent, 1, "12", "hidden snapshot")

				// Production passes the live ledger item: the earlier deny quarantined it before Take, so it is
				// neither counted nor told and the marker stays on the item.
				s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
				assertInboxSilent(t, s, f, todo.ID, "live quarantined item")
				assertSignaled(t, it.Agent, 0, "", "live quarantined item")
				if !it.VisibilityExcluded {
					t.Fatal("the live item was not marked VisibilityExcluded")
				}
			case "agent-excluded":
				h := &inboxHub{Service: s, f: f, in: in}
				todo := agentTask(t, s, f)
				beforeSends := len(sentToAgent(f))
				for _, persistent := range []bool{false, true} {
					id := "lark:synthetic-private:agent-denied"
					if persistent {
						id += "-marker"
					}
					it := insertLinkedItem(s, id, todo.ID, "12", "SECRET-AGENT-COMMENT")
					if persistent {
						s.inbox.Hold()
						it.VisibilityExcluded = true
						s.inbox.Release()
					} else {
						h.setConfig(func(c *assistantwire.InboxConfig) { c.Visibility = visibilityTestConfig() })
					}
					s.inboxToAgent(ctx, superviseSignal{Todo: todo.ID, Kind: sigInbox, Key: "denied-agent",
						Inbox: &prompts.SuperviseInbox{Item: it.ID, Preview: "SECRET-AGENT-COMMENT"}})
					assertInboxSilent(t, s, f, todo.ID, fmt.Sprintf("denied Agent delivery persistent=%v", persistent))
				}
				if got := len(sentToAgent(f)) - beforeSends; got != 0 {
					t.Fatalf("denied Agent content was sent to the executor %d times", got)
				}
			}
		})
	}
}

// End to end through the AI twin's pass: a new Needs you message, the judge links it to the supervised task, and the
// task's supervisor hears of it; off, the same pass tells nobody.
func TestInboxSignalFromTheTwinsPass(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			ctx := context.Background()
			s, f := newQuietService(t)
			in := newFakeInbox() // before anything runs in the background that reads the hub
			f.inbox, in.svc = in, s
			h := &inboxHub{Service: s, f: f, in: in}
			mustDo(t, h.Service.inboxReady(ctx))
			if on {
				turnInboxSignalsOn(t, s)
			}
			todo := supervisedTodo(t, s, "修登录崩溃")
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
			model, _ := captureModel(t, `{"task_id":"`+todo.ID+`","evidence":"修登录崩溃"}`)
			in.setModel(model)
			it := actionItem("lark:f1:12", time.Now())
			it.Source, it.Title, it.Sender, it.Preview = "lark", "客户端发版群", "陈晓", "登录那个崩溃今天能修好吗？"
			h.Service.inbox.Hold()
			h.Service.inbox.look().Items()[it.ID] = it
			h.Service.inbox.Release()
			h.Service.handPass(ctx)
			h.Service.inbox.Hold()
			cleanSuggested := it.Agent != nil && it.Agent.TodoID == ""
			h.Service.inbox.Release()
			if !cleanSuggested {
				t.Fatalf("suggested judge link polluted TodoID: %+v", it.Agent)
			}
			if g, ok := pendingInbox(s, todo.ID); ok || len(f.notices()) != 0 {
				t.Fatalf("suggested judge link woke supervisor: %+v %v", g.Inbox, f.notices())
			}
			h.Service.inbox.Hold()
			it.Agent.TodoID = todo.ID
			h.Service.inbox.Release()
			s.superviseInbox(ctx, s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
			if !on {
				if g, ok := pendingInbox(s, todo.ID); ok {
					t.Fatalf("raised with the switch off: %+v", g.Inbox)
				}
				return
			}
			waitFor(t, "the message", func() bool {
				return strings.Contains(strings.Join(f.notices(), "\n"), "收件箱事件 lark:f1:12「客户端发版群」")
			})
		})
	}
}

// The setting is off until changed, and the apps read and change it with the other assistant settings.
func TestInboxSignalsSetting(t *testing.T) {
	s, _ := newQuietService(t)
	if code, out := inboxCall(t, s, "GET", "/api/v1/assistant", ""); code != http.StatusOK || out["inbox_signals"] != false {
		t.Fatalf("GET: %d %v", code, out["inbox_signals"])
	}
	if code, out := inboxCall(t, s, "PUT", "/api/v1/assistant", `{"inbox_signals":true}`); code != http.StatusOK || out["inbox_signals"] != true {
		t.Fatalf("PUT on: %d %v", code, out["inbox_signals"])
	}
	if !s.inboxSignalsOn(context.Background()) {
		t.Fatal("not on after the PUT")
	}
	if code, out := inboxCall(t, s, "PUT", "/api/v1/assistant", `{"agent_tasks":true}`); code != http.StatusOK || out["inbox_signals"] != true {
		t.Fatalf("another field's PUT changed it: %d %v", code, out["inbox_signals"])
	}
	if code, out := inboxCall(t, s, "PUT", "/api/v1/assistant", `{"inbox_signals":false}`); code != http.StatusOK || out["inbox_signals"] != false {
		t.Fatalf("PUT off: %d %v", code, out["inbox_signals"])
	}
}

func TestFollowContinuationsRespectsRejectedTombstone(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	turnInboxSignalsOn(t, e.s)
	prev := supervisedTodo(t, e.s, "Old rollout")
	next := supervisedTodo(t, e.s, "Next rollout")
	closeTodo(t, e.s, prev.ID)
	continuesTask(t, e.s, next.ID, prev.ID)
	it := linkedItem(e.s, "lark:cont:1", prev.ID, "1", "follow-up", 1)
	if _, err := st.TaskLinks().RejectInboxTaskLink(ctx, next.ID, "link-cont-rej", it.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	e.s.superviseInbox(ctx, e.s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
	if it.Agent.TodoID != prev.ID {
		t.Fatalf("continuation migrated past rejected tombstone to %q", it.Agent.TodoID)
	}
	if g, ok := pendingInbox(e.s, next.ID); ok || len(e.f.notices()) != 0 {
		t.Fatalf("continuation woke rejected target: %+v notices=%v", g.Inbox, e.f.notices())
	}
}
