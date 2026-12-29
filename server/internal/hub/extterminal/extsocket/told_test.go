package extsocket_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/hub/extterminal/extsocket"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// toldHub is a hub with computers and pending cards; sent is what it sent the extensions again, in order.
type toldHub struct {
	owners map[string]string // by computer
	rows   map[string][]proto.Session
	cards  []proto.Interaction
	out    map[string][]sessioncache.SentRow
	over   map[*byte]bool // the connections that are not current any more
	sent   []string
}

func (h *toldHub) Owner(machine string) (string, bool) {
	owner, ok := h.owners[machine]
	return owner, ok
}
func (h *toldHub) Current(_ string, conn *byte) bool          { return !h.over[conn] }
func (h *toldHub) Rows(machine string) []proto.Session        { return h.rows[machine] }
func (h *toldHub) Cards() []proto.Interaction                 { return h.cards }
func (h *toldHub) Sent(machine string) []sessioncache.SentRow { return h.out[machine] }
func (h *toldHub) SendSessions(machine string)                { h.sent = append(h.sent, "list "+machine) }
func (h *toldHub) EndCursors()                                { h.sent = append(h.sent, "cursors") }
func (h *toldHub) SendCard(ix proto.Interaction)              { h.sent = append(h.sent, "card "+ix.ID) }
func (h *toldHub) lists(machine string)                       { h.out[machine] = make([]sessioncache.SentRow, 1) }
func (h *toldHub) did() string {
	defer func() { h.sent = nil }()
	slices.Sort(h.sent)
	return strings.Join(h.sent, ", ")
}
func ids(list ...wireids.TodoID) []wireids.TodoID { return list }

func newToldHub() *toldHub {
	return &toldHub{owners: map[string]string{"box": "m1", "mini": "m1", "far": "m2"}, rows: map[string][]proto.Session{"box": {{SessionID: "s", Todo: &proto.TodoRef{ID: "a"}}}, "mini": {{SessionID: "s", Todo: &proto.TodoRef{ID: "a"}}}}, over: map[*byte]bool{}, out: map[string][]sessioncache.SentRow{}}
}

// What is said of a computer goes with its manager and the connection it was said on. The extensions are sent the list again
// when it changed, unless a list went out with it.
func TestToldBookGoesWithTheManagerAndItsConnection(t *testing.T) {
	var b extsocket.ToldBook
	h, one, two := newToldHub(), new(byte), new(byte)
	want := func(when string, named bool, sent string) {
		t.Helper()
		if got := b.Of(h, "box").Names("a"); got != named {
			t.Errorf("%s: named %v, want %v", when, got, named)
		}
		if got := h.did(); got != sent {
			t.Errorf("%s: sent %q, want %q", when, got, sent)
		}
	}
	h.lists("box")
	b.Take(h, "box", "m1", one, ids("a"))()
	want("said with a list that did not change", true, "list box")
	b.Take(h, "box", "m1", one, ids("a"))()
	want("said again", true, "")
	taken := b.Take(h, "box", "m1", one, nil)
	h.lists("box")
	taken()
	want("taken back with a list that went out", false, "cursors")
	b.Take(h, "box", "m1", one, ids("a"))()
	h.did()
	b.Forget(h, "m1", two)
	b.Forget(h, "m2", one)
	b.ForgetOlder(h, "m1", one)
	b.ForgetOlder(h, "m2", two)
	want("another connection ended, and another manager's", true, "")
	h.owners["box"] = "m2"
	want("the computer is another manager's", false, "")
	h.owners["box"] = "m1"
	b.Forget(h, "m1", one)
	want("its connection ended", false, "cursors, list box")
	b.Take(h, "box", "m1", one, ids("a"))()
	h.did()
	b.ForgetOlder(h, "m1", two)
	want("a newer one took over", false, "cursors, list box")
	b.Take(h, "box", "m1", two, ids("a"))()
	h.did()
	b.Untell(h, "mini")
	want("a message about another computer could not be applied", true, "")
	b.Untell(h, "box")
	want("one about it", false, "cursors, list box")
	b.Take(h, "box", "m1", two, ids("a"))()
	h.did()
	dropped := b.Drop(h, "box")
	want("given to another", false, "")
	dropped()
	want("and its list is out", false, "cursors")
	h.over[one] = true
	b.Take(h, "box", "m1", one, ids("a"))()
	want("a list of a connection that was replaced while it was on the way", false, "")
	h.over[one] = false
	b.Take(h, "box", "m1", one, ids("a"))()
	h.did()
	h.over[one] = true
	b.Take(h, "box", "m1", one, nil)()
	want("one that takes a to-do back", false, "cursors, list box")
	b.Take(h, "box", "m1", two, ids("b", "c"))()
	want("to-dos no row names", false, "")
	b.Take(h, "box", "m1", two, ids("b"))()
	want("one of them taken back", false, "cursors")
	b.Take(h, "box", "m1", two, ids("a"))()
	delete(h.owners, "box")
	h.did()
	want("the hub has it no more", false, "")
}

