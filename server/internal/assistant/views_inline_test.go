package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInlineViewsUseOnlyTrustedAssistantItems(t *testing.T) {
	connection := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, connection, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	f := newFakeHub().withMachine()
	conversation := "inline-" + randomHex(8)
	f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true}, proto.Session{SessionID: "ordinary", Assistant: false})
	s := newServiceOn(t, f, database)
	card := `{"fallback":"Choose","sections":[{"items":[{"type":"button","title":"Yes","action":{"id":"yes","reply":"Trusted inline reply"}}]}]}`
	text := "```persona-view\ninvalid\n```\n~~~persona-view\n" + card + "\n~~~\n"
	items := []proto.Item{
		{ID: "user#0", Role: "user", Kind: proto.KindText, Text: text},
		{ID: "tool#0", Role: "assistant", Kind: proto.KindToolResult, Text: text},
		{ID: "example#0", Role: "assistant", Kind: proto.KindText, Text: "````markdown\n```persona-view\n" + card + "\n```\n````"},
		{ID: "partial#0", Role: "assistant", Kind: proto.KindText, Text: "```persona-view\n" + card},
		{ID: "truncated#0", Role: "assistant", Kind: proto.KindText, Text: text, FullSize: 100000},
		{ID: "trusted#0", Role: "assistant", Kind: proto.KindText, Text: text},
	}
	s.SessionItems(ctx, SessionItems{MachineID: "server", SessionID: conversation, Items: items})
	keys, err := database.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || len(keys) != 1 || keys[0] != "trusted#0/1" {
		t.Fatalf("keys %v %v", keys, err)
	}
	if strings.Count(f.eventTypes(), "assistant_view_block") != 1 {
		t.Fatalf("registration events %q", f.eventTypes())
	}
	s.SessionItems(ctx, SessionItems{MachineID: "server", SessionID: conversation, Items: items})
	if strings.Count(f.eventTypes(), "assistant_view_block") != 1 {
		t.Fatalf("replay broadcast another registration: %q", f.eventTypes())
	}
	s.SessionItems(ctx, SessionItems{MachineID: "server", SessionID: "ordinary", Items: items})
	keys, err = database.AssistantViewBlockKeys(ctx, "ordinary")
	if err != nil || len(keys) != 0 {
		t.Fatalf("ordinary keys %v %v", keys, err)
	}
	path := "/api/v1/assistant/conversations/" + conversation + "/views/" + url.PathEscape("trusted#0/1") + "/actions"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(`{"action":"yes","client_msg_id":"client"}`)))
	if w.Code != 200 {
		t.Fatalf("escaped key submit %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		a, err := database.AssistantViewAction(ctx, conversation, "trusted#0/1")
		if err != nil {
			t.Fatal(err)
		}
		if a != nil && a.Status != "pending" {
			if !strings.HasPrefix(a.Text, "Trusted inline reply") {
				t.Fatalf("message %q", a.Text)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inline action delivery did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Source errors are diagnostics, not another executable view; valid content retains its block index.
	feedback, err := database.PeekAssistantViewErrors(ctx, conversation, "server", 5)
	if err != nil || len(feedback) < 1 {
		t.Fatalf("feedback %v %v", feedback, err)
	}
	var action map[string]any
	if json.Unmarshal(w.Body.Bytes(), &action) != nil || action["action"] == nil {
		t.Fatal("no action result")
	}
}

type inlineFullHub struct {
	*fakeHub
	full proto.Item
}

func (h inlineFullHub) DeviceCall(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	if p.Method == "session.item" {
		return json.Marshal(h.full)
	}
	return h.fakeHub.DeviceCall(ctx, p)
}

func TestInlineTurnRegistersWithoutAnAppAndReadsFullText(t *testing.T) {
	connection := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, connection, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	f := newFakeHub().withMachine()
	conversation := "unwatched-" + randomHex(8)
	f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true}, proto.Session{SessionID: "ordinary"})
	f.setItems(proto.Item{ID: "long#0", Role: "assistant", Kind: proto.KindText, Text: "A long conclusion before the card", FullSize: 100000})
	h := inlineFullHub{fakeHub: f, full: proto.Item{ID: "long#0", Role: "assistant", Kind: proto.KindText, Text: "Conclusion\n```persona-view\n{\"fallback\":\"Finished\",\"sections\":[]}\n```\n"}}
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return database }, Logf: testLogf(t)}))
	ref := SessionRef{MachineID: "server", SessionID: conversation}
	s.registerInlineTurn(ctx, SessionRef{MachineID: "server", SessionID: "ordinary"})
	keys, err := database.AssistantViewBlockKeys(ctx, "ordinary")
	if err != nil || len(keys) != 0 {
		t.Fatalf("ordinary turn keys %v %v", keys, err)
	}
	s.registerInlineTurn(ctx, ref)
	keys, err = database.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || len(keys) != 1 || keys[0] != "long#0/0" {
		t.Fatalf("full reply keys %v %v", keys, err)
	}
}

type memViewError struct {
	errors    []string
	reported  bool
	createdAt time.Time
}

type memInlineViewStore struct {
	*memStore
	vmu                  sync.Mutex
	blocks               map[string]map[string]db.AssistantViewBlockRow
	viewErrs             map[[3]string]*memViewError
	passMarks            map[[2]string]time.Time
	failRegisterKey      string
	registrationAttempts []string
	errorWrites          int
}

var (
	_ Store           = (*memInlineViewStore)(nil)
	_ inlineViewStore = (*memInlineViewStore)(nil)
)

func newMemInlineViewStore() *memInlineViewStore {
	return &memInlineViewStore{
		memStore:  &memStore{},
		blocks:    map[string]map[string]db.AssistantViewBlockRow{},
		viewErrs:  map[[3]string]*memViewError{},
		passMarks: map[[2]string]time.Time{},
	}
}

func (m *memInlineViewStore) RegisterAssistantViewBlock(_ context.Context, row db.AssistantViewBlockRow) (bool, error) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.registrationAttempts = append(m.registrationAttempts, row.Key)
	if m.failRegisterKey != "" && row.Key == m.failRegisterKey {
		m.failRegisterKey = ""
		return false, errors.New("transient block store failure")
	}
	conv := m.blocks[row.Conversation]
	if conv == nil {
		conv = map[string]db.AssistantViewBlockRow{}
		m.blocks[row.Conversation] = conv
	}
	if _, exists := conv[row.Key]; exists {
		return false, nil
	}
	conv[row.Key] = row
	return true, nil
}

func (m *memInlineViewStore) AssistantViewBlockKeys(_ context.Context, conversation string) ([]string, error) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	conv := m.blocks[conversation]
	out := make([]string, 0, len(conv))
	for k := range conv {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

func (m *memInlineViewStore) block(conversation, key string) (db.AssistantViewBlockRow, bool) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	row, ok := m.blocks[conversation][key]
	return row, ok
}

func (m *memInlineViewStore) RecordAssistantViewErrors(_ context.Context, conversation, machine, item string, problems []string, at time.Time) error {
	if conversation == "" || machine == "" || item == "" {
		return nil
	}
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.errorWrites++
	scope := [2]string{conversation, machine}
	if len(problems) == 0 {
		if at.IsZero() {
			if row := m.viewErrs[[3]string{conversation, machine, item}]; row != nil {
				row.reported = true
			}
			return nil
		}
		if cur := m.passMarks[scope]; at.After(cur) {
			m.passMarks[scope] = at
		}
		for k, row := range m.viewErrs {
			if k[0] == conversation && k[1] == machine && !row.reported && (k[2] == item || row.createdAt.Before(at)) {
				row.reported = true
			}
		}
		return nil
	}
	passed := m.passMarks[scope]
	if passed.IsZero() {
		passed = time.Unix(0, 0).UTC()
	}
	redone := !at.IsZero() && !at.After(passed)
	key := [3]string{conversation, machine, item}
	if existing := m.viewErrs[key]; existing != nil {
		if slices.Equal(existing.errors, problems) {
			return nil
		}
		existing.errors = slices.Clone(problems)
		existing.reported = redone
		return nil
	}
	m.viewErrs[key] = &memViewError{errors: slices.Clone(problems), reported: redone, createdAt: at}
	return nil
}

func (m *memInlineViewStore) pendingViewErrorItems(conversation, machine string) []string {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	var out []string
	for k, row := range m.viewErrs {
		if k[0] == conversation && k[1] == machine && !row.reported {
			out = append(out, k[2])
		}
	}
	slices.Sort(out)
	return out
}

func (m *memInlineViewStore) ackViewErrorItem(conversation, machine, item string) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	if row := m.viewErrs[[3]string{conversation, machine, item}]; row != nil {
		row.reported = true
	}
}

// runtimePageTurns mirrors runtime-sdk/lib/items.js page() and node/agypane.go:
// every user text/image item (including background task wakes, reminders, and relays) counts as a turn,
// capped at 10 turns.
func runtimePageTurns(items []proto.Item, turns int) []proto.Item {
	if turns <= 0 {
		return slices.Clone(items)
	}
	want := min(turns, 10)
	seen := 0
	start := 0
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) &&
			!(i > 0 && items[i-1].Role == "user" && items[i-1].Seq == it.Seq) {
			seen++
			if seen == want {
				start = i
				break
			}
		}
	}
	return slices.Clone(items[start:])
}

