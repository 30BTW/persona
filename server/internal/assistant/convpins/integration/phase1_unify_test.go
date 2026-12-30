package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPhase1ConversationDirectionNotesPolicyAndProgress(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", nil)
	side := idleAssistant("side-0001")
	side.Title = "Release prep"
	archived := idleAssistant("arch-0001")
	archived.Archived = true
	noPolicy := idleAssistant("nopol-0001")
	noPolicy.SourceKind = proto.SourceRuntime
	noPolicy.Capabilities = &proto.SessionCapabilities{Send: true}
	worker := codingAgent("work-0001", proto.StatusIdle)

	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), side, archived, noPolicy, worker)

	// 1. PUT notes & auto-review-policy lazily materialize a conversation-only record for an eligible non-main conversation
	//    without promoting it into assistant.leaders or pinning it.
	putNotes := func(id, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, g.Root+"/directions/"+id+"/notes", strings.NewReader(body))
		svc.ServeHTTP(rec, req)
		return rec
	}
	if rec := putNotes("arch-0001", `{"notes":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("archived conversation notes PUT = %d, want 404 (%s)", rec.Code, rec.Body)
	}
	if rec := putNotes("nopol-0001", `{"notes":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("runtime-without-policy conversation notes PUT = %d, want 404 (%s)", rec.Code, rec.Body)
	}
	if rec := putNotes("main-0001", `{"notes":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("main conversation notes PUT = %d, want 404 (%s)", rec.Code, rec.Body)
	}
	rec := putNotes("side-0001", `{"notes":"Always verify canary metrics before rollout."}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("ordinary conversation notes PUT = %d: %s", rec.Code, rec.Body)
	}
	var notesResp struct {
		Notes   string     `json:"notes"`
		NotesAt *time.Time `json:"notes_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &notesResp); err != nil || notesResp.Notes != "Always verify canary metrics before rollout." || notesResp.NotesAt == nil {
		t.Fatalf("unexpected notes response: %s (%v)", rec.Body, err)
	}

	// Auto-review policy works on the same ordinary conversation without adding it to leaders.
	policyRec := httptest.NewRecorder()
	policyReq := httptest.NewRequest(http.MethodPut, g.Root+"/directions/side-0001/auto-review-policy", strings.NewReader(`{"auto_review_policy":"before_leader"}`))
	svc.ServeHTTP(policyRec, policyReq)
	if policyRec.Code != http.StatusOK {
		t.Fatalf("ordinary conversation auto-review-policy PUT = %d: %s", policyRec.Code, policyRec.Body)
	}
	if saved := g.Read[assistant.Settings](t, st, settings.ProfileKey); len(saved.Lists.Pins()) != 0 {
		t.Fatalf("notes/policy write unexpectedly pinned conversation: %+v", saved.Lists.Pins())
	}

	// 2. Saved notes are injected into the ordinary conversation's own role policy via SendParams when idle.
	params, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "mac", SessionID: "side-0001", Params: map[string]any{}})
	if err != nil {
		t.Fatalf("SendParams for noted ordinary conversation: %v", err)
	}
	instr, _ := params["supervision_instructions"].(string)
	if !strings.Contains(instr, "Always verify canary metrics before rollout.") {
		t.Fatalf("ordinary conversation policy missing saved notes: %q", instr)
	}

	// 3. Clearing notes restores the conversation cleanly.
	if rec := putNotes("side-0001", `{"notes":""}`); rec.Code != http.StatusOK {
		t.Fatalf("clear notes = %d: %s", rec.Code, rec.Body)
	}
	paramsAfterClear, err := svc.SendParams(ctx, assistant.SendParams{MachineID: "mac", SessionID: "side-0001", Params: map[string]any{}})
	if err != nil {
		t.Fatalf("SendParams after clearing notes: %v", err)
	}
	if got, _ := paramsAfterClear["supervision_instructions"].(string); strings.Contains(got, "canary metrics") {
		t.Fatalf("cleared notes still present in policy: %q", got)
	}

	// 4. Ordinary non-main conversation can report goal-level progress via leader_progress; main and ineligible cannot.
	progArgs := json.RawMessage(`{"reached":"Canary green","doing":"Preparing phased rollout","links":["https://example.com/pull/42"]}`)
	res := svc.Tool(ctx, assistant.ToolCall{Name: "leader_progress", MachineID: "mac", SessionID: "side-0001", Arguments: progArgs})
	if res.IsError {
		t.Fatalf("ordinary conversation leader_progress failed: %+v", res)
	}
	mainRes := svc.Tool(ctx, assistant.ToolCall{Name: "leader_progress", MachineID: "mac", SessionID: "main-0001", Arguments: progArgs})
	if !mainRes.IsError {
		t.Fatalf("main conversation should not report direction progress: %+v", mainRes)
	}
	archRes := svc.Tool(ctx, assistant.ToolCall{Name: "leader_progress", MachineID: "mac", SessionID: "arch-0001", Arguments: progArgs})
	if !archRes.IsError {
		t.Fatalf("archived conversation should not report direction progress: %+v", archRes)
	}
	var legacyBook map[string]json.RawMessage
	if _, err := st.Setting(ctx, settings.DirectionsKey, &legacyBook); err != nil {
		t.Fatalf("read legacy directions book: %v", err)
	}
	if _, leaked := legacyBook["side-0001"]; leaked {
		t.Fatalf("ordinary conversation record leaked into legacy assistant.directions: %+v", legacyBook)
	}
	var convBook map[string]struct {
		Notes            string                    `json:"notes"`
		AutoReviewPolicy w.AutoReviewPolicy        `json:"auto_review_policy"`
		Progress         *w.LeaderProgressSnapshot `json:"progress"`
		ConversationOnly bool                      `json:"conversation_only"`
	}
	if _, err := st.Setting(ctx, convpins.ConversationDirectionsKey, &convBook); err != nil {
		t.Fatalf("read conversation directions book: %v", err)
	}
	entry, ok := convBook["side-0001"]
	if !ok || !entry.ConversationOnly || entry.AutoReviewPolicy != w.AutoReviewPolicyBeforeLeader || entry.Progress == nil || entry.Progress.Reached != "Canary green" {
		t.Fatalf("persisted conversation-only direction record mismatch: %+v", entry)
	}
}

func TestPhase1TransferAndPinnedConversationProtection(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", nil)
	now := time.Now().UTC()

	sideA := idleAssistant("side-a-0001")
	sideA.Title = "Checkout flow"
	sideB := idleAssistant("side-b-0002")
	sideB.Title = "Payments reliability"
	archived := idleAssistant("arch-0003")
	archived.Archived = true
	noPolicy := idleAssistant("nopol-0004")
	noPolicy.SourceKind = proto.SourceRuntime
	noPolicy.Capabilities = &proto.SessionCapabilities{Send: true}
	worker := codingAgent("agent-0001", proto.StatusIdle)

	st.todos["todo_phase1"] = db.TodoRow{ID: "todo_phase1", Title: "Fix checkout retry", Origin: "main-0001", CreatedAt: now, UpdatedAt: now}
	st.agents = append(st.agents, db.TodoAgentRow{TodoID: "todo_phase1", MachineID: "mac", SessionID: "agent-0001", Title: "Fix checkout retry", Cwd: "/code/app", Agent: "claude", LinkedAt: now})
	st.sups["todo_phase1"] = db.TodoSupervisionRow{TodoID: "todo_phase1", Supervisor: "main-0001", SupervisorSource: "plan", UpdatedAt: now}

	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), sideA, sideB, archived, noPolicy, worker)

	// 1. Main transfers an open task to ordinary conversation side-a-0001 via agent_transfer.
	tr1 := svc.Tool(ctx, assistant.ToolCall{
		Name: "agent_transfer", MachineID: "mac", SessionID: "main-0001",
		Arguments: json.RawMessage(`{"machine":"mac","session_id":"agent-0001","supervisor":"side-a-0001"}`),
	})
	if tr1.IsError {
		t.Fatalf("main -> ordinary conversation transfer failed: %+v", tr1)
	}
	if got := st.sups["todo_phase1"].Supervisor; got != "side-a-0001" {
		t.Fatalf("supervisor after main->sideA = %q, want side-a-0001", got)
	}

	// 2. Ordinary conversation side-a-0001 hands off its own supervised task to side-b-0002.
	tr2 := svc.Tool(ctx, assistant.ToolCall{
		Name: "agent_transfer", MachineID: "mac", SessionID: "side-a-0001",
		Arguments: json.RawMessage(`{"machine":"mac","session_id":"agent-0001","supervisor":"side-b-0002"}`),
	})
	if tr2.IsError {
		t.Fatalf("sideA -> sideB own-task transfer failed: %+v", tr2)
	}
	if got := st.sups["todo_phase1"].Supervisor; got != "side-b-0002" {
		t.Fatalf("supervisor after sideA->sideB = %q, want side-b-0002", got)
	}

	// 3. side-a-0001 can no longer move a task now supervised by side-b-0002.
	trRefused := svc.Tool(ctx, assistant.ToolCall{
		Name: "agent_transfer", MachineID: "mac", SessionID: "side-a-0001",
		Arguments: json.RawMessage(`{"machine":"mac","session_id":"agent-0001","supervisor":"main-0001"}`),
	})
	if !trRefused.IsError {
		t.Fatalf("non-owning ordinary conversation transferred another conversation's task: %+v", trRefused)
	}

	// 4. Archived and no-policy targets are refused via HTTP supervisor route too.
	for _, bad := range []string{"arch-0003", "nopol-0004"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, g.Root+"/agents/mac/agent-0001/supervisor", strings.NewReader(`{"supervisor":"`+bad+`"}`))
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("POST supervisor=%s returned %d, want 409 (%s)", bad, rec.Code, rec.Body)
		}
	}

	// 5. Put task back under main and verify notes injection on TodoHandoff for an ordinary noted conversation.
	recNotes := httptest.NewRecorder()
	svc.ServeHTTP(recNotes, httptest.NewRequest(http.MethodPut, g.Root+"/directions/side-b-0002/notes", strings.NewReader(`{"notes":"Check idempotency keys on every retry."}`)))
	if recNotes.Code != http.StatusOK {
		t.Fatalf("PUT notes side-b-0002 = %d: %s", recNotes.Code, recNotes.Body)
	}
	handoff, err := svc.TodoHandoff(ctx, assistant.TodoHandoff{TodoID: "todo_phase1", MachineID: "mac", Cwd: "/code/app", Agent: "claude", Text: "Run retry tests", New: true})
	if err != nil || !strings.Contains(handoff.Text, "Check idempotency keys on every retry.") {
		t.Fatalf("TodoHandoff did not inject ordinary conversation notes: err=%v text=%q", err, handoff.Text)
	}

	// 6. Pinning grants delete protection (en/zh-Hans/ja) and node keep retention; eligible ordinary owner conversations
	// also receive the delivery compaction profile without requiring a pin.
	pinStore := new(g.Store)
	seed(t, pinStore, assistant.Settings{})
	pinSvc, pinHost := manager(pinStore)
	edit(t, pinSvc, "POST", pin, true)
	if got := pinSvc.Context(ctx, assistant.ContextParams{MachineID: "mac", SessionID: g.Other}).CompactProfile; got != compaction.Delivery() {
		t.Fatalf("pinned conversation compaction profile = %q, want %q", got, compaction.Delivery())
	}
	if got := pinSvc.Context(ctx, assistant.ContextParams{MachineID: "mac", SessionID: second}).CompactProfile; got != compaction.Delivery() {
		t.Fatalf("eligible unpinned ordinary conversation compaction profile = %q, want %q", got, compaction.Delivery())
	}
	pinHost.mu.Lock()
	var kept []string
	if pinHost.profile != nil {
		for _, ref := range pinHost.profile.Keep {
			kept = append(kept, ref.SessionID)
		}
	}
	pinHost.mu.Unlock()
	if !slices.Contains(kept, g.Other) {
		t.Fatalf("pinned conversation %s missing from keptSessions profile.Keep: %v", g.Other, kept)
	}

	// Verify delete refusal returns conversation_protected with localized unpin guidance in en/zh-Hans/ja.
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Unpin"},
		{i18n.ZhHans, "取消置顶"},
		{i18n.Ja, "ピン留めを解除"},
	} {
		if msg := i18n.T(tc.lang, "assistant-conversation_delete.pinned_protected"); !strings.Contains(msg, tc.want) {
			t.Fatalf("%s pinned_protected i18n = %q, want %q", tc.lang, msg, tc.want)
		}
	}
	recDel := httptest.NewRecorder()
	pinSvc.ServeHTTP(recDel, httptest.NewRequest(http.MethodDelete, chat, strings.NewReader(`{"machine_id":"mac"}`)))
	var body struct{ Code, Error string }
	_ = json.Unmarshal(recDel.Body.Bytes(), &body)
	if recDel.Code != http.StatusBadRequest || body.Code != "conversation_protected" || !strings.Contains(body.Error, "Unpin") {
		t.Fatalf("delete pinned = %d %s (want conversation_protected)", recDel.Code, recDel.Body)
	}

	// Unpinning allows deleting the conversation normally.
	editWithEnded(t, pinSvc, "DELETE", pin, true, true)
	new(g.Trace).Do(t, pinSvc, "DELETE", chat, `{"machine_id":"mac"}`, 200)
}

type outsideTodoStore struct {
	*memTodoStore
	outside map[string]db.OutsideDirection
}

func (s *outsideTodoStore) OutsideDirections(context.Context) (map[string]db.OutsideDirection, error) {
	return s.outside, nil
}

func (s *outsideTodoStore) CreateOutsideDirection(context.Context, string, db.OutsideDirection, map[string]any) error {
	return nil
}

type storedProfileSnapshot struct {
	ActiveDirections    []string            `json:"leaders"`
	PinnedConversations []w.ConversationPin `json:"pinned_conversations"`
}

func TestDeleteActiveDirectionWithEndDirection(t *testing.T) {
	ctx := t.Context()

	t.Run("ends pinned active direction, hands back supervised task, and is idempotent", func(t *testing.T) {
		st := newMemTodoStore()
		g.Put(t, st, settings.DirectionsKey, map[string]any{
			"lead-0001": map[string]any{"machine_id": "mac", "by": "user", "at": time.Now().UTC()},
		})
		g.Put(t, st, settings.ProfileKey, map[string]any{
			"machine_id": "mac",
			"main":       "main-0001",
			"leaders":    []string{"lead-0001"},
			"pinned_conversations": []w.ConversationPin{
				{ConversationID: "lead-0001", MachineID: "mac"},
			},
			"pinned_directions_migrated": true,
		})
		// A task originated by another chat and supervised by lead-0001 can be handed back to main.
		st.todos["todo_sup"] = db.TodoRow{ID: "todo_sup", Title: "Supervised task", Origin: "other-0001", DirectionID: "lead-0001", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		st.sups["todo_sup"] = db.TodoSupervisionRow{TodoID: "todo_sup", Supervisor: "lead-0001", SupervisorSource: "explicit", UpdatedAt: time.Now().UTC()}

		svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("lead-0001"))
		delPath := g.Root + "/conversations/lead-0001"

		// Without end_direction, active direction remains protected with 400 conversation_protected.
		refused := httptest.NewRecorder()
		svc.ServeHTTP(refused, httptest.NewRequest(http.MethodDelete, delPath, strings.NewReader(`{"machine_id":"mac"}`)))
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"conversation_protected"`) {
			t.Fatalf("without end_direction = %d %s", refused.Code, refused.Body)
		}

		// With end_direction: true, direction ends, pin drops, supervised task moves to main, and chat deletes.
		okRec := httptest.NewRecorder()
		svc.ServeHTTP(okRec, httptest.NewRequest(http.MethodDelete, delPath, strings.NewReader(`{"machine_id":"mac","end_direction":true}`)))
		var resp struct {
			OK             bool `json:"ok"`
			Deleted        bool `json:"deleted"`
			DirectionEnded bool `json:"direction_ended"`
		}
		if err := json.Unmarshal(okRec.Body.Bytes(), &resp); okRec.Code != http.StatusOK || err != nil || !resp.OK || !resp.Deleted || !resp.DirectionEnded {
			t.Fatalf("with end_direction = %d %s (err=%v)", okRec.Code, okRec.Body, err)
		}
		saved := g.Read[storedProfileSnapshot](t, st, settings.ProfileKey)
		if slices.Contains(saved.ActiveDirections, "lead-0001") || convpins.HasPin(saved.PinnedConversations, "lead-0001") {
			t.Fatalf("leader/pin not cleared: leaders=%v pins=%v", saved.ActiveDirections, saved.PinnedConversations)
		}
		if sup := st.sups["todo_sup"]; sup.Supervisor != "main-0001" {
			t.Fatalf("supervised task not handed back to main: %+v", sup)
		}

		// Idempotent repeat (with or without end_direction) returns 200 without reporting direction_ended again.
		for _, body := range []string{`{"machine_id":"mac"}`, `{"machine_id":"mac","end_direction":true}`} {
			again := httptest.NewRecorder()
			svc.ServeHTTP(again, httptest.NewRequest(http.MethodDelete, delPath, strings.NewReader(body)))
			if again.Code != http.StatusOK || strings.Contains(again.Body.String(), "direction_ended") {
				t.Fatalf("idempotent delete (%s) = %d %s", body, again.Code, again.Body)
			}
		}
	})

	t.Run("refuses busy, origin-owned tasks, outside direction, main, background, and ordinary pin without ending direction", func(t *testing.T) {
		base := newMemTodoStore()
		st := &outsideTodoStore{
			memTodoStore: base,
			outside:      map[string]db.OutsideDirection{"out-0001": {MachineID: "mac", SessionID: "ext-1"}},
		}
		g.Put(t, st, settings.ProfileKey, map[string]any{
			"machine_id":            "mac",
			"main":                  "main-0001",
			"background_supervisor": "bg-0001",
			"leaders":               []string{"busy-0001", "orig-0001", "out-0001"},
			"pinned_conversations": []w.ConversationPin{
				{ConversationID: "pin-0001", MachineID: "mac"},
				{ConversationID: "busy-0001", MachineID: "mac"},
				{ConversationID: "orig-0001", MachineID: "mac"},
			},
			"pinned_directions_migrated": true,
		})
		g.Put(t, st, settings.DirectionsKey, map[string]any{
			"busy-0001": map[string]any{"machine_id": "mac", "by": "user", "at": time.Now().UTC()},
			"orig-0001": map[string]any{"machine_id": "mac", "by": "user", "at": time.Now().UTC()},
			"out-0001":  map[string]any{"machine_id": "mac", "by": "user", "at": time.Now().UTC()},
		})
		base.todos["todo_orig"] = db.TodoRow{ID: "todo_orig", Title: "Originated task", Origin: "orig-0001", DirectionID: "orig-0001", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		base.sups["todo_orig"] = db.TodoSupervisionRow{TodoID: "todo_orig", Supervisor: "orig-0001", SupervisorSource: "explicit", UpdatedAt: time.Now().UTC()}

		busyChat := idleAssistant("busy-0001")
		busyChat.Status = proto.StatusWorking
		svc, _ := newHandoffService(t, st,
			idleAssistant("main-0001"),
			idleAssistant("bg-0001"),
			busyChat,
			idleAssistant("orig-0001"),
			idleAssistant("out-0001"),
			idleAssistant("pin-0001"),
		)
		_ = ctx

		cases := []struct {
			id   string
			want int
			code string
		}{
			{"main-0001", http.StatusBadRequest, "conversation_protected"},
			{"bg-0001", http.StatusBadRequest, "conversation_protected"},
			{"pin-0001", http.StatusBadRequest, "conversation_protected"},
			{"out-0001", http.StatusBadRequest, "conversation_protected"},
			{"busy-0001", http.StatusConflict, "conversation_busy"},
			{"orig-0001", http.StatusConflict, "conversation_busy"},
		}
		for _, tc := range cases {
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, g.Root+"/conversations/"+tc.id, strings.NewReader(`{"machine_id":"mac","end_direction":true}`)))
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("%s: got %d %s, want %d %s", tc.id, rec.Code, rec.Body, tc.want, tc.code)
			}
		}

		// None of the refused directions may have been ended or unpinned.
		saved := g.Read[storedProfileSnapshot](t, st, settings.ProfileKey)
		for _, lead := range []string{"busy-0001", "orig-0001", "out-0001"} {
			if !slices.Contains(saved.ActiveDirections, lead) {
				t.Fatalf("refused delete ended direction %s: leaders=%v", lead, saved.ActiveDirections)
			}
		}
		for _, pinned := range []string{"pin-0001", "busy-0001", "orig-0001"} {
			if !convpins.HasPin(saved.PinnedConversations, pinned) {
				t.Fatalf("refused delete dropped pin %s: pins=%v", pinned, saved.PinnedConversations)
			}
		}
	})

	t.Run("ordinary conversation with end_direction true deletes without reporting direction_ended", func(t *testing.T) {
		st := newMemTodoStore()
		seedProfileRaw(t, st, "main-0001", nil)
		svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("plain-0001"))
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, g.Root+"/conversations/plain-0001", strings.NewReader(`{"machine_id":"mac","end_direction":true}`)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":true`) || strings.Contains(rec.Body.String(), "direction_ended") {
			t.Fatalf("ordinary delete with end_direction = %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("retries hand-back for an already-ended direction with remaining supervised task", func(t *testing.T) {
		st := newMemTodoStore()
		endedAt := time.Now().UTC().Add(-time.Minute)
		g.Put(t, st, settings.ProfileKey, map[string]any{
			"machine_id":                 "mac",
			"main":                       "main-0001",
			"pinned_directions_migrated": true,
		})
		g.Put(t, st, settings.DirectionsKey, map[string]any{
			"ended-0001": map[string]any{"machine_id": "mac", "by": "user", "at": endedAt.Add(-time.Hour), "ended_at": endedAt},
		})
		// Residual supervised task originated by another chat after the direction had already left leaders.
		st.todos["todo_retry"] = db.TodoRow{ID: "todo_retry", Title: "Residual supervised task", Origin: "other-0001", DirectionID: "ended-0001", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		st.sups["todo_retry"] = db.TodoSupervisionRow{TodoID: "todo_retry", Supervisor: "ended-0001", SupervisorSource: "explicit", UpdatedAt: time.Now().UTC()}

		// Ordinary conversation with an active supervised task must never auto-hand-back even with end_direction: true.
		st.todos["todo_plain_sup"] = db.TodoRow{ID: "todo_plain_sup", Title: "Ordinary supervised task", Origin: "other-0001", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
		st.sups["todo_plain_sup"] = db.TodoSupervisionRow{TodoID: "todo_plain_sup", Supervisor: "plain-sup-0001", SupervisorSource: "explicit", UpdatedAt: time.Now().UTC()}

		svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("ended-0001"), idleAssistant("plain-sup-0001"))
		endedPath := g.Root + "/conversations/ended-0001"

		// Without end_direction, the residual supervised task still blocks deletion with 409 conversation_busy.
		withoutFlag := httptest.NewRecorder()
		svc.ServeHTTP(withoutFlag, httptest.NewRequest(http.MethodDelete, endedPath, strings.NewReader(`{"machine_id":"mac"}`)))
		if withoutFlag.Code != http.StatusConflict || !strings.Contains(withoutFlag.Body.String(), `"conversation_busy"`) {
			t.Fatalf("ended direction without end_direction = %d %s, want 409 conversation_busy", withoutFlag.Code, withoutFlag.Body)
		}
		if sup := st.sups["todo_retry"]; sup.Supervisor != "ended-0001" {
			t.Fatalf("delete without end_direction mutated supervisor: %+v", sup)
		}

		// An ordinary non-direction conversation with a supervised task still returns 409 even with end_direction: true.
		plainRec := httptest.NewRecorder()
		svc.ServeHTTP(plainRec, httptest.NewRequest(http.MethodDelete, g.Root+"/conversations/plain-sup-0001", strings.NewReader(`{"machine_id":"mac","end_direction":true}`)))
		if plainRec.Code != http.StatusConflict || !strings.Contains(plainRec.Body.String(), `"conversation_busy"`) {
			t.Fatalf("ordinary supervised chat with end_direction = %d %s, want 409 conversation_busy", plainRec.Code, plainRec.Body)
		}
		if sup := st.sups["todo_plain_sup"]; sup.Supervisor != "plain-sup-0001" {
			t.Fatalf("ordinary supervised chat mutated supervisor: %+v", sup)
		}

		// Retrying DELETE with end_direction: true hands the residual task back to main and deletes the conversation.
		retryRec := httptest.NewRecorder()
		svc.ServeHTTP(retryRec, httptest.NewRequest(http.MethodDelete, endedPath, strings.NewReader(`{"machine_id":"mac","end_direction":true}`)))
		if retryRec.Code != http.StatusOK || !strings.Contains(retryRec.Body.String(), `"deleted":true`) || strings.Contains(retryRec.Body.String(), "direction_ended") {
			t.Fatalf("ended direction retry with end_direction = %d %s", retryRec.Code, retryRec.Body)
		}
		if sup := st.sups["todo_retry"]; sup.Supervisor != "main-0001" {
			t.Fatalf("residual supervised task not handed back to main: %+v", sup)
		}
	})
}
