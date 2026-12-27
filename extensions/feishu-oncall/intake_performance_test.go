package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The simulated history API costs 20ms per request. Assert evidence and
// request counts only. Wall time is reported for comparison, never a CI gate.
func TestIntakeHistoryRoundTrips(t *testing.T) {
	b := routingBot(t)
	ctx := context.Background()
	api := makeMockBotLarkAPI(nil)
	var pulls, patches, posts, seq atomic.Int32
	b.customLarkAPI = func(ctx context.Context, m, p string, q map[string]string, d map[string]any) (map[string]any, error) {
		if m == "GET" && p == "/open-apis/im/v1/messages" {
			pulls.Add(1)
			time.Sleep(20 * time.Millisecond)
			return map[string]any{"items": []any{map[string]any{"message_id": fmt.Sprintf("om_context_%d", seq.Load()), "msg_type": "text", "body": map[string]any{"content": "{\"text\":\"同群公开线索\"}"}}}}, nil
		}
		if m == "PATCH" {
			patches.Add(1)
		}
		if m == "POST" {
			posts.Add(1)
		}
		return api(ctx, m, p, q, d)
	}
	skip := true
	const N = 16
	var lost int
	timings := make([]int64, 0, N)
	ev := b.sender.(*fakeEventSender)
	for i := 0; i < N; i++ {
		id := fmt.Sprintf("om_demo_%d", i)
		seq.Add(1)
		start := time.Now()
		if err := b.HandleMessageEvent(ctx, map[string]any{"chat_type": "group", "chat_id": "oc_demo", "message_id": id,
			"create_time": fmt.Sprint(start.Add(-time.Second).UnixMilli()), "content": "请查缓存失败原因", "mentions": []any{map[string]any{"id": b.cfg.AppID}}}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, func() bool { ev.mu.Lock(); defer ev.mu.Unlock(); return len(ev.events) > i })
		re, err := b.DispatchExternalTrigger(ctx, oncallDispatchReq{ChatID: "oc_demo", MessageID: id, Text: "请查缓存失败原因", ForceNewCase: true, SkipPersonaEvent: &skip})
		if err != nil || re == nil || !re.Accepted {
			t.Fatalf("dispatch %v", err)
		}
		timings = append(timings, time.Since(start).Microseconds())
		ev.mu.Lock()
		contains := strings.Contains(ev.events[i].Body, "同群公开线索")
		ev.mu.Unlock()
		if !contains {
			t.Fatal("missing source event lines")
		}
		if !strings.Contains(strings.Join(re.RecentChatLines, ""), "同群公开线索") {
			lost++
		}
		waitUntil(t, func() bool {
			job, _ := b.store.GetPersonaJobByRun(re.RunID)
			return job != nil && job.ProgressMessageID != ""
		})
		cr, err := b.CompletePersonaInvestigation(ctx, re.CaseID, completeInvestigationInput{RunID: re.RunID, ReplyMarkdown: strings.Repeat("合成验证。", 1200) + "尾部证据。"})
		if err != nil || cr == nil || cr.MessageID == "" {
			t.Fatalf("completion %v", err)
		}
		if !strings.Contains(b.store.deliverySummary(re.CaseID, re.RunID), "消息触发至飞书确认") {
			t.Fatal("missing attributable delivery latency")
		}
		run, _ := b.store.GetRun(re.RunID)
		if !strings.HasSuffix(run.OutputText, "尾部证据。") {
			t.Error("lost end of report")
		}
	}
	sort.Slice(timings, func(i, j int) bool { return timings[i] < timings[j] })
	if lost != 0 || pulls.Load() != N || posts.Load() != N || patches.Load() != N {
		t.Fatalf("missing=%d, history=%d, posts=%d, patches=%d", lost, pulls.Load(), posts.Load(), patches.Load())
	}
	t.Logf("count=%d total history=%d, POSTs=%d PATCHes=%d intake→dispatch median=%.2fms, max=%.2fms", N, pulls.Load(), posts.Load(), patches.Load(), float64(timings[N/2]+timings[N/2-1])/2000, float64(timings[N-1])/1000)
}
