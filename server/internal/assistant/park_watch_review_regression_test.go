//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
	"time"
)

func TestParkWatchReviewPersistsBeforeSuccess(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "box" })
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = task.ID
	e := a["evidence"].(map[string]any)
	e["kind"] = "watch"
	delete(e, "url")
	e["watch"] = map[string]any{"machine": "box", "command": "gh run list", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	raw, _ := json.Marshal(a)
	reply, err := s.toolTaskReview(t.Context(), "conv1", raw)
	if err != nil {
		t.Fatal(err)
	}
	got := todoNow(s, task.ID)
	if p := got.Supervision.parking(); p == nil || p.Evidence == nil || p.Evidence.Watch == nil {
		t.Fatalf("success without watch: %s; supervision=%+v", reply, got.Supervision)
	}
}

func TestParkWatchSurvivesAgentReply(t *testing.T) {
	for _, event := range []string{"working", "native loop reply", "judged done", "stale judged done"} {
		t.Run(event, func(t *testing.T) {
			s, _, task := newSupervisedService(t)
			holdDigest(s)
			before := task
			now := time.Now().UTC()
			_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
				v.State = reviewParked
				v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed"}}})
				return true
			})
			if err != nil {
				t.Fatal(err)
			}
			task = todoNow(s, task.ID)
			switch event {
			case "working":
				s.supervisedWorking(t.Context(), task)
			case "native loop reply":
				s.finishNativeLoopPark(t.Context(), task, now.Add(time.Second))
			case "judged done":
				s.superviseJudged(t.Context(), task, now.Add(time.Second), taskDoneCheck{Verdict: verdictDone, Reason: "Reported status"}, nil)
			case "stale judged done":
				s.superviseJudged(t.Context(), before, now.Add(-time.Second), taskDoneCheck{Verdict: verdictDone, Reason: "Reported status"}, nil)
			}
			got := todoNow(s, task.ID)
			if p := got.Supervision.parking(); p == nil || !p.At.Equal(now) {
				t.Fatalf("%s ended watch: %+v", event, got.Supervision)
			}
			if got.DoneAt != nil {
				t.Fatal("reply completed task")
			}
		})
	}
}

func TestParkWatchAutoApproveAdmitsRestoredExecutionWithoutGrant(t *testing.T) {
	st := &parkWatchPermissionStore{parkWatchTestStore: &parkWatchTestStore{memStore: &memStore{}}}
	d := &parkWatchReplyDevices{fleetDevs: newFleetDevs(), hash: strings.Repeat("a", 64)}
	s, _ := newQuietServiceWithOpts(t, st, heldSuperviseTimings(), Options{Devices: d})
	on := true
	setSettings(t, s, func(v *Settings) { v.ParkWatchAutoApprove = &on })
	now := time.Now().UTC()
	task := Todo{
		ID: "todo_watch_auto_approve_restored", Title: "Watch restored command", Origin: "conv1", CreatedAt: now, UpdatedAt: now,
		Agents:      []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app"}},
		Supervision: &Supervision{Supervisor: "conv1", DoneWhen: []string{"Build completes"}, ExpectMinutes: 30},
	}
	putTodo(s, task)
	spec := &parkWatch{Machine: "box", Command: "custom-cli jobs get 42", Trigger: "changed", Interval: 60, Timeout: 10}
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	s.checkParkWatch(t.Context(), st, row, now)
	if d.calls != 1 {
		t.Fatalf("node calls = %d, want the restored high-risk watch to execute", d.calls)
	}
	if len(st.granted) != 0 {
		t.Fatal("automatic execution wrote an exact-command approval")
	}
}

type parkWatchReplyDevices struct {
	*fleetDevs
	hash  string
	calls int
}

func (d *parkWatchReplyDevices) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.ParkWatch
}
func (d *parkWatchReplyDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != proto.MethodWatchCheck {
		return d.fleetDevs.CallNode(ctx, id, method, params)
	}
	d.calls++
	return json.Marshal(proto.RoutineCheckResult{OutputHash: d.hash})
}

