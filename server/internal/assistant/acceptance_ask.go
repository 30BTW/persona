package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/lazyre"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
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
	case a.NoCard || s.quietHoldsAsk(ctx, &a):
		a.NoCard = true // keep the ask on the board without a chat card or a later chat retry
		s.logf("task %s: %s kept without a chat card", t.ID, askKind(&a))
	case stErr != nil:
		s.logf("task %s: acceptance: %v (its card is tried again later)", t.ID, stErr)
	case st.Ready && st.Features.Reports:
		if _, err := s.prepareAskCard(ctx, t, &a); err != nil {
			prepareFailed = true
			s.logf("task %s: acceptance story preparation: %v", t.ID, err)
			break // keep the complete ask pending without a card so the next tick retries it
		}
		mid, err := s.chat().Post(ctx, larkhost.Target{}, "", s.acceptCard(ctx, t, a, false), askSummary(s.botLang(ctx), &a), acceptance.CardKey(t.ID, a.AskedAt))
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

// acceptCard is the "Please verify" card (again: the morning's reminder), or how it ended (accepted): the verdict line on top, then the three lines. A conclusion has its own card (conclusionCard).
func (s *Service) acceptCard(ctx context.Context, t Todo, a acceptance.Ask, again bool) *botcard.Card {
	if a.Conclusion {
		return s.conclusionCard(ctx, t, a)
	}
	l := s.botLang(ctx)
	head := "assistant-reports.accept_title"
	if again {
		head = "assistant-reports.accept_again"
	}
	title := s.feishuDirection(ctx, t, s.feishuDirections(ctx)) + i18n.T(l, head, i18n.Args{"task": clip(oneLine(t.Title), 30)})
	color := botcard.Orange // the owner is to check it
	if !a.AcceptedAt.IsZero() {
		color = botcard.Grey
	}
	c := botcard.NewCard(title, color, title).Tag(i18n.T(l, "assistant-reports.tag_accept"), botcard.Neutral)
	link := i18n.T(l, "assistant-reports.accept_no_link")
	if a.Link != "" {
		link = "[" + botcard.EscapeMarkdown(clip(a.Link, 80)) + "](" + a.Link + ")"
	}
	c.Markdown("**" + botcard.EscapeMarkdown(verdictText(l, &a, currentDelivery(t))) + "**")
	how := a.How
	if how == "" {
		how = i18n.T(l, "assistant-reports.accept_how_default")
	}
	c.Markdown(i18n.T(l, "assistant-reports.accept_lines", i18n.Args{"changed": botcard.EscapeMarkdown(a.Changed), "link": link,
		"how": botcard.EscapeMarkdown(how)}))
	if notice := acceptedDeliveryNotice(l, t); notice != "" {
		c.Markdown(botcard.EscapeMarkdown(strings.TrimSpace(notice)))
	}
	for _, item := range cardreport.NormalizeWithLegacy(a.Link, a.Links) {
		if item.URL != a.Link {
			c.Markdown("[" + botcard.EscapeMarkdown(item.Label) + "](" + item.URL + ")")
		}
	}
	if !a.AcceptedAt.IsZero() {
		return c.Note(acceptedNote(l, &a))
	}
	bs := []botcard.Button{botcard.Btn(i18n.T(l, "assistant-reports.accept_pass"), botcard.Primary, map[string]any{"a": "accept", "id": t.ID})}
	for _, item := range cardreport.NormalizeWithLegacy(a.Link, a.Links) {
		label := item.Label
		if len(a.Links) == 0 {
			label = i18n.T(l, "assistant-reports.accept_open")
		}
		bs = append(bs, botcard.LinkBtn(label, item.URL))
	}
	c.Buttons(bs...)
	return c.Note(i18n.T(l, "assistant-reports.accept_reply_hint"))
}

var urlRe = lazyre.New(`https?://[^\s<>()\[\]"'，。；、）]+`) // i18n-ignore: the punctuation that ends a link in Chinese text, matched and never shown
