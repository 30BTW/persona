//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func criterionActionRequest(s *Service, id, criterion, revision, action, reason, role string) *httptest.ResponseRecorder {
	data, _ := json.Marshal(map[string]string{"criterion": criterion, "revision": revision, "action": action, "reason": reason})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/criteria/review", strings.NewReader(string(data)))
	if role != "" {
		r.Header.Set(RoleHeader, role)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func seedCriterionEvidence(t *testing.T, s *Service, task Todo) Todo {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.applyChecks(completeReviewChecks(task), at, "supervisor:conv1")
		v.Criteria[0].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/12", HeadOid: "old-head"}}
		v.Criteria[1].Artifacts = []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "build-1"}}
		for i := range v.Criteria {
			v.Criteria[i].EvidenceAt = &at
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	return formatTodo(todoNow(s, task.ID))
}

func TestCriterionRevisionExpiresOnlyChangedEvidence(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	old := task.Supervision.Criteria[0].Review.Revision
	s.observeCriterionPR(context.Background(), task.ID, TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()})
	changed := formatTodo(todoNow(s, task.ID))
	if !changed.Supervision.Criteria[0].Artifacts[0].Stale || changed.Supervision.Criteria[1].Artifacts[0].Stale {
		t.Fatal("expiry crossed criterion scope")
	}
	if changed.Supervision.Criteria[0].Artifacts[0].HeadOid != "old-head" {
		t.Fatal("observation rewrote checked head")
	}
	if w := criterionActionRequest(s, task.ID, task.Supervision.Criteria[0].Criterion, old, "pass", "", ""); w.Code != http.StatusConflict {
		t.Fatalf("old action accepted: %d %s", w.Code, w.Body.String())
	}
	entry := changed.Supervision.Criteria[0]
	if w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "pass", "", ""); w.Code != http.StatusOK {
		t.Fatalf("fresh review: %d %s", w.Code, w.Body.String())
	}
	got := todoNow(s, task.ID).Supervision.Criteria[0]
	if got.By != "user" || got.Artifacts[0].HeadOid != "new-head" || got.Artifacts[0].Stale {
		t.Fatalf("fresh proof not recorded: %+v", got)
	}
	s.observeCriterionBuild(context.Background(), "build-2", time.Now().UTC())
	got = formatTodo(todoNow(s, task.ID)).Supervision.Criteria[1]
	if got.Artifacts[0].Stale || got.Artifacts[0].Build != "build-1" || got.Artifacts[0].CurrentBuild != "build-2" {
		t.Fatalf("build identity alone invalidated proof: %+v", got)
	}
}

func TestCriterionReturnPreservesOtherResultsAndDecision(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusIdle, "", 0)
	task = seedCriterionEvidence(t, s, task)
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *Supervision) bool {
		v.State = reviewNeedsUser
		v.Reviews = append(v.Reviews, TaskReview{At: time.Now().UTC(), Verdict: reviewNeedsUser, Note: "Owner decision still pending"})
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	task = formatTodo(todoNow(s, task.ID))
	entry := task.Supervision.Criteria[0]
	other := task.Supervision.Criteria[1]
	w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "Please fix the preview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("return: %d %s", w.Code, w.Body.String())
	}
	got := todoNow(s, task.ID)
	if got.Supervision.State != reviewNeedsUser || got.DoneAt != nil || got.Supervision.Criteria[1].Evidence != other.Evidence || got.Supervision.Criteria[1].State != other.State {
		t.Fatal("return changed another result or pending decision")
	}
	if got.Supervision.Criteria[0].State != "not_met" || !got.Supervision.Criteria[0].ReturnPending || got.Supervision.Criteria[0].Evidence != entry.Evidence || got.Supervision.Criteria[0].ReturnReason != "Please fix the preview" {
		t.Fatal("return was not recorded")
	}
	sentMessages := sentToAgent(f)
	if len(sentMessages) != 1 {
		t.Fatalf("expected one scoped send, got %d: %s", len(sentMessages), w.Body.String())
	}
	sent := sentMessages[0]
	if !strings.Contains(sent, entry.Criterion) || strings.Contains(sent, other.Criterion) || !strings.Contains(sent, "Please fix the preview") {
		t.Fatalf("rework exceeded scope: %s", sent)
	}

	scoped := got.Supervision.clone()
	scoped.applyChecks([]ReviewCheck{{Criterion: entry.Criterion, Met: true, Evidence: "fixed"}, {Criterion: other.Criterion, Met: false, Evidence: "overwrite unrelated result"}}, time.Now(), "supervisor:conv1")
	if scoped.Criteria[1].State != other.State || scoped.Criteria[1].Evidence != other.Evidence || !scoped.Criteria[0].ReturnPending {
		t.Fatal("supervisor overwrote another result or cleared owner scope")
	}
	reports := []criterionReport{{Number: 2, State: "met", Evidence: "overwrite unrelated result"}}
	if err := s.recordCriterionReports(context.Background(), got, "box", "s1", reports, time.Now()); err == nil {
		t.Fatal("Agent could overwrite unrelated evidence during scoped rework")
	}
	if w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "Please fix the preview", ""); w.Code != http.StatusConflict {
		t.Fatalf("duplicate return: %d", w.Code)
	}
}