// The titles of a card are said of the card as it was told: nothing of a frame with other titles, which a slow socket may have
// yet to send, and what comes late of an earlier occurrence nothing of a later one.
func TestToldBookTitlesAreOfTheCardAsItWasTold(t *testing.T) {
	var b extsocket.ToldBook
	h, conn, at := newToldHub(), new(byte), time.Now()
	view := b.View(h)
	b.Take(h, "box", "m1", conn, ids("shown"))
	card := func(manager, title string, at time.Time) proto.Interaction {
		return proto.Interaction{ID: "ix", Manager: manager, MachineID: "box", SessionID: "s", CreatedAt: at, TaskTitle: title, SessionTitle: title}
	}
	tell := func(ix proto.Interaction, todo wireids.TodoID) {
		b.KeepTitles(h, ix.Manager, []proto.Interaction{ix}, map[wireids.InteractionID]proto.CardTitles{"ix": {SessionTodo: todo, TaskTodo: todo}})
		h.cards = []proto.Interaction{ix}
	}
	reads := func(when string, ix proto.Interaction, want string) {
		t.Helper()
		if got, _ := view.ToldCard(ix); got.TaskTitle != want || got.SessionTitle != want {
			t.Errorf("%s: it reads %q, %q, want %q", when, got.TaskTitle, got.SessionTitle, want)
		}
	}
	before, now := card("m1", "HIDDEN", at), card("m1", "SHOWN", at)
	tell(before, "hidden")
	reads("about a to-do it is not told of", before, "")
	tell(now, "shown")
	reads("told again with another", now, "SHOWN")
	reads("the frame before", before, "")
	b.KeepTitles(h, "m1", []proto.Interaction{card("m1", "SHOWN", at.Add(-time.Minute))}, nil)
	reads("after a late one of an earlier occurrence", now, "SHOWN")
	b.KeepTitles(h, "m2", []proto.Interaction{card("m2", "HIDDEN", at)}, map[wireids.InteractionID]proto.CardTitles{"ix": {Own: true}})
	reads("after another manager's of the same id", now, "SHOWN")
	copied := now
	copied.ID, copied.MirrorOf = "copy", "ix"
	reads("its copy", copied, "SHOWN")
	h.rows["box"] = []proto.Session{{SessionID: "s", Title: "HIDDEN"}}
	if got, _ := view.ToldCard(before); got.SessionTitle != "HIDDEN" || got.TaskTitle != "" {
		t.Errorf("the title the list has for the session reads %q, its task's %q", got.SessionTitle, got.TaskTitle)
	}
	h.cards = nil
	b.KeepTitles(h, "m1", nil, nil)
	h.rows = nil
	reads("the card is over", now, "")
}

// A card is sent again when it reads otherwise, and only then.
func TestToldBookSendsTheCardsThatReadOtherwise(t *testing.T) {
	var b extsocket.ToldBook
	h, conn := newToldHub(), new(byte)
	h.cards = []proto.Interaction{{ID: "own", Manager: "m1", TodoID: "a"}, {ID: "lent", Manager: "m1", SessionTitle: "T"}, {ID: "none", Manager: "m1", TodoID: "b"}, {ID: "other", Manager: "m2", TodoID: "a"}}
	b.KeepTitles(h, "m1", h.cards[:3], map[wireids.InteractionID]proto.CardTitles{"lent": {SessionTodo: "a"}})
	want := func(when, sent string) {
		t.Helper()
		if got := h.did(); got != sent {
			t.Errorf("%s: sent %q, want %q", when, got, sent)
		}
	}
	b.Take(h, "box", "m1", conn, ids("a"))()
	want("a may be named", "card lent, card own, list box")
	b.Take(h, "mini", "m1", conn, ids("a"))()
	want("so another computer's list says", "list mini")
	b.Take(h, "box", "m1", conn, nil)()
	want("one of the two takes it back", "cursors, list box")
	b.Untell(h, "mini")
	want("so does the other", "card lent, card own, cursors, list mini")
}

