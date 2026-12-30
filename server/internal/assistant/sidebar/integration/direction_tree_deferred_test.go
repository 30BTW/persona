package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type deferredDirection struct {
	ID        string `json:"id"`
	Secretary bool   `json:"secretary"`
	Counts    struct {
		NeedsYou int `json:"needs_you"`
		CanWait  int `json:"can_wait"`
	} `json:"counts"`
	Tasks []struct {
		ID string `json:"id"`
	} `json:"tasks"`
	Deferred []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"deferred_tasks"`
}

func (d deferredDirection) deferredIDs() []string {
	out := make([]string, 0, len(d.Deferred))
	for _, row := range d.Deferred {
		out = append(out, row.ID)
	}
	return out
}

type deferredTree struct {
	Directions    []deferredDirection `json:"directions"`
	Conversations []deferredDirection `json:"conversations"`
}

func newDeferredTreeService(t *testing.T, store assistant.Store, rows []proto.Session) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		ID: "assistant", Hub: &hub{rows: rows}, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
}

func setDeferredAsks(t *testing.T, store *directionTreeStore, asked map[string]time.Time) {
	t.Helper()
	payload := make(map[string]any, len(asked))
	for id, at := range asked {
		payload[id] = map[string]any{
			"message_id": "", "machine_id": "box", "session_id": "", "changed": "", "how": "",
			"asked_at": at.UTC().Format(time.RFC3339Nano), "conclusion": true, "outcome": "decide",
			"recommend": "Preview", "why_owner": "timing", "for_briefing": true,
		}
	}
	if err := store.PutSetting(t.Context(), "assistant.acceptance", payload); err != nil {
		t.Fatal(err)
	}
}

func newDeferredStore(t *testing.T, settings assistant.Settings) *directionTreeStore {
	t.Helper()
	store := &directionTreeStore{MemStore: &platformtest.MemStore{}}
	if err := store.PutSetting(t.Context(), "assistant", settings); err != nil {
		t.Fatal(err)
	}
	return store
}

func findDirection(rows []deferredDirection, id string) *deferredDirection {
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i]
		}
	}
	return nil
}

func TestDirectionTreePreservesDeferredOnlyConversationHome(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := newDeferredStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	store.todos = []db.TodoRow{
		{ID: "held-home", Title: "Held chat decision", Origin: "chat-home", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Minute)},
	}
	store.supervision = []db.TodoSupervisionRow{{TodoID: "held-home", Supervisor: "chat-home", State: "needs_user", UpdatedAt: now.Add(-time.Minute)}}
	setDeferredAsks(t, store, map[string]time.Time{"held-home": now.Add(-time.Minute)})
	svc := newDeferredTreeService(t, store, []proto.Session{
		{MachineID: "box", SessionID: "main", Title: "Persona", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "chat-home", Title: "Side chat", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
	})

	modern := directionTreeGET[deferredTree](t, svc, conversationTreePath)
	chat := findDirection(modern.Conversations, "chat-home")
	if chat == nil || chat.Counts.CanWait != 1 || !slices.Equal(chat.deferredIDs(), []string{"held-home"}) {
		t.Fatalf("conversation homes = %+v, want chat-home with deferred held-home", modern.Conversations)
	}

	legacy := directionTreeGET[deferredTree](t, svc, directionTreePath)
	if len(legacy.Conversations) != 0 {
		t.Fatalf("legacy conversations = %+v, want omitted", legacy.Conversations)
	}
	secretary := findDirection(legacy.Directions, "main")
	if secretary == nil || !secretary.Secretary || secretary.Counts.CanWait != 1 || !slices.Equal(secretary.deferredIDs(), []string{"held-home"}) {
		t.Fatalf("legacy secretary = %+v, want deferred held-home folded", legacy.Directions)
	}
}

func TestDirectionTreeExcludesCarriedDeferredSteps(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := newDeferredStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	store.todos = []db.TodoRow{
		{ID: "parent-open", Title: "Open parent", Origin: "chat-home", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
		{ID: "child-held", Title: "Held child step", Origin: "chat-home", PartOf: "parent-open", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
		{ID: "free-held", Title: "Held free decision", Origin: "chat-home", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "parent-open", Supervisor: "main", State: "needs_user", UpdatedAt: now.Add(-time.Minute)},
		{TodoID: "child-held", Supervisor: "chat-home", State: "needs_user", UpdatedAt: now.Add(-time.Minute)},
		{TodoID: "free-held", Supervisor: "chat-home", State: "needs_user", UpdatedAt: now.Add(-time.Minute)},
	}
	setDeferredAsks(t, store, map[string]time.Time{"child-held": now.Add(-time.Minute), "free-held": now.Add(-time.Minute)})
	svc := newDeferredTreeService(t, store, []proto.Session{
		{MachineID: "box", SessionID: "main", Title: "Persona", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "chat-home", Title: "Side chat", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
	})

	modern := directionTreeGET[deferredTree](t, svc, conversationTreePath)
	chat := findDirection(modern.Conversations, "chat-home")
	if chat == nil {
		t.Fatalf("conversation homes = %+v, want chat-home", modern.Conversations)
	}
	if !slices.Equal(chat.deferredIDs(), []string{"free-held"}) || chat.Counts.CanWait != 1 {
		t.Fatalf("chat-home deferred = %v counts.can_wait=%d, want only free-held; tree=%s", chat.deferredIDs(), chat.Counts.CanWait, mustJSON(t, modern))
	}
}

func TestDirectionTreeRedactsPrivateDeferredTasksAndCounts(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := newDeferredStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"lead_a"}})
	store.todos = []db.TodoRow{
		{ID: "secret-held", Title: "Secret held decision", Origin: "secret-conv", ConversationID: "secret-conv", DirectionID: "lead_a", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
		{ID: "public-lead-held", Title: "Public lead decision", Origin: "main", DirectionID: "lead_a", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
		{ID: "public-held", Title: "Public held decision", Origin: "main", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "secret-held", Supervisor: "lead_a", State: "needs_user", UpdatedAt: now.Add(-time.Minute)},
		{TodoID: "public-lead-held", Supervisor: "lead_a", State: "needs_user", UpdatedAt: now.Add(-time.Minute)},
		{TodoID: "public-held", Supervisor: "main", State: "needs_user", UpdatedAt: now.Add(-time.Minute)},
	}
	setDeferredAsks(t, store, map[string]time.Time{"secret-held": now.Add(-time.Minute), "public-lead-held": now.Add(-time.Minute), "public-held": now.Add(-time.Minute)})
	svc := newDeferredTreeService(t, store, []proto.Session{
		{MachineID: "box", SessionID: "main", Title: "Persona", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "lead_a", Title: "Lead", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "secret-conv", Title: "Secret chat", Space: "secret", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
	})

	for _, path := range []string{conversationTreePath, directionTreePath} {
		raw := httptestGetBody(t, svc, path)
		if strings.Contains(raw, "secret-held") || strings.Contains(raw, "Secret held decision") {
			t.Fatalf("GET %s leaked private deferred task: %s", path, raw)
		}
		var tree deferredTree
		if err := json.Unmarshal([]byte(raw), &tree); err != nil {
			t.Fatal(err)
		}
		lead := findDirection(tree.Directions, "lead_a")
		if lead == nil || lead.Counts.CanWait != 1 || !slices.Equal(lead.deferredIDs(), []string{"public-lead-held"}) {
			t.Fatalf("GET %s lead_a = %+v, want only public-lead-held", path, lead)
		}
		secretary := findDirection(tree.Directions, "main")
		if secretary == nil || secretary.Counts.CanWait != 1 || !slices.Equal(secretary.deferredIDs(), []string{"public-held"}) {
			t.Fatalf("GET %s secretary = %+v, want only public-held", path, secretary)
		}
	}
}

func TestDirectionTreeDeferredOrderPreservedAfterPrivacyRedaction(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := &scaleDirectionStore{directionTreeStore: &directionTreeStore{MemStore: &platformtest.MemStore{}}}
	if err := store.PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	kindConfig, err := json.Marshal(assistantwire.TrackKindConfig{
		Schema: assistantwire.TrackKindSchema, Template: "space", Context: "track",
		Attention:   assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
		Supervision: "none", Assembly: "track",
	})
	if err != nil {
		t.Fatal(err)
	}
	store.trackKinds = []db.TrackKind{{Slug: "space", Title: "Space", Config: kindConfig, Revision: 1}}
	store.tracks = []db.Track{{
		Supervisor: "private-seat", Slug: "private-space", Kind: "space", Template: "space",
		DirName: "tracks/private-space", ConfigOverride: []byte(`{"space_privacy":true}`), Revision: 1,
	}}
	store.todos = []db.TodoRow{
		{ID: "secret-chat-open", Title: "Secret chat work", Origin: "chat-home", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-time.Minute)},
		{ID: "a_old", Title: "Older held decision", Origin: "chat-home", CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
		{ID: "z_new", Title: "Newer held decision", Origin: "chat-home", CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-time.Hour)},
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "secret-chat-open", Supervisor: "private-seat", UpdatedAt: now.Add(-time.Minute)},
		{TodoID: "a_old", Supervisor: "chat-home", State: "needs_user", UpdatedAt: now.Add(-2 * time.Hour)},
		{TodoID: "z_new", Supervisor: "chat-home", State: "needs_user", UpdatedAt: now.Add(-time.Hour)},
	}
	setDeferredAsks(t, store.directionTreeStore, map[string]time.Time{"a_old": now.Add(-3 * time.Hour), "z_new": now.Add(-3 * time.Hour)})
	svc := newDeferredTreeService(t, store, []proto.Session{
		{MachineID: "box", SessionID: "main", Title: "Persona", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
		{MachineID: "box", SessionID: "chat-home", Title: "Side chat", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle},
	})

	legacy := directionTreeGET[deferredTree](t, svc, directionTreePath)
	raw := mustJSON(t, legacy)
	if strings.Contains(raw, "secret-chat-open") || strings.Contains(raw, "Secret chat work") {
		t.Fatalf("legacy tree leaked private chat task: %s", raw)
	}
	secretary := findDirection(legacy.Directions, "main")
	if secretary == nil || !slices.Equal(secretary.deferredIDs(), []string{"z_new", "a_old"}) {
		t.Fatalf("legacy secretary deferred = %v, want newest-first [z_new a_old] after same-row redaction", secretary)
	}
}

func httptestGetBody(t *testing.T, svc *assistant.Service, path string) string {
	t.Helper()
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
