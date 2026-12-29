package orcahost

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

const pagedID = "codex_paged"

// pagedChat is a chat whose journal the bridge reads page by page.
type pagedChat struct {
	*testing.T
	fake *orcarttest.Fake
	j    *orcarttest.Journal
	b    *Bridge
}

func newPagedChat(t *testing.T) *pagedChat {
	c := &pagedChat{T: t, fake: orcarttest.New(t), j: orcarttest.NewJournal("ep-1")}
	c.fake.SetJournal(pagedID, c.j)
	c.b = NewBridge(&Runtime{MetaPath: c.fake.MetaPath}, nil, nil, t.Logf)
	t.Cleanup(func() {
		if bad := c.fake.Invalid(); len(bad) > 0 {
			t.Errorf("Orca's schema refused %v", bad)
		}
	})
	return c
}

// page is the answer to session.items with these params (JSON), as the node gets it.
func (c *pagedChat) page(params string, args ...any) itemsPage {
	c.Helper()
	var p orcaItemsParams
	if err := json.Unmarshal(fmt.Appendf(nil, params, args...), &p); err != nil {
		c.Fatal(err)
	}
	got, err := c.b.items(c.Context(), pagedID, p)
	if err != nil {
		c.Fatalf("%s: %v", fmt.Sprintf(params, args...), err)
	}
	raw, _ := json.Marshal(got)
	var out itemsPage
	if err := json.Unmarshal(raw, &out); err != nil {
		c.Fatal(err)
	}
	if out.Items == nil || !slices.IsSortedFunc(out.Items, func(a, b proto.Item) int { return a.Seq - b.Seq }) {
		c.Fatalf("%s: items %+v", fmt.Sprintf(params, args...), out.Items)
	}
	return out
}

// all is the whole chat read at once: what any way of reading it in parts has to come to.
func (c *pagedChat) all() []proto.Item {
	return chatItems(rowsOf(c.T, c.j), itemOptions{})
}

// reader is what an app keeps of a chat: the items by id, in the order of their places.
type reader struct {
	items map[string]proto.Item
	to    int
}

func (r *reader) take(p itemsPage) {
	if r.items == nil {
		r.items = map[string]proto.Item{}
	}
	for _, it := range p.Items {
		r.items[it.ID] = it
	}
	r.to = p.ToSeq
}

// shows leaves out what was taken back (Item.Withdrawn), as every app does.
func (r *reader) shows() []proto.Item {
	out := []proto.Item{}
	for _, it := range r.items {
		if !it.Withdrawn {
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b proto.Item) int { return cmp.Or(a.Seq-b.Seq, itemIndex(a)-itemIndex(b)) })
	return out
}

func itemIndex(it proto.Item) int {
	_, n, _ := strings.Cut(it.ID, "#")
	i, _ := strconv.Atoi(n)
	return i
}

func same(t *testing.T, what string, got, want []proto.Item) {
	t.Helper()
	brief := func(items []proto.Item) (out []string) {
		for _, it := range items {
			raw, _ := json.Marshal(it)
			out = append(out, string(raw))
		}
		return out
	}
	g, w := brief(got), brief(want)
	if !slices.Equal(g, w) {
		for i := range max(len(g), len(w)) {
			if i >= len(g) || i >= len(w) || g[i] != w[i] {
				t.Fatalf("%s: %d items, want %d; first difference at %d:\n got %.400s\nwant %.400s", what, len(g), len(w), i, strings.Join(g[min(i, len(g)):min(i+1, len(g))], ""),
					strings.Join(w[min(i, len(w)):min(i+1, len(w))], ""))
			}
		}
	}
}

// A row written again keeps its place, which may be long before the page the reader has. A catch-up brings it again as
// it is now, so a call that was running becomes the same call with its result, never a second one.
func TestCatchUpBringsRowsWrittenAgain(t *testing.T) {
	c := newPagedChat(t)
	c.j.Write("u1", said("user", "Run the tests"))
	c.j.Write("tool:c1", called("c1", "shell", `{"command":"go test ./..."}`, "running"))
	for i := range 90 { // more than one read back would find
		c.j.Write(fmt.Sprintf("t%d", i), said("reasoning", fmt.Sprintf("Thought %d", i)))
	}
	c.j.Write("a1", said("assistant", "The tests are"))
	var app reader
	first := c.page(`{"turns":2}`)
	app.take(first)
	if first.ToSeq != 93 || first.History != "orca:ep-1.items4" || first.HasMore == nil || *first.HasMore || first.FromSeq != nil || first.MoreAfter ||
		first.CommittedToSeq == nil || *first.CommittedToSeq != first.ToSeq {
		t.Fatalf("newest page %+v", first)
	}
	same(t, "the chat", app.shows(), c.all())

	c.j.Write("tool:c1", called("c1", "shell", `{"command":"go test ./..."}`, "completed", ended("ok", 0)))
	c.j.Write("a1", said("assistant", "The tests are green."))
	c.j.Write("tool:c2", called("c2", "shell", `{"command":"git status"}`, "running"))
	next := c.page(`{"after_seq":%d}`, app.to)
	var ids []string
	for _, it := range next.Items {
		ids = append(ids, it.ID)
	}
	if want := []string{"2#0", "2#1", "93#0", "96#0"}; !slices.Equal(ids, want) {
		t.Fatalf("a catch-up brings %v, want %v", ids, want)
	}
	if next.FromSeq == nil || *next.FromSeq != 93 || next.ToSeq != 96 || next.MoreAfter || next.HasMore != nil || *next.CommittedToSeq != 96 {
		t.Fatalf("catch-up %+v", next)
	}
	app.take(next)
	same(t, "after the catch-up", app.shows(), c.all())
	calls := 0
	for _, it := range app.shows() {
		if it.ToolUseID == "c1" && it.Kind == proto.KindToolUse {
			calls++
		}
	}
	if calls != 1 {
		t.Fatalf("the command shows %d times", calls)
	}
	if again := c.page(`{"after_seq":%d}`, app.to); len(again.Items) != 0 || again.ToSeq != 96 || again.MoreAfter {
		t.Fatalf("nothing new %+v", again)
	}
}

