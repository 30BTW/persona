package channel

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func absorbedSays(id, text string) proto.Item {
	it := userSays(id, text)
	it.Queued = true
	return it
}

var turnEnd = proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 500}}

func TestReadingMixed(t *testing.T) {
	digest := absorbedSays("supervise-3", "digest")
	digest.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
	picture := proto.Item{Role: "user", Kind: proto.KindImage, Queued: true}
	resume := userSays(AutoResumeClientIDPrefix+"1", "continue")
	for _, tc := range []struct {
		name  string
		run   Run
		items []proto.Item
		mixed bool
	}{
		{"alone", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, agentSays("done")}, false},
		{"the app mid-turn", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, absorbedSays("app-7", "x"), agentSays("done")}, true},
		{"typed at the computer mid-turn", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, absorbedSays("", "x"), agentSays("done")}, true},
		{"an older node tags nothing", Run{MsgIDs: []string{"a-1"}, Probe: "q"}, []proto.Item{userSays("", "q"), toolUse, toolResult, absorbedSays("", "x"), agentSays("done")}, false},
		{"a digest", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, digest, agentSays("done")}, false},
		{"its own picture", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, picture, agentSays("done")}, false},
		{"folded follow-up", Run{MsgIDs: []string{"a-1", "a-2"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, absorbedSays("a-2", "x"), agentSays("done")}, false},
		{"follow-up of the same place", Run{MsgIDs: []string{"a-1"}, RelatedIDs: []string{"a-2"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, absorbedSays("a-2", "x"), agentSays("done")}, false},
		{"folded around another place", Run{MsgIDs: []string{"a-1", "a-2"}}, []proto.Item{userSays("a-1", "q"), toolUse, toolResult, absorbedSays("b-1", "x"), absorbedSays("a-2", "y"), agentSays("done")}, true},
		{"another place after the answer", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), agentSays("done"), absorbedSays("app-7", "x"), agentSays("other")}, false},
		{"a turn of its own after", Run{MsgIDs: []string{"a-1"}}, []proto.Item{userSays("a-1", "q"), agentSays("done"), turnEnd, userSays("app-7", "x"), agentSays("other")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run.Started = t0
			rd, err := ReadTurn(t.Context(), &pagedSource{page: 3, items: numbered(tc.items...)}, &tc.run)
			if err != nil || !rd.Found || rd.Mixed != tc.mixed {
				t.Fatalf("mixed = %v, want %v (%+v, %v)", rd.Mixed, tc.mixed, rd, err)
			}
		})
	}
	// The run's own message was taken into a turn that began before its base: the reading goes back for what opened it.
	for _, tc := range []struct {
		name   string
		before []proto.Item
		mixed  bool
	}{
		{"opened by the app", []proto.Item{userSays("app-7", "x"), toolUse, toolResult}, true},
		{"opened by the app, a passing line last", []proto.Item{userSays("app-7", "x"), agentSays("Looking.")}, true},
		{"opened by a turn that ended", []proto.Item{userSays("app-7", "x"), agentSays("done"), turnEnd}, false},
		{"opened by a digest", []proto.Item{userSays("app-7", "x"), agentSays("done"), turnEnd, {Role: "user", Kind: proto.KindText, Text: "digest", Source: digest.Source}, toolUse, toolResult}, false},
		{"the app's turn, resumed", []proto.Item{userSays("app-7", "x"), toolUse, toolResult, turnEnd, resume, toolUse, toolResult}, true},
		{"nothing readable before", []proto.Item{toolUse, toolResult}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filler := slices.Repeat([]proto.Item{toolUse, toolResult}, openerWindow)
			for _, long := range []bool{false, true} {
				before := slices.Clone(tc.before)
				if long && len(before) > 1 && !hasTurnDuration(before) && !endsInWords(before) {
					before = append(before, filler...)
				}
				items := numberedAll(append(before, absorbedSays("a-1", "q"), toolUse, toolResult, agentSays("done")))
				src := &pagedSource{page: 50, items: items}
				r := &Run{MsgIDs: []string{"a-1"}, Base: len(before), Started: t0}
				rd, err := ReadTurn(t.Context(), src, r)
				if err != nil || !rd.Found {
					t.Fatalf("%+v, %v", rd, err)
				}
				if err := OpenedElsewhere(t.Context(), src, r, &rd); err != nil || rd.Mixed != tc.mixed {
					t.Fatalf("long=%v: mixed = %v, want %v (%v)", long, rd.Mixed, tc.mixed, err)
				}
			}
		})
	}
	// Not knowing is no permission to send: the read is tried again.
	src := &pagedSource{page: 50, items: numbered(userSays("app-7", "x"), toolUse, absorbedSays("a-1", "q"), agentSays("done"))}
	r := &Run{MsgIDs: []string{"a-1"}, Base: 2, Started: t0}
	rd, _ := ReadTurn(t.Context(), src, r)
	src.fail = errors.New("offline")
	if err := OpenedElsewhere(t.Context(), src, r, &rd); err == nil {
		t.Fatal("an unreadable opening was taken as clean")
	}
}