func (m *memInlineViewStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

const antigravityInlineCard = "```persona-view\n" +
	`{"fallback":"Choose","sections":[{"items":[{"type":"row","title":"Use option A","action":{"id":"choose-a","reply":"Use option A"}}]}]}` + "\n```"

func TestAntigravityInlineTurnRecoversLateExport(t *testing.T) {
	for _, priorTurns := range []bool{false, true} {
		name := "first turn"
		if priorTurns {
			name = "follow-up already visible"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				f := newFakeHub().withMachine()
				f.ownModels = true
				st := newMemInlineViewStore()
				s := newServiceOn(t, f, st)
				r := SessionRef{MachineID: "server", SessionID: "agy-fixture"}
				f.setSessions(r.MachineID, proto.Session{SessionID: r.SessionID, Assistant: true, Status: proto.StatusDone, Rev: 8})
				final := proto.Item{ID: "8@0123456789abcdef0123#1", Seq: 8, TS: time.Now(), Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard}
				temporary := final
				temporary.ID = "8@abcdef0123456789abcd#0"
				var exported atomic.Bool
				f.page = func(turns int) []proto.Item {
					if priorTurns && turns == 1 {
						return nil
					}
					if exported.Load() {
						return []proto.Item{final}
					}
					return []proto.Item{temporary}
				}
				s.registerInlineTurn(ctx, r)
				s.registerInlineTurnSettled(ctx, r.MachineID, r.SessionID)
				elapse(5 * time.Second) // after the original settle read and first retry
				key := wire.AssistantBlockKey(final.ID, 0)
				if keys, _ := st.AssistantViewBlockKeys(ctx, r.SessionID); slices.Contains(keys, key) {
					t.Fatalf("exported key acknowledged before export: %v", keys)
				}
				exported.Store(true) // same session revision, no app watch or list event
				elapse(15 * time.Second)
				if keys, _ := st.AssistantViewBlockKeys(ctx, r.SessionID); !slices.Contains(keys, key) {
					t.Fatalf("missing final key after retry: %v", keys)
				}
				row, ok := st.block(r.SessionID, key)
				if !ok || row.ItemID != final.ID || row.MachineID != r.MachineID {
					t.Fatalf("wrong registration provenance: %+v", row)
				}
				view, err := wire.ParseAssistantView(row.View)
				if err != nil {
					t.Fatal(err)
				}
				if text, _, err := viewReplyMessage(view, key, viewActionInput{Action: "choose-a"}); err != nil || !strings.HasPrefix(text, "Use option A") {
					t.Fatalf("declared reply: %q, %v", text, err)
				}
				if _, _, err := viewReplyMessage(view, key, viewActionInput{Action: "undeclared"}); err == nil {
					t.Fatal("accepted an undeclared action")
				}
				events := f.eventTypes()
				s.reconcileInlineTurn(ctx, r)
				if got := f.eventTypes(); got != events {
					t.Fatalf("replay broadcast again: %q -> %q", events, got)
				}
			})
		})
	}
}

func TestInlineViewPageRepairsHistoricalCardAndFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		f := newFakeHub().withMachine()
		f.ownModels = true
		st := newMemInlineViewStore()
		s := newServiceOn(t, f, st)
		bus := newNoticeBus(t, s).b
		f.setSessions("server",
			proto.Session{SessionID: "agy-history", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "agy-working", Assistant: true, Status: proto.StatusWorking},
			proto.Session{SessionID: "agy-ordinary", Status: proto.StatusIdle},
		)
		card := proto.Item{ID: "7@abcdef0123456789abcd#1", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard}
		for _, sid := range []string{"agy-history", "agy-working", "agy-ordinary"} {
			p := SessionItems{MachineID: "server", SessionID: sid, Items: []proto.Item{
				card, {ID: "user-text", Role: "user", Kind: proto.KindText, Text: antigravityInlineCard},
			}}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := bus.event(ctx, busEvent{name: assistantwire.EventInlineViewPage, params: raw}); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Wait()
			w := serve(s, "GET", "/api/v1/assistant/conversations/"+sid+"/feed", "")
			var feed struct {
				Keys []string `json:"view_blocks"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &feed) != nil {
				t.Fatalf("feed for %s: %d %s", sid, w.Code, w.Body.String())
			}
			var want []string
			if sid == "agy-history" {
				want = []string{wire.AssistantBlockKey(card.ID, 0)}
			}
			if !slices.Equal(feed.Keys, want) {
				t.Fatalf("feed for %s: keys %v, want %v", sid, feed.Keys, want)
			}
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 1 {
			t.Fatalf("historical card ack count = %d, want 1", got)
		}
	})
}

func TestInlineViewPageRepairsWithoutRecordingErrors(t *testing.T) {
	f := newFakeHub().withMachine()
	st := newMemInlineViewStore()
	s := newServiceOn(t, f, st)
	const sid = "history-with-invalid-view"
	f.setSessions("server", proto.Session{SessionID: sid, Assistant: true, Status: proto.StatusDone})
	full := proto.Item{
		ID: "reply#0", Role: "assistant", Kind: proto.KindText,
		Text: "```persona-view\ninvalid JSON\n```\n\n" + antigravityInlineCard,
	}
	f.answerNode("session.item", func(string, json.RawMessage) (any, error) { return full, nil })
	preview := full
	preview.FullSize = len(full.Text)
	preview.Text = ""
	p := SessionItems{MachineID: "server", SessionID: sid, Items: []proto.Item{preview}}
	s.repairInlineViewPage(t.Context(), p)
	if got, _ := st.AssistantViewBlockKeys(t.Context(), sid); !slices.Equal(got, []string{"reply#0/1"}) {
		t.Fatalf("registered keys = %v, want the valid block at index 1", got)
	}
	if st.errorWrites != 0 {
		t.Fatalf("history repair wrote view errors %d times", st.errorWrites)
	}
	s.registerInlineViews(t.Context(), p)
	if got := st.pendingViewErrorItems(sid, "server"); !slices.Equal(got, []string{"reply#0"}) {
		t.Fatalf("live scan must still report the invalid full-text block: %v", got)
	}
}

func TestInlineViewPageSkipsKnownKeysAndRegistersMissingBlocks(t *testing.T) {
	f := newFakeHub().withMachine()
	st := newMemInlineViewStore()
	s := newServiceOn(t, f, st)
	const sid = "history-with-known-view"
	f.setSessions("server", proto.Session{SessionID: sid, Assistant: true, Status: proto.StatusInterrupted})
	p := SessionItems{MachineID: "server", SessionID: sid, Items: []proto.Item{{
		ID: "reply#0", Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard,
	}}}
	s.repairInlineViewPage(t.Context(), p)
	p.Items[0].Text += "\n\n" + antigravityInlineCard
	s.repairInlineViewPage(t.Context(), p)
	s.repairInlineViewPage(t.Context(), p)
	want := []string{"reply#0/0", "reply#0/1"}
	if !slices.Equal(st.registrationAttempts, want) {
		t.Fatalf("registration attempts = %v, want %v", st.registrationAttempts, want)
	}
}

func TestInlineTurnRegistersFinalIDAfterSettleAndIsIdempotent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		st := newMemInlineViewStore()
		s := newServiceOn(t, f, st)
		t.Cleanup(func() {
			if q := s.fleet.q.ch; q != nil {
				close(q)
			}
		})
		const delay = time.Minute
		f.mu.Lock()
		f.hello.DoneDelayMS = delay.Milliseconds()
		f.mu.Unlock()

		ctx := context.Background()
		conversation := "agy-settle-test"
		f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true, Status: proto.StatusDone})
		card := `{"fallback":"Choose","sections":[{"items":[{"type":"button","title":"Yes","action":{"id":"yes","reply":"Choose yes"}}]}]}`
		text := "Options:\n```persona-view\n" + card + "\n```\n"

		// At TurnEnded, agy has only the temporary unexported item id (before native transcript flush).
		f.setItems(proto.Item{ID: "1785#0", Seq: 1785, Role: "assistant", Kind: proto.KindText, Text: text})
		s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: conversation})
		synctest.Wait()

		keys, err := st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0"}) {
			t.Fatalf("after TurnEnded: keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 1 {
			t.Fatalf("after TurnEnded: assistant_view_block count=%d, want 1 (%q)", got, f.eventTypes())
		}

		// Native transcript flushes with the final persisted item id before settleDelay elapses.
		f.setItems(proto.Item{ID: "1790@abcd#1", Seq: 1790, Role: "assistant", Kind: proto.KindText, Text: text})
		elapse(delay - time.Millisecond)
		keys, err = st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0"}) {
			t.Fatalf("before settleDelay: keys=%v err=%v", keys, err)
		}

		// Once settleDelay elapses, afterSettle registers the final persisted item id and broadcasts it once.
		elapse(time.Millisecond)
		keys, err = st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0", "1790@abcd#1/0"}) {
			t.Fatalf("after settleDelay: keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 2 {
			t.Fatalf("after settleDelay: assistant_view_block count=%d, want 2 (%q)", got, f.eventTypes())
		}

		// Re-running registration for the same final item id is idempotent and broadcasts no duplicate event.
		s.registerInlineTurnSettled(ctx, "server", conversation)
		keys, err = st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0", "1790@abcd#1/0"}) {
			t.Fatalf("after idempotent replay: keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 2 {
			t.Fatalf("after idempotent replay: assistant_view_block count=%d, want 2 (%q)", got, f.eventTypes())
		}
	})
}

func TestInlineTurnRegistersPreviousTurnFinalIDAfterImmediateBackgroundWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		st := newMemInlineViewStore()
		s := newServiceOn(t, f, st)
		t.Cleanup(func() {
			if q := s.fleet.q.ch; q != nil {
				close(q)
			}
		})
		const delay = time.Minute
		f.mu.Lock()
		f.hello.DoneDelayMS = delay.Milliseconds()
		f.mu.Unlock()

		ctx := context.Background()
		conversation := "agy-bg-wake-inline-view"
		f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true, Status: proto.StatusDone})
		card := `{"fallback":"Choose","sections":[{"items":[{"type":"button","title":"Yes","action":{"id":"yes","reply":"Choose yes"}}]}]}`
		cardText := "Options:\n```persona-view\n" + card + "\n```\n"
		tA := time.Now().UTC()

		var mu sync.Mutex
		var transcript []proto.Item
		var sawInlineWindow bool
		setTranscript := func(items ...proto.Item) {
			mu.Lock()
			transcript = slices.Clone(items)
			mu.Unlock()
		}
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				Turns      int  `json:"turns"`
				LazyImages bool `json:"lazy_images"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			items := runtimePageTurns(transcript, p.Turns)
			if p.Turns == inlineViewTurns && p.LazyImages {
				sawInlineWindow = true
			}
			mu.Unlock()
			return map[string]any{"items": items}, nil
		})

		// Turn A ends with an inline persona-view card under its temporary unexported item id.
		turnAUser := proto.Item{ID: "1784#0", Seq: 1784, Role: "user", Kind: proto.KindText, TS: tA.Add(-time.Second), Text: "What should we pick?"}
		turnATemp := proto.Item{ID: "1785#0", Seq: 1785, Role: "assistant", Kind: proto.KindText, TS: tA, Text: cardText}
		setTranscript(turnAUser, turnATemp)

		s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: conversation})
		synctest.Wait()

		keys, err := st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0"}) {
			t.Fatalf("after Turn A ended: keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 1 {
			t.Fatalf("after Turn A ended: assistant_view_block count=%d, want 1 (%q)", got, f.eventTypes())
		}

		// Seconds later (before Turn A flushes or settles), a background task wake starts and finishes Turn B.
		turnBUser := proto.Item{ID: "1786#0", Seq: 1786, Role: "user", Kind: proto.KindText, Wake: true, TS: tA.Add(2 * time.Second), Text: "Background task finished."}
		turnBReply := proto.Item{ID: "1787#0", Seq: 1787, Role: "assistant", Kind: proto.KindText, TS: tA.Add(3 * time.Second), Text: "Noted the background task update."}
		setTranscript(turnAUser, turnATemp, turnBUser, turnBReply)

		elapse(3 * time.Second)
		s.TurnEnded(ctx, SessionRef{MachineID: "server", SessionID: conversation})
		synctest.Wait()

		// Turn A has not flushed yet, so rescanning [Turn A (temp), Turn B] is idempotent with no duplicate event.
		keys, err = st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0"}) {
			t.Fatalf("after Turn B ended (before flush): keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 1 {
			t.Fatalf("after Turn B ended (before flush): assistant_view_block count=%d, want 1 (%q)", got, f.eventTypes())
		}

		// Turn A's native transcript flushes with its final persisted item id, and another reminder wake (Turn C) lands
		// before Turn A's settleDelay elapses.
		turnAFinal := proto.Item{ID: "1790@abcd#1", Seq: 1790, Role: "assistant", Kind: proto.KindText, TS: tA, Text: cardText}
		turnCUser := proto.Item{ID: "1791#0", Seq: 1791, Role: "user", Kind: proto.KindText, Wake: true, TS: tA.Add(10 * time.Second), Text: "Reminder due."}
		turnCReply := proto.Item{ID: "1792#0", Seq: 1792, Role: "assistant", Kind: proto.KindText, TS: tA.Add(11 * time.Second), Text: "Reminder acknowledged."}
		flushed := []proto.Item{turnAUser, turnAFinal, turnBUser, turnBReply, turnCUser, turnCReply}
		setTranscript(flushed...)

		// Confirm the root cause: requesting only turns:1 omits Turn A's final persisted item id completely.
		for _, it := range runtimePageTurns(flushed, 1) {
			if it.ID == turnAFinal.ID {
				t.Fatalf("turns:1 unexpectedly included %s; test setup did not reproduce the bug", turnAFinal.ID)
			}
		}

		// Turn A's settleDelay elapses: registerInlineTurnSettled scans recent turns and registers Turn A's final id.
		elapse(delay - 3*time.Second)
		keys, err = st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0", "1790@abcd#1/0"}) {
			t.Fatalf("after Turn A settleDelay: keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 2 {
			t.Fatalf("after Turn A settleDelay: assistant_view_block count=%d, want 2 (%q)", got, f.eventTypes())
		}
		origRow, ok := st.block(conversation, "1790@abcd#1/0")
		if !ok {
			t.Fatal("missing final registered block row")
		}

		// Turn B's settleDelay elapses and an explicit replay runs: fully idempotent, no duplicate broadcasts or edits.
		elapse(3 * time.Second)
		s.registerInlineTurnSettled(ctx, "server", conversation)
		keys, err = st.AssistantViewBlockKeys(ctx, conversation)
		if err != nil || !slices.Equal(keys, []string{"1785#0/0", "1790@abcd#1/0"}) {
			t.Fatalf("after Turn B settleDelay and replay: keys=%v err=%v", keys, err)
		}
		if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 2 {
			t.Fatalf("after Turn B settleDelay and replay: assistant_view_block count=%d, want 2 (%q)", got, f.eventTypes())
		}
		afterRow, ok := st.block(conversation, "1790@abcd#1/0")
		if !ok || !afterRow.CreatedAt.Equal(origRow.CreatedAt) || string(afterRow.View) != string(origRow.View) {
			t.Fatalf("rescan mutated stored block: before=%+v after=%+v", origRow, afterRow)
		}
		mu.Lock()
		usedWindow := sawInlineWindow
		mu.Unlock()
		if !usedWindow {
			t.Fatalf("expected registerInlineTurn to request turns=%d with lazy_images=true", inlineViewTurns)
		}
	})
}

