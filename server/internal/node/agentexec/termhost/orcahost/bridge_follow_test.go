package orcahost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const openedID = "persona_open"

// watchLocal is the node of a bridge whose hub has every chat open, until it is gone.
type watchLocal struct {
	BridgeLocal
	gone atomic.Bool
}

func (l *watchLocal) Watched(string) bool                  { return !l.gone.Load() }
func (*watchLocal) StartPrefix() string                    { return "persona-" }
func (*watchLocal) Images([]proto.Image) ([]string, error) { return nil, nil }

// toNode is the bridge's connection as far as its pushes go.
type toNode struct {
	mu     sync.Mutex
	rest   []byte
	pushes []itemsPush
	came   chan struct{}
}

func (n *toNode) Write(b []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rest = append(n.rest, b...)
	for {
		line, rest, whole := bytes.Cut(n.rest, []byte("\n"))
		if !whole {
			return len(b), nil
		}
		n.rest = rest
		var m struct {
			Event  string    `json:"event"`
			Params itemsPush `json:"params"`
		}
		if err := json.Unmarshal(line, &m); err != nil || m.Event != "session.items" {
			continue
		}
		n.pushes = append(n.pushes, m.Params)
		select {
		case n.came <- struct{}{}:
		default:
		}
	}
}

func (n *toNode) take() []itemsPush {
	n.mu.Lock()
	defer n.mu.Unlock()
	got := n.pushes
	n.pushes = nil
	return got
}

// openedChat is a chat somebody has open, and the app that shows it: it opened the chat when it was opened here.
type openedChat struct {
	*pagedChat
	node  *toNode
	local *watchLocal
	o     *openChat
	now   time.Time
	app   openApp
	from  int // where the last push ended
}

// watchedChat is a paged chat the bridge lists, with the node it pushes to.
func watchedChat(t *testing.T) *openedChat {
	c := &openedChat{pagedChat: newPagedChat(t), node: &toNode{came: make(chan struct{}, 1)}, local: &watchLocal{}, now: time.Unix(1_800_000_000, 0)}
	c.b.local, c.b.peer, c.b.now = c.local, rpc.New("o", c.node), func() time.Time { return c.now }
	c.b.orcaOf = map[string]string{openedID: pagedID}
	return c
}

// opens has an app read the chat's newest page and the hub watch it from there.
func (c *openedChat) opens(p orcaWatchParams) {
	c.Helper()
	page := c.page(`{"turns":2}`)
	c.app = openApp{}
	c.app.take(page)
	c.o = c.b.opened(c.Context(), openedID, p, func() {})
	c.from = int(c.o.at)
}

// look lets a second pass and looks at the chat. Every push goes on from the one before, and the app takes it.
func (c *openedChat) look() (pushes []itemsPush, pause time.Duration) {
	c.Helper()
	c.now = c.now.Add(time.Second)
	pause = c.b.look(c.Context(), c.o, c.now)
	pushes = c.node.take()
	for _, p := range pushes {
		if p.SessionID != openedID || p.History != c.o.history || p.FromSeq == nil || *p.FromSeq != c.from || p.ToSeq < c.from ||
			p.CommittedToSeq == nil || *p.CommittedToSeq != p.ToSeq || p.Items == nil {
			c.Fatalf("a push after %d of %s: %+v", c.from, c.o.history, p)
		}
		c.from = p.ToSeq
		c.app.catchUp(p.itemsPage)
	}
	return pushes, pause
}

// showsAsOpenedNow: the app shows what an app shows that opens the chat now.
func (c *openedChat) showsAsOpenedNow(what string) {
	c.Helper()
	same(c.T, what, c.app.shows(), c.page(`{"turns":1000}`).Items)
}