func TestParkWatchChangedStillWakesAfterAgentReply(t *testing.T) {
	st := &parkWatchTestStore{memStore: &memStore{}}
	d := &parkWatchReplyDevices{fleetDevs: newFleetDevs(), hash: strings.Repeat("a", 64)}
	s, _ := newQuietServiceWithOpts(t, st, heldSuperviseTimings(), Options{Devices: d})
	now := time.Now().UTC()
	task := Todo{
		ID:        "todo_watch_reply",
		Title:     "Watch build status",
		Origin:    "conv1",
		CreatedAt: now,
		UpdatedAt: now,
		Agents:    []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/code/app"}},
		Supervision: &Supervision{
			Supervisor:    "conv1",
			DoneWhen:      []string{"Build completes"},
			ExpectMinutes: 30,
		},
	}
	putTodo(s, task)
	spec := &parkWatch{Machine: "box", Command: "gh run list", Trigger: "changed", Interval: 60, Timeout: 10}
	_, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
		v.State = reviewParked
		v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(time.Hour), Evidence: &ParkEvidence{Kind: "watch", Watch: spec}})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	condition, _ := json.Marshal(spec)
	row := db.ParkWatchRow{TodoID: task.ID, ParkAt: now, Condition: condition, Observation: json.RawMessage(`{}`), Until: now.Add(time.Hour)}
	s.checkParkWatch(t.Context(), st, row, now)
	if d.calls != 1 || todoNow(s, task.ID).Supervision.parking() == nil {
		t.Fatal("first observation failed to preserve parked baseline")
	}
	s.supervisedWorking(t.Context(), todoNow(s, task.ID))
	s.superviseJudged(t.Context(), todoNow(s, task.ID), now, taskDoneCheck{Verdict: verdictDone, Reason: "Status reply"}, nil)
	row = st.row
	d.hash = strings.Repeat("b", 64)
	s.checkParkWatch(t.Context(), st, row, now.Add(time.Minute))
	got := todoNow(s, task.ID)
	if d.calls != 2 || got.Supervision.State != reviewPending || got.DoneAt != nil || st.row.WakeKey == "" {
		t.Fatalf("changed result lost after reply: calls=%d state=%s row=%+v", d.calls, got.Supervision.State, st.row)
	}
}

func TestParkWatchUnapprovedAdmissionDoesNotClaimSuccess(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchTestStore{memStore: &memStore{}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "box" })
	a := parkEvidenceArgs("external_event")
	a["todo_id"] = task.ID
	e := a["evidence"].(map[string]any)
	e["kind"] = "watch"
	delete(e, "url")
	e["watch"] = map[string]any{"machine": "box", "command": "custom-cli get jobs", "trigger": "changed", "interval_s": 60, "timeout_s": 10}
	raw, _ := json.Marshal(a)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	reply, err := s.toolTaskReview(ctx, "conv1", raw)
	if err == nil || !strings.Contains(err.Error(), "pending approval") || !strings.Contains(err.Error(), "not parked") || strings.Contains(reply, "is parked") {
		t.Fatalf("unapproved admission claimed success: %q %v", reply, err)
	}
	if todoNow(s, task.ID).Supervision.parking() != nil {
		t.Fatal("unapproved watch persisted")
	}
}