// What a computer says of a session has the task it was started for, by id.
func TestToldViewOfASessionsInfo(t *testing.T) {
	var b extsocket.ToldBook
	h := newToldHub()
	view := b.View(h)
	const info, none, other = `{"cwd":"/work", "task_id":"a"}`, `{"cwd":"/work", "task_id":""}`, `["a"]`
	if got := string(view.Info(json.RawMessage(info))); strings.Contains(got, `"a"`) || !strings.Contains(got, `"/work"`) || !strings.Contains(got, `"task_id":""`) {
		t.Errorf("about a task it is not told of: %s", got)
	}
	b.Take(h, "mini", "m1", nil, ids("a"))()
	var all *extsocket.ToldView
	for _, v := range []*extsocket.ToldView{view, all} {
		for _, raw := range []string{info, none, other} {
			if got := string(v.Info(json.RawMessage(raw))); got != raw {
				t.Errorf("%s reads %s", raw, got)
			}
		}
	}
}

// A reader that is told of every to-do gets what it asks for itself.
func TestNoToldViewGivesEachAsItIs(t *testing.T) {
	var none *extsocket.ToldView
	rows, items := []proto.Session{{SessionID: "s", Todo: &proto.TodoRef{ID: "a"}}}, []proto.Item{{ID: "i", Injected: &proto.Injected{TodoID: "a"}}}
	cards := []proto.Interaction{{ID: "ix", TodoID: "a", TaskTitle: "T"}}
	if none.Rows("box", rows)[0].Todo == nil || none.Row("box", rows[0]).Todo == nil || none.Items(items)[0].Injected.TodoID != "a" || none.Cards(cards)[0].TaskTitle != "T" || none.Socket() != nil {
		t.Error("something is left out")
	}
	var b extsocket.ToldBook
	some := b.View(newToldHub())
	if some.Rows("box", rows)[0].Todo != nil || some.Row("box", rows[0]).Todo != nil || some.Items(items)[0].Injected.TodoID != "" || some.Cards(slices.Clone(cards))[0].TaskTitle != "" || some.Socket() == nil {
		t.Error("an extension is told although nothing was said")
	}
	if rows[0].Todo == nil || items[0].Injected.TodoID != "a" {
		t.Error("what was given is changed")
	}
}

// toctouToldHost lets a test flip Current from true (pre-write) to false (post-write)
// and inject a concurrent live Take between the two checks.
type toctouToldHost struct {
	*toldHub
	interceptConn *byte
	onFirstCheck  func()
	checked       int
}

func (h *toctouToldHost) Current(manager string, conn *byte) bool {
	if conn == h.interceptConn {
		h.checked++
		if h.checked == 1 {
			if h.onFirstCheck != nil {
				h.onFirstCheck()
			}
			return true
		}
		return false
	}
	return h.toldHub.Current(manager, conn)
}

func TestToldBookStaleConnectionTakePreservesLiveEntry(t *testing.T) {
	t.Run("stale connection after live takeover does not wipe or notify", func(t *testing.T) {
		var b extsocket.ToldBook
		h, stale, live := newToldHub(), new(byte), new(byte)
		h.cards = []proto.Interaction{{ID: "ix", Manager: "m1", TodoID: "a"}}

		b.Take(h, "box", "m1", live, ids("a"))()
		h.did()

		h.over[stale] = true
		b.Take(h, "box", "m1", stale, ids("b"))()
		if !b.Of(h, "box").Names("a") || b.Of(h, "box").Names("b") {
			t.Fatalf("after stale Take(b): names(a)=%v names(b)=%v, want true/false", b.Of(h, "box").Names("a"), b.Of(h, "box").Names("b"))
		}
		if sent := h.did(); sent != "" {
			t.Fatalf("stale Take(b) spuriously notified %q", sent)
		}

		b.Take(h, "box", "m1", stale, nil)()
		if !b.Of(h, "box").Names("a") {
			t.Fatal("stale Take(nil) wiped live connection entry")
		}
		if sent := h.did(); sent != "" {
			t.Fatalf("stale Take(nil) spuriously notified %q", sent)
		}
	})

	t.Run("TOCTOU stale connection restores concurrent live takeover", func(t *testing.T) {
		var b extsocket.ToldBook
		base, stale, live := newToldHub(), new(byte), new(byte)
		h := &toctouToldHost{
			toldHub:       base,
			interceptConn: stale,
		}
		h.onFirstCheck = func() {
			base.over[stale] = true
			b.Take(base, "box", "m1", live, ids("a"))()
			base.did()
		}

		b.Take(h, "box", "m1", stale, ids("b"))()
		if h.checked < 2 {
			t.Fatalf("expected both pre- and post-write Current checks, got %d", h.checked)
		}
		if !b.Of(base, "box").Names("a") || b.Of(base, "box").Names("b") {
			t.Fatalf("after TOCTOU stale Take: names(a)=%v names(b)=%v, want true/false", b.Of(base, "box").Names("a"), b.Of(base, "box").Names("b"))
		}
		if sent := base.did(); sent != "" {
			t.Fatalf("TOCTOU stale Take spuriously notified %q", sent)
		}
	})

	t.Run("non-owner manager Take does not clobber current owner", func(t *testing.T) {
		var b extsocket.ToldBook
		h, conn1, conn2 := newToldHub(), new(byte), new(byte)
		h.owners["box"] = "m2"
		b.Take(h, "box", "m2", conn2, ids("a"))()
		h.did()

		b.Take(h, "box", "m1", conn1, ids("b"))()
		if !b.Of(h, "box").Names("a") || b.Of(h, "box").Names("b") {
			t.Fatalf("non-owner Take clobbered live owner: names(a)=%v names(b)=%v", b.Of(h, "box").Names("a"), b.Of(h, "box").Names("b"))
		}
		if sent := h.did(); sent != "" {
			t.Fatalf("non-owner Take spuriously notified %q", sent)
		}
	})
}

