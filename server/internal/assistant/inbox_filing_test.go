//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// filingItem includes shared nested draft data and a full pending queue, including the in-memory delivery count.
func filingItem(h *inboxHub, id string) *record.InboxItem {
	it := mailItem(id, "sender@example.com", "Example")
	it.Title = "Example"
	now := time.Now().UTC()
	changes := []DocChange{{Field: "status", Value: "complete"}}
	it.Handling = &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, Since: &now}
	it.Agent = &record.InboxAgent{State: record.AgentDrafted, Wake: true, Draft: "Keep this draft", Note: "Keep this context",
		Changes: changes, DraftedAt: &now, StartedAt: &now, Back: record.HandlingWaiting, Lost: []string{"old-session"}}
	it.Suggestion = &record.InboxSuggestion{Version: 7, Kind: record.SuggestReply, Text: it.Agent.Draft, Note: it.Agent.Note, Changes: changes, At: now}
	for i := range 20 {
		it.Agent.QueueNote(record.InboxNote{Name: prompts.NoteInstructed, Text: fmt.Sprintf("pending-%d", i)})
	}
	it.Chain = make([]record.InboxChainEntry, 1, chainMax+1)
	it.Chain[0] = record.InboxChainEntry{ID: "c1", Kind: record.ChainReceived, Text: "Original message", At: now,
		Link:     &record.InboxChainLink{Type: record.LinkSource, URL: "https://example.com/message"},
		Messages: []InboxChainMessage{{Sender: "Example", Text: "Original message", At: &now}}}
	it.ChainSeq, it.SuggestSeq = 1, 7
	h.Service.inbox.look().Items()[id] = it
	return it
}

func filingRequest(h *inboxHub, bulk bool, ids ...string) bool {
	if !bulk {
		_, err := h.Service.setInboxDone(context.Background(), ids[0], true, false)
		return err == ledger.ErrNotPersisted
	}
	targets := make([]inboxBulkTarget, len(ids))
	for i, id := range ids {
		targets[i].ID = id
	}
	res := h.Service.setInboxDoneBulk(context.Background(), targets, true, time.Now())
	return len(res.Failed) > 0
}

func TestInboxFilingFailurePreservesHandling(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprint("bulk=", bulk), func(t *testing.T) {
			h, st := newBulkFailHub(t)
			it := filingItem(h, "item")
			before, told := stateOf(h, it), it.Agent.NotesTold()
			storedBefore, err := json.Marshal(it)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.inboxMemStore.PutInboxItem(context.Background(), it.ID, storedBefore, it.UpdatedAt, it.DoneAt); err != nil {
				t.Fatal(err)
			}
			agent, handling, suggestion := it.Agent, it.Handling, it.Suggestion
			st.failAll = true
			if !filingRequest(h, bulk, it.ID) {
				t.Fatal("filing did not report the failed row")
			}
			if got := stateOf(h, it); got != before || it.Agent.NotesTold() != told {
				t.Fatalf("failed filing changed the item:\nbefore: %s\nafter:  %s\nnotes: %d -> %d", before, got, told, it.Agent.NotesTold())
			}
			if it.Agent != agent || it.Handling != handling || it.Suggestion != suggestion {
				t.Fatal("failed filing replaced records held by an in-flight operation")
			}
			st.imu.Lock()
			storedAfter := slices.Clone(st.rows[it.ID])
			st.imu.Unlock()
			if !bytes.Equal(storedBefore, storedAfter) || changedTo(h, it.ID) {
				t.Fatal("failed filing changed the persisted row or was announced")
			}
			st.failAll = false
			if filingRequest(h, bulk, it.ID) {
				t.Fatal("filing did not recover")
			}
			st.imu.Lock()
			var row record.InboxItem
			err = json.Unmarshal(st.rows[it.ID], &row)
			st.imu.Unlock()
			if err != nil || row.Open() || row.Suggestion != nil || row.Agent.Wake || row.Agent.Draft != "" || row.Handling.State != record.HandlingDone {
				t.Fatalf("successful retry did not persist the complete closure: %s, %v", stateOf(h, &row), err)
			}
		})
	}
}

