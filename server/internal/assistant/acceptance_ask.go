package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
)

// askAcceptance keeps task t's "Please verify" ask once (reply: what its agent said last, on machine/session) and posts its card when the bot can. The ask is a fact of the hub, not of the card: with no card due it is kept all the same (NoCard), and the briefing, the board and the snapshot list it. A card that did not go out (the bot's status unreadable, the send failed) is kept as an ask without one yet, listed the same, and retryAcceptance posts it.
func (s *Service) askAcceptance(ctx context.Context, t Todo, machine, session, reply string) {
	s.askAcceptanceRound(ctx, t, machine, session, reply, false)
}

// askAcceptanceRound is askAcceptance; again: the owner is to look after all (task_review user_check), so an ask of this round already passed (by the assistant or the supervisor) gives way to a new one, its cards dead from then on. It outlasts its caller, never the stop: the model is not asked, nor the ask kept, once stopped for good (stopTasks).
func (s *Service) askAcceptanceRound(ctx context.Context, t Todo, machine, session, reply string, again bool) {
	ctx, cancel := s.tasks.turns.judging.Detach(ctx, 2*time.Minute)
	defer cancel()
	t = s.withReviewsNow(t)
	earlier, ok := s.accept.ClaimVerification(ctx, t.ID, taskFacts(t), again)
	if !ok {
		return
	}
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur // read any delivery update written just before askAcceptance (advanceTaskReply / deploy_check)
	}
	a := s.acceptLines(ctx, t, machine, session, reply)
	if r := triageLatestReview(t.Supervision); r != nil && again && r.UserCheck {
		if r.FollowUpMode == taskapp.FollowUpModeDecide && r.FollowUpTodoID != "" {
			a.How = i18n.T(s.botLang(ctx), "assistant-reports.accept_how_report_only")
		} else if r.DeferredScope != "" {
			a.How = clip(r.DeferredScope, 120)
		}
	}
	if r := triageLatestReview(t.Supervision); r != nil && r.UserCheck {
		a.Links = append([]visualLink(nil), r.Links...)
		if r.Link != "" {
			a.Link = r.Link
		}
		if len(a.Links) > 0 {
			a.Link = a.Links[0].URL
		}
		if ch, _ := s.taskOriginChannel(t); ch == channel.Feishu {
			a.EvidenceDetail = acceptance.OriginDetailBody(r.Note, a.Changed, briefs.RequestMax)
		}
	}
	a.MachineID, a.SessionID, a.AskedAt, a.Earlier = machine, session, time.Now().UTC(), earlier
	if !s.ownerVerifies(t) {
		s.assistantAccepts(ctx, t, a)
		return
	}
	s.postAsk(ctx, t, a)
}

// ownerVerifies: deployed task t is the owner's to try (a big feature: a high-priority todo). Any other deployed task is checked and accepted by the supervising assistant (assistantAccepts), so the owner is not asked for each one (#3205): its "Please verify" card is not posted, and nothing waits for the owner.
func (s *Service) ownerVerifies(t Todo) bool {
	return t.Priority == "high" || s.ownerVerifiesAll || userCheckAsked(t)
}

// userCheckAsked: the supervisor's last review accepted task t and still wants the owner to look (user_check, #3240).
func userCheckAsked(t Todo) bool {
	v := t.Supervision
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return r.Verdict == reviewAccepted && r.UserCheck
}

// assistantAccepts keeps ask a, which task t claimed in the book, card-less and accepted by the supervising assistant (ByAssistant): its stage moves to verified as when the owner passes it.
func (s *Service) assistantAccepts(ctx context.Context, t Todo, a acceptance.Ask) {
	kept, ok, err := s.accept.KeepAccepted(ctx, t.ID, a, taskFacts(s.withReviewsNow(t)))
	if err != nil {
		s.logf("task %s: accepted by the assistant: %v", t.ID, err)
		s.askChanged(ctx)
	}
	if !ok {
		return
	}
	s.askChanged(ctx)
	s.taskVerified(ctx, t.ID, kept)
	s.logf("task %s: deployed, accepted by the supervising assistant (not a big feature: the owner is not asked)", t.ID)
}