func TestInlineTurnMultiTurnRescanIdempotentForErrorsAndBlocks(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	st := newMemInlineViewStore()
	s := newServiceOn(t, f, st)
	conversation := "multi-turn-idempotent"
	f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true, Status: proto.StatusDone})
	ref := SessionRef{MachineID: "server", SessionID: conversation}

	validCard := "```persona-view\n{\"fallback\":\"Pick\",\"sections\":[{\"items\":[{\"type\":\"button\",\"title\":\"OK\",\"action\":{\"id\":\"ok\",\"reply\":\"OK\"}}]}]}\n```\n"
	invalidCard := "```persona-view\n{\"sections\":[]}\n```\n"
	t0 := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)

	var mu sync.Mutex
	var transcript []proto.Item
	setTranscript := func(items ...proto.Item) {
		mu.Lock()
		transcript = slices.Clone(items)
		mu.Unlock()
	}
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Turns int `json:"turns"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		items := runtimePageTurns(transcript, p.Turns)
		mu.Unlock()
		return map[string]any{"items": items}, nil
	})

	// Turn 1: valid card at t0.
	turn1 := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0.Add(-time.Second), Text: "turn 1"},
		{ID: "turn1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: validCard},
	}
	setTranscript(turn1...)
	s.registerInlineTurn(ctx, ref)

	origBlock, ok := st.block(conversation, "turn1#0/0")
	if !ok {
		t.Fatal("turn1#0/0 not registered")
	}
	if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 1 {
		t.Fatalf("after Turn 1: events=%d want 1", got)
	}

	// Turn 2: invalid card at t0+1m. Rescanning [Turn 1, Turn 2] must NOT let Turn 1 clear Turn 2's error.
	turn2 := []proto.Item{
		{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(59 * time.Second), Text: "turn 2"},
		{ID: "turn2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: invalidCard},
	}
	setTranscript(append(slices.Clone(turn1), turn2...)...)
	s.registerInlineTurn(ctx, ref)
	s.registerInlineTurnSettled(ctx, "server", conversation)

	if got := st.pendingViewErrorItems(conversation, "server"); !slices.Equal(got, []string{"turn2#0"}) {
		t.Fatalf("pending errors after Turn 2 rescan=%v, want [turn2#0]", got)
	}
	if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 1 {
		t.Fatalf("after Turn 2 rescan: duplicate assistant_view_block emitted (%d)", got)
	}
	if afterBlock, _ := st.block(conversation, "turn1#0/0"); !afterBlock.CreatedAt.Equal(origBlock.CreatedAt) || string(afterBlock.View) != string(origBlock.View) {
		t.Fatalf("turn1 block mutated on rescan: before=%+v after=%+v", origBlock, afterBlock)
	}

	// Ack Turn 2's error, then a background wake (Turn 3, plain text) runs. Rescanning must NOT reopen Turn 2's
	// acked error or attribute it to Turn 3.
	st.ackViewErrorItem(conversation, "server", "turn2#0")
	turn3 := []proto.Item{
		{ID: "u3#0", Seq: 5, Role: "user", Kind: proto.KindText, Wake: true, TS: t0.Add(2*time.Minute - time.Second), Text: "wake"},
		{ID: "turn3#0", Seq: 6, Role: "assistant", Kind: proto.KindText, TS: t0.Add(2 * time.Minute), Text: "Background wake handled."},
	}
	setTranscript(append(append(slices.Clone(turn1), turn2...), turn3...)...)
	s.registerInlineTurn(ctx, ref)
	if got := st.pendingViewErrorItems(conversation, "server"); len(got) != 0 {
		t.Fatalf("acked Turn 2 error resurfaced or leaked to Turn 3: %v", got)
	}

	// Turn 4: valid card at t0+3m advances the pass watermark. Even if Turn 2 later flushes to a new item id with
	// its original timestamp (t0+1m < t0+3m), rescanning must treat it as already redone and keep pending errors empty.
	turn4 := []proto.Item{
		{ID: "u4#0", Seq: 7, Role: "user", Kind: proto.KindText, TS: t0.Add(3*time.Minute - time.Second), Text: "turn 4"},
		{ID: "turn4#0", Seq: 8, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Minute), Text: validCard},
	}
	setTranscript(append(append(append(slices.Clone(turn1), turn2...), turn3...), turn4...)...)
	s.registerInlineTurn(ctx, ref)

	turn2Flushed := []proto.Item{
		turn2[0],
		{ID: "turn2@flushed#1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: invalidCard},
	}
	setTranscript(append(append(append(slices.Clone(turn1), turn2Flushed...), turn3...), turn4...)...)
	s.registerInlineTurnSettled(ctx, "server", conversation)

	if got := st.pendingViewErrorItems(conversation, "server"); len(got) != 0 {
		t.Fatalf("flushed older invalid Turn 2 resurfaced after newer valid Turn 4: %v", got)
	}
	keys, err := st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Equal(keys, []string{"turn1#0/0", "turn4#0/0"}) {
		t.Fatalf("registered keys=%v err=%v", keys, err)
	}
	if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 2 {
		t.Fatalf("after Turn 4 and rescan: assistant_view_block count=%d, want 2", got)
	}
}

func TestInlineTurnRescanWithPostgresPreservesActionsAndErrors(t *testing.T) {
	connection := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, connection, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)

	f := newFakeHub().withMachine()
	conversation := "inline-rescan-pg-" + randomHex(8)
	f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true, Status: proto.StatusDone})
	s := newServiceOn(t, f, database)
	ref := SessionRef{MachineID: "server", SessionID: conversation}

	validCard := "```persona-view\n{\"fallback\":\"Choose\",\"sections\":[{\"items\":[{\"type\":\"button\",\"title\":\"Yes\",\"action\":{\"id\":\"yes\",\"reply\":\"Trusted choice\"}}]}]}\n```\n"
	invalidCard := "```persona-view\n{\"sections\":[]}\n```\n"
	t0 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)

	var mu sync.Mutex
	var transcript []proto.Item
	setTranscript := func(items ...proto.Item) {
		mu.Lock()
		transcript = slices.Clone(items)
		mu.Unlock()
	}
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Turns int `json:"turns"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		items := runtimePageTurns(transcript, p.Turns)
		mu.Unlock()
		return map[string]any{"items": items}, nil
	})

	// Register Turn A's initial card and record a submitted user action against it.
	turnAUser := proto.Item{ID: "uA#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0.Add(-time.Second), Text: "Pick one"}
	turnATemp := proto.Item{ID: "turnA#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: validCard}
	setTranscript(turnAUser, turnATemp)
	s.registerInlineTurn(ctx, ref)

	clientMsgID := "client-" + randomHex(8)
	actionRow := db.AssistantViewActionRow{
		Conversation: conversation,
		Key:          "turnA#0/0",
		Action:       "yes",
		ClientMsgID:  clientMsgID,
		MessageID:    "message-" + randomHex(8),
		MachineID:    "server",
		Text:         "Trusted choice",
		At:           t0.Add(5 * time.Second),
	}
	if _, first, err := database.BeginAssistantViewAction(ctx, actionRow, 1); err != nil || !first {
		t.Fatalf("BeginAssistantViewAction: first=%v err=%v", first, err)
	}

	// Turn A flushes to its final persisted item id while Turn B (invalid card) and Turn C (background wake) follow.
	turnAFinal := proto.Item{ID: "turnA@final#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: validCard}
	turnBUser := proto.Item{ID: "uB#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(59 * time.Second), Text: "Next"}
	turnBInvalid := proto.Item{ID: "turnB#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: invalidCard}
	turnCUser := proto.Item{ID: "uC#0", Seq: 5, Role: "user", Kind: proto.KindText, Wake: true, TS: t0.Add(2*time.Minute - time.Second), Text: "Background wake"}
	turnCWake := proto.Item{ID: "turnC#0", Seq: 6, Role: "assistant", Kind: proto.KindText, TS: t0.Add(2 * time.Minute), Text: "Done."}
	setTranscript(turnAUser, turnAFinal, turnBUser, turnBInvalid, turnCUser, turnCWake)

	s.registerInlineTurn(ctx, ref)
	s.registerInlineTurnSettled(ctx, "server", conversation)

	keys, err := database.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Equal(keys, []string{"turnA#0/0", "turnA@final#1/0"}) {
		t.Fatalf("keys after rescan=%v err=%v", keys, err)
	}
	if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 2 {
		t.Fatalf("assistant_view_block count=%d, want 2", got)
	}
	gotAction, err := database.AssistantViewAction(ctx, conversation, "turnA#0/0")
	if err != nil || gotAction == nil || gotAction.Action != "yes" || gotAction.ClientMsgID != clientMsgID {
		t.Fatalf("submitted action lost or altered: %+v %v", gotAction, err)
	}
	pending, err := database.PeekAssistantViewErrors(ctx, conversation, "server", 5)
	if err != nil || len(pending) != 1 || pending[0].ItemID != "turnB#0" {
		t.Fatalf("Turn B error cleared or corrupted by Turn A rescan: %+v %v", pending, err)
	}

	// Ack Turn B's error and rescan again: it must stay acked.
	if n, err := database.AckAssistantViewErrors(ctx, conversation, "server", []string{pending[0].ItemID}, []string{pending[0].Digest}); err != nil || n != 1 {
		t.Fatalf("AckAssistantViewErrors: n=%d err=%v", n, err)
	}
	s.registerInlineTurnSettled(ctx, "server", conversation)
	pending, err = database.PeekAssistantViewErrors(ctx, conversation, "server", 5)
	if err != nil || len(pending) != 0 {
		t.Fatalf("acked Turn B error resurfaced after rescan: %+v %v", pending, err)
	}

	// Turn D (newer valid card) lands while Turn B flushes to a new item id at its original earlier timestamp:
	// newest-first traversal advances passed_at on Turn D first so the older flushed Turn B is marked redone.
	turnBFlushed := proto.Item{ID: "turnB@flushed#1", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: invalidCard}
	turnDUser := proto.Item{ID: "uD#0", Seq: 7, Role: "user", Kind: proto.KindText, TS: t0.Add(3*time.Minute - time.Second), Text: "Fixed"}
	turnDValid := proto.Item{ID: "turnD#0", Seq: 8, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Minute), Text: validCard}
	setTranscript(turnAUser, turnAFinal, turnBUser, turnBFlushed, turnCUser, turnCWake, turnDUser, turnDValid)

	s.registerInlineTurn(ctx, ref)
	keys, err = database.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Equal(keys, []string{"turnA#0/0", "turnA@final#1/0", "turnD#0/0"}) {
		t.Fatalf("keys after Turn D=%v err=%v", keys, err)
	}
	if got := strings.Count(f.eventTypes(), "assistant_view_block"); got != 3 {
		t.Fatalf("assistant_view_block count after Turn D=%d, want 3", got)
	}
	pending, err = database.PeekAssistantViewErrors(ctx, conversation, "server", 5)
	if err != nil || len(pending) != 0 {
		t.Fatalf("older flushed invalid Turn B resurfaced after Turn D: %+v %v", pending, err)
	}
}

func TestInlineViewsNewestFirstAndSkipsRescannedFullText(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	st := newMemInlineViewStore()
	s := newServiceOn(t, f, st)
	conversation := "inline-newest-first-full-cache"
	f.setSessions("server", proto.Session{SessionID: conversation, Assistant: true, Status: proto.StatusDone})
	ref := SessionRef{MachineID: "server", SessionID: conversation}

	card := "Conclusion\n```persona-view\n{\"fallback\":\"Finished\",\"sections\":[{\"items\":[{\"type\":\"button\",\"title\":\"OK\",\"action\":{\"id\":\"ok\",\"reply\":\"OK\"}}]}]}\n```\n"
	t0 := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)

	var mu sync.Mutex
	var transcript []proto.Item
	var fetched []string
	fullItems := map[string]proto.Item{
		"olderLong#0":       {ID: "olderLong#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: card},
		"essayLong#0":       {ID: "essayLong#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: "A long plain-text report without any card."},
		"newerLong#0":       {ID: "newerLong#0", Seq: 6, Role: "assistant", Kind: proto.KindText, TS: t0.Add(2 * time.Minute), Text: card},
		"olderLong@final#1": {ID: "olderLong@final#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: card},
		"retryLong#0":       {ID: "retryLong#0", Seq: 8, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Minute), Text: card},
	}
	failFetch := map[string]bool{"olderLong#0": true}
	setTranscript := func(items ...proto.Item) {
		mu.Lock()
		transcript = slices.Clone(items)
		mu.Unlock()
	}
	takeFetched := func() []string {
		mu.Lock()
		out := slices.Clone(fetched)
		fetched = nil
		mu.Unlock()
		return out
	}

	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			Turns int `json:"turns"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		items := runtimePageTurns(transcript, p.Turns)
		mu.Unlock()
		return map[string]any{"items": items}, nil
	})
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		fetched = append(fetched, p.ItemID)
		fail := failFetch[p.ItemID]
		item, ok := fullItems[p.ItemID]
		mu.Unlock()
		if fail {
			return nil, errors.New("slow node fetch failed")
		}
		if !ok {
			return nil, errors.New("item not found")
		}
		return item, nil
	})

	// Scan 1: newest-first fetches newerLong#0 before olderLong#0. Even though olderLong#0 fails, newerLong#0
	// is already registered and broadcast.
	u1 := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0.Add(-time.Second), Text: "first"}
	olderTrunc := proto.Item{ID: "olderLong#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: "cut", FullSize: 100000}
	u2 := proto.Item{ID: "u2#0", Seq: 5, Role: "user", Kind: proto.KindText, TS: t0.Add(2*time.Minute - time.Second), Text: "second"}
	newerTrunc := proto.Item{ID: "newerLong#0", Seq: 6, Role: "assistant", Kind: proto.KindText, TS: t0.Add(2 * time.Minute), Text: "cut", FullSize: 100000}
	setTranscript(u1, olderTrunc, u2, newerTrunc)

	s.registerInlineTurn(ctx, ref)

	if got := takeFetched(); !slices.Equal(got, []string{"newerLong#0", "olderLong#0"}) {
		t.Fatalf("Scan 1 session.item order=%v, want [newerLong#0 olderLong#0]", got)
	}
	keys, err := st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Equal(keys, []string{"newerLong#0/0"}) {
		t.Fatalf("Scan 1 keys=%v err=%v", keys, err)
	}

	// Scan 2: olderLong#0 recovers and a 0-card long essay is added in between.
	// newerLong#0 is already cached and must NOT be re-fetched; essayLong#0 and olderLong#0 are fetched newest-first.
	mu.Lock()
	delete(failFetch, "olderLong#0")
	mu.Unlock()
	uEssay := proto.Item{ID: "uEssay#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(59 * time.Second), Text: "report"}
	essayTrunc := proto.Item{ID: "essayLong#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: "cut essay", FullSize: 100000}
	setTranscript(u1, olderTrunc, uEssay, essayTrunc, u2, newerTrunc)

	s.registerInlineTurn(ctx, ref)

	if got := takeFetched(); !slices.Equal(got, []string{"essayLong#0", "olderLong#0"}) {
		t.Fatalf("Scan 2 session.item calls=%v, want [essayLong#0 olderLong#0]", got)
	}
	keys, err = st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Equal(keys, []string{"newerLong#0/0", "olderLong#0/0"}) {
		t.Fatalf("Scan 2 keys=%v err=%v", keys, err)
	}

	// Scan 3: rescanning all three already-scanned long replies triggers ZERO session.item round trips.
	s.registerInlineTurnSettled(ctx, "server", conversation)
	if got := takeFetched(); len(got) != 0 {
		t.Fatalf("Scan 3 unexpectedly refetched already-scanned full items: %v", got)
	}

	// Scan 4: olderLong#0 flushes to a new final item id AND essayLong#0 grows (FullSize changes):
	// both must be fetched while newerLong#0 stays skipped.
	olderFinalTrunc := proto.Item{ID: "olderLong@final#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0, Text: "cut", FullSize: 100000}
	essayGrown := proto.Item{ID: "essayLong#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Minute), Text: "cut essay", FullSize: 120000}
	setTranscript(u1, olderFinalTrunc, uEssay, essayGrown, u2, newerTrunc)

	s.registerInlineTurn(ctx, ref)

	if got := takeFetched(); !slices.Equal(got, []string{"essayLong#0", "olderLong@final#1"}) {
		t.Fatalf("Scan 4 session.item calls=%v, want [essayLong#0 olderLong@final#1]", got)
	}
	keys, err = st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Equal(keys, []string{"newerLong#0/0", "olderLong#0/0", "olderLong@final#1/0"}) {
		t.Fatalf("Scan 4 keys=%v err=%v", keys, err)
	}

	// Scan 5: a transient RegisterAssistantViewBlock error must NOT cache the FullSize > 0 item, so the next scan
	// retries session.item and registers it cleanly.
	st.vmu.Lock()
	st.failRegisterKey = "retryLong#0/0"
	st.vmu.Unlock()
	uRetry := proto.Item{ID: "uRetry#0", Seq: 7, Role: "user", Kind: proto.KindText, TS: t0.Add(3*time.Minute - time.Second), Text: "retry"}
	retryTrunc := proto.Item{ID: "retryLong#0", Seq: 8, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Minute), Text: "cut", FullSize: 100000}
	setTranscript(u1, olderFinalTrunc, uEssay, essayGrown, u2, newerTrunc, uRetry, retryTrunc)

	s.registerInlineTurn(ctx, ref)
	if got := takeFetched(); !slices.Equal(got, []string{"retryLong#0"}) {
		t.Fatalf("Scan 5 first attempt session.item calls=%v, want [retryLong#0]", got)
	}
	keys, err = st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || slices.Contains(keys, "retryLong#0/0") {
		t.Fatalf("Scan 5 first attempt should have failed transiently: keys=%v err=%v", keys, err)
	}

	s.registerInlineTurnSettled(ctx, "server", conversation)
	if got := takeFetched(); !slices.Equal(got, []string{"retryLong#0"}) {
		t.Fatalf("Scan 5 retry session.item calls=%v, want [retryLong#0]", got)
	}
	keys, err = st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || !slices.Contains(keys, "retryLong#0/0") {
		t.Fatalf("Scan 5 retry failed to register retryLong#0/0: keys=%v err=%v", keys, err)
	}
	s.registerInlineTurnSettled(ctx, "server", conversation)
	if got := takeFetched(); len(got) != 0 {
		t.Fatalf("after retry succeeded, rescan unexpectedly refetched: %v", got)
	}
}

type inlineViewBroadcast struct {
	Conversation string `json:"conversation"`
	Key          string `json:"key"`
}

type recordingInlineHub struct {
	*fakeHub
	bmu          sync.Mutex
	blocks       []inlineViewBroadcast
	onDeviceCall func(assistantwire.DeviceCall)
}

func (h *recordingInlineHub) DeviceCall(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	h.bmu.Lock()
	hook := h.onDeviceCall
	h.bmu.Unlock()
	if hook != nil {
		hook(p)
	}
	return h.fakeHub.DeviceCall(ctx, p)
}

func (h *recordingInlineHub) Broadcast(ctx context.Context, b Broadcast) {
	var ev struct {
		Type         string `json:"type"`
		Conversation string `json:"conversation"`
		Key          string `json:"key"`
	}
	if json.Unmarshal(b.Message, &ev) == nil && ev.Type == "assistant_view_block" {
		h.bmu.Lock()
		h.blocks = append(h.blocks, inlineViewBroadcast{Conversation: ev.Conversation, Key: ev.Key})
		h.bmu.Unlock()
	}
	h.fakeHub.Broadcast(ctx, b)
}

func (h *recordingInlineHub) viewBlocks() []inlineViewBroadcast {
	h.bmu.Lock()
	defer h.bmu.Unlock()
	return slices.Clone(h.blocks)
}

func TestInlineViewQueuedWorkingUnlocksSettledTurnViaReconcileAndPageRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		f := newFakeHub().withMachine()
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		const delay = time.Minute
		f.mu.Lock()
		f.hello.DoneDelayMS = delay.Milliseconds()
		f.mu.Unlock()
		h := &recordingInlineHub{fakeHub: f}
		st := newMemInlineViewStore()
		s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))
		t.Cleanup(func() {
			if q := s.fleet.q.ch; q != nil {
				close(q)
			}
		})

		const sid = "agy-queued-working"
		ref := SessionRef{MachineID: "server", SessionID: sid}
		f.setSessions("server", proto.Session{SessionID: sid, Agent: "agy", Assistant: true, Status: proto.StatusDone, Rev: 10})

		t0 := time.Now().UTC()
		u1 := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0, Text: "turn 1"}
		a1Temp := proto.Item{ID: "10@temp#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		a1Final := proto.Item{ID: "10@final#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		u2 := proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(2 * time.Second), Text: "queued turn 2"}
		a2Unclosed := proto.Item{ID: "12@live#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Second), Text: "Working...\n```persona-view\n{\"fallback\":\"WIP\""}
		a2ClosedLive := proto.Item{ID: "12@live#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Second), Text: antigravityInlineCard}

		var mu sync.Mutex
		transcript := []proto.Item{u1, a1Temp}
		setTranscript := func(items ...proto.Item) {
			mu.Lock()
			transcript = slices.Clone(items)
			mu.Unlock()
		}
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				Turns int `json:"turns"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			items := runtimePageTurns(transcript, p.Turns)
			mu.Unlock()
			return map[string]any{"items": items, "history": "h1"}, nil
		})

		// Turn 1 ends under its provisional ID, scheduling afterSettle.
		s.TurnEnded(ctx, ref)
		synctest.Wait()
		if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Equal(keys, []string{"10@temp#0/0"}) {
			t.Fatalf("after TurnEnded: keys=%v, want [10@temp#0/0]", keys)
		}

		// Immediately, queued Turn 2 starts and stays StatusWorking with an unclosed streaming fence.
		f.setSessions("server", proto.Session{SessionID: sid, Agent: "agy", Assistant: true, Status: proto.StatusWorking, Rev: 12})
		setTranscript(u1, a1Temp, u2, a2Unclosed)
		errWritesBeforeWorking := st.errorWrites

		// afterSettle fires while Turn 2 is still StatusWorking: must NOT register Turn 2 or record view errors.
		elapse(delay)
		if st.errorWrites != errWritesBeforeWorking || len(st.pendingViewErrorItems(sid, "server")) != 0 {
			t.Fatalf("settle while StatusWorking recorded view errors: writes %d->%d pending=%v", errWritesBeforeWorking, st.errorWrites, st.pendingViewErrorItems(sid, "server"))
		}
		if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Equal(keys, []string{"10@temp#0/0"}) {
			t.Fatalf("after settle before export: keys=%v, want [10@temp#0/0]", keys)
		}

		// 5s after settle (between +4s and +20s retries), Turn 1 flushes to its final persisted ID at the same Rev,
		// while Turn 2 is still StatusWorking (now even with a closed mid-turn fence).
		elapse(5 * time.Second)
		setTranscript(u1, a1Final, u2, a2ClosedLive)
		elapse(15 * time.Second)

		keys, err := st.AssistantViewBlockKeys(ctx, sid)
		if err != nil || !slices.Equal(keys, []string{"10@final#1/0", "10@temp#0/0"}) {
			t.Fatalf("after +20s reconcile while StatusWorking: keys=%v err=%v", keys, err)
		}
		if st.errorWrites != errWritesBeforeWorking || len(st.pendingViewErrorItems(sid, "server")) != 0 {
			t.Fatalf("reconcile while StatusWorking wrote view errors: writes %d->%d pending=%v", errWritesBeforeWorking, st.errorWrites, st.pendingViewErrorItems(sid, "server"))
		}
		wantBlocks := []inlineViewBroadcast{
			{Conversation: sid, Key: "10@temp#0/0"},
			{Conversation: sid, Key: "10@final#1/0"},
		}
		if got := h.viewBlocks(); !slices.Equal(got, wantBlocks) {
			t.Fatalf("broadcasts = %+v, want %+v", got, wantBlocks)
		}

		// Latest page repair while StatusWorking registers another settled prior card, skips live trailing Turn 2,
		// and is strictly idempotent on repeated reads.
		a1SecondFinal := proto.Item{ID: "10@final2#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		page := SessionItems{
			MachineID:    "server",
			SessionID:    sid,
			History:      "h1",
			SettledCount: 1,
			HasNewer:     false,
			Items:        []proto.Item{a1SecondFinal, a2ClosedLive},
		}
		s.repairInlineViewPage(ctx, page)
		s.repairInlineViewPage(ctx, page)
		keys, _ = st.AssistantViewBlockKeys(ctx, sid)
		if !slices.Equal(keys, []string{"10@final#1/0", "10@final2#1/0", "10@temp#0/0"}) {
			t.Fatalf("after working page repair: keys=%v", keys)
		}
		if got := len(h.viewBlocks()); got != 3 {
			t.Fatalf("broadcast count after repeated page repair = %d, want 3 (%+v)", got, h.viewBlocks())
		}
	})
}

func TestInlineViewWorkingPaginatedHistoryVsMidTurnWindow(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	h := &recordingInlineHub{fakeHub: f}
	st := newMemInlineViewStore()
	s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))

	const sid = "agy-paged-working"
	f.setSessions("server", proto.Session{SessionID: sid, Agent: "agy", Assistant: true, Status: proto.StatusWorking, Rev: 505})

	var mu sync.Mutex
	var tailReads int
	liveTail := []proto.Item{
		{ID: "u50#0", Seq: 500, Role: "user", Kind: proto.KindText, Text: "active turn 50"},
		{ID: "a50#0", Seq: 501, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard},
		{ID: "u50q#0", Seq: 502, Role: "user", Kind: proto.KindText, Queued: true, Text: "mid-turn steer"},
		{ID: "tr50#0", Seq: 503, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tool1", Text: "result"},
	}
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		mu.Lock()
		tailReads++
		items := slices.Clone(liveTail)
		mu.Unlock()
		return map[string]any{"items": items, "history": "h1"}, nil
	})
	reads := func() int {
		mu.Lock()
		defer mu.Unlock()
		return tailReads
	}

	// 1. Historical page before_seq=200: a19 is settled in-page, a20 is the last item on that old page.
	// Repair verifies a20 against the live tail (199 < 500, history matches) and unlocks both.
	oldPage := SessionItems{
		MachineID:    "server",
		SessionID:    sid,
		History:      "h1",
		SettledCount: 1,
		HasNewer:     true,
		Items: []proto.Item{
			{ID: "a19#0", Seq: 189, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard},
			{ID: "a20#0", Seq: 199, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard},
		},
	}
	s.repairInlineViewPage(ctx, oldPage)
	if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Equal(keys, []string{"a19#0/0", "a20#0/0"}) {
		t.Fatalf("after old historical page: keys=%v, want [a19#0/0 a20#0/0]", keys)
	}
	if got := reads(); got != 1 {
		t.Fatalf("live tail reads after first old page = %d, want 1", got)
	}
	if got := len(h.viewBlocks()); got != 2 {
		t.Fatalf("broadcasts after old page = %d, want 2", got)
	}

	// Repeating the same historical page hits knownKeys and issues ZERO live-tail RPCs or broadcasts.
	s.repairInlineViewPage(ctx, oldPage)
	if got := reads(); got != 1 {
		t.Fatalf("repeat old page issued unexpected live tail read: %d", got)
	}
	if got := len(h.viewBlocks()); got != 2 {
		t.Fatalf("repeat old page emitted duplicate broadcast: %d", got)
	}

	// 2. Mid-turn page inside active Turn 50 (e.g., before_seq=550): Seq 549 >= active turn start 500 -> refused.
	midTurnPage := SessionItems{
		MachineID:    "server",
		SessionID:    sid,
		History:      "h1",
		SettledCount: 0,
		HasNewer:     true,
		Items: []proto.Item{
			{ID: "a50mid#0", Seq: 549, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard},
		},
	}
	s.repairInlineViewPage(ctx, midTurnPage)
	if keys, _ := st.AssistantViewBlockKeys(ctx, sid); slices.Contains(keys, "a50mid#0/0") {
		t.Fatalf("mid-turn active card must not be registered while StatusWorking: %v", keys)
	}

	// 3. Stale history generation mismatch on an older page must fail closed.
	stalePage := SessionItems{
		MachineID:    "server",
		SessionID:    sid,
		History:      "h0-rewound",
		SettledCount: 0,
		HasNewer:     true,
		Items: []proto.Item{
			{ID: "stale#0", Seq: 150, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard},
		},
	}
	s.repairInlineViewPage(ctx, stalePage)
	if keys, _ := st.AssistantViewBlockKeys(ctx, sid); slices.Contains(keys, "stale#0/0") {
		t.Fatalf("stale history card must fail closed: %v", keys)
	}

	// 4. Reconcile on live tail with mid-turn Queued interjection and tool_result must NOT settle a50#0.
	s.reconcileInlineTurn(ctx, SessionRef{MachineID: "server", SessionID: sid})
	if keys, _ := st.AssistantViewBlockKeys(ctx, sid); slices.Contains(keys, "a50#0/0") {
		t.Fatalf("active turn card followed only by Queued/tool_result must not register: %v", keys)
	}

	// 5. Truncated (FullSize > 0) settled historical card fetches session.item and unlocks while StatusBlocked,
	// whereas a truncated mid-turn item (Seq >= 500) never even triggers session.item.
	var fetchedIDs []string
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		var req struct {
			ItemID string `json:"item_id"`
		}
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		fetchedIDs = append(fetchedIDs, req.ItemID)
		mu.Unlock()
		return proto.Item{ID: req.ItemID, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard}, nil
	})
	f.setSessions("server", proto.Session{SessionID: sid, Agent: "agy", Assistant: true, Status: proto.StatusBlocked, Rev: 505})
	s.repairInlineViewPage(ctx, SessionItems{
		MachineID: "server", SessionID: sid, History: "h1", HasNewer: true,
		Items: []proto.Item{
			{ID: "a21long#0", Seq: 210, Role: "assistant", Kind: proto.KindText, FullSize: 4096},
			{ID: "a50long#0", Seq: 510, Role: "assistant", Kind: proto.KindText, FullSize: 4096},
		},
	})
	mu.Lock()
	gotFetched := slices.Clone(fetchedIDs)
	mu.Unlock()
	if !slices.Equal(gotFetched, []string{"a21long#0"}) {
		t.Fatalf("session.item fetches while StatusBlocked = %v, want [a21long#0]", gotFetched)
	}
	if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Contains(keys, "a21long#0/0") || slices.Contains(keys, "a50long#0/0") {
		t.Fatalf("truncated StatusBlocked keys = %v", keys)
	}
}

func TestFleetWorkingToWorkingQueuedTurnsReconcilePriorInlineViewAndCoalesce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub()
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		h := &recordingInlineHub{fakeHub: f}
		d := newFleetDevs()
		d.add("mac", "Mac")
		f.setSessions("mac")
		st := newMemInlineViewStore()
		s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
		ft := &fleetTest{t: t, s: s, d: d, f: f}
		t.Cleanup(func() {
			if q := s.fleet.q.ch; q != nil {
				close(q)
			}
		})

		machine, ok := s.fleetMachine("mac")
		if !ok {
			t.Fatal("missing fleet machine mac")
		}
		ctx := context.Background()
		const sid = "agy-working-to-working"
		t0 := time.Now().UTC()

		u1 := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0, Text: "turn 1"}
		a1Temp := proto.Item{ID: "101@temp#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		a1Final := proto.Item{ID: "101@final#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		u2 := proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(2 * time.Second), Text: "queued turn 2"}
		a2Streaming := proto.Item{ID: "103@live#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Second), Text: "Streaming\n```persona-view\n{\"fallback\":\"WIP\""}

		var mu sync.Mutex
		transcript := []proto.Item{u1, a1Temp}
		var itemReads atomic.Int32
		var gateEntered chan struct{}
		var gateRelease chan struct{}
		h.bmu.Lock()
		h.onDeviceCall = func(dc assistantwire.DeviceCall) {
			if dc.Method != DeviceSessionItems {
				return
			}
			mu.Lock()
			entered, release := gateEntered, gateRelease
			if entered != nil {
				gateEntered = nil
			}
			mu.Unlock()
			if entered != nil {
				close(entered)
				<-release
			}
		}
		h.bmu.Unlock()
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			itemReads.Add(1)
			var p struct {
				Turns int `json:"turns"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			items := runtimePageTurns(transcript, p.Turns)
			mu.Unlock()
			return map[string]any{"items": items, "history": "h1"}, nil
		})

		// Poll 1: Turn 1 starts working.
		ft.sessions("mac", proto.Session{
			SessionID: sid, Agent: "agy", Cwd: machine.assistantCwd(),
			Status: proto.StatusWorking, Rev: 100, UpdatedAt: t0,
		})
		synctest.Wait()

		// Poll 2: Turn 1 ends and queued Turn 2 starts seamlessly (Working -> Working, no Done/Idle tick).
		mu.Lock()
		transcript = []proto.Item{u1, a1Temp, u2, a2Streaming}
		mu.Unlock()
		ft.sessions("mac", proto.Session{
			SessionID: sid, Agent: "agy", Cwd: machine.assistantCwd(),
			Status: proto.StatusWorking, Rev: 102, LastText: "Options", UpdatedAt: t0.Add(2 * time.Second),
		})
		synctest.Wait()

		if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Equal(keys, []string{"101@temp#0/0"}) {
			t.Fatalf("after Working->Working transition: keys=%v, want [101@temp#0/0]", keys)
		}
		if st.errorWrites != 0 {
			t.Fatalf("Working->Working scan wrote view errors %d times", st.errorWrites)
		}

		// Turn 1 native export flushes to final persisted ID at the SAME Rev while Turn 2 stays StatusWorking:
		// the bounded +4s/+20s retry unlocks 101@final#1/0 without any session list change.
		mu.Lock()
		transcript = []proto.Item{u1, a1Final, u2, a2Streaming}
		mu.Unlock()
		elapse(4 * time.Second)
		if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Equal(keys, []string{"101@final#1/0", "101@temp#0/0"}) {
			t.Fatalf("after bounded Working->Working retry: keys=%v", keys)
		}
		if got := len(h.viewBlocks()); got != 2 {
			t.Fatalf("broadcast count = %d, want 2 (%+v)", got, h.viewBlocks())
		}

		// Burst of 20 rapid Working->Working Rev ticks while one reconcile RPC is blocked on a deterministic barrier
		// must coalesce to 2 RPCs (1 in-flight + 1 dirty rerun) and emit zero duplicate broadcasts.
		readsBefore := itemReads.Load()
		entered := make(chan struct{})
		release := make(chan struct{})
		mu.Lock()
		gateEntered = entered
		gateRelease = release
		mu.Unlock()

		ft.sessions("mac", proto.Session{
			SessionID: sid, Agent: "agy", Cwd: machine.assistantCwd(),
			Status: proto.StatusWorking, Rev: 200, LastText: "Options", UpdatedAt: t0.Add(5 * time.Second),
		})
		<-entered
		for i := 1; i <= 20; i++ {
			ft.sessions("mac", proto.Session{
				SessionID: sid, Agent: "agy", Cwd: machine.assistantCwd(),
				Status: proto.StatusWorking, Rev: int64(200 + i), LastText: "Options", UpdatedAt: t0.Add(time.Duration(5+i) * time.Second),
			})
		}
		// Wait for s.fleet.q to drain all 20 queued inOrder closures into ir.dirty[r] while the first
		// reconcile RPC remains durably blocked on the barrier.
		synctest.Wait()
		close(release)
		synctest.Wait()

		if delta := itemReads.Load() - readsBefore; delta != 2 {
			t.Fatalf("coalesced reads during 20-tick burst = %d, want 2 (1 in-flight + 1 dirty rerun)", delta)
		}
		if got := len(h.viewBlocks()); got != 2 {
			t.Fatalf("burst emitted duplicate broadcasts: %+v", h.viewBlocks())
		}

		// Drain armed +4s/+20s delayed retry timers cleanly before exiting the synctest bubble.
		elapse(20 * time.Second)
		if got := len(h.viewBlocks()); got != 2 {
			t.Fatalf("post-burst delayed retries emitted duplicate broadcasts: %+v", h.viewBlocks())
		}
		if st.errorWrites != 0 {
			t.Fatalf("post-burst delayed retries wrote view errors %d times", st.errorWrites)
		}
	})
}

type gatedInlineHub struct {
	*recordingInlineHub
	gmu           sync.Mutex
	started       atomic.Int32
	active        int
	maxConcurrent int
	gateEntered   chan struct{}
	gateRelease   chan struct{}
}

func (h *gatedInlineHub) DeviceCall(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	if p.Method != DeviceSessionItems {
		return h.recordingInlineHub.DeviceCall(ctx, p)
	}
	h.gmu.Lock()
	h.active++
	if h.active > h.maxConcurrent {
		h.maxConcurrent = h.active
	}
	entered, release := h.gateEntered, h.gateRelease
	if entered != nil {
		h.gateEntered = nil
	}
	h.gmu.Unlock()
	defer func() {
		h.gmu.Lock()
		h.active--
		h.gmu.Unlock()
	}()
	h.started.Add(1)
	if entered != nil {
		close(entered)
		<-release
	}
	return h.recordingInlineHub.DeviceCall(ctx, p)
}

func TestInlineViewDelayedRetryCoalescesWithInFlightWorkingScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeHub()
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		rec := &recordingInlineHub{fakeHub: f}
		h := &gatedInlineHub{recordingInlineHub: rec}
		d := newFleetDevs()
		d.add("mac", "Mac")
		f.setSessions("mac")
		st := newMemInlineViewStore()
		s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t), Devices: d})
		ft := &fleetTest{t: t, s: s, d: d, f: f}
		t.Cleanup(func() {
			if q := s.fleet.q.ch; q != nil {
				close(q)
			}
		})

		machine, ok := s.fleetMachine("mac")
		if !ok {
			t.Fatal("missing fleet machine mac")
		}
		ctx := context.Background()
		const sid = "agy-delayed-retry-coalesce"
		t0 := time.Now().UTC()

		u1 := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0, Text: "turn 1"}
		a1Temp := proto.Item{ID: "201@temp#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		a1Final := proto.Item{ID: "201@final#1", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard}
		u2 := proto.Item{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(2 * time.Second), Text: "queued turn 2"}
		a2Streaming := proto.Item{ID: "203@live#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Second), Text: "Streaming\n```persona-view\n{\"fallback\":\"WIP\""}

		var itemReads atomic.Int32
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				Turns int `json:"turns"`
			}
			_ = json.Unmarshal(raw, &p)
			n := itemReads.Add(1)
			// RPC #1 observes the pre-export provisional ID; RPC #2+ observe the flushed final ID.
			items := []proto.Item{u1, a1Temp, u2, a2Streaming}
			if n >= 2 {
				items = []proto.Item{u1, a1Final, u2, a2Streaming}
			}
			return map[string]any{"items": runtimePageTurns(items, p.Turns), "history": "h1"}, nil
		})

		// Poll 1: Turn 1 starts working.
		ft.sessions("mac", proto.Session{
			SessionID: sid, Agent: "agy", Cwd: machine.assistantCwd(),
			Status: proto.StatusWorking, Rev: 100, UpdatedAt: t0,
		})
		synctest.Wait()

		// Poll 2: Working -> Working schedules +4s/+20s retries and starts an in-flight reconcile
		// held on a barrier outside fakeHub.mu so other bubble timers can advance freely.
		entered := make(chan struct{})
		release := make(chan struct{})
		h.gmu.Lock()
		h.gateEntered = entered
		h.gateRelease = release
		h.gmu.Unlock()
		ft.sessions("mac", proto.Session{
			SessionID: sid, Agent: "agy", Cwd: machine.assistantCwd(),
			Status: proto.StatusWorking, Rev: 102, LastText: "Options", UpdatedAt: t0.Add(2 * time.Second),
		})
		<-entered
		synctest.Wait()

		// While RPC #1 is still in-flight, advance 4s so the +4s delayed retry timer fires.
		// Per-session singleflight must NOT launch an overlapping RPC; it must mark dirty instead.
		elapse(4 * time.Second)

		if got := h.started.Load(); got != 1 {
			t.Fatalf("started DeviceSessionItems RPCs while RPC #1 is held = %d, want 1 (delayed retry must coalesce)", got)
		}
		h.gmu.Lock()
		gotMax := h.maxConcurrent
		h.gmu.Unlock()
		if gotMax != 1 {
			t.Fatalf("max concurrent DeviceSessionItems RPCs = %d, want 1", gotMax)
		}

		// Releasing the barrier completes RPC #1 (a1Temp) and runs exactly 1 coalesced dirty rerun
		// (a1Final) triggered by the +4s timer.
		close(release)
		synctest.Wait()

		if got := h.started.Load(); got != 2 {
			t.Fatalf("started RPCs after barrier release = %d, want 2 (1 in-flight + 1 coalesced delayed retry)", got)
		}
		if got := itemReads.Load(); got != 2 {
			t.Fatalf("completed reads after barrier release = %d, want 2", got)
		}
		h.gmu.Lock()
		gotMax = h.maxConcurrent
		h.gmu.Unlock()
		if gotMax != 1 {
			t.Fatalf("max concurrent DeviceSessionItems RPCs after rerun = %d, want 1", gotMax)
		}
		if keys, _ := st.AssistantViewBlockKeys(ctx, sid); !slices.Equal(keys, []string{"201@final#1/0", "201@temp#0/0"}) {
			t.Fatalf("keys after coalesced delayed retry = %v, want [201@final#1/0 201@temp#0/0]", keys)
		}
		if got := len(rec.viewBlocks()); got != 2 {
			t.Fatalf("broadcast count = %d, want 2 (%+v)", got, rec.viewBlocks())
		}
		if st.errorWrites != 0 {
			t.Fatalf("coalesced delayed retry wrote view errors %d times", st.errorWrites)
		}

		// The +20s late retry runs once cleanly and delayed retry callbacks must never re-arm timers.
		elapse(16 * time.Second)
		if got := h.started.Load(); got != 3 {
			t.Fatalf("started RPCs after +20s retry = %d, want 3", got)
		}
		elapse(30 * time.Second)
		if got := h.started.Load(); got != 3 {
			t.Fatalf("started RPCs after extra 30s = %d, want 3 (delayed retries must not re-arm timers)", got)
		}
		if got := len(rec.viewBlocks()); got != 2 {
			t.Fatalf("delayed retries emitted duplicate broadcasts: %+v", rec.viewBlocks())
		}
	})
}