// A read that stops at the page limit has not seen what opened the turn: it is no proof that nobody else is in it.
func TestOpenerBeyondThePageLimitIsMixed(t *testing.T) {
	work := slices.Repeat([]proto.Item{toolUse, toolResult}, readPagesMost)
	for _, tc := range []struct {
		name  string
		page  int
		items []proto.Item
		mixed bool
	}{
		// The part that was read ends in a finished turn; the app's message comes after it, unread.
		{"a finished turn in the part read", 1, slices.Concat(work[:readPagesMost-2], []proto.Item{agentSays("done"), turnEnd, userSays("app-7", "x")}, work[:20]), true},
		{"nothing in the part read", 1, slices.Concat(work[:readPagesMost], []proto.Item{userSays("app-7", "x")}, work[:20]), true},
		{"the last page allowed reaches it", 1, slices.Concat([]proto.Item{userSays("a-0", "q"), agentSays("done"), turnEnd}, work[:readPagesMost-3]), false},
		{"larger pages reach it", 50, slices.Concat(work[:readPagesMost-2], []proto.Item{agentSays("done"), turnEnd}, work[:20]), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := numberedAll(append(slices.Clone(tc.items), absorbedSays("a-1", "q"), agentSays("both answers")))
			src := &pagedSource{page: tc.page, items: items}
			r := &Run{MsgIDs: []string{"a-1"}, Base: len(tc.items), Started: t0}
			rd, err := ReadTurn(t.Context(), src, r)
			if err != nil || !rd.Found || rd.Mixed {
				t.Fatalf("%+v, %v", rd, err)
			}
			if err := OpenedElsewhere(t.Context(), src, r, &rd); err != nil || rd.Mixed != tc.mixed {
				t.Fatalf("mixed = %v, want %v (%v)", rd.Mixed, tc.mixed, err)
			}
		})
	}
}

func numberedAll(items []proto.Item) []proto.Item {
	for i := range items {
		items[i].Seq, items[i].ID = i+1, "n"+strconv.Itoa(i+1)
	}
	return items
}