func idsOf(pushes ...itemsPush) []string {
	ids := []string{}
	for _, p := range pushes {
		for _, it := range p.Items {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

// What happens in a chat goes to who has it open: new rows, and rows written again in their place. A look at a chat in
// which nothing happened costs one call and says nothing. In the end it shows what opening it again shows.
func TestAnOpenChatIsToldWhatHappens(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Run the tests"))
	c.opens(orcaWatchParams{})
	if pushes, _ := c.look(); len(pushes) != 0 || c.fake.Count("agentSession.history") > 4 {
		t.Fatalf("nothing happened: %+v", pushes)
	}
	run := func(state string, more ...body) body {
		return called("c1", "shell", `{"command":"go test ./..."}`, state, more...)
	}
	for _, step := range []struct {
		what  string
		write func()
		want  []string
	}{
		{"a call begins", func() { c.j.Write("tool:c1", run("running")) }, []string{"2#0"}},
		{"nothing", func() {}, nil},
		{"others go on while it runs", func() {
			c.j.Write("a1", said("assistant", "The tests"))
			c.j.Write("tool:c2", called("c2", "shell", `{"command":"git status"}`, "completed", ended("clean", 0)))
		}, []string{"3#0", "4#0", "4#1"}},
		{"a reply grows", func() { c.j.Write("a1", said("assistant", "The tests run.")) }, []string{"3#0"}},
		{"the call ends, long after it began", func() { c.j.Write("tool:c1", run("completed", ended("ok", 0))) }, []string{"2#1"}},
		{"Orca writes finished rows again", func() {
			c.j.Write("a1", said("assistant", "The tests run."))
			c.j.Write("tool:c1", run("completed", ended("ok", 0)))
		}, []string{}},
		{"Orca keeps its books", func() { c.j.Pass(3) }, []string{}},
		{"the next question", func() { c.j.Write("u2", said("user", "And the linter?")) }, []string{"12#0"}},
	} {
		step.write()
		pushes, _ := c.look()
		if step.want == nil && len(pushes) == 0 {
			continue
		}
		if got := idsOf(pushes...); len(pushes) != 1 || !slices.Equal(got, step.want) || pushes[0].MoreAfter || pushes[0].BatchMore {
			t.Fatalf("%s: %+v brings %v, want %v", step.what, pushes, got, step.want)
		}
		c.showsAsOpenedNow(step.what)
	}
	if last := c.page(`{"after_seq":%d}`, c.from); len(last.Items) != 0 || last.ToSeq != c.from {
		t.Fatalf("the app asks what it missed: %+v", last)
	}
}

// Orca moves a message's row to where the agent got it. Whoever has the chat open sees the message once, whatever becomes
// of it.
func TestAMessageShowsOnceWhileOrcaMovesIt(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("a0", said("assistant", "Hello."))
	c.opens(orcaWatchParams{})
	step := func(what string, act func(string) int, message string, want ...string) {
		t.Helper()
		act(message)
		if pushes, _ := c.look(); len(pushes) != 1 || !slices.Equal(idsOf(pushes...), want) {
			t.Fatalf("%s: %+v, want %v", what, pushes, want)
		}
		c.showsAsOpenedNow(what)
	}
	send := func(message string) int { return c.j.Submit(message, said("user", "Message "+message)) }
	step("Orca holds the message", send, "m1")
	step("the agent gets it", c.j.HandOver, "m1", "orca-msg-bTE#0")
	step("and answers", func(string) int { return c.j.Write("a1", said("assistant", "Yes?")) }, "", "4#0")
	step("the turn ends", c.j.Accept, "m1")
	step("one more while the agent starts", send, "m2")
	step("the agent fails to start", c.j.Reject, "m2", "orca-msg-bTI#0")
}

// A single answer can be handed over twice before acceptance (#48621). Both positions can reach an open chat.
func TestOrcaAsyncQuestionReplyMovesAgain(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("question", asyncMessage("How to travel?"))
	c.opens(orcaWatchParams{})
	const quote = "> How to travel?\n\nTrain"
	c.j.Submit("answer", said("user", quote))
	c.j.HandOver("answer")
	c.look()
	first := c.page(`{"turns":2}`)
	if len(first.Items) != 2 || first.Items[1].Text != quote {
		t.Fatalf("answer missing at first handover: %v", kindsOf(first.Items))
	}
	c.j.HandOver("answer")
	c.look()
	c.showsAsOpenedNow("second handover")
	c.j.Accept("answer")
	c.j.Write("work", called("timetable", "shell", `{"command":"date"}`, "running"))
	c.j.Write("reply", said("assistant", "There is a morning train."))
	c.look()
	c.showsAsOpenedNow("work and reply")
	got := c.app.shows()
	if len(got) != 4 || got[1].Seq != 4 || got[1].ID != first.Items[1].ID || got[1].Text != quote ||
		got[2].Kind != proto.KindToolUse || got[3].Text != "There is a morning train." {
		t.Fatalf("live chat: %v", kindsOf(got))
	}
	var reconnect openApp
	reconnect.take(first)
	replay := c.page(`{"after_seq":%d}`, first.ToSeq)
	reconnect.catchUp(replay)
	reconnect.catchUp(replay)
	same(t, "reconnect and replay", reconnect.shows(), got)

	c.j.Submit("another", said("user", quote))
	c.j.HandOver("another")
	c.look()
	c.showsAsOpenedNow("an independent answer with the same words")
	if items := c.app.shows(); len(items) != 5 || items[4].Text != quote || items[4].ID == got[1].ID {
		t.Fatalf("independent answers: %v", kindsOf(items))
	}
}

// While a reply is written, the line that asks for a page is words until it is whole. An app that has those words, from a
// push or from the page it opened the chat with, does not keep them beside the page: they are taken back.
func TestTheHalfOfAPagesLineIsTakenBack(t *testing.T) {
	const half = `::orca-visual{file="lat`
	for _, opened := range []string{"before", "meanwhile"} {
		c := watchedChat(t)
		c.j.Write("u1", said("user", "Which region is slow?"))
		if opened == "before" {
			c.opens(orcaWatchParams{})
		}
		c.j.Write("a1", replyOf(half))
		if opened == "meanwhile" {
			c.opens(orcaWatchParams{})
		} else {
			c.look()
		}
		if got := kindsOf(c.app.shows()); !slices.Equal(got, []string{"1#0 text Which region is slow?", "2#0 text " + half}) {
			t.Fatalf("opened %s: half of the line shows %q", opened, got)
		}
		c.j.Write("a1", replyOf(latencyLine))
		c.look()
		if got := kindsOf(c.app.shows()); !slices.Equal(got, []string{"1#0 text Which region is slow?", "2#1 visualization latency.html Latency by region"}) {
			t.Fatalf("opened %s: the page shows %q", opened, got)
		}
		c.showsAsOpenedNow("opened " + opened)
		if page := c.page(`{"turns":2}`); len(page.Items) != 2 {
			t.Fatalf("an app that opens the chat now is told of the words: %q", kindsOf(page.Items))
		}
		c.j.Write("a1", replyOf(latencyLine, "Europe is slow."))
		c.look()
		c.showsAsOpenedNow("the reply goes on")
	}
}

// A bot with nothing to say answers NO_REPLY, and Orca may write its first letters before the rest. An app that has those
// has the quiet line in their place once the marker is whole.
func TestTheStartOfAQuietReplyIsReplaced(t *testing.T) {
	for _, opened := range []string{"before", "meanwhile"} {
		c := watchedChat(t)
		c.j.Write("u1", said("user", "Anything new?"))
		if opened == "before" {
			c.opens(orcaWatchParams{})
		}
		c.j.Write("a1", replyOf("NO"))
		if opened == "meanwhile" {
			c.opens(orcaWatchParams{})
		} else {
			c.look()
		}
		if got := kindsOf(c.app.shows()); !slices.Equal(got, []string{"1#0 text Anything new?", "2#0 text NO"}) {
			t.Fatalf("opened %s: the first letters show %q", opened, got)
		}
		c.j.Write("a1", replyOf("NO_REPLY"))
		c.look()
		if got := c.app.shows(); len(got) != 2 || got[1].ID != "2#0" || !got[1].CodexHeartbeatQuiet || strings.Contains(got[1].Text, "NO") {
			t.Fatalf("opened %s: the quiet reply shows %+v", opened, got)
		}
		c.showsAsOpenedNow("opened " + opened)
	}
}

// A message that waited in the chat's queue stays in its row's list while Orca holds it. The look that sends it to the apps
// takes it off the list, and has the row read at once.
func TestAWaitingMessageGoesFromTheListIntoTheChat(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("a1", said("assistant", "What next?"))
	c.opens(orcaWatchParams{})
	q := &orcaQueue{journal: true, rows: []orcaQueued{{id: "m1", text: "Move the port"}}}
	c.b.queues[pagedID] = q
	c.j.Submit("m1", said("user", "Move the port"))
	if pushes, _ := c.look(); len(idsOf(pushes...)) != 0 || len(q.rows) != 1 || !q.rows[0].taken || len(c.b.wake) != 0 {
		t.Fatalf("while Orca holds it: pushed %v, listed %+v, the row asked for %d times", idsOf(pushes...), q.rows, len(c.b.wake))
	}
	c.j.HandOver("m1")
	if pushes, _ := c.look(); len(idsOf(pushes...)) != 1 || len(q.rows) != 0 || len(c.b.wake) != 1 {
		t.Fatalf("the agent has it: pushed %v, listed %+v, the row asked for %d times", idsOf(pushes...), q.rows, len(c.b.wake))
	}
	c.showsAsOpenedNow("the message went in")
}

// A push after a rewind or a cleared context names the new history and holds nothing: every app reads the chat anew then.
// What happens next goes on from there.
func TestARewoundChatIsReadAnew(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "One"))
	c.j.Write("a1", said("assistant", "Two"))
	c.opens(orcaWatchParams{})
	c.j.Write("u2", said("user", "Three"))
	c.look()
	c.j.Rewind("u2", "ep-2")
	c.b.look(t.Context(), c.o, c.now)
	pushes := c.node.take()
	if len(pushes) != 1 || pushes[0].History != "orca:ep-2.items4" || len(pushes[0].Items) != 0 || pushes[0].FromSeq == nil || *pushes[0].FromSeq != 2 || pushes[0].ToSeq != 2 {
		t.Fatalf("the rewind: %+v", pushes)
	}
	c.app, c.from = openApp{}, 2
	c.app.take(c.page(`{"turns":2}`))
	c.j.Write("u3", said("user", "Three, better"))
	if pushes, _ := c.look(); !slices.Equal(idsOf(pushes...), []string{"3#0"}) {
		t.Fatalf("after it: %+v", pushes)
	}
	c.showsAsOpenedNow("after it")
}

// The hub asks for a chat from where it was told of it last. It gets what happened since; a place in another history, or
// past the chat's end, is no place, and the apps read the chat anew.
func TestAWatchGoesOnFromWhereTheHubWas(t *testing.T) {
	for _, tc := range []struct {
		name    string
		p       orcaWatchParams
		want    []string
		history string // what the apps are told is another chat's record now
	}{
		{"from there, with what is around it", orcaWatchParams{SinceSeq: 1, History: "orca:ep-1.items4"}, []string{"1#0", "2#0", "3#0"}, ""},
		{"a hub that does not say which history", orcaWatchParams{SinceSeq: 2}, []string{"1#0", "2#0", "3#0"}, ""},
		{"nothing since", orcaWatchParams{SinceSeq: 3, History: "orca:ep-1.items4"}, []string{}, ""},
		{"nothing before", orcaWatchParams{}, []string{}, ""},
		{"nothing before, of this history", orcaWatchParams{History: "orca:ep-1.items4"}, []string{}, ""},
		{"rewound since", orcaWatchParams{SinceSeq: 2, History: "orca:ep-0.items4"}, []string{}, "orca:ep-1.items4"},
		{"old position-based message ids", orcaWatchParams{SinceSeq: 2, History: "orca:ep-1.items3"}, []string{}, "orca:ep-1.items4"},
		{"pages from before itemsVersion", orcaWatchParams{SinceSeq: 2, History: "orca:ep-1"}, []string{}, "orca:ep-1.items4"},
		{"a transcript before", orcaWatchParams{History: "123-abc-0"}, []string{}, "orca:ep-1.items4"},
		{"past the end", orcaWatchParams{SinceSeq: 9}, []string{}, "orca:ep-1.items4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := watchedChat(t)
			for i, text := range []string{"One", "Two", "Three"} {
				c.j.Write(fmt.Sprintf("a%d", i), said("assistant", text))
			}
			c.o = c.b.opened(t.Context(), openedID, tc.p, func() {})
			c.b.look(t.Context(), c.o, c.now)
			pushes := c.node.take()
			if got := idsOf(pushes...); !slices.Equal(got, tc.want) || (tc.history != "" || len(tc.want) > 0) != (len(pushes) == 1) ||
				len(got) > 0 && *pushes[0].FromSeq != tc.p.SinceSeq {
				t.Fatalf("pushes %+v, want %v", pushes, tc.want)
			}
			if tc.history != "" && (pushes[0].History != tc.history || pushes[0].ToSeq != 3) {
				t.Fatalf("pushes %+v, want the history %s", pushes, tc.history)
			}
			c.j.Write("a3", said("assistant", "Four"))
			c.b.look(t.Context(), c.o, c.now)
			if pushes = c.node.take(); !slices.Equal(idsOf(pushes...), []string{"4#0"}) || *pushes[0].FromSeq != 3 {
				t.Fatalf("what follows: %+v", pushes)
			}
		})
	}
}

