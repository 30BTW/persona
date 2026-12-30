package taskapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCloseHelpers(t *testing.T) {
	if !RetirementPaneMissing(&rpc.Error{Code: "pane_not_found"}) {
		t.Fatal("coded pane_not_found should match")
	}
	if !RetirementPaneMissing(&rpc.Error{Message: "pane_not_found: gone"}) {
		t.Fatal("legacy uncoded pane_not_found should match")
	}
	if RetirementPaneMissing(errors.New("plain error")) || IsRPCRefusal(errors.New("plain error")) {
		t.Fatal("non-RPC error must not match")
	}
	if !IsRPCRefusal(&rpc.Error{Code: "busy"}) {
		t.Fatal("RPC error should be recognized as refusal")
	}
	if got := RetireOutcomeLog("idle", "m1", "s1", false, true); got == "" {
		t.Fatal("expected closed outcome log")
	}
	if got := RetireOutcomeLog("idle", "m1", "s1", true, false); got == "" {
		t.Fatal("expected stopped outcome log")
	}
	if got := RetireOutcomeLog("idle", "m1", "s1", false, false); got != "" {
		t.Fatalf("unexpected outcome log: %q", got)
	}
	shown, more := BriefCriteriaPreview([]string{"a", "b", "c"}, 2)
	if len(shown) != 2 || more != 1 {
		t.Fatalf("BriefCriteriaPreview = (%v, %d)", shown, more)
	}
	if ReceiptReviewState(true) != "awaiting" || ReceiptReviewState(false) != "checking" {
		t.Fatal("unexpected ReceiptReviewState")
	}
	idx := IndexSessionsByID([]proto.Session{{SessionID: "s1", Title: "one"}})
	if idx["s1"].Title != "one" {
		t.Fatalf("IndexSessionsByID = %+v", idx)
	}
	if line, refusal := TaskCloseErrorLog("idle", "m1", "s1", &rpc.Error{Code: "busy"}, "", false); !refusal || line == "" {
		t.Fatalf("first refusal = (%q, %v)", line, refusal)
	}
	if line, refusal := TaskCloseErrorLog("idle", "m1", "s1", &rpc.Error{Code: "busy"}, (&rpc.Error{Code: "busy"}).Error(), true); !refusal || line != "" {
		t.Fatalf("duplicate refusal should suppress log: (%q, %v)", line, refusal)
	}
	if src := TaskRetiredArchiveSource("todo-1"); src.TodoID != "todo-1" || src.Kind != proto.ArchiveSourceTaskRetired {
		t.Fatalf("TaskRetiredArchiveSource = %+v", src)
	}
	items := []proto.Item{{ID: "i1"}}
	if got := SameSessionItems("m1", "s1", "m1", "s1", items); len(got) != 1 {
		t.Fatalf("SameSessionItems same = %+v", got)
	}
	if got := SameSessionItems("m1", "s1", "m2", "s1", items); got != nil {
		t.Fatalf("SameSessionItems different machine = %+v", got)
	}
	uErr := AgentUnavailable("assistant-tasks.route_offline")
	if !IsAgentUnavailable(uErr) || IsAgentUnavailable(errors.New("plain")) {
		t.Fatalf("IsAgentUnavailable mismatch for %v", uErr)
	}
	t0 := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	ctx := WithTaskDecisionSend(context.Background(), t0)
	if got, ok := TaskDecisionSend(ctx); !ok || !got.Equal(t0) {
		t.Fatalf("TaskDecisionSend = (%v, %v), want (%v, true)", got, ok, t0)
	}
	id := DecisionSendClientMsgID("todo-1", t0, "s1", "yes")
	if !strings.HasPrefix(id, "task-decision:todo-1:") || id != DecisionSendClientMsgID("todo-1", t0, "s1", "yes") {
		t.Fatalf("unexpected DecisionSendClientMsgID: %q", id)
	}
}

func TestAnswerPollBacksOff(t *testing.T) {
	const usual = 3 * time.Minute
	if got := AnswerPoll(time.Minute, usual); got != 5*time.Second {
		t.Fatalf("early poll %s", got)
	}
	if got := AnswerPoll(usual, usual); got != 30*time.Second {
		t.Fatalf("late poll %s", got)
	}
}

