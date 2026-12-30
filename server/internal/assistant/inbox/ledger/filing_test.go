package ledger

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// handled is an item whose conversation looks at it, with nested data shared between its suggestion and its agent, a
// full queue of notes, and the count of the notes told, which only memory has.
func handled(id string) *item {
	now := time.Now().UTC()
	changes := []assistantwire.DocChange{{Field: "status", Value: "complete"}}
	it := &item{ID: id, Source: "example", Title: "Example", UpdatedAt: now, ChainSeq: 1, SuggestSeq: 7,
		Handling: &assistantwire.InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, MachineID: "server", SessionID: "old-conversation", Since: &now},
		Agent: &record.InboxAgent{State: record.AgentDrafted, Wake: true, Draft: "Keep this", Note: "Keep this context", MachineID: "server",
			SessionID: "old-conversation", Changes: changes, DraftedAt: &now, StartedAt: &now},
		Suggestion: &record.InboxSuggestion{Version: 7, Kind: record.SuggestReply, Text: "Keep this", Note: "Keep this context", Changes: changes, At: now}}
	for i := range 20 {
		it.Agent.QueueNote(record.InboxNote{Name: prompts.NoteInstructed, Text: fmt.Sprintf("pending-%d", i)})
	}
	it.Chain = make([]record.InboxChainEntry, 1, record.ChainMax+1)
	it.Chain[0] = record.InboxChainEntry{ID: "c1", Kind: record.ChainReceived, Text: "Original message", At: now}
	return it
}

// file stages a filing as one request does; several stage theirs before any is stored.
func (b *Book) stage(it *item, why string) *Filing {
	w := b.BeginFiling(it, time.Now(), why)
	b.File(it, time.Now(), why)
	w.Close()
	b.SettleFiling(w)
	return w
}