// A chat somebody opens before the bridge lists it, or while Orca cannot be read, comes whole once it can, if it is as
// short as a new one. Of a longer one only what follows is pushed: an app opens that one at its end.
func TestAChatOpenedBeforeItCanBeRead(t *testing.T) {
	for _, tc := range []struct {
		rows int
		want int
	}{{2, 2}, {afterItems + 1, 0}} {
		c := watchedChat(t)
		c.b.orcaOf = map[string]string{}
		c.o = c.b.opened(t.Context(), openedID, orcaWatchParams{}, func() {})
		if pause := c.b.look(t.Context(), c.o, c.now); pause != followAsleep || c.fake.Count("agentSession.history") != 0 {
			t.Fatalf("a chat nobody knows: looked at again after %s", pause)
		}
		for i := range tc.rows {
			c.j.Write(fmt.Sprintf("a%d", i), said("assistant", "Words"))
		}
		c.b.orcaOf = map[string]string{openedID: pagedID}
		c.b.noteRows([]*orcawire.SessionRow{{SessionID: openedID, Rev: 5, Status: proto.StatusWorking}})
		select {
		case <-c.o.nudged:
		default:
			t.Fatal("the refresh that lists the chat does not have it looked at")
		}
		c.b.look(t.Context(), c.o, c.now)
		if got := idsOf(c.node.take()...); len(got) != tc.want {
			t.Fatalf("a chat of %d rows comes with %d items, want %d", tc.rows, len(got), tc.want)
		}
		c.j.Write("next", said("assistant", "More"))
		c.b.look(t.Context(), c.o, c.now)
		if pushes := c.node.take(); len(idsOf(pushes...)) != 1 || *pushes[0].FromSeq != tc.rows {
			t.Fatalf("what follows in a chat of %d rows: %+v", tc.rows, pushes)
		}
	}
}

