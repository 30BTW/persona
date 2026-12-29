package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Trust is per group and is restricted to card ingestion. A monitoring app
// never gains peer-bot privileges from this setting.
func (c extConfig) groupRoutes() (map[string][]string, map[string]string, error) {
	if c.WarningCount < 0 || c.WarningDuration < 0 || c.WarningCount > 10080 || c.WarningDuration > 10080 || c.WarningWindow > 10080 || (c.WarningCount > 0 && c.WarningWindow < 1) {
		return nil, nil, fmt.Errorf("warning counts and minutes must be 0–10080, with at least one minute for count escalation")
	}
	var alerts map[string][]string
	var incidents map[string]string
	if strings.TrimSpace(c.AlertGroupsJSON) != "" && json.Unmarshal([]byte(c.AlertGroupsJSON), &alerts) != nil {
		return nil, nil, fmt.Errorf("expected a JSON object mapping group IDs to alert bot ID lists")
	}
	if strings.TrimSpace(c.IncidentGroupsJSON) != "" && json.Unmarshal([]byte(c.IncidentGroupsJSON), &incidents) != nil {
		return nil, nil, fmt.Errorf("expected a JSON object mapping incident group IDs to alert sources")
	}
	for chat, ids := range alerts {
		if !strings.HasPrefix(chat, "oc_") || !userOpenIDSafeRe.MatchString(chat) || len(ids) == 0 {
			return nil, nil, fmt.Errorf("each alert group requires a valid chat ID and at least one sender")
		}
		for _, id := range ids {
			if !userOpenIDSafeRe.MatchString(id) || !(strings.HasPrefix(id, "ou_") || strings.HasPrefix(id, "cli_")) || id == c.AppID {
				return nil, nil, fmt.Errorf("use another bot’s open_id or app_id for each alert sender")
			}
		}
	}
	for chat := range incidents {
		link := c.incidentBinding(chat)
		if !userOpenIDSafeRe.MatchString(chat) || link == nil || len(alerts[chat]) != 0 || (link.alertChatID != "" && (len(alerts[link.alertChatID]) == 0 || !validAlertID.MatchString(link.incidentID))) {
			return nil, nil, fmt.Errorf("incident groups must be separate from alert groups and reference a configured group and instance")
		}
	}
	return alerts, incidents, nil
}

func (a *alertTopic) description() string {
	return fmt.Sprintf("告警实例 %s · %s · %s · %d 次通知\n%s", a.ID, a.Severity, a.Status, a.Count, a.Summary)
}

func (b *feishuBot) trustedAlertSender(chat string, senders ...string) bool {
	b.mu.Lock()
	ownID, appID := b.botOpenID, b.appID
	b.mu.Unlock()
	trusted := false
	for _, sender := range senders {
		if sender == "" {
			continue
		}
		if sender == ownID || sender == appID {
			return false
		}
		if slices.Contains(b.alertGroups[chat], sender) {
			trusted = true
		}
	}
	return trusted
}

func (b *feishuBot) ingestAlert(ctx context.Context, chat, id, created, raw string) error {
	if id == "" || len(b.alertGroups[chat]) == 0 || b.isChatBlocked(chat) {
		return nil
	}
	ms, _ := strconv.ParseInt(created, 10, 64)
	topic, err := b.store.recordAlert(chat, id, raw, ms, "")
	if err != nil || topic == nil {
		return err
	}
	return b.notifyAlert(ctx, chat, topic.ID, b.now().UnixMilli())
}

func (b *feishuBot) notifyAlert(ctx context.Context, chat, incident string, now int64) error {
	if b.isChatBlocked(chat) || len(b.alertGroups[chat]) == 0 {
		return nil
	}
	topic, err := b.store.claimAlert(chat, incident, now, b.cfg)
	if err != nil || topic == nil {
		return err
	}
	id := topic.RootMessageID
	source := "alert_critical"
	if topic.Severity == "WARNING" {
		source = "alert_warning"
	}
	event := buildOncallTriggerAssistantEvent(oncallTriggerEventInput{
		TriggerSource: source, ChatID: chat, ChatType: "group", MessageID: id, SenderName: "告警机器人", TriggerText: topic.description(),
	}, b.cfg)
	event.Severity = wire.AssistantEventSeverityWarning
	reminder := ""
	if topic.Severity == "P0" || topic.Severity == "P1" {
		event.Severity = wire.AssistantEventSeverityCritical
		reminder = "Notify the owner in the main conversation. "
	}
	event.Title = truncRunes("[诊断助手触发] "+topic.Severity+" · "+topic.Summary, 180)
	event.ActionHint = truncRunes(reminder+"For this instance only, request feishuoncall_dispatch(skip_persona_event=true) with the original message_id. Do not call feishuoncall_reply. "+buildOncallJobActionHint(b.cfg), 480)
	if b.sender == nil {
		err = fmt.Errorf("main conversation unavailable")
	} else {
		_, err = b.sender.sendEvent(ctx, conversationTarget{chatID: chat}, event)
	}
	if err != nil {
		if releaseErr := b.store.ReleaseAlertNotification(chat, id); releaseErr != nil {
			return releaseErr
		}
	}
	return err
}