func TestClassifyUnsupervisedRecovery(t *testing.T) {
	idle := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusIdle}
	unread := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateUnread, Status: proto.StatusDone}
	working := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateWorking, Status: proto.StatusWorking}

	// Non-reporting task with cleanly stopped agent and confirmed no ledger entry attaches direction lead when leader, else main.
	if mode, sup := ClassifyUnsupervisedRecovery("side1", "side1", false, false, true, false, "main1", 1, []proto.Session{idle}, true, false, false, false, false); mode != UnsupervisedRecoveryAttachSupervisor || sup != "side1" {
		t.Fatalf("promoted direction recovery = (%v, %q), want (AttachSupervisor, side1)", mode, sup)
	}
	if mode, sup := ClassifyUnsupervisedRecovery("side1", "side1", false, false, true, true, "main1", 1, []proto.Session{idle}, true, false, false, false, false); mode != UnsupervisedRecoveryAttachSupervisor || sup != "main1" {
		t.Fatalf("unsupported direction runtime fallback = (%v, %q), want (AttachSupervisor, main1)", mode, sup)
	}
	if mode, sup := ClassifyUnsupervisedRecovery("side1", "", false, false, false, false, "main1", 1, []proto.Session{unread}, true, false, false, false, false); mode != UnsupervisedRecoveryAttachSupervisor || sup != "main1" {
		t.Fatalf("main fallback recovery = (%v, %q), want (AttachSupervisor, main1)", mode, sup)
	}
	// Transient turn-ledger read error (ledgerReadable=false) must never trigger no-entry recovery for either
	// non-reporting or reporting tasks, avoiding ownership changes on already judged/settled tasks.
	if mode, sup := ClassifyUnsupervisedRecovery("side1", "side1", false, false, true, false, "main1", 1, []proto.Session{idle}, false, false, false, false, false); mode != UnsupervisedRecoveryNone || sup != "" {
		t.Fatalf("unreadable ledger non-reporting = (%v, %q), want (None, \"\")", mode, sup)
	}
	if mode, sup := ClassifyUnsupervisedRecovery("lark1", "", false, true, false, false, "main1", 1, []proto.Session{idle}, false, false, false, false, false); mode != UnsupervisedRecoveryNone || sup != "" {
		t.Fatalf("unreadable ledger reporting = (%v, %q), want (None, \"\")", mode, sup)
	}
	// Working agent or missing origin / no active agents must not recover.
	if mode, _ := ClassifyUnsupervisedRecovery("side1", "side1", false, false, true, false, "main1", 1, []proto.Session{working}, true, false, false, false, false); mode != UnsupervisedRecoveryNone {
		t.Fatalf("working agent should not recover: %v", mode)
	}
	if mode, _ := ClassifyUnsupervisedRecovery("", "side1", false, false, true, false, "main1", 1, []proto.Session{idle}, true, false, false, false, false); mode != UnsupervisedRecoveryNone {
		t.Fatalf("manual todo without origin should not recover: %v", mode)
	}
	if mode, _ := ClassifyUnsupervisedRecovery("side1", "side1", false, false, true, false, "main1", 0, nil, true, false, false, false, false); mode != UnsupervisedRecoveryNone {
		t.Fatalf("todo with no active agents should not recover: %v", mode)
	}
	// Legacy unjudged ledger entry still recovers even if agent is unlisted.
	if mode, sup := ClassifyUnsupervisedRecovery("side1", "", false, false, false, false, "main1", 1, nil, true, true, true, false, false); mode != UnsupervisedRecoveryAttachSupervisor || sup != "main1" {
		t.Fatalf("legacy unjudged ledger recovery = (%v, %q), want (AttachSupervisor, main1)", mode, sup)
	}
	// Reporting conversation recovers unsettled ledger OR cleanly stopped missed turn without attaching a supervisor.
	if mode, sup := ClassifyUnsupervisedRecovery("lark1", "", false, true, false, false, "main1", 1, []proto.Session{idle}, true, false, false, false, false); mode != UnsupervisedRecoveryReporting || sup != "" {
		t.Fatalf("reporting missed turn recovery = (%v, %q), want (Reporting, \"\")", mode, sup)
	}
	if mode, _ := ClassifyUnsupervisedRecovery("lark1", "", false, true, false, false, "main1", 1, []proto.Session{working}, true, true, true, false, false); mode != UnsupervisedRecoveryReporting {
		t.Fatalf("reporting unsettled ledger = %v, want Reporting", mode)
	}
	if mode, _ := ClassifyUnsupervisedRecovery("lark1", "", false, true, false, false, "main1", 1, []proto.Session{idle}, true, true, true, true, true); mode != UnsupervisedRecoveryNone {
		t.Fatalf("reporting settled ledger = %v, want None", mode)
	}
}

func TestRecoverUnsupervisedTaskSkipsWhenLedgerUnreadable(t *testing.T) {
	idle := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusIdle}
	fetched, watched, attached := false, false, false
	RecoverUnsupervisedTask(
		context.Background(), "side1", "side1", false, false, true, false, "main1", 1,
		func() []proto.Session { fetched = true; return []proto.Session{idle} },
		false, false, false, false, false,
		func([]proto.Session) { watched = true },
		func(string, []proto.Session) { attached = true },
	)
	if fetched || watched || attached {
		t.Fatalf("unreadable ledger should short-circuit: fetched=%v watched=%v attached=%v", fetched, watched, attached)
	}

	// Once readable with no entry, recovery proceeds normally.
	var gotSup string
	RecoverUnsupervisedTask(
		context.Background(), "side1", "side1", false, false, true, false, "main1", 1,
		func() []proto.Session { fetched = true; return []proto.Session{idle} },
		true, false, false, false, false,
		func([]proto.Session) { watched = true },
		func(sup string, _ []proto.Session) { attached = true; gotSup = sup },
	)
	if !fetched || watched || !attached || gotSup != "side1" {
		t.Fatalf("readable no-entry recovery: fetched=%v watched=%v attached=%v sup=%q", fetched, watched, attached, gotSup)
	}
}