func TestCriterionReviewRequiresReasonAndFullRole(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	entry := task.Supervision.Criteria[0]
	for _, role := range []string{"readonly", "extension"} {
		if w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "pass", "", role); w.Code != http.StatusForbidden {
			t.Fatalf("role %s: %d", role, w.Code)
		}
	}
	if w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "  ", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("empty reason accepted: %d", w.Code)
	}
}

func TestCriterionReworkLanguageGolden(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			golden(t, "criterion_rework."+lang, prompts.RenderCriterionRework("Preview works", "Fix the missing image", lang))
		})
	}
}

func TestCriterionReviewProjectionIsNotStored(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	aligned := db.AlignTodoCriteria(task.Supervision.DoneWhen, task.Supervision.Criteria)
	if aligned[0].Review != nil {
		t.Fatal("read-only action capability was retained by storage")
	}
}

func TestCriterionReturnDeliveryFailureIsRecorded(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusIdle, "", 0)
	task = seedCriterionEvidence(t, s, task)
	entry := task.Supervision.Criteria[0]
	f.mu.Lock()
	f.failSend = errors.New("synthetic offline computer")
	f.mu.Unlock()
	w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "Fix this preview", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"delivery":"failed"`) {
		t.Fatalf("delivery failure was hidden: %d %s", w.Code, w.Body.String())
	}
	got := todoNow(s, task.ID).Supervision.Criteria
	if got[0].State != "not_met" || !got[0].ReturnPending || got[1].State != "met" {
		t.Fatal("failed delivery corrupted review results")
	}
	if len(sentToAgent(f)) != 0 {
		t.Fatal("failed send was retried or counted as delivered")
	}
}

func TestCriterionReturnScopePersists(t *testing.T) {
	database := todoTestDB(t)
	s, f, task := newSupervisedServiceOn(t, database)
	agentTurn(s, f, proto.StatusIdle, "", 0)
	task = seedCriterionEvidence(t, s, task)
	entry := task.Supervision.Criteria[0]
	if w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "Fix this preview", ""); w.Code != http.StatusOK {
		t.Fatalf("return: %d %s", w.Code, w.Body.String())
	}
	restarted := newServiceOn(t, f, database)
	if err := restarted.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := todoNow(restarted, task.ID).Supervision.Criteria
	if !got[0].ReturnPending || got[0].By != "user" || got[1].State != "met" {
		t.Fatalf("restart lost scope: %+v", got)
	}
}

func TestCriterionObservationsDoNotRefreshProgress(t *testing.T) {
	s, _, task := newSupervisedService(t)
	task = seedCriterionEvidence(t, s, task)
	before := todoNow(s, task.ID).Supervision.UpdatedAt
	status := TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()}
	s.observeCriterionPR(context.Background(), task.ID, status)
	view := formatTodo(todoNow(s, task.ID))
	revision := view.Supervision.Criteria[0].Review.Revision
	status.CheckedAt = status.CheckedAt.Add(time.Second)
	s.observeCriterionPR(context.Background(), task.ID, status)
	after := todoNow(s, task.ID)
	if !after.Supervision.UpdatedAt.Equal(before) || after.Supervision.Criteria[0].Artifacts[0].CurrentHeadOid != "" {
		t.Fatal("an observation changed authored progress or persisted facts in the evidence claim")
	}
	if formatTodo(after).Supervision.Criteria[0].Review.Revision != revision {
		t.Fatal("unchanged successful observation invalidated owner input")
	}
	status.HeadOID = "old-head"
	status.CheckedAt = status.CheckedAt.Add(time.Second)
	s.observeCriterionPR(context.Background(), task.ID, status)
	restored := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if !restored.Artifacts[0].Stale || restored.Review.Revision == revision {
		t.Fatal("restoring an old head bypassed recheck")
	}
}

func TestCriterionObservationsPersistSeparately(t *testing.T) {
	database := todoTestDB(t)
	s, f, task := newSupervisedServiceOn(t, database)
	task = seedCriterionEvidence(t, s, task)
	before := todoNow(s, task.ID).Supervision.UpdatedAt
	s.observeCriterionPR(context.Background(), task.ID, TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()})
	restarted := newServiceOn(t, f, database)
	if err := restarted.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw := todoNow(restarted, task.ID)
	if !raw.Supervision.UpdatedAt.Equal(before.Truncate(time.Microsecond)) || raw.Supervision.Criteria[0].Artifacts[0].HeadOid != "old-head" {
		t.Fatalf("observer changed authored evidence across restart: before=%s after=%s head=%s", before.Format(time.RFC3339Nano), raw.Supervision.UpdatedAt.Format(time.RFC3339Nano), raw.Supervision.Criteria[0].Artifacts[0].HeadOid)
	}
	if !formatTodo(raw).Supervision.Criteria[0].Artifacts[0].Stale {
		t.Fatal("restart lost provider freshness evidence")
	}
}

func TestCriterionReturnDoesNotRenewExpiredProof(t *testing.T) {
	s, f, task := newSupervisedService(t)
	agentTurn(s, f, proto.StatusIdle, "", 0)
	task = seedCriterionEvidence(t, s, task)
	s.observeCriterionPR(context.Background(), task.ID, TodoPRStatus{URL: task.Supervision.Criteria[0].Artifacts[0].URL, HeadOID: "new-head", State: "open", CheckedAt: time.Now().UTC()})
	entry := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "Fix this item", ""); w.Code != http.StatusOK {
		t.Fatalf("return: %d %s", w.Code, w.Body.String())
	}
	after := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if !after.Artifacts[0].Stale || !after.EvidenceAt.Equal(*entry.EvidenceAt) {
		t.Fatal("return renewed an old proof timestamp")
	}
	if w := criterionActionRequest(s, task.ID, after.Criterion, after.Review.Revision, "pass", "", ""); w.Code != http.StatusOK {
		t.Fatalf("recheck: %d %s", w.Code, w.Body.String())
	}
	checked := formatTodo(todoNow(s, task.ID)).Supervision.Criteria[0]
	if checked.Artifacts[0].HeadOid != "new-head" || checked.Artifacts[0].Stale {
		t.Fatal("owner recheck failed to capture current head")
	}
}

func TestCriterionMergedProofRemainsSatisfied(t *testing.T) {
	at := time.Now().UTC()
	for _, cached := range []bool{false, true} {
		t.Run(map[bool]string{false: "provider facts", true: "observation cache"}[cached], func(t *testing.T) {
			artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/12", HeadOid: "checked-head", Stale: true}
			task := Todo{}
			if cached {
				task.criterionObservations = []assistantwire.CriterionArtifact{{Kind: artifact.Kind, URL: artifact.URL, CurrentHeadOid: "merge-head", ObservedState: "merged", ObservedAt: at.Format(time.RFC3339Nano), VersionChangedAt: at.Format(time.RFC3339Nano)}}
			} else {
				task.OtherPRs = []TodoPRStatus{{URL: artifact.URL, State: "merged", HeadOID: "merge-head", CheckedAt: at}}
			}
			proofAt := at.Add(-time.Hour)
			result := criterionView(task, db.TodoCriterion{State: "met", EvidenceAt: &proofAt, Artifacts: []assistantwire.CriterionArtifact{artifact}})
			if result.State != "met" || result.Artifacts[0].Stale {
				t.Fatalf("terminal merge invalidated checked proof: %+v", result)
			}
		})
	}
}

func TestCriterionReturnDeadWorkerInUserCheckExitsNeedsYouAndWakesSupervisor(t *testing.T) {
	ctx := context.Background()
	s, f, task := acceptedForUserCheck(t)
	s.stopSuperviseTimers()
	task = formatTodo(todoNow(s, task.ID))
	if task.Supervision.state(task) != reviewUserCheck || waitingForOwner(s) != 1 || askOf(s, task.ID) == nil {
		t.Fatalf("precondition failed: state=%q waiting=%d ask=%+v", task.Supervision.state(task), waitingForOwner(s), askOf(s, task.ID))
	}

	// Mark the linked worker offline/exited so sendToTask fails, and ensure an earlier ordinary
	// sigIdle with the same transcript does not suppress the supervisor handoff wake.
	worker := task.Agents[0]
	f.setSessions(worker.MachineID, proto.Session{
		SessionID: worker.SessionID, MachineID: worker.MachineID,
		Cwd: "/code/space-test", Agent: "claude",
		Status: proto.StatusOffline, LastText: "Ready for review.",
		UpdatedAt: time.Now().UTC(),
	})
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	s.supervise.mu.Lock()
	clear(s.supervise.pending)
	s.supervise.pending[task.ID+"|"+sigIdle] = superviseSignal{
		Todo: task.ID, Kind: sigIdle, Key: "prior-ordinary-idle",
		Machine: worker.MachineID, Session: worker.SessionID,
		At: time.Now().Add(-time.Minute),
	}
	s.supervise.mu.Unlock()
	s.sendDigest(ctx)
	sendsBefore := len(f.notices())

	entry := task.Supervision.Criteria[0]
	other := task.Supervision.Criteria[1]
	const returnReason = "Worker exited; please re-check layout spacing"
	w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", returnReason, roleFull)
	if w.Code != http.StatusOK {
		t.Fatalf("criterion return with exited worker = %d %s, want 200", w.Code, w.Body.String())
	}
	var resp struct {
		Todo               Todo   `json:"todo"`
		Delivery           string `json:"delivery"`
		SupervisorNotified bool   `json:"supervisor_notified"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (%s)", err, w.Body.String())
	}
	if resp.Delivery != "failed" || !resp.SupervisorNotified {
		t.Fatalf("unexpected return response: delivery=%q supervisor_notified=%v body=%s", resp.Delivery, resp.SupervisorNotified, w.Body.String())
	}
	if resp.Todo.Supervision.State == reviewUserCheck {
		t.Fatalf("response todo stayed wedged in user_check: %+v", resp.Todo.Supervision)
	}

	// Verify live state: exited user_check, left Needs you, preserved ReturnPending and other criteria.
	got := todoNow(s, task.ID)
	if got.Supervision.state(got) == reviewUserCheck || got.ReopenedAt == nil {
		t.Fatalf("dead-worker return left task in user_check: state=%q reopened=%v", got.Supervision.state(got), got.ReopenedAt)
	}
	if got.Supervision.Criteria[0].State != "not_met" || !got.Supervision.Criteria[0].ReturnPending ||
		got.Supervision.Criteria[0].ReturnReason != returnReason || got.Supervision.Criteria[1].State != other.State {
		t.Fatalf("criterion state mismatch after dead-worker return: %+v", got.Supervision.Criteria)
	}
	if waitingForOwner(s) != 0 || askOf(s, task.ID) != nil {
		t.Fatalf("dead-worker return left zombie card in Needs you: waiting=%d ask=%+v", waitingForOwner(s), askOf(s, task.ID))
	}

	// Restart recovery sweep must NOT restore a zombie user_check ask.
	s.verifySupervisedAsks(ctx)
	if waitingForOwner(s) != 0 || askOf(s, task.ID) != nil {
		t.Fatalf("verifySupervisedAsks restored zombie user_check card: waiting=%d ask=%+v", waitingForOwner(s), askOf(s, task.ID))
	}

	// Verify the supervisor handoff signal was queued with Handoff: true and delivers to supervisor.
	s.supervise.mu.Lock()
	sig, hasSig := s.supervise.pending[task.ID+"|"+sigIdle]
	s.supervise.mu.Unlock()
	if !hasSig || !sig.Handoff || !strings.HasPrefix(sig.Key, "criterion-return|") ||
		!strings.Contains(sig.Detail, entry.Criterion) || !strings.Contains(sig.Detail, returnReason) {
		t.Fatalf("expected criterion return supervisor handoff signal, got has=%v sig=%+v", hasSig, sig)
	}
	s.sendDigest(ctx)
	afterNotices := f.notices()
	if len(afterNotices) != sendsBefore+1 {
		t.Fatalf("supervisor did not receive dead-worker criterion return wake: got %d notices, want %d", len(afterNotices), sendsBefore+1)
	}
	if !strings.Contains(afterNotices[len(afterNotices)-1], returnReason) {
		t.Fatalf("supervisor notice omitted return reason: %s", afterNotices[len(afterNotices)-1])
	}

	// Duplicate return with the old revision is rejected with 409 and sends no duplicate wake.
	dup := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", returnReason, roleFull)
	if dup.Code != http.StatusConflict {
		t.Fatalf("duplicate return = %d %s, want 409", dup.Code, dup.Body.String())
	}
	s.sendDigest(ctx)
	if len(f.notices()) != sendsBefore+1 {
		t.Fatalf("duplicate return emitted extra supervisor wake: %d", len(f.notices()))
	}

	// P2-1: Microsecond truncation safety: ReopenedAt must be strictly after review.At and ask.AskedAt
	// even after PostgreSQL TIMESTAMPTZ microsecond truncation.
	if got.ReopenedAt == nil || got.ReopenedAt.Truncate(time.Microsecond) != *got.ReopenedAt {
		t.Fatalf("ReopenedAt not microsecond-aligned: %v", got.ReopenedAt)
	}
}

