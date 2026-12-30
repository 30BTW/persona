package cardbook

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func codexQuestion(id string) proto.Interaction {
	ix := question(id)
	ix.Agent, ix.ToolName, ix.ToolUseID, ix.CanCancel, ix.NativeQuestionIndices = "codex", "request_user_input_async", "call", true, []int{0}
	return ix
}

func putNative(t *testing.T, b *Book, ix proto.Interaction) *Card {
	t.Helper()
	if !ix.IsNativeCodexQuestion() {
		t.Fatalf("%s is no native question", ix.ID)
	}
	return b.Register(NewNodeDraft(ix, func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil }), nil).Card()
}

// A skip is saved while every card of the question is still there; when it cannot be saved they all stay.
func TestASkipIsSavedBeforeTheQuestionGoes(t *testing.T) {
	for _, fail := range []error{nil, errStore} {
		var b Book
		putNative(t, &b, codexQuestion("ix"))
		putNative(t, &b, codexQuestion("same call"))
		pending := 0
		store := &nativeStore{fail: fail, onSave: func() { pending = len(b.cards) }} // the lock is held here
		got := b.Answer(context.Background(), "ix", proto.Resolution{Cancel: true}, NewAnswerer("device", anyone), &sessionList{}, store)
		if pending != 2 {
			t.Fatalf("%d cards were pending as the skip was saved", pending)
		}
		if fail == nil && (got.Outcome() != AnswerSkipped || len(got.Older()) != 1 || len(b.Views()) != 0) {
			t.Fatalf("skipped: %v, %d older, %d left", got.Outcome(), len(got.Older()), len(b.Views()))
		}
		if fail != nil && (got.Outcome() != AnswerRefused || len(b.Views()) != 2) {
			t.Fatalf("a skip that was not saved: %v, %d left", got.Outcome(), len(b.Views()))
		}
	}
}

func TestAnEndThatIsNotSavedLeavesTheQuestion(t *testing.T) {
	var b Book
	c := putNative(t, &b, codexQuestion("ix"))
	if b.EndNative(c, codexq.Expired(), &nativeStore{fail: errStore}) || !b.IsCurrent(c) {
		t.Fatal("the question went without its record")
	}
	if !b.EndNative(c, codexq.Expired(), &nativeStore{}) || b.IsCurrent(c) {
		t.Fatal("the next pass did not end it")
	}
}

// What was decided about a card since its node asked it does not reach the node's answer: a repeat of the card is known by
// what the node asked.
func TestANodeAnswerGetsTheCardAsItWasAsked(t *testing.T) {
	var b Book
	var asked proto.Interaction
	c := b.Register(NewNodeDraft(permission("ix"), func(_ context.Context, _ *Card, listed proto.Interaction, _ proto.Resolution) error {
		asked = listed
		return nil
	}), nil).Card()
	b.NoteDecision(b.Interaction(c), proto.DecisionMoney)
	if got := answer(&b, "ix", allow(true)); got.Outcome() != AnswerTaken {
		t.Fatalf("answer: %v %v", got.Outcome(), got.Err())
	}
	if err := c.local(context.Background(), allow(true)); err != nil || asked.ID != "ix" || asked.DecisionClass.Valid() {
		t.Fatalf("the node's answer got %+v (%v)", asked, err)
	}
	if now := b.Interaction(c); !now.DecisionClass.Valid() {
		t.Fatal("the decision was not noted on the card")
	}
}

type nativeRestoreStub struct {
	rec *db.InteractionRecord
}

func (s nativeRestoreStub) Pending() (*db.InteractionRecord, bool, error) { return s.rec, true, nil }
func (s nativeRestoreStub) Skipped() (bool, error)                        { return false, nil }
func (s nativeRestoreStub) Native(*db.InteractionRecord) *Draft {
	return NewNodeDraft(s.rec.Interaction, func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil })
}
func (s nativeRestoreStub) Hook(*db.InteractionRecord) (*Draft, bool) { return nil, false }

