package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type segmentsMemStore struct {
	*memTodoStore
	ports.LogicalSwitchStore
}

func (*segmentsMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return nil, nil
}
func (*segmentsMemStore) LogicalConversationBySegment(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (*segmentsMemStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (*segmentsMemStore) ConversationUnresolvedInput(context.Context, string, string) (*db.ConversationInput, error) {
	return nil, nil
}

type clearableHandoffDevices struct {
	*handoffDevices
	announced bool
}

func (d *clearableHandoffDevices) NodeAnnounced(machine, capability string) bool {
	return d.announced && machine == d.node.Machine && capability == nodeproto.AssistantSegmentClear
}

// TestOrdinaryConversationServerParity verifies Step 2 server parity for eligible ordinary owner conversations:
// dynamic memory recall, own-scoped follow-up/todo context snapshots, delivery compaction profile,
// verified owner plan supervision role, and clear eligibility—while preserving guest/external/archived/worker
// fail-closed isolation and leader-only boundaries (cache keepalive, idle compaction window, delete protection).
func TestOrdinaryConversationServerParity(t *testing.T) {
	ctx := t.Context()
	t.Setenv("PERSONA_MEMORY_NARROW_LOCAL_KB", "1")

	st := newMemTodoStore()
	now := time.Now().UTC()
	seedProfileRaw(t, st, "main-0001", []string{"lead-0001"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"lead-0001": map[string]any{"machine_id": "mac", "name": "Ops Lead", "by": "user", "at": now},
	})
	g.Put(t, st, "assistant.origins", map[string]any{
		"side-owner": map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginUser, "by": "start", "at": now},
		"side-back":  map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginUser, "by": "backfill", "at": now},
		"side-inbox": map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginInbox, "by": "start", "at": now},
		"side-ext":   map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginExtension, "ref": "demo", "ext": "demo", "by": "start", "at": now},
		"side-arch":  map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginUser, "by": "start", "at": now},
	})
	g.Put(t, st, schedule.TasksKey, []schedule.Task{
		{ID: "fu-side", Title: "Check orchard pumps", SessionID: "side-owner", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true},
		{ID: "fu-lead", Title: "Lead quarterly review", SessionID: "lead-0001", Repeat: schedule.RepeatOnce, At: now.Add(2 * time.Hour), Enabled: true},
		{ID: "fu-global", Title: "Global main reminder", Repeat: schedule.RepeatOnce, At: now.Add(3 * time.Hour), Enabled: true},
	})

	st.todos["todo_side_own"] = db.TodoRow{ID: "todo_side_own", Title: "Inspect orchard valve", Origin: "side-owner", CreatedAt: now, UpdatedAt: now}
	st.sups["todo_side_own"] = db.TodoSupervisionRow{TodoID: "todo_side_own", Supervisor: "side-owner", SupervisorSource: "plan", UpdatedAt: now}
	st.todos["todo_lead_own"] = db.TodoRow{ID: "todo_lead_own", Title: "Lead release audit", Origin: "lead-0001", CreatedAt: now, UpdatedAt: now}
	st.sups["todo_lead_own"] = db.TodoSupervisionRow{TodoID: "todo_lead_own", Supervisor: "lead-0001", SupervisorSource: "plan", UpdatedAt: now}

	sideOwner := idleAssistant("side-owner")
	sideOwner.Launcher = "claude"
	sideOwner.Model = "example-model"
	sideBack := idleAssistant("side-back")
	sideInbox := idleAssistant("side-inbox")
	sideExt := idleAssistant("side-ext")
	sideArch := idleAssistant("side-arch")
	sideArch.Archived = true
	sideGuest := idleAssistant("side-guest")
	sideGuest.Cwd = "/home/u/.persona/guest"
	g.Put(t, st, "assistant.guests", map[string]any{
		"side-guest": map[string]any{"machine_id": "mac", "tools": []string{"kb_search"}},
	})
	worker := codingAgent("wrk-0001", proto.StatusIdle)

	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatalf("kb.NewStore: %v", err)
	}
	eng := &kb.Engine{Store: kbStore}
	if _, err := eng.ApplyUser(kb.KindProject, "orchard", kb.UserUpdate{
		Update: kb.Update{Name: "Orchard", Summary: "Orchard irrigation schedule starts Thursday."},
	}); err != nil {
		t.Fatal(err)
	}

	base := g.Inventory("mac")
	base.Rows = []proto.Session{idleAssistant("main-0001"), idleAssistant("lead-0001"), sideOwner, sideBack, sideInbox, sideExt, sideArch, sideGuest, worker}
	hn := &handoffNode{Node: base}
	kbHub := &kbHelloNode{handoffNode: hn}
	devs := &clearableHandoffDevices{handoffDevices: &handoffDevices{node: hn}, announced: true}

	segStore := &segmentsMemStore{memTodoStore: st}
	svc := assistant.New(assistant.Options{
		Hub:     kbHub,
		Store:   func() assistant.Store { return segStore },
		Devices: devs,
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})

	// 1. Dynamic KB/memory recall + own-scoped snapshot follow-ups/todos + delivery compaction profile
	//    for an eligible ordinary owner conversation.
	sideCtx := svc.Context(ctx, assistant.ContextParams{
		MachineID: "mac",
		SessionID: "side-owner",
		Query:     "orchard irrigation schedule",
	})
	if sideCtx.CompactProfile != compaction.Delivery() {
		t.Fatalf("side-owner compaction profile = %q, want %q", sideCtx.CompactProfile, compaction.Delivery())
	}
	for _, want := range []string{
		"Orchard irrigation schedule starts Thursday.",
		"Check orchard pumps",
		"Inspect orchard valve",
	} {
		if !strings.Contains(sideCtx.Text, want) {
			t.Fatalf("side-owner context missing %q:\n%s", want, sideCtx.Text)
		}
	}
	for _, leak := range []string{
		"Lead quarterly review",
		"Global main reminder",
		"Lead release audit",
		"Ordinary conversation",
	} {
		if strings.Contains(sideCtx.Text, leak) {
			t.Fatalf("side-owner context unexpectedly contained %q:\n%s", leak, sideCtx.Text)
		}
	}

	// 2. Fail-closed isolation: guest, external-origin, Inbox, archived, and backfilled chats never get
	//    privileged recall/supervision bypass; guests/archived/inbox keep Discussion profile and no recall.
	for _, tc := range []struct {
		id              string
		wantDelivery    bool
		wantRecall      bool
		wantOrdinaryMsg bool
	}{
		{"side-guest", false, false, true},
		{"side-ext", true, false, true},
		{"side-inbox", false, false, false}, // read-only Inbox sessions refuse task_plan/conversation_send and must not get Ordinary guidance
		{"side-arch", false, false, true},
		{"side-back", true, true, true}, // eligible live side for recall/compaction, but unverified origin keeps Ordinary plan guidance
	} {
		t.Run("isolation/"+tc.id, func(t *testing.T) {
			got := svc.Context(ctx, assistant.ContextParams{
				MachineID: "mac",
				SessionID: tc.id,
				Query:     "orchard irrigation schedule",
			})
			wantProf := compaction.Discussion()
			if tc.wantDelivery {
				wantProf = compaction.Delivery()
			}
			if got.CompactProfile != wantProf {
				t.Fatalf("%s CompactProfile = %q, want %q", tc.id, got.CompactProfile, wantProf)
			}
			if hasRecall := strings.Contains(got.Text, "Orchard irrigation schedule starts Thursday."); hasRecall != tc.wantRecall {
				t.Fatalf("%s recall = %v, want %v:\n%s", tc.id, hasRecall, tc.wantRecall, got.Text)
			}
			if hasOrd := strings.Contains(got.Text, "Ordinary conversation"); hasOrd != tc.wantOrdinaryMsg {
				t.Fatalf("%s Ordinary guidance = %v, want %v:\n%s", tc.id, hasOrd, tc.wantOrdinaryMsg, got.Text)
			}
		})
	}

	// 3. Leader-only boundaries stay unchanged for unpinned/ungrouped ordinary conversations:
	//    - assistant.leaders does NOT include side-owner
	//    - cache_keepalive, main_compact_window, and is_leader stay absent in SendParams
	//    - delete protection remains off (ordinary conversation can be deleted directly)
	if leaders := readLeaderIDs(t, st); strings.Contains(strings.Join(leaders, ","), "side-owner") {
		t.Fatalf("ordinary conversation was added to assistant.leaders: %v", leaders)
	}
	sendParams, err := svc.SendParams(ctx, assistant.SendParams{
		MachineID: "mac",
		SessionID: "side-owner",
		Params: map[string]any{
			"text":                "hello",
			"cache_keepalive":     w.CacheKeepalive{Enabled: true},
			"main_compact_window": 1,
		},
	})
	if err != nil {
		t.Fatalf("SendParams side-owner: %v", err)
	}
	if sendParams["cache_keepalive"] != nil || sendParams["main_compact_window"] != nil || sendParams["is_leader"] != nil {
		t.Fatalf("ordinary conversation unexpectedly received leader-only send params: %+v", sendParams)
	}
	if key := convpins.DeleteProtectionKeyWithGroup(false, false, false, false); key != "" {
		t.Fatalf("unpinned ungrouped ordinary conversation has delete protection key %q", key)
	}

	// 4. GET /segments advertises direction_clear=true for eligible ordinary owner conversations
	//    and false for archived/inbox sessions (guests are rejected at /segments with 409), without promoting them to leaders.
	for _, tc := range []struct {
		id       string
		wantCode int
		want     bool
	}{
		{"lead-0001", http.StatusOK, true},
		{"side-owner", http.StatusOK, true},
		{"side-arch", http.StatusOK, false},
		{"side-inbox", http.StatusOK, false},
		{"side-guest", http.StatusConflict, false},
	} {
		t.Run("segments_direction_clear/"+tc.id, func(t *testing.T) {
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, g.Root+"/conversations/"+tc.id+"/segments?machine_id=mac", nil))
			if rec.Code != tc.wantCode {
				t.Fatalf("GET segments %s = %d, want %d: %s", tc.id, rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			var body struct {
				DirectionClear bool `json:"direction_clear"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode segments %s: %v", tc.id, err)
			}
			if body.DirectionClear != tc.want {
				t.Fatalf("%s direction_clear = %v, want %v (%s)", tc.id, body.DirectionClear, tc.want, rec.Body)
			}
		})
	}

	// 5. POST /clear rejects guests, archived, and Inbox conversations as segment_clear_ineligible before reaching the node.
	for _, id := range []string{"side-guest", "side-arch", "side-inbox"} {
		t.Run("clear_refused/"+id, func(t *testing.T) {
			rec := httptest.NewRecorder()
			body := `{"machine_id":"mac","operation_id":"op-` + id + `","expected_epoch":1}`
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, g.Root+"/conversations/"+id+"/clear", strings.NewReader(body)))
			var resp struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if rec.Code != http.StatusConflict || resp.Code != "segment_clear_ineligible" {
				t.Fatalf("POST clear %s = %d %s, want 409 segment_clear_ineligible", id, rec.Code, rec.Body)
			}
		})
	}

	// 6. Autonomous supervised task chain: a worker supervised by a start-verified ordinary owner conversation
	//    inherits trusted supervision under autonomous mode, while workers of backfilled/external conversations do not.
	t.Run("autonomous_worker_trust_chain", func(t *testing.T) {
		autoStore := newMemTodoStore()
		g.Put(t, autoStore, settings.ProfileKey, map[string]any{
			"machine_id":           "mac",
			"main":                 "main-0001",
			"leaders":              []string{"lead-0001"},
			"orchestration_policy": permissions.OrchestrationAutonomous,
		})
		g.Put(t, autoStore, "assistant.origins", map[string]any{
			"side-owner": map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginUser, "by": "start", "at": now},
			"side-back":  map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginUser, "by": "backfill", "at": now},
			"side-ext":   map[string]any{"machine_id": "mac", "origin": conversationhistory.OriginExtension, "ref": "demo", "ext": "demo", "by": "start", "at": now},
		})
		autoStore.todos["todo_owner_w"] = db.TodoRow{ID: "todo_owner_w", Title: "Owner side task", Origin: "side-owner", CreatedAt: now, UpdatedAt: now}
		autoStore.agents = append(autoStore.agents, db.TodoAgentRow{TodoID: "todo_owner_w", MachineID: "mac", SessionID: "wrk-owner", Title: "Owner worker", Cwd: "/code/app", Agent: "claude", LinkedAt: now})
		autoStore.sups["todo_owner_w"] = db.TodoSupervisionRow{TodoID: "todo_owner_w", Supervisor: "side-owner", SupervisorSource: "plan", UpdatedAt: now}

		autoStore.todos["todo_back_w"] = db.TodoRow{ID: "todo_back_w", Title: "Backfill side task", Origin: "side-back", CreatedAt: now, UpdatedAt: now}
		autoStore.agents = append(autoStore.agents, db.TodoAgentRow{TodoID: "todo_back_w", MachineID: "mac", SessionID: "wrk-back", Title: "Backfill worker", Cwd: "/code/app", Agent: "claude", LinkedAt: now})
		autoStore.sups["todo_back_w"] = db.TodoSupervisionRow{TodoID: "todo_back_w", Supervisor: "side-back", SupervisorSource: "plan", UpdatedAt: now}

		autoStore.todos["todo_ext_w"] = db.TodoRow{ID: "todo_ext_w", Title: "Ext side task", Origin: "side-ext", CreatedAt: now, UpdatedAt: now}
		autoStore.agents = append(autoStore.agents, db.TodoAgentRow{TodoID: "todo_ext_w", MachineID: "mac", SessionID: "wrk-ext", Title: "Ext worker", Cwd: "/code/app", Agent: "claude", LinkedAt: now})
		autoStore.sups["todo_ext_w"] = db.TodoSupervisionRow{TodoID: "todo_ext_w", Supervisor: "side-ext", SupervisorSource: "plan", UpdatedAt: now}

		autoSvc, _ := newHandoffService(t, autoStore,
			idleAssistant("main-0001"), idleAssistant("lead-0001"), sideOwner, sideBack, sideExt,
			codingAgent("wrk-owner", proto.StatusIdle), codingAgent("wrk-back", proto.StatusIdle), codingAgent("wrk-ext", proto.StatusIdle),
		)

		preview := &proto.ApprovalMessagePreview{
			Channel:        "mail_send",
			Operation:      "send",
			TargetName:     "alice@example.com",
			TargetID:       proto.ApprovalMessageTargetID("work"),
			Subject:        "Update",
			SenderIdentity: "user",
			BodyFormat:     "plain",
			Body:           "Done",
			BodySHA256:     proto.DraftSHA256("Done"),
			OriginalRunes:  4,
		}
		mailInput := json.RawMessage(`{"account_id":"work","to":[{"email":"alice@example.com"}],"subject":"Update","text":"Done"}`)
		applied := false
		ownerIx := proto.Interaction{
			ID: "ix_wrk_owner", MachineID: "mac", SessionID: "wrk-owner",
			Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
			Summary: "Send update", ToolInput: mailInput, MessagePreview: preview,
			CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
		}
		out, err := autoSvc.AskPreparedCard(ctx, ownerIx, approval.Operation{
			Apply: func(_ context.Context, r proto.Resolution) (string, error) {
				if !proto.AutonomousAllowed(ownerIx, r, time.Now()) {
					t.Fatalf("expected valid autonomous resolution, got %+v", r)
				}
				applied = true
				return "sent", nil
			},
		})
		if err != nil || !applied || out.Text != "sent" {
			t.Fatalf("worker of verified ordinary owner conversation failed autonomous chain: out=%+v err=%v applied=%v", out, err, applied)
		}

		// Verify audit recorded CallerRole == supervised_task for wrk-owner.
		rec := httptest.NewRecorder()
		autoSvc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, g.Root+"/autonomy/audit?caller_role=supervised_task", nil))
		var list w.AutonomousAuditList
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || list.Total != 1 || string(list.Entries[0].CallerSessionID) != "wrk-owner" {
			t.Fatalf("expected 1 supervised_task audit entry for wrk-owner, got status=%d body=%s", rec.Code, rec.Body)
		}

		// Workers of backfilled and extension-opened conversations must NOT bypass approval cards.
		for _, sid := range []string{"wrk-back", "wrk-ext"} {
			ix := proto.Interaction{
				ID: "ix_" + sid, MachineID: "mac", SessionID: sid,
				Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true,
				Summary: "Send update", ToolInput: mailInput, MessagePreview: preview,
				CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
			}
			callCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
			_, err := autoSvc.AskPreparedCard(callCtx, ix, approval.Operation{
				Apply: func(context.Context, proto.Resolution) (string, error) {
					t.Errorf("%s unexpectedly applied cardlessly", sid)
					return "unexpected", nil
				},
			})
			cancel()
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded without owner approval", sid)
			}
		}
	})
}