const maxAlertHistoryPages = 20

// Some apps only expose bot cards through chat history. Use the same bot
// identity, trust checks and message IDs as the live subscription.
func (b *feishuBot) pollAlerts(ctx context.Context, chat string, start, end int64) error {
	_, _, err := b.pollAlertsWindow(ctx, chat, start, end)
	return err
}

// pollAlertsWindow fetches up to maxAlertHistoryPages pages in [start, end]
// ordered ascending by create_time and returns the next checkpoint to resume from.
// When a large backlog exceeds the per-tick page cap, it advances nextStart from
// observed item timestamps and evaluates pendingAlerts up to the ingested horizon
// so recovery drains across ticks instead of stalling indefinitely.
func (b *feishuBot) pollAlertsWindow(ctx context.Context, chat string, start, end int64) (int64, bool, error) {
	params := map[string]string{"container_id_type": "chat", "container_id": chat, "sort_type": "ByCreateTimeAsc",
		"page_size": "50", "start_time": strconv.FormatInt(start, 10), "end_time": strconv.FormatInt(end, 10)}
	seenTokens := map[string]bool{}
	var maxItemSec int64
	truncated := false
	for pageNum := 0; ; pageNum++ {
		if err := ctx.Err(); err != nil {
			return start, false, err
		}
		if b.isChatBlocked(chat) || len(b.alertGroups[chat]) == 0 {
			next := end - 5
			if next < 0 {
				next = 0
			}
			return next, false, nil
		}
		page, err := b.larkAPI(ctx, "GET", "/open-apis/im/v1/messages", params, nil)
		if err != nil {
			return start, false, err
		}
		items, ok := page["items"].([]any)
		if !ok {
			return start, false, fmt.Errorf("missing group history")
		}
		for _, item := range items {
			m, _ := item.(map[string]any)
			ms, _ := strconv.ParseInt(strField(m, "create_time"), 10, 64)
			if ms > 0 {
				if sec := ms / 1000; sec > maxItemSec {
					maxItemSec = sec
				}
			}
			if !b.trustedHistoryCard(chat, m) {
				continue
			}
			body, _ := m["body"].(map[string]any)
			if _, err := b.store.recordAlert(chat, strField(m, "message_id"), strField(body, "content"), ms, ""); err != nil {
				return start, false, err
			}
		}
		if page["has_more"] != true {
			break
		}
		token := strField(page, "page_token")
		if token == "" || seenTokens[token] {
			return start, false, fmt.Errorf("invalid group history cursor")
		}
		if pageNum+1 >= maxAlertHistoryPages {
			if maxItemSec <= 0 {
				return start, false, fmt.Errorf("group history exceeded maximum page limit")
			}
			truncated = true
			break
		}
		seenTokens[token] = true
		params["page_token"] = token
	}
	evalEnd := end
	nextStart := end - 5
	if nextStart < 0 {
		nextStart = 0
	}
	if truncated {
		if maxItemSec > end {
			maxItemSec = end
		}
		if maxItemSec > start {
			nextStart = maxItemSec
			evalEnd = maxItemSec
		} else {
			evalEnd = start
			if start < end {
				nextStart = start + 1
			} else {
				nextStart = end
			}
		}
	}
	// Process recoveries from all fetched pages before escalating, even on a quiet tick.
	ids, err := b.store.pendingAlerts(chat, b.createdAt.Unix()*1000)
	if err != nil {
		return start, false, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return start, false, err
		}
		if err := b.notifyAlert(ctx, chat, id, evalEnd*1000); err != nil {
			return start, false, err
		}
	}
	return nextStart, truncated, nil
}

