//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLegacyProjectionMergesDedupesAndSortsConversationDeferred(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	in := directionTree{
		Directions: []treeDirection{{
			ID:        "main",
			Secretary: true,
			Counts:    treeCounts{NeedsYou: 1, CanWait: 1},
			Tasks:     []treeTask{},
			Deferred:  []treeDeferredTask{{ID: "b", Title: "B", last: now.Add(-3 * time.Hour)}},
		}},
		Conversations: []treeDirection{
			{
				ID:       "chat-one",
				Counts:   treeCounts{NeedsYou: 1, CanWait: 2},
				Tasks:    []treeTask{{ID: "open-one", Title: "Open", State: treeNeedsYou}},
				Deferred: []treeDeferredTask{{ID: "b", Title: "B again", last: now.Add(-3 * time.Hour)}, {ID: "c", Title: "C", last: now.Add(-2 * time.Hour)}},
			},
			{
				ID:       "chat-two",
				Counts:   treeCounts{CanWait: 1},
				Deferred: []treeDeferredTask{{ID: "a", Title: "A", last: now.Add(-1 * time.Hour)}},
			},
		},
	}
	legacy := in.legacyProjection()
	if len(legacy.Conversations) != 0 {
		t.Fatalf("legacy conversations = %+v, want omitted", legacy.Conversations)
	}
	if len(legacy.Directions) != 1 || !legacy.Directions[0].Secretary {
		t.Fatalf("legacy directions = %+v", legacy.Directions)
	}
	sec := legacy.Directions[0]
	if sec.Counts.CanWait != 4 {
		t.Errorf("legacy secretary counts.can_wait = %d, want 4", sec.Counts.CanWait)
	}
	if sec.Counts.NeedsYou != 2 {
		t.Errorf("legacy secretary needs_you = %d, want 2 (deferred never counted in needs_you)", sec.Counts.NeedsYou)
	}
	if got := taskIDs(sec); !slices.Equal(got, []string{"open-one"}) {
		t.Errorf("legacy secretary tasks = %v, want only open task", got)
	}
	var deferredIDs []string
	for _, d := range sec.Deferred {
		deferredIDs = append(deferredIDs, d.ID)
	}
	if !slices.Equal(deferredIDs, []string{"a", "c", "b"}) {
		t.Errorf("legacy secretary deferred_tasks = %v, want deduped newest-first [a c b]", deferredIDs)
	}
	if len(in.Directions[0].Deferred) != 1 {
		t.Errorf("legacyProjection mutated source deferred: %v", in.Directions[0].Deferred)
	}
}