// When Orca has forgotten what happened since the last push, the last exchanges come again, every step of them, also those
// that were pushed before: an app that opened the chat meanwhile has them in a fold, and gives it up for the steps. (Found by
// TestRapidAnOpenChatShowsWhatWasWritten.)
func TestWhatOrcaForgotComesWhole(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.j.Write("tool:c1", called("c1", "shell", `{"command":"make"}`, "completed", ended("ok", 0)))
	c.opens(orcaWatchParams{})
	c.j.Write("r1", said("reasoning", "It builds."))
	c.j.Write("a1", said("assistant", "Done."))
	c.look()
	var other openApp
	other.open(c.page(`{"turns":2}`))
	if fold := other.shows()[1].Fold; fold == nil || fold.Items != 3 {
		t.Fatalf("the other app shows %+v", other.shows())
	}
	c.j.Write("u2", said("user", "Thanks"))
	c.j.Forget()
	pushes, _ := c.look()
	for _, p := range pushes {
		other.catchUp(p.itemsPage)
	}
	if lost := other.lost(c.all()); len(lost) > 0 {
		t.Fatalf("%v are neither there nor in a fold after %+v", lost, idsOf(pushes...))
	}
	c.showsAsOpenedNow("the app that was there")
}

// A page of a chat that others have open, too, is read after they were told what it holds. Else the step that ended last
// would be pushed to the app that opened with it in a fold, and take the place of the fold.
func TestAnAppThatOpensAFollowedChatKeepsItsFold(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.opens(orcaWatchParams{})
	for i := range 3 {
		c.j.Write(fmt.Sprintf("tool:c%d", i), called(fmt.Sprintf("c%d", i), "shell", `{"command":"make"}`, "running"))
	}
	c.look()
	for i := range 3 {
		c.j.Write(fmt.Sprintf("tool:c%d", i), called(fmt.Sprintf("c%d", i), "shell", `{"command":"make"}`, "completed", ended("ok", 0)))
	}
	got, err := c.b.request(t.Context(), "session.items", json.RawMessage(`{"session_id":"persona_open","turns":2}`))
	if err != nil {
		t.Fatal(err)
	}
	var other openApp
	other.open(*got.(*itemsPage))
	if told := idsOf(c.node.take()...); !slices.Equal(told, []string{"2#1", "3#1", "4#1"}) {
		t.Fatalf("before the page the others were told of %v", told)
	}
	c.from = 7
	c.j.Write("a1", said("assistant", "Done."))
	pushes, _ := c.look()
	for _, p := range pushes {
		other.catchUp(p.itemsPage)
	}
	if shown := other.shows(); len(shown) != 3 || shown[1].Fold == nil || shown[1].Fold.Items != 6 || shown[2].Text != "Done." {
		t.Fatalf("the app that opened it shows %+v", shown)
	}
}

