package channels

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const im = "examplechat"

// host is the assistant: every message goes into the conversation of its thread's name, and nothing watches its run.
type host struct {
	Host
	ctx   context.Context
	store Store

	mu   sync.Mutex
	sent []string // message ids, as they went into their conversations

	folded []Folded // with the last run started
}

func (h *host) ChannelStore() Store                                 { return h.store }
func (*host) Logf(string, ...any)                                   {}
func (*host) BotLang(context.Context) i18n.Lang                     { return i18n.En }
func (*host) Canonical(machine string) string                       { return machine }
func (h *host) RunCtx() context.Context                             { return h.ctx }
func (*host) LegacyRuns(context.Context) []*channel.Run             { return nil }
func (*host) Watch(*Turn)                                           {}
func (h *host) Follow(t *Turn, folded []Folded)                     { t.Watch(); h.folded = folded }
func (*host) DefaultTags() Tags                                     { return nil }
func (*host) Changed()                                              {}
func (*host) RepliesChanged()                                       {}
func (*host) SendNotice(_ context.Context, _, _, _, _ string) error { return nil }
func (*host) AdmittedChannel(context.Context, string) (channel.View, error) {
	return channel.View{ID: im, Kind: channel.KindIM, Capabilities: channel.Capabilities{Threads: true}}, nil
}

func (h *host) Execute(_ context.Context, r channelpace.Binding, d *Delivery) (*channel.Run, error) {
	m, _, err := d.Message()
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent = append(h.sent, m.ID)
	return &channel.Run{ID: im + "_" + m.ID, Channel: im, MachineID: "server", SessionID: "s-" + m.Thread, ReplyTo: m.ID,
		MsgIDs: []string{channel.ClientMsgID(im, m.ID)}, Started: time.Now()}, nil
}

func (h *host) went() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sent)
}

func admit(t *testing.T, b *Book, id, thread string) *Admission {
	t.Helper()
	a, err := b.Admit(t.Context(), im, channel.Message{ID: id, Text: id, Thread: thread}, "", 0)
	if err != nil || a == nil {
		t.Fatalf("admit %s: %v, %v", id, a, err)
	}
	return a
}

func admitMessage(t *testing.T, b *Book, m channel.Message) *Admission {
	t.Helper()
	a, err := b.Admit(t.Context(), im, m, "", 0)
	if err != nil || a == nil {
		t.Fatalf("admit %s: %v, %v", m.ID, a, err)
	}
	return a
}

// pinPreparedTurn records the turn checkpoint the delivery would otherwise prepare after admission.
func pinPreparedTurn(t *testing.T, b *Book, a *Admission, replyTo, chatID string) {
	t.Helper()
	ctx := t.Context()
	row, err := a.store.ChannelAdmission(ctx, a.seq)
	if err != nil {
		t.Fatal(err)
	}
	d := &Delivery{store: a.store, sequence: a.seq, key: a.reservation.Key(), row: row}
	turn, err := json.Marshal(prepared{Run: channel.Run{
		ReplyTo: replyTo,
		Ext:     map[string]string{"chat_id": chatID},
	}})
	if err != nil {
		t.Fatal(err)
	}
	key := a.reservation.Key()
	r := channelpace.NewBinding(im, string(key.Topic()), key.Generation(), 1, 0)
	if err := b.PinTurn(ctx, r, d, turn, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

// The first delivered message writes the root anchor. A topic opened on that message then inherits the root's
// conversation instead of starting a second one.
func TestTopicOpenedOnAnsweredMessageInheritsRootConversation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    channel.ChatKind
		chatID  string
		rootID  string
		rootThr string
	}{
		{name: "direct", kind: channel.ChatKindDirect, chatID: "dm", rootID: "dm-root", rootThr: "dm:dm-root"},
		{name: "group", kind: channel.ChatKindGroup, chatID: "group", rootID: "group-root", rootThr: "group:group-root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := &platformtest.ChannelStore{}
			h := &host{ctx: ctx, store: st}
			b := New(h, time.Now)
			view := channel.View{ID: im, Kind: channel.KindIM, Capabilities: channel.Capabilities{Threads: true}}
			mode := channel.ThreadModePerChatAndTopic
			idleHours := 1
			private, group := channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()
			if err := b.Update(ctx, view, NewChange(nil, nil).Threads(&mode, &idleHours).Policies(&private, &group, nil)); err != nil {
				t.Fatal(err)
			}

			root := channel.Message{ID: tc.rootID, Text: "root", ChatID: tc.chatID, ChatKind: tc.kind, Thread: tc.rootThr}
			rootAdmission := admitMessage(t, b, root)
			pinPreparedTurn(t, b, rootAdmission, tc.rootID, tc.chatID)
			rootAdmission.Deliver()

			topic := channel.Message{
				ID: "topic-reply", Text: "continue", ChatID: tc.chatID, ChatKind: tc.kind,
				TopicID: tc.rootID, Thread: tc.chatID + ":" + tc.rootID,
			}
			topicAdmission := admitMessage(t, b, topic)
			key := topicAdmission.reservation.Key()
			ref := channelpace.NewBinding(im, string(key.Topic()), key.Generation(), 1, time.Hour)
			_, session, ok := b.ThreadConversation(ref)
			if !ok || session != "s-"+tc.rootThr {
				t.Fatalf("topic binding = %q, ok=%v; want root session %q", session, ok, "s-"+tc.rootThr)
			}
		})
	}
}

