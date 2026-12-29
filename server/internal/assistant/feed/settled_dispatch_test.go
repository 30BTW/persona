package feed

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/timelinewire"
	"pgregory.net/rapid"
)

type dispatchTestTask struct {
	TodoID                 string          `json:"todo_id,omitempty"`
	Skipped                bool            `json:"skipped,omitempty"`
	PermissionDeferred     bool            `json:"permission_deferred,omitempty"`
	Error                  string          `json:"error,omitempty"`
	ErrorCode              string          `json:"error_code,omitempty"`
	Queue                  json.RawMessage `json:"queue,omitempty"`
	Start                  json.RawMessage `json:"start,omitempty"`
	Placement              json.RawMessage `json:"placement,omitempty"`
	UserRequested          bool            `json:"user_requested,omitempty"`
	OwnerRequestedVerified bool            `json:"owner_requested_verified,omitempty"`
	OwnerDelivery          bool            `json:"owner_delivery,omitempty"`
	OwnerStarted           bool            `json:"owner_started,omitempty"`
	OwnerStep              string          `json:"owner_step,omitempty"`
	Audience               string          `json:"audience,omitempty"`
	OwnerReferenced        bool            `json:"owner_referenced,omitempty"`
}

type dispatchTestPlan struct {
	State           string             `json:"state"`
	Tasks           []dispatchTestTask `json:"tasks"`
	OwnerReferenced bool               `json:"owner_referenced,omitempty"`
}

func dispatchPlanCard(id, planID string, index int, state string) assistantwire.TaskCard {
	return assistantwire.TaskCard{ID: fmt.Sprintf("plan:%s:%d", planID, index), TodoID: fmt.Sprintf("todo-%d", index),
		PlanID: planID, Index: &index, State: state, Audience: assistantwire.TaskAudienceAutonomous}
}

func dispatchCasePlan(plan dispatchTestPlan) map[string]dispatchTestPlan {
	return map[string]dispatchTestPlan{"plan-1": plan}
}

type dispatchProjectionCase struct {
	name      string
	item      assistantwire.FeedItem
	plans     map[string]dispatchTestPlan
	cards     []assistantwire.TaskCard
	wantClass timelinewire.TimelineEntryClass
	wantElig  timelinewire.TimelineEligibility
	wantLock  timelinewire.TimelineLockReason
}