// openApp is an app that opened a chat on its newest page, where the agent's work is folded (the node does that), and
// catches up from there. As every app does, it puts an item in the place of the one with its id, and takes a fold away
// once one of the fold's steps comes again: the step may have changed.
type openApp struct {
	reader
	from int // the place its first page began at: what is before comes with older pages
}

func (a *openApp) open(p itemsPage) {
	p.Items = transcript.FoldWorkLatest(p.Items)
	a.from = p.Items[0].Seq
	a.take(p)
}

func (a *openApp) catchUp(p itemsPage) {
	for _, it := range p.Items {
		if it.Kind == proto.KindNotice || it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage && it.ToolUseID == "") {
			continue // no step of the agent's work
		}
		for id, fold := range a.items {
			if fold.Fold != nil && inFold(fold, it) {
				delete(a.items, id)
			}
		}
	}
	a.take(p)
}

func inFold(fold, it proto.Item) bool {
	end := itemIndex(proto.Item{ID: fold.Fold.ThroughID})
	return (it.Seq > fold.Seq || it.Seq == fold.Seq && itemIndex(it) >= itemIndex(fold)) &&
		(it.Seq < fold.Fold.ThroughSeq || it.Seq == fold.Fold.ThroughSeq && itemIndex(it) <= end)
}