// Without ?conversation_homes=1 the legacy route folds ordinary-conversation tasks and deferred briefing
// decisions into the secretary group: counts.can_wait adds up, deferred_tasks list/dedupe/sort, and neither
// changes needs_you or enters tasks[].
func TestDirectionTreeWithoutConversationHomesFoldsDeferredIntoSecretary(t *testing.T) {
	e := directionEnv(t, &memStore{})
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "main"
		v.Leaders = []string{"conv_lead"}
	})
	e.title("main", "Persona")
	e.title("conv_lead", "Product")
	e.title("chat-home", "Side chat")
	e.f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main", Title: "Persona", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{MachineID: "server", SessionID: "conv_lead", Title: "Product", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		proto.Session{MachineID: "server", SessionID: "chat-home", Title: "Side chat", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
	)
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)
	deadline := now.Add(24 * time.Hour)
	reversible := true
	options := []DecisionOption{{Label: "Preview", LeadsTo: "Fast"}, {Label: "Stable", LeadsTo: "Slow"}}

	openTask := e.task("Open chat task", func(td *Todo) {
		td.Origin = "chat-home"
		td.Supervision = &Supervision{Supervisor: "chat-home", UpdatedAt: recent}
	})
	heldAsk := &acceptance.Ask{
		Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "Pick later", Recommend: "Preview",
		Options: options, AskedAt: recent, Deadline: deadline, Reversible: true, ForBriefing: true,
	}
	heldID := e.task("Held chat decision", func(td *Todo) {
		td.Origin = "chat-home"
		td.Supervision = &Supervision{Supervisor: "chat-home", State: todobook.ReviewNeedsUser, UpdatedAt: recent,
			Reviews: []TaskReview{{At: recent, Verdict: todobook.ReviewNeedsUser, Reason: "Pick later", Recommend: "Preview", Options: options, Deadline: &deadline, Reversible: &reversible}}}
	})
	leadAsk := &acceptance.Ask{
		Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "Pick later", Recommend: "Preview",
		Options: options, AskedAt: recent, Deadline: deadline, Reversible: true, ForBriefing: true,
	}
	leadHeldID := e.task("Held lead decision", func(td *Todo) {
		td.Origin = "conv_lead"
		td.DirectionID = "conv_lead"
		td.Supervision = &Supervision{Supervisor: "conv_lead", State: todobook.ReviewNeedsUser, UpdatedAt: recent,
			Reviews: []TaskReview{{At: recent, Verdict: todobook.ReviewNeedsUser, Reason: "Pick later", Recommend: "Preview", Options: options, Deadline: &deadline, Reversible: &reversible}}}
	})
	acceptancetest.PutAll(e.s.accept, map[string]*acceptance.Ask{heldID: heldAsk, leadHeldID: leadAsk})

	readTree := func(query string) directionTree {
		t.Helper()
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/assistant/directions/tree"+query, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET tree%s: %d %s", query, rec.Code, rec.Body)
		}
		var out directionTree
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode tree%s: %v", query, err)
		}
		return out
	}

	modern := readTree("?conversation_homes=1")
	if len(modern.Conversations) != 1 || modern.Conversations[0].ID != "chat-home" {
		t.Fatalf("conversation homes = %+v, want chat-home", modern.Conversations)
	}
	chat := modern.Conversations[0]
	if chat.Counts.CanWait != 1 || len(chat.Deferred) != 1 || chat.Deferred[0].ID != heldID {
		t.Fatalf("conversation chat-home deferred = counts %d, %+v", chat.Counts.CanWait, chat.Deferred)
	}
	if slices.Contains(taskIDs(chat), heldID) || slices.Contains(taskIDs(chat), openTask) == false {
		t.Fatalf("conversation chat-home tasks = %v, want %s only", taskIDs(chat), openTask)
	}

	legacy := readTree("")
	if len(legacy.Conversations) != 0 {
		t.Fatalf("legacy conversations = %+v, want omitted", legacy.Conversations)
	}
	var secretary *treeDirection
	var lead *treeDirection
	for i := range legacy.Directions {
		switch {
		case legacy.Directions[i].Secretary:
			secretary = &legacy.Directions[i]
		case legacy.Directions[i].ID == "conv_lead":
			lead = &legacy.Directions[i]
		}
	}
	if secretary == nil || lead == nil {
		t.Fatalf("legacy directions missing secretary/lead: %+v", legacy.Directions)
	}
	secretaryDeferred := map[string]bool{}
	for _, d := range secretary.Deferred {
		secretaryDeferred[d.ID] = true
	}
	if !secretaryDeferred[heldID] || !slices.Equal(taskIDs(*secretary), []string{openTask}) {
		t.Fatalf("legacy secretary deferred=%v tasks=%v, want held %s folded and open %s only", secretaryDeferred, taskIDs(*secretary), heldID, openTask)
	}
	if secretary.Counts.CanWait != 1 {
		t.Errorf("legacy secretary counts.can_wait = %d, want 1", secretary.Counts.CanWait)
	}
	if slices.Contains(taskIDs(*secretary), heldID) {
		t.Errorf("legacy secretary tasks include deferred %s", heldID)
	}
	if len(lead.Deferred) != 1 || lead.Deferred[0].ID != leadHeldID || lead.Counts.CanWait != 1 {
		t.Errorf("legacy lead deferred = %+v counts.can_wait=%d, want %s", lead.Deferred, lead.Counts.CanWait, leadHeldID)
	}
	// The deferred task is not a needs_you request in either layout.
	needsInTasks := 0
	for _, tk := range secretary.Tasks {
		if tk.ID == heldID {
			needsInTasks++
		}
	}
	if needsInTasks != 0 {
		t.Errorf("deferred task appeared in needs_you tasks")
	}
}