func TestParkWatchAutoApproveSettingToolAndView(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t, newFakeHub().withMachine())
	tool := func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "conv1"})
		return r.Content[0].Text, r.IsError
	}
	if got, isErr := tool(`{"action":"get","key":"assistant.park_watch_auto_approve"}`); isErr || got != "false" {
		t.Fatalf("default readback: %q error=%v", got, isErr)
	}
	go func() {
		q, ok := awaitCard(s)
		if !ok {
			return
		}
		allowed := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
			t.Errorf("approve setting: %v", err)
		}
	}()
	if out, isErr := tool(`{"action":"set","key":"assistant.park_watch_auto_approve","value":true}`); isErr || !strings.Contains(out, "true") {
		t.Fatalf("approved setting: %q error=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.park_watch_auto_approve"}`); got != "true" {
		t.Fatalf("persisted readback = %q, want true", got)
	}
	rec := placeDo(s, "", "GET", "/api/v1/assistant", "")
	var view map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &view) != nil || view["park_watch_auto_approve"] != true {
		t.Fatalf("API view: %d %s", rec.Code, rec.Body.String())
	}
}

type parkWatchPermissionStore struct {
	*parkWatchTestStore
	granted map[string]bool
}

func (st *parkWatchPermissionStore) ApproveParkWatch(_ context.Context, machine, command, _ string, _ time.Time) error {
	if st.granted == nil {
		st.granted = map[string]bool{}
	}
	st.granted[machine+"\n"+command] = true
	return nil
}
func (st *parkWatchPermissionStore) ParkWatchApproved(_ context.Context, machine, command string) (bool, error) {
	return st.granted[machine+"\n"+command], nil
}

func TestParkWatchAutoApproveSetting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		on        bool
		command   string
		wantError string
		wantCards int
	}{
		{name: "off keeps a high risk command at the approval card", command: "custom-cli get jobs", wantError: "pending approval", wantCards: 1},
		{name: "on admits a high risk command without a card", on: true, command: "custom-cli get jobs", wantCards: 0},
		{name: "on still refuses a forbidden credential read", on: true, command: "cat .persona/hub.json", wantError: "forbidden", wantCards: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, task := newSupervisedService(t)
			holdDigest(s)
			st := &parkWatchPermissionStore{parkWatchTestStore: &parkWatchTestStore{memStore: &memStore{}}}
			s.setStore(func() Store { return st })
			setSettings(t, s, func(v *Settings) {
				v.Main = "conv1"
				v.MainMachineID = "supervisor-box"
				v.ParkWatchAutoApprove = &tc.on
			})
			w := &parkWatch{Machine: "execution-box", Command: tc.command, Trigger: "changed"}
			err := s.approveParkWatch(t.Context(), parkWatchAsk{Todo: task, Session: "conv1"}, w)
			if tc.wantError == "" && err != nil {
				t.Fatalf("automatic admission failed: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantError)
			}
			if got := len(s.askLaters.list); got != tc.wantCards {
				t.Fatalf("approval cards = %d, want %d", got, tc.wantCards)
			}
			if len(st.granted) != 0 {
				t.Fatal("the setting wrote an exact-command approval grant")
			}
		})
	}
}

func TestParkWatchPendingApprovalRoutesToReviewerAndRequiresRetry(t *testing.T) {
	s, _, task := newSupervisedService(t)
	holdDigest(s)
	st := &parkWatchPermissionStore{parkWatchTestStore: &parkWatchTestStore{memStore: &memStore{}}}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "supervisor-box" })
	w := &parkWatch{Machine: "execution-box", Command: "kubectl get jobs", Trigger: "changed"}
	for i := 0; i < 2; i++ {
		err := s.approveParkWatch(t.Context(), parkWatchAsk{Todo: task, Session: "conv1"}, w)
		if err == nil || !strings.Contains(err.Error(), "pending approval") || !strings.Contains(err.Error(), "not parked") {
			t.Fatalf("pending receipt: %v", err)
		}
	}
	if len(s.askLaters.list) != 1 {
		t.Fatalf("duplicate approval cards: %d", len(s.askLaters.list))
	}
	ix := s.askLaters.list[0].Interaction
	in, reviewed := parkWatchReviewInput(ix)
	if ix.SessionID != "conv1" || ix.MachineID != "supervisor-box" || !ix.Resumable || questionOwnerSource(ix) != "" ||
		!reviewed || in.Reviewer == "conv1" || in.Requester != "conv1" || in.Scope != parkWatchScopeReviewer {
		t.Fatalf("approval not raised for an independent reviewer on the asker's computer: %+v", ix)
	}
	if err := s.recordParkWatchPermission(t.Context(), ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	if len(st.granted) != 0 {
		t.Fatal("unanswered card granted approval")
	}
	allow := false
	for _, r := range []proto.Resolution{{Allow: &allow}, {Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}} {
		if err := s.recordParkWatchPermission(t.Context(), ix, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.granted) != 0 {
		t.Fatal("denied card granted approval")
	}
	allow = true
	for _, r := range []proto.Resolution{{Allow: &allow, Late: true}, {Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Late: true}} {
		if err := s.recordParkWatchPermission(t.Context(), ix, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.granted) != 0 {
		t.Fatal("expired card granted approval")
	}
	// The reviewer's allow covers only a read-only query on a card whose reviewer is not its asker.
	for _, mutate := range []func(*parkWatchPermission){
		func(p *parkWatchPermission) { p.Scope = parkWatchScopeOwner },
		func(p *parkWatchPermission) { p.Reviewer = p.Requester },
		func(p *parkWatchPermission) { p.Requester = "someone-else" },
	} {
		other, bound := ix, in
		mutate(&bound)
		other.ToolInput, _ = json.Marshal(bound)
		if err := s.recordParkWatchPermission(t.Context(), other, proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant}); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.granted) != 0 {
		t.Fatal("assistant substituted for the owner outside a reviewer's read-only scope")
	}
	restored, _ := newQuietServiceOn(t, st)
	holdDigest(restored)
	restored.loadAskLater(t.Context())
	cards := restored.pendingQuestions()
	if len(cards) != 1 || cards[0].ID != ix.ID || cards[0].SessionID != "conv1" || cards[0].MachineID != "supervisor-box" {
		t.Fatalf("pending card lost on restore: %+v", cards)
	}
	s.questions.mu.Lock()
	q := s.questions.m[ix.ID]
	s.questions.mu.Unlock()
	if err := s.askLaterEnded(t.Context(), q, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	if len(st.granted) != 1 {
		t.Fatal("permission lifecycle did not persist owner approval")
	}
	if todoNow(s, task.ID).Supervision.parking() != nil {
		t.Fatal("approval silently parked a task")
	}
	if err := s.approveParkWatch(t.Context(), parkWatchAsk{Todo: task, Session: "conv1"}, w); err != nil {
		t.Fatalf("approved retry: %v", err)
	}
	changed := *w
	changed.Command += " --other"
	if yes, _ := st.ParkWatchApproved(t.Context(), changed.Machine, changed.Command); yes {
		t.Fatal("approval matched changed arguments")
	}
	changed = *w
	changed.Machine = "other-box"
	if yes, _ := st.ParkWatchApproved(t.Context(), changed.Machine, changed.Command); yes {
		t.Fatal("approval matched another computer")
	}
}