func TestCriterionReturnDeadWorkerWithoutSupervisorPreservesUserCheckCard(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Service, task Todo)
	}{
		{
			name: "auto_supervision_off",
			setup: func(t *testing.T, s *Service, _ Todo) {
				setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = supervisionModeOff })
			},
		},
		{
			name: "reporter_stopped",
			setup: func(t *testing.T, s *Service, task Todo) {
				s.reporters.mu.Lock()
				s.reporters.loaded = true
				if s.reporters.m == nil {
					s.reporters.m = map[string]reporter{}
				}
				now := time.Now().UTC()
				s.reporters.m[task.Origin] = reporter{MachineID: "server", At: now, StoppedAt: &now, StoppedBy: "app"}
				s.reporters.mu.Unlock()
			},
		},
		{
			name: "no_supervisor_configured",
			setup: func(t *testing.T, s *Service, task Todo) {
				setSettings(t, s, func(v *Settings) { v.Main = "" })
				s.todos.mu.Lock()
				s.todos.todos[task.ID].Origin = ""
				s.todos.todos[task.ID].Supervision.Supervisor = ""
				s.todos.mu.Unlock()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, task := acceptedForUserCheck(t)
			s.stopSuperviseTimers()
			s.supervise.mu.Lock()
			clear(s.supervise.pending)
			s.supervise.mu.Unlock()

			worker := task.Agents[0]
			f.setSessions(worker.MachineID, proto.Session{
				SessionID: worker.SessionID, MachineID: worker.MachineID,
				Cwd: "/code/space-test", Agent: "claude", Status: proto.StatusOffline,
			})
			tc.setup(t, s, todoNow(s, task.ID))

			view := formatTodo(todoNow(s, task.ID))
			entry := view.Supervision.Criteria[0]
			w := criterionActionRequest(s, task.ID, entry.Criterion, entry.Review.Revision, "return", "Please re-verify", roleFull)
			if w.Code != http.StatusOK {
				t.Fatalf("return (%s) = %d %s, want 200", tc.name, w.Code, w.Body.String())
			}
			var resp struct {
				Todo               Todo   `json:"todo"`
				Delivery           string `json:"delivery"`
				SupervisorNotified bool   `json:"supervisor_notified"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.Delivery != "failed" || resp.SupervisorNotified {
				t.Fatalf("unexpected response (%s): delivery=%q supervisor_notified=%v", tc.name, resp.Delivery, resp.SupervisorNotified)
			}
			got := todoNow(s, task.ID)
			if got.Supervision.state(got) != reviewUserCheck {
				t.Fatalf("user_check was cleared without a supervisor (%s): state=%q", tc.name, got.Supervision.state(got))
			}
			if askOf(s, task.ID) == nil || waitingForOwner(s) != 1 {
				t.Fatalf("Needs you card was orphaned without a supervisor (%s): waiting=%d ask=%+v", tc.name, waitingForOwner(s), askOf(s, task.ID))
			}
			if !got.Supervision.Criteria[0].ReturnPending || got.Supervision.Criteria[0].State != "not_met" {
				t.Fatalf("return state was not recorded (%s): %+v", tc.name, got.Supervision.Criteria[0])
			}
			s.supervise.mu.Lock()
			_, hasSig := s.supervise.pending[task.ID+"|"+sigIdle]
			s.supervise.mu.Unlock()
			if hasSig {
				t.Fatalf("unexpected supervisor signal queued when handoff disabled (%s)", tc.name)
			}
			_ = ctx
		})
	}
}