type filingSecondSave struct{}

func filingConversation(h *inboxHub, it *record.InboxItem, sid string) {
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	it.Agent.MachineID, it.Agent.SessionID = "server", sid
	it.Handling.MachineID, it.Handling.SessionID = "server", sid
	h.f.setSessions("server", proto.Session{SessionID: sid, Status: proto.StatusWorking})
}

func TestInboxFilingDoesNotDeliverBeforeCommit(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprint("bulk=", bulk), func(t *testing.T) {
			h, st := newBulkFailHub(t)
			it := filingItem(h, "item")
			filingConversation(h, it, "filing-session")
			it.Agent.Pending = nil
			it.Agent.UndoNotesTold(0)
			h.f.failSend = errors.New("synthetic offline conversation")
			st.failAll = true
			st.before = func(_ string, data []byte) {
				var candidate record.InboxItem
				if err := json.Unmarshal(data, &candidate); err != nil {
					t.Fatal(err)
				}
				if candidate.Suggestion != nil || candidate.Agent.Draft != "" || candidate.Handling.State != record.HandlingDone ||
					len(candidate.Agent.Pending) != 1 || candidate.Agent.Pending[0].Name != prompts.NoteClosed {
					t.Fatalf("the row did not stage the whole closure: %s", data)
				}
				// This pass runs while the candidate write is still in progress. A failed send avoids a nested save,
				// letting the test observe even the old implementation's premature closure delivery deterministically.
				h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
				h.f.mu.Lock()
				defer h.f.mu.Unlock()
				for _, c := range h.f.calls {
					if c.Method == DeviceSessionSend {
						t.Error("the conversation was told to stop before its row committed")
					}
				}
			}
			if !filingRequest(h, bulk, it.ID) {
				t.Fatal("the failed candidate did not surface as a failure")
			}
			// An explicit pass removes scheduling luck from the negative delivery assertion after rollback too.
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
			if len(h.f.sentToAgents()) != 0 || it.Suggestion == nil || !it.Agent.Wake {
				t.Fatal("the failed candidate leaked into live handling")
			}
		})
	}
}

