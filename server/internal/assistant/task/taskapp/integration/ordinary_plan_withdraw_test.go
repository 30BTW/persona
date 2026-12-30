package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type ordinaryPlanStore struct {
	*resumeFakeStore
	planMu sync.Mutex
	plans  map[string]db.TaskPlanRow
}

func newOrdinaryPlanStore() *ordinaryPlanStore {
	return &ordinaryPlanStore{resumeFakeStore: newResumeFakeStore(), plans: map[string]db.TaskPlanRow{}}
}

func (s *ordinaryPlanStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	p.Tasks = slices.Clone(p.Tasks)
	s.plans[p.ID] = p
	return nil
}

func (s *ordinaryPlanStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	row.Tasks = slices.Clone(row.Tasks)
	return &row, nil
}

func (s *ordinaryPlanStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(ids))
	for _, id := range ids {
		if row, ok := s.plans[id]; ok {
			row.Tasks = slices.Clone(row.Tasks)
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *ordinaryPlanStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range s.plans {
		if row.Conversation == conv {
			row.Tasks = slices.Clone(row.Tasks)
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *ordinaryPlanStore) OpenTaskPlans(_ context.Context) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range s.plans {
		if row.State == "open" {
			row.Tasks = slices.Clone(row.Tasks)
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *ordinaryPlanStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok || row.State != from {
		return false, nil
	}
	row.State, row.Tasks, row.UpdatedAt = to, slices.Clone(tasks), at
	s.plans[id] = row
	return true, nil
}

func (s *ordinaryPlanStore) UpdateTaskPlanIfUnchanged(_ context.Context, id, from, to string, tasks json.RawMessage, at, prev time.Time) (bool, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok || row.State != from || !row.UpdatedAt.Equal(prev) {
		return false, nil
	}
	row.State, row.Tasks, row.UpdatedAt = to, slices.Clone(tasks), at
	s.plans[id] = row
	return true, nil
}

func TestOrdinaryConversationWaitingPlanGuidanceAndWithdrawal(t *testing.T) {
	ctx := context.Background()
	h := &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")}
	h.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/lead0001"},
		proto.Session{SessionID: "side0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/side0001"},
	)
	st := newOrdinaryPlanStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main0001",
		"leaders":    []string{"lead0001"},
	}); err != nil {
		t.Fatal(err)
	}
	s := newService(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	// 1. Upfront context: ordinary conversations get the pause/withdraw notice; Main and direction leaders do not.
	sideBefore := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: "side0001"})
	for _, want := range []string{"Ordinary conversation", "task_plan", "Start", "task_plan_withdraw(plan_id, reason)"} {
		if !strings.Contains(sideBefore.Text, want) {
			t.Fatalf("ordinary context missing %q:\n%s", want, sideBefore.Text)
		}
	}
	for _, privileged := range []string{"main0001", "lead0001"} {
		res := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: privileged})
		if strings.Contains(res.Text, "Ordinary conversation") {
			t.Fatalf("%s unexpectedly received ordinary conversation notice:\n%s", privileged, res.Text)
		}
	}

	// Put up a waiting plan in Main too so we verify Main's waiting plan never leaks into the ordinary conversation's snapshot.
	mainOut, err := planCleanup(t, s, "main0001", "irreversible", inventoryCleanupPrompt)
	mainPlanID := cleanupPlanID.FindString(mainOut)
	if err != nil || mainPlanID == "" {
		t.Fatalf("main waiting plan failed: %s (%v)", mainOut, err)
	}

	// 2. Ordinary conversation submits a writable task_plan: must pause for Start (security boundary preserved)
	//    and return explicit withdrawal + ordinary-conversation pause guidance.
	out, err := runToolJSON(t, s, "side0001", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":          "Update sample config",
		"prompt":         "Update the sample configuration file and add a test.",
		"machine":        "box",
		"cwd":            "/code/app",
		"workspace":      "none",
		"role":           "worker",
		"readonly":       false,
		"user_requested": false,
		"permission":     "bypassPermissions",
		"why":            "The sample repository lives on box",
		"done_when":      []string{"Configuration updated and unit test passes"},
	}}})
	if err != nil {
		t.Fatalf("ordinary task_plan failed: %v", err)
	}
	if got := h.cleanupStarts(); got != 0 {
		t.Fatalf("ordinary writable task_plan bypassed Start confirmation: %d starts", got)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("missing plan id in receipt: %s", out)
	}
	for _, want := range []string{
		"Plan " + planID + " needs the user's Start on its card; nothing has started through this call.",
		"Ordinary conversations outside Main and direction leaders cannot auto-start writable plans",
		`task_plan_withdraw(plan_id="` + planID + `"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("waiting receipt missing %q:\n%s", want, out)
		}
	}

	// 3. Ordinary conversation's snapshot lists its own waiting plan with task_plan_withdraw guidance, and hides Main's plan.
	sideWaiting := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: "side0001"})
	for _, want := range []string{"本对话里的卡片", "task_plan_withdraw", planID, "Update sample config"} { // i18n-ignore: existing Chinese snapshot template heading
		if !strings.Contains(sideWaiting.Text, want) {
			t.Fatalf("ordinary snapshot missing %q:\n%s", want, sideWaiting.Text)
		}
	}
	if strings.Contains(sideWaiting.Text, mainPlanID) || strings.Contains(sideWaiting.Text, "主对话里的卡片") { // i18n-ignore: existing Chinese snapshot template heading
		t.Fatalf("ordinary snapshot leaked Main plan %s:\n%s", mainPlanID, sideWaiting.Text)
	}

	// Pending list and feeds show the waiting plan before withdrawal.
	pendingIDs := func(path string) []string {
		t.Helper()
		var list struct {
			Plans []assistant.TaskPlan `json:"plans"`
		}
		if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, path, nil), &list); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(list.Plans))
		for _, p := range list.Plans {
			ids = append(ids, p.ID)
		}
		return ids
	}
	if got := pendingIDs("/api/v1/task-plans?conversation=side0001"); !slices.Equal(got, []string{planID}) {
		t.Fatalf("side0001 pending plans before withdraw = %v, want [%s]", got, planID)
	}
	mainPendingIDs := func() []string {
		t.Helper()
		var feed struct {
			PendingPlanIDs []string `json:"pending_plan_ids"`
		}
		if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/main0001/feed", nil), &feed); err != nil {
			t.Fatal(err)
		}
		return feed.PendingPlanIDs
	}
	if got := mainPendingIDs(); !slices.Contains(got, planID) {
		t.Fatalf("main feed pending_plan_ids missing %s: %v", planID, got)
	}

	// 4. Another conversation cannot withdraw side0001's plan.
	if _, err := runToolJSON(t, s, "lead0001", "task_plan_withdraw", map[string]any{"plan_id": planID, "reason": "Not mine"}); err == nil {
		t.Fatal("another conversation withdrew side0001's waiting plan")
	}

	// 5. Originating ordinary conversation withdraws the waiting plan; card, pending counts, broadcast, and snapshot clear cleanly.
	withdrawnOut, err := runToolJSON(t, s, "side0001", "task_plan_withdraw", map[string]any{
		"plan_id": planID,
		"reason":  "Handled directly without needing an Agent task",
	})
	if err != nil {
		t.Fatalf("ordinary task_plan_withdraw failed: %v", err)
	}
	if !strings.Contains(withdrawnOut, planID) || !strings.Contains(withdrawnOut, "Update sample config") {
		t.Fatalf("unexpected withdraw receipt: %s", withdrawnOut)
	}

	var card struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, taskPlansPath+planID, nil), &card); err != nil {
		t.Fatal(err)
	}
	if card.Plan.State != "dismissed" {
		t.Fatalf("plan state after withdraw = %q, want dismissed", card.Plan.State)
	}
	if got := pendingIDs("/api/v1/task-plans?conversation=side0001"); len(got) != 0 {
		t.Fatalf("side0001 pending plans after withdraw = %v, want empty", got)
	}
	if got := mainPendingIDs(); slices.Contains(got, planID) {
		t.Fatalf("main feed pending_plan_ids still includes withdrawn plan %s: %v", planID, got)
	}
	var sideFeed struct {
		Plans map[string]*assistant.TaskPlan `json:"plans"`
	}
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/side0001/feed", nil), &sideFeed); err != nil {
		t.Fatal(err)
	}
	if sideFeed.Plans[planID] == nil || sideFeed.Plans[planID].State != "dismissed" {
		t.Fatalf("side0001 feed plan state = %+v, want dismissed", sideFeed.Plans[planID])
	}
	h.mu.Lock()
	sawDismissedBroadcast := slices.ContainsFunc(h.broadcasts, func(b assistant.Broadcast) bool {
		var ev struct {
			Type string             `json:"type"`
			Plan assistant.TaskPlan `json:"plan"`
		}
		return json.Unmarshal(b.Message, &ev) == nil && ev.Type == string(w.TaskPlanChanged) &&
			ev.Plan.ID == planID && ev.Plan.State == "dismissed"
	})
	h.mu.Unlock()
	if !sawDismissedBroadcast {
		t.Fatalf("missing dismissed TaskPlanChanged broadcast for %s", planID)
	}

	// Next snapshot no longer shows the withdrawn plan as waiting for Start.
	sideAfter := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: "side0001"})
	if strings.Contains(sideAfter.Text, "本对话里的卡片") { // i18n-ignore: existing Chinese snapshot template heading
		t.Fatalf("ordinary snapshot still lists a waiting plan card after withdrawal:\n%s", sideAfter.Text)
	}
	if !strings.Contains(sideAfter.Text, planID) || !strings.Contains(sideAfter.Text, "已取消") { // i18n-ignore: existing Chinese snapshot recent plan state
		t.Fatalf("ordinary snapshot missing recent dismissed plan entry for %s:\n%s", planID, sideAfter.Text)
	}
}

type interactiveTurnsHub struct {
	*cleanupTestHub
	sessions map[string]bool
}

func (h *interactiveTurnsHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == w.DeviceSessionItems {
		var in struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(p.Params, &in) == nil && h.sessions[in.SessionID] {
			return json.RawMessage(`{"items":[{"role":"user","kind":"text","text":"Proceed"}]}`), nil
		}
	}
	return h.cleanupTestHub.DeviceCall(ctx, p)
}

// TestVerifiedOwnerOrdinaryConversationStartsWritablePlanDirectly verifies that an active,
// start-verified owner ordinary conversation (not in assistant.leaders) holds a plan supervision role
// and starts its writable task_plan without a Start card, while backfilled/unverified, guest, and
// external-origin ordinary conversations keep waiting on the Start card.
func TestVerifiedOwnerOrdinaryConversationStartsWritablePlanDirectly(t *testing.T) {
	ctx := context.Background()
	base := &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")}
	h := &interactiveTurnsHub{
		cleanupTestHub: base,
		sessions: map[string]bool{
			"owner-side": true, "backfill-side": true, "ext-side": true, "guest-side": true,
		},
	}
	now := time.Now().UTC()
	h.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
		proto.Session{SessionID: "owner-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/owner-side"},
		proto.Session{SessionID: "backfill-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/backfill-side"},
		proto.Session{SessionID: "ext-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/ext-side"},
		proto.Session{SessionID: "guest-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/guest"},
	)
	st := newOrdinaryPlanStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main0001",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.origins", map[string]any{
		"owner-side":    map[string]any{"machine_id": "server", "origin": "user", "by": "start", "at": now},
		"backfill-side": map[string]any{"machine_id": "server", "origin": "user", "by": "backfill", "at": now},
		"ext-side":      map[string]any{"machine_id": "server", "origin": "extension", "ref": "demo", "ext": "demo", "by": "start", "at": now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.guests", map[string]any{
		"guest-side": map[string]any{"machine_id": "server", "tools": []string{"kb_search"}},
	}); err != nil {
		t.Fatal(err)
	}
	s := newService(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	// 1. Start-verified owner ordinary conversation starts writable plan directly without Start card,
	//    and becomes the task's supervisor without being added to assistant.leaders.
	out, err := planCleanup(t, s, "owner-side", "", "Write a summary of the sample files.")
	if err != nil || !strings.Contains(out, "without asking") {
		t.Fatalf("verified owner ordinary writable plan did not start directly: %s (%v)", out, err)
	}
	waitWorkspaceCond(t, "owner-side worker to start", func() bool { return h.cleanupStarts() == 1 })

	// 2. Backfilled, extension-opened, and guest conversations still pause on the Start card.
	for _, blocked := range []string{"backfill-side", "ext-side", "guest-side"} {
		res, err := planCleanup(t, s, blocked, "", "Write a summary of the sample files.")
		if blocked == "guest-side" {
			if err == nil && !strings.Contains(res, "needs the user's Start") {
				t.Fatalf("guest-side unexpectedly auto-started writable plan: %s", res)
			}
			continue
		}
		if err != nil || !strings.Contains(res, "needs the user's Start") {
			t.Fatalf("%s writable plan did not pause on Start card: %s (%v)", blocked, res, err)
		}
	}
	if h.cleanupStarts() != 1 {
		t.Fatalf("blocked callers started %d extra worker(s)", h.cleanupStarts()-1)
	}
}

type failOriginsStore struct {
	*ordinaryPlanStore
	failOrigins bool
}

func (s *failOriginsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.failOrigins && key == "assistant.origins" {
		return false, errors.New("simulated origin store outage")
	}
	return s.ordinaryPlanStore.Setting(ctx, key, out)
}

// TestOrdinaryContextExcludesInboxAndAlignsAutoStartBoundaries verifies that:
//  1. Read-only Inbox sessions (and fail-closed unreadable origin books) never receive the Ordinary notice
//     recommending task_plan / conversation_send / task_plan_withdraw.
//  2. Start-verified eligible ordinary owner conversations (with plan supervision role from #50272) do not
//     receive the Ordinary notice.
//  3. Owner-opened channel / lark_agent conversations and backfilled/unverified ordinary conversations receive
//     the updated Ordinary notice qualifying autonomous-eligible owner channel plans without overclaiming authority.
func TestOrdinaryContextExcludesInboxAndAlignsAutoStartBoundaries(t *testing.T) {
	ctx := context.Background()
	h := &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")}
	now := time.Now().UTC()
	h.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/lead0001"},
		proto.Session{SessionID: "owner-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/owner-side"},
		proto.Session{SessionID: "inbox-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/inbox/item-1"},
		proto.Session{SessionID: "channel-owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/channel-owner"},
		proto.Session{SessionID: "lark-owner", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/lark-owner"},
		proto.Session{SessionID: "backfill-side", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/conversations/backfill-side"},
	)
	st := newOrdinaryPlanStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main0001",
		"leaders":    []string{"lead0001"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.origins", map[string]any{
		"owner-side":    map[string]any{"machine_id": "server", "origin": conversationhistory.OriginUser, "by": "start", "at": now},
		"inbox-side":    map[string]any{"machine_id": "server", "origin": conversationhistory.OriginInbox, "ref": "item-1", "by": "start", "at": now},
		"channel-owner": map[string]any{"machine_id": "server", "origin": conversationhistory.OriginChannel, "ref": "feishu", "by": "start", "at": now},
		"lark-owner":    map[string]any{"machine_id": "server", "origin": conversationhistory.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": now},
		"backfill-side": map[string]any{"machine_id": "server", "origin": conversationhistory.OriginUser, "by": "backfill", "at": now},
	}); err != nil {
		t.Fatal(err)
	}
	s := newService(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})

	// Read-only Inbox session, verified ordinary owner supervisor, Main, and direction leaders must NOT get Ordinary guidance.
	for _, sid := range []string{"inbox-side", "owner-side", "main0001", "lead0001"} {
		res := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: sid})
		if strings.Contains(res.Text, "Ordinary conversation") {
			t.Fatalf("%s unexpectedly received Ordinary conversation notice:\n%s", sid, res.Text)
		}
	}
	// Inbox session specifically must not be guided toward task_plan / conversation_send / task_plan_withdraw.
	inboxCtx := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: "inbox-side"})
	for _, forbidden := range []string{"task_plan_withdraw", "conversation_send"} {
		if strings.Contains(inboxCtx.Text, forbidden) {
			t.Fatalf("inbox-side context unexpectedly recommended %q:\n%s", forbidden, inboxCtx.Text)
		}
	}

	// Owner-opened channel / lark_agent sessions and backfilled ordinary sessions DO get the aligned Ordinary notice.
	for _, sid := range []string{"channel-owner", "lark-owner", "backfill-side"} {
		res := s.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: sid})
		for _, want := range []string{
			"Ordinary conversation",
			"without direct plan supervision",
			"autonomous-eligible owner channel",
			"task_plan_withdraw(plan_id, reason)",
		} {
			if !strings.Contains(res.Text, want) {
				t.Fatalf("%s context missing %q:\n%s", sid, want, res.Text)
			}
		}
	}

	// Fail-closed origin store outage: isInboxSession returns true, so Ordinary guidance is suppressed rather than leaked into an unknown Inbox session.
	failingStore := &failOriginsStore{ordinaryPlanStore: st, failOrigins: true}
	sFail := newService(assistant.Options{Hub: h, Store: func() assistant.Store { return failingStore }, Logf: func(string, ...any) {}})
	failCtx := sFail.Context(ctx, assistant.ContextParams{MachineID: "server", SessionID: "backfill-side"})
	if strings.Contains(failCtx.Text, "Ordinary conversation") {
		t.Fatalf("unreadable origin book unexpectedly injected Ordinary guidance:\n%s", failCtx.Text)
	}
}
