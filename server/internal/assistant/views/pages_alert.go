package views

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PageAlertDeepLink is the in-app destination for a watch page's alert notification: /extension/-pages/<page id>.
func PageAlertDeepLink(pageID string) string {
	return deeplink.Extension(extmgr.PagesExtension, pageID, "")
}

// pageAlertBody formats the alert push body: the watch's question and latest reading in words, followed by alert_text
// when the reading supplied one.
func pageAlertBody(question, readingWords, alertText string, l i18n.Lang) string {
	note := strings.TrimSpace(alertText)
	if note != "" {
		return i18n.T(l, "assistant-page-watch.alert_body_note", i18n.Args{
			"question": question,
			"reading":  readingWords,
			"note":     note,
		})
	}
	return i18n.T(l, "assistant-page-watch.alert_body", i18n.Args{
		"question": question,
		"reading":  readingWords,
	})
}

// PageReadingWritten runs after a reading is stored on watch page p (page patch, #13020):
//   - clears any pending manual refresh ("Checking now…") and records separated refresh timing;
//   - invalidates the page, the Dashboards index, and the page's Overview card (when on Overview);
//   - evaluates the watch's alert rule deterministically (wire.Trips + atomic db.EvaluateAssistantPageAlert edge
//     trigger and 12-hour cooldown) and sends the page_alert push (card ledger kind 1, level P1) only when the
//     owner's alert switch is on and the rule newly trips outside the cooldown window.
func (c *Component) PageReadingWritten(ctx context.Context, p *db.AssistantPageRow) {
	if pending, ok := ctx.Value(pendingPageReading{}).(**db.AssistantPageRow); ok {
		*pending = p
		return
	}
	if p != nil && p.Status == db.AssistantPageActive && p.ClearedRefresh == nil && p.RefreshAskedAt == nil {
		c.pages.events.refresh.retireTerminal(p.ID, p.ContentAt)
	}
	c.pageReadingCommitted(ctx, p)
}

func (c *Component) pageReadingCommitted(ctx context.Context, p *db.AssistantPageRow) {
	if p == nil || p.Status != db.AssistantPageActive {
		return
	}
	if runID := c.pages.events.refresh.runForWrite(p.ClearedRefresh); runID != 0 {
		c.completePageRefresh(ctx, p.ID, p.ContentAt, runID)
	}
	st, ok := c.PageStore()
	if !ok {
		return
	}
	rows, err := st.AssistantPageReadings(ctx, p.ID, 1)
	if err != nil {
		c.host.Logf("assistant pages: alert readings for %s: %v", p.ID, err)
		return
	}
	evalAt := time.Now()
	if len(rows) > 0 && !rows[0].At.IsZero() {
		evalAt = rows[0].At
	}
	c.pageReadingChanged(p)
	if len(p.Watch) == 0 || len(rows) == 0 {
		return
	}
	watch, err := wire.ParsePageWatch(p.Watch)
	if err != nil {
		c.host.Logf("assistant pages: parse watch for %s: %v", p.ID, err)
		return
	}
	reading, err := wire.ParsePageReading(watch, rows[0].Reading)
	if err != nil {
		c.host.Logf("assistant pages: parse reading for %s: %v", p.ID, err)
		return
	}
	if watch.Alert == nil {
		return
	}
	tripped := wire.Trips(watch.Alert, reading)
	_, shouldPush, err := st.EvaluateAssistantPageAlert(ctx, p.ID, tripped, db.AssistantPageAlertCooldown, evalAt)
	if err != nil {
		c.host.Logf("assistant pages: evaluate alert for %s: %v", p.ID, err)
		return
	}
	if !shouldPush {
		return
	}
	l := c.host.Lang(ctx)
	readingWords := watchReadingText(watch, reading, l)
	// Deep link destination is PageAlertDeepLink(p.ID) (`/extension/-pages/<id>`); Notification currently carries
	// no URL/DeepLink field in assistantwire, so clients route by RelatedKey until the push wire carries deep links.
	_ = PageAlertDeepLink(p.ID)
	title, body := p.Title, pageAlertBody(watch.Question, readingWords, rows[0].AlertText, l)
	if p.OwnerKind == db.AssistantPageOwnerConversation && p.OwnerRef != "" {
		if sp, known := c.host.ConversationSpace(ctx, p.OwnerRef); sp != "" && (!known || c.host.ExitRedacts(ctx, title+"\n"+body, p.OwnerRef, sp)) {
			title, body = c.host.RedactedNotice(ctx, l, sp)
		}
	}
	c.host.PushPageAlert(ctx, assistantwire.Notification{
		Subtitle:   "Persona",
		Title:      title,
		Body:       body,
		Level:      assistantwire.LevelP1,
		RelatedKey: "page-alert:" + p.ID,
	})
}