// Messages of one place wait for each other in the order they were taken, whichever delivery runs first; a thread waits
// for no other.
func TestMessagesOfOnePlaceGoInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &host{ctx: t.Context(), store: &platformtest.ChannelStore{}}
		b := New(h, time.Now)
		first, second := admit(t, b, "first", ""), admit(t, b, "second", " ")
		topic := admit(t, b, "topic", "independent")
		go second.Deliver()
		go topic.Deliver()
		synctest.Wait()
		if got := h.went(); !slices.Equal(got, []string{"topic"}) {
			t.Fatalf("went in before the first message: %v, want the independent topic's alone", got)
		}
		go first.Deliver()
		synctest.Wait()
		if got := h.went(); !slices.Equal(got, []string{"topic", "first", "second"}) {
			t.Fatalf("order %v", got)
		}
	})
}

// lossyStore loses the connection on the first delivered write and on the read of its receipt after it: nobody is told
// whether it was committed.
type lossyStore struct {
	platformtest.ChannelStore
	commits bool
	lost    int
}

func (s *lossyStore) UpdateChannelAdmission(ctx context.Context, row db.ChannelAdmission, values map[string]any, expected map[string]int64) (bool, error) {
	if row.State != assistantwire.ChannelDelivered || row.MessageID != "lost" || s.lost > 0 {
		return s.ChannelStore.UpdateChannelAdmission(ctx, row, values, expected)
	}
	s.lost = 1
	if s.commits {
		if _, err := s.ChannelStore.UpdateChannelAdmission(ctx, row, values, expected); err != nil {
			return false, err
		}
	}
	return false, io.ErrUnexpectedEOF
}

func (s *lossyStore) ChannelAdmission(ctx context.Context, seq int64) (db.ChannelAdmission, error) {
	if s.lost == 1 {
		s.lost = 2
		return db.ChannelAdmission{}, io.ErrUnexpectedEOF
	}
	return s.ChannelStore.ChannelAdmission(ctx, seq)
}

// Whether or not a lost write was committed, the message goes in once, one run answers it and the message before it,
// and a run of another conversation is still followed.
func TestALostDeliveryWriteKeepsEveryAnswer(t *testing.T) {
	for _, commits := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			st := &lossyStore{commits: commits}
			h := &host{ctx: t.Context(), store: st}
			b := New(h, time.Now)
			admit(t, b, "older", "a").Deliver()
			admit(t, b, "elsewhere", "b").Deliver()
			older, _ := b.Turn(im + "_older")
			admit(t, b, "lost", "a").Deliver()
			if got := h.went(); st.lost != 2 || !slices.Equal(got, []string{"older", "elsewhere", "lost"}) {
				t.Fatalf("committed %v: %d losses, went in %v", commits, st.lost, got)
			}
			select {
			case <-older.Done():
			default:
				t.Fatalf("committed %v: the folded run is still followed", commits)
			}
			for _, now := range []*Book{b, New(h, time.Now)} { // in memory, and after a restart
				runs := now.Runs(im)
				i := slices.IndexFunc(runs, func(r channel.Run) bool { return r.ID == im+"_lost" })
				if len(runs) != 2 || i < 0 || len(runs[i].Folded) != 1 || runs[i].Folded[0].ReplyTo != "older" {
					t.Fatalf("committed %v: runs %+v", commits, runs)
				}
			}
			if _, live := b.Turn(im + "_elsewhere"); !live {
				t.Fatalf("committed %v: another conversation's run is not followed any more", commits)
			}
		})
	}
}

