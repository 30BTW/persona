package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convpins/pintest"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type spaceTrackTodoStore struct {
	*memTodoStore
	tracks []db.Track
}

func (s *spaceTrackTodoStore) Tracks(_ context.Context) ([]db.Track, error) { return s.tracks, nil }

func TestPhase2PinnedConversationLongCompactWindow(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", nil)
	pinned := idleAssistant("pin-0001")
	pinned.Title = "Pinned line"
	plain := idleAssistant("plain-0001")
	plain.Title = "Temporary chat"
	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), pinned, plain)

	// Unpinned ordinary conversation gets no main_compact_window or is_leader attestation.
	beforeParams, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "mac", SessionID: "pin-0001", Params: map[string]any{"text": "hi", "main_compact_window": 1},
	})
	if err != nil {
		t.Fatalf("SendParams unpinned: %v", err)
	}
	if beforeParams["main_compact_window"] != nil || beforeParams["is_leader"] != nil {
		t.Fatalf("unpinned conversation unexpectedly carried compact window / leader flag: %+v", beforeParams)
	}

	// Pin the conversation via the app pin route -> receives main_compact_window + idle_compaction + is_leader.
	pinRec := httptest.NewRecorder()
	svc.ServeHTTP(pinRec, httptest.NewRequest(http.MethodPost, g.Root+"/conversations/pin-0001/pin", nil))
	if pinRec.Code != http.StatusOK {
		t.Fatalf("POST pin = %d: %s", pinRec.Code, pinRec.Body)
	}
	pinnedParams, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "mac", SessionID: "pin-0001", Params: map[string]any{"text": "hi"},
	})
	if err != nil {
		t.Fatalf("SendParams pinned: %v", err)
	}
	if pinnedParams["main_compact_window"] != 400_000 || pinnedParams["is_leader"] != true || pinnedParams["idle_compaction"] == nil {
		t.Fatalf("pinned conversation missing long compact window/policy: %+v", pinnedParams)
	}
	// Plain unpinned chat stays unaffected.
	plainParams, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "mac", SessionID: "plain-0001", Params: map[string]any{"text": "hi"},
	})
	if err != nil {
		t.Fatalf("SendParams plain: %v", err)
	}
	if plainParams["main_compact_window"] != nil || plainParams["is_leader"] != nil {
		t.Fatalf("unpinned plain chat carried compact window: %+v", plainParams)
	}

	// Unpinning restores ordinary compaction window immediately.
	unpinRec := httptest.NewRecorder()
	svc.ServeHTTP(unpinRec, httptest.NewRequest(http.MethodDelete, g.Root+"/conversations/pin-0001/pin", nil))
	if unpinRec.Code != http.StatusOK {
		t.Fatalf("DELETE pin = %d: %s", unpinRec.Code, unpinRec.Body)
	}
	afterParams, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "mac", SessionID: "pin-0001", Params: map[string]any{"text": "hi"},
	})
	if err != nil {
		t.Fatalf("SendParams after unpin: %v", err)
	}
	if afterParams["main_compact_window"] != nil || afterParams["is_leader"] != nil {
		t.Fatalf("unpinned conversation retained compact window: %+v", afterParams)
	}
}