// lost are the items of the chat an app does not show as they are now, neither alone nor in a fold, and those it has
// from before its first page.
func (a *openApp) lost(all []proto.Item) (ids []string) {
	for _, it := range all {
		mine, ok := a.items[it.ID]
		if ok && it.Seq >= a.from && reflect.DeepEqual(mine, it) || !ok && it.Seq < a.from {
			continue
		}
		if ok || !slices.ContainsFunc(slices.Collect(maps.Values(a.items)), func(f proto.Item) bool { return f.Fold != nil && inFold(f, it) }) {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

// An app may open a chat at any moment of the agent's work, a thought or a reply half written, several calls running at
// once, a command left in the background. Whenever that was, it goes on to show all of the chat as it is.
func TestAppOpenedAtAnyMomentKeepsUp(t *testing.T) {
	const file = "/w/app/main.go"
	run := func(id, state string, more ...body) body {
		return called(id, "execute", `{"command":"make `+id+`"}`, state, more...)
	}
	task := func(state string) body {
		return system(body{"type": "background-task", "taskId": "b1", "kind": "command", "state": state, "label": "make watch", "summary": "stopped"})
	}
	play := func(until int) (steps int, _ []func(j *orcarttest.Journal)) {
		var all []func(j *orcarttest.Journal)
		write := func(id string, b body) { all = append(all, func(j *orcarttest.Journal) { j.Write(id, b) }) }
		write("u0", said("user", "Hello"))
		write("a0", said("assistant", "Hello."))
		write("u1", said("user", "Move the port"))
		write("turn", body{"kind": "turn", "state": "running"})
		for round := range 3 {
			id := func(s string) string { return fmt.Sprintf("%s%d", s, round) }
			for _, text := range []string{"Let me", "Let me look", "Let me look at the config."} {
				write(id("r"), said("reasoning", text))
			}
			write("tool:"+id("c"), run(id("c"), "running"))
			write("tool:"+id("d"), run(id("d"), "running"))
			write("tool:"+id("d"), run(id("d"), "completed", ended("built", 0)))
			write("task", task("working"))
			write("tool:"+id("c"), run(id("c"), "completed", ended("no rule", 2)))
			edit := func(state string) body {
				return called(id("e"), "edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, state)
			}
			write("tool:"+id("e"), edit("running"))
			all = append(all, func(j *orcarttest.Journal) { // Orca writes the change right after the call that made it
				j.Write("tool:"+id("e"), edit("completed"))
				j.Write(changeID(id("e"), file), changed(file, acpDiff))
			})
			write("turn", body{"kind": "turn", "state": "running"})
		}
		for _, text := range []string{"The port", "The port is 8080", "The port is 8080 now."} {
			write("a1", said("assistant", text))
		}
		write("task", task("idle"))
		write("u2", said("user", "Thanks"))
		write("a2", said("assistant", "Glad to help."))
		return len(all), all[:until]
	}
	steps, _ := play(0)
	for opened := 1; opened < steps; opened++ {
		c := newPagedChat(t)
		_, all := play(steps)
		var app openApp
		for i, write := range all {
			write(c.j)
			switch {
			case i+1 == opened:
				app.open(c.page(`{"turns":2}`))
			case i+1 > opened:
				app.catchUp(c.page(`{"after_seq":%d}`, app.to))
			default:
				continue
			}
			if lost := app.lost(c.all()); len(lost) > 0 {
				t.Fatalf("opened after step %d, after step %d it shows neither %v nor a fold of them", opened, i+1, lost)
			}
		}
	}
}

// When a turn ends, Orca writes every thought of it again, word for word, and when one is stopped the replies of earlier
// turns too. An app that has those thoughts in a fold keeps the fold: it shows what it would if it opened the chat now.
func TestThoughtsWrittenAgainLeaveTheFold(t *testing.T) {
	c := newPagedChat(t)
	thoughts := []string{"Let me look at the config.", "The port is set twice.", "Both are 80."}
	c.j.Write("u0", said("user", "Hello"))
	c.j.Write("a0", said("assistant", "Hello."))
	c.j.Write("u1", said("user", "Move the port"))
	for i, text := range thoughts {
		c.j.Write(fmt.Sprintf("r%d", i), said("reasoning", text[:9]))
		c.j.Write(fmt.Sprintf("r%d", i), said("reasoning", text))
		c.j.Write(fmt.Sprintf("tool:c%d", i), called(fmt.Sprintf("c%d", i), "execute", `{"command":"make"}`, "completed", ended("ok", 0)))
	}
	var app openApp
	app.open(c.page(`{"turns":2}`))
	c.j.Write("a1", said("assistant", "The port is"))
	app.catchUp(c.page(`{"after_seq":%d}`, app.to))
	c.j.Write("a1", said("assistant", "The port is 8080 now."))
	for i, text := range thoughts {
		c.j.Write(fmt.Sprintf("r%d", i), said("reasoning", text))
		app.catchUp(c.page(`{"after_seq":%d}`, app.to))
	}
	c.j.Write("a0", said("assistant", "Hello."))
	app.catchUp(c.page(`{"after_seq":%d}`, app.to))
	var again openApp
	again.open(c.page(`{"turns":2}`))
	same(t, "after the turn, the app", app.shows(), again.shows())
	if fold := app.shows()[3].Fold; fold == nil || fold.Thoughts != 3 || fold.Tools != 3 {
		t.Fatalf("its work %+v", app.shows()[3])
	}
}

// An app has the chat from some place on, at the least its last two exchanges, and asks for older pages from there. So
// a catch-up never brings a row from before that place, though it was written again: the app would take it for the start
// of what it has, and miss all that lies between.
func TestCatchUpStaysInWhatEveryAppHas(t *testing.T) {
	c := newPagedChat(t)
	watch := func(state string) body {
		return system(body{"type": "background-task", "taskId": "b1", "kind": "command", "state": state, "label": "make watch"})
	}
	c.j.Write("first", said("user", "Watch the build"))
	c.j.Write("task", watch("working"))
	c.j.Write("tool:old", called("old", "shell", `{"command":"npm run dev"}`, "running"))
	c.j.Write("watching", said("assistant", "Watching."))
	longChat(c.j, 2)
	c.j.Write("docs", said("user", "And the docs"))
	c.j.Write("tool:long", called("long", "shell", `{"command":"make docs"}`, "running"))
	for i := range 230 { // the long command is more than one read back
		c.j.Write(fmt.Sprintf("w%d", i), called(fmt.Sprintf("w%d", i), "shell", `{"command":"ls"}`, "completed", ended("", 0)))
	}
	var app reader
	app.take(c.page(`{"turns":2}`))
	if app.shows()[0].Text != "Task 1" {
		t.Fatalf("the app starts at %+v", app.shows()[0])
	}
	c.j.Write("task", watch("idle"))
	c.j.Write("tool:old", called("old", "shell", `{"command":"npm run dev"}`, "completed", ended("bye", 0)))
	c.j.Write("tool:long", called("long", "shell", `{"command":"make docs"}`, "completed", ended("written", 0)))
	next := c.page(`{"after_seq":%d}`, app.to)
	if len(next.Items) != 2 || next.Items[0].ToolUseID != "long" || next.Items[1].Text != "written" || next.ToSeq != app.to+3 {
		t.Fatalf("the catch-up %+v", next)
	}
	app.take(next)
	have := app.shows()
	older := c.page(`{"turns":20,"before_seq":%d}`, have[0].Seq)
	same(t, "with the older page", append(older.Items, have...), c.all())
}

// The change an edit made is a row of its own, written after the call and maybe after the reader has it. Whichever of
// the two a catch-up brings, the app ends with one card that has both.
func TestCatchUpKeepsAChangeOnItsCall(t *testing.T) {
	const file = "/w/app/main.go"
	edit := func(state string, more ...body) body {
		return called("c1", "edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, state, more...)
	}
	c := newPagedChat(t)
	var app reader
	c.j.Write("u1", said("user", "Change the port"))
	app.take(c.page(`{"limit":50}`))
	for _, write := range []func(){
		func() { c.j.Write("tool:c1", edit("running")) },
		func() { c.j.Write("tool:c1", edit("completed", body{"output": "{}"})) },
		func() { c.j.Write(changeID("c1", file), changed(file, acpDiff)) },
		func() { c.j.Write("a1", said("assistant", "Changed.")) },
		func() { c.j.Write("tool:c1", edit("completed", body{"output": "done"})) },
		func() { c.j.Write(changeID("c1", file), changed(file, acpDiff)) },
	} {
		write()
		app.take(c.page(`{"after_seq":%d}`, app.to))
		same(t, "the chat", app.shows(), c.all())
	}
	got := app.shows()
	if len(got) != 4 || got[2].Text != "done" || got[2].Outcome.Patch != hunk {
		t.Fatalf("the edit %+v", got)
	}
}

// An edit may end long after the questions that followed it, and its change is written then. The two stay one card: a page
// goes back to the call, however far; and an app that has the chat from later on is told of neither, also when Orca forgot
// what happened meanwhile. (Found by TestRapidChatShowsWhatWasWritten.)
func TestAChangeStaysWithACallFromLongAgo(t *testing.T) {
	const file = "/w/app/main.go"
	edit := func(state string) body {
		return called("c1", "edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, state)
	}
	c := newPagedChat(t)
	c.j.Short(5)
	c.j.Write("u1", said("user", "Change the port"))
	c.j.Write("tool:c1", edit("running"))
	for i := range 30 {
		c.j.Write(fmt.Sprintf("u-%d", i), said("user", fmt.Sprintf("Question %d", i)))
	}
	var app, forgetful openApp
	app.open(c.page(`{"turns":2}`))
	forgetful.open(c.page(`{"turns":2}`))
	c.j.Pass(300)
	c.j.Write("tool:c1", edit("completed"))
	c.j.Write(changeID("c1", file), changed(file, acpDiff))
	c.j.Write("a1", said("assistant", "Changed."))
	app.catchUp(c.page(`{"after_seq":%d}`, app.to))
	for name, params := range map[string]string{"a fold opened": `{"from_seq":2,"through_seq":2}`, "an older page": `{"turns":1,"before_seq":3}`} {
		if items := c.page("%s", params).Items; items[len(items)-1].ToolUseID != "c1" || items[len(items)-1].Outcome.Patch != hunk {
			t.Errorf("%s has the call without its change: %+v", name, items)
		}
	}
	c.j.Forget()
	c.j.Write("a2", said("assistant", "All of it."))
	app.catchUp(c.page(`{"after_seq":%d}`, app.to))
	forgetful.catchUp(c.page(`{"after_seq":%d}`, forgetful.to))
	for name, a := range map[string]*openApp{"kept up": &app, "away while Orca forgot": &forgetful} {
		if got := a.shows(); len(got) != 4 || got[0].Text != "Question 28" || got[2].Text != "Changed." || got[3].Text != "All of it." {
			t.Errorf("%s: it shows %+v", name, got)
		}
	}
	page := c.page(`{"turns":2}`)
	if page.Items[0].Text != "Change the port" && page.Items[0].ToolUseID != "c1" {
		t.Fatalf("the newest page starts with %+v, not with the call", page.Items[0])
	}
	edits := 0
	for _, it := range page.Items {
		if it.Kind == proto.KindToolUse {
			edits++
		}
		if it.ToolUseID == "c1" && it.Kind == proto.KindToolResult && it.Outcome.Patch != hunk {
			t.Errorf("the call's result %+v", it.Outcome)
		}
	}
	if edits != 1 {
		t.Errorf("the change shows %d times", edits)
	}
}

// longChat writes n exchanges of every kind of row a chat has: words, commands, edits with their changes, a subagent's
// rows, Orca's own.
func longChat(j *orcarttest.Journal, n int) {
	for i := range n {
		file := fmt.Sprintf("/w/app/f%d.go", i)
		id := func(s string) string { return fmt.Sprintf("%s%d", s, i) }
		j.Write(id("u"), said("user", id("Task ")))
		j.Write(id("turn"), body{"kind": "turn", "state": "running"})
		j.Write(id("r"), said("reasoning", "Let me look."))
		j.Write("tool:"+id("c"), called(id("c"), "execute", `{"command":"ls"}`, "running"))
		j.WriteAs("agent-1", id("x"), said("assistant", "A subagent's words"))
		j.Write("tool:"+id("c"), called(id("c"), "execute", `{"command":"ls"}`, "completed", ended("a b c", 0)))
		j.Pass(i % 4)
		j.Write("tool:"+id("e"), called(id("e"), "edit_file", fmt.Sprintf(`{"file_path":%q,"old_string":"80","new_string":"8080"}`, file), "completed"))
		j.Write(changeID(id("e"), file), changed(file, acpDiff))
		j.Write(id("s"), status("bot-context", nil))
		j.Write(id("a"), said("assistant", id("Done ")))
	}
}

// Reading back page by page, by items or by exchanges, comes to the whole chat: every item once, no change away from
// its call, whatever the size of a page.
func TestPagesBackMeet(t *testing.T) {
	c := newPagedChat(t)
	longChat(c.j, 60) // 540 rows: three of Orca's pages
	want := c.all()
	if len(want) != 60*7 {
		t.Fatalf("%d items", len(want))
	}
	for _, size := range []string{`"limit":1`, `"limit":2`, `"limit":3`, `"limit":50`, `"limit":500`, `"turns":1`, `"turns":2`, `"turns":25`, `"turns":500`} {
		var got []proto.Item
		page := c.page(`{%s}`, size)
		for reads := 0; ; reads++ {
			got = append(page.Items, got...)
			if !*page.HasMore {
				break
			}
			if len(page.Items) == 0 || reads > 500 {
				t.Fatalf("%s: a page of %d items with more to come after %d reads", size, len(page.Items), reads)
			}
			page = c.page(`{%s,"before_seq":%d}`, size, page.Items[0].Seq)
		}
		same(t, size, got, want)
	}
}

// A page of exchanges starts with a question, however many rows its answers took.
func TestPageOfWholeExchanges(t *testing.T) {
	c := newPagedChat(t)
	longChat(c.j, 3)
	c.j.Write("q1", said("user", "First question"))
	for i := range 450 {
		c.j.Write(fmt.Sprintf("w%d", i), called(fmt.Sprintf("w%d", i), "shell", `{"command":"ls"}`, "completed", ended("", 0)))
	}
	c.j.Write("q2", said("user", "Second question"))
	c.j.Write("done", said("assistant", "Yes."))
	page := c.page(`{"turns":2}`)
	if len(page.Items) != 1+900+2 || page.Items[0].Text != "First question" || !*page.HasMore {
		t.Fatalf("%d items from %q, more %v", len(page.Items), page.Items[0].Text, *page.HasMore)
	}
	if page := c.page(`{"turns":1,"before_seq":%d}`, page.Items[0].Seq); len(page.Items) != 7 || page.Items[0].Text != "Task 2" || page.CommittedToSeq != nil {
		t.Fatalf("the page before: %+v", page)
	}
	reads := c.fake.Count("agentSession.history")
	if page := c.page(`{"limit":1}`); len(page.Items) != 1 || page.Items[0].Text != "Yes." || c.fake.Count("agentSession.history") != reads+1 {
		t.Fatalf("a look at the end: %+v after %d reads", page.Items, c.fake.Count("agentSession.history")-reads)
	}
}

// A fold a reader opens gives what was folded, a change whose row lies just past it included, and a long one in parts.
func TestStretchOpensAFold(t *testing.T) {
	c := newPagedChat(t)
	longChat(c.j, 4)
	whole := c.page(`{"turns":4}`).Items
	folds := 0
	for _, it := range transcript.FoldWork(whole) {
		if it.Fold == nil {
			continue
		}
		folds++
		got := c.page(`{"from_seq":%d,"through_seq":%d}`, it.Seq, it.Fold.ThroughSeq)
		if got.More == nil || *got.More || got.History != "orca:ep-1.items4" {
			t.Fatalf("stretch %+v", got)
		}
		same(t, "a fold", got.Items, slices.DeleteFunc(slices.Clone(whole), func(w proto.Item) bool { return w.Seq < it.Seq || w.Seq > it.Fold.ThroughSeq }))
	}
	if folds != 4 {
		t.Fatalf("%d folds", folds)
	}

	long := newPagedChat(t)
	longChat(long.j, 200)
	want := long.all()
	var got []proto.Item
	for from, reads := 1, 0; ; reads++ {
		page := long.page(`{"from_seq":%d,"through_seq":%d}`, from, 1_000_000)
		if got = append(got, page.Items...); !*page.More {
			break
		}
		if len(page.Items) < 500 || reads > 10 {
			t.Fatalf("part %d has %d items", reads, len(page.Items))
		}
		from = page.ToSeq + 1
	}
	same(t, "a long stretch", got, want)
}

// Orca keeps what happened in a chat for a day. A reader away for longer still gets what it missed, in parts, with the
// call it last saw running; and a chat is read from its start the same way.
func TestCatchUpAfterOrcaForgot(t *testing.T) {
	c := newPagedChat(t)
	longChat(c.j, 5)
	c.j.Write("tool:late", called("late", "shell", `{"command":"make"}`, "running"))
	var app reader
	app.take(c.page(`{"limit":500}`))
	c.j.Write("tool:late", called("late", "shell", `{"command":"make"}`, "completed", ended("built", 0)))
	longChat2 := func() {
		for i := range 700 {
			c.j.Write(fmt.Sprintf("m%d", i), said("assistant", fmt.Sprintf("Message %d", i)))
		}
	}
	longChat2()
	c.j.Pass(3000) // a long reply writes its row again and again
	c.j.Write("last", said("assistant", "The last words."))
	c.j.Forget()
	parts := func(r *reader) (n int) {
		for {
			page := c.page(`{"after_seq":%d}`, r.to)
			if r.take(page); !page.MoreAfter {
				return n
			}
			if n++; n > 10 || len(page.Items) == 0 {
				t.Fatalf("part %d has %d items", n, len(page.Items))
			}
		}
	}
	if n := parts(&app); n != 1 {
		t.Errorf("%d parts before the last", n)
	}
	same(t, "after a day away", app.shows(), c.all())
	var fresh reader
	parts(&fresh)
	same(t, "read from its start", fresh.shows(), c.all())
}

// What Orca has forgotten may have changed any row of the exchange an app was away from. It gets all of that exchange, so
// a fold it shows there gives way to every step it stood for.
func TestCatchUpAfterOrcaForgotInALongExchange(t *testing.T) {
	c := newPagedChat(t)
	longChat(c.j, 2)
	c.j.Write("q", said("user", "Build all of it"))
	c.j.Write("tool:late", called("late", "shell", `{"command":"make"}`, "running"))
	for i := range 330 {
		c.j.Write(fmt.Sprintf("w%d", i), called(fmt.Sprintf("w%d", i), "shell", `{"command":"ls"}`, "completed", ended("", 0)))
	}
	var app openApp
	app.open(c.page(`{"turns":2}`))
	c.j.Write("tool:late", called("late", "shell", `{"command":"make"}`, "completed", ended("built", 0)))
	c.j.Write("done", said("assistant", "All built."))
	c.j.Pass(4100)
	c.j.Forget()
	c.j.Write("last", said("user", "Thanks"))
	app.catchUp(c.page(`{"after_seq":%d}`, app.to))
	if lost := app.lost(c.all()); len(lost) > 0 || app.shows()[0].Text != "Task 1" {
		t.Fatalf("it shows neither %v nor a fold of them, from %q on", lost, app.shows()[0].Text)
	}
}

// What a reader missed comes in parts of about 500 items, and each part goes on where the one before ended.
func TestLongCatchUpComesInParts(t *testing.T) {
	c := newPagedChat(t)
	c.j.Write("tool:c0", called("c0", "shell", `{"command":"make"}`, "running"))
	var app reader
	app.take(c.page(`{"turns":2}`))
	longChat(c.j, 190)
	c.j.Write("tool:c0", called("c0", "shell", `{"command":"make"}`, "completed", ended("built", 0)))
	for parts := 1; ; parts++ {
		page := c.page(`{"after_seq":%d}`, app.to)
		app.take(page)
		if !page.MoreAfter {
			if parts != 3 {
				t.Errorf("%d parts", parts)
			}
			break
		}
		if last := page.Items[len(page.Items)-1]; page.ToSeq != last.Seq || len(page.Items) > 520 || parts > 5 {
			t.Fatalf("part %d: %d items to %d, the last at %d", parts, len(page.Items), page.ToSeq, last.Seq)
		}
	}
	same(t, "all of it", app.shows(), c.all())
}

// A rewind starts another history under the same places; one that comes between two reads of a page is read again.
func TestRewoundChatIsAnotherHistory(t *testing.T) {
	c := newPagedChat(t)
	longChat(c.j, 40)
	before := c.page(`{"turns":1}`)
	rewound := false
	c.fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		if p["direction"] == "before" && !rewound {
			rewound = true
			c.j.Rewind("u39", "ep-2")
		}
		return c.j.History(p)
	})
	page := c.page(`{"turns":30}`)
	if !rewound || page.History != "orca:ep-2.items4" || page.History == before.History {
		t.Fatalf("history %q after %q", page.History, before.History)
	}
	want := c.all()
	same(t, "the rewound chat", page.Items, want[len(want)-30*7:])
	if gone := c.page(`{"after_seq":%d}`, before.ToSeq); len(gone.Items) != 0 || gone.ToSeq >= before.ToSeq || gone.History != "orca:ep-2.items4" {
		t.Fatalf("a catch-up from the old history %+v", gone)
	}
}

// session.item is an item whole: a page has the first of a long text, and Orca itself only gives 16 KiB of an output
// or a change unless it is asked for that row alone.
func TestItemWhole(t *testing.T) {
	c := newPagedChat(t)
	long := strings.Repeat("a line of the output\n", 3000) // 63,000 bytes
	reply := strings.Repeat("A long reply. ", 6000)        // 84,000 bytes
	patch := "@@ -0,0 +1,2000 @@" + strings.Repeat("\n+a new line", 2000)
	c.j.Write("tool:c1", called("c1", "shell", `{"command":"cat big"}`, "completed", ended(long, 0)))
	c.j.Write("a1", said("assistant", reply))
	c.j.Write("tool:c2", called("c2", "apply_edits", `{}`, "completed"))
	c.j.Write(changeID("c2", "/w/new.go"), changed("/w/new.go", patch))
	page := c.page(`{"limit":10}`)
	item := func(id string) proto.Item {
		t.Helper()
		got, err := c.b.item(t.Context(), pagedID, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return got.(proto.Item)
	}
	if cut := page.Items[1]; cut.FullSize != len(long) || len(cut.Text) > 5000 {
		t.Fatalf("on the page: %d of %d bytes", len(cut.Text), cut.FullSize)
	}
	if got := item("1#1"); got.Text != long || got.ToolUseID != "c1" || got.FullSize != 0 {
		t.Errorf("the output has %d bytes", len(got.Text))
	}
	if got := item("2#0"); got.Text != reply {
		t.Errorf("the reply has %d bytes", len(got.Text))
	}
	if got := item("3#1"); got.Outcome == nil || len(got.Outcome.Files) != 1 || got.Outcome.Files[0].Adds != 2000 {
		t.Errorf("the change %+v", got.Outcome)
	}
	for _, id := range []string{"1#7", "9#0", "0#0", "x", ""} {
		var refused *rpc.Error
		if got, err := c.b.item(t.Context(), pagedID, id); !errors.As(err, &refused) || refused.Code != "not_found" {
			t.Errorf("item %q: %v, %v", id, got, err)
		}
	}
	c.j.Short(1) // long rows: an edit and its change come in different pages
	if got := item("3#1"); got.Outcome == nil || len(got.Outcome.Files) != 1 || got.Outcome.Files[0].Adds != 2000 {
		t.Errorf("the change, read row by row %+v", got.Outcome)
	}
	c.fake.Lack("agentSession.item") // an Orca before 1.4.272
	if got := item("1#1"); got.Text != long[:16<<10]+transcript.ClipNote(len(long)) {
		t.Errorf("without agentSession.item: %d bytes, ending %q", len(got.Text), got.Text[len(got.Text)-60:])
	}
}

func TestOrcaSubmittedBlocksFollowTheirRow(t *testing.T) {
	c := newPagedChat(t)
	const message = "choice / #1"
	long := strings.Repeat("Train ", 5000)
	c.j.Submit(message, body{"kind": "message", "role": "user", "blocks": []any{
		body{"type": "text", "text": long},
		body{"type": "image-ref", "url": "data:image/png;base64,AQID"},
	}})
	c.j.HandOver(message)
	page := c.page(`{"turns":1}`)
	if len(page.Items) != 2 || page.Items[0].ID == page.Items[1].ID || page.Items[0].FullSize == 0 {
		t.Fatalf("expected clipped text and a separate picture, got %d items", len(page.Items))
	}
	text, picture := page.Items[0].ID, page.Items[1].ID
	if page.Items[0].PreviousID != "2#0" || page.Items[1].PreviousID != "2#1" {
		t.Fatal("legacy positions must identify the exact block")
	}
	old, err := c.b.item(t.Context(), pagedID, "2#0")
	if err != nil || old.(proto.Item).ID != text || old.(proto.Item).Text != long {
		t.Fatalf("an old position should resolve to its canonical item: %v", err)
	}
	image, err := c.b.image(t.Context(), pagedID, "2#1")
	if err != nil || image.Data != "AQID" {
		t.Fatalf("old image position: %v", err)
	}
	seq := c.j.HandOver(message)
	c.j.Accept(message)
	c.j.Submit("other", said("user", long))
	c.j.HandOver("other")
	rows := rowsOf(t, c.j)
	if _, err := c.b.item(t.Context(), pagedID, "2#0"); err == nil {
		t.Fatal("an abandoned position cannot prove the current identity")
	}
	if item, err := c.b.item(t.Context(), pagedID, "3#0"); err != nil || item.(proto.Item).ID != text {
		t.Fatalf("new position after delivery: %v", err)
	}
	if !orcaShows(text, page.History, rows[0], "ep-1") || orcaShows(text, page.History, rows[1], "ep-1") {
		t.Fatal("rewind must match the original row after a move, even with identical words")
	}
	for _, legacy := range []bool{false, true} {
		if legacy {
			c.fake.Lack("agentSession.item")
			c.j.Short(1)
		}
		it, err := c.b.item(t.Context(), pagedID, text)
		if err != nil || it.(proto.Item).Text != long || it.(proto.Item).Seq != seq {
			t.Fatalf("whole text after a move (legacy %v): %v", legacy, err)
		}
		img, err := c.b.image(t.Context(), pagedID, picture)
		if err != nil || img.Data != "AQID" {
			t.Fatalf("picture after a move (legacy %v): %v", legacy, err)
		}
	}
}

// What a page cut stands for the whole only when Orca has no more of the row. When reading it fails, that is the answer
// (#41523): shown as the whole text, the cut one would leave nobody a way to ask again.
func TestItemWholeOrAnError(t *testing.T) {
	c := newPagedChat(t)
	long := strings.Repeat("a line of the output\n", 3000)
	c.j.Write("tool:c1", called("c1", "shell", `{"command":"cat big"}`, "completed", ended(long, 0)))
	c.j.Write("tool:c2", called("c2", "apply_edits", `{}`, "completed"))
	c.j.Write(changeID("c2", "/w/new.go"), changed("/w/new.go", "@@ -0,0 +1,2000 @@"+strings.Repeat("\n+a new line", 2000)))
	wedged := make(chan struct{})
	t.Cleanup(func() { close(wedged) })
	for what, answer := range map[string]func(timeUp func()) any{
		"Orca fails":               func(func()) any { return orcarttest.Fail{Code: "runtime_error"} },
		"Orca lets go of the chat": func(func()) any { return orcarttest.Fail{Code: "agent_session_identity_required"} },
		"the connection ends":      func(func()) any { return orcarttest.Drop{} },
		"no answer in time":        func(timeUp func()) any { timeUp(); <-wedged; return nil },
	} {
		for _, id := range []string{"1#1", "2#1"} { // an output, and the change of an edit
			ctx, timeUp := context.WithCancel(t.Context())
			c.fake.Handle("agentSession.item", func(body) any { return answer(timeUp) })
			if got, err := c.b.item(ctx, pagedID, id); err == nil {
				t.Errorf("%s: item %s is answered all the same, with %d bytes", what, id, len(got.(proto.Item).Text))
			}
			timeUp()
		}
	}
	c.fake.Handle("agentSession.item", func(body) any { return body{"item": nil} }) // the row is gone since
	got, err := c.b.item(t.Context(), pagedID, "1#1")
	if err != nil || got.(proto.Item).Text != long[:16<<10]+transcript.ClipNote(len(long)) {
		t.Errorf("a row Orca no longer has: %+v, %v", got, err)
	}
}

// Agents → Bots: what the owner and the bot said, and its work between as one closed line; nothing the clients would
// print raw, and nobody else's words as the owner's.
func TestBotMessagesAreWordsAndSteps(t *testing.T) {
	c := newPagedChat(t)
	c.j.Write("u1", said("user", "Change the port"))
	c.j.Write("run", func() body {
		b := said("user", "Write the digest")
		b["origin"] = "automation-run"
		return b
	}())
	c.j.Write("r1", said("reasoning", "Hm."))
	c.j.Write("mail", said("user", mailFrom("Release lead", "The notes")))
	c.j.Write("none", said("assistant", "NO_REPLY"))
	c.j.Write("tool:c1", called("c1", "execute", `{"command":"npm test"}`, "completed", ended("ok", 0)))
	c.j.Write("tool:c2", called("c2", "edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, "failed"))
	c.j.Write(changeID("c2", "/w/app/main.go"), changed("/w/app/main.go", acpDiff))
	c.j.Write("d1", changed("new.go", hunk))
	c.j.WriteAs("agent-1", "x", said("assistant", "A subagent's words"))
	c.j.Write("s1", status("compaction", nil))
	c.j.Write("b1", system(body{"type": "text", "text": "x"}, body{"type": "background-task", "taskId": "t", "kind": "command", "state": "done", "label": "make"}))
	c.j.Write("pic", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "text", "text": "[Orca: you have no live work now.]\n\nLike this"}, body{"type": "image-ref", "path": "/home/example/shot.png"}}})
	c.j.Write("a1", body{"kind": "message", "role": "assistant", "blocks": []any{body{"type": "text", "text": "Done.\n\nNO_REPLY"}, body{"type": "chart", "spec": body{}},
		body{"type": "tool-call", "name": "execute", "input": body{"command": "npm test"}}, body{"type": "tool-result", "output": "ok"}}})
	c.j.Write("tool:c3", called("c3", "execute", `{"command":"npm run format"}`, "completed", ended("", 0)))
	c.j.Write(changeID("c3", "/w/app/main.go"), changed("/w/app/main.go", acpDiff)) // a command's change is an edit beside it, as in the chat
	c.j.Write("tool:c4", called("c4", "execute", `{"command":"npm run build"}`, "running"))
	show := func(messages []agents.Message) (got []string) {
		for _, m := range messages {
			for _, b := range m.Blocks {
				got = append(got, strings.Join([]string{m.ExternalID, m.Role, b.Type, b.Name, b.Status, b.Summary, b.Text, string(b.Input)}, "|"))
			}
		}
		return got
	}
	rows := rowsOf(t, c.j)
	want := []string{"u1|user|text||||Change the port|",
		`steps:u1|assistant|tool-call|Bash, Edit ×2|completed|new.go||["Bash: npm test","Edit: /w/app/main.go","Edit: new.go"]`,
		"pic|user|text||||Like this|", "pic|user|attachment|shot.png||||", "a1|assistant|text||||Done.|",
		`a1|assistant|tool-call|Bash ×3, Edit|running|npm run build||["Bash: npm test","Bash: npm run format","Edit: /w/app/main.go","Bash: npm run build"]`}
	if got := show(botMessages(rows, false)); !reflect.DeepEqual(got, want) {
		t.Fatalf("messages\n %s\nwant\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}
	// Work whose first words are on the page before is told there.
	if got := show(botMessages(rows[1:], true)); !reflect.DeepEqual(got, want[2:]) {
		t.Fatalf("from the middle of the work\n %s", strings.Join(got, "\n "))
	}
	if got := show(botMessages(rows[1:], false)); !strings.HasPrefix(got[0], "steps:|assistant|tool-call|Bash, Edit ×2|") {
		t.Fatalf("a chat that starts with work\n %s", strings.Join(got, "\n "))
	}
}

// A page of a bot's chat goes back to something said, however long the bot has been at work since; the line of its work
// is the same one on every page that has it.
func TestBotPageStartsWithWords(t *testing.T) {
	c := newPagedChat(t)
	c.fake.SetWorktrees(orcarttest.Worktree("workspace", "/workspace", "main", orcarttest.Agent("structured-agent-session-"+pagedID+":a", "codex", "working")))
	c.j.Write("u0", said("user", "Hello"))
	c.j.Write("a0", said("assistant", "Hello."))
	c.j.Write("u1", said("user", "Build it"))
	for i := range 90 {
		c.j.Write(fmt.Sprintf("tool:w%d", i), called(fmt.Sprintf("w%d", i), "shell", `{"command":"make"}`, "completed", ended("", 0)))
	}
	page, err := agentBotRead(t.Context(), c.b.c, pagedID, "", 40)
	if err != nil {
		t.Fatal(err)
	}
	last := page.Messages[len(page.Messages)-1]
	if len(page.Messages) != 4 || page.HasMore || last.ExternalID != "steps:u1" || last.Blocks[0].Name != "Bash ×90" || page.Messages[2].Blocks[0].Text != "Build it" {
		t.Fatalf("%d messages, more %v, the last %+v", len(page.Messages), page.HasMore, last)
	}
}

type pictureTestLocal struct{ BridgeLocal }

func (pictureTestLocal) Pictures(paths []string) []proto.Image {
	var out []proto.Image
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		mime := http.DetectContentType(raw)
		if strings.HasPrefix(mime, "image/") {
			out = append(out, proto.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(raw)})
		}
	}
	return out
}

// session.image serves user image-ref blocks from local paths, file:// URLs, and inline data URLs,
// and rejects remote URLs, missing files, and non-image items with not_found.
func TestSessionImage(t *testing.T) {
	c := newPagedChat(t)
	c.b.local = pictureTestLocal{}
	c.b.orcaOf = map[string]string{"persona_img": pagedID}

	// Minimal valid 1x1 PNG bytes.
	const pngB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	pngBytes, err := base64.StdEncoding.DecodeString(pngB64)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(pngPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(txtPath, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.j.Write("u-path", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "image-ref", "path": pngPath}}})
	c.j.Write("u-fileurl", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "image-ref", "url": "file://" + pngPath}}})
	c.j.Write("u-dataurl", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "image-ref", "url": "data:image/png;base64," + pngB64}}})
	c.j.Write("u-missing", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "image-ref", "path": filepath.Join(dir, "gone.png")}}})
	c.j.Write("u-notimg", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "image-ref", "path": txtPath}}})
	c.j.Write("u-remote", body{"kind": "message", "role": "user", "blocks": []any{body{"type": "image-ref", "url": "https://example.com/pic.png"}}})
	c.j.Write("u-text", said("user", "Just words"))

	for _, id := range []string{"1#0", "2#0", "3#0"} {
		raw, _ := json.Marshal(map[string]any{"session_id": "persona_img", "item_id": id})
		got, err := c.b.request(t.Context(), "session.image", raw)
		if err != nil {
			t.Fatalf("session.image %s: %v", id, err)
		}
		img, ok := got.(*proto.Image)
		if !ok || img == nil || img.Mime != "image/png" || img.Data != pngB64 {
			t.Fatalf("session.image %s = %#v, want PNG", id, got)
		}
	}
	for _, id := range []string{"4#0", "5#0", "6#0", "7#0", "99#0", "bad", ""} {
		raw, _ := json.Marshal(map[string]any{"session_id": "persona_img", "item_id": id})
		got, err := c.b.request(t.Context(), "session.image", raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "not_found" {
			t.Fatalf("session.image %q = (%#v, %v), want not_found", id, got, err)
		}
	}
}
