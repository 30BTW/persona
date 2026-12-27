package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWarningPolicy(t *testing.T) {
	ctx := context.Background()
	b := monitoringBot(t)
	start := time.Now().Truncate(time.Second)
	b.createdAt = start
	now := start
	b.nowFn = func() time.Time { return now }
	notices := b.sender.(*fakeEventSender)
	send := func(id, msg string, minute int) {
		t.Helper()
		now = start.Add(time.Duration(minute) * time.Minute)
		if err := b.ingestAlert(ctx, "oc_demo", msg, fmt.Sprint(now.UnixMilli()), fmt.Sprintf(`{"title":"[warning] 超时","alarm_id":%q}`, id)); err != nil {
			t.Fatal(err)
		}
	}
	send("a", "one", 0)
	send("a", "one", 0)
	send("a", "two", 1)
	send("b", "other", 1)
	if len(notices.events) != 0 {
		t.Fatal("mixed instances or duplicate cards")
	}
	send("a", "three", 9)
	send("a", "four", 10)
	if len(notices.events) != 1 || !strings.Contains(notices.events[0].Body, "alert_warning") {
		t.Fatal(notices.events)
	}
	send("b", "later", 12)
	send("b", "last", 13)
	if len(notices.events) != 1 {
		t.Fatal("counted expired event")
	}
	b.customLarkAPI = func(context.Context, string, string, map[string]string, map[string]any) (map[string]any, error) {
		return map[string]any{"items": []any{}}, nil
	}
	for _, minute := range []int{15, 16, 17} {
		if err := b.pollAlerts(ctx, "oc_demo", start.Unix(), start.Unix()+int64(minute)*60); err != nil {
			t.Fatal(err)
		}
		if len(notices.events) != map[int]int{15: 1, 16: 2, 17: 2}[minute] {
			t.Fatal(minute, notices.events)
		}
	}
	b.cfg.WarningDuration, b.cfg.WarningCount = 0, 0
	for i := 0; i < 4; i++ {
		send("c", fmt.Sprint(i), 20+i)
	}
	if err := b.pollAlerts(ctx, "oc_demo", start.Unix(), start.Unix()+3600); err != nil || len(notices.events) != 2 {
		t.Fatal(err, notices.events)
	}
}

func TestAlertPolicyAndRecovery(t *testing.T) {
	b := monitoringBot(t)
	ctx := context.Background()
	ev := b.sender.(*fakeEventSender)
	b.cfg.AlertCriticalAuto = false
	b.cfg.AlertPriorityAuto = false
	send := func(id, card string) {
		t.Helper()
		if err := b.ingestAlert(ctx, "oc_demo", id, "", card); err != nil {
			t.Fatal(err)
		}
	}
	send("a", `{"title":"[critical] 告警","alert_id":"a"}`)
	send("b", `{"severity":"P0","alert_id":"b"}`)
	if len(ev.events) != 0 {
		t.Fatal(ev.events)
	}
	b.cfg.AlertCriticalAuto = true
	b.cfg.AlertPriorityAuto = true
	send("om_c_alert", `{"title":"[critical] 告警","alert_id":"c"}`)
	send("d", `{"severity":"P1","alert_id":"d"}`)
	send("e", `{"title":"[已恢复][critical] 告警","alert_id":"c"}`)
	if len(ev.events) != 2 || ev.events[1].Severity != wire.AssistantEventSeverityCritical || !strings.Contains(ev.events[1].ActionHint, "Notify the owner") {
		t.Fatal(ev.events)
	}
	d, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_c_alert", Text: "测试"})
	if err != nil || !d.Deduped || d.Accepted {
		t.Fatal(d, err)
	}
}

func TestAlertAutoDispatchAndReply(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			b := monitoringBot(t)
			b.cfg.AlertAutoReply = enabled
			ctx := context.Background()
			var writes atomic.Int32
			mock := b.customLarkAPI
			b.customLarkAPI = func(ctx context.Context, m, path string, q map[string]string, d map[string]any) (map[string]any, error) {
				if m != "GET" {
					writes.Add(1)
				}
				return mock(ctx, m, path, q, d)
			}
			if err := b.ingestAlert(ctx, "oc_demo", "om_alarm", "", `{"title":"[critical] 服务超时","incident_id":"evt"}`); err != nil {
				t.Fatal(err)
			}
			skip := true
			r, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", MessageID: "om_alarm", Text: "测试", SkipPersonaEvent: &skip})
			if err != nil || !r.Accepted {
				t.Fatal(err, r)
			}
			job, err := b.store.GetPersonaJobByRun(r.RunID)
			if err != nil || job == nil || (job.TriggerType == silentAlertRun) == enabled {
				t.Fatal(job, err)
			}
			if !enabled {
				if h := b.takeProgressCard(r.CaseID, r.RunID); h != nil {
					h.stopHeartbeat()
					b.releaseLane(h)
				}
				b.cfg.AlertAutoReply = true // a later settings change cannot publish a previously silent result
			}
			out, err := b.CompletePersonaInvestigation(ctx, r.CaseID, completeInvestigationInput{RunID: r.RunID, ReplyMarkdown: "排查完成，已定位问题"})
			if err != nil || out.RunStatus != "completed" || (writes.Load() > 0) != enabled {
				t.Fatal(out, err, writes.Load())
			}
			topic, err := b.store.AlertByID("oc_demo", "evt")
			if err != nil || topic.CaseID != r.CaseID {
				t.Fatal(topic, err)
			}
		})
	}
}

func TestAlertListUI(t *testing.T) {
	b := monitoringBot(t)
	app := newExtensionApp("diagnostic")
	app.bot = b
	app.store = b.store
	for i, title := range []string{"[warning] 超时", "[已恢复][warning] 超时", "[已恢复][warning] 超时"} {
		_, err := b.store.recordAlert("oc_demo", fmt.Sprint(i), fmt.Sprintf(`{"title":%q,"alarm_id":"test"}`, title), 1000+int64(i)*61000, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, version := range []int{2, 3, 6} {
		req := &ext.UIRequest{UIParams: wire.UIParams{UIVersion: version, State: ext.EncodeState(uiState{Tab: "alerts"})}}
		view, err := app.renderHome(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if err = wire.CheckView(view); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(view)
		if !strings.Contains(string(data), "持续 1m1s") || !strings.Contains(string(data), "已恢复") {
			t.Fatal(string(data))
		}
	}
}