func TestInboxBulkFilingPartialSuccessDeliversOnlyCommittedRows(t *testing.T) {
	h, st := newBulkFailHub(t)
	var items []*record.InboxItem
	for _, id := range []string{"a", "b", "c"} {
		it := filingItem(h, id)
		filingConversation(h, it, "conversation-"+id)
		it.Agent.Pending = nil
		it.Agent.UndoNotesTold(0)
		items = append(items, it)
	}
	beforeFailed := stateOf(h, items[1])
	st.fail = map[string]bool{"b": true}
	var mu sync.Mutex
	seen := map[string]bool{}
	st.before = func(id string, data []byte) {
		mu.Lock()
		defer mu.Unlock()
		if seen[id] {
			return
		}
		seen[id] = true
		h.Service.inbox.Hold()
		defer h.Service.inbox.Release()
		it := h.Service.inbox.look().Items()[id]
		if it.Suggestion == nil || it.Agent.Draft == "" || !it.Agent.Wake || len(it.Agent.Pending) != 0 {
			t.Errorf("%s exposed its closure before persistence: %s", id, record.StateOf(it))
		}
	}
	closedText := inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: "user"}, h.Service.owner(context.Background())))
	h.f.onSend = func(_ *fakeHub, p map[string]any) {
		sid := p["session_id"].(string)
		id := strings.TrimPrefix(sid, "conversation-")
		st.imu.Lock()
		defer st.imu.Unlock()
		var row record.InboxItem
		if err := json.Unmarshal(st.rows[id], &row); err != nil || row.Open() || row.Suggestion != nil || row.Handling.State != record.HandlingDone ||
			len(row.Agent.Pending) != 1 || row.Agent.Pending[0].Name != prompts.NoteClosed || p["text"] != closedText {
			t.Errorf("delivery preceded the complete durable closure of %s: %s, %v", id, st.rows[id], err)
		}
	}
	res := h.Service.setInboxDoneBulk(context.Background(), []inboxBulkTarget{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "a"}}, true, time.Now())
	if !slices.Equal(res.Failed, []string{"b"}) || len(res.Changed) != 2 || res.Changed[0].ID != "a" || res.Changed[1].ID != "c" {
		t.Fatalf("partial filing result: %+v", res)
	}
	for _, it := range items {
		h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it)) // serialize with tellSoon and drain each successful note
	}
	sent := h.f.sentToAgents()
	slices.Sort(sent)
	if len(sent) != 2 || sent[0] != "conversation-a: "+closedText || sent[1] != "conversation-c: "+closedText {
		t.Fatalf("closure deliveries: %q", sent)
	}
	if stateOf(h, items[1]) != beforeFailed || st.hasRow("b") || changedTo(h, "b") {
		t.Fatal("the failed row changed or was announced")
	}
	for _, it := range []*record.InboxItem{items[0], items[2]} {
		if it.Suggestion != nil || it.Agent.Wake || it.Agent.Draft != "" || it.Handling.State != record.HandlingDone || !changedTo(h, it.ID) {
			t.Fatalf("successful filing did not commit its closure: %s", stateOf(h, it))
		}
	}
	// Retrying the same bulk operation leaves the successes alone and closes only the recovered failed row.
	st.fail = nil
	res = h.Service.setInboxDoneBulk(context.Background(), []inboxBulkTarget{{ID: "a"}, {ID: "b"}, {ID: "c"}}, true, time.Now())
	h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(items[1]))
	if len(res.Failed) != 0 || len(res.Changed) != 1 || res.Changed[0].ID != "b" || len(h.f.sentToAgents()) != 3 {
		t.Fatalf("retry did not close only b once: %+v, %q", res, h.f.sentToAgents())
	}
}

func TestInboxFilingSuccessPersistsAndTellsOnce(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body, why string
	}{
		{"single done", "POST", "/api/v1/inbox/item/done", `{"done":true}`, "user"},
		{"single dismiss", "POST", "/api/v1/inbox/item/done", `{"done":true,"dismiss":true}`, "dismissed"},
		{"bulk done", "POST", "/api/v1/inbox/bulk", `{"action":"done","ids":["item"]}`, "user"},
		{"bulk dismiss", "POST", "/api/v1/inbox/bulk", `{"action":"dismiss","ids":["item"]}`, "dismissed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st := newBulkFailHub(t)
			it := filingItem(h, "item")
			filingConversation(h, it, "filing-session")
			closedText := inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: tc.why}, h.Service.owner(context.Background())))
			h.f.onSend = func(_ *fakeHub, p map[string]any) {
				st.imu.Lock()
				defer st.imu.Unlock()
				var row record.InboxItem
				if err := json.Unmarshal(st.rows[it.ID], &row); err != nil || row.Open() || row.DoneBy != tc.why || row.Suggestion != nil ||
					row.Agent.Wake || row.Agent.Draft != "" || row.Handling.State != record.HandlingDone ||
					p["session_id"] != "filing-session" || p["text"] != closedText {
					t.Errorf("closure delivery did not match the durable row: %s, %v", st.rows[it.ID], err)
				}
			}
			mux := h.routes()
			if code, _ := inboxCall(t, mux, tc.method, tc.path, tc.body); code != 200 {
				t.Fatalf("filing status: %d", code)
			}
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
			if code, _ := inboxCall(t, mux, tc.method, tc.path, tc.body); code != 200 {
				t.Fatalf("idempotent retry status: %d", code)
			}
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
			if got := h.f.sentToAgents(); len(got) != 1 || got[0] != "filing-session: "+closedText {
				t.Fatalf("closure deliveries: %q", got)
			}
			if len(it.Chain) != 2 || it.Chain[1].Kind != record.ChainDone || it.ChainSeq != 2 || st.doneAt(it.ID) == nil {
				t.Fatalf("filing/retry changed the chain or lost the row: %+v", it.Chain)
			}
		})
	}
}