// When everybody has left a chat and somebody opens it again, the app reads it. What happened in between is not pushed to
// it as well, though the hub names the place it was told of last.
func TestAChatOpenedAgainIsReadByTheApp(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.opens(orcaWatchParams{})
	c.j.Write("a1", said("assistant", "Hello."))
	c.look()
	c.b.unwatch(openedID)
	for i := range 5 {
		c.j.Write(fmt.Sprintf("b%d", i), said("assistant", "Something else"))
	}
	c.opens(orcaWatchParams{SinceSeq: 2, History: "orca:ep-1.items4"})
	if pushes, _ := c.look(); len(pushes) != 0 {
		t.Fatalf("what the app reads itself is pushed: %+v", pushes)
	}
	c.j.Write("a2", said("assistant", "And this."))
	if pushes, _ := c.look(); !slices.Equal(idsOf(pushes...), []string{"8#0"}) {
		t.Fatalf("what follows: %+v", pushes)
	}
	c.showsAsOpenedNow("opened again")
}

// What an app has the bridge write to a chat has the chat looked at now; what it only reads or marks as seen does not.
func TestWritingToAChatHasItLookedAt(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.opens(orcaWatchParams{})
	for _, method := range []string{"agentSession.send", "agentSession.cancel", "agentSession.close"} {
		c.fake.Handle(method, func(orcarttest.Params) any { return orcarttest.Params{"ok": true, "value": orcarttest.Params{}} })
	}
	for _, tc := range []struct {
		method, params string
		looks          bool
	}{
		{"session.items", `"turns":2`, false}, {"session.items", `"after_seq":0`, false}, {"session.item", `"item_id":"1#0"`, false}, {"session.seen", `"x":1`, false},
		{"session.visualization", `"item_id":"1#1"`, false}, // there is none: refused, and read all the same
		{"session.send", `"text":"Go on","client_msg_id":"m-1"`, true}, {"session.interrupt", `"x":1`, true}, {"session.close", `"x":1`, true},
	} {
		if _, err := c.b.request(t.Context(), tc.method, json.RawMessage(`{"session_id":"persona_open",`+tc.params+`}`)); (err != nil) != (tc.method == "session.visualization") {
			t.Fatalf("%s: %v", tc.method, err)
		}
		looks := false
		select {
		case <-c.o.nudged:
			looks = c.o.wrote.Swap(false)
		default:
		}
		if looks != tc.looks {
			t.Errorf("%s {%s} has it looked at: %v, want %v", tc.method, tc.params, looks, tc.looks)
		}
	}
	c.b.starts = map[string]orcaStarted{}
	c.b.wroteTo("codex_other")
	select {
	case <-c.o.nudged:
		t.Error("a write to another chat has this one looked at")
	default:
	}
}