// Whatever order messages are absorbed in, one turn's words are held back exactly when somebody else's message is in it.
func TestMixedTurnProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kinds := rapid.SliceOfN(rapid.SampledFrom([]string{"own", "same", "other", "digest", "work"}), 1, 12).Draw(t, "kinds")
		r := &Run{Started: t0}
		var items []proto.Item
		others := 0
		for i, k := range append([]string{rapid.SampledFrom([]string{"own", "same", "other"}).Draw(t, "opener")}, kinds...) {
			id := k + "-" + strconv.Itoa(i)
			it := userSays(id, "text "+id)
			it.Queued = i > 0
			switch k {
			case "own":
				r.MsgIDs = append(r.MsgIDs, id)
			case "same":
				r.RelatedIDs = append(r.RelatedIDs, id)
			case "other":
				others++
			case "digest":
				it.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
			case "work":
				items = append(items, toolUse, toolResult)
				continue
			}
			items = append(items, it, toolUse, toolResult)
		}
		if len(r.MsgIDs) == 0 {
			t.Skip("no message of its own")
		}
		items = numberedAll(append(items, agentSays("last words"), turnEnd))
		r.Base = rapid.IntRange(0, slices.IndexFunc(items, func(it proto.Item) bool { return it.ClientMsgID == r.MsgIDs[0] })).Draw(t, "base")
		src := &pagedSource{page: rapid.IntRange(1, 9).Draw(t, "page"), items: items}
		rd, err := ReadTurn(context.Background(), src, r)
		if err != nil || !rd.Found || rd.Answer != "last words" {
			t.Fatalf("reading %+v, %v", rd, err)
		}
		if err := OpenedElsewhere(context.Background(), src, r, &rd); err != nil || rd.Mixed != (others > 0) {
			t.Fatalf("mixed = %v with %d messages from elsewhere (%v)", rd.Mixed, others, err)
		}
	})
}

func TestSameDestination(t *testing.T) {
	at := func(ch string, kv ...string) *Run {
		r := &Run{Channel: ch, Ext: map[string]string{}}
		for i := 0; i < len(kv); i += 2 {
			r.Ext[kv[i]] = kv[i+1]
		}
		return r
	}
	dm := func(chat, msg string) *Run {
		return at("x", "chat_id", chat, "chat_kind", "direct", "reply_scope", "message:"+msg)
	}
	for _, tc := range []struct {
		name string
		a, b *Run
		want bool
	}{
		{"one direct chat, a scope per message", dm("a", "1"), dm("a", "2"), true},
		{"two direct chats", dm("a", "1"), dm("b", "2"), false},
		{"two channels", at("x"), at("y"), false},
		{"a channel of one private chat", at("x"), at("x"), true},
		{"two threads of a group", at("x", "chat_id", "g", "chat_kind", "group", "reply_scope", "thread:1"), at("x", "chat_id", "g", "chat_kind", "group", "reply_scope", "thread:2"), false},
		{"one chat of unknown kind", at("x", "chat_id", "g", "reply_scope", "message:1"), at("x", "chat_id", "g", "reply_scope", "message:2"), true},
		{"only a display name", at("x", "chat", "Sam", "reply_scope", "message:1"), at("x", "chat", "Sam", "reply_scope", "message:2"), false},
	} {
		if got := tc.a.SameDestination(tc.b); got != tc.want || tc.b.SameDestination(tc.a) != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A receipt watch never asks for another turn, so a mixed turn it finds ends in the neutral line.
func TestReceiptOfAMixedTurnIsWithheld(t *testing.T) {
	src := &pagedSource{page: 50, items: numbered(userSays("a-1", "q"), toolUse, toolResult, absorbedSays("app-7", "x"), agentSays("both answers"), turnEnd)}
	r := Run{MsgIDs: []string{"a-1"}, Started: t0, ReceiptPending: true, Seen: true}
	res, err := ReadReceipt(t.Context(), src, r, Look{Now: t0, Exists: true, Online: true, Lang: i18n.Lang("en")}, Step{Do: Read})
	if err != nil || res == nil || !res.Withheld || res.Answer != i18n.T(i18n.Lang("en"), "assistant-channels_runs.mixed_unanswered") {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestOpenedElsewhereRejectsGenerationChange(t *testing.T) {
	src := &scriptedSource{pages: []scriptPage{
		{items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "start", ClientMsgID: "other"}}, moreAfter: false, toSeq: 1, history: "gen2"},
	}}
	rd := &Reading{Found: true, History: "gen1", openSeq: 2}
	if err := OpenedElsewhere(t.Context(), src, &Run{MsgIDs: []string{"m1"}}, rd); !errors.Is(err, ErrHistoryChanged) {
		t.Fatalf("err=%v, want ErrHistoryChanged", err)
	}
}