func TestPhase2ConversationDirectionsRollbackSafety(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{"lead-0001"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"lead-0001": map[string]any{"machine_id": "mac", "name": "Core", "by": "user", "at": time.Now().UTC()},
	})
	side := idleAssistant("side-rb-0001")
	side.Title = "Rollback check"
	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("lead-0001"), side)

	// Save notes, auto-review policy, and progress on ordinary conversation.
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, g.Root+"/directions/side-rb-0001/notes", strings.NewReader(`{"notes":"Preserve rollback safety."}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT notes = %d: %s", rec.Code, rec.Body)
	}
	recPol := httptest.NewRecorder()
	svc.ServeHTTP(recPol, httptest.NewRequest(http.MethodPut, g.Root+"/directions/side-rb-0001/auto-review-policy", strings.NewReader(`{"auto_review_policy":"on_demand"}`)))
	if recPol.Code != http.StatusOK {
		t.Fatalf("PUT policy = %d: %s", recPol.Code, recPol.Body)
	}
	res := svc.Tool(ctx, assistant.ToolCall{
		Name: "leader_progress", MachineID: "mac", SessionID: "side-rb-0001",
		Arguments: json.RawMessage(`{"doing":"Verifying rollback isolation"}`),
	})
	if res.IsError {
		t.Fatalf("leader_progress failed: %+v", res)
	}

	// Simulate an older manager rewriting assistant.directions (it knows nothing about assistant.conversation_directions).
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"lead-0001": map[string]any{"machine_id": "mac", "name": "Core", "notes": "Legacy edit", "by": "user", "at": time.Now().UTC()},
	})

	// Roll forward with a fresh Service instance reading from the same store.
	restarted, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("lead-0001"), side)
	params, err := restarted.SendParams(ctx, assistant.SendParams{MachineID: "mac", SessionID: "side-rb-0001", Params: map[string]any{}})
	if err != nil {
		t.Fatalf("SendParams after rollback/rollforward: %v", err)
	}
	instr, _ := params["supervision_instructions"].(string)
	if !strings.Contains(instr, "Preserve rollback safety.") {
		t.Fatalf("ordinary conversation notes lost after old manager rewrote assistant.directions: %q", instr)
	}
	// direction_get from main sees the ordinary conversation's notes, policy, and progress.
	getRes := restarted.Tool(ctx, assistant.ToolCall{
		Name: "direction_get", MachineID: "mac", SessionID: "main-0001",
		Arguments: json.RawMessage(`{"id":"side-rb-0001"}`),
	})
	if getRes.IsError || len(getRes.Content) == 0 {
		t.Fatalf("direction_get for ordinary conversation failed: %+v", getRes)
	}
	raw := getRes.Content[0].Text
	for _, want := range []string{"Preserve rollback safety.", `"auto_review_policy":"on_demand"`, "Verifying rollback isolation"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("direction_get missing %q: %s", want, raw)
		}
	}
}

func TestPhase2MainSnapshotIncludesPinnedAndActiveConversations(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	now := time.Now().UTC()

	// Seed profile with main, one legacy leader, and one pinned ordinary conversation.
	profile := assistant.Settings{
		Main:      "main-0001",
		MachineID: "mac",
		Leaders:   []string{"lead-0001"},
		Lists:     pintest.Pinned(w.ConversationPin{ConversationID: wireids.ConversationID("pin-0001"), MachineID: wireids.MachineID("mac")}),
	}
	g.Put(t, st, settings.ProfileKey, profile)
	g.Put(t, st, "assistant.titles", map[string]any{
		"lead-0001":   map[string]any{"title": "Platform Direction", "machine_id": "mac", "at": now},
		"pin-0001":    map[string]any{"title": "Release Watch", "machine_id": "mac", "at": now},
		"active-0001": map[string]any{"title": "Incident Triage", "machine_id": "mac", "at": now},
		"quiet-0001":  map[string]any{"title": "Silent Scratchpad", "machine_id": "mac", "at": now},
		"priv-0001":   map[string]any{"title": "Secret Health Note", "machine_id": "mac", "at": now},
	})
	// Active unpinned conversation owns an open supervised task.
	st.todos["todo_active_side"] = db.TodoRow{ID: "todo_active_side", Title: "Check latency spike", Origin: "active-0001", CreatedAt: now, UpdatedAt: now}
	st.sups["todo_active_side"] = db.TodoSupervisionRow{TodoID: "todo_active_side", Supervisor: "active-0001", SupervisorSource: "plan", UpdatedAt: now}
	// Private-space conversation owns an open task — must stay hidden from main snapshot.
	st.todos["todo_priv_side"] = db.TodoRow{ID: "todo_priv_side", Title: "Private task", Origin: "priv-0001", CreatedAt: now, UpdatedAt: now}
	st.sups["todo_priv_side"] = db.TodoSupervisionRow{TodoID: "todo_priv_side", Supervisor: "priv-0001", SupervisorSource: "plan", UpdatedAt: now}

	privChat := idleAssistant("priv-0001")
	privChat.Space = "private-vault"
	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"),
		idleAssistant("lead-0001"),
		idleAssistant("pin-0001"),
		idleAssistant("active-0001"),
		idleAssistant("quiet-0001"),
		privChat,
	)

	// Record fresh goal-level progress on the pinned conversation.
	progRes := svc.Tool(ctx, assistant.ToolCall{
		Name: "leader_progress", MachineID: "mac", SessionID: "pin-0001",
		Arguments: json.RawMessage(`{"doing":"Monitoring canary error rate"}`),
	})
	if progRes.IsError {
		t.Fatalf("leader_progress on pinned chat failed: %+v", progRes)
	}

	snap := svc.Context(ctx, assistant.ContextParams{MachineID: "mac", SessionID: "main-0001"}).Text
	// Extract the directions header section (before the live snapshot bullets) to verify direction membership precisely.
	dirHeader, _, _ := strings.Cut(snap, "\n- 现在：")
	for _, want := range []string{"lead-0001", "Platform Direction", "pin-0001", "Release Watch", "Monitoring canary error rate", "active-0001", "Incident Triage"} {
		if !strings.Contains(dirHeader, want) {
			t.Fatalf("main snapshot directions section missing %q:\n%s", want, dirHeader)
		}
	}
	for _, forbidden := range []string{"quiet-0001", "Silent Scratchpad", "priv-0001", "Secret Health Note"} {
		if strings.Contains(dirHeader, forbidden) {
			t.Fatalf("main snapshot directions section unexpectedly included %q:\n%s", forbidden, dirHeader)
		}
	}

	// Legacy GET /api/v1/assistant/leaders must not be polluted by conversation-only records.
	leadersRec := httptest.NewRecorder()
	svc.ServeHTTP(leadersRec, httptest.NewRequest(http.MethodGet, g.Root+"/leaders", nil))
	if leadersRec.Code != http.StatusOK {
		t.Fatalf("GET /leaders = %d: %s", leadersRec.Code, leadersRec.Body)
	}
	if strings.Contains(leadersRec.Body.String(), "pin-0001") || strings.Contains(leadersRec.Body.String(), "active-0001") {
		t.Fatalf("GET /leaders polluted by ordinary conversations: %s", leadersRec.Body)
	}
	var convBook map[string]json.RawMessage
	if _, err := st.Setting(ctx, convpins.ConversationDirectionsKey, &convBook); err != nil || len(convBook) == 0 {
		t.Fatalf("expected conversation directions stored in %s: %v %+v", convpins.ConversationDirectionsKey, err, convBook)
	}
	_ = proto.StatusIdle
}

func TestPhase2SpaceSupervisorNotesAndPolicyIsolation(t *testing.T) {
	ctx := t.Context()
	base := newMemTodoStore()
	st := &spaceTrackTodoStore{
		memTodoStore: base,
		tracks: []db.Track{{
			Slug:       "space-ops",
			Kind:       "space",
			Title:      "Ops Space",
			Template:   "plain",
			Supervisor: "space-lead-0001",
		}},
	}
	seedProfileRaw(t, st, "main-0001", []string{"lead-0001"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"lead-0001": map[string]any{"machine_id": "mac", "name": "Core", "by": "user", "at": time.Now().UTC()},
	})
	spaceLead := idleAssistant("space-lead-0001")
	spaceLead.Title = "Ops Lead"
	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("lead-0001"), spaceLead)

	// Write notes and auto-review policy for the active space supervisor (not in assistant.leaders).
	recNotes := httptest.NewRecorder()
	svc.ServeHTTP(recNotes, httptest.NewRequest(http.MethodPut, g.Root+"/directions/space-lead-0001/notes", strings.NewReader(`{"notes":"Space ops checklist: verify SLO."}`)))
	if recNotes.Code != http.StatusOK {
		t.Fatalf("PUT notes for space supervisor = %d: %s", recNotes.Code, recNotes.Body)
	}
	recPolicy := httptest.NewRecorder()
	svc.ServeHTTP(recPolicy, httptest.NewRequest(http.MethodPut, g.Root+"/directions/space-lead-0001/auto-review-policy", strings.NewReader(`{"auto_review_policy":"before_leader"}`)))
	if recPolicy.Code != http.StatusOK {
		t.Fatalf("PUT auto-review-policy for space supervisor = %d: %s", recPolicy.Code, recPolicy.Body)
	}

	// Verify it is stored in assistant.conversation_directions (not legacy assistant.directions) and never ended.
	var legacy map[string]json.RawMessage
	if _, err := st.Setting(ctx, settings.DirectionsKey, &legacy); err != nil {
		t.Fatal(err)
	}
	if _, leaked := legacy["space-lead-0001"]; leaked {
		t.Fatalf("space supervisor notes leaked into legacy assistant.directions: %+v", legacy)
	}
	var conv map[string]struct {
		Notes            string             `json:"notes"`
		AutoReviewPolicy w.AutoReviewPolicy `json:"auto_review_policy"`
		EndedAt          *time.Time         `json:"ended_at"`
		ConversationOnly bool               `json:"conversation_only"`
	}
	if _, err := st.Setting(ctx, convpins.ConversationDirectionsKey, &conv); err != nil {
		t.Fatal(err)
	}
	entry, ok := conv["space-lead-0001"]
	if !ok || !entry.ConversationOnly || entry.EndedAt != nil || entry.Notes != "Space ops checklist: verify SLO." || entry.AutoReviewPolicy != w.AutoReviewPolicyBeforeLeader {
		t.Fatalf("space supervisor conversation direction record mismatch: %+v", entry)
	}

	// Notes are injected into the space supervisor's own role policy on idle send.
	params, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "mac", SessionID: "space-lead-0001", Params: map[string]any{}})
	if err != nil {
		t.Fatalf("SendParams for space supervisor: %v", err)
	}
	instr, _ := params["supervision_instructions"].(string)
	if !strings.Contains(instr, "Space ops checklist: verify SLO.") {
		t.Fatalf("space supervisor policy missing saved notes: %q", instr)
	}

	// Simulate an older manager rewriting assistant.directions: space supervisor notes remain intact and un-ended.
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"lead-0001": map[string]any{"machine_id": "mac", "name": "Core", "by": "user", "at": time.Now().UTC()},
	})
	restarted, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("lead-0001"), spaceLead)
	paramsAfter, err := restarted.SendParams(ctx, assistant.SendParams{MachineID: "mac", SessionID: "space-lead-0001", Params: map[string]any{}})
	if err != nil {
		t.Fatalf("SendParams after restart: %v", err)
	}
	if got, _ := paramsAfter["supervision_instructions"].(string); !strings.Contains(got, "Space ops checklist: verify SLO.") {
		t.Fatalf("space supervisor notes lost after restart: %q", got)
	}
}

func TestPhase2BriefingIncludesPinnedAndActiveConversationsAndSkipsQuietOnes(t *testing.T) {
	st := newMemTodoStore()
	now := time.Now().UTC()

	// Seed profile with main, one legacy leader, one active pinned conversation, and one quiet pinned conversation.
	g.Put(t, st, settings.ProfileKey, assistant.Settings{
		Main:      "main-0001",
		MachineID: "mac",
		Leaders:   []string{"lead-0001"},
		Lists:     pintest.Pinned(w.ConversationPin{ConversationID: wireids.ConversationID("pin-active-0001"), MachineID: wireids.MachineID("mac")}, w.ConversationPin{ConversationID: wireids.ConversationID("pin-quiet-0001"), MachineID: wireids.MachineID("mac")}),
	})
	g.Put(t, st, "assistant.titles", map[string]any{
		"lead-0001":       map[string]any{"title": "Platform", "machine_id": "mac", "at": now},
		"pin-active-0001": map[string]any{"title": "Canary Line", "machine_id": "mac", "at": now},
		"pin-quiet-0001":  map[string]any{"title": "Quiet Pin", "machine_id": "mac", "at": now},
		"side-open-0001":  map[string]any{"title": "Bug Triage", "machine_id": "mac", "at": now},
		"side-empty-0001": map[string]any{"title": "Empty Chat", "machine_id": "mac", "at": now},
	})
	st.todos["todo_pin_open"] = db.TodoRow{ID: "todo_pin_open", Title: "Check canary metrics", Origin: "pin-active-0001", CreatedAt: now, UpdatedAt: now}
	st.sups["todo_pin_open"] = db.TodoSupervisionRow{TodoID: "todo_pin_open", Supervisor: "pin-active-0001", SupervisorSource: "plan", UpdatedAt: now}
	st.todos["todo_side_open"] = db.TodoRow{ID: "todo_side_open", Title: "Reproduce crash", Origin: "side-open-0001", CreatedAt: now, UpdatedAt: now}
	st.sups["todo_side_open"] = db.TodoSupervisionRow{TodoID: "todo_side_open", Supervisor: "side-open-0001", SupervisorSource: "plan", UpdatedAt: now}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"),
		idleAssistant("lead-0001"),
		idleAssistant("pin-active-0001"),
		idleAssistant("pin-quiet-0001"),
		idleAssistant("side-open-0001"),
		idleAssistant("side-empty-0001"),
	)

	// Verify GET /api/v1/assistant/directions/tree?conversation_homes=1 shows active ordinary conversations
	// while legacy GET /api/v1/assistant/directions/tree keeps the legacy projection untouched.
	recHomes := httptest.NewRecorder()
	svc.ServeHTTP(recHomes, httptest.NewRequest(http.MethodGet, g.Root+"/directions/tree?conversation_homes=1", nil))
	if recHomes.Code != http.StatusOK {
		t.Fatalf("GET tree?conversation_homes=1 = %d: %s", recHomes.Code, recHomes.Body)
	}
	var treeHomes struct {
		Directions    []struct{ ID string } `json:"directions"`
		Conversations []struct{ ID string } `json:"conversations"`
	}
	if err := json.Unmarshal(recHomes.Body.Bytes(), &treeHomes); err != nil {
		t.Fatal(err)
	}
	var convIDs []string
	for _, c := range treeHomes.Conversations {
		convIDs = append(convIDs, c.ID)
	}
	if !strings.Contains(strings.Join(convIDs, ","), "pin-active-0001") || !strings.Contains(strings.Join(convIDs, ","), "side-open-0001") {
		t.Fatalf("conversation_homes=1 missing active conversations: %v", convIDs)
	}
	if strings.Contains(strings.Join(convIDs, ","), "side-empty-0001") {
		t.Fatalf("conversation_homes=1 included silent empty conversation: %v", convIDs)
	}

	recLegacy := httptest.NewRecorder()
	svc.ServeHTTP(recLegacy, httptest.NewRequest(http.MethodGet, g.Root+"/directions/tree", nil))
	if recLegacy.Code != http.StatusOK {
		t.Fatalf("GET legacy tree = %d: %s", recLegacy.Code, recLegacy.Body)
	}
	var treeLegacy struct {
		Conversations []struct{ ID string } `json:"conversations"`
	}
	if err := json.Unmarshal(recLegacy.Body.Bytes(), &treeLegacy); err != nil {
		t.Fatal(err)
	}
	if len(treeLegacy.Conversations) != 0 {
		t.Fatalf("legacy tree projection unexpectedly populated conversations: %+v", treeLegacy.Conversations)
	}
}

type kbHelloNode struct {
	*handoffNode
}

func (n *kbHelloNode) Hello(ctx context.Context) (w.Hello, error) {
	h, err := n.handoffNode.Hello(ctx)
	h.KB = &w.KBSettings{}
	return h, err
}

func TestPhase2OutsideDirectionPreservesPhase1ConversationOnlyRecords(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	now := time.Now().UTC()

	// Seed a Phase 1 upgrade state: a ConversationOnly record still lives in legacy assistant.directions
	// and has not yet been written to assistant.conversation_directions.
	seedProfileRaw(t, st, "main-0001", []string{"lead-0001"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"lead-0001": map[string]any{"machine_id": "mac", "name": "Core", "by": "user", "at": now},
		"side-p1": map[string]any{
			"machine_id":         "mac",
			"by":                 "user",
			"at":                 now,
			"notes":              "Phase 1 notes must survive outside direction creation.",
			"auto_review_policy": "before_leader",
			"progress":           map[string]any{"reached": "Migrated", "at": now},
			"conversation_only":  true,
		},
	})

	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatalf("kb.NewStore: %v", err)
	}
	eng := &kb.Engine{Store: kbStore}
	if _, err := eng.Apply(kb.KindProject, "release", kb.Update{Name: "Release", Kind: "long"}); err != nil {
		t.Fatalf("kb.Apply: %v", err)
	}

	newSvc := func() *assistant.Service {
		t.Helper()
		base := g.Inventory("mac")
		base.Rows = []proto.Session{idleAssistant("main-0001"), idleAssistant("lead-0001"), idleAssistant("side-p1")}
		hn := &handoffNode{Node: base}
		svc := assistant.New(assistant.Options{
			Store:   func() assistant.Store { return st },
			Hub:     &kbHelloNode{handoffNode: hn},
			Devices: &handoffDevices{node: hn},
			KB:      &knowledge.Options{Dir: kbDir},
			Modules: []modapi.Module{},
		})
		return svc
	}

	svc := newSvc()
	// First book write after upgrading to Phase 2 is POST /api/v1/assistant/directions (createOutsideDirection).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, g.Root+"/directions", strings.NewReader(`{"name":"External Release","project":"release"}`))
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /directions = %d: %s", rec.Code, rec.Body)
	}

	// Verify legacy assistant.directions no longer holds side-p1, while assistant.conversation_directions persisted it.
	var legacy map[string]json.RawMessage
	if _, err := st.Setting(ctx, settings.DirectionsKey, &legacy); err != nil {
		t.Fatal(err)
	}
	if _, leaked := legacy["side-p1"]; leaked {
		t.Fatalf("side-p1 still in legacy assistant.directions after outside direction creation: %+v", legacy)
	}
	var conv map[string]struct {
		Notes            string                    `json:"notes"`
		AutoReviewPolicy w.AutoReviewPolicy        `json:"auto_review_policy"`
		Progress         *w.LeaderProgressSnapshot `json:"progress"`
		ConversationOnly bool                      `json:"conversation_only"`
	}
	if _, err := st.Setting(ctx, convpins.ConversationDirectionsKey, &conv); err != nil {
		t.Fatal(err)
	}
	entry, ok := conv["side-p1"]
	if !ok || !entry.ConversationOnly || entry.Notes != "Phase 1 notes must survive outside direction creation." ||
		entry.AutoReviewPolicy != w.AutoReviewPolicyBeforeLeader || entry.Progress == nil || entry.Progress.Reached != "Migrated" {
		t.Fatalf("Phase 1 conversation-only record lost or altered in %s: %+v", convpins.ConversationDirectionsKey, entry)
	}

	// Reload with a fresh Service instance to verify durability across restart.
	reloaded := newSvc()
	params, err := reloaded.SendParams(ctx, assistant.SendParams{MachineID: "mac", SessionID: "side-p1", Params: map[string]any{}})
	if err != nil {
		t.Fatalf("SendParams after reload: %v", err)
	}
	if instr, _ := params["supervision_instructions"].(string); !strings.Contains(instr, "Phase 1 notes must survive outside direction creation.") {
		t.Fatalf("reloaded side-p1 lost Phase 1 notes after createOutsideDirection: %q", instr)
	}
}

func TestPhase2DirectionReadAllowsOrdinaryEligibleConversationAndIsolatesExtensions(t *testing.T) {
	st := newMemTodoStore()
	now := time.Now().UTC()
	seedProfileRaw(t, st, "main-0001", []string{"lead-0001"})
	g.Put(t, st, "assistant.titles", map[string]any{
		"fresh-side-0001": map[string]any{"title": "Fresh Side Chat", "machine_id": "mac", "at": now},
	})
	g.Put(t, st, "assistant.conversation_projects", map[string]any{
		"fresh-side-0001": map[string]any{"project": "checkout", "at": now, "by": "user"},
	})
	freshSide := idleAssistant("fresh-side-0001")
	freshSide.Title = "Fresh Side Chat"
	archived := idleAssistant("arch-side-0001")
	archived.Archived = true
	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("lead-0001"), freshSide, archived)

	getDir := func(id, role string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, g.Root+"/directions/"+id, nil)
		if role != "" {
			req.Header.Set(w.RoleHeader, role)
		}
		svc.ServeHTTP(rec, req)
		return rec
	}

	// 1. Fresh eligible ordinary conversation with no saved notes yet returns 200 with empty notes and convproject fallback.
	rec := getDir("fresh-side-0001", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET fresh ordinary conversation = %d: %s", rec.Code, rec.Body)
	}
	var before struct {
		ID               string             `json:"id"`
		Name             string             `json:"name"`
		Project          string             `json:"project"`
		Notes            string             `json:"notes"`
		NotesAt          *time.Time         `json:"notes_at"`
		AutoReviewPolicy w.AutoReviewPolicy `json:"auto_review_policy"`
		Progress         any                `json:"progress"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil {
		t.Fatalf("decode fresh GET: %v (%s)", err, rec.Body)
	}
	if before.ID != "fresh-side-0001" || before.Name != "Fresh Side Chat" || before.Project != "checkout" || before.Notes != "" || before.NotesAt != nil || before.Progress != nil {
		t.Fatalf("unexpected fresh ordinary conversation GET body: %+v", before)
	}

	// 2. Main, archived, and unknown conversations still return 404.
	for _, bad := range []string{"main-0001", "arch-side-0001", "unknown-0001"} {
		if r := getDir(bad, ""); r.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404 (%s)", bad, r.Code, r.Body)
		}
	}

	// 3. Extension callers keep strict legacy boundary: 404 both before and after ordinary conversation notes are saved.
	if r := getDir("fresh-side-0001", "extension"); r.Code != http.StatusNotFound {
		t.Fatalf("extension GET fresh ordinary conversation = %d, want 404 (%s)", r.Code, r.Body)
	}

	// 4. Write notes and auto-review policy, then GET again -> returns saved notes, timestamp, and policy.
	putNotes := httptest.NewRecorder()
	svc.ServeHTTP(putNotes, httptest.NewRequest(http.MethodPut, g.Root+"/directions/fresh-side-0001/notes", strings.NewReader(`{"notes":"Always check rollout metrics."}`)))
	if putNotes.Code != http.StatusOK {
		t.Fatalf("PUT notes = %d: %s", putNotes.Code, putNotes.Body)
	}
	putPolicy := httptest.NewRecorder()
	svc.ServeHTTP(putPolicy, httptest.NewRequest(http.MethodPut, g.Root+"/directions/fresh-side-0001/auto-review-policy", strings.NewReader(`{"auto_review_policy":"on_demand"}`)))
	if putPolicy.Code != http.StatusOK {
		t.Fatalf("PUT policy = %d: %s", putPolicy.Code, putPolicy.Body)
	}

	recAfter := getDir("fresh-side-0001", "")
	if recAfter.Code != http.StatusOK {
		t.Fatalf("GET noted ordinary conversation = %d: %s", recAfter.Code, recAfter.Body)
	}
	var after struct {
		ID               string             `json:"id"`
		Project          string             `json:"project"`
		Notes            string             `json:"notes"`
		NotesAt          *time.Time         `json:"notes_at"`
		AutoReviewPolicy w.AutoReviewPolicy `json:"auto_review_policy"`
	}
	if err := json.Unmarshal(recAfter.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode noted GET: %v (%s)", err, recAfter.Body)
	}
	if after.Notes != "Always check rollout metrics." || after.NotesAt == nil || after.AutoReviewPolicy != w.AutoReviewPolicyOnDemand || after.Project != "checkout" {
		t.Fatalf("unexpected noted ordinary conversation GET body: %+v", after)
	}

	// Extension caller still receives 404 for a conversation-only record.
	if r := getDir("fresh-side-0001", "extension"); r.Code != http.StatusNotFound {
		t.Fatalf("extension GET noted ordinary conversation = %d, want 404 (%s)", r.Code, r.Body)
	}
}