// revised is a store that says which revision of a setting it read, as the database does.
type revised struct{ platformtest.ChannelStore }

func (s *revised) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	revs, err := s.SettingsWithRevisions(ctx, map[string]any{key: out})
	return revs[key], revs[key] > 0, err
}

// A lost write of the very first state can leave no row. A missing row after an existing revision cannot prove that the
// write was rolled back, and neither can a failed read.
func TestSettlementWithoutAStoredState(t *testing.T) {
	st := &revised{}
	b := New(&host{ctx: t.Context(), store: st}, time.Now)
	b.Runs("") // read once, as before any write
	b.settlement, b.stLoaded = &settlement{before: 1}, false
	if b.settleLocked(t.Context()) || b.settlement == nil || b.stLoaded {
		t.Fatal("a missing row after a stored one was taken for a rollback")
	}
	b.settlement = &settlement{before: 0}
	st.FailSettings(errors.New("database unavailable"))
	if b.settleLocked(t.Context()) || b.settlement == nil || b.stLoaded {
		t.Fatal("a failed read was taken for a rollback")
	}
	st.FailSettings(nil)
	if !b.settleLocked(t.Context()) || b.settlement != nil || !b.stLoaded || len(b.st.Runs)+len(b.st.ChannelAnchor) != 0 {
		t.Fatalf("the first write's rollback was not recovered: %+v", b.st)
	}
	admit(t, b, "after-rollback", "topic")
}

// answers is one message's way to the hub: resolve gets the answer as it goes out.
type answers struct {
	channelpace.AskPort
	raised  time.Time // when the card waiting at the hub was
	resolve func(proto.Resolution) error
}

func (a answers) PendingIDs(context.Context) map[string]time.Time {
	return map[string]time.Time{"ix": a.raised}
}
func (answers) PutAwayIDs() map[string]bool       { return map[string]bool{} }
func (answers) BotLang(context.Context) i18n.Lang { return i18n.En }
func (a answers) ResolveAt(_ context.Context, _, _ string, r proto.Resolution, _ string, _ *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	return assistantwire.InteractionResolveReceipt{}, a.resolve(r)
}

// While an answer goes out, unlocked, another message can take its last step back (-race): each sends what it says.
func TestAnAnswerGoingOutIsItsOwn(t *testing.T) {
	st := &platformtest.ChannelStore{}
	ask := channel.NewAsk(im, proto.Interaction{ID: "ix", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "City?"}, {Question: "Day?"}}}, time.Now())
	ask.Step, ask.Answers = 1, map[string]string{"City?": "Paris"}
	if err := st.PutSetting(t.Context(), StateKey, state{Asks: []*channel.Ask{ask}}); err != nil {
		t.Fatal(err)
	}
	b := New(&host{ctx: t.Context(), store: st}, time.Now)
	say := func(text string, wantErr bool, resolve func(proto.Resolution) error) {
		answered, err := b.Answer(t.Context(), answers{resolve: resolve}, channelpace.NewBinding(im, "", 0, 0, 0), nil,
			channel.Message{ID: text, Text: text}, text, "", func(string) {})
		if !answered || (err != nil) != wantErr {
			t.Errorf("%s: answered %v, %v", text, answered, err)
		}
	}
	proceed, done := make(chan struct{}), make(chan struct{})
	var first, second []byte
	go func() {
		defer close(done)
		say("Monday", true, func(r proto.Resolution) error {
			first, _ = json.Marshal(r.Answers)
			<-proceed
			return errors.New("network down")
		})
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) { // sleep-ok: polls a deadline loop, so nothing but the lock orders the two
		b.mu.Lock()
		out := len(b.st.Asks) == 1 && b.st.Asks[0].Step == 2
		b.mu.Unlock()
		if out {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the last answer was not taken")
		}
	}
	say("Tuesday", false, func(r proto.Resolution) (err error) { second, err = json.Marshal(r.Answers); return err })
	close(proceed)
	<-done
	if string(first) != `{"City?":"Paris","Day?":"Monday"}` || string(second) != `{"City?":"Paris","Day?":"Tuesday"}` {
		t.Fatalf("sent %s, then %s", first, second)
	}
	if n := b.Waiting(im).Asks; n != 0 {
		t.Fatalf("%d asks still wait after the second answer", n)
	}
}