func dispatchCases(at time.Time) []dispatchProjectionCase {
	planItem := func(body any) assistantwire.FeedItem {
		return card("plan-item", feedPlan, "plan-1", at, body)
	}
	taskItem := card("task-item", feedTask, "todo-0", at, nil)
	routedItem := card("routed-item", feedRouted, "todo-0", at, map[string]any{"from": "assistant", "text": "Dispatched to worker"})
	forwardItem := card("forward-item", feedRouted, "todo-0", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "forwarded"})
	queuedForwardItem := card("forward-queued", feedRouted, "todo-0", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "queued"})
	resumedForwardItem := card("forward-resumed", feedRouted, "todo-0", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "resumed"})
	failedForwardItem := card("forward-failed", feedRouted, "todo-0", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "failed"})
	fallbackForwardItem := card("forward-fallback", feedRouted, "todo-0", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "fallback"})
	emptyRefForwardItem := card("forward-empty-ref", feedRouted, "", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "forwarded"})
	withCardMeta := func(c assistantwire.TaskCard, audience string, ownerRequested bool) assistantwire.TaskCard {
		c.Audience = assistantwire.TaskAudience(audience)
		c.OwnerRequested = ownerRequested
		return c
	}
	settled := func(state string) dispatchTestTask { return dispatchTestTask{Audience: state} }
	planStarted := func(tasks ...dispatchTestTask) map[string]dispatchTestPlan {
		return dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: tasks})
	}
	cardDone := assistantwire.TaskCard{ID: "todo:todo-0", TodoID: "todo-0", State: "done", Audience: assistantwire.TaskAudienceAutonomous}
	planDone := []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")}
	active := timelinewire.TimelineEntryClassActiveTaskCard
	settledClass := timelinewire.TimelineEntryClassSettledDispatch
	forwardClass := timelinewire.TimelineEntryClassInboxAutoForward
	movable := timelinewire.TimelineEligibilityMovable
	locked := timelinewire.TimelineEligibilityLockedOutside
	pending := timelinewire.TimelineLockReasonPending
	failure := timelinewire.TimelineLockReasonFailureOrAlert
	owner := timelinewire.TimelineLockReasonOwnerContent
	unconfirmed := timelinewire.TimelineLockReasonUnconfirmed
	unknown := timelinewire.TimelineLockReasonUnknown

	return []dispatchProjectionCase{
		{
			name: "settled started plan", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}, dispatchTestTask{TodoID: "todo-1", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done"), dispatchPlanCard("", "plan-1", 1, "accepted")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "settled dismissed plan with skipped task", item: planItem(nil),
			plans:     dispatchCasePlan(dispatchTestPlan{State: "dismissed", Tasks: []dispatchTestTask{{Skipped: true}, {TodoID: "todo-1"}}}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 1, "cancelled")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "autonomous audience alone stays movable", item: planItem(nil),
			plans:     planStarted(settled("autonomous")),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "auto_done")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "empty plan task audience with autonomous card stays movable", item: planItem(nil),
			plans:     planStarted(settled("")),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "legacy empty card audience on plan fails closed", item: planItem(nil),
			plans:     planStarted(settled("")),
			cards:     []assistantwire.TaskCard{withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "", false)},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "open plan awaits start", item: planItem(nil),
			plans: dispatchCasePlan(dispatchTestPlan{State: "open", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "running plan task", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "working")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "permission deferred task", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", PermissionDeferred: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "queued admission task", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Queue: json.RawMessage(`{"key":"workspace"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "start remedy pending", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Start: json.RawMessage(`{"state":"open"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "placement pending", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Placement: json.RawMessage(`{"status":"pending"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "placement failed", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Placement: json.RawMessage(`{"status":"failed","error":"no machine"}`)}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "start failed error", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Error: "start refused"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "start failed error code", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", ErrorCode: "launcher_missing"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "failed card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "failed")},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "interrupted card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "interrupted")},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "awaiting review card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "awaiting_review")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "needs owner card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "needs_you")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "unknown card state", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "future_state")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "missing card", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "all tasks skipped", item: planItem(nil),
			plans:     dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{Skipped: true}}}),
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "missing plan", item: planItem(nil),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "future plan state", item: planItem(nil),
			plans: dispatchCasePlan(dispatchTestPlan{State: "future", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "owner requested task", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", UserRequested: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner requested verified", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerRequestedVerified: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner delivery", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerDelivery: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner started", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStarted: true}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner step money", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStep: "money"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner step outward", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStep: "outward"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner step irreversible", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", OwnerStep: "irreversible"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "human audience", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "human"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner referenced in plan body", item: planItem(map[string]any{"plan": dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}, "owner_referenced": true}),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner referenced nested in plan", item: planItem(nil),
			plans: dispatchCasePlan(dispatchTestPlan{State: "started", OwnerReferenced: true, Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner quoted in body", item: planItem(map[string]any{"plan": dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}, "owner_quoted": true}),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "owner reference object in body", item: planItem(map[string]any{"plan": dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}, "owner_reference": map[string]any{"id": "ref-1"}}),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards: planDone, wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "settled task card", item: taskItem, cards: []assistantwire.TaskCard{cardDone},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "settled task accepted card", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "accepted", Audience: assistantwire.TaskAudienceAutonomous}},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "legacy empty audience standalone task stays outside", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "done"}},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "running task card", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "working", Audience: assistantwire.TaskAudienceAutonomous}},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "failed task card", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-0", State: "failed", Audience: assistantwire.TaskAudienceAutonomous}},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "handover task body", item: card("task-item", feedTask, "todo-0", at, map[string]any{"reason": "handover"}),
			cards:     []assistantwire.TaskCard{cardDone},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "malformed task body", item: assistantwire.FeedItem{ID: "task-item", Conversation: "conv", At: at, Kind: feedTask, Ref: "todo-0", Body: []byte("{")},
			cards:     []assistantwire.TaskCard{cardDone},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "task without card", item: taskItem,
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "task with owner referenced body", item: card("task-item", feedTask, "todo-0", at, map[string]any{"owner_referenced": true}),
			cards:     []assistantwire.TaskCard{cardDone},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked settled task", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "plan linked task inherits owner requested", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", UserRequested: true}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked task inherits permission deferred", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", PermissionDeferred: true}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked task inherits error", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Error: "refused"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "plan linked task open plan", item: taskItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "open", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked task missing plan", item: taskItem,
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task index out of range", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0"}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 3, "done")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task skipped", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Skipped: true}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task plan owner referenced", item: taskItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "started", OwnerReferenced: true, Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}),
			cards:     []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan card audience switched to human overrides autonomous plan", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "human", false)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan card reused owner requested todo stays outside", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "autonomous", true)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan card unknown audience fails closed", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "future_audience", false)},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan task unknown audience fails closed", item: planItem(nil),
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "future_audience"}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "standalone task card human audience stays outside", item: taskItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "human", false)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "standalone task card owner requested stays outside", item: taskItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "autonomous", true)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "standalone task card unknown audience fails closed", item: taskItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "future_audience", false)},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked task card human audience overrides autonomous plan", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "human", false)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked task card owner requested overrides pending priority", item: taskItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     []assistantwire.TaskCard{withCardMeta(dispatchPlanCard("", "plan-1", 0, "working"), "autonomous", true)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "routed autonomous settled dispatch stays movable", item: routedItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "autonomous", false)},
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "routed card human audience stays outside", item: routedItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "human", false)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "routed card owner requested stays outside", item: routedItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "autonomous", true)},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "routed card unknown audience fails closed", item: routedItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "future_audience", false)},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "routed without card fails closed", item: routedItem,
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "routed legacy empty audience card fails closed", item: routedItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "", false)},
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward autonomous card stays movable", item: forwardItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "autonomous", false)},
			wantClass: forwardClass, wantElig: movable,
		},
		{
			name: "inbox auto forward legacy empty audience card fails closed", item: forwardItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "", false)},
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward human card stays outside", item: forwardItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "human", false)},
			wantClass: forwardClass, wantElig: locked, wantLock: owner,
		},
		{
			name: "inbox auto forward owner requested card stays outside", item: forwardItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "autonomous", true)},
			wantClass: forwardClass, wantElig: locked, wantLock: owner,
		},
		{
			name: "inbox auto forward unknown audience card fails closed", item: forwardItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "future_audience", false)},
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward without card fails closed (forwarded)", item: forwardItem,
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward without card fails closed (queued)", item: queuedForwardItem,
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward without card fails closed (resumed)", item: resumedForwardItem,
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward with empty ref fails closed", item: emptyRefForwardItem,
			cards:     []assistantwire.TaskCard{withCardMeta(cardDone, "autonomous", false)},
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "inbox auto forward without card keeps failed priority", item: failedForwardItem,
			wantClass: forwardClass, wantElig: locked, wantLock: failure,
		},
		{
			name: "inbox auto forward without card keeps fallback priority", item: fallbackForwardItem,
			wantClass: forwardClass, wantElig: locked, wantLock: unconfirmed,
		},
		{
			name: "plan linked routed clean autonomous stays movable", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     planDone,
			wantClass: settledClass, wantElig: movable,
		},
		{
			name: "plan linked routed owner_started stays outside", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", OwnerStarted: true}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked routed owner_delivery stays outside", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", OwnerDelivery: true}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked routed owner_step stays outside", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", OwnerStep: "money"}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked routed plan owner_referenced stays outside", item: routedItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "started", OwnerReferenced: true, Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked routed queue evidence stays pending", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Queue: json.RawMessage(`{"key":"workspace"}`)}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked routed start remedy stays pending", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Start: json.RawMessage(`{"state":"open"}`)}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked routed launch error stays failure", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Error: "start refused"}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: failure,
		},
		{
			name: "plan linked routed missing plan fails closed", item: routedItem,
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked routed open plan stays pending", item: routedItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "open", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked routed skipped slot fails closed", item: routedItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Skipped: true}),
			cards:     planDone,
			wantClass: active, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked forward clean autonomous stays movable", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: movable,
		},
		{
			name: "plan linked forward owner_started stays outside", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", OwnerStarted: true}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked forward owner_delivery stays outside", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", OwnerDelivery: true}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked forward owner_step stays outside", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", OwnerStep: "outward"}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked forward plan owner_referenced stays outside", item: forwardItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "started", OwnerReferenced: true, Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: owner,
		},
		{
			name: "plan linked forward queue evidence stays pending", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Queue: json.RawMessage(`{"key":"workspace"}`)}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked forward start remedy stays pending", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Start: json.RawMessage(`{"state":"open"}`)}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: pending,
		},
		{
			name: "plan linked forward launch error stays failure", item: forwardItem,
			plans:     planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous", Error: "start refused"}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: failure,
		},
		{
			name: "plan linked forward missing plan fails closed", item: forwardItem,
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: unknown,
		},
		{
			name: "plan linked forward open plan stays pending", item: forwardItem,
			plans:     dispatchCasePlan(dispatchTestPlan{State: "open", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			cards:     planDone,
			wantClass: forwardClass, wantElig: locked, wantLock: pending,
		},
		{
			name: "duplicate plan slot mixed working then done keeps pending lock", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards: []assistantwire.TaskCard{
				dispatchPlanCard("", "plan-1", 0, "working"),
				dispatchPlanCard("", "plan-1", 0, "done"),
			},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "duplicate plan slot mixed done then working keeps pending lock", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards: []assistantwire.TaskCard{
				dispatchPlanCard("", "plan-1", 0, "done"),
				dispatchPlanCard("", "plan-1", 0, "working"),
			},
			wantClass: active, wantElig: locked, wantLock: pending,
		},
		{
			name: "duplicate plan slot human then autonomous keeps owner lock", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards: []assistantwire.TaskCard{
				withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "human", false),
				withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "autonomous", false),
			},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
		{
			name: "duplicate plan slot autonomous then human keeps owner lock", item: planItem(nil),
			plans: planStarted(dispatchTestTask{TodoID: "todo-0", Audience: "autonomous"}),
			cards: []assistantwire.TaskCard{
				withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "autonomous", false),
				withCardMeta(dispatchPlanCard("", "plan-1", 0, "done"), "human", false),
			},
			wantClass: active, wantElig: locked, wantLock: owner,
		},
	}
}