// filed files id as the user's one request, and as a request for many does.
func filed(t *testing.T, do func(t *testing.T, file func(*Book, *item) (failed bool))) {
	t.Run("one", func(t *testing.T) {
		do(t, func(b *Book, it *item) bool {
			w, err := b.StageDone(it.ID, true, false, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return b.SaveFilings(t.Context(), []*Filing{w})[it.ID]
		})
	})
	t.Run("many", func(t *testing.T) {
		do(t, func(b *Book, it *item) bool {
			b.mu.Lock()
			w := b.stage(it, "user")
			b.mu.Unlock()
			return b.SaveFilings(t.Context(), []*Filing{w})[it.ID]
		})
	})
}

func (b *Book) sameAsRow(t *testing.T, st *rowStore, it *item) {
	t.Helper()
	if row, live := b.state(st.row(t, it.ID)), b.state(it); row != live {
		t.Fatalf("memory and the row differ:\nrow    %s\nmemory %s", row, live)
	}
}

// What was saved is looked at without the lock, while the user files the same item: the look has copies of its own. Run with
// -race.
func TestSavedItemsAreReadWhileTheUserFiles(t *testing.T) {
	filed(t, func(t *testing.T, file func(*Book, *item) bool) {
		it, failed, bare := handled("item"), handled("failed"), handled("bare")
		it.Connector, failed.Connector = &assistantwire.InboxConnector{ThreadState: "merged"}, &assistantwire.InboxConnector{}
		b, _, _ := loaded(t, it, failed, bare)
		saved := b.SavedItems(b.refs([]*item{it, failed, bare, {ID: "item", Connector: it.Connector}}), map[string]bool{"failed": true})
		if len(saved) != 1 || saved[0].ID != "item" || saved[0] == it || saved[0].Connector == it.Connector {
			t.Fatalf("saved %+v", saved)
		}
		done := make(chan bool)
		go func() { done <- file(b, it) }()
		open := saved[0].DoneAt == nil && saved[0].Agent.State == record.AgentDrafted
		if failed := <-done; failed || !open || saved[0].DoneAt != nil {
			t.Fatalf("filing failed %v, copy open %v, then done at %v", failed, open, saved[0].DoneAt)
		}
	})
}

// A failed filing is undone before the save queued behind it is written: undone later, that save would store the
// filing and memory would be behind the row until a restart (#4924).
func TestInboxFilingRollbackPrecedesQueuedHandlingSave(t *testing.T) {
	filed(t, func(t *testing.T, file func(*Book, *item) bool) {
		it := handled("item")
		b, _, st := loaded(t, it)
		queued, saved := make(chan struct{}), make(chan struct{})
		var once sync.Once
		st.put = func(context.Context, string, []byte) (err error) {
			once.Do(func() {
				go func() {
					defer close(saved)
					b.mu.Lock()
					it.Title = "Concurrent title"
					it.Agent.QueueNote(record.InboxNote{Name: prompts.NoteNewMessages, Text: "Queued update"})
					b.mu.Unlock()
					close(queued)
					b.Save(context.Background(), b.refs([]*item{it}))
				}()
				within(t, queued, "the concurrent update did not queue its save")
				err = errDown
			})
			return err
		}
		if !file(b, it) {
			t.Fatal("the filing did not fail")
		}
		within(t, saved, "the queued save did not finish")
		row := st.row(t, "item")
		if !row.Open() || row.Suggestion == nil || !row.Agent.Wake || row.Handling.State != record.HandlingLooking ||
			row.Title != "Concurrent title" || len(row.Agent.Pending) != 20 || row.Agent.Pending[19].Text != "Queued update" {
			t.Fatalf("the queued save kept a failed closure or lost the concurrent change: %s", b.state(row))
		}
		b.sameAsRow(t, st, it)
	})
}

// A failed filing takes back only what it did: what others changed while its row was out stays.
func TestInboxFilingFailureKeepsConcurrentUpdates(t *testing.T) {
	filed(t, func(t *testing.T, file func(*Book, *item) bool) {
		it := handled("item")
		b, h, st := loaded(t, it)
		agent, suggestion := it.Agent, it.Suggestion
		st.put = func(context.Context, string, []byte) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			it.Title, it.Recap = "Concurrent title", "Concurrent recap"
			suggestion.Changes[0].Value = "review"
			agent.QueueNote(record.InboxNote{Name: prompts.NoteNewMessages, Text: "Concurrent message"})
			it.Parent = &record.InboxParent{Kind: "inbox", ID: "other", By: "user"}
			b.Touched(it.ID) // a parent edit has its own ownership, separate from filing
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainInstructed, Text: "Concurrent instruction"})
			return errDown
		}
		if !file(b, it) {
			t.Fatal("filing did not report the failed row")
		}
		if !it.Open() || it.Title != "Concurrent title" || it.Recap != "Concurrent recap" || it.Agent != agent || it.Suggestion != suggestion ||
			!agent.Wake || agent.State != record.AgentDrafted || len(agent.Pending) != 20 || agent.Pending[19].Text != "Concurrent message" || agent.NotesTold() != 21 {
			t.Fatalf("failure lost a concurrent update or kept the closure: %s", b.state(it))
		}
		if agent.Changes[0].Value != "review" || !reflect.DeepEqual(agent.Changes, suggestion.Changes) {
			t.Fatal("the shared nested changes diverged")
		}
		if len(it.Chain) != 2 || it.Chain[1].Text != "Concurrent instruction" || it.ChainSeq != 3 || it.Parent == nil {
			t.Fatalf("failure lost the concurrent chain or parent: %+v / %+v", it.Chain, it.Parent)
		}
		if len(h.delivered) != 0 || len(h.stopped) != 0 || len(h.changed) != 0 {
			t.Fatalf("a failed filing told its conversation or the apps: %d, %v, %v", len(h.delivered), h.stopped, h.changed)
		}
	})
}

func TestInboxFilingFailureRestoresCappedChain(t *testing.T) {
	filed(t, func(t *testing.T, file func(*Book, *item) bool) {
		it := handled("item")
		b, _, st := loaded(t, it)
		b.mu.Lock()
		for len(it.Chain) < record.ChainMax {
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainInstructed, Text: "Existing instruction"})
		}
		b.mu.Unlock()
		before := b.state(it)
		st.put = func(context.Context, string, []byte) error { return errDown }
		if !file(b, it) || b.state(it) != before {
			t.Fatal("a failed filing lost the head of a full chain")
		}
	})
}