// A card asked again under the same id while its first answer goes out keeps its ask and the mark that it ended.
func TestAnAnswerLeavesTheCardAskedAgain(t *testing.T) {
	st := &platformtest.ChannelStore{}
	at := time.Now()
	card := proto.Interaction{ID: "ix", Kind: proto.IxPermission, CreatedAt: at}
	again := card
	again.CreatedAt = at.Add(time.Second)
	if err := st.PutSetting(t.Context(), StateKey, state{Asks: []*channel.Ask{channel.NewAsk(im, card, at)}}); err != nil {
		t.Fatal(err)
	}
	b := New(&host{ctx: t.Context(), store: st}, time.Now)
	_, err := b.Answer(t.Context(), answers{raised: at, resolve: func(proto.Resolution) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.st.Asks = append(b.st.Asks, channel.NewAsk(im, again, at))
		b.marks.NoteEnded(channel.NewAsk(im, again, at), at)
		return nil
	}}, channelpace.NewBinding(im, "", 0, 0, 0), nil, channel.Message{ID: "m", Text: "yes"}, "yes", "", func(string) {})
	ended := b.marks.EndedAsks(im, at)
	if err != nil || len(b.st.Asks) != 1 || !b.st.Asks[0].CreatedAt.Equal(again.CreatedAt) || len(ended) != 1 || !ended[0].CreatedAt.Equal(again.CreatedAt) {
		t.Fatalf("asks %+v, ended %+v, err %v", b.st.Asks, ended, err)
	}
}

// A card on its way out while its run is folded still belongs to it: it can be closed, also when its message is recalled.
func TestACardPostedWhileItsRunIsFoldedIsKept(t *testing.T) {
	h := &host{ctx: t.Context(), store: &platformtest.ChannelStore{}}
	b := New(h, time.Now)
	run := func(id string) *channel.Run {
		return &channel.Run{ID: id, Channel: im, MachineID: "server", SessionID: "s", ReplyTo: id, MsgIDs: []string{id}, Ext: map[string]string{"chat": "c"}, Started: time.Now()}
	}
	b.Start(run("first"), nil)
	turn, _ := b.Turn("first")
	release, _ := turn.TryProgress()
	posting := turn.Run() // what the sink is given
	b.Start(run("second"), nil)
	b.SetExt(&posting, "card", "om_card")
	release()
	if len(h.folded) != 1 || !h.folded[0].Stop() || h.folded[0].Run().Ext["card"] != "om_card" {
		t.Fatalf("folded %+v", h.folded)
	}
	if later, _ := b.Run("second"); len(later.Folded) != 1 || later.Folded[0].Ext["card"] != "om_card" {
		t.Fatalf("the later run's folded messages: %+v", later.Folded)
	}
	if len(b.folding) != 0 {
		t.Fatalf("still kept after its progress stopped: %v", b.folding)
	}
}

