package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A closeout is what an agent says of its own work as a turn ends (docs/assistant/agent-work.md "Closeout"): done or
// not, what changed, merged and deployed or not, what was verified, what is missing. The node holds a stop once to
// get one (node/closeout_stop.go) when the manager says so here; the triage reads it before it asks a model.

// closeoutCheck answers a node whose agent is about to stop, after a turn that did work, without a closeout: the
// reason to hold the stop with, or none. Only under the triage's main switch and its closeout switch, and never for
// an assistant conversation, a review's reviewer, or a supervised session that already reported this turn.
func (s *Service) closeoutCheck(ctx context.Context, machine string, p assistantwire.CloseoutCheckRequest) assistantwire.CloseoutCheckResponse {
	var out assistantwire.CloseoutCheckResponse
	if sw := s.triageSwitches(ctx); !sw.Enabled || !sw.Closeout {
		return out
	}
	if p.SessionID == "" || s.isReviewer(machine, p.SessionID) {
		return out
	}
	if c, ok := s.session(ctx, machine, p.SessionID); ok && c.Assistant {
		return out
	}
	if len(p.PendingApprovalFiles) == 0 {
		if _, reported := s.currentTurnSupervisorWork(machine, p.SessionID); reported {
			return out
		}
	}
	language := answerLanguage(s.hello(ctx).Locale)
	out.Reason = prompts.RenderAgentCloseoutRequired(prompts.AgentCloseoutRequired{
		Form: s.closeoutForm(machine, language), Language: language, PendingApprovalFiles: p.PendingApprovalFiles,
	})
	s.workEvent(machine, p.SessionID, "closeout_asked", nil)
	return out
}

func renderCloseoutRequired(language, form string) string {
	return prompts.RenderAgentCloseoutRequired(prompts.AgentCloseoutRequired{Form: form, Language: language})
}

var (
	closeoutWaitsOnPerson = closeout.WaitsOnPerson
	closeoutDisproved     = closeout.Disproved
)

func closeoutWork(c proto.Closeout, artifacts []proto.WorkArtifact, lang i18n.Lang) *proto.WorkState {
	return closeout.Work(c, artifacts, lang, answerLabel(lang, answerOK), answerLabel(lang, answerSkip))
}

func (s *Service) currentTurnSupervisorWork(machine, session string) (proto.WorkState, bool) {
	if session == "" {
		return proto.WorkState{}, false
	}
	canon := s.canonical(machine)
	keys := [][2]string{{canon, session}}
	if machine != canon {
		keys = append(keys, [2]string{machine, session})
	}
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	for _, k := range keys {
		if e := s.work.entries[k]; e != nil && closeout.HasCurrentTurnSupervisorReport(e.Work, s.work.started[k]) {
			return closeout.CloneWorkState(e.Work), true
		}
	}
	return proto.WorkState{}, false
}

func (s *Service) syncSupervisorReportCloseout(ctx context.Context, machine, session, kind, text string, evidence []string, deliveryPR string, phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, now time.Time) {
	var waitingOn, waitReason, waitRef string
	if wait != nil {
		waitingOn, waitReason, waitRef = string(wait.WaitingOn), wait.Reason, wait.Target.Ref
	}
	lang := s.lang(ctx)
	w, ok := closeout.WorkFromSupervisorReport(kind, text, evidence, deliveryPR, string(phase), waitingOn, waitReason, waitRef, lang, answerLabel(lang, answerOK), answerLabel(lang, answerSkip))
	if !ok {
		return
	}
	canon, at := s.canonical(machine), now.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	turnAt := at
	if sess, found := s.nodeSession(canon, session); found && sess.Status != proto.StatusWorking && !sess.UpdatedAt.IsZero() {
		turnAt = sess.UpdatedAt
	}
	w.TurnAt, w.At = turnAt, at
	s.putWork(ctx, db.SessionWork{MachineID: canon, SessionID: session, TurnAt: turnAt, Work: *w})
}

func (s *Service) checkCloseout(ctx context.Context, c *proto.Closeout, artifacts []proto.WorkArtifact) {
	for _, a := range artifacts {
		if a.Kind != "pr" || ciPRURL.FindString(a.Ref) == "" {
			continue
		}
		c.Checked = closeoutChecked(s.checkPRDeployment(ctx, a.Ref, true))
		return
	}
}

func closeoutChecked(r deployResult) *proto.CloseoutChecked {
	return closeout.Checked(r.State, r.Merge, r.Receipt.sha, r.Receipt.byHead, r.NotMerged)
}