// A filing ends the conversation it was asked about. When another takes the item over before the row is written, or
// while it is, neither gets the note to stop, whether the row was stored or not.
func TestInboxFilingTellsNobodyAfterATakeover(t *testing.T) {
	for _, tc := range []struct {
		name               string
		early, bulk, fails bool
	}{
		{name: "during the write"}, {name: "during a bulk write", bulk: true},
		{name: "before the write", early: true}, {name: "before a write that fails", early: true, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st := newBulkFailHub(t)
			it := filingItem(h, "item")
			filingConversation(h, it, "old-conversation")
			h.f.setSessions("server", proto.Session{SessionID: "old-conversation", Status: proto.StatusWorking},
				proto.Session{SessionID: "new-conversation", Status: proto.StatusWorking})
			b := &h.Service.inbox
			takeOver := func() {
				b.Hold()
				defer b.Release()
				it.Agent = &record.InboxAgent{State: record.AgentDrafted, MachineID: "server", SessionID: "new-conversation", Draft: "New draft", Wake: true}
				it.Suggestion = &record.InboxSuggestion{Version: 8, Kind: record.SuggestReply, Text: "New draft", At: time.Now().UTC()}
				it.Handling = &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, MachineID: "server", SessionID: "new-conversation"}
			}
			st.failAll = tc.fails
			failed := false
			if tc.early {
				w, err := b.StageDone(it.ID, true, false, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				takeOver()
				failed = b.SaveFilings(context.Background(), []*ledger.Filing{w})[it.ID]
			} else {
				var once sync.Once
				st.before = func(string, []byte) { once.Do(takeOver) }
				failed = filingRequest(h, tc.bulk, it.ID)
			}
			if failed != tc.fails {
				t.Fatalf("failed %v, want %v", failed, tc.fails)
			}
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
			if got := h.f.sentToAgents(); len(got) != 0 || it.Open() != tc.fails || it.Suggestion == nil || it.Suggestion.Version != 8 ||
				!it.Agent.Wake || it.Handling.State != record.HandlingLooking {
				t.Fatalf("the filing reached the newer handling: told %q, %s", got, stateOf(h, it))
			}
		})
	}
}