// A chat Persona has just started is known before Orca lists it.
func TestAStartedChatCanBeReadAtOnce(t *testing.T) {
	c := watchedChat(t)
	c.b.orcaOf = map[string]string{}
	c.b.starts = map[string]orcaStarted{pagedID: {row: &orcawire.SessionRow{SessionID: openedID}, until: time.Now().Add(time.Minute)}}
	c.j.Write("u1", said("user", "Hello"))
	got, err := c.b.request(t.Context(), "session.items", json.RawMessage(`{"session_id":"persona_open","turns":2}`))
	if page, ok := got.(*itemsPage); err != nil || !ok || len(page.Items) != 1 {
		t.Fatalf("its page: %+v, %v", got, err)
	}
	c.opens(orcaWatchParams{})
	c.j.Write("a1", said("assistant", "Hello."))
	if pushes, _ := c.look(); !slices.Equal(idsOf(pushes...), []string{"2#0"}) {
		t.Fatalf("what follows: %+v", pushes)
	}
}

// More than a page comes in pages, each going on from the one before, up to eight. The apps ask for what is left then, and
// what happens next goes on from the chat's end.
func TestMuchAtOnceComesInPages(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Go"))
	c.opens(orcaWatchParams{})
	most := followPages*afterItems + 100
	for i := range most {
		c.j.Write(fmt.Sprintf("t%d", i), said("reasoning", fmt.Sprintf("Thought %d", i)))
	}
	pushes, _ := c.look()
	if len(pushes) != followPages || len(idsOf(pushes...)) != followPages*afterItems {
		t.Fatalf("%d pages with %d items", len(pushes), len(idsOf(pushes...)))
	}
	for i, p := range pushes {
		if last := i == followPages-1; !p.BatchMore || p.MoreAfter != last {
			t.Errorf("page %d: batch_more %v, more_after %v", i, p.BatchMore, p.MoreAfter)
		}
	}
	c.j.Write("a1", said("assistant", "Done."))
	c.from = most + 1
	if pushes, _ = c.look(); !slices.Equal(idsOf(pushes...), []string{fmt.Sprintf("%d#0", most+2)}) {
		t.Fatalf("what follows: %+v", pushes)
	}
}