// postAsk posts the card of ask a, which task t claimed in the book, when the bot can, and keeps a in the claim's place; true when its card went out. No card is due when the bot is off or not paired, or its task reports are off. A status that cannot be read (the manager away) is not that: the card is for later, and the ask waits for it without one (not NoCard), for retryAcceptance.
func (s *Service) postAsk(ctx context.Context, t Todo, a acceptance.Ask) bool {
	if !a.ForBriefing && (a.Conclusion || t.Supervision.state(t) == reviewUserCheck) {
		prepared, ok, err := s.accept.Prepare(ctx, t.ID, a, taskFacts(s.withReviewsNow(t)))
		if err != nil {
			s.logf("task %s: acceptance: save before send: %v (tried again on the next tick)", t.ID, err)
		}
		if !ok {
			return false
		}
		a = prepared
	}
	var st FeishuStatus
	var stErr error
	prepareFailed := false
	if !a.ForBriefing && !a.NoCard {
		st, stErr = s.chat().Status(ctx)
	}
	switch {
	case a.ForBriefing:
		a.NoCard = true // a decision that can wait: the briefing lists it, or its card goes out once it is pushed (decision_wait.go)
	case a.NoCard || s.quietHoldsAskFor(ctx, t, &a):
		a.NoCard = true // keep the ask on the board without a chat card or a later chat retry
		s.logf("task %s: %s kept without a chat card", t.ID, acceptance.AskKind(&a))
	case stErr != nil:
		s.logf("task %s: acceptance: %v (its card is tried again later)", t.ID, stErr)
	case st.Ready && st.Features.Reports:
		if _, err := s.prepareAskCard(ctx, t, &a); err != nil {
			prepareFailed = true
			s.logf("task %s: acceptance story preparation: %v", t.ID, err)
			break // keep the complete ask pending without a card so the next tick retries it
		}
		mid, err := s.postAskCard(ctx, t, a, false, acceptance.CardKey(t.ID, a.AskedAt))
		if err != nil {
			s.logf("task %s: acceptance: %v (its card is tried again later)", t.ID, err)
			break
		}
		a.MessageID, a.Messages = mid, []string{mid}
	default:
		a.NoCard = true
	}
	if a.MessageID == "" && a.VisualEvidence != nil && !prepareFailed {
		// Non-card branches skip preparation; classify paths so the view marks rejects unavailable (#28548).
		s.classifyUnresolvedVisualEvidence(ctx, t, a.VisualEvidence, a.AskedAt)
	}
	// The ask is kept whether or not the caller still waits: a tool call given up on while the bot's status was read
	// must not leave it in memory only, gone with the next restart (#3804).
	sctx, cancel := s.tasks.turns.judging.Detach(ctx, 30*time.Second)
	defer cancel()
	if !s.accept.Keep(sctx, t.ID, a, taskFacts(s.withReviewsNow(t))) {
		return false
	}
	s.askChanged(ctx) // it waits for the owner now: the apps and the board
	return a.MessageID != ""
}

// acceptLines are the card's three lines: the small model reads the task and the reply; without it (or when it answers nothing usable) the task's title, its page and a plain check.
func (s *Service) acceptLines(ctx context.Context, t Todo, machine, session, reply string) acceptance.Ask {
	l := s.botLang(ctx)
	web := s.webBase(ctx)
	var links []string
	add := func(u string) {
		if u != "" && !slices.Contains(links, u) {
			links = append(links, u)
		}
	}
	for _, u := range urlRe.FindAllString(reply, -1) {
		add(strings.TrimRight(u, ".,;:!?"))
	}
	add(todoLink(web, t.ID))
	if web != "" && session != "" {
		add(sessionLink(web, machine, session, false))
	}
	a := acceptance.Ask{Changed: clip(oneLine(t.Title), 40), Link: todoLink(web, t.ID), How: i18n.T(l, "assistant-reports.accept_how_default")}
	mctx, unfence, _ := roundbind.BindSend(ctx)
	changed, link, how, err := s.models().JudgeAcceptance(mctx, prompts.Acceptance{Title: t.Title, Prompt: clipMiddle(strings.TrimSpace(t.Notes), 800),
		Reply: clipMiddle(reply, 2000), Links: links})
	unfence()
	if err != nil {
		s.logf("task %s: acceptance lines: %v (plain ones)", t.ID, err)
		return a
	}
	if changed != "" {
		a.Changed = changed
	}
	if link != "" {
		a.Link = link
	}
	if how != "" {
		a.How = how
	}
	return a
}