func TestToldBookOwnershipTransferNotifiesSameTodos(t *testing.T) {
	var b extsocket.ToldBook
	h, conn1, conn2 := newToldHub(), new(byte), new(byte)
	h.cards = []proto.Interaction{{ID: "ix2", Manager: "m2", TodoID: "a"}}

	b.Take(h, "box", "m1", conn1, ids("a"))()
	h.did()

	// Ownership moves to m2 without Drop; Of(h, "box") is now empty for m2.
	h.owners["box"] = "m2"
	if b.Of(h, "box").Names("a") {
		t.Fatal("before m2 Take: expected empty visibility")
	}

	// m2 reports the same todo set {"a"}; visibility changes from {} to {"a"}, so
	// extensions must be sent both the list and m2's pending card.
	b.Take(h, "box", "m2", conn2, ids("a"))()
	if !b.Of(h, "box").Names("a") {
		t.Fatal("after m2 Take: expected todo a to be named")
	}
	if got := h.did(); got != "card ix2, list box" {
		t.Fatalf("after ownership transfer Take(a): sent %q, want %q", got, "card ix2, list box")
	}

	// Conversely, if ownership moves back to m1 and m1 reports empty, visibility
	// was already empty for m1, so no spurious cursors or card updates should fire.
	h.owners["box"] = "m1"
	b.Take(h, "box", "m1", conn1, nil)()
	if got := h.did(); got != "" {
		t.Fatalf("after ownership transfer Take(nil): sent %q, want empty", got)
	}
}

