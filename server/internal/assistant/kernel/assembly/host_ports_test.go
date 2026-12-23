package assembly

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// The models reach these methods through optional Host assertions rather than the required models.Host interface.
// Drive the real assembly adapter through each assertion so a future port deletion cannot silently disable them.
func TestModelsHostOptionalPorts(t *testing.T) {
	ctx := t.Context()
	controller := &workflowbudget.Controller{}
	var changed string
	var visitorMachine, visitorSession string
	var allowedPurpose string
	var resumed assistantwire.WorkflowID
	h := modelsHost{modelsPorts: modelsPorts{
		ModelPickChanged: func(_ context.Context, sid string) { changed = sid },
		IsVisitorConversation: func(_ context.Context, machine, sid string) bool {
			visitorMachine, visitorSession = machine, sid
			return true
		},
		ModelPurposeAllowed: func(_ context.Context, purpose string) bool {
			allowedPurpose = purpose
			return false
		},
		WorkflowBudgetController: func() *workflowbudget.Controller { return controller },
		OnWorkflowBudgetResumed: func(_ context.Context, wf assistantwire.WorkflowID) {
			resumed = wf
		},
		IsDirectionLead: func(_ context.Context, sid string) bool { return sid == "lead-1" },
		DirectionLeads:  func(context.Context) []string { return []string{"lead-1"} },
		SwitchAllConversation: func(_ context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
			return sid, assistantwire.ModelConversationRoleSupervisor, "code"
		},
		FollowAcrossAgents: func(context.Context) bool { return true },
	}}

	anyHost := any(h)
	anyHost.(interface{ ModelPickChanged(context.Context, string) }).ModelPickChanged(ctx, "side-1")
	if changed != "side-1" {
		t.Fatalf("ModelPickChanged saw %q, want side-1", changed)
	}
	visitor := anyHost.(interface {
		IsVisitorConversation(context.Context, string, string) bool
	})
	if !visitor.IsVisitorConversation(ctx, "machine-1", "side-1") || visitorMachine != "machine-1" || visitorSession != "side-1" {
		t.Fatalf("IsVisitorConversation did not delegate: %q/%q", visitorMachine, visitorSession)
	}
	purposeGate := anyHost.(interface {
		ModelPurposeAllowed(context.Context, string) bool
	})
	if purposeGate.ModelPurposeAllowed(ctx, "review") || allowedPurpose != "review" {
		t.Fatalf("ModelPurposeAllowed saw %q, want review and false", allowedPurpose)
	}
	budget := anyHost.(interface {
		WorkflowBudgetController() *workflowbudget.Controller
		OnWorkflowBudgetResumed(context.Context, assistantwire.WorkflowID)
	})
	if budget.WorkflowBudgetController() != controller {
		t.Fatal("WorkflowBudgetController did not return the port's controller")
	}
	budget.OnWorkflowBudgetResumed(ctx, assistantwire.WorkflowID("wf-1"))
	if resumed != assistantwire.WorkflowID("wf-1") {
		t.Fatalf("OnWorkflowBudgetResumed saw %q, want wf-1", resumed)
	}

	lead := anyHost.(models.DirectionLeadHost)
	if !lead.IsDirectionLead(ctx, "lead-1") || lead.IsDirectionLead(ctx, "side-1") {
		t.Fatal("IsDirectionLead did not delegate")
	}
	leads := anyHost.(models.DirectionLeadsHost)
	if got := leads.DirectionLeads(ctx); len(got) != 1 || got[0] != "lead-1" {
		t.Fatalf("DirectionLeads = %v, want [lead-1]", got)
	}
	switchAll := anyHost.(models.SwitchAllConversationHost)
	title, role, purpose := switchAll.SwitchAllConversation(ctx, "machine-1", "lead-1")
	if title != "lead-1" || role != assistantwire.ModelConversationRoleSupervisor || purpose != "code" {
		t.Fatalf("SwitchAllConversation = %q, %q, %q", title, role, purpose)
	}
	follow := anyHost.(models.FollowAcrossAgentsHost)
	if !follow.FollowAcrossAgents(ctx) {
		t.Fatal("FollowAcrossAgents did not delegate")
	}
}

// The page tool and the dashboard pause/resume action reach these through optional assertions rather than the
// required views.Host interface. Drive the real assembly adapter through both so a future port deletion cannot
// silently disable them.
func TestViewsHostOptionalPorts(t *testing.T) {
	ctx := t.Context()
	var scopeMachine, scopeSession string
	var accessChanged bool
	h := viewsHost{viewsPorts: viewsPorts{
		StartingPageScope: func(_ context.Context, machine, session string) (outward, routine, starting bool) {
			scopeMachine, scopeSession = machine, session
			return true, true, true
		},
		PageRoutineAccessChanged: func(context.Context) { accessChanged = true },
	}}

	scope := any(h).(interface {
		StartingPageScope(context.Context, string, string) (bool, bool, bool)
	})
	outward, routine, starting := scope.StartingPageScope(ctx, "machine-1", "session-1")
	if !outward || !routine || !starting || scopeMachine != "machine-1" || scopeSession != "session-1" {
		t.Fatalf("StartingPageScope did not delegate: %v/%v/%v, %q/%q", outward, routine, starting, scopeMachine, scopeSession)
	}
	any(h).(interface {
		PageRoutineAccessChanged(context.Context)
	}).PageRoutineAccessChanged(ctx)
	if !accessChanged {
		t.Fatal("PageRoutineAccessChanged did not delegate")
	}
}