type memLogicalInlineStore struct {
	*memLogicalStore
	inline *memInlineViewStore
	hist   *memHistoryStore
}

func (m *memLogicalInlineStore) RegisterAssistantViewBlock(ctx context.Context, row db.AssistantViewBlockRow) (bool, error) {
	return m.inline.RegisterAssistantViewBlock(ctx, row)
}

func (m *memLogicalInlineStore) AssistantViewBlockKeys(ctx context.Context, conversation string) ([]string, error) {
	return m.inline.AssistantViewBlockKeys(ctx, conversation)
}

func (m *memLogicalInlineStore) RecordAssistantViewErrors(ctx context.Context, conversation, machine, item string, problems []string, at time.Time) error {
	return m.inline.RecordAssistantViewErrors(ctx, conversation, machine, item, problems, at)
}

func (m *memLogicalInlineStore) ConversationHistory(ctx context.Context, machine, sid string) (*db.ConversationHistory, error) {
	return m.hist.ConversationHistory(ctx, machine, sid)
}

func (m *memLogicalInlineStore) PutConversationPage(ctx context.Context, p db.ConversationPage) error {
	return m.hist.PutConversationPage(ctx, p)
}

func (m *memLogicalInlineStore) PutConversationSummary(ctx context.Context, machine, sid, history string, rev int64, summary string) error {
	return m.hist.PutConversationSummary(ctx, machine, sid, history, rev, summary)
}