// The conversation is told to stop once the row says so, and never one that took the item over meanwhile.
func TestInboxFilingSuccessKeepsNewerHandling(t *testing.T) {
	newer := func(it *item) {
		it.Agent = &record.InboxAgent{State: record.AgentDrafted, MachineID: "server", SessionID: "new-conversation", Draft: "New", Wake: true}
		it.Suggestion = &record.InboxSuggestion{Version: 8, Kind: record.SuggestReply, Text: "New", At: time.Now().UTC()}
		it.Handling = &assistantwire.InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, MachineID: "server", SessionID: "new-conversation"}
	}
	for name, change := range map[string]func(*item){"nobody": nil, "a newer conversation": newer} {
		t.Run(name, func(t *testing.T) {
			filed(t, func(t *testing.T, file func(*Book, *item) bool) {
				it := handled("item")
				b, h, st := loaded(t, it)
				var once sync.Once
				st.put = func(_ context.Context, id string, data []byte) error {
					once.Do(func() {
						b.mu.Lock()
						defer b.mu.Unlock()
						if it.Suggestion == nil || !it.Agent.Wake {
							t.Error("the closure showed before its row was stored")
						}
						if change != nil {
							change(it)
						}
					})
					return nil
				}
				if file(b, it) {
					t.Fatal("the filing row failed")
				}
				if change == nil {
					if got := <-h.delivered; got != it || it.Suggestion != nil || it.Agent.Wake || it.Handling.State != record.HandlingDone {
						t.Fatalf("the stored closure was not taken over: %s", b.state(it))
					}
					b.sameAsRow(t, st, it)
					return
				}
				// The writer that replaced handling owns its following save, queued after the filing row.
				b.Save(t.Context(), b.refs([]*item{it}))
				if it.Suggestion == nil || it.Suggestion.Version != 8 || !it.Agent.Wake || it.Handling.State != record.HandlingLooking || len(h.delivered) != 0 {
					t.Fatalf("an older closure stopped newer handling: %s", b.state(it))
				}
				b.sameAsRow(t, st, it)
			})
		})
	}
}

// A save of something else does not make a filing durable that has not reached its own write.
func TestInboxUnrelatedSaveExcludesPendingFilings(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			it := handled("item")
			b, _, st := loaded(t, it)
			var pending []*Filing
			// Hold the requests just before their save turn, without relying on mutex waiter scheduling.
			b.mu.Lock()
			for range count {
				pending = append(pending, b.stage(it, "user"))
			}
			it.Title = "Unrelated saved title"
			b.mu.Unlock()
			b.Save(t.Context(), b.refs([]*item{it}))
			row := st.row(t, "item")
			if !row.Open() || row.Title != "Unrelated saved title" || row.Suggestion == nil || !row.Agent.Wake || len(row.Chain) != 1 || row.ChainSeq != 1 {
				t.Fatalf("an unrelated save made a pending filing durable: %s", b.state(row))
			}
			st.put = func(context.Context, string, []byte) error { return errDown }
			for _, w := range pending {
				if !b.SaveFilings(t.Context(), []*Filing{w})["item"] {
					t.Fatal("the pending filing did not fail")
				}
			}
			b.sameAsRow(t, st, it)
		})
	}
}

func TestInboxNewerFilingCommitSupersedesOlderPendingWrite(t *testing.T) {
	it := handled("item")
	b, _, st := loaded(t, it)
	b.mu.Lock()
	older, newer := b.stage(it, "user"), b.stage(it, "dismissed")
	b.mu.Unlock()
	if len(b.SaveFilings(t.Context(), []*Filing{newer})) != 0 {
		t.Fatal("the newer filing failed")
	}
	st.put = func(context.Context, string, []byte) error { return errDown }
	if !b.SaveFilings(t.Context(), []*Filing{older})["item"] {
		t.Fatal("the superseded filing did not report its failed row")
	}
	if it.Open() || it.DoneBy != "dismissed" || len(it.Chain) != 2 || it.Chain[1].ID != "c3" {
		t.Fatalf("the older failed row rewound the committed filing: %s", b.state(it))
	}
	b.sameAsRow(t, st, it)
}

func TestInboxFilingPreservesHandlingChangedBeforeSave(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("fail=", fail), func(t *testing.T) {
			it := handled("item")
			b, h, st := loaded(t, it)
			b.mu.Lock()
			w := b.stage(it, "user")
			// A newer result lands after the request's action, before its row snapshot can acquire saving.
			it.Agent = &record.InboxAgent{State: record.AgentDrafted, MachineID: "server", SessionID: "new-conversation", Draft: "New", Wake: true}
			it.Suggestion = &record.InboxSuggestion{Version: 8, Kind: record.SuggestReply, Text: "New", At: time.Now().UTC()}
			it.Handling = &assistantwire.InboxHandling{Owner: record.HandlingOwner, State: record.HandlingLooking, MachineID: "server", SessionID: "new-conversation"}
			b.mu.Unlock()
			if fail {
				st.put = func(context.Context, string, []byte) error { return errDown }
			}
			if failed := b.SaveFilings(t.Context(), []*Filing{w}); failed["item"] != fail {
				t.Fatalf("failed ids = %v, want failure %v", failed, fail)
			}
			if it.Open() != fail || it.Suggestion == nil || it.Suggestion.Version != 8 || it.Agent.Draft != "New" || !it.Agent.Wake ||
				it.Handling.State != record.HandlingLooking || len(h.delivered) != 0 {
				t.Fatalf("filing closed newer handling before its own save: %s", b.state(it))
			}
		})
	}
}