// Orca quits and comes back, as another runtime: the chat goes on from where it was, once Orca can be read again.
func TestOrcaComesBack(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.opens(orcaWatchParams{})
	c.fake.Stop()
	for _, want := range []time.Duration{followAgain, 2 * followAgain, 4 * followAgain, 8 * followAgain, followRest, followRest} {
		if pushes, pause := c.look(); len(pushes) != 0 || pause != want {
			t.Fatalf("Orca is away: %+v, looked at again after %s, want %s", pushes, pause, want)
		}
	}
	c.j.Write("a1", said("assistant", "Hello."))
	if err := c.fake.Restart("again"); err != nil {
		t.Fatal(err)
	}
	if pushes, pause := c.look(); !slices.Equal(idsOf(pushes...), []string{"2#0"}) || pause != followMoving {
		t.Fatalf("Orca is back: %+v, looked at again after %s", pushes, pause)
	}
	c.showsAsOpenedNow("Orca is back")
}

// How often an open chat is looked at goes by what happens in it.
func TestHowOftenAnOpenChatIsLookedAt(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.opens(orcaWatchParams{})
	asks := false
	c.fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		reply := c.j.History(p)
		if asks {
			reply["page"].(orcarttest.Params)["actionablePromptIds"] = []any{"card"}
		}
		return reply
	})
	pause := func(what string, want time.Duration) {
		t.Helper()
		if _, got := c.look(); got != want {
			t.Errorf("%s: looked at again after %s, want %s", what, got, want)
		}
	}
	later := func() { c.now = c.now.Add(followLull) }
	pause("at rest", followRest)
	c.b.wroteTo(pagedID)
	pause("just written to from here", followMoving)
	later()
	pause("nothing came of it", followRest)
	c.j.Work(true)
	c.j.Write("tool:c1", called("c1", "shell", `{"command":"make"}`, "running"))
	pause("a command began", followMoving)
	later()
	pause("it runs on and on", followWorking)
	asks = true
	pause("the agent waits for an answer", followRest)
	asks = false
	c.j.Work(false)
	c.b.closed = map[string]bool{openedID: true}
	pause("closed just now", followMoving)
	c.j.Write("tool:c1", called("c1", "shell", `{"command":"make"}`, "failed"))
	if pushes, _ := c.look(); !slices.Equal(idsOf(pushes...), []string{"2#1"}) {
		t.Errorf("what Orca writes after it was closed: %+v", pushes)
	}
	later()
	pause("closed", followAsleep)
	delete(c.b.closed, openedID)
	pause("opened again", followRest)
}