// AfterHistorySync is an optional assertion in both durable-history sync paths. The assembly Host must keep it.
func TestDurableHistoryHostAfterHistorySyncPort(t *testing.T) {
	ctx := t.Context()
	var gotMachine, gotSession string
	h := durableHistoryHost{durableHistoryPorts: durableHistoryPorts{
		AfterHistorySync: func(_ context.Context, _ durablehistory.PageStore, machine string, c proto.Session) {
			gotMachine, gotSession = machine, c.SessionID
		},
	}}
	hook := any(h).(interface {
		AfterHistorySync(context.Context, durablehistory.PageStore, string, proto.Session)
	})
	hook.AfterHistorySync(ctx, nil, "machine-1", proto.Session{SessionID: "side-1"})
	if gotMachine != "machine-1" || gotSession != "side-1" {
		t.Fatalf("AfterHistorySync saw %q/%q, want machine-1/side-1", gotMachine, gotSession)
	}
}

// The A2A engine reaches the launch-budget, stop-loss and content-taint capabilities through optional assertions on
// its Deps. Drive the real assembly adapter through all four methods so a future port deletion cannot silently
// disable them.
func TestA2AHopHostOptionalPorts(t *testing.T) {
	ctx := t.Context()
	from := a2ahop.Ref{Machine: "machine-1", Session: "session-1"}
	to := a2ahop.Ref{Machine: "machine-2", Session: "session-2"}
	var budgetTask string
	var stopLossFrom, stopLossTo a2ahop.Ref
	var launcher, model string
	var propagateFrom a2ahop.Ref
	var propagateText string
	var sessionScoped bool
	var recordMachine, recordSession string
	var recordedTaint *proto.ContentTaint
	wantTaint := &proto.ContentTaint{Origin: "origin-1"}
	h := a2aHopHost{a2aHopPorts: a2aHopPorts{
		AdmitA2ALaunchBudget: func(_ context.Context, got a2ahop.Ref, taskID string) error {
			if got != from {
				t.Fatalf("AdmitA2ALaunchBudget from = %+v, want %+v", got, from)
			}
			budgetTask = taskID
			return nil
		},
		AdmitA2AStopLoss: func(_ context.Context, from, to a2ahop.Ref, gotLauncher, gotModel string) error {
			stopLossFrom, stopLossTo = from, to
			launcher, model = gotLauncher, gotModel
			return nil
		},
		PropagateA2ATaint: func(_ context.Context, got a2ahop.Ref, extra *proto.ContentTaint, text string, gotScoped bool) *proto.ContentTaint {
			propagateFrom, propagateText, sessionScoped = got, text, gotScoped
			return wantTaint
		},
		RecordSessionContentTaint: func(machine, session string, ct *proto.ContentTaint) {
			recordMachine, recordSession, recordedTaint = machine, session, ct
		},
	}}
	anyHost := any(h)
	anyHost.(interface {
		AdmitA2ALaunchBudget(context.Context, a2ahop.Ref, string) error
	}).AdmitA2ALaunchBudget(ctx, from, "task-1")
	if budgetTask != "task-1" {
		t.Fatalf("AdmitA2ALaunchBudget task = %q, want task-1", budgetTask)
	}
	anyHost.(interface {
		AdmitA2AStopLoss(context.Context, a2ahop.Ref, a2ahop.Ref, string, string) error
	}).AdmitA2AStopLoss(ctx, from, to, "launcher-1", "model-1")
	if stopLossFrom != from || stopLossTo != to || launcher != "launcher-1" || model != "model-1" {
		t.Fatalf("AdmitA2AStopLoss did not delegate: %+v %+v %q %q", stopLossFrom, stopLossTo, launcher, model)
	}
	gotTaint := anyHost.(interface {
		PropagateA2ATaint(context.Context, a2ahop.Ref, *proto.ContentTaint, string, bool) *proto.ContentTaint
	}).PropagateA2ATaint(ctx, from, nil, "untrusted", true)
	if gotTaint != wantTaint || propagateFrom != from || propagateText != "untrusted" || !sessionScoped {
		t.Fatalf("PropagateA2ATaint did not delegate: taint=%p from=%+v text=%q scoped=%v",
			gotTaint, propagateFrom, propagateText, sessionScoped)
	}
	anyHost.(interface {
		RecordSessionContentTaint(string, string, *proto.ContentTaint)
	}).RecordSessionContentTaint("machine-1", "session-1", wantTaint)
	if recordMachine != "machine-1" || recordSession != "session-1" || recordedTaint != wantTaint {
		t.Fatalf("RecordSessionContentTaint did not delegate: %q/%q %p", recordMachine, recordSession, recordedTaint)
	}
}
