package acceptance

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// AskKind names ask a in a log line.
func AskKind(a *Ask) string {
	if a != nil && a.Conclusion {
		return "conclusion"
	}
	return "acceptance"
}

// QuietHoldsAsk reports whether low-distraction mode keeps ask a off the chat bot.
// Decisions always go out; non-decision verification and conclusion asks are held unless the owner asked for the task
// directly from the built-in Feishu DM channel, so async results still return to where the owner is waiting.
func QuietHoldsAsk(quietModeOn bool, originChannel string, a *Ask) bool {
	return a != nil && !a.IsDecision() && quietModeOn && originChannel != channel.Feishu
}

// OriginReplyTo returns the Feishu message ID to thread an async result card under, or "" for non-Feishu tasks.
func OriginReplyTo(originChannel, originMsgID string) string {
	if originChannel != channel.Feishu {
		return ""
	}
	return strings.TrimSpace(originMsgID)
}

// OriginResultKey builds a stable, bounded idempotency key (under Feishu's 50-char UUID limit) for delivering a
// read-only ownerDelivery task result back to its originating channel.
func OriginResultKey(todoID string, reviewedAt time.Time) string {
	sum := sha256.Sum256([]byte("origin_result\x00" + todoID + "\x00" + reviewedAt.UTC().Format(time.RFC3339Nano)))
	return "or:" + hex.EncodeToString(sum[:16])
}

// PostCardWithFallback posts a card to the owner's private chat, threading under replyTo when set. If the original
// message is definitively unreplyable (deleted, withdrawn, or not in a chat the bot may reply to) and nothing was sent,
// it retries once as a direct private-chat message under the same idempotency key instead of dropping the result.
func PostCardWithFallback(
	ctx context.Context,
	post func(context.Context, larkhost.Target, string, *botcard.Card, string, string) (string, error),
	replyTo string,
	card *botcard.Card,
	fallback, key string,
	logf func(string, ...any),
) (string, error) {
	mid, err := post(ctx, larkhost.Target{}, replyTo, card, fallback, key)
	if err == nil || replyTo == "" || !isUnreplyableParentErr(err) {
		return mid, err
	}
	if logf != nil {
		logf("acceptance: reply_to %s unavailable (%v); falling back to direct chat", replyTo, err)
	}
	return post(ctx, larkhost.Target{}, "", card, fallback, key)
}

func isUnreplyableParentErr(err error) bool {
	if err == nil {
		return false
	}
	if botcard.MessageGone(err) || botcard.ChatRefused(err) {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "not one the bot may send") {
		return true
	}
	if strings.Contains(msg, "could not tell which chat") {
		if botcard.ErrorCode(err) != 0 {
			return !botcard.Transient(err)
		}
		lower := strings.ToLower(msg)
		return !strings.Contains(lower, "timeout") && !strings.Contains(lower, "deadline") &&
			!strings.Contains(lower, "connection") && !strings.Contains(lower, "temporar")
	}
	return false
}

// OriginDetailBody extracts a bounded conclusion body for origin-channel cards when note carries substance beyond
// primary.
func OriginDetailBody(note, primary string, maxRunes int) string {
	body := strings.TrimSpace(note)
	if body == "" || body == strings.TrimSpace(primary) {
		return ""
	}
	return textfmt.Clip(body, maxRunes)
}

// AppendOriginDetail appends a formatted conclusion body to a non-decision card when detail is non-empty.
func AppendOriginDetail(c *botcard.Card, detail string) {
	body := strings.TrimSpace(detail)
	if c == nil || body == "" {
		return
	}
	c.HR()
	c.Markdown(closeUnbalancedCodeFence(botcard.CardMarkdown(closeUnbalancedCodeFence(body))))
}

func closeUnbalancedCodeFence(s string) string {
	if strings.Count(s, "```")%2 == 1 {
		return s + "\n```"
	}
	return s
}