// A restored native Codex question whose node clock ran ahead of the hub still ends when archived after restore.
func TestEndDepartedEndsRestoredCardWithNodeClockAhead(t *testing.T) {
	var b Book
	ix := codexQuestion("cxq_ahead")
	ix.CreatedAt = time.Now().UTC().Add(5 * time.Minute)
	restored, err := b.Restore(ix, nativeRestoreStub{rec: &db.InteractionRecord{Interaction: ix, Status: "pending"}}, Grace{})
	if err != nil || restored.Card() == nil {
		t.Fatalf("Restore = (%+v, %v)", restored, err)
	}
	archivedAt := time.Now().UTC().Add(time.Second)
	over := codexq.Weigh(ix.MachineID, b.Views(), func(machine, session string, _ ...string) (time.Time, bool) {
		return archivedAt, machine == ix.MachineID && session == ix.SessionID
	}, func(string, string) (proto.Session, bool) {
		return proto.Session{}, false
	}, func(proto.Session) bool { return false })
	if ended := b.EndDeparted(ix.MachineID, over, &nativeStore{}); len(ended) != 1 || len(b.Views()) != 0 {
		t.Fatalf("EndDeparted ended %d cards, %d left; want 1 ended and 0 left", len(ended), len(b.Views()))
	}
}

func TestEndDepartedNativeArchiveOnlyThroughKnownOccurrence(t *testing.T) {
	var b Book
	ix := codexQuestion("cxq_restored")
	restored, err := b.Restore(ix, nativeRestoreStub{rec: &db.InteractionRecord{Interaction: ix, Status: "pending"}}, Grace{})
	if err != nil || restored.Card() == nil {
		t.Fatalf("Restore = (%+v, %v)", restored, err)
	}
	later, unknown := codexQuestion("cxq_later"), codexQuestion("cxq_undated")
	later.CreatedAt, unknown.CreatedAt = ix.CreatedAt.Add(time.Nanosecond), time.Time{}
	newCard, undated := putNative(t, &b, later), putNative(t, &b, unknown)
	session := proto.CodexSessionID(ix.SessionID)
	list := NodeList{Machine: ix.MachineID, Evidence: true, ArchivedThrough: map[proto.CodexSessionID]time.Time{session: ix.CreatedAt}}
	end := func() []*Card {
		b.SyncListed(list, time.Now())
		return b.EndDeparted(ix.MachineID, codexq.Weighed{}, &nativeStore{})
	}
	if len(end()) != 0 {
		t.Fatal("a cutoff alone cannot confirm an archive")
	}
	list.ArchivedSessions = []proto.CodexSessionID{session}
	if ended := end(); len(ended) != 1 || ended[0] != restored.Card() || !b.IsCurrent(newCard) || !b.IsCurrent(undated) {
		t.Fatal("only the restored question at the cutoff should end")
	}
}

func TestEndDepartedNativeArchiveUsesLatestListingOnItsMachine(t *testing.T) {
	var b Book
	ix := codexQuestion("cxq_archived")
	card := putNative(t, &b, ix)
	other := codexQuestion("cxq_other")
	other.MachineID = "second"
	otherCard := putNative(t, &b, other)
	list := NodeList{Machine: ix.MachineID, Evidence: true, ArchivedSessions: []proto.CodexSessionID{proto.CodexSessionID(ix.SessionID)}}
	end := func(machine string) int { return len(b.EndDeparted(machine, codexq.Weighed{}, &nativeStore{})) }
	b.SyncListed(list, time.Now())
	if end(other.MachineID) != 0 || !b.IsCurrent(card) || !b.IsCurrent(otherCard) {
		t.Fatal("one machine's archive was applied to another machine's pass")
	}
	b.SyncListed(NodeList{Machine: ix.MachineID, Evidence: true}, time.Now())
	if end("") != 0 {
		t.Fatal("an older archive survived a newer listing without archive evidence")
	}
	list.Cards = map[string]proto.Interaction{ix.ID: ix}
	b.SyncListed(list, time.Now())
	if end("") != 0 {
		t.Fatal("the node still lists the question")
	}
	list.Cards = nil
	b.SyncListed(list, time.Now())
	answer := "a"
	list.Facts = []proto.CodexQuestionFact{{SessionID: proto.CodexSessionID(ix.SessionID), CallID: proto.CodexCallID(ix.ToolUseID), CreatedAt: ix.CreatedAt, Answer: &answer}}
	got := b.SyncListed(list, time.Now())
	if got.Settled[card].Status() != "resolved" || end("") != 0 {
		t.Fatal("a receipt must win even if saving it has to wait")
	}
	list.Facts = nil
	b.SyncListed(list, time.Now())
	if end(ix.MachineID) != 1 || b.IsCurrent(card) || !b.IsCurrent(otherCard) {
		t.Fatal("only the archived machine's unlisted question should end")
	}
}