func TestSettledDispatchProjectionHistoryAndLive(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	for _, tc := range dispatchCases(at) {
		t.Run(tc.name, func(t *testing.T) {
			refClass, refElig, refLock := referenceDispatch(tc)
			if refClass != tc.wantClass || refElig != tc.wantElig || refLock != tc.wantLock {
				t.Fatalf("reference model class/eligibility/reason = %q/%q/%q, want %q/%q/%q",
					refClass, refElig, refLock, tc.wantClass, tc.wantElig, tc.wantLock)
			}
			history := TimelineEntries([]assistantwire.FeedItem{tc.item}, tc.plans, tc.cards)
			if len(history) != 1 {
				t.Fatalf("history returned %d entries, want one", len(history))
			}
			live := LiveTimelineEntries(tc.item, tc.plans, tc.cards)
			if len(live) != 1 {
				t.Fatalf("live returned %d entries, want one", len(live))
			}
			for path, got := range map[string]timelinewire.TimelineEntryMeta{"history": history[0], "live": live[0]} {
				if got.ClassID != tc.wantClass || got.Eligibility != tc.wantElig || got.LockReason != tc.wantLock {
					t.Fatalf("%s class/eligibility/reason = %q/%q/%q, want %q/%q/%q",
						path, got.ClassID, got.Eligibility, got.LockReason, tc.wantClass, tc.wantElig, tc.wantLock)
				}
				if got.ClassID == timelinewire.TimelineEntryClassSettledDispatch && got.Eligibility != timelinewire.TimelineEligibilityMovable {
					t.Fatalf("%s settled dispatch is not movable: %+v", path, got)
				}
			}
			if history[0] != live[0] {
				t.Fatalf("history and live projections differ: history %+v, live %+v", history[0], live[0])
			}
		})
	}
}