// RedactedOriginCard builds a privacy-safe card for sensitive/redacted tasks, omitting task titles and result prose
// while optionally keeping a safe link to the task page.
func RedactedOriginCard(l i18n.Lang, title, body, todoURL string) (*botcard.Card, string) {
	title = cmp.Or(strings.TrimSpace(title), i18n.T(l, "assistant-health.sensitive_notice_title"))
	body = cmp.Or(strings.TrimSpace(body), i18n.T(l, "assistant-health.sensitive_notice_body"))
	fallback := strings.TrimSpace(title + " " + body)
	c := botcard.NewCard(title, botcard.Grey, fallback).Tag(i18n.T(l, "assistant-reports.tag_conclusion"), botcard.Neutral)
	c.Markdown(botcard.EscapeMarkdown(body))
	if u := textfmt.ValidWebURL(todoURL); u != "" {
		c.Buttons(botcard.LinkBtn(i18n.T(l, "assistant-reports.accept_open"), u))
	}
	return c, fallback
}

// OwnerDeliveryResultText picks the concise verdict reason and bounded detail body for a read-only ownerDelivery task.
func OwnerDeliveryResultText(replyText, note, reason string, maxRunes int) (summary, detail string) {
	replyText = strings.TrimSpace(replyText)
	note = strings.TrimSpace(note)
	reason = strings.TrimSpace(reason)
	firstNote, _, _ := strings.Cut(note, "\n")
	firstReply, _, _ := strings.Cut(replyText, "\n")
	summary = textfmt.Clip(textfmt.OneLine(cmp.Or(reason, strings.TrimSpace(firstNote), strings.TrimSpace(firstReply))), 120)
	full := cmp.Or(replyText, note, reason)
	detail = OriginDetailBody(full, summary, maxRunes)
	return summary, detail
}