// What an open chat costs, in calls to Orca, over a minute.
func TestCallsOfAnOpenChat(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	c.opens(orcaWatchParams{})
	minute := func(happens func(second int)) int {
		began := c.now
		c.fake.Reset()
		for second := 0; ; {
			c.now = c.now.Add(c.b.look(t.Context(), c.o, c.now))
			for ; second < int(c.now.Sub(began)/time.Second); second++ {
				happens(second)
			}
			if c.now.Sub(began) >= time.Minute {
				c.node.take()
				return c.fake.Count("agentSession.history")
			}
		}
	}
	nothing := func(int) {}
	n := 0
	step := func(second int) {
		switch second % 4 {
		case 0:
			n++
			c.j.Write(fmt.Sprintf("tool:c%d", n), called(fmt.Sprintf("c%d", n), "shell", `{"command":"make"}`, "running"))
		case 2:
			c.j.Write(fmt.Sprintf("tool:c%d", n), called(fmt.Sprintf("c%d", n), "shell", `{"command":"make"}`, "completed", ended("ok", 0)))
		}
	}
	rest := minute(nothing)
	c.j.Work(true)
	c.now = c.now.Add(followLull)
	silent, busy := minute(nothing), minute(step)
	t.Logf("calls to Orca in a minute: at rest %d, in a long command %d, with something new every two seconds %d", rest, silent, busy)
	if rest > 13 || silent > 61 || busy > 220 {
		t.Errorf("calls to Orca in a minute: at rest %d, in a long command %d, with something new every two seconds %d", rest, silent, busy)
	}
}

// The watch as the node asks for it: what happens is pushed until nobody has the chat open, the hub is gone, or the chat's
// content is a transcript the node reads itself.
func TestWatchUntilNobodyHasItOpen(t *testing.T) {
	c := watchedChat(t)
	c.j.Write("u1", said("user", "Hello"))
	ask := func(method, params string) {
		t.Helper()
		if _, err := c.b.request(t.Context(), method, json.RawMessage(params)); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	isOpen := func() bool {
		c.b.mu.Lock()
		defer c.b.mu.Unlock()
		return c.b.open[openedID] != nil
	}
	const chat = `{"session_id":"persona_open","since_seq":0}`
	for round, end := range []func(){
		func() { ask("session.unwatch", chat) },
		func() { ask("session.watch", `{"session_id":"persona_open","since_seq":0,"transcript":true}`) },
	} {
		ask("session.watch", chat)
		c.j.Write(fmt.Sprintf("a%d", round), said("assistant", "Something new"))
		c.b.wroteTo(pagedID)
		select {
		case <-c.node.came:
		case <-time.After(10 * time.Second):
			t.Fatal("no push")
		}
		if end(); isOpen() {
			t.Fatalf("round %d: still followed", round)
		}
	}
	// A follower ends by itself when the hub is gone; one that was replaced leaves the newer one alone.
	follow := func(o *openChat, ctx context.Context) chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.b.follow(ctx, o)
		}()
		return done
	}
	wait := func(what string, done chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	first := follow(c.b.opened(t.Context(), openedID, orcaWatchParams{}, stop), ctx)
	ctx, stop = context.WithCancel(t.Context())
	second := follow(c.b.opened(t.Context(), openedID, orcaWatchParams{}, stop), ctx)
	wait("the first watch goes on beside the second", first)
	if !isOpen() {
		t.Fatal("the end of the first watch took the second along")
	}
	c.local.gone.Store(true)
	c.b.wroteTo(pagedID)
	wait("the hub is gone and the chat still followed", second)
	if isOpen() {
		t.Fatal("still open without a hub")
	}
}