// NoteDeliveryStopped clears an auto-delegated "looking" flag while leaving a supervisor-routed card untouched.
func TestNoteDeliveryStoppedClearsAutoDelegationOnly(t *testing.T) {
	var b Book
	auto := putNative(t, &b, codexQuestion("cxq_auto"))
	b.Delegate("cxq_auto")
	b.NoteDeliveryStopped(context.Background(), auto, proto.AnswerUnconfirmed, &nativeStore{})
	if v, ok := b.View("cxq_auto"); !ok || v.Display().Delegating {
		t.Fatalf("auto-delegated card stayed Delegating after delivery stopped: ok=%t delegating=%t", ok, v.Display().Delegating)
	}

	routedIx := codexQuestion("cxq_routed")
	routed := putNative(t, &b, routedIx)
	b.RouteAsk(routedIx, "todo_1", NewLadder("mac", []string{"mac"}, []string{"sup"}), time.Now())
	b.NoteDeliveryStopped(context.Background(), routed, proto.AnswerUnconfirmed, &nativeStore{})
	if v, ok := b.View("cxq_routed"); !ok || !v.Display().Delegating {
		t.Fatalf("routed card lost Delegating after delivery stopped: ok=%t delegating=%t", ok, v.Display().Delegating)
	}
}

// Dismissing an unconfirmed native Codex question drops its queued state and keeps the same occurrence from relisting.
func TestDismissNativeCodexQuestionClearsQueuedStateAndPreventsRelist(t *testing.T) {
	var b Book
	ix := codexQuestion("cxq_dismiss")
	ix.CanQueueAnswer = true
	c := putNative(t, &b, ix)
	pick := proto.Resolution{Answers: map[string]string{"Which?": "A"}}
	if got := b.Answer(context.Background(), ix.ID, pick, NewAnswerer("device", anyone), &sessionList{}, &nativeStore{}); got.Outcome() != AnswerQueued {
		t.Fatalf("initial answer = %v (%v), want AnswerQueued", got.Outcome(), got.Err())
	}
	b.NoteDeliveryStopped(context.Background(), c, proto.AnswerUnconfirmed, &nativeStore{})
	got := b.Answer(context.Background(), ix.ID, proto.Resolution{Dismiss: true}, NewAnswerer("device", anyone), &sessionList{}, &nativeStore{})
	if got.Outcome() != AnswerTaken || len(b.Views()) != 0 {
		t.Fatalf("dismiss = %v (%v), left=%d; want AnswerTaken and 0 left", got.Outcome(), got.Err(), len(b.Views()))
	}
	out := b.SyncListed(NodeList{
		Machine:  ix.MachineID,
		Evidence: true,
		Cards:    map[string]proto.Interaction{ix.ID: ix},
		Intent:   func(*db.InteractionRecord, proto.Interaction) (*db.CodexQuestionIntent, bool) { return nil, false },
		Answer:   func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil },
		KeepFor:  time.Hour,
		AskAgain: time.Minute,
	}, time.Now())
	if len(out.Added) != 0 || len(b.Views()) != 0 {
		t.Fatalf("dismissed occurrence relisted: added=%d views=%d", len(out.Added), len(b.Views()))
	}
}