// A stop found for a run acts on that run and its progress alone, not on what took their place under the same id.
func TestAStopActsOnlyOnTheRunItWasFoundFor(t *testing.T) {
	for name, replace := range map[string]func(*Book){
		"":                 func(*Book) {},
		"another run":      func(b *Book) { r := *b.st.Runs[0]; b.st.Runs[0] = &r },
		"another progress": func(b *Book) { b.live["first"] = newLive() },
	} {
		b := New(&host{ctx: t.Context(), store: &platformtest.ChannelStore{}}, time.Now)
		b.Start(&channel.Run{ID: "first", Channel: im, MachineID: "server", SessionID: "s", MsgIDs: []string{"first"}, Started: time.Now()}, nil)
		stop := b.Interruptible(func(r *channel.Run) bool { return r.ID == "first" })
		replace(b)
		stopped := false
		stop(proto.Session{SessionID: "s"}, func(string) string { stopped = true; return "om_card" })
		if stopped != (name == "") {
			t.Errorf("%q took its place: stopped=%v", name, stopped)
		}
	}
}

// supervising is the assistant while a conversation supervises work.
type supervising struct{ open bool }

func (*supervising) PluginView(_ context.Context, id string) (channel.View, bool, error) {
	return channel.View{ID: id, Capabilities: channel.Capabilities{MaxText: 1000}}, true, nil
}
func (s *supervising) WorkPending(context.Context, string) bool { return s.open }

// The receipt of a request whose work goes on outlives the manager, is settled once when the work is over, and goes with
// its channel.
func TestAWorkReceiptIsKeptUntilItsWorkIsOver(t *testing.T) {
	h := &host{ctx: t.Context(), store: &platformtest.ChannelStore{}}
	work := &supervising{open: true}
	var settled []any
	call := func(_ context.Context, method string, params, out any) error {
		if res, ok := out.(*channel.SendResult); ok {
			res.WorkReceipt = "receipt"
			return nil
		}
		settled = append(settled, params)
		return nil
	}
	answer := func(b *Book, ref string) {
		t.Helper()
		b.Report() // reads the state
		if err := b.SendPieces(t.Context(), work, call, im, channel.SendParams{Ref: ref, Text: "On it.", Kind: channel.OutAnswer, ReplyTo: ref},
			"s", proto.ToneCardRef{}, func(_ channel.View, text string) (string, []channel.Blob, []channel.Blob) { return text, nil, nil }, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	answer(New(h, time.Now), "m1")

	b := New(h, time.Now) // the next manager
	b.Report()
	b.SettleWork(t.Context(), work, call)
	if len(settled) != 0 {
		t.Fatalf("settled while the work goes on: %v", settled)
	}
	work.open = false
	b.SettleWork(t.Context(), work, call)
	b.SettleWork(t.Context(), work, call)
	if len(settled) != 1 {
		t.Fatalf("settled %d times, want once: %v", len(settled), settled)
	}

	work.open = true
	answer(b, "m2")
	if err := b.Unbound(im); err != nil {
		t.Fatal(err)
	}
	work.open = false
	New(h, time.Now).SettleWork(t.Context(), work, call)
	b.SettleWork(t.Context(), work, call)
	if len(settled) != 1 {
		t.Fatalf("an unbound channel was still told: %v", settled)
	}
}

func TestReceiptDeadlineRetriesAreThrottledAndBounded(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	b := New(&host{ctx: t.Context(), store: &platformtest.ChannelStore{}}, func() time.Time { return now })
	r := &channel.Run{ID: im + "_r1", Channel: im, MachineID: "box", SessionID: "s1", MsgIDs: []string{"m1"}, Started: now.Add(-channel.RunMost - time.Second), ReceiptPending: true}
	b.st.Runs = []*channel.Run{r}
	turn := b.turnOf(r)
	if !turn.Watch() {
		t.Fatal("expected watch")
	}
	if !turn.ReceiptDue(true, now) {
		t.Fatal("first deadline look must run immediately")
	}
	if !turn.RetryReceiptDeadline(2) {
		t.Fatal("first retry should be allowed")
	}
	if turn.ReceiptDue(true, now.Add(time.Second)) {
		t.Fatal("deadline retry must be throttled by lookEvery")
	}
	if !turn.ReceiptDue(true, now.Add(lookEvery)) {
		t.Fatal("deadline retry should run after lookEvery")
	}
	if !turn.RetryReceiptDeadline(2) {
		t.Fatal("second retry should be allowed")
	}
	if turn.RetryReceiptDeadline(2) {
		t.Fatal("retry budget must be exhausted after 2 attempts")
	}
}