func refHasOwnerProvenance(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch node := v.(type) {
		case map[string]any:
			for k, child := range node {
				switch k {
				case "owner_quoted", "owner_subscribed", "owner_referenced":
					if b, ok := child.(bool); ok && b {
						return true
					}
				case "owner_reference":
					switch ref := child.(type) {
					case nil:
					case string:
						if strings.TrimSpace(ref) != "" {
							return true
						}
					case map[string]any:
						if len(ref) > 0 {
							return true
						}
					case []any:
						if len(ref) > 0 {
							return true
						}
					default:
						return true
					}
				}
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range node {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(doc)
}

func refApplyTaskState(facts *timelinewire.SafetyFacts, state string) bool {
	switch strings.TrimSpace(state) {
	case "done", "accepted", "cancelled", "auto_done":
		return true
	case "failed", "interrupted", "timed_out", "stopped", "usage_limit", "refused", "error",
		"pr_conflicts", "pr_changes_requested", "pr_checks_failed":
		facts.FailureOrAlert = true
	case "not_started", "working", "waiting", "needs_you", "owner_wait", "awaiting_review", "user_check",
		"unread", "followup", "starting", "queued", "seen_open", "parked", "tracking", "blocked",
		"pending", "pending_review", "timeout_closing", "rework", "pr_in_review", "pr_checks_pending",
		"pr_waiting_merge", "can_wait":
		facts.Pending = true
	default:
		facts.Unknown = true
	}
	return false
}

func refApplyAudience(facts *timelinewire.SafetyFacts, audience string, requireConfirmed bool) bool {
	switch audience {
	case "autonomous":
		return false
	case "":
		if requireConfirmed {
			facts.Unknown = true
			return true
		}
		return false
	case "human":
		facts.OwnerContent = true
		return true
	default:
		facts.Unknown = true
		return true
	}
}

func refCardBlocked(facts *timelinewire.SafetyFacts, card assistantwire.TaskCard) bool {
	blocked := refApplyAudience(facts, string(card.Audience), true)
	if card.OwnerRequested {
		facts.OwnerContent = true
		blocked = true
	}
	return blocked
}

func refCardRetention(facts *timelinewire.SafetyFacts, card assistantwire.TaskCard) bool {
	return refCardBlocked(facts, card)
}

func refRawPresent(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""`
}

// referenceDispatch is an independent specification model: it does not call any unexported parser or classifier
// from the production package, and classifies only fully settled non-owner dispatches as movable.
func referenceDispatch(c dispatchProjectionCase) (timelinewire.TimelineEntryClass, timelinewire.TimelineEligibility, timelinewire.TimelineLockReason) {
	active := timelinewire.TimelineEntryClassActiveTaskCard
	settledClass := timelinewire.TimelineEntryClassSettledDispatch
	forwardClass := timelinewire.TimelineEntryClassInboxAutoForward
	protectedClass := timelinewire.TimelineEntryClassProtected
	unknownClass := timelinewire.TimelineEntryClassUnknown
	locked := timelinewire.TimelineEligibilityLockedOutside
	movable := timelinewire.TimelineEligibilityMovable
	blocked := func(facts timelinewire.SafetyFacts) (timelinewire.TimelineEligibility, timelinewire.TimelineLockReason) {
		switch {
		case facts.OwnerContent:
			return locked, timelinewire.TimelineLockReasonOwnerContent
		case facts.Pending:
			return locked, timelinewire.TimelineLockReasonPending
		case facts.FailureOrAlert:
			return locked, timelinewire.TimelineLockReasonFailureOrAlert
		case facts.Unconfirmed:
			return locked, timelinewire.TimelineLockReasonUnconfirmed
		case facts.Incomplete || facts.Unknown:
			return locked, timelinewire.TimelineLockReasonUnknown
		default:
			return movable, ""
		}
	}
	var facts timelinewire.SafetyFacts
	if refHasOwnerProvenance(c.item.Body) {
		facts.OwnerContent = true
	}
	planSettled := func(plan dispatchTestPlan) bool {
		return plan.State == "started" || plan.State == "dismissed"
	}
	planTaskBlocked := func(task dispatchTestTask, out *timelinewire.SafetyFacts) bool {
		if task.Skipped {
			out.Unknown = true
			return true
		}
		if task.PermissionDeferred {
			out.Pending = true
		}
		if task.Error != "" || task.ErrorCode != "" {
			out.FailureOrAlert = true
		}
		if refRawPresent(task.Queue) || refRawPresent(task.Start) {
			out.Pending = true
		}
		if refRawPresent(task.Placement) {
			var p struct {
				Status    string `json:"status"`
				SessionID string `json:"session_id"`
				Error     string `json:"error"`
			}
			if json.Unmarshal(task.Placement, &p) != nil {
				out.Unknown = true
			} else if p.Status == "failed" || p.Error != "" {
				out.FailureOrAlert = true
			} else if p.Status != "chosen" && p.SessionID == "" {
				out.Pending = true
			}
		}
		refApplyAudience(out, task.Audience, false)
		if task.UserRequested || task.OwnerRequestedVerified || task.OwnerDelivery || task.OwnerStarted ||
			task.OwnerStep != "" || task.OwnerReferenced {
			out.OwnerContent = true
		}
		return out.OwnerContent || out.Pending || out.FailureOrAlert || out.Incomplete || out.Unknown
	}
	cardPlanBlocked := func(card assistantwire.TaskCard, out *timelinewire.SafetyFacts) bool {
		if card.PlanID == "" {
			return false
		}
		plan, ok := c.plans[card.PlanID]
		if !ok {
			out.Unknown = true
			return true
		}
		if plan.OwnerReferenced {
			out.OwnerContent = true
		}
		for _, task := range plan.Tasks {
			if task.OwnerReferenced {
				out.OwnerContent = true
			}
		}
		if plan.State == "open" {
			out.Pending = true
			return true
		}
		if !planSettled(plan) || card.Index == nil || *card.Index < 0 || *card.Index >= len(plan.Tasks) {
			out.Unknown = true
			return true
		}
		return planTaskBlocked(plan.Tasks[*card.Index], out)
	}
	switch c.item.Kind {
	case feedPlan:
		plan, ok := c.plans[c.item.Ref]
		if ok {
			if plan.OwnerReferenced {
				facts.OwnerContent = true
			}
			for _, task := range plan.Tasks {
				if task.OwnerReferenced {
					facts.OwnerContent = true
				}
			}
		}
		if !ok || !planSettled(plan) {
			if ok && plan.State == "open" {
				facts.Pending = true
				elig, reason := blocked(facts)
				return active, elig, reason
			}
			facts.Unknown = true
			elig, reason := blocked(facts)
			return active, elig, reason
		}
		settled, expected := true, 0
		cards := map[int][]assistantwire.TaskCard{}
		for _, card := range c.cards {
			if card.PlanID == c.item.Ref && card.Index != nil {
				cards[*card.Index] = append(cards[*card.Index], card)
			}
		}
		for i, task := range plan.Tasks {
			if task.Skipped {
				continue
			}
			expected++
			if planTaskBlocked(task, &facts) {
				settled = false
			}
			slotCards := cards[i]
			if len(slotCards) == 0 {
				facts.Unknown = true
				settled = false
				continue
			}
			for _, card := range slotCards {
				if !refApplyTaskState(&facts, card.State) {
					settled = false
				}
				if refCardBlocked(&facts, card) {
					settled = false
				}
			}
		}
		if expected == 0 {
			facts.Unknown = true
			settled = false
		}
		elig, reason := blocked(facts)
		if settled && elig == movable {
			return settledClass, movable, ""
		}
		return active, elig, reason
	case feedTask:
		var body struct {
			Reason string `json:"reason"`
		}
		if len(c.item.Body) > 0 && json.Unmarshal(c.item.Body, &body) != nil {
			facts.Unknown = true
		}
		if body.Reason == "handover" {
			facts.Unknown = true
		}
		cards := make([]assistantwire.TaskCard, 0, len(c.cards))
		for _, card := range c.cards {
			if card.TodoID == c.item.Ref {
				cards = append(cards, card)
			}
		}
		if c.item.Ref == "" || len(cards) == 0 {
			facts.Unknown = true
		}
		settled := len(cards) > 0
		for _, card := range cards {
			if !refApplyTaskState(&facts, card.State) {
				settled = false
			}
			if refCardBlocked(&facts, card) {
				settled = false
			}
			if cardPlanBlocked(card, &facts) {
				settled = false
			}
		}
		elig, reason := blocked(facts)
		if settled && elig == movable {
			return settledClass, movable, ""
		}
		return active, elig, reason
	case feedRouted:
		var body struct {
			Text            string `json:"text"`
			From            string `json:"from"`
			Relay           string `json:"relay"`
			NewAgent        string `json:"new_agent"`
			NewAgentMachine string `json:"new_agent_machine"`
			InboxItem       string `json:"inbox_item"`
			ForwardStatus   string `json:"todo_forward_status"`
			Interrupted     bool   `json:"interrupted"`
			StillRunning    bool   `json:"still_running"`
			OwnerQuoted     bool   `json:"owner_quoted"`
			OwnerSubscribed bool   `json:"owner_subscribed"`
			OwnerReferenced bool   `json:"owner_referenced"`
		}
		if len(c.item.Body) == 0 || json.Unmarshal(c.item.Body, &body) != nil || strings.TrimSpace(string(c.item.Body)) == "null" {
			facts.Unknown = true
			elig, reason := blocked(facts)
			return unknownClass, elig, reason
		}
		if body.OwnerQuoted || body.OwnerSubscribed || body.OwnerReferenced {
			facts.OwnerContent = true
		}
		if strings.TrimSpace(body.ForwardStatus) != "" || body.InboxItem != "" || strings.HasPrefix(strings.TrimSpace(body.Text), "Inbox auto-forward (") {
			cards := make([]assistantwire.TaskCard, 0, len(c.cards))
			for _, card := range c.cards {
				if card.TodoID == c.item.Ref {
					cards = append(cards, card)
				}
			}
			if c.item.Ref == "" || len(cards) == 0 {
				facts.Unknown = true
			}
			for _, card := range cards {
				refCardRetention(&facts, card)
				cardPlanBlocked(card, &facts)
			}
			status := strings.ToLower(strings.TrimSpace(body.ForwardStatus))
			switch status {
			case "forwarded", "queued", "resumed":
			case "failed":
				facts.FailureOrAlert = true
			case "fallback", "uncertain", "":
				facts.Unconfirmed = true
			default:
				facts.Unknown = true
			}
			elig, reason := blocked(facts)
			return forwardClass, elig, reason
		}
		if body.From != "" && body.From != "assistant" {
			facts.Unknown = true
			elig, reason := blocked(facts)
			return unknownClass, elig, reason
		}
		assistantWrote := body.From == "assistant" || body.From == "" && (body.NewAgent != "" || body.NewAgentMachine != "")
		if !assistantWrote || body.Relay == "answer" {
			facts.OwnerContent = true
			elig, reason := blocked(facts)
			return protectedClass, elig, reason
		}
		if strings.TrimSpace(body.Text) == "" && body.NewAgent == "" {
			facts.Incomplete = true
		}
		if body.Interrupted {
			facts.FailureOrAlert = true
		}
		if body.StillRunning {
			facts.Pending = true
		}
		cards := make([]assistantwire.TaskCard, 0, len(c.cards))
		for _, card := range c.cards {
			if card.TodoID == c.item.Ref {
				cards = append(cards, card)
			}
		}
		if c.item.Ref == "" || len(cards) == 0 {
			facts.Unknown = true
			elig, reason := blocked(facts)
			return active, elig, reason
		}
		settled := true
		for _, card := range cards {
			if !refApplyTaskState(&facts, card.State) {
				settled = false
			}
			if refCardBlocked(&facts, card) {
				settled = false
			}
			if cardPlanBlocked(card, &facts) {
				settled = false
			}
		}
		elig, reason := blocked(facts)
		if settled && elig == movable {
			return settledClass, movable, ""
		}
		return active, elig, reason
	default:
		facts.Unknown = true
		elig, reason := blocked(facts)
		return active, elig, reason
	}
}

func TestTaskCardWireOptionalAudienceAndOwnerRequested(t *testing.T) {
	plain, err := json.Marshal(assistantwire.TaskCard{ID: "todo:todo-0", TodoID: "todo-0", State: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "audience") || strings.Contains(string(plain), "owner_requested") {
		t.Fatalf("empty audience/owner_requested should be omitted: %s", plain)
	}
	full, err := json.Marshal(assistantwire.TaskCard{
		ID: "todo:todo-0", TodoID: "todo-0", State: "done", Audience: assistantwire.TaskAudienceHuman, OwnerRequested: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), `"audience":"human"`) || !strings.Contains(string(full), `"owner_requested":true`) {
		t.Fatalf("expected optional audience and owner_requested fields: %s", full)
	}
	var decoded assistantwire.TaskCard
	if err := json.Unmarshal(full, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Audience != assistantwire.TaskAudienceHuman || !decoded.OwnerRequested {
		t.Fatalf("round-trip decoded = %+v", decoded)
	}
	// A newer peer audience value must decode to TaskAudienceUnknown and lock the card outside background groups.
	var futureCard assistantwire.TaskCard
	if err := json.Unmarshal([]byte(`{"id":"todo:todo-0","todo_id":"todo-0","state":"done","audience":"future_peer"}`), &futureCard); err != nil {
		t.Fatal(err)
	}
	if futureCard.Audience != assistantwire.TaskAudienceUnknown || futureCard.Audience.Valid() {
		t.Fatalf("future audience decoded = %q (valid=%v), want explicit unknown", futureCard.Audience, futureCard.Audience.Valid())
	}
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	entries := TimelineEntries([]assistantwire.FeedItem{card("task-future", feedTask, "todo-0", at, nil)}, map[string]dispatchTestPlan{}, []assistantwire.TaskCard{futureCard})
	if len(entries) != 1 || entries[0].Eligibility != timelinewire.TimelineEligibilityLockedOutside || entries[0].LockReason != timelinewire.TimelineLockReasonUnknown {
		t.Fatalf("future decoded audience must fail closed: %+v", entries)
	}
}

func TestSettledDispatchPresentedPlanRecoveryParity(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	planItem := card("plan-item", feedPlan, "plan-1", at, nil)
	taskItem := card("task-item", feedTask, "todo-0", at, nil)
	doneCard := []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")}

	rawStale := dispatchCasePlan(dispatchTestPlan{
		State: "started",
		Tasks: []dispatchTestTask{{
			TodoID: "todo-0", Audience: "autonomous",
			Error: "previous launch failed", ErrorCode: "launcher_missing",
			Start: json.RawMessage(`{"state":"open"}`),
		}},
	})
	presentedRecovered := dispatchCasePlan(dispatchTestPlan{
		State: "started",
		Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}},
	})

	for _, it := range []assistantwire.FeedItem{planItem, taskItem} {
		rawHist := TimelineEntries([]assistantwire.FeedItem{it}, rawStale, doneCard)
		rawLive := LiveTimelineEntries(it, rawStale, doneCard)
		if rawHist[0] != rawLive[0] || rawHist[0].Eligibility != timelinewire.TimelineEligibilityLockedOutside {
			t.Fatalf("%s raw stale plan must stay locked_outside: hist=%+v live=%+v", it.Kind, rawHist[0], rawLive[0])
		}
		normHist := TimelineEntries([]assistantwire.FeedItem{it}, presentedRecovered, doneCard)
		normLive := LiveTimelineEntries(it, presentedRecovered, doneCard)
		if normHist[0] != normLive[0] ||
			normHist[0].ClassID != timelinewire.TimelineEntryClassSettledDispatch ||
			normHist[0].Eligibility != timelinewire.TimelineEligibilityMovable {
			t.Fatalf("%s presented recovered plan must be movable settled_dispatch: hist=%+v live=%+v", it.Kind, normHist[0], normLive[0])
		}
	}
}

func TestSettledDispatchLiveProjectionTimeoutFailsClosed(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	cases := []struct {
		name     string
		item     assistantwire.FeedItem
		plans    map[string]dispatchTestPlan
		wantLock timelinewire.TimelineLockReason
	}{
		{
			name:     "started plan without cards fails closed unknown",
			item:     card("plan-timeout", feedPlan, "plan-1", at, nil),
			plans:    dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			wantLock: timelinewire.TimelineLockReasonUnknown,
		},
		{
			name:     "owner plan without cards keeps owner lock",
			item:     card("plan-owner-timeout", feedPlan, "plan-1", at, nil),
			plans:    dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "human"}}}),
			wantLock: timelinewire.TimelineLockReasonOwnerContent,
		},
		{
			name:     "task without cards fails closed unknown",
			item:     card("task-timeout", feedTask, "todo-0", at, nil),
			plans:    dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			wantLock: timelinewire.TimelineLockReasonUnknown,
		},
		{
			name:     "routed without cards fails closed unknown",
			item:     card("routed-timeout", feedRouted, "todo-0", at, map[string]any{"from": "assistant", "text": "Dispatched"}),
			plans:    dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			wantLock: timelinewire.TimelineLockReasonUnknown,
		},
		{
			name:     "inbox auto forward without cards fails closed unknown",
			item:     card("forward-timeout", feedRouted, "todo-0", at, map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "forwarded"}),
			plans:    dispatchCasePlan(dispatchTestPlan{State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0", Audience: "autonomous"}}}),
			wantLock: timelinewire.TimelineLockReasonUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := LiveTimelineEntries(tc.item, tc.plans, nil)
			if len(entries) != 1 {
				t.Fatalf("got %d entries, want 1", len(entries))
			}
			got := entries[0]
			if got.Eligibility != timelinewire.TimelineEligibilityLockedOutside || got.LockReason != tc.wantLock {
				t.Fatalf("timed-out projection = %+v, want locked_outside/%q", got, tc.wantLock)
			}
			raw, err := json.Marshal(assistantwire.FeedEvent{
				Conversation: "conv", Item: tc.item, Type: assistantwire.FeedItemChanged, TimelineEntries: entries,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"eligibility":"locked_outside"`) {
				t.Fatalf("live event fallback lost locked_outside: %s", raw)
			}
		})
	}
}

