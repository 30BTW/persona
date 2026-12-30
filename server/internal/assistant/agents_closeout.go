package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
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
	canon := s.canonical(machine)
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	return agentdelivery.CurrentTurnSupervisorWork(s.work.entries, s.work.started, canon, machine, session)
}

func (s *Service) syncSupervisorReportCloseout(ctx context.Context, machine, session, kind, text string, evidence []string, deliveryPR string, phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, now time.Time) {
	var waitingOn, waitReason, waitRef string
	if wait != nil {
		waitingOn, waitReason, waitRef = string(wait.WaitingOn), wait.Reason, wait.Target.Ref
	}
	lang, canon := s.lang(ctx), s.canonical(machine)
	w, ok := closeout.WorkFromSupervisorReport(kind, text, evidence, deliveryPR, string(phase), waitingOn, waitReason, waitRef, lang, answerLabel(lang, answerOK), answerLabel(lang, answerSkip))
	if !ok {
		k := [2]string{canon, session}
		s.putWorkWith(ctx, k, false, func(cur db.SessionWork, has bool) (db.SessionWork, bool) {
			return agentdelivery.ClearSupervisorReportWork(cur, has, s.work.started[k])
		})
		return
	}
	sess, found := s.nodeSession(canon, session)
	s.putWork(ctx, agentdelivery.SupervisorReportWorkRow(canon, session, *w, now, found && sess.Status != proto.StatusWorking, sess.UpdatedAt))
}

func (s *Service) checkCloseout(ctx context.Context, c *proto.Closeout, artifacts []proto.WorkArtifact) {
	for _, a := range artifacts {
		if a.Kind != "pr" || todobook.CiPRURL.FindString(a.Ref) == "" {
			continue
		}
		c.Checked = closeoutChecked(s.checkPRDeployment(ctx, a.Ref, true))
		return
	}
}

func closeoutChecked(r deployResult) *proto.CloseoutChecked {
	return closeout.Checked(r.State, r.Merge, r.Receipt.sha, r.Receipt.byHead, r.NotMerged)
}