// BuildVerifyCard builds the "Please check" verification card for a non-conclusion acceptance ask.
func BuildVerifyCard(l i18n.Lang, dirPrefix, taskTitle, todoID, verdict, notice, accepted string, a Ask, again bool) *botcard.Card {
	head := "assistant-reports.accept_title"
	if again {
		head = "assistant-reports.accept_again"
	}
	title := dirPrefix + i18n.T(l, head, i18n.Args{"task": textfmt.Clip(textfmt.OneLine(taskTitle), 30)})
	color := botcard.Orange
	if !a.AcceptedAt.IsZero() {
		color = botcard.Grey
	}
	c := botcard.NewCard(title, color, title).Tag(i18n.T(l, "assistant-reports.tag_accept"), botcard.Neutral)
	link := i18n.T(l, "assistant-reports.accept_no_link")
	if a.Link != "" {
		link = "[" + botcard.EscapeMarkdown(textfmt.Clip(a.Link, 80)) + "](" + a.Link + ")"
	}
	c.Markdown("**" + botcard.EscapeMarkdown(verdict) + "**")
	how := a.How
	if how == "" {
		how = i18n.T(l, "assistant-reports.accept_how_default")
	}
	c.Markdown(i18n.T(l, "assistant-reports.accept_lines", i18n.Args{"changed": botcard.EscapeMarkdown(a.Changed), "link": link,
		"how": botcard.EscapeMarkdown(how)}))
	AppendOriginDetail(c, a.EvidenceDetail)
	if notice != "" {
		c.Markdown(botcard.EscapeMarkdown(strings.TrimSpace(notice)))
	}
	for _, item := range cardreport.NormalizeWithLegacy(a.Link, a.Links) {
		if item.URL != a.Link {
			c.Markdown("[" + botcard.EscapeMarkdown(item.Label) + "](" + item.URL + ")")
		}
	}
	if !a.AcceptedAt.IsZero() {
		return c.Note(accepted)
	}
	bs := []botcard.Button{botcard.Btn(i18n.T(l, "assistant-reports.accept_pass"), botcard.Primary, map[string]any{"a": "accept", "id": todoID})}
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

// BuildConclusionCard builds a non-decision conclusion card (done / cannot), keeping the verdict line, live stage,
// unmet brief criteria, optional origin detail body, deliverable links, and acknowledgment action.
func BuildConclusionCard(
	l i18n.Lang,
	dirPrefix, taskTitle, todoID, verdict, live, notMetLine, notice, repairTitle, repairURL, accepted string,
	summaryMaxRunes int,
	a Ask,
) *botcard.Card {
	title := dirPrefix + i18n.T(l, "assistant-reports.verdict_title", i18n.Args{"task": textfmt.Clip(textfmt.OneLine(taskTitle), 30)})
	color := botcard.Green
	switch {
	case !a.AcceptedAt.IsZero():
		color = botcard.Grey
	case a.Outcome == OutcomeCannot:
		color = botcard.Red
	}
	c := botcard.NewCard(title, color, textfmt.Clip(textfmt.OneLine(verdict), summaryMaxRunes)).Tag(i18n.T(l, "assistant-reports.tag_conclusion"), botcard.Neutral)
	now := botcard.EscapeMarkdown(verdict)
	if live != "" {
		now += " · " + botcard.EscapeMarkdown(live)
	}
	c.Markdown(i18n.T(l, "assistant-reports.goal_head", i18n.Args{"goal": botcard.EscapeMarkdown(textfmt.Clip(textfmt.OneLine(taskTitle), 80)), "now": now}))
	if notMetLine != "" {
		c.Markdown(notMetLine)
	}
	if notice != "" {
		c.Markdown(botcard.EscapeMarkdown(strings.TrimSpace(notice)))
	}
	AppendOriginDetail(c, a.EvidenceDetail)
	if repairTitle != "" {
		c.Markdown(botcard.EscapeMarkdown(i18n.T(l, "assistant-reports.conclusion_repair_decision_open", i18n.Args{"task": textfmt.Clip(textfmt.OneLine(repairTitle), 80)})))
	}
	if len(a.Links) == 0 && a.Link != "" {
		c.Markdown(i18n.T(l, "assistant-reports.verdict_link", i18n.Args{"link": "[" + botcard.EscapeMarkdown(textfmt.Clip(a.Link, 80)) + "](" + a.Link + ")"}))
	} else {
		for _, link := range cardreport.NormalizeWithLegacy(a.Link, a.Links) {
			c.Markdown("[" + botcard.EscapeMarkdown(link.Label) + "](" + link.URL + ")")
		}
	}
	if !a.AcceptedAt.IsZero() {
		return c.Note(accepted)
	}
	bs := []botcard.Button{botcard.Btn(i18n.T(l, "assistant-reports.verdict_ack"), botcard.Primary, map[string]any{"a": "accept", "id": todoID})}
	for _, link := range cardreport.NormalizeWithLegacy(a.Link, a.Links) {
		label := link.Label
		if len(a.Links) == 0 {
			label = i18n.T(l, "assistant-reports.accept_open")
		}
		if u := textfmt.ValidWebURL(link.URL); u != "" {
			bs = append(bs, botcard.LinkBtn(label, u))
		}
	}
	if u := textfmt.ValidWebURL(repairURL); u != "" {
		bs = append(bs, botcard.LinkBtn(i18n.T(l, "assistant-reports.decide"), u))
	}
	c.Buttons(bs...)
	return c.Note(i18n.T(l, "assistant-reports.verdict_reply_hint"))
}

// DeliverOriginResult posts a read-only ownerDelivery conclusion back to its originating Feishu DM under an
// idempotency key, respecting the bot's Reports switch, avoiding duplicates with existing round cards, and falling back
// to direct DM when the original message is no longer replyable.
func DeliverOriginResult(
	ctx context.Context,
	book *Book,
	todoID string,
	reviewedAt time.Time,
	originCh, originMsgID string,
	task Task,
	status func(context.Context) (assistantwire.FeishuStatus, error),
	post func(context.Context, larkhost.Target, string, *botcard.Card, string, string) (string, error),
	buildCard func() (*botcard.Card, string),
	logf func(string, ...any),
) bool {
	if originCh != channel.Feishu || book == nil {
		return false
	}
	if book.RoundCardPosted(ctx, todoID, reviewedAt, task) {
		return false
	}
	st, err := status(ctx)
	if err != nil || !st.Ready || !st.Features.Reports {
		return false
	}
	key := OriginResultKey(todoID, reviewedAt)
	if !book.ClaimOriginResult(key) {
		return false
	}
	card, fallback := buildCard()
	if _, err := PostCardWithFallback(ctx, post, OriginReplyTo(originCh, originMsgID), card, fallback, key, logf); err != nil {
		book.ReleaseOriginResult(key)
		if logf != nil {
			logf("task %s: origin result delivery: %v", todoID, err)
		}
		return false
	}
	return true
}