func TestToldBookStateMachineProperties(t *testing.T) {
	machines := []string{"box", "mini"}
	managers := []string{"m1", "m2"}
	allTodos := []wireids.TodoID{"a", "b", "c"}

	rapid.Check(t, func(rt *rapid.T) {
		var b extsocket.ToldBook
		h := &toldHub{
			owners: map[string]string{"box": "m1", "mini": "m2"},
			rows: map[string][]proto.Session{
				"box":  {{SessionID: "s1", Todo: &proto.TodoRef{ID: "a"}}, {SessionID: "s2", Todo: &proto.TodoRef{ID: "b"}}},
				"mini": {{SessionID: "s3", Todo: &proto.TodoRef{ID: "a"}}, {SessionID: "s4", Todo: &proto.TodoRef{ID: "c"}}},
			},
			over: map[*byte]bool{},
			out:  map[string][]sessioncache.SentRow{},
		}
		conns := map[string][]*byte{
			"m1": {new(byte), new(byte), new(byte)},
			"m2": {new(byte), new(byte), new(byte)},
		}
		curConn := map[string]int{"m1": 0, "m2": 0}
		for _, mgr := range managers {
			for i, c := range conns[mgr] {
				h.over[c] = i != curConn[mgr]
			}
		}

		type storedEntry struct {
			told    sessioncache.Told
			manager string
			conn    *byte
			present bool
		}
		model := map[string]storedEntry{}
		modelVisible := func(machine string) sessioncache.Told {
			e := model[machine]
			owner, ok := h.owners[machine]
			if !e.present || !ok || owner != e.manager {
				return sessioncache.Told{}
			}
			return e.told
		}
		assertMatchesModel := func(step int, op string) {
			for _, m := range machines {
				got := b.Of(h, m)
				want := modelVisible(m)
				if !got.Same(want) {
					rt.Fatalf("step %d (%s): machine %s Of mismatch: got %v, want %v", step, op, m, got, want)
				}
			}
		}

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0, 1: // Take from any manager and any connection (current or stale)
				machine := rapid.SampledFrom(machines).Draw(rt, "machine")
				mgr := rapid.SampledFrom(managers).Draw(rt, "mgr")
				cidx := rapid.IntRange(0, len(conns[mgr])-1).Draw(rt, "cidx")
				conn := conns[mgr][cidx]
				var todoList []wireids.TodoID
				for _, id := range allTodos {
					if rapid.Bool().Draw(rt, "has_"+string(id)) {
						todoList = append(todoList, id)
					}
				}
				beforeVis := modelVisible(machine)
				isCurrent := !h.over[conn]
				owner, listed := h.owners[machine]
				isValid := isCurrent && listed && owner == mgr

				b.Take(h, machine, mgr, conn, todoList)()
				sent := h.did()

				if isValid {
					nowTold := sessioncache.ToldOf(todoList)
					model[machine] = storedEntry{told: nowTold, manager: mgr, conn: conn, present: true}
					if !nowTold.Has(beforeVis) && !strings.Contains(sent, "cursors") {
						rt.Fatalf("step %d (Take valid): expected cursors when shrinking visibility, got %q", step, sent)
					}
					if !beforeVis.Alike(nowTold, h.rows[machine]) && !strings.Contains(sent, "list "+machine) {
						rt.Fatalf("step %d (Take valid): expected list %s when rows visibility changed, got %q", step, machine, sent)
					}
				} else {
					cur := model[machine]
					if cur.present && cur.manager == mgr && cur.conn == conn {
						delete(model, machine)
					} else if sent != "" {
						rt.Fatalf("step %d (Take stale/non-owner): unexpected notifications %q", step, sent)
					}
				}
				assertMatchesModel(step, "Take")

			case 2: // Switch current connection for a manager (optionally ForgetOlder)
				mgr := rapid.SampledFrom(managers).Draw(rt, "mgr")
				next := (curConn[mgr] + 1) % len(conns[mgr])
				h.over[conns[mgr][curConn[mgr]]] = true
				curConn[mgr] = next
				h.over[conns[mgr][next]] = false
				if rapid.Bool().Draw(rt, "forgetOlder") {
					b.ForgetOlder(h, mgr, conns[mgr][next])
					h.did()
					for m, e := range model {
						if e.present && e.manager == mgr && e.conn != conns[mgr][next] {
							delete(model, m)
						}
					}
				}
				assertMatchesModel(step, "SwitchConn")

			case 3: // Forget a specific connection
				mgr := rapid.SampledFrom(managers).Draw(rt, "mgr")
				cidx := rapid.IntRange(0, len(conns[mgr])-1).Draw(rt, "cidx")
				conn := conns[mgr][cidx]
				b.Forget(h, mgr, conn)
				h.did()
				for m, e := range model {
					if e.present && e.manager == mgr && e.conn == conn {
						delete(model, m)
					}
				}
				assertMatchesModel(step, "Forget")

			case 4: // Transfer machine ownership (optionally Drop)
				machine := rapid.SampledFrom(machines).Draw(rt, "machine")
				newOwner := rapid.SampledFrom(managers).Draw(rt, "newOwner")
				if rapid.Bool().Draw(rt, "drop") {
					b.Drop(h, machine)()
					h.did()
					delete(model, machine)
				}
				h.owners[machine] = newOwner
				assertMatchesModel(step, "TransferOwner")

			case 5: // Untell a machine
				machine := rapid.SampledFrom(machines).Draw(rt, "machine")
				b.Untell(h, machine)
				h.did()
				delete(model, machine)
				assertMatchesModel(step, "Untell")
			}
		}
	})
}

func TestToldViewOf(t *testing.T) {
	var nilView *extsocket.ToldView
	if !nilView.Of("m1").Same(sessioncache.Told{}) {
		t.Fatal("nil ToldView.Of must return empty Told")
	}
	var b extsocket.ToldBook
	h := &toldHub{owners: map[string]string{"m1": "assistant"}}
	conn := new(byte)
	b.Take(h, "m1", "assistant", conn, ids("todo_1"))()
	view := b.View(h)
	got := view.Of("m1")
	if !got.Names("todo_1") || got.Names("todo_2") {
		t.Fatalf("ToldView.Of returned unexpected set: names(todo_1)=%v names(todo_2)=%v", got.Names("todo_1"), got.Names("todo_2"))
	}
}