func (b *feishuBot) pollAlertGroupsTick(ctx context.Context, since map[string]int64, now int64) {
	for chat, start := range since {
		if ctx.Err() != nil {
			return
		}
		nextStart, truncated, err := b.pollAlertsWindow(ctx, chat, start, now)
		if err != nil {
			log.Printf("[feishu-oncall] alert history unavailable (%T), check bot membership and read permission", err)
			continue
		}
		since[chat] = nextStart
		if truncated {
			log.Printf("[feishu-oncall] alert history reached page cap; advancing checkpoint to continue backlog recovery")
		}
	}
}

func (b *feishuBot) watchGroups(ctx context.Context, stop <-chan struct{}) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	_, incidents, _ := b.cfg.groupRoutes()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	since := make(map[string]int64)
	for chat := range b.alertGroups {
		since[chat] = b.createdAt.Unix()
	}
	for {
		// Config may be saved after invitation, or before the source card arrives.
		for chat := range incidents {
			if ctx.Err() != nil {
				return
			}
			if b.isChatBlocked(chat) {
				continue
			}
			if c, err := b.incidentCase(chat); err != nil || c != nil {
				continue
			}
			if name, kind := b.lookupChat(ctx, chat); kind == "group" {
				if err := b.HandleBotAddedEvent(ctx, map[string]any{"chat_id": chat, "name": name}); err == nil {
					delete(incidents, chat)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			b.pollAlertGroupsTick(ctx, since, now.Unix())
		}
	}
}

// A mention may beat history polling. Fetch only the quoted card and check
// both conversation and sender again before accepting its content.
func (b *feishuBot) mentionedAlert(ctx context.Context, chat, message, parent, root string) (*alertTopic, error) {
	a, err := b.referencedAlert(chat, message, parent, root)
	if err != nil || a != nil {
		return a, err
	}
	for _, id := range []string{parent, root} {
		if !strings.HasPrefix(id, "om_") || !userOpenIDSafeRe.MatchString(id) {
			continue
		}
		data, err := b.larkAPI(ctx, "GET", "/open-apis/im/v1/messages/"+id, nil, nil)
		if err != nil {
			continue
		}
		items, _ := data["items"].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if strField(m, "message_id") != id || !b.trustedHistoryCard(chat, m) {
				continue
			}
			body, _ := m["body"].(map[string]any)
			ms, _ := strconv.ParseInt(strField(m, "create_time"), 10, 64)
			a, err := b.store.RecordMentionedAlert(chat, id, strField(body, "content"), ms, message)
			if err != nil {
				return nil, err
			}
			if a != nil {
				return a, b.store.ReferenceAlert(chat, message, id)
			}
		}
		if parent == root {
			break
		}
	}
	return nil, nil
}

// Feishu also sets thread_id on a top-level card once it has replies.
func alertThreadReply(thread, parent, root string) bool {
	return thread != "" && (parent != "" || root != "")
}

func (b *feishuBot) trustedHistoryCard(chat string, m map[string]any) bool {
	if m["deleted"] == true || strField(m, "chat_id") != chat || strField(m, "msg_type") != "interactive" || alertThreadReply(strField(m, "thread_id"), strField(m, "parent_id"), strField(m, "root_id")) || b.isChatBlocked(chat) {
		return false
	}
	sender, _ := m["sender"].(map[string]any)
	kind := strField(sender, "sender_type")
	return (kind == "app" || kind == "bot") && b.trustedAlertSender(chat, strField(sender, "id"), strField(sender, "open_bot_id"))
}

// Reference resolution never uses chat recency, titles or a rule ID.
func (b *feishuBot) referencedAlert(chat, message string, refs ...string) (*alertTopic, error) {
	if len(b.alertGroups[chat]) == 0 {
		return nil, nil
	}
	for _, id := range refs {
		if id == "" {
			continue
		}
		a, err := b.store.AlertByMessage(chat, id)
		if err != nil {
			return nil, err
		}
		if a != nil {
			if message != "" && message != id {
				if err := b.store.ReferenceAlert(chat, message, id); err != nil {
					return nil, err
				}
			}
			return a, nil
		}
	}
	return nil, nil
}

func (b *feishuBot) alertCase(a *alertTopic, thread string, explicit *oncallCase) (*oncallCase, error) {
	if a == nil {
		return explicit, nil
	}
	if explicit != nil && a.CaseID != explicit.ID {
		return nil, fmt.Errorf("case does not belong to this alert")
	}
	if a.CaseID == "" {
		return nil, nil
	}
	c, err := b.store.GetCase(a.CaseID)
	if err != nil {
		return nil, err
	}
	if c == nil || c.ChatID != a.ChatID || c.ThreadID != "" && c.ThreadID != thread {
		return nil, fmt.Errorf("alert case not in this conversation")
	}
	return c, nil
}