// acceptCardWithFallback renders ask a's chat card and fallback summary, replacing sensitive non-decision tasks with a
// redacted notice so neither the card nor the plain fallback leaks protected content.
func (s *Service) acceptCardWithFallback(ctx context.Context, t Todo, a acceptance.Ask, again bool) (*botcard.Card, string) {
	l := s.botLang(ctx)
	if !a.IsDecision() && s.askPolicyBlocked(ctx, t, &a) {
		space, _ := s.todoSourceSpace(ctx, t)
		title, body := s.redactedNotice(ctx, l, space)
		return acceptance.RedactedOriginCard(l, title, body, todoLink(s.webBase(ctx), t.ID))
	}
	return s.acceptCard(ctx, t, a, again), askSummary(l, &a)
}

func (s *Service) postAskCard(ctx context.Context, t Todo, a acceptance.Ask, again bool, key string) (string, error) {
	originCh, originMsgID := s.taskOriginChannel(t)
	card, fallback := s.acceptCardWithFallback(ctx, t, a, again)
	return acceptance.PostCardWithFallback(ctx, s.chat().Post, acceptance.OriginReplyTo(originCh, originMsgID), card, fallback, key, s.logf)
}

func (s *Service) deliverOwnerResultToOrigin(ctx context.Context, t Todo, d *ownerResultDelivery, in conclusionInput, reviewedAt time.Time) bool {
	originCh, originMsgID := s.taskOriginChannel(t)
	if originCh != channel.Feishu {
		return false
	}
	summary, detail := acceptance.OwnerDeliveryResultText(d.replyText, in.Note, in.Reason, briefs.RequestMax)
	ask := acceptance.Ask{Conclusion: true, Outcome: cmp.Or(in.Outcome, acceptance.OutcomeDone), Reason: summary,
		EvidenceDetail: detail, Link: s.conclusionLink(ctx, t, in), Links: cardreport.NormalizeWithLegacy(in.Link, in.Links),
		AskedAt: reviewedAt, AcceptedAt: reviewedAt, BySupervisor: true}
	return acceptance.DeliverOriginResult(ctx, s.accept, t.ID, reviewedAt, originCh, originMsgID, taskFacts(t), s.chat().Status, s.chat().Post, func() (*botcard.Card, string) {
		return s.acceptCardWithFallback(ctx, t, ask, false)
	}, s.logf)
}

// acceptCard is the "Please verify" card (again: the morning's reminder), or how it ended (accepted): the verdict line on top, then the three lines. A conclusion has its own card (conclusionCard).
func (s *Service) acceptCard(ctx context.Context, t Todo, a acceptance.Ask, again bool) *botcard.Card {
	if a.Conclusion {
		return s.conclusionCard(ctx, t, a)
	}
	l := s.botLang(ctx)
	if s.askPolicyBlocked(ctx, t, &a) {
		space, _ := s.todoSourceSpace(ctx, t)
		title, body := s.redactedNotice(ctx, l, space)
		card, _ := acceptance.RedactedOriginCard(l, title, body, todoLink(s.webBase(ctx), t.ID))
		return card
	}
	return acceptance.BuildVerifyCard(l, s.feishuDirection(ctx, t, s.feishuDirections(ctx)), t.Title, t.ID,
		verdictText(l, &a, currentDelivery(t)), acceptedDeliveryNotice(l, t), acceptedNote(l, &a), a, again)
}

var urlRe = lazyre.New(`https?://[^\s<>()\[\]"'，。；、）]+`) // i18n-ignore: the punctuation that ends a link in Chinese text, matched and never shown