func TestShouldSuperviseClaimedDirectionTask(t *testing.T) {
	if !ShouldSuperviseClaimedDirectionTask(false, false, false, true, false, false) {
		t.Fatal("open unsupervised task with active agent should be supervised on direction claim")
	}
	if ShouldSuperviseClaimedDirectionTask(false, false, false, false, false, false) {
		t.Fatal("plain checklist task without active agents must stay unsupervised")
	}
	if ShouldSuperviseClaimedDirectionTask(true, false, false, true, false, false) {
		t.Fatal("already supervised task must not be overwritten")
	}
	if ShouldSuperviseClaimedDirectionTask(false, false, false, true, true, false) {
		t.Fatal("active reporting conversation task must preserve quiet topology")
	}
	if ShouldSuperviseClaimedDirectionTask(false, false, false, true, false, true) {
		t.Fatal("unsupported direction runtime must not attach supervision")
	}
}

func TestQuietNoticeTarget(t *testing.T) {
	if m, to, rep, ok := QuietNoticeTarget("lark1", "box", true, false, "srv", "main1"); !ok || !rep || m != "box" || to != "lark1" {
		t.Fatalf("reporting target = (%q, %q, %v, %v)", m, to, rep, ok)
	}
	if _, _, _, ok := QuietNoticeTarget("lark1", "box", true, true, "srv", "main1"); ok {
		t.Fatal("stopped reporter must drop notice")
	}
	if m, to, rep, ok := QuietNoticeTarget("side1", "", false, false, "srv", "main1"); !ok || rep || m != "srv" || to != "main1" {
		t.Fatalf("main target = (%q, %q, %v, %v)", m, to, rep, ok)
	}
	if _, _, _, ok := QuietNoticeTarget("side1", "", false, false, "", ""); ok {
		t.Fatal("missing main must return ok=false")
	}
}

func TestQuietTimerAndQueueHelpers(t *testing.T) {
	if got := AppendUniqueString(AppendUniqueString(nil, "a"), "a"); len(got) != 1 || got[0] != "a" {
		t.Fatalf("AppendUniqueString = %v", got)
	}
	if got := AppendUniqueString([]string{"a"}, ""); len(got) != 1 {
		t.Fatalf("AppendUniqueString empty = %v", got)
	}

	var timers map[string]*time.Timer
	adds, dones := 0, 0
	ReplaceTimer(&timers, "t1", time.Hour, func() { adds++ }, func() { dones++ }, func() {})
	ReplaceTimer(&timers, "t1", time.Hour, func() { adds++ }, func() { dones++ }, func() {})
	if adds != 2 || dones != 1 {
		t.Fatalf("ReplaceTimer accounting = (adds=%d, dones=%d), want (2, 1)", adds, dones)
	}
	pending := map[string]string{"t1": "done"}
	drained := DrainPendingMap(&pending, timers, func() { dones++ })
	if len(drained) != 1 || drained["t1"] != "done" || len(pending) != 0 || len(timers) != 0 || dones != 2 {
		t.Fatalf("DrainPendingMap = (drained=%v, pending=%v, timers=%d, dones=%d)", drained, pending, len(timers), dones)
	}

	if got := CountActiveItems([]int{1, 2, 3, 4}, func(v int) bool { return v%2 == 0 }); got != 2 {
		t.Fatalf("CountActiveItems = %d, want 2", got)
	}
	if got := MarshalOptionalJSON[string](nil); got != nil {
		t.Fatalf("MarshalOptionalJSON(nil) = %q, want nil", got)
	}
	sample := "ok"
	if got := string(MarshalOptionalJSON(&sample)); got != `"ok"` {
		t.Fatalf("MarshalOptionalJSON(&sample) = %q, want \"ok\"", got)
	}

	idle := proto.Session{MachineID: "box", SessionID: "s1", State: proto.StateIdle, Status: proto.StatusIdle}
	var watchedRep, attachedSup string
	RecoverUnsupervisedTask(t.Context(), "lark1", "", false, true, false, false, "main1", 1,
		func() []proto.Session { return []proto.Session{idle} }, true, false, false, false, false,
		func([]proto.Session) { watchedRep = "lark1" },
		func(sup string, _ []proto.Session) { attachedSup = sup })
	if watchedRep != "lark1" || attachedSup != "" {
		t.Fatalf("reporting RecoverUnsupervisedTask = (rep=%q, sup=%q)", watchedRep, attachedSup)
	}
	RecoverUnsupervisedTask(t.Context(), "side1", "side1", false, false, true, false, "main1", 1,
		func() []proto.Session { return []proto.Session{idle} }, true, false, false, false, false,
		func([]proto.Session) { watchedRep = "unexpected" },
		func(sup string, _ []proto.Session) { attachedSup = sup })
	if attachedSup != "side1" {
		t.Fatalf("direction RecoverUnsupervisedTask supervisor = %q, want side1", attachedSup)
	}
}