func TestSettledDispatchLiveEventCarriesTimelineEntries(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	item := card("task-item", feedTask, "todo-0", at, nil)
	plans := map[string]dispatchTestPlan{"plan-1": {State: "started", Tasks: []dispatchTestTask{{TodoID: "todo-0"}}}}
	cards := []assistantwire.TaskCard{dispatchPlanCard("", "plan-1", 0, "done")}
	entries := LiveTimelineEntries(item, plans, cards)
	raw, err := json.Marshal(assistantwire.FeedEvent{
		Conversation: "conv", Item: item, Type: assistantwire.FeedItemChanged, TimelineEntries: entries,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `"timeline_entries":[{"id":"feed:task-item","class_id":"settled_dispatch","eligibility":"movable","anchor":{"source_kind":"feed","at":"2026-12-22T09:30:00Z","item_id":"task-item","source_rank":20}}]`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("live event = %s, want %s", raw, want)
	}
	plain, err := json.Marshal(assistantwire.FeedEvent{Conversation: "conv", Item: item, Type: assistantwire.FeedItemChanged})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "timeline_entries") {
		t.Fatalf("event without projection emitted timeline_entries: %s", plain)
	}
}

func TestSettledDispatchRapidProperties(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	planStates := []string{"open", "started", "dismissed", "future", ""}
	cardStates := []string{"done", "accepted", "cancelled", "auto_done", "working", "not_started",
		"needs_you", "owner_wait", "awaiting_review", "pending_review", "failed", "interrupted",
		"timed_out", "stopped", "usage_limit", "refused", "error", "future_state", ""}
	audiences := []string{"", "human", "autonomous", "future_audience"}
	cardAudiences := []assistantwire.TaskAudience{
		assistantwire.TaskAudienceUnset,
		assistantwire.TaskAudienceHuman,
		assistantwire.TaskAudienceAutonomous,
		assistantwire.TaskAudienceUnknown,
		assistantwire.TaskAudience("future_audience"),
	}
	ownerSteps := []string{"", "money", "outward", "irreversible"}
	placements := []string{"", `{"status":"pending"}`, `{"status":"failed","error":"refused"}`, `{"status":"chosen"}`, `{"status":"future"}`}
	rapid.Check(t, func(rt *rapid.T) {
		planID := "plan-1"
		kind := rapid.SampledFrom([]string{feedPlan, feedTask, feedRouted}).Draw(rt, "kind")
		nTasks := rapid.IntRange(0, 3).Draw(rt, "nTasks")
		plan := dispatchTestPlan{State: rapid.SampledFrom(planStates).Draw(rt, "planState")}
		plan.OwnerReferenced = rapid.Bool().Draw(rt, "planOwnerReferenced")
		cards := make([]assistantwire.TaskCard, 0, nTasks)
		planLinked := (kind == feedTask || kind == feedRouted) && rapid.Bool().Draw(rt, "planLinked")
		for i := 0; i < nTasks; i++ {
			task := dispatchTestTask{
				TodoID:                 fmt.Sprintf("todo-%d", i),
				Skipped:                rapid.Bool().Draw(rt, fmt.Sprintf("skipped_%d", i)),
				PermissionDeferred:     rapid.Bool().Draw(rt, fmt.Sprintf("deferred_%d", i)),
				Error:                  rapid.SampledFrom([]string{"", "", "start refused"}).Draw(rt, fmt.Sprintf("error_%d", i)),
				ErrorCode:              rapid.SampledFrom([]string{"", "", "launcher_missing"}).Draw(rt, fmt.Sprintf("errorCode_%d", i)),
				UserRequested:          rapid.Bool().Draw(rt, fmt.Sprintf("userRequested_%d", i)),
				OwnerRequestedVerified: rapid.Bool().Draw(rt, fmt.Sprintf("ownerVerified_%d", i)),
				OwnerDelivery:          rapid.Bool().Draw(rt, fmt.Sprintf("ownerDelivery_%d", i)),
				OwnerStarted:           rapid.Bool().Draw(rt, fmt.Sprintf("ownerStarted_%d", i)),
				OwnerStep:              rapid.SampledFrom(ownerSteps).Draw(rt, fmt.Sprintf("ownerStep_%d", i)),
				Audience:               rapid.SampledFrom(audiences).Draw(rt, fmt.Sprintf("audience_%d", i)),
				OwnerReferenced:        rapid.Bool().Draw(rt, fmt.Sprintf("taskOwnerReferenced_%d", i)),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("queued_%d", i)) {
				task.Queue = json.RawMessage(`{"key":"workspace"}`)
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("remedy_%d", i)) {
				task.Start = json.RawMessage(`{"state":"open"}`)
			}
			if placement := rapid.SampledFrom(placements).Draw(rt, fmt.Sprintf("placement_%d", i)); placement != "" {
				task.Placement = json.RawMessage(placement)
			}
			plan.Tasks = append(plan.Tasks, task)
			cardState := rapid.SampledFrom(cardStates).Draw(rt, fmt.Sprintf("cardState_%d", i))
			cardAudience := rapid.SampledFrom(cardAudiences).Draw(rt, fmt.Sprintf("cardAudience_%d", i))
			cardOwnerRequested := rapid.Bool().Draw(rt, fmt.Sprintf("cardOwnerRequested_%d", i))
			switch {
			case kind == feedPlan:
				if rapid.Bool().Draw(rt, fmt.Sprintf("planCard_%d", i)) {
					c := dispatchPlanCard("", planID, i, cardState)
					c.Audience, c.OwnerRequested = cardAudience, cardOwnerRequested
					cards = append(cards, c)
					if rapid.Bool().Draw(rt, fmt.Sprintf("dupPlanCard_%d", i)) {
						dup := dispatchPlanCard("", planID, i, rapid.SampledFrom(cardStates).Draw(rt, fmt.Sprintf("dupState_%d", i)))
						dup.Audience = rapid.SampledFrom(cardAudiences).Draw(rt, fmt.Sprintf("dupAudience_%d", i))
						dup.OwnerRequested = rapid.Bool().Draw(rt, fmt.Sprintf("dupOwner_%d", i))
						cards = append(cards, dup)
					}
				}
			case planLinked:
				c := dispatchPlanCard("", planID, i, cardState)
				c.Audience, c.OwnerRequested = cardAudience, cardOwnerRequested
				if rapid.Bool().Draw(rt, fmt.Sprintf("nilIndex_%d", i)) {
					c.Index = nil
				}
				cards = append(cards, c)
			case i == 0 && rapid.Bool().Draw(rt, "todoCard"):
				cards = append(cards, assistantwire.TaskCard{
					ID: "todo:todo-0", TodoID: "todo-0", State: cardState,
					Audience: cardAudience, OwnerRequested: cardOwnerRequested,
				})
				if rapid.Bool().Draw(rt, "dupTodoCard") {
					cards = append(cards, assistantwire.TaskCard{
						ID: "todo:todo-0:dup", TodoID: "todo-0",
						State:          rapid.SampledFrom(cardStates).Draw(rt, "dupTodoState"),
						Audience:       rapid.SampledFrom(cardAudiences).Draw(rt, "dupTodoAudience"),
						OwnerRequested: rapid.Bool().Draw(rt, "dupTodoOwner"),
					})
				}
			}
		}
		if (kind == feedTask || kind == feedRouted) && planLinked && rapid.Bool().Draw(rt, "strayPlanCard") && len(cards) > 0 {
			cards[len(cards)-1].PlanID = "plan-missing"
		}
		plans := map[string]dispatchTestPlan{}
		if rapid.Bool().Draw(rt, "hasPlan") {
			plans[planID] = plan
		}
		item := card("item-1", kind, "plan-1", at, nil)
		if kind == feedTask || kind == feedRouted {
			item.Ref = rapid.SampledFrom([]string{"todo-0", "todo-0", "todo-0", ""}).Draw(rt, "itemRef")
		}
		if kind == feedRouted {
			switch rapid.IntRange(0, 12).Draw(rt, "routedBody") {
			case 0:
				item.Body = []byte(`{"from":"assistant","text":"Dispatched"}`)
			case 1:
				item.Body = []byte(`{"from":"assistant","text":"Dispatched","still_running":true}`)
			case 2:
				item.Body = []byte(`{"from":"assistant","text":"Dispatched","interrupted":true}`)
			case 3:
				item.Body = []byte(`{"from":"assistant","text":"Dispatched","owner_referenced":true}`)
			case 4:
				item.Body = []byte(`{"from":"assistant","text":"Dispatched","relay":"answer"}`)
			case 5:
				item.Body = []byte(`{"text":"Owner note"}`)
			case 6:
				item.Body = []byte(`{`)
			case 7:
				item.Body = []byte(`{"inbox_item":"inbox-1","todo_forward_status":"forwarded"}`)
			case 8:
				item.Body = []byte(`{"inbox_item":"inbox-1","todo_forward_status":"queued"}`)
			case 9:
				item.Body = []byte(`{"inbox_item":"inbox-1","todo_forward_status":"resumed"}`)
			case 10:
				item.Body = []byte(`{"inbox_item":"inbox-1","todo_forward_status":"failed"}`)
			case 11:
				item.Body = []byte(`{"inbox_item":"inbox-1","todo_forward_status":"fallback"}`)
			case 12:
				item.Body = []byte(`{"inbox_item":"inbox-1","todo_forward_status":"uncertain"}`)
			}
		} else {
			switch rapid.IntRange(0, 3).Draw(rt, "body") {
			case 1:
				item.Body = []byte(`{"owner_referenced":true}`)
			case 2:
				item.Body = []byte(`{"reason":"handover"}`)
			case 3:
				item.Body = []byte(`{`)
			}
		}
		tc := dispatchProjectionCase{name: "rapid", item: item, plans: plans, cards: cards}
		wantClass, wantElig, wantLock := referenceDispatch(tc)
		history := TimelineEntries([]assistantwire.FeedItem{item}, plans, cards)
		live := LiveTimelineEntries(item, plans, cards)
		revCards := make([]assistantwire.TaskCard, len(cards))
		for i := range cards {
			revCards[len(cards)-1-i] = cards[i]
		}
		revHistory := TimelineEntries([]assistantwire.FeedItem{item}, plans, revCards)
		if len(history) != 1 || len(live) != 1 || len(revHistory) != 1 {
			rt.Fatalf("kind %s: history %d live %d rev %d entries, want one each", kind, len(history), len(live), len(revHistory))
		}
		if history[0] != live[0] {
			rt.Fatalf("history %+v differs from live %+v", history[0], live[0])
		}
		if history[0] != revHistory[0] {
			rt.Fatalf("card order affected projection: forward %+v vs reversed %+v", history[0], revHistory[0])
		}
		got := history[0]
		if got.ClassID != wantClass || got.Eligibility != wantElig || got.LockReason != wantLock {
			rt.Fatalf("kind %s item %+v plans %+v cards %+v: got %q/%q/%q, want %q/%q/%q",
				kind, item, plans, cards, got.ClassID, got.Eligibility, got.LockReason, wantClass, wantElig, wantLock)
		}
		if got.Eligibility == timelinewire.TimelineEligibilityMovable &&
			got.ClassID != timelinewire.TimelineEntryClassSettledDispatch &&
			got.ClassID != timelinewire.TimelineEntryClassInboxAutoForward {
			rt.Fatalf("movable entry has class %q, want settled_dispatch or inbox_auto_forward", got.ClassID)
		}
		if got.ClassID == timelinewire.TimelineEntryClassSettledDispatch && got.Eligibility != timelinewire.TimelineEligibilityMovable {
			rt.Fatalf("settled_dispatch entry is not movable: %+v", got)
		}
	})
}