func TestInboxFilingConcurrentOutcomes(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		for _, firstFail := range []bool{false, true} {
			for _, secondFail := range []bool{false, true} {
				for _, reopen := range []bool{false, true} {
					name := fmt.Sprintf("bulk=%v/firstFail=%v/secondFail=%v/reopen=%v", bulk, firstFail, secondFail, reopen)
					t.Run(name, func(t *testing.T) {
						h, st := newBulkFailHub(t)
						it := filingItem(h, "item")
						filingConversation(h, it, "filing-session")
						it.Agent.Pending = nil
						it.Agent.UndoNotesTold(0)
						before := stateOf(h, it)
						second := make(chan error, 1)
						var once sync.Once
						st.beforeContext = func(ctx context.Context) {
							if ctx.Value(filingSecondSave{}) != nil {
								st.failAll = secondFail
								return
							}
							st.failAll = false // delivery acknowledgement saves are independent of the two request faults
							once.Do(func() {
								st.failAll = firstFail
								go func() {
									ctx := context.WithValue(context.Background(), filingSecondSave{}, true)
									_, err := h.Service.setInboxDone(ctx, it.ID, !reopen, true)
									second <- err
								}()
								waitForItem(t, h, it.ID, nil)
							})
						}
						if failed := filingRequest(h, bulk, it.ID); failed != firstFail {
							t.Fatalf("first failure = %v, want %v", failed, firstFail)
						}
						select {
						case err := <-second:
							if (err == ledger.ErrNotPersisted) != secondFail {
								t.Fatalf("second error = %v, secondFail = %v", err, secondFail)
							}
						case <-time.After(5 * time.Second):
							t.Fatal("the second filing did not finish")
						}
						h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
						wantDone := !reopen
						if secondFail {
							wantDone = !firstFail
						}
						if it.Open() == wantDone {
							t.Fatalf("final done = %v, want %v: %s", !it.Open(), wantDone, stateOf(h, it))
						}
						closed := !firstFail || (!secondFail && !reopen)
						if closed {
							if it.Suggestion != nil || it.Agent.Wake || it.Agent.Draft != "" || it.Handling.State != record.HandlingDone {
								t.Fatalf("a committed filing lost its closure: %s", stateOf(h, it))
							}
						} else if got := stateOf(h, it); got != before {
							t.Fatalf("uncommitted filings changed handling or chain:\nbefore %s\nafter %s", before, got)
						}
						wantDeliveries := 0
						if closed {
							wantDeliveries = 1
						}
						if got := h.f.sentToAgents(); len(got) != wantDeliveries {
							t.Fatalf("closure deliveries = %q, want %d", got, wantDeliveries)
						}
						if !firstFail || !secondFail {
							st.imu.Lock()
							var row record.InboxItem
							err := json.Unmarshal(st.rows[it.ID], &row)
							st.imu.Unlock()
							if err != nil || stateOf(h, &row) != stateOf(h, it) {
								t.Fatalf("stored and live outcomes differ: %s / %s, %v", stateOf(h, &row), stateOf(h, it), err)
							}
						}
					})
				}
			}
		}
	}
}

func TestInboxFilingCommitsDuringEarlierDelivery(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprint("bulk=", bulk), func(t *testing.T) {
			h, st := newBulkFailHub(t)
			it := filingItem(h, "item")
			filingConversation(h, it, "filing-session")
			speak(&h.Service.inbox, i18n.Default) // avoid the fake node's held lock also blocking the chain's locale lookup
			sent, release := make(chan struct{}), make(chan struct{})
			var once, releaseOnce sync.Once
			releaseSend := func() { releaseOnce.Do(func() { close(release) }) }
			defer releaseSend()
			h.f.onSend = func(_ *fakeHub, _ map[string]any) {
				once.Do(func() {
					close(sent)
					select {
					case <-release:
					case <-time.After(5 * time.Second):
						t.Error("the earlier delivery was not released")
					}
				})
			}
			delivered := make(chan struct{})
			go func() {
				h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
				close(delivered)
			}()
			select {
			case <-sent:
			case <-time.After(5 * time.Second):
				t.Fatal("the earlier delivery never started")
			}
			var writeOnce sync.Once
			st.before = func(string, []byte) {
				writeOnce.Do(func() {
					releaseSend()
					waitForItem(t, h, it.ID, func(it *record.InboxItem) bool { return len(it.Agent.Pending) == 0 && !it.Agent.Wake })
				})
			}
			if filingRequest(h, bulk, it.ID) {
				t.Fatal("filing failed")
			}
			select {
			case <-delivered:
			case <-time.After(5 * time.Second):
				t.Fatal("the earlier delivery's queued save never finished")
			}
			h.Service.deliverNotes(context.Background(), h.Service.inbox.inboxRef(it))
			closedText := inboxProcessingPrompt("", renderNote(record.InboxNote{Name: prompts.NoteClosed, Text: "user"}, h.Service.owner(context.Background())))
			got := h.f.sentToAgents()
			if len(got) != 2 || got[1] != "filing-session: "+closedText || it.Suggestion != nil || it.Agent.Draft != "" ||
				it.Agent.Wake || it.Handling.State != record.HandlingDone || len(it.Agent.Pending) != 0 {
				t.Fatalf("earlier delivery lost the committed closure: %q / %s", got, stateOf(h, it))
			}
		})
	}
}