func (m *memLogicalInlineStore) ConversationItems(ctx context.Context, machine, sid, history string, afterSeq, beforeSeq, limit int, desc bool) ([]conversationlog.Item, error) {
	return m.hist.ConversationItems(ctx, machine, sid, history, afterSeq, beforeSeq, limit, desc)
}

func (m *memLogicalInlineStore) ConversationItem(ctx context.Context, machine, sid, history, itemID string) (*conversationlog.Item, error) {
	return m.hist.ConversationItem(ctx, machine, sid, history, itemID)
}

func (m *memLogicalInlineStore) ConversationHistoryStats(ctx context.Context) (db.ConversationHistoryStats, error) {
	return m.hist.ConversationHistoryStats(ctx)
}

func TestLogicalMultiSegmentInlineViewUnlockWhileWorking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		f := newFakeHub().withMachine()
		f.ownModels = true
		f.settings = &Settings{Timezone: "Asia/Shanghai"}
		h := &recordingInlineHub{fakeHub: f}

		const (
			logicalSID  = "main-chat"
			physicalSID = "agy-seg2"
		)
		frozenEnd := 2
		seg1 := reloadSegment("seg-1", 1, logicalSID, "claude", "claude", "retired")
		seg1.SourceHistory = "h1"
		seg1.Offset = 0
		seg1.FrozenEnd = &frozenEnd

		seg2 := reloadSegment("seg-2", 2, physicalSID, "agy", "agy", "active")
		seg2.SourceHistory = "h2"
		seg2.Offset = 2

		conv := &db.LogicalConversation{
			MachineID: "server",
			SessionID: logicalSID,
			Epoch:     2,
			History:   "logical-h2",
			Revision:  20,
			Segments:  []conversationlog.Segment{seg1, seg2},
		}

		hist := newMemHistoryStore()
		inline := newMemInlineViewStore()
		logical := &memLogicalStore{
			Store: hist,
			convs: map[[2]string]*db.LogicalConversation{
				{"server", logicalSID}: conv,
			},
		}
		st := &memLogicalInlineStore{memLogicalStore: logical, inline: inline, hist: hist}

		// Seed retired frozen Segment 1 into durable history so we can prove inlineViewSourceKey does NOT hit the node for it.
		t0 := time.Now().UTC()
		if err := hist.PutConversationPage(ctx, db.ConversationPage{
			MachineID:  "server",
			SessionID:  logicalSID,
			History:    "h1",
			Revision:   10,
			FromSeq:    0,
			ThroughSeq: 2,
			Tail:       true,
			Items: []proto.Item{
				{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0, Text: "before switch"},
				{ID: "seg1-card#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(time.Second), Text: antigravityInlineCard},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Logical root ID is "main-chat" (not prefixed "agy-"), while active segment runs Agent="agy" in StatusWorking.
		f.setSessions("server", proto.Session{
			SessionID: logicalSID, Agent: "agy", Launcher: "agy", Assistant: true, Status: proto.StatusWorking, Rev: 20,
		})

		s := withSettings(t, f, New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)}))

		var mu sync.Mutex
		var retiredNodeCalls int
		seg2Items := []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, TS: t0.Add(2 * time.Second), Text: "seg2 turn 1"},
			{ID: "10@temp#0", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: t0.Add(3 * time.Second), Text: antigravityInlineCard},
			{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, TS: t0.Add(4 * time.Second), Text: "seg2 queued turn 2"},
			{ID: "12@live#0", Seq: 4, Role: "assistant", Kind: proto.KindText, TS: t0.Add(5 * time.Second), Text: antigravityInlineCard},
		}
		f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
			var p historyParams
			_ = json.Unmarshal(raw, &p)
			if p.SessionID == logicalSID {
				mu.Lock()
				retiredNodeCalls++
				mu.Unlock()
				return nil, errors.New("retired frozen segment must stay on durable history")
			}
			if p.SessionID == physicalSID {
				mu.Lock()
				items := runtimePageTurns(seg2Items, p.Turns)
				mu.Unlock()
				return map[string]any{"history": "h2", "from_seq": 0, "to_seq": 4, "items": items}, nil
			}
			return nil, errors.New("unexpected session " + p.SessionID)
		})

		// 1. Reconcile via logicalCall (invoked on non-agy- root ID with Agent=="agy") while StatusWorking:
		//    - Retired frozen Segment 1 card is served from durable history (0 live node calls for seg1)
		//    - Active Segment 2 settled Turn 1 card registers under projected ID "segment:seg-2:10@temp#0/0"
		//    - Active Segment 2 trailing working Turn 2 card ("segment:seg-2:12@live#0") is NOT registered.
		s.registerInlineTurnSettled(ctx, "server", logicalSID)
		synctest.Wait()

		mu.Lock()
		gotRetiredCalls := retiredNodeCalls
		mu.Unlock()
		if gotRetiredCalls != 0 {
			t.Fatalf("retired frozen segment hit live node %d times, want 0", gotRetiredCalls)
		}

		// 2. Active Segment 2 flushes Turn 1 to final ID while still StatusWorking: +4s timer runs because Agent=="agy".
		mu.Lock()
		seg2Items[1].ID = "10@final#1"
		mu.Unlock()
		elapse(4 * time.Second)

		keys, err := inline.AssistantViewBlockKeys(ctx, logicalSID)
		if err != nil {
			t.Fatal(err)
		}
		wantKeys := []string{
			"seg1-card#0/0",
			"segment:seg-2:10@final#1/0",
			"segment:seg-2:10@temp#0/0",
		}
		if !slices.Equal(keys, wantKeys) {
			t.Fatalf("logical keys = %v, want %v", keys, wantKeys)
		}
		if badKeys, _ := inline.AssistantViewBlockKeys(ctx, physicalSID); len(badKeys) != 0 {
			t.Fatalf("registrations leaked under physical segment id: %v", badKeys)
		}
		for _, ev := range h.viewBlocks() {
			if ev.Conversation != logicalSID {
				t.Fatalf("broadcast misbound to conversation %q, want logical root %q", ev.Conversation, logicalSID)
			}
		}

		// 3. RetiredSegment item on a page while StatusWorking unlocks directly under logical root with 0 live-tail RPCs.
		s.repairInlineViewPage(ctx, SessionItems{
			MachineID:    "server",
			SessionID:    logicalSID,
			History:      "logical-h2",
			SettledCount: 0,
			HasNewer:     false,
			Items: []proto.Item{
				{ID: "seg1-extra#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard, RetiredSegment: true},
			},
		})
		if keys, _ := inline.AssistantViewBlockKeys(ctx, logicalSID); !slices.Contains(keys, "seg1-extra#0/0") {
			t.Fatalf("retired segment card did not unlock while working: %v", keys)
		}
		// Repeating the same page emits no duplicate broadcast.
		beforeBroadcasts := len(h.viewBlocks())
		s.repairInlineViewPage(ctx, SessionItems{
			MachineID: "server", SessionID: logicalSID, History: "logical-h2",
			Items: []proto.Item{
				{ID: "seg1-extra#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: antigravityInlineCard, RetiredSegment: true},
			},
		})
		if got := len(h.viewBlocks()); got != beforeBroadcasts {
			t.Fatalf("duplicate broadcast on replay: %d -> %d", beforeBroadcasts, got)
		}
	})
}
